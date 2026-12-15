package asrserver

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"voice-type/internal/config"
)

const (
	ContainerName = "voice-type-asr-server"
	ServiceName   = "voice-type-asr-server.service"
	DefaultImage  = "ghcr.io/ggml-org/llama.cpp:server-vulkan"
	DefaultPort   = 8178
)

// Options configures the standalone llama-server GGUF container lifecycle.
type Options struct {
	Runtime    string
	Image      string
	ModelDir   string
	ModelFile  string
	MMProjFile string
	Port       int
}

// DefaultOptions builds Options from httpBaseURL, environment overrides, and repo defaults.
func DefaultOptions(httpBaseURL string) Options {
	opts := Options{
		Runtime:    strings.TrimSpace(os.Getenv("VOICE_TYPE_CONTAINER_ENGINE")),
		Image:      strings.TrimSpace(os.Getenv("VOICE_TYPE_ASR_IMAGE")),
		ModelDir:   strings.TrimSpace(os.Getenv("VOICE_TYPE_GGUF_DIR")),
		ModelFile:  strings.TrimSpace(os.Getenv("VOICE_TYPE_GGUF_MODEL")),
		MMProjFile: strings.TrimSpace(os.Getenv("VOICE_TYPE_GGUF_MMPROJ")),
		Port:       parseLocalPort(httpBaseURL),
	}
	if opts.Image == "" {
		opts.Image = DefaultImage
	}
	if opts.ModelDir == "" {
		opts.ModelDir = config.DefaultQwen3ASRGGUFDir()
	} else {
		opts.ModelDir = config.ExpandHome(opts.ModelDir)
	}
	if opts.ModelFile == "" {
		opts.ModelFile = config.DefaultQwen3ASRGGUFModel
	}
	if opts.MMProjFile == "" {
		opts.MMProjFile = config.DefaultQwen3ASRGGUFMMProj
	}
	if envPort := strings.TrimSpace(os.Getenv("VOICE_TYPE_ASR_PORT")); envPort != "" {
		if p, err := strconv.Atoi(envPort); err == nil && p > 0 && p <= 65535 {
			opts.Port = p
		}
	}
	if opts.Port <= 0 || opts.Port > 65535 {
		opts.Port = DefaultPort
	}
	return opts
}

func parseLocalPort(rawURL string) int {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return DefaultPort
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return DefaultPort
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host != "127.0.0.1" && host != "localhost" {
		return DefaultPort
	}
	if portStr := u.Port(); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return DefaultPort
}

func normalizedOptions(opts Options) Options {
	if strings.TrimSpace(opts.Image) == "" {
		opts.Image = DefaultImage
	}
	if strings.TrimSpace(opts.ModelDir) == "" {
		opts.ModelDir = config.DefaultQwen3ASRGGUFDir()
	} else {
		opts.ModelDir = config.ExpandHome(opts.ModelDir)
	}
	if strings.TrimSpace(opts.ModelFile) == "" {
		opts.ModelFile = config.DefaultQwen3ASRGGUFModel
	}
	if strings.TrimSpace(opts.MMProjFile) == "" {
		opts.MMProjFile = config.DefaultQwen3ASRGGUFMMProj
	}
	if opts.Port <= 0 || opts.Port > 65535 {
		opts.Port = DefaultPort
	}
	return opts
}

// DetectRuntime finds an installed container engine (podman preferred, then docker).
func DetectRuntime(preferred string) (name string, absPath string, err error) {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		p, err := exec.LookPath(preferred)
		if err != nil {
			return "", "", fmt.Errorf("requested container runtime %q not found in PATH (requires podman or docker): %w", preferred, err)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		return filepath.Base(preferred), abs, nil
	}

	for _, candidate := range []string{"podman", "docker"} {
		if p, err := exec.LookPath(candidate); err == nil {
			abs, err := filepath.Abs(p)
			if err != nil {
				abs = p
			}
			return candidate, abs, nil
		}
	}
	return "", "", fmt.Errorf("no container runtime found in PATH (install podman or docker)")
}

// ValidateModelFiles verifies that opts.ModelDir and both required GGUF files exist and are non-empty.
func ValidateModelFiles(opts Options) error {
	opts = normalizedOptions(opts)
	info, err := os.Stat(opts.ModelDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("GGUF model directory missing: %s (expected %s and %s)", opts.ModelDir, opts.ModelFile, opts.MMProjFile)
	}

	for _, name := range []string{opts.ModelFile, opts.MMProjFile} {
		path := filepath.Join(opts.ModelDir, name)
		fi, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("required GGUF file missing: %s", path)
		}
		if fi.IsDir() {
			return fmt.Errorf("expected GGUF file but found directory: %s", path)
		}
		if fi.Size() == 0 {
			return fmt.Errorf("GGUF file is empty: %s", path)
		}
	}
	return nil
}

// ValidateDependencies checks container runtime, Vulkan /dev/dri, and required GGUF model files.
func ValidateDependencies(opts Options) (runtimeName, runtimePath string, err error) {
	opts = normalizedOptions(opts)
	runtimeName, runtimePath, err = DetectRuntime(opts.Runtime)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat("/dev/dri"); err != nil {
		return "", "", fmt.Errorf("Vulkan GPU device /dev/dri not available: %w", err)
	}
	if err := ValidateModelFiles(opts); err != nil {
		return "", "", err
	}
	return runtimeName, runtimePath, nil
}

func hasSELinux() bool {
	_, err := os.Stat("/sys/fs/selinux")
	return err == nil
}

// BuildRunArgs constructs the `run` command arguments for podman or docker.
func BuildRunArgs(runtimeName string, opts Options, detached bool) []string {
	opts = normalizedOptions(opts)
	modelDir := opts.ModelDir
	if abs, err := filepath.Abs(modelDir); err == nil {
		modelDir = abs
	}

	args := []string{"run"}
	if detached {
		args = append(args, "-d", "--restart", "unless-stopped")
	} else {
		args = append(args, "--rm")
	}
	args = append(args,
		"--name", ContainerName,
		"--network", "host",
		"--device", "/dev/dri:/dev/dri",
		// Cap container RAM (0 swap) and glibc arenas so high-core hosts don't accumulate 64 MiB arenas.
		"--memory", "3g",
		"--memory-swap", "3g",
		"-e", "MALLOC_ARENA_MAX=2",
	)
	if runtimeName == "podman" || hasSELinux() {
		args = append(args, "--security-opt", "label=disable")
	}
	args = append(args,
		"-v", fmt.Sprintf("%s:/models:ro", modelDir),
		opts.Image,
		"-m", "/models/"+opts.ModelFile,
		"--mmproj", "/models/"+opts.MMProjFile,
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(opts.Port),
		"-ngl", "99",
		"-c", "4096",
		"-np", "1",
		"-fa", "auto",
		// Disable llama-server's default 8 GiB RAM prompt cache (every audio clip is unique) and cap HTTP threads.
		"--cache-ram", "0",
		"--no-cache-prompt",
		"--no-cache-idle-slots",
		"--threads-http", "2",
		"--no-webui",
		"-to", "60",
	)
	return args
}

func quoteSystemdArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if !strings.ContainsAny(arg, " \t\n\"'\\$") {
		return arg
	}
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`)
	return `"` + replacer.Replace(arg) + `"`
}

func joinSystemdCommand(binPath string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, quoteSystemdArg(binPath))
	for _, a := range args {
		parts = append(parts, quoteSystemdArg(a))
	}
	return strings.Join(parts, " ")
}

// RenderSystemdUnit generates the systemd --user service unit contents.
func RenderSystemdUnit(runtimeName, runtimePath string, opts Options) string {
	runArgs := BuildRunArgs(runtimeName, opts, false)
	qBin := quoteSystemdArg(runtimePath)
	return fmt.Sprintf(`[Unit]
Description=voice-type Qwen3-ASR GGUF HTTP server (llama-server Vulkan)
After=graphical-session.target
StartLimitIntervalSec=120
StartLimitBurst=5

[Service]
Type=simple
ExecStartPre=-%s rm -f %s
ExecStart=%s
ExecStop=-%s stop -t 10 %s
ExecStopPost=-%s rm -f %s
KillMode=mixed
Restart=always
RestartSec=5
TimeoutStartSec=120
TimeoutStopSec=30

[Install]
WantedBy=graphical-session.target
`, qBin, ContainerName, joinSystemdCommand(runtimePath, runArgs), qBin, ContainerName, qBin, ContainerName)
}

// UnitPath returns the path to the user systemd unit for voice-type-asr-server.
func UnitPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user", ServiceName)
}

// IsServiceInstalled returns true if the user systemd unit exists on disk.
func IsServiceInstalled() bool {
	_, err := os.Stat(UnitPath())
	return err == nil
}

// HealthCheck probes the llama-server /health HTTP endpoint once.
func HealthCheck(port int, timeout time.Duration) error {
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d from /health", resp.StatusCode)
	}
	return nil
}

// WaitHealthy polls /health until it returns 200 OK or maxWait elapses.
func WaitHealthy(port int, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	var lastErr error
	for {
		lastErr = HealthCheck(port, 2*time.Second)
		if lastErr == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("asr-server did not become healthy on 127.0.0.1:%d within %s: %w", port, maxWait, lastErr)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func runCmd(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

// Check prints dependency and runtime diagnostics for voice-type asr-server.
func Check(opts Options) error {
	opts = normalizedOptions(opts)
	ok := true
	fmt.Println("=== voice-type asr-server dependency check ===")

	rtName, rtPath, rtErr := DetectRuntime(opts.Runtime)
	if rtErr != nil {
		fmt.Printf("  container runtime : MISSING (%v)\n", rtErr)
		ok = false
	} else {
		fmt.Printf("  container runtime : OK (%s -> %s)\n", rtName, rtPath)
	}

	if _, err := os.Stat("/dev/dri"); err != nil {
		fmt.Printf("  Vulkan GPU (/dev/dri): MISSING (%v)\n", err)
		ok = false
	} else {
		fmt.Println("  Vulkan GPU (/dev/dri): OK")
	}

	fmt.Printf("  GGUF model dir    : %s\n", opts.ModelDir)
	for _, name := range []string{opts.ModelFile, opts.MMProjFile} {
		p := filepath.Join(opts.ModelDir, name)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			fmt.Printf("  GGUF file %-28s : MISSING (%s)\n", name, p)
			ok = false
		} else {
			fmt.Printf("  GGUF file %-28s : OK (%.1f MiB)\n", name, float64(fi.Size())/(1024*1024))
		}
	}

	if IsServiceInstalled() {
		fmt.Printf("  systemd user unit : INSTALLED (%s)\n", UnitPath())
	} else {
		fmt.Printf("  systemd user unit : NOT INSTALLED (%s)\n", UnitPath())
	}

	if rtPath != "" {
		out, err := exec.Command(rtPath, "ps", "-a", "--filter", "name=^"+ContainerName+"$", "--format", "{{.Names}} ({{.Status}})").Output()
		status := strings.TrimSpace(string(out))
		if err == nil && status != "" {
			fmt.Printf("  container status  : %s\n", status)
		} else {
			fmt.Println("  container status  : NOT CREATED")
		}
	}

	if err := HealthCheck(opts.Port, 2*time.Second); err == nil {
		fmt.Printf("  HTTP /health      : OK (http://127.0.0.1:%d/health)\n", opts.Port)
	} else {
		fmt.Printf("  HTTP /health      : NOT REACHABLE (http://127.0.0.1:%d/health: %v)\n", opts.Port, err)
	}

	if !ok {
		return fmt.Errorf("missing required dependencies for voice-type asr-server")
	}
	return nil
}

// Start launches the asr-server (via systemd if installed, otherwise detached container).
func Start(opts Options) error {
	opts = normalizedOptions(opts)
	rtName, rtPath, err := ValidateDependencies(opts)
	if err != nil {
		return err
	}

	if IsServiceInstalled() {
		if err := runCmd("systemctl", "--user", "start", ServiceName); err != nil {
			return err
		}
		return WaitHealthy(opts.Port, 90*time.Second)
	}

	_ = exec.Command(rtPath, "rm", "-f", ContainerName).Run()
	runArgs := BuildRunArgs(rtName, opts, true)
	if err := runCmd(rtPath, runArgs...); err != nil {
		return err
	}
	return WaitHealthy(opts.Port, 60*time.Second)
}

// Stop stops the systemd service (if installed) and removes the managed container.
func Stop(opts Options) error {
	opts = normalizedOptions(opts)
	if IsServiceInstalled() {
		_ = runCmd("systemctl", "--user", "stop", ServiceName)
	}
	if _, rtPath, err := DetectRuntime(opts.Runtime); err == nil {
		_ = exec.Command(rtPath, "rm", "-f", ContainerName).Run()
	}
	return nil
}

// Restart restarts the systemd service if installed, or recreates the detached container.
func Restart(opts Options) error {
	opts = normalizedOptions(opts)
	if _, _, err := ValidateDependencies(opts); err != nil {
		return err
	}
	if IsServiceInstalled() {
		if err := runCmd("systemctl", "--user", "restart", ServiceName); err != nil {
			return err
		}
		return WaitHealthy(opts.Port, 90*time.Second)
	}
	_ = Stop(opts)
	return Start(opts)
}

// Status prints systemd service, container, and HTTP /health status.
func Status(opts Options) error {
	opts = normalizedOptions(opts)
	if IsServiceInstalled() {
		_ = runCmd("systemctl", "--user", "status", ServiceName, "--no-pager")
	}
	if _, rtPath, err := DetectRuntime(opts.Runtime); err == nil {
		_ = runCmd(rtPath, "ps", "-a", "--filter", "name=^"+ContainerName+"$")
	}
	if err := HealthCheck(opts.Port, 2*time.Second); err == nil {
		fmt.Printf("HTTP /health: OK (http://127.0.0.1:%d/health)\n", opts.Port)
		return nil
	} else {
		fmt.Printf("HTTP /health: NOT REACHABLE (http://127.0.0.1:%d/health: %v)\n", opts.Port, err)
		return err
	}
}

// Logs tails either journald logs (when systemd unit is installed) or container logs.
func Logs(opts Options) error {
	opts = normalizedOptions(opts)
	if IsServiceInstalled() {
		return runCmd("journalctl", "--user", "-u", ServiceName, "-f", "--no-pager")
	}
	_, rtPath, err := DetectRuntime(opts.Runtime)
	if err != nil {
		return err
	}
	return runCmd(rtPath, "logs", "-f", "--tail", "100", ContainerName)
}

// Install writes, enables, and starts the user systemd unit for voice-type-asr-server.
func Install(opts Options) error {
	opts = normalizedOptions(opts)
	rtName, rtPath, err := ValidateDependencies(opts)
	if err != nil {
		return err
	}

	_ = exec.Command(rtPath, "rm", "-f", ContainerName).Run()

	unitPath := UnitPath()
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return err
	}
	unit := RenderSystemdUnit(rtName, rtPath, opts)
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote %s\n", unitPath)

	if err := runCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := runCmd("systemctl", "--user", "enable", "--now", ServiceName); err != nil {
		return err
	}
	return WaitHealthy(opts.Port, 90*time.Second)
}

// Uninstall disables/removes the user systemd unit and stops/removes any managed container.
// Model files on disk are preserved.
func Uninstall(opts Options) error {
	opts = normalizedOptions(opts)
	_ = runCmd("systemctl", "--user", "disable", "--now", ServiceName)
	unitPath := UnitPath()
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = runCmd("systemctl", "--user", "daemon-reload")
	_ = exec.Command("systemctl", "--user", "reset-failed", ServiceName).Run()
	if _, rtPath, err := DetectRuntime(opts.Runtime); err == nil {
		_ = exec.Command(rtPath, "rm", "-f", ContainerName).Run()
	}
	fmt.Printf("Removed %s\n", unitPath)
	return nil
}
