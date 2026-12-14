package settingsweb

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
