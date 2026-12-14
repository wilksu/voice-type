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

	t.Run("simplified-defaults-and-http-asr", func(t *testing.T) {
		pKeep := filepath.Join(dir, "keep.json")
		if err := os.WriteFile(pKeep, []byte(`{"polish":{"strip_trailing_period":false}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgKeep, err := Load(pKeep)
		if err != nil {
			t.Fatalf("Load keep failed: %v", err)
		}
		if cfgKeep.Polish.StripTrailingPeriod || cfgKeep.Polish.Enabled {
			t.Fatalf("expected strip=false enabled=false, got strip=%v enabled=%v", cfgKeep.Polish.StripTrailingPeriod, cfgKeep.Polish.Enabled)
		}

		pStrip := filepath.Join(dir, "strip.json")
		if err := os.WriteFile(pStrip, []byte(`{"polish":{"strip_trailing_period":true}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgStrip, err := Load(pStrip)
		if err != nil {
			t.Fatalf("Load strip failed: %v", err)
		}
		if !cfgStrip.Polish.StripTrailingPeriod {
			t.Fatalf("expected strip=true")
		}

		pHTTP := filepath.Join(dir, "http_asr.json")
		if err := os.WriteFile(pHTTP, []byte(`{"asr":{"engine":"http-asr"}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfgHTTP, err := Load(pHTTP)
		if err != nil {
			t.Fatalf("Load http-asr failed: %v", err)
		}
		if cfgHTTP.Asr.HTTPBaseURL != "http://127.0.0.1:8178" || cfgHTTP.Asr.HTTPProtocol != "auto" || cfgHTTP.Asr.HTTPTimeoutSec != 15.0 {
			t.Fatalf("unexpected http-asr defaults: %+v", cfgHTTP.Asr)
		}
	})
}

func TestSaveDefaultForEngine(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")

	written, err := SaveDefaultForEngine(cfgPath, "qwen3-asr", false)
	if err != nil {
		t.Fatalf("SaveDefaultForEngine failed: %v", err)
	}
	if written != cfgPath {
		t.Fatalf("unexpected written path: %s", written)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Asr.Engine != "qwen3-asr" {
		t.Fatalf("Asr.Engine = %q, want qwen3-asr", cfg.Asr.Engine)
	}
	if cfg.Asr.ModelDir != "~/"+DefaultQwen3ASRModelRel {
		t.Fatalf("Asr.ModelDir = %q, want %q", cfg.Asr.ModelDir, "~/"+DefaultQwen3ASRModelRel)
	}

	// Ensure overwrite=false preserves existing config.
	if _, err := SaveDefaultForEngine(cfgPath, "sensevoice", false); err != nil {
		t.Fatalf("SaveDefaultForEngine preserve failed: %v", err)
	}
	cfgAfter, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load after preserve failed: %v", err)
	}
	if cfgAfter.Asr.Engine != "qwen3-asr" {
		t.Fatalf("expected existing config to be preserved, got %q", cfgAfter.Asr.Engine)
	}
}
