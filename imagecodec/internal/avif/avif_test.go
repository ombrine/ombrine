package avif

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"

	"browser/imagecodec/internal/common"
)

func withFake(t testing.TB) {
	old := decodeAV1
	decodeAV1 = fakeDecode
	fakeCalls = nil
	t.Cleanup(func() { decodeAV1 = old })
}

func mustDecode(t *testing.T, data []byte) image.Image {
	t.Helper()
	m, err := Decode(data, common.Options{})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	cfg, err := DecodeConfig(data, common.Options{})
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if b := m.Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height || b.Min != (image.Point{}) {
		t.Fatalf("image bounds %v, config %dx%d", b, cfg.Width, cfg.Height)
	}
	if cfg.ColorModel != m.ColorModel() {
		t.Fatalf("config color model differs from the image's (%T)", m)
	}
	return m
}

func rgbaAt(m image.Image, x, y int) [4]uint8 {
	switch t := m.(type) {
	case *image.RGBA:
		i := t.PixOffset(x, y)
		return [4]uint8(t.Pix[i : i+4])
	case *image.NRGBA:
		i := t.PixOffset(x, y)
		return [4]uint8(t.Pix[i : i+4])
	case *image.Gray:
		v := t.Pix[t.PixOffset(x, y)]
		return [4]uint8{v, v, v, 255}
	}
	panic("unexpected image type")
}

func TestSniff(t *testing.T) {
	ftyp := func(major string, compat ...string) []byte {
		return mkbox("ftyp", []byte(major), be32(0), []byte(joinStr(compat)))
	}
	cases := []struct {
		data []byte
		want bool
	}{
		{ftyp("avif", "mif1"), true},
		{ftyp("avis", "msf1"), true},
		{ftyp("mif1", "miaf", "avif"), true},
		{ftyp("msf1", "avis"), true},
		{ftyp("heic", "mif1", "heic"), false},
		{ftyp("mif1", "heic"), false},
		{ftyp("isom", "mp41"), false},
		{[]byte("\x00\x00\x00\x18ftypav"), false},
		{nil, false},
		// Brand bytes beyond the ftyp box do not count.
		{cat(mkbox("ftyp", []byte("mif1"), be32(0)), []byte("avif")), false},
	}
	for i, c := range cases {
		if got := Sniff(c.data); got != c.want {
			t.Errorf("case %d: Sniff = %v, want %v", i, got, c.want)
		}
	}
}

func TestDecodeGray(t *testing.T) {
	withFake(t)
	// Full-range mid gray in 4:2:0 at every bit depth.
	for _, depth := range []int{8, 10, 12} {
		mid := 1 << (depth - 1)
		fr := fakeFrame{w: 7, h: 5, depth: depth, subX: 1, subY: 1, y: mid, u: mid, v: mid, fullRange: true, matrix: 1}
		m := mustDecode(t, simpleFile(fr))
		if _, ok := m.(*image.RGBA); !ok {
			t.Fatalf("depth %d: got %T, want *image.RGBA", depth, m)
		}
		want := uint8(math.Round(float64(mid) * 255 / float64(int(1)<<depth-1)))
		for y := 0; y < 5; y++ {
			for x := 0; x < 7; x++ {
				if p := rgbaAt(m, x, y); p != [4]uint8{want, want, want, 255} {
					t.Fatalf("depth %d: pixel (%d,%d) = %v, want gray %d", depth, x, y, p, want)
				}
			}
		}
	}
}

func TestDecodeMonochrome(t *testing.T) {
	withFake(t)
	// Limited range: 16 is black, 235 is white.
	fr := fakeFrame{w: 3, h: 2, depth: 8, mono: true, subX: 1, subY: 1, y: 235}
	m := mustDecode(t, simpleFile(fr))
	g, ok := m.(*image.Gray)
	if !ok {
		t.Fatalf("got %T, want *image.Gray", m)
	}
	for _, v := range g.Pix {
		if v != 255 {
			t.Fatalf("limited-range 235 decoded as %d, want 255", v)
		}
	}
}

// TestColrOverridesSequenceHeader: an nclx colr property takes precedence
// over the AV1 sequence header's color config (ISOBMFF 12.1.5.1), range
// included.
func TestColrOverridesSequenceHeader(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 2, h: 2, depth: 8, subX: 1, subY: 1, y: 16, u: 128, v: 128, fullRange: true, matrix: 1}
	// Sequence header says full range: Y=16 is level 16.
	if p := rgbaAt(mustDecode(t, simpleFile(fr)), 0, 0); p[0] != 16 {
		t.Fatalf("full range Y=16 gave %v", p)
	}
	// colr says limited range: Y=16 is black.
	if p := rgbaAt(mustDecode(t, simpleFile(fr, opt(pNclx(1, 13, 1, false)))), 0, 0); p[0] != 0 {
		t.Fatalf("colr limited range Y=16 gave %v", p)
	}
	// An ICC colr does not override the sequence header.
	icc := mkbox("colr", []byte("prof"), []byte("not really a profile"))
	if p := rgbaAt(mustDecode(t, simpleFile(fr, opt(icc))), 0, 0); p[0] != 16 {
		t.Fatalf("ICC colr changed the range: %v", p)
	}
}

// refPixel is libavif's floating-point conversion (reformat.c,
// avifImageYUVAnyToRGBAnySlow) for one pixel with chroma already
// upsampled to normalized Cb, Cr.
func refPixel(Y, Cb, Cr float64, mc int) (r, g, b float64) {
	mode, kr, kb := matrixFor(mc)
	kg := 1 - kr - kb
	switch mode {
	case modeIdentity:
		g, b, r = Y, Cb, Cr
	case modeYCgCo:
		t := Y - Cb
		g, b, r = Y+Cb, t-Cr, t+Cr
	default:
		r = Y + 2*(1-kr)*Cr
		b = Y + 2*(1-kb)*Cb
		g = Y - 2*(kr*(1-kr)*Cr+kb*(1-kb)*Cb)/kg
	}
	return
}

func refConvert(c *planar, mc int, full, nearest bool) [][3]uint8 {
	maxV := float64(int(1)<<c.depth - 1)
	biasY, rngY := rangeOf(c.depth, full)
	biasUV, rngUV := float64(int(1)<<(c.depth-1)), maxV
	if !full {
		rngUV = float64(int(224) << (c.depth - 8))
	}
	if mc == 0 {
		biasUV, rngUV = biasY, rngY
	}
	at := func(p, x, y int) float64 { return float64(c.planes[p][y*c.stride[p]+x]) }
	out := make([][3]uint8, c.w*c.h)
	cw, ch := c.chromaW(), c.chromaH()
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			Y := (at(0, x, y) - biasY) / rngY
			uvI, uvJ := x>>c.subX, y>>c.subY
			var cb, cr float64
			if (c.subX == 0 && c.subY == 0) || nearest {
				cb, cr = (at(1, uvI, uvJ)-biasUV)/rngUV, (at(2, uvI, uvJ)-biasUV)/rngUV
			} else {
				adjC, adjR := uvI, uvJ
				if !(x == 0 || (x == c.w-1 && x%2 != 0)) && c.subX == 1 {
					if x%2 != 0 {
						adjC = uvI + 1
					} else {
						adjC = uvI - 1
					}
				}
				if !(y == 0 || (y == c.h-1 && y%2 != 0) || c.subY == 0) {
					if y%2 != 0 {
						adjR = uvJ + 1
					} else {
						adjR = uvJ - 1
					}
				}
				adjC, adjR = min(adjC, cw-1), min(adjR, ch-1)
				f := func(p int) float64 {
					return ((at(p, uvI, uvJ)-biasUV)*9 + (at(p, adjC, uvJ)-biasUV)*3 +
						(at(p, uvI, adjR)-biasUV)*3 + (at(p, adjC, adjR) - biasUV)) / 16 / rngUV
				}
				cb, cr = f(1), f(2)
			}
			r, g, b := refPixel(Y, cb, cr, mc)
			cl := func(v float64) uint8 { return uint8(0.5 + 255*math.Min(1, math.Max(0, v))) }
			out[y*c.w+x] = [3]uint8{cl(r), cl(g), cl(b)}
		}
	}
	return out
}

func randomPlanar(rng *rand.Rand, w, h, depth, subX, subY int) *planar {
	p := &planar{w: w, h: h, depth: depth, subX: subX, subY: subY}
	for i := 0; i < 3; i++ {
		pw, ph := w, h
		if i > 0 {
			pw, ph = p.chromaW(), p.chromaH()
		}
		stride := pw + rng.Intn(3)
		p.planes[i] = make([]uint16, stride*ph)
		p.stride[i] = stride
		for j := range p.planes[i] {
			p.planes[i][j] = uint16(rng.Intn(1 << depth))
		}
	}
	return p
}

// TestColorConversionMatchesLibavif compares the fixed-point conversion
// with libavif's floating-point formulas (bilinear and nearest chroma
// upsampling, every matrix, range and bit depth). Tolerance: 1 level,
// for the rounding of the fixed-point coefficients.
func TestColorConversionMatchesLibavif(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	subs := [][2]int{{1, 1}, {1, 0}, {0, 0}}
	for _, depth := range []int{8, 10, 12} {
		for _, sub := range subs {
			for _, mc := range []int{0, 1, 2, 5, 6, 8, 9} {
				if mc == 0 && sub != [2]int{0, 0} {
					continue
				}
				for _, full := range []bool{false, true} {
					for _, nearest := range []bool{false, true} {
						w, h := 1+rng.Intn(17), 1+rng.Intn(13)
						p := randomPlanar(rng, w, h, depth, sub[0], sub[1])
						m := toImage(p, nil, convOptions{matrix: mc, fullRange: full, nearest: nearest}).(*image.RGBA)
						ref := refConvert(p, mc, full, nearest)
						for y := 0; y < h; y++ {
							for x := 0; x < w; x++ {
								got := rgbaAt(m, x, y)
								want := ref[y*w+x]
								for k := 0; k < 3; k++ {
									if d := int(got[k]) - int(want[k]); d < -1 || d > 1 {
										t.Fatalf("depth %d sub %v mc %d full %v nearest %v: pixel (%d,%d) = %v, want %v",
											depth, sub, mc, full, nearest, x, y, got[:3], want)
									}
								}
								if got[3] != 255 {
									t.Fatal("opaque image with alpha != 255")
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestKnownColors(t *testing.T) {
	// BT.601 limited range: (Y, U, V) = (81, 90, 240) is pure red.
	p := &planar{w: 1, h: 1, depth: 8, planes: [3][]uint16{{81}, {90}, {240}}, stride: [3]int{1, 1, 1}}
	got := rgbaAt(toImage(p, nil, convOptions{matrix: 6}), 0, 0)
	if got[0] < 253 || got[1] > 2 || got[2] > 2 {
		t.Fatalf("BT.601 red decoded as %v", got)
	}
	// Unspecified matrix (2) is treated as BT.601.
	if g2 := rgbaAt(toImage(p, nil, convOptions{matrix: 2}), 0, 0); g2 != got {
		t.Fatalf("matrix 2 gave %v, BT.601 %v", g2, got)
	}
	// Identity: planes carry G, B, R.
	p = &planar{w: 1, h: 1, depth: 8, planes: [3][]uint16{{10}, {20}, {30}}, stride: [3]int{1, 1, 1}}
	if g := rgbaAt(toImage(p, nil, convOptions{matrix: 0, fullRange: true}), 0, 0); g != [4]uint8{30, 10, 20, 255} {
		t.Fatalf("identity matrix gave %v", g)
	}
}

func TestGrid(t *testing.T) {
	withFake(t)
	// 2x2 grid of 64x64 tiles covering 100x120 (the last column and row
	// overhang); each tile has its own luma level.
	levels := []int{40, 80, 120, 160}
	var items []tItem
	items = append(items, tItem{id: 1, typ: "grid", data: gridData(2, 2, 100, 120), idat: true,
		props: []tProp{opt(pIspe(100, 120)), opt(pNclx(1, 13, 1, true))}})
	for i, lv := range levels {
		fr := fakeFrame{w: 64, h: 64, depth: 8, subX: 1, subY: 1, y: lv, u: 128, v: 128, fullRange: true}
		items = append(items, tItem{id: 2 + i, typ: "av01", data: fr.payload(), hidden: true,
			props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, false, 1, 1, nil))}})
	}
	file := tFile{primary: 1, items: items, refs: []tRef{{"dimg", 1, []int{2, 3, 4, 5}}}}
	m := mustDecode(t, file.build())
	if b := m.Bounds(); b.Dx() != 100 || b.Dy() != 120 {
		t.Fatalf("grid size %v", b)
	}
	check := func(x, y, lv int) {
		if p := rgbaAt(m, x, y); int(p[0]) != lv || int(p[1]) != lv {
			t.Fatalf("pixel (%d,%d) = %v, want level %d", x, y, p, lv)
		}
	}
	check(0, 0, 40)
	check(63, 63, 40)
	check(64, 0, 80)
	check(99, 63, 80)
	check(0, 64, 120)
	check(64, 119, 160)
	if len(fakeCalls) != 4 {
		t.Fatalf("%d tile decodes, want 4", len(fakeCalls))
	}

	// Variants that must fail.
	bad := func(name string, f tFile, want error) {
		t.Helper()
		_, err := Decode(f.build(), common.Options{})
		if !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", name, err, want)
		}
	}
	f2 := file
	f2.refs = []tRef{{"dimg", 1, []int{2, 3, 4}}}
	bad("missing tile", f2, common.ErrFormat)
	f2 = file
	f2.items = append([]tItem(nil), file.items...)
	f2.items[0].data = gridData(2, 2, 130, 120)
	f2.items[0].props = nil
	bad("tiles too small", f2, common.ErrFormat)
	f2.items[0].data = gridData(2, 2, 64, 120)
	bad("tiles too large", f2, common.ErrFormat)
	f2.items[0].data = gridData(2, 2, 100, 120)
	f2.items[0].props = []tProp{opt(pIspe(100, 122))}
	bad("ispe mismatch", f2, common.ErrFormat)
	f2.items[0].data = gridData(2, 2, 100, 121)
	f2.items[0].props = nil
	bad("odd output height with 4:2:0", f2, common.ErrFormat)
	f2.items[0].data = gridData(2, 2, 100, 120)
	f2.items[0].props = []tProp{opt(pIspe(100, 122))}
	bad("ispe mismatch", f2, common.ErrFormat)
	f2 = file
	f2.refs = []tRef{{"dimg", 1, []int{2, 3, 4, 1}}}
	bad("grid of grids", f2, common.ErrUnsupported)
	f2 = file
	f2.items = append([]tItem(nil), file.items...)
	f2.items[2].props = []tProp{opt(pIspe(64, 66)), ess(pAv1C(8, false, 1, 1, nil))}
	bad("mismatched tile sizes", f2, common.ErrFormat)
	f2.items[2].props = []tProp{opt(pIspe(64, 64)), ess(pAv1C(10, false, 1, 1, nil))}
	bad("mismatched tile formats", f2, common.ErrFormat)
}

// TestGridOddTiles: with 4:2:0 tiles, tile widths must be even.
func TestGridOddTiles(t *testing.T) {
	withFake(t)
	var items []tItem
	items = append(items, tItem{id: 1, typ: "grid", data: gridData(1, 2, 128, 64), idat: true})
	for i := 0; i < 2; i++ {
		fr := fakeFrame{w: 65, h: 64, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128}
		items = append(items, tItem{id: 2 + i, typ: "av01", data: fr.payload(),
			props: []tProp{opt(pIspe(65, 64)), ess(pAv1C(8, false, 1, 1, nil))}})
	}
	f := tFile{primary: 1, items: items, refs: []tRef{{"dimg", 1, []int{2, 3}}}}
	if _, err := Decode(f.build(), common.Options{}); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("odd 4:2:0 tile width: err = %v", err)
	}
}

func alphaFile(color, alpha fakeFrame, premul bool, alphaProps ...tProp) []byte {
	items := []tItem{
		{id: 1, typ: "av01", data: color.payload(), props: []tProp{opt(pIspe(color.w, color.h)), ess(pAv1C(color.depth, color.mono, color.subX, color.subY, nil))}},
		{id: 2, typ: "av01", data: alpha.payload(), props: append([]tProp{ess(pAv1C(alpha.depth, alpha.mono, alpha.subX, alpha.subY, nil)),
			opt(pAuxC("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"))}, alphaProps...)},
	}
	refs := []tRef{{"auxl", 2, []int{1}}}
	if premul {
		refs = append(refs, tRef{"prem", 1, []int{2}})
	}
	return tFile{primary: 1, items: items, refs: refs}.build()
}

func TestAlpha(t *testing.T) {
	withFake(t)
	color := fakeFrame{w: 5, h: 3, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128, fullRange: true, matrix: 1}
	alpha := fakeFrame{w: 5, h: 3, depth: 8, mono: true, subX: 1, subY: 1, y: 128, fullRange: true}
	m := mustDecode(t, alphaFile(color, alpha, false, opt(pIspe(5, 3))))
	if _, ok := m.(*image.NRGBA); !ok {
		t.Fatalf("got %T, want *image.NRGBA", m)
	}
	if p := rgbaAt(m, 4, 2); p != [4]uint8{100, 100, 100, 128} {
		t.Fatalf("pixel %v", p)
	}
	// Premultiplied color is divided by alpha.
	m = mustDecode(t, alphaFile(color, alpha, true))
	if p := rgbaAt(m, 0, 0); p != [4]uint8{199, 199, 199, 128} {
		t.Fatalf("premultiplied pixel %v", p)
	}
	// Limited-range alpha is used unscaled, as Chromium does: 10-bit 940
	// is 940*255/1023 = 234 in 8 bits.
	alpha10 := fakeFrame{w: 5, h: 3, depth: 10, subX: 1, subY: 1, y: 940, u: 512, v: 512}
	if p := rgbaAt(mustDecode(t, alphaFile(color, alpha10, false)), 2, 1); p[3] != 234 {
		t.Fatalf("limited-range alpha 940 gave %v", p)
	}
	// A larger alpha frame is cropped; a declared size mismatch drops the
	// alpha plane.
	big := alpha
	big.w, big.h = 8, 8
	if p := rgbaAt(mustDecode(t, alphaFile(color, big, false)), 0, 0); p[3] != 128 {
		t.Fatalf("cropped alpha gave %v", p)
	}
	m = mustDecode(t, alphaFile(color, big, false, opt(pIspe(8, 8))))
	if _, ok := m.(*image.RGBA); !ok {
		t.Fatalf("mismatched alpha: got %T, want opaque *image.RGBA", m)
	}
	// Monochrome color with alpha.
	mono := fakeFrame{w: 5, h: 3, depth: 8, mono: true, subX: 1, subY: 1, y: 50, fullRange: true}
	if p := rgbaAt(mustDecode(t, alphaFile(mono, alpha, false)), 1, 1); p != [4]uint8{50, 50, 50, 128} {
		t.Fatalf("gray+alpha pixel %v", p)
	}
	// The old HEVC alpha URN is accepted too.
	items := []tItem{
		{id: 1, typ: "av01", data: color.payload(), props: []tProp{opt(pIspe(5, 3)), ess(pAv1C(8, false, 1, 1, nil))}},
		{id: 2, typ: "av01", data: alpha.payload(), props: []tProp{ess(pAv1C(8, true, 1, 1, nil)), opt(pAuxC("urn:mpeg:hevc:2015:auxid:1"))}},
	}
	f := tFile{primary: 1, items: items, refs: []tRef{{"auxl", 2, []int{1}}}}
	if _, ok := mustDecode(t, f.build()).(*image.NRGBA); !ok {
		t.Fatal("HEVC alpha URN not recognized")
	}
	// A depth auxiliary image is not alpha.
	items[1].props[1] = opt(pAuxC("urn:mpeg:hevc:2015:auxid:2"))
	f.items = items
	if _, ok := mustDecode(t, f.build()).(*image.RGBA); !ok {
		t.Fatal("depth map treated as alpha")
	}
}

// withClap enables the clean aperture for one test.
func withClap(t *testing.T) {
	applyClap = true
	t.Cleanup(func() { applyClap = false })
}

func TestTransforms(t *testing.T) {
	withFake(t)
	withClap(t)
	// Pattern 1 makes luma = x + 3y (u, v constant 128 + x + 3y as well,
	// so use identity matrix: G = luma level).
	fr := fakeFrame{w: 6, h: 4, depth: 8, subX: 0, subY: 0, pattern: 1, fullRange: true, matrix: 0}
	base := mustDecode(t, simpleFile(fr))
	lv := func(m image.Image, x, y int) int { return int(rgbaAt(m, x, y)[1]) }
	in := func(x, y int) int { return lv(base, x, y) }
	if in(5, 3) != 14 {
		t.Fatalf("pattern pixel %d", in(5, 3))
	}
	type tc struct {
		name  string
		props []tProp
		w, h  int
		src   func(x, y int) (int, int)
	}
	W, H := 6, 4
	cases := []tc{
		{"irot 1", []tProp{ess(pIrot(1))}, H, W, func(x, y int) (int, int) { return W - 1 - y, x }},
		{"irot 2", []tProp{ess(pIrot(2))}, W, H, func(x, y int) (int, int) { return W - 1 - x, H - 1 - y }},
		{"irot 3", []tProp{ess(pIrot(3))}, H, W, func(x, y int) (int, int) { return y, H - 1 - x }},
		{"imir 0", []tProp{ess(pImir(0))}, W, H, func(x, y int) (int, int) { return x, H - 1 - y }},
		{"imir 1", []tProp{ess(pImir(1))}, W, H, func(x, y int) (int, int) { return W - 1 - x, y }},
		// clap 4x2 centred: offset (1, 1).
		{"clap", []tProp{ess(pClap(4, 1, 2, 1, 0, 1, 0, 1))}, 4, 2, func(x, y int) (int, int) { return x + 1, y + 1 }},
		// clap 2x2 shifted right by 2/2 and up by 2/2: origin (3, 0).
		{"clap offset", []tProp{ess(pClap(2, 1, 2, 1, 2, 2, -2, 2))}, 2, 2, func(x, y int) (int, int) { return x + 3, y }},
		// Order is clap, irot, imir whatever the ipma order.
		{"imir irot clap", []tProp{ess(pImir(1)), ess(pIrot(1)), ess(pClap(4, 1, 2, 1, 0, 1, 0, 1))}, 2, 4,
			func(x, y int) (int, int) {
				// mirror (left-right) of a 2x4 rotated image of the 4x2 crop.
				x = 2 - 1 - x
				// rotation 90 anticlockwise: src (cw-1-y, x) in the crop.
				cx, cy := 4-1-y, x
				return cx + 1, cy + 1
			}},
		// Invalid clap (non-integer origin) is ignored.
		{"bad clap", []tProp{ess(pClap(3, 1, 2, 1, 0, 1, 0, 1))}, W, H, func(x, y int) (int, int) { return x, y }},
		{"clap out of bounds", []tProp{ess(pClap(4, 1, 2, 1, 4, 1, 0, 1))}, W, H, func(x, y int) (int, int) { return x, y }},
	}
	for _, c := range cases {
		m := mustDecode(t, simpleFile(fr, c.props...))
		if b := m.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
			t.Errorf("%s: size %dx%d, want %dx%d", c.name, b.Dx(), b.Dy(), c.w, c.h)
			continue
		}
		for y := 0; y < c.h; y++ {
			for x := 0; x < c.w; x++ {
				sx, sy := c.src(x, y)
				if got, want := lv(m, x, y), in(sx, sy); got != want {
					t.Fatalf("%s: pixel (%d,%d) = %d, want source (%d,%d) = %d", c.name, x, y, got, sx, sy, want)
				}
			}
		}
	}
}

// TestClapUnaligned: a 4:2:0 crop with an odd origin is applied after
// conversion, so it equals the same rectangle of the uncropped image.
func TestClapUnaligned(t *testing.T) {
	withFake(t)
	withClap(t)
	fr := fakeFrame{w: 8, h: 8, depth: 8, subX: 1, subY: 1, pattern: 1, u: 100, v: 150, fullRange: true, matrix: 1}
	full := mustDecode(t, simpleFile(fr))
	// 4x4 aperture centred at (4-1, 4-1): origin (1, 1).
	m := mustDecode(t, simpleFile(fr, ess(pClap(4, 1, 4, 1, -1, 1, -1, 1))))
	if b := m.Bounds(); b.Dx() != 4 || b.Dy() != 4 {
		t.Fatalf("size %v", b)
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			if rgbaAt(m, x, y) != rgbaAt(full, x+1, y+1) {
				t.Fatalf("pixel (%d,%d) differs from the uncropped image", x, y)
			}
		}
	}
	// An even origin crops the YUV planes: chroma edges are replicated at
	// the crop border, so only the interior must match.
	m = mustDecode(t, simpleFile(fr, ess(pClap(4, 1, 4, 1, 0, 1, 0, 1))))
	if rgbaAt(m, 1, 1) != rgbaAt(full, 3, 3) {
		t.Fatal("aligned crop interior differs")
	}
}

func TestIdatAndExtents(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 4, h: 4, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128, fullRange: true, matrix: 1}
	props := []tProp{opt(pIspe(4, 4)), ess(pAv1C(8, false, 1, 1, nil))}
	for _, idat := range []bool{false, true} {
		for _, split := range []int{1, 2, 5} {
			f := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: fr.payload(), idat: idat, split: split, props: props}}}
			fakeCalls = nil
			m := mustDecode(t, f.build())
			if p := rgbaAt(m, 0, 0); p[0] != 90 {
				t.Fatalf("idat %v split %d: pixel %v", idat, split, p)
			}
			if !bytes.Equal(fakeCalls[0], fr.payload()) {
				t.Fatalf("idat %v split %d: decoder got different item data", idat, split)
			}
		}
	}
}

func TestSequenceHeaderPrepended(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 4, h: 4, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128}
	seq := []byte{0x0a, 0x03, 0xaa, 0xbb, 0xcc} // sequence header OBU, 3 bytes
	props := []tProp{opt(pIspe(4, 4)), ess(pAv1C(8, false, 1, 1, seq))}
	f := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: fr.payload(), props: props}}}
	mustDecode(t, f.build())
	if !bytes.Equal(fakeCalls[0], cat(seq, fr.payload())) {
		t.Fatalf("configOBUs not prepended: % x", fakeCalls[0][:8])
	}
	// Item data that has its own sequence header is passed unchanged.
	fakeCalls = nil
	f.items[0].data = cat(seq, fr.payload())
	mustDecode(t, f.build())
	if !bytes.Equal(fakeCalls[0], cat(seq, fr.payload())) {
		t.Fatal("configOBUs prepended to data that has a sequence header")
	}
}

func TestFrameValidation(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 10, h: 10, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128}
	dec := func(props ...tProp) error {
		f := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: fr.payload(), props: props}}}
		_, err := Decode(f.build(), common.Options{})
		return err
	}
	av1c := ess(pAv1C(8, false, 1, 1, nil))
	if err := dec(opt(pIspe(10, 10)), av1c); err != nil {
		t.Fatal(err)
	}
	// Frame larger than ispe: cropped.
	if err := dec(opt(pIspe(9, 7)), av1c); err != nil {
		t.Fatal(err)
	}
	if err := dec(opt(pIspe(11, 10)), av1c); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("frame smaller than ispe: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), ess(pAv1C(10, false, 1, 1, nil))); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("av1C bit depth mismatch: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), ess(pAv1C(8, false, 0, 0, nil))); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("av1C subsampling mismatch: %v", err)
	}
	if err := dec(opt(pIspe(10, 10))); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("missing av1C: %v", err)
	}
	if err := dec(av1c); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("missing ispe: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), av1c, ess(mkbox("zzzz", []byte{1}))); !errors.Is(err, common.ErrUnsupported) {
		t.Fatalf("unknown essential property: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), av1c, opt(mkbox("zzzz", []byte{1}))); err != nil {
		t.Fatalf("unknown non-essential property: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), av1c, opt(mkbox("irot", nil))); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("malformed irot: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), av1c, ess(mkbox("lsel", be16(1)))); !errors.Is(err, common.ErrUnsupported) {
		t.Fatalf("lsel layer 1: %v", err)
	}
	if err := dec(opt(pIspe(10, 10)), av1c, ess(mkbox("lsel", be16(0xffff)))); err != nil {
		t.Fatalf("lsel all layers: %v", err)
	}
	// A huge ispe is rejected before decoding.
	fakeCalls = nil
	if err := dec(opt(pIspe(1<<20, 1<<20)), av1c); !errors.Is(err, common.ErrLimit) || len(fakeCalls) != 0 {
		t.Fatalf("huge ispe: %v after %d decodes", err, len(fakeCalls))
	}
}

func TestItemGraphErrors(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 4, h: 4, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128}
	props := []tProp{opt(pIspe(4, 4)), ess(pAv1C(8, false, 1, 1, nil))}
	item := tItem{id: 1, typ: "av01", data: fr.payload(), props: props}
	cases := []struct {
		name string
		f    tFile
		want error
	}{
		{"no pitm", tFile{items: []tItem{item}}, common.ErrFormat},
		{"pitm to missing item", tFile{primary: 7, items: []tItem{item}}, common.ErrFormat},
		{"hevc item", tFile{primary: 1, items: []tItem{{id: 1, typ: "hvc1", data: fr.payload(), props: props}}}, common.ErrUnsupported},
		{"no avif brand", tFile{major: "mif1", compat: []string{"mif1", "heic"}, primary: 1, items: []tItem{item}}, common.ErrFormat},
	}
	for _, c := range cases {
		if _, err := Decode(c.f.build(), common.Options{}); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
		if _, err := DecodeConfig(c.f.build(), common.Options{}); !errors.Is(err, c.want) {
			t.Errorf("%s: DecodeConfig err = %v, want %v", c.name, err, c.want)
		}
	}
	// A major brand of mif1 with avif compatible is fine.
	f := tFile{major: "mif1", compat: []string{"mif1", "avif"}, primary: 1, items: []tItem{item}}
	mustDecode(t, f.build())
}

// TestHostileGrids: grids that are too small-tiled, too large or over the
// decoded pixel budget fail before any tile is decoded.
func TestHostileGrids(t *testing.T) {
	withFake(t)
	tile := fakeFrame{w: 64, h: 64, depth: 8, mono: true, subX: 1, subY: 1, y: 1}
	tileItem := tItem{id: 2, typ: "av01", data: tile.payload(), props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, true, 1, 1, nil))}}
	ids := make([]int, 256*256)
	for i := range ids {
		ids[i] = 2
	}
	// iref v0 counts are 16-bit: split into two references.
	refs := []tRef{{"dimg", 1, ids[:32768]}, {"dimg", 1, ids[32768:]}}
	grid := func(rows, cols, w, h int) []byte {
		return tFile{primary: 1, items: []tItem{{id: 1, typ: "grid", data: gridData(rows, cols, w, h), idat: true}, tileItem},
			refs: refs}.build()
	}
	// 65536 tiles of 64x64 make a 16384x16384 output: over MaxPixels.
	if _, err := Decode(grid(256, 256, 16384, 16384), common.Options{}); !errors.Is(err, common.ErrLimit) || len(fakeCalls) != 0 {
		t.Fatalf("huge grid: err %v after %d decodes", err, len(fakeCalls))
	}
	// Tiles below 64x64 are refused (MIAF).
	small := tileItem
	small.props = []tProp{opt(pIspe(1, 1)), ess(pAv1C(8, true, 1, 1, nil))}
	f := tFile{primary: 1, items: []tItem{{id: 1, typ: "grid", data: gridData(256, 256, 256, 256), idat: true}, small}, refs: refs}
	if _, err := Decode(f.build(), common.Options{}); !errors.Is(err, common.ErrFormat) || len(fakeCalls) != 0 {
		t.Fatalf("1x1 tiles: err %v after %d decodes", err, len(fakeCalls))
	}
	// Grid output larger than the limits.
	f = tFile{primary: 1, items: []tItem{{id: 1, typ: "grid", data: gridData(1, 1, 40000, 40000), idat: true}, tileItem},
		refs: []tRef{{"dimg", 1, []int{2}}}}
	if _, err := Decode(f.build(), common.Options{}); !errors.Is(err, common.ErrLimit) || len(fakeCalls) != 0 {
		t.Fatalf("huge grid output: %v", err)
	}
	// A tile listed twice is refused (libavif behaviour).
	f = tFile{primary: 1, items: []tItem{{id: 1, typ: "grid", data: gridData(1, 2, 128, 64), idat: true}, tileItem},
		refs: []tRef{{"dimg", 1, []int{2, 2}}}}
	if _, err := Decode(f.build(), common.Options{}); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("repeated tile: %v", err)
	}
	// The decoded pixel budget is charged for the whole grid up front.
	items := []tItem{{id: 1, typ: "grid", data: gridData(4, 4, 256, 256), idat: true}}
	var tids []int
	for i := 0; i < 16; i++ {
		ti := tileItem
		ti.id = 2 + i
		items = append(items, ti)
		tids = append(tids, 2+i)
	}
	f = tFile{primary: 1, items: items, refs: []tRef{{"dimg", 1, tids}}}
	d, err := newDecoder(f.build(), common.Options{})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := d.describe()
	if err != nil {
		t.Fatal(err)
	}
	d.pixBudget = 15 * 64 * 64
	if _, err := d.decodePixels(desc); !errors.Is(err, common.ErrLimit) || len(fakeCalls) != 0 {
		t.Fatalf("over budget: err %v after %d decodes", err, len(fakeCalls))
	}
	d.pixBudget = 16 * 64 * 64
	if _, err := d.decodePixels(desc); err != nil || len(fakeCalls) != 16 {
		t.Fatalf("within budget: err %v after %d decodes", err, len(fakeCalls))
	}
}

// TestClapIgnored: by default the clean aperture is ignored, as Chromium
// does.
func TestClapIgnored(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 8, h: 8, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128, matrix: 1}
	if b := mustDecode(t, simpleFile(fr, ess(pClap(4, 1, 4, 1, 0, 1, 0, 1)))).Bounds(); b.Dx() != 8 || b.Dy() != 8 {
		t.Fatalf("clap applied: %v", b)
	}
}

func TestDecodeAllAndOrientation(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 3, h: 2, depth: 8, subX: 1, subY: 1, y: 90, u: 128, v: 128, fullRange: true}
	data := simpleFile(fr)
	a, err := DecodeAll(data, common.Options{})
	if err != nil || len(a.Frames) != 1 || a.Width != 3 || a.Height != 2 || a.LoopCount != -1 {
		t.Fatalf("DecodeAll: %+v %v", a, err)
	}
	if Orientation(data) != 1 {
		t.Fatal("orientation")
	}
	_ = color.RGBAModel
}

func BenchmarkToImage420(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	p := randomPlanar(rng, 1000, 1000, 8, 1, 1)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		toImage(p, nil, convOptions{matrix: 1})
	}
}

func BenchmarkToImage420Alpha10(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	p := randomPlanar(rng, 1000, 1000, 10, 1, 1)
	a := randomPlanar(rng, 1000, 1000, 10, 1, 1)
	a.mono = true
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		toImage(p, a, convOptions{matrix: 1, premul: true})
	}
}

// TestTileAlphaGrid: a color grid without an alpha item of its own whose
// tiles each have an alpha auxiliary image gets an implicit alpha grid
// (libavif behaviour); a tile without alpha makes the image opaque.
func TestTileAlphaGrid(t *testing.T) {
	withFake(t)
	var items []tItem
	items = append(items, tItem{id: 1, typ: "grid", data: gridData(2, 1, 64, 128), idat: true, props: []tProp{opt(pIspe(64, 128))}})
	refs := []tRef{{"dimg", 1, []int{2, 3}}}
	var alphas []tItem
	for i := 0; i < 2; i++ {
		c := fakeFrame{w: 64, h: 64, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128, fullRange: true, matrix: 1}
		a := fakeFrame{w: 64, h: 64, depth: 8, mono: true, subX: 1, subY: 1, y: 50 + 100*i, fullRange: true}
		items = append(items, tItem{id: 2 + i, typ: "av01", data: c.payload(), props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, false, 1, 1, nil))}})
		alphas = append(alphas, tItem{id: 10 + i, typ: "av01", data: a.payload(), props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, true, 1, 1, nil)),
			opt(pAuxC("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"))}})
		refs = append(refs, tRef{"auxl", 10 + i, []int{2 + i}})
	}
	items = append(items, alphas...)
	f := tFile{primary: 1, items: items, refs: refs}
	m := mustDecode(t, f.build())
	if p0, p1 := rgbaAt(m, 0, 0), rgbaAt(m, 63, 127); p0[3] != 50 || p1[3] != 150 {
		t.Fatalf("alpha of the tiles: %v %v", p0, p1)
	}
	f.refs = refs[:2]
	if _, ok := mustDecode(t, f.build()).(*image.RGBA); !ok {
		t.Fatal("grid with alpha on one tile only is not opaque")
	}
}
