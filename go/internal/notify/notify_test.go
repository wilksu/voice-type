package notify

import (
	"errors"
	"io"
	"os/exec"
	"testing"
	"time"
)

type failingWriteCloser struct{}

func (failingWriteCloser) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (failingWriteCloser) Close() error              { return nil }

func TestHudClientNeverSpawnsOnLevelTicksAndDisablesAfterRepeatedCrashes(t *testing.T) {
	spawns := 0
	h := &hudClient{
		cooldown: 25 * time.Millisecond,
		stdin:    failingWriteCloser{},
		spawnFn: func() (*exec.Cmd, io.WriteCloser) {
			spawns++
			return nil, failingWriteCloser{}
		},
	}

	// 1. High-frequency 40ms level ticks must tear down broken stdin without spawning processes.
	for i := 0; i < 20; i++ {
		h.setLevel(0.5)
	}
	if spawns != 0 {
		t.Fatalf("expected 0 restarts from setLevel ticks, got %d", spawns)
	}

	// 2. First show() attempts 1 restart; immediate calls within cooldown do not respawn.
	if h.show("listening", "...") {
		t.Fatalf("expected show() to return false when restarted pipe also fails")
	}
	if spawns != 1 {
		t.Fatalf("expected 1 restart on first show(), got %d", spawns)
	}
	if h.show("listening", "...") {
		t.Fatalf("expected show() during cooldown to return false")
	}
	if spawns != 1 {
		t.Fatalf("expected cooldown to block immediate second restart, got %d", spawns)
	}

	// 3. Subsequent failures past cooldown trip hudMaxFailures and permanently disable HUD.
	for i := 0; i < hudMaxFailures+2; i++ {
		time.Sleep(30 * time.Millisecond)
		_ = h.show("listening", "...")
	}
	if !h.permanentlyDead {
		t.Fatalf("expected HUD to mark permanentlyDead after %d crashes (failures=%d)", hudMaxFailures, h.failures)
	}
	spawnsAtDisable := spawns
	time.Sleep(30 * time.Millisecond)
	if h.show("listening", "...") || spawns != spawnsAtDisable {
		t.Fatalf("expected permanentlyDead HUD to stop spawning (spawns=%d->%d)", spawnsAtDisable, spawns)
	}
}
