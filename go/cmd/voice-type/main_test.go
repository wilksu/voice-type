package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func buildTestWAV(extraChunkID string, extraData []byte, sampleRate uint32, pcm []int16) []byte {
	var body bytes.Buffer
	body.WriteString("WAVE")

	// fmt chunk (16 bytes)
	body.WriteString("fmt ")
	_ = binary.Write(&body, binary.LittleEndian, uint32(16))
	_ = binary.Write(&body, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&body, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(&body, binary.LittleEndian, sampleRate)
	_ = binary.Write(&body, binary.LittleEndian, sampleRate*2)
	_ = binary.Write(&body, binary.LittleEndian, uint16(2))
	_ = binary.Write(&body, binary.LittleEndian, uint16(16))

	if extraChunkID != "" {
		body.WriteString(extraChunkID)
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(extraData)))
		body.Write(extraData)
		if len(extraData)%2 == 1 {
			body.WriteByte(0)
		}
	}

	// data chunk
	body.WriteString("data")
	_ = binary.Write(&body, binary.LittleEndian, uint32(len(pcm)*2))
	for _, s := range pcm {
		_ = binary.Write(&body, binary.LittleEndian, s)
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestParseWAVStandardAndExtraChunks(t *testing.T) {
	pcm := []int16{16384, -16384, 8192}

	// Standard 44-byte header WAV
	std := buildTestWAV("", nil, 16000, pcm)
	samples, rate, err := parseWAV(std)
	if err != nil {
		t.Fatalf("parseWAV standard failed: %v", err)
	}
	if rate != 16000 || len(samples) != 3 {
		t.Fatalf("unexpected rate=%d len=%d", rate, len(samples))
	}
	if math.Abs(float64(samples[0])-0.5) > 0.001 || math.Abs(float64(samples[1])+0.5) > 0.001 {
		t.Fatalf("unexpected samples: %v", samples)
	}

	// WAV with odd-length LIST metadata chunk before data
	withMeta := buildTestWAV("LIST", []byte("abcde"), 16000, pcm)
	samples2, rate2, err := parseWAV(withMeta)
	if err != nil {
		t.Fatalf("parseWAV with LIST chunk failed: %v", err)
	}
	if rate2 != 16000 || len(samples2) != 3 {
		t.Fatalf("unexpected rate2=%d len2=%d", rate2, len(samples2))
	}
	if math.Abs(float64(samples2[2])-0.25) > 0.001 {
		t.Fatalf("unexpected sample[2]: %v", samples2[2])
	}
}
