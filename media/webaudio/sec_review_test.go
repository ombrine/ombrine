package webaudio

import (
	"testing"
)

// TestSecWebAudioOfflineStartRenderingAfterClose verifies that
// OfflineAudioContext.StartRendering rejects starting a render after Close().
func TestSecWebAudioOfflineStartRenderingAfterClose(t *testing.T) {
	ctx, err := NewOfflineContext(1, 1024, 48000, nil)
	if err != nil {
		t.Fatalf("NewOfflineContext: %v", err)
	}
	ctx.Close()
	done := make(chan struct{})
	err = ctx.StartRendering(func(*Buffer, error) {
		close(done)
	})
	if err == nil {
		<-done
		t.Fatalf("StartRendering succeeded on a closed OfflineAudioContext")
	}
}

// TestSecWebAudioParamCurveBytesTracking verifies Param.CurveBytes tracks
// scheduled curve bytes accurately across schedule, cancel, cancelAndHold,
// and render-time pruning.
func TestSecWebAudioParamCurveBytesTracking(t *testing.T) {
	ctx, err := NewOfflineContext(1, 1024, 48000, nil)
	if err != nil {
		t.Fatalf("NewOfflineContext: %v", err)
	}
	defer ctx.Close()

	p := newParam(ctx, "gain", 1, -1e9, 1e9, ARate)
	curve := make([]float32, 100) // 400 bytes
	if err := p.SetValueCurveAtTime(curve, 0, 0.5); err != nil {
		t.Fatalf("SetValueCurveAtTime 1: %v", err)
	}
	if err := p.SetValueCurveAtTime(curve, 1.0, 0.5); err != nil {
		t.Fatalf("SetValueCurveAtTime 2: %v", err)
	}
	if got := p.CurveBytes(); got != 800 {
		t.Fatalf("CurveBytes after 2 curves = %d, want 800", got)
	}
	// CancelAndHold at t=0.25 truncates the first curve (kept) and drops the second.
	if err := p.CancelAndHoldAtTime(0.25); err != nil {
		t.Fatalf("CancelAndHoldAtTime: %v", err)
	}
	if got := p.CurveBytes(); got != 400 {
		t.Fatalf("CurveBytes after CancelAndHoldAtTime(0.25) = %d, want 400", got)
	}
	// Schedule a plain step after the first curve and prune past it.
	if err := p.SetValueAtTime(0.5, 0.6); err != nil {
		t.Fatalf("SetValueAtTime: %v", err)
	}
	p.prune(1.0)
	if got := p.CurveBytes(); got != 0 {
		t.Fatalf("CurveBytes after prune(1.0) = %d, want 0", got)
	}
	// Schedule and cancel with CancelScheduledValues.
	if err := p.SetValueCurveAtTime(curve, 2.0, 0.5); err != nil {
		t.Fatalf("SetValueCurveAtTime 3: %v", err)
	}
	if err := p.CancelScheduledValues(1.5); err != nil {
		t.Fatalf("CancelScheduledValues: %v", err)
	}
	if got := p.CurveBytes(); got != 0 {
		t.Fatalf("CurveBytes after CancelScheduledValues = %d, want 0", got)
	}
}
