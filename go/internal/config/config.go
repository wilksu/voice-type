package config

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	DefaultConfigRel          = ".config/voice-type/config.json"
	DefaultHotwordsRel        = ".config/voice-type/hotwords.txt"
	DefaultSenseVoiceModelRel = ".local/share/voice-type/models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17"
	DefaultQwen3ASRModelRel   = ".local/share/voice-type/models/sherpa-onnx-qwen3-asr-0.6B-int8"
	DefaultQwen3ASRGGUFRel    = ".local/share/voice-type/models/qwen3-asr-1.7b-gguf"
	DefaultQwen3ASRGGUFModel  = "Qwen3-ASR-1.7B-Q8_0.gguf"
	DefaultQwen3ASRGGUFMMProj = "mmproj-Qwen3-ASR-1.7B-Q8_0.gguf"
	DefaultModelRel           = DefaultSenseVoiceModelRel
)

type HotkeyConfig struct {
	Key            string  `json:"key"`
	Mode           string  `json:"mode"`
	MinDurationSec float64 `json:"min_duration_sec"`
	MaxDurationSec float64 `json:"max_duration_sec"`
	PreRollMs      int     `json:"pre_roll_ms"`
}

type AsrConfig struct {
	Engine         string  `json:"engine"` // "sensevoice" | "qwen3-asr" | "http-asr"
	ModelDir       string  `json:"model_dir"`
	NumThreads     int     `json:"num_threads"` // 0 = auto (adaptive to CPU cores & RAM)
	Language       string  `json:"language"`
	UseITN         bool    `json:"use_itn"`
	UseInt8        bool    `json:"use_int8"`
	IdleUnloadSec  int     `json:"idle_unload_sec"`           // Unload idle local ASR model after N seconds (0 = keep loaded)
	HotwordsFile   string  `json:"hotwords_file,omitempty"`   // Plain hotwords list (~/.config/voice-type/hotwords.txt)
	HTTPBaseURL    string  `json:"http_base_url,omitempty"`   // External llama-server / whisper-server URL (for engine="http-asr")
	HTTPProtocol   string  `json:"http_protocol,omitempty"`   // "auto" | "llama-chat" | "openai" | "whisper"
	HTTPModel      string  `json:"http_model,omitempty"`      // Optional model name sent to HTTP ASR server
	HTTPAPIKey     string  `json:"http_api_key,omitempty"`    // Optional Bearer token for HTTP ASR server
	HTTPTimeoutSec float64 `json:"http_timeout_sec,omitempty"` // HTTP ASR request timeout in seconds (default 15.0)
}

func DefaultModelDirForEngine(engine string) string {
	rel := LookupEngine(engine).DefaultDirRel
	if rel == "" {
		return ""
	}
	return "~/" + rel
}

func DefaultQwen3ASRGGUFDir() string {
	return ExpandHome("~/" + DefaultQwen3ASRGGUFRel)
}

func (a AsrConfig) ResolvedModelDir() string {
	return ExpandHome(a.ModelDir)
}

func (a AsrConfig) ResolvedHotwordsFile() string {
	if strings.TrimSpace(a.HotwordsFile) == "" {
		return ExpandHome("~/" + DefaultHotwordsRel)
	}
	return ExpandHome(a.HotwordsFile)
}

type PolishConfig struct {
	Enabled             bool    `json:"enabled"`
	StripTrailingPeriod bool    `json:"strip_trailing_period"`
	BaseURL             string  `json:"base_url"`
	APIKey              string  `json:"api_key"`
	Model               string  `json:"model"`
	TimeoutSec          float64 `json:"timeout_sec"`
	MinCharsForLLM      int     `json:"min_chars_for_llm"`
	Temperature         float64 `json:"temperature"`
	SystemPrompt        string  `json:"system_prompt,omitempty"`
}

type InjectorConfig struct {
	PasteShortcut    string `json:"paste_shortcut"`
	PasteDelayMs     int    `json:"paste_delay_ms"`
	RestoreClipboard bool   `json:"restore_clipboard"`
	RestoreDelayMs   int    `json:"restore_delay_ms"`
}

type NotifyConfig struct {
	Enabled          bool    `json:"enabled"`
	Mode             string  `json:"mode"` // "hud" | "osd" | "sound" | "errors_only" | "notify" | "off"
	HudBottomPercent float64 `json:"hud_bottom_percent,omitempty"`
}

type LoggingConfig struct {
	Level         string `json:"level"`          // "error" | "warn" | "info" | "debug"
	LogTranscript bool   `json:"log_transcript"` // default false to avoid leaking sensitive spoken text
}

type AppConfig struct {
	Hotkey   HotkeyConfig   `json:"hotkey"`
	Asr      AsrConfig      `json:"asr"`
	Polish   PolishConfig   `json:"polish"`
	Injector InjectorConfig `json:"injector"`
	Notify   NotifyConfig   `json:"notify"`
	Logging  LoggingConfig  `json:"logging"`
}

func totalSystemRAMMiB() uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}

// AdaptiveThreads selects a bounded ONNX thread count based on logical CPUs
// and total system RAM so low-memory machines avoid excessive thread arenas.
func AdaptiveThreads(numCPU int, totalRAMMiB uint64) int {
	if numCPU <= 1 {
		return 1
	}
	threads := numCPU / 2
	if threads < 2 {
		threads = 2
	}
	if threads > 8 {
		threads = 8
	}
	if totalRAMMiB > 0 {
		var ramCap int
		switch {
		case totalRAMMiB <= 4096:
			ramCap = 2
		case totalRAMMiB <= 8192:
			ramCap = 4
		case totalRAMMiB <= 16384:
			ramCap = 6
		default:
			ramCap = 8
		}
		if threads > ramCap {
			threads = ramCap
		}
	}
	if threads > numCPU {
		threads = numCPU
	}
	if threads < 1 {
		return 1
	}
	return threads
}

// ResolveNumThreads returns the effective ASR thread count, resolving 0/negative
// values adaptively and clamping explicit values to available logical CPUs.
func ResolveNumThreads(configured, numCPU int, totalRAMMiB uint64) int {
	if configured <= 0 {
		return AdaptiveThreads(numCPU, totalRAMMiB)
	}
	if numCPU < 1 {
		numCPU = 1
	}
	if configured > numCPU {
		return numCPU
	}
	return configured
}

// EffectiveNumThreads returns the runtime thread count for this ASR config.
func (a AsrConfig) EffectiveNumThreads() int {
	return ResolveNumThreads(a.NumThreads, runtime.NumCPU(), totalSystemRAMMiB())
}

func DefaultConfig() AppConfig {
	return AppConfig{
		Hotkey: HotkeyConfig{
			Key:            "KEY_RIGHTALT",
			Mode:           "push_to_talk",
			MinDurationSec: 0.25,
			MaxDurationSec: 90,
			PreRollMs:      0,
		},
		Asr: AsrConfig{
			Engine:         "sensevoice",
			ModelDir:       "~/" + DefaultSenseVoiceModelRel,
			NumThreads:     0,
			Language:       "auto",
			UseITN:         true,
			UseInt8:        true,
			IdleUnloadSec:  600,
			HotwordsFile:   "~/" + DefaultHotwordsRel,
			HTTPBaseURL:    "http://127.0.0.1:8178",
			HTTPProtocol:   "auto",
			HTTPTimeoutSec: 15.0,
		},
		Polish: PolishConfig{
			Enabled:             false,
			StripTrailingPeriod: false,
			BaseURL:             "http://127.0.0.1:1234/v1",
			APIKey:              "lm-studio",
			Model:               "",
			TimeoutSec:          3.0,
			MinCharsForLLM:      4,
			Temperature:         0.1,
		},
		Injector: InjectorConfig{
			PasteShortcut:    "ctrl+v",
			PasteDelayMs:     40,
			RestoreClipboard: true,
			RestoreDelayMs:   350,
		},
		Notify: NotifyConfig{
			Enabled:          true,
			Mode:             "hud",
			HudBottomPercent: 12.0,
		},
		Logging: LoggingConfig{
			Level:         "info",
			LogTranscript: false,
		},
	}
}

func DefaultConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, DefaultConfigRel)
}

func ExpandHome(p string) string {
	if p == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	if strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, p[2:])
	}
	return p
}

func ResolveConfigPath(path string) string {
	if path != "" {
		return ExpandHome(path)
	}
	return DefaultConfigPath()
}

func ClampPreRollMs(ms int) int {
	if ms < 0 {
		return 0
	}
	if ms > 500 {
		return 500
	}
	return ms
}

func NormalizeHTTPProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "llama-chat", "llama", "chat":
		return "llama-chat"
	case "openai", "transcriptions":
		return "openai"
	case "whisper", "whisper-server":
		return "whisper"
	default:
		return "auto"
	}
}

func Load(path string) (AppConfig, error) {
	cfg := DefaultConfig()
	target := ResolveConfigPath(path)

	data, err := os.ReadFile(target)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}

	// Clear Engine before unmarshaling so legacy configs without "engine"
	// can infer the matching engine from their existing model_dir.
	cfg.Asr.Engine = ""
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Asr.Engine == "" {
		cfg.Asr.Engine = InferEngineFromModelDir(cfg.Asr.ModelDir)
	}
	if cfg.Asr.ModelDir == "" && !LookupEngine(cfg.Asr.Engine).IsRemote {
		cfg.Asr.ModelDir = DefaultModelDirForEngine(cfg.Asr.Engine)
	}
	if cfg.Asr.HotwordsFile == "" {
		cfg.Asr.HotwordsFile = "~/" + DefaultHotwordsRel
	}
	if strings.TrimSpace(cfg.Asr.HTTPBaseURL) == "" {
		cfg.Asr.HTTPBaseURL = "http://127.0.0.1:8178"
	}
	cfg.Asr.HTTPProtocol = NormalizeHTTPProtocol(cfg.Asr.HTTPProtocol)
	if cfg.Asr.HTTPTimeoutSec <= 0 {
		cfg.Asr.HTTPTimeoutSec = 15.0
	}
	if cfg.Asr.NumThreads < 0 {
		cfg.Asr.NumThreads = 0
	}
	if cfg.Asr.IdleUnloadSec < 0 {
		cfg.Asr.IdleUnloadSec = 0
	}
	if cfg.Hotkey.MinDurationSec <= 0 {
		cfg.Hotkey.MinDurationSec = 0.25
	}
	if cfg.Hotkey.MaxDurationSec <= 0 {
		cfg.Hotkey.MaxDurationSec = 90
	}
	cfg.Hotkey.PreRollMs = ClampPreRollMs(cfg.Hotkey.PreRollMs)
	if cfg.Polish.TimeoutSec <= 0 {
		cfg.Polish.TimeoutSec = 3.0
	}
	if cfg.Polish.MinCharsForLLM <= 0 {
		cfg.Polish.MinCharsForLLM = 4
	}
	if cfg.Injector.PasteDelayMs < 0 {
		cfg.Injector.PasteDelayMs = 0
	}
	if cfg.Injector.RestoreDelayMs < 0 {
		cfg.Injector.RestoreDelayMs = 0
	}
	if cfg.Notify.Mode == "" {
		cfg.Notify.Mode = "hud"
	}
	if cfg.Notify.HudBottomPercent <= 0 {
		cfg.Notify.HudBottomPercent = 12.0
	}
	if cfg.Logging.Level == "" {
		cfg.Logging.Level = "info"
	}
	return cfg, nil
}

func Save(path string, cfg AppConfig) error {
	target := ResolveConfigPath(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(target), ".config-*.tmp")
	if err != nil {
		return os.WriteFile(target, data, 0o644)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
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
	return os.Rename(tmpPath, target)
}

func SaveDefault(path string, overwrite bool) (string, error) {
	return SaveDefaultForEngine(path, "", overwrite)
}

// SaveDefaultForEngine writes a default config file initialized for engine
// (or the default engine when empty). If overwrite is false and path already
// exists, the existing file is left untouched.
func SaveDefaultForEngine(path, engine string, overwrite bool) (string, error) {
	target := ResolveConfigPath(path)
	if !overwrite {
		if _, err := os.Stat(target); err == nil {
			return target, nil
		}
	}
	cfg := DefaultConfig()
	if strings.TrimSpace(engine) != "" {
		spec := LookupEngine(engine)
		cfg.Asr.Engine = spec.ID
		if spec.DefaultDirRel != "" {
			cfg.Asr.ModelDir = "~/" + spec.DefaultDirRel
		} else if spec.IsRemote {
			cfg.Asr.ModelDir = ""
		}
	}
	if err := Save(target, cfg); err != nil {
		return "", err
	}
	return target, nil
}
