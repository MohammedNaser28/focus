package child

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProc struct {
	waitCh chan error
}

func (p *fakeProc) Wait() error { return <-p.waitCh }
func (p *fakeProc) Signal(os.Signal) error {
	select {
	case p.waitCh <- nil:
	default:
	}
	return nil
}
func (p *fakeProc) Kill() error {
	select {
	case p.waitCh <- nil:
	default:
	}
	return nil
}

type fakeRunner struct {
	starts atomic.Int32
}

func (r *fakeRunner) Start(ctx context.Context, name string, args []string, env []string, dir string) (Process, error) {
	r.starts.Add(1)
	ch := make(chan error, 1)
	go func() {
		time.Sleep(5 * time.Millisecond)
		ch <- nil
	}()
	return &fakeProc{waitCh: ch}, nil
}

func TestSupervisorRestart(t *testing.T) {
	r := &fakeRunner{}
	s := New(Policy{Name: "test", BackoffMin: 1 * time.Millisecond, BackoffMax: 2 * time.Millisecond, ResetAfter: time.Hour, Restart: true}, r, nil)
	s.Start("echo", nil, nil, "")
	time.Sleep(100 * time.Millisecond)
	s.Stop()
	if r.starts.Load() < 2 {
		t.Fatalf("expected restarts, got %d", r.starts.Load())
	}
}

func TestSupervisorBackoffOnInstantExit(t *testing.T) {
	r := &fakeRunner{}
	s := New(Policy{Name: "test", BackoffMin: 50 * time.Millisecond, BackoffMax: 200 * time.Millisecond, ResetAfter: time.Hour, Restart: true}, r, nil)
	s.Start("true", nil, nil, "")
	time.Sleep(500 * time.Millisecond)
	s.Stop()
	starts := r.starts.Load()
	// with 50,100,200,200... backoff in 500ms, should be small (<=6)
	if starts > 8 {
		t.Fatalf("too many starts, backoff not working: %d", starts)
	}
	if starts < 2 {
		t.Fatalf("expected some restarts: %d", starts)
	}
}
