package hotwords

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreHotReloadAndLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hotwords.txt")
	if err := WriteRaw(p, "# comment\nPR\npr\n合入\n黑盒，Go语言\n"); err != nil {
		t.Fatal(err)
	}
	store := NewStore(p)

	if got := store.Count(); got != 4 {
		t.Fatalf("Count() = %d, want 4", got)
	}
	if got := store.CSV(3); got != "PR,合入,黑盒" {
		t.Fatalf("CSV(3) = %q, want %q", got, "PR,合入,黑盒")
	}
	if got := store.CSV(50); got != "PR,合入,黑盒,Go语言" {
		t.Fatalf("CSV(50) = %q, want all deduplicated words", got)
	}

	// Update file mtime/content and ensure hot reload works without recreating Store
	time.Sleep(15 * time.Millisecond)
	if err := WriteRaw(p, "Codex\nPR\n"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	_ = os.Chtimes(p, now, now)

	if reloaded := store.CSV(2); reloaded != "Codex,PR" {
		t.Fatalf("expected hot-reloaded words Codex,PR, got %q", reloaded)
	}
}

func TestAddAndRemoveWords(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hotwords.txt")
	added, err := AddWords(p, "PR", "合入", "pr")
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[0] != "PR" || added[1] != "合入" {
		t.Fatalf("unexpected added words: %v", added)
	}
	removed, err := RemoveWord(p, "pr")
	if err != nil || !removed {
		t.Fatalf("expected PR removed, removed=%v err=%v", removed, err)
	}
	raw, _ := ReadRaw(p)
	if strings.Contains(raw, "PR") || !strings.Contains(raw, "合入") {
		t.Fatalf("unexpected remaining hotwords file: %q", raw)
	}
}
