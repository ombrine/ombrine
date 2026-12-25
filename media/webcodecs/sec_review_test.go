package webcodecs

import (
	"runtime"
	"sync"
	"testing"
)

// TestSecWebCodecsAudioEncoderUpsamplePrecheck verifies AudioEncoder.Encode
// checks the 60s buffered-audio limit BEFORE converting and upsampling PCM,
// avoiding multi-GB transient allocations on low-rate inputs.
func TestSecWebCodecsAudioEncoderUpsamplePrecheck(t *testing.T) {
	ac, _ := ParseAudioCodec("opus")
	var enc AudioEncoder
	err := enc.Configure(AudioEncoderConfig{
		Codec:      ac,
		SampleRate: 3000, // 16x upsampling to 48000 Hz
		Channels:   1,
	})
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	defer enc.Close()

	// 250,000 frames at 3000 Hz = 83.3s > 60s limit, upsampled to 4,000,000
	// float32 samples (16 MB). With a malicious 10M-frame input it would be
	// 640 MB. Check that Encode rejects it cleanly AND check with a mock
	// oversized frame count? No: construct a real 250,000-frame U8 Audio (250 KB)
	// and verify that it fails without allocating a 16 MB float32 slice.
	a, err := NewAudio(U8, 3000, 250000, 1, make([]byte, 250000))
	if err != nil {
		t.Fatalf("NewAudio: %v", err)
	}
	// Measure bytes allocated during Encode: pre-check should reject with ~0
	// bytes allocated, whereas post-check allocates Float32 (1 MB) + resampled
	// (16 MB) = 17 MB!
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	if _, err := enc.Encode(a, 0); err == nil {
		t.Fatalf("Encode accepted 83s of audio (> 60s limit)")
	}
	runtime.ReadMemStats(&m1)
	if delta := m1.TotalAlloc - m0.TotalAlloc; delta > 1<<20 {
		t.Fatalf("Encode allocated %d bytes before rejecting >60s audio (upsampled before limit check)", delta)
	}
}

// TestSecWebCodecsAudioEncoderDescriptionRace verifies Description is safe
// against concurrent Configure (or attached to EncodedAudio on the worker).
func TestSecWebCodecsAudioEncoderDescriptionRace(t *testing.T) {
	ac, _ := ParseAudioCodec("opus")
	var enc AudioEncoder
	cfg := AudioEncoderConfig{Codec: ac, SampleRate: 48000, Channels: 1}
	if err := enc.Configure(cfg); err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = enc.Configure(cfg)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			_ = enc.Description()
		}
	}()
	wg.Wait()
}

// TestSecWebCodecsAudioCopySizeRejectsNegative verifies CopySize rejects
// negative Plane and FrameOffset values (which can happen via uint32->int
// truncation on 32-bit platforms or direct callers).
func TestSecWebCodecsAudioCopySizeRejectsNegative(t *testing.T) {
	a, err := NewAudio(F32, 48000, 128, 2, make([]byte, 128*2*4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CopySize(AudioCopyOptions{Plane: -1, FrameCount: -1}); err == nil {
		t.Fatalf("CopySize accepted Plane=-1")
	}
	if _, err := a.CopySize(AudioCopyOptions{FrameOffset: -1, FrameCount: -1}); err == nil {
		t.Fatalf("CopySize accepted FrameOffset=-1")
	}
}

// TestSecWebCodecsFrameNegativeLayoutRejected verifies AllocationSize /
// NewFrameFromBuffer reject negative plane offsets.
func TestSecWebCodecsFrameNegativeLayoutRejected(t *testing.T) {
	_, err := AllocationSize(Rect{0, 0, 16, 16}, RGBA, []PlaneLayout{{Offset: -64, Stride: 64}})
	if err == nil {
		t.Fatalf("AllocationSize accepted negative plane Offset=-64")
	}
}
