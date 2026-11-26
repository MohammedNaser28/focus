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
