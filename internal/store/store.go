package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type Event struct {
	ID      int64
	TS      int64
	Type    string
	Payload json.RawMessage
}

type Session struct {
	ID      int64
	StartTS int64
	EndTS   *int64
	Goal    *string
}

type Day struct {
	BootID        string
	AnchorTS      int64
	FajrNextTS    int64
	Refusals      int
	BreaksLeft    int
	Mode          string
	LastSeenTS    int64
	BreakEndTS    int64
	NextOverlayTS int64
}

type ActiveTask struct {
	TaskID      string
	Content     string
	ProjectName string
	SectionName string
	Due         string
	Priority    int
	UpdatedAt   int64
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("pragma synchronous: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("pragma busy_timeout: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ts INTEGER NOT NULL,
			type TEXT NOT NULL,
			payload_json TEXT NOT NULL DEFAULT '{}'
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			start_ts INTEGER NOT NULL,
			end_ts INTEGER,
			goal TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS days (
			boot_id TEXT PRIMARY KEY,
			anchor_ts INTEGER NOT NULL,
			fajr_next_ts INTEGER NOT NULL DEFAULT 0,
			refusals INTEGER NOT NULL DEFAULT 0,
			breaks_left INTEGER NOT NULL DEFAULT 0,
			mode TEXT NOT NULL DEFAULT 'not_working',
			last_seen_ts INTEGER NOT NULL DEFAULT 0,
			break_end_ts INTEGER NOT NULL DEFAULT 0,
			next_overlay_ts INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS active_task (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			task_id TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			project_name TEXT NOT NULL DEFAULT '',
			section_name TEXT NOT NULL DEFAULT '',
			due TEXT NOT NULL DEFAULT '',
			priority INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		)`,
	}
	for _, st := range stmts {
		if _, err := s.db.Exec(st); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// Additive, idempotent column migrations.
	alter := []string{
		`ALTER TABLE days ADD COLUMN fajr_next_ts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE days ADD COLUMN refusals INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE days ADD COLUMN breaks_left INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE days ADD COLUMN mode TEXT NOT NULL DEFAULT 'not_working'`,
		`ALTER TABLE days ADD COLUMN last_seen_ts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE days ADD COLUMN break_end_ts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE days ADD COLUMN next_overlay_ts INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN goal TEXT`,
	}
	for _, st := range alter {
		if _, err := s.db.Exec(st); err != nil {
			// ignore duplicate column
			if isDuplicateColumnErr(err) {
				continue
			}
			return fmt.Errorf("migrate alter: %w", err)
		}
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") || strings.Contains(msg, "already exists")
}

func (s *Store) InsertEvent(ctx context.Context, ts time.Time, typ string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal event payload: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO events(ts,type,payload_json) VALUES(?,?,?)`, ts.Unix(), typ, string(b))
	return err
}

func (s *Store) LastEventTS(ctx context.Context) (int64, bool, error) {
	var ts int64
	err := s.db.QueryRowContext(ctx, `SELECT ts FROM events ORDER BY id DESC LIMIT 1`).Scan(&ts)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return ts, true, nil
}

func (s *Store) StartSession(ctx context.Context, start time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO sessions(start_ts,end_ts,goal) VALUES(?,NULL,NULL)`, start.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) EndSession(ctx context.Context, id int64, end time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET end_ts=? WHERE id=? AND end_ts IS NULL`, end.Unix(), id)
	return err
}

func (s *Store) DanglingSessions(ctx context.Context) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,start_ts,end_ts,goal FROM sessions WHERE end_ts IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var sess Session
		var end sql.NullInt64
		var goal sql.NullString
		if err := rows.Scan(&sess.ID, &sess.StartTS, &end, &goal); err != nil {
			return nil, err
		}
		if end.Valid {
			v := end.Int64
			sess.EndTS = &v
		}
		if goal.Valid {
			g := goal.String
			sess.Goal = &g
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *Store) SessionsSince(ctx context.Context, anchorUnix int64) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,start_ts,end_ts,goal FROM sessions WHERE end_ts IS NULL OR end_ts > ? ORDER BY start_ts,id`, anchorUnix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var sess Session
		var end sql.NullInt64
		var goal sql.NullString
		if err := rows.Scan(&sess.ID, &sess.StartTS, &end, &goal); err != nil {
			return nil, err
		}
		if end.Valid {
			v := end.Int64
			sess.EndTS = &v
		}
		if goal.Valid {
			g := goal.String
			sess.Goal = &g
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *Store) GetDay(ctx context.Context, bootID string) (Day, bool, error) {
	var d Day
	err := s.db.QueryRowContext(ctx, `SELECT boot_id,anchor_ts,fajr_next_ts,refusals,breaks_left,mode,last_seen_ts,break_end_ts,next_overlay_ts FROM days WHERE boot_id=?`, bootID).
		Scan(&d.BootID, &d.AnchorTS, &d.FajrNextTS, &d.Refusals, &d.BreaksLeft, &d.Mode, &d.LastSeenTS, &d.BreakEndTS, &d.NextOverlayTS)
	if err == sql.ErrNoRows {
		return Day{}, false, nil
	}
	if err != nil {
		return Day{}, false, err
	}
	return d, true, nil
}

// SaveDay upserts the day row but MUST NOT write last_seen_ts.
func (s *Store) SaveDay(ctx context.Context, d Day) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO days(boot_id,anchor_ts,fajr_next_ts,refusals,breaks_left,mode,last_seen_ts,break_end_ts,next_overlay_ts)
		VALUES(?,?,?,?,?,?,COALESCE((SELECT last_seen_ts FROM days WHERE boot_id=?), 0),?,?)
		ON CONFLICT(boot_id) DO UPDATE SET
			anchor_ts=excluded.anchor_ts,
			fajr_next_ts=excluded.fajr_next_ts,
			refusals=excluded.refusals,
			breaks_left=excluded.breaks_left,
			mode=excluded.mode,
			break_end_ts=excluded.break_end_ts,
			next_overlay_ts=excluded.next_overlay_ts
	`, d.BootID, d.AnchorTS, d.FajrNextTS, d.Refusals, d.BreaksLeft, d.Mode, d.BootID, d.BreakEndTS, d.NextOverlayTS)
	return err
}

func (s *Store) UpdateHeartbeat(ctx context.Context, bootID string, ts int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE days SET last_seen_ts=? WHERE boot_id=? AND last_seen_ts < ?`, ts, bootID, ts)
	return err
}

func (s *Store) SuspendedSecondsSince(ctx context.Context, anchorUnix int64) (int64, error) {
	// Sum seconds from this day's resume events, excluding a resume that is the anchor.
	rows, err := s.db.QueryContext(ctx, `SELECT ts,payload_json FROM events WHERE type='resume' AND ts >= ? ORDER BY ts,id`, anchorUnix)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var ts int64
		var payload string
		if err := rows.Scan(&ts, &payload); err != nil {
			return 0, err
		}
		if ts == anchorUnix {
			continue
		}
		var p struct {
			Seconds int64 `json:"seconds"`
		}
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			continue
		}
		if p.Seconds > 0 {
			total += p.Seconds
		}
	}
	return total, rows.Err()
}

func (s *Store) CloseDanglingSessions(ctx context.Context, now time.Time, lastEventTS int64, hasLastEvent bool, lastSeenTS int64) error {
	dangling, err := s.DanglingSessions(ctx)
	if err != nil {
		return err
	}
	if len(dangling) == 0 {
		return nil
	}
	endTS := now.Unix()
	if hasLastEvent || lastSeenTS > 0 {
		candidate := int64(0)
		if hasLastEvent {
			candidate = lastEventTS
		}
		if lastSeenTS > candidate {
			candidate = lastSeenTS
		}
		if candidate > 0 {
			endTS = candidate
		}
	}
	if endTS > now.Unix() {
		endTS = now.Unix()
	}
	for _, sess := range dangling {
		if endTS < sess.StartTS {
			endTS = sess.StartTS
		}
		if err := s.EndSession(ctx, sess.ID, time.Unix(endTS, 0)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetActiveTask(ctx context.Context) (ActiveTask, bool, error) {
	var t ActiveTask
	err := s.db.QueryRowContext(ctx, `SELECT task_id, content, project_name, section_name, due, priority, updated_at FROM active_task WHERE id=1`).
		Scan(&t.TaskID, &t.Content, &t.ProjectName, &t.SectionName, &t.Due, &t.Priority, &t.UpdatedAt)
	if err == sql.ErrNoRows {
		return ActiveTask{}, false, nil
	}
	if err != nil {
		return ActiveTask{}, false, err
	}
	if strings.TrimSpace(t.TaskID) == "" {
		return ActiveTask{}, false, nil
	}
	return t, true, nil
}

func (s *Store) SetActiveTask(ctx context.Context, t ActiveTask) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO active_task(id, task_id, content, project_name, section_name, due, priority, updated_at)
		VALUES(1,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			task_id=excluded.task_id,
			content=excluded.content,
			project_name=excluded.project_name,
			section_name=excluded.section_name,
			due=excluded.due,
			priority=excluded.priority,
			updated_at=excluded.updated_at
	`, t.TaskID, t.Content, t.ProjectName, t.SectionName, t.Due, t.Priority, t.UpdatedAt)
	return err
}

func (s *Store) ClearActiveTask(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM active_task WHERE id=1`)
	return err
}
