package gfx

import (
	"image"
	"math"
	"math/rand"
	"testing"

	"browser/internal/geom"
)

// refClip is the clip algorithm before row bands and caching: every
// non-pixel-aligned clip is rasterized into a dense mask over the clip
// box. The fast paths must give identical coverage.
type refClip struct {
	r    image.Rectangle
	mask []uint8 // stride r.Dx(); nil: fully covered
	none bool    // no clip yet
}

func (rc refClip) box(dst image.Rectangle) image.Rectangle {
	if rc.none {
		return dst
	}
	return dst.Intersect(rc.r)
}

func (rc refClip) row(y, x0, n int) []uint8 {
	if rc.none || rc.mask == nil {
		return nil
	}
	off := (y-rc.r.Min.Y)*rc.r.Dx() + (x0 - rc.r.Min.X)
	return rc.mask[off : off+n]
}

func refClipRect(rc refClip, dst image.Rectangle, m geom.Matrix, r geom.Rect) refClip {
	if m.B == 0 && m.C == 0 {
		d := m.TransformRect(r)
		if isInt(d.Min.X) && isInt(d.Min.Y) && isInt(d.Max.X) && isInt(d.Max.Y) {
			ir := image.Rect(int(math.Round(clampCoord(d.Min.X))), int(math.Round(clampCoord(d.Min.Y))),
				int(math.Round(clampCoord(d.Max.X))), int(math.Round(clampCoord(d.Max.Y))))
			nb := rc.box(dst).Intersect(ir)
			if rc.none || rc.mask == nil {
				return refClip{r: nb}
			}
			nm := make([]uint8, nb.Dx()*nb.Dy())
			for y := nb.Min.Y; y < nb.Max.Y; y++ {
				copy(nm[(y-nb.Min.Y)*nb.Dx():], rc.row(y, nb.Min.X, nb.Dx()))
			}
			return refClip{r: nb, mask: nm}
		}
	}
	p := &Path{}
	p.Rect(r.Min.X, r.Min.Y, r.W(), r.H())
	return refClipPath(rc, dst, m, p, NonZero)
}

func refClipPath(rc refClip, dst image.Rectangle, m geom.Matrix, p *Path, rule FillRule) refClip {
	box := rc.box(dst)
	pb, ok := pathDeviceBounds(p, m)
	if ok {
		box = box.Intersect(pb)
	} else {
		box = image.Rectangle{}
	}
	if box.Empty() {
		return refClip{}
	}
	w := box.Dx()
	mask := make([]uint8, w*box.Dy())
	var ras rasterizer
	ras.rasterizePath(p, m, rule, box, func(y, x int, cov []uint8) {
		row := mask[(y-box.Min.Y)*w+(x-box.Min.X):]
		copy(row, cov)
		if !rc.none && rc.mask != nil {
			om := rc.row(y, x, len(cov))
			for i := range cov {
				row[i] = mul255(uint32(row[i]), uint32(om[i]))
			}
		}
	})
	nb := image.Rectangle{}
	for y := 0; y < box.Dy(); y++ {
		row := mask[y*w : y*w+w]
		for x, v := range row {
			if v != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
		for x := w - 1; x >= 0; x-- {
			if row[x] != 0 {
				nb = nb.Union(image.Rect(x, y, x+1, y+1))
				break
			}
		}
	}
	if nb.Empty() {
		return refClip{}
	}
	full := true
	for y := nb.Min.Y; y < nb.Max.Y && full; y++ {
		for _, v := range mask[y*w+nb.Min.X : y*w+nb.Max.X] {
			if v != 255 {
				full = false
				break
			}
		}
	}
	nr := nb.Add(box.Min)
	if full {
		return refClip{r: nr}
	}
	nm := make([]uint8, nb.Dx()*nb.Dy())
	for y := nb.Min.Y; y < nb.Max.Y; y++ {
		copy(nm[(y-nb.Min.Y)*nb.Dx():], mask[y*w+nb.Min.X:y*w+nb.Max.X])
	}
	return refClip{r: nr, mask: nm}
}

// sameClip compares a canvas clip with the reference.
func sameClip(t *testing.T, what string, c *Canvas, rc refClip) bool {
	t.Helper()
	cr := c.st.clip
	if rc.none {
		if cr != nil {
			t.Errorf("%s: clip %v, want none", what, cr.r)
			return false
		}
		return true
	}
	if cr == nil {
		t.Errorf("%s: no clip, want %v", what, rc.r)
		return false
	}
	if rc.r.Empty() && cr.r.Empty() {
		return true
	}
	if cr.r != rc.r {
		t.Errorf("%s: clip bounds %v, want %v", what, cr.r, rc.r)
		return false
	}
	if cr.masked() != (rc.mask != nil) {
		t.Errorf("%s: masked=%v, want %v", what, cr.masked(), rc.mask != nil)
		return false
	}
	if rc.mask == nil {
		return true
	}
	for y := rc.r.Min.Y; y < rc.r.Max.Y; y++ {
		got, want := cr.row(y, rc.r.Min.X, rc.r.Dx()), rc.row(y, rc.r.Min.X, rc.r.Dx())
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: coverage at (%d,%d) = %d, want %d", what, rc.r.Min.X+i, y, got[i], want[i])
				return false
			}
		}
	}
	return true
}

type clipOp struct {
	m    geom.Matrix
	kind int // 0 rect, 1 path
	r    geom.Rect
	p    *Path
	rule FillRule
}

func randClipOp(rng *rand.Rand) clipOp {
	coord := func(max float64) float64 {
		switch rng.Intn(4) {
		case 0:
			return float64(rng.Intn(int(max)))
		case 1:
			return float64(rng.Intn(int(max))) + 0.5
		default:
			return rng.Float64() * max
		}
	}
	var m geom.Matrix
	switch rng.Intn(6) {
	case 0:
		m = geom.Identity
	case 1:
		m = geom.Translate(coord(20)-10, coord(20)-10)
	case 2:
		s := []float64{0.5, 1.25, 1.5, 2, 1.0 / 3}[rng.Intn(5)]
		m = geom.Scale(s, s).Mul(geom.Translate(-coord(30), -coord(30)))
	case 3:
		m = geom.Matrix{A: -1, D: 1, E: 120} // mirrored
	case 4:
		m = geom.Rotate(0.3).Mul(geom.Translate(10, -5))
	default:
		m = geom.Scale(1, 1).Mul(geom.Translate(0.25, 0.75))
	}
	r := geom.Rect{Min: geom.Pt(coord(110)-10, coord(90)-10)}
	r.Max = geom.Pt(r.Min.X+coord(80), r.Min.Y+coord(70))
	if rng.Intn(10) == 0 {
		r.Max.Y = r.Min.Y + rng.Float64()*0.8 // thinner than a pixel
	}
	if rng.Intn(10) == 0 {
		r.Min.X, r.Max.X = r.Max.X, r.Min.X // negative width
	}
	op := clipOp{m: m, r: r}
	switch rng.Intn(4) {
	case 0:
		op.kind = 1
		p := NewPath()
		rad := coord(20)
		p.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), CornerRadii{{X: rad, Y: rad}, {X: rad, Y: rad}, {X: rad, Y: rad}, {X: rad, Y: rad}})
		op.p = p
	case 1:
		op.kind = 1
		p := NewPath()
		p.MoveTo(coord(100), coord(100))
		for i := 0; i < 5; i++ {
			p.LineTo(coord(100), coord(100))
		}
		p.Close()
		op.p = p
		op.rule = FillRule(rng.Intn(2))
	}
	return op
}

func (op clipOp) apply(c *Canvas) {
	c.SetTransform(op.m)
	if op.kind == 0 {
		c.ClipRect(op.r)
	} else {
		c.ClipPath(op.p, op.rule)
	}
}

func (op clipOp) ref(rc refClip, dst image.Rectangle) refClip {
	if op.kind == 0 {
		return refClipRect(rc, dst, op.m, op.r)
	}
	return refClipPath(rc, dst, op.m, op.p, op.rule)
}

// Clip chains with fractional rectangles, rounded rectangles and polygons
// under various transforms give the same coverage as the dense-mask
// algorithm, also when re-applied (cache hits) after Restore.
func TestClipFastPathsMatchReference(t *testing.T) {
	// eager clips (lazy clips keep the edge bounds, which can include
	// pixels whose coverage rounds to 0: TestLazyClipMatchesEager)
	old := lazyMinArea
	defer func() { lazyMinArea = old }()
	lazyMinArea = 1 << 62
	rng := rand.New(rand.NewSource(1))
	dst := image.Rect(0, 0, 120, 100)
	img := image.NewRGBA(dst)
	for iter := 0; iter < 3000; iter++ {
		c := NewCanvas(img)
		if iter%7 == 0 {
			// start from a pixel-aligned clip, as the engine does
			c.ClipRect(geom.RectXYWH(3, 5, 100, 80))
		}
		base := c.st.clip
		rcBase := refClip{none: true}
		if base != nil {
			rcBase = refClip{r: base.r}
		}
		n := 1 + rng.Intn(4)
		ops := make([]clipOp, n)
		for i := range ops {
			ops[i] = randClipOp(rng)
		}
		for pass := 0; pass < 2; pass++ {
			c.Save()
			rc := rcBase
			var got []*clipRegion
			for i, op := range ops {
				op.apply(c)
				rc = op.ref(rc, dst)
				if !sameClip(t, "iter "+itoa(iter)+" op "+itoa(i)+" pass "+itoa(pass), c, rc) {
					t.Fatalf("ops: %+v", ops[:i+1])
				}
				got = append(got, c.st.clip)
			}
			c.Restore()
			if c.st.clip != base {
				t.Fatalf("iter %d: Restore did not restore the clip", iter)
			}
			_ = got
		}
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// Fills through clips built by the fast paths are pixel-identical to
// fills through the reference clips (drawn with a dense-mask clip).
func TestClipFastPathsPaintIdentically(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	dst := image.Rect(0, 0, 120, 100)
	for iter := 0; iter < 400; iter++ {
		a, b := image.NewRGBA(dst), image.NewRGBA(dst)
		ca, cb := NewCanvas(a), NewCanvas(b)
		rc := refClip{none: true}
		for i, n := 0, 1+rng.Intn(3); i < n; i++ {
			op := randClipOp(rng)
			op.apply(ca)
			rc = op.ref(rc, dst)
		}
		// install the reference clip on cb directly
		if !rc.none {
			cb.st.clip = &clipRegion{r: rc.r, mask: rc.mask, stride: rc.r.Dx()}
		}
		for _, cv := range []*Canvas{ca, cb} {
			cv.SetTransform(geom.Identity)
			cv.FillRect(geom.RectXYWH(0, 0, 120, 100), SolidRGBA(200, 30, 30, 255))
			cv.SetGlobalAlpha(0.6)
			cv.SetCompositeOp(Xor) // unbounded path
			cv.FillRect(geom.RectXYWH(10.5, 10.5, 70, 50), SolidRGBA(30, 30, 200, 200))
			cv.SetCompositeOp(SourceOver)
			cv.PushLayer(0.5)
			cv.FillRect(geom.RectXYWH(20, 0, 50, 100), SolidRGBA(0, 160, 0, 255))
			cv.PopLayer()
		}
		for i := range a.Pix {
			if a.Pix[i] != b.Pix[i] {
				t.Fatalf("iter %d: pixel byte %d differs: %d vs %d", iter, i, a.Pix[i], b.Pix[i])
			}
		}
	}
}

// Re-applying a clip chain hits the cache: no new clip regions, and the
// clips keep their identity.
func TestClipCacheReuse(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	c := NewCanvas(img)
	rr := NewPath()
	rr.RoundRect(10.5, 10.5, 150, 150, CornerRadii{{X: 8, Y: 8}, {X: 8, Y: 8}, {X: 8, Y: 8}, {X: 8, Y: 8}})
	chain := func() []*clipRegion {
		var out []*clipRegion
		c.Save()
		c.ClipRect(geom.RectXYWH(0.5, 0.25, 180.3, 170.6))
		out = append(out, c.st.clip)
		c.ClipPath(rr.Clone(), NonZero)
		out = append(out, c.st.clip)
		c.ClipRect(geom.RectXYWH(20, 20, 100, 100))
		out = append(out, c.st.clip)
		c.ClipRect(geom.RectXYWH(30.5, 30.5, 50, 50))
		out = append(out, c.st.clip)
		c.Restore()
		return out
	}
	first := chain()
	if first[0].segs == nil || first[0].mask != nil {
		t.Errorf("fractional rect clip: want row bands, got mask=%v segs=%d", first[0].mask != nil, len(first[0].segs))
	}
	allocs := testing.AllocsPerRun(20, func() {
		second := chain()
		for i := range first {
			if second[i] != first[i] {
				t.Fatalf("clip %d not reused", i)
			}
		}
	})
	if allocs > 8 {
		t.Errorf("re-applying a cached clip chain: %v allocations, want few", allocs)
	}
}

// The clip cache stays within its bounds however many distinct clips a
// long-lived canvas (a canvas element) uses.
func TestClipCacheBounded(t *testing.T) {
	c := NewCanvas(image.NewRGBA(image.Rect(0, 0, 700, 700)))
	r := CornerRadii{{X: 3, Y: 3}, {X: 3, Y: 3}, {X: 3, Y: 3}, {X: 3, Y: 3}}
	for i := 0; i < 1500; i++ {
		c.Save()
		p := NewPath()
		f := float64(i)
		if i%8 == 0 {
			p.RoundRect(f*0.01, 0.5, 600, 600, r) // ~360 KB mask
		} else {
			p.RoundRect(f*0.37, f*0.21, 12, 12, r)
		}
		c.ClipPath(p, NonZero)
		c.ClipRect(geom.RectXYWH(f*0.1+0.25, 3.5, 500, 600.5))
		c.Restore()
		if len(c.clips.m) > clipCacheEntries || c.clips.bytes > clipCacheBytes+clipCacheMaxEntry {
			t.Fatalf("after %d clips: %d entries, %d bytes", i, len(c.clips.m), c.clips.bytes)
		}
	}
}
