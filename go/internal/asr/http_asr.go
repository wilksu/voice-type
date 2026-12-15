package asr

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"voice-type/internal/config"
	"voice-type/internal/logger"
)

const httpMaxChunkSeconds = 30

// HTTPASR implements Recognizer by sending 16kHz PCM WAV audio to an external
// local/LAN HTTP inference server such as llama-server (Qwen3-ASR GGUF + mmproj
// via /v1/chat/completions input_audio), whisper-server (/inference), or any
// OpenAI-compatible /v1/audio/transcriptions service.
type HTTPASR struct {
	cfg              config.AsrConfig
	client           *http.Client
	mu               sync.Mutex
	hotwordsProvider func() string
}

func NewHTTPASR(cfg config.AsrConfig) *HTTPASR {
	timeout := time.Duration(cfg.HTTPTimeoutSec * float64(time.Second))
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &HTTPASR{
		cfg:    cfg,
		client: &http.Client{Timeout: timeout},
	}
}

func (h *HTTPASR) SetHotwordsProvider(fn func() string) {
	h.mu.Lock()
	h.hotwordsProvider = fn
	h.mu.Unlock()
}

func resolveHTTPTarget(baseURL, protocol string) (endpoint, proto string) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:8178"
	}
	lower := strings.ToLower(base)
	proto = config.NormalizeHTTPProtocol(protocol)
	if proto == "auto" {
		switch {
		case strings.HasSuffix(lower, "/inference"):
			proto = "whisper"
		case strings.HasSuffix(lower, "/audio/transcriptions"):
			proto = "openai"
		default:
			proto = "llama-chat"
		}
	}

	switch proto {
	case "whisper":
		if strings.HasSuffix(lower, "/inference") {
			return base, proto
		}
		return base + "/inference", proto
	case "openai":
		if strings.HasSuffix(lower, "/audio/transcriptions") {
			return base, proto
		}
		if strings.HasSuffix(lower, "/v1") {
			return base + "/audio/transcriptions", proto
		}
		return base + "/v1/audio/transcriptions", proto
	default: // "llama-chat"
		if strings.HasSuffix(lower, "/chat/completions") {
			return base, "llama-chat"
		}
		if strings.HasSuffix(lower, "/v1") {
			return base + "/chat/completions", "llama-chat"
		}
		return base + "/v1/chat/completions", "llama-chat"
	}
}

func originURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	return u.Scheme + "://" + u.Host
}

// HealthCheck probes the configured HTTP ASR server to verify connectivity.
func (h *HTTPASR) HealthCheck() error {
	base := strings.TrimSpace(h.cfg.HTTPBaseURL)
	if base == "" {
		return fmt.Errorf("http_base_url is empty")
	}
	origin := originURL(base)
	c := &http.Client{Timeout: 1500 * time.Millisecond}

	var lastErr error
	for _, probePath := range []string{"/health", "/v1/models", "/"} {
		req, err := http.NewRequest(http.MethodGet, origin+probePath, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if h.cfg.HTTPAPIKey != "" {
			req.Header.Set("Authorization", "Bearer "+h.cfg.HTTPAPIKey)
		}
		resp, err := c.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4*1024))
		_ = resp.Body.Close()
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusNotFound {
			return nil
		}
		if probePath == "/" && resp.StatusCode < 500 {
			return nil
		}
		lastErr = fmt.Errorf("HTTP %d from %s%s", resp.StatusCode, origin, probePath)
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("server unreachable at %s", origin)
}

func (h *HTTPASR) Load() error {
	endpoint, proto := resolveHTTPTarget(h.cfg.HTTPBaseURL, h.cfg.HTTPProtocol)
	if err := h.HealthCheck(); err != nil {
		logger.Warnf("HTTP ASR server not reachable yet (%s, proto=%s): %v — service will keep running and retry on speech", endpoint, proto, err)
		return nil
	}
	logger.Infof("HTTP ASR server ready (%s, proto=%s)", endpoint, proto)
	return nil
}

func (h *HTTPASR) Unload() bool { return false }
func (h *HTTPASR) Close()       {}

func encodeWAV(samples []float32, sampleRate int) []byte {
	dataSize := len(samples) * 2
	buf := bytes.NewBuffer(make([]byte, 0, 44+dataSize))
	buf.WriteString("RIFF")
	_ = binary.Write(buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(buf, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(buf, binary.LittleEndian, uint32(dataSize))
	for _, s := range samples {
		if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		_ = binary.Write(buf, binary.LittleEndian, int16(s*32767.0))
	}
	return buf.Bytes()
}

func formatHotwordsSpace(csv string) string {
	var parts []string
	for _, p := range strings.Split(csv, ",") {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

func (h *HTTPASR) sendLlamaChat(endpoint string, wavBytes []byte, hotwordsCSV string) (string, error) {
	var messages []map[string]any
	if hw := formatHotwordsSpace(hotwordsCSV); hw != "" {
		// Qwen3-ASR expects contextual biasing in the system turn only;
		// placing text in the user turn can cause out-of-distribution echoing.
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": hw,
		})
	}
	messages = append(messages, map[string]any{
		"role": "user",
		"content": []map[string]any{
			{
				"type": "input_audio",
				"input_audio": map[string]string{
					"data":   base64.StdEncoding.EncodeToString(wavBytes),
					"format": "wav",
				},
			},
		},
	})

	payload := map[string]any{
		"temperature":  0.0,
		"max_tokens":   1024,
		"cache_prompt": false, // Every audio clip is unique; caching prompts only bloats llama-server RAM.
		"messages":     messages,
	}
	if m := strings.TrimSpace(h.cfg.HTTPModel); m != "" {
		payload["model"] = m
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.cfg.HTTPAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+h.cfg.HTTPAPIKey)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP ASR (%s) HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", fmt.Errorf("HTTP ASR decode JSON failed: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", nil
	}
	return CleanASRText("http-asr", parsed.Choices[0].Message.Content), nil
}

func (h *HTTPASR) sendMultipart(endpoint, proto string, wavBytes []byte, hotwordsCSV string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wavBytes); err != nil {
		return "", err
	}
	_ = mw.WriteField("response_format", "json")
	_ = mw.WriteField("temperature", "0.0")
	if m := strings.TrimSpace(h.cfg.HTTPModel); m != "" {
		_ = mw.WriteField("model", m)
	} else if proto == "openai" {
		_ = mw.WriteField("model", "whisper-1")
	}
	lang := strings.ToLower(strings.TrimSpace(h.cfg.Language))
	if lang != "" && lang != "auto" {
		_ = mw.WriteField("language", lang)
	}
	if hw := strings.TrimSpace(hotwordsCSV); hw != "" {
		_ = mw.WriteField("prompt", hw)
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if h.cfg.HTTPAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+h.cfg.HTTPAPIKey)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP ASR (%s) HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", fmt.Errorf("HTTP ASR decode JSON failed: %w", err)
	}
	return CleanASRText("http-asr", parsed.Text), nil
}

func (h *HTTPASR) transcribeChunk(samples []float32, sampleRate int, hotwordsCSV string) (string, error) {
	pad := sampleRate / 5 // 200ms silence padding on edges
	padded := make([]float32, len(samples)+pad*2)
	copy(padded[pad:], samples)
	wavBytes := encodeWAV(padded, sampleRate)

	endpoint, proto := resolveHTTPTarget(h.cfg.HTTPBaseURL, h.cfg.HTTPProtocol)
	if proto == "llama-chat" {
		text, err := h.sendLlamaChat(endpoint, wavBytes, hotwordsCSV)
		if err != nil {
			return "", err
		}
		if hotwordsCSV != "" && (text == "" || isHotwordEchoHallucination(text, hotwordsCSV)) {
			logger.Infof("HTTP ASR (llama-chat) hotword echo/empty; retrying without hotwords")
			return h.sendLlamaChat(endpoint, wavBytes, "")
		}
		return text, nil
	}
	return h.sendMultipart(endpoint, proto, wavBytes, hotwordsCSV)
}

func (h *HTTPASR) Transcribe(samples []float32, sampleRate int) (string, error) {
	if len(samples) == 0 {
		return "", nil
	}
	chunks := SplitLongAudioWithMax(samples, sampleRate, httpMaxChunkSeconds)
	if len(chunks) == 0 {
		return "", nil
	}

	h.mu.Lock()
	hwFn := h.hotwordsProvider
	h.mu.Unlock()

	var hotwordsCSV string
	if hwFn != nil {
		hotwordsCSV = strings.TrimSpace(hwFn())
	}

	if len(chunks) == 1 {
		return h.transcribeChunk(chunks[0], sampleRate, hotwordsCSV)
	}

	var parts []string
	for _, chunk := range chunks {
		if !hasChunkSpeech(chunk, sampleRate) {
			continue
		}
		text, err := h.transcribeChunk(chunk, sampleRate, hotwordsCSV)
		if err != nil {
			return "", err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}
	return joinTranscripts(parts), nil
}
