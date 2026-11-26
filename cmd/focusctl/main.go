package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"focusd/internal/protocol"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	switch cmd {
	case "status":
		runStatus(os.Args[2:])
	case "start":
		runSimple("start")
	case "stop":
		runSimple("stop")
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: focusctl status [-json] | start | stop")
}

func defaultSock() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(dir, "focusd.sock")
}

func sendCtl(req protocol.CtlRequest) (map[string]any, error) {
	sock := defaultSock()
	c, err := net.Dial("unix", sock)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if _, err := c.Write(b); err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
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
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("no response")
}

func runSimple(command string) {
	resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: command})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if t, _ := resp["type"].(string); t == "error" {
		fmt.Fprintln(os.Stderr, resp["error"])
		os.Exit(1)
	}
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "json output")
	fs.SetOutput(os.Stderr)
	// re-parse trailing flags: Go flag stops at first non-flag, but we may be called with args after status
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	// also check remaining args for -json
	for _, a := range fs.Args() {
		if a == "-json" || a == "--json" {
			*jsonOut = true
		}
	}
	// handle case where -json appeared before and was parsed; also reparse any remaining flags-like
	// Simple extra pass: scan original args
	for _, a := range args {
		if a == "-json" || a == "--json" {
			*jsonOut = true
		}
	}

	resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "status", JSON: *jsonOut})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if t, _ := resp["type"].(string); t == "error" {
		fmt.Fprintln(os.Stderr, resp["error"])
		os.Exit(1)
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(resp); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	printHumanStatus(resp)
}

func num(m map[string]any, k string) int64 {
	v, ok := m[k]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}

func str(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return v
}

func printHumanStatus(m map[string]any) {
	mode := str(m, "mode")
	lost := time.Duration(num(m, "lost_seconds")) * time.Second
	worked := time.Duration(num(m, "worked_seconds")) * time.Second
	fajr := time.Duration(num(m, "fajr_in_seconds")) * time.Second
	susp := time.Duration(num(m, "suspended_seconds")) * time.Second
	refusals := num(m, "refusals")
	limit := num(m, "refusals_limit")
	breaksLeft := num(m, "breaks_left")
	esc := num(m, "escape_count")
	asleep := m["asleep"] == true

	rows := []struct{ k, v string }{
		{"mode", mode},
		{"lost", fmtDur(lost)},
		{"worked", fmtDur(worked)},
		{"fajr in", fmtDur(fajr)},
		{"refusals", fmt.Sprintf("%d / %d", refusals, limit)},
		{"breaks", fmt.Sprintf("%d left", breaksLeft)},
		{"escapes", fmt.Sprintf("%d", esc)},
	}
	if asleep || susp > 0 {
		rows = append(rows, struct{ k, v string }{"asleep", fmtDur(susp)})
	}
	width := 0
	for _, r := range rows {
		if len(r.k) > width {
			width = len(r.k)
		}
	}
	for _, r := range rows {
		fmt.Printf("%-*s  %s\n", width, r.k+":", r.v)
	}
}

func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int64(d.Seconds())
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %02ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}
