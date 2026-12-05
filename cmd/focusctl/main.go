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
	case "preview", "show":
		runSimple("preview")
	case "task":
		runTask(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: focusctl status [-json] | start | stop | preview | task <list|current|select|done|sync>")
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
		if t == "status" || t == "ok" || t == "error" || t == "task_list" || t == "task_current" {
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
	if at, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_current"}); err == nil {
		if t, _ := at["type"].(string); t == "task_current" {
			fmt.Print("task:    ")
			printActiveTask(at["active_task"])
		}
	}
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

func runTask(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: focusctl task <list|current|select|done|sync> [id]")
		os.Exit(2)
	}
	sub := args[0]
	switch sub {
	case "list", "ls":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_list"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
		printTaskList(resp)
	case "current":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_current"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
		printActiveTask(resp["active_task"])
	case "select", "switch":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: focusctl task select <task_id>")
			os.Exit(2)
		}
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_select", TaskID: args[1]})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
	case "done", "complete":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_done"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
	case "sync":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_sync"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
		printTaskList(resp)
	case "next-project":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_next_project"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
	case "prev-project":
		resp, err := sendCtl(protocol.CtlRequest{V: 1, Type: "ctl", Command: "task_prev_project"})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if isErr(resp) {
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown task command: %s\n", sub)
		os.Exit(2)
	}
}

func isErr(resp map[string]any) bool {
	if t, _ := resp["type"].(string); t == "error" {
		fmt.Fprintln(os.Stderr, resp["error"])
		return true
	}
	return false
}

func printActiveTask(v any) {
	m, ok := v.(map[string]any)
	if !ok || m == nil {
		fmt.Println("no active task")
		return
	}
	id := str(m, "id")
	content := str(m, "content")
	project := str(m, "project_name")
	section := str(m, "section_name")
	due := str(m, "due")
	label := project
	if section != "" && project != "" {
		label = project + " / " + section
	}
	if label != "" {
		fmt.Printf("%s\t[%s] %s (%s)\n", id, label, content, due)
	} else {
		fmt.Printf("%s\t%s (%s)\n", id, content, due)
	}
}

func printTaskList(resp map[string]any) {
	if errStr := str(resp, "sync_error"); errStr != "" {
		fmt.Fprintf(os.Stderr, "sync error: %s\n", errStr)
	}
	activeID := ""
	if am, ok := resp["active_task"].(map[string]any); ok && am != nil {
		activeID = str(am, "id")
		fmt.Print("active: ")
		printActiveTask(resp["active_task"])
	} else {
		fmt.Println("active: (none)")
	}
	fmt.Println("---")
	tasks, _ := resp["tasks"].([]any)
	if len(tasks) == 0 {
		fmt.Println("(no tasks)")
		return
	}
	for i, it := range tasks {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id := str(m, "id")
		content := str(m, "content")
		project := str(m, "project_name")
		section := str(m, "section_name")
		breadcrumb := str(m, "breadcrumb")
		due := str(m, "due")
		prio := num(m, "priority")
		marker := " "
		if id != "" && id == activeID {
			marker = "*"
		}
		p := ""
		if prio > 0 {
			p = fmt.Sprintf("p%d", 5-int(prio))
		}
		label := breadcrumb
		if label == "" {
			label = project
			if section != "" && project != "" {
				label = project + " / " + section
			}
			if label != "" {
				label = label + " / " + content
			} else {
				label = content
			}
		}
		fmt.Printf("%2d. %s %s", i+1, marker, label)
		if due != "" {
			fmt.Printf("  (%s)", due)
		}
		if p != "" {
			fmt.Printf("  %s", p)
		}
		fmt.Println()
		fmt.Printf("     id: %s\n", id)
	}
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
