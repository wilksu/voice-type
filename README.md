# voice-type

本地中英双语（含中英混输）Linux Wayland 后台语音输入服务，专为 **KDE Plasma / Bazzite** 等 Wayland 桌面打造，支持 `SenseVoice-Small` 极速识别与 `Qwen3-ASR-0.6B` 大模型高精度识别，并内置可选的大模型纠错与低干扰剪贴板上屏。

## 目录结构

```text
voice-type/
├── go/                  # Go 主程序源码（含按需 Web 设置页与 LayerShell HUD）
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

从 GitHub Releases 自动下载校验包、创建 `~/.local/bin/voice-type` 软链接、检测依赖并注册启动 `systemd --user` 服务（保留已有 `config.json` 与已下载模型）：

```bash
curl -fsSL https://raw.githubusercontent.com/wilksu/voice-type/main/scripts/install.sh | bash
```

若使用本地打包产物或指定安装 `Qwen3-ASR-0.6B` 模型：

```bash
# 本地离线安装包升级/安装
bash scripts/install.sh --tarball dist/voice-type-linux-amd64.tar.gz

# 改用 Qwen3-ASR 模型（精度更高，内存约 2.4–2.6 GiB）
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

# 3. 下载默认 SenseVoice-Small INT8 语音模型（默认 ModelScope 国内源，约 230MB）
voice-type download-model
# 如需切换 Qwen3-ASR-0.6B 模型，可额外下载并在配置/设置页中切换引擎：
# voice-type download-model -engine qwen3-asr

# 4. 安装并启动 systemd 用户级开机自启服务
voice-type service install
```

## 卸载

使用卸载脚本可干净移除 `systemd` 服务、残留 `.ydotool_socket`、`~/.local/opt/voice-type`、`~/.local/bin/voice-type`、提取的 HUD 脚本与运行日志：

```bash
# 常规卸载（保留 ~/.config/voice-type 配置与已下载模型）
bash scripts/uninstall.sh

# 完全清理（连同配置与本地模型一并删除）
bash scripts/uninstall.sh --purge
```

## 常用配置说明

* `asr.idle_unload_sec`：默认 `600`（10 分钟无语音输入自动卸载模型释放内存）；若希望每次触发零模型加载延迟且内存充裕，可在设置页或 `~/.config/voice-type/config.json` 中设为 `0`（常驻内存）。
* `asr.num_threads`：默认 `0`（根据 CPU 核数与系统总内存自动定档，低配机限制为 `1–2` 线程，高配机上限 `8` 线程）。
* `hotkey.key`：除了常用修饰键（如 `KEY_RIGHTALT`），还支持 `KEY_F13`–`KEY_F24`，可将鼠标侧键映射为 `KEY_F13` 以避免 `Alt` 抢占浏览器/Electron 菜单焦点。

## 日常管理命令

```bash
~/.local/opt/voice-type/voice-type settings          # 按需打开 Web 设置页（5 分钟无操作自动关闭）
~/.local/opt/voice-type/voice-type service status    # 查看运行状态
~/.local/opt/voice-type/voice-type service logs      # 查看实时日志 (journald)
~/.local/opt/voice-type/voice-type service restart   # 重启服务
~/.local/opt/voice-type/voice-type service stop      # 停止服务
~/.local/opt/voice-type/voice-type service uninstall # 卸载自启服务
```

## 源码重新打包

```bash
bash scripts/package.sh
```
