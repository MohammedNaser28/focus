#!/bin/sh
# focusd install helper
# This script PRINTS commands only. It executes nothing.
# Review and run each step manually.

set -eu

echo "# 1) Create working directory (systemd fails with CHDIR error otherwise)"
echo "mkdir -p \"\$HOME/.local/share/focusd\""
echo
echo "# 2) Install binaries"
echo "install -Dm755 ./focusd \"\$HOME/.local/bin/focusd\""
echo "install -Dm755 ./focusctl \"\$HOME/.local/bin/focusctl\""
echo
echo "# 3) Install user service"
echo "install -Dm644 ./contrib/focusd.service \"\$HOME/.config/systemd/user/focusd.service\""
echo
echo "# 4) Reload and enable"
echo "systemctl --user daemon-reload"
echo "systemctl --user enable --now focusd.service"
echo
echo "# Check WAYLAND_DISPLAY in the user manager environment:"
echo "systemctl --user show-environment | grep WAYLAND_DISPLAY"
