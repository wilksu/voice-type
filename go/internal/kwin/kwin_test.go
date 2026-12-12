package kwin

import (
	"strings"
	"testing"
)

func TestUpsertRuleINI_KWin6OrderAndLegacyCompat(t *testing.T) {
	kwin6Input := `[General]
Order=9bd6e503-ac60-4e7b-9131-0b10c84b37eb,1
count=0
rules=

[1]
Description=other
`
	out := upsertRuleINI(kwin6Input, 1200, 1267)
	if !strings.Contains(out, "Order=9bd6e503-ac60-4e7b-9131-0b10c84b37eb,1,voice-type-hud\n") {
		t.Fatalf("expected voice-type-hud appended to Order=, got:\n%s", out)
	}
	if !strings.Contains(out, "rules=voice-type-hud\n") || !strings.Contains(out, "count=1\n") {
		t.Fatalf("expected rules and count updated, got:\n%s", out)
	}
	if !strings.Contains(out, "acceptfocus=false\n") || !strings.Contains(out, "decorationpolicy=none\n") {
		t.Fatalf("expected acceptfocus and decorationpolicy rules, got:\n%s", out)
	}
	if !strings.Contains(out, "[1]\nDescription=other") {
		t.Fatalf("expected existing rule section preserved, got:\n%s", out)
	}

	// Second pass must remain idempotent without duplicating ruleID
	out2 := upsertRuleINI(out, 1200, 1267)
	if strings.Count(out2, "voice-type-hud") != 3 { // Order=, rules=, [voice-type-hud]
		t.Fatalf("expected idempotent ruleID count, got:\n%s", out2)
	}
}

func TestBuildFocusScripts(t *testing.T) {
	capJS := buildCaptureScript(":1.42", "cap-1")
	if !strings.Contains(capJS, "workspace.activeWindow") || !strings.Contains(capJS, `"ReportActiveWindow"`) {
		t.Fatalf("unexpected capture script:\n%s", capJS)
	}

	resJS := buildRestoreScript(":1.42", "res-2", "{abc-123}")
	if !strings.Contains(resJS, `var targetId = "{abc-123}";`) ||
		!strings.Contains(resJS, "workspace.activeWindow = w;") ||
		!strings.Contains(resJS, `"ReportRestoreResult"`) {
		t.Fatalf("unexpected restore script:\n%s", resJS)
	}
}
