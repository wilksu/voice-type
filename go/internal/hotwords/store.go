package hotwords

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const DefaultMaxHotwords = 50

// Store manages a hot-reloading plain hotword list backed by hotwords.txt.
// Changes to the file take effect on the very next utterance without restarting.
type Store struct {
	mu       sync.Mutex
	filePath string

	loaded   bool
	fileExst bool
	modTime  time.Time
	fileSize int64
	words    []string
}

func NewStore(filePath string) *Store {
	return &Store{
		filePath: strings.TrimSpace(filePath),
	}
}

func (s *Store) UpdatePath(filePath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	trimmed := strings.TrimSpace(filePath)
	if trimmed != s.filePath {
		s.filePath = trimmed
		s.loaded = false
	}
}

func (s *Store) refreshLocked() {
	var (
		exists  bool
		modTime time.Time
		size    int64
	)
	if s.filePath != "" {
		if info, err := os.Stat(s.filePath); err == nil && !info.IsDir() {
			exists = true
			modTime = info.ModTime()
			size = info.Size()
		}
	}
	if s.loaded && exists == s.fileExst && modTime.Equal(s.modTime) && size == s.fileSize {
		return
	}

	var fileContent string
	if exists {
		if raw, err := os.ReadFile(s.filePath); err == nil {
			fileContent = string(raw)
		}
	}
	s.words = parseWords(fileContent)
	s.loaded = true
	s.fileExst = exists
	s.modTime = modTime
	s.fileSize = size
}

func splitItems(line string) []string {
	normalized := strings.ReplaceAll(line, "，", ",")
	parts := strings.Split(normalized, ",")
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parseWords(content string) []string {
	seen := make(map[string]bool)
	var words []string
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		for _, item := range splitItems(trimmed) {
			key := strings.ToLower(item)
			if seen[key] {
				continue
			}
			seen[key] = true
			words = append(words, item)
		}
	}
	return words
}

// Words returns up to limit unique hotwords prioritized by declaration order.
func (s *Store) Words(limit int) []string {
	if limit <= 0 {
		return nil
	}
	s.mu.Lock()
	s.refreshLocked()
	src := s.words
	s.mu.Unlock()

	if len(src) == 0 {
		return nil
	}
	if len(src) > limit {
		src = src[:limit]
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

// CSV returns an ASCII comma-separated hotwords string suitable for ASR prompts.
func (s *Store) CSV(limit int) string {
	words := s.Words(limit)
	if len(words) == 0 {
		return ""
	}
	return strings.Join(words, ",")
}

// Count returns the total number of unique hotwords in hotwords.txt.
func (s *Store) Count() int {
	s.mu.Lock()
	s.refreshLocked()
	n := len(s.words)
	s.mu.Unlock()
	return n
}

// ReadRaw returns the raw text of hotwords.txt (empty string if missing).
func ReadRaw(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// WriteRaw atomically saves raw hotwords.txt contents.
func WriteRaw(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	cleaned := strings.ReplaceAll(content, "\r\n", "\n")
	if cleaned != "" && !strings.HasSuffix(cleaned, "\n") {
		cleaned += "\n"
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".hotwords-*.tmp")
	if err != nil {
		return os.WriteFile(path, []byte(cleaned), 0o644)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(cleaned); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

// AddWords appends one or more hotword entries (ignoring duplicates) to hotwords.txt.
func AddWords(path string, words ...string) ([]string, error) {
	raw, err := ReadRaw(path)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool)
	for _, w := range parseWords(raw) {
		existing[strings.ToLower(w)] = true
	}

	var added []string
	var buf strings.Builder
	buf.WriteString(raw)
	if raw != "" && !strings.HasSuffix(raw, "\n") {
		buf.WriteByte('\n')
	}
	for _, w := range words {
		for _, item := range splitItems(w) {
			key := strings.ToLower(item)
			if existing[key] {
				continue
			}
			existing[key] = true
			buf.WriteString(item)
			buf.WriteByte('\n')
			added = append(added, item)
		}
	}
	if len(added) == 0 {
		return nil, nil
	}
	if err := WriteRaw(path, buf.String()); err != nil {
		return nil, err
	}
	return added, nil
}

// RemoveWord removes matching entries (case-insensitive) from hotwords.txt.
func RemoveWord(path, target string) (bool, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return false, nil
	}
	raw, err := ReadRaw(path)
	if err != nil || raw == "" {
		return false, err
	}
	want := strings.ToLower(target)
	var outLines []string
	removed := false
	for _, line := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			outLines = append(outLines, line)
			continue
		}
		var kept []string
		for _, item := range splitItems(t) {
			if strings.ToLower(item) == want {
				removed = true
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) > 0 {
			outLines = append(outLines, strings.Join(kept, ", "))
		}
	}
	if !removed {
		return false, nil
	}
	content := strings.Join(outLines, "\n")
	if content != "" {
		content += "\n"
	}
	return true, WriteRaw(path, content)
}
