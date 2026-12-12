package injector

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"voice-type/internal/config"
	"voice-type/internal/logger"
)

const (
	keyLeftCtrl         = 29
	keyLeftShift        = 42
	keyV                = 47
	maxClipboardBackupB = 4 * 1024 * 1024 // 4MB cap to stay lightweight
	minPasteDelayMs     = 100
	minRestoreDelayMs   = 700
	defaultKeyDelayMs   = 15
	textPlainUTF8Mime   = "text/plain;charset=utf-8"
)

type InjectStats struct {
	ReadClipMs     int64
	WriteClipMs    int64
	PasteDelayMs   int
	YdotoolMs      int64
	RestoreDelayMs int
	TotalMs        int64
	BackupStatus   string
}

type WaylandTextInjector struct {
	cfg         config.InjectorConfig
	mu          sync.Mutex
	opMu        sync.Mutex
	ydotooldCmd *exec.Cmd
	pasteSeq    atomic.Int64
}

func NewWaylandTextInjector(cfg config.InjectorConfig) *WaylandTextInjector {
	return &WaylandTextInjector{cfg: cfg}
}

func (w *WaylandTextInjector) UpdateConfig(cfg config.InjectorConfig) {
	w.mu.Lock()
	w.cfg = cfg
	w.mu.Unlock()
}

func (w *WaylandTextInjector) snapshotConfig() config.InjectorConfig {
	w.mu.Lock()
	cfg := w.cfg
	w.mu.Unlock()
	return cfg
}

func effectivePasteDelayMs(configured int) int {
	if configured < minPasteDelayMs {
		return minPasteDelayMs
	}
	return configured
}

func effectiveRestoreDelayMs(configured int) int {
	if configured < minRestoreDelayMs {
		return minRestoreDelayMs
	}
	return configured
}

func pasteKeyArgs(shortcut string) []string {
	norm := strings.ToLower(strings.TrimSpace(shortcut))
	var keys []string
	if norm == "ctrl+shift+v" {
		keys = []string{
			fmt.Sprintf("%d:1", keyLeftCtrl),
			fmt.Sprintf("%d:1", keyLeftShift),
			fmt.Sprintf("%d:1", keyV),
			fmt.Sprintf("%d:0", keyV),
			fmt.Sprintf("%d:0", keyLeftShift),
			fmt.Sprintf("%d:0", keyLeftCtrl),
		}
	} else {
		keys = []string{
			fmt.Sprintf("%d:1", keyLeftCtrl),
			fmt.Sprintf("%d:1", keyV),
			fmt.Sprintf("%d:0", keyV),
			fmt.Sprintf("%d:0", keyLeftCtrl),
		}
	}
	args := []string{"key", "-d", strconv.Itoa(defaultKeyDelayMs)}
	return append(args, keys...)
}

func SocketPath() string {
	if s := os.Getenv("YDOTOOL_SOCKET"); s != "" {
		return s
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	return filepath.Join(runtimeDir, ".ydotool_socket")
}

func envWithSocket(sock string) []string {
	base := os.Environ()
	if sock == "" {
		return base
	}
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, "YDOTOOL_SOCKET=") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "YDOTOOL_SOCKET="+sock)
}

func IsSocketAlive(sock string) bool {
	if _, err := os.Stat(sock); err != nil {
		return false
	}
	conn, err := net.DialTimeout("unixgram", sock, 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (w *WaylandTextInjector) CheckDependencies() []string {
	var missing []string
	for _, tool := range []string{"wl-copy", "ydotool"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	return missing
}

func pipeYdotooldStderr(r io.Reader, tail *string, mu *sync.Mutex) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		mu.Lock()
		*tail = line
		mu.Unlock()
		logger.Warnf("ydotoold: %s", line)
	}
}

func (w *WaylandTextInjector) EnsureYdotoold() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	sock := SocketPath()
	if IsSocketAlive(sock) {
		return nil
	}
	if w.ydotooldCmd != nil && w.ydotooldCmd.Process != nil {
		_ = w.ydotooldCmd.Process.Kill()
		_ = w.ydotooldCmd.Wait()
		w.ydotooldCmd = nil
	}
	if _, err := os.Stat(sock); err == nil {
		logger.Warnf("Removing stale ydotoold socket: %s", sock)
		_ = os.Remove(sock)
	}
	if _, err := exec.LookPath("ydotoold"); err != nil {
		return fmt.Errorf("ydotoold not found and socket does not exist")
	}

	logger.Infof("Starting ydotoold (%s)...", sock)
	cmd := exec.Command("ydotoold")
	cmd.Env = envWithSocket(sock)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed to open ydotoold stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start ydotoold: %w", err)
	}
	w.ydotooldCmd = cmd

	var tailMu sync.Mutex
	var stderrTail string
	go pipeYdotooldStderr(stderrPipe, &stderrTail, &tailMu)

	for i := 0; i < 25; i++ {
		if IsSocketAlive(sock) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	tailMu.Lock()
	lastErr := stderrTail
	tailMu.Unlock()
	return fmt.Errorf("timed out waiting for ydotoold socket at %s (%s)", sock, lastErr)
}

func (w *WaylandTextInjector) Cleanup() {
	w.mu.Lock()
	cmd := w.ydotooldCmd
	w.ydotooldCmd = nil
	w.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
}

type clipboardSnapshot struct {
	data     []byte
	mimeType string
}

func pickPrimaryMime(listOutput string) string {
	var firstValid string
	for _, line := range strings.Split(listOutput, "\n") {
		m := strings.TrimSpace(line)
		if m == "" || m == "TARGETS" || m == "TIMESTAMP" || m == "MULTIPLE" || m == "SAVE_TARGETS" {
			continue
		}
		if m == textPlainUTF8Mime || m == "UTF8_STRING" || m == "text/plain" {
			return m
		}
		if firstValid == "" {
			firstValid = m
		}
	}
	return firstValid
}

func isClipboardEmptyErr(err error, stderr string) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "nothing is copied") || strings.Contains(lower, "no selection") {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		s := strings.ToLower(string(exitErr.Stderr))
		return strings.Contains(s, "nothing is copied") || strings.Contains(s, "no selection")
	}
	return false
}

func (w *WaylandTextInjector) readClipboard() (snap *clipboardSnapshot, empty bool, status string) {
	if _, err := exec.LookPath("wl-paste"); err != nil {
		return nil, false, "wl_paste_missing"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()

	var listStderr bytes.Buffer
	listCmd := exec.CommandContext(ctx, "wl-paste", "--list-types")
	listCmd.Stderr = &listStderr
	typesOut, err := listCmd.Output()
	if err != nil {
		if isClipboardEmptyErr(err, listStderr.String()) {
			return nil, true, "empty"
		}
		logger.Debugf("Clipboard list-types skipped (%v: %s)", err, strings.TrimSpace(listStderr.String()))
		return nil, false, "list_err"
	}
	mime := pickPrimaryMime(string(typesOut))
	if mime == "" {
		return nil, true, "empty"
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 1000*time.Millisecond)
	defer cancel2()
	var pasteStderr bytes.Buffer
	pasteCmd := exec.CommandContext(ctx2, "wl-paste", "--no-newline", "--type", mime)
	pasteCmd.Stderr = &pasteStderr
	out, err := pasteCmd.Output()
	if err != nil {
		if isClipboardEmptyErr(err, pasteStderr.String()) {
			return nil, true, "empty"
		}
		logger.Debugf("Clipboard read skipped (%v: %s)", err, strings.TrimSpace(pasteStderr.String()))
		return nil, false, "read_err"
	}
	if len(out) > maxClipboardBackupB {
		return nil, false, "skipped_large"
	}
	return &clipboardSnapshot{data: out, mimeType: mime}, false, "ok"
}

func (w *WaylandTextInjector) writeClipboard(data []byte, mimeType string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var args []string
	if mimeType != "" {
		args = []string{"--type", mimeType}
	}
	// Do NOT attach stdout/stderr pipes (e.g. CombinedOutput) to wl-copy:
	// wl-copy forks a background child to serve Wayland selection offers, and
	// that child inherits pipe FDs and prevents Go's pipe reader from seeing EOF.
	cmd := exec.CommandContext(ctx, "wl-copy", args...)
	cmd.Stdin = bytes.NewReader(data)
	return cmd.Run()
}

func (w *WaylandTextInjector) clearClipboard() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "wl-copy", "--clear").Run()
}

func (w *WaylandTextInjector) triggerPaste(cfg config.InjectorConfig) error {
	sock := SocketPath()
	if !IsSocketAlive(sock) {
		if err := w.EnsureYdotoold(); err != nil {
			return err
		}
	}
	args := pasteKeyArgs(cfg.PasteShortcut)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ydotool", args...)
	cmd.Env = envWithSocket(sock)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ydotool failed (%v): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (w *WaylandTextInjector) Inject(text string) error {
	_, err := w.InjectWithStats(text)
	return err
}

func (w *WaylandTextInjector) InjectWithStats(text string) (InjectStats, error) {
	var stats InjectStats
	if text == "" {
		stats.BackupStatus = "empty_text"
		return stats, nil
	}

	w.opMu.Lock()
	defer w.opMu.Unlock()

	tStart := time.Now()
	cfg := w.snapshotConfig()
	seq := w.pasteSeq.Add(1)

	var snap *clipboardSnapshot
	var wasEmpty bool
	if cfg.RestoreClipboard {
		tRead := time.Now()
		snap, wasEmpty, stats.BackupStatus = w.readClipboard()
		stats.ReadClipMs = time.Since(tRead).Milliseconds()
	} else {
		stats.BackupStatus = "disabled"
	}

	tWrite := time.Now()
	if err := w.writeClipboard([]byte(text), textPlainUTF8Mime); err != nil {
		stats.WriteClipMs = time.Since(tWrite).Milliseconds()
		stats.TotalMs = time.Since(tStart).Milliseconds()
		return stats, fmt.Errorf("wl-copy failed: %w", err)
	}
	stats.WriteClipMs = time.Since(tWrite).Milliseconds()

	pasteDelay := effectivePasteDelayMs(cfg.PasteDelayMs)
	stats.PasteDelayMs = pasteDelay
	time.Sleep(time.Duration(pasteDelay) * time.Millisecond)

	tYdo := time.Now()
	if err := w.triggerPaste(cfg); err != nil {
		stats.YdotoolMs = time.Since(tYdo).Milliseconds()
		stats.TotalMs = time.Since(tStart).Milliseconds()
		return stats, err
	}
	stats.YdotoolMs = time.Since(tYdo).Milliseconds()

	if cfg.RestoreClipboard && (snap != nil || wasEmpty) {
		restoreDelay := effectiveRestoreDelayMs(cfg.RestoreDelayMs)
		stats.RestoreDelayMs = restoreDelay
		go func(mySeq int64, prev *clipboardSnapshot, emptyBefore bool, wait time.Duration) {
			time.Sleep(wait)
			if w.pasteSeq.Load() != mySeq {
				return
			}
			if prev != nil {
				if err := w.writeClipboard(prev.data, prev.mimeType); err != nil {
					logger.Warnf("Clipboard restore failed (mime=%s): %v", prev.mimeType, err)
				} else {
					logger.Debugf("Clipboard restored (mime=%s, bytes=%d)", prev.mimeType, len(prev.data))
				}
			} else if emptyBefore {
				if err := w.clearClipboard(); err != nil {
					logger.Warnf("Clipboard clear failed: %v", err)
				} else {
					logger.Debugf("Clipboard cleared (was empty before inject)")
				}
			}
		}(seq, snap, wasEmpty, time.Duration(restoreDelay)*time.Millisecond)
	}

	stats.TotalMs = time.Since(tStart).Milliseconds()
	return stats, nil
}
