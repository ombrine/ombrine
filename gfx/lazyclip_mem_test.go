package gfx

import (
	"image"
	"image/color"
	"testing"

	"browser/internal/geom"
)

// zigzagPath returns a polygon of n vertices alternating between the top
// and the bottom of a w x h box at x0: every edge spans the whole height,
// so a lazy mask would index each edge in every chunk of rows.
func zigzagPath(x0, w, h float64, n int) *Path {
	p := &Path{}
	for i := 0; i < n; i++ {
		x, y := x0+w*float64(i%7)/7, 0.0
		if i%2 == 1 {
			y = h
		}
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
	return p
}

// TestLazyClipIndexBounded: a clip path of many tall edges over a narrow
// box used to keep megabytes of edges and per-chunk edge indices per clip
// while the recording charged it its box area (a page of such clips ran
// the process out of memory). Such clips are rasterized at once now, lazy
// ones charge their index, and the pixels do not change.
func TestLazyClipIndexBounded(t *testing.T) {
	const w, h, clips = 200, 768, 6
	draw := func(c *Canvas) {
		for i := 0; i < clips; i++ {
			c.Save()
			c.ClipPath(zigzagPath(float64(i*7), 6, h, 4000), NonZero)
			if lm := c.st.clip.lazy; lm != nil {
				if n := lazyIndexBytes(len(lm.lines), lm.nidx, len(lm.chunks)); n > lm.box.Dx()*lm.box.Dy()+lazyIndexSlack {
					t.Fatalf("lazy clip keeps %d bytes of index for a %v box", n, lm.box)
				}
			}
			c.FillRect(geom.RectXYWH(0, 0, w, h), color.NRGBA{200, 0, 0, 255})
			c.Restore()
		}
	}
	a := image.NewRGBA(image.Rect(0, 0, w, h))
	draw(NewCanvas(a))
	b := image.NewRGBA(image.Rect(0, 0, w, h))
	cb := NewCanvas(b)
	cb.BeginParallel(4)
	draw(cb)
	cb.Flush()
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			t.Fatalf("deferred pixel %d differs: %d vs %d", i, a.Pix[i], b.Pix[i])
		}
	}

	// a lazy clip (few edges, big box) is charged its edges, index and
	// area to the recording budget
	c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 800, 800)))
	c.BeginParallel(4)
	before := c.rec.bytes
	c.Save()
	p := &Path{}
	p.MoveTo(10, 10)
	p.LineTo(790, 30)
	p.LineTo(700, 790)
	p.LineTo(20, 700)
	p.Close()
	c.ClipPath(p, NonZero)
	lm := c.st.clip.lazy
	if lm == nil {
		t.Fatal("big simple clip is not lazy")
	}
	if got, want := c.rec.bytes-before, lm.fullBytes(); got < want {
		t.Fatalf("recording charged %d bytes for a lazy clip holding up to %d", got, want)
	}
	c.Restore()
	c.Flush()
}

// TestLazyClipTooManyEdges: a path with more edges than a lazy mask keeps
// is rasterized at once (it used to become an empty clip).
func TestLazyClipTooManyEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	const w, h = 300, 400
	p := &Path{}
	// a sawtooth whose teeth are 1/1000 px tall: > lazyMaxLines edges,
	// covering the whole box
	n := lazyMaxLines + 1000
	p.MoveTo(0, 0)
	for i := 0; i <= n; i++ {
		y := 0.0
		if i%2 == 1 {
			y = 0.001
		}
		p.LineTo(w*float64(i)/float64(n), y)
	}
	p.LineTo(w, h)
	p.LineTo(0, h)
	p.Close()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	c := NewCanvas(img)
	c.ClipPath(p, NonZero)
	c.FillRect(geom.RectXYWH(0, 0, w, h), color.NRGBA{0, 0, 255, 255})
	painted := 0
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] == 255 {
			painted++
		}
	}
	if painted < w*(h-2) {
		t.Fatalf("only %d of %d pixels painted through a clip with %d edges", painted, w*h, n)
	}
}
