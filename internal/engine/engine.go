package engine

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"focusd/internal/clock"
	"focusd/internal/config"
)

type Mode string

const (
	ModeNotWorking Mode = "not_working"
	ModeWorking    Mode = "working"
	ModeBreak      Mode = "break"
)

type Action string

const (
	ActionStart        Action = "start"
	ActionNotYet       Action = "not_yet"
	ActionBreak        Action = "break"
	ActionStillWorking Action = "still_working"
	ActionStopped      Action = "stopped"
)

type Source string

const (
	SourceOverlay Source = "overlay"
	SourceCLI     Source = "cli"
)

// Effect is something the daemon should do. The daemon executes them in order.
type Effect interface{ isEffect() }

type EffectLogEvent struct {
	TS      time.Time
	Type    string
	Payload map[string]any
}

func (EffectLogEvent) isEffect() {}

type EffectSaveDay struct{}

func (EffectSaveDay) isEffect() {}

type EffectShowOverlay struct {
	InstanceID string
}

func (EffectShowOverlay) isEffect() {}

type EffectDismissOverlay struct {
	InstanceID string
}

func (EffectDismissOverlay) isEffect() {}

type EffectStartRingtone struct{}

func (EffectStartRingtone) isEffect() {}

type EffectStopRingtone struct{}

func (EffectStopRingtone) isEffect() {}

type EffectStartSession struct {
	Start time.Time
}

func (EffectStartSession) isEffect() {}

type EffectEndSession struct {
	End    time.Time
	Reason string
}

func (EffectEndSession) isEffect() {}

type EffectHeartbeat struct {
	TS time.Time
}

func (EffectHeartbeat) isEffect() {}

type State struct {
	Mode       Mode
	Anchor     time.Time
	FajrNext   time.Time
	Refusals   int
	BreaksLeft int

	WorkedToday    time.Duration
	SuspendedToday time.Duration

	WorkSessionStart *time.Time
	BreakEnd         *time.Time
	BreakReturnMode  Mode // mode to return to after break; spec says overlay returns when break ends

	NextOverlayAt   time.Time
	OverlayActive   bool
	OverlayInstance string
	OverlayShownAt  time.Time

	LastSeenTS   time.Time
	EscapeCount  int
	SuspendedNow bool
}

type Status struct {
	Mode          Mode
	Lost          time.Duration
	Worked        time.Duration
	Suspended     time.Duration
	FajrIn        time.Duration
	Refusals      int
	RefusalsLimit int
	BreaksLeft    int
	BreaksPerDay  int
	EscapeCount   int
	OverlayActive bool
	Asleep        bool
}

type Engine struct {
	cfg  config.Config
	clk  clock.Clock
	st   State
	fajr FajrCalculator
}

func New(cfg config.Config, clk clock.Clock, st State) *Engine {
	return &Engine{cfg: cfg, clk: clk, st: st}
}

func (e *Engine) State() State { return e.st }

func (e *Engine) Status(now time.Time) Status {
	lost := e.LostTime(now)
	fajrIn := e.st.FajrNext.Sub(now)
	if fajrIn < 0 {
		fajrIn = 0
	}
	return Status{
		Mode:          e.st.Mode,
		Lost:          lost,
		Worked:        e.WorkedToday(now),
		Suspended:     e.SuspendedToday(now),
		FajrIn:        fajrIn,
		Refusals:      e.st.Refusals,
		RefusalsLimit: e.cfg.NotYetLimit,
		BreaksLeft:    e.st.BreaksLeft,
		BreaksPerDay:  e.cfg.BreaksPerDay,
		EscapeCount:   e.st.EscapeCount,
		OverlayActive: e.st.OverlayActive,
		Asleep:        e.st.SuspendedNow,
	}
}

func (e *Engine) WorkedToday(now time.Time) time.Duration {
	w := e.st.WorkedToday
	if e.st.Mode == ModeWorking && e.st.WorkSessionStart != nil {
		d := now.Sub(*e.st.WorkSessionStart)
		if d > 0 {
			w += d
		}
	}
	if w < 0 {
		return 0
	}
	return w
}

func (e *Engine) SuspendedToday(now time.Time) time.Duration {
	if e.st.SuspendedToday < 0 {
		return 0
	}
	return e.st.SuspendedToday
}

func (e *Engine) LostTime(now time.Time) time.Duration {
	lost := now.Sub(e.st.Anchor) - e.WorkedToday(now) - e.SuspendedToday(now)
	if lost < 0 {
		return 0
	}
	return lost
}

type FajrCalculator interface {
	NextFajr(now time.Time) time.Time
}

func (e *Engine) SetFajrCalculator(f FajrCalculator) { e.fajr = f }

func (e *Engine) fajrNext(now time.Time) time.Time {
	if e.fajr != nil {
		return e.fajr.NextFajr(now)
	}
	// fallback: use configured HH:MM in local time
	t, err := time.Parse("15:04", e.cfg.FajrFallback)
	if err != nil {
		t, _ = time.Parse("15:04", "04:30")
	}
	y, m, d := now.Date()
	loc := now.Location()
	cand := time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, loc)
	if !cand.After(now) {
		cand = cand.Add(24 * time.Hour)
	}
	return cand
}

func (e *Engine) ensureFajr(now time.Time) {
	if e.st.FajrNext.IsZero() {
		e.st.FajrNext = e.fajrNext(now)
	}
}

func newInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (e *Engine) showOverlay(now time.Time) []Effect {
	id := newInstanceID()
	e.st.OverlayActive = true
	e.st.OverlayInstance = id
	e.st.OverlayShownAt = now
	return []Effect{
		EffectLogEvent{TS: now, Type: "overlay_shown", Payload: map[string]any{"instance_id": id, "mode": string(e.st.Mode)}},
		EffectShowOverlay{InstanceID: id},
		EffectStartRingtone{},
	}
}

func (e *Engine) ForceShowOverlay(now time.Time) []Effect {
	if e.st.OverlayActive {
		return nil
	}
	return e.showOverlay(now)
}

func (e *Engine) dismissOverlay(now time.Time) []Effect {
	if !e.st.OverlayActive {
		return nil
	}
	id := e.st.OverlayInstance
	e.st.OverlayActive = false
	e.st.OverlayInstance = ""
	e.st.OverlayShownAt = time.Time{}
	return []Effect{
		EffectDismissOverlay{InstanceID: id},
		EffectStopRingtone{},
	}
}

func (e *Engine) NextDeadline(now time.Time) (time.Time, bool) {
	e.ensureFajr(now)
	var (
		deadline time.Time
		ok       bool
	)
	set := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if !ok || t.Before(deadline) {
			deadline = t
			ok = true
		}
	}

	// Fajr roll always matters.
	set(e.st.FajrNext)

	switch e.st.Mode {
	case ModeBreak:
		if e.st.BreakEnd != nil {
			set(*e.st.BreakEnd)
		}
	case ModeNotWorking, ModeWorking:
		if !e.st.OverlayActive && !e.st.NextOverlayAt.IsZero() {
			set(e.st.NextOverlayAt)
		}
		if e.st.Mode == ModeWorking && e.cfg.HeartbeatMinutes > 0 && !e.st.LastSeenTS.IsZero() {
			hb := e.st.LastSeenTS.Add(e.cfg.Heartbeat())
			set(hb)
		} else if e.st.Mode == ModeWorking && e.cfg.HeartbeatMinutes > 0 {
			// no heartbeat recorded yet, schedule soon
			set(now.Add(e.cfg.Heartbeat()))
		}
	}
	return deadline, ok
}

func (e *Engine) OnDeadline(now time.Time) []Effect {
	var out []Effect
	e.ensureFajr(now)

	// Roll Fajr if due (handle missed rolls).
	for !e.st.FajrNext.IsZero() && !now.Before(e.st.FajrNext) {
		out = append(out, e.rollFajr(e.st.FajrNext)...)
	}

	switch e.st.Mode {
	case ModeBreak:
		if e.st.BreakEnd != nil && !now.Before(*e.st.BreakEnd) {
			out = append(out, e.endBreak(now)...)
		}
	case ModeNotWorking:
		if !e.st.OverlayActive && !e.st.NextOverlayAt.IsZero() && !now.Before(e.st.NextOverlayAt) {
			out = append(out, e.showOverlay(now)...)
		}
	case ModeWorking:
		if !e.st.OverlayActive && !e.st.NextOverlayAt.IsZero() && !now.Before(e.st.NextOverlayAt) {
			out = append(out, e.showOverlay(now)...)
		}
		out = append(out, e.maybeHeartbeat(now)...)
	}
	return out
}

func (e *Engine) rollFajr(at time.Time) []Effect {
	var out []Effect
	// If working, split session at Fajr instant without interrupting.
	if e.st.Mode == ModeWorking && e.st.WorkSessionStart != nil {
		out = append(out, EffectEndSession{End: at, Reason: "fajr_roll"})
		out = append(out, EffectLogEvent{TS: at, Type: "fajr_roll", Payload: map[string]any{"split": true}})
		// start new session at same instant
		start := at
		e.st.WorkSessionStart = &start
		out = append(out, EffectStartSession{Start: at})
		e.st.WorkedToday = 0
	} else {
		out = append(out, EffectLogEvent{TS: at, Type: "fajr_roll", Payload: map[string]any{"split": false}})
		e.st.WorkedToday = 0
	}
	e.st.Anchor = at
	e.st.Refusals = 0
	e.st.BreaksLeft = e.cfg.BreaksPerDay
	e.st.SuspendedToday = 0
	e.st.FajrNext = e.fajrNext(at)
	out = append(out, EffectSaveDay{})
	return out
}

func (e *Engine) endBreak(now time.Time) []Effect {
	e.st.Mode = ModeNotWorking
	e.st.BreakEnd = nil
	// Overlay returns when break ends.
	e.st.NextOverlayAt = now
	out := []Effect{
		EffectLogEvent{TS: now, Type: "break_end", Payload: map[string]any{}},
		EffectSaveDay{},
	}
	// show immediately
	out = append(out, e.showOverlay(now)...)
	return out
}

func (e *Engine) maybeHeartbeat(now time.Time) []Effect {
	if e.st.Mode != ModeWorking || e.cfg.HeartbeatMinutes <= 0 {
		return nil
	}
	due := e.st.LastSeenTS.IsZero() || !now.Before(e.st.LastSeenTS.Add(e.cfg.Heartbeat()))
	if !due {
		return nil
	}
	e.st.LastSeenTS = now
	return []Effect{EffectHeartbeat{TS: now}}
}

func (e *Engine) validBreakMinutes(m int) bool {
	for _, b := range e.cfg.BreakMinutes {
		if b == m {
			return true
		}
	}
	return false
}

func (e *Engine) HandleAnswer(now time.Time, instanceID string, action Action, breakMinutes int, source Source) []Effect {
	// CLI commands dismiss any open overlay and work even without matching instance.
	isCLI := source == SourceCLI
	if !isCLI {
		if !e.st.OverlayActive || instanceID != e.st.OverlayInstance {
			return []Effect{EffectLogEvent{TS: now, Type: "stale_answer", Payload: map[string]any{"instance_id": instanceID, "action": string(action), "source": string(source)}}}
		}
	}

	var out []Effect
	if e.st.OverlayActive {
		out = append(out, e.dismissOverlay(now)...)
	}

	switch action {
	case ActionStart:
		out = append(out, e.handleStart(now, source)...)
	case ActionNotYet:
		out = append(out, e.handleNotYet(now, source)...)
	case ActionBreak:
		out = append(out, e.handleBreak(now, breakMinutes, source)...)
	case ActionStillWorking:
		out = append(out, e.handleStillWorking(now, source)...)
	case ActionStopped:
		out = append(out, e.handleStopped(now, source)...)
	default:
		out = append(out, EffectLogEvent{TS: now, Type: "stale_answer", Payload: map[string]any{"reason": "unknown_action", "action": string(action)}})
	}
	return out
}

func (e *Engine) handleStart(now time.Time, source Source) []Effect {
	var out []Effect
	switch e.st.Mode {
	case ModeBreak:
		// early exit from break
		e.st.BreakEnd = nil
		e.st.Mode = ModeNotWorking
		out = append(out, EffectLogEvent{TS: now, Type: "break_end", Payload: map[string]any{"early": true, "source": string(source)}})
		// fallthrough to start work
		fallthrough
	case ModeNotWorking:
		e.st.Mode = ModeWorking
		e.st.Refusals = 0
		start := now
		e.st.WorkSessionStart = &start
		e.st.NextOverlayAt = now.Add(e.cfg.Interval())
		e.st.LastSeenTS = now
		out = append(out,
			EffectLogEvent{TS: now, Type: "start", Payload: map[string]any{"source": string(source)}},
			EffectStartSession{Start: now},
			EffectSaveDay{},
			EffectHeartbeat{TS: now},
		)
	case ModeWorking:
		// already working; treat as still working/no-op but log
		out = append(out, EffectLogEvent{TS: now, Type: "start", Payload: map[string]any{"source": string(source), "noop": true}})
	}
	return out
}

func (e *Engine) handleNotYet(now time.Time, source Source) []Effect {
	if e.st.Mode != ModeNotWorking {
		return []Effect{EffectLogEvent{TS: now, Type: "stale_answer", Payload: map[string]any{"reason": "not_yet_wrong_mode", "mode": string(e.st.Mode)}}}
	}
	if e.st.Refusals >= e.cfg.NotYetLimit {
		// defensive: should be hidden
		e.st.NextOverlayAt = now.Add(e.cfg.Interval())
		return []Effect{EffectLogEvent{TS: now, Type: "not_yet", Payload: map[string]any{"source": string(source), "ignored": true}}, EffectSaveDay{}}
	}
	e.st.Refusals++
	e.st.NextOverlayAt = now.Add(e.cfg.Interval())
	return []Effect{
		EffectLogEvent{TS: now, Type: "not_yet", Payload: map[string]any{"source": string(source), "refusals": e.st.Refusals}},
		EffectSaveDay{},
	}
}

func (e *Engine) handleBreak(now time.Time, breakMinutes int, source Source) []Effect {
	if e.st.BreaksLeft <= 0 {
		return []Effect{EffectLogEvent{TS: now, Type: "break", Payload: map[string]any{"source": string(source), "ignored": "budget"}}}
	}
	if !e.validBreakMinutes(breakMinutes) {
		return []Effect{EffectLogEvent{TS: now, Type: "break", Payload: map[string]any{"source": string(source), "ignored": "invalid_minutes", "minutes": breakMinutes}}}
	}
	var out []Effect
	if e.st.Mode == ModeWorking && e.st.WorkSessionStart != nil {
		// end work session before break
		elapsed := now.Sub(*e.st.WorkSessionStart)
		if elapsed > 0 {
			e.st.WorkedToday += elapsed
		}
		out = append(out, EffectEndSession{End: now, Reason: "break"})
		e.st.WorkSessionStart = nil
	}
	e.st.BreaksLeft--
	end := now.Add(time.Duration(breakMinutes) * time.Minute)
	e.st.BreakEnd = &end
	e.st.Mode = ModeBreak
	e.st.NextOverlayAt = time.Time{}
	out = append(out,
		EffectLogEvent{TS: now, Type: "break", Payload: map[string]any{"source": string(source), "minutes": breakMinutes, "breaks_left": e.st.BreaksLeft}},
		EffectSaveDay{},
	)
	return out
}

func (e *Engine) handleStillWorking(now time.Time, source Source) []Effect {
	if e.st.Mode != ModeWorking {
		return []Effect{EffectLogEvent{TS: now, Type: "stale_answer", Payload: map[string]any{"reason": "still_working_wrong_mode", "mode": string(e.st.Mode)}}}
	}
	e.st.NextOverlayAt = now.Add(e.cfg.Interval())
	e.st.LastSeenTS = now
	return []Effect{
		EffectLogEvent{TS: now, Type: "check_in", Payload: map[string]any{"source": string(source)}},
		EffectSaveDay{},
		EffectHeartbeat{TS: now},
	}
}

func (e *Engine) handleStopped(now time.Time, source Source) []Effect {
	if e.st.Mode != ModeWorking {
		// allow stop from cli to be idempotent-ish? but spec says "focusctl stop = Stopped"
		return []Effect{EffectLogEvent{TS: now, Type: "stop", Payload: map[string]any{"source": string(source), "ignored": true, "mode": string(e.st.Mode)}}}
	}
	var out []Effect
	if e.st.WorkSessionStart != nil {
		elapsed := now.Sub(*e.st.WorkSessionStart)
		if elapsed > 0 {
			e.st.WorkedToday += elapsed
		}
		out = append(out, EffectEndSession{End: now, Reason: "stop"})
		e.st.WorkSessionStart = nil
	}
	e.st.Mode = ModeNotWorking
	e.st.NextOverlayAt = now.Add(e.cfg.Interval())
	out = append(out,
		EffectLogEvent{TS: now, Type: "stop", Payload: map[string]any{"source": string(source)}},
		EffectSaveDay{},
	)
	return out
}

func (e *Engine) HandleEscape(now time.Time, instanceID string) []Effect {
	if !e.st.OverlayActive || instanceID != e.st.OverlayInstance {
		return []Effect{EffectLogEvent{TS: now, Type: "stale_answer", Payload: map[string]any{"reason": "escape_stale", "instance_id": instanceID}}}
	}
	out := e.dismissOverlay(now)
	e.st.EscapeCount++
	e.st.NextOverlayAt = now.Add(e.cfg.Interval())
	out = append(out,
		EffectLogEvent{TS: now, Type: "escape", Payload: map[string]any{"instance_id": instanceID}},
		EffectSaveDay{},
	)
	return out
}

func (e *Engine) OnSuspend(now time.Time) []Effect {
	if e.st.SuspendedNow {
		return nil
	}
	e.st.SuspendedNow = true
	var out []Effect
	out = append(out, EffectLogEvent{TS: now, Type: "suspend", Payload: map[string]any{"mode": string(e.st.Mode)}})
	if e.st.Mode == ModeWorking && e.st.WorkSessionStart != nil {
		elapsed := now.Sub(*e.st.WorkSessionStart)
		if elapsed > 0 {
			e.st.WorkedToday += elapsed
		}
		out = append(out, EffectEndSession{End: now, Reason: "suspend"})
		e.st.WorkSessionStart = nil
	}
	if e.st.OverlayActive {
		out = append(out, e.dismissOverlay(now)...)
	}
	out = append(out, EffectSaveDay{})
	return out
}

func (e *Engine) OnResume(now time.Time, slept time.Duration) []Effect {
	if !e.st.SuspendedNow {
		return nil
	}
	e.st.SuspendedNow = false
	var out []Effect
	if slept < 0 {
		slept = 0
	}
	sec := int64(slept.Seconds())
	e.st.SuspendedToday += slept
	out = append(out, EffectLogEvent{TS: now, Type: "resume", Payload: map[string]any{"seconds": sec}})

	// If Fajr passed during suspend, anchor = resume time.
	if !e.st.FajrNext.IsZero() && !now.Before(e.st.FajrNext) {
		// day rolled during sleep; anchor becomes resume time
		e.st.Anchor = now
		e.st.Refusals = 0
		e.st.BreaksLeft = e.cfg.BreaksPerDay
		e.st.WorkedToday = 0
		e.st.SuspendedToday = 0 // this resume is the anchor; excluded
		e.st.FajrNext = e.fajrNext(now)
		out = append(out, EffectLogEvent{TS: now, Type: "fajr_roll", Payload: map[string]any{"during_suspend": true}})
	}

	if e.st.Mode == ModeWorking {
		// restart work session
		start := now
		e.st.WorkSessionStart = &start
		out = append(out, EffectStartSession{Start: now})
		if slept >= e.cfg.ResumeCheckin() {
			// show check-in immediately
			e.st.NextOverlayAt = now
			out = append(out, e.showOverlay(now)...)
		} else {
			// keep existing schedule, but recompute deadlines from wall time
			if e.st.NextOverlayAt.IsZero() || e.st.NextOverlayAt.Before(now) {
				e.st.NextOverlayAt = now.Add(e.cfg.Interval())
			}
		}
		e.st.LastSeenTS = now
		out = append(out, EffectHeartbeat{TS: now})
	} else if e.st.Mode == ModeBreak {
		// if break ended during sleep, end it now
		if e.st.BreakEnd != nil && !now.Before(*e.st.BreakEnd) {
			e.st.BreakEnd = nil
			e.st.Mode = ModeNotWorking
			e.st.NextOverlayAt = now
			out = append(out, EffectLogEvent{TS: now, Type: "break_end", Payload: map[string]any{"during_suspend": true}})
			out = append(out, e.showOverlay(now)...)
		}
	} else { // NOT_WORKING
		// if overlay was due during sleep, show now
		if !e.st.OverlayActive && (e.st.NextOverlayAt.IsZero() || !now.Before(e.st.NextOverlayAt)) {
			e.st.NextOverlayAt = now
			out = append(out, e.showOverlay(now)...)
		}
	}

	out = append(out, EffectSaveDay{})
	return out
}

func (e *Engine) InitFresh(now time.Time, bootID string) {
	e.st = State{
		Mode:          ModeNotWorking,
		Anchor:        now,
		FajrNext:      e.fajrNext(now),
		Refusals:      0,
		BreaksLeft:    e.cfg.BreaksPerDay,
		NextOverlayAt: now.Add(e.cfg.Interval()),
	}
}

func (e *Engine) Restore(st State) {
	e.st = st
}

// OverlayState returns the current overlay state message payload fields.
func (e *Engine) OverlayState(now time.Time) (active bool, instanceID string) {
	return e.st.OverlayActive, e.st.OverlayInstance
}
