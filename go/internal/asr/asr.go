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
	"voice-type/internal/logger"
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
	thinkBlockRe        = regexp.MustCompile(`(?s)<think>.*?</think>`)
	qwen3PrefixRe       = regexp.MustCompile(`(?s)^language\s+\S*?<asr_text>\s*`)
	qwen3NoneOnlyRe     = regexp.MustCompile(`(?i)^language\s+none\s*$`)
	multiSpaceRe        = regexp.MustCompile(`[ \t]+`)
)

// Recognizer is the common interface implemented by local sherpa-onnx ASR engines.
type Recognizer interface {
	Load() error
	Transcribe(samples []float32, sampleRate int) (string, error)
	SetHotwordsProvider(fn func() string)
	Unload() bool
	Close()
}

// MapQwen3Language translates short config language codes to Qwen3-ASR's
// expected full language names. Empty/"auto" returns "" so the model performs
// automatic bilingual detection without forcing a language prefix.
func MapQwen3Language(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "auto":
		return ""
	case "zh", "zh-cn", "zh-hans", "zh-en", "chinese":
		return "Chinese"
	case "en", "en-us", "en-gb", "english":
		return "English"
	case "yue", "cantonese":
		return "Cantonese"
	case "ja", "jp", "japanese":
		return "Japanese"
	case "ko", "kr", "korean":
		return "Korean"
	default:
		return strings.TrimSpace(lang)
	}
}

func NewRecognizer(cfg config.AsrConfig) Recognizer {
	if strings.EqualFold(strings.TrimSpace(cfg.Engine), "http-asr") {
		return NewHTTPASR(cfg)
	}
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
	cleaned := thinkBlockRe.ReplaceAllString(text, "")
	cleaned = CleanSenseVoiceText(cleaned)
	eng := strings.ToLower(strings.TrimSpace(engine))
	if eng == "qwen3-asr" || eng == "http-asr" {
		cleaned = qwen3PrefixRe.ReplaceAllString(cleaned, "")
		cleaned = strings.ReplaceAll(cleaned, "<asr_text>", "")
		if qwen3NoneOnlyRe.MatchString(strings.TrimSpace(cleaned)) {
			return ""
		}
		cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
		cleaned = strings.TrimSpace(cleaned)
	}
	return cleaned
}

func stripPunctAndSpace(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// isHotwordEchoHallucination detects a known Qwen3-ASR failure mode where
// non-speech audio paired with forced language + system hotwords causes the
// decoder to parrot >=2 consecutive hotwords verbatim from the prompt.
func isHotwordEchoHallucination(text, hotwordsCSV string) bool {
	if strings.TrimSpace(text) == "" || strings.TrimSpace(hotwordsCSV) == "" {
		return false
	}
	normText := stripPunctAndSpace(text)
	if normText == "" {
		return false
	}
	var parts []string
	for _, p := range strings.Split(hotwordsCSV, ",") {
		if np := stripPunctAndSpace(p); np != "" {
			parts = append(parts, np)
		}
	}
	if len(parts) < 2 {
		return false
	}
	// Check if normText equals the concatenation of >=2 consecutive prompt hotwords.
	for i := 0; i < len(parts); i++ {
		var acc strings.Builder
		for j := i; j < len(parts); j++ {
			acc.WriteString(parts[j])
			if j-i+1 >= 2 && acc.String() == normText {
				return true
			}
			if acc.Len() > len(normText) {
				break
			}
		}
	}
	return false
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
	return SplitLongAudioWithMax(samples, sampleRate, maxChunkSeconds)
}

// SplitLongAudioWithMax splits audio longer than maxSec into pause-aligned chunks.
func SplitLongAudioWithMax(samples []float32, sampleRate, maxSec int) [][]float32 {
	if maxSec <= 0 {
		maxSec = maxChunkSeconds
	}
	if sampleRate <= 0 || len(samples) <= sampleRate*maxSec {
		if len(samples) == 0 {
			return nil
		}
		return [][]float32{samples}
	}

	var chunks [][]float32
	rem := samples
	maxSamples := sampleRate * maxSec
	searchStart := maxSec - 8
	if searchStart < 4 {
		searchStart = maxSec / 2
	}
	fallbackStart := searchStart - 4
	if fallbackStart < 2 {
		fallbackStart = 2
	}
	forcedMin := maxSec - 4
	if forcedMin < 4 {
		forcedMin = maxSec / 2
	}
	forcedMax := maxSec + 1

	for len(rem) > maxSamples {
		split := findRightmostPause(rem, sampleRate, searchStart, maxSec)
		if split <= 0 {
			split = findRightmostPause(rem, sampleRate, fallbackStart, searchStart)
		}
		if split <= 0 {
			split = findLowestEnergySplit(rem, sampleRate, forcedMin, forcedMax)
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
	cfg              config.AsrConfig
	mu               sync.Mutex
	closed           bool
	recognizer       *sherpa.OfflineRecognizer
	hotwordsProvider func() string
}

func NewSherpaASR(cfg config.AsrConfig) *SherpaASR {
	return &SherpaASR{cfg: cfg}
}

func (a *SherpaASR) SetHotwordsProvider(fn func() string) {
	a.mu.Lock()
	a.hotwordsProvider = fn
	a.mu.Unlock()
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
		recCfg.FeatConfig.FeatureDim = 128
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
		TrimMemory()
	}
}

func (a *SherpaASR) decodeStreamLocked(padded []float32, sampleRate int, hotwordsCSV string) string {
	stream := sherpa.NewOfflineStream(a.recognizer)
	defer sherpa.DeleteOfflineStream(stream)
	if strings.EqualFold(strings.TrimSpace(a.cfg.Engine), "qwen3-asr") {
		if hotwordsCSV != "" {
			stream.SetOption("hotwords", hotwordsCSV)
		}
		if lang := MapQwen3Language(a.cfg.Language); lang != "" {
			stream.SetOption("language", lang)
		}
	}
	stream.AcceptWaveform(sampleRate, padded)
	a.recognizer.Decode(stream)
	res := stream.GetResult()
	return CleanASRText(a.cfg.Engine, res.Text)
}

func (a *SherpaASR) decodeChunkLocked(samples []float32, sampleRate int, hotwordsCSV string) string {
	// Pad 250ms silence before and after so short utterances don't clip edge phonemes
	pad := sampleRate / 4
	padded := make([]float32, len(samples)+pad*2)
	copy(padded[pad:], samples)

	cleaned := a.decodeStreamLocked(padded, sampleRate, hotwordsCSV)
	if strings.EqualFold(strings.TrimSpace(a.cfg.Engine), "qwen3-asr") && hotwordsCSV != "" {
		if isHotwordEchoHallucination(cleaned, hotwordsCSV) {
			logger.Infof("Qwen3-ASR echoed prompt hotwords; retrying without hotwords")
			cleaned = a.decodeStreamLocked(padded, sampleRate, "")
		} else if cleaned == "" {
			logger.Infof("Qwen3-ASR returned empty with hotwords; retrying without hotwords")
			cleaned = a.decodeStreamLocked(padded, sampleRate, "")
		}
	}
	return cleaned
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
	hwFn := a.hotwordsProvider
	a.mu.Unlock()

	var hotwordsCSV string
	if hwFn != nil {
		hotwordsCSV = strings.TrimSpace(hwFn())
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.loadLocked(); err != nil {
		return "", err
	}

	if len(chunks) == 1 {
		return a.decodeChunkLocked(chunks[0], sampleRate, hotwordsCSV), nil
	}

	var parts []string
	for _, chunk := range chunks {
		if !hasChunkSpeech(chunk, sampleRate) {
			continue
		}
		if text := a.decodeChunkLocked(chunk, sampleRate, hotwordsCSV); text != "" {
			parts = append(parts, text)
		}
	}
	return joinTranscripts(parts), nil
}
