# voice-type

本地中英双语（含中英混输）Linux Wayland 后台语音输入服务，专为 **KDE Plasma / Bazzite** 等 Wayland 桌面打造，支持 `SenseVoice-Small` 极速识别与 `Qwen3-ASR-0.6B` 大模型高精度识别，并内置可选的大模型纠错与低干扰剪贴板上屏。

## 目录结构

```text
voice-type/
├── go/                  # Go 主程序源码（含按需 Web 设置页与 LayerShell HUD）
├── scripts/package.sh   # 一键测试并打绿色发布包
└── dist/                # 编译产物（voice-type/ 与 voice-type-linux-amd64.tar.gz）
```

## 系统依赖

- **必需（Linux Wayland 桌面环境）**：
  - `pw-record`（PipeWire 录音）
  - `wl-copy` / `wl-paste`（`wl-clipboard` 剪贴板读写，支持 `--sensitive` 屏蔽 Klipper 历史）
  - `ydotool` + `ydotoold`（模拟 `Ctrl+V` 粘贴）
  - `/dev/input/event*` 读取权限（一般需将用户加入 `input` 组）及 `/dev/uinput` 写权限
- **可选增强**：
  - `python3` + `PyGObject (GTK 3 + GtkLayerShell)`：用于底部无焦点、鼠标穿透悬浮胶囊 HUD；若缺少 LayerShell，会自动平滑降级为 KDE OSD 或提示音。

## 从打包产物全新安装

```bash
# 1. 解压到用户目录
mkdir -p ~/.local/opt
tar -xzf dist/voice-type-linux-amd64.tar.gz -C ~/.local/opt/

# 2. 检查系统依赖与权限（确保在 input 组且有 pw-record / wl-copy / ydotool）
~/.local/opt/voice-type/voice-type doctor

# 3. 下载默认 SenseVoice-Small INT8 语音模型（默认 ModelScope 国内源，约 230MB）
~/.local/opt/voice-type/voice-type download-model
# 如需切换 Qwen3-ASR-0.6B 模型，可额外下载并在配置/设置页中切换引擎：
# ~/.local/opt/voice-type/voice-type download-model -engine qwen3-asr

# 4. 安装并启动 systemd 用户级开机自启服务
~/.local/opt/voice-type/voice-type service install
```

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
