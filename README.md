# focusd

A strict, full-screen focus reminder daemon for Linux (Wayland / niri). At fixed intervals it covers every monitor and asks you to start working, confirm you're still working, or take a limited break.

Optionally links to **Todoist**: pick one active task, keep it pinned on every reminder, and complete it in Todoist from the overlay.

## Screenshots

| Not working | Working check-in | Pick Todoist task |
| :---: | :---: | :---: |
| ![Not working overlay](docs/screenshots/not-working.png) | ![Working check-in overlay](docs/screenshots/working.png) | ![Pick Todoist task](docs/screenshots/todoist-pick.png) |

## Requirements

- **Build:** Go 1.24+
- **Runtime:** Wayland compositor with `wlr-layer-shell` (tested on [niri](https://github.com/YaLTeR/niri)), [Quickshell](https://quickshell.outfoxxed.me/) (`qs`), and PipeWire (`pw-play`, optional for ringtone)

## Install

```sh
./install.sh
```

Installs `focusd` and `focusctl` to `~/.local/bin`, overlay assets and `advice.txt` to `~/.local/share/focusd`, default config to `~/.config/focusd/config.toml`, and enables the `focusd.service` systemd user unit.

```sh
./install.sh --dry-run      # preview actions without making changes
./install.sh --no-systemd   # install files only
./install.sh --uninstall    # remove binaries, assets, and service (keeps config & DB)
```

> If the overlay does not appear under systemd, make sure `WAYLAND_DISPLAY` is imported into your user environment:
> `systemctl --user import-environment WAYLAND_DISPLAY`

## Usage

```sh
focusctl status        # current mode, lost/worked time, breaks left, active task
focusctl status -json  # JSON output
focusctl start         # mark as working
focusctl stop          # mark as not working
focusctl preview       # show overlay immediately (debug/preview)
```

- **Config:** `~/.config/focusd/config.toml` (regenerate sample with `focusd -write-config`)
- **Advice lines:** `~/.local/share/focusd/advice.txt` (one random line shown per overlay)
- **Logs:** `journalctl --user -u focusd.service -f`

## Todoist (optional)

Link one Todoist task to your focus session. The selected task is pinned on every reminder until you complete it, switch it, or stop.

```toml
# ~/.config/focusd/config.toml
[todoist]
enabled = true
token_env = "TODOIST_API_TOKEN" # read token from env (recommended)
# api_token = ""                 # plaintext fallback (not recommended)
filter = ""                      # empty = all active tasks; or a Todoist filter
sync_on_show = false
```

Set the token via systemd (persistent, no plaintext in config):

```sh
systemctl --user edit focusd.service
# [Service]
# Environment=TODOIST_API_TOKEN=your_token

systemctl --user daemon-reload
systemctl --user restart focusd.service
```

Task commands:

```sh
focusctl task sync               # refresh tasks from Todoist
focusctl task list               # list navigation targets
focusctl task current            # show active task
focusctl task select <task_id>   # select active task
focusctl task done               # complete active task in Todoist
focusctl task next-project       # jump picker to next project
focusctl task prev-project       # jump picker to previous project
```

Notes:
- Only **one** active task at a time.
- `Complete task` closes the task in Todoist; `Stopped` only ends the focus session and keeps the task.
- Navigation is grouped: flat sections move one task at a time within the section; tree sections move by first incomplete leaf per top-level task.
- Default filter is empty (all active tasks). Set a Todoist filter to narrow the list.

## Emergency Exit

- Hold **Esc** for 5 seconds, or hold the hidden bottom-right corner (`60×60` px) for 5 seconds to dismiss the overlay.
- Stop the daemon anytime with `systemctl --user stop focusd.service`.
