package app

import (
	"math"
	"testing"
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
}

func TestNormalizePeak(t *testing.T) {
	// Very quiet noise (<0.02) is untouched
	noise := []float32{0.01, -0.015}
	gotNoise := NormalizePeak(noise)
	if gotNoise[0] != 0.01 || gotNoise[1] != -0.015 {
		t.Fatalf("expected noise untouched, got %v", gotNoise)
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

	// Very soft speech (peak=0.05 -> gain capped at 6.0x -> peak=0.30)
	soft := []float32{0.05, -0.05}
	gotSoft := NormalizePeak(soft)
	if math.Abs(float64(gotSoft[0])-0.30) > 0.001 || math.Abs(float64(gotSoft[1])+0.30) > 0.001 {
		t.Fatalf("expected gain capped at 6.0x -> [0.30, -0.30], got %v", gotSoft)
	}
}

func TestNormalizeMeterLevel(t *testing.T) {
	if got := NormalizeMeterLevel(0.0); got != 0 {
		t.Fatalf("expected 0 for silence, got %v", got)
	}
	if got := NormalizeMeterLevel(0.005); got != 0 {
		t.Fatalf("expected 0 below noise gate, got %v", got)
	}
	mid := NormalizeMeterLevel(0.025) // ~ -32 dB -> (-32 + 44) / 24 = 0.50
	if math.Abs(mid-0.5) > 0.03 {
		t.Fatalf("expected ~0.5 mid level for 0.025 RMS, got %v", mid)
	}
	if got := NormalizeMeterLevel(0.12); got != 1.0 {
		t.Fatalf("expected clamped 1.0, got %v", got)
	}
}
