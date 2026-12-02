#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

BIN_DIR="${BIN_DIR:-$HOME/.local/bin}"
DATA_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/focusd"
CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/focusd"
SYSTEMD_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"

DRY_RUN=0
NO_SYSTEMD=0
UNINSTALL=0

usage() {
    cat <<EOF
Usage: ./install.sh [OPTIONS]

Build and install focusd, focusctl, overlay assets, default config, and systemd user service.

Options:
  --dry-run      Print actions without making changes
  --no-systemd   Install files without reloading or starting the systemd user service
  --uninstall    Stop service and remove installed binaries, unit, and bundled assets
  -h, --help     Show this help message

Environment overrides:
  BIN_DIR          Binary install directory (default: ~/.local/bin)
  XDG_DATA_HOME    Base data directory (default: ~/.local/share -> \$XDG_DATA_HOME/focusd)
  XDG_CONFIG_HOME  Base config directory (default: ~/.config -> \$XDG_CONFIG_HOME/focusd)
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --dry-run)
            DRY_RUN=1
            shift
            ;;
        --no-systemd)
            NO_SYSTEMD=1
            shift
            ;;
        --uninstall)
            UNINSTALL=1
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Error: unknown option: $1" >&2
            echo >&2
            usage >&2
            exit 1
            ;;
    esac
done

info() { printf '==> %s\n' "$*"; }
warn() { printf 'Warning: %s\n' "$*" >&2; }

run_cmd() {
    if [[ "$DRY_RUN" -eq 1 ]]; then
        printf '[dry-run]'
        printf ' %q' "$@"
        printf '\n'
    else
        "$@"
    fi
}

install_bin() {
    local src="$1"
    local dst="$2"
    if [[ "$DRY_RUN" -eq 1 ]]; then
        printf '[dry-run] install -Dm755 %q %q\n' "$src" "$dst"
        return
    fi
    mkdir -p "$(dirname "$dst")"
    local tmp_dst="${dst}.tmp.$$"
    install -m755 "$src" "$tmp_dst"
    mv -f "$tmp_dst" "$dst"
}

do_uninstall() {
    info "Uninstalling focusd"

    if [[ "$NO_SYSTEMD" -eq 0 ]] && command -v systemctl >/dev/null 2>&1; then
        if [[ "$DRY_RUN" -eq 1 ]]; then
            echo "[dry-run] systemctl --user disable --now focusd.service"
            echo "[dry-run] systemctl --user daemon-reload"
        else
            systemctl --user disable --now focusd.service 2>/dev/null || true
            systemctl --user daemon-reload 2>/dev/null || true
        fi
    fi

    run_cmd rm -f "$SYSTEMD_DIR/focusd.service"
    run_cmd rm -f "$BIN_DIR/focusd" "$BIN_DIR/focusctl"
    run_cmd rm -rf "$DATA_DIR/overlay"
    run_cmd rm -f "$DATA_DIR/assets/ringtone.wav"
    if [[ "$DRY_RUN" -eq 0 ]]; then
        rmdir "$DATA_DIR/assets" 2>/dev/null || true
    fi

    info "Uninstall complete."
    echo "User data was preserved:"
    echo "  Config:   $CONFIG_DIR/config.toml"
    echo "  Database: $DATA_DIR/focusd.db"
    echo "  Advice:   $DATA_DIR/advice.txt"
}

if [[ "$UNINSTALL" -eq 1 ]]; then
    do_uninstall
    exit 0
fi

if ! command -v go >/dev/null 2>&1; then
    echo "Error: 'go' is required to build focusd." >&2
    exit 1
fi

for dep in qs pw-play; do
    if ! command -v "$dep" >/dev/null 2>&1; then
        warn "'$dep' was not found in PATH; install it for full overlay/audio functionality."
    fi
done

TMP_DIR=""
cleanup() {
    if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
        rm -rf "$TMP_DIR"
    fi
}
trap cleanup EXIT

info "Building focusd and focusctl"
if [[ "$DRY_RUN" -eq 1 ]]; then
    TMP_DIR="/tmp/focusd-build"
    echo "[dry-run] (cd $SCRIPT_DIR && go build -o $TMP_DIR/focusd ./cmd/focusd && go build -o $TMP_DIR/focusctl ./cmd/focusctl)"
else
    TMP_DIR="$(mktemp -d)"
    (
        cd "$SCRIPT_DIR"
        go build -o "$TMP_DIR/focusd" ./cmd/focusd
        go build -o "$TMP_DIR/focusctl" ./cmd/focusctl
    )
fi

info "Installing binaries to $BIN_DIR"
install_bin "$TMP_DIR/focusd" "$BIN_DIR/focusd"
install_bin "$TMP_DIR/focusctl" "$BIN_DIR/focusctl"

info "Installing runtime assets to $DATA_DIR"
run_cmd mkdir -p "$DATA_DIR/overlay" "$DATA_DIR/assets"
for f in shell.qml Overlay.qml Theme.js; do
    run_cmd install -Dm644 "$SCRIPT_DIR/overlay/$f" "$DATA_DIR/overlay/$f"
done
run_cmd install -Dm644 "$SCRIPT_DIR/assets/ringtone.wav" "$DATA_DIR/assets/ringtone.wav"

if [[ -f "$DATA_DIR/advice.txt" ]]; then
    info "Keeping existing $DATA_DIR/advice.txt"
else
    run_cmd install -Dm644 "$SCRIPT_DIR/advice.txt" "$DATA_DIR/advice.txt"
fi

info "Checking configuration at $CONFIG_DIR/config.toml"
if [[ -f "$CONFIG_DIR/config.toml" ]]; then
    info "Keeping existing $CONFIG_DIR/config.toml"
else
    if [[ "$DRY_RUN" -eq 1 ]]; then
        echo "[dry-run] mkdir -p $CONFIG_DIR"
        echo "[dry-run] $BIN_DIR/focusd -write-config > $CONFIG_DIR/config.toml"
    else
        mkdir -p "$CONFIG_DIR"
        "$BIN_DIR/focusd" -write-config > "$CONFIG_DIR/config.toml"
    fi
fi

info "Installing systemd user service to $SYSTEMD_DIR/focusd.service"
if [[ "$DRY_RUN" -eq 1 ]]; then
    echo "[dry-run] install -Dm644 $SCRIPT_DIR/contrib/focusd.service $SYSTEMD_DIR/focusd.service"
else
    mkdir -p "$SYSTEMD_DIR"
    if [[ "$BIN_DIR" == "$HOME/.local/bin" && "$DATA_DIR" == "$HOME/.local/share/focusd" ]]; then
        install -m644 "$SCRIPT_DIR/contrib/focusd.service" "$SYSTEMD_DIR/focusd.service"
    else
        sed \
            -e "s|^ExecStart=.*|ExecStart=$BIN_DIR/focusd|" \
            -e "s|^WorkingDirectory=.*|WorkingDirectory=$DATA_DIR|" \
            "$SCRIPT_DIR/contrib/focusd.service" > "$SYSTEMD_DIR/focusd.service"
    fi
fi

if [[ "$NO_SYSTEMD" -eq 0 ]]; then
    if command -v systemctl >/dev/null 2>&1; then
        info "Enabling and starting focusd.service"
        run_cmd systemctl --user daemon-reload
        if [[ "$DRY_RUN" -eq 0 ]] && systemctl --user is-active --quiet focusd.service; then
            run_cmd systemctl --user restart focusd.service
        else
            run_cmd systemctl --user enable --now focusd.service
        fi

        if [[ "$DRY_RUN" -eq 0 ]]; then
            if ! systemctl --user show-environment 2>/dev/null | grep -q '^WAYLAND_DISPLAY='; then
                warn "WAYLAND_DISPLAY is not set in systemd user environment."
                echo "  Run: systemctl --user import-environment WAYLAND_DISPLAY"
            fi
        fi
    else
        warn "systemctl not found; skipping systemd service setup."
    fi
fi

case ":$PATH:" in
    *":$BIN_DIR:"*) ;;
    *)
        warn "$BIN_DIR is not in your PATH. Add it to your shell profile:"
        echo "  export PATH=\"$BIN_DIR:\$PATH\""
        ;;
esac

info "Installation complete!"
echo "  Binaries: $BIN_DIR/focusd, $BIN_DIR/focusctl"
echo "  Data:     $DATA_DIR"
echo "  Config:   $CONFIG_DIR/config.toml"
echo "  Service:  $SYSTEMD_DIR/focusd.service"
echo
echo "Useful commands:"
echo "  focusctl status"
echo "  journalctl --user -u focusd.service -f"
