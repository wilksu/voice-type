package asr

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	sherpa "github.com/k2-fsa/sherpa-onnx-go/sherpa_onnx"

	"voice-type/internal/config"
)

const (
	maxChunkSeconds     = 18
	pauseSearchStartSec = 10
	pauseFallbackSec    = 6
	forcedSplitMinSec   = 14
	forcedSplitMaxSec   = 19
	chunkFrameHz        = 20 // 50ms frame
	pauseFramesNeeded   = 6  // 300ms quiet pause
	chunkSilenceRMS     = 0.010
)

var (
	errRecognizerClosed = errors.New("recognizer is closed")
	senseVoiceTagRe     = regexp.MustCompile(`<\|[^|]+\|>`)
	qwen3PrefixRe       = regexp.MustCompile(`(?s)^language\s+\S*?<asr_text>\s*`)
	multiSpaceRe        = regexp.MustCompile(`[ \t]+`)
)

// Recognizer is the common interface implemented by local sherpa-onnx ASR engines.
type Recognizer interface {
	Load() error
	Transcribe(samples []float32, sampleRate int) (string, error)
	Unload() bool
	Close()
}

func NewRecognizer(cfg config.AsrConfig) Recognizer {
	return NewSherpaASR(cfg)
}

func CleanSenseVoiceText(text string) string {
	cleaned := senseVoiceTagRe.ReplaceAllString(text, "")
	cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
	return strings.TrimSpace(cleaned)
}

// CleanASRText removes engine-specific control tags and prefixes (such as SenseVoice
// <|...|> markers and Qwen3-ASR's "language X<asr_text>" header if leaked).
func CleanASRText(engine, text string) string {
	cleaned := CleanSenseVoiceText(text)
	if strings.EqualFold(strings.TrimSpace(engine), "qwen3-asr") {
		cleaned = qwen3PrefixRe.ReplaceAllString(cleaned, "")
		cleaned = strings.ReplaceAll(cleaned, "<asr_text>", "")
		cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
		cleaned = strings.TrimSpace(cleaned)
	}
	return cleaned
}

func rms(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(samples)))
}

func hasChunkSpeech(samples []float32, sampleRate int) bool {
	totalRMS := rms(samples)
	if len(samples) == 0 || totalRMS < 0.002 {
		return false
	}
	frameSize := sampleRate / chunkFrameHz
	if frameSize <= 0 || len(samples) < frameSize {
		return totalRMS >= 0.009
	}
	active := 0
	for i := 0; i+frameSize <= len(samples); i += frameSize {
		if rms(samples[i:i+frameSize]) >= 0.009 {
			active++
			if active >= 2 {
				return true
			}
		}
	}
	return false
}

func findRightmostPause(samples []float32, sampleRate, minSec, maxSec int) int {
	frameSize := sampleRate / chunkFrameHz
	if frameSize <= 0 {
		return 0
	}
	startFrame := (minSec * sampleRate) / frameSize
	endFrame := (maxSec * sampleRate) / frameSize
	totalFrames := len(samples) / frameSize
	if endFrame > totalFrames {
		endFrame = totalFrames
	}
	if endFrame-startFrame < pauseFramesNeeded {
		return 0
	}

	quietRun := 0
	bestSplit := 0
	for f := startFrame; f < endFrame; f++ {
		frame := samples[f*frameSize : (f+1)*frameSize]
		if rms(frame) < chunkSilenceRMS {
			quietRun++
			if quietRun >= pauseFramesNeeded {
				splitFrame := f - pauseFramesNeeded/2
				bestSplit = splitFrame * frameSize
			}
		} else {
			quietRun = 0
		}
	}
	return bestSplit
}

func findLowestEnergySplit(samples []float32, sampleRate, minSec, maxSec int) int {
	frameSize := sampleRate / chunkFrameHz
	if frameSize <= 0 {
		return 0
	}
	startFrame := (minSec * sampleRate) / frameSize
	endFrame := (maxSec * sampleRate) / frameSize
	totalFrames := len(samples) / frameSize
	if endFrame > totalFrames {
		endFrame = totalFrames
	}
	if startFrame >= endFrame {
		return 0
	}

	minRMS := math.MaxFloat64
	bestFrame := startFrame
	for f := startFrame; f < endFrame; f++ {
		e := rms(samples[f*frameSize : (f+1)*frameSize])
		if e < minRMS {
			minRMS = e
			bestFrame = f
		}
	}
	return bestFrame*frameSize + frameSize/2
}

// SplitLongAudio splits audio longer than 18s into <=19s chunks for offline
// encoder/decoder models (preventing Qwen3-ASR KV-cache truncation). It prefers
// natural >=300ms quiet pauses and falls back to the lowest-RMS 50ms frame in [14s, 19s].
func SplitLongAudio(samples []float32, sampleRate int) [][]float32 {
	if sampleRate <= 0 || len(samples) <= sampleRate*maxChunkSeconds {
		if len(samples) == 0 {
			return nil
		}
		return [][]float32{samples}
	}

	var chunks [][]float32
	rem := samples
	maxSamples := sampleRate * maxChunkSeconds
	for len(rem) > maxSamples {
		split := findRightmostPause(rem, sampleRate, pauseSearchStartSec, maxChunkSeconds)
		if split <= 0 {
			split = findRightmostPause(rem, sampleRate, pauseFallbackSec, pauseSearchStartSec)
		}
		if split <= 0 {
			split = findLowestEnergySplit(rem, sampleRate, forcedSplitMinSec, forcedSplitMaxSec)
		}
		if split <= 0 || split >= len(rem) {
			split = maxSamples
		}
		chunks = append(chunks, rem[:split])
		rem = rem[split:]
	}
	if len(rem) > 0 {
		chunks = append(chunks, rem)
	}
	return chunks
}

func isASCIIAlphaNum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func joinTranscripts(parts []string) string {
	var b strings.Builder
	var lastRune rune
	hasPrev := false
	for _, raw := range parts {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		runes := []rune(p)
		if hasPrev {
			first := runes[0]
			if isASCIIAlphaNum(lastRune) && isASCIIAlphaNum(first) {
				b.WriteByte(' ')
			} else if unicode.IsLetter(lastRune) && unicode.IsLetter(first) &&
				((isASCIIAlphaNum(lastRune) && !isASCIIAlphaNum(first)) ||
					(!isASCIIAlphaNum(lastRune) && isASCIIAlphaNum(first))) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(p)
		lastRune = runes[len(runes)-1]
		hasPrev = true
	}
	return b.String()
}

// SherpaASR implements Recognizer for sherpa-onnx offline models (SenseVoice and Qwen3-ASR).
type SherpaASR struct {
	cfg        config.AsrConfig
	mu         sync.Mutex
	closed     bool
	recognizer *sherpa.OfflineRecognizer
}

func NewSherpaASR(cfg config.AsrConfig) *SherpaASR {
	return &SherpaASR{cfg: cfg}
}

func firstExisting(dir string, names ...string) (string, bool) {
	for _, name := range names {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

func (a *SherpaASR) resolveModelConfig() (sherpa.OfflineRecognizerConfig, error) {
	var recCfg sherpa.OfflineRecognizerConfig
	if err := config.ValidateModelDir(a.cfg.Engine, a.cfg.ModelDir); err != nil {
		return recCfg, err
	}
	dir := a.cfg.ResolvedModelDir()

	recCfg.FeatConfig.SampleRate = 16000
	recCfg.FeatConfig.FeatureDim = 80
	recCfg.ModelConfig.NumThreads = a.cfg.EffectiveNumThreads()
	recCfg.ModelConfig.Provider = "cpu"

	engine := strings.ToLower(strings.TrimSpace(a.cfg.Engine))
	if engine == "" {
		engine = "sensevoice"
	}

	switch engine {
	case "qwen3-asr":
		encNames := []string{"encoder.int8.onnx", "encoder.onnx"}
		decNames := []string{"decoder.int8.onnx", "decoder.onnx"}
		if !a.cfg.UseInt8 {
			encNames = []string{"encoder.onnx", "encoder.int8.onnx"}
			decNames = []string{"decoder.onnx", "decoder.int8.onnx"}
		}
		convPath, ok0 := firstExisting(dir, "conv_frontend.onnx")
		enc, ok1 := firstExisting(dir, encNames...)
		dec, ok2 := firstExisting(dir, decNames...)
		if !ok0 || !ok1 || !ok2 {
			return recCfg, fmt.Errorf("Qwen3-ASR ONNX files not found in %s", dir)
		}
		recCfg.ModelConfig.Qwen3ASR.ConvFrontend = convPath
		recCfg.ModelConfig.Qwen3ASR.Encoder = enc
		recCfg.ModelConfig.Qwen3ASR.Decoder = dec
		recCfg.ModelConfig.Qwen3ASR.Tokenizer = filepath.Join(dir, "tokenizer")
		recCfg.ModelConfig.Qwen3ASR.MaxTotalLen = 2048
		recCfg.ModelConfig.Qwen3ASR.MaxNewTokens = 512
		recCfg.ModelConfig.Qwen3ASR.Temperature = 0
		recCfg.ModelConfig.Qwen3ASR.TopP = 0.8
		recCfg.ModelConfig.Qwen3ASR.Seed = 42

	default: // "sensevoice"
		names := []string{"model.int8.onnx", "model.onnx"}
		if !a.cfg.UseInt8 {
			names = []string{"model.onnx", "model.int8.onnx"}
		}
		modelPath, ok := firstExisting(dir, names...)
		if !ok {
			return recCfg, fmt.Errorf("SenseVoice model.int8.onnx/model.onnx not found in %s", dir)
		}
		recCfg.ModelConfig.Tokens = filepath.Join(dir, "tokens.txt")
		recCfg.ModelConfig.SenseVoice.Model = modelPath
		recCfg.ModelConfig.SenseVoice.Language = a.cfg.Language
		if a.cfg.UseITN {
			recCfg.ModelConfig.SenseVoice.UseInverseTextNormalization = 1
		}
	}
	return recCfg, nil
}

func (a *SherpaASR) loadLocked() error {
	if a.closed {
		return errRecognizerClosed
	}
	if a.recognizer != nil {
		return nil
	}
	recCfg, err := a.resolveModelConfig()
	if err != nil {
		return err
	}
	rec := sherpa.NewOfflineRecognizer(&recCfg)
	if rec == nil {
		return fmt.Errorf("failed to create sherpa-onnx OfflineRecognizer (%s)", a.cfg.Engine)
	}
	a.recognizer = rec
	return nil
}

func (a *SherpaASR) Load() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loadLocked()
}

// Unload frees the underlying native recognizer to release RAM while keeping
// the SherpaASR instance eligible for transparent lazy reload on next Transcribe.
func (a *SherpaASR) Unload() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.recognizer == nil {
		return false
	}
	sherpa.DeleteOfflineRecognizer(a.recognizer)
	a.recognizer = nil
	TrimMemory()
	return true
}

// Close permanently retires this SherpaASR instance so it cannot be reloaded.
func (a *SherpaASR) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.recognizer != nil {
		sherpa.DeleteOfflineRecognizer(a.recognizer)
		a.recognizer = nil
	}
}

func (a *SherpaASR) decodeChunkLocked(samples []float32, sampleRate int) string {
	// Pad 250ms silence before and after so short utterances don't clip edge phonemes
	pad := sampleRate / 4
	padded := make([]float32, len(samples)+pad*2)
	copy(padded[pad:], samples)

	stream := sherpa.NewOfflineStream(a.recognizer)
	defer sherpa.DeleteOfflineStream(stream)
	stream.AcceptWaveform(sampleRate, padded)
	a.recognizer.Decode(stream)
	res := stream.GetResult()
	return CleanASRText(a.cfg.Engine, res.Text)
}

func (a *SherpaASR) Transcribe(samples []float32, sampleRate int) (string, error) {
	if len(samples) == 0 {
		return "", nil
	}

	chunks := SplitLongAudio(samples, sampleRate)
	if len(chunks) == 0 {
		return "", nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.loadLocked(); err != nil {
		return "", err
	}

	if len(chunks) == 1 {
		return a.decodeChunkLocked(chunks[0], sampleRate), nil
	}

	var parts []string
	for _, chunk := range chunks {
		if !hasChunkSpeech(chunk, sampleRate) {
			continue
		}
		if text := a.decodeChunkLocked(chunk, sampleRate); text != "" {
			parts = append(parts, text)
		}
	}
	return joinTranscripts(parts), nil
}
