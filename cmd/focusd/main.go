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
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"focusd/internal/clock"
	"focusd/internal/config"
	"focusd/internal/engine"
	"focusd/internal/protocol"
	"focusd/internal/store"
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
	// Fajr calculator wired in milestone 4; fallback used for now.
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

	logger.Info("focusd started", "sock", sockPath, "boot_id", bootID, "mode", srv.eng.State().Mode)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	go srv.acceptLoop(ln)

	if err := srv.loop(sigCh); err != nil {
		return err
	}
	logger.Info("focusd stopped")
	return nil
}

func readBootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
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
		s.eng.InitFresh(now, s.bootID)
		if err := s.persistDay(ctx); err != nil {
			return err
		}
		_ = s.st.InsertEvent(ctx, now, "init", map[string]any{"boot_id": s.bootID})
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
			// milestone 3
		case engine.EffectStopRingtone:
			// milestone 3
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
		var wait time.Duration
		if !ok {
			wait = time.Hour
		} else {
			wait = next.Sub(s.clk.Now())
			if wait < 0 {
				wait = 0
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
			effs := s.eng.OnDeadline(now)
			s.applyEffects(ctx, effs)
			s.mu.Unlock()
		}
	}
}
