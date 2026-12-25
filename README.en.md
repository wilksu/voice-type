# voice-type

[中文](README.md) | **English**

A local bilingual (Chinese/English, including code-switching) Linux Wayland background voice-input daemon built for **KDE Plasma / Bazzite** and other Wayland desktops. It supports fast CPU inference via `SenseVoice-Small`, local ONNX `Qwen3-ASR-0.6B`, and external HTTP ASR backends via `http-asr` (local Vulkan GPU `Qwen3-ASR-1.7B` GGUF, OpenAI-compatible APIs, or `whisper-server`), complete with low-interference clipboard injection, an adaptive floating waveform HUD, and hot-reloading hotwords.

## Project Structure

```text
voice-type/
├── go/                  # Go daemon source (on-demand WebUI settings & LayerShell HUD)
├── deploy/
│   └── asr-server/
│       └── compose.yaml # Optional GPU GGUF llama-server Compose template
├── docs/
│   └── images/          # README screenshots
├── packaging/           # nFPM packaging config (.deb / .rpm & udev rules)
├── scripts/
│   ├── package.sh       # Run tests and build portable release tarball
│   ├── install.sh       # One-line installer / in-place upgrader
│   └── uninstall.sh     # Clean uninstaller (optional --purge)
├── LICENSE              # MITNC-1.0 license
├── README.md            # Chinese documentation
├── README.en.md         # English documentation
└── dist/                # Build artifacts (voice-type/ & voice-type-linux-amd64.tar.gz)
```

## Platform & Desktop Compatibility

- **Requirements**: **`Linux x86_64` + Wayland + PipeWire + systemd** only (`arm64`, Linux X11, macOS, and Windows are not supported).
- **Wayland Desktop Support**:
  - **KDE Plasma 6 / Bazzite**: Full support (system tray, focus-free `GtkLayerShell` waveform HUD, `wl-copy --sensitive` to avoid polluting Klipper history).
  - **Hyprland / Sway / Niri**: Full voice input and `GtkLayerShell` waveform HUD support (system tray requires an SNI-compatible bar).
  - **GNOME Wayland**: Core voice input works; GNOME does not support `LayerShell` (automatically falls back to audio chime), and tray icon requires an AppIndicator extension.

## System Dependencies & Permissions

### 1. Install Runtime Packages

- **Required**: `pw-record` (PipeWire), `wl-copy`/`wl-paste` (`wl-clipboard`), `ydotool >= 1.0` (including `ydotoold`)
- **Optional HUD**: `python3` + `PyGObject (GTK 3 + GtkLayerShell)` (falls back to KDE OSD or sound cue if missing)

```bash
# Fedora
sudo dnf install -y pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell

# Bazzite / Fedora Silverblue / Kinoite (Atomic immutable desktops)
sudo rpm-ostree install pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell

# Arch Linux
sudo pacman -S --needed pipewire wl-clipboard ydotool python-gobject gtk3 gtk-layer-shell

# Ubuntu / Debian (Note: Ubuntu 22.04 / Debian 12 ship legacy ydotool 0.1.x; install ydotool >= 1.0 for ydotoold)
sudo apt update && sudo apt install -y pipewire-bin wl-clipboard ydotool python3-gi gir1.2-gtk-3.0 gir1.2-gtklayershell-0.1
```

### 2. Configure Input Device Permissions (First-Time Setup)

The daemon reads `/dev/input/event*` for global hotkeys and uses `/dev/uinput` via `ydotoold` to simulate `Ctrl+V`:

```bash
# 1. Add your user to the input group
sudo usermod -aG input "$USER"

# 2. Grant the input group read/write access to /dev/uinput
echo 'KERNEL=="uinput", GROUP="input", MODE="0660", OPTIONS+="static_node=uinput"' | sudo tee /etc/udev/rules.d/80-uinput.rules
sudo udevadm control --reload-rules
sudo udevadm trigger /dev/uinput
```

> **Important**: After running `usermod -aG input "$USER"`, **log out and log back in (or reboot)** before starting the service or running `voice-type doctor`; otherwise `/dev/input/event*` will report `NO READABLE KEYBOARDS`.

## Installation & Upgrade

### Option 1: Native Distro Packages (`.rpm` / `.deb`, Recommended for Traditional Distros)

Download the `.rpm` or `.deb` package from [GitHub Releases](https://github.com/wilksu/voice-type/releases). System dependencies and `/etc/udev/rules.d/80-uinput.rules` are configured automatically:

```bash
# Fedora / openSUSE
sudo dnf install ./voice-type-*-1.x86_64.rpm

# Ubuntu 24.04+ / Debian 13+
sudo apt install ./voice-type_*_amd64.deb
```

On first install, add your user to the `input` group, **log out and log back in**, then download a model and enable the user service:

```bash
sudo usermod -aG input "$USER"   # log out and back in to take effect
voice-type download-model -source hf-mirror
voice-type service install
voice-type doctor
```

### Option 2: One-Line Installer / Upgrader (Recommended for Bazzite / Immutable Desktops)

Automatically downloads and verifies the latest GitHub Release archive, links `~/.local/bin/voice-type`, checks dependencies, and registers/starts `voice-type.service` via `systemd --user` (preserves existing `config.json` and downloaded models):

```bash
curl -fsSL https://raw.githubusercontent.com/wilksu/voice-type/main/scripts/install.sh | bash
```

Optional flags for offline archives, selecting `Qwen3-ASR-0.6B`, or skipping model download:

```bash
# Install or upgrade from a local tarball
bash scripts/install.sh --tarball dist/voice-type-linux-amd64.tar.gz

# First-time install using Qwen3-ASR-0.6B as the default engine
bash scripts/install.sh --engine qwen3-asr

# Skip model download if you already placed models manually
bash scripts/install.sh --skip-model
```

### Option 3: Manual Installation from Archive

```bash
# 1. Download from GitHub Releases and extract (or use local dist/voice-type-linux-amd64.tar.gz)
mkdir -p ~/.local/opt ~/.local/bin
tar -xzf voice-type-linux-amd64.tar.gz -C ~/.local/opt/
ln -sfn ~/.local/opt/voice-type/voice-type ~/.local/bin/voice-type

# 2. Verify dependencies and permissions
voice-type doctor

# 3. Prepare an ASR model (CLI download, or place files manually as documented below)
voice-type download-model -source hf-mirror
# Or for Qwen3-ASR-0.6B:
# voice-type download-model -engine qwen3-asr -source hf-mirror
# voice-type init-config -engine qwen3-asr

# 4. Install and start the systemd user service
voice-type service install
```

## Quick Start & Settings UI

Once `voice-type.service` is running, dictate into any Wayland text field:

1. **Hold the hotkey and speak**: Default hotkey is **`Right Alt` (`KEY_RIGHTALT`)** in push-to-talk mode. A green adaptive waveform capsule appears near the bottom of your screen (switchable to toggle mode or `F13`–`F24` mouse side buttons in Settings).
2. **Release to transcribe & paste**: The capsule turns blue while transcribing, then pastes the result into the active window and restores your previous clipboard after `350ms` (without cluttering KDE Klipper history).
3. **Open the WebUI anytime**: Click the system tray icon or run `voice-type settings` to change hotkeys, switch engines, edit hotwords, or test an HTTP ASR endpoint (changes hot-reload immediately; the local web server auto-shuts down after 5 minutes of inactivity):

<p align="center">
  <img src="docs/images/settings-webui.png" alt="voice-type Web Settings UI" width="640" />
</p>

> For troubleshooting, run `voice-type doctor` or inspect the persistent log at `~/.local/state/voice-type/voice-type.log`.

## Supported ASR Engines & Model Setup

`voice-type` supports **3 engines (5 backend modes)**. You can switch between them in `~/.config/voice-type/config.json` or `voice-type settings` with live hot-reload.

> **How to obtain models**:
> - **Local ONNX models (`sensevoice`, `qwen3-asr`)**: Download automatically via `voice-type download-model` (`-source modelscope` or `-source hf-mirror`), **or** download manually from Hugging Face / mirrors and place them into the default directory (auto-detected with zero config), or point `asr.model_dir` in `config.json` to any custom path.
> - **Local GPU GGUF (`http-asr` + `llama-server`)**: Download the `.gguf` + `mmproj` pair manually into the GGUF folder, then manage the Vulkan container with `voice-type asr-server`.
> - **Remote / LAN API (`http-asr` + `openai` / `whisper`)**: Zero local model files required; configure the endpoint URL and API key.

### Comparison Matrix

| Engine (`asr.engine`) | Protocol / Runtime | Supported Models & Default Quant | CLI Auto-Download | Default Local Directory | Hotwords (`hotwords.txt`) | Best For |
| :--- | :--- | :--- | :--- | :--- | :---: | :--- |
| **`sensevoice`** (default) | Local ONNX (in-process CPU) | `SenseVoice-Small` INT8 / FP32 (~229 MB) | `voice-type download-model` | `~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/` | No | Zero container overhead, low-RAM / CPU-only machines |
| **`qwen3-asr`** | Local ONNX (in-process CPU) | `Qwen3-ASR-0.6B` INT8 / FP32 (~942 MB, ~2.5 GiB peak RAM) | `voice-type download-model -engine qwen3-asr` | `~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/` | Yes | Higher bilingual accuracy & punctuation without a GPU |
| **`http-asr`** (`llama-chat`) | External `llama-server` (Vulkan GPU) | `Qwen3-ASR-1.7B` GGUF + `mmproj` (`Q8_0` recommended, ~2.4 GiB; ~3.2 GiB VRAM + ~0.5 GiB RAM) | Manual GGUF download | `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/` | Yes | **Best desktop experience with iGPU/dGPU**: ~100–250ms latency + top accuracy |
| **`http-asr`** (`openai`) | External OpenAI `/v1/audio/transcriptions` | Any compatible model (default `whisper-1`) | None needed | None needed | Yes (`prompt`) | OpenAI / Groq / SiliconFlow / `faster-whisper-server` / `Speaches` |
| **`http-asr`** (`whisper`) | External `whisper.cpp` `/inference` | Any `ggml` Whisper model | None needed | None needed | Yes (`prompt`) | Existing `whisper-server` deployments |

> Long recordings are automatically split at silence boundaries and stitched together (`qwen3-asr`: 18s chunks; `http-asr`: 30s chunks).

---

### 1. `sensevoice` (Fast Local CPU, Default)

- **CLI Download**:
  ```bash
  voice-type download-model                      # ModelScope (default)
  voice-type download-model -source hf-mirror    # Hugging Face mirror
  ```
- **Manual Placement**: Download from either source and place into `~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/` (`model.int8.onnx` or `model.onnx`):
  - Hugging Face: `https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17` (`hf-mirror.com` mirror available)
  - ModelScope: `https://modelscope.cn/models/gomodels/sherpa`
  ```text
  ~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/
  ├── model.int8.onnx   # or model.onnx
  └── tokens.txt
  ```

### 2. `qwen3-asr` (High-Accuracy Local CPU ONNX)

- **CLI Download** (~**942 MB** on disk, ~**2.4–2.6 GiB** peak RAM):
  ```bash
  voice-type download-model -engine qwen3-asr                   # ModelScope
  voice-type download-model -engine qwen3-asr -source hf-mirror # Hugging Face mirror
  voice-type settings                                           # Or set engine="qwen3-asr" in config.json
  ```
- **Manual Placement**: Place files into `~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/`:
  - Hugging Face: `https://huggingface.co/csukuangfj2/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25` (`hf-mirror.com` mirror available)
  - ModelScope: `https://modelscope.cn/models/zengshuishui/Qwen3-ASR-onnx` (Note: if downloading manually from ModelScope, move the 3 `.onnx` files out of `model_0.6B/` directly into the model root directory)
  ```text
  ~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/
  ├── conv_frontend.onnx
  ├── encoder.int8.onnx   # or encoder.onnx
  ├── decoder.int8.onnx   # or decoder.onnx
  └── tokenizer/
      ├── vocab.json
      ├── merges.txt
      ├── config.json
      ├── tokenizer_config.json
      ├── preprocessor_config.json
      └── chat_template.json
  ```
- **Memory Tip**: Keep `asr.idle_unload_sec: 600` (unloads the model automatically after 10 minutes of inactivity).

### 3. `http-asr` — Mode A: Local Vulkan GPU `Qwen3-ASR-1.7B` GGUF (`asr-server` / Compose)

Runs a decoupled `llama-server` Vulkan GPU container so the main `voice-type` daemon stays tiny and independent of container restarts.

#### Runtime Footprint & Memory Guardrails

- **Typical Resource Usage**:
  - `voice-type` core (daemon + `hud.py` overlay + `ydotoold`): ~**60–80 MiB** RAM, 0 VRAM, near-zero idle CPU.
  - `voice-type-asr-server` (`Qwen3-ASR-1.7B-Q8_0` Vulkan): ~**3.2 GiB** VRAM + **450–500 MiB** RAM (requires ≥4 GiB available VRAM).
- **Built-In Memory Guardrails** (enabled in both `voice-type asr-server` and `compose.yaml`):
  - **`--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`** plus **`"cache_prompt": false`** in HTTP payloads: disables `llama-server`'s default `8192 MiB` prompt cache so unique audio utterances do not accumulate KV states in host RAM/Swap.
  - **`--threads-http 2` + `MALLOC_ARENA_MAX=2`**: bounds HTTP worker threads and glibc arenas to avoid heap fragmentation on high-core CPUs.
  - **`--memory 3g --memory-swap 3g`** (`mem_limit: 3g` / `memswap_limit: 3g` in Compose): hard `3 GiB` container memory cap with zero host Swap.
- **Self-Hosted `llama-server` Note**: If launching `llama-server` manually, always include `--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`.

#### Prerequisites & Manual GGUF Download (~2.4 GiB total)

- **Container Runtime**: `podman` (recommended on Fedora / Bazzite) or `docker`
  - Image: `ghcr.io/ggml-org/llama.cpp:server-vulkan` (China mirror: `ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan`)
- **GPU**: Vulkan device `/dev/dri` (AMD / Intel iGPU & dGPU work out of the box; proprietary NVIDIA containers require NVIDIA Container Toolkit / CDI or a CUDA image)
- **GGUF Model Files** (`voice-type download-model` only handles ONNX, not GGUF):
  - Official Hugging Face repo: <https://huggingface.co/ggml-org/Qwen3-ASR-1.7B-GGUF>
  - Mirror: <https://hf-mirror.com/ggml-org/Qwen3-ASR-1.7B-GGUF>
  - Place both files in `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/` (for other quants such as `BF16` or `Q4_K_M`, override via `-model-file` / `-mmproj-file` or `VOICE_TYPE_GGUF_MODEL` / `VOICE_TYPE_GGUF_MMPROJ`):
  ```text
  ~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/
  ├── Qwen3-ASR-1.7B-Q8_0.gguf         # Main decoder weights (~2.0 GiB)
  └── mmproj-Qwen3-ASR-1.7B-Q8_0.gguf  # Audio projector (~339 MiB, required)
  ```

#### Built-In One-Command Service Management (Recommended)

No `compose` plugin needed — manage both the container and `systemd --user` autostart (`voice-type-asr-server.service`) directly:

```bash
# 1. Verify podman/docker, /dev/dri, and both GGUF files
voice-type asr-server check

# 2. Install & start autostart service, switch config.json to http-asr, and reload voice-type
voice-type asr-server install -activate

# 3. Verify everything is healthy
voice-type doctor
```

Common management commands (`start`/`stop` also work standalone without `install`):

```bash
voice-type asr-server status      # Check systemd unit, container, and /health
voice-type asr-server logs        # Follow container logs
voice-type asr-server restart     # Restart ASR server
voice-type asr-server stop        # Stop and clean up container
voice-type asr-server uninstall   # Remove autostart service & container (keeps GGUF files)
```

> Override defaults with `-image`, `-model-dir`, `-model-file`, `-mmproj-file`, `-port`, or env vars `VOICE_TYPE_ASR_IMAGE` and `VOICE_TYPE_CONTAINER_ENGINE`.

#### Alternative: Compose Template

A ready-to-use Compose file is provided at [`deploy/asr-server/compose.yaml`](deploy/asr-server/compose.yaml) (`--host 127.0.0.1`, read-only model mount, `-np 1`, `--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`, `--threads-http 2`, `MALLOC_ARENA_MAX=2`, `3g` memory/swap cap, `--no-webui`, healthcheck, log rotation):

```bash
podman compose -f deploy/asr-server/compose.yaml up -d
# or with Docker:
docker compose -f deploy/asr-server/compose.yaml up -d
```

> Note: On rootless Podman, Compose `restart: unless-stopped` requires `podman-restart.service`; for native login autostart, use `voice-type asr-server install -activate`.

---

### 4. `http-asr` — Modes B & C: OpenAI-Compatible API or `whisper-server`

- **OpenAI `/v1/audio/transcriptions` compatible** (OpenAI, Groq, SiliconFlow, LAN `faster-whisper-server` / `Speaches`):
  - Select `http-asr` and protocol `OpenAI (/v1/audio/transcriptions)` in `voice-type settings`, fill in `http_model` (defaults to `whisper-1`) and `http_api_key`, and click **Test**:

```json
"asr": {
  "engine": "http-asr",
  "http_base_url": "https://api.openai.com/v1",
  "http_protocol": "openai",
  "http_model": "whisper-1",
  "http_api_key": "sk-...",
  "http_timeout_sec": 15.0,
  "language": "auto"
}
```

- **`whisper.cpp` native `whisper-server` (`/inference`)**:
  - Set `http_protocol` to `"whisper"` (or point `http_base_url` to `http://127.0.0.1:8080/inference`, which `auto` detects automatically).

---

## Hotwords, Punctuation & Optional LLM Polish

- **Hotwords (`~/.config/voice-type/hotwords.txt`)**:
  - Plain text, **one term per line**, `#` comments supported; up to **50** active terms, hot-reloaded without restart (supported by `qwen3-asr`, `http-asr`, and LLM polish; not supported by `sensevoice`).
  - Edit in `voice-type settings` or via CLI:

```bash
voice-type hotword list
voice-type hotword add Wayland PipeWire
voice-type learn PipeWire               # 'learn' is a shorthand alias for 'hotword add'
voice-type hotword remove PipeWire
```

- **Punctuation & Optional LLM Polish**:
  - `polish.strip_trailing_period`: defaults to `false` (preserves native ASR punctuation); enable if you prefer stripping trailing periods in chat while keeping `?`, `!`, and `…`.
  - `polish.enabled`: defaults to `false`; when enabled, sends ASR output to any OpenAI `/v1` Chat endpoint for homophone correction (reuses `hotwords.txt`, with a 30s cooldown fallback if unreachable).

## Uninstall

Removes `voice-type.service`, `voice-type-asr-server.service`, managed containers, stale `.ydotool_socket`, `~/.local/opt/voice-type`, `~/.local/bin/voice-type`, extracted HUD scripts, and logs (preserves config and models by default):

```bash
# Standard uninstall (keeps ~/.config/voice-type and ~/.local/share/voice-type/models)
bash scripts/uninstall.sh

# Full purge (also deletes config and local models)
bash scripts/uninstall.sh --purge
```

## Key Configuration Options

- `asr.model_dir`: Optional custom model directory; when empty, defaults to `~/.local/share/voice-type/models/<model>/` for the active engine.
- `asr.idle_unload_sec`: Default `600` (unloads local `sensevoice` / `qwen3-asr` after 10 min idle; `0` keeps it loaded).
- `asr.num_threads`: Default `0` (auto-sized from CPU cores and total RAM, capped at `8`).
- `hotkey.key`: Supports modifier keys (`KEY_RIGHTALT`, etc.) and `KEY_F13`–`KEY_F24` (mapping a mouse side button to `KEY_F13` avoids `Alt` focusing browser/Electron menus).

## Daily CLI Commands

```bash
voice-type settings             # Open on-demand WebUI settings (auto-closes after 5 min idle)
voice-type doctor               # Check dependencies, input devices, and ASR connectivity
voice-type hotword list         # Manage hotwords (list / add / remove / learn)
voice-type service status       # Check core daemon status
voice-type service logs         # Follow core daemon logs (journald)
voice-type service restart      # Restart core daemon
voice-type service stop         # Stop core daemon
voice-type asr-server status    # Check optional GPU GGUF ASR server status
```

## Build from Source

```bash
bash scripts/package.sh
```

## License

This project is licensed under the **[MIT + NO CLAUDE License (MITNC-1.0)](LICENSE)** (`SPDX-License-Identifier: LicenseRef-MITNC-1.0`).

- Grants standard MIT-style permissive rights (use, copy, modify, distribute, and commercial use) to everyone **except** Anthropic, PBC and its affiliates, systems, crawlers, and training/evaluation pipelines.
- Expressly reserves text and data mining (TDM) rights against excluded parties.
- Note: This is a **source-available** license, not an OSI-approved open-source license. See [LICENSE](LICENSE) for full terms.
