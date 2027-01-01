package app

import (
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"voice-type/internal/audio"
	"voice-type/internal/config"
	"voice-type/internal/hotkey"
	"voice-type/internal/injector"
	"voice-type/internal/notify"
)

func TestComputeRMS(t *testing.T) {
	if got := ComputeRMS(nil); got != 0 {
		t.Fatalf("expected 0, got %v", got)
	}
	silence := make([]float32, 800)
	if got := ComputeRMS(silence); got != 0 {
		t.Fatalf("expected 0 for silence, got %v", got)
	}
	loud := make([]float32, 800)
	for i := range loud {
		loud[i] = 0.5
	}
	if got := ComputeRMS(loud); got < 0.49 || got > 0.51 {
		t.Fatalf("expected ~0.5, got %v", got)
	}
}

func TestHasSpeech(t *testing.T) {
	sr := 16000
	noise := make([]float32, sr)
	for i := range noise {
		noise[i] = 0.004
	}
	if HasSpeech(noise, sr) {
		t.Fatalf("expected low background noise to be rejected")
	}

	speech := make([]float32, sr)
	for i := 0; i < sr/4; i++ {
		speech[i] = 0.04
	}
	if !HasSpeech(speech, sr) {
		t.Fatalf("expected real speech frames to be accepted")
	}

	// Quiet 0.5s speech inside a 3.0s hold (overall RMS < 0.007, but active frames >= 0.009)
	longQuiet := make([]float32, sr*3)
	for i := range longQuiet {
		longQuiet[i] = 0.001
	}
	for i := sr; i < sr+sr/2; i++ {
		longQuiet[i] = 0.014
	}
	if !HasSpeech(longQuiet, sr) {
		t.Fatalf("expected short quiet speech inside long hold to be accepted")
	}

	// Low-gain / far-field mic (e.g. PipeWire vol=0.50): noise floor ~0.0008,
	// speech frames 0.005-0.007 (never crossing old 0.009 cutoff) -> must be accepted.
	lowGain := make([]float32, sr*2)
	for i := range lowGain {
		lowGain[i] = 0.0008
	}
	for i := sr / 2; i < sr+sr/4; i++ {
		lowGain[i] = 0.0062
	}
	if ok, st := AnalyzeSpeech(lowGain, sr); !ok {
		t.Fatalf("expected low-gain speech above noise floor to be accepted, stats=%+v", st)
	}

	// Digital silence must be rejected
	digitalSilence := make([]float32, sr)
	if HasSpeech(digitalSilence, sr) {
		t.Fatalf("expected digital silence to be rejected")
	}
}

func TestNormalizePeak(t *testing.T) {
	// Digital silence / sub-floor noise (<0.004) is untouched
	noise := []float32{0.002, -0.003}
	gotNoise := NormalizePeak(noise)
	if gotNoise[0] != 0.002 || gotNoise[1] != -0.003 {
		t.Fatalf("expected sub-floor noise untouched, got %v", gotNoise)
	}

	// Normal loud speech (>=0.55) is untouched
	loud := []float32{0.6, -0.4}
	gotLoud := NormalizePeak(loud)
	if gotLoud[0] != 0.6 || gotLoud[1] != -0.4 {
		t.Fatalf("expected loud speech untouched, got %v", gotLoud)
	}

	// Moderate quiet speech (peak=0.25 -> 3x gain -> peak=0.75)
	quiet := []float32{0.25, -0.125}
	gotQuiet := NormalizePeak(quiet)
	if math.Abs(float64(gotQuiet[0])-0.75) > 0.001 || math.Abs(float64(gotQuiet[1])+0.375) > 0.001 {
		t.Fatalf("expected ~[0.75, -0.375], got %v", gotQuiet)
	}

	// Low-gain far-field speech (peak=0.015 -> gain capped at 12.0x -> peak=0.18)
	soft := []float32{0.015, -0.015}
	gotSoft := NormalizePeak(soft)
	if math.Abs(float64(gotSoft[0])-0.18) > 0.001 || math.Abs(float64(gotSoft[1])+0.18) > 0.001 {
		t.Fatalf("expected gain capped at 12.0x -> [0.18, -0.18], got %v", gotSoft)
	}
}

func TestAdaptiveMeter(t *testing.T) {
	m := NewAdaptiveMeter()
	if got := m.Level(0.0); got != 0 {
		t.Fatalf("expected 0 for silence, got %v", got)
	}
	if got := m.Level(0.0002); got != 0 {
		t.Fatalf("expected 0 for sub-floor silence, got %v", got)
	}

	// Low-gain / far-field mic: ambient 0.0008 stays flat, speech at 0.006 animates strongly
	for i := 0; i < 6; i++ {
		if got := m.Level(0.0008); got != 0 {
			t.Fatalf("expected 0 for ambient floor, got %v", got)
		}
	}
	var quietPeak float64
	for i := 0; i < 25; i++ {
		if lvl := m.Level(0.006); lvl > quietPeak {
			quietPeak = lvl
		}
	}
	if quietPeak < 0.55 {
		t.Fatalf("expected adaptive meter to animate strongly on far-field 0.006 RMS, got %.3f", quietPeak)
	}

	// Loud close-up mic: adapts upward without clipping low-mid speech to 1.0 immediately
	loudMeter := NewAdaptiveMeter()
	for i := 0; i < 5; i++ {
		_ = loudMeter.Level(0.002)
	}
	for i := 0; i < 10; i++ {
		_ = loudMeter.Level(0.10)
	}
	mid := loudMeter.Level(0.03)
	if mid <= 0.3 || mid >= 0.98 {
		t.Fatalf("expected mid-range response for 0.03 RMS on loud mic, got %.3f", mid)
	}

	// Steady fan hum at 0.004 settles to 0
	humMeter := NewAdaptiveMeter()
	for i := 0; i < 20; i++ {
		_ = humMeter.Level(0.004)
	}
	if got := humMeter.Level(0.004); got != 0 {
		t.Fatalf("expected steady 0.004 fan hum to settle to 0, got %.3f", got)
	}
}

func TestReloadAndStopAbortActiveRecordingAndWaitPipeline(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.DefaultConfig()
	cfg.Asr.Engine = "http-asr"
	cfg.Notify.Enabled = false
	cfg.Notify.Mode = "off"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	a := &VoiceTypeApp{
		cfgPath:  cfgPath,
		cfg:      cfg,
		recorder: audio.NewPipeWireRecorder(audio.SampleRate),
		injector: injector.NewWaylandTextInjector(cfg.Injector),
		notifier: notify.NewStatusNotifier(cfg.Notify),
		meter:    NewAdaptiveMeter(),
		reloadCh: make(chan struct{}, 1),
	}
	listener, err := hotkey.NewEvdevListener(cfg.Hotkey, nil, nil)
	if err != nil {
		t.Fatalf("NewEvdevListener: %v", err)
	}
	a.listener = listener

	meterStop := make(chan struct{})
	a.recording = true
	a.meterStop = meterStop
	a.maxDurTimer = time.AfterFunc(time.Hour, func() {})

	// Reload mid-recording must abort active capture, stop meter loop, and clear timer.
	cfg.Hotkey.Key = "KEY_F13"
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save updated config: %v", err)
	}
	a.Reload()

	if a.recording {
		t.Fatalf("expected Reload() to abort active recording")
	}
	select {
	case <-meterStop:
	default:
		t.Fatalf("expected meterStop channel closed on Reload() abort")
	}

	// waitPipeline blocks until in-flight ASR/inject job completes.
	var finished atomic.Bool
	a.pipelineWG.Add(1)
	go func() {
		defer a.pipelineWG.Done()
		time.Sleep(40 * time.Millisecond)
		finished.Store(true)
	}()
	a.Stop()
	a.waitPipeline(time.Second)
	if !finished.Load() {
		t.Fatalf("expected waitPipeline to wait for in-flight pipeline job before teardown")
	}
}
