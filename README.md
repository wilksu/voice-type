# voice-type

本地中英双语（含中英混输）Linux Wayland 后台语音输入服务，专为 **KDE Plasma / Bazzite** 等 Wayland 桌面打造，支持 `SenseVoice-Small` CPU 极速识别、`Qwen3-ASR-0.6B` 本地 ONNX 识别，以及基于 `http-asr` 的外部 HTTP 推理服务（本地 Vulkan GPU `Qwen3-ASR-1.7B` GGUF、OpenAI 兼容接口或 `whisper-server`），并内置低干扰剪贴板上屏与热词支持。

## 目录结构

```text
voice-type/
├── go/                  # Go 主程序源码（含按需 Web 设置页与 LayerShell HUD）
├── deploy/
│   └── asr-server/
│       └── compose.yaml # 可选 GPU GGUF 识别服务 Compose 模板
├── scripts/
│   ├── package.sh       # 一键测试并打绿色发布包
│   ├── install.sh       # 一键安装 / 平滑升级脚本
│   └── uninstall.sh     # 干净卸载脚本（可选 --purge）
└── dist/                # 编译产物（voice-type/ 与 voice-type-linux-amd64.tar.gz）
```

## 支持平台与桌面兼容

- **平台要求**：目前仅支持 **`Linux x86_64` + Wayland + PipeWire + systemd**（不支持 `arm64`、Linux X11、macOS、Windows）。
- **Wayland 桌面兼容性**：
  - **KDE Plasma 6 / Bazzite**：完整支持（系统托盘、`GtkLayerShell` 无焦点纯波形 HUD、`wl-copy --sensitive` 屏蔽 Klipper 历史）。
  - **Hyprland / Sway / Niri**：核心语音输入与 `GtkLayerShell` 波形 HUD 完整支持（系统托盘需状态栏支持 SNI）。
  - **GNOME Wayland**：核心语音输入可用；GNOME 不支持 `LayerShell`（自动降级为提示音），系统托盘需安装 AppIndicator 扩展。

## 系统依赖与权限配置

### 1. 各发行版依赖安装

- **必需**：`pw-record`（PipeWire）、`wl-copy`/`wl-paste`（`wl-clipboard`）、`ydotool >= 1.0`（含 `ydotoold`）
- **可选 HUD**：`python3` + `PyGObject (GTK 3 + GtkLayerShell)`（缺失时自动降级为 KDE OSD 或提示音）

```bash
# Fedora
sudo dnf install -y pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell

# Bazzite / Fedora Silverblue / Kinoite (Atomic 不可变系统)
sudo rpm-ostree install pipewire-utils wl-clipboard ydotool python3-gobject gtk3 gtk-layer-shell

# Arch Linux
sudo pacman -S --needed pipewire wl-clipboard ydotool python-gobject gtk3 gtk-layer-shell

# Ubuntu / Debian（注意：Ubuntu 22.04 / Debian 12 默认源中的 ydotool 为 0.1.x 旧版，需自行安装 ydotool >= 1.0 以提供 ydotoold）
sudo apt update && sudo apt install -y pipewire-bin wl-clipboard ydotool python3-gi gir1.2-gtk-3.0 gir1.2-gtklayershell-0.1
```

### 2. 配置输入设备权限（首次安装必需）

守护进程需要读取 `/dev/input/event*` 监听全局热键，并通过 `/dev/uinput` 驱动 `ydotoold` 模拟 `Ctrl+V`：

```bash
# 1. 将当前用户加入 input 组（执行后需注销并重新登录生效）
sudo usermod -aG input "$USER"

# 2. 添加 udev 规则授予 input 组读写 /dev/uinput 权限并立即生效
echo 'KERNEL=="uinput", GROUP="input", MODE="0660", OPTIONS+="static_node=uinput"' | sudo tee /etc/udev/rules.d/80-uinput.rules
sudo udevadm control --reload-rules
sudo udevadm trigger /dev/uinput
```

## 安装与升级

### 方式一：一键脚本安装 / 升级（推荐）

从 GitHub Releases 自动下载校验包、创建 `~/.local/bin/voice-type` 软链接、检测依赖并注册启动 `systemd --user` 服务（保留已有 `config.json` 与已下载模型；首次安装若无配置文件，会自动按 `--engine` 初始化）：

```bash
curl -fsSL https://raw.githubusercontent.com/wilksu/voice-type/main/scripts/install.sh | bash
```

若使用本地打包产物或直接指定 `Qwen3-ASR-0.6B` 模型：

```bash
# 本地离线安装包升级/安装
bash scripts/install.sh --tarball dist/voice-type-linux-amd64.tar.gz

# 首次安装直接采用 Qwen3-ASR-0.6B（自动下载模型并写入默认引擎配置）
bash scripts/install.sh --engine qwen3-asr
```

### 方式二：手动从压缩包安装

```bash
# 1. 从 GitHub Releases 下载并解压到用户目录（或使用本地 dist/voice-type-linux-amd64.tar.gz）
mkdir -p ~/.local/opt ~/.local/bin
tar -xzf voice-type-linux-amd64.tar.gz -C ~/.local/opt/
ln -sfn ~/.local/opt/voice-type/voice-type ~/.local/bin/voice-type

# 2. 检查系统依赖与权限（确保在 input 组且有 pw-record / wl-copy / ydotool）
voice-type doctor

# 3. 下载默认 SenseVoice-Small INT8 语音模型（默认 ModelScope 国内源）
voice-type download-model
# 或改用 Qwen3-ASR-0.6B 并初始化配置：
# voice-type download-model -engine qwen3-asr
# voice-type init-config -engine qwen3-asr

# 4. 安装并启动 systemd 用户级开机自启服务
voice-type service install
```

## 语音识别模型与接入方式

当前共支持 **3 种引擎（5 种接入方式）**，均可在 `~/.config/voice-type/config.json` 或 `voice-type settings` 页面中切换（热重载生效，无需重启服务）。

### 一览对比

| 引擎 (`asr.engine`) | 协议 / 模型形态 | 默认模型与量化 | 模型体积 / 内存开销 | 热词 (`hotwords.txt`) | 适用场景 |
| :--- | :--- | :--- | :--- | :---: | :--- |
| **`sensevoice`**（默认） | 本地 ONNX（进程内 CPU） | `SenseVoice-Small` INT8 | 约 **229 MB** 磁盘 / 轻内存 | 不支持 | 零容器依赖、低配机 / 无独显日常使用 |
| **`qwen3-asr`** | 本地 ONNX（进程内 CPU） | `Qwen3-ASR-0.6B` INT8 | 约 **942 MB** 磁盘 / ~2.4–2.6 GiB 内存 | 支持 | 无独显但追求更强中英混输与标点精度 |
| **`http-asr`** (`llama-chat`) | 外部 `llama-server`（Vulkan GPU） | `Qwen3-ASR-1.7B-Q8_0.gguf` + `mmproj` | 约 **2.4 GiB** 磁盘 / ~3.2 GiB 显存 + ~0.5 GiB 内存（硬上限 3 GiB / 禁 Swap） | 支持 | **有核显/独显桌面首选**：~100–250ms 低延迟 + 高精度 |
| **`http-asr`** (`openai`) | 外部 OpenAI `/v1/audio/transcriptions` | 任意云端或局域网模型（默认 `whisper-1`） | 本机零模型 | 支持（`prompt`） | 接入 OpenAI / Groq / 硅基流动 / `faster-whisper-server` / `Speaches` |
| **`http-asr`** (`whisper`) | 外部 `whisper.cpp` `/inference` | 任意 `ggml` Whisper 模型 | 本机零模型 | 支持（`prompt`） | 已有 `whisper-server` 服务时直接接入 |

> 超过分段阈值的长录音均由内置 VAD/静音切片自动分段识别并拼接（`qwen3-asr` 18s 分段，`http-asr` 30s 分段）。

---

### 1. `sensevoice`（本地 CPU 极速，默认）

- **默认模型**：`sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`（INT8，总下载体积约 **229 MB**）
- **存放路径**：`~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/`
- **必需文件**：`model.int8.onnx`（或 `model.onnx`）、`tokens.txt`
- **可靠来源与下载方式**（支持命令行自动下载，或手动下载上述文件后放入该目录）：
  - 国内默认源（`-source modelscope`）：`https://modelscope.cn/models/gomodels/sherpa`
  - 官方维护者镜像（`-source hf-mirror`，上游为 Hugging Face `csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`）：`https://hf-mirror.com/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`

```bash
voice-type download-model                      # 默认 ModelScope 国内源
voice-type download-model -source hf-mirror    # 官方仓库 hf-mirror 镜像源
```

### 2. `qwen3-asr`（本地 CPU 高精度 ONNX）

- **默认模型**：`sherpa-onnx-qwen3-asr-0.6B-int8`（INT8，总下载体积约 **942 MB**，加载后推理峰值内存约 **2.4–2.6 GiB**）
- **存放路径**：`~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/`
- **必需文件**：`conv_frontend.onnx`、`encoder.int8.onnx`、`decoder.int8.onnx` 与 `tokenizer/` 目录（含 `vocab.json`、`merges.txt`、`config.json`、`tokenizer_config.json`、`preprocessor_config.json`、`chat_template.json`）
- **可靠来源与下载方式**（文件较大请预留约 1 GB 空间与带宽；也支持手动下载后按上述结构放入该目录）：
  - 官方 sherpa-onnx 维护者源（`-source hf-mirror`，上游为 Hugging Face `csukuangfj2/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25`）：`https://hf-mirror.com/csukuangfj2/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25`
  - 国内默认加速源（`-source modelscope`，社区转存）：`https://modelscope.cn/models/zengshuishui/Qwen3-ASR-onnx`

```bash
voice-type download-model -engine qwen3-asr                  # 默认 ModelScope 源
voice-type download-model -engine qwen3-asr -source hf-mirror # 备选 hf-mirror 源
voice-type settings                                           # 或在 config.json 中设 engine="qwen3-asr"
```

- **内存提示**：建议保持 `asr.idle_unload_sec: 600`（闲置 10 分钟自动释放回操作系统）。

### 3. `http-asr` — 方式 A：本机 GPU `Qwen3-ASR-1.7B` GGUF（`asr-server` / Compose）

`voice-type` 通过独立解耦的 `llama-server`（Vulkan GPU）容器提供 1.7B 模型推理，主守护进程本身几乎零内存占用且不绑定容器生命周期。

#### 运行资源与内存保护

- **实际资源开销**：
  - `voice-type` 本体（守护进程 + `hud.py` 浮窗 + `ydotoold`）：合计约 **60–80 MiB** 内存，0 显存，待机几乎 0 CPU。
  - `voice-type-asr-server`（`Qwen3-ASR-1.7B-Q8_0` Vulkan）：约 **3.2 GiB** 显存 + **450–500 MiB** 内存（需 ≥4 GiB 可用显存）。
- **默认内置的内存防护**（`voice-type asr-server` 与 `compose.yaml` 均已启用）：
  - **`--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`**，且 HTTP 请求体显式携带 **`"cache_prompt": false`**：禁用 `llama-server` 默认的 `8192 MiB` 内存 prompt 缓存。语音识别每次音频输入都不同，若不关闭会持续缓存各段音频的 KV 状态直至把宿主机内存与 Swap 吃满。
  - **`--threads-http 2` + `MALLOC_ARENA_MAX=2`**：限制 HTTP 线程池与 glibc 内存 arena 数量，避免高核数 CPU 上产生大量 64 MiB 级独立堆碎片。
  - **`--memory 3g --memory-swap 3g`**（Compose 中为 `mem_limit: 3g` / `memswap_limit: 3g`）：容器内存硬上限 `3 GiB` 且禁止使用宿主机 Swap。
- **自建外部 `llama-server` 提示**：如不使用内置命令/Compose 而是手动启动 `llama-server` 供 `http-asr` 调用，请务必加上 `--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`。

#### 依赖与模型来源（总计约 2.4 GiB，需自行下载）

- **容器运行时**：`podman`（Fedora / Bazzite 推荐）或 `docker`
  - 推理镜像：`ghcr.io/ggml-org/llama.cpp:server-vulkan`（国内可用 `ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan`）
- **GPU 设备**：宿主机可用的 Vulkan 设备 `/dev/dri`（AMD / Intel 核显与独显免配即用；纯 NVIDIA 闭源驱动容器需另配 NVIDIA Container Toolkit / CDI 或改用 CUDA 镜像）
- **GGUF 模型文件**（`voice-type download-model` 仅负责 ONNX，不下载 GGUF；请自行下载以下两个文件并放入专用目录 `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/`）：
  - `Qwen3-ASR-1.7B-Q8_0.gguf`（主解码器权重，约 **2.0 GiB**）
  - `mmproj-Qwen3-ASR-1.7B-Q8_0.gguf`（音频编码投影文件，约 **339 MiB**，**缺一不可**）
  - **推荐官方来源**（`llama.cpp` 官方组织 `ggml-org` 维护）：
    - Hugging Face 官方仓库：<https://huggingface.co/ggml-org/Qwen3-ASR-1.7B-GGUF>
    - 国内镜像：<https://hf-mirror.com/ggml-org/Qwen3-ASR-1.7B-GGUF>
  - 下载后确认两个 `.gguf` 文件均已放到 `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/`，即可执行 `voice-type asr-server check` 校验。如使用其他量化文件名（例如 `BF16` / `Q4_K_M`），可通过 `-model-file` / `-mmproj-file` 或环境变量 `VOICE_TYPE_GGUF_MODEL` / `VOICE_TYPE_GGUF_MMPROJ` 指定。

#### 使用内置命令一键托管与激活（推荐）

无需安装额外的 `compose` 插件，可直接通过 `voice-type asr-server` 管理容器与 `systemd --user` 开机自启（`voice-type-asr-server.service`）：

```bash
# 1. 检查 podman/docker、/dev/dri 与双 GGUF 模型文件是否就绪
voice-type asr-server check

# 2. 注册开机自启服务 + 自动切换 config.json 为 http-asr 并重载 voice-type
voice-type asr-server install -activate

# 3. 确认全部就绪
voice-type doctor
```

常用运维命令（未使用 `install` 时也支持 `start`/`stop` 直接启停后台容器）：

```bash
voice-type asr-server status      # 查看 systemd、容器与 /health 状态
voice-type asr-server logs        # 查看实时日志
voice-type asr-server restart     # 重启服务
voice-type asr-server stop        # 停止服务并彻底清理容器实例
voice-type asr-server uninstall   # 卸载自启服务与容器（保留 GGUF 模型文件）
```

> 如处于国内网络环境，可通过 `-image ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan` 或环境变量 `VOICE_TYPE_ASR_IMAGE` 切换镜像；也支持 `-model-dir`、`-model-file`、`-mmproj-file`、`-port`、`VOICE_TYPE_CONTAINER_ENGINE` 覆盖默认值。

#### 或使用 Compose 模板

仓库提供了开箱即用的生产级模板 [`deploy/asr-server/compose.yaml`](deploy/asr-server/compose.yaml)（`--host 127.0.0.1`、只读挂载、`-np 1` 单并发省显存、`--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`、`--threads-http 2`、`MALLOC_ARENA_MAX=2`、`3g` 内存上限与禁 Swap、`--no-webui`、健康检查、日志轮转，国内镜像注释已写明）：

```bash
podman compose -f deploy/asr-server/compose.yaml up -d
# 或 Docker：
docker compose -f deploy/asr-server/compose.yaml up -d
```

> 注：在 rootless Podman 上，Compose 的 `restart: unless-stopped` 依赖系统启用 `podman-restart.service` 才能开机自启；如需原生的登录后自启，建议直接使用上面的 `voice-type asr-server install -activate`。

---

### 4. `http-asr` — 方式 B / C：接入 OpenAI 兼容 API 或 `whisper-server`

除 `llama-server` 外，`engine: "http-asr"` 还支持本机零模型下载、直接调用外部 HTTP 服务（可在 `voice-type settings` 页直接填入并点击“测试”验证连通性）：

- **OpenAI `/v1/audio/transcriptions` 兼容接口**（如 OpenAI、Groq、硅基流动、局域网 `faster-whisper-server` / `Speaches`）：
  - 在设置页选择引擎 `http-asr`、接口协议选 `OpenAI (/v1/audio/transcriptions)`，展开填入 `模型名称`（`http_model`，未填默认发送 `whisper-1`）与 `API Key`（`http_api_key`）。
  - 对应 `config.json` 示例：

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

- **`whisper.cpp` 原生 `whisper-server`（`/inference`）**：
  - 将 `http_protocol` 设为 `"whisper"`（或将 `http_base_url` 写成 `http://127.0.0.1:8080/inference`，`auto` 协议会根据路径后缀自动识别）。

---

## 热词、标点与可选 AI 润色

- **热词词库（`~/.config/voice-type/hotwords.txt`）**：
  - 纯文本格式，**每行一个词**，`#` 开头为注释；最多生效前 **50** 个词，修改后免重启立即生效（对 `qwen3-asr`、`http-asr` 以及开启时的 AI 润色生效；`sensevoice` 不支持热词；在本地 CPU `qwen3-asr` 0.6B 下建议保持词表精简，减少短句偶发回显）。
  - 支持在 Web 设置页直接编辑，或通过 CLI 管理：

```bash
voice-type hotword list
voice-type hotword add 黑盒 合入 PR
voice-type learn 黑盒                    # learn 为 hotword add 的快捷别名
voice-type hotword remove 黑盒
```

- **标点与可选 LLM 润色**：
  - `polish.strip_trailing_period`：默认 `false`（完整保留识别模型原生断句与句末标点）；聊天场景习惯不带末尾句号时，可在设置页开启，仅剥离句尾陈述句号（保留 `？?！!…`）。
  - `polish.enabled`：默认 `false`；开启后可将识别结果送入任意 OpenAI `/v1` Chat 接口做同音字二次纠错（自动复用 `hotwords.txt` 词表，服务不可达时触发 30 秒冷却跳过，不阻塞上屏）。

## 卸载

使用卸载脚本可干净移除 `voice-type.service` 与 `voice-type-asr-server.service`、管理容器、残留 `.ydotool_socket`、`~/.local/opt/voice-type`、`~/.local/bin/voice-type`、提取的 HUD 脚本与运行日志（默认保留配置与模型）：

```bash
# 常规卸载（保留 ~/.config/voice-type 配置与 ~/.local/share/voice-type/models 模型）
bash scripts/uninstall.sh

# 完全清理（连同配置与本地模型一并删除）
bash scripts/uninstall.sh --purge
```

## 常用配置说明

- `asr.idle_unload_sec`：默认 `600`（本地 `sensevoice` / `qwen3-asr` 闲置 10 分钟自动卸载模型释放内存；设 `0` 常驻内存）。
- `asr.num_threads`：默认 `0`（根据 CPU 核数与系统总内存自动定档，低配机限制为 `1–2` 线程，高配机上限 `8` 线程）。
- `hotkey.key`：除常用修饰键（如 `KEY_RIGHTALT`）外支持 `KEY_F13`–`KEY_F24`，可将鼠标侧键映射为 `KEY_F13` 以避免 `Alt` 抢占浏览器/Electron 菜单焦点。

## 日常管理命令

```bash
voice-type settings             # 按需打开 Web 设置页（5 分钟无操作自动关闭）
voice-type doctor               # 检查系统依赖、输入设备与识别服务连通性
voice-type hotword list         # 管理热词（list / add / remove / learn）
voice-type service status       # 查看核心语音输入服务运行状态
voice-type service logs         # 查看核心服务实时日志 (journald)
voice-type service restart      # 重启核心服务
voice-type service stop         # 停止核心服务
voice-type asr-server status    # 查看可选 GPU GGUF 识别服务状态
```

## 源码重新打包

```bash
bash scripts/package.sh
```
