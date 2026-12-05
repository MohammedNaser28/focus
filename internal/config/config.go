package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

type Config struct {
	TMinutes             float64 `toml:"t_minutes"`
	NotYetLimit          int     `toml:"not_yet_limit"`
	BreaksPerDay         int     `toml:"breaks_per_day"`
	BreakMinutes         []int   `toml:"break_minutes"`
	ResumeCheckinMinutes int     `toml:"resume_checkin_minutes"`
	HeartbeatMinutes     int     `toml:"heartbeat_minutes"`
	FajrFallback         string  `toml:"fajr_fallback"` // HH:MM in local time

	Overlay  OverlayConfig  `toml:"overlay"`
	Ringtone RingtoneConfig `toml:"ringtone"`
	Logind   LogindConfig   `toml:"logind"`
	Todoist  TodoistConfig  `toml:"todoist"`
}

type OverlayConfig struct {
	SocketPath string `toml:"socket_path"`
	Command    string `toml:"command"` // e.g. "qs -n -p <overlay>"
}

type RingtoneConfig struct {
	Path    string `toml:"path"`
	Command string `toml:"command"` // e.g. "pw-play --volume=0.7 <path>"
	Enabled bool   `toml:"enabled"`
}

type LogindConfig struct {
	Enabled bool `toml:"enabled"`
}

type TodoistConfig struct {
	Enabled    bool   `toml:"enabled"`
	TokenEnv   string `toml:"token_env"`  // env var name holding the API token
	Filter     string `toml:"filter"`     // Todoist filter, e.g. "today | overdue"
	ProjectID  string `toml:"project_id"` // optional: restrict to a project
	APIToken   string `toml:"api_token"`  // NOT recommended; prefer token_env
	SyncOnShow bool   `toml:"sync_on_show"`
}

func Default() Config {
	return Config{
		TMinutes:             25,
		NotYetLimit:          4,
		BreaksPerDay:         3,
		BreakMinutes:         []int{10, 20, 30},
		ResumeCheckinMinutes: 2,
		HeartbeatMinutes:     5,
		FajrFallback:         "04:30",
		Overlay: OverlayConfig{
			Command: "qs -n -p overlay",
		},
		Ringtone: RingtoneConfig{
			Path:    "assets/ringtone.wav",
			Command: "pw-play --volume=0.7 assets/ringtone.wav",
			Enabled: true,
		},
		Logind:  LogindConfig{Enabled: true},
		Todoist: TodoistConfig{Enabled: false, TokenEnv: "TODOIST_API_TOKEN", Filter: "", SyncOnShow: false},
	}
}

func (c Config) Interval() time.Duration {
	return time.Duration(c.TMinutes * float64(time.Minute))
}

func (c Config) ResumeCheckin() time.Duration {
	return time.Duration(c.ResumeCheckinMinutes) * time.Minute
}

func (c Config) Heartbeat() time.Duration {
	return time.Duration(c.HeartbeatMinutes) * time.Minute
}

func Load(path string) (Config, error) {
	cfg := Default()
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := toml.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

func (c Config) Validate() error {
	if c.TMinutes <= 0 {
		return fmt.Errorf("t_minutes must be > 0")
	}
	if c.NotYetLimit < 0 {
		return fmt.Errorf("not_yet_limit must be >= 0")
	}
	if c.BreaksPerDay < 0 {
		return fmt.Errorf("breaks_per_day must be >= 0")
	}
	if c.ResumeCheckinMinutes < 0 {
		return fmt.Errorf("resume_checkin_minutes must be >= 0")
	}
	if c.HeartbeatMinutes <= 0 {
		return fmt.Errorf("heartbeat_minutes must be > 0")
	}
	if _, err := time.Parse("15:04", c.FajrFallback); err != nil {
		return fmt.Errorf("fajr_fallback must be HH:MM: %w", err)
	}
	for _, m := range c.BreakMinutes {
		if m <= 0 {
			return fmt.Errorf("break_minutes entries must be > 0")
		}
	}
	return nil
}

func SampleTOML() string {
	// No backticks in raw strings.
	return `# focusd configuration
# All durations in minutes unless noted. Fractional t_minutes is allowed.

t_minutes = 25.0
not_yet_limit = 4
breaks_per_day = 3
break_minutes = [10, 20, 30]
resume_checkin_minutes = 2
heartbeat_minutes = 5
fajr_fallback = "04:30" # HH:MM local time, used when prayer calc unavailable

[overlay]
# socket_path defaults to $XDG_RUNTIME_DIR/focusd.sock
# command is executed to launch the overlay; focusd sets FOCUSD_SOCK.
command = "qs -n -p overlay"

[ringtone]
enabled = true
path = "assets/ringtone.wav"
command = "pw-play --volume=0.7 assets/ringtone.wav"

[logind]
enabled = true

[todoist]
enabled = false
# Prefer env var for the token. For systemd: systemctl --user edit focusd.service
# and set Environment=TODOIST_API_TOKEN=...
token_env = "TODOIST_API_TOKEN"
# Todoist filter controls which tasks are candidates.
filter = "today | overdue"
# Optional: restrict to a project id.
# project_id = ""
# Refresh task list when overlay is shown.
sync_on_show = true
`
}

func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "focusd", "config.toml")
}
