package e2e_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"focusd/internal/protocol"
)

func startNestedNiri(t *testing.T) (socket, wayland string, cleanup func()) {
	t.Helper()
	before := map[string]bool{}
	for _, s := range existingNiriSockets() {
		before[s] = true
	}
	cmd := exec.Command("niri", "-c", "/dev/null")
	logPath := filepath.Join(t.TempDir(), "niri.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		for _, s := range existingNiriSockets() {
			if before[s] {
				continue
			}
			c := exec.Command("niri", "msg", "version")
			c.Env = append(os.Environ(), "NIRI_SOCKET="+s)
			if err := c.Run(); err == nil {
				socket = s
				break
			}
		}
		if socket != "" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if socket == "" {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		t.Fatalf("no nested niri socket; log:\n%s", readTail(logPath, 2000))
	}
	base := filepath.Base(socket)
	parts := strings.Split(base, ".")
	if len(parts) >= 2 {
		wayland = parts[1]
	}
	cleanup = func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_, _ = cmd.Process.Wait()
		_ = f.Close()
	}
	return socket, wayland, cleanup
}

func existingNiriSockets() []string {
	socks, _ := filepath.Glob(fmt.Sprintf("/run/user/%d/niri.wayland-*.sock", os.Getuid()))
	return socks
}

func readTail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}

func copyOverlay(t *testing.T, dst string) string {
	t.Helper()
	root := projectRoot(t)
	src := filepath.Join(root, "overlay")
	out := filepath.Join(dst, "overlay")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func qsPidsForPath(path string) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(string(cmdline), "\x00")
		hasQs := false
		hasPath := false
		for i, a := range args {
			if strings.Contains(a, "qs") {
				hasQs = true
			}
			if a == path {
				hasPath = true
			}
			if a == "-p" && i+1 < len(args) && args[i+1] == path {
				hasPath = true
			}
		}
		if hasQs && hasPath {
			pids = append(pids, pid)
		}
	}
	return pids
}

func ppidOf(pid int) int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "PPid:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				n, _ := strconv.Atoi(f[1])
				return n
			}
		}
	}
	return -1
}

func waitForPids(path string, want int, timeout time.Duration) []int {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pids := qsPidsForPath(path)
		if want < 0 || len(pids) == want {
			return pids
		}
		if want > 0 && len(pids) >= want {
			return pids
		}
		time.Sleep(200 * time.Millisecond)
	}
	return qsPidsForPath(path)
}

func TestOverlayChildLifecycle(t *testing.T) {
	niriSock, niriWL, cleanupNiri := startNestedNiri(t)
	defer cleanupNiri()

	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "rt")
	dataDir := filepath.Join(tmp, "data")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{runtimeDir, dataDir, home} {
		_ = os.MkdirAll(d, 0o755)
	}
	overlayDir := copyOverlay(t, tmp)
	// make nested niri wayland socket visible in temp runtime dir
	realRT := fmt.Sprintf("/run/user/%d", os.Getuid())
	for _, name := range []string{niriWL, niriWL + ".lock"} {
		_ = os.Symlink(filepath.Join(realRT, name), filepath.Join(runtimeDir, name))
	}

	// stale hand-started overlay
	staleCmd := exec.Command("qs", "-n", "-p", overlayDir)
	staleCmd.Env = append(os.Environ(), "WAYLAND_DISPLAY="+niriWL, "NIRI_SOCKET="+niriSock, "XDG_RUNTIME_DIR="+runtimeDir, "FOCUSD_SOCK="+filepath.Join(runtimeDir, "focusd.sock"))
	staleCmd.Stdout = os.Stdout
	staleCmd.Stderr = os.Stderr
	if err := staleCmd.Start(); err != nil {
		t.Fatalf("start stale: %v", err)
	}
	stalePid := staleCmd.Process.Pid
	defer func() { _ = staleCmd.Process.Kill(); _, _ = staleCmd.Process.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(qsPidsForPath(overlayDir)) >= 1 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	cfgDir := filepath.Join(home, ".config", "focusd")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfg := fmt.Sprintf(`t_minutes = 25
heartbeat_minutes = 5
[ringtone]
enabled = false
[overlay]
command = "qs -n -p %s"
`, overlayDir)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o644)

	env := append(os.Environ(),
		"XDG_RUNTIME_DIR="+runtimeDir,
		"XDG_DATA_HOME="+dataDir,
		"HOME="+home,
		"WAYLAND_DISPLAY="+niriWL,
		"NIRI_SOCKET="+niriSock,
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

	// pre-kill should leave exactly one qs for this path
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pids := qsPidsForPath(overlayDir)
		if len(pids) == 1 && pids[0] != stalePid {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	pids := qsPidsForPath(overlayDir)
	if len(pids) != 1 {
		t.Fatalf("expected 1 qs, got %v (stale=%d)", pids, stalePid)
	}
	if pids[0] == stalePid {
		t.Fatalf("stale overlay still alive: %d", stalePid)
	}
	childPid := pids[0]
	if ppid := ppidOf(childPid); ppid != cmd.Process.Pid {
		t.Fatalf("ppid=%d want %d", ppid, cmd.Process.Pid)
	}

	// SIGKILL overlay -> respawns with new pid
	if err := syscall.Kill(childPid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill child: %v", err)
	}
	deadline = time.Now().Add(20 * time.Second)
	newPid := 0
	for time.Now().Before(deadline) {
		pids = qsPidsForPath(overlayDir)
		if len(pids) == 1 && pids[0] != childPid {
			// stability check
			time.Sleep(1500 * time.Millisecond)
			pids2 := qsPidsForPath(overlayDir)
			if len(pids2) == 1 && pids2[0] == pids[0] {
				newPid = pids2[0]
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	if newPid == 0 {
		t.Fatalf("overlay did not respawn stably, pids=%v old=%d", qsPidsForPath(overlayDir), childPid)
	}

	// SIGKILL daemon -> overlay exits on EOF
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if len(qsPidsForPath(overlayDir)) == 0 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	pids = qsPidsForPath(overlayDir)
	if len(pids) != 0 {
		_ = exec.Command("qs", "kill", "-p", overlayDir).Run()
		time.Sleep(1 * time.Second)
		pids = qsPidsForPath(overlayDir)
	}
	if len(pids) != 0 {
		for _, p := range pids {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
		t.Fatalf("overlay still alive after daemon SIGKILL: %v", pids)
	}
}

func TestRingtoneLoopsAndStops(t *testing.T) {
	pwplay, err := exec.LookPath("pw-play")
	if err != nil {
		t.Skip("pw-play not available")
	}
	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "rt")
	dataDir := filepath.Join(tmp, "data")
	home := filepath.Join(tmp, "home")
	for _, d := range []string{runtimeDir, dataDir, home} {
		_ = os.MkdirAll(d, 0o755)
	}
	// wrapper that logs and runs real pw-play
	logFile := filepath.Join(tmp, "ringtone.log")
	wav := filepath.Join(projectRoot(t), "assets", "ringtone.wav")
	wrapper := filepath.Join(tmp, "pwplay-wrap.sh")
	script := fmt.Sprintf("#!/bin/sh\necho $(date +%%s%%N) >> %s\nexec %s --volume=0.7 %s\n", logFile, pwplay, wav)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfgDir := filepath.Join(home, ".config", "focusd")
	_ = os.MkdirAll(cfgDir, 0o755)
	cfg := fmt.Sprintf(`t_minutes = 0.05
heartbeat_minutes = 5
[ringtone]
enabled = true
command = "%s"
[overlay]
command = ""
`, wrapper)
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

	// wait for overlay state
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	var state map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		line, err := r.ReadBytes('\n')
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["type"] == "state" {
			state = m
			break
		}
	}
	if state == nil {
		t.Fatal("no state")
	}

	// let it loop a few times
	time.Sleep(4 * time.Second)
	b, _ := os.ReadFile(logFile)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	count := 0
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			count++
		}
	}
	if count < 2 {
		t.Fatalf("ringtone did not loop, count=%d log=%q", count, string(b))
	}

	// answer -> should stop
	ans := protocol.Answer{V: 1, Type: "answer", InstanceID: state["instance_id"].(string), Screen: "t", Action: "not_yet"}
	ab, _ := json.Marshal(ans)
	ab = append(ab, '\n')
	_, _ = c.Write(ab)
	time.Sleep(1 * time.Second)
	b2, _ := os.ReadFile(logFile)
	lines2 := strings.Split(strings.TrimSpace(string(b2)), "\n")
	count2 := 0
	for _, l := range lines2 {
		if strings.TrimSpace(l) != "" {
			count2++
		}
	}
	time.Sleep(2 * time.Second)
	b3, _ := os.ReadFile(logFile)
	lines3 := strings.Split(strings.TrimSpace(string(b3)), "\n")
	count3 := 0
	for _, l := range lines3 {
		if strings.TrimSpace(l) != "" {
			count3++
		}
	}
	if count3 > count2+1 {
		t.Fatalf("ringtone kept playing after answer: before=%d after1s=%d after3s=%d", count, count2, count3)
	}
}
