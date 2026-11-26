package logind

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

type Events struct {
	Suspend func()
	Resume  func()
}

type Watcher struct {
	log     *slog.Logger
	events  Events
	connect func(context.Context) (*dbus.Conn, error)

	mu      sync.Mutex
	conn    *dbus.Conn
	inhibit *os.File
}

func New(log *slog.Logger, ev Events) *Watcher {
	if log == nil {
		log = slog.Default()
	}
	return &Watcher{log: log, events: ev, connect: func(ctx context.Context) (*dbus.Conn, error) {
		return dbus.ConnectSystemBus(dbus.WithContext(ctx))
	}}
}

func NewWithConnect(log *slog.Logger, ev Events, connect func(context.Context) (*dbus.Conn, error)) *Watcher {
	w := New(log, ev)
	if connect != nil {
		w.connect = connect
	}
	return w
}

func (w *Watcher) Run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := w.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.log.Warn("logind watcher error", "err", err)
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff *= 2
		if backoff > 60*time.Second {
			backoff = 60 * time.Second
		}
	}
}

func (w *Watcher) runOnce(ctx context.Context) error {
	conn, err := w.connect(ctx)
	if err != nil {
		return fmt.Errorf("connect bus: %w", err)
	}
	defer conn.Close()
	w.mu.Lock()
	w.conn = conn
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.conn = nil
		w.releaseInhibitLocked()
		w.mu.Unlock()
	}()

	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath("/org/freedesktop/login1"),
		dbus.WithMatchInterface("org.freedesktop.login1.Manager"),
		dbus.WithMatchMember("PrepareForSleep"),
	); err != nil {
		return fmt.Errorf("add match: %w", err)
	}

	if err := w.takeInhibit(ctx); err != nil {
		w.log.Warn("take inhibitor failed", "err", err)
	}

	ch := make(chan *dbus.Signal, 8)
	conn.Signal(ch)
	defer conn.RemoveSignal(ch)

	for {
		select {
		case <-ctx.Done():
			return nil
		case sig, ok := <-ch:
			if !ok {
				return fmt.Errorf("signal channel closed")
			}
			if sig == nil || sig.Name != "org.freedesktop.login1.Manager.PrepareForSleep" {
				continue
			}
			if len(sig.Body) < 1 {
				continue
			}
			start, ok := sig.Body[0].(bool)
			if !ok {
				continue
			}
			if start {
				if w.events.Suspend != nil {
					w.events.Suspend()
				}
				w.releaseInhibit()
			} else {
				if err := w.takeInhibit(ctx); err != nil {
					w.log.Warn("re-take inhibitor failed", "err", err)
				}
				if w.events.Resume != nil {
					w.events.Resume()
				}
			}
		}
	}
}

func (w *Watcher) takeInhibit(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.inhibit != nil {
		return nil
	}
	conn := w.conn
	if conn == nil {
		return fmt.Errorf("no bus")
	}
	obj := conn.Object("org.freedesktop.login1", "/org/freedesktop/login1")
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var fd dbus.UnixFD
	call := obj.CallWithContext(callCtx, "org.freedesktop.login1.Manager.Inhibit", 0,
		"sleep", "focusd", "persist suspend instant", "delay")
	if call.Err != nil {
		return call.Err
	}
	if err := call.Store(&fd); err != nil {
		return err
	}
	// dup fd so we own it
	nfd, err := syscall.Dup(int(fd))
	_ = syscall.Close(int(fd))
	if err != nil {
		return err
	}
	w.inhibit = os.NewFile(uintptr(nfd), "logind-inhibit")
	return nil
}

func (w *Watcher) releaseInhibit() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.releaseInhibitLocked()
}

func (w *Watcher) releaseInhibitLocked() {
	if w.inhibit != nil {
		_ = w.inhibit.Close()
		w.inhibit = nil
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
