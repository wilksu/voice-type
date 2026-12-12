package injector

import (
	"errors"
	"reflect"
	"testing"
)

func TestEffectiveDelaysHaveSafeFloors(t *testing.T) {
	if got := effectivePasteDelayMs(0); got != minPasteDelayMs {
		t.Fatalf("expected %d, got %d", minPasteDelayMs, got)
	}
	if got := effectivePasteDelayMs(60); got != minPasteDelayMs {
		t.Fatalf("expected %d for legacy 60ms, got %d", minPasteDelayMs, got)
	}
	if got := effectivePasteDelayMs(150); got != 150 {
		t.Fatalf("expected 150, got %d", got)
	}

	if got := effectiveRestoreDelayMs(350); got != minRestoreDelayMs {
		t.Fatalf("expected %d for legacy 350ms, got %d", minRestoreDelayMs, got)
	}
	if got := effectiveRestoreDelayMs(900); got != 900 {
		t.Fatalf("expected 900, got %d", got)
	}
}

func TestPasteKeyArgs(t *testing.T) {
	gotCtrlV := pasteKeyArgs("ctrl+v")
	wantCtrlV := []string{"key", "-d", "15", "29:1", "47:1", "47:0", "29:0"}
	if !reflect.DeepEqual(gotCtrlV, wantCtrlV) {
		t.Fatalf("ctrl+v mismatch: got %v want %v", gotCtrlV, wantCtrlV)
	}

	gotCtrlShiftV := pasteKeyArgs("ctrl+shift+v")
	wantCtrlShiftV := []string{"key", "-d", "15", "29:1", "42:1", "47:1", "47:0", "42:0", "29:0"}
	if !reflect.DeepEqual(gotCtrlShiftV, wantCtrlShiftV) {
		t.Fatalf("ctrl+shift+v mismatch: got %v want %v", gotCtrlShiftV, wantCtrlShiftV)
	}
}

func TestPickPrimaryMimeAndEmptyCheck(t *testing.T) {
	mime := pickPrimaryMime("TARGETS\nimage/png\ntext/plain;charset=utf-8\n")
	if mime != "text/plain;charset=utf-8" {
		t.Fatalf("unexpected mime: %q", mime)
	}
	if !isClipboardEmptyErr(errors.New("exit 1"), "Nothing is copied\n") {
		t.Fatalf("expected clipboard empty error to be detected")
	}
	if isClipboardEmptyErr(errors.New("timeout"), "context deadline exceeded") {
		t.Fatalf("did not expect timeout to be treated as empty clipboard")
	}
}
