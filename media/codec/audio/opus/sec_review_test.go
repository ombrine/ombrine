package opus

import (
	"math"
	"testing"
	"time"

	"browser/media/codec/audio"
)

// TestSecOpusEncoderNaNStateRecovery verifies that encoding a frame containing
// NaN or +Inf does not permanently poison the tonality analyzer or
// peakSignalEnergy for subsequent clean frames.
func TestSecOpusEncoderNaNStateRecovery(t *testing.T) {
	st, err := NewStreamEncoder(48000, 1, ApplicationAudio)
	if err != nil {
		t.Fatal(err)
	}
	st.SetComplexity(9)
	const n = 960
	bad := make([]float32, n)
	for i := range bad {
		bad[i] = float32(math.Inf(1))
	}
	var dst [1276]byte
	if _, err := st.Encode(bad, n, dst[:]); err != nil {
		t.Fatalf("encode Inf: %v", err)
	}
	bad[0] = float32(math.NaN())
	if _, err := st.Encode(bad, n, dst[:]); err != nil {
		t.Fatalf("encode NaN: %v", err)
	}
	// Now feed clean finite audio; peakSignalEnergy and analyzer inmem must recover.
	clean := make([]float32, n)
	for i := range clean {
		clean[i] = float32(0.25 * math.Sin(2*math.Pi*440*float64(i)/48000))
	}
	for i := 0; i < 4; i++ {
		if _, err := st.Encode(clean, n, dst[:]); err != nil {
			t.Fatalf("encode clean %d: %v", i, err)
		}
	}
	if math.IsInf(float64(st.peakSignalEnergy), 0) || math.IsNaN(float64(st.peakSignalEnergy)) {
		t.Fatalf("peakSignalEnergy permanently poisoned: %v", st.peakSignalEnergy)
	}
	for i, v := range st.analysis.inmem {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			t.Fatalf("analysis.inmem[%d] permanently poisoned: %v", i, v)
		}
	}
}

// TestSecOpusAudioEncoderHugeFrameDuration verifies EncoderConfig.Frames()
// cannot overflow int64 to produce a valid-looking frame size from an extreme
// FrameDuration.
func TestSecOpusAudioEncoderHugeFrameDuration(t *testing.T) {
	// Find a huge duration whose 64-bit multiplication wraps near 960*1e9.
	cfg := audio.EncoderConfig{
		SampleRate:    48000,
		Channels:      1,
		FrameDuration: 1000 * time.Hour,
	}
	var enc AudioEncoder
	if got := cfg.Frames(); got != 0 {
		t.Fatalf("Frames() for overflowing 1000h duration = %d, want 0", got)
	}
	if err := enc.Configure(cfg); err == nil {
		t.Fatalf("Configure accepted huge FrameDuration=%v", cfg.FrameDuration)
	}
	// Construct a duration that overflows int64(48000)*int64(d) into ~960*1e9.
	// math.MaxInt64 / 48000 ~= 192153584101141 ns (~53.4 hours).
	// Pick d such that uint64(48000)*uint64(d) mod 2^64 == 960*1e9.
	// 48000 = 2^7 * 3 * 5^3; 960*1e9 = 48000 * 20_000_000.
	// Adding 2^64 / gcd(2^64, 48000) = 2^57 ns to 20ms gives exact wrap!
	d := 20*time.Millisecond + time.Duration(1<<57)
	cfg.FrameDuration = d
	if err := enc.Configure(cfg); err == nil {
		t.Fatalf("Configure accepted huge overflowing FrameDuration=%v (Frames()=%d)", d, cfg.Frames())
	}
}
