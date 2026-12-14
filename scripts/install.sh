#!/usr/bin/env bash
set -euo pipefail

REPO="${VOICE_TYPE_REPO:-wilksu/voice-type}"
VERSION=""
TARBALL=""
ENGINE="sensevoice"
SKIP_MODEL=0
NO_SERVICE=0

usage() {
	cat <<'EOF'
Usage: install.sh [OPTIONS]

Install or upgrade voice-type on Linux x86_64 Wayland.

Options:
  --version <tag>     Install a specific GitHub Release tag (e.g. v0.2.0); defaults to latest
  --tarball <path>    Install from a local voice-type-linux-amd64.tar.gz archive
  --engine <name>     Model engine to prepare if missing: sensevoice (default) | qwen3-asr
  --skip-model        Skip automatic ASR model download
  --no-service        Skip systemd user service installation/restart
  --repo <owner/repo> Override GitHub repository (default: wilksu/voice-type)
  -h, --help          Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--version)
		VERSION="${2:-}"
		shift 2
		;;
	--tarball)
		TARBALL="${2:-}"
		shift 2
		;;
	--engine)
		ENGINE="${2:-}"
		shift 2
		;;
	--skip-model)
		SKIP_MODEL=1
		shift
		;;
	--no-service)
		NO_SERVICE=1
		shift
		;;
	--repo)
		REPO="${2:-}"
		shift 2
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

case "$ENGINE" in
sensevoice | qwen3-asr) ;;
*)
	echo "Invalid --engine: $ENGINE (expected sensevoice or qwen3-asr)" >&2
	exit 1
	;;
esac

if [[ "$(uname -s)" != "Linux" || "$(uname -m)" != "x86_64" ]]; then
	echo "Unsupported platform: $(uname -s)/$(uname -m). voice-type requires Linux x86_64." >&2
	exit 1
fi

TMPDIR_INSTALL="$(mktemp -d)"
STAGE_DIR=""
cleanup() {
	rm -rf "$TMPDIR_INSTALL"
	if [[ -n "$STAGE_DIR" && -d "$STAGE_DIR" ]]; then
		rm -rf "$STAGE_DIR"
	fi
}
trap cleanup EXIT

OPT_ROOT="$HOME/.local/opt"
OPT_DIR="$OPT_ROOT/voice-type"
BIN_DIR="$HOME/.local/bin"
BIN_LINK="$BIN_DIR/voice-type"
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/voice-type"

if [[ -n "$TARBALL" ]]; then
	if [[ ! -f "$TARBALL" ]]; then
		echo "Tarball not found: $TARBALL" >&2
		exit 1
	fi
	ARCHIVE_PATH="$(cd "$(dirname "$TARBALL")" && pwd)/$(basename "$TARBALL")"
	if [[ -f "${ARCHIVE_PATH}.sha256" ]]; then
		echo "==> Verifying local checksum..."
		(cd "$(dirname "$ARCHIVE_PATH")" && sha256sum -c "$(basename "${ARCHIVE_PATH}.sha256")")
	fi
else
	if ! command -v curl >/dev/null 2>&1; then
		echo "Missing curl; please install curl or pass --tarball <path>." >&2
		exit 1
	fi
	if [[ -n "$VERSION" ]]; then
		BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
	else
		BASE_URL="https://github.com/${REPO}/releases/latest/download"
	fi
	ARCHIVE_PATH="$TMPDIR_INSTALL/voice-type-linux-amd64.tar.gz"
	SHA_PATH="${ARCHIVE_PATH}.sha256"
	echo "==> Downloading voice-type release from ${BASE_URL}..."
	curl -fSL --retry 2 "${BASE_URL}/voice-type-linux-amd64.tar.gz" -o "$ARCHIVE_PATH"
	if curl -fsSL --retry 2 "${BASE_URL}/voice-type-linux-amd64.tar.gz.sha256" -o "$SHA_PATH"; then
		echo "==> Verifying SHA256 checksum..."
		(cd "$TMPDIR_INSTALL" && sha256sum -c "$(basename "$SHA_PATH")")
	else
		echo "[WARN] Checksum file not found alongside release archive; skipping SHA256 verification." >&2
	fi
fi

UNPACK_DIR="$TMPDIR_INSTALL/unpack"
mkdir -p "$UNPACK_DIR"
tar -xzf "$ARCHIVE_PATH" -C "$UNPACK_DIR"

SRC_DIR="$UNPACK_DIR/voice-type"
if [[ ! -x "$SRC_DIR/voice-type" && -x "$UNPACK_DIR/voice-type" ]]; then
	SRC_DIR="$UNPACK_DIR"
fi
if [[ ! -x "$SRC_DIR/voice-type" || ! -d "$SRC_DIR/lib" ]]; then
	echo "Archive does not contain expected voice-type/ and lib/ layout." >&2
	exit 1
fi

WAS_ACTIVE=0
if command -v systemctl >/dev/null 2>&1; then
	if systemctl --user is-active --quiet voice-type.service 2>/dev/null; then
		WAS_ACTIVE=1
		echo "==> Stopping running voice-type.service before upgrade..."
		systemctl --user stop voice-type.service
	fi
fi

mkdir -p "$OPT_ROOT" "$BIN_DIR"
STAGE_DIR="$OPT_ROOT/voice-type.new.$$"
cp -a "$SRC_DIR" "$STAGE_DIR"
chmod 0755 "$STAGE_DIR/voice-type"
if compgen -G "$STAGE_DIR/lib/*.so" >/dev/null; then
	chmod 0644 "$STAGE_DIR/lib/"*.so
fi

rm -rf "$OPT_DIR"
mv "$STAGE_DIR" "$OPT_DIR"
STAGE_DIR=""
ln -sfn "$OPT_DIR/voice-type" "$BIN_LINK"

echo "==> Installed voice-type to $OPT_DIR (symlink: $BIN_LINK)"
if [[ ":${PATH:-}:" != *":$BIN_DIR:"* ]]; then
	echo "[NOTE] Add ~/.local/bin to PATH to invoke 'voice-type' directly:"
	echo "       export PATH=\"\$HOME/.local/bin:\$PATH\""
fi

detect_distro_hint() {
	local id="" id_like="" variant=""
	if [[ -r /etc/os-release ]]; then
		# shellcheck disable=SC1091
		source /etc/os-release
		id="${ID:-}"
		id_like="${ID_LIKE:-}"
		variant="${VARIANT_ID:-}"
	fi
	if [[ "$variant" == "bazzite" || "$variant" == "silverblue" || "$variant" == "kinoite" ]] || { command -v rpm-ostree >/dev/null 2>&1 && ! command -v dnf >/dev/null 2>&1; }; then
		echo "sudo rpm-ostree install pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell"
	elif [[ "$id" == "fedora" || "$id_like" == *fedora* ]]; then
		echo "sudo dnf install -y pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell"
	elif [[ "$id" == "arch" || "$id_like" == *arch* ]]; then
		echo "sudo pacman -S --needed pipewire wl-clipboard ydotool python-gobject gtk3 gtk-layer-shell"
	elif [[ "$id" == "ubuntu" || "$id" == "debian" || "$id_like" == *debian* ]]; then
		echo "sudo apt update && sudo apt install -y pipewire-bin wl-clipboard ydotool python3-gi gir1.2-gtk-3.0 gir1.2-gtklayershell-0.1  # NOTE: ydotool >= 1.0 (with ydotoold) required"
	else
		echo "Install: pw-record (pipewire), wl-clipboard, ydotool >= 1.0, python3 + PyGObject (GTK3 + GtkLayerShell)"
	fi
}

MISSING_REQ=()
for cmd in pw-record wl-copy wl-paste ydotool ydotoold; do
	if ! command -v "$cmd" >/dev/null 2>&1; then
		MISSING_REQ+=("$cmd")
	fi
done

HUD_OK=1
if ! command -v python3 >/dev/null 2>&1 || ! python3 -c "import gi; gi.require_version('Gtk', '3.0'); gi.require_version('GtkLayerShell', '0.1'); from gi.repository import Gtk, GtkLayerShell" >/dev/null 2>&1; then
	HUD_OK=0
fi

INSTALL_HINT="$(detect_distro_hint)"
if [[ ${#MISSING_REQ[@]} -gt 0 ]]; then
	echo "[WARN] Missing required runtime tools: ${MISSING_REQ[*]}"
	echo "       Install command: $INSTALL_HINT"
fi
if [[ $HUD_OK -eq 0 ]]; then
	echo "[INFO] Optional GTK3 + GtkLayerShell HUD not available (will fall back to KDE OSD/sound)."
	echo "       Install command: $INSTALL_HINT"
fi

CURRENT_USER="${USER:-$(id -un)}"
PERM_MISSING=0
if ! id -nG | grep -qw input; then
	PERM_MISSING=1
	echo "[WARN] Current user ($CURRENT_USER) is not in the 'input' group (required to read /dev/input/event* hotkeys)."
	echo "       Run: sudo usermod -aG input \"$CURRENT_USER\"   (then log out and back in)"
fi
if [[ ! -w /dev/uinput ]]; then
	PERM_MISSING=1
	echo "[WARN] /dev/uinput is not writable by $CURRENT_USER (required by ydotoold to simulate Ctrl+V)."
	echo "       Run:"
	echo "         echo 'KERNEL==\"uinput\", GROUP=\"input\", MODE=\"0660\", OPTIONS+=\"static_node=uinput\"' | sudo tee /etc/udev/rules.d/80-uinput.rules"
	echo "         sudo udevadm control --reload-rules && sudo udevadm trigger /dev/uinput"
fi
if [[ "${XDG_SESSION_TYPE:-}" != "wayland" && -z "${WAYLAND_DISPLAY:-}" ]]; then
	echo "[WARN] Current shell does not appear to be inside a Wayland session (WAYLAND_DISPLAY unset)."
fi

MODEL_BASE="$HOME/.local/share/voice-type/models"
if [[ $SKIP_MODEL -eq 0 ]]; then
	MODEL_READY=0
	if [[ "$ENGINE" == "sensevoice" && -f "$MODEL_BASE/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/tokens.txt" ]]; then
		MODEL_READY=1
	elif [[ "$ENGINE" == "qwen3-asr" && -f "$MODEL_BASE/sherpa-onnx-qwen3-asr-0.6B-int8/conv_frontend.onnx" ]]; then
		MODEL_READY=1
	fi
	if [[ $MODEL_READY -eq 1 ]]; then
		echo "==> ASR model ($ENGINE) already present; skipping download."
	else
		echo "==> Downloading ASR model ($ENGINE)..."
		"$OPT_DIR/voice-type" download-model -engine "$ENGINE"
	fi
fi

CONFIG_FILE="$HOME/.config/voice-type/config.json"
if [[ ! -f "$CONFIG_FILE" ]]; then
	"$OPT_DIR/voice-type" init-config -engine "$ENGINE" >/dev/null
	echo "==> Initialized default config ($CONFIG_FILE) for engine: $ENGINE"
fi

if [[ $NO_SERVICE -eq 0 ]]; then
	if ! command -v systemctl >/dev/null 2>&1; then
		echo "[WARN] systemctl not found; skipping systemd user service setup."
	elif [[ ${#MISSING_REQ[@]} -gt 0 || $PERM_MISSING -ne 0 ]]; then
		echo "[NOTE] Installed files are ready in $OPT_DIR. Finish dependency/permission steps above, then run:"
		echo "       $BIN_LINK service install"
	else
		echo "==> Installing and starting systemd user service..."
		"$OPT_DIR/voice-type" service install
		echo "==> Diagnostics:"
		"$OPT_DIR/voice-type" doctor || true
	fi
fi

echo "==> Clean state dir ready: $STATE_DIR"
echo "Done. Manage anytime with: voice-type settings | voice-type service status"
