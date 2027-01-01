package settingsweb

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"voice-type/internal/config"
)

func TestSessionTokenAndOriginEnforcementAndClose(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	inst, err := startServer(cfgPath, nil, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}
	defer inst.shutdown()

	// 1. HTML page contains injected token
	resp, err := http.Get(inst.url + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(htmlBytes), inst.token) {
		t.Fatalf("expected session token injected into index.html")
	}

	// 2. Missing token -> 403
	resNoTok, err := http.Get(inst.url + "/api/config")
	if err != nil {
		t.Fatalf("GET /api/config without token failed: %v", err)
	}
	_ = resNoTok.Body.Close()
	if resNoTok.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without token, got %d", resNoTok.StatusCode)
	}

	// 3. Mismatched Origin -> 403 even with valid token
	reqBadOrigin, _ := http.NewRequest(http.MethodGet, inst.url+"/api/config", nil)
	reqBadOrigin.Header.Set("X-Session-Token", inst.token)
	reqBadOrigin.Header.Set("Origin", "http://evil.example")
	resBadOrigin, err := http.DefaultClient.Do(reqBadOrigin)
	if err != nil {
		t.Fatalf("Do bad origin failed: %v", err)
	}
	_ = resBadOrigin.Body.Close()
	if resBadOrigin.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad origin, got %d", resBadOrigin.StatusCode)
	}

	// 4. Valid token + matching Origin -> 200
	reqOK, _ := http.NewRequest(http.MethodGet, inst.url+"/api/config", nil)
	reqOK.Header.Set("X-Session-Token", inst.token)
	reqOK.Header.Set("Origin", inst.url)
	resOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("Do valid config failed: %v", err)
	}
	_ = resOK.Body.Close()
	if resOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid request, got %d", resOK.StatusCode)
	}

	// 5. Save config works with valid token
	hwText := "PR\n合入\n黑盒\n"
	saveBody, _ := json.Marshal(savePayload{
		HotkeyKey:           "KEY_F13",
		HotkeyMode:          "push_to_talk",
		PasteShortcut:       "ctrl+v",
		RestoreClipboard:    true,
		NotifyMode:          "hud",
		AsrEngine:           "http-asr",
		AsrLanguage:         "zh",
		IdleUnloadSec:       300,
		HTTPBaseURL:         "http://127.0.0.1:8178",
		HTTPProtocol:        "llama-chat",
		HotwordsText:        &hwText,
		StripTrailingPeriod: false,
		PolishEnabled:       false,
	})
	reqSave, _ := http.NewRequest(http.MethodPost, inst.url+"/api/save", bytes.NewReader(saveBody))
	reqSave.Header.Set("X-Session-Token", inst.token)
	reqSave.Header.Set("Content-Type", "application/json")
	resSave, err := http.DefaultClient.Do(reqSave)
	if err != nil {
		t.Fatalf("POST /api/save failed: %v", err)
	}
	_ = resSave.Body.Close()
	if resSave.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /api/save, got %d", resSave.StatusCode)
	}

	// 6. POST /api/close shuts down the listener
	reqClose, _ := http.NewRequest(http.MethodPost, inst.url+"/api/close", nil)
	reqClose.Header.Set("X-Session-Token", inst.token)
	resClose, err := http.DefaultClient.Do(reqClose)
	if err != nil {
		t.Fatalf("POST /api/close failed: %v", err)
	}
	_ = resClose.Body.Close()
	if resClose.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /api/close, got %d", resClose.StatusCode)
	}

	select {
	case <-inst.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for server shutdown after /api/close")
	}
}

func TestIdleTimeoutClosesServer(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	inst, err := startServer(cfgPath, nil, 80*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}
	defer inst.shutdown()

	select {
	case <-inst.done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for idle auto-shutdown")
	}
}

func TestSaveValidatesLocalModelAndPersistsHTTPFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	inst, err := startServer(cfgPath, nil, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}
	defer inst.shutdown()

	// Saving local engine without downloaded model files must return 400.
	badBody, _ := json.Marshal(savePayload{
		AsrEngine: "sensevoice",
	})
	reqBad, _ := http.NewRequest(http.MethodPost, inst.url+"/api/save", bytes.NewReader(badBody))
	reqBad.Header.Set("X-Session-Token", inst.token)
	reqBad.Header.Set("Content-Type", "application/json")
	resBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("POST /api/save missing model failed: %v", err)
	}
	badResp, _ := io.ReadAll(resBad.Body)
	_ = resBad.Body.Close()
	if resBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing local model, got %d (%s)", resBad.StatusCode, string(badResp))
	}
	if !strings.Contains(string(badResp), "download-model") {
		t.Fatalf("expected download-model guidance in 400 response, got: %s", string(badResp))
	}

	// Saving http-asr persists http_model and http_api_key cleanly.
	httpModel := "FunAudioLLM/SenseVoiceSmall"
	httpKey := "sk-test-123"
	okBody, _ := json.Marshal(savePayload{
		AsrEngine:    "http-asr",
		HTTPBaseURL:  "https://api.example.com/v1",
		HTTPProtocol: "openai",
		HTTPModel:    &httpModel,
		HTTPAPIKey:   &httpKey,
	})
	reqOK, _ := http.NewRequest(http.MethodPost, inst.url+"/api/save", bytes.NewReader(okBody))
	reqOK.Header.Set("X-Session-Token", inst.token)
	reqOK.Header.Set("Content-Type", "application/json")
	resOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("POST /api/save http-asr failed: %v", err)
	}
	_ = resOK.Body.Close()
	if resOK.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for http-asr save, got %d", resOK.StatusCode)
	}

	saved, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load saved config failed: %v", err)
	}
	if saved.Asr.HTTPModel != httpModel || saved.Asr.HTTPAPIKey != httpKey || saved.Asr.HTTPProtocol != "openai" {
		t.Fatalf("unexpected saved http fields: %+v", saved.Asr)
	}

	// Invalid hotkey key must return 400 without corrupting saved config.
	badKeyBody, _ := json.Marshal(savePayload{
		HotkeyKey: "KEY_NOT_A_REAL_KEY",
		AsrEngine: "http-asr",
	})
	reqBadKey, _ := http.NewRequest(http.MethodPost, inst.url+"/api/save", bytes.NewReader(badKeyBody))
	reqBadKey.Header.Set("X-Session-Token", inst.token)
	reqBadKey.Header.Set("Content-Type", "application/json")
	resBadKey, err := http.DefaultClient.Do(reqBadKey)
	if err != nil {
		t.Fatalf("POST /api/save invalid hotkey failed: %v", err)
	}
	_ = resBadKey.Body.Close()
	if resBadKey.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid hotkey key, got %d", resBadKey.StatusCode)
	}

	// Corrupted config.json on disk must NOT be silently overwritten with defaults on /api/save.
	corruptJSON := []byte(`{"hotkey": {"key": "KEY_F13", BROKEN_JSON`)
	if err := os.WriteFile(cfgPath, corruptJSON, 0o644); err != nil {
		t.Fatalf("write corrupt config: %v", err)
	}
	reqCorruptGet, _ := http.NewRequest(http.MethodGet, inst.url+"/api/config", nil)
	reqCorruptGet.Header.Set("X-Session-Token", inst.token)
	resCorruptGet, err := http.DefaultClient.Do(reqCorruptGet)
	if err != nil {
		t.Fatalf("GET /api/config corrupt failed: %v", err)
	}
	_ = resCorruptGet.Body.Close()
	if resCorruptGet.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt config GET, got %d", resCorruptGet.StatusCode)
	}

	reqCorruptSave, _ := http.NewRequest(http.MethodPost, inst.url+"/api/save", bytes.NewReader(okBody))
	reqCorruptSave.Header.Set("X-Session-Token", inst.token)
	reqCorruptSave.Header.Set("Content-Type", "application/json")
	resCorruptSave, err := http.DefaultClient.Do(reqCorruptSave)
	if err != nil {
		t.Fatalf("POST /api/save corrupt failed: %v", err)
	}
	_ = resCorruptSave.Body.Close()
	if resCorruptSave.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt config save, got %d", resCorruptSave.StatusCode)
	}
	onDisk, _ := os.ReadFile(cfgPath)
	if !bytes.Equal(onDisk, corruptJSON) {
		t.Fatalf("expected corrupt user config file left untouched, got overwritten: %s", string(onDisk))
	}
}

func TestCheckHTTPASREndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mockASR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && r.Header.Get("Authorization") == "Bearer secret-key" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mockASR.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	inst, err := startServer(cfgPath, nil, 5*time.Second, nil)
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}
	defer inst.shutdown()

	goodBody, _ := json.Marshal(map[string]string{
		"http_base_url": mockASR.URL,
		"http_protocol": "llama-chat",
		"http_api_key":  "secret-key",
	})
	reqGood, _ := http.NewRequest(http.MethodPost, inst.url+"/api/check-http-asr", bytes.NewReader(goodBody))
	reqGood.Header.Set("X-Session-Token", inst.token)
	reqGood.Header.Set("Content-Type", "application/json")
	resGood, err := http.DefaultClient.Do(reqGood)
	if err != nil {
		t.Fatalf("POST /api/check-http-asr failed: %v", err)
	}
	_ = resGood.Body.Close()
	if resGood.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for healthy mock server, got %d", resGood.StatusCode)
	}

	badBody, _ := json.Marshal(map[string]string{
		"http_base_url": "http://127.0.0.1:1",
		"http_protocol": "llama-chat",
	})
	reqBad, _ := http.NewRequest(http.MethodPost, inst.url+"/api/check-http-asr", bytes.NewReader(badBody))
	reqBad.Header.Set("X-Session-Token", inst.token)
	reqBad.Header.Set("Content-Type", "application/json")
	resBad, err := http.DefaultClient.Do(reqBad)
	if err != nil {
		t.Fatalf("POST /api/check-http-asr unreachable failed: %v", err)
	}
	_ = resBad.Body.Close()
	if resBad.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for unreachable HTTP ASR, got %d", resBad.StatusCode)
	}
}
