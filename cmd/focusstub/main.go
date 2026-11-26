package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type StateMsg struct {
	V              int    `json:"v"`
	Type           string `json:"type"`
	InstanceID     string `json:"instance_id"`
	TS             int64  `json:"ts"`
	Mode           string `json:"mode"` // not_working | working
	LostSeconds    int64  `json:"lost_seconds"`
	WorkSeconds    int64  `json:"work_seconds"`
	FajrSeconds    int64  `json:"fajr_remaining_seconds"`
	Refusals       int    `json:"refusals"`
	RefusalsLimit  int    `json:"refusals_limit"`
	BreaksLeft     int    `json:"breaks_left"`
	BreakMinutes   []int  `json:"break_minutes"`
	Advice         string `json:"advice"`
}

type DismissMsg struct {
	V          int    `json:"v"`
	Type       string `json:"type"`
	InstanceID string `json:"instance_id"`
}

type AnswerMsg struct {
	V           int    `json:"v"`
	Type        string `json:"type"`
	InstanceID  string `json:"instance_id"`
	Screen      string `json:"screen"`
	Action      string `json:"action"`
	BreakMinutes int   `json:"break_minutes,omitempty"`
}

type EscapeMsg struct {
	V          int    `json:"v"`
	Type       string `json:"type"`
	InstanceID string `json:"instance_id"`
	Screen     string `json:"screen"`
}

func main() {
	sock := flag.String("sock", defaultSock(), "unix socket path")
	mode := flag.String("mode", "not_working", "not_working or working")
	refusals := flag.Int("refusals", 2, "refusals used")
	limit := flag.Int("limit", 4, "refusals limit")
	breaksLeft := flag.Int("breaks", 3, "breaks left")
	lost := flag.Int64("lost", 3723, "lost seconds")
	work := flag.Int64("work", 754, "work seconds")
	fajr := flag.Int64("fajr", 5*3600+12*60, "fajr remaining seconds")
	advice := flag.String("advice", "خذ نفسًا عميقًا وابدأ بخطوة صغيرة.", "advice line")
	flag.Parse()

	_ = os.Remove(*sock)
	if err := os.MkdirAll(filepath.Dir(*sock), 0o755); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		log.Fatal(err)
	}
	defer ln.Close()
	log.Printf("focusstub listening on %s", *sock)

	var (
		mu      sync.Mutex
		conns   = map[net.Conn]struct{}{}
		current = newInstanceID()
	)

	broadcast := func(msg any) {
		b, err := json.Marshal(msg)
		if err != nil {
			log.Printf("marshal: %v", err)
			return
		}
		b = append(b, '\n')
		mu.Lock()
		defer mu.Unlock()
		for c := range conns {
			if _, err := c.Write(b); err != nil {
				log.Printf("write: %v", err)
			}
		}
	}

	stateFor := func(id string) StateMsg {
		return StateMsg{
			V: 1, Type: "state", InstanceID: id, TS: time.Now().Unix(),
			Mode: *mode, LostSeconds: *lost, WorkSeconds: *work,
			FajrSeconds: *fajr, Refusals: *refusals, RefusalsLimit: *limit,
			BreaksLeft: *breaksLeft, BreakMinutes: []int{10, 20, 30},
			Advice: *advice,
		}
	}

	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			continue
		}
		mu.Lock()
		conns[c] = struct{}{}
		id := current
		mu.Unlock()
		log.Printf("overlay connected: %s", c.RemoteAddr())

		// replay current state
		msg := stateFor(id)
		b, _ := json.Marshal(msg)
		_, _ = c.Write(append(b, '\n'))

		go func(conn net.Conn) {
			defer func() {
				mu.Lock()
				delete(conns, conn)
				mu.Unlock()
				conn.Close()
				log.Printf("overlay disconnected")
			}()
			sc := bufio.NewScanner(conn)
			sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
			for sc.Scan() {
				line := sc.Bytes()
				var env struct {
					Type       string `json:"type"`
					InstanceID string `json:"instance_id"`
				}
				if err := json.Unmarshal(line, &env); err != nil {
					log.Printf("bad json: %v raw=%s", err, line)
					continue
				}
				switch env.Type {
				case "answer":
					var a AnswerMsg
					if err := json.Unmarshal(line, &a); err != nil {
						log.Printf("bad answer: %v", err)
						continue
					}
					out, _ := json.MarshalIndent(a, "", "  ")
					fmt.Printf("ANSWER\n%s\n", out)
					mu.Lock()
					stale := a.InstanceID != current
					if !stale {
						current = newInstanceID()
					}
					dismissID := a.InstanceID
					mu.Unlock()
					if stale {
						log.Printf("stale answer for %s (current %s)", a.InstanceID, current)
						continue
					}
					broadcast(DismissMsg{V: 1, Type: "dismiss", InstanceID: dismissID})
				case "escape":
					var e EscapeMsg
					if err := json.Unmarshal(line, &e); err != nil {
						log.Printf("bad escape: %v", err)
						continue
					}
					out, _ := json.MarshalIndent(e, "", "  ")
					fmt.Printf("ESCAPE\n%s\n", out)
				default:
					log.Printf("unknown type %q: %s", env.Type, line)
				}
			}
			if err := sc.Err(); err != nil {
				log.Printf("scan: %v", err)
			}
		}(c)
	}
}

func defaultSock() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(dir, "focusd.sock")
}

func newInstanceID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
