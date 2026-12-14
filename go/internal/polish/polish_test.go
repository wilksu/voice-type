package polish

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"voice-type/internal/config"
)

func TestSanitizeStripsThinkAndQuotes(t *testing.T) {
	raw := "我觉得这个方案不错"
	out := "<think>思考过程</think>\n\"我觉得这个方案不错。\""
	got := SanitizePolishedOutput(raw, out)
	if got != "我觉得这个方案不错。" {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestSanitizeGuardsExpansion(t *testing.T) {
	raw := "今天天气怎么样"
	out := "今天北京天气晴朗，气温20度，非常适合出门散步和运动，建议您多喝水注意防晒。今天北京天气晴朗，气温20度。"
	got := SanitizePolishedOutput(raw, out)
	if got != raw {
		t.Fatalf("expected fallback %q, got %q", raw, got)
	}
}

func TestBuildSystemPromptWithHotwords(t *testing.T) {
	if got := BuildSystemPrompt(config.PolishConfig{}, nil); got != DefaultSystemPrompt {
		t.Fatalf("expected default prompt when no hotwords given")
	}
	got := BuildSystemPrompt(config.PolishConfig{}, []string{"PR", "黑盒", "合入"})
	if !strings.Contains(got, "PR, 黑盒, 合入") {
		t.Fatalf("expected hotwords appended to prompt, got %q", got)
	}
}

func TestStripTrailingPeriod(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"今天天气不错。", "今天天气不错"},
		{"第一句。第二句。", "第一句。第二句"},
		{"这是中文句.", "这是中文句"},
		{"真的吗？", "真的吗？"},
		{"Really?", "Really?"},
		{"太棒了！", "太棒了！"},
		{"Great!", "Great!"},
		{"等等…", "等等…"},
		{"等等...", "等等..."},
		{"Hello world.", "Hello world."},
	}
	for _, tc := range cases {
		if got := StripTrailingPeriod(tc.in); got != tc.want {
			t.Fatalf("StripTrailingPeriod(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPolisherFallbackOnClosedServer(t *testing.T) {
	p := NewDoubaoPolisher(config.PolishConfig{
		Enabled:             true,
		StripTrailingPeriod: true,
		BaseURL:             "http://127.0.0.1:59999/v1",
		Model:               "test-model",
		TimeoutSec:          0.2,
		MinCharsForLLM:      4,
	})
	raw := "那个就是说我们今天要测试一下这个语音输入法。"
	got, status := p.PolishDetailed(raw)
	if status != "http_err" || got != "那个就是说我们今天要测试一下这个语音输入法" {
		t.Fatalf("unexpected fallback: got=%q status=%q", got, status)
	}

	got2, status2 := p.PolishDetailed("测试一下")
	if status2 != "cooldown_skip" || got2 != "测试一下" {
		t.Fatalf("expected cooldown_skip, got=%q status=%q", got2, status2)
	}
}

func TestPolisherResolveModelCooldown(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	p := NewDoubaoPolisher(config.PolishConfig{
		Enabled:        true,
		BaseURL:        srv.URL,
		TimeoutSec:     0.5,
		MinCharsForLLM: 4,
	})
	p.cooldownDur = 2 * time.Second

	if m := p.ResolveModel(); m != "" {
		t.Fatalf("expected empty model on 503, got %q", m)
	}
	if _, status := p.PolishDetailed("测试一下冷却机制"); status != "cooldown_skip" {
		t.Fatalf("expected cooldown_skip after ResolveModel failure, got %q", status)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected only 1 HTTP hit during cooldown, got %d", hits.Load())
	}

	p.ResetCooldown()
	if m := p.ResolveModel(); m != "" {
		t.Fatalf("expected empty model, got %q", m)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected second HTTP hit after ResetCooldown, got %d", hits.Load())
	}
}

func TestSanitizeHandlesUnclosedThinkTag(t *testing.T) {
	raw := "今天测试一下"
	out := "<think>模型推理还没有结束"
	if got := SanitizePolishedOutput(raw, out); got != raw {
		t.Fatalf("expected fallback %q on unclosed think tag, got %q", raw, got)
	}
}

func TestPolishDetailedStatuses(t *testing.T) {
	p := NewDoubaoPolisher(config.PolishConfig{Enabled: false, StripTrailingPeriod: true})
	if got, status := p.PolishDetailed("测试文本。"); got != "测试文本" || status != "disabled" {
		t.Fatalf("unexpected disabled status: %q %q", got, status)
	}

	pKeep := NewDoubaoPolisher(config.PolishConfig{Enabled: false, StripTrailingPeriod: false})
	if got, status := pKeep.PolishDetailed("测试文本。"); got != "测试文本。" || status != "disabled" {
		t.Fatalf("unexpected disabled keep status: %q %q", got, status)
	}

	p2 := NewDoubaoPolisher(config.PolishConfig{Enabled: true, MinCharsForLLM: 10})
	if got, status := p2.PolishDetailed("你好"); got != "你好" || status != "short_skip" {
		t.Fatalf("unexpected short_skip status: %q %q", got, status)
	}
}
