package engine

import (
	"testing"
	"time"

	"focusd/internal/clock"
	"focusd/internal/config"
)

type fakeFajr struct{ next time.Time }

func (f fakeFajr) NextFajr(now time.Time) time.Time {
	if f.next.After(now) {
		return f.next
	}
	// return next day same clock time
	return f.next.Add(24 * time.Hour)
}

func testCfg() config.Config {
	cfg := config.Default()
	cfg.TMinutes = 25
	cfg.NotYetLimit = 4
	cfg.BreaksPerDay = 3
	cfg.BreakMinutes = []int{10, 20, 30}
	cfg.HeartbeatMinutes = 5
	cfg.ResumeCheckinMinutes = 2
	return cfg
}

func newTestEngine(t *testing.T, now time.Time) *Engine {
	t.Helper()
	cfg := testCfg()
	clk := clock.NewFake(now)
	e := New(cfg, clk, State{})
	e.SetFajrCalculator(fakeFajr{next: now.Add(6 * time.Hour)})
	e.InitFresh(now, "boot-test")
	return e
}

func hasEffect[T Effect](effects []Effect) bool {
	for _, e := range effects {
		if _, ok := e.(T); ok {
			return true
		}
	}
	return false
}

func TestRefusalLimit(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	e := newTestEngine(t, now)
	// advance to first overlay
	now = now.Add(25 * time.Minute)
	effects := e.OnDeadline(now)
	if !e.st.OverlayActive {
		t.Fatalf("expected overlay active")
	}
	_ = effects

	for i := 1; i <= 4; i++ {
		if !e.st.OverlayActive {
			// trigger overlay
			now = e.st.NextOverlayAt
			e.OnDeadline(now)
		}
		effs := e.HandleAnswer(now, e.st.OverlayInstance, ActionNotYet, 0, SourceOverlay)
		if !hasEffect[EffectDismissOverlay](effs) {
			t.Fatalf("not_yet %d should dismiss", i)
		}
		if e.st.Refusals != i {
			t.Fatalf("refusals=%d want %d", e.st.Refusals, i)
		}
		// next overlay scheduled
		if e.st.NextOverlayAt.IsZero() {
			t.Fatalf("next overlay not scheduled after not_yet %d", i)
		}
	}

	// At limit, answer should be ignored defensively
	now = e.st.NextOverlayAt
	e.OnDeadline(now)
	effs := e.HandleAnswer(now, e.st.OverlayInstance, ActionNotYet, 0, SourceOverlay)
	if e.st.Refusals != 4 {
		t.Fatalf("refusals changed past limit: %d", e.st.Refusals)
	}
	_ = effs
	if e.st.BreaksLeft != 3 {
		t.Fatalf("breaks_left changed: %d", e.st.BreaksLeft)
	}
}

func TestLostTimeMath(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	e := newTestEngine(t, now)

	// 10 min pass in NOT_WORKING -> lost grows
	t1 := now.Add(10 * time.Minute)
	if got := e.LostTime(t1); got != 10*time.Minute {
		t.Fatalf("lost=%v want 10m", got)
	}

	// overlay at 25m, start working
	t2 := now.Add(25 * time.Minute)
	e.OnDeadline(t2)
	if !e.st.OverlayActive {
		t.Fatalf("overlay should be active at t2")
	}
	e.HandleAnswer(t2, e.st.OverlayInstance, ActionStart, 0, SourceOverlay)
	if e.st.Mode != ModeWorking {
		t.Fatalf("mode=%s want working", e.st.Mode)
	}

	// work 20 min -> lost should stand still at 25m
	t3 := t2.Add(20 * time.Minute)
	if got := e.LostTime(t3); got != 25*time.Minute {
		t.Fatalf("lost while working=%v want 25m", got)
	}
	if got := e.WorkedToday(t3); got != 20*time.Minute {
		t.Fatalf("worked=%v want 20m", got)
	}

	// stop via CLI
	e.HandleAnswer(t3, "", ActionStopped, 0, SourceCLI)
	if e.st.Mode != ModeNotWorking {
		t.Fatalf("mode=%s want not_working", e.st.Mode)
	}

	// 5 more minutes pass -> lost grows by 5m
	t4 := t3.Add(5 * time.Minute)
	if got := e.LostTime(t4); got != 30*time.Minute {
		t.Fatalf("lost after stop=%v want 30m", got)
	}
}

func TestBreakBudget(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	e := newTestEngine(t, now)

	// show overlay
	now = now.Add(25 * time.Minute)
	e.OnDeadline(now)

	// take 3 breaks
	for i := 0; i < 3; i++ {
		if !e.st.OverlayActive {
			now = e.st.NextOverlayAt
			e.OnDeadline(now)
		}
		breakMin := 10
		e.HandleAnswer(now, e.st.OverlayInstance, ActionBreak, breakMin, SourceOverlay)
		if e.st.Mode != ModeBreak {
			t.Fatalf("expected break mode")
		}
		if e.st.BreaksLeft != 2-i {
			t.Fatalf("breaks_left=%d want %d", e.st.BreaksLeft, 2-i)
		}
		// break ends
		now = e.st.BreakEnd.Add(time.Second)
		e.OnDeadline(now)
		if e.st.Mode != ModeNotWorking {
			t.Fatalf("expected not_working after break end")
		}
		if !e.st.OverlayActive {
			t.Fatalf("overlay should return when break ends")
		}
		// dismiss via start to reset schedule cleanly? no, just not_yet or start not needed; we have overlay
		e.HandleAnswer(now, e.st.OverlayInstance, ActionNotYet, 0, SourceOverlay)
	}

	if e.st.BreaksLeft != 0 {
		t.Fatalf("breaks_left=%d want 0", e.st.BreaksLeft)
	}
	// next overlay, break should be rejected
	now = e.st.NextOverlayAt
	e.OnDeadline(now)
	effs := e.HandleAnswer(now, e.st.OverlayInstance, ActionBreak, 10, SourceOverlay)
	if e.st.Mode == ModeBreak {
		t.Fatalf("break should not start when budget used up")
	}
	_ = effs
}

func TestBreakNoRefusalReset(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	e := newTestEngine(t, now)
	now = now.Add(25 * time.Minute)
	e.OnDeadline(now)
	// two not-yets
	e.HandleAnswer(now, e.st.OverlayInstance, ActionNotYet, 0, SourceOverlay)
	now = e.st.NextOverlayAt
	e.OnDeadline(now)
	e.HandleAnswer(now, e.st.OverlayInstance, ActionNotYet, 0, SourceOverlay)
	if e.st.Refusals != 2 {
		t.Fatalf("refusals=%d want 2", e.st.Refusals)
	}
	// take break
	now = e.st.NextOverlayAt
	e.OnDeadline(now)
	e.HandleAnswer(now, e.st.OverlayInstance, ActionBreak, 10, SourceOverlay)
	if e.st.Refusals != 2 {
		t.Fatalf("break should not reset refusals: %d", e.st.Refusals)
	}
}

func TestSuspendSplit(t *testing.T) {
	now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	e := newTestEngine(t, now)
	// start working
	now = now.Add(25 * time.Minute)
	e.OnDeadline(now)
	e.HandleAnswer(now, e.st.OverlayInstance, ActionStart, 0, SourceOverlay)

	// work 10 min, then suspend
	suspendAt := now.Add(10 * time.Minute)
	effs := e.OnSuspend(suspendAt)
	if e.st.WorkSessionStart != nil {
		t.Fatalf("work session should be ended on suspend")
	}
	if !hasEffect[EffectEndSession](effs) {
		t.Fatalf("suspend should end session")
	}
	// worked so far 10m
	if got := e.WorkedToday(suspendAt); got != 10*time.Minute {
		t.Fatalf("worked=%v want 10m", got)
	}

	// resume after 5 min (longer than resume_checkin_minutes=2)
	resumeAt := suspendAt.Add(5 * time.Minute)
	effs = e.OnResume(resumeAt, 5*time.Minute)
	if e.st.Mode != ModeWorking {
		t.Fatalf("should resume into working")
	}
	if e.st.WorkSessionStart == nil {
		t.Fatalf("work session should restart on resume")
	}
	if !hasEffect[EffectShowOverlay](effs) {
		t.Fatalf("long resume should show check-in immediately")
	}
	if got := e.SuspendedToday(resumeAt); got != 5*time.Minute {
		t.Fatalf("suspended=%v want 5m", got)
	}
	// lost time: 25m (before start) + 0 (10m work) + 5m suspend = 30m? wait compute
	// anchor 8:00, resumeAt 8:40. workedToday is 10m (before suspend) + 0 (just resumed). suspended 5m. lost = 40m - 10m - 5m = 25m.
	if got := e.LostTime(resumeAt); got != 25*time.Minute {
		t.Fatalf("lost=%v want 25m", got)
	}
}

func TestFajrSplit(t *testing.T) {
	now := time.Date(2026, 11, 26, 3, 0, 0, 0, time.UTC)
	cfg := testCfg()
	clk := clock.NewFake(now)
	e := New(cfg, clk, State{})
	fajr := time.Date(2026, 11, 26, 4, 0, 0, 0, time.UTC)
	e.SetFajrCalculator(fakeFajr{next: fajr})
	e.InitFresh(now, "boot1")

	// start working at 3:25
	t1 := now.Add(25 * time.Minute)
	e.OnDeadline(t1)
	e.HandleAnswer(t1, e.st.OverlayInstance, ActionStart, 0, SourceOverlay)
	e.st.Refusals = 2
	e.st.BreaksLeft = 1

	// Fajr at 4:00 while working
	t2 := fajr
	effs := e.OnDeadline(t2)
	if e.st.Refusals != 0 {
		t.Fatalf("refusals should reset on fajr: %d", e.st.Refusals)
	}
	if e.st.BreaksLeft != cfg.BreaksPerDay {
		t.Fatalf("breaks_left should reset: %d", e.st.BreaksLeft)
	}
	if !e.st.Anchor.Equal(fajr) {
		t.Fatalf("anchor=%v want %v", e.st.Anchor, fajr)
	}
	if e.st.Mode != ModeWorking {
		t.Fatalf("should still be working after fajr split")
	}
	if e.st.WorkSessionStart == nil || !e.st.WorkSessionStart.Equal(fajr) {
		t.Fatalf("work session should restart at fajr")
	}
	// should have end and start session effects
	endCount, startCount := 0, 0
	for _, ef := range effs {
		if _, ok := ef.(EffectEndSession); ok {
			endCount++
		}
		if _, ok := ef.(EffectStartSession); ok {
			startCount++
		}
	}
	if endCount == 0 || startCount == 0 {
		t.Fatalf("expected session split effects, end=%d start=%d", endCount, startCount)
	}
	// worked today should be 0 at fajr (new day)
	if got := e.WorkedToday(t2); got != 0 {
		t.Fatalf("worked=%v want 0 at fajr", got)
	}
}
