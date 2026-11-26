package logind

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeManager struct {
	mu     sync.Mutex
	active int
	closed chan struct{}
}

func (f *fakeManager) Inhibit(what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	r, w, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	f.mu.Lock()
	f.active++
	ch := f.closed
	f.mu.Unlock()
	// monitor r: EOF when all write ends (including the one sent to caller) are closed
	go func(rd *os.File) {
		buf := make([]byte, 1)
		_, _ = rd.Read(buf)
		_ = rd.Close()
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}(r)
	dupW, err := syscall.Dup(int(w.Fd()))
	if err != nil {
		_ = r.Close()
		_ = w.Close()
		return 0, dbus.MakeFailedError(err)
	}
	_ = w.Close() // close original write end now; dupW still open for dbus send
	go func(d int) {
		time.Sleep(100 * time.Millisecond)
		_ = syscall.Close(d)
	}(dupW)
	return dbus.UnixFD(dupW), nil
}

func (f *fakeManager) inhibitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func startPrivateBus(t *testing.T) (addr string, cleanup func()) {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("dbus-daemon", "--session", "--print-address=1", "--nofork", "--address=unix:path="+filepath.Join(dir, "bus"))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := out.Read(buf)
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	addr = strings.TrimSpace(string(buf[:n]))
	cleanup = func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }
	return
}

func exportFakeManager(t *testing.T, conn *dbus.Conn, fm *fakeManager) {
	t.Helper()
	if err := conn.Export(fm, "/org/freedesktop/login1", "org.freedesktop.login1.Manager"); err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestName("org.freedesktop.login1", dbus.NameFlagDoNotQueue)
	if err != nil {
		t.Fatal(err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("name reply: %v", reply)
	}
}

func TestLogindInhibitAndSignals(t *testing.T) {
	addr, stopBus := startPrivateBus(t)
	defer stopBus()

	// fake manager connection
	fakeConn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer fakeConn.Close()
	fm := &fakeManager{closed: make(chan struct{}, 10)}
	exportFakeManager(t, fakeConn, fm)

	var mu sync.Mutex
	suspends := 0
	resumes := 0
	suspendDone := make(chan struct{}, 10)
	resumeDone := make(chan struct{}, 10)

	w := NewWithConnect(nil, Events{
		Suspend: func() { mu.Lock(); suspends++; mu.Unlock(); suspendDone <- struct{}{} },
		Resume:  func() { mu.Lock(); resumes++; mu.Unlock(); resumeDone <- struct{}{} },
	}, func(ctx context.Context) (*dbus.Conn, error) {
		return dbus.Connect(addr, dbus.WithContext(ctx))
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	// wait for inhibitor
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fm.inhibitCount() >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.inhibitCount() < 1 {
		t.Fatal("inhibitor not taken")
	}

	// emit PrepareForSleep true
	if err := fakeConn.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-suspendDone:
	case <-time.After(3 * time.Second):
		t.Fatal("suspend not received")
	}
	// lock should be released before suspend answered? callback ran; watcher releases after callback
	for i := 0; i < 30; i++ {
		if fm.inhibitCount() == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if fm.inhibitCount() != 0 {
		t.Fatalf("inhibit count after suspend=%d want 0", fm.inhibitCount())
	}

	// resume
	if err := fakeConn.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resumeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("resume not received")
	}
	time.Sleep(200 * time.Millisecond)
	if fm.inhibitCount() < 1 {
		t.Fatalf("inhibit not re-taken: %d", fm.inhibitCount())
	}
}

func TestHelperLogindHold(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_LOGIND") != "1" {
		return
	}
	addr := os.Getenv("DBUS_ADDR")
	w := NewWithConnect(nil, Events{}, func(ctx context.Context) (*dbus.Conn, error) {
		return dbus.Connect(addr, dbus.WithContext(ctx))
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	// wait for inhibit
	for i := 0; i < 100; i++ {
		w.mu.Lock()
		held := w.inhibit != nil
		w.mu.Unlock()
		if held {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintln(os.Stdout, "ready")
	select {}
}

func TestSigkillReleasesInhibitor(t *testing.T) {
	addr, stopBus := startPrivateBus(t)
	defer stopBus()
	fakeConn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer fakeConn.Close()
	fm := &fakeManager{closed: make(chan struct{}, 10)}
	exportFakeManager(t, fakeConn, fm)

	cmd := exec.Command(os.Args[0], "-test.run=TestHelperLogindHold$", "-test.v")
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_LOGIND=1", "DBUS_ADDR="+addr)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	sc := bufio.NewScanner(stdout)
	ready := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), "ready") {
			ready = true
			break
		}
	}
	if !ready {
		_ = cmd.Process.Kill()
		t.Fatal("helper not ready")
	}

	// wait for inhibitor to be registered
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fm.inhibitCount() >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.inhibitCount() < 1 {
		_ = cmd.Process.Kill()
		t.Fatal("no inhibitor")
	}

	pid := cmd.Process.Pid
	fds, _ := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	t.Logf("pid=%d fds=%d", pid, len(fds))

	// SIGKILL
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()

	// read /proc/<pid>/fd - process gone, fd released
	_, err = os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err == nil {
		t.Fatal("proc still exists")
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fm.inhibitCount() == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.inhibitCount() != 0 {
		t.Fatalf("inhibitor not released after SIGKILL: %d", fm.inhibitCount())
	}
}
