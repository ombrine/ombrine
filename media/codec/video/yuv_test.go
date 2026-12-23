package video

import (
	"fmt"
	"image"
	"math"
	"math/rand"
	"testing"

	"browser/media"
)

// ---- test frame helpers ----

type frameSpec struct {
	w, h, bd   int
	sx, sy     int
	ypad, cpad int // extra stride
	mono       bool
	matrix     media.MatrixCoefficients
	full       bool
	primaries  int
}

func newFrame(sp frameSpec, fill func(plane, x, y int) int) *Frame {
	f := &Frame{Width: sp.w, Height: sp.h, BitDepth: sp.bd, ChromaShiftX: sp.sx, ChromaShiftY: sp.sy}
	f.Color = media.ColorInfo{Matrix: sp.matrix, FullRange: sp.full, Primaries: sp.primaries}
	f.YStride = sp.w + sp.ypad
	cw, ch := f.ChromaSize()
	f.UVStride = cw + sp.cpad
	if sp.bd > 8 {
		f.Y16 = make([]uint16, f.YStride*sp.h)
		for y := 0; y < sp.h; y++ {
			for x := 0; x < sp.w; x++ {
				f.Y16[y*f.YStride+x] = uint16(fill(0, x, y))
			}
		}
		if !sp.mono {
			f.U16 = make([]uint16, f.UVStride*ch)
			f.V16 = make([]uint16, f.UVStride*ch)
			for y := 0; y < ch; y++ {
				for x := 0; x < cw; x++ {
					f.U16[y*f.UVStride+x] = uint16(fill(1, x, y))
					f.V16[y*f.UVStride+x] = uint16(fill(2, x, y))
				}
			}
		}
		return f
	}
	f.Y = make([]byte, f.YStride*sp.h)
	for y := 0; y < sp.h; y++ {
		for x := 0; x < sp.w; x++ {
			f.Y[y*f.YStride+x] = byte(fill(0, x, y))
		}
	}
	if !sp.mono {
		f.U = make([]byte, f.UVStride*ch)
		f.V = make([]byte, f.UVStride*ch)
		for y := 0; y < ch; y++ {
			for x := 0; x < cw; x++ {
				f.U[y*f.UVStride+x] = byte(fill(1, x, y))
				f.V[y*f.UVStride+x] = byte(fill(2, x, y))
			}
		}
	}
	return f
}

func sample(f *Frame, plane, x, y int) float64 {
	if plane == 0 {
		if f.Y16 != nil {
			return float64(f.Y16[y*f.YStride+x])
		}
		return float64(f.Y[y*f.YStride+x])
	}
	var p8 []byte
	var p16 []uint16
	if plane == 1 {
		p8, p16 = f.U, f.U16
	} else {
		p8, p16 = f.V, f.V16
	}
	if p16 != nil {
		return float64(p16[y*f.UVStride+x])
	}
	return float64(p8[y*f.UVStride+x])
}

func isMono(f *Frame) bool { return f.U == nil && f.U16 == nil }

// ---- float reference (independent of the implementation's tables) ----

type refMat struct {
	kind   string // "ycbcr", "identity", "ycgco"
	kr, kb float64
}

func refMatrix(f *Frame) refMat {
	m := f.Color.Matrix
	sub := f.ChromaShiftX != 0 || f.ChromaShiftY != 0
	if m == 12 || m == 13 {
		switch f.Color.Primaries {
		case 1:
			m = 1
		case 4:
			m = 4
		case 5, 6:
			m = 6
		case 7:
			m = 7
		case 9:
			m = 9
		}
	}
	switch m {
	case 0:
		if !sub {
			return refMat{kind: "identity"}
		}
	case 8:
		return refMat{kind: "ycgco"}
	case 1:
		return refMat{"ycbcr", 0.2126, 0.0722}
	case 4:
		return refMat{"ycbcr", 0.30, 0.11}
	case 5, 6:
		return refMat{"ycbcr", 0.299, 0.114}
	case 7:
		return refMat{"ycbcr", 0.212, 0.087}
	case 9, 10:
		return refMat{"ycbcr", 0.2627, 0.0593}
	}
	if f.Height >= 720 {
		return refMat{"ycbcr", 0.2126, 0.0722}
	}
	return refMat{"ycbcr", 0.299, 0.114}
}

// refRGB converts float codes to 8-bit RGB per H.273 (not rounded).
func refRGB(f *Frame, rm refMat, Y, U, V float64) (r, g, b float64) {
	bd := f.BitDepth
	if bd < 8 {
		bd = 8
	}
	mx := math.Ldexp(1, bd) - 1
	mid := math.Ldexp(1, bd-1)
	sc := math.Ldexp(1, bd-8)
	norm := func(v float64, luma bool) float64 {
		if f.Color.FullRange {
			if luma {
				return v / mx
			}
			return (v - mid) / mx
		}
		if luma {
			return (v - 16*sc) / (219 * sc)
		}
		return (v - mid) / (224 * sc)
	}
	if isMono(f) {
		y := norm(Y, true)
		return 255 * y, 255 * y, 255 * y
	}
	switch rm.kind {
	case "identity":
		return 255 * norm(V, true), 255 * norm(Y, true), 255 * norm(U, true)
	case "ycgco":
		y, cg, co := norm(Y, true), norm(U, false), norm(V, false)
		return 255 * (y - cg + co), 255 * (y + cg), 255 * (y - cg - co)
	}
	y, cb, cr := norm(Y, true), norm(U, false), norm(V, false)
	kg := 1 - rm.kr - rm.kb
	r = y + 2*(1-rm.kr)*cr
	g = y - 2*rm.kb*(1-rm.kb)/kg*cb - 2*rm.kr*(1-rm.kr)/kg*cr
	b = y + 2*(1-rm.kb)*cb
	return 255 * r, 255 * g, 255 * b
}

func clampMax(f *Frame, v float64) float64 {
	bd := max(f.BitDepth, 8)
	return math.Min(v, math.Ldexp(1, bd)-1)
}

// bil samples plane p bilinearly at (fx, fy) in sample indices, clamped.
func bil(f *Frame, p int, pw, ph int, fx, fy float64) float64 {
	x0 := math.Floor(fx)
	y0 := math.Floor(fy)
	ax, ay := fx-x0, fy-y0
	cl := func(v, n int) int { return min(max(v, 0), n-1) }
	at := func(x, y int) float64 { return clampMax(f, sample(f, p, cl(x, pw), cl(y, ph))) }
	xi, yi := int(x0), int(y0)
	top := at(xi, yi)*(1-ax) + at(xi+1, yi)*ax
	bot := at(xi, yi+1)*(1-ax) + at(xi+1, yi+1)*ax
	return top*(1-ay) + bot*ay
}

// box averages plane p over [x0,x1) x [y0,y1) (continuous coords, sample
// k covers [k,k+1)), clamping coordinates outside the plane to the edge.
func box(f *Frame, p, pw, ph int, x0, x1, y0, y1 float64) float64 {
	cl := func(v, n int) int { return min(max(v, 0), n-1) }
	wts := func(a, b float64) map[int]float64 {
		m := map[int]float64{}
		for k := int(math.Floor(a)); float64(k) < b; k++ {
			ov := math.Min(b, float64(k+1)) - math.Max(a, float64(k))
			if ov > 0 {
				m[k] += ov / (b - a)
			}
		}
		return m
	}
	var s float64
	for xk, wx := range wts(x0, x1) {
		for yk, wy := range wts(y0, y1) {
			s += wx * wy * clampMax(f, sample(f, p, cl(xk, pw), cl(yk, ph)))
		}
	}
	return s
}

// refScaled computes the float reference of output pixel (ox, oy) for a
// frame drawn into an rw x rh rectangle (1:1 when rw, rh = frame size).
func refScaled(f *Frame, rw, rh, ox, oy int) (r, g, b float64) {
	W, H := f.Width, f.Height
	cw, ch := f.ChromaSize()
	sx, sy := f.ChromaShiftX, f.ChromaShiftY
	boxX, boxY := rw*2 < W, rh*2 < H
	lx0, lx1 := float64(ox)*float64(W)/float64(rw), float64(ox+1)*float64(W)/float64(rw)
	ly0, ly1 := float64(oy)*float64(H)/float64(rh), float64(oy+1)*float64(H)/float64(rh)
	// chroma continuous coords
	cmapX := func(l float64) float64 {
		if sx == 1 {
			return (l + 0.5) / 2
		}
		return l
	}
	cmapY := func(l float64) float64 {
		if sy == 1 {
			return l / 2
		}
		return l
	}
	samp := func(p, pw, ph int, x0, x1, y0, y1 float64, bx, by bool) float64 {
		// separable: box or bilinear per axis
		if !bx && !by {
			return bil(f, p, pw, ph, (x0+x1)/2-0.5, (y0+y1)/2-0.5)
		}
		if bx && by {
			return box(f, p, pw, ph, x0, x1, y0, y1)
		}
		// mixed: integrate the box axis over bilinear samples of the other
		var s float64
		const steps = 0 // not used
		_ = steps
		if bx {
			cl := func(v, n int) int { return min(max(v, 0), n-1) }
			for k := int(math.Floor(x0)); float64(k) < x1; k++ {
				ov := math.Min(x1, float64(k+1)) - math.Max(x0, float64(k))
				if ov > 0 {
					s += ov / (x1 - x0) * bil(f, p, pw, ph, float64(cl(k, pw)), (y0+y1)/2-0.5)
				}
			}
			return s
		}
		cl := func(v, n int) int { return min(max(v, 0), n-1) }
		for k := int(math.Floor(y0)); float64(k) < y1; k++ {
			ov := math.Min(y1, float64(k+1)) - math.Max(y0, float64(k))
			if ov > 0 {
				s += ov / (y1 - y0) * bil(f, p, pw, ph, (x0+x1)/2-0.5, float64(cl(k, ph)))
			}
		}
		return s
	}
	Y := samp(0, W, H, lx0, lx1, ly0, ly1, boxX, boxY)
	U, V := 0.0, 0.0
	if !isMono(f) {
		U = samp(1, cw, ch, cmapX(lx0), cmapX(lx1), cmapY(ly0), cmapY(ly1), boxX, boxY)
		V = samp(2, cw, ch, cmapX(lx0), cmapX(lx1), cmapY(ly0), cmapY(ly1), boxX, boxY)
	}
	return refRGB(f, refMatrix(f), Y, U, V)
}

func round8(v float64) int { return int(math.Min(math.Max(math.Floor(v+0.5), 0), 255)) }

// compareRef checks img (rect r drawn) against the float reference.
func compareRef(t *testing.T, name string, f *Frame, img *image.RGBA, r image.Rectangle, tol int) {
	t.Helper()
	bad := 0
	clip := r.Intersect(img.Rect)
	for y := clip.Min.Y; y < clip.Max.Y; y++ {
		for x := clip.Min.X; x < clip.Max.X; x++ {
			rr, gg, bb := refScaled(f, r.Dx(), r.Dy(), x-r.Min.X, y-r.Min.Y)
			want := [3]int{round8(rr), round8(gg), round8(bb)}
			p := img.Pix[img.PixOffset(x, y):]
			for c := 0; c < 3; c++ {
				if d := int(p[c]) - want[c]; d > tol || d < -tol {
					if bad < 5 {
						t.Errorf("%s: pixel (%d,%d) ch %d = %d, want %d (ref %.3f %.3f %.3f)", name, x, y, c, p[c], want[c], rr, gg, bb)
					}
					bad++
				}
			}
			if p[3] != 255 {
				t.Fatalf("%s: alpha %d at (%d,%d)", name, p[3], x, y)
			}
		}
	}
	if bad > 0 {
		t.Errorf("%s: %d channel mismatches", name, bad)
	}
}

func randFill(rng *rand.Rand, bd int) func(p, x, y int) int {
	mx := 1<<max(bd, 8) - 1
	return func(p, x, y int) int { return rng.Intn(mx + 1) }
}

// smoothFill makes natural-ish content (gradients + noise) within range.
func smoothFill(rng *rand.Rand, bd int) func(p, x, y int) int {
	sc := 1 << (max(bd, 8) - 8)
	ph := rng.Float64() * 6
	return func(p, x, y int) int {
		v := 128 + 90*math.Sin(float64(x)*0.13+float64(p)*2+ph)*math.Cos(float64(y)*0.07+ph) + rng.Float64()*20 - 10
		return int(math.Max(0, math.Min(255, v))) * sc
	}
}

var allMatrices = []media.MatrixCoefficients{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 99}

// ---- tests ----

func TestYUVKnownValues(t *testing.T) {
	type tc struct {
		m       media.MatrixCoefficients
		full    bool
		y, u, v int
		want    [3]byte
	}
	cases := []tc{
		{1, false, 16, 128, 128, [3]byte{0, 0, 0}},
		{1, false, 235, 128, 128, [3]byte{255, 255, 255}},
		{1, false, 126, 128, 128, [3]byte{128, 128, 128}}, // 16 + 219*128/255 = 125.9
		{6, false, 16, 128, 128, [3]byte{0, 0, 0}},
		{6, false, 235, 128, 128, [3]byte{255, 255, 255}},
		{9, false, 235, 128, 128, [3]byte{255, 255, 255}},
		{1, true, 0, 128, 128, [3]byte{0, 0, 0}},
		{1, true, 255, 128, 128, [3]byte{255, 255, 255}},
		{1, true, 128, 128, 128, [3]byte{128, 128, 128}},
		{6, true, 255, 128, 128, [3]byte{255, 255, 255}},
		// BT.709 limited 75% / 100% bars (ITU-R BT.709 / SMPTE RP 219 codes).
		{1, false, 63, 102, 240, [3]byte{255, 0, 0}},
		{1, false, 173, 42, 26, [3]byte{0, 255, 0}},
		{1, false, 32, 240, 118, [3]byte{0, 0, 255}},
		// BT.601 limited 100% primaries.
		{6, false, 81, 90, 240, [3]byte{255, 0, 0}},
		{6, false, 145, 54, 34, [3]byte{0, 255, 0}},
		{6, false, 41, 240, 110, [3]byte{0, 0, 255}},
		// identity (4:4:4): V=R, Y=G, U=B
		{0, true, 10, 20, 30, [3]byte{30, 10, 20}},
		{0, false, 235, 16, 126, [3]byte{128, 255, 0}},
		// YCgCo full: Y=128 Cg=128 Co=128 -> grey
		{8, true, 128, 128, 128, [3]byte{128, 128, 128}},
	}
	for _, c := range cases {
		for _, sub := range [][2]int{{0, 0}, {1, 1}} {
			if c.m == 0 && sub[0] != 0 {
				continue
			}
			sp := frameSpec{w: 4, h: 4, bd: 8, sx: sub[0], sy: sub[1], matrix: c.m, full: c.full}
			f := newFrame(sp, func(p, x, y int) int { return [3]int{c.y, c.u, c.v}[p] })
			img := image.NewRGBA(image.Rect(0, 0, 4, 4))
			ToRGBA(img, f)
			got := [3]byte{img.Pix[0], img.Pix[1], img.Pix[2]}
			tol := 0
			if c.y != 16 && c.y != 235 && c.y != 0 && c.y != 255 && c.u != 128 {
				tol = 2 // coded primaries are rounded codes
			}
			for i := 0; i < 3; i++ {
				if d := int(got[i]) - int(c.want[i]); d > tol || d < -tol {
					t.Errorf("matrix %d full %v sub %v yuv(%d,%d,%d) = %v, want %v", c.m, c.full, sub, c.y, c.u, c.v, got, c.want)
					break
				}
			}
			// 10 and 12-bit versions of the same codes give the same result.
			for _, bd := range []int{10, 12} {
				sp.bd = bd
				sh := bd - 8
				f2 := newFrame(sp, func(p, x, y int) int { return [3]int{c.y, c.u, c.v}[p] << sh })
				if c.full && c.y == 255 {
					f2 = newFrame(sp, func(p, x, y int) int {
						if p == 0 {
							return 1<<bd - 1
						}
						return [3]int{c.y, c.u, c.v}[p] << sh
					})
				}
				img2 := image.NewRGBA(image.Rect(0, 0, 4, 4))
				ToRGBA(img2, f2)
				for i := 0; i < 3; i++ {
					if d := int(img2.Pix[i]) - int(got[i]); d > 1 || d < -1 {
						t.Errorf("bd %d matrix %d full %v: %v vs 8-bit %v", bd, c.m, c.full, img2.Pix[:3], got)
						break
					}
				}
			}
		}
	}
}

// TestYUVPrimariesRoundTrip: RGB -> YUV codes (float, rounded) -> ToRGBA
// returns the RGB within the code rounding error, for every matrix/range.
func TestYUVPrimariesRoundTrip(t *testing.T) {
	colors := [][3]float64{{0, 0, 0}, {1, 1, 1}, {1, 0, 0}, {0, 1, 0}, {0, 0, 1}, {1, 1, 0}, {0, 1, 1}, {1, 0, 1}, {0.5, 0.5, 0.5}, {0.25, 0.6, 0.9}}
	for _, m := range []media.MatrixCoefficients{1, 4, 5, 6, 7, 9, 10} {
		rm := refMatrix(&Frame{Color: media.ColorInfo{Matrix: m}, Height: 100})
		for _, full := range []bool{false, true} {
			for _, bd := range []int{8, 10, 12} {
				for _, c := range colors {
					kg := 1 - rm.kr - rm.kb
					y := rm.kr*c[0] + kg*c[1] + rm.kb*c[2]
					pb := (c[2] - y) / (2 * (1 - rm.kb))
					pr := (c[0] - y) / (2 * (1 - rm.kr))
					sc := math.Ldexp(1, bd-8)
					mx := math.Ldexp(1, bd) - 1
					var Y, U, V int
					if full {
						Y = int(math.Round(mx * y))
						U = int(math.Round(mx*pb + math.Ldexp(1, bd-1)))
						V = int(math.Round(mx*pr + math.Ldexp(1, bd-1)))
						U, V = min(U, int(mx)), min(V, int(mx))
					} else {
						Y = int(math.Round(sc * (219*y + 16)))
						U = int(math.Round(sc * (224*pb + 128)))
						V = int(math.Round(sc * (224*pr + 128)))
					}
					sp := frameSpec{w: 2, h: 2, bd: bd, sx: 1, sy: 1, matrix: m, full: full}
					f := newFrame(sp, func(p, x, yy int) int { return [3]int{Y, U, V}[p] })
					img := image.NewRGBA(image.Rect(0, 0, 2, 2))
					ToRGBA(img, f)
					tol := 2
					if bd > 8 {
						tol = 1
					}
					for i := 0; i < 3; i++ {
						want := int(math.Round(255 * c[i]))
						if d := int(img.Pix[i]) - want; d > tol || d < -tol {
							t.Errorf("m%d full=%v bd%d rgb %v: got %v", m, full, bd, c, img.Pix[:3])
							break
						}
					}
				}
			}
		}
	}
}

func TestYUVAgainstFloatReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	subs := [][2]int{{1, 1}, {1, 0}, {0, 0}, {0, 1}}
	for _, m := range allMatrices {
		for _, full := range []bool{false, true} {
			for _, bd := range []int{8, 10, 12} {
				for _, sub := range subs {
					for _, mono := range []bool{false, true} {
						w, h := 7+rng.Intn(12), 5+rng.Intn(12)
						if m == 2 && rng.Intn(4) == 0 {
							h = 720 // unspecified-matrix HD rule
							w = 3
						}
						sp := frameSpec{w: w, h: h, bd: bd, sx: sub[0], sy: sub[1], ypad: rng.Intn(5), cpad: rng.Intn(5), mono: mono, matrix: m, full: full, primaries: rng.Intn(10)}
						fill := randFill(rng, bd)
						if rng.Intn(2) == 0 {
							fill = smoothFill(rng, bd)
						}
						f := newFrame(sp, fill)
						img := image.NewRGBA(image.Rect(0, 0, w, h))
						ToRGBA(img, f)
						name := fmt.Sprintf("m%d full=%v bd%d sub%v mono=%v %dx%d", m, full, bd, sub, mono, w, h)
						compareRef(t, name, f, img, img.Rect, 1)
					}
				}
			}
		}
	}
}

func TestYUV10vs8Bit(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for _, m := range []media.MatrixCoefficients{1, 6, 9, 0, 8} {
		for _, full := range []bool{false, true} {
			sp := frameSpec{w: 33, h: 17, bd: 8, sx: 1, sy: 1, matrix: m, full: full}
			if m == 0 {
				sp.sx, sp.sy = 0, 0
			}
			codes := make(map[[3]int]int)
			fill := func(p, x, y int) int {
				k := [3]int{p, x, y}
				if v, ok := codes[k]; ok {
					return v
				}
				v := rng.Intn(256)
				codes[k] = v
				return v
			}
			f8 := newFrame(sp, fill)
			for _, bd := range []int{10, 12} {
				sp.bd = bd
				f16 := newFrame(sp, func(p, x, y int) int { return fill(p, x, y) << (bd - 8) })
				a := image.NewRGBA(image.Rect(0, 0, 33, 17))
				b := image.NewRGBA(image.Rect(0, 0, 33, 17))
				ToRGBA(a, f8)
				ToRGBA(b, f16)
				for i := range a.Pix {
					d := int(a.Pix[i]) - int(b.Pix[i])
					// Full range scales by 2^bd-1, so codes << n are not
					// exactly the same value; allow 1.
					if d != 0 && (!full || d > 1 || d < -1) {
						t.Fatalf("m%d full=%v bd%d: byte %d: 8-bit %d vs %d", m, full, bd, i, a.Pix[i], b.Pix[i])
					}
				}
			}
		}
	}
}

// TestYUVChromaSiting places one chroma impulse and checks the MPEG-2
// weights: horizontally co-sited (even columns exact, odd columns half),
// vertically centred (3/4, 1/4).
func TestYUVChromaSiting(t *testing.T) {
	const w, h = 8, 8
	sp := frameSpec{w: w, h: h, bd: 8, sx: 1, sy: 1, matrix: 1, full: true}
	f := newFrame(sp, func(p, x, y int) int {
		if p == 1 && x == 1 && y == 1 {
			return 128 + 64
		}
		if p == 0 {
			return 64
		}
		return 128
	})
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	ToRGBA(img, f)
	// B = Y + 1.8556*(U-128) in full range: deltaB = 1.8556*64*weight
	wantW := func(x, y int) float64 {
		wx := map[int]float64{1: 0.5, 2: 1, 3: 0.5}[x]
		wy := map[int]float64{1: 0.25, 2: 0.75, 3: 0.75, 4: 0.25}[y]
		return wx * wy
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			b := float64(img.Pix[img.PixOffset(x, y)+2])
			want := 64 + 1.8556*64*wantW(x, y)
			if math.Abs(b-want) > 1 {
				t.Errorf("(%d,%d): B=%v want %.2f", x, y, b, want)
			}
		}
	}
}

func TestYUVOddSizesStridesAndClip(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 60; i++ {
		w, h := 1+rng.Intn(23), 1+rng.Intn(23)
		bd := []int{8, 10}[rng.Intn(2)]
		sp := frameSpec{w: w, h: h, bd: bd, sx: rng.Intn(2), sy: rng.Intn(2), ypad: rng.Intn(9), cpad: rng.Intn(9), matrix: 1}
		f := newFrame(sp, smoothFill(rng, bd))
		// dst smaller than the frame, at a non-zero origin, inside a larger buffer.
		big := image.NewRGBA(image.Rect(-5, -5, 40, 40))
		for j := range big.Pix {
			big.Pix[j] = 0x5a
		}
		sub := image.Rect(rng.Intn(10)-3, rng.Intn(10)-3, rng.Intn(30), rng.Intn(30)).Intersect(big.Rect)
		dst := big.SubImage(sub).(*image.RGBA)
		ToRGBA(dst, f)
		frameAt := image.Rect(0, 0, w, h).Add(dst.Rect.Min)
		for y := big.Rect.Min.Y; y < big.Rect.Max.Y; y++ {
			for x := big.Rect.Min.X; x < big.Rect.Max.X; x++ {
				p := image.Pt(x, y)
				in := p.In(dst.Rect) && p.In(frameAt)
				a := big.Pix[big.PixOffset(x, y)+3]
				if in != (a == 255) {
					t.Fatalf("case %d: pixel %v written=%v want %v (dst %v)", i, p, a == 255, in, dst.Rect)
				}
			}
		}
		if !dst.Rect.Empty() {
			compareRef(t, fmt.Sprintf("clip case %d", i), f, dst, frameAt, 1)
		}
	}
}

func TestYUVBadFramesNoPanic(t *testing.T) {
	good := func() *Frame {
		return newFrame(frameSpec{w: 16, h: 16, bd: 8, sx: 1, sy: 1, matrix: 1}, func(p, x, y int) int { return 100 })
	}
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	written := func() bool { return img.Pix[3] == 255 }
	reset := func() { clear(img.Pix) }
	muts := map[string]func(f *Frame){
		"nil Y":        func(f *Frame) { f.Y = nil },
		"short Y":      func(f *Frame) { f.Y = f.Y[:len(f.Y)-1] },
		"small stride": func(f *Frame) { f.YStride = 15 },
		"neg stride":   func(f *Frame) { f.YStride = -16 },
		"zero size":    func(f *Frame) { f.Width = 0 },
		"huge size":    func(f *Frame) { f.Width, f.Height = 1<<30, 1<<30 },
		"bd 16":        func(f *Frame) { f.BitDepth = 16 },
		"bd10 no Y16":  func(f *Frame) { f.BitDepth = 10 },
	}
	for name, mu := range muts {
		f := good()
		mu(f)
		reset()
		ToRGBA(img, f)
		ToRGBAScaled(img, image.Rect(0, 0, 9, 7), f)
		if written() {
			t.Errorf("%s: wrote pixels", name)
		}
	}
	// Chroma problems: rendered as grey.
	greyMuts := map[string]func(f *Frame){
		"nil U":         func(f *Frame) { f.U = nil },
		"short V":       func(f *Frame) { f.V = f.V[:3] },
		"small cstride": func(f *Frame) { f.UVStride = 2 },
		"shift 2":       func(f *Frame) { f.ChromaShiftX = 2 },
		"shift -1":      func(f *Frame) { f.ChromaShiftY = -1 },
	}
	for name, mu := range greyMuts {
		f := good()
		mu(f)
		for _, scaled := range []bool{false, true} {
			reset()
			if scaled {
				ToRGBAScaled(img, image.Rect(0, 0, 16, 16).Add(image.Pt(0, 0)).Inset(0), f)
				ToRGBAScaled(img, image.Rect(0, 0, 11, 13), f)
			} else {
				ToRGBA(img, f)
			}
			p := img.Pix[:4]
			if p[3] != 255 || p[0] != p[1] || p[1] != p[2] {
				t.Errorf("%s scaled=%v: pixel %v, want grey", name, scaled, p)
			}
		}
	}
	// nil / bad destinations
	ToRGBA(nil, good())
	ToRGBA(&image.RGBA{}, good())
	ToRGBA(&image.RGBA{Rect: image.Rect(0, 0, 10, 10), Stride: 40, Pix: make([]byte, 100)}, good())
	ToRGBAScaled(nil, image.Rect(0, 0, 4, 4), good())
	ToRGBAScaled(&image.RGBA{Rect: image.Rect(0, 0, 10, 10), Stride: 4, Pix: make([]byte, 400)}, image.Rect(0, 0, 4, 4), good())
	ToRGBA(img, nil)
	ToRGBAScaled(img, image.Rect(0, 0, 1<<30, 4), good())
	ToRGBAScaled(img, image.Rect(5, 5, 5, 9), good())
}

// TestYUVScaled1to1 checks the filter path at 1:1 equals ToRGBA exactly.
func TestYUVScaled1to1(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	for i := 0; i < 40; i++ {
		w, h := 1+rng.Intn(40), 1+rng.Intn(40)
		bd := []int{8, 10, 12}[rng.Intn(3)]
		sp := frameSpec{w: w, h: h, bd: bd, sx: rng.Intn(2), sy: rng.Intn(2), ypad: rng.Intn(4), cpad: rng.Intn(4), matrix: allMatrices[rng.Intn(len(allMatrices))], full: rng.Intn(2) == 0, mono: rng.Intn(5) == 0}
		f := newFrame(sp, randFill(rng, bd))
		a := image.NewRGBA(image.Rect(0, 0, w, h))
		b := image.NewRGBA(image.Rect(0, 0, w, h))
		ToRGBA(a, f)
		var s yuvSrc
		if !s.init(f) {
			t.Fatal("init")
		}
		s.scale(b, b.Rect, b.Rect)
		for j := range a.Pix {
			if a.Pix[j] != b.Pix[j] {
				t.Fatalf("case %d (%+v): byte %d: ToRGBA %d vs filter %d", i, sp, j, a.Pix[j], b.Pix[j])
			}
		}
		// Public API at 1:1 with an offset rectangle.
		c := image.NewRGBA(image.Rect(0, 0, w+3, h+2))
		ToRGBAScaled(c, image.Rect(3, 2, w+3, h+2), f)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				if a.RGBAAt(x, y) != c.RGBAAt(x+3, y+2) {
					t.Fatalf("case %d: offset 1:1 mismatch at %d,%d", i, x, y)
				}
			}
		}
	}
}

func TestYUVScaledAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for i := 0; i < 120; i++ {
		w, h := 2+rng.Intn(50), 2+rng.Intn(50)
		bd := []int{8, 10, 12}[rng.Intn(3)]
		sp := frameSpec{w: w, h: h, bd: bd, sx: rng.Intn(2), sy: rng.Intn(2), ypad: rng.Intn(4), cpad: rng.Intn(4), matrix: []media.MatrixCoefficients{1, 6, 9, 0, 8}[rng.Intn(5)], full: rng.Intn(2) == 0, mono: rng.Intn(6) == 0}
		f := newFrame(sp, smoothFill(rng, bd))
		rw, rh := 1+rng.Intn(3*w), 1+rng.Intn(3*h)
		if rng.Intn(3) == 0 {
			rw, rh = 1+rng.Intn(max(w/3, 1)), 1+rng.Intn(max(h/3, 1)) // box filter
		}
		r := image.Rect(0, 0, rw, rh).Add(image.Pt(rng.Intn(20)-10, rng.Intn(20)-10))
		big := image.NewRGBA(image.Rect(-3, -3, 60, 60))
		dst := big.SubImage(image.Rect(0, 0, 40+rng.Intn(20), 40+rng.Intn(20))).(*image.RGBA)
		ToRGBAScaled(dst, r, f)
		clip := r.Intersect(dst.Rect)
		for y := big.Rect.Min.Y; y < big.Rect.Max.Y; y++ {
			for x := big.Rect.Min.X; x < big.Rect.Max.X; x++ {
				a := big.Pix[big.PixOffset(x, y)+3]
				if image.Pt(x, y).In(clip) != (a == 255) {
					t.Fatalf("case %d: pixel %d,%d written=%v, clip %v", i, x, y, a == 255, clip)
				}
			}
		}
		compareRef(t, fmt.Sprintf("scaled case %d %+v -> %v", i, sp, r), f, dst, r, 1)
	}
}

func TestYUVScaledFlatColor(t *testing.T) {
	sp := frameSpec{w: 37, h: 23, bd: 10, sx: 1, sy: 1, matrix: 1}
	f := newFrame(sp, func(p, x, y int) int { return [3]int{500, 300, 700}[p] })
	ref := image.NewRGBA(image.Rect(0, 0, 1, 1))
	ToRGBA(ref, f)
	want := ref.RGBAAt(0, 0)
	for _, sz := range [][2]int{{1, 1}, {2, 3}, {10, 7}, {18, 11}, {19, 12}, {36, 22}, {38, 24}, {100, 61}, {500, 3}} {
		img := image.NewRGBA(image.Rect(0, 0, sz[0], sz[1]))
		ToRGBAScaled(img, img.Rect, f)
		for y := 0; y < sz[1]; y++ {
			for x := 0; x < sz[0]; x++ {
				if img.RGBAAt(x, y) != want {
					t.Fatalf("size %v: (%d,%d) %v want %v", sz, x, y, img.RGBAAt(x, y), want)
				}
			}
		}
	}
}

func TestYUVBoxAverage(t *testing.T) {
	// 2x2 luma checkerboard 0/255 full range scaled 8x down averages.
	sp := frameSpec{w: 32, h: 32, bd: 8, sx: 1, sy: 1, matrix: 1, full: true}
	f := newFrame(sp, func(p, x, y int) int {
		if p != 0 {
			return 128
		}
		return 255 * ((x + y) & 1)
	})
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	ToRGBAScaled(img, img.Rect, f)
	for i := 0; i < len(img.Pix); i += 4 {
		if d := int(img.Pix[i]) - 128; d < -1 || d > 1 {
			t.Fatalf("box average %v", img.Pix[i:i+4])
		}
	}
}

func TestYUVParallelMatchesSerial(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	sp := frameSpec{w: 641, h: 363, bd: 10, sx: 1, sy: 1, ypad: 7, cpad: 3, matrix: 9}
	f := newFrame(sp, smoothFill(rng, 10))
	a := image.NewRGBA(image.Rect(0, 0, 641, 363))
	ToRGBA(a, f)
	var s yuvSrc
	s.init(f)
	b := image.NewRGBA(a.Rect)
	s.rows1to1(b, image.Point{}, 0, 641, 0, 363)
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			t.Fatalf("parallel differs at byte %d", i)
		}
	}
	c := image.NewRGBA(image.Rect(0, 0, 500, 300))
	ToRGBAScaled(c, c.Rect, f)
	compareRef(t, "parallel scaled", f, c, c.Rect, 1)
}

func TestYUVNoAllocs(t *testing.T) {
	if yuvRace {
		t.Skip("allocation counts are unreliable under -race")
	}
	sp := frameSpec{w: 64, h: 64, bd: 8, sx: 1, sy: 1, matrix: 1}
	f := newFrame(sp, func(p, x, y int) int { return x + y })
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if n := testing.AllocsPerRun(20, func() { ToRGBA(img, f) }); n > 0 {
		t.Errorf("ToRGBA allocs %v", n)
	}
	if n := testing.AllocsPerRun(20, func() { ToRGBAScaled(img, image.Rect(0, 0, 50, 40), f) }); n > 0 {
		t.Errorf("ToRGBAScaled allocs %v", n)
	}
}

// TestYUVKernelRange checks the clamp table covers every kernel result for
// in-range inputs (the kernel is affine, so the corners bound it).
func TestYUVKernelRange(t *testing.T) {
	for _, m := range allMatrices {
		for _, full := range []bool{false, true} {
			for _, bd := range []int{8, 10, 12} {
				for _, sub := range []bool{false, true} {
					c := makeCoefs(media.ColorInfo{Matrix: m, FullRange: full}, 480, bd, sub)
					mx := (1<<bd - 1) << baseFrac
					for corner := 0; corner < 8; corner++ {
						in := [3]int{}
						for k := 0; k < 3; k++ {
							if corner>>k&1 == 1 {
								in[k] = mx
							}
						}
						ks := [3]int{c.kr, c.kg, c.kb}
						for row := 0; row < 3; row++ {
							v := (c.m[3*row]*in[0]+c.m[3*row+1]*in[1]+c.m[3*row+2]*in[2]+ks[row])>>fixBits - clampBias
							if v < -clampBias || v >= clampLen-clampBias {
								t.Errorf("m%d full=%v bd%d: corner %v row %d result %d outside clamp table", m, full, bd, in, row, v)
							}
							if s := c.m[3*row]*in[0] + c.m[3*row+1]*in[1] + c.m[3*row+2]*in[2] + ks[row]; s > math.MaxInt32 || s < math.MinInt32 {
								t.Errorf("m%d full=%v bd%d: int32 overflow %d", m, full, bd, s)
							}
						}
						if v := (c.monoCy*in[0]+c.monoK)>>fixBits - clampBias; v < -clampBias || v >= clampLen-clampBias {
							t.Errorf("mono out of range %d", v)
						}
					}
				}
			}
		}
	}
}
