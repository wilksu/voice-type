package audio

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"voice-type/internal/logger"
)

const (
	SampleRate        = 16000
	BYTES_PER_SAMPLE  = 2
	minRingBufferMs   = 250
	maxCaptureBytes   = 10 * 60 * SampleRate * BYTES_PER_SAMPLE
	maxRetainedBufCap = 512 * 1024
)

type RecordedAudio struct {
	Samples     []float32
	SampleRate  int
	DurationSec float64
	ElapsedSec  float64
}

type pcmRingBuffer struct {
	buf  []byte
	head int
	size int
}

func newPCMRingBuffer(capBytes int) *pcmRingBuffer {
	capBytes -= capBytes % BYTES_PER_SAMPLE
	if capBytes <= 0 {
		capBytes = BYTES_PER_SAMPLE
	}
	return &pcmRingBuffer{
		buf: make([]byte, capBytes),
	}
}

func (rb *pcmRingBuffer) Write(p []byte) {
	if len(p) == 0 || len(rb.buf) == 0 {
		return
	}
	capB := len(rb.buf)
	if len(p) >= capB {
		copy(rb.buf, p[len(p)-capB:])
		rb.head = 0
		rb.size = capB
		return
	}
	first := capB - rb.head
	if first >= len(p) {
		copy(rb.buf[rb.head:], p)
	} else {
		copy(rb.buf[rb.head:], p[:first])
		copy(rb.buf, p[first:])
	}
	rb.head = (rb.head + len(p)) % capB
	rb.size += len(p)
	if rb.size > capB {
		rb.size = capB
	}
}

func (rb *pcmRingBuffer) SnapshotLast(maxBytes int) []byte {
	if maxBytes <= 0 || rb.size == 0 || len(rb.buf) == 0 {
		return nil
	}
	n := maxBytes
	if n > rb.size {
		n = rb.size
	}
	n -= n % BYTES_PER_SAMPLE
	if n <= 0 {
		return nil
	}
	capB := len(rb.buf)
	start := (rb.head - n + capB) % capB
	out := make([]byte, n)
	if start+n <= capB {
		copy(out, rb.buf[start:start+n])
	} else {
		first := capB - start
		copy(out, rb.buf[start:])
		copy(out[first:], rb.buf[:n-first])
	}
	return out
}

func (rb *pcmRingBuffer) Reset() {
	rb.head = 0
	rb.size = 0
}

type PipeWireRecorder struct {
	sampleRate int
	opMu       sync.Mutex
	mu         sync.Mutex

	preRollMs   int
	enabled     bool
	capturing   bool
	onDemand    bool
	streamReady bool

	cmd        *exec.Cmd
	buf        []byte
	ring       *pcmRingBuffer
	startedAt  time.Time
	doneCh     chan struct{}
	stderrTail string

	bgStopCh      chan struct{}
	bgDoneCh      chan struct{}
	latestRMSBits atomic.Uint32
	peakRMSBits   atomic.Uint32
	pcmChunks     atomic.Uint64
}

func NewPipeWireRecorder(sampleRate int) *PipeWireRecorder {
	if sampleRate <= 0 {
		sampleRate = SampleRate
	}
	return &PipeWireRecorder{
		sampleRate: sampleRate,
		enabled:    true,
	}
}

func clampPreRoll(ms int) int {
	if ms < 0 {
		return 0
	}
	if ms > 500 {
		return 500
	}
	return ms
}

func (r *PipeWireRecorder) msToBytes(ms int) int {
	if ms <= 0 {
		return 0
	}
	b := (r.sampleRate * BYTES_PER_SAMPLE * ms) / 1000
	b -= b % BYTES_PER_SAMPLE
	return b
}

func (r *PipeWireRecorder) ensureRingLocked() {
	ringMs := r.preRollMs + 50
	if ringMs < minRingBufferMs {
		ringMs = minRingBufferMs
	}
	wantCap := r.msToBytes(ringMs)
	if r.ring == nil || len(r.ring.buf) != wantCap {
		r.ring = newPCMRingBuffer(wantCap)
	}
}

// SetPreRollMs configures the persistent pre-roll buffer in milliseconds (0 disables background mic stream).
func (r *PipeWireRecorder) SetPreRollMs(ms int) {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	ms = clampPreRoll(ms)
	r.mu.Lock()
	prev := r.preRollMs
	r.preRollMs = ms
	enabled := r.enabled
	capturing := r.capturing
	r.mu.Unlock()

	if prev == ms {
		return
	}
	if !capturing {
		r.reconcileSupervisor(enabled && ms > 0)
	}
}

// SetEnabled controls whether persistent background pre-roll is allowed to keep the microphone open.
func (r *PipeWireRecorder) SetEnabled(enabled bool) {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	r.enabled = enabled
	preRoll := r.preRollMs
	capturing := r.capturing
	r.mu.Unlock()

	if !capturing {
		r.reconcileSupervisor(enabled && preRoll > 0)
	}
}

// EnsureBackground starts or stops the persistent pre-roll stream according to current settings.
func (r *PipeWireRecorder) EnsureBackground() {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	want := r.enabled && r.preRollMs > 0
	r.mu.Unlock()
	r.reconcileSupervisor(want)
}

func (r *PipeWireRecorder) Close() {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.reconcileSupervisor(false)
	r.mu.Lock()
	cmd := r.cmd
	doneCh := r.doneCh
	r.cmd = nil
	r.doneCh = nil
	r.capturing = false
	r.onDemand = false
	r.streamReady = false
	r.mu.Unlock()
	if cmd != nil {
		r.stopCmd(cmd, doneCh)
	}
}

func (r *PipeWireRecorder) reconcileSupervisor(want bool) {
	r.mu.Lock()
	stopCh := r.bgStopCh
	doneCh := r.bgDoneCh
	if want {
		r.ensureRingLocked()
		if stopCh != nil {
			r.mu.Unlock()
			return
		}
		stopCh = make(chan struct{})
		doneCh = make(chan struct{})
		r.bgStopCh = stopCh
		r.bgDoneCh = doneCh
		r.mu.Unlock()
		go r.runSupervisor(stopCh, doneCh)
		return
	}
	if stopCh == nil {
		r.mu.Unlock()
		return
	}
	r.bgStopCh = nil
	r.bgDoneCh = nil
	r.mu.Unlock()

	close(stopCh)
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *PipeWireRecorder) spawnPipeWire() (*exec.Cmd, io.ReadCloser, io.ReadCloser, error) {
	if _, err := exec.LookPath("pw-record"); err != nil {
		return nil, nil, nil, fmt.Errorf("pw-record not found: %w", err)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdout.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, nil, nil, err
	}
	return cmd, stdout, stderr, nil
}

func (r *PipeWireRecorder) runSupervisor(stopCh <-chan struct{}, doneCh chan struct{}) {
	defer close(doneCh)
	backoff := 200 * time.Millisecond

	for {
		select {
		case <-stopCh:
			return
		default:
		}

		started := time.Now()
		cmd, stdout, stderr, err := r.spawnPipeWire()
		if err != nil {
			logger.Warnf("Pre-roll pw-record start failed (%v); retrying in %v", err, backoff)
			select {
			case <-stopCh:
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
			continue
		}

		streamDone := make(chan struct{})
		r.mu.Lock()
		r.ensureRingLocked()
		r.ring.Reset()
		r.cmd = cmd
		r.doneCh = streamDone
		r.stderrTail = ""
		r.streamReady = true
		r.mu.Unlock()

		go r.readStderr(stderr)
		go r.readLoop(stdout, streamDone)

		waitCh := make(chan error, 1)
		go func() {
			<-streamDone
			waitCh <- cmd.Wait()
		}()

		var waitErr error
		select {
		case <-stopCh:
			if cmd.Process != nil {
				_ = cmd.Process.Signal(syscall.SIGINT)
				select {
				case waitErr = <-waitCh:
				case <-time.After(1500 * time.Millisecond):
					_ = cmd.Process.Kill()
					waitErr = <-waitCh
				}
			}
			r.mu.Lock()
			if r.cmd == cmd {
				r.cmd = nil
				r.doneCh = nil
				r.streamReady = false
				if r.ring != nil {
					r.ring.Reset()
				}
			}
			r.mu.Unlock()
			_ = waitErr
			return
		case waitErr = <-waitCh:
		}

		r.mu.Lock()
		if r.cmd == cmd {
			r.cmd = nil
			r.doneCh = nil
			r.streamReady = false
			if r.ring != nil {
				r.ring.Reset()
			}
		}
		stderrTail := r.stderrTail
		r.mu.Unlock()

		if time.Since(started) > 3*time.Second {
			backoff = 200 * time.Millisecond
		}
		logger.Warnf("Pre-roll pw-record exited unexpectedly (err=%v, stderr=%q); restarting in %v", waitErr, stderrTail, backoff)
		select {
		case <-stopCh:
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 5*time.Second {
			backoff = 5 * time.Second
		}
	}
}

func (r *PipeWireRecorder) Start() error {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	if r.capturing {
		r.mu.Unlock()
		return nil
	}
	if r.preRollMs > 0 && r.enabled && r.streamReady && r.cmd != nil {
		var pre []byte
		if r.ring != nil {
			pre = r.ring.SnapshotLast(r.msToBytes(r.preRollMs))
			r.ring.Reset()
		}
		r.buf = append(r.buf[:0], pre...)
		r.capturing = true
		r.onDemand = false
		r.startedAt = time.Now()
		r.pcmChunks.Store(0)
		if len(pre) > 0 {
			tail := pre
			if len(tail) > 1600 {
				tail = tail[len(tail)-1600:]
			}
			rmsBits := math.Float32bits(pcm16RMS(tail))
			r.latestRMSBits.Store(rmsBits)
			r.peakRMSBits.Store(rmsBits)
		} else {
			r.latestRMSBits.Store(0)
			r.peakRMSBits.Store(0)
		}
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()

	cmd, stdout, stderr, err := r.spawnPipeWire()
	if err != nil {
		return err
	}

	doneCh := make(chan struct{})
	r.mu.Lock()
	r.cmd = cmd
	r.buf = r.buf[:0]
	r.stderrTail = ""
	r.startedAt = time.Now()
	r.doneCh = doneCh
	r.capturing = true
	r.onDemand = true
	r.streamReady = false
	r.pcmChunks.Store(0)
	r.latestRMSBits.Store(0)
	r.peakRMSBits.Store(0)
	r.mu.Unlock()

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

func pcm16RMS(raw []byte) float32 {
	usable := len(raw) - (len(raw) % BYTES_PER_SAMPLE)
	if usable <= 0 {
		return 0
	}
	var sum float64
	for i := 0; i < usable; i += BYTES_PER_SAMPLE {
		s := int16(binary.LittleEndian.Uint16(raw[i : i+2]))
		v := float64(s) / 32768.0
		sum += v * v
	}
	return float32(math.Sqrt(sum / float64(usable/BYTES_PER_SAMPLE)))
}

func (r *PipeWireRecorder) recordChunkRMS(rms float32) {
	bits := math.Float32bits(rms)
	r.latestRMSBits.Store(bits)
	for {
		oldBits := r.peakRMSBits.Load()
		if math.Float32frombits(oldBits) >= rms {
			return
		}
		if r.peakRMSBits.CompareAndSwap(oldBits, bits) {
			return
		}
	}
}

// CurrentLevel returns the latest normalized PCM RMS [0.0, 1.0] and whether any
// new PCM frames have arrived during the current capture session.
func (r *PipeWireRecorder) CurrentLevel() (float32, bool) {
	return math.Float32frombits(r.latestRMSBits.Load()), r.pcmChunks.Load() > 0
}

// ConsumeLevel returns the peak PCM RMS observed since the previous ConsumeLevel
// call (falling back to the latest chunk RMS if no new chunk arrived) so HUD
// polling never misses brief speech peaks between ticks.
func (r *PipeWireRecorder) ConsumeLevel() (float32, bool) {
	hasSamples := r.pcmChunks.Load() > 0
	peak := math.Float32frombits(r.peakRMSBits.Swap(0))
	if peak == 0 && hasSamples {
		peak = math.Float32frombits(r.latestRMSBits.Load())
	}
	return peak, hasSamples
}

func (r *PipeWireRecorder) readLoop(stdout io.ReadCloser, doneCh chan struct{}) {
	defer close(doneCh)
	tmp := make([]byte, 1600) // 50ms of 16kHz s16 mono
	for {
		n, err := stdout.Read(tmp)
		if n > 0 {
			r.mu.Lock()
			capturing := r.capturing
			if capturing {
				if rem := maxCaptureBytes - len(r.buf); rem > 0 {
					chunk := tmp[:n]
					if len(chunk) > rem {
						chunk = chunk[:rem]
					}
					r.buf = append(r.buf, chunk...)
				}
			} else if r.ring != nil {
				r.ring.Write(tmp[:n])
			}
			r.mu.Unlock()
			if capturing {
				r.recordChunkRMS(pcm16RMS(tmp[:n]))
				r.pcmChunks.Add(1)
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *PipeWireRecorder) bytesToAudio(raw []byte, elapsed time.Duration) *RecordedAudio {
	usable := len(raw) - (len(raw) % BYTES_PER_SAMPLE)
	if usable <= 0 {
		return nil
	}
	count := usable / BYTES_PER_SAMPLE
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

func (r *PipeWireRecorder) stopCmd(cmd *exec.Cmd, doneCh chan struct{}) error {
	var waitErr error
	if cmd != nil && cmd.Process != nil {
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
	return waitErr
}

func (r *PipeWireRecorder) Stop() *RecordedAudio {
	r.opMu.Lock()
	defer r.opMu.Unlock()

	r.mu.Lock()
	if !r.capturing {
		r.mu.Unlock()
		return nil
	}
	onDemand := r.onDemand
	cmd := r.cmd
	doneCh := r.doneCh
	startedAt := r.startedAt
	r.mu.Unlock()

	// Drain trailing PipeWire buffer (~80ms) so the last syllable isn't clipped
	time.Sleep(80 * time.Millisecond)

	var waitErr error
	if onDemand {
		r.mu.Lock()
		if r.cmd == cmd {
			r.cmd = nil
			r.doneCh = nil
			r.streamReady = false
		}
		r.mu.Unlock()
		waitErr = r.stopCmd(cmd, doneCh)
	}

	r.mu.Lock()
	r.capturing = false
	r.onDemand = false
	raw := make([]byte, len(r.buf))
	copy(raw, r.buf)
	if cap(r.buf) > maxRetainedBufCap {
		r.buf = nil
	} else {
		r.buf = r.buf[:0]
	}
	stderrTail := r.stderrTail
	preRollMs := r.preRollMs
	enabled := r.enabled
	r.mu.Unlock()

	if onDemand && preRollMs > 0 && enabled {
		r.reconcileSupervisor(true)
	} else if !onDemand && (!enabled || preRollMs == 0) {
		r.reconcileSupervisor(false)
	}

	elapsed := time.Since(startedAt)
	if len(raw) < 2 {
		logger.Warnf("pw-record produced 0 samples (elapsed=%.2fs, wait_err=%v, stderr=%q)", elapsed.Seconds(), waitErr, stderrTail)
	}
	return r.bytesToAudio(raw, elapsed)
}
