package asr

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"voice-type/internal/config"
)

func TestCleanSenseVoiceText(t *testing.T) {
	raw := "<|zh|><|NEUTRAL|><|Speech|><|withitn|>今天测试一下 Python 和 Wayland。"
	got := CleanSenseVoiceText(raw)
	if got != "今天测试一下 Python 和 Wayland。" {
		t.Fatalf("unexpected cleaned text: %q", got)
	}
}

func TestCleanASRTextQwen3(t *testing.T) {
	raw := "language Chinese<asr_text>今天测试长句分段。"
	got := CleanASRText("qwen3-asr", raw)
	if got != "今天测试长句分段。" {
		t.Fatalf("unexpected qwen3 cleaned text: %q", got)
	}
}

func TestSplitLongAudioShortUntouched(t *testing.T) {
	sr := 16000
	samples := make([]float32, sr*12)
	chunks := SplitLongAudio(samples, sr)
	if len(chunks) != 1 || len(chunks[0]) != len(samples) {
		t.Fatalf("expected 1 untouched chunk, got %d chunks", len(chunks))
	}
}

func TestSplitLongAudioPrefersPause(t *testing.T) {
	sr := 16000
	// 25s total speech, with a 400ms quiet pause at 14.0s..14.4s
	samples := make([]float32, sr*25)
	for i := range samples {
		samples[i] = 0.08
	}
	pauseStart := sr * 14
	pauseEnd := sr*14 + (sr*2)/5
	for i := pauseStart; i < pauseEnd; i++ {
		samples[i] = 0.001
	}

	chunks := SplitLongAudio(samples, sr)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	if len(chunks[0]) < pauseStart || len(chunks[0]) > pauseEnd {
		t.Fatalf("expected first chunk split inside [%d, %d], got %d", pauseStart, pauseEnd, len(chunks[0]))
	}
	if len(chunks[0])+len(chunks[1]) != len(samples) {
		t.Fatalf("total sample count mismatch: %d != %d", len(chunks[0])+len(chunks[1]), len(samples))
	}
}

func TestSplitLongAudioContinuousSpeechFallback(t *testing.T) {
	sr := 16000
	// 25s continuous speech without a 300ms pause, but with a brief lowest-RMS dip at 16.0s
	samples := make([]float32, sr*25)
	for i := range samples {
		samples[i] = 0.1
	}
	dipStart := sr * 16
	dipEnd := sr*16 + sr/20 // 50ms dip
	for i := dipStart; i < dipEnd; i++ {
		samples[i] = 0.015
	}

	chunks := SplitLongAudio(samples, sr)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	if len(chunks[0]) < dipStart || len(chunks[0]) > dipEnd {
		t.Fatalf("expected fallback split at min-RMS frame [%d, %d], got %d", dipStart, dipEnd, len(chunks[0]))
	}
	if len(chunks[0]) > sr*forcedSplitMaxSec {
		t.Fatalf("first chunk exceeded 19s cap: %d", len(chunks[0]))
	}
}

func TestJoinTranscripts(t *testing.T) {
	if got := joinTranscripts([]string{"今天测试一下", "语音输入"}); got != "今天测试一下语音输入" {
		t.Fatalf("unexpected Chinese join: %q", got)
	}
	if got := joinTranscripts([]string{"hello", "world"}); got != "hello world" {
		t.Fatalf("unexpected English join: %q", got)
	}
	if got := joinTranscripts([]string{"使用 Go", "和 Rust"}); got != "使用 Go 和 Rust" {
		t.Fatalf("unexpected mixed join: %q", got)
	}
	if got := joinTranscripts([]string{"第3", "条"}); got != "第3条" {
		t.Fatalf("unexpected digit+CJK join: %q", got)
	}
}

func TestSherpaASRClosePreventsReload(t *testing.T) {
	rec := NewSherpaASR(config.AsrConfig{
		Engine:   "sensevoice",
		ModelDir: t.TempDir(),
	})
	rec.Close()

	if err := rec.Load(); !errors.Is(err, errRecognizerClosed) {
		t.Fatalf("expected errRecognizerClosed from Load after Close, got %v", err)
	}
	if _, err := rec.Transcribe(make([]float32, 1600), 16000); !errors.Is(err, errRecognizerClosed) {
		t.Fatalf("expected errRecognizerClosed from Transcribe after Close, got %v", err)
	}
	if rec.Unload() {
		t.Fatalf("expected Unload to return false on closed recognizer")
	}
}

func TestMapQwen3Language(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"auto":    "",
		"zh":      "Chinese",
		"zh-en":   "Chinese",
		"Chinese": "Chinese",
		"en":      "English",
		"yue":     "Cantonese",
		"ja":      "Japanese",
		"ko":      "Korean",
	}
	for in, want := range cases {
		if got := MapQwen3Language(in); got != want {
			t.Fatalf("MapQwen3Language(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveModelConfigFeatureDim(t *testing.T) {
	qwenDir := t.TempDir()
	for _, f := range []string{"conv_frontend.onnx", "encoder.int8.onnx", "decoder.int8.onnx"} {
		if err := os.WriteFile(filepath.Join(qwenDir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(qwenDir, "tokenizer"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"tokenizer/vocab.json", "tokenizer/merges.txt", "tokenizer/tokenizer_config.json"} {
		if err := os.WriteFile(filepath.Join(qwenDir, f), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	qwenRec := NewSherpaASR(config.AsrConfig{
		Engine:   "qwen3-asr",
		ModelDir: qwenDir,
		UseInt8:  true,
	})
	qwenCfg, err := qwenRec.resolveModelConfig()
	if err != nil {
		t.Fatalf("resolveModelConfig(qwen3-asr) failed: %v", err)
	}
	if qwenCfg.FeatConfig.FeatureDim != 128 {
		t.Fatalf("qwen3-asr FeatureDim = %d, want 128", qwenCfg.FeatConfig.FeatureDim)
	}

	svDir := t.TempDir()
	for _, f := range []string{"model.int8.onnx", "tokens.txt"} {
		if err := os.WriteFile(filepath.Join(svDir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svRec := NewSherpaASR(config.AsrConfig{
		Engine:   "sensevoice",
		ModelDir: svDir,
		UseInt8:  true,
	})
	svCfg, err := svRec.resolveModelConfig()
	if err != nil {
		t.Fatalf("resolveModelConfig(sensevoice) failed: %v", err)
	}
	if svCfg.FeatConfig.FeatureDim != 80 {
		t.Fatalf("sensevoice FeatureDim = %d, want 80", svCfg.FeatConfig.FeatureDim)
	}
}

func TestIsHotwordEchoHallucination(t *testing.T) {
	hw := "PR,Go语言,技术栈,黑盒"
	if !isHotwordEchoHallucination("Go语言 技术栈。", hw) {
		t.Fatalf("expected consecutive hotword echo to be detected")
	}
	if !isHotwordEchoHallucination("PR Go语言 技术栈 黑盒。", hw) {
		t.Fatalf("expected full hotword list echo to be detected")
	}
	if isHotwordEchoHallucination("Go语言。", hw) {
		t.Fatalf("single spoken hotword must NOT be treated as hallucination")
	}
	if isHotwordEchoHallucination("我们的Go语言技术栈很稳定。", hw) {
		t.Fatalf("normal sentence containing hotwords must NOT be treated as hallucination")
	}
}
