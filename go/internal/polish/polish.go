package polish

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"voice-type/internal/config"
	"voice-type/internal/logger"
)

const DefaultSystemPrompt = "你是语音输入法（ASR）文本纠错与标点整理引擎。请结合上下文语义：\n" +
	"1. 纠正语音识别同音错别字与中英谐音误识（如‘promote→Prompt’、‘够语言→Go语言’、‘头ken→token’、‘鱼装→预装’）；\n" +
	"2. 去除“那个、嗯、啊、就是、然后”等明显口癖、卡顿和连续整句重复（保留最后一遍）；\n" +
	"3. 保留原有句式与原意，仅补全或修正自然断句标点。\n" +
	"严禁回答问题、严禁增删原意、严禁改写句式、严禁加引号或 Markdown。只输出处理后的纯文本。"

const defaultFailureCooldown = 30 * time.Second

var DomainHints = map[string]string{
	"it":      "IT/软件开发（重点修正编程与系统术语同音/谐音，如 Go语言/Rust/Python/Docker/Dock/token/systemd/Wayland/API/依赖/预装/拟物/网页/容器/镜像）",
	"finance": "金融/财经（重点修正量化、回撤、估值、年化、K线、ETF、流动性、套利、风控等专业术语）",
	"office":  "日常办公/沟通（重点修正高频同音字如的/地/得、在/再、做/作、预装/弹通知，保持口语自然）",
	"science": "学术科研（重点保留英文专业词汇、公式概念与严谨书面语序）",
	"medical": "医学/健康（重点修正疾病、药品、检查指标等医学名词同音字）",
	"legal":   "法律/合规（重点保持法条、合同、权责条款的严谨用词）",
}

func BuildSystemPrompt(cfg config.PolishConfig) string {
	base := strings.TrimSpace(cfg.SystemPrompt)
	if base == "" {
		base = DefaultSystemPrompt
	}

	var extras []string
	if len(cfg.Domains) > 0 {
		var hints []string
		for _, d := range cfg.Domains {
			if h, ok := DomainHints[d]; ok {
				hints = append(hints, h)
			} else if strings.TrimSpace(d) != "" {
				hints = append(hints, d)
			}
		}
		if len(hints) > 0 {
			extras = append(extras, "当前偏好领域："+strings.Join(hints, "；")+"。")
		}
	}
	if g := strings.TrimSpace(cfg.Glossary); g != "" {
		extras = append(extras, "优先保留/纠正为以下常用专有名词："+g+"。")
	}

	if len(extras) == 0 {
		return base
	}
	return base + "\n" + strings.Join(extras, "\n")
}

var (
	thinkTagRe         = regexp.MustCompile(`(?s)<think>.*?</think>`)
	unclosedThinkTagRe = regexp.MustCompile(`(?s)<think>.*$`)
)

func sanitizePolishedOutputWithStatus(rawText, outputText string) (string, string) {
	cleaned := thinkTagRe.ReplaceAllString(outputText, "")
	if strings.Contains(cleaned, "<think>") {
		cleaned = unclosedThinkTagRe.ReplaceAllString(cleaned, "")
	}
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return rawText, "empty_after_strip"
	}
	runes := []rune(cleaned)
	if len(runes) >= 2 {
		if (runes[0] == '"' && runes[len(runes)-1] == '"' && !strings.ContainsRune(rawText, '"')) ||
			(runes[0] == '“' && runes[len(runes)-1] == '”' && !strings.ContainsRune(rawText, '“')) {
			cleaned = strings.TrimSpace(string(runes[1 : len(runes)-1]))
		}
	}
	if cleaned == "" {
		return rawText, "empty_after_strip"
	}
	maxAllowed := len([]rune(rawText))*2 + 25
	if maxAllowed < 40 {
		maxAllowed = 40
	}
	if len([]rune(cleaned)) > maxAllowed {
		logger.Warnf("Polished output looks expanded (%d -> %d chars); falling back to raw ASR.", len([]rune(rawText)), len([]rune(cleaned)))
		return rawText, "expanded_fallback"
	}
	if cleaned == rawText {
		return cleaned, "unchanged"
	}
	return cleaned, "ok"
}

func SanitizePolishedOutput(rawText, outputText string) string {
	res, _ := sanitizePolishedOutputWithStatus(rawText, outputText)
	return res
}

func containsCJK(text string) bool {
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// StripTrailingPeriod removes a trailing declarative period ("。" or an isolated
// "." in CJK sentences) while preserving internal punctuation and trailing
// "？", "?", "！", "!", and "…" marks.
func StripTrailingPeriod(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	last := len(runes) - 1
	switch runes[last] {
	case '。':
		return strings.TrimSpace(string(runes[:last]))
	case '.':
		if (last == 0 || runes[last-1] != '.') && containsCJK(trimmed) {
			return strings.TrimSpace(string(runes[:last]))
		}
	}
	return trimmed
}

type DoubaoPolisher struct {
	cfg           config.PolishConfig
	client        *http.Client
	mu            sync.Mutex
	resolvedModel string
	cooldownUntil time.Time
	cooldownDur   time.Duration
}

func NewDoubaoPolisher(cfg config.PolishConfig) *DoubaoPolisher {
	timeout := time.Duration(cfg.TimeoutSec * float64(time.Second))
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &DoubaoPolisher{
		cfg:           cfg,
		resolvedModel: cfg.Model,
		client:        &http.Client{Timeout: timeout},
		cooldownDur:   defaultFailureCooldown,
	}
}

func (p *DoubaoPolisher) baseURL() string {
	return strings.TrimRight(p.cfg.BaseURL, "/")
}

func (p *DoubaoPolisher) isCoolingDown() bool {
	p.mu.Lock()
	until := p.cooldownUntil
	p.mu.Unlock()
	return !until.IsZero() && time.Now().Before(until)
}

func (p *DoubaoPolisher) recordFailureCooldown() {
	p.mu.Lock()
	dur := p.cooldownDur
	if dur <= 0 {
		dur = defaultFailureCooldown
	}
	p.cooldownUntil = time.Now().Add(dur)
	p.mu.Unlock()
}

// ResetCooldown clears any active LLM offline cooldown (e.g., on config reload).
func (p *DoubaoPolisher) ResetCooldown() {
	p.mu.Lock()
	p.cooldownUntil = time.Time{}
	p.mu.Unlock()
}

func (p *DoubaoPolisher) ResolveModel() string {
	p.mu.Lock()
	if p.resolvedModel != "" {
		m := p.resolvedModel
		p.mu.Unlock()
		return m
	}
	coolingDown := !p.cooldownUntil.IsZero() && time.Now().Before(p.cooldownUntil)
	p.mu.Unlock()
	if coolingDown {
		return ""
	}

	req, err := http.NewRequest(http.MethodGet, p.baseURL()+"/models", nil)
	if err != nil {
		logger.Debugf("LLM model discovery request error: %v", err)
		p.recordFailureCooldown()
		return ""
	}
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		logger.Debugf("LLM server unreachable at %s: %v", p.baseURL(), err)
		p.recordFailureCooldown()
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		logger.Warnf("LLM /models returned HTTP %d", resp.StatusCode)
		p.recordFailureCooldown()
		return ""
	}

	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		logger.Warnf("LLM /models JSON decode failed: %v", err)
		p.recordFailureCooldown()
		return ""
	}
	for _, item := range parsed.Data {
		if item.ID != "" && !strings.Contains(strings.ToLower(item.ID), "embed") {
			p.mu.Lock()
			p.resolvedModel = item.ID
			p.cooldownUntil = time.Time{}
			p.mu.Unlock()
			logger.Debugf("Auto-detected local LLM model: %s", item.ID)
			return item.ID
		}
	}
	logger.Debugf("LLM /models returned 0 usable chat models")
	p.recordFailureCooldown()
	return ""
}

// ApplyLocalRules runs fast 0ms hotword replacements without altering punctuation.
func ApplyLocalRules(text, replacements string) string {
	out := strings.TrimSpace(text)
	if out == "" {
		return ""
	}
	if strings.TrimSpace(replacements) != "" {
		normalized := strings.ReplaceAll(replacements, "\n", ",")
		for _, pair := range strings.Split(normalized, ",") {
			kv := strings.SplitN(strings.TrimSpace(pair), "=", 2)
			if len(kv) != 2 {
				continue
			}
			from := strings.TrimSpace(kv[0])
			to := strings.TrimSpace(kv[1])
			if from != "" && to != "" {
				out = strings.ReplaceAll(out, from, to)
			}
		}
	}
	return strings.TrimSpace(out)
}

func (p *DoubaoPolisher) Polish(text string) string {
	res, _ := p.PolishDetailed(text)
	return res
}

func (p *DoubaoPolisher) finalizeOutput(out, status string) (string, string) {
	if p.cfg.StripTrailingPeriod {
		out = StripTrailingPeriod(out)
	}
	return out, status
}

func (p *DoubaoPolisher) PolishDetailed(text string) (string, string) {
	raw := ApplyLocalRules(text, p.cfg.Replacements)
	if raw == "" || !p.cfg.Enabled {
		return p.finalizeOutput(raw, "disabled")
	}
	if len([]rune(raw)) < p.cfg.MinCharsForLLM {
		return p.finalizeOutput(raw, "short_skip")
	}
	if p.isCoolingDown() {
		return p.finalizeOutput(raw, "cooldown_skip")
	}

	model := p.ResolveModel()
	if model == "" {
		logger.Warnf("LLM polish skipped (no model available at %s); falling back to raw ASR.", p.baseURL())
		return p.finalizeOutput(raw, "no_model")
	}

	sysPrompt := BuildSystemPrompt(p.cfg)

	maxTokens := len([]rune(raw))*4 + 512
	if maxTokens < 768 {
		maxTokens = 768
	}
	if maxTokens > 2048 {
		maxTokens = 2048
	}

	payload := map[string]any{
		"model":       model,
		"temperature": p.cfg.Temperature,
		"max_tokens":  maxTokens,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": "润色以下文本（只输出结果）：\n" + raw},
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest(http.MethodPost, p.baseURL()+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		logger.Warnf("LLM polish request build failed (%v); falling back to raw ASR.", err)
		return p.finalizeOutput(raw, "req_err")
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		logger.Warnf("LLM polish failed (%v); falling back to raw ASR.", err)
		p.recordFailureCooldown()
		return p.finalizeOutput(raw, "http_err")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		logger.Warnf("LLM polish HTTP %d; falling back to raw ASR.", resp.StatusCode)
		if resp.StatusCode >= 500 {
			p.recordFailureCooldown()
		}
		return p.finalizeOutput(raw, "http_"+strconv.Itoa(resp.StatusCode))
	}

	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed.Choices) == 0 {
		logger.Warnf("LLM polish invalid response (%v, choices=%d); falling back to raw ASR.", err, len(parsed.Choices))
		return p.finalizeOutput(raw, "decode_err")
	}
	content := parsed.Choices[0].Message.Content
	if strings.TrimSpace(content) == "" {
		logger.Warnf("LLM polish returned empty content (finish_reason=%s); falling back to raw ASR.", parsed.Choices[0].FinishReason)
		return p.finalizeOutput(raw, "empty_resp")
	}
	out, status := sanitizePolishedOutputWithStatus(raw, content)
	return p.finalizeOutput(out, status)
}
