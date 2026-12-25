package canvas

import (
	"math"
	"testing"
)

// TestSecCanvasPutImageDataDirtyOverflowNoPanic verifies PutImageDataDirty does
// not overflow X+W or Y+H when dirtyW or dirtyH is near math.MaxInt, which
// otherwise bypasses clamping and panics with slice bounds out of range.
func TestSecCanvasPutImageDataDirtyOverflowNoPanic(t *testing.T) {
	c := NewContext2D(16, 16, nil, Options{})
	id, err := c.CreateImageData(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	// dirtyX=1, dirtyW=math.MaxInt, dx=-math.MaxInt -> X+W wraps to MinInt64
	// (bypassing id.Width clamp), then DX+X+W wraps back to +1 -> out-of-bounds
	// slice index on id.Data[so:so+n]!
	if err := c.PutImageDataDirty(id, -math.MaxInt, 0, 1, 0, math.MaxInt, 1); err != nil {
		t.Fatalf("PutImageDataDirty overflow error: %v", err)
	}
	// Also test negative dirtyW=math.MinInt (negation overflows int64!).
	if err := c.PutImageDataDirty(id, 0, 0, 1, 0, math.MinInt, 1); err != nil {
		t.Fatalf("PutImageDataDirty MinInt error: %v", err)
	}
}

// TestSecCanvasGetImageDataMinIntOverflowNoPanic verifies GetImageData handles
// math.MinInt sw/sh without overflowing negation (-math.MinInt == math.MinInt).
func TestSecCanvasGetImageDataMinIntOverflowNoPanic(t *testing.T) {
	c := NewContext2D(16, 16, nil, Options{})
	if _, err := c.GetImageData(0, 0, math.MinInt, 1); err == nil {
		t.Fatalf("GetImageData(0, 0, MinInt, 1) succeeded")
	}
}
