package logger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatingFileWriterAndInitLogging(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "voice-type.log")

	w, err := newRotatingFileWriter(logPath, 64)
	if err != nil {
		t.Fatalf("newRotatingFileWriter failed: %v", err)
	}
	if _, err := w.Write([]byte(strings.Repeat("a", 50) + "\n")); err != nil {
		t.Fatalf("first write failed: %v", err)
	}
	if _, err := w.Write([]byte(strings.Repeat("b", 30) + "\n")); err != nil {
		t.Fatalf("second write failed: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close failed: %v", err)
	}

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup file: %v", err)
	}

	gotPath, err := InitFileLogging(filepath.Join(dir, "runtime.log"))
	if err != nil {
		t.Fatalf("InitFileLogging failed: %v", err)
	}
	defer Close()

	SetLevel("info")
	Infof("stage=%s ok=%t", "test", true)
	Debugf("should_not_appear")

	data, err := os.ReadFile(gotPath)
	if err != nil {
		t.Fatalf("read log file failed: %v", err)
	}
	s := string(data)
	if !strings.Contains(s, "[INFO] stage=test ok=true") {
		t.Fatalf("expected info log in file, got %q", s)
	}
	if strings.Contains(s, "should_not_appear") {
		t.Fatalf("did not expect debug log at info level, got %q", s)
	}
}
