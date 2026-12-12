package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdaptiveThreads(t *testing.T) {
	cases := []struct {
		name        string
		numCPU      int
		totalRAMMiB uint64
		want        int
	}{
		{"single-core-2gb", 1, 2048, 1},
		{"low-2c-4gb", 2, 4096, 2},
		{"low-4c-8gb", 4, 8192, 2},
		{"mid-8c-8gb", 8, 8192, 4},
		{"mid-12c-16gb", 12, 16384, 6},
		{"mid-16c-8gb-ram-capped", 16, 8192, 4},
		{"high-16c-32gb", 16, 32768, 8},
		{"high-32c-48gb", 32, 49152, 8},
		{"unknown-ram-16c", 16, 0, 8},
		{"unknown-ram-4c", 4, 0, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AdaptiveThreads(tc.numCPU, tc.totalRAMMiB); got != tc.want {
				t.Fatalf("AdaptiveThreads(%d, %d) = %d, want %d", tc.numCPU, tc.totalRAMMiB, got, tc.want)
			}
		})
	}
}

func TestResolveNumThreads(t *testing.T) {
	if got := ResolveNumThreads(0, 16, 8192); got != 4 {
		t.Fatalf("ResolveNumThreads(0, 16, 8192) = %d, want 4", got)
	}
	if got := ResolveNumThreads(-2, 32, 49152); got != 8 {
		t.Fatalf("ResolveNumThreads(-2, 32, 49152) = %d, want 8", got)
	}
	if got := ResolveNumThreads(6, 16, 32768); got != 6 {
		t.Fatalf("ResolveNumThreads(6, 16, 32768) = %d, want 6", got)
	}
	if got := ResolveNumThreads(12, 4, 32768); got != 4 {
		t.Fatalf("ResolveNumThreads(12, 4, 32768) = %d, want 4", got)
	}
}

func TestLoadDefaultsAndOverrides(t *testing.T) {
	dir := t.TempDir()

	t.Run("missing-file-uses-defaults", func(t *testing.T) {
		cfg, err := Load(filepath.Join(dir, "missing.json"))
		if err != nil {
			t.Fatalf("Load missing failed: %v", err)
		}
		if cfg.Asr.IdleUnloadSec != 600 {
			t.Fatalf("IdleUnloadSec = %d, want 600", cfg.Asr.IdleUnloadSec)
		}
		if cfg.Asr.NumThreads != 0 {
			t.Fatalf("NumThreads = %d, want 0", cfg.Asr.NumThreads)
		}
	})

	t.Run("omitted-fields-keep-defaults", func(t *testing.T) {
		p := filepath.Join(dir, "omitted.json")
		if err := os.WriteFile(p, []byte(`{"asr":{"engine":"qwen3-asr"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load omitted failed: %v", err)
		}
		if cfg.Asr.IdleUnloadSec != 600 {
			t.Fatalf("IdleUnloadSec = %d, want 600", cfg.Asr.IdleUnloadSec)
		}
		if cfg.Asr.NumThreads != 0 {
			t.Fatalf("NumThreads = %d, want 0", cfg.Asr.NumThreads)
		}
	})

	t.Run("explicit-zero-and-negative", func(t *testing.T) {
		p := filepath.Join(dir, "explicit.json")
		if err := os.WriteFile(p, []byte(`{"asr":{"engine":"sensevoice","idle_unload_sec":0,"num_threads":-3}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load explicit failed: %v", err)
		}
		if cfg.Asr.IdleUnloadSec != 0 {
			t.Fatalf("IdleUnloadSec = %d, want 0", cfg.Asr.IdleUnloadSec)
		}
		if cfg.Asr.NumThreads != 0 {
			t.Fatalf("NumThreads = %d, want 0", cfg.Asr.NumThreads)
		}
	})
}
