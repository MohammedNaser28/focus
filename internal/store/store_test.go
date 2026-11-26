package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSaveDayDoesNotWriteLastSeen(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	boot := "boot1"
	if err := s.SaveDay(ctx, Day{BootID: boot, AnchorTS: 100, FajrNextTS: 200, Refusals: 1, BreaksLeft: 2, Mode: "not_working", LastSeenTS: 999}); err != nil {
		t.Fatalf("save: %v", err)
	}
	// LastSeenTS should be 0 (default) because SaveDay must not write it
	d, ok, err := s.GetDay(ctx, boot)
	if err != nil || !ok {
		t.Fatalf("get: %v ok=%v", err, ok)
	}
	if d.LastSeenTS != 0 {
		t.Fatalf("last_seen_ts=%d want 0", d.LastSeenTS)
	}
	if err := s.UpdateHeartbeat(ctx, boot, 500); err != nil {
		t.Fatalf("hb: %v", err)
	}
	// SaveDay again should not clobber last_seen_ts
	if err := s.SaveDay(ctx, Day{BootID: boot, AnchorTS: 100, FajrNextTS: 200, Refusals: 2, BreaksLeft: 1, Mode: "working", LastSeenTS: 1}); err != nil {
		t.Fatalf("save2: %v", err)
	}
	d, _, _ = s.GetDay(ctx, boot)
	if d.LastSeenTS != 500 {
		t.Fatalf("last_seen_ts=%d want 500", d.LastSeenTS)
	}
	if d.Refusals != 2 {
		t.Fatalf("refusals=%d want 2", d.Refusals)
	}
}

func TestHeartbeatForwardOnly(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	boot := "boot1"
	if err := s.SaveDay(ctx, Day{BootID: boot, AnchorTS: 100, FajrNextTS: 200, Mode: "working"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := s.UpdateHeartbeat(ctx, boot, 500); err != nil {
		t.Fatalf("hb: %v", err)
	}
	if err := s.UpdateHeartbeat(ctx, boot, 400); err != nil {
		t.Fatalf("hb back: %v", err)
	}
	d, _, _ := s.GetDay(ctx, boot)
	if d.LastSeenTS != 500 {
		t.Fatalf("last_seen_ts=%d want 500", d.LastSeenTS)
	}
}

func TestRestartRecovery(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	// simulate a working session that was never closed
	start := now.Add(-30 * time.Minute)
	id, err := s.StartSession(ctx, start)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = id
	// last event at -10 min, last_seen at -5 min
	lastEvent := now.Add(-10 * time.Minute).Unix()
	if err := s.InsertEvent(ctx, time.Unix(lastEvent, 0), "check_in", map[string]any{}); err != nil {
		t.Fatalf("event: %v", err)
	}
	boot := "boot1"
	if err := s.SaveDay(ctx, Day{BootID: boot, AnchorTS: now.Add(-2 * time.Hour).Unix(), FajrNextTS: now.Add(2 * time.Hour).Unix(), Mode: "working"}); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := s.UpdateHeartbeat(ctx, boot, now.Add(-5*time.Minute).Unix()); err != nil {
		t.Fatalf("hb: %v", err)
	}

	d, _, _ := s.GetDay(ctx, boot)
	lastEv, hasEv, err := s.LastEventTS(ctx)
	if err != nil {
		t.Fatalf("last event: %v", err)
	}
	if err := s.CloseDanglingSessions(ctx, now, lastEv, hasEv, d.LastSeenTS); err != nil {
		t.Fatalf("close dangling: %v", err)
	}

	sessions, err := s.SessionsSince(ctx, now.Add(-3*time.Hour).Unix())
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].EndTS == nil {
		t.Fatalf("expected 1 closed session: %+v", sessions)
	}
	// should close at max(lastEvent, lastSeen)= -5min
	wantEnd := now.Add(-5 * time.Minute).Unix()
	if *sessions[0].EndTS != wantEnd {
		t.Fatalf("end=%d want %d", *sessions[0].EndTS, wantEnd)
	}
}

func TestSuspendedSecondsSince(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	anchor := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC).Unix()
	if err := s.InsertEvent(ctx, time.Unix(anchor, 0), "resume", map[string]any{"seconds": 100}); err != nil {
		t.Fatalf("ev: %v", err)
	}
	if err := s.InsertEvent(ctx, time.Unix(anchor+3600, 0), "resume", map[string]any{"seconds": 50}); err != nil {
		t.Fatalf("ev: %v", err)
	}
	sec, err := s.SuspendedSecondsSince(ctx, anchor)
	if err != nil {
		t.Fatalf("suspended: %v", err)
	}
	if sec != 50 {
		t.Fatalf("sec=%d want 50 (exclude anchor)", sec)
	}
}
