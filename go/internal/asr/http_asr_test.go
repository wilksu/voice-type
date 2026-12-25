package asr

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"voice-type/internal/config"
)

func TestResolveHTTPTarget(t *testing.T) {
	cases := []struct {
		base, proto  string
		wantURL      string
		wantProtocol string
	}{
		{"http://127.0.0.1:8178", "auto", "http://127.0.0.1:8178/v1/chat/completions", "llama-chat"},
		{"http://127.0.0.1:8178/v1", "auto", "http://127.0.0.1:8178/v1/chat/completions", "llama-chat"},
		{"http://127.0.0.1:8178/inference", "auto", "http://127.0.0.1:8178/inference", "whisper"},
		{"http://127.0.0.1:8178/v1/audio/transcriptions", "auto", "http://127.0.0.1:8178/v1/audio/transcriptions", "openai"},
		{"http://127.0.0.1:8178", "openai", "http://127.0.0.1:8178/v1/audio/transcriptions", "openai"},
		{"http://127.0.0.1:8178", "whisper", "http://127.0.0.1:8178/inference", "whisper"},
	}
	for _, tc := range cases {
		gotURL, gotProto := resolveHTTPTarget(tc.base, tc.proto)
		if gotURL != tc.wantURL || gotProto != tc.wantProtocol {
			t.Fatalf("resolveHTTPTarget(%q, %q) = (%q, %q), want (%q, %q)",
				tc.base, tc.proto, gotURL, gotProto, tc.wantURL, tc.wantProtocol)
		}
	}
}

func TestHTTPASRLlamaChatAndEchoRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			CachePrompt *bool `json:"cache_prompt"`
			Messages    []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.CachePrompt == nil || *req.CachePrompt {
			t.Errorf("expected cache_prompt=false, got %v", req.CachePrompt)
		}
		n := calls.Add(1)
		// Verify user message contains ONLY input_audio WAV base64 (no text prompt)
		userMsg := req.Messages[len(req.Messages)-1]
		if userMsg.Role != "user" {
			t.Errorf("expected last message role=user, got %q", userMsg.Role)
		}
		var parts []struct {
			Type       string `json:"type"`
			InputAudio struct {
				Data   string `json:"data"`
				Format string `json:"format"`
			} `json:"input_audio"`
		}
		if err := json.Unmarshal(userMsg.Content, &parts); err != nil || len(parts) != 1 || parts[0].Type != "input_audio" || parts[0].InputAudio.Format != "wav" {
			t.Errorf("unexpected user content blocks: %s", string(userMsg.Content))
		}
		wavBytes, err := base64.StdEncoding.DecodeString(parts[0].InputAudio.Data)
		if err != nil || len(wavBytes) < 44 || string(wavBytes[:4]) != "RIFF" {
			t.Errorf("expected valid RIFF WAV base64 payload")
		}

		// First call has system hotwords -> simulate echo hallucination; second call has no system turn -> clean text
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			if len(req.Messages) != 2 || req.Messages[0].Role != "system" {
				t.Errorf("expected system hotwords message on first call, got %d messages", len(req.Messages))
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"language Chinese<asr_text>黑盒 合入。"}}]}`))
			return
		}
		if len(req.Messages) != 1 {
			t.Errorf("expected retry without system hotwords, got %d messages", len(req.Messages))
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"language Chinese<asr_text>合入这个PR。"}}]}`))
	}))
	defer srv.Close()

	rec := NewHTTPASR(config.AsrConfig{
		Engine:       "http-asr",
		HTTPBaseURL:  srv.URL,
		HTTPProtocol: "auto",
	})
	if err := rec.HealthCheck(); err != nil {
		t.Fatalf("HealthCheck failed: %v", err)
	}
	rec.SetHotwordsProvider(func() string { return "黑盒,合入" })

	samples := make([]float32, 16000)
	for i := range samples {
		samples[i] = 0.1
	}
	got, err := rec.Transcribe(samples, 16000)
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if got != "合入这个PR。" {
		t.Fatalf("got %q, want %q", got, "合入这个PR。")
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 calls (echo retry), got %d", calls.Load())
	}
}

func TestHTTPASRMultipartWhisperAndOpenAI(t *testing.T) {
	var seenPath, seenPrompt, seenLang string
	var wavHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seenPrompt = r.FormValue("prompt")
		seenLang = r.FormValue("language")
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		head := make([]byte, 12)
		_, _ = io.ReadFull(f, head)
		wavHeader = string(head)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"测试 whisper 服务。"}`))
	}))
	defer srv.Close()

	rec := NewHTTPASR(config.AsrConfig{
		Engine:       "http-asr",
		HTTPBaseURL:  srv.URL,
		HTTPProtocol: "whisper",
		Language:     "zh",
	})
	rec.SetHotwordsProvider(func() string { return "PR,黑盒" })

	got, err := rec.Transcribe(make([]float32, 8000), 16000)
	if err != nil {
		t.Fatalf("whisper Transcribe failed: %v", err)
	}
	if got != "测试 whisper 服务。" || seenPath != "/inference" || seenPrompt != "PR,黑盒" || seenLang != "zh" || !strings.HasPrefix(wavHeader, "RIFF") {
		t.Fatalf("unexpected whisper request/response: got=%q path=%q prompt=%q lang=%q hdr=%q", got, seenPath, seenPrompt, seenLang, wavHeader)
	}
}
