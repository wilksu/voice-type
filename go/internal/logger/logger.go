package logger

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	LevelError int32 = iota
	LevelWarn
	LevelInfo
	LevelDebug
)

const (
	defaultMaxLogBytes = 5 * 1024 * 1024 // 5MB per file, keep 1 rotated backup (.1)
	logDirName         = "voice-type"
	logFileName        = "voice-type.log"
)

var (
	currentLevel atomic.Int32
	logMu        sync.Mutex
	activeSink   *rotatingFileWriter
)

func init() {
	currentLevel.Store(LevelInfo)
}

func ParseLevel(s string) int32 {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "error":
		return LevelError
	case "warn", "warning":
		return LevelWarn
	case "debug":
		return LevelDebug
	default:
		return LevelInfo
	}
}

func SetLevel(s string) {
	currentLevel.Store(ParseLevel(s))
}

func DefaultLogPath() string {
	stateHome := strings.TrimSpace(os.Getenv("XDG_STATE_HOME"))
	if stateHome == "" {
		home, _ := os.UserHomeDir()
		stateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(stateHome, logDirName, logFileName)
}

type rotatingFileWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	file     *os.File
	size     int64
}

func newRotatingFileWriter(path string, maxBytes int64) (*rotatingFileWriter, error) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxLogBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	var size int64
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	return &rotatingFileWriter{
		path:     path,
		maxBytes: maxBytes,
		file:     f,
		size:     size,
	}, nil
}

func (w *rotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		return len(p), nil
	}
	if w.size+int64(len(p)) > w.maxBytes && w.size > 0 {
		_ = w.rotateLocked()
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	backup := w.path + ".1"
	_ = os.Remove(backup)
	_ = os.Rename(w.path, backup)
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	w.file = f
	w.size = 0
	return nil
}

func (w *rotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// InitFileLogging configures Go's standard logger to write with microsecond timestamps
// to both stderr (journald) and a persistent rotating log file under XDG_STATE_HOME.
func InitFileLogging(path string) (string, error) {
	if path == "" {
		path = DefaultLogPath()
	}
	w, err := newRotatingFileWriter(path, defaultMaxLogBytes)
	if err != nil {
		return "", err
	}

	logMu.Lock()
	old := activeSink
	activeSink = w
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	log.SetOutput(io.MultiWriter(os.Stderr, w))
	logMu.Unlock()

	if old != nil {
		_ = old.Close()
	}
	return path, nil
}

// Close closes the persistent log file (if initialized) and restores stderr-only logging.
func Close() {
	logMu.Lock()
	old := activeSink
	activeSink = nil
	log.SetOutput(os.Stderr)
	logMu.Unlock()

	if old != nil {
		_ = old.Close()
	}
}

func LogFilePath() string {
	logMu.Lock()
	defer logMu.Unlock()
	if activeSink != nil {
		return activeSink.path
	}
	return DefaultLogPath()
}

func Errorf(format string, args ...any) {
	if currentLevel.Load() >= LevelError {
		log.Printf("[ERROR] "+format, args...)
	}
}

func Warnf(format string, args ...any) {
	if currentLevel.Load() >= LevelWarn {
		log.Printf("[WARN] "+format, args...)
	}
}

func Infof(format string, args ...any) {
	if currentLevel.Load() >= LevelInfo {
		log.Printf("[INFO] "+format, args...)
	}
}

func Debugf(format string, args ...any) {
	if currentLevel.Load() >= LevelDebug {
		log.Printf("[DEBUG] "+format, args...)
	}
}

func FormatKV(pairs ...any) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%v=%v", pairs[i], pairs[i+1])
	}
	return b.String()
}
