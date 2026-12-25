package filter

import (
	"image"
	"image/color"
	"math"
	"testing"
)

// refColorMatrix is the direct float64 reference implementation of ColorMatrix.
func refColorMatrix(src *image.RGBA, r image.Rectangle, m [20]float64) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() {
		return dst
	}
	for i, v := range m {
		if v != v || math.IsInf(v, 0) {
			m[i] = 0
		}
	}
	apply := func(cr, cg, cb, ca float64) (uint8, uint8, uint8, uint8) {
		nr := m[0]*cr + m[1]*cg + m[2]*cb + m[3]*ca + m[4]
		ng := m[5]*cr + m[6]*cg + m[7]*cb + m[8]*ca + m[9]
		nb := m[10]*cr + m[11]*cg + m[12]*cb + m[13]*ca + m[14]
		na := m[15]*cr + m[16]*cg + m[17]*cb + m[18]*ca + m[19]
		return premul8(nr, ng, nb, na)
	}
	tr, tg, tb, ta := apply(0, 0, 0, 0)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			pr, pg, pb, pa := at(src, x, y, EdgeNone)
			var o0, o1, o2, o3 uint8
			if pa == 0 {
				o0, o1, o2, o3 = tr, tg, tb, ta
			} else {
				o0, o1, o2, o3 = apply(unpremul(pr, pg, pb, pa))
			}
			dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2], dst.Pix[di+3] = o0, o1, o2, o3
			di += 4
		}
	}
	return dst
}

// colorTestImage has opaque, semi-transparent, and transparent premultiplied
// pixels covering the full RGB and alpha range, with a non-zero origin.
func colorTestImage() *image.RGBA {
	r := image.Rect(10, 20, 170, 140)
	img := image.NewRGBA(r)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			var a uint8
			switch (x + y) % 5 {
			case 0:
				a = 0
			case 1, 2:
				a = 255
			case 3:
				a = uint8((x*7+y*13)%254 + 1)
			case 4:
				a = 128
			}
			ur := uint8((x * 17) & 255)
			ug := uint8((y * 23) & 255)
			ub := uint8(((x + y) * 31) & 255)
			pr := uint8((uint32(ur)*uint32(a) + 127) / 255)
			pg := uint8((uint32(ug)*uint32(a) + 127) / 255)
			pb := uint8((uint32(ub)*uint32(a) + 127) / 255)
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = pr, pg, pb, a
		}
	}
	return img
}

func TestColorMatrixFastPathsMatchFloat(t *testing.T) {
	src := colorTestImage()
	cases := []struct {
		name string
		m    [20]float64
	}{
		{"identity", IdentityMatrix},
		{"brightness0", Brightness(0)},
		{"brightness0.5", Brightness(0.5)},
		{"brightness1", Brightness(1)},
		{"brightness1.7", Brightness(1.7)},
		{"brightness100", Brightness(100)},
		{"contrast0", Contrast(0)},
		{"contrast0.6", Contrast(0.6)},
		{"contrast1", Contrast(1)},
		{"contrast1.8", Contrast(1.8)},
		{"grayscale0", Grayscale(0)},
		{"grayscale0.5", Grayscale(0.5)},
		{"grayscale1", Grayscale(1)},
		{"sepia0", Sepia(0)},
		{"sepia0.7", Sepia(0.7)},
		{"sepia1", Sepia(1)},
		{"saturate0", Saturate(0)},
		{"saturate0.5", Saturate(0.5)},
		{"saturate1", Saturate(1)},
		{"saturate1.8", Saturate(1.8)},
		{"saturate3", Saturate(3)},
		{"hue0", HueRotate(0)},
		{"hue45", HueRotate(45)},
		{"hue180", HueRotate(180)},
		{"hue360", HueRotate(360)},
		{"invert0", Invert(0)},
		{"invert0.5", Invert(0.5)},
		{"invert1", Invert(1)},
		{"opacity0", Opacity(0)},
		{"opacity0.5", Opacity(0.5)},
		{"opacity1", Opacity(1)},
		{"luminanceToAlpha", LuminanceToAlphaMatrix()},
		{"fused-brightness0-invert1", MulColorMatrix(Invert(1), Brightness(0))},
		{"fused-gray-contrast", MulColorMatrix(Contrast(1.4), Grayscale(1))},
		{"fused-opacity0.5-brightness0.8", MulColorMatrix(Brightness(0.8), Opacity(0.5))},
		{"fused-brightness2-opacity0.5", MulColorMatrix(Opacity(0.5), Brightness(2))},
		{"fused-opacity0.5-saturate1.8", MulColorMatrix(Saturate(1.8), Opacity(0.5))},
		{"fused-opacity0.3-contrast1.6", MulColorMatrix(Contrast(1.6), Opacity(0.3))},
		{"fused-opacity0.7-hue90", MulColorMatrix(HueRotate(90), Opacity(0.7))},
		{"fused-opacity0-brightness0.8", MulColorMatrix(Brightness(0.8), Opacity(0))},
		{"alphaOffset", [20]float64{1, 0, 0, 0, 0.2, 0, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0.3}},
	}
	// Test both exact bounds and enlarged bounds (out-of-bounds pixels).
	for _, r := range []image.Rectangle{src.Rect, src.Rect.Inset(-4)} {
		for _, tc := range cases {
			want := refColorMatrix(src, r, tc.m)
			got := ColorMatrix(src, r, tc.m)
			worst := 0
			for i := range got.Pix {
				d := int(got.Pix[i]) - int(want.Pix[i])
				worst = max(worst, d, -d)
				if i%4 == 3 && (got.Pix[i-1] > got.Pix[i] || got.Pix[i-2] > got.Pix[i] || got.Pix[i-3] > got.Pix[i]) {
					t.Fatalf("%s rect %v: not premultiplied at %d", tc.name, r, i/4)
				}
			}
			if worst > 1 {
				t.Errorf("%s rect %v: max diff %d > 1", tc.name, r, worst)
			}
			if r == src.Rect {
				ip := Copy(src, r)
				ColorMatrixInPlace(ip, tc.m)
				for i := range ip.Pix {
					if ip.Pix[i] != got.Pix[i] {
						t.Errorf("%s in-place differs at byte %d: %d vs %d", tc.name, i, ip.Pix[i], got.Pix[i])
						break
					}
				}
			}
		}
	}
	// Identity and unit-cube predicates.
	if !IsIdentityMatrix(IdentityMatrix) || !IsIdentityMatrix(Brightness(1)) || !IsIdentityMatrix(HueRotate(360)) {
		t.Error("IsIdentityMatrix missed identity")
	}
	if IsIdentityMatrix(Brightness(0.9)) || IsIdentityMatrix(Opacity(0.5)) {
		t.Error("IsIdentityMatrix false positive")
	}
	if !MatrixInUnitCube(Brightness(0.5)) || !MatrixInUnitCube(Grayscale(1)) || !MatrixInUnitCube(Invert(1)) {
		t.Error("MatrixInUnitCube false negative")
	}
	if MatrixInUnitCube(Brightness(2)) || MatrixInUnitCube(Contrast(1.5)) || MatrixInUnitCube(Saturate(2)) {
		t.Error("MatrixInUnitCube false positive")
	}
}

func TestHostileFilterInputs(t *testing.T) {
	nanMat := IdentityMatrix
	nanMat[0] = math.NaN()
	if IsIdentityMatrix(nanMat) {
		t.Fatal("IsIdentityMatrix returned true for NaN matrix")
	}
	if MatrixInUnitCube(nanMat) {
		t.Fatal("MatrixInUnitCube returned true for NaN matrix")
	}
	infMat := IdentityMatrix
	infMat[4] = math.Inf(1)
	if IsIdentityMatrix(infMat) || MatrixInUnitCube(infMat) {
		t.Fatal("predicates returned true for Inf matrix")
	}

	// Hostile tiny/shifted/disjoint rects and edge modes must never panic.
	tiny := image.NewRGBA(image.Rect(100, 100, 101, 101))
	tiny.Pix[0], tiny.Pix[1], tiny.Pix[2], tiny.Pix[3] = 200, 150, 100, 200
	rects := []image.Rectangle{
		image.Rect(100, 100, 101, 101),
		image.Rect(98, 98, 103, 103),
		image.Rect(200, 200, 210, 210),
		image.Rect(0, 0, 65, 65),
	}
	for _, edge := range []EdgeMode{EdgeNone, EdgeDuplicate, EdgeWrap} {
		for _, r := range rects {
			for _, sd := range []float64{0, 0.5, 1.5, 4, 40, math.NaN(), math.Inf(1)} {
				out := GaussianBlur(tiny, r, sd, sd, edge)
				if out == nil {
					t.Fatalf("GaussianBlur returned nil for r=%v sd=%v edge=%v", r, sd, edge)
				}
			}
			_ = ColorMatrix(tiny, r, nanMat)
			_ = ColorMatrix(tiny, r, infMat)
			_ = DropShadow(tiny, r, math.NaN(), math.Inf(1), 4, color.NRGBA{0, 0, 0, 200})
		}
	}
}

// refDropShadow is the float64 reference implementation of DropShadow.
func refDropShadow(src *image.RGBA, r image.Rectangle, dx, dy, stdDev float64, c color.NRGBA) *image.RGBA {
	dst := newRGBA(r)
	if dst.Rect.Empty() || src == nil {
		return dst
	}
	ox, oy := roundOff(dx), roundOff(dy)
	m := BlurMargin(stdDev)
	sr := r.Sub(image.Pt(ox, oy))
	ar := sr.Inset(-m)
	mask := image.NewAlpha(ar)
	in := ar.Intersect(src.Rect)
	for y := in.Min.Y; y < in.Max.Y; y++ {
		for x := in.Min.X; x < in.Max.X; x++ {
			mask.SetAlpha(x, y, color.Alpha{A: src.RGBAAt(x, y).A})
		}
	}
	if p := makePlan(stdDev); !p.none() {
		blurAlphaFull(mask, p)
	}
	cr, cg, cb, ca := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255, float64(c.A)/255
	for y := r.Min.Y; y < r.Max.Y; y++ {
		di := dst.PixOffset(r.Min.X, y)
		for x := r.Min.X; x < r.Max.X; x++ {
			sa := float64(mask.AlphaAt(x-ox, y-oy).A) / 255 * ca
			shR, shG, shB, shA := cr*sa, cg*sa, cb*sa, sa
			pr, pg, pb, pa := at(src, x, y, EdgeNone)
			fa := float64(pa) / 255
			dst.Pix[di] = to8(float64(pr)/255 + shR*(1-fa))
			dst.Pix[di+1] = to8(float64(pg)/255 + shG*(1-fa))
			dst.Pix[di+2] = to8(float64(pb)/255 + shB*(1-fa))
			dst.Pix[di+3] = to8(fa + shA*(1-fa))
			di += 4
		}
	}
	return dst
}

func TestDropShadowFastPathMatchesRef(t *testing.T) {
	src := blurTestImage(120, 90)
	src.Rect = src.Rect.Add(image.Pt(10, 15))
	cases := []struct {
		dx, dy, sd float64
		col        color.NRGBA
		tol        int
	}{
		{0, 0, 0, color.NRGBA{0, 0, 0, 255}, 1},
		{4, 6, 1.2, color.NRGBA{20, 30, 80, 180}, 1},
		{-5, 3, 6, color.NRGBA{0, 0, 0, 140}, 1},
		{0, 8, 36, color.NRGBA{10, 10, 40, 128}, 1},
		{3, 3, 4, color.NRGBA{255, 0, 0, 0}, 0},
	}
	r := src.Rect.Inset(-12)
	for _, tc := range cases {
		got := DropShadow(src, r, tc.dx, tc.dy, tc.sd, tc.col)
		want := refDropShadow(src, r, tc.dx, tc.dy, tc.sd, tc.col)
		worst := 0
		for i := range got.Pix {
			d := int(got.Pix[i]) - int(want.Pix[i])
			worst = max(worst, d, -d)
			if i%4 == 3 && (got.Pix[i-1] > got.Pix[i] || got.Pix[i-2] > got.Pix[i] || got.Pix[i-3] > got.Pix[i]) {
				t.Fatalf("sd=%v: not premultiplied at %d", tc.sd, i/4)
			}
		}
		if worst > tc.tol {
			t.Errorf("dx=%v dy=%v sd=%v col=%v: max diff %d > %d", tc.dx, tc.dy, tc.sd, tc.col, worst, tc.tol)
		}
	}
}

func BenchmarkColorMatrixSaturate(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{200, 120, 60, 255})
	m := Saturate(1.8)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ColorMatrix(src, r, m)
	}
}

func BenchmarkColorMatrixBrightness(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{200, 120, 60, 255})
	m := Brightness(0.85)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ColorMatrix(src, r, m)
	}
}

func BenchmarkColorMatrixOpacityBrightness(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{200, 120, 60, 255})
	m := MulColorMatrix(Brightness(0.8), Opacity(0.5))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ColorMatrix(src, r, m)
	}
}

func BenchmarkColorMatrixOpacitySaturate(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{200, 120, 60, 255})
	m := MulColorMatrix(Saturate(1.8), Opacity(0.5))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ColorMatrix(src, r, m)
	}
}

func BenchmarkColorMatrixIdentity(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{200, 120, 60, 255})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ColorMatrix(src, r, IdentityMatrix)
	}
}

func BenchmarkDropShadow(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := blurTestImage(512, 512)
	col := color.NRGBA{0, 0, 0, 160}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		DropShadow(src, r, 4, 6, 8, col)
	}
}

func BenchmarkGaussianBlurSmallSigma(b *testing.B) {
	r := image.Rect(0, 0, 512, 512)
	src := solid(r, [4]uint8{100, 100, 100, 200})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		GaussianBlur(src, r, 1.5, 1.5, EdgeNone)
	}
}
