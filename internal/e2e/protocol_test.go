package e2e_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"focusd/internal/protocol"
)

func TestProtocolFirstAnswerWins(t *testing.T) {
	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "rt")
	dataDir := filepath.Join(tmp, "data")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{runtimeDir, dataDir, home} {
		_ = os.MkdirAll(d, 0o755)
	}
	cfgDir := filepath.Join(home, ".config", "focusd")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfg := `t_minutes = 0.05
heartbeat_minutes = 5
[ringtone]
enabled = false
[overlay]
command = ""
`
	_ = os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o644)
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
	defer func() { _ = cmd.Process.Signal(syscall.SIGTERM); _, _ = cmd.Process.Wait() }()
	if err := waitSock(sock); err != nil {
		t.Fatal(err)
	}

	// connect two overlay clients
	c1, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	c2, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	r1 := bufio.NewReader(c1)
	r2 := bufio.NewReader(c2)
	next := func(r *bufio.Reader, c net.Conn, timeout time.Duration) (map[string]any, error) {
		_ = c.SetReadDeadline(time.Now().Add(timeout))
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			return nil, err
		}
		return m, nil
	}

	// wait for state
	var state map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		m, err := next(r1, c1, 500*time.Millisecond)
		if err != nil || m == nil {
			continue
		}
		if m["type"] == "state" {
			state = m
			break
		}
	}
	if state == nil {
		t.Fatal("no state received")
	}
	inst, _ := state["instance_id"].(string)
	if inst == "" {
		t.Fatal("no instance_id")
	}

	// c2 should also get state
	gotState := false
	for i := 0; i < 10; i++ {
		m, err := next(r2, c2, 500*time.Millisecond)
		if err != nil || m == nil {
			continue
		}
		if m["type"] == "state" {
			gotState = true
			break
		}
	}
	if !gotState {
		t.Fatal("c2 did not receive state")
	}

	// first answer wins
	ans := protocol.Answer{V: 1, Type: "answer", InstanceID: inst, Screen: "s1", Action: "not_yet"}
	b, _ := json.Marshal(ans)
	b = append(b, '\n')
	_, _ = c1.Write(b)

	checkDismiss := func(r *bufio.Reader, c net.Conn, name string) {
		for i := 0; i < 10; i++ {
			m, err := next(r, c, 500*time.Millisecond)
			if err != nil || m == nil {
				continue
			}
			if m["type"] == "dismiss" {
				return
			}
		}
		t.Fatalf("%s did not receive dismiss", name)
	}
	checkDismiss(r1, c1, "c1")
	checkDismiss(r2, c2, "c2")

	// late answer should be stale
	ans2 := protocol.Answer{V: 1, Type: "answer", InstanceID: inst, Screen: "s2", Action: "not_yet"}
	b2, _ := json.Marshal(ans2)
	b2 = append(b2, '\n')
	_, _ = c2.Write(b2)
	time.Sleep(200 * time.Millisecond)
	st, err := ctl(sock, "status")
	if err != nil {
		t.Fatal(err)
	}
	if st["type"] != "status" {
		t.Fatalf("bad status: %v", st)
	}
}
