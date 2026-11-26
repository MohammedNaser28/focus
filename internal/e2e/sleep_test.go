package e2e_test

import (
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

type fakeLogind struct {
	mu     sync.Mutex
	active int
}

func (f *fakeLogind) Inhibit(what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
	r, w, err := os.Pipe()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	f.mu.Lock()
	f.active++
	f.mu.Unlock()
	go func(rd *os.File) {
		buf := make([]byte, 1)
		_, _ = rd.Read(buf)
		_ = rd.Close()
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}(r)
	dupW, err := syscall.Dup(int(w.Fd()))
	if err != nil {
		_ = r.Close()
		_ = w.Close()
		return 0, dbus.MakeFailedError(err)
	}
	_ = w.Close()
	go func(d int) { time.Sleep(100 * time.Millisecond); _ = syscall.Close(d) }(dupW)
	return dbus.UnixFD(dupW), nil
}
func (f *fakeLogind) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.active }

func startPrivateBus(t *testing.T) (string, func()) {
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
	addr := strings.TrimSpace(string(buf[:n]))
	return addr, func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }
}

func exportFakeLogind(t *testing.T, conn *dbus.Conn, fm *fakeLogind) {
	t.Helper()
	if err := conn.Export(fm, "/org/freedesktop/login1", "org.freedesktop.login1.Manager"); err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestName("org.freedesktop.login1", dbus.NameFlagDoNotQueue)
	if err != nil {
		t.Fatal(err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("name: %v", reply)
	}
}

func TestSleepE2E(t *testing.T) {
	addr, stopBus := startPrivateBus(t)
	defer stopBus()
	fakeConn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer fakeConn.Close()
	fm := &fakeLogind{}
	exportFakeLogind(t, fakeConn, fm)

	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "rt")
	dataDir := filepath.Join(tmp, "data")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{runtimeDir, dataDir, home} {
		_ = os.MkdirAll(d, 0o755)
	}
	cfgDir := filepath.Join(home, ".config", "focusd")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfg := `t_minutes = 25
heartbeat_minutes = 1
[ringtone]
enabled = false
[overlay]
command = ""
[logind]
enabled = true
`
	_ = os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o644)
	env := append(os.Environ(),
		"XDG_RUNTIME_DIR="+runtimeDir,
		"XDG_DATA_HOME="+dataDir,
		"HOME="+home,
		"FOCUSD_DBUS_ADDRESS="+addr,
	)
	binDir := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(binDir, 0o755)
	focusd := buildBin(t, binDir, "./cmd/focusd", "focusd")
	sock := filepath.Join(runtimeDir, "focusd.sock")

	cmd := startDaemon(t, focusd, env)
	if err := waitSock(sock); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}

	// wait for inhibitor taken
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fm.count() >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.count() < 1 {
		_ = cmd.Process.Kill()
		t.Fatal("inhibitor not taken")
	}

	// suspend
	if err := fakeConn.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", true); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fm.count() == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.count() != 0 {
		t.Fatalf("inhibitor not released on suspend: %d", fm.count())
	}

	// duplicate edge should not double-suspend
	if err := fakeConn.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	// wait a bit so asleep time accumulates
	time.Sleep(1200 * time.Millisecond)

	// resume
	if err := fakeConn.Emit("/org/freedesktop/login1", "org.freedesktop.login1.Manager.PrepareForSleep", false); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fm.count() >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.count() < 1 {
		t.Fatalf("inhibitor not re-taken on resume: %d", fm.count())
	}

	st, err := ctl(sock, "status")
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	susp, _ := st["suspended_seconds"].(float64)
	if susp < 1 {
		t.Fatalf("suspended_seconds=%v want >=1", susp)
	}

	// SIGKILL daemon - lock should be released by OS
	pid := cmd.Process.Pid
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()
	_, err = os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err == nil {
		t.Fatal("proc still exists after SIGKILL")
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if fm.count() == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fm.count() != 0 {
		t.Fatalf("inhibitor not released after SIGKILL: %d", fm.count())
	}

	// restart keeps asleep total
	cmd2 := startDaemon(t, focusd, env)
	if err := waitSock(sock); err != nil {
		_ = cmd2.Process.Kill()
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	st2, err := ctl(sock, "status")
	if err != nil {
		_ = cmd2.Process.Kill()
		t.Fatal(err)
	}
	susp2, _ := st2["suspended_seconds"].(float64)
	if susp2 < susp {
		t.Fatalf("asleep total lost across restart: before=%v after=%v", susp, susp2)
	}
	_ = cmd2.Process.Signal(syscall.SIGTERM)
	_, _ = cmd2.Process.Wait()
}
