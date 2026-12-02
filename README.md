# focusd

Strict, full-screen reminder daemon for Linux (niri / Wayland). It shows a full-screen overlay on every monitor at fixed intervals and asks you to answer: work, or admit you're not. It knows only what you tell it.

## Screenshots

| Not working (`2/4` refusals) | Working check-in | Refusal limit reached (`4/4`) |
| :---: | :---: | :---: |
| ![Not working overlay](docs/screenshots/not-working.png) | ![Working check-in overlay](docs/screenshots/working.png) | ![Refusal limit overlay](docs/screenshots/refusal-limit.png) |
| Shows lost time, time to Fajr, remaining `Not yet` refusals, and an Arabic advice line. | Periodic check-in displaying work time in the current session. | Once `Not yet` reaches the daily limit, the refusal button disappears. |

## Install

### Prerequisites

- **Build**: Go 1.24+
- **Runtime**: Wayland compositor with `wlr-layer-shell` (tested on [niri](https://github.com/YaLTeR/niri)), [Quickshell](https://quickshell.outfoxxed.me/) (`qs`), and PipeWire (`pw-play`, optional for ringtone)

### Quick install

```sh
./install.sh
```

This builds `focusd` and `focusctl`, installs binaries to `~/.local/bin`, copies the overlay QML files, ringtone, and `advice.txt` to `~/.local/share/focusd`, writes a default `~/.config/focusd/config.toml` if none exists, installs `contrib/focusd.service` to `~/.config/systemd/user/`, and enables/starts the user service.

Useful flags:

```sh
./install.sh --dry-run       # preview actions without making changes
./install.sh --no-systemd    # install files only (skip systemctl)
./install.sh --uninstall     # stop service and remove binaries/assets (preserves config, DB, advice.txt)
```

## Layout

```
install.sh             build & install script (supports --dry-run, --no-systemd, --uninstall)
overlay/               Quickshell overlay (shell.qml, Overlay.qml, Theme.js)
cmd/focusd/            daemon
cmd/focusctl/          CLI
cmd/focusstub/         protocol stub for overlay development
internal/engine/       pure decision engine (no clock, no db)
internal/clock/        Clock interface (Real, Fake)
internal/store/        SQLite persistence (modernc, no cgo)
internal/config/       TOML config
internal/protocol/     NDJSON protocol types
internal/child/        child process supervisor
internal/logind/       logind PrepareForSleep watcher (godbus)
internal/prayer/       Cairo Fajr calculation (Egyptian General Authority)
assets/ringtone.wav    gentle 784 Hz chime (1.32 s, 48 kHz mono)
contrib/focusd.service systemd user unit
docs/screenshots/      overlay screenshots
advice.txt             Arabic advice lines (one shown per overlay)
```

## Build

Dependencies (Go modules): `modernc.org/sqlite`, `github.com/godbus/dbus/v5`, `github.com/pelletier/go-toml/v2`.

```sh
go build ./cmd/focusd ./cmd/focusctl ./cmd/focusstub
```

If module download fails (no network), run:

```sh
go mod download
# or, with network available:
go get modernc.org/sqlite@v1.38.2 github.com/godbus/dbus/v5@v5.1.0 github.com/pelletier/go-toml/v2@v2.2.4
```

## Run

The daemon listens on `$XDG_RUNTIME_DIR/focusd.sock` and stores state in `$XDG_DATA_HOME/focusd/focusd.db` (default `~/.local/share/focusd/focusd.db`).

```sh
# print sample config
./focusd -write-config > ~/.config/focusd/config.toml

# run daemon (foreground)
./focusd -config ~/.config/focusd/config.toml

# control
./focusctl status
./focusctl status -json
./focusctl start
./focusctl stop
```

Overlay development with the stub:

```sh
./focusstub -mode not_working -refusals 2 -limit 4 -breaks 3
# in another terminal, point overlay at stub socket:
FOCUSD_SOCK=$XDG_RUNTIME_DIR/focusd.sock qs -n -p overlay
```

Verify visuals only in a nested niri window. Do not touch a live niri session.

## Protocol

Unix socket, newline-delimited JSON. Every message has `{"v":1,"type":...}`.

Daemon -> overlay:

```json
{"v":1,"type":"state","instance_id":"...","ts":1732612345,"mode":"not_working","lost_seconds":3723,"work_seconds":0,"fajr_remaining_seconds":18720,"refusals":2,"refusals_limit":4,"breaks_left":3,"break_minutes":[10,20,30],"advice":"..."}
{"v":1,"type":"dismiss","instance_id":"..."}
```

Overlay -> daemon:

```json
{"v":1,"type":"answer","instance_id":"...","screen":"eDP-1","action":"start|not_yet|break|still_working|stopped","break_minutes":10}
{"v":1,"type":"escape","instance_id":"...","screen":"eDP-1"}
```

Control (focusctl -> daemon):

```json
{"v":1,"type":"ctl","command":"status|start|stop","json":true}
```

Responses: `status`, `ok`, or `error`. The daemon replays the active state on overlay reconnect. First answer wins; late answers are logged as `stale_answer` and dropped. Overlay exits on socket EOF.

## Kill switch

- Emergency exit: hold the hidden 60x60 px bottom-right hotspot for 5 s, or hold Esc for 5 s. It logs `escape`, closes the overlay, leaves state unchanged, and re-arms the next overlay at T from the escape.
- `focusctl stop` moves to NOT_WORKING.
- `systemctl --user stop focusd.service` stops the daemon.
- The daemon is not a security boundary; compositor binds, VT switch, and killing the process still work.

## Tests

```sh
gofmt -l .
go vet ./...
go test ./...
go test -race ./internal/engine/... ./internal/store/... ./internal/clock/...
```

E2E harnesses in `internal/e2e`: protocol (first-answer-wins, dismiss), crash recovery/heartbeat bound (SIGKILL daemon, restart, assert under-count <= one heartbeat). Child supervisor has a unit test with a fake runner. Sleep/logind is covered by engine suspend/resume tests and gap-detector logic; real logind suspend is not verifiable in this environment.

## Systemd

`contrib/focusd.service` is installed to `~/.config/systemd/user/focusd.service` by `./install.sh` (skip with `./install.sh --no-systemd`). It does not hardcode `WAYLAND_DISPLAY`; check the user manager environment with:

```sh
systemctl --user show-environment | grep WAYLAND_DISPLAY
```

If `WAYLAND_DISPLAY` is missing, import it from your compositor session (`systemctl --user import-environment WAYLAND_DISPLAY`).

## Deviations

- **Milestone 3 and 4 committed together**: I implemented supervisors/e2e and logind/prayer in one working batch and committed them as `milestone 3+4` instead of two separate commits. Functional coverage for both milestones is present.
- **Overlay command empty disables overlay**: `overlay.command = ""` disables overlay spawning. Default remains `qs -n -p overlay`. This makes tests and headless runs safe.
- **Sleep e2e uses a private fake logind bus**: Fake `org.freedesktop.login1` on a private dbus, real godbus, real fd. Verified inhibitor take/release/retake, duplicate-edge no-double-suspend (engine `SuspendedNow` guard), SIGKILL lock release via `/proc/<pid>/fd`, and asleep total kept across restart. Also confirmed on the real system bus with `systemd-inhibit --list` (focusd inhibitor present while running, absent after SIGKILL). Real hardware suspend/resume remains unverified.
- **Prayer reference values**: 8-date NOAA tests (EGA 19.5°, Cairo) plus a second independent PrayTimes-style reference over 365 days; max disagreement reported in test logs (~3.14s). CSV test skips when `internal/prayer/testdata/cairo_fajr.csv` is absent.
- **Visual verification automated where possible**: Nested niri screenshots in `/tmp/focusd-vis` confirm NOT_WORKING/WORKING render, backdrop `#16171A`, 4/4 hides Not yet, breaks=0 hides Break, small viewport ~468x507 (scale 2) layout, and stopwatch tick (2s diff). Arabic/tanwin line was rendered; full shaping/RTL correctness still needs human eyes. No key/pointer injection.
- **focusstub kept simple**: `cmd/focusstub` is a development stub and does not use the full daemon engine; it speaks the overlay protocol subset needed for spike testing.
- **Supervisor pre-kill wait**: after `qs kill -p <path>`, supervisor waits up to 3s for targeted qs processes to exit to avoid `-n` duplicate races.
- **Logind fd leak fixed**: watcher closes the original dbus-returned inhibitor fd after duping; added `FOCUSD_DBUS_ADDRESS` / `NewWithConnect` for private-bus tests.

## Niri findings

<!-- Fill this in after testing on your live/nested niri session. -->
