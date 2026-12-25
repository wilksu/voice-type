# voice-type

**中文** | [English](README.en.md)

本地中英双语（含中英混输）Linux Wayland 后台语音输入服务，专为 **KDE Plasma / Bazzite** 等 Wayland 桌面打造，支持 `SenseVoice-Small` CPU 极速识别、`Qwen3-ASR-0.6B` 本地 ONNX 识别，以及基于 `http-asr` 的外部 HTTP 推理服务（本地 Vulkan GPU `Qwen3-ASR-1.7B` GGUF、OpenAI 兼容接口或 `whisper-server`），并内置低干扰剪贴板上屏、自适应波形悬浮胶囊与动态热词支持。

## 目录结构

```text
voice-type/
├── go/                  # Go 主程序源码（含按需 Web 设置页与 LayerShell HUD）
├── deploy/
│   └── asr-server/
│       └── compose.yaml # 可选 GPU GGUF 识别服务 Compose 模板
├── docs/
│   └── images/          # README 截图资源
├── packaging/           # nFPM 打包配置（.deb / .rpm 与 udev 规则）
├── scripts/
│   ├── package.sh       # 一键测试并打绿色发布包
│   ├── install.sh       # 一键安装 / 平滑升级脚本
│   └── uninstall.sh     # 干净卸载脚本（可选 --purge）
├── LICENSE              # MITNC-1.0 协议
├── README.md            # 中文文档
├── README.en.md         # English documentation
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
# 1. 将当前用户加入 input 组
sudo usermod -aG input "$USER"

# 2. 添加 udev 规则授予 input 组读写 /dev/uinput 权限并立即生效
echo 'KERNEL=="uinput", GROUP="input", MODE="0660", OPTIONS+="static_node=uinput"' | sudo tee /etc/udev/rules.d/80-uinput.rules
sudo udevadm control --reload-rules
sudo udevadm trigger /dev/uinput
```

> **重要**：执行 `usermod -aG input "$USER"` 后**必须注销并重新登录（或重启）**，用户组权限才会生效；否则 `voice-type doctor` 会提示 `NO READABLE KEYBOARDS`，无法监听全局热键。

## 安装与升级

### 方式一：发行版原生安装包（`.rpm` / `.deb`，传统桌面推荐）

从 [GitHub Releases](https://github.com/wilksu/voice-type/releases) 下载对应版本的 `.rpm` 或 `.deb` 包，会自动声明系统依赖并写入 `/etc/udev/rules.d/80-uinput.rules`：

```bash
# Fedora / openSUSE
sudo dnf install ./voice-type-*-1.x86_64.rpm

# Ubuntu 24.04+ / Debian 13+
sudo apt install ./voice-type_*_amd64.deb
```

首次安装后加入 `input` 组并**注销重登**，再以普通用户初始化模型与自启服务：

```bash
sudo usermod -aG input "$USER"   # 注销重新登录后生效
voice-type download-model        # 或参考下文手动放模型
voice-type service install
voice-type doctor
```

### 方式二：一键脚本安装 / 升级（Bazzite / 不可变系统推荐）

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

# 已手动放好模型时可跳过下载
bash scripts/install.sh --skip-model
```

### 方式三：手动从压缩包安装

```bash
# 1. 从 GitHub Releases 下载并解压到用户目录（或使用本地 dist/voice-type-linux-amd64.tar.gz）
mkdir -p ~/.local/opt ~/.local/bin
tar -xzf voice-type-linux-amd64.tar.gz -C ~/.local/opt/
ln -sfn ~/.local/opt/voice-type/voice-type ~/.local/bin/voice-type

# 2. 检查系统依赖与权限（确保已重新登录使 input 组生效，且具备 pw-record / wl-copy / ydotool）
voice-type doctor

# 3. 准备模型（命令行自动下载，或参考下文手动下载放到对应目录）
voice-type download-model
# 如需改用 Qwen3-ASR-0.6B：
# voice-type download-model -engine qwen3-asr
# voice-type init-config -engine qwen3-asr

# 4. 安装并启动 systemd 用户级开机自启服务
voice-type service install
```

## 快速上手与设置界面

服务启动后即可在任意 Wayland 应用输入框中使用：

1. **按住快捷键说话**：默认按住 **`右 Alt`（`KEY_RIGHTALT`）** 开始录音，屏幕底部弹出绿色自适应波形悬浮胶囊（可在设置页切换为按键开关模式，或改用 `F13`–`F24` 鼠标侧键）。
2. **松开自动上屏**：松开按键后胶囊切换为蓝色识别波形，识别完成后自动通过剪贴板粘贴到当前焦点窗口，并在 `350ms` 后自动恢复原剪贴板（不污染 KDE Klipper 历史）。
3. **随时打开 Web 设置页**：点击系统托盘图标或终端运行 `voice-type settings` 即可在浏览器中调整热键、切换识别引擎、编辑热词与测试 HTTP ASR 连接（热重载即时生效，5 分钟无操作自动关闭）：

<p align="center">
  <img src="docs/images/settings-webui.png" alt="voice-type Web 设置界面" width="640" />
</p>

> 遇到异常时，先运行 `voice-type doctor` 自检，或查看持久化日志 `~/.local/state/voice-type/voice-type.log`。

## 语音识别模型与接入方式

当前共支持 **3 种引擎（5 种接入方式）**，均可在 `~/.config/voice-type/config.json` 或 `voice-type settings` 页面中切换（热重载生效，无需重启服务）。

> **模型获取说明**：
> - **本地 ONNX 模型（`sensevoice`、`qwen3-asr`）**：既支持 `voice-type download-model` 命令行一键下载（支持 `-source modelscope` 国内默认源 / `-source hf-mirror` 镜像源），也支持**手动下载后直接放到默认目录**（零配置自动识别），或在 `config.json` 中通过 `asr.model_dir` 指定任意自定义目录。
> - **本机 GPU GGUF 模型（`http-asr` + `llama-server`）**：需自行下载 `.gguf` + `mmproj` 两个文件放到指定目录，再用 `voice-type asr-server` 一键托管容器。
> - **远端 / 局域网 API（`http-asr` + `openai` / `whisper`）**：本机零模型下载，填入接口地址即可使用。

### 一览对比

| 引擎 (`asr.engine`) | 协议 / 模型形态 | 支持模型与默认量化 | 命令行自动下载 | 手动存放默认目录 | 热词 (`hotwords.txt`) | 适用场景 |
| :--- | :--- | :--- | :--- | :--- | :---: | :--- |
| **`sensevoice`**（默认） | 本地 ONNX（进程内 CPU） | `SenseVoice-Small` INT8 / FP32（~229 MB） | `voice-type download-model` | `~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/` | 不支持 | 零容器依赖、低配机 / 无独显日常使用 |
| **`qwen3-asr`** | 本地 ONNX（进程内 CPU） | `Qwen3-ASR-0.6B` INT8 / FP32（~942 MB，峰值 ~2.5 GiB 内存） | `voice-type download-model -engine qwen3-asr` | `~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/` | 支持 | 无独显但追求更强中英混输与标点精度 |
| **`http-asr`** (`llama-chat`) | 外部 `llama-server`（Vulkan GPU） | `Qwen3-ASR-1.7B` GGUF + `mmproj`（推荐 `Q8_0`，~2.4 GiB，~3.2 GiB 显存 + ~0.5 GiB 内存） | 不适用（需手动下载 GGUF） | `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/` | 支持 | **有核显/独显桌面首选**：~100–250ms 低延迟 + 高精度 |
| **`http-asr`** (`openai`) | 外部 OpenAI `/v1/audio/transcriptions` | 任意兼容模型（默认 `whisper-1`） | 无需本地模型 | 无需本地目录 | 支持（`prompt`） | 接入 OpenAI / Groq / 硅基流动 / `faster-whisper-server` / `Speaches` |
| **`http-asr`** (`whisper`) | 外部 `whisper.cpp` `/inference` | 任意 `ggml` Whisper 模型 | 无需本地模型 | 无需本地目录 | 支持（`prompt`） | 已有 `whisper-server` 服务时直接接入 |

> 超过分段阈值的长录音均由内置静音切片自动分段识别并拼接（`qwen3-asr` 18s 分段，`http-asr` 30s 分段）。

---

### 1. `sensevoice`（本地 CPU 极速，默认）

- **命令行下载**：
  ```bash
  voice-type download-model                      # 默认 ModelScope 国内源
  voice-type download-model -source hf-mirror    # 官方仓库 hf-mirror 镜像源
  ```
- **手动下载与目录结构**：从以下任一来源下载后，放到 `~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/`（`model.int8.onnx` 或 `model.onnx` 二选一均可）：
  - ModelScope：`https://modelscope.cn/models/gomodels/sherpa`
  - Hugging Face 官方：`https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`（国内镜像：`https://hf-mirror.com/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17`）
  ```text
  ~/.local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/
  ├── model.int8.onnx   # 或 model.onnx
  └── tokens.txt
  ```

### 2. `qwen3-asr`（本地 CPU 高精度 ONNX）

- **命令行下载**（总下载体积约 **942 MB**，加载后峰值内存约 **2.4–2.6 GiB**）：
  ```bash
  voice-type download-model -engine qwen3-asr                   # 默认 ModelScope 源
  voice-type download-model -engine qwen3-asr -source hf-mirror # 官方 hf-mirror 源
  voice-type settings                                           # 或在 config.json 中设 engine="qwen3-asr"
  ```
- **手动下载与目录结构**：放到 `~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/`：
  - Hugging Face 官方：`https://huggingface.co/csukuangfj2/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25`（国内镜像：`https://hf-mirror.com/csukuangfj2/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25`）
  - ModelScope 社区源：`https://modelscope.cn/models/zengshuishui/Qwen3-ASR-onnx`（注意：手动从 ModelScope 下载时，需将 `model_0.6B/` 下的 3 个 `.onnx` 文件移到模型根目录，不要保留 `model_0.6B/` 这一层子目录）
  ```text
  ~/.local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8/
  ├── conv_frontend.onnx
  ├── encoder.int8.onnx   # 或 encoder.onnx
  ├── decoder.int8.onnx   # 或 decoder.onnx
  └── tokenizer/
      ├── vocab.json
      ├── merges.txt
      ├── config.json
      ├── tokenizer_config.json
      ├── preprocessor_config.json
      └── chat_template.json
  ```
- **内存提示**：建议保持 `asr.idle_unload_sec: 600`（闲置 10 分钟自动卸载模型释放内存）。

### 3. `http-asr` — 方式 A：本机 GPU `Qwen3-ASR-1.7B` GGUF（`asr-server` / Compose）

`voice-type` 通过独立解耦的 `llama-server`（Vulkan GPU）容器提供 1.7B 模型推理，主守护进程本身几乎零内存占用且不绑定容器生命周期。

#### 运行资源与内存保护

- **实际资源开销**：
  - `voice-type` 本体（守护进程 + `hud.py` 浮窗 + `ydotoold`）：合计约 **60–80 MiB** 内存，0 显存，待机几乎 0 CPU。
  - `voice-type-asr-server`（`Qwen3-ASR-1.7B-Q8_0` Vulkan）：约 **3.2 GiB** 显存 + **450–500 MiB** 内存（需 ≥4 GiB 可用显存）。
- **默认内置的内存防护**（`voice-type asr-server` 与 `compose.yaml` 均已启用）：
  - **`--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`**，且 HTTP 请求体显式携带 **`"cache_prompt": false`**：禁用 `llama-server` 默认的 `8192 MiB` 内存 prompt 缓存，防止每次音频输入不断堆积 KV 状态吃满宿主机内存与 Swap。
  - **`--threads-http 2` + `MALLOC_ARENA_MAX=2`**：限制 HTTP 线程池与 glibc 内存 arena 数量，减少高核数 CPU 上的堆碎片。
  - **`--memory 3g --memory-swap 3g`**（Compose 中为 `mem_limit: 3g` / `memswap_limit: 3g`）：容器内存硬上限 `3 GiB` 且禁止使用宿主机 Swap。
- **自建外部 `llama-server` 提示**：如手动启动 `llama-server` 供 `http-asr` 调用，请务必加上 `--cache-ram 0 --no-cache-prompt --no-cache-idle-slots`。

#### 依赖与模型准备（总计约 2.4 GiB，需手动下载）

- **容器运行时**：`podman`（Fedora / Bazzite 推荐）或 `docker`
  - 推理镜像：`ghcr.io/ggml-org/llama.cpp:server-vulkan`（国内可用 `ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan`）
- **GPU 设备**：宿主机可用的 Vulkan 设备 `/dev/dri`（AMD / Intel 核显与独显免配即用；纯 NVIDIA 闭源驱动容器需另配 NVIDIA Container Toolkit / CDI 或改用 CUDA 镜像）
- **GGUF 模型文件**（`voice-type download-model` 仅负责 ONNX，不下载 GGUF）：
  - Hugging Face 官方仓库：<https://huggingface.co/ggml-org/Qwen3-ASR-1.7B-GGUF>
  - 国内镜像：<https://hf-mirror.com/ggml-org/Qwen3-ASR-1.7B-GGUF>
  - 下载后将以下两个文件放到 `~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/`（如使用 `BF16` / `Q4_K_M` 等其他量化文件名，可通过 `-model-file` / `-mmproj-file` 或环境变量 `VOICE_TYPE_GGUF_MODEL` / `VOICE_TYPE_GGUF_MMPROJ` 指定）：
  ```text
  ~/.local/share/voice-type/models/qwen3-asr-1.7b-gguf/
  ├── Qwen3-ASR-1.7B-Q8_0.gguf         # 主解码器权重（~2.0 GiB）
  └── mmproj-Qwen3-ASR-1.7B-Q8_0.gguf  # 音频编码投影文件（~339 MiB，缺一不可）
  ```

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

除 `llama-server` 外，`engine: "http-asr"` 还支持本机零模型下载、直接调用外部 HTTP 服务（可在 `voice-type settings` 页直接填入并点击「测试」验证连通性）：

- **OpenAI `/v1/audio/transcriptions` 兼容接口**（如 OpenAI、Groq、硅基流动、局域网 `faster-whisper-server` / `Speaches`）：
  - 在设置页选择引擎 `http-asr`、接口协议选 `OpenAI (/v1/audio/transcriptions)`，填入 `模型名称`（`http_model`，未填默认发送 `whisper-1`）与 `API Key`（`http_api_key`）。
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

- `asr.model_dir`：可选自定义模型目录路径；留空时自动使用所选引擎对应的默认目录 `~/.local/share/voice-type/models/<model>/`。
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

## 许可证

本项目采用 **[MIT + NO CLAUDE License (MITNC-1.0)](LICENSE)**（`SPDX-License-Identifier: LicenseRef-MITNC-1.0`）。

- 对除 Anthropic 以外的所有个人、高校、企业和组织，授权范围与标准 MIT 协议基本一致（可自由使用、修改、分发和商用）。
- 明确排除 Anthropic, PBC 及其关联方与 AI 系统/爬虫的访问、训练与使用，并保留文本与数据挖掘（TDM）权利。
- 注：该协议属于**源码可用（Source-Available）**协议，并非 OSI 认证开源协议；完整条款请查阅 [LICENSE](LICENSE)。
