package audio

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"voice-type/internal/logger"
)

const (
	SampleRate       = 16000
	BYTES_PER_SAMPLE = 2
)

type RecordedAudio struct {
	Samples     []float32
	SampleRate  int
	DurationSec float64
	ElapsedSec  float64
}

type PipeWireRecorder struct {
	sampleRate int
	opMu       sync.Mutex
	mu         sync.Mutex
	cmd        *exec.Cmd
	buf        []byte
	startedAt  time.Time
	doneCh     chan struct{}
	stderrTail string
}

func NewPipeWireRecorder(sampleRate int) *PipeWireRecorder {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	return &PipeWireRecorder{sampleRate: sampleRate}
}

func (r *PipeWireRecorder) Start() error {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.cmd != nil {
		return nil
	}
	if _, err := exec.LookPath("pw-record"); err != nil {
		return fmt.Errorf("pw-record not found: %w", err)
	}

	cmd := exec.Command(
		"pw-record",
		fmt.Sprintf("--rate=%d", r.sampleRate),
		"--channels=1",
		"--format=s16",
		"--latency=20ms",
		"--raw",
		"-",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	r.cmd = cmd
	r.buf = r.buf[:0]
	r.stderrTail = ""
	r.startedAt = time.Now()
	doneCh := make(chan struct{})
	r.doneCh = doneCh

	go r.readStderr(stderr)
	go r.readLoop(stdout, doneCh)
	return nil
}

func (r *PipeWireRecorder) readStderr(stderr io.ReadCloser) {
	scanner := bufio.NewScanner(stderr)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		r.mu.Lock()
		r.stderrTail = line
		r.mu.Unlock()
		logger.Warnf("pw-record: %s", line)
	}
}

func (r *PipeWireRecorder) readLoop(stdout io.ReadCloser, doneCh chan struct{}) {
	defer close(doneCh)
	tmp := make([]byte, 1600) // 50ms of 16kHz s16 mono
	for {
		n, err := stdout.Read(tmp)
		if n > 0 {
			r.mu.Lock()
			r.buf = append(r.buf, tmp[:n]...)
			r.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (r *PipeWireRecorder) bytesToAudio(raw []byte, elapsed time.Duration) *RecordedAudio {
	usable := len(raw) - (len(raw) % 2)
	if usable <= 0 {
		return nil
	}
	count := usable / 2
	samples := make([]float32, count)
	for i := 0; i < count; i++ {
		s := int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
		samples[i] = float32(s) / 32768.0
	}
	dur := float64(count) / float64(r.sampleRate)
	if dur <= 0 {
		dur = elapsed.Seconds()
	}
	return &RecordedAudio{
		Samples:     samples,
		SampleRate:  r.sampleRate,
		DurationSec: dur,
		ElapsedSec:  elapsed.Seconds(),
	}
}

func (r *PipeWireRecorder) Snapshot() *RecordedAudio {
	r.mu.Lock()
	if len(r.buf) < 2 {
		r.mu.Unlock()
		return nil
	}
	raw := make([]byte, len(r.buf))
	copy(raw, r.buf)
	elapsed := time.Since(r.startedAt)
	r.mu.Unlock()

	return r.bytesToAudio(raw, elapsed)
}

// SnapshotFrom returns float32 samples starting from sampleOffset, along with total sample count.
func (r *PipeWireRecorder) SnapshotFrom(sampleOffset int) ([]float32, int) {
	r.mu.Lock()
	totalSamples := len(r.buf) / BYTES_PER_SAMPLE
	if sampleOffset < 0 {
		sampleOffset = 0
	}
	if sampleOffset >= totalSamples {
		r.mu.Unlock()
		return nil, totalSamples
	}
	startByte := sampleOffset * BYTES_PER_SAMPLE
	endByte := totalSamples * BYTES_PER_SAMPLE
	raw := make([]byte, endByte-startByte)
	copy(raw, r.buf[startByte:endByte])
	r.mu.Unlock()

	count := len(raw) / BYTES_PER_SAMPLE
	samples := make([]float32, count)
	for i := 0; i < count; i++ {
		s := int16(binary.LittleEndian.Uint16(raw[i*2 : i*2+2]))
		samples[i] = float32(s) / 32768.0
	}
	return samples, totalSamples
}

func (r *PipeWireRecorder) Stop() *RecordedAudio {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	cmd := r.cmd
	doneCh := r.doneCh
	startedAt := r.startedAt
	r.cmd = nil
	r.doneCh = nil
	r.mu.Unlock()

	if cmd == nil {
		return nil
	}

	var waitErr error
	if cmd.Process != nil {
		// Drain trailing PipeWire buffer (~80ms) so the last syllable isn't clipped
		time.Sleep(80 * time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGINT)
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		select {
		case waitErr = <-waitDone:
		case <-time.After(1500 * time.Millisecond):
			_ = cmd.Process.Kill()
			waitErr = <-waitDone
		}
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(time.Second):
		}
	}

	r.mu.Lock()
	raw := make([]byte, len(r.buf))
	copy(raw, r.buf)
	r.buf = r.buf[:0]
	stderrTail := r.stderrTail
	r.mu.Unlock()

	elapsed := time.Since(startedAt)
	if len(raw) < 2 {
		logger.Warnf("pw-record produced 0 samples (elapsed=%.2fs, wait_err=%v, stderr=%q)", elapsed.Seconds(), waitErr, stderrTail)
	}
	return r.bytesToAudio(raw, elapsed)
}
