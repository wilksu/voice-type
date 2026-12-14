package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EngineSpec describes an ASR engine's metadata and default model layout.
type EngineSpec struct {
	ID                 string
	DisplayName        string
	DefaultDirRel      string
	IsRemote           bool
	RequiredFileGroups [][]string // Each group is a list of acceptable filenames (e.g. int8 or fp32)
}

var engineRegistry = map[string]EngineSpec{
	"sensevoice": {
		ID:            "sensevoice",
		DisplayName:   "SenseVoice-Small (CPU 极速)",
		DefaultDirRel: DefaultSenseVoiceModelRel,
		RequiredFileGroups: [][]string{
			{"model.int8.onnx", "model.onnx"},
			{"tokens.txt"},
		},
	},
	"qwen3-asr": {
		ID:            "qwen3-asr",
		DisplayName:   "Qwen3-ASR-0.6B (本地 ONNX)",
		DefaultDirRel: DefaultQwen3ASRModelRel,
		RequiredFileGroups: [][]string{
			{"conv_frontend.onnx"},
			{"encoder.int8.onnx", "encoder.onnx"},
			{"decoder.int8.onnx", "decoder.onnx"},
			{"tokenizer/vocab.json"},
		},
	},
	"http-asr": {
		ID:          "http-asr",
		DisplayName: "外部 HTTP 服务 (llama-server / whisper-server GPU)",
		IsRemote:    true,
	},
}

// LookupEngine returns the EngineSpec for id, defaulting to "sensevoice" if unknown.
func LookupEngine(id string) EngineSpec {
	key := strings.ToLower(strings.TrimSpace(id))
	if spec, ok := engineRegistry[key]; ok {
		return spec
	}
	return engineRegistry["sensevoice"]
}

// InferEngineFromModelDir guesses the engine ID from a legacy model_dir path.
func InferEngineFromModelDir(modelDir string) string {
	lower := strings.ToLower(modelDir)
	if strings.Contains(lower, "qwen3") {
		return "qwen3-asr"
	}
	return "sensevoice"
}

// ValidateModelDir checks that dir exists and contains all required files for engine.
func ValidateModelDir(engine, dir string) error {
	spec := LookupEngine(engine)
	if spec.IsRemote {
		return nil
	}
	resolved := ExpandHome(dir)
	if _, err := os.Stat(resolved); err != nil {
		return fmt.Errorf("ASR model dir not found: %s (run `voice-type download-model -engine %s`)", resolved, spec.ID)
	}
	for _, group := range spec.RequiredFileGroups {
		found := false
		for _, name := range group {
			if _, err := os.Stat(filepath.Join(resolved, name)); err == nil {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s model missing required file (%s) in %s", spec.ID, strings.Join(group, " or "), resolved)
		}
	}
	return nil
}

var enginePriority = []string{"sensevoice", "qwen3-asr", "http-asr"}

type EngineStatus struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Installed   bool   `json:"installed"`
}

// EngineStatuses returns all registered engines in priority order with disk availability.
func EngineStatuses() []EngineStatus {
	out := make([]EngineStatus, 0, len(enginePriority))
	for _, id := range enginePriority {
		spec := LookupEngine(id)
		installed := spec.IsRemote || ValidateModelDir(id, DefaultModelDirForEngine(id)) == nil
		out = append(out, EngineStatus{
			ID:          spec.ID,
			DisplayName: spec.DisplayName,
			Installed:   installed,
		})
	}
	return out
}
