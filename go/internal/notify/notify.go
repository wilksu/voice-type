package notify

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"voice-type/internal/assets"
	"voice-type/internal/config"
	"voice-type/internal/logger"
)

var startSoundCandidates = []string{
	"/usr/share/sounds/ocean/stereo/audio-volume-change.oga",
	"/usr/share/sounds/freedesktop/stereo/audio-volume-change.oga",
	"/usr/share/sounds/ocean/stereo/button-pressed.oga",
}

type hudClient struct {
	bottomPercent float64
	mu            sync.Mutex
	cmd           *exec.Cmd
	stdin         io.WriteCloser
}

// HasLayerShellHUD reports whether Python GTK3 + GtkLayerShell is available.
func HasLayerShellHUD() bool {
	py, err := exec.LookPath("python3")
	if err != nil {
		return false
	}
	checkLayer := exec.Command(py, "-c", "import gi; gi.require_version('Gtk','3.0'); gi.require_version('GtkLayerShell','0.1'); from gi.repository import GtkLayerShell")
	return checkLayer.Run() == nil
}

func findHudScript() (string, string) {
	py, err := exec.LookPath("python3")
	if err != nil {
		return "", ""
	}
	checkLayer := exec.Command(py, "-c", "import gi; gi.require_version('Gtk','3.0'); gi.require_version('GtkLayerShell','0.1'); from gi.repository import GtkLayerShell")
	if err := checkLayer.Run(); err != nil {
		logger.Warnf("Python GTK3+GtkLayerShell unavailable (%v); falling back to OSD/sound feedback", err)
		return "", ""
	}
	if script, err := assets.ScriptPath("hud.py"); err == nil {
		return py, script
	}
	return "", ""
}

func pipeHudLogs(r io.Reader) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "hud backend=") {
			logger.Infof("%s", line)
		} else {
			logger.Warnf("HUD: %s", line)
		}
	}
}

func waitProcessWithTimeout(cmd *exec.Cmd, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
	}
}

func newHudClient(bottomPercent float64) *hudClient {
	py, script := findHudScript()
	if py == "" || script == "" {
		return nil
	}
	if bottomPercent <= 0 {
		bottomPercent = 12.0
	}
	cmd := exec.Command(py, script, fmt.Sprintf("--bottom-percent=%.1f", bottomPercent))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		logger.Warnf("Failed to open HUD stdin: %v", err)
		return nil
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		logger.Warnf("Failed to open HUD stderr: %v", err)
	}
	if err := cmd.Start(); err != nil {
		logger.Warnf("Failed to start HUD: %v", err)
		return nil
	}
	if stderr != nil {
		go pipeHudLogs(stderr)
	}
	return &hudClient{bottomPercent: bottomPercent, cmd: cmd, stdin: stdin}
}

func (h *hudClient) send(payload map[string]any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stdin == nil {
		return
	}
	b, _ := json.Marshal(payload)
	if _, err := h.stdin.Write(append(b, '\n')); err != nil {
		logger.Warnf("HUD write failed (%v); restarting HUD subprocess", err)
		_ = h.stdin.Close()
		h.stdin = nil
		if h.cmd != nil {
			if h.cmd.Process != nil {
				_ = h.cmd.Process.Kill()
			}
			waitProcessWithTimeout(h.cmd, time.Second)
			h.cmd = nil
		}
		if restarted := newHudClient(h.bottomPercent); restarted != nil {
			h.cmd = restarted.cmd
			h.stdin = restarted.stdin
			_, _ = h.stdin.Write(append(b, '\n'))
		}
	}
}

func (h *hudClient) show(state, text string) {
	h.send(map[string]any{"action": "show", "state": state, "text": text})
}

func (h *hudClient) setLevel(level float64, silent bool) {
	h.send(map[string]any{"action": "level", "level": level, "silent": silent})
}

func (h *hudClient) hide() {
	h.send(map[string]any{"action": "hide"})
}

func (h *hudClient) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.stdin != nil {
		_, _ = h.stdin.Write([]byte(`{"action":"quit"}` + "\n"))
		_ = h.stdin.Close()
		h.stdin = nil
	}
	cmd := h.cmd
	h.cmd = nil
	h.mu.Unlock()
	if cmd != nil {
		waitProcessWithTimeout(cmd, time.Second)
	}
}

type StatusNotifier struct {
	enabled    bool
	mode       string
	hasNotify  bool
	player     string
	startSound string
	hud        *hudClient
	dbusConn   *dbus.Conn
}

func NewStatusNotifier(cfg config.NotifyConfig) *StatusNotifier {
	mode := "off"
	if cfg.Enabled {
		mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
		if mode == "" {
			mode = "hud"
		}
	}

	_, err := exec.LookPath("notify-send")
	hasNotify := err == nil

	player := ""
	if p, err := exec.LookPath("paplay"); err == nil {
		player = p
	} else if p, err := exec.LookPath("pw-play"); err == nil {
		player = p
	}

	soundPath := ""
	for _, p := range startSoundCandidates {
		if _, err := os.Stat(p); err == nil {
			soundPath = p
			break
		}
	}

	var hud *hudClient
	var conn *dbus.Conn
	if mode == "hud" {
		hud = newHudClient(cfg.HudBottomPercent)
		if hud == nil {
			if c, err := dbus.SessionBus(); err == nil {
				conn = c
				mode = "osd"
				logger.Warnf("HUD unavailable; falling back to KDE OSD + sound")
			} else {
				mode = "sound"
				logger.Warnf("HUD unavailable; falling back to sound feedback")
			}
		}
	}

	if mode == "osd" && conn == nil {
		if c, err := dbus.SessionBus(); err == nil {
			conn = c
		}
	}

	return &StatusNotifier{
		enabled:    cfg.Enabled,
		mode:       mode,
		hasNotify:  hasNotify,
		player:     player,
		startSound: soundPath,
		hud:        hud,
		dbusConn:   conn,
	}
}

func runDetached(name string, args ...string) {
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func (n *StatusNotifier) playSound() {
	if !n.enabled || n.player == "" || n.startSound == "" {
		return
	}
	runDetached(n.player, n.startSound)
}

func (n *StatusNotifier) osdShow(icon, text string) {
	if n.dbusConn == nil {
		return
	}
	obj := n.dbusConn.Object("org.kde.plasmashell", "/org/kde/osdService")
	_ = obj.Call("org.kde.osdService.showText", 0, icon, text).Err
}

func (n *StatusNotifier) osdHide() {
	if n.dbusConn == nil {
		return
	}
	obj := n.dbusConn.Object("org.kde.plasmashell", "/org/kde/osdService")
	_ = obj.Call("org.kde.osdService.hide", 0).Err
}

func (n *StatusNotifier) Show(title, body string, timeoutMs int) {
	if !n.enabled || n.mode == "off" || !n.hasNotify {
		return
	}
	args := []string{
		"--app-name=voice-type",
		"--transient",
		"--expire-time=" + itoa(timeoutMs),
		"--hint=string:x-canonical-private-synchronous:voice-type-status",
		title,
	}
	if body != "" {
		args = append(args, body)
	}
	runDetached("notify-send", args...)
}

func (n *StatusNotifier) OnReady(hotkey string) {
	if n.mode == "notify" {
		n.Show("voice-type 已就绪", "按住 "+hotkey+" 说话", 2500)
	}
}

func (n *StatusNotifier) OnListeningStart() {
	switch n.mode {
	case "hud":
		n.playSound()
		n.hud.show("listening", "正在聆听...")
	case "osd":
		n.playSound()
		n.osdShow("audio-input-microphone", "正在聆听...")
	case "sound":
		n.playSound()
	case "notify":
		n.Show("正在聆听...", "松开按键开始识别与润色", 10000)
	}
}

func (n *StatusNotifier) OnListeningLevel(level float64, silent bool) {
	if n.mode == "hud" && n.hud != nil {
		n.hud.setLevel(level, silent)
	}
}

func (n *StatusNotifier) OnListeningPreview(text string) {
	if text == "" {
		return
	}
	switch n.mode {
	case "hud":
		n.hud.show("listening", text)
	case "osd":
		n.osdShow("audio-input-microphone", text)
	}
}

func (n *StatusNotifier) OnProcessing() {
	switch n.mode {
	case "hud":
		n.hud.show("processing", "识别与润色中...")
	case "osd":
		n.osdShow("document-edit", "识别与润色中...")
	case "notify":
		n.Show("识别与润色中...", "", 5000)
	}
}

// OnInjecting hides floating HUD/OSD immediately before simulating paste keys.
func (n *StatusNotifier) OnInjecting() {
	switch n.mode {
	case "hud":
		n.hud.hide()
	case "osd":
		n.osdHide()
	}
}

func (n *StatusNotifier) OnDone(preview string) {
	switch n.mode {
	case "hud":
		n.hud.hide()
	case "osd":
		n.osdHide()
	case "notify":
		n.Show("已上屏", preview, 2000)
	}
}

func (n *StatusNotifier) OnError(title, body string) {
	n.hud.hide()
	n.osdHide()
	if n.mode != "off" {
		n.Show(title, body, 3000)
	}
}

func (n *StatusNotifier) Close() {
	n.hud.close()
}

func itoa(v int) string {
	if v <= 0 {
		return "2000"
	}
	buf := [12]byte{}
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
