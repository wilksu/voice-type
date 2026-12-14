#!/usr/bin/env bash
set -euo pipefail

PURGE=0

usage() {
	cat <<'EOF'
Usage: uninstall.sh [--purge]

Cleanly uninstall voice-type binaries, symlinks, extracted UI scripts, logs, and systemd service.

Options:
  --purge     Also remove user config (~/.config/voice-type) and downloaded models (~/.local/share/voice-type)
  -h, --help  Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--purge)
		PURGE=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "Unknown option: $1" >&2
		usage >&2
		exit 1
		;;
	esac
done

OPT_ROOT="$HOME/.local/opt"
OPT_DIR="$OPT_ROOT/voice-type"
BIN_LINK="$HOME/.local/bin/voice-type"
UNIT_PATH="$HOME/.config/systemd/user/voice-type.service"
ASR_UNIT_PATH="$HOME/.config/systemd/user/voice-type-asr-server.service"
CONFIG_DIR="$HOME/.config/voice-type"
SHARE_DIR="$HOME/.local/share/voice-type"
UI_DIR="$SHARE_DIR/ui"
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/voice-type"
RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
YDOTOOL_SOCK="$RUNTIME_DIR/.ydotool_socket"

echo "==> Stopping and removing systemd user services..."
if [[ -x "$OPT_DIR/voice-type" ]] && command -v systemctl >/dev/null 2>&1; then
	"$OPT_DIR/voice-type" service uninstall >/dev/null 2>&1 || true
	"$OPT_DIR/voice-type" asr-server uninstall >/dev/null 2>&1 || true
fi
if command -v systemctl >/dev/null 2>&1; then
	systemctl --user disable --now voice-type.service >/dev/null 2>&1 || true
	systemctl --user disable --now voice-type-asr-server.service >/dev/null 2>&1 || true
fi
rm -f "$UNIT_PATH" "$ASR_UNIT_PATH"
if command -v systemctl >/dev/null 2>&1; then
	systemctl --user daemon-reload >/dev/null 2>&1 || true
	systemctl --user reset-failed voice-type.service >/dev/null 2>&1 || true
	systemctl --user reset-failed voice-type-asr-server.service >/dev/null 2>&1 || true
fi
for rt in podman docker; do
	if command -v "$rt" >/dev/null 2>&1; then
		"$rt" rm -f voice-type-asr-server voice-type-qwen3-asr >/dev/null 2>&1 || true
	fi
done

if [[ -S "$YDOTOOL_SOCK" ]]; then
	if ! command -v pgrep >/dev/null 2>&1 || ! pgrep -u "$(id -u)" -x ydotoold >/dev/null 2>&1; then
		rm -f "$YDOTOOL_SOCK"
	fi
fi

echo "==> Removing application files, symlink, UI cache, and logs..."
rm -rf "$OPT_DIR" "$OPT_ROOT"/voice-type.new.*
if [[ -L "$BIN_LINK" ]]; then
	LINK_TARGET="$(readlink "$BIN_LINK" || true)"
	if [[ "$LINK_TARGET" == "$OPT_DIR/voice-type" || "$LINK_TARGET" == */voice-type/voice-type ]]; then
		rm -f "$BIN_LINK"
	fi
fi
rm -rf "$UI_DIR" "$STATE_DIR"

if [[ $PURGE -eq 1 ]]; then
	echo "==> Purging configuration and downloaded ASR models..."
	rm -rf "$CONFIG_DIR" "$SHARE_DIR"
else
	rmdir "$SHARE_DIR" >/dev/null 2>&1 || true
fi
rmdir "$OPT_ROOT" >/dev/null 2>&1 || true

echo "==> Uninstall complete."
if [[ $PURGE -eq 0 ]]; then
	echo "Preserved (run with --purge to delete):"
	[[ -d "$CONFIG_DIR" ]] && echo "  - Config: $CONFIG_DIR"
	[[ -d "$SHARE_DIR/models" ]] && echo "  - Models: $SHARE_DIR/models"
fi
if [[ -f /etc/udev/rules.d/80-uinput.rules ]]; then
	echo "Note: System udev rule /etc/udev/rules.d/80-uinput.rules was left untouched."
fi
