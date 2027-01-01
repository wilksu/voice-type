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
	maxClipboardBackupB = 16 * 1024 * 1024 // 16MB cap for screenshots/rich copies
	defaultKeyDelayMs   = 15
	textPlainUTF8Mime   = "text/plain;charset=utf-8"
)

var (
	sensitiveOnce        sync.Once
	sensitiveSupported   bool
	ydotooldStartTimeout = 2500 * time.Millisecond
)

func wlCopySupportsSensitive() bool {
	sensitiveOnce.Do(func() {
		out, err := exec.Command("wl-copy", "--help").CombinedOutput()
		if err == nil || len(out) > 0 {
			sensitiveSupported = strings.Contains(string(out), "--sensitive")
		}
	})
	return sensitiveSupported
}

type InjectStats struct {
	ReadClipMs     int64
	WriteClipMs    int64
	PasteDelayMs   int
	YdotoolMs      int64
	RestoreDelayMs int
	TotalMs        int64
	BackupStatus   string
}

type clipboardSnapshot struct {
	data     []byte
	mimeType string
}

type pendingRestore struct {
	seq          int64
	timer        *time.Timer
	snap         *clipboardSnapshot
	wasEmpty     bool
	status       string
	injectedText string
	cancelled    bool
}

type preBackupState struct {
	done          chan struct{}
	snap          *clipboardSnapshot
	wasEmpty      bool
	status        string
	reusedPending *pendingRestore
}

// WaylandTextInjector writes recognized text to Wayland CLIPBOARD and simulates Ctrl+V.
// Lock order: opMu -> mu / stateMu (never acquire opMu while holding stateMu).
type WaylandTextInjector struct {
	cfg         config.InjectorConfig
	mu          sync.Mutex
	opMu        sync.Mutex
	stateMu     sync.Mutex
	ydotooldCmd *exec.Cmd
	pasteSeq    atomic.Int64
	pending     *pendingRestore
	preBackup   *preBackupState

	// Injectable hooks for deterministic unit testing
	readClipboardFn   func() (*clipboardSnapshot, bool, string)
	readCurrentTextFn func() (string, error)
	writeClipboardFn  func(data []byte, mimeType string, sensitive bool) error
	clearClipboardFn  func() error
	triggerPasteFn    func(cfg config.InjectorConfig) error
}

func NewWaylandTextInjector(cfg config.InjectorConfig) *WaylandTextInjector {
	w := &WaylandTextInjector{cfg: cfg}
	w.readClipboardFn = w.readClipboard
	w.readCurrentTextFn = w.readCurrentPlainText
	w.writeClipboardFn = w.writeClipboard
	w.clearClipboardFn = w.clearClipboard
	w.triggerPasteFn = w.triggerPaste
	return w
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
	if configured < 0 {
		return 0
	}
	return configured
}

func effectiveRestoreDelayMs(configured int) int {
	if configured < 0 {
		return 0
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

func stopYdotooldProcess(cmd *exec.Cmd, grace time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(grace):
		_ = cmd.Process.Kill()
		<-done
	}
}

func (w *WaylandTextInjector) EnsureYdotoold() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	sock := SocketPath()
	if IsSocketAlive(sock) {
		return nil
	}
	if w.ydotooldCmd != nil {
		stopYdotooldProcess(w.ydotooldCmd, 500*time.Millisecond)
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
		_ = stderrPipe.Close()
		return fmt.Errorf("failed to start ydotoold: %w", err)
	}

	var tailMu sync.Mutex
	var stderrTail string
	go pipeYdotooldStderr(stderrPipe, &stderrTail, &tailMu)

	deadline := time.Now().Add(ydotooldStartTimeout)
	for {
		if IsSocketAlive(sock) {
			w.ydotooldCmd = cmd
			return nil
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	stopYdotooldProcess(cmd, 500*time.Millisecond)
	tailMu.Lock()
	lastErr := stderrTail
	tailMu.Unlock()
	return fmt.Errorf("timed out waiting for ydotoold socket at %s (%s)", sock, lastErr)
}

func (w *WaylandTextInjector) Cleanup() {
	w.stateMu.Lock()
	if w.pending != nil {
		w.pending.cancelled = true
		if w.pending.timer != nil {
			w.pending.timer.Stop()
		}
		w.pending = nil
	}
	w.preBackup = nil
	w.stateMu.Unlock()

	w.mu.Lock()
	cmd := w.ydotooldCmd
	w.ydotooldCmd = nil
	w.mu.Unlock()

	stopYdotooldProcess(cmd, 2*time.Second)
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

func isTextMime(mime string) bool {
	lower := strings.ToLower(strings.TrimSpace(mime))
	return strings.HasPrefix(lower, "text/") || lower == "utf8_string"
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

func readLimitedCommandOutput(parent context.Context, timeout time.Duration, limit int64, name string, args ...string) ([]byte, bool, string, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	var stderrBuf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, "", err
	}

	out, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if int64(len(out)) > limit {
		// Cancel and close the pipe immediately so large clipboards (e.g. >16MB)
		// don't block wl-paste until the 1s command timeout expires.
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return nil, true, stderrBuf.String(), nil
	}

	waitErr := cmd.Wait()
	if waitErr != nil {
		return nil, false, stderrBuf.String(), waitErr
	}
	if readErr != nil {
		return nil, false, stderrBuf.String(), readErr
	}
	return out, false, stderrBuf.String(), nil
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

	var args []string
	if isTextMime(mime) {
		args = append(args, "--no-newline")
	}
	args = append(args, "--type", mime)

	out, truncated, stderrText, readErr := readLimitedCommandOutput(context.Background(), 1000*time.Millisecond, maxClipboardBackupB, "wl-paste", args...)
	if truncated {
		logger.Infof("Clipboard backup skipped (>16MB limit, mime=%s)", mime)
		return nil, false, "skipped_large"
	}
	if readErr != nil {
		if isClipboardEmptyErr(readErr, stderrText) {
			return nil, true, "empty"
		}
		logger.Debugf("Clipboard read skipped (%v: %s)", readErr, strings.TrimSpace(stderrText))
		return nil, false, "read_err"
	}
	return &clipboardSnapshot{data: out, mimeType: mime}, false, "ok"
}

func (w *WaylandTextInjector) readCurrentPlainText() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", textPlainUTF8Mime)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func buildWlCopyArgs(mimeType string, sensitive bool) []string {
	var args []string
	if sensitive {
		args = append(args, "--sensitive")
	}
	if mimeType != "" {
		args = append(args, "--type", mimeType)
	}
	return args
}

func (w *WaylandTextInjector) writeClipboard(data []byte, mimeType string, sensitive bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	args := buildWlCopyArgs(mimeType, sensitive && wlCopySupportsSensitive())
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

// BeginBackup starts an asynchronous clipboard snapshot at recording start so
// post-ASR injection incurs zero clipboard-read latency. If a prior restore timer
// is still pending, it is paused and its original user snapshot is reused.
func (w *WaylandTextInjector) BeginBackup() {
	cfg := w.snapshotConfig()
	if !cfg.RestoreClipboard {
		return
	}

	w.stateMu.Lock()
	if w.pending != nil {
		p := w.pending
		p.cancelled = true
		if p.timer != nil {
			p.timer.Stop()
		}
		w.pending = nil

		done := make(chan struct{})
		close(done)
		w.preBackup = &preBackupState{
			done:          done,
			snap:          p.snap,
			wasEmpty:      p.wasEmpty,
			status:        p.status,
			reusedPending: p,
		}
		w.stateMu.Unlock()
		return
	}

	done := make(chan struct{})
	pb := &preBackupState{done: done}
	w.preBackup = pb
	w.stateMu.Unlock()

	go func() {
		defer close(done)
		snap, empty, status := w.readClipboardFn()
		w.stateMu.Lock()
		pb.snap = snap
		pb.wasEmpty = empty
		pb.status = status
		w.stateMu.Unlock()
	}()
}

// CancelBackup discards an unused recording-time backup and re-arms any prior
// pending restore that was paused for back-to-back dictation.
func (w *WaylandTextInjector) CancelBackup() {
	w.stateMu.Lock()
	pb := w.preBackup
	w.preBackup = nil
	var rearm *pendingRestore
	if pb != nil && pb.reusedPending != nil && w.pending == nil {
		rearm = pb.reusedPending
		rearm.cancelled = false
		w.pending = rearm
	}
	w.stateMu.Unlock()

	if rearm != nil {
		delay := effectiveRestoreDelayMs(w.snapshotConfig().RestoreDelayMs)
		w.stateMu.Lock()
		if !rearm.cancelled && w.pending == rearm {
			rearm.timer = time.AfterFunc(time.Duration(delay)*time.Millisecond, func() {
				w.executeRestore(rearm)
			})
		}
		w.stateMu.Unlock()
	}
}

func (w *WaylandTextInjector) executeRestore(pr *pendingRestore) {
	w.stateMu.Lock()
	if pr.cancelled || w.pending != pr {
		w.stateMu.Unlock()
		return
	}
	w.stateMu.Unlock()

	w.opMu.Lock()
	defer w.opMu.Unlock()

	w.stateMu.Lock()
	if pr.cancelled || w.pending != pr || w.pasteSeq.Load() != pr.seq {
		w.stateMu.Unlock()
		return
	}
	w.pending = nil
	w.stateMu.Unlock()

	// Compare-and-Restore (fail-safe): only restore if clipboard still holds our injected text.
	cur, err := w.readCurrentTextFn()
	if err != nil || cur != pr.injectedText {
		logger.Debugf("Clipboard changed or unreadable before restore (err=%v); skipping restore", err)
		return
	}

	if pr.snap != nil {
		if err := w.writeClipboardFn(pr.snap.data, pr.snap.mimeType, false); err != nil {
			logger.Warnf("Clipboard restore failed (mime=%s): %v", pr.snap.mimeType, err)
		} else {
			logger.Debugf("Clipboard restored (mime=%s, bytes=%d)", pr.snap.mimeType, len(pr.snap.data))
		}
	} else if pr.wasEmpty {
		if err := w.clearClipboardFn(); err != nil {
			logger.Warnf("Clipboard clear failed: %v", err)
		} else {
			logger.Debugf("Clipboard cleared (was empty before inject)")
		}
	}
}

func (w *WaylandTextInjector) Inject(text string) error {
	_, err := w.InjectWithStats(text)
	return err
}

func (w *WaylandTextInjector) InjectWithStats(text string) (InjectStats, error) {
	var stats InjectStats
	if text == "" {
		w.CancelBackup()
		stats.BackupStatus = "empty_text"
		return stats, nil
	}

	w.opMu.Lock()
	defer w.opMu.Unlock()

	tStart := time.Now()
	cfg := w.snapshotConfig()

	w.stateMu.Lock()
	pb := w.preBackup
	w.preBackup = nil
	var prevPending *pendingRestore
	if w.pending != nil {
		prevPending = w.pending
		prevPending.cancelled = true
		if prevPending.timer != nil {
			prevPending.timer.Stop()
		}
		w.pending = nil
	}
	w.stateMu.Unlock()

	seq := w.pasteSeq.Add(1)

	var snap *clipboardSnapshot
	var wasEmpty bool
	if cfg.RestoreClipboard {
		tRead := time.Now()
		if pb != nil {
			select {
			case <-pb.done:
				w.stateMu.Lock()
				snap = pb.snap
				wasEmpty = pb.wasEmpty
				stats.BackupStatus = pb.status
				w.stateMu.Unlock()
			case <-time.After(800 * time.Millisecond):
				stats.BackupStatus = "prebackup_timeout"
			}
		} else if prevPending != nil {
			snap = prevPending.snap
			wasEmpty = prevPending.wasEmpty
			stats.BackupStatus = prevPending.status
		} else {
			snap, wasEmpty, stats.BackupStatus = w.readClipboardFn()
		}
		stats.ReadClipMs = time.Since(tRead).Milliseconds()
	} else {
		stats.BackupStatus = "disabled"
	}

	tWrite := time.Now()
	if err := w.writeClipboardFn([]byte(text), textPlainUTF8Mime, true); err != nil {
		stats.WriteClipMs = time.Since(tWrite).Milliseconds()
		stats.TotalMs = time.Since(tStart).Milliseconds()
		return stats, fmt.Errorf("wl-copy failed: %w", err)
	}
	stats.WriteClipMs = time.Since(tWrite).Milliseconds()

	pasteDelay := effectivePasteDelayMs(cfg.PasteDelayMs)
	stats.PasteDelayMs = pasteDelay
	if pasteDelay > 0 {
		time.Sleep(time.Duration(pasteDelay) * time.Millisecond)
	}

	tYdo := time.Now()
	if err := w.triggerPasteFn(cfg); err != nil {
		stats.YdotoolMs = time.Since(tYdo).Milliseconds()
		stats.TotalMs = time.Since(tStart).Milliseconds()
		return stats, err
	}
	stats.YdotoolMs = time.Since(tYdo).Milliseconds()

	if cfg.RestoreClipboard && (snap != nil || wasEmpty) {
		restoreDelay := effectiveRestoreDelayMs(cfg.RestoreDelayMs)
		stats.RestoreDelayMs = restoreDelay
		pr := &pendingRestore{
			seq:          seq,
			snap:         snap,
			wasEmpty:     wasEmpty,
			status:       stats.BackupStatus,
			injectedText: text,
		}
		w.stateMu.Lock()
		w.pending = pr
		pr.timer = time.AfterFunc(time.Duration(restoreDelay)*time.Millisecond, func() {
			w.executeRestore(pr)
		})
		w.stateMu.Unlock()
	}

	stats.TotalMs = time.Since(tStart).Milliseconds()
	return stats, nil
}
