package asrserver

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"voice-type/internal/config"
)

func TestDefaultOptionsPortAndEnv(t *testing.T) {
	t.Setenv("VOICE_TYPE_CONTAINER_ENGINE", "")
	t.Setenv("VOICE_TYPE_ASR_IMAGE", "")
	t.Setenv("VOICE_TYPE_GGUF_DIR", "")
	t.Setenv("VOICE_TYPE_GGUF_MODEL", "")
	t.Setenv("VOICE_TYPE_GGUF_MMPROJ", "")
	t.Setenv("VOICE_TYPE_ASR_PORT", "")

	opts := DefaultOptions("http://127.0.0.1:9123")
	if opts.Port != 9123 {
		t.Fatalf("expected port 9123 from localhost URL, got %d", opts.Port)
	}
	if opts.Image != DefaultImage {
		t.Fatalf("unexpected default image: %s", opts.Image)
	}
	if opts.ModelDir != config.DefaultQwen3ASRGGUFDir() {
		t.Fatalf("unexpected model dir: %s", opts.ModelDir)
	}

	optsRemote := DefaultOptions("https://asr.example.com:8443/v1")
	if optsRemote.Port != DefaultPort {
		t.Fatalf("remote URL should fall back to default port %d, got %d", DefaultPort, optsRemote.Port)
	}

	t.Setenv("VOICE_TYPE_ASR_PORT", "8200")
	t.Setenv("VOICE_TYPE_ASR_IMAGE", "ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan")
	optsEnv := DefaultOptions("http://localhost:8178")
	if optsEnv.Port != 8200 {
		t.Fatalf("expected env port override 8200, got %d", optsEnv.Port)
	}
	if optsEnv.Image != "ghcr.nju.edu.cn/ggml-org/llama.cpp:server-vulkan" {
		t.Fatalf("expected env image override, got %s", optsEnv.Image)
	}
}

func TestBuildRunArgsForegroundAndDetached(t *testing.T) {
	opts := Options{
		Image:      DefaultImage,
		ModelDir:   "/tmp/models",
		ModelFile:  config.DefaultQwen3ASRGGUFModel,
		MMProjFile: config.DefaultQwen3ASRGGUFMMProj,
		Port:       8178,
	}

	fg := BuildRunArgs("podman", opts, false)
	if !slices.Contains(fg, "--rm") {
		t.Fatalf("foreground args must include --rm: %v", fg)
	}
	if slices.Contains(fg, "-d") {
		t.Fatalf("foreground args must not include -d: %v", fg)
	}
	if !slices.Contains(fg, "--security-opt") || !slices.Contains(fg, "label=disable") {
		t.Fatalf("podman args must include --security-opt label=disable: %v", fg)
	}
	if !slices.Contains(fg, "/tmp/models:/models:ro") {
		t.Fatalf("args must mount model dir read-only: %v", fg)
	}

	joined := strings.Join(fg, " ")
	for _, required := range []string{
		"--name " + ContainerName,
		"--network host",
		"--device /dev/dri:/dev/dri",
		"--memory 3g",
		"--memory-swap 3g",
		"-e MALLOC_ARENA_MAX=2",
		"--host 127.0.0.1",
		"--port 8178",
		"-ngl 99",
		"-c 4096",
		"-np 1",
		"-fa auto",
		"--cache-ram 0",
		"--no-cache-prompt",
		"--no-cache-idle-slots",
		"--threads-http 2",
		"--no-webui",
		"-to 60",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("missing %q in args: %s", required, joined)
		}
	}

	det := BuildRunArgs("docker", opts, true)
	if !slices.Contains(det, "-d") || !slices.Contains(det, "unless-stopped") {
		t.Fatalf("detached args must include -d and unless-stopped: %v", det)
	}
	if slices.Contains(det, "--rm") {
		t.Fatalf("detached args must not include --rm: %v", det)
	}
}

func TestRenderSystemdUnitQuoting(t *testing.T) {
	opts := Options{
		Image:      DefaultImage,
		ModelDir:   "/tmp/my models/qwen3",
		ModelFile:  "Qwen3-ASR-1.7B-Q8_0.gguf",
		MMProjFile: "mmproj-Qwen3-ASR-1.7B-Q8_0.gguf",
		Port:       8178,
	}
	unit := RenderSystemdUnit("podman", "/usr/local/bin/podman wrapper", opts)
	if strings.Contains(unit, "network-online.target") {
		t.Fatalf("user systemd unit should not depend on network-online.target:\n%s", unit)
	}
	for _, want := range []string{
		`After=graphical-session.target`,
		`StartLimitIntervalSec=120`,
		`StartLimitBurst=5`,
		`ExecStartPre=-"/usr/local/bin/podman wrapper" rm -f ` + ContainerName,
		`ExecStart="/usr/local/bin/podman wrapper" run --rm`,
		`"/tmp/my models/qwen3:/models:ro"`,
		`ExecStop=-"/usr/local/bin/podman wrapper" stop -t 10 ` + ContainerName,
		`ExecStopPost=-"/usr/local/bin/podman wrapper" rm -f ` + ContainerName,
		`KillMode=mixed`,
		`Restart=always`,
		`TimeoutStopSec=30`,
		`WantedBy=graphical-session.target`,
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("rendered unit missing %q:\n%s", want, unit)
		}
	}
}

func TestValidateModelFiles(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "missing")
	opts := Options{
		ModelDir:   missingDir,
		ModelFile:  config.DefaultQwen3ASRGGUFModel,
		MMProjFile: config.DefaultQwen3ASRGGUFMMProj,
	}
	if err := ValidateModelFiles(opts); err == nil {
		t.Fatalf("expected error for missing directory")
	}

	dir := t.TempDir()
	opts.ModelDir = dir
	if err := ValidateModelFiles(opts); err == nil {
		t.Fatalf("expected error for missing model file")
	}

	modelPath := filepath.Join(dir, opts.ModelFile)
	mmprojPath := filepath.Join(dir, opts.MMProjFile)
	if err := os.WriteFile(modelPath, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateModelFiles(opts); err == nil {
		t.Fatalf("expected error for missing mmproj file")
	}

	if err := os.WriteFile(mmprojPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateModelFiles(opts); err == nil {
		t.Fatalf("expected error for empty mmproj file")
	}

	if err := os.WriteFile(mmprojPath, []byte("mmproj"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateModelFiles(opts); err != nil {
		t.Fatalf("expected valid model files to succeed, got: %v", err)
	}
}
