package settingsweb

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"voice-type/internal/asr"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/hotwords"
	"voice-type/internal/polish"
)

//go:embed index.html
var indexHTML string

const defaultIdleTimeout = 5 * time.Minute

var (
	mu         sync.Mutex
	activeURL  string
	activeDone chan struct{}
)

type savePayload struct {
	HotkeyKey           string  `json:"hotkey_key"`
	HotkeyMode          string  `json:"hotkey_mode"`
	PasteShortcut       string  `json:"paste_shortcut"`
	RestoreClipboard    bool    `json:"restore_clipboard"`
	NotifyMode          string  `json:"notify_mode"`
	AsrEngine           string  `json:"asr_engine"`
	AsrLanguage         string  `json:"asr_language"`
	IdleUnloadSec       int     `json:"idle_unload_sec"`
	HTTPBaseURL         string  `json:"http_base_url,omitempty"`
	HTTPProtocol        string  `json:"http_protocol,omitempty"`
	HTTPModel           *string `json:"http_model,omitempty"`
	HTTPAPIKey          *string `json:"http_api_key,omitempty"`
	HotwordsText        *string `json:"hotwords_text,omitempty"`
	StripTrailingPeriod bool    `json:"strip_trailing_period"`
	PolishEnabled       bool    `json:"polish_enabled"`
	BaseURL             string  `json:"base_url"`
	APIKey              string  `json:"api_key"`
	Model               string  `json:"model"`
	SystemPrompt        string  `json:"system_prompt"`
}

type serverInstance struct {
	url         string
	token       string
	srv         *http.Server
	done        chan struct{}
	idleTimeout time.Duration

	timerMu   sync.Mutex
	idleTimer *time.Timer
	closed    bool
	onClose   func()
}

func generateSessionToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (s *serverInstance) touch() {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	if s.closed || s.idleTimeout <= 0 {
		return
	}
	if s.idleTimer != nil {
		s.idleTimer.Reset(s.idleTimeout)
		return
	}
	s.idleTimer = time.AfterFunc(s.idleTimeout, func() {
		s.shutdown()
	})
}

func (s *serverInstance) shutdown() {
	s.timerMu.Lock()
	if s.closed {
		s.timerMu.Unlock()
		return
	}
	s.closed = true
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	onClose := s.onClose
	s.timerMu.Unlock()

	if onClose != nil {
		onClose()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
}

func (s *serverInstance) authorized(w http.ResponseWriter, r *http.Request) bool {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && origin != s.url {
		writeJSONErr(w, http.StatusForbidden, "forbidden origin")
		return false
	}
	gotToken := r.Header.Get("X-Session-Token")
	if len(gotToken) != len(s.token) || subtle.ConstantTimeCompare([]byte(gotToken), []byte(s.token)) != 1 {
		writeJSONErr(w, http.StatusForbidden, "invalid session token")
		return false
	}
	return true
}

func startServer(cfgPath string, onReload func(), idleTimeout time.Duration, onClose func()) (*serverInstance, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	baseURL := "http://" + ln.Addr().String()
	token := generateSessionToken()
	done := make(chan struct{})

	inst := &serverInstance{
		url:         baseURL,
		token:       token,
		done:        done,
		idleTimeout: idleTimeout,
		onClose:     onClose,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		inst.touch()
		promptJSON, _ := json.Marshal(polish.DefaultSystemPrompt)
		tokenJSON, _ := json.Marshal(token)
		page := strings.Replace(indexHTML, "__DEFAULT_PROMPT__", string(promptJSON), 1)
		page = strings.Replace(page, "__SESSION_TOKEN__", string(tokenJSON), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(page))
	})

	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		inst.touch()
		if !inst.authorized(w, r) {
			return
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, fmt.Sprintf("读取配置文件失败 (%s): %v", config.ResolveConfigPath(cfgPath), err))
			return
		}
		hwText, _ := hotwords.ReadRaw(cfg.Asr.ResolvedHotwordsFile())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			config.AppConfig
			Engines      []config.EngineStatus `json:"engines"`
			HotwordsText string                `json:"hotwords_text"`
		}{
			AppConfig:    cfg,
			Engines:      config.EngineStatuses(),
			HotwordsText: hwText,
		})
	})

	mux.HandleFunc("/api/models", func(w http.ResponseWriter, r *http.Request) {
		inst.touch()
		if !inst.authorized(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var reqBody struct {
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		base := strings.TrimRight(strings.TrimSpace(reqBody.BaseURL), "/")
		if base == "" {
			base = "http://127.0.0.1:1234/v1"
		}
		req, err := http.NewRequest(http.MethodGet, base+"/models", nil)
		if err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if reqBody.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+reqBody.APIKey)
		}
		client := &http.Client{Timeout: 3 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			writeJSONErr(w, http.StatusBadGateway, err.Error())
			return
		}
		defer resp.Body.Close()

		var parsed struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&parsed); err != nil {
			writeJSONErr(w, http.StatusBadGateway, err.Error())
			return
		}
		var models []string
		for _, item := range parsed.Data {
			if item.ID != "" && !strings.Contains(strings.ToLower(item.ID), "embed") {
				models = append(models, item.ID)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"models": models})
	})

	mux.HandleFunc("/api/check-http-asr", func(w http.ResponseWriter, r *http.Request) {
		inst.touch()
		if !inst.authorized(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var reqBody struct {
			HTTPBaseURL  string `json:"http_base_url"`
			HTTPProtocol string `json:"http_protocol"`
			HTTPAPIKey   string `json:"http_api_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
		h := asr.NewHTTPASR(config.AsrConfig{
			Engine:       "http-asr",
			HTTPBaseURL:  strings.TrimSpace(reqBody.HTTPBaseURL),
			HTTPProtocol: config.NormalizeHTTPProtocol(reqBody.HTTPProtocol),
			HTTPAPIKey:   strings.TrimSpace(reqBody.HTTPAPIKey),
		})
		if err := h.HealthCheck(); err != nil {
			writeJSONErr(w, http.StatusBadGateway, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "HTTP ASR 服务连接正常"})
	})

	mux.HandleFunc("/api/save", func(w http.ResponseWriter, r *http.Request) {
		inst.touch()
		if !inst.authorized(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var p savePayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSONErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cfg, err := config.Load(cfgPath)
		if err != nil {
			writeJSONErr(w, http.StatusInternalServerError, fmt.Sprintf("读取现有配置失败，为避免覆盖已取消保存: %v", err))
			return
		}
		if p.HotkeyKey != "" {
			if _, err := hotkey.ResolveKeycode(p.HotkeyKey); err != nil {
				writeJSONErr(w, http.StatusBadRequest, fmt.Sprintf("无效的快捷键 %q: %v", p.HotkeyKey, err))
				return
			}
			cfg.Hotkey.Key = p.HotkeyKey
		}
		if p.HotkeyMode != "" {
			if p.HotkeyMode != "push_to_talk" && p.HotkeyMode != "toggle" {
				writeJSONErr(w, http.StatusBadRequest, fmt.Sprintf("无效的触发模式 %q", p.HotkeyMode))
				return
			}
			cfg.Hotkey.Mode = p.HotkeyMode
		}
		if p.AsrEngine != "" && p.AsrEngine != cfg.Asr.Engine {
			cfg.Asr.Engine = p.AsrEngine
			if defaultDir := config.DefaultModelDirForEngine(p.AsrEngine); defaultDir != "" {
				cfg.Asr.ModelDir = defaultDir
			}
		}
		if p.AsrLanguage != "" {
			cfg.Asr.Language = p.AsrLanguage
		}
		if p.IdleUnloadSec >= 0 {
			cfg.Asr.IdleUnloadSec = p.IdleUnloadSec
		}
		if strings.TrimSpace(p.HTTPBaseURL) != "" {
			cfg.Asr.HTTPBaseURL = strings.TrimSpace(p.HTTPBaseURL)
		}
		if p.HTTPProtocol != "" {
			cfg.Asr.HTTPProtocol = config.NormalizeHTTPProtocol(p.HTTPProtocol)
		}
		if p.HTTPModel != nil {
			cfg.Asr.HTTPModel = strings.TrimSpace(*p.HTTPModel)
		}
		if p.HTTPAPIKey != nil {
			cfg.Asr.HTTPAPIKey = strings.TrimSpace(*p.HTTPAPIKey)
		}
		if !config.LookupEngine(cfg.Asr.Engine).IsRemote {
			if err := config.ValidateModelDir(cfg.Asr.Engine, cfg.Asr.ResolvedModelDir()); err != nil {
				writeJSONErr(w, http.StatusBadRequest, fmt.Sprintf("所选引擎 %s 尚未安装模型，请先运行: voice-type download-model -engine %s", cfg.Asr.Engine, cfg.Asr.Engine))
				return
			}
		}
		if p.PasteShortcut != "" {
			cfg.Injector.PasteShortcut = p.PasteShortcut
		}
		cfg.Injector.RestoreClipboard = p.RestoreClipboard
		cfg.Notify.Enabled = p.NotifyMode != "off"
		if p.NotifyMode != "" {
			cfg.Notify.Mode = p.NotifyMode
		}
		cfg.Polish.StripTrailingPeriod = p.StripTrailingPeriod
		cfg.Polish.Enabled = p.PolishEnabled
		if p.BaseURL != "" {
			cfg.Polish.BaseURL = p.BaseURL
		}
		cfg.Polish.APIKey = p.APIKey
		cfg.Polish.Model = p.Model
		if p.SystemPrompt != "" && p.SystemPrompt != polish.DefaultSystemPrompt {
			cfg.Polish.SystemPrompt = p.SystemPrompt
		} else {
			cfg.Polish.SystemPrompt = ""
		}

		if p.HotwordsText != nil {
			if err := hotwords.WriteRaw(cfg.Asr.ResolvedHotwordsFile(), *p.HotwordsText); err != nil {
				writeJSONErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		if err := config.Save(cfgPath, cfg); err != nil {
			writeJSONErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		if onReload != nil {
			go onReload()
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "已保存并立即生效"})
	})

	mux.HandleFunc("/api/close", func(w http.ResponseWriter, r *http.Request) {
		if !inst.authorized(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			writeJSONErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "closing"})
		go inst.shutdown()
	})

	inst.srv = &http.Server{Handler: mux}
	inst.touch()

	go func() {
		defer close(done)
		_ = inst.srv.Serve(ln)
	}()

	return inst, nil
}

func openBrowserURL(url string) {
	cmd := exec.Command("xdg-open", url)
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func openInternal(cfgPath string, onReload func(), openBrowser bool) <-chan struct{} {
	mu.Lock()
	if activeURL != "" && activeDone != nil {
		url := activeURL
		done := activeDone
		mu.Unlock()
		if openBrowser {
			openBrowserURL(url)
		}
		return done
	}

	var myDone chan struct{}
	inst, err := startServer(cfgPath, onReload, defaultIdleTimeout, func() {
		mu.Lock()
		if activeDone == myDone {
			activeURL = ""
			activeDone = nil
		}
		mu.Unlock()
	})
	if err != nil {
		mu.Unlock()
		log.Printf("Failed to start settings web server: %v", err)
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	myDone = inst.done
	activeURL = inst.url
	activeDone = inst.done
	url := inst.url
	mu.Unlock()

	log.Printf("Settings UI available at %s (auto-closes after %v idle)", url, defaultIdleTimeout)
	if openBrowser {
		openBrowserURL(url)
	}
	return inst.done
}

// Open starts the on-demand settings HTTP server (if not running) and opens it in a browser.
func Open(cfgPath string, onReload func()) {
	openInternal(cfgPath, onReload, true)
}

// OpenAndWait opens the settings UI and blocks until the user closes it or it idles out.
func OpenAndWait(cfgPath string, onReload func()) {
	done := openInternal(cfgPath, onReload, true)
	<-done
}

func writeJSONErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprint(msg)})
}
