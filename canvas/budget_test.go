package canvas

import (
	"runtime"
	"sync/atomic"
	"testing"

	"browser/gfx/filter"
)

func TestTempBudgetFilterAndShadow(t *testing.T) {
	c := newCtx(100, 100)
	var live atomic.Int64
	var limit int64 = 5000
	var maxReq int64
	c.SetTempBudget(func(px int64) (func(), bool) {
		if px > maxReq {
			maxReq = px
		}
		if live.Load()+px > limit {
			return nil, false
		}
		live.Add(px)
		return func() { live.Add(-px) }, true
	})

	// Full-canvas grayscale needs 20,000 px > 5,000 -> skipped cleanly.
	c.SetFilter("grayscale(100%)")
	c.SetFillStyleString("#0f0")
	c.FillRect(0, 0, 100, 100)
	if p := px(c, 50, 50); p[3] != 0 {
		t.Errorf("over-budget filter drew pixel %v", p)
	}
	if live.Load() != 0 {
		t.Errorf("leaked temp charge after rejected filter: %d", live.Load())
	}

	// Small rect fits and releases its charge on return.
	c.FillRect(5, 5, 10, 10)
	if p := px(c, 10, 10); p[3] != 255 || p[0] != p[1] {
		t.Errorf("in-budget filter pixel = %v", p)
	}
	if live.Load() != 0 {
		t.Errorf("leaked temp charge after filter: %d", live.Load())
	}

	// Full-canvas shadow needs > 5,000 px -> skipped cleanly.
	c.ClearRect(0, 0, 100, 100)
	c.SetFilter("none")
	c.SetShadowColor("#f00")
	c.SetShadowOffsetX(10)
	c.SetShadowBlur(4)
	c.SetFillStyleString("#00f")
	c.FillRect(0, 0, 100, 100)
	if p := px(c, 50, 50); p[3] != 0 {
		t.Errorf("over-budget shadow drew pixel %v", p)
	}
	if live.Load() != 0 {
		t.Errorf("leaked temp charge after rejected shadow: %d", live.Load())
	}

	// Small shadow rect fits and releases its charge.
	c.SetShadowBlur(2)
	c.FillRect(10, 10, 10, 10)
	if p := px(c, 15, 15); p[2] != 255 {
		t.Errorf("in-budget shadow shape pixel = %v", p)
	}
	if p := px(c, 25, 15); p[0] == 0 {
		t.Errorf("in-budget shadow pixel = %v", p)
	}
	if live.Load() != 0 {
		t.Errorf("leaked temp charge after shadow: %d", live.Load())
	}

	// Self-drawImage snapshot exceeds 5,000 px -> skipped cleanly.
	c.SetShadowColor("transparent")
	if err := c.DrawImageAt(c.Bitmap(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if live.Load() != 0 {
		t.Errorf("leaked temp charge after self-drawImage: %d", live.Load())
	}
}

// TestFilterLayerChargedKeepsOffCanvasContent: the filter layer of a
// small canvas still covers the filter's reach beyond the canvas (content
// drawn outside blurs into it, so a fill larger than the canvas stays
// opaque at its corners), its size is what the budget is asked for, and
// the charge is returned after the draw.
func TestFilterLayerChargedKeepsOffCanvasContent(t *testing.T) {
	c := newCtx(20, 20)
	var req, live int64
	c.SetTempBudget(func(px int64) (func(), bool) {
		req = px
		live += px
		return func() { live -= px }, true
	})
	c.SetFilter("blur(4px)")
	c.SetFillStyleString("#0f0")
	c.FillRect(-500, -500, 1000, 1000)
	if p := px(c, 0, 0); p[3] < 250 || p[1] < 250 {
		t.Errorf("corner after a blurred fill larger than the canvas = %v, want opaque green", p)
	}
	m := int64(filterMargin(c.st.filters))
	if layer := (20 + 2*m) * (20 + 2*m); req < layer {
		t.Errorf("filter temp request = %d px, want at least the %d px layer", req, layer)
	}
	if live != 0 {
		t.Errorf("leaked temp charge: %d", live)
	}
}

func TestFilterOverMaxPixelsNoAllocation(t *testing.T) {
	old := filter.MaxPixels
	filter.MaxPixels = 500 * 500
	defer func() { filter.MaxPixels = old }()

	c := newCtx(1000, 1000) // 1M px > filter.MaxPixels (250k px)
	c.SetFilter("blur(4px)")
	c.SetFillStyleString("#0f0")

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range 10 {
		c.FillRect(0, 0, 1000, 1000)
	}
	runtime.ReadMemStats(&after)

	if delta := after.TotalAlloc - before.TotalAlloc; delta > 4<<20 {
		t.Errorf("over-MaxPixels filter allocated %d MiB, want < 4 MiB", delta>>20)
	}
	if p := px(c, 500, 500); p[3] != 0 {
		t.Errorf("over-MaxPixels filter drew pixel %v", p)
	}
}
