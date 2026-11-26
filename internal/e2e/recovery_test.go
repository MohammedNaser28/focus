package e2e_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"focusd/internal/protocol"
	"focusd/internal/store"
)

func buildBin(t *testing.T, dir, pkg, name string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = projectRoot(t)
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, b)
	}
	return out
}

func projectRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// internal/e2e -> project root
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func startDaemon(t *testing.T, bin string, env []string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	return cmd
}

func waitSock(sock string) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.Dial("unix", sock)
		if err == nil {
			c.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("socket not ready: %s", sock)
}

func ctl(sock string, command string) (map[string]any, error) {
	c, err := net.Dial("unix", sock)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	b, _ := json.Marshal(protocol.CtlRequest{V: 1, Type: "ctl", Command: command})
	b = append(b, '\n')
	if _, err := c.Write(b); err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			continue
		}
		t, _ := m["type"].(string)
		if t == "status" || t == "ok" || t == "error" {
			return m, nil
		}
	}
	return nil, fmt.Errorf("no response")
}

func TestCrashRecoveryHeartbeatBound(t *testing.T) {
	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "rt")
	dataDir := filepath.Join(tmp, "data")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{runtimeDir, dataDir, home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// config with short heartbeat
	cfgDir := filepath.Join(home, ".config", "focusd")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `t_minutes = 25
heartbeat_minutes = 1
[ringtone]
enabled = false
[overlay]
command = ""
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"XDG_RUNTIME_DIR="+runtimeDir,
		"XDG_DATA_HOME="+dataDir,
		"HOME="+home,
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

	// start working
	if _, err := ctl(sock, "start"); err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	// wait for a heartbeat to be written (heartbeat is 1 min; too slow). Instead, wait a bit and rely on start writing heartbeat.
	time.Sleep(500 * time.Millisecond)
	// also check status
	st, err := ctl(sock, "status")
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal(err)
	}
	if st["mode"] != "working" {
		_ = cmd.Process.Kill()
		t.Fatalf("mode=%v want working", st["mode"])
	}

	// SIGKILL daemon
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()
	time.Sleep(200 * time.Millisecond)

	// inspect DB
	dbPath := filepath.Join(dataDir, "focusd", "focusd.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	ctx := context.Background()
	dangling, err := s.DanglingSessions(ctx)
	if err != nil {
		_ = s.Close()
		t.Fatal(err)
	}
	if len(dangling) != 1 {
		_ = s.Close()
		t.Fatalf("dangling=%d want 1", len(dangling))
	}
	bootID, err := readBootID()
	if err != nil {
		bootID = "unknown"
	}
	day, ok, err := s.GetDay(ctx, bootID)
	if err != nil || !ok {
		_ = s.Close()
		t.Fatalf("get day: %v ok=%v", err, ok)
	}
	lastSeen := day.LastSeenTS
	_ = s.Close()

	killAt := time.Now()
	// restart
	cmd2 := startDaemon(t, focusd, env)
	if err := waitSock(sock); err != nil {
		_ = cmd2.Process.Kill()
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	_, _ = ctl(sock, "status")
	_ = cmd2.Process.Signal(syscall.SIGTERM)
	_, _ = cmd2.Process.Wait()

	s2, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	sessions, err := s2.SessionsSince(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) < 1 {
		t.Fatalf("no sessions")
	}
	sess := sessions[len(sessions)-1]
	if sess.EndTS == nil {
		t.Fatalf("session should be closed after recovery")
	}
	endTS := *sess.EndTS
	// under-count bounded by one heartbeat (60s) + small slack for scheduling.
	heartbeat := int64(60)
	undercount := killAt.Unix() - endTS
	if undercount < 0 {
		undercount = 0
	}
	if undercount > heartbeat+5 {
		t.Fatalf("undercount=%ds want <= %ds (lastSeen=%d end=%d kill=%d)", undercount, heartbeat, lastSeen, endTS, killAt.Unix())
	}
	_ = lastSeen
}

func readBootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
