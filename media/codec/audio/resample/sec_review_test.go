package resample

import (
	"math"
	"testing"
)

// TestSecResampleOutputFramesNoOverflow verifies OutputFrames saturates at
// math.MaxInt instead of overflowing int64 to a negative/small number when
// callers check upsampled output size limits (e.g. 1 Hz -> 768 kHz with large n).
func TestSecResampleOutputFramesNoOverflow(t *testing.T) {
	r := New(1, 1, 768000)
	if r == nil {
		t.Fatal("New(1, 1, 768000) returned nil")
	}
	// (math.MaxInt/1000) * 768000 overflows int on both 32-bit and 64-bit.
	if got := r.OutputFrames(math.MaxInt / 1000); got != math.MaxInt {
		t.Fatalf("OutputFrames(math.MaxInt/1000) = %d, want math.MaxInt (overflowed!)", got)
	}
}

// TestSecResampleOutputFramesMaxInt verifies OutputFrames saturates at
// math.MaxInt instead of overflowing int64(n) + int64(r.half) + 1 to negative.
func TestSecResampleOutputFramesMaxInt(t *testing.T) {
	r := New(1, 44100, 48000)
	if r == nil {
		t.Fatal("New(1, 44100, 48000) returned nil")
	}
	if got := r.OutputFrames(math.MaxInt); got != math.MaxInt {
		t.Fatalf("OutputFrames(math.MaxInt) = %d, want math.MaxInt", got)
	}
}
