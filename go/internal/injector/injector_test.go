package injector

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"voice-type/internal/config"
)

func TestEffectiveDelaysClampNegativeOnly(t *testing.T) {
	if got := effectivePasteDelayMs(-5); got != 0 {
		t.Fatalf("expected 0 for negative delay, got %d", got)
	}
	if got := effectivePasteDelayMs(20); got != 20 {
		t.Fatalf("expected 20 (no floor), got %d", got)
	}
	if got := effectivePasteDelayMs(40); got != 40 {
		t.Fatalf("expected 40, got %d", got)
	}

	if got := effectiveRestoreDelayMs(-10); got != 0 {
		t.Fatalf("expected 0 for negative restore delay, got %d", got)
	}
	if got := effectiveRestoreDelayMs(110); got != 110 {
		t.Fatalf("expected 110 (no floor), got %d", got)
	}
	if got := effectiveRestoreDelayMs(350); got != 350 {
		t.Fatalf("expected 350, got %d", got)
	}
}

func TestPasteKeyArgs(t *testing.T) {
	gotCtrlV := pasteKeyArgs("ctrl+v")
	wantCtrlV := []string{"key", "-d", "15", "29:1", "47:1", "47:0", "29:0"}
	if !reflect.DeepEqual(gotCtrlV, wantCtrlV) {
		t.Fatalf("ctrl+v mismatch: got %v want %v", gotCtrlV, wantCtrlV)
	}

	gotCtrlShiftV := pasteKeyArgs("ctrl+shift+v")
	wantCtrlShiftV := []string{"key", "-d", "15", "29:1", "42:1", "47:1", "47:0", "42:0", "29:0"}
	if !reflect.DeepEqual(gotCtrlShiftV, wantCtrlShiftV) {
		t.Fatalf("ctrl+shift+v mismatch: got %v want %v", gotCtrlShiftV, wantCtrlShiftV)
	}
}

func TestPickPrimaryMimeAndTextCheck(t *testing.T) {
	mime := pickPrimaryMime("TARGETS\nimage/png\ntext/plain;charset=utf-8\n")
	if mime != "text/plain;charset=utf-8" {
		t.Fatalf("unexpected mime: %q", mime)
	}
	if !isTextMime("text/plain;charset=utf-8") || !isTextMime("UTF8_STRING") {
		t.Fatalf("expected text mimes to be recognized")
	}
	if isTextMime("image/png") {
		t.Fatalf("did not expect image/png to be treated as text mime")
	}
	if !isClipboardEmptyErr(errors.New("exit 1"), "Nothing is copied\n") {
		t.Fatalf("expected clipboard empty error to be detected")
	}
	if isClipboardEmptyErr(errors.New("timeout"), "context deadline exceeded") {
		t.Fatalf("did not expect timeout to be treated as empty clipboard")
	}
}

func TestCompareAndRestoreBehavior(t *testing.T) {
	cfg := config.InjectorConfig{
		PasteShortcut:    "ctrl+v",
		PasteDelayMs:     0,
		RestoreClipboard: true,
		RestoreDelayMs:   30,
	}

	var mu sync.Mutex
	clipboardData := []byte("original-clip")
	clipboardMime := textPlainUTF8Mime
	var readErr error
	var sensitiveWrites []bool
	restoreCh := make(chan string, 4)

	inj := NewWaylandTextInjector(cfg)
	t.Cleanup(inj.Cleanup)

	inj.readClipboardFn = func() (*clipboardSnapshot, bool, string) {
		mu.Lock()
		defer mu.Unlock()
		return &clipboardSnapshot{data: append([]byte(nil), clipboardData...), mimeType: clipboardMime}, false, "ok"
	}
	inj.readCurrentTextFn = func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if readErr != nil {
			return "", readErr
		}
		return string(clipboardData), nil
	}
	inj.writeClipboardFn = func(data []byte, mimeType string, sensitive bool) error {
		mu.Lock()
		clipboardData = append([]byte(nil), data...)
		clipboardMime = mimeType
		sensitiveWrites = append(sensitiveWrites, sensitive)
		mu.Unlock()
		if !sensitive {
			restoreCh <- string(data)
		}
		return nil
	}
	inj.clearClipboardFn = func() error { return nil }
	inj.triggerPasteFn = func(config.InjectorConfig) error { return nil }

	// Case 1: Clipboard unchanged -> restored after delay (voice write sensitive=true, restore sensitive=false)
	if _, err := inj.InjectWithStats("语音内容一"); err != nil {
		t.Fatalf("InjectWithStats failed: %v", err)
	}
	select {
	case restored := <-restoreCh:
		if restored != "original-clip" {
			t.Fatalf("expected original-clip restored, got %q", restored)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for clipboard restore")
	}
	mu.Lock()
	if !reflect.DeepEqual(sensitiveWrites, []bool{true, false}) {
		t.Fatalf("expected [true, false] sensitive flags, got %v", sensitiveWrites)
	}
	mu.Unlock()

	// Case 2: User copies new text before restore fires -> compare-and-restore aborts
	if _, err := inj.InjectWithStats("语音内容二"); err != nil {
		t.Fatalf("InjectWithStats 2 failed: %v", err)
	}
	mu.Lock()
	clipboardData = []byte("user-new-copy")
	mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	mu.Lock()
	if string(clipboardData) != "user-new-copy" {
		t.Fatalf("expected user-new-copy preserved, got %q", string(clipboardData))
	}
	mu.Unlock()

	// Case 3: Read error during compare-and-restore -> fail-safe skip
	mu.Lock()
	clipboardData = []byte("original-before-image")
	mu.Unlock()
	if _, err := inj.InjectWithStats("语音内容三"); err != nil {
		t.Fatalf("InjectWithStats 3 failed: %v", err)
	}
	mu.Lock()
	readErr = errors.New("not text/plain")
	clipboardData = []byte("png-binary")
	mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	mu.Lock()
	if string(clipboardData) != "png-binary" {
		t.Fatalf("expected fail-safe skip on read error, got %q", string(clipboardData))
	}
	mu.Unlock()
}

func TestBackToBackDictationReusesAndRestoresOriginalSnapshot(t *testing.T) {
	cfg := config.InjectorConfig{
		PasteShortcut:    "ctrl+v",
		PasteDelayMs:     0,
		RestoreClipboard: true,
		RestoreDelayMs:   60,
	}

	var mu sync.Mutex
	clipboardData := []byte("user-original")
	var readCalls int
	restoreCh := make(chan string, 4)

	inj := NewWaylandTextInjector(cfg)
	t.Cleanup(inj.Cleanup)

	inj.readClipboardFn = func() (*clipboardSnapshot, bool, string) {
		mu.Lock()
		defer mu.Unlock()
		readCalls++
		return &clipboardSnapshot{data: append([]byte(nil), clipboardData...), mimeType: textPlainUTF8Mime}, false, "ok"
	}
	inj.readCurrentTextFn = func() (string, error) {
		mu.Lock()
		defer mu.Unlock()
		return string(clipboardData), nil
	}
	inj.writeClipboardFn = func(data []byte, mimeType string, sensitive bool) error {
		mu.Lock()
		clipboardData = append([]byte(nil), data...)
		mu.Unlock()
		if !sensitive {
			restoreCh <- string(data)
		}
		return nil
	}
	inj.clearClipboardFn = func() error { return nil }
	inj.triggerPasteFn = func(config.InjectorConfig) error { return nil }

	// First dictation starts and injects while restore timer is still pending
	inj.BeginBackup()
	if _, err := inj.InjectWithStats("第一句"); err != nil {
		t.Fatalf("inject 1 failed: %v", err)
	}

	// Immediately start second dictation before 60ms restore timer fires, then cancel it
	inj.BeginBackup()
	mu.Lock()
	if readCalls != 1 {
		t.Fatalf("expected BeginBackup to reuse pending snapshot without re-reading voice text, got %d reads", readCalls)
	}
	mu.Unlock()

	inj.CancelBackup()
	select {
	case restored := <-restoreCh:
		if restored != "user-original" {
			t.Fatalf("expected user-original restored after CancelBackup, got %q", restored)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for re-armed restore after CancelBackup")
	}
}

func TestReadLimitedCommandOutputTruncatesWithoutTimeout(t *testing.T) {
	started := time.Now()
	out, truncated, _, err := readLimitedCommandOutput(context.Background(), 2*time.Second, 1024, "sh", "-c", "yes x")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("expected nil error on truncated stream, got %v", err)
	}
	if !truncated {
		t.Fatalf("expected truncated=true, got false (len=%d)", len(out))
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("expected immediate cancellation without waiting for timeout, took %v", elapsed)
	}
}

func TestEnsureYdotooldReapsTimedOutProcess(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "ydotoold.pid")
	fakeBin := filepath.Join(dir, "ydotoold")
	script := "#!/bin/sh\necho $$ > " + pidFile + "\nexec sleep 30\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ydotoold: %v", err)
	}

	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("YDOTOOL_SOCKET", filepath.Join(dir, "never.sock"))

	origTimeout := ydotooldStartTimeout
	ydotooldStartTimeout = 150 * time.Millisecond
	t.Cleanup(func() { ydotooldStartTimeout = origTimeout })

	inj := NewWaylandTextInjector(config.DefaultConfig().Injector)
	err := inj.EnsureYdotoold()
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error from EnsureYdotoold, got %v", err)
	}
	if inj.ydotooldCmd != nil {
		t.Fatalf("expected ydotooldCmd cleared on startup timeout")
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("expected fake ydotoold to write PID file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid pid %q: %v", string(rawPID), err)
	}
	if killErr := syscall.Kill(pid, 0); !errors.Is(killErr, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("expected timed-out ydotoold child (pid=%d) to be killed and reaped, kill(0)=%v", pid, killErr)
	}
}
