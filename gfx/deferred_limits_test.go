package gfx

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"browser/internal/geom"
)

// paintBoth paints fn directly and in deferred mode and returns both images.
func paintBoth(w, h int, fn func(c *Canvas)) (direct, deferred *image.RGBA) {
	direct = image.NewRGBA(image.Rect(0, 0, w, h))
	deferred = image.NewRGBA(image.Rect(0, 0, w, h))
	fn(NewCanvas(direct))
	c := NewCanvas(deferred)
	c.BeginParallel(4)
	fn(c)
	c.Flush()
	return direct, deferred
}

// The recording limit (maxRecordedOps) reached at a state operation must
// not lose or duplicate that operation: the canvas rasterizes what it has
// and the operation belongs to the next recording.
func TestDeferredOpLimitAtStateOp(t *testing.T) {
	if testing.Short() {
		t.Skip("records 2^20 operations")
	}
	red := SolidRGBA(255, 0, 0, 255)
	pad := func(c *Canvas, n int) {
		for i := 0; i < n; i++ {
			c.SetGlobalAlpha(1)
		}
	}
	cases := map[string]func(c *Canvas){
		"save": func(c *Canvas) {
			pad(c, maxRecordedOps-1)
			c.Save()
			c.SetTransform(geom.Translate(50, 0))
			c.Restore()
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
		},
		"settransform": func(c *Canvas) {
			pad(c, maxRecordedOps-1)
			c.SetTransform(geom.Translate(50, 0))
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
		},
		"restore": func(c *Canvas) {
			c.Save()
			c.SetTransform(geom.Translate(50, 0))
			pad(c, maxRecordedOps-3)
			c.Restore()
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
		},
		"poplayer": func(c *Canvas) {
			c.PushLayer(0.5)
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
			pad(c, maxRecordedOps-3)
			c.PopLayer()
		},
		"pushlayer": func(c *Canvas) {
			pad(c, maxRecordedOps-1)
			c.PushLayer(0.25)
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
			c.PopLayer()
		},
		"clip": func(c *Canvas) {
			pad(c, maxRecordedOps-1)
			c.ClipRect(geom.RectXYWH(0, 0, 5, 5))
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
		},
		"draw": func(c *Canvas) {
			c.SetTransform(geom.Translate(50, 0))
			pad(c, maxRecordedOps-2)
			c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
			c.FillRect(geom.RectXYWH(0, 20, 10, 10), red)
		},
		// a Restore at the limit inside an overflow clip, as layout's
		// painter does: later items must not stay clipped
		"restore-clip": func(c *Canvas) {
			c.Save()
			c.ClipRect(geom.RectXYWH(0, 0, 8, 8))
			pad(c, maxRecordedOps-3)
			c.Restore()
			for i := 0; i < 3; i++ {
				c.Save()
				c.SetTransform(geom.Translate(float64(20*i), 20))
				c.FillRect(geom.RectXYWH(0, 0, 10, 10), red)
				c.Restore()
			}
		},
	}
	for name, fn := range cases {
		a, b := paintBoth(100, 40, fn)
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Errorf("%s: deferred differs from direct: direct(5,5)=%v deferred(5,5)=%v direct(55,5)=%v deferred(55,5)=%v direct(45,25)=%v deferred(45,25)=%v",
				name, a.RGBAAt(5, 5), b.RGBAAt(5, 5), a.RGBAAt(55, 5), b.RGBAAt(55, 5), a.RGBAAt(45, 25), b.RGBAAt(45, 25))
		}
	}
}

// A layer composited with an unbounded operator changes pixels even when
// nothing was drawn into it.
func TestDeferredUnboundedEmptyLayer(t *testing.T) {
	for _, op := range []CompositeOp{SourceIn, DestinationIn, Copy, SourceOut, DestinationAtop} {
		mk := func(deferred bool) *image.RGBA {
			img := image.NewRGBA(image.Rect(0, 0, 64, 64))
			for i := range img.Pix {
				img.Pix[i] = 0xff
			}
			c := NewCanvas(img)
			if deferred {
				c.BeginParallel(4)
			}
			c.PushLayerWith(LayerOptions{Opacity: 1, Op: op})
			c.PopLayer()
			c.Flush()
			return img
		}
		a, b := mk(false), mk(true)
		if !bytes.Equal(a.Pix, b.Pix) {
			t.Errorf("op %d: direct(0,0)=%v deferred(0,0)=%v", op, a.RGBAAt(0, 0), b.RGBAAt(0, 0))
		}
	}
}

// Recordings are bounded in bytes, not only in operations: large paths and
// per-call masks make the canvas rasterize early, with the same pixels.
func TestDeferredByteBudget(t *testing.T) {
	big := &Path{}
	for i := 0; i < 20000; i++ { // ~340 KB of verbs and points, above the target
		x := float64(i % 200)
		big.MoveTo(x, -100)
		big.LineTo(x+0.5, -70)
		big.LineTo(x+1, -100)
		big.Close()
	}
	big.Rect(10, 10, 50, 50)
	mask := image.NewAlpha(image.Rect(0, 0, 1000, 1000)) // 1 MB
	for i := range mask.Pix {
		mask.Pix[i] = uint8(i)
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	c := NewCanvas(img)
	c.BeginParallel(4)
	peak := 0
	for i := 0; i < 150; i++ {
		c.Fill(big, NonZero, SolidRGBA(0, 0, 0, 10))
		// a new mask per call (as text runs are): retained by the recording
		m := &image.Alpha{Pix: append([]uint8(nil), mask.Pix...), Stride: mask.Stride, Rect: mask.Rect}
		c.FillMask(m, 0, 0, SolidRGBA(0, 0, 255, 1))
		if c.rec == nil {
			t.Fatal("deferred mode ended")
		}
		peak = max(peak, c.rec.bytes)
	}
	c.Flush()
	if peak > maxRecordedBytes+4<<20 {
		t.Errorf("recording retained %d bytes, budget %d", peak, maxRecordedBytes)
	}
	// the same image as direct painting
	ref := image.NewRGBA(img.Rect)
	d := NewCanvas(ref)
	for i := 0; i < 150; i++ {
		d.Fill(big, NonZero, SolidRGBA(0, 0, 0, 10))
		d.FillMask(mask, 0, 0, SolidRGBA(0, 0, 255, 1))
	}
	if !bytes.Equal(ref.Pix, img.Pix) {
		t.Error("budget flushes changed the pixels")
	}
	// the same image drawn many times is counted once
	c = NewCanvas(image.NewRGBA(image.Rect(0, 0, 50, 50)))
	c.BeginParallel(4)
	for i := 0; i < 1000; i++ {
		c.FillMask(mask, 0, 0, SolidRGBA(0, 0, 255, 1))
	}
	if c.rec == nil || c.rec.bytes > 2<<20 {
		t.Errorf("shared mask counted per use")
	}
	c.Flush()
}

// panicColor panics when painted (a stand-in for a painting bug).
type panicColor struct{}

func (panicColor) RGBA() (r, g, b, a uint32) { panic("paint bug") }

// A panic while replaying a recording is contained and reported, so that
// callers do not cache a partially painted image.
func TestDeferredReplayPanicReported(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 400))
	c := NewCanvas(img)
	c.BeginParallel(4)
	for i := 0; i < 40; i++ {
		c.FillRect(geom.RectXYWH(0, float64(i*10), 400, 10), color.NRGBA{0, 0, 0, 255})
	}
	c.FillRect(geom.RectXYWH(0, 0, 400, 400), panicColor{})
	if c.ReplayFailed() {
		t.Fatal("failure reported before replay")
	}
	c.Flush()
	if !c.ReplayFailed() {
		t.Error("replay panic not reported")
	}
	// a new recording on the same canvas starts clean
	c.BeginParallel(4)
	c.FillRect(geom.RectXYWH(0, 0, 10, 10), color.NRGBA{0, 0, 0, 255})
	c.Flush()
	if c.ReplayFailed() {
		t.Error("failure not cleared by BeginParallel")
	}
}
