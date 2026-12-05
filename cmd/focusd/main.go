package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"focusd/internal/child"
	"focusd/internal/clock"
	"focusd/internal/config"
	"focusd/internal/engine"
	"focusd/internal/logind"
	"focusd/internal/prayer"
	"focusd/internal/protocol"
	"focusd/internal/store"
	"focusd/internal/todoist"

	"github.com/godbus/dbus/v5"
)

type server struct {
	cfg      config.Config
	clk      clock.Clock
	st       *store.Store
	eng      *engine.Engine
	log      *slog.Logger
	sockPath string

	mu            sync.Mutex // protects engine and server state
	connMu        sync.Mutex // protects conns
	conns         map[net.Conn]struct{}
	bootID        string
	currentAdvice string

	overlaySup   *child.Supervisor
	ringtoneCh   chan bool
	ringtoneStop chan struct{}
	ringtoneDone chan struct{}

	lastWall     time.Time
	lastMono     time.Time
	lastGapStart time.Time
	lastGapEnd   time.Time
	logindCancel context.CancelFunc

	todo           *todoist.Client
	activeTask     *protocol.Task
	taskCandidates []protocol.Task // nav targets for picker (one per top-level task)
	taskAll        []protocol.Task // full task list
	taskNav        []todoist.NavTarget
	taskPickIndex  int
	taskSyncError  string
	taskPickMode   bool
}

func main() {
	writeConfig := flag.Bool("write-config", false, "print sample config to stdout")
	configPath := flag.String("config", "", "config path")
	flag.Parse()

	if *writeConfig {
		fmt.Print(config.SampleTOML())
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(*configPath, logger); err != nil {
		logger.Error("startup failed", "err", err)
		os.Exit(2)
	}
}

func run(configPath string, logger *slog.Logger) error {
	cfg := config.Default()
	if configPath == "" {
		configPath = config.DefaultPath()
	}
	if b, err := os.ReadFile(configPath); err == nil {
		_ = b
		loaded, err := config.Load(configPath)
		if err != nil {
			return err
		}
		cfg = loaded
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return err
	}
	lockPath := filepath.Join(runtimeDir, "focusd.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open lock: %w", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another focusd is running: %w", err)
	}

	sockPath := cfg.Overlay.SocketPath
	if sockPath == "" {
		sockPath = filepath.Join(runtimeDir, "focusd.sock")
	}
	_ = os.Remove(sockPath)

	dataDir := os.Getenv("XDG_DATA_HOME")
	if dataDir == "" {
		dataDir = filepath.Join(os.Getenv("HOME"), ".local", "share")
	}
	dataDir = filepath.Join(dataDir, "focusd")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dataDir, "focusd.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	bootID, err := readBootID()
	if err != nil {
		logger.Warn("could not read boot_id, using fallback", "err", err)
		bootID = "unknown"
	}

	clk := clock.Real{}
	eng := engine.New(cfg, clk, engine.State{})
	if calc, err := prayer.Cairo(); err == nil {
		eng.SetFajrCalculator(calc)
	} else {
		logger.Warn("prayer calculator unavailable, using fallback", "err", err)
	}
	srv := &server{cfg: cfg, clk: clk, st: st, eng: eng, log: logger, sockPath: sockPath, conns: map[net.Conn]struct{}{}, bootID: bootID}
	srv.initTodoist()
	srv.loadActiveTask(context.Background())
	if srv.todoistEnabled() {
		srv.syncTasks(context.Background())
	}
	if srv.cfg.Todoist.Enabled && srv.activeTask == nil {
		srv.taskPickMode = true
	}

	ctx := context.Background()
	if err := srv.recover(ctx); err != nil {
		return err
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()
	if err := os.Chmod(sockPath, 0o600); err != nil {
		logger.Warn("chmod socket", "err", err)
	}

	srv.startOverlay(sockPath)
	srv.startRingtoneLoop()
	srv.startLogind()

	now := clk.Now()
	srv.lastWall = now.Round(0)
	srv.lastMono = now

	logger.Info("focusd started", "sock", sockPath, "boot_id", bootID, "mode", srv.eng.State().Mode)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	go srv.acceptLoop(ln)

	err = srv.loop(sigCh)
	// Shutdown order: ringtone.Stop() -> overlay.Stop() -> close socket.
	srv.stopRingtoneLoop()
	if srv.overlaySup != nil {
		srv.overlaySup.Stop()
	}
	if srv.logindCancel != nil {
		srv.logindCancel()
	}
	logger.Info("focusd stopped")
	return err
}

func readBootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func (s *server) loginTime(now time.Time) time.Time {
	// Prefer user login time; fallback to boot time.
	uid := os.Getuid()
	out, err := exec.Command("loginctl", "show-user", fmt.Sprintf("%d", uid), "-p", "Timestamp", "--value").Output()
	if err == nil {
		v := strings.TrimSpace(string(out))
		if usec, err := strconv.ParseInt(v, 10, 64); err == nil && usec > 0 {
			t := time.Unix(usec/1_000_000, (usec%1_000_000)*1000)
			if !t.After(now) {
				return t
			}
		}
	}
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "btime ") {
				secStr := strings.TrimSpace(strings.TrimPrefix(line, "btime "))
				if sec, err := strconv.ParseInt(secStr, 10, 64); err == nil && sec > 0 {
					t := time.Unix(sec, 0)
					if !t.After(now) {
						return t
					}
				}
			}
		}
	}
	return now
}

func (s *server) recover(ctx context.Context) error {
	now := s.clk.Now()
	day, ok, err := s.st.GetDay(ctx, s.bootID)
	if err != nil {
		return err
	}
	lastEventTS, hasLastEvent, err := s.st.LastEventTS(ctx)
	if err != nil {
		return err
	}
	lastSeen := int64(0)
	if ok {
		lastSeen = day.LastSeenTS
	}
	if err := s.st.CloseDanglingSessions(ctx, now, lastEventTS, hasLastEvent, lastSeen); err != nil {
		return err
	}

	if !ok {
		anchor := s.loginTime(now)
		s.eng.InitFresh(anchor, s.bootID)
		// if anchor is in the past, advance schedule to now
		st := s.eng.State()
		if st.NextOverlayAt.Before(now) {
			st.NextOverlayAt = now.Add(s.cfg.Interval())
			s.eng.Restore(st)
		}
		if err := s.persistDay(ctx); err != nil {
			return err
		}
		_ = s.st.InsertEvent(ctx, now, "init", map[string]any{"boot_id": s.bootID, "anchor_ts": anchor.Unix()})
		return nil
	}

	st := engine.State{
		Mode:       engine.Mode(day.Mode),
		Anchor:     time.Unix(day.AnchorTS, 0),
		FajrNext:   time.Unix(day.FajrNextTS, 0),
		Refusals:   day.Refusals,
		BreaksLeft: day.BreaksLeft,
	}
	if day.LastSeenTS > 0 {
		st.LastSeenTS = time.Unix(day.LastSeenTS, 0)
	}
	if day.BreakEndTS > 0 {
		t := time.Unix(day.BreakEndTS, 0)
		st.BreakEnd = &t
	}
	if day.NextOverlayTS > 0 {
		st.NextOverlayAt = time.Unix(day.NextOverlayTS, 0)
	}

	sessions, err := s.st.SessionsSince(ctx, day.AnchorTS)
	if err != nil {
		return err
	}
	var worked time.Duration
	var openStart *time.Time
	for _, sess := range sessions {
		start := time.Unix(sess.StartTS, 0)
		if start.Before(st.Anchor) {
			start = st.Anchor
		}
		if sess.EndTS == nil {
			t := start
			openStart = &t
			continue
		}
		end := time.Unix(*sess.EndTS, 0)
		if end.After(start) {
			worked += end.Sub(start)
		}
	}
	st.WorkedToday = worked
	st.WorkSessionStart = openStart
	suspSec, err := s.st.SuspendedSecondsSince(ctx, day.AnchorTS)
	if err != nil {
		return err
	}
	st.SuspendedToday = time.Duration(suspSec) * time.Second

	if st.Mode == engine.ModeWorking && st.WorkSessionStart == nil {
		// inconsistent; fall back to not_working
		st.Mode = engine.ModeNotWorking
		st.NextOverlayAt = now.Add(s.cfg.Interval())
	}
	if st.Mode == engine.ModeNotWorking && st.NextOverlayAt.IsZero() {
		st.NextOverlayAt = now.Add(s.cfg.Interval())
	}
	if st.Mode == engine.ModeWorking && st.NextOverlayAt.IsZero() {
		st.NextOverlayAt = now.Add(s.cfg.Interval())
	}

	s.eng.Restore(st)
	effs := s.eng.OnDeadline(now)
	s.applyEffects(ctx, effs)
	return s.persistDay(ctx)
}

func (s *server) persistDay(ctx context.Context) error {
	st := s.eng.State()
	day := store.Day{
		BootID:     s.bootID,
		AnchorTS:   st.Anchor.Unix(),
		FajrNextTS: st.FajrNext.Unix(),
		Refusals:   st.Refusals,
		BreaksLeft: st.BreaksLeft,
		Mode:       string(st.Mode),
	}
	if st.BreakEnd != nil {
		day.BreakEndTS = st.BreakEnd.Unix()
	}
	if !st.NextOverlayAt.IsZero() {
		day.NextOverlayTS = st.NextOverlayAt.Unix()
	}
	return s.st.SaveDay(ctx, day)
}

func (s *server) broadcast(msg any) {
	b, err := protocol.Marshal(msg)
	if err != nil {
		s.log.Warn("marshal broadcast", "err", err)
		return
	}
	s.connMu.Lock()
	defer s.connMu.Unlock()
	for c := range s.conns {
		_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write(b); err != nil {
			s.log.Warn("write to conn", "err", err)
		}
	}
}

func (s *server) initTodoist() {
	if !s.cfg.Todoist.Enabled {
		return
	}
	token := strings.TrimSpace(s.cfg.Todoist.APIToken)
	if token == "" && s.cfg.Todoist.TokenEnv != "" {
		token = strings.TrimSpace(os.Getenv(s.cfg.Todoist.TokenEnv))
	}
	if token == "" {
		s.taskSyncError = "todoist enabled but no token (set token_env / TODOIST_API_TOKEN)"
		s.log.Warn("todoist disabled: missing token")
		return
	}
	s.todo = todoist.New(token)
}

func (s *server) todoistEnabled() bool {
	return s.cfg.Todoist.Enabled && s.todo != nil
}

func protocolTaskFromStore(t store.ActiveTask) *protocol.Task {
	if strings.TrimSpace(t.TaskID) == "" {
		return nil
	}
	return &protocol.Task{ID: t.TaskID, Content: t.Content, ProjectName: t.ProjectName, SectionName: t.SectionName, Due: t.Due, Priority: t.Priority}
}

func storeTaskFromProtocol(t *protocol.Task) store.ActiveTask {
	if t == nil {
		return store.ActiveTask{}
	}
	return store.ActiveTask{TaskID: t.ID, Content: t.Content, ProjectName: t.ProjectName, SectionName: t.SectionName, Due: t.Due, Priority: t.Priority, UpdatedAt: time.Now().Unix()}
}

func (s *server) loadActiveTask(ctx context.Context) {
	t, ok, err := s.st.GetActiveTask(ctx)
	if err != nil {
		s.log.Warn("load active task", "err", err)
		return
	}
	if ok {
		s.activeTask = protocolTaskFromStore(t)
	}
}

func protocolTaskFromTodoist(t todoist.Task) protocol.Task {
	return protocol.Task{ID: t.ID, Content: t.Content, ProjectName: t.ProjectName, SectionName: t.SectionName, Due: t.DueLabel(), Priority: t.Priority, ParentID: t.ParentID}
}

func navCandidatesFromTargets(targets []todoist.NavTarget) []protocol.Task {
	out := make([]protocol.Task, 0, len(targets))
	for _, nt := range targets {
		t := protocolTaskFromTodoist(nt.Target)
		t.Breadcrumb = nt.Breadcrumb
		t.ProgressHint = nt.ProgressHint
		out = append(out, t)
	}
	return out
}

func (s *server) fetchTasksRemote(ctx context.Context) ([]todoist.Task, error) {
	if !s.todoistEnabled() {
		return nil, fmt.Errorf("todoist not enabled/configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.todo.ListActiveTasks(ctx, s.cfg.Todoist.Filter, s.cfg.Todoist.ProjectID)
}

// applyFetchedTasks updates task state. Caller must hold s.mu.
func (s *server) applyFetchedTasks(tasks []todoist.Task, syncErr error) {
	if syncErr != nil {
		s.taskSyncError = syncErr.Error()
		s.log.Warn("todoist sync failed", "err", syncErr)
		return
	}
	s.taskSyncError = ""
	cands := make([]protocol.Task, 0, len(tasks))
	for _, t := range tasks {
		cands = append(cands, protocolTaskFromTodoist(t))
	}
	s.taskAll = cands
	s.taskNav = todoist.BuildNavTargets(tasks)
	s.taskCandidates = navCandidatesFromTargets(s.taskNav)

	// If active task was completed/removed elsewhere, clear it.
	if s.activeTask != nil {
		found := false
		for _, t := range s.taskAll {
			if t.ID == s.activeTask.ID {
				copy := t
				s.activeTask = &copy
				_ = s.st.SetActiveTask(context.Background(), storeTaskFromProtocol(s.activeTask))
				found = true
				break
			}
		}
		if !found {
			s.log.Info("active todoist task no longer active; clearing", "task_id", s.activeTask.ID)
			s.activeTask = nil
			_ = s.st.ClearActiveTask(context.Background())
		}
	}

	if len(s.taskCandidates) == 0 {
		s.taskPickIndex = 0
	} else if s.taskPickIndex >= len(s.taskCandidates) {
		s.taskPickIndex = len(s.taskCandidates) - 1
	}
	if s.taskPickIndex < 0 {
		s.taskPickIndex = 0
	}
	// On startup / no active task, enter pick mode.
	if s.activeTask == nil && len(s.taskCandidates) > 0 {
		s.taskPickMode = true
	}
}

// syncTasks fetches remote tasks and applies them. Caller must NOT hold s.mu.
func (s *server) syncTasks(ctx context.Context) {
	tasks, err := s.fetchTasksRemote(ctx)
	s.mu.Lock()
	s.applyFetchedTasks(tasks, err)
	s.mu.Unlock()
}

func (s *server) topLevelIDForTask(taskID string) string {
	byID := map[string]protocol.Task{}
	for _, t := range s.taskAll {
		byID[t.ID] = t
	}
	cur, ok := byID[taskID]
	if !ok {
		return taskID
	}
	seen := map[string]bool{}
	for cur.ParentID != "" {
		if seen[cur.ID] {
			break
		}
		seen[cur.ID] = true
		p, ok := byID[cur.ParentID]
		if !ok {
			break
		}
		cur = p
	}
	return cur.ID
}

func (s *server) groupIDForTask(taskID string) string {
	byID := map[string]protocol.Task{}
	for _, t := range s.taskAll {
		byID[t.ID] = t
	}
	topID := s.topLevelIDForTask(taskID)
	top, ok := byID[topID]
	if !ok {
		return topID
	}
	// flat section group?
	for _, nt := range s.taskNav {
		if strings.HasSuffix(nt.GroupID, "|__flat__") {
			if nt.Target.ProjectName == top.ProjectName && nt.Target.SectionName == top.SectionName {
				return nt.GroupID
			}
		}
	}
	// tree/no-section: group id is top-level id
	return topID
}

func (s *server) pickIndexForGroup(groupID string) int {
	for i, nt := range s.taskNav {
		if nt.GroupID == groupID {
			return i
		}
	}
	// fallback: match top-level
	for i, nt := range s.taskNav {
		if nt.TopLevelID == groupID {
			return i
		}
	}
	return -1
}

func (s *server) positionPickForCurrentTask() {
	if s.activeTask == nil {
		return
	}
	gid := s.groupIDForTask(s.activeTask.ID)
	if idx := s.pickIndexForGroup(gid); idx >= 0 {
		s.taskPickIndex = idx
		return
	}
	top := s.topLevelIDForTask(s.activeTask.ID)
	for i, nt := range s.taskNav {
		if nt.TopLevelID == top {
			s.taskPickIndex = i
			return
		}
	}
}

func (s *server) jumpPickProject(delta int) {
	if len(s.taskNav) == 0 || len(s.taskCandidates) == 0 {
		s.taskPickIndex = 0
		return
	}
	if s.taskPickIndex < 0 || s.taskPickIndex >= len(s.taskNav) {
		s.taskPickIndex = 0
	}
	curProj := s.taskNav[s.taskPickIndex].Target.ProjectID
	// find project boundaries
	type projRange struct {
		proj        string
		first, last int
	}
	var ranges []projRange
	for i, nt := range s.taskNav {
		p := nt.Target.ProjectID
		if len(ranges) == 0 || ranges[len(ranges)-1].proj != p {
			ranges = append(ranges, projRange{proj: p, first: i, last: i})
		} else {
			ranges[len(ranges)-1].last = i
		}
	}
	curIdx := 0
	for i, r := range ranges {
		if r.proj == curProj {
			curIdx = i
			break
		}
	}
	next := (curIdx + delta) % len(ranges)
	if next < 0 {
		next += len(ranges)
	}
	s.taskPickIndex = ranges[next].first
}

func (s *server) setActiveTask(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("task_id required")
	}
	for _, t := range s.taskCandidates {
		if t.ID == taskID {
			copy := t
			s.activeTask = &copy
			s.taskPickMode = false
			s.taskSyncError = ""
			if err := s.st.SetActiveTask(ctx, storeTaskFromProtocol(s.activeTask)); err != nil {
				return err
			}
			_ = s.st.InsertEvent(ctx, s.clk.Now(), "task_selected", map[string]any{"task_id": t.ID, "content": t.Content})
			return nil
		}
	}
	// Not in cache; try refreshing once.
	if s.todoistEnabled() {
		s.syncTasks(ctx)
		for _, t := range s.taskCandidates {
			if t.ID == taskID {
				copy := t
				s.activeTask = &copy
				s.taskPickMode = false
				if err := s.st.SetActiveTask(ctx, storeTaskFromProtocol(s.activeTask)); err != nil {
					return err
				}
				_ = s.st.InsertEvent(ctx, s.clk.Now(), "task_selected", map[string]any{"task_id": t.ID, "content": t.Content})
				return nil
			}
		}
	}
	return fmt.Errorf("task not found: %s", taskID)
}

func (s *server) completeActiveTask(ctx context.Context) error {
	if !s.todoistEnabled() {
		return fmt.Errorf("todoist not enabled/configured")
	}
	if s.activeTask == nil {
		return fmt.Errorf("no active task")
	}
	id := s.activeTask.ID
	content := s.activeTask.Content
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if err := s.todo.CloseTask(callCtx, id); err != nil {
		s.taskSyncError = err.Error()
		return err
	}
	_ = s.st.InsertEvent(ctx, s.clk.Now(), "task_completed", map[string]any{"task_id": id, "content": content})
	s.activeTask = nil
	_ = s.st.ClearActiveTask(ctx)
	// Refresh and move to next pick.
	s.syncTasks(ctx)
	if len(s.taskCandidates) > 0 {
		s.taskPickMode = true
	} else {
		s.taskPickMode = false
	}
	return nil
}

func (s *server) enterPickMode(_ context.Context) {
	s.taskPickMode = true
	s.positionPickForCurrentTask()
}

func (s *server) taskStateForOverlay() (active *protocol.Task, pickMode bool, candidates []protocol.Task, pickIndex, pickTotal int, syncErr string, enabled bool) {
	enabled = s.cfg.Todoist.Enabled
	syncErr = s.taskSyncError
	if s.activeTask != nil {
		copy := *s.activeTask
		active = &copy
	}
	pickMode = s.taskPickMode
	pickTotal = len(s.taskCandidates)
	if pickTotal == 0 {
		s.taskPickIndex = 0
	} else {
		if s.taskPickIndex < 0 {
			s.taskPickIndex = 0
		}
		if s.taskPickIndex >= pickTotal {
			s.taskPickIndex = pickTotal - 1
		}
		pickIndex = s.taskPickIndex
		// Sequential preview: send a small window around current index.
		start := s.taskPickIndex
		max := 1
		if pickMode {
			max = 5 // show current + next few for context
		}
		if start+max > pickTotal {
			max = pickTotal - start
		}
		candidates = append([]protocol.Task(nil), s.taskCandidates[start:start+max]...)
	}
	return
}

func (s *server) overlayStateMsg(now time.Time) protocol.State {
	st := s.eng.State()
	msg := protocol.NewState()
	msg.InstanceID = st.OverlayInstance
	msg.TS = now.Unix()
	msg.Mode = string(st.Mode)
	if msg.Mode == string(engine.ModeBreak) {
		msg.Mode = string(engine.ModeNotWorking)
	}
	msg.LostSeconds = int64(s.eng.LostTime(now).Seconds())
	msg.WorkSeconds = int64(s.eng.WorkedToday(now).Seconds())
	fajrIn := st.FajrNext.Sub(now)
	if fajrIn < 0 {
		fajrIn = 0
	}
	msg.FajrSeconds = int64(fajrIn.Seconds())
	msg.Refusals = st.Refusals
	msg.RefusalsLimit = s.cfg.NotYetLimit
	msg.BreaksLeft = st.BreaksLeft
	msg.BreakMinutes = s.cfg.BreakMinutes
	msg.Advice = s.currentAdvice

	active, pickMode, candidates, pickIndex, pickTotal, syncErr, enabled := s.taskStateForOverlay()
	msg.ActiveTask = active
	msg.TaskPickMode = pickMode
	msg.TaskCandidates = candidates
	msg.TaskPickIndex = pickIndex
	msg.TaskPickTotal = pickTotal
	msg.TaskSyncError = syncErr
	msg.TodoistEnabled = enabled
	return msg
}

func pickAdvice() string {
	b, err := os.ReadFile("advice.txt")
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	var out []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l != "" {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return out[int(time.Now().UnixNano()%int64(len(out)))]
}

func (s *server) applyEffects(ctx context.Context, effs []engine.Effect) {
	for _, ef := range effs {
		switch e := ef.(type) {
		case engine.EffectLogEvent:
			payload := e.Payload
			if payload == nil {
				payload = map[string]any{}
			}
			if err := s.st.InsertEvent(ctx, e.TS, e.Type, payload); err != nil {
				s.log.Error("insert event", "type", e.Type, "err", err)
			}
		case engine.EffectSaveDay:
			if err := s.persistDay(ctx); err != nil {
				s.log.Error("save day", "err", err)
			}
		case engine.EffectShowOverlay:
			s.currentAdvice = pickAdvice()
			now := s.clk.Now()
			// If todoist enabled and no active task, force pick mode.
			if s.cfg.Todoist.Enabled && s.activeTask == nil {
				s.taskPickMode = true
			}
			msg := s.overlayStateMsg(now)
			msg.InstanceID = e.InstanceID
			s.broadcast(msg)
			s.log.Info("overlay shown", "instance", e.InstanceID, "mode", msg.Mode)
		case engine.EffectDismissOverlay:
			s.broadcast(protocol.NewDismiss(e.InstanceID))
			s.currentAdvice = ""
			s.log.Info("overlay dismissed", "instance", e.InstanceID)
		case engine.EffectStartRingtone:
			s.requestRingtone(true)
		case engine.EffectStopRingtone:
			s.requestRingtone(false)
		case engine.EffectStartSession:
			if _, err := s.st.StartSession(ctx, e.Start); err != nil {
				s.log.Error("start session", "err", err)
			}
		case engine.EffectEndSession:
			// end most recent dangling? we track by ending any open session
			dangling, err := s.st.DanglingSessions(ctx)
			if err != nil {
				s.log.Error("list dangling", "err", err)
				continue
			}
			for _, sess := range dangling {
				if err := s.st.EndSession(ctx, sess.ID, e.End); err != nil {
					s.log.Error("end session", "err", err)
				}
			}
		case engine.EffectHeartbeat:
			if err := s.st.UpdateHeartbeat(ctx, s.bootID, e.TS.Unix()); err != nil {
				s.log.Error("heartbeat", "err", err)
			}
		}
	}
}

func (s *server) acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			s.log.Warn("accept", "err", err)
			return
		}
		var replay []byte
		s.mu.Lock()
		active, _ := s.eng.OverlayState(s.clk.Now())
		if active {
			msg := s.overlayStateMsg(s.clk.Now())
			b, err := protocol.Marshal(msg)
			if err == nil {
				replay = b
			}
		}
		s.mu.Unlock()

		s.connMu.Lock()
		s.conns[c] = struct{}{}
		if replay != nil {
			_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = c.Write(replay)
		}
		s.connMu.Unlock()
		go s.handleConn(c)
	}
}

func (s *server) handleConn(c net.Conn) {
	defer func() {
		s.connMu.Lock()
		delete(s.conns, c)
		s.connMu.Unlock()
		_ = c.Close()
	}()
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		typ, err := protocol.DecodeType(line)
		if err != nil {
			s.log.Warn("bad message", "err", err)
			continue
		}
		switch typ {
		case "ctl":
			s.handleCtl(c, line)
		case "answer":
			var a protocol.Answer
			if err := json.Unmarshal(line, &a); err != nil {
				s.log.Warn("bad answer", "err", err)
				continue
			}
			s.mu.Lock()
			now := s.clk.Now()
			switch a.Action {
			case "select_task":
				taskID := a.TaskID
				if strings.TrimSpace(taskID) == "" && len(s.taskCandidates) > 0 && s.taskPickIndex >= 0 && s.taskPickIndex < len(s.taskCandidates) {
					taskID = s.taskCandidates[s.taskPickIndex].ID
				}
				if err := s.setActiveTask(context.Background(), taskID); err != nil {
					s.taskSyncError = err.Error()
					s.log.Warn("select task", "err", err)
				} else {
					s.taskSyncError = ""
				}
				// Keep overlay shown but refresh state with selected task.
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "switch_task":
				s.enterPickMode(context.Background())
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "pick_next":
				if len(s.taskCandidates) > 0 {
					s.taskPickIndex = (s.taskPickIndex + 1) % len(s.taskCandidates)
				}
				s.taskPickMode = true
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "pick_prev":
				if len(s.taskCandidates) > 0 {
					s.taskPickIndex--
					if s.taskPickIndex < 0 {
						s.taskPickIndex = len(s.taskCandidates) - 1
					}
				}
				s.taskPickMode = true
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "pick_next_project":
				s.jumpPickProject(1)
				s.taskPickMode = true
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "pick_prev_project":
				s.jumpPickProject(-1)
				s.taskPickMode = true
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			case "complete_task":
				if !s.todoistEnabled() || s.activeTask == nil {
					s.taskSyncError = "no active task"
					if s.eng.State().OverlayActive {
						s.broadcast(s.overlayStateMsg(now))
					}
					s.mu.Unlock()
					continue
				}
				taskID := s.activeTask.ID
				content := s.activeTask.Content
				groupID := s.groupIDForTask(taskID)
				oldIndex := s.taskPickIndex
				s.mu.Unlock()

				callCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				closeErr := s.todo.CloseTask(callCtx, taskID)
				cancel()
				var tasks []todoist.Task
				var syncErr error
				if closeErr == nil {
					tasks, syncErr = s.fetchTasksRemote(context.Background())
				}

				s.mu.Lock()
				now = s.clk.Now()
				if closeErr != nil {
					s.log.Warn("complete task", "err", closeErr)
					s.taskSyncError = closeErr.Error()
				} else {
					_ = s.st.InsertEvent(context.Background(), now, "task_completed", map[string]any{"task_id": taskID, "content": content})
					s.activeTask = nil
					_ = s.st.ClearActiveTask(context.Background())
					s.applyFetchedTasks(tasks, syncErr)
					if idx := s.pickIndexForGroup(groupID); idx >= 0 {
						s.taskPickIndex = idx
					} else {
						if oldIndex >= len(s.taskCandidates) {
							oldIndex = len(s.taskCandidates) - 1
						}
						if oldIndex < 0 {
							oldIndex = 0
						}
						s.taskPickIndex = oldIndex
					}
					s.taskPickMode = true
					s.taskSyncError = ""
				}
				if s.eng.State().OverlayActive {
					s.broadcast(s.overlayStateMsg(now))
				}
				s.mu.Unlock()
				continue
			}
			effs := s.eng.HandleAnswer(now, a.InstanceID, engine.Action(a.Action), a.BreakMinutes, engine.SourceOverlay)
			s.applyEffects(context.Background(), effs)
			s.mu.Unlock()
		case "escape":
			var e protocol.Escape
			if err := json.Unmarshal(line, &e); err != nil {
				s.log.Warn("bad escape", "err", err)
				continue
			}
			s.mu.Lock()
			now := s.clk.Now()
			effs := s.eng.HandleEscape(now, e.InstanceID)
			s.applyEffects(context.Background(), effs)
			s.mu.Unlock()
		default:
			s.log.Warn("unknown message type", "type", typ)
		}
	}
}

func (s *server) handleCtl(c net.Conn, line []byte) {
	var req protocol.CtlRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: err.Error()})
		return
	}

	switch req.Command {
	case "task_sync", "task_list":
		// HTTP without holding mu.
		tasks, err := s.fetchTasksRemote(context.Background())
		s.mu.Lock()
		now := s.clk.Now()
		s.applyFetchedTasks(tasks, err)
		active, _, _, _, _, syncErr, _ := s.taskStateForOverlay()
		full := append([]protocol.Task(nil), s.taskAll...)
		_ = now
		s.mu.Unlock()
		s.writeJSON(c, protocol.TaskListResponse{V: 1, Type: "task_list", ActiveTask: active, Tasks: full, SyncError: syncErr})
		return
	case "task_done":
		s.mu.Lock()
		if !s.todoistEnabled() {
			s.mu.Unlock()
			s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: "todoist not enabled/configured"})
			return
		}
		if s.activeTask == nil {
			s.mu.Unlock()
			s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: "no active task"})
			return
		}
		taskID := s.activeTask.ID
		content := s.activeTask.Content
		groupID := s.groupIDForTask(taskID)
		oldIndex := s.taskPickIndex
		s.mu.Unlock()

		callCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		closeErr := s.todo.CloseTask(callCtx, taskID)
		cancel()
		if closeErr != nil {
			s.mu.Lock()
			s.taskSyncError = closeErr.Error()
			s.mu.Unlock()
			s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: closeErr.Error()})
			return
		}
		tasks, syncErr := s.fetchTasksRemote(context.Background())

		s.mu.Lock()
		now := s.clk.Now()
		_ = s.st.InsertEvent(context.Background(), now, "task_completed", map[string]any{"task_id": taskID, "content": content})
		s.activeTask = nil
		_ = s.st.ClearActiveTask(context.Background())
		s.applyFetchedTasks(tasks, syncErr)
		// Position cursor: next in same group if exists, else next group.
		if idx := s.pickIndexForGroup(groupID); idx >= 0 {
			s.taskPickIndex = idx
		} else {
			if oldIndex >= len(s.taskCandidates) {
				oldIndex = len(s.taskCandidates) - 1
			}
			if oldIndex < 0 {
				oldIndex = 0
			}
			s.taskPickIndex = oldIndex
		}
		s.taskPickMode = true
		if s.eng.State().OverlayActive {
			s.broadcast(s.overlayStateMsg(now))
		}
		s.mu.Unlock()
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	switch req.Command {
	case "status":
		st := s.eng.Status(now)
		resp := protocol.StatusResponse{
			V: 1, Type: "status",
			Mode:             string(st.Mode),
			LostSeconds:      int64(st.Lost.Seconds()),
			WorkedSeconds:    int64(st.Worked.Seconds()),
			SuspendedSeconds: int64(st.Suspended.Seconds()),
			FajrInSeconds:    int64(st.FajrIn.Seconds()),
			Refusals:         st.Refusals, RefusalsLimit: st.RefusalsLimit,
			BreaksLeft: st.BreaksLeft, BreaksPerDay: st.BreaksPerDay,
			EscapeCount: st.EscapeCount, OverlayActive: st.OverlayActive,
			Asleep: st.Asleep,
		}
		s.writeJSON(c, resp)
	case "start":
		effs := s.eng.HandleAnswer(now, "", engine.ActionStart, 0, engine.SourceCLI)
		s.applyEffects(context.Background(), effs)
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	case "stop":
		effs := s.eng.HandleAnswer(now, "", engine.ActionStopped, 0, engine.SourceCLI)
		s.applyEffects(context.Background(), effs)
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	case "task_current":
		active, _, _, _, _, _, _ := s.taskStateForOverlay()
		s.writeJSON(c, protocol.TaskCurrentResponse{V: 1, Type: "task_current", ActiveTask: active})
	case "task_select":
		if err := s.setActiveTask(context.Background(), req.TaskID); err != nil {
			s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: err.Error()})
			return
		}
		if s.eng.State().OverlayActive {
			s.broadcast(s.overlayStateMsg(now))
		}
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	case "task_next_project":
		s.jumpPickProject(1)
		s.taskPickMode = true
		if s.eng.State().OverlayActive {
			s.broadcast(s.overlayStateMsg(now))
		}
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	case "task_prev_project":
		s.jumpPickProject(-1)
		s.taskPickMode = true
		if s.eng.State().OverlayActive {
			s.broadcast(s.overlayStateMsg(now))
		}
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	case "preview", "show":
		if s.eng.State().OverlayActive {
			s.broadcast(s.overlayStateMsg(now))
			s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
			return
		}
		effs := s.eng.ForceShowOverlay(now)
		s.applyEffects(context.Background(), effs)
		s.writeJSON(c, protocol.OkResponse{V: 1, Type: "ok"})
	default:
		s.writeJSON(c, protocol.ErrorResponse{V: 1, Type: "error", Error: "unknown command"})
	}
}

func (s *server) writeJSON(c net.Conn, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = c.Write(b)
}

func (s *server) loop(sigCh <-chan os.Signal) error {
	ctx := context.Background()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		s.mu.Lock()
		now := s.clk.Now()
		next, ok := s.eng.NextDeadline(now)
		s.mu.Unlock()
		wait := 30 * time.Second
		if ok {
			d := next.Sub(s.clk.Now())
			if d < 0 {
				d = 0
			}
			if d < wait {
				wait = d
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)

		select {
		case sig := <-sigCh:
			s.log.Info("signal", "sig", sig.String())
			return nil
		case <-timer.C:
			s.mu.Lock()
			now := s.clk.Now()
			s.checkGap(now)
			effs := s.eng.OnDeadline(now)
			s.applyEffects(ctx, effs)
			s.mu.Unlock()
		}
	}
}

func (s *server) startOverlay(sockPath string) {
	cmdLine := strings.TrimSpace(s.cfg.Overlay.Command)
	if cmdLine == "" {
		s.log.Info("overlay disabled")
		return
	}
	parts := strings.Fields(cmdLine)
	if len(parts) == 0 {
		s.log.Warn("overlay command empty")
		return
	}
	env := os.Environ()
	env = append(env, "FOCUSD_SOCK="+sockPath)
	preKill := []string{"qs", "kill", "-p", "overlay"}
	for i, p := range parts {
		if p == "-p" && i+1 < len(parts) {
			preKill = []string{"qs", "kill", "-p", parts[i+1]}
			break
		}
	}
	sup := child.New(child.Policy{
		Name:        "overlay",
		BackoffMin:  1 * time.Second,
		BackoffMax:  60 * time.Second,
		ResetAfter:  30 * time.Second,
		PreKill:     preKill,
		Restart:     true,
		StopSignal:  syscall.SIGTERM,
		StopTimeout: 3 * time.Second,
	}, child.ExecRunner{}, s.log)
	s.overlaySup = sup
	sup.Start(parts[0], parts[1:], env, "")
}

func (s *server) startRingtoneLoop() {
	s.ringtoneCh = make(chan bool, 1)
	s.ringtoneStop = make(chan struct{})
	s.ringtoneDone = make(chan struct{})
	go s.ringtoneLoop()
}

func (s *server) stopRingtoneLoop() {
	if s.ringtoneStop == nil {
		return
	}
	close(s.ringtoneStop)
	if s.ringtoneDone != nil {
		<-s.ringtoneDone
	}
}

func (s *server) ringtoneLoop() {
	defer close(s.ringtoneDone)
	var sup *child.Supervisor
	playing := false
	stopSup := func() {
		if sup != nil {
			sup.Stop()
			sup = nil
		}
	}
	defer stopSup()
	for {
		select {
		case <-s.ringtoneStop:
			return
		case want := <-s.ringtoneCh:
			if want == playing {
				continue
			}
			if want {
				if !s.cfg.Ringtone.Enabled {
					playing = false
					continue
				}
				cmdLine := strings.TrimSpace(s.cfg.Ringtone.Command)
				if cmdLine == "" {
					cmdLine = "pw-play --volume=0.7 assets/ringtone.wav"
				}
				parts := strings.Fields(cmdLine)
				if len(parts) == 0 {
					s.log.Warn("ringtone command empty")
					continue
				}
				if _, err := execLookPath(parts[0]); err != nil {
					s.log.Warn("ringtone binary missing", "cmd", parts[0], "err", err)
					continue
				}
				sup = child.New(child.Policy{
					Name:        "ringtone",
					BackoffMin:  150 * time.Millisecond,
					BackoffMax:  5 * time.Second,
					ResetAfter:  400 * time.Millisecond,
					Restart:     true,
					StopSignal:  syscall.SIGTERM,
					StopTimeout: 3 * time.Second,
				}, child.ExecRunner{}, s.log)
				sup.Start(parts[0], parts[1:], os.Environ(), "")
				playing = true
			} else {
				stopSup()
				playing = false
			}
		}
	}
}

func execLookPath(name string) (string, error) {
	return exec.LookPath(name)
}

func (s *server) requestRingtone(play bool) {
	if s.ringtoneCh == nil {
		return
	}
	// latest-wins: drain stale value, then send
	select {
	case s.ringtoneCh <- play:
		return
	default:
	}
	select {
	case <-s.ringtoneCh:
	default:
	}
	select {
	case s.ringtoneCh <- play:
	default:
	}
}

func (s *server) startLogind() {
	if !s.cfg.Logind.Enabled {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.logindCancel = cancel
	ev := logind.Events{
		Suspend: func() { s.handleSuspend(s.clk.Now()) },
		Resume:  func() { s.handleResume(s.clk.Now()) },
	}
	var w *logind.Watcher
	if addr := os.Getenv("FOCUSD_DBUS_ADDRESS"); addr != "" {
		w = logind.NewWithConnect(s.log, ev, func(ctx context.Context) (*dbus.Conn, error) {
			return dbus.Connect(addr, dbus.WithContext(ctx))
		})
	} else {
		w = logind.New(s.log, ev)
	}
	go w.Run(ctx)
}

func (s *server) handleSuspend(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.Info("suspend detected", "ts", now)
	effs := s.eng.OnSuspend(now)
	s.applyEffects(context.Background(), effs)
	_ = s.persistDay(context.Background())
}

func (s *server) handleResume(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	slept := now.Sub(s.lastMono)
	if slept < 0 {
		slept = 0
	}
	s.log.Info("resume detected", "ts", now, "slept", slept)
	effs := s.eng.OnResume(now, slept)
	s.applyEffects(context.Background(), effs)
	_ = s.persistDay(context.Background())
	s.lastGapStart = now.Add(-slept)
	s.lastGapEnd = now
	s.lastWall = now.Round(0)
	s.lastMono = now
}

func (s *server) checkGap(now time.Time) {
	wall := now.Round(0)
	mono := now
	wallDelta := wall.Sub(s.lastWall)
	monoDelta := mono.Sub(s.lastMono)
	gap := wallDelta - monoDelta
	s.lastWall = wall
	s.lastMono = mono
	if gap < 60*time.Second {
		return
	}
	gapStart := mono.Add(-gap)
	gapEnd := mono
	// dedupe by interval overlap with 1s jitter
	jitter := time.Second
	if !s.lastGapEnd.IsZero() {
		overlapStart := gapStart
		if s.lastGapStart.After(overlapStart) {
			overlapStart = s.lastGapStart
		}
		overlapEnd := gapEnd
		if s.lastGapEnd.Before(overlapEnd) {
			overlapEnd = s.lastGapEnd
		}
		if overlapEnd.Add(jitter).After(overlapStart) {
			// overlaps
			return
		}
	}
	s.lastGapStart = gapStart
	s.lastGapEnd = gapEnd
	s.log.Warn("wall-clock gap detected", "gap", gap)
	// treat as suspend/resume: suspend at gapStart, resume at gapEnd
	effs := s.eng.OnSuspend(gapStart)
	s.applyEffects(context.Background(), effs)
	effs = s.eng.OnResume(gapEnd, gap)
	s.applyEffects(context.Background(), effs)
	_ = s.persistDay(context.Background())
}
