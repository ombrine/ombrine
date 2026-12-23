package webaudio

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
)

// TestDecodeExtremeRatioAlloc: a 54-byte WAV declaring 1 Hz (fuzz
// crasher) decoded at 768 kHz preallocated the resampler's loose
// OutputFrames bound, 215 MB for 3.84M output samples.
func TestDecodeExtremeRatioAlloc(t *testing.T) {
	data := wav16(1, 1, []int16{0, 1000, -1000, 32767, -32768})
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	b, err := DecodeAudioData(data, 768000)
	runtime.ReadMemStats(&m1)
	if err != nil {
		t.Fatal(err)
	}
	if b.Length < 5*768000 {
		t.Fatalf("length %d", b.Length)
	}
	if d := m1.TotalAlloc - m0.TotalAlloc; d > 100<<20 {
		t.Fatalf("allocated %d MB for %d output frames", d>>20, b.Length)
	}
}

// TestDecodeFloatExtremes: ±MaxFloat32 samples in a float WAV overflowed
// to ±Inf in the resampler's filter (fuzz crasher); decoded samples stay
// finite.
func TestDecodeFloatExtremes(t *testing.T) {
	vals := []float32{math.MaxFloat32, -math.MaxFloat32, math.MaxFloat32, -math.MaxFloat32, 0, math.MaxFloat32}
	var b []byte
	le32 := func(v uint32) { b = binary.LittleEndian.AppendUint32(b, v) }
	le16 := func(v uint16) { b = binary.LittleEndian.AppendUint16(b, v) }
	b = append(b, "RIFF"...)
	le32(uint32(36 + 4*len(vals)))
	b = append(b, "WAVEfmt "...)
	le32(16)
	le16(3) // IEEE float
	le16(1)
	le32(8000)
	le32(8000 * 4)
	le16(4)
	le16(32)
	b = append(b, "data"...)
	le32(uint32(4 * len(vals)))
	for _, v := range vals {
		le32(math.Float32bits(v))
	}
	buf, err := DecodeAudioData(b, 48000)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range buf.Data[0] {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			t.Fatalf("sample %d = %v", i, v)
		}
	}
}
