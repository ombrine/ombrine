package canvas

import (
	"image"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Huge drawing calls must stop soon after the interrupt hook reports true
// (Stop, the script time limit, page close: docs/security-status.md top 9). Without
// the hook these cases ran for 3-70 s each.

// flipAfter installs a hook on c that turns true d after the call and
// returns the flip time (zero until it happened).
func flipAfter(c *Context2D, d time.Duration) *atomic.Int64 {
	var flag atomic.Bool
	var at atomic.Int64
	c.SetInterrupt(flag.Load)
	time.AfterFunc(d, func() {
		at.Store(time.Now().UnixNano())
		flag.Store(true)
	})
	return &at
}

// checkStops runs op on a fresh context whose hook flips after 100 ms and
// requires op to have finished either before the flip or within the
// latency budget after it.
func checkStops(t *testing.T, name string, c *Context2D, op func()) {
	t.Helper()
	checkStopsWithin(t, name, c, 200*time.Millisecond, op)
}

func checkStopsWithin(t *testing.T, name string, c *Context2D, budget time.Duration, op func()) {
	t.Helper()
	at := flipAfter(c, 100*time.Millisecond)
	start := time.Now()
	op()
	end := time.Now()
	flip := at.Load()
	if flip == 0 {
		t.Logf("%s: finished before the interrupt (%v)", name, end.Sub(start))
		return
	}
	lat := end.Sub(time.Unix(0, flip))
	t.Logf("%s: total %v, latency after interrupt %v", name, end.Sub(start), lat)
	if lat > budget {
		t.Errorf("%s: took %v after the interrupt (want < %v)", name, lat, budget)
	}
}

func randomPath(c *Context2D, n int, w, h float64) {
	r := rand.New(rand.NewSource(1))
	c.BeginPath()
	for i := 0; i < n; i++ {
		c.LineTo(r.Float64()*w, r.Float64()*h)
	}
}

func TestInterruptFillHugePath(t *testing.T) {
	c := newCtx(2000, 2000)
	randomPath(c, 1<<20, 2000, 2000) // ~30 s to fill uninterrupted
	checkStops(t, "fill", c, func() { c.Fill(NonZero) })
	// the state is usable again once the hook reports false
	c.SetInterrupt(func() bool { return false })
	c.BeginPath()
	c.SetFillStyleString("#0f0")
	c.FillRect(0, 0, 10, 10)
	assertGreen(t, c, [2]int{5, 5})
}

func TestInterruptClipHugePath(t *testing.T) {
	c := newCtx(2000, 2000)
	randomPath(c, 1<<20, 2000, 2000)
	c.Save()
	checkStops(t, "clip", c, func() { c.Clip(NonZero) })
	c.Restore()
	c.SetInterrupt(nil)
	c.SetFillStyleString("#0f0")
	c.FillRect(0, 0, 10, 10)
	assertGreen(t, c, [2]int{5, 5}) // the clip did not outlive restore()
}

func TestInterruptStrokeHugePath(t *testing.T) {
	c := newCtx(2000, 2000)
	randomPath(c, 300000, 2000, 2000) // ~20 s uninterrupted
	c.SetLineWidth(5)
	checkStops(t, "stroke", c, func() { c.Stroke() })
}

func newCtxWithPath(n int) *Context2D {
	c := newCtx(2000, 2000)
	randomPath(c, n, 2000, 2000)
	return c
}

func TestInterruptDashedStroke(t *testing.T) {
	c := newCtxWithPath(300000)
	c.SetLineDash([]float64{0.5, 0.5}) // too many dashes: stroked solid
	checkStops(t, "dashed stroke", c, func() { c.Stroke() })
}

func TestInterruptShadowFill(t *testing.T) {
	c := newCtx(8192, 8192)
	c.SetShadowColor("red")
	c.SetShadowBlur(100)
	depth := c.gc.SaveDepth()
	checkStops(t, "shadow fillRect", c, func() { c.FillRect(0, 0, 8192, 8192) })
	if d := c.gc.SaveDepth(); d != depth {
		t.Errorf("save depth %d after interrupted shadow fill, want %d", d, depth)
	}
}

func TestInterruptDrawImageRotated(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4096, 4096))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	c := newCtx(8192, 8192)
	c.SetTransform(0.7, 0.7, -0.7, 0.7, 4000, 0)
	checkStops(t, "drawImage rotated", c, func() {
		for i := 0; i < 20; i++ {
			c.DrawImage(src, 0, 0, 4096, 4096, 0, 0, 8192, 8192)
		}
	})
}

func TestInterruptFilterChain(t *testing.T) {
	c := newCtx(1500, 1500)
	c.SetFilter(strings.Repeat("blur(50px) ", 200))
	// The chain is polled between primitives; one blur of this layer takes
	// about 0.1-0.2 s (gfx/filter has no hook).
	checkStopsWithin(t, "filter chain", c, 500*time.Millisecond, func() { c.FillRect(0, 0, 1500, 1500) })
}

func TestInterruptPointInStroke(t *testing.T) {
	c := newCtxWithPath(1 << 20)
	c.SetInterrupt(func() bool { return true })
	start := time.Now()
	if c.IsPointInStroke(1000, 1000) {
		t.Errorf("interrupted isPointInStroke reported true")
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Errorf("interrupted isPointInStroke took %v", d)
	}
}

// Readback stops after the current block of rows: the rest stays zero.
func TestInterruptImageData(t *testing.T) {
	c := newCtx(512, 512)
	c.SetFillStyleString("#0f0")
	c.FillRect(0, 0, 512, 512)
	c.SetInterrupt(func() bool { return true })
	id, err := c.GetImageData(0, 0, 512, 512)
	if err != nil {
		t.Fatal(err)
	}
	if id.Data[3] != 255 || id.Data[len(id.Data)-1] != 0 {
		t.Errorf("getImageData was not cut short: first alpha %d, last alpha %d", id.Data[3], id.Data[len(id.Data)-1])
	}
	blank, _ := NewImageData(512, 512)
	if err := c.PutImageData(blank, 0, 0); err != nil {
		t.Fatal(err)
	}
	c.SetInterrupt(nil)
	assertPixel(t, c, 5, 5, 0, 0, 0, 0, 0)
	assertGreen(t, c, [2]int{5, 500}) // put stopped early
}

// Interrupted drawing is cut short (cheap), deterministically.
func TestInterruptAlreadySet(t *testing.T) {
	c := newCtxWithPath(1 << 20)
	c.SetInterrupt(func() bool { return true })
	start := time.Now()
	c.Fill(NonZero)
	c.Stroke()
	c.Clip(NonZero)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("interrupted drawing took %v", d)
	}
}
