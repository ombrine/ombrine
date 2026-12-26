package engine

import (
	"errors"
	"testing"

	"browser/media/codec/video/hw"
)

// TestHWVideoBudgetIntegrated verifies that media/codec/video/hw decoded
// video surfaces are charged against the engine's process-wide decoded
// image budget (procImageBytes / procImageBudget) and refunded on Release.
func TestHWVideoBudgetIntegrated(t *testing.T) {
	base := procImageBytes.Load()
	// One 128x128 8-bit I420 frame is 128*128 + 2*64*64 = 24576 bytes.
	const one = 128*128 + 2*64*64
	setBudget(t, &procImageBudget, base+2*one+1024)

	f1, err := hw.NewFrame(128, 128, 0)
	if err != nil {
		t.Fatalf("first frame: %v", err)
	}
	defer f1.Release()

	if got := procImageBytes.Load() - base; got != one {
		t.Fatalf("procImageBytes delta after f1 = %d, want %d", got, one)
	}

	f2, err := hw.NewFrame(128, 128, 0)
	if err != nil {
		t.Fatalf("second frame: %v", err)
	}
	if got := procImageBytes.Load() - base; got != 2*one {
		f2.Release()
		t.Fatalf("procImageBytes delta after f2 = %d, want %d", got, 2*one)
	}

	// Third frame exceeds procImageBudget and must fail with hw.ErrBudget.
	f3, err := hw.NewFrame(128, 128, 0)
	if !errors.Is(err, hw.ErrBudget) {
		if f3 != nil {
			f3.Release()
		}
		f2.Release()
		t.Fatalf("third frame err = %v, want hw.ErrBudget", err)
	}
	if got := procImageBytes.Load() - base; got != 2*one {
		f2.Release()
		t.Fatalf("procImageBytes delta after rejected f3 = %d, want %d", got, 2*one)
	}

	// Releasing f2 refunds the budget and allows f3 to succeed.
	f2.Release()
	if got := procImageBytes.Load() - base; got != one {
		t.Fatalf("procImageBytes delta after f2.Release = %d, want %d", got, one)
	}

	f3, err = hw.NewFrame(128, 128, 0)
	if err != nil {
		t.Fatalf("frame after release: %v", err)
	}
	f3.Release()
	f1.Release()
	if got := procImageBytes.Load(); got != base {
		t.Fatalf("procImageBytes after all releases = %d, want %d", got, base)
	}
}
