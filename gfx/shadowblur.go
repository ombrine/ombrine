package gfx

import (
	"image"
	"math"
	"sync"
	"sync/atomic"

	"browser/gfx/filter"
)

// Canvas shadows (SetShadow: canvas 2D shadows, CSS text-shadow).
//
// Shadow B is the alpha of the shape A blurred with deviation σ = Blur/2,
// colored and offset. Only the part of B inside the clip box is computed:
// a pixel of B depends on A within the blur's reach of it only, so B is
// produced for o, the shadow-space pixels that land in the clip box, from
// A over o grown by that reach (paintWithShadow renders A there). A raster
// stripe therefore computes its own rows of a shadow, not the whole
// shadow, and the result does not depend on the clip box (stripes and
// direct painting agree to the pixel).
//
// Blurs up to shadowExactSigma run at full resolution, in bands of rows
// bounded by shadowBandPixels. Larger ones (blur radii up to MaxShadowBlur,
// 1000 px) run on a grid downsampled by f so that the deviation there is
// about shadowLowSigma, and are upsampled bilinearly, as Skia does for
// large blurs: a full-resolution blur needs buffers of the shape grown by
// 3σ on every side (one line of text with a 1000 px blur: 3800 x 3000
// pixels and ~150 MiB of temporaries, again in every stripe within reach).
// The downsampled grid is aligned to multiples of f in device space, so
// the result does not depend on the clip box either. Skia's own limit is
// σ 532 (kMAX_BLUR_SIGMA); SetShadow's MaxShadowBlur gives σ 500.

const (
	shadowLowSigma   = 16
	shadowBandPixels = 4 << 20
)

// shadowExactSigma is a variable for tests (they compare both paths).
var shadowExactSigma = 32.0

// shadowFactor returns the downsampling factor of a shadow blur of
// deviation sigma (1: full resolution).
func shadowFactor(sigma float64) int {
	if !(sigma > shadowExactSigma) {
		return 1
	}
	return int(math.Ceil(min(sigma, filter.MaxStdDev) / shadowLowSigma))
}

// shadowLowSigma returns the deviation of the blur on a grid downsampled
// by f: block averaging and bilinear upsampling spread about f/2 device
// pixels (variance f²/12 + f²/6) of the requested deviation already.
func shadowSigmaLow(sigma float64, f int) float64 {
	s := min(sigma, filter.MaxStdDev) / float64(f)
	return math.Sqrt(max(s*s-0.25, 1))
}

// shadowPad is the reach of a full-resolution shadow blur.
func shadowPad(sigma float64) int { return int(math.Ceil(sigma*3)) + 1 }

// shadowReach returns how far (device pixels) the shape can be from a
// shadow pixel it affects.
func shadowReach(sigma float64) int {
	f := shadowFactor(sigma)
	if f == 1 {
		return shadowPad(sigma)
	}
	return (filter.BlurMargin(shadowSigmaLow(sigma, f)) + 3) * f
}

// maxSharedShadowBytes caps total blurred alpha bytes retained simultaneously
// across all sharedShadow ops of one parallel recording (deferred.go). Ops
// beyond this budget fall back to per-stripe rendering, which frees temporary
// buffers after each op. Variable for tests.
var maxSharedShadowBytes int64 = 16 << 20

// sharedShadow caches the blurred shadow alpha of one recorded drawing op
// across parallel stripes (deferred.go), so a shadow crossing several
// stripes is rendered and blurred once instead of once per stripe.
type sharedShadow struct {
	fullBox image.Rectangle // recording canvas' clipBox at record time
	once    sync.Once
	alpha   *image.Alpha // blurred shadow alpha in shadow space (Pix from getPix)
	ok      bool         // true when alpha is authoritative (nil means empty shadow)
}

func reserveShadowBudget(b *atomic.Int64, need int64) bool {
	if b == nil || need <= 0 {
		return true
	}
	lim := maxSharedShadowBytes
	for {
		cur := b.Load()
		if cur+need > lim {
			return false
		}
		if b.CompareAndSwap(cur, cur+need) {
			return true
		}
	}
}

func releaseShadowBudget(b *atomic.Int64, need int64) {
	if b != nil && need > 0 {
		b.Add(-need)
	}
}

// compositeShadow draws shadow B: the alpha of a, blurred, colored and
// offset by (ox, oy) (fractional offsets are rounded to whole pixels). a
// must cover the shape within shadowReach of the clip box moved by
// (-ox, -oy).
func (c *Canvas) compositeShadow(a *image.RGBA, sigma float64, ox, oy int) {
	off := image.Pt(ox, oy)
	var o image.Rectangle
	if !a.Rect.Empty() {
		o = c.clipBox().Sub(off).Intersect(a.Rect.Inset(-shadowReach(sigma)))
	}
	if o.Empty() {
		if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	b := newPooledRGBA(o.Add(off))
	defer putPix(b.Pix)
	sc := toPremul(c.st.shadow.Color)
	emit := func(x0, y int, row []uint8) {
		shadowRow(b, x0, y, ox, oy, row, sc)
	}
	var ok bool
	if f := shadowFactor(sigma); f > 1 {
		ok = c.shadowLowRows(a, o, sigma, f, emit)
	} else {
		ok = c.shadowExactRows(a, o, sigma, emit)
	}
	if ok {
		c.compositeImage(b, c.alpha8(), c.st.op, nil, c.st.clip)
	}
}

// computeShadowAlpha computes the blurred alpha of a over shadow-space
// rectangle o into a pooled *image.Alpha. ok is false when interrupted.
func (c *Canvas) computeShadowAlpha(a *image.RGBA, o image.Rectangle, sigma float64) (*image.Alpha, bool) {
	out := &image.Alpha{Pix: getPix(o.Dx() * o.Dy()), Stride: o.Dx(), Rect: o}
	emit := func(x0, y int, row []uint8) {
		copy(out.Pix[out.PixOffset(x0, y):], row)
	}
	var ok bool
	if f := shadowFactor(sigma); f > 1 {
		ok = c.shadowLowRows(a, o, sigma, f, emit)
	} else {
		ok = c.shadowExactRows(a, o, sigma, emit)
	}
	if !ok {
		putPix(out.Pix)
		return nil, false
	}
	return out, true
}

// compositeShadowAlpha colors and composites the visible rows of a
// precomputed shadow alpha onto the canvas.
func (c *Canvas) compositeShadowAlpha(alpha *image.Alpha, ox, oy int) {
	off := image.Pt(ox, oy)
	var o image.Rectangle
	if alpha != nil && !alpha.Rect.Empty() {
		o = c.clipBox().Sub(off).Intersect(alpha.Rect)
	}
	if o.Empty() {
		if c.st.op.Unbounded() {
			c.paintDirect(coverage{}, premul{}, nil, 255, c.st.op)
		}
		return
	}
	b := newPooledRGBA(o.Add(off))
	defer putPix(b.Pix)
	sc := toPremul(c.st.shadow.Color)
	for y := o.Min.Y; y < o.Max.Y; y++ {
		mo := alpha.PixOffset(o.Min.X, y)
		shadowRow(b, o.Min.X, y, ox, oy, alpha.Pix[mo:mo+o.Dx()], sc)
	}
	c.compositeImage(b, c.alpha8(), c.st.op, nil, c.st.clip)
}

// shadowRow colors one row of shadow alpha into b at shadow-space (x0, y).
func shadowRow(b *image.RGBA, x0, y int, ox, oy int, alpha []uint8, sc premul) {
	bo := b.PixOffset(x0+ox, y+oy)
	px := b.Pix[bo : bo+4*len(alpha)]
	for i, v := range alpha {
		if v == 0 {
			continue
		}
		px[4*i] = mul255(uint32(sc[0]), uint32(v))
		px[4*i+1] = mul255(uint32(sc[1]), uint32(v))
		px[4*i+2] = mul255(uint32(sc[2]), uint32(v))
		px[4*i+3] = mul255(uint32(sc[3]), uint32(v))
	}
}

// shadowExactRows computes shadow alpha over o (shadow space) at full
// resolution, in bands of rows, calling emit per row; false when interrupted.
func (c *Canvas) shadowExactRows(a *image.RGBA, o image.Rectangle, sigma float64, emit func(x0, y int, row []uint8)) bool {
	pad := shadowPad(sigma)
	// beyond pad of the shape the blur (reach <= pad) is zero
	lim := a.Rect.Inset(-pad)
	rw := max(1, min(o.Dx()+2*pad, lim.Dx()))
	bh := max(16, shadowBandPixels/rw-2*pad)
	for y0 := o.Min.Y; y0 < o.Max.Y; y0 += bh {
		band := image.Rect(o.Min.X, y0, o.Max.X, min(y0+bh, o.Max.Y))
		// the band's pixels depend on a within pad (the blur's three
		// passes reach at most pad, so band grown by pad gives exact
		// values inside band whatever a holds outside it)
		r := band.Inset(-pad).Intersect(lim)
		alpha := &image.Alpha{Pix: getPix(r.Dx() * r.Dy()), Stride: r.Dx(), Rect: r}
		src := r.Intersect(a.Rect)
		for y := src.Min.Y; y < src.Max.Y; y++ {
			if c.shouldStop(src.Dx()) {
				putPix(alpha.Pix)
				return false
			}
			ao := a.PixOffset(src.Min.X, y)
			mo := alpha.PixOffset(src.Min.X, y)
			for x := 0; x < src.Dx(); x++ {
				alpha.Pix[mo+x] = a.Pix[ao+4*x+3]
			}
		}
		if sigma > 0 {
			if c.Interrupted() {
				putPix(alpha.Pix)
				return false
			}
			BlurAlpha(alpha, sigma)
			if c.Interrupted() {
				putPix(alpha.Pix)
				return false
			}
		}
		for y := band.Min.Y; y < band.Max.Y; y++ {
			mo := alpha.PixOffset(band.Min.X, y)
			emit(band.Min.X, y, alpha.Pix[mo:mo+band.Dx()])
		}
		putPix(alpha.Pix)
	}
	return true
}

// shadowLowRows computes shadow alpha over o (shadow space) on a grid
// downsampled by f, calling emit per row; false when interrupted.
func (c *Canvas) shadowLowRows(a *image.RGBA, o image.Rectangle, sigma float64, f int, emit func(x0, y int, row []uint8)) bool {
	sl := shadowSigmaLow(sigma, f)
	m := filter.BlurMargin(sl)
	f2 := 2 * f
	// device pixel x samples the low grid at (2x+1-f)/(2f): between low
	// pixels floor of that and the next
	lout := image.Rect(floorDiv(2*o.Min.X+1-f, f2), floorDiv(2*o.Min.Y+1-f, f2),
		floorDiv(2*(o.Max.X-1)+1-f, f2)+2, floorDiv(2*(o.Max.Y-1)+1-f, f2)+2)
	// blocks holding the shape; low pixels farther than m from them are 0
	ls := image.Rect(floorDiv(a.Rect.Min.X, f), floorDiv(a.Rect.Min.Y, f),
		floorDiv(a.Rect.Max.X-1, f)+1, floorDiv(a.Rect.Max.Y-1, f)+1)
	lin := lout.Inset(-m).Intersect(ls.Inset(-m))
	if lin.Empty() {
		return true
	}
	low := &image.Alpha{Pix: getPix(lin.Dx() * lin.Dy()), Stride: lin.Dx(), Rect: lin}
	defer putPix(low.Pix)
	// downsample (a covers every block in blk that holds the shape)
	blk := lin.Intersect(ls)
	if !blk.Empty() {
		sums := make([]uint32, blk.Dx())
		d := uint32(f * f)
		x0, x1 := max(blk.Min.X*f, a.Rect.Min.X), min(blk.Max.X*f, a.Rect.Max.X)
		for j := blk.Min.Y; j < blk.Max.Y; j++ {
			y0, y1 := max(j*f, a.Rect.Min.Y), min((j+1)*f, a.Rect.Max.Y)
			if c.shouldStop(max(y1-y0, 0) * max(x1-x0, 0)) {
				return false
			}
			clear(sums)
			for y := y0; y < y1; y++ {
				row := a.Pix[a.PixOffset(x0, y):]
				for x := x0; x < x1; x++ {
					sums[floorDiv(x, f)-blk.Min.X] += uint32(row[4*(x-x0)+3])
				}
			}
			lo := low.PixOffset(blk.Min.X, j)
			for i, s := range sums {
				low.Pix[lo+i] = uint8((s + d/2) / d)
			}
		}
	}
	if c.Interrupted() {
		return false
	}
	BlurAlpha(low, sl)
	if c.Interrupted() {
		return false
	}
	at := func(i, j int) uint32 {
		if i < lin.Min.X || i >= lin.Max.X || j < lin.Min.Y || j >= lin.Max.Y {
			return 0
		}
		return uint32(low.Pix[(j-lin.Min.Y)*low.Stride+i-lin.Min.X])
	}
	// bilinear upsampling with integer weights (out of 2f per axis)
	w := o.Dx()
	ix := make([]int, w)
	wx := make([]uint32, w)
	for k := range w {
		t := 2*(o.Min.X+k) + 1 - f
		ix[k] = floorDiv(t, f2)
		wx[k] = uint32(t - ix[k]*f2)
	}
	row := make([]uint8, w)
	ff, half := uint32(f2*f2), uint32(f2*f2/2)
	for y := o.Min.Y; y < o.Max.Y; y++ {
		if c.shouldStop(w) {
			return false
		}
		t := 2*y + 1 - f
		j := floorDiv(t, f2)
		wy := uint32(t - j*f2)
		for k := range w {
			i := ix[k]
			v := (uint32(f2)-wx[k])*(uint32(f2)-wy)*at(i, j) + wx[k]*(uint32(f2)-wy)*at(i+1, j) +
				(uint32(f2)-wx[k])*wy*at(i, j+1) + wx[k]*wy*at(i+1, j+1)
			row[k] = uint8((v + half) / ff)
		}
		emit(o.Min.X, y, row)
	}
	return true
}

// floorDiv returns ⌊a/b⌋ for b > 0.
func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}
