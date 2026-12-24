package tex

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"math/rand"
	"testing"

	"browser/webgl/sir"
)

func TestHalf(t *testing.T) {
	for _, c := range []struct {
		f float32
		h uint16
	}{{0, 0}, {1, 0x3C00}, {-2, 0xC000}, {65504, 0x7BFF}, {1e9, 0x7C00}, {5.960464477539063e-08, 1}, {0.5, 0x3800}} {
		if got := FloatToHalf(c.f); got != c.h {
			t.Errorf("FloatToHalf(%v) = %#x want %#x", c.f, got, c.h)
		}
		if c.h != 0x7C00 {
			if got := HalfToFloat(c.h); got != c.f {
				t.Errorf("HalfToFloat(%#x) = %v want %v", c.h, got, c.f)
			}
		}
	}
	for h := 0; h < 0x7C00; h++ { // every finite positive half round-trips
		if FloatToHalf(HalfToFloat(uint16(h))) != uint16(h) {
			t.Fatalf("half %#x does not round-trip", h)
		}
	}
}

func TestSmallFloats(t *testing.T) {
	for v := uint32(0); v < 31<<6; v++ {
		if got := fToUfloat(ufloatToF(v, 6), 6); got != v {
			t.Fatalf("11-bit float %#x -> %v -> %#x", v, ufloatToF(v, 6), got)
		}
	}
	for v := uint32(0); v < 31<<5; v++ {
		if got := fToUfloat(ufloatToF(v, 5), 5); got != v {
			t.Fatalf("10-bit float %#x round trip %#x", v, got)
		}
	}
	e := fToRGB9e5(1, 0.5, 0.25)
	r := rgb9e5ToF(e)
	if r != [3]float32{1, 0.5, 0.25} {
		t.Errorf("rgb9e5 = %v", r)
	}
	if r := rgb9e5ToF(fToRGB9e5(1e9, -1, float32(math.NaN()))); r[0] != 65408 || r[1] != 0 || r[2] != 0 {
		t.Errorf("rgb9e5 clamp = %v", r)
	}
}

// tolerance of a stored component of format f (index k).
func tol(f *Format, k int) float64 {
	bits := int(f.Bits[k])
	switch f.Base {
	case LUMINANCE, LUMINANCE_ALPHA:
		if k < 3 {
			bits = int(f.Bits[0])
		}
	}
	if f.Kind == KindFloat {
		switch {
		case f.Internal == RGB9_E5:
			return 1.0 / 256
		case bits <= 11:
			return 1.0 / 16
		case bits == 16:
			return 1.0 / 1024
		}
		return 1e-6
	}
	if bits == 0 {
		return 0
	}
	if f.SRGB && k < 3 {
		return 1.0 / 255
	}
	return 1.0 / float64(int(1)<<bits-1) * 0.51
}

// TestCombosRoundTrip uploads data in every valid combination and checks
// the stored texels, then reads them back where readPixels allows.
func TestCombosRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const w, h = 5, 3
	for _, cb := range Combos() {
		f := Lookup(EffectiveFormat(cb.Internal, cb.Type))
		if f == nil {
			t.Fatalf("no format for %#x/%#x/%#x", cb.Internal, cb.Format, cb.Type)
		}
		cc, ok := codecFor(cb.Format, cb.Type)
		if !ok {
			t.Fatalf("no codec for %#x/%#x", cb.Format, cb.Type)
		}
		img, err := NewImage(f, cb.Internal, w, h, 1)
		if err != nil {
			t.Fatal(err)
		}
		ps := &PixelStore{Alignment: 1 + rng.Intn(4)*0 + 1}
		ps.Alignment = []int{1, 2, 4, 8}[rng.Intn(4)]
		l, err := ClientLayout(ps, w, h, 1, cb.Format, cb.Type)
		if err != nil {
			t.Fatal(err)
		}
		src := make([]byte, l.Size)
		want := make([][4]float32, w*h)
		wantI := make([][4]int32, w*h)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				p := src[l.Skip+int64(y)*l.RowStride+int64(x*cc.size):]
				if cc.integer {
					var v [4]int32
					for k := range v {
						v[k] = int32(rng.Intn(100))
						if f.Kind == KindInt {
							v[k] -= 50
						}
					}
					if f.Internal == RGB10_A2UI {
						v[3] &= 3
					}
					cc.storeI(p, v)
					wantI[y*w+x] = cc.loadI(p)
					continue
				}
				var v [4]float32
				for k := range v {
					v[k] = rng.Float32()
					if f.Kind == KindSnorm {
						v[k] = v[k]*2 - 1
					}
				}
				if cc.ds {
					v[1] = float32(rng.Intn(256))
				}
				cc.storeF(p, v)
				want[y*w+x] = cc.loadF(p)
			}
		}
		if err := img.Upload(0, 0, 0, w, h, 1, cb.Format, cb.Type, src, ps); err != nil {
			t.Fatalf("%s %#x/%#x: upload: %v", f.Name, cb.Format, cb.Type, err)
		}
		for i := 0; i < w*h; i++ {
			px := img.Data[i*f.Bytes:]
			if cc.integer {
				got := f.LoadI(px)
				exp := wantI[i]
				for k := 0; k < 4; k++ {
					if f.Bits[k] == 0 {
						continue
					}
					if got[k] != exp[k] {
						t.Fatalf("%s: texel %d = %v want %v", f.Name, i, got, exp)
					}
				}
				continue
			}
			got := f.LoadF(px)
			exp := want[i]
			if f.HasDepth() || f.HasStencil() {
				if f.HasDepth() && math.Abs(float64(got[0]-exp[0])) > 1.0/65535 {
					t.Fatalf("%s: depth %v want %v", f.Name, got[0], exp[0])
				}
				if f.HasStencil() && cb.Format == DEPTH_STENCIL && got[1] != exp[1] {
					t.Fatalf("%s: stencil %v want %v", f.Name, got[1], exp[1])
				}
				continue
			}
			for k := 0; k < 4; k++ {
				tl := tol(f, k)
				if tl == 0 {
					continue
				}
				if f.Internal == R11F_G11F_B10F || f.Internal == RGB9_E5 {
					tl *= 2
				}
				if d := math.Abs(float64(got[k] - exp[k])); d > tl+1e-6 {
					t.Fatalf("%s via %#x/%#x: texel %d comp %d = %v want %v (tol %v)", f.Name, cb.Format, cb.Type, i, k, got[k], exp[k], tl)
				}
			}
		}
		// Readback with the implementation format.
		if f.IsColor() {
			rf, rt := ReadFormat(f)
			if err := CheckRead(Caps{WebGL2: true}, f, rf, rt); err != nil {
				t.Fatalf("%s: ReadFormat pair rejected: %v", f.Name, err)
			}
			rl, _ := ClientLayout(&PixelStore{Alignment: 4}, w, h, 1, rf, rt)
			dst := make([]byte, rl.Size)
			if err := img.Read(0, 0, 0, w, h, rf, rt, dst, &PixelStore{Alignment: 4}); err != nil {
				t.Fatalf("%s: read: %v", f.Name, err)
			}
		}
	}
}

// TestSecurityRegressions covers the external review findings: pixel-store
// size overflow (#2), empty CopyImage (#16), NaN in snorm codecs (#16) and
// texelFetch of lower levels with a non-mipmap filter (#13).
func TestSecurityRegressions(t *testing.T) {
	// #2: products of large pixel-store values must not wrap.
	for _, ps := range []PixelStore{
		{Alignment: 4, RowLength: 1 << 20, ImageHeight: 1 << 20, SkipImages: 1 << 19},
		{Alignment: 4, RowLength: 1 << 20, ImageHeight: 1 << 20, SkipImages: 1 << 20},
		{Alignment: 8, RowLength: 1 << 20, ImageHeight: 1 << 20, SkipImages: 1 << 20, SkipRows: 1 << 20, SkipPixels: 1 << 20},
		{Alignment: 1, RowLength: 1 << 20, ImageHeight: 1 << 20},
	} {
		l, err := ClientLayout(&ps, 1, 1, 2, RGBA, FLOAT)
		if err == nil {
			t.Errorf("ClientLayout(%+v) = %+v, want an error", ps, l)
		}
		f := Lookup(RGBA32F)
		m, _ := NewImage(f, RGBA32F, 1, 1, 2)
		if err := m.Upload(0, 0, 0, 1, 1, 2, RGBA, FLOAT, make([]byte, 32), &ps); err == nil {
			t.Errorf("Upload with %+v accepted", ps)
		}
		if err := m.Read(0, 0, 0, 1, 1, RGBA, FLOAT, make([]byte, 16), &ps); err == nil && ps.SkipRows > 0 {
			t.Errorf("Read with %+v accepted", ps)
		}
	}
	for i := 0; i < 2000; i++ {
		rng := rand.New(rand.NewSource(int64(i)))
		v := func() int { return rng.Intn(1<<21) - 1<<19 }
		ps := PixelStore{Alignment: 1 << rng.Intn(4), RowLength: v(), ImageHeight: v(), SkipPixels: v(), SkipRows: v(), SkipImages: v()}
		l, err := ClientLayout(&ps, rng.Intn(1<<21), rng.Intn(1<<21), rng.Intn(1<<21), RGBA, FLOAT)
		if err == nil && (l.Size < 0 || l.Skip < 0 || l.Size > maxClientBytes || l.Skip > l.Size && l.Size > 0) {
			t.Fatalf("ClientLayout(%+v) = %+v", ps, l)
		}
	}
	// #16: empty images.
	f := Lookup(RGBA8)
	e0, _ := NewImage(f, RGBA8, 0, 0, 1)
	e1, _ := NewImage(f, RGBA8, 0, 0, 1)
	if err := CopyImage(e0, 0, 0, 0, e1, 0, 0, 0, 0, 0, false); err != nil {
		t.Errorf("empty CopyImage: %v", err)
	}
	if err := CopyImage(e0, 0, 0, 0, e1, 0, 0, 0, 0, 0, true); err != nil {
		t.Errorf("empty CopyImage (zero outside): %v", err)
	}
	// #16: NaN encodes as 0 in every normalised format, never panics.
	nan := float32(math.NaN())
	for _, in := range []uint32{R8_SNORM, RG8_SNORM, RGB8_SNORM, RGBA8_SNORM} {
		g := Lookup(in)
		buf := make([]byte, g.Bytes)
		g.StoreF(buf, [4]float32{nan, nan, nan, nan})
		for _, b := range buf {
			if b != 0 {
				t.Errorf("%s StoreF(NaN) = %v", g.Name, buf)
				break
			}
		}
	}
	for _, g := range Formats() {
		buf := make([]byte, g.Bytes)
		if g.IsInteger() {
			g.StoreI(buf, [4]int32{-1, 7, 0, 1})
			continue
		}
		g.StoreF(buf, [4]float32{nan, nan, nan, nan})
		if g.Kind == KindUnorm && !g.HasDepth() && !g.HasStencil() {
			for _, b := range buf {
				if b != 0 {
					t.Errorf("%s StoreF(NaN) = %v", g.Name, buf)
					break
				}
			}
		}
	}
	// #13: texelFetch sees lower levels whatever the min filter.
	tx := NewTexture(Target2D)
	l0, _ := tx.Allocate(0, 0, f, RGBA8, 2, 2, 1)
	l1, _ := tx.Allocate(0, 1, f, RGBA8, 1, 1, 1)
	fill(l0, func(x, y, z int) [4]float32 { return [4]float32{1, 0, 0, 1} })
	fill(l1, func(x, y, z int) [4]float32 { return [4]float32{0, 1, 0, 1} })
	for _, mf := range []uint32{NEAREST, LINEAR, NEAREST_MIPMAP_NEAREST} {
		sp := DefaultSampler()
		sp.MinFilter = mf
		b := Bind(tx, &sp, Caps{WebGL2: true})
		q := query(sir.TexFetch, sir.TSampler2D, 2)
		q.ILod[1] = 1
		b.Sample(q)
		if q.Out[0][0] != 1 || q.Out[1][1] != 1 || q.Out[0][1] != 0 {
			t.Errorf("texelFetch with MIN_FILTER %#x: lod0 %v lod1 %v", mf, q.Out[0][0], q.Out[1][1])
		}
		q.ILod[0] = 2 // beyond the chain
		b.Sample(q)
		if q.Out[0][0] != 0 || q.Out[3][0] != 0 {
			t.Errorf("texelFetch past the chain = %v", q.Out[0][0])
		}
	}
}

func TestPixelStore(t *testing.T) {
	ps := &PixelStore{Alignment: 4}
	l, err := ClientLayout(ps, 3, 2, 1, RGB, UNSIGNED_BYTE)
	if err != nil || l.RowStride != 12 || l.Size != 12+9 {
		t.Fatalf("layout %+v %v", l, err)
	}
	ps = &PixelStore{Alignment: 8, RowLength: 5, SkipPixels: 1, SkipRows: 2}
	l, _ = ClientLayout(ps, 2, 2, 1, RGBA, UNSIGNED_BYTE)
	if l.RowStride != 24 || l.Skip != 2*24+4 || l.Size != l.Skip+24+8 {
		t.Fatalf("layout %+v", l)
	}
	if _, err := ClientLayout(&PixelStore{RowLength: 2, SkipPixels: 1}, 2, 1, 1, RGBA, UNSIGNED_BYTE); err != InvalidOperation {
		t.Fatalf("skip+width > rowlength: %v", err)
	}
	if _, err := ClientLayout(&PixelStore{Alignment: 3}, 1, 1, 1, RGBA, UNSIGNED_BYTE); err != InvalidValue {
		t.Fatalf("bad alignment: %v", err)
	}
	if _, err := ClientLayout(&PixelStore{}, 1, 1, 1, RGBA, 0x1234); err != InvalidEnum {
		t.Fatalf("bad type: %v", err)
	}
	// 16-bit elements are not padded to alignment 1.
	l, _ = ClientLayout(&PixelStore{Alignment: 8}, 1, 2, 1, RED, FLOAT)
	if l.RowStride != 8 || l.Size != 12 {
		t.Fatalf("float rows %+v", l)
	}
	// Upload with skips, row length and flip.
	img, _ := NewImage(Lookup(R8), R8, 2, 2, 1)
	src := []byte{
		0, 0, 0, 0,
		0, 1, 2, 0,
		0, 3, 4, 0,
	}
	if err := img.Upload(0, 0, 0, 2, 2, 1, RED, UNSIGNED_BYTE, src, &PixelStore{Alignment: 1, RowLength: 4, SkipPixels: 1, SkipRows: 1}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(img.Data, []byte{1, 2, 3, 4}) {
		t.Fatalf("skip upload %v", img.Data)
	}
	img.Upload(0, 0, 0, 2, 2, 1, RED, UNSIGNED_BYTE, src, &PixelStore{Alignment: 1, RowLength: 4, SkipPixels: 1, SkipRows: 1, FlipY: true})
	if !bytes.Equal(img.Data, []byte{3, 4, 1, 2}) {
		t.Fatalf("flip upload %v", img.Data)
	}
	if err := img.Upload(0, 0, 0, 2, 2, 1, RED, UNSIGNED_BYTE, src[:5], &PixelStore{Alignment: 1}); err != nil {
		t.Fatalf("short but enough data: %v", err)
	}
	if err := img.Upload(0, 0, 0, 2, 2, 1, RED, UNSIGNED_BYTE, src[:3], &PixelStore{Alignment: 1}); err != InvalidOperation {
		t.Fatalf("too short: %v", err)
	}
	if err := img.Upload(1, 0, 0, 2, 2, 1, RED, UNSIGNED_BYTE, src, nil); err != InvalidValue {
		t.Fatalf("out of image: %v", err)
	}
	if err := img.Upload(0, 0, 0, 1, 1, 1, RED_INTEGER, UNSIGNED_BYTE, src, nil); err != InvalidOperation {
		t.Fatalf("int into unorm: %v", err)
	}
}

func TestPremultiply(t *testing.T) {
	img, _ := NewImage(Lookup(RGBA8), RGBA8, 1, 1, 1)
	img.Upload(0, 0, 0, 1, 1, 1, RGBA, UNSIGNED_BYTE, []byte{255, 128, 0, 128}, &PixelStore{Alignment: 1, Premultiply: true})
	if !bytes.Equal(img.Data, []byte{128, 64, 0, 128}) {
		t.Fatalf("premultiplied %v", img.Data)
	}
}

func TestReadClip(t *testing.T) {
	img, _ := NewImage(Lookup(RGBA8), RGBA8, 2, 2, 1)
	for i := range img.Data {
		img.Data[i] = byte(i + 1)
	}
	dst := bytes.Repeat([]byte{0xEE}, 4*4*4)
	if err := img.Read(-1, -1, 0, 4, 4, RGBA, UNSIGNED_BYTE, dst, &PixelStore{Alignment: 4}); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			p := dst[(y*4+x)*4 : (y*4+x)*4+4]
			sx, sy := x-1, y-1
			if sx < 0 || sy < 0 || sx > 1 || sy > 1 {
				if !bytes.Equal(p, []byte{0xEE, 0xEE, 0xEE, 0xEE}) {
					t.Fatalf("out-of-bounds pixel %d,%d touched: %v", x, y, p)
				}
				continue
			}
			o := (sy*2 + sx) * 4
			if !bytes.Equal(p, img.Data[o:o+4]) {
				t.Fatalf("pixel %d,%d = %v", x, y, p)
			}
		}
	}
	// Float readback of a half-float image.
	hf, _ := NewImage(Lookup(RGBA16F), RGBA16F, 1, 1, 1)
	hf.Upload(0, 0, 0, 1, 1, 1, RGBA, FLOAT, f32bytes(0.5, -2, 1e3, 1), nil)
	out := make([]byte, 16)
	hf.Read(0, 0, 0, 1, 1, RGBA, FLOAT, out, nil)
	if !bytes.Equal(out, f32bytes(0.5, -2, 1e3, 1)) {
		t.Fatalf("half float readback %v", out)
	}
	if err := CheckRead(Caps{WebGL2: true}, Lookup(RGBA8), RGBA, FLOAT); err != InvalidOperation {
		t.Fatalf("RGBA8 as FLOAT: %v", err)
	}
	if err := CheckRead(Caps{WebGL2: true}, Lookup(R32I), RGBA_INTEGER, INT); err != nil {
		t.Fatalf("R32I as INT: %v", err)
	}
}

func f32bytes(v ...float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		u := math.Float32bits(f)
		b[4*i], b[4*i+1], b[4*i+2], b[4*i+3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	}
	return b
}

func TestUploadImage(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	src.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 128}) // top-left
	src.SetNRGBA(1, 1, color.NRGBA{0, 0, 255, 255}) // bottom-right
	img, _ := NewImage(Lookup(RGBA8), RGBA8, 2, 2, 1)
	if err := img.UploadImage(0, 0, 0, 2, 2, 1, RGBA, UNSIGNED_BYTE, src, &PixelStore{}); err != nil {
		t.Fatal(err)
	}
	// Row 0 of the texture is the top row of the image.
	if !bytes.Equal(img.Data[0:4], []byte{255, 0, 0, 128}) {
		t.Fatalf("texel 0 = %v", img.Data[0:4])
	}
	img.UploadImage(0, 0, 0, 2, 2, 1, RGBA, UNSIGNED_BYTE, src, &PixelStore{FlipY: true, Premultiply: true})
	if !bytes.Equal(img.Data[8:12], []byte{128, 0, 0, 128}) || !bytes.Equal(img.Data[4:8], []byte{0, 0, 255, 255}) {
		t.Fatalf("flip+premultiply %v", img.Data)
	}
	// Premultiplied source, straight result, through a float format.
	rs := image.NewRGBA(image.Rect(0, 0, 1, 1))
	rs.Pix = []byte{100, 50, 0, 200}
	fimg, _ := NewImage(Lookup(RGBA32F), RGBA32F, 1, 1, 1)
	if err := fimg.UploadImage(0, 0, 0, 1, 1, 1, RGBA, FLOAT, rs, nil); err != nil {
		t.Fatal(err)
	}
	v := fimg.Fmt.LoadF(fimg.Data)
	if math.Abs(float64(v[0])-float64(128)/255) > 1e-6 || math.Abs(float64(v[3])-200.0/255) > 1e-6 {
		t.Fatalf("unpremultiplied float %v", v)
	}
	// 4444 quantisation through the requested type.
	q, _ := NewImage(Lookup(RGBA4), RGBA, 1, 1, 1)
	q.UploadImage(0, 0, 0, 1, 1, 1, RGBA, UNSIGNED_SHORT_4_4_4_4, rs, &PixelStore{Premultiply: true})
	if q.Data[1] != 0x63 { // r=100/255 -> 6, g=50/255 -> 3
		t.Fatalf("4444 %x", q.Data)
	}
	if err := img.UploadImage(0, 0, 0, 2, 2, 1, RGBA, UNSIGNED_BYTE, src, &PixelStore{SkipPixels: 1}); err != InvalidOperation {
		t.Fatalf("sub-rect beyond source: %v", err)
	}
}

func TestCopyImage(t *testing.T) {
	src, _ := NewImage(Lookup(RGBA8), RGBA8, 2, 2, 1)
	for i := range src.Data {
		src.Data[i] = byte(10 * (i + 1))
	}
	dst, _ := NewImage(Lookup(L8), LUMINANCE, 3, 3, 1)
	for i := range dst.Data {
		dst.Data[i] = 7
	}
	if err := CopyImage(dst, 0, 0, 0, src, 1, 1, 0, 3, 3, false); err != nil {
		t.Fatal(err)
	}
	if dst.Data[0] != src.Data[12] || dst.Data[1] != 7 || dst.Data[3] != 7 {
		t.Fatalf("copy %v", dst.Data)
	}
	CopyImage(dst, 0, 0, 0, src, 1, 1, 0, 3, 3, true)
	if dst.Data[1] != 0 {
		t.Fatalf("zeroOutside %v", dst.Data)
	}
}

func fill(img *Image, fn func(x, y, z int) [4]float32) {
	for z := 0; z < img.D; z++ {
		for y := 0; y < img.H; y++ {
			for x := 0; x < img.W; x++ {
				o := img.Offset(x, y, z)
				img.Fmt.StoreF(img.Data[o:o+img.Fmt.Bytes], fn(x, y, z))
			}
		}
	}
}

func query(kind sir.TexKind, typ sir.Type, n int) *sir.TexQuery {
	q := &sir.TexQuery{Kind: kind, Type: typ, N: n, Active: 1<<uint(n) - 1}
	for k := 0; k < 3; k++ {
		q.Coord[k] = make([]float32, n)
		q.ICoord[k] = make([]int32, n)
		q.DPdx[k] = make([]float32, n)
		q.DPdy[k] = make([]float32, n)
	}
	for k := 0; k < 4; k++ {
		q.Out[k] = make([]float32, n)
		q.OutI[k] = make([]int32, n)
	}
	q.Ref = make([]float32, n)
	q.Lod = make([]float32, n)
	q.ILod = make([]int32, n)
	return q
}

func near(a, b float32) bool { return math.Abs(float64(a-b)) < 2e-3 }

func TestSample2D(t *testing.T) {
	tx := NewTexture(Target2D)
	img, _ := tx.Allocate(0, 0, Lookup(RGBA8), RGBA8, 4, 4, 1)
	fill(img, func(x, y, z int) [4]float32 { return [4]float32{float32(x) / 3, float32(y) / 3, 0, 1} })
	s := DefaultSampler()
	s.MinFilter, s.MagFilter = NEAREST, NEAREST
	c := Caps{WebGL2: true}
	b := Bind(tx, &s, c)
	q := query(sir.TexSample, sir.TSampler2D, 4)
	coords := [][2]float32{{0.1, 0.1}, {0.9, 0.4}, {1.1, -0.1}, {-0.1, 0.6}}
	for i, cc := range coords {
		q.Coord[0][i], q.Coord[1][i] = cc[0], cc[1]
	}
	b.Sample(q)
	// REPEAT: 1.1 -> 0.1 (texel 0); -0.1 -> 0.9 (texel 3).
	exp := [][2]float32{{0, 0}, {1, 1.0 / 3}, {0, 1}, {1, 2.0 / 3}}
	for i, e := range exp {
		if !near(q.Out[0][i], e[0]) || !near(q.Out[1][i], e[1]) {
			t.Errorf("nearest lane %d = %v,%v want %v", i, q.Out[0][i], q.Out[1][i], e)
		}
	}
	// CLAMP + LINEAR (fast path) at a texel boundary.
	s.MinFilter, s.MagFilter = LINEAR, LINEAR
	s.WrapS, s.WrapT = CLAMP_TO_EDGE, CLAMP_TO_EDGE
	b = Bind(tx, &s, c)
	q.Coord[0][0], q.Coord[1][0] = 0.5, 0.125 // between texels 1 and 2 in x; centre of row 0
	q.Coord[0][1], q.Coord[1][1] = -5, 5
	b.Sample(q)
	if !near(q.Out[0][0], 0.5) || !near(q.Out[1][0], 0) {
		t.Errorf("linear = %v,%v", q.Out[0][0], q.Out[1][0])
	}
	if !near(q.Out[0][1], 0) || !near(q.Out[1][1], 1) {
		t.Errorf("clamped linear = %v,%v", q.Out[0][1], q.Out[1][1])
	}
	// MIRRORED_REPEAT nearest: s = 1.1 mirrors to texel 3.
	s.MinFilter, s.MagFilter = NEAREST, NEAREST
	s.WrapS = MIRRORED_REPEAT
	b = Bind(tx, &s, c)
	q.Coord[0][0], q.Coord[1][0] = 1.1, 0.1
	b.Sample(q)
	if !near(q.Out[0][0], 1) {
		t.Errorf("mirrored = %v", q.Out[0][0])
	}
	// Incomplete (mipmap filter without levels) -> (0,0,0,1).
	s = DefaultSampler()
	b = Bind(tx, &s, c)
	b.Sample(q)
	if q.Out[0][0] != 0 || q.Out[3][0] != 1 {
		t.Errorf("incomplete sample = %v %v", q.Out[0][0], q.Out[3][0])
	}
	// texelFetch out of range -> 0.
	s.MinFilter = NEAREST
	b = Bind(tx, &s, c)
	f := query(sir.TexFetch, sir.TSampler2D, 2)
	f.ICoord[0][0], f.ICoord[1][0] = 3, 0
	f.ICoord[0][1], f.ICoord[1][1] = 4, 0
	b.Sample(f)
	if !near(f.Out[0][0], 1) || f.Out[3][1] != 0 || f.Out[0][1] != 0 {
		t.Errorf("fetch = %v / %v", f.Out[0][0], f.Out[3][1])
	}
	sz := query(sir.TexSize, sir.TSampler2D, 1)
	b.Sample(sz)
	if sz.OutI[0][0] != 4 || sz.OutI[1][0] != 4 {
		t.Errorf("size = %v", sz.OutI[0][0])
	}
}

func TestMipmapAndLod(t *testing.T) {
	tx := NewTexture(Target2D)
	img, _ := tx.Allocate(0, 0, Lookup(RGBA8), RGBA8, 8, 8, 1)
	fill(img, func(x, y, z int) [4]float32 {
		if (x+y)&1 == 0 {
			return [4]float32{1, 1, 1, 1}
		}
		return [4]float32{0, 0, 0, 1}
	})
	c := Caps{WebGL2: true}
	if err := tx.GenerateMipmap(c); err != nil {
		t.Fatal(err)
	}
	for l := 1; l <= 3; l++ {
		m := tx.Image(0, l)
		if m == nil || m.W != 8>>l {
			t.Fatalf("level %d = %+v", l, m)
		}
		if m.Data[0] != 128 { // average of the checkerboard
			t.Fatalf("level %d texel %v", l, m.Data[:4])
		}
	}
	s := DefaultSampler()
	s.MinFilter = NEAREST_MIPMAP_NEAREST
	b := Bind(tx, &s, c)
	if !b.Complete() {
		t.Fatal("not complete after GenerateMipmap")
	}
	q := query(sir.TexSample, sir.TSampler2D, 2)
	q.Coord[0][0], q.Coord[1][0] = 0.0625, 0.0625 // texel 0 at level 0 (white)
	q.Coord[0][1], q.Coord[1][1] = 0.0625, 0.0625
	q.DPdx[0][0] = 1.0 / 8 // one texel per pixel: lod 0
	q.DPdx[0][1] = 4.0 / 8 // four texels: lod 2
	b.Sample(q)
	if !near(q.Out[0][0], 1) || !near(q.Out[0][1], 128.0/255) {
		t.Errorf("lod sampling %v %v", q.Out[0][0], q.Out[0][1])
	}
	// MaxLod clamps to level 0; base level 1 starts there.
	s.MaxLod = 0
	b = Bind(tx, &s, c)
	b.Sample(q)
	if !near(q.Out[0][1], 1) {
		t.Errorf("max lod %v", q.Out[0][1])
	}
	s.MaxLod = 1000
	tx.BaseLevel = 1
	b = Bind(tx, &s, c)
	q.DPdx[0][0] = 0
	b.Sample(q)
	if !near(q.Out[0][0], 128.0/255) {
		t.Errorf("base level %v", q.Out[0][0])
	}
	// Explicit LOD and bias.
	tx.BaseLevel = 0
	b = Bind(tx, &s, c)
	ql := query(sir.TexSampleLod, sir.TSampler2D, 1)
	ql.Coord[0][0], ql.Coord[1][0] = 0.0625, 0.0625
	ql.Lod[0] = 3
	b.Sample(ql)
	if !near(ql.Out[0][0], 128.0/255) {
		t.Errorf("textureLod %v", ql.Out[0][0])
	}
	// Bias beyond 2 still selects smaller levels (glsl-function-texture2d-bias).
	tb := NewTexture(Target2D)
	for l := 0; l <= 3; l++ {
		m, _ := tb.Allocate(0, l, Lookup(RGBA8), RGBA8, 8>>l, 8>>l, 1)
		v := float32(l) / 3
		fill(m, func(x, y, z int) [4]float32 { return [4]float32{v, 0, 0, 1} })
	}
	bb := Bind(tb, &s, c)
	qb := query(sir.TexSampleBias, sir.TSampler2D, 2)
	for i := 0; i < 2; i++ {
		qb.Coord[0][i], qb.Coord[1][i] = 0.5, 0.5
		qb.DPdx[0][i] = 1.0 / 8 // lod 0 before bias
	}
	qb.Lod[0], qb.Lod[1] = 3, 5
	bb.Sample(qb)
	if !near(qb.Out[0][0], 1) || !near(qb.Out[0][1], 1) {
		t.Errorf("bias 3/5 sampled %v %v, want the last level", qb.Out[0][0], qb.Out[0][1])
	}
	// sRGB mipmaps average in linear space.
	ts := NewTexture(Target2D)
	si, _ := ts.Allocate(0, 0, Lookup(SRGB8_ALPHA8), SRGB8_ALPHA8, 2, 1, 1)
	copy(si.Data, []byte{255, 255, 255, 255, 0, 0, 0, 255})
	ts.GenerateMipmap(c)
	if got := ts.Image(0, 1).Data[0]; got != 188 { // linear 0.5 encodes to 188
		t.Errorf("sRGB mip %d", got)
	}
}

func TestTexelFastDecode(t *testing.T) {
	for _, in := range []uint32{R8, A8, L8, LA8, RG8, RGB8, RGBA8, SRGB8, SRGB8_ALPHA8} {
		f := Lookup(in)
		tx := NewTexture(Target2D)
		m, err := tx.Allocate(0, 0, f, in, 16, 16, 1)
		if err != nil {
			t.Fatal(err)
		}
		for i := range m.Data {
			m.Data[i] = byte(i * 37)
		}
		s := DefaultSampler()
		s.MinFilter = NEAREST
		b := Bind(tx, &s, Caps{WebGL2: true})
		if in != RGBA8 && in != SRGB8_ALPHA8 && b.k8 == k8None {
			t.Fatalf("%s has no fast decode", f.Name)
		}
		for y := 0; y < 16; y++ {
			for x := 0; x < 16; x++ {
				if got, want := b.texel(m, x, y, 0), f.LoadLinear(m.Texel(x, y, 0)); got != want {
					t.Fatalf("%s texel %d,%d = %v want %v", f.Name, x, y, got, want)
				}
			}
		}
	}
}

// TestUploadImageStraight: straight-alpha and 16-bit DOM image sources
// keep colour at alpha 0 and their precision (gl-teximage, tex-image-10bpc).
func TestUploadImageStraight(t *testing.T) {
	ps := &PixelStore{Alignment: 4}
	// Paletted with a transparent coloured entry, and NRGBA64.
	pal := image.NewPaletted(image.Rect(0, 0, 2, 1), color.Palette{color.NRGBA{255, 0, 255, 0}, color.NRGBA{10, 20, 30, 128}})
	pal.Pix[1] = 1
	n64 := image.NewNRGBA64(image.Rect(0, 0, 2, 1))
	n64.SetNRGBA64(0, 0, color.NRGBA64{0xffff, 0, 0xffff, 0})
	n64.SetNRGBA64(1, 0, color.NRGBA64{10 * 0x101, 20 * 0x101, 30 * 0x101, 128 * 0x101})
	for _, src := range []image.Image{pal, n64} {
		for _, fast := range []bool{true, false} {
			in, format := uint32(RGBA8), uint32(RGBA)
			if !fast {
				in, format = RGB8, RGB // generic float path
			}
			m, _ := NewImage(Lookup(in), in, 2, 1, 1)
			if err := m.UploadImage(0, 0, 0, 2, 1, 1, format, UNSIGNED_BYTE, src, ps); err != nil {
				t.Fatal(err)
			}
			if p := m.Texel(0, 0, 0); p[0] != 255 || p[1] != 0 || p[2] != 255 {
				t.Errorf("%T into %s: alpha-0 texel %v lost its colour", src, m.Fmt.Name, p)
			}
			if p := m.Texel(1, 0, 0); p[0] != 10 || p[1] != 20 || p[2] != 30 {
				t.Errorf("%T into %s: half-alpha texel %v", src, m.Fmt.Name, p)
			}
		}
	}
	// 16-bit ramp 0..7/1023 keeps 8 distinct values in RGB10_A2.
	ramp := image.NewNRGBA64(image.Rect(0, 0, 8, 1))
	for x := 0; x < 8; x++ {
		ramp.SetNRGBA64(x, 0, color.NRGBA64{uint16(x * 65535 / 1023), 0, 0, 0xffff})
	}
	m, _ := NewImage(Lookup(RGB10_A2), RGB10_A2, 8, 1, 1)
	if err := m.UploadImage(0, 0, 0, 8, 1, 1, RGBA, UNSIGNED_INT_2_10_10_10_REV, ramp, ps); err != nil {
		t.Fatal(err)
	}
	seen := map[uint32]bool{}
	for x := 0; x < 8; x++ {
		p := m.Texel(x, 0, 0)
		seen[uint32(p[0])|uint32(p[1])<<8|uint32(p[2])<<16|uint32(p[3])<<24] = true
	}
	if len(seen) != 8 {
		t.Errorf("10-bit ramp crushed to %d values", len(seen))
	}
}

// TestFastMipLinear compares the RGBA8 trilinear fast path with the
// generic per-lane sampler.
func TestFastMipLinear(t *testing.T) {
	for _, in := range []uint32{RGBA8, SRGB8_ALPHA8} {
		testFastMipLinear(t, in)
	}
}

// refBilinear is an independent LINEAR lookup of one level through the
// generic texel decode (Format.LoadLinear), for the fast-path tests.
func refBilinear(m *Image, s, tc float32, wrap uint32) [4]float32 {
	s, tc = prewrap(s, wrap), prewrap(tc, wrap)
	u, v := s*float32(m.W)-0.5, tc*float32(m.H)-0.5
	i0, j0 := floorI(u), floorI(v)
	a, c := frac(u, i0), frac(v, j0)
	tx := func(i, j int) [4]float32 {
		return m.Fmt.LoadLinear(m.Texel(wrapIdx(i, m.W, wrap), wrapIdx(j, m.H, wrap), 0))
	}
	return lerp4(lerp4(tx(i0, j0), tx(i0+1, j0), a), lerp4(tx(i0, j0+1), tx(i0+1, j0+1), a), c)
}

func testFastMipLinear(t *testing.T, in uint32) {
	tx := NewTexture(Target2D)
	img, _ := tx.Allocate(0, 0, Lookup(in), in, 64, 32, 1)
	for i := range img.Data {
		img.Data[i] = byte(i*29 + i>>5)
	}
	c := Caps{WebGL2: true}
	tx.GenerateMipmap(c)
	rng := rand.New(rand.NewSource(5))
	for _, mf := range []uint32{LINEAR_MIPMAP_LINEAR, LINEAR_MIPMAP_NEAREST, LINEAR, NEAREST} {
		for _, wrap := range []uint32{REPEAT, CLAMP_TO_EDGE, MIRRORED_REPEAT} {
			for _, kind := range []sir.TexKind{sir.TexSample, sir.TexSampleBias, sir.TexSampleLod} {
				sp := DefaultSampler()
				sp.MinFilter, sp.WrapS, sp.WrapT = mf, wrap, wrap
				if mf == NEAREST {
					sp.MagFilter = NEAREST
				}
				sp.MinLod, sp.MaxLod = -1, 4.5
				b := Bind(tx, &sp, c)
				q := query(kind, sir.TSampler2D, 64)
				for i := 0; i < 64; i++ {
					q.Coord[0][i], q.Coord[1][i] = rng.Float32()*4-2, rng.Float32()*4-2
					q.DPdx[0][i], q.DPdy[1][i] = rng.Float32()*0.3, rng.Float32()*0.3
					q.DPdx[1][i] = rng.Float32() * 0.05
					q.Lod[i] = rng.Float32()*8 - 3
				}
				q.Active = 0xFFFF_FFFF_FFFF_FF7F
				b.Sample(q)
				for i := 0; i < 64; i++ {
					if i == 7 {
						continue
					}
					got := [4]float32{q.Out[0][i], q.Out[1][i], q.Out[2][i], q.Out[3][i]}
					lam := b.lambda(q, i)
					want := b.sampleF(q, i, lam, false)
					if got != want {
						t.Fatalf("%s filter %#x wrap %#x kind %v lane %d: %v want %v", b.f.Name, mf, wrap, kind, i, got, want)
					}
					// independent reference through LoadLinear (LINEAR levels)
					l0, l1, w, linear := b.levelsFor(lam)
					if !linear {
						continue
					}
					ref := refBilinear(b.levels[0][l0-b.base], q.Coord[0][i], q.Coord[1][i], wrap)
					if w > 0 && l1 != l0 {
						ref = lerp4(ref, refBilinear(b.levels[0][l1-b.base], q.Coord[0][i], q.Coord[1][i], wrap), w)
					}
					for k := 0; k < 4; k++ {
						if d := got[k] - ref[k]; d > 1e-6 || d < -1e-6 {
							t.Fatalf("%s filter %#x wrap %#x lane %d: %v, reference %v", b.f.Name, mf, wrap, i, got, ref)
						}
					}
				}
			}
		}
	}
}

func TestRenderbufferDepthInit(t *testing.T) {
	for _, in := range []uint32{DEPTH_COMPONENT16, DEPTH_COMPONENT24, DEPTH24_STENCIL8, DEPTH_COMPONENT32F, DEPTH32F_STENCIL8, RGBA8} {
		f := Lookup(in)
		rb, err := NewRenderbuffer(f, 5, 3, 0)
		if err != nil {
			t.Fatal(err)
		}
		for y := 0; y < 3; y++ {
			for x := 0; x < 5; x++ {
				px := rb.Img.Texel(x, y, 0)
				if f.HasDepth() && (f.LoadDepth(px) != 1 || f.LoadStencil(px) != 0) {
					t.Fatalf("%s texel %d,%d depth %v stencil %d", f.Name, x, y, f.LoadDepth(px), f.LoadStencil(px))
				}
				if !f.HasDepth() && px[0]|px[1]|px[2]|px[3] != 0 {
					t.Fatalf("%s texel not zero", f.Name)
				}
			}
		}
	}
}

func TestCube(t *testing.T) {
	tx := NewTexture(TargetCube)
	for f := 0; f < 6; f++ {
		img, _ := tx.Allocate(f, 0, Lookup(RGBA8), RGBA8, 2, 2, 1)
		ff := f
		fill(img, func(x, y, z int) [4]float32 { return [4]float32{float32(ff) / 5, float32(x), float32(y), 1} })
	}
	s := DefaultSampler()
	s.MinFilter, s.MagFilter = NEAREST, NEAREST
	b := Bind(tx, &s, Caps{WebGL2: true})
	q := query(sir.TexSample, sir.TSamplerCube, 6)
	dirs := [][3]float32{{1, 0.1, 0.1}, {-1, 0, 0}, {0.2, 1, 0}, {0, -1, 0.3}, {0, 0, 1}, {0, 0, -1}}
	for i, d := range dirs {
		q.Coord[0][i], q.Coord[1][i], q.Coord[2][i] = d[0], d[1], d[2]
	}
	b.Sample(q)
	for i := range dirs {
		if !near(q.Out[0][i], float32(i)/5) {
			t.Errorf("dir %v -> face %v", dirs[i], q.Out[0][i]*5)
		}
	}
	// +X face, sc = -z, tc = -y: direction (1, 0.5, 0.5) -> s,t < 0.5 -> texel (0,0).
	q.Coord[0][0], q.Coord[1][0], q.Coord[2][0] = 1, 0.5, 0.5
	b.Sample(q)
	if q.Out[1][0] != 0 || q.Out[2][0] != 0 {
		t.Errorf("+X texel %v,%v", q.Out[1][0], q.Out[2][0])
	}
	// Linear filtering across a seam stays finite and in range.
	s.MinFilter, s.MagFilter = LINEAR, LINEAR
	b = Bind(tx, &s, Caps{WebGL2: true})
	q.Coord[0][0], q.Coord[1][0], q.Coord[2][0] = 1, 0.99, 0.99
	b.Sample(q)
	for k := 0; k < 4; k++ {
		if v := q.Out[k][0]; !(v >= 0 && v <= 1) {
			t.Errorf("seam sample comp %d = %v", k, v)
		}
	}
	// Cube incomplete when a face is missing.
	t2 := NewTexture(TargetCube)
	t2.Allocate(0, 0, Lookup(RGBA8), RGBA8, 2, 2, 1)
	if t2.Complete(Caps{WebGL2: true}, &s) {
		t.Error("cube with one face is complete")
	}
}

func TestShadowAndInt(t *testing.T) {
	tx := NewTexture(Target2D)
	img, _ := tx.Allocate(0, 0, Lookup(DEPTH_COMPONENT32F), DEPTH_COMPONENT32F, 2, 1, 1)
	copy(img.Data, f32bytes(0.25, 0.75))
	s := DefaultSampler()
	s.MinFilter, s.MagFilter = NEAREST, NEAREST
	s.CompareMode, s.CompareFunc = COMPARE_REF_TO_TEXTURE, LEQUAL
	b := Bind(tx, &s, Caps{WebGL2: true})
	q := query(sir.TexSample, sir.TSampler2DShadow, 2)
	q.Coord[0][0], q.Coord[0][1] = 0.25, 0.75
	q.Ref[0], q.Ref[1] = 0.5, 0.5
	b.Sample(q)
	if q.Out[0][0] != 0 || q.Out[0][1] != 1 {
		t.Errorf("shadow %v %v", q.Out[0][0], q.Out[0][1])
	}
	// PCF: linear filter at the midpoint gives 0.5.
	s.MinFilter, s.MagFilter = LINEAR, LINEAR
	b = Bind(tx, &s, Caps{WebGL2: true})
	q.Coord[0][0] = 0.5
	b.Sample(q)
	if !near(q.Out[0][0], 0.5) {
		t.Errorf("pcf %v", q.Out[0][0])
	}
	// Depth with LINEAR and no compare mode is incomplete in WebGL 2.
	s.CompareMode = NONE
	if tx.Complete(Caps{WebGL2: true}, &s) {
		t.Error("linear depth without compare is complete")
	}
	// Integer texture.
	ti := NewTexture(Target2D)
	ii, _ := ti.Allocate(0, 0, Lookup(RGBA32I), RGBA32I, 1, 1, 1)
	ii.Fmt.StoreI(ii.Data, [4]int32{-7, 8, 9, 10})
	si := DefaultSampler()
	si.MinFilter, si.MagFilter = NEAREST, NEAREST
	bi := Bind(ti, &si, Caps{WebGL2: true})
	qi := query(sir.TexSample, sir.TISampler2D, 1)
	bi.Sample(qi)
	if qi.OutI[0][0] != -7 || qi.OutI[3][0] != 10 {
		t.Errorf("int sample %v", qi.OutI[0][0])
	}
	si.MagFilter = LINEAR
	if ti.Complete(Caps{WebGL2: true}, &si) {
		t.Error("linear integer texture complete")
	}
}

func Test3DAndArray(t *testing.T) {
	tx := NewTexture(Target3D)
	img, _ := tx.Allocate(0, 0, Lookup(R8), R8, 2, 2, 2)
	fill(img, func(x, y, z int) [4]float32 { return [4]float32{float32(z), 0, 0, 1} })
	s := DefaultSampler()
	s.MinFilter, s.MagFilter = LINEAR, LINEAR
	s.WrapR = CLAMP_TO_EDGE
	b := Bind(tx, &s, Caps{WebGL2: true})
	q := query(sir.TexSample, sir.TSampler3D, 1)
	q.Coord[0][0], q.Coord[1][0], q.Coord[2][0] = 0.5, 0.5, 0.5
	b.Sample(q)
	if !near(q.Out[0][0], 0.5) {
		t.Errorf("3D trilinear %v", q.Out[0][0])
	}
	ta := NewTexture(Target2DArray)
	ai, _ := ta.Allocate(0, 0, Lookup(R8), R8, 1, 1, 3)
	copy(ai.Data, []byte{0, 100, 200})
	s.MinFilter, s.MagFilter = NEAREST, NEAREST
	ba := Bind(ta, &s, Caps{WebGL2: true})
	qa := query(sir.TexSample, sir.TSampler2DArray, 3)
	qa.Coord[2][0], qa.Coord[2][1], qa.Coord[2][2] = 1.4, 7, -3
	ba.Sample(qa)
	if !near(qa.Out[0][0], 100.0/255) || !near(qa.Out[0][1], 200.0/255) || qa.Out[0][2] != 0 {
		t.Errorf("array layers %v %v %v", qa.Out[0][0], qa.Out[0][1], qa.Out[0][2])
	}
}

func TestStorageAndBytes(t *testing.T) {
	tx := NewTexture(TargetCube)
	if err := tx.Storage(3, Lookup(RGBA8), 4, 4, 1); err != nil {
		t.Fatal(err)
	}
	if got, want := tx.Bytes(), int64(6*(64+16+4)); got != want {
		t.Fatalf("bytes %d want %d", got, want)
	}
	if tx.SetImage(0, 0, nil) != InvalidOperation {
		t.Fatal("immutable texture accepted SetImage")
	}
	if NewTexture(Target2D).Storage(4, Lookup(RGBA8), 4, 4, 1) != InvalidOperation {
		t.Fatal("too many levels accepted")
	}
	if _, err := ImageBytes(Lookup(RGBA32F), 1<<16, 1<<16, 1); err != OutOfMemory {
		t.Fatalf("huge image: %v", err)
	}
	// WebGL 1 NPOT rule.
	n := NewTexture(Target2D)
	n.Allocate(0, 0, Lookup(RGBA8), RGBA, 3, 3, 1)
	s := DefaultSampler()
	s.MinFilter = LINEAR
	if n.Complete(Caps{}, &s) {
		t.Fatal("NPOT with REPEAT complete in WebGL 1")
	}
	s.WrapS, s.WrapT = CLAMP_TO_EDGE, CLAMP_TO_EDGE
	if !n.Complete(Caps{}, &s) {
		t.Fatal("NPOT clamp incomplete")
	}
}

func TestCombosValidation(t *testing.T) {
	c1 := Caps{}
	if _, err := CheckCombo(c1, RGBA, RGBA, FLOAT); err != InvalidOperation {
		t.Errorf("float without ext: %v", err)
	}
	if f, err := CheckCombo(Caps{Ext: ExtTextureFloat}, RGBA, RGBA, FLOAT); err != nil || f.Internal != RGBA32F {
		t.Errorf("float with ext: %v", err)
	}
	if _, err := CheckCombo(Caps{WebGL2: true}, RGBA8, RGBA, FLOAT); err != InvalidOperation {
		t.Errorf("RGBA8/FLOAT: %v", err)
	}
	if _, err := CheckCombo(Caps{WebGL2: true}, RGBA8, 0x9999, UNSIGNED_BYTE); err != InvalidEnum {
		t.Errorf("bad format: %v", err)
	}
	sized, _ := NewImage(Lookup(RGBA8), RGBA8, 1, 1, 1)
	if err := CheckImageSubImage(Caps{WebGL2: true}, sized, RGBA, UNSIGNED_BYTE); err != nil {
		t.Error(err)
	}
	unsized, _ := NewImage(Lookup(RGBA8), RGBA, 1, 1, 1)
	if err := CheckImageSubImage(Caps{}, unsized, RGBA, UNSIGNED_SHORT_4_4_4_4); err != InvalidOperation {
		t.Errorf("unsized type change: %v", err)
	}
	if err := CheckImageSubImage(Caps{}, unsized, RGBA, UNSIGNED_BYTE); err != nil {
		t.Errorf("unsized same type: %v", err)
	}
	lum, _ := NewImage(Lookup(L8), LUMINANCE, 1, 1, 1)
	if err := CheckImageSubImage(Caps{}, lum, LUMINANCE, UNSIGNED_BYTE); err != nil {
		t.Errorf("luminance: %v", err)
	}
}

// FuzzUpload exercises the size math and conversions with random
// parameters: never panic.
func FuzzUpload(f *testing.F) {
	f.Add(uint16(3), uint16(2), uint8(1), uint8(4), uint8(0), uint8(0), uint8(0), uint8(0), uint8(0), uint16(64), int16(0), int16(0))
	formats := Formats()
	combos := Combos()
	f.Fuzz(func(t *testing.T, w, h uint16, d, align, rl, skp, skr, combo, fl uint8, n uint16, rx, ry int16) {
		cb := combos[int(combo)%len(combos)]
		fm := Lookup(EffectiveFormat(cb.Internal, cb.Type))
		_ = formats
		img, err := NewImage(fm, cb.Internal, 7, 5, 3)
		if err != nil {
			t.Fatal(err)
		}
		ps := &PixelStore{Alignment: int(align % 9), RowLength: int(rl), SkipPixels: int(skp % 16), SkipRows: int(skr % 16), FlipY: fl&1 != 0, Premultiply: fl&2 != 0}
		src := make([]byte, int(n)%4096)
		for i := range src {
			src[i] = byte(i*31 + int(fl))
		}
		ww, hh, dd := int(w%12), int(h%12), int(d%5)
		_, _ = ClientLayout(ps, ww, hh, dd, cb.Format, cb.Type)
		_ = img.Upload(int(rx%8), int(ry%8), 0, ww, hh, dd, cb.Format, cb.Type, src, ps)
		_ = img.Read(int(rx), int(ry), int(d%4), ww, hh, cb.Format, cb.Type, src, ps)
		rf, rt := ReadFormat(Lookup(RGBA8))
		_ = img.Read(int(rx), int(ry), 0, ww, hh, rf, rt, src, ps)
		dst, _ := NewImage(fm, cb.Internal, 4, 4, 2)
		_ = CopyImage(dst, int(rx%5), int(ry%5), int(d%3), img, int(rx), int(ry), int(skp%4)-1, ww, hh, fl&4 != 0)
		tx := NewTexture(Target(fl % 4))
		tx.SetImage(0, 0, img)
		tx.BaseLevel, tx.MaxLevel = int(skr%3), int(rl%14)
		_ = tx.GenerateMipmap(Caps{WebGL2: fl&8 != 0, Ext: Ext(n)})
	})
}

// FuzzSample samples random textures with random coordinates.
func FuzzSample(f *testing.F) {
	f.Add(uint8(0), uint8(0), uint8(0), float32(0.5), float32(0.5), float32(0.5), float32(0), uint8(0), int32(0))
	f.Fuzz(func(t *testing.T, tg, fi, filt uint8, s0, s1, s2, lod float32, kind uint8, ic int32) {
		fs := Formats()
		fm := fs[int(fi)%len(fs)]
		target := Target(tg % 4)
		tx := NewTexture(target)
		dd := 1
		if target == Target3D || target == Target2DArray {
			dd = 3
		}
		for face := 0; face < tx.Faces(); face++ {
			img, _ := tx.Allocate(face, 0, fm, fm.Internal, 4, 4, dd)
			for i := range img.Data {
				img.Data[i] = byte(i * 7)
			}
		}
		if tg&16 != 0 {
			tx.GenerateMipmap(Caps{WebGL2: true, Ext: ExtTextureFloatLinear})
		}
		filters := []uint32{NEAREST, LINEAR, NEAREST_MIPMAP_NEAREST, LINEAR_MIPMAP_NEAREST, NEAREST_MIPMAP_LINEAR, LINEAR_MIPMAP_LINEAR}
		wraps := []uint32{REPEAT, CLAMP_TO_EDGE, MIRRORED_REPEAT}
		s := DefaultSampler()
		s.MinFilter = filters[int(filt)%6]
		s.MagFilter = filters[int(filt>>3)%2]
		s.WrapS, s.WrapT, s.WrapR = wraps[int(filt)%3], wraps[int(filt>>2)%3], wraps[int(filt>>4)%3]
		if filt&64 != 0 {
			s.CompareMode = COMPARE_REF_TO_TEXTURE
		}
		b := Bind(tx, &s, Caps{WebGL2: true, Ext: ExtTextureFloatLinear})
		types := []sir.Type{sir.TSampler2D, sir.TSamplerCube, sir.TSampler3D, sir.TSampler2DArray, sir.TSampler2DShadow, sir.TISampler2D, sir.TUSampler3D, sir.TSamplerCubeShadow}
		q := query(sir.TexKind(kind%6), types[int(kind/8)%len(types)], 8)
		for i := 0; i < 8; i++ {
			q.Coord[0][i], q.Coord[1][i], q.Coord[2][i] = s0*float32(i), s1-float32(i), s2
			q.DPdx[0][i], q.DPdy[1][i] = lod, -lod
			q.Lod[i] = lod
			q.Ref[i] = s2
			q.ICoord[0][i], q.ICoord[1][i], q.ICoord[2][i] = ic, ic+int32(i), -ic
			q.ILod[i] = ic % 4
		}
		q.HasOff = kind&64 != 0
		q.Offset = [3]int32{-8, 7, 3}
		b.Sample(q)
	})
}
