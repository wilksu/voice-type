package hotkey

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"voice-type/internal/config"
)

func writeTestKeyEvent(t *testing.T, w *os.File, code uint16, value int32) {
	t.Helper()
	var buf [24]byte
	binary.LittleEndian.PutUint16(buf[16:18], evKey)
	binary.LittleEndian.PutUint16(buf[18:20], code)
	binary.LittleEndian.PutUint32(buf[20:24], uint32(value))
	if _, err := w.Write(buf[:]); err != nil {
		t.Fatalf("write key event failed: %v", err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func activeDeviceCount(l *EvdevListener) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.activeDevs)
}

func TestIsVirtualFeedbackDevice(t *testing.T) {
	if !isVirtualFeedbackDevice("ydotoold virtual device") {
		t.Fatalf("expected ydotoold virtual device to be filtered")
	}
	if isVirtualFeedbackDevice("Ducky Akko Keyboard") {
		t.Fatalf("expected physical keyboard not to be filtered")
	}
}

func TestToggleModeStopsOnRelease(t *testing.T) {
	var starts, stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "toggle",
	}, func() bool { starts.Add(1); return true }, func() { stops.Add(1) })
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}

	// First press + release starts recording
	l.processInputEvent(0, evKey, 100, 1)
	if starts.Load() != 1 || stops.Load() != 0 {
		t.Fatalf("expected 1 start, got starts=%d stops=%d", starts.Load(), stops.Load())
	}
	l.processInputEvent(0, evKey, 100, 0)
	if stops.Load() != 0 {
		t.Fatalf("did not expect stop on first release")
	}

	// Second press prepares stop, second release triggers onStop while key is no longer held
	l.processInputEvent(0, evKey, 100, 1)
	if stops.Load() != 0 {
		t.Fatalf("expected stop to wait until release, got stops=%d", stops.Load())
	}
	l.processInputEvent(0, evKey, 100, 0)
	if stops.Load() != 1 {
		t.Fatalf("expected 1 stop after second release, got stops=%d", stops.Load())
	}
	if held := l.HeldKeys(); len(held) != 0 {
		t.Fatalf("expected no held keys after release, got %v", held)
	}
}

func TestWaitModifiersReleased(t *testing.T) {
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "push_to_talk",
	}, func() bool { return true }, func() {})
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}

	l.processInputEvent(0, evKey, 100, 1) // KEY_RIGHTALT down
	l.processInputEvent(1, evKey, 56, 1)  // KEY_LEFTALT down
	if got := l.HeldKeys(); !reflect.DeepEqual(got, []string{"KEY_LEFTALT", "KEY_RIGHTALT"}) {
		t.Fatalf("unexpected held keys: %v", got)
	}

	go func() {
		time.Sleep(25 * time.Millisecond)
		l.processInputEvent(0, evKey, 100, 0)
		l.clearDeviceHeld(1)
	}()

	rem, ok := l.WaitModifiersReleased(300 * time.Millisecond)
	if !ok || len(rem) != 0 {
		t.Fatalf("expected modifiers released, got ok=%t rem=%v", ok, rem)
	}

	l.processInputEvent(0, evKey, 56, 1)
	rem, ok = l.WaitModifiersReleased(25 * time.Millisecond)
	if ok || !reflect.DeepEqual(rem, []string{"KEY_LEFTALT"}) {
		t.Fatalf("expected timeout with KEY_LEFTALT, got ok=%t rem=%v", ok, rem)
	}
}

func createFakeEventFile(t *testing.T, path string) deviceIdentity {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	id, ok := statDeviceIdentity(path)
	if !ok {
		t.Fatalf("stat %s failed", path)
	}
	return id
}

func TestHotplugReconnectSamePath(t *testing.T) {
	dir := t.TempDir()
	ev1Path := filepath.Join(dir, "event1")
	ev2Path := filepath.Join(dir, "event2")
	id1 := createFakeEventFile(t, ev1Path)
	id2Old := createFakeEventFile(t, ev2Path)

	type fakeDev struct {
		name string
		r    *os.File
		w    *os.File
	}
	var devMu sync.Mutex
	devs := make(map[deviceIdentity]fakeDev)
	addFakeDev := func(id deviceIdentity, name string) *os.File {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("os.Pipe: %v", err)
		}
		t.Cleanup(func() {
			_ = w.Close()
		})
		devMu.Lock()
		devs[id] = fakeDev{name: name, r: r, w: w}
		devMu.Unlock()
		return w
	}

	_ = addFakeDev(id1, "Ducky Akko Keyboard")
	w2Old := addFakeDev(id2Old, "Huawei Wireless Mouse GT Keyboard")

	var starts, stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "push_to_talk",
	}, func() bool { starts.Add(1); return true }, func() { stops.Add(1) })
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}
	l.discoverDir = dir
	l.rescanInterval = 500 * time.Millisecond
	l.probeDevice = func(path string, target uint16) (*os.File, string, deviceIdentity, bool, error) {
		id, ok := statDeviceIdentity(path)
		if !ok {
			return nil, "", deviceIdentity{}, false, os.ErrNotExist
		}
		devMu.Lock()
		d, exists := devs[id]
		if exists {
			delete(devs, id)
		}
		devMu.Unlock()
		if !exists {
			return nil, "", id, false, os.ErrNotExist
		}
		return d.r, d.name, id, true, nil
	}

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- l.Run()
	}()

	waitUntil(t, 2*time.Second, "initial 2 devices attached", func() bool {
		return activeDeviceCount(l) == 2
	})

	// Trigger hotkey on initial mouse device
	writeTestKeyEvent(t, w2Old, 100, 1)
	writeTestKeyEvent(t, w2Old, 100, 0)
	waitUntil(t, 2*time.Second, "initial press/release", func() bool {
		return starts.Load() == 1 && stops.Load() == 1
	})

	// Simulate mouse disconnect: close pipe and remove event2
	_ = w2Old.Close()
	if err := os.Remove(ev2Path); err != nil {
		t.Fatalf("remove %s: %v", ev2Path, err)
	}
	waitUntil(t, 2*time.Second, "disconnected device detached", func() bool {
		return activeDeviceCount(l) == 1
	})

	// Simulate mouse reconnect at the same path with a new inode
	tmpNew := filepath.Join(dir, ".reconnected-event2")
	id2New := createFakeEventFile(t, tmpNew)
	if id2New == id2Old {
		// Ensure distinct inode even on unusual filesystems
		_ = createFakeEventFile(t, filepath.Join(dir, "inode-holder"))
		id2New = createFakeEventFile(t, tmpNew+".2")
		_ = os.Remove(tmpNew)
		tmpNew = tmpNew + ".2"
	}
	w2New := addFakeDev(id2New, "Huawei Wireless Mouse GT Keyboard")
	if err := os.Rename(tmpNew, ev2Path); err != nil {
		t.Fatalf("rename %s -> %s: %v", tmpNew, ev2Path, err)
	}

	waitUntil(t, 2*time.Second, "reconnected device auto-attached", func() bool {
		return activeDeviceCount(l) == 2
	})

	// Trigger hotkey on reconnected mouse device
	writeTestKeyEvent(t, w2New, 100, 1)
	writeTestKeyEvent(t, w2New, 100, 0)
	waitUntil(t, 2*time.Second, "reconnected press/release", func() bool {
		return starts.Load() == 2 && stops.Load() == 2
	})

	l.Stop()
	select {
	case runErr := <-runErrCh:
		if runErr != nil {
			t.Fatalf("Run returned error: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Run to stop")
	}
}

func TestDisconnectWhileHoldingPushToTalkStopsRecording(t *testing.T) {
	dir := t.TempDir()
	ev1Path := filepath.Join(dir, "event1")
	ev2Path := filepath.Join(dir, "event2")
	id1 := createFakeEventFile(t, ev1Path)
	id2 := createFakeEventFile(t, ev2Path)

	r1, w1, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 1: %v", err)
	}
	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 2: %v", err)
	}
	t.Cleanup(func() {
		_ = w1.Close()
		_ = w2.Close()
	})

	var starts, stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "push_to_talk",
	}, func() bool { starts.Add(1); return true }, func() { stops.Add(1) })
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}
	l.discoverDir = dir
	l.rescanInterval = 500 * time.Millisecond
	l.probeDevice = func(path string, target uint16) (*os.File, string, deviceIdentity, bool, error) {
		id, ok := statDeviceIdentity(path)
		if !ok {
			return nil, "", deviceIdentity{}, false, os.ErrNotExist
		}
		switch id {
		case id1:
			return r1, "Keyboard", id, true, nil
		case id2:
			return r2, "Mouse", id, true, nil
		default:
			return nil, "", id, false, os.ErrNotExist
		}
	}

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- l.Run()
	}()
	waitUntil(t, 2*time.Second, "2 devices attached", func() bool {
		return activeDeviceCount(l) == 2
	})

	// Hold hotkey on device 2, then disconnect device 2 without releasing
	writeTestKeyEvent(t, w2, 100, 1)
	waitUntil(t, 2*time.Second, "recording started", func() bool {
		return starts.Load() == 1 && len(l.HeldKeys()) == 1
	})

	_ = w2.Close()
	_ = os.Remove(ev2Path)

	waitUntil(t, 2*time.Second, "disconnect stops recording and clears held keys", func() bool {
		return stops.Load() == 1 && len(l.HeldKeys()) == 0 && activeDeviceCount(l) == 1
	})

	// If two devices hold the key simultaneously, disconnecting only one keeps recording active
	l.processInputEvent(10, evKey, 100, 1)
	l.processInputEvent(11, evKey, 100, 1)
	waitUntil(t, 2*time.Second, "second session started", func() bool {
		return starts.Load() == 2 && stops.Load() == 1
	})
	l.clearDeviceHeld(10)
	time.Sleep(30 * time.Millisecond)
	if stops.Load() != 1 {
		t.Fatalf("expected recording to remain active while another device holds hotkey, got stops=%d", stops.Load())
	}
	l.clearDeviceHeld(11)
	waitUntil(t, 2*time.Second, "stop once last holding device detached", func() bool {
		return stops.Load() == 2 && len(l.HeldKeys()) == 0
	})

	l.Stop()
	select {
	case runErr := <-runErrCh:
		if runErr != nil {
			t.Fatalf("Run returned error: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Run to stop")
	}
}

func TestIgnoredDeviceCachedAndRetriedOnAttrib(t *testing.T) {
	dir := t.TempDir()
	ev1Path := filepath.Join(dir, "event1")
	evIgnorePath := filepath.Join(dir, "event2")
	evPermPath := filepath.Join(dir, "event3")

	_ = createFakeEventFile(t, ev1Path)
	_ = createFakeEventFile(t, evIgnorePath)
	if err := os.WriteFile(evPermPath, nil, 0o000); err != nil {
		t.Fatalf("create %s: %v", evPermPath, err)
	}

	r1, w1, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 1: %v", err)
	}
	r3, w3, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe 3: %v", err)
	}
	t.Cleanup(func() {
		_ = w1.Close()
		_ = w3.Close()
	})

	var mu sync.Mutex
	probeCounts := make(map[string]int)

	var starts, stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "push_to_talk",
	}, func() bool { starts.Add(1); return true }, func() { stops.Add(1) })
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}
	l.discoverDir = dir
	l.rescanInterval = 40 * time.Millisecond
	l.probeDevice = func(path string, target uint16) (*os.File, string, deviceIdentity, bool, error) {
		mu.Lock()
		probeCounts[path]++
		mu.Unlock()

		id, ok := statDeviceIdentity(path)
		if !ok {
			return nil, "", deviceIdentity{}, false, os.ErrNotExist
		}
		switch path {
		case ev1Path:
			return r1, "Keyboard", id, true, nil
		case evIgnorePath:
			return nil, "Power Button", id, false, nil
		case evPermPath:
			info, err := os.Stat(path)
			if err != nil {
				return nil, "", id, false, err
			}
			if info.Mode().Perm()&0o444 == 0 {
				return nil, "", id, false, os.ErrPermission
			}
			return r3, "Delayed Udev Device", id, true, nil
		default:
			return nil, "", id, false, os.ErrNotExist
		}
	}

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- l.Run()
	}()

	// Wait across multiple rescan intervals: unsupported device is probed once,
	// while EACCES device is NOT cached and is retried.
	waitUntil(t, 2*time.Second, "permission-denied device retried while unsupported device cached", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return probeCounts[evIgnorePath] == 1 && probeCounts[evPermPath] >= 3
	})

	// Simulate udev granting read permission (triggers IN_ATTRIB)
	if err := os.Chmod(evPermPath, 0o644); err != nil {
		t.Fatalf("chmod %s: %v", evPermPath, err)
	}

	waitUntil(t, 2*time.Second, "event3 attached after chmod", func() bool {
		return activeDeviceCount(l) == 2
	})

	writeTestKeyEvent(t, w3, 100, 1)
	writeTestKeyEvent(t, w3, 100, 0)
	waitUntil(t, 2*time.Second, "event3 press/release", func() bool {
		return starts.Load() == 1 && stops.Load() == 1
	})

	mu.Lock()
	ignoredProbes := probeCounts[evIgnorePath]
	mu.Unlock()
	if ignoredProbes != 1 {
		t.Fatalf("expected unsupported device to be probed only once, got %d", ignoredProbes)
	}

	l.Stop()
	select {
	case runErr := <-runErrCh:
		if runErr != nil {
			t.Fatalf("Run returned error: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Run to stop")
	}
}

func TestResolveKeycodeF13ToF24(t *testing.T) {
	for i := 13; i <= 24; i++ {
		name := "KEY_F" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		want := uint16(183 + (i - 13))
		got, err := ResolveKeycode(name)
		if err != nil || got != want {
			t.Fatalf("ResolveKeycode(%q) = (%d, %v), want (%d, nil)", name, got, err, want)
		}
	}
}

func TestToggleModeRollsBackWhenStartFails(t *testing.T) {
	var attempts atomic.Int32
	var stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_F13",
		Mode: "toggle",
	}, func() bool {
		n := attempts.Add(1)
		return n >= 2 // fail first attempt, succeed second
	}, func() {
		stops.Add(1)
	})
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}

	// First press fails onStart -> isActive rolls back to false
	l.processInputEvent(0, evKey, 183, 1)
	l.processInputEvent(0, evKey, 183, 0)
	if attempts.Load() != 1 || stops.Load() != 0 {
		t.Fatalf("expected 1 failed start and 0 stops, got attempts=%d stops=%d", attempts.Load(), stops.Load())
	}

	// Second press retries onStart (instead of treating as stop) and succeeds
	l.processInputEvent(0, evKey, 183, 1)
	l.processInputEvent(0, evKey, 183, 0)
	if attempts.Load() != 2 || stops.Load() != 0 {
		t.Fatalf("expected second press to retry start cleanly, got attempts=%d stops=%d", attempts.Load(), stops.Load())
	}

	// Third press + release stops normally
	l.processInputEvent(0, evKey, 183, 1)
	l.processInputEvent(0, evKey, 183, 0)
	if stops.Load() != 1 {
		t.Fatalf("expected 1 stop on next toggle, got %d", stops.Load())
	}
}

func TestStartupWithZeroDevicesWaitsForHotplug(t *testing.T) {
	dir := t.TempDir()
	r1, w1, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	t.Cleanup(func() { _ = w1.Close() })

	var starts, stops atomic.Int32
	l, err := NewEvdevListener(config.HotkeyConfig{
		Key:  "KEY_RIGHTALT",
		Mode: "push_to_talk",
	}, func() bool { starts.Add(1); return true }, func() { stops.Add(1) })
	if err != nil {
		t.Fatalf("NewEvdevListener failed: %v", err)
	}
	l.discoverDir = dir
	l.rescanInterval = 50 * time.Millisecond
	l.probeDevice = func(path string, target uint16) (*os.File, string, deviceIdentity, bool, error) {
		id, ok := statDeviceIdentity(path)
		if !ok {
			return nil, "", deviceIdentity{}, false, os.ErrNotExist
		}
		return r1, "Hotplugged Keyboard", id, true, nil
	}

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- l.Run()
	}()

	time.Sleep(80 * time.Millisecond)
	select {
	case err := <-runErrCh:
		t.Fatalf("expected Run to wait for hotplug instead of exiting early: %v", err)
	default:
	}

	_ = createFakeEventFile(t, filepath.Join(dir, "event1"))
	waitUntil(t, 2*time.Second, "hotplugged keyboard attached", func() bool {
		return activeDeviceCount(l) == 1
	})

	writeTestKeyEvent(t, w1, 100, 1)
	writeTestKeyEvent(t, w1, 100, 0)
	waitUntil(t, 2*time.Second, "hotplugged press/release", func() bool {
		return starts.Load() == 1 && stops.Load() == 1
	})

	l.Stop()
	select {
	case runErr := <-runErrCh:
		if runErr != nil {
			t.Fatalf("Run returned error: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Run to stop")
	}
}
