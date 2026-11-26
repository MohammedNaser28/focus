package child

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Process interface {
	Wait() error
	Signal(os.Signal) error
	Kill() error
}

type Runner interface {
	Start(ctx context.Context, name string, args []string, env []string, dir string) (Process, error)
}

type ExecRunner struct{}

type execProc struct{ cmd *exec.Cmd }

func (p *execProc) Wait() error              { return p.cmd.Wait() }
func (p *execProc) Signal(s os.Signal) error { return p.cmd.Process.Signal(s) }
func (p *execProc) Kill() error              { return p.cmd.Process.Kill() }

func (ExecRunner) Start(ctx context.Context, name string, args []string, env []string, dir string) (Process, error) {
	cmd := exec.CommandContext(context.Background(), name, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProc{cmd: cmd}, nil
}

type Policy struct {
	Name        string
	BackoffMin  time.Duration
	BackoffMax  time.Duration
	ResetAfter  time.Duration
	PreKill     []string // command to run before start
	Restart     bool     // restart on exit
	StopSignal  os.Signal
	StopTimeout time.Duration
}

type Supervisor struct {
	policy Policy
	runner Runner
	log    *slog.Logger

	mu      sync.Mutex
	cmdName string
	cmdArgs []string
	env     []string
	dir     string
	wantRun bool
	proc    Process
	cancel  context.CancelFunc
	done    chan struct{}
}

func New(policy Policy, runner Runner, log *slog.Logger) *Supervisor {
	if runner == nil {
		runner = ExecRunner{}
	}
	if log == nil {
		log = slog.Default()
	}
	if policy.StopSignal == nil {
		policy.StopSignal = syscall.SIGTERM
	}
	if policy.StopTimeout == 0 {
		policy.StopTimeout = 3 * time.Second
	}
	return &Supervisor{policy: policy, runner: runner, log: log}
}

func (s *Supervisor) Start(name string, args []string, env []string, dir string) {
	s.mu.Lock()
	if s.wantRun {
		s.mu.Unlock()
		return
	}
	s.cmdName, s.cmdArgs, s.env, s.dir = name, append([]string(nil), args...), append([]string(nil), env...), dir
	s.wantRun = true
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	s.mu.Unlock()
	go s.run(ctx)
}

func (s *Supervisor) run(ctx context.Context) {
	defer close(s.done)
	backoff := s.policy.BackoffMin
	for {
		s.mu.Lock()
		want := s.wantRun
		name, args, env, dir := s.cmdName, append([]string(nil), s.cmdArgs...), append([]string(nil), s.env...), s.dir
		s.mu.Unlock()
		if !want {
			return
		}

		s.preKill()
		start := time.Now()
		proc, err := s.runner.Start(ctx, name, args, env, dir)
		if err != nil {
			s.log.Warn("child start failed", "name", s.policy.Name, "err", err)
			if !s.sleep(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff, s.policy.BackoffMax)
			continue
		}
		s.mu.Lock()
		s.proc = proc
		s.mu.Unlock()

		waitCh := make(chan error, 1)
		go func() { waitCh <- proc.Wait() }()
		var waitErr error
		select {
		case waitErr = <-waitCh:
		case <-ctx.Done():
			_ = proc.Signal(s.policy.StopSignal)
			select {
			case <-waitCh:
			case <-time.After(s.policy.StopTimeout):
				_ = proc.Kill()
				<-waitCh
			}
			s.mu.Lock()
			s.proc = nil
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		s.proc = nil
		want = s.wantRun
		s.mu.Unlock()
		if !want {
			return
		}
		if time.Since(start) >= s.policy.ResetAfter {
			backoff = s.policy.BackoffMin
		} else {
			backoff = nextBackoff(backoff, s.policy.BackoffMax)
		}
		s.log.Warn("child exited", "name", s.policy.Name, "err", waitErr, "backoff", backoff)
		if !s.policy.Restart {
			return
		}
		if !s.sleep(ctx, backoff) {
			return
		}
	}
}

func (s *Supervisor) preKill() {
	if len(s.policy.PreKill) == 0 {
		return
	}
	name := s.policy.PreKill[0]
	args := s.policy.PreKill[1:]
	cmd := exec.Command(name, args...)
	_ = cmd.Run()
	// wait for targeted qs -p processes to exit
	target := ""
	for i, a := range args {
		if a == "-p" && i+1 < len(args) {
			target = args[i+1]
			break
		}
	}
	if target == "" {
		return
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !hasQsPath(target) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func hasQsPath(path string) bool {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(cmdline), "\x00")
		hasQs, hasPath := false, false
		for i, a := range args {
			if strings.Contains(a, "qs") {
				hasQs = true
			}
			if a == "-p" && i+1 < len(args) && args[i+1] == path {
				hasPath = true
			}
		}
		if hasQs && hasPath {
			return true
		}
	}
	return false
}

func (s *Supervisor) Stop() {
	s.mu.Lock()
	if !s.wantRun {
		s.mu.Unlock()
		return
	}
	s.wantRun = false
	cancel := s.cancel
	proc := s.proc
	done := s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		_ = proc.Signal(s.policy.StopSignal)
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(s.policy.StopTimeout + 500*time.Millisecond):
			if proc != nil {
				_ = proc.Kill()
			}
			<-done
		}
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	if cur <= 0 {
		cur = time.Second
	}
	n := cur * 2
	if n > max {
		return max
	}
	return n
}

func (s *Supervisor) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
