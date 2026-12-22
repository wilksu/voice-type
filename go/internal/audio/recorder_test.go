package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestPCMRingBufferWrapAndSnapshot(t *testing.T) {
	rb := newPCMRingBuffer(10) // 5 int16 samples (10 bytes)

	rb.Write([]byte{1, 0, 2, 0, 3, 0})
	if got := rb.SnapshotLast(4); !bytes.Equal(got, []byte{2, 0, 3, 0}) {
		t.Fatalf("expected last 4 bytes [2 0 3 0], got %v", got)
	}
	if got := rb.SnapshotLast(100); !bytes.Equal(got, []byte{1, 0, 2, 0, 3, 0}) {
		t.Fatalf("expected all 6 bytes, got %v", got)
	}

	// Write enough to wrap around
	rb.Write([]byte{4, 0, 5, 0, 6, 0, 7, 0})
	// Capacity 10 keeps [3,0, 4,0, 5,0, 6,0, 7,0]
	wantAll := []byte{3, 0, 4, 0, 5, 0, 6, 0, 7, 0}
	if got := rb.SnapshotLast(10); !bytes.Equal(got, wantAll) {
		t.Fatalf("wrap mismatch: got %v want %v", got, wantAll)
	}
	// Odd byte request is aligned down to 2-byte sample boundary
	if got := rb.SnapshotLast(5); !bytes.Equal(got, []byte{6, 0, 7, 0}) {
		t.Fatalf("expected 4 aligned bytes [6 0 7 0], got %v", got)
	}

	// Overwrite with slice larger than capacity
	rb.Write([]byte{10, 0, 11, 0, 12, 0, 13, 0, 14, 0, 15, 0})
	wantOversize := []byte{11, 0, 12, 0, 13, 0, 14, 0, 15, 0}
	if got := rb.SnapshotLast(10); !bytes.Equal(got, wantOversize) {
		t.Fatalf("oversize write mismatch: got %v want %v", got, wantOversize)
	}

	rb.Reset()
	if got := rb.SnapshotLast(10); got != nil {
		t.Fatalf("expected nil after reset, got %v", got)
	}
}

func TestBytesToAudioAndPreRollSizing(t *testing.T) {
	r := NewPipeWireRecorder(16000)
	if got := r.msToBytes(200); got != 6400 {
		t.Fatalf("expected 200ms @16kHz = 6400 bytes, got %d", got)
	}
	if got := clampPreRoll(-10); got != 0 {
		t.Fatalf("expected clampPreRoll(-10)=0, got %d", got)
	}
	if got := clampPreRoll(900); got != 500 {
		t.Fatalf("expected clampPreRoll(900)=500, got %d", got)
	}

	raw := make([]byte, 5) // 2 valid samples + 1 trailing odd byte
	pos := int16(16384)
	neg := int16(-16384)
	binary.LittleEndian.PutUint16(raw[0:2], uint16(pos))
	binary.LittleEndian.PutUint16(raw[2:4], uint16(neg))
	raw[4] = 0x7f

	rec := r.bytesToAudio(raw, 100*time.Millisecond)
	if rec == nil || len(rec.Samples) != 2 {
		t.Fatalf("expected 2 samples, got %+v", rec)
	}
	if rec.Samples[0] < 0.49 || rec.Samples[0] > 0.51 {
		t.Fatalf("unexpected sample[0]: %v", rec.Samples[0])
	}
	if rec.Samples[1] > -0.49 || rec.Samples[1] < -0.51 {
		t.Fatalf("unexpected sample[1]: %v", rec.Samples[1])
	}
}

func TestPCM16RMS(t *testing.T) {
	if got := pcm16RMS(nil); got != 0 {
		t.Fatalf("expected 0 for nil, got %v", got)
	}
	raw := make([]byte, 4)
	val := int16(16384) // ~0.5
	binary.LittleEndian.PutUint16(raw[0:2], uint16(val))
	binary.LittleEndian.PutUint16(raw[2:4], uint16(-val))
	got := pcm16RMS(raw)
	if got < 0.49 || got > 0.51 {
		t.Fatalf("expected ~0.5 RMS, got %v", got)
	}
}

func TestConsumeLevelCapturesIntervalPeak(t *testing.T) {
	r := NewPipeWireRecorder(16000)
	if lvl, ok := r.ConsumeLevel(); ok || lvl != 0 {
		t.Fatalf("expected (0, false) before chunks, got (%v, %v)", lvl, ok)
	}

	r.pcmChunks.Add(3)
	r.recordChunkRMS(0.002)
	r.recordChunkRMS(0.018)
	r.recordChunkRMS(0.003)

	lvl, ok := r.ConsumeLevel()
	if !ok || lvl < 0.017 || lvl > 0.019 {
		t.Fatalf("expected interval peak ~0.018, got (%v, %v)", lvl, ok)
	}
	// Next poll with no new chunks falls back to latest chunk (0.003)
	lvl2, ok2 := r.ConsumeLevel()
	if !ok2 || lvl2 < 0.0025 || lvl2 > 0.0035 {
		t.Fatalf("expected fallback to latest ~0.003, got (%v, %v)", lvl2, ok2)
	}
}

func TestStopStopsBackgroundSupervisorWhenDisabledMidCapture(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*PipeWireRecorder)
	}{
		{
			name:   "disable-preroll-mid-capture",
			mutate: func(r *PipeWireRecorder) { r.SetPreRollMs(0) },
		},
		{
			name:   "disable-service-mid-capture",
			mutate: func(r *PipeWireRecorder) { r.SetEnabled(false) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewPipeWireRecorder(16000)
			stopCh := make(chan struct{})
			doneCh := make(chan struct{})
			close(doneCh)

			r.mu.Lock()
			r.enabled = true
			r.preRollMs = 200
			r.capturing = true
			r.onDemand = false
			r.startedAt = time.Now()
			r.bgStopCh = stopCh
			r.bgDoneCh = doneCh
			r.buf = []byte{1, 0, 2, 0}
			r.mu.Unlock()

			tc.mutate(r)

			select {
			case <-stopCh:
				t.Fatalf("background supervisor stopped prematurely while capture was active")
			default:
			}

			rec := r.Stop()
			if rec == nil || len(rec.Samples) != 2 {
				t.Fatalf("expected recorded samples from Stop, got %+v", rec)
			}

			select {
			case <-stopCh:
			default:
				t.Fatalf("expected Stop to shut down background supervisor when disabled/preRoll=0")
			}

			r.mu.Lock()
			stillSet := r.bgStopCh != nil
			r.mu.Unlock()
			if stillSet {
				t.Fatalf("expected bgStopCh to be cleared after Stop")
			}
		})
	}
}
