# focusd

A strict, full-screen focus reminder daemon for Linux (Wayland / niri). At fixed intervals it covers every monitor and asks you to start working, confirm you're still working, or take a limited break.

## Screenshots

| Not working (`2/4` refusals) | Working check-in | Refusal limit reached (`4/4`) |
| :---: | :---: | :---: |
| ![Not working overlay](docs/screenshots/not-working.png) | ![Working check-in overlay](docs/screenshots/working.png) | ![Refusal limit overlay](docs/screenshots/refusal-limit.png) |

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
focusctl status        # current mode, lost/worked time, breaks left
focusctl status -json  # JSON output
focusctl start         # mark as working
focusctl stop          # mark as not working
```

- **Config:** `~/.config/focusd/config.toml` (regenerate sample with `focusd -write-config`)
- **Advice lines:** `~/.local/share/focusd/advice.txt` (one random line shown per overlay)
- **Logs:** `journalctl --user -u focusd.service -f`

## Emergency Exit

- Hold **Esc** for 5 seconds, or hold the hidden bottom-right corner (`60×60` px) for 5 seconds to dismiss the overlay.
- Stop the daemon anytime with `systemctl --user stop focusd.service`.
