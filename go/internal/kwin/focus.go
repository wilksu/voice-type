package kwin

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	focusTrackerPath  = "/FocusTracker"
	focusTrackerIface = "io.github.voicetype.FocusTracker"
)

type WindowTarget struct {
	WindowID      string
	ResourceClass string
}

type restoreResult struct {
	status        string
	resourceClass string
}

type focusTracker struct {
	conn    *dbus.Conn
	busName string
	seq     atomic.Int64

	mu             sync.Mutex
	pendingCapture map[string]chan WindowTarget
	pendingRestore map[string]chan restoreResult
}

var (
	trackerOnce sync.Once
	trackerInst *focusTracker
)

func getFocusTracker() *focusTracker {
	trackerOnce.Do(func() {
		conn, err := dbus.SessionBus()
		if err != nil {
			return
		}
		name := fmt.Sprintf("io.github.voicetype.FocusTracker-%d", os.Getpid())
		reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue)
		if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
			names := conn.Names()
			if len(names) == 0 {
				return
			}
			name = names[0]
		}
		ft := &focusTracker{
			conn:           conn,
			busName:        name,
			pendingCapture: make(map[string]chan WindowTarget),
			pendingRestore: make(map[string]chan restoreResult),
		}
		if err := conn.Export(ft, focusTrackerPath, focusTrackerIface); err != nil {
			return
		}
		trackerInst = ft
	})
	return trackerInst
}

func (f *focusTracker) ReportActiveWindow(token, windowID, resourceClass string) *dbus.Error {
	f.mu.Lock()
	ch := f.pendingCapture[token]
	if ch != nil {
		delete(f.pendingCapture, token)
	}
	f.mu.Unlock()
	if ch != nil {
		ch <- WindowTarget{WindowID: windowID, ResourceClass: resourceClass}
	}
	return nil
}

func (f *focusTracker) ReportRestoreResult(token, status, resourceClass string) *dbus.Error {
	f.mu.Lock()
	ch := f.pendingRestore[token]
	if ch != nil {
		delete(f.pendingRestore, token)
	}
	f.mu.Unlock()
	if ch != nil {
		ch <- restoreResult{status: status, resourceClass: resourceClass}
	}
	return nil
}

func buildCaptureScript(busName, token string) string {
	return fmt.Sprintf(`(function () {
    var w = workspace.activeWindow;
    var id = w ? String(w.internalId) : "";
    var cls = w ? String(w.resourceClass || "") : "";
    callDBus(%q, %q, %q, "ReportActiveWindow", %q, id, cls);
})();
`, busName, focusTrackerPath, focusTrackerIface, token)
}

func buildRestoreScript(busName, token, targetID string) string {
	return fmt.Sprintf(`(function () {
    var targetId = %q;
    var cur = workspace.activeWindow;
    var curId = cur ? String(cur.internalId) : "";
    var curCls = cur ? String(cur.resourceClass || "") : "";
    if (!targetId) {
        callDBus(%q, %q, %q, "ReportRestoreResult", %q, "no_target", curCls);
        return;
    }
    if (curId === targetId) {
        callDBus(%q, %q, %q, "ReportRestoreResult", %q, "unchanged", curCls);
        return;
    }
    var wins = workspace.windowList();
    for (var i = 0; i < wins.length; i++) {
        var w = wins[i];
        if (String(w.internalId) === targetId) {
            if (w.minimized) {
                w.minimized = false;
            }
            workspace.activeWindow = w;
            callDBus(%q, %q, %q, "ReportRestoreResult", %q, "restored", String(w.resourceClass || ""));
            return;
        }
    }
    callDBus(%q, %q, %q, "ReportRestoreResult", %q, "not_found", curCls);
})();
`,
		targetID,
		busName, focusTrackerPath, focusTrackerIface, token,
		busName, focusTrackerPath, focusTrackerIface, token,
		busName, focusTrackerPath, focusTrackerIface, token,
		busName, focusTrackerPath, focusTrackerIface, token,
	)
}

func (f *focusTracker) runOneShotScript(pluginName, scriptBody string) error {
	tmp, err := os.CreateTemp("", "voicetype-kwin-*.js")
	if err != nil {
		return err
	}
	path := tmp.Name()
	if _, err := tmp.WriteString(scriptBody); err != nil {
		_ = tmp.Close()
		_ = os.Remove(path)
		return err
	}
	_ = tmp.Close()
	defer os.Remove(path)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	scripting := f.conn.Object("org.kde.KWin", "/Scripting")
	var scriptID int32
	if err := scripting.CallWithContext(ctx, "org.kde.kwin.Scripting.loadScript", 0, path, pluginName).Store(&scriptID); err != nil {
		return err
	}
	defer func() {
		uCtx, uCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer uCancel()
		_ = scripting.CallWithContext(uCtx, "org.kde.kwin.Scripting.unloadScript", 0, pluginName).Err
	}()

	return scripting.CallWithContext(ctx, "org.kde.kwin.Scripting.start", 0).Err
}

// QueryActiveTextInput asks KWin whether the currently active client has an
// active text-input session. If KWin D-Bus is unavailable, known=false is returned.
func QueryActiveTextInput() (active bool, known bool) {
	conn, err := dbus.SessionBus()
	if err != nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	var textInputVariant dbus.Variant
	obj := conn.Object("org.kde.KWin", "/VirtualKeyboard")
	err = obj.CallWithContext(
		ctx,
		"org.freedesktop.DBus.Properties.Get",
		0,
		"org.kde.kwin.VirtualKeyboard",
		"activeClientSupportsTextInput",
	).Store(&textInputVariant)
	if err != nil {
		return false, false
	}
	b, ok := textInputVariant.Value().(bool)
	if !ok {
		return false, false
	}
	return b, true
}

// CaptureActiveWindow snapshots the currently active KWin window ID and class.
func CaptureActiveWindow() WindowTarget {
	ft := getFocusTracker()
	if ft == nil {
		return WindowTarget{}
	}
	seq := ft.seq.Add(1)
	token := fmt.Sprintf("cap-%d", seq)
	pluginName := fmt.Sprintf("voicetype_cap_%d", seq)
	ch := make(chan WindowTarget, 1)

	ft.mu.Lock()
	ft.pendingCapture[token] = ch
	ft.mu.Unlock()

	if err := ft.runOneShotScript(pluginName, buildCaptureScript(ft.busName, token)); err != nil {
		ft.mu.Lock()
		delete(ft.pendingCapture, token)
		ft.mu.Unlock()
		return WindowTarget{}
	}

	select {
	case res := <-ch:
		return res
	case <-time.After(250 * time.Millisecond):
		ft.mu.Lock()
		delete(ft.pendingCapture, token)
		ft.mu.Unlock()
		return WindowTarget{}
	}
}

// RestoreActiveWindow checks whether targetID is still focused in KWin; if focus
// moved to another window, it re-activates targetID so Ctrl+V lands in the original window.
func RestoreActiveWindow(targetID string) (status string, resourceClass string) {
	if targetID == "" {
		return "no_target", ""
	}
	ft := getFocusTracker()
	if ft == nil {
		return "unavailable", ""
	}
	seq := ft.seq.Add(1)
	token := fmt.Sprintf("res-%d", seq)
	pluginName := fmt.Sprintf("voicetype_res_%d", seq)
	ch := make(chan restoreResult, 1)

	ft.mu.Lock()
	ft.pendingRestore[token] = ch
	ft.mu.Unlock()

	if err := ft.runOneShotScript(pluginName, buildRestoreScript(ft.busName, token, targetID)); err != nil {
		ft.mu.Lock()
		delete(ft.pendingRestore, token)
		ft.mu.Unlock()
		return "script_err", ""
	}

	select {
	case res := <-ch:
		return res.status, res.resourceClass
	case <-time.After(300 * time.Millisecond):
		ft.mu.Lock()
		delete(ft.pendingRestore, token)
		ft.mu.Unlock()
		return "timeout", ""
	}
}
