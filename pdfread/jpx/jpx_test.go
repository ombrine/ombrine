package jpx

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

func newParams(rng *rand.Rand, w, h, nc, prec int, smooth bool) *encParams {
	p := &encParams{x1: w, y1: h, levels: 3}
	for c := 0; c < nc; c++ {
		p.comps = append(p.comps, randComp(rng, w, h, prec, false, smooth))
	}
	return p
}

// setArea moves the image area to (x0, y0) keeping its size, regenerating
// component sample arrays for subsampled components.
func expectImage(p *encParams) (int, int, []byte) {
	W, H := p.x1-p.x0, p.y1-p.y0
	nc := len(p.comps)
	out := make([]byte, W*H*nc)
	for c := range p.comps {
		ec := &p.comps[c]
		cx0 := int(ceilDiv(int64(p.x0), int64(ec.dx)))
		cy0 := int(ceilDiv(int64(p.y0), int64(ec.dy)))
		for y := 0; y < H; y++ {
			sy := max(0, min(ec.h-1, int(floorDiv(int64(p.y0+y), int64(ec.dy)))-cy0))
			for x := 0; x < W; x++ {
				sx := max(0, min(ec.w-1, int(floorDiv(int64(p.x0+x), int64(ec.dx)))-cx0))
				out[(y*W+x)*nc+c] = expected8(ec, ec.data[sy*ec.w+sx])
			}
		}
	}
	return W, H, out
}

func roundTrip(t *testing.T, name string, p *encParams) []byte {
	t.Helper()
	cs, err := encode(p)
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	img, err := Decode(cs, Options{})
	if err != nil {
		t.Fatalf("%s: decode: %v", name, err)
	}
	W, H, want := expectImage(p)
	if img.Width != W || img.Height != H || img.NumComps != len(p.comps) {
		t.Fatalf("%s: got %dx%dx%d, want %dx%dx%d", name, img.Width, img.Height, img.NumComps, W, H, len(p.comps))
	}
	if !bytes.Equal(img.Data, want) {
		for i := range want {
			if img.Data[i] != want[i] {
				nc := len(p.comps)
				t.Fatalf("%s: first mismatch at pixel (%d,%d) comp %d: got %d want %d", name, (i/nc)%W, (i/nc)/W, i%nc, img.Data[i], want[i])
			}
		}
	}
	return cs
}

func TestCodeBlockStyles(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	styles := []int{0, cbBypass, cbReset, cbTermAll, cbVSC, cbPredict, cbSegSym,
		cbBypass | cbTermAll, cbBypass | cbReset | cbVSC, cbTermAll | cbSegSym | cbReset,
		cbBypass | cbReset | cbTermAll | cbVSC | cbPredict | cbSegSym}
	for _, st := range styles {
		for _, smooth := range []bool{false, true} {
			p := newParams(rng, 45, 37, 1, 12, smooth)
			p.style = st
			p.xcb, p.ycb = 4, 5
			p.layers = 3
			roundTrip(t, fmt.Sprintf("style %#x smooth %v", st, smooth), p)
		}
	}
}

func TestGeometry(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for i, g := range []struct {
		x0, y0, x1, y1, tw, th, tx0, ty0, levels int
		xcb, ycb                                 uint
	}{
		{0, 0, 1, 1, 0, 0, 0, 0, 0, 6, 6},
		{0, 0, 1, 1, 0, 0, 0, 0, 5, 6, 6},
		{3, 5, 4, 9, 0, 0, 0, 0, 3, 2, 2},
		{1, 1, 34, 20, 0, 0, 0, 0, 4, 3, 4},
		{7, 3, 70, 41, 16, 16, 5, 2, 2, 3, 3},
		{7, 3, 70, 41, 17, 13, 0, 0, 3, 4, 2},
		{100, 200, 163, 251, 32, 32, 90, 190, 5, 5, 5},
		{0, 0, 64, 1, 0, 0, 0, 0, 3, 6, 6},
		{0, 0, 1, 64, 0, 0, 0, 0, 3, 6, 6},
		{5, 0, 6, 64, 0, 0, 0, 0, 3, 6, 6},
	} {
		p := &encParams{x0: g.x0, y0: g.y0, x1: g.x1, y1: g.y1, tw: g.tw, th: g.th, tx0: g.tx0, ty0: g.ty0, levels: g.levels, xcb: g.xcb, ycb: g.ycb}
		w, h := g.x1-g.x0, g.y1-g.y0
		p.comps = []encComp{randComp(rng, w, h, 8, false, false)}
		roundTrip(t, fmt.Sprintf("geometry %d", i), p)
	}
}

func TestPrecisionsAndSigned(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for _, prec := range []int{1, 2, 4, 7, 8, 9, 12, 16} {
		for _, signed := range []bool{false, true} {
			p := &encParams{x1: 23, y1: 19, levels: 2}
			p.comps = []encComp{randComp(rng, 23, 19, prec, signed, false)}
			roundTrip(t, fmt.Sprintf("prec %d signed %v", prec, signed), p)
		}
	}
}

func TestPacketFeatures(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	base := func() *encParams {
		p := newParams(rng, 61, 47, 3, 8, true)
		p.levels = 3
		p.layers = 3
		p.xcb, p.ycb = 3, 3
		p.precincts = []uint8{0x33, 0x33, 0x44, 0x44}
		p.tw, p.th = 40, 32
		return p
	}
	cases := map[string]func(p *encParams){
		"plain":     func(p *encParams) {},
		"rlcp":      func(p *encParams) { p.order = progRLCP },
		"sop_eph":   func(p *encParams) { p.sop, p.eph = true, true },
		"ppm":       func(p *encParams) { p.ppm = true },
		"ppt":       func(p *encParams) { p.ppt = true },
		"ppt_parts": func(p *encParams) { p.ppt, p.tileParts, p.sop = true, 3, true },
		"parts":     func(p *encParams) { p.tileParts = 2 },
		"ppm_parts": func(p *encParams) { p.ppm, p.tileParts, p.eph = true, 2, true },
		"mct":       func(p *encParams) { p.mct = true },
		"poc": func(p *encParams) {
			p.pocs = []pocEntry{{rs: 0, cs: 0, lye: 2, re: 2, ce: 3, order: progRLCP}, {rs: 0, cs: 1, lye: 3, re: 4, ce: 2, order: progLRCP}}
		},
		"coc": func(p *encParams) { p.cocLevels = map[int]int{1: 1, 2: 0} },
		"roi": func(p *encParams) {
			p.roi = 9
			p.roiMask = func(c, x, y int) bool { return (x+y)%3 == 0 }
		},
		"one_layer_big_cb": func(p *encParams) { p.layers, p.xcb, p.ycb, p.precincts = 1, 6, 6, nil },
	}
	for name, f := range cases {
		p := base()
		f(p)
		roundTrip(t, name, p)
	}
}

func TestSubsampling(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for _, s := range [][4]int{{1, 1, 2, 2}, {1, 1, 2, 1}, {1, 1, 3, 3}, {2, 2, 4, 4}} {
		for _, x0 := range []int{0, 3} {
			p := &encParams{x0: x0, y0: x0, x1: 37 + x0, y1: 29 + x0, levels: 2}
			for c := 0; c < 3; c++ {
				dx, dy := s[0], s[1]
				if c > 0 {
					dx, dy = s[2], s[3]
				}
				cw := int(ceilDiv(int64(p.x1), int64(dx)) - ceilDiv(int64(p.x0), int64(dx)))
				ch := int(ceilDiv(int64(p.y1), int64(dy)) - ceilDiv(int64(p.y0), int64(dy)))
				ec := randComp(rng, cw, ch, 8, false, true)
				ec.dx, ec.dy = dx, dy
				p.comps = append(p.comps, ec)
			}
			roundTrip(t, fmt.Sprintf("sub %v x0 %d", s, x0), p)
		}
	}
}

func TestJP2Boxes(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	// palette: one 4-bit index component mapped to RGB.
	p := &encParams{x1: 20, y1: 10, levels: 1}
	p.comps = []encComp{randComp(rng, 20, 10, 4, false, false)}
	cs, err := encode(p)
	if err != nil {
		t.Fatal(err)
	}
	pclr := []byte{0, 16, 3, 7, 7, 7}
	for i := 0; i < 16; i++ {
		pclr = append(pclr, byte(i*16), byte(255-i*16), byte(i*7))
	}
	cmap := []byte{0, 0, 1, 0, 0, 0, 1, 1, 0, 0, 1, 2}
	img, err := Decode(wrapJP2(cs, 20, 10, 1, jp2Opts{enumCS: ecsSRGB, pclr: pclr, cmap: cmap}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if img.NumComps != 3 || img.ColorSpace != CSsRGB {
		t.Fatalf("palette: comps %d cs %v", img.NumComps, img.ColorSpace)
	}
	for i, v := range p.comps[0].data {
		want := []byte{byte(v * 16), byte(255 - v*16), byte(v * 7)}
		if !bytes.Equal(img.Data[3*i:3*i+3], want) {
			t.Fatalf("palette pixel %d: got %v want %v", i, img.Data[3*i:3*i+3], want)
		}
	}
	if w, h, n, err := DecodeConfig(wrapJP2(cs, 20, 10, 1, jp2Opts{pclr: pclr, cmap: cmap})); err != nil || w != 20 || h != 10 || n != 3 {
		t.Fatalf("DecodeConfig: %d %d %d %v", w, h, n, err)
	}

	// cdef: stored as A, B, G, R -> output R, G, B, A.
	p = newParams(rng, 9, 7, 4, 8, false)
	p.levels = 1
	cs, err = encode(p)
	if err != nil {
		t.Fatal(err)
	}
	cdef := []byte{0, 4, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 3, 0, 2, 0, 0, 0, 2, 0, 3, 0, 0, 0, 1}
	img, err = Decode(wrapJP2(cs, 9, 7, 4, jp2Opts{enumCS: ecsSRGB, cdef: cdef}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if img.AlphaComp != 3 {
		t.Fatalf("cdef alpha %d", img.AlphaComp)
	}
	for i := 0; i < 9*7; i++ {
		got := img.Data[4*i : 4*i+4]
		src := []int{3, 2, 1, 0}
		for k, s := range src {
			if got[k] != uint8(p.comps[s].data[i]) {
				t.Fatalf("cdef pixel %d: got %v", i, got)
			}
		}
	}

	// sYCC is converted to RGB; ICC is passed through.
	p = newParams(rng, 8, 8, 3, 8, false)
	p.levels = 1
	for i := range p.comps[1].data {
		p.comps[1].data[i], p.comps[2].data[i] = 128, 128
	}
	cs, _ = encode(p)
	img, err = Decode(wrapJP2(cs, 8, 8, 3, jp2Opts{enumCS: ecsSYCC}), Options{})
	if err != nil || img.ColorSpace != CSsRGB {
		t.Fatalf("sycc: %v %v", err, img.ColorSpace)
	}
	for i, v := range p.comps[0].data {
		for k := 0; k < 3; k++ {
			if img.Data[3*i+k] != uint8(v) {
				t.Fatalf("sycc grey pixel %d: %v want %d", i, img.Data[3*i:3*i+3], v)
			}
		}
	}
	icc := []byte("not really an ICC profile")
	img, err = Decode(wrapJP2(cs, 8, 8, 3, jp2Opts{icc: icc}), Options{})
	if err != nil || img.ColorSpace != CSICC || !bytes.Equal(img.ICC, icc) {
		t.Fatalf("icc: %v %v", err, img.ColorSpace)
	}
}

func TestReduce(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	p := newParams(rng, 50, 33, 3, 8, true)
	p.x0, p.y0 = 1, 2
	p.x1, p.y1 = 50, 33
	for c := range p.comps {
		p.comps[c] = randComp(rng, 49, 31, 8, false, true)
	}
	p.levels = 3
	cs, err := encode(p)
	if err != nil {
		t.Fatal(err)
	}
	for r, want := range [][2]int{{49, 31}, {24, 16}, {12, 8}, {6, 4}, {6, 4}} {
		img, err := Decode(cs, Options{Reduce: r})
		if err != nil {
			t.Fatal(err)
		}
		if img.Width != want[0] || img.Height != want[1] {
			t.Errorf("reduce %d: %dx%d want %v", r, img.Width, img.Height, want)
		}
	}
}

func TestTruncated(t *testing.T) {
	rng := rand.New(rand.NewSource(8))
	p := newParams(rng, 40, 30, 3, 8, true)
	p.layers = 2
	p.tw, p.th = 24, 16
	full := roundTrip(t, "truncated base", p)
	_, _, want := expectImage(p)
	prevDiff := -1
	for n := len(full); n > 0; n -= 7 {
		img, err := Decode(full[:n], Options{})
		hdrOK := n > 200 // main header is well below this
		if err != nil {
			if hdrOK {
				t.Fatalf("truncated to %d: %v", n, err)
			}
			continue
		}
		if img.Width != 40 || img.Height != 30 {
			t.Fatalf("truncated to %d: size %dx%d", n, img.Width, img.Height)
		}
		diff := 0
		for i := range want {
			d := int(want[i]) - int(img.Data[i])
			diff += d * d
		}
		_ = prevDiff
		prevDiff = diff
	}
}

func TestErrors(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	p := newParams(rng, 100, 100, 1, 8, true)
	cs, _ := encode(p)
	if _, err := Decode(cs, Options{MaxPixels: 9999}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxPixels: %v", err)
	}
	if _, err := Decode(cs, Options{MaxPixels: 10000}); err != nil {
		t.Errorf("MaxPixels exact: %v", err)
	}
	if img, err := Decode(cs, Options{MaxPixels: 9999, Reduce: 1}); err != nil || img.Width != 50 {
		t.Errorf("MaxPixels with reduce: %v", err)
	}
	for _, bad := range [][]byte{nil, {0xff}, {0xff, 0x4f, 0xff, 0x51}, []byte("\x00\x00\x00\x0cjP  \r\n\x87\n")} {
		if _, err := Decode(bad, Options{}); !errors.Is(err, ErrFormat) {
			t.Errorf("bad input %q: %v", bad, err)
		}
	}
	// HTJ2K code-block style is rejected as unsupported.
	q := append([]byte(nil), cs...)
	i := bytes.Index(q, []byte{0xff, 0x52})
	q[i+4+5+3] |= cbHT
	if _, err := Decode(q, Options{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("HT: %v", err)
	}
}
