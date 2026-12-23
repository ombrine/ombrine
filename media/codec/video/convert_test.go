package video

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand"
	"testing"

	"browser/imagecodec"
	"browser/media"
)

// ---- naive references ----

// refPlanes is an unrotated or rotated reference I420 image.
type refPlanes struct {
	w, h    int
	y, u, v []byte // tightly packed
}

func clampi(v, lo, hi int) int { return min(max(v, lo), hi) }

// refRGB returns pixel (x, y) of an RGB-family source.
func cvRefRGB(src *RawImage, x, y int) (r, g, b int) {
	p := src.Planes[0][y*src.Strides[0]:]
	switch src.Format {
	case PixBGRA:
		q := p[4*x:]
		return int(q[2]), int(q[1]), int(q[0])
	case PixRGBA:
		q := p[4*x:]
		return int(q[0]), int(q[1]), int(q[2])
	case PixRGB24:
		q := p[3*x:]
		return int(q[0]), int(q[1]), int(q[2])
	}
	panic("not rgb")
}

// refConvert converts src without rotation, pixel by pixel.
func refConvert(src *RawImage) refPlanes {
	w, h := src.Width, src.Height
	cw, ch := (w+1)/2, (h+1)/2
	o := refPlanes{w: w, h: h, y: make([]byte, w*h), u: make([]byte, cw*ch), v: make([]byte, cw*ch)}
	P, S := src.Planes, src.Strides
	switch src.Format {
	case PixI420, PixNV12, PixNV21:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o.y[y*w+x] = P[0][y*S[0]+x]
			}
		}
		for j := 0; j < ch; j++ {
			for i := 0; i < cw; i++ {
				switch src.Format {
				case PixI420:
					o.u[j*cw+i], o.v[j*cw+i] = P[1][j*S[1]+i], P[2][j*S[2]+i]
				case PixNV12:
					o.u[j*cw+i], o.v[j*cw+i] = P[1][j*S[1]+2*i], P[1][j*S[1]+2*i+1]
				case PixNV21:
					o.v[j*cw+i], o.u[j*cw+i] = P[1][j*S[1]+2*i], P[1][j*S[1]+2*i+1]
				}
			}
		}
	case PixYUY2, PixUYVY:
		yo, uo, vo := 0, 1, 3
		if src.Format == PixUYVY {
			yo, uo, vo = 1, 0, 2
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o.y[y*w+x] = P[0][y*S[0]+4*(x/2)+yo+2*(x&1)]
			}
		}
		for j := 0; j < ch; j++ {
			r0, r1 := 2*j, min(2*j+1, h-1)
			for i := 0; i < cw; i++ {
				a, b := P[0][r0*S[0]+4*i:], P[0][r1*S[0]+4*i:]
				o.u[j*cw+i] = byte((int(a[uo]) + int(b[uo]) + 1) / 2)
				o.v[j*cw+i] = byte((int(a[vo]) + int(b[vo]) + 1) / 2)
			}
		}
	default: // RGB family
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, b := cvRefRGB(src, x, y)
				o.y[y*w+x] = byte(((66*r + 129*g + 25*b + 128) >> 8) + 16)
			}
		}
		for j := 0; j < ch; j++ {
			for i := 0; i < cw; i++ {
				var sr, sg, sb, n int
				for y := 2 * j; y < min(2*j+2, h); y++ {
					for x := 2 * i; x < min(2*i+2, w); x++ {
						r, g, b := cvRefRGB(src, x, y)
						sr, sg, sb, n = sr+r, sg+g, sb+b, n+1
					}
				}
				r, g, b := (sr+n/2)/n, (sg+n/2)/n, (sb+n/2)/n
				o.u[j*cw+i] = byte(((-38*r - 74*g + 112*b + 128) >> 8) + 128)
				o.v[j*cw+i] = byte(((112*r - 94*g - 18*b + 128) >> 8) + 128)
			}
		}
	}
	return o
}

// refRotatePlane rotates a packed w x h plane clockwise.
func refRotatePlane(p []byte, w, h, rot int) (q []byte, qw, qh int) {
	qw, qh = w, h
	if rot == 90 || rot == 270 {
		qw, qh = h, w
	}
	q = make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch rot {
			case 0:
				dx, dy = x, y
			case 90:
				dx, dy = h-1-y, x
			case 180:
				dx, dy = w-1-x, h-1-y
			case 270:
				dx, dy = y, w-1-x
			}
			q[dy*qw+dx] = p[y*w+x]
		}
	}
	return
}

func (r refPlanes) rotate(rot int) refPlanes {
	cw, ch := (r.w+1)/2, (r.h+1)/2
	var o refPlanes
	o.y, o.w, o.h = refRotatePlane(r.y, r.w, r.h, rot)
	o.u, _, _ = refRotatePlane(r.u, cw, ch, rot)
	o.v, _, _ = refRotatePlane(r.v, cw, ch, rot)
	return o
}

// compareFrame checks f's visible planes against r exactly.
func compareFrame(t *testing.T, name string, f *Frame, r refPlanes) {
	t.Helper()
	if err := CheckI420(f, r.w, r.h); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	cw, ch := (r.w+1)/2, (r.h+1)/2
	for y := 0; y < r.h; y++ {
		for x := 0; x < r.w; x++ {
			if g, e := f.Y[y*f.YStride+x], r.y[y*r.w+x]; g != e {
				t.Fatalf("%s: Y(%d,%d) = %d, want %d", name, x, y, g, e)
			}
		}
	}
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			if g, e := f.U[y*f.UVStride+x], r.u[y*cw+x]; g != e {
				t.Fatalf("%s: U(%d,%d) = %d, want %d", name, x, y, g, e)
			}
			if g, e := f.V[y*f.UVStride+x], r.v[y*cw+x]; g != e {
				t.Fatalf("%s: V(%d,%d) = %d, want %d", name, x, y, g, e)
			}
		}
	}
}

// planeGeom returns the per-plane row bytes and rows of a format.
func planeGeom(f PixelFormat, w, h int) (rowBytes, rows [3]int, n int) {
	cw, ch := (w+1)/2, (h+1)/2
	switch f {
	case PixI420:
		return [3]int{w, cw, cw}, [3]int{h, ch, ch}, 3
	case PixNV12, PixNV21:
		return [3]int{w, 2 * cw}, [3]int{h, ch}, 2
	case PixYUY2, PixUYVY:
		return [3]int{4 * cw}, [3]int{h}, 1
	case PixBGRA, PixRGBA:
		return [3]int{4 * w}, [3]int{h}, 1
	case PixRGB24:
		return [3]int{3 * w}, [3]int{h}, 1
	}
	return
}

// randRaw builds a random image with strides padded by pad bytes (planes
// exactly as long as needed: (rows-1)*stride + rowBytes).
func randRaw(rng *rand.Rand, f PixelFormat, w, h, pad int) *RawImage {
	src := &RawImage{Format: f, Width: w, Height: h}
	rb, rows, n := planeGeom(f, w, h)
	for i := 0; i < n; i++ {
		src.Strides[i] = rb[i] + pad
		src.Planes[i] = make([]byte, (rows[i]-1)*src.Strides[i]+rb[i])
		rng.Read(src.Planes[i])
	}
	return src
}

var allRawFormats = []PixelFormat{PixI420, PixNV12, PixNV21, PixYUY2, PixUYVY, PixBGRA, PixRGBA, PixRGB24}

var oddSizes = [][2]int{{1, 1}, {2, 2}, {1, 4}, {4, 1}, {3, 5}, {5, 3}, {17, 9}, {8, 8}, {9, 2}, {33, 17}, {64, 31}}

// ---- conversion tests ----

func TestConvertFormatsAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, f := range allRawFormats {
		for _, sz := range oddSizes {
			for _, pad := range []int{0, 3, 16} {
				src := randRaw(rng, f, sz[0], sz[1], pad)
				ref := refConvert(src)
				for _, rot := range []int{0, 90, 180, 270} {
					src.Rotation = rot
					var dst Frame
					if err := ConvertToI420(&dst, src); err != nil {
						t.Fatalf("%v %dx%d pad %d rot %d: %v", f, sz[0], sz[1], pad, rot, err)
					}
					compareFrame(t, f.String(), &dst, ref.rotate(rot))
				}
			}
		}
	}
}

// TestConvertRGBFloat checks the integer formulas against the BT.601
// limited-range float definition (within 1).
func TestConvertRGBFloat(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	for range 2000 {
		r, g, b := rng.Intn(256), rng.Intn(256), rng.Intn(256)
		src := &RawImage{Format: PixRGB24, Width: 1, Height: 1, Planes: [3][]byte{{byte(r), byte(g), byte(b)}}, Strides: [3]int{3}}
		var dst Frame
		if err := ConvertToI420(&dst, src); err != nil {
			t.Fatal(err)
		}
		R, G, B := float64(r)/255, float64(g)/255, float64(b)/255
		ey := 16 + 219*(0.299*R+0.587*G+0.114*B)
		eu := 128 + 224*(-0.168736*R-0.331264*G+0.5*B)
		ev := 128 + 224*(0.5*R-0.418688*G-0.081312*B)
		for _, c := range []struct {
			name string
			got  byte
			want float64
		}{{"Y", dst.Y[0], ey}, {"U", dst.U[0], eu}, {"V", dst.V[0], ev}} {
			if math.Abs(float64(c.got)-c.want) > 1.01 {
				t.Fatalf("rgb(%d,%d,%d): %s = %d, float %.2f", r, g, b, c.name, c.got, c.want)
			}
		}
	}
}

func TestConvertKnownColors(t *testing.T) {
	for _, c := range []struct {
		r, g, b byte
		y, u, v byte
	}{
		{0, 0, 0, 16, 128, 128},
		{255, 255, 255, 235, 128, 128},
		{255, 0, 0, 82, 90, 240},
		{0, 255, 0, 144, 54, 34},
		{0, 0, 255, 41, 240, 110},
	} {
		px := []byte{c.b, c.g, c.r, 255, c.b, c.g, c.r, 255}
		src := &RawImage{Format: PixBGRA, Width: 2, Height: 2, Planes: [3][]byte{append(px, px...)}, Strides: [3]int{8}}
		var dst Frame
		if err := ConvertToI420(&dst, src); err != nil {
			t.Fatal(err)
		}
		if dst.Y[0] != c.y || dst.U[0] != c.u || dst.V[0] != c.v {
			t.Errorf("rgb(%d,%d,%d) = %d,%d,%d want %d,%d,%d", c.r, c.g, c.b, dst.Y[0], dst.U[0], dst.V[0], c.y, c.u, c.v)
		}
	}
}

func TestConvertErrors(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for _, f := range allRawFormats {
		for _, sz := range [][2]int{{1, 1}, {3, 5}, {16, 8}} {
			src := randRaw(rng, f, sz[0], sz[1], 2)
			_, _, n := planeGeom(f, sz[0], sz[1])
			for i := 0; i < n; i++ {
				// Short plane.
				bad := *src
				bad.Planes[i] = src.Planes[i][:len(src.Planes[i])-1]
				expectCorrupt(t, &bad, "short plane")
				// Stride below the row size.
				bad = *src
				rb, _, _ := planeGeom(f, sz[0], sz[1])
				bad.Strides[i] = rb[i] - 1
				expectCorrupt(t, &bad, "small stride")
				bad.Strides[i] = -1
				expectCorrupt(t, &bad, "negative stride")
				bad.Strides[i] = 1 << 62
				expectCorrupt(t, &bad, "huge stride")
				bad = *src
				bad.Planes[i] = nil
				expectCorrupt(t, &bad, "nil plane")
			}
		}
	}
	src := randRaw(rng, PixI420, 4, 4, 0)
	for _, sz := range [][2]int{{0, 4}, {4, 0}, {-1, 4}, {media.MaxVideoWidth + 1, 1}, {1, media.MaxVideoHeight + 1}, {8192, 8192}} {
		bad := *src
		bad.Width, bad.Height = sz[0], sz[1]
		expectCorrupt(t, &bad, "bad size")
	}
	bad := *src
	bad.Rotation = 45
	expectCorrupt(t, &bad, "rotation")
	bad = *src
	bad.Rotation = -90 // accepted as 270
	var dst Frame
	if err := ConvertToI420(&dst, &bad); err != nil {
		t.Errorf("rotation -90: %v", err)
	}
	bad = *src
	bad.Format = 99
	if err := ConvertToI420(&dst, &bad); !errors.Is(err, ErrUnsupported) {
		t.Errorf("unknown format: %v", err)
	}
	bad.Format = pixGray // internal formats are not accepted
	if err := ConvertToI420(&dst, &bad); !errors.Is(err, ErrUnsupported) {
		t.Errorf("internal format: %v", err)
	}
	if err := ConvertToI420(nil, src); err == nil {
		t.Error("nil dst accepted")
	}
	if err := ConvertToI420(&dst, nil); err == nil {
		t.Error("nil src accepted")
	}
}

func expectCorrupt(t *testing.T, src *RawImage, what string) {
	t.Helper()
	dst := Frame{Width: 77}
	err := ConvertToI420(&dst, src)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("%v %dx%d %s: err = %v", src.Format, src.Width, src.Height, what, err)
	}
	if dst.Width != 77 || dst.Y != nil {
		t.Fatalf("%s: dst modified on error", what)
	}
}

func TestConvertReusesDst(t *testing.T) {
	rng := rand.New(rand.NewSource(4))
	src := randRaw(rng, PixYUY2, 32, 16, 0)
	// A destination with padded strides is kept as is.
	dst := Frame{YStride: 40, UVStride: 24, Y: make([]byte, 40*16), U: make([]byte, 24*8), V: make([]byte, 24*8)}
	y0 := &dst.Y[0]
	if err := ConvertToI420(&dst, src); err != nil {
		t.Fatal(err)
	}
	if &dst.Y[0] != y0 || dst.YStride != 40 || dst.UVStride != 24 {
		t.Fatal("dst planes reallocated")
	}
	compareFrame(t, "reuse", &dst, refConvert(src))
	// Too small: reallocated with stride = width.
	big := randRaw(rng, PixYUY2, 64, 16, 0)
	if err := ConvertToI420(&dst, big); err != nil {
		t.Fatal(err)
	}
	if dst.YStride != 64 || dst.UVStride != 32 {
		t.Fatalf("strides %d %d", dst.YStride, dst.UVStride)
	}
	compareFrame(t, "grow", &dst, refConvert(big))
	// A high-bit-depth frame becomes 8-bit.
	hb := Frame{BitDepth: 10, Y16: make([]uint16, 4)}
	if err := ConvertToI420(&hb, src); err != nil {
		t.Fatal(err)
	}
	if hb.HighBitDepth() || hb.BitDepth != 8 {
		t.Fatal("high bit depth kept")
	}
}

func TestNV12RoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for _, sz := range oddSizes {
		w, h := sz[0], sz[1]
		src := randRaw(rng, PixI420, w, h, 5)
		var f Frame
		if err := ConvertToI420(&f, src); err != nil {
			t.Fatal(err)
		}
		var nv RawImage
		if err := I420ToNV12(&nv, &f); err != nil {
			t.Fatal(err)
		}
		if nv.Format != PixNV12 || nv.Width != w || nv.Height != h {
			t.Fatalf("NV12 header %+v", nv)
		}
		// I420ToNV12 output, read back by the reference, equals the source.
		compareFrame(t, "I420ToNV12", &f, refConvert(&nv))
		var g Frame
		if err := NV12ToI420(&g, nv.Planes[0], nv.Strides[0], nv.Planes[1], nv.Strides[1], w, h); err != nil {
			t.Fatal(err)
		}
		compareFrame(t, "NV12ToI420", &g, refConvert(src))
	}
	// Errors.
	f := NewI420(6, 4)
	var nv RawImage
	if err := I420ToNV12(nil, f); err == nil {
		t.Error("nil dst")
	}
	bad := cloneFrame(f)
	bad.U = bad.U[:2]
	if err := I420ToNV12(&nv, bad); !errors.Is(err, ErrCorrupt) {
		t.Errorf("short U: %v", err)
	}
	bad = cloneFrame(f)
	bad.YStride = 1 << 62
	if err := I420ToNV12(&nv, bad); err == nil {
		t.Error("huge stride accepted")
	}
	if err := NV12ToI420(f, make([]byte, 24), 6, make([]byte, 11), 6, 6, 4); !errors.Is(err, ErrCorrupt) {
		t.Errorf("short UV: %v", err)
	}
}

func TestNewI420(t *testing.T) {
	f := NewI420(5, 3)
	if err := CheckI420(f, 5, 3); err != nil || f.YStride != 5 || f.UVStride != 3 {
		t.Fatalf("%v %+v", err, f)
	}
	if f.Y[0] != 0 || f.U[0] != 128 || f.V[5] != 128 {
		t.Fatal("not black")
	}
	for _, sz := range [][2]int{{0, 1}, {1, -1}, {9000, 2}} {
		if NewI420(sz[0], sz[1]) != nil {
			t.Errorf("NewI420(%v) not nil", sz)
		}
	}
}

// ---- MJPEG / decoded images ----

func encodeJPEG(t testing.TB, m image.Image) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, m, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gradientRGBA(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			m.Set(x, y, color.RGBA{uint8(x * 255 / max(w-1, 1)), uint8(y * 255 / max(h-1, 1)), 128, 255})
		}
	}
	return m
}

func TestConvertMJPEG(t *testing.T) {
	for _, sz := range [][2]int{{16, 16}, {17, 9}, {1, 1}, {64, 48}} {
		w, h := sz[0], sz[1]
		data := encodeJPEG(t, gradientRGBA(w, h))
		// Reference: our decoder's RGBA through the RGBA path.
		m, _, err := imagecodec.DecodeBytes(data, imagecodec.Options{})
		if err != nil {
			t.Fatal(err)
		}
		rgba, ok := m.(*image.RGBA)
		if !ok {
			t.Fatalf("decoder returned %T", m)
		}
		ref := refConvert(&RawImage{Format: PixRGBA, Width: w, Height: h, Planes: [3][]byte{rgba.Pix}, Strides: [3]int{rgba.Stride}})
		for _, rot := range []int{0, 90} {
			var dst Frame
			src := &RawImage{Format: PixMJPEG, Width: w, Height: h, Planes: [3][]byte{data}, Rotation: rot}
			if err := ConvertToI420(&dst, src); err != nil {
				t.Fatalf("%dx%d: %v", w, h, err)
			}
			compareFrame(t, "MJPEG", &dst, ref.rotate(rot))
		}
		// Wrong declared size.
		var dst Frame
		src := &RawImage{Format: PixMJPEG, Width: w + 1, Height: h, Planes: [3][]byte{data}}
		if err := ConvertToI420(&dst, src); !errors.Is(err, ErrCorrupt) {
			t.Errorf("size mismatch: %v", err)
		}
	}
	// Grayscale JPEG: luma range-mapped, neutral chroma.
	g := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range g.Pix {
		g.Pix[i] = 200
	}
	var dst Frame
	if err := ConvertToI420(&dst, &RawImage{Format: PixMJPEG, Width: 8, Height: 8, Planes: [3][]byte{encodeJPEG(t, g)}}); err != nil {
		t.Fatal(err)
	}
	if dst.Y[9] < lutFullY[198] || dst.Y[9] > lutFullY[202] || dst.U[0] != 128 || dst.V[0] != 128 {
		t.Errorf("gray: Y %d U %d V %d", dst.Y[9], dst.U[0], dst.V[0])
	}
	// Garbage and non-JPEG payloads.
	for _, p := range [][]byte{nil, {0xff, 0xd8}, {0xff, 0xd8, 0xff, 0xd9}, []byte("\x89PNG\r\n\x1a\nxxxxxxxx"), bytes.Repeat([]byte{0xff, 0xd8, 0xff}, 50)} {
		if err := ConvertToI420(&dst, &RawImage{Format: PixMJPEG, Width: 8, Height: 8, Planes: [3][]byte{p}}); err == nil {
			t.Errorf("payload %q accepted", p)
		}
	}
}

// stripDHT removes the DHT segments of a baseline JPEG (as UVC webcams send
// MJPEG frames).
func stripDHT(data []byte) []byte {
	out := append([]byte(nil), data[:2]...)
	i := 2
	for i+4 <= len(data) && data[i] == 0xff {
		m := data[i+1]
		n := int(data[i+2])<<8 | int(data[i+3])
		if m == 0xda { // SOS: copy the rest
			return append(out, data[i:]...)
		}
		if m != 0xc4 {
			out = append(out, data[i:i+2+n]...)
		}
		i += 2 + n
	}
	return out
}

// TestConvertMJPEGNoHuffmanTables: webcam-style frames without DHT
// segments decode with the Annex K tables and give exactly the result of
// the original frame (the stdlib encoder uses the same tables).
func TestConvertMJPEGNoHuffmanTables(t *testing.T) {
	for _, sz := range [][2]int{{32, 16}, {17, 9}, {1, 1}} {
		w, h := sz[0], sz[1]
		orig := encodeJPEG(t, gradientRGBA(w, h))
		data := stripDHT(orig)
		if bytes.Contains(data, []byte{0xff, 0xc4}) || len(data) >= len(orig) {
			t.Fatal("DHT not stripped")
		}
		var want, got Frame
		if err := ConvertToI420(&want, &RawImage{Format: PixMJPEG, Width: w, Height: h, Planes: [3][]byte{orig}}); err != nil {
			t.Fatal(err)
		}
		if err := ConvertToI420(&got, &RawImage{Format: PixMJPEG, Width: w, Height: h, Planes: [3][]byte{data}, Rotation: 180}); err != nil {
			t.Fatalf("%dx%d without DHT: %v", w, h, err)
		}
		var ref refPlanes
		ref.w, ref.h = w, h
		ref.y, _, _ = planeOf(&want, 0)
		ref.u, _, _ = planeOf(&want, 1)
		ref.v, _, _ = planeOf(&want, 2)
		compareFrame(t, "no DHT", &got, ref.rotate(180))
	}
	// Grayscale without DHT.
	g := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range g.Pix {
		g.Pix[i] = byte(i * 3)
	}
	var dst Frame
	if err := ConvertToI420(&dst, &RawImage{Format: PixMJPEG, Width: 8, Height: 8, Planes: [3][]byte{stripDHT(encodeJPEG(t, g))}}); err != nil {
		t.Fatalf("gray without DHT: %v", err)
	}
}

// TestDefaultDHT checks the Annex K tables byte for byte against the DHT
// segment of the stdlib encoder (which writes the same four tables in the
// same order) and the insertion rules.
func TestDefaultDHT(t *testing.T) {
	orig := encodeJPEG(t, gradientRGBA(16, 16))
	if !bytes.Contains(orig, defaultDHT) {
		t.Fatalf("defaultDHT (%d bytes) differs from the stdlib encoder's tables", len(defaultDHT))
	}
	if got := withDefaultDHT(orig); &got[0] != &orig[0] {
		t.Error("frame with DHT was copied")
	}
	stripped := stripDHT(orig)
	ins := withDefaultDHT(stripped)
	sos := bytes.Index(stripped, []byte{0xff, 0xda})
	if len(ins) != len(stripped)+len(defaultDHT) || !bytes.Equal(ins[sos:sos+len(defaultDHT)], defaultDHT) ||
		!bytes.Equal(ins[:sos], stripped[:sos]) || !bytes.Equal(ins[sos+len(defaultDHT):], stripped[sos:]) {
		t.Error("DHT not inserted before SOS")
	}
	// Malformed headers are returned unchanged (no panic, no copy).
	for _, p := range [][]byte{
		{0xff, 0xd8},
		{0xff, 0xd8, 0xff, 0xe0, 0x00},
		{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x01, 0xff, 0xda}, // bad length
		{0xff, 0xd8, 0xff, 0xe0, 0xff, 0xff, 0xff, 0xda}, // length past the end
		{0xff, 0xd8, 0x12, 0x34, 0xff, 0xda, 0x00, 0x02}, // garbage instead of a marker
		{0xff, 0xd8, 0xff, 0xd9, 0xff, 0xda, 0x00, 0x02}, // EOI first
		{0xff, 0xd8, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, // fill bytes only
		{0xff, 0xd8, 0xff, 0xd0, 0xff, 0x01, 0xff, 0xc4}, // standalone markers, then DHT
	} {
		if got := withDefaultDHT(p); !bytes.Equal(got, p) {
			t.Errorf("%x changed to %x", p, got)
		}
	}
	// Fill bytes and standalone markers before SOS still get the tables.
	p := []byte{0xff, 0xd8, 0xff, 0xff, 0xd0, 0xff, 0xda, 0x00, 0x02}
	if got := withDefaultDHT(p); len(got) != len(p)+len(defaultDHT) {
		t.Errorf("fill/standalone before SOS: %x", got)
	}
}

// TestConvertYCbCr covers decoded *image.YCbCr frames (all subsampling
// ratios) against a naive reference.
func TestConvertYCbCr(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	ratios := []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422,
		image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410}
	for _, ratio := range ratios {
		for _, sz := range oddSizes {
			w, h := sz[0], sz[1]
			m := image.NewYCbCr(image.Rect(0, 0, w, h), ratio)
			rng.Read(m.Y)
			rng.Read(m.Cb)
			rng.Read(m.Cr)
			cw, ch := (w+1)/2, (h+1)/2
			ref := refPlanes{w: w, h: h, y: make([]byte, w*h), u: make([]byte, cw*ch), v: make([]byte, cw*ch)}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					ref.y[y*w+x] = lutFullY[m.Y[m.YOffset(x, y)]]
				}
			}
			for j := 0; j < ch; j++ {
				for i := 0; i < cw; i++ {
					var su, sv int
					for _, p := range [4][2]int{{2 * i, 2 * j}, {2*i + 1, 2 * j}, {2 * i, 2*j + 1}, {2*i + 1, 2*j + 1}} {
						o := m.COffset(min(p[0], w-1), min(p[1], h-1))
						su += int(m.Cb[o])
						sv += int(m.Cr[o])
					}
					ref.u[j*cw+i] = lutFullC[(su+2)/4]
					ref.v[j*cw+i] = lutFullC[(sv+2)/4]
				}
			}
			for _, rot := range []int{0, 270} {
				var dst Frame
				if err := convertImage(&dst, m, w, h, rot); err != nil {
					t.Fatalf("%v %dx%d: %v", ratio, w, h, err)
				}
				compareFrame(t, ratio.String(), &dst, ref.rotate(rot))
			}
		}
	}
	// Bad planes are rejected, not read.
	m := image.NewYCbCr(image.Rect(0, 0, 8, 8), image.YCbCrSubsampleRatio420)
	m.Cb = m.Cb[:3]
	var dst Frame
	if err := convertImage(&dst, m, 8, 8, 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("short Cb: %v", err)
	}
	if err := convertImage(&dst, image.NewCMYK(image.Rect(0, 0, 8, 8)), 8, 8, 0); !errors.Is(err, ErrUnsupported) {
		t.Errorf("CMYK: %v", err)
	}
}

func TestFullRangeLUT(t *testing.T) {
	if lutFullY[0] != 16 || lutFullY[255] != 235 || lutFullC[0] != 16 || lutFullC[128] != 128 || lutFullC[255] != 240 {
		t.Fatalf("lut ends: %d %d %d %d %d", lutFullY[0], lutFullY[255], lutFullC[0], lutFullC[128], lutFullC[255])
	}
	for i := 1; i < 256; i++ {
		if lutFullY[i] < lutFullY[i-1] || lutFullC[i] < lutFullC[i-1] {
			t.Fatal("lut not monotonic")
		}
	}
}

// ---- scaling ----

// randI420 returns a random frame with padded strides.
func randI420(rng *rand.Rand, w, h, pad int) *Frame {
	cw, ch := (w+1)/2, (h+1)/2
	f := &Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1, YStride: w + pad, UVStride: cw + pad}
	f.Y = make([]byte, (h-1)*f.YStride+w)
	f.U = make([]byte, (ch-1)*f.UVStride+cw)
	f.V = make([]byte, (ch-1)*f.UVStride+cw)
	rng.Read(f.Y)
	rng.Read(f.U)
	rng.Read(f.V)
	return f
}

// planeOf extracts a packed plane (0 = Y, 1 = U, 2 = V).
func planeOf(f *Frame, p int) (b []byte, w, h int) {
	w, h = f.Width, f.Height
	src, st := f.Y, f.YStride
	if p > 0 {
		w, h = (w+1)/2, (h+1)/2
		src, st = f.U, f.UVStride
		if p == 2 {
			src = f.V
		}
	}
	b = make([]byte, w*h)
	for y := 0; y < h; y++ {
		copy(b[y*w:(y+1)*w], src[y*st:])
	}
	return
}

// refScale is a naive per-plane scaler with the documented semantics.
func refScale(src []byte, ss, sx, sy, sw, sh, dw, dh int, q ScaleQuality) []byte {
	out := make([]byte, dw*dh)
	at := func(x, y int) int { return int(src[(sy+y)*ss+sx+x]) }
	for oy := 0; oy < dh; oy++ {
		for ox := 0; ox < dw; ox++ {
			var v int
			switch {
			case sw == dw && sh == dh:
				v = at(ox, oy)
			case q != ScaleBilinear && sw == 2*dw && sh == 2*dh: // bilinear: same result via the default case
				v = (at(2*ox, 2*oy) + at(2*ox+1, 2*oy) + at(2*ox, 2*oy+1) + at(2*ox+1, 2*oy+1) + 2) >> 2
			case q == ScaleBox && sw >= dw && sh >= dh:
				x0, x1 := ox*sw/dw, (ox+1)*sw/dw
				y0, y1 := oy*sh/dh, (oy+1)*sh/dh
				s, n := 0, (x1-x0)*(y1-y0)
				for y := y0; y < y1; y++ {
					for x := x0; x < x1; x++ {
						s += at(x, y)
					}
				}
				v = (s + n/2) / n
			case q == ScaleFast:
				dx, dy := (sw<<16)/dw, (sh<<16)/dh
				v = at(min((dx/2+ox*dx)>>16, sw-1), min((dy/2+oy*dy)>>16, sh-1))
			default:
				dx, dy := (sw<<16)/dw, (sh<<16)/dh
				x := clampi(dx/2-32768+ox*dx, 0, (sw-1)<<16)
				y := clampi(dy/2-32768+oy*dy, 0, (sh-1)<<16)
				xi, yi, f, g := x>>16, y>>16, (x>>8)&255, (y>>8)&255
				xj, yj := min(xi+1, sw-1), min(yi+1, sh-1)
				ha := at(xi, yi)*(256-f) + at(xj, yi)*f
				hb := at(xi, yj)*(256-f) + at(xj, yj)*f
				v = (ha*(256-g) + hb*g + 32768) >> 16
			}
			out[oy*dw+ox] = byte(v)
		}
	}
	return out
}

func refScaleFrame(src *Frame, crop image.Rectangle, dw, dh int, q ScaleQuality) refPlanes {
	r := image.Rect(0, 0, src.Width, src.Height)
	if !crop.Empty() {
		r = crop.Intersect(r)
	}
	cx0, cy0, cx1, cy1 := r.Min.X/2, r.Min.Y/2, (r.Max.X+1)/2, (r.Max.Y+1)/2
	dcw, dch := (dw+1)/2, (dh+1)/2
	return refPlanes{w: dw, h: dh,
		y: refScale(src.Y, src.YStride, r.Min.X, r.Min.Y, r.Dx(), r.Dy(), dw, dh, q),
		u: refScale(src.U, src.UVStride, cx0, cy0, cx1-cx0, cy1-cy0, dcw, dch, q),
		v: refScale(src.V, src.UVStride, cx0, cy0, cx1-cx0, cy1-cy0, dcw, dch, q),
	}
}

var qualities = []ScaleQuality{ScaleFast, ScaleBilinear, ScaleBox}

func TestScaleIdentityIsCopy(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, sz := range oddSizes {
		src := randI420(rng, sz[0], sz[1], 3)
		for _, q := range qualities {
			dst := &Frame{Width: sz[0], Height: sz[1]}
			ScaleI420(dst, src, image.Rectangle{}, q)
			var ref refPlanes
			ref.w, ref.h = sz[0], sz[1]
			ref.y, _, _ = planeOf(src, 0)
			ref.u, _, _ = planeOf(src, 1)
			ref.v, _, _ = planeOf(src, 2)
			compareFrame(t, "identity", dst, ref)
		}
	}
}

func TestScaleHalfBox(t *testing.T) {
	rng := rand.New(rand.NewSource(8))
	for _, sz := range [][2]int{{4, 4}, {8, 4}, {36, 20}, {64, 32}} {
		src := randI420(rng, sz[0], sz[1], 1)
		for _, q := range qualities {
			dst := &Frame{Width: sz[0] / 2, Height: sz[1] / 2}
			ScaleI420(dst, src, image.Rectangle{}, q)
			for p := 0; p < 3; p++ {
				s, sw, _ := planeOf(src, p)
				d, dw, dh := planeOf(dst, p)
				for y := 0; y < dh; y++ {
					for x := 0; x < dw; x++ {
						a, b := int(s[2*y*sw+2*x]), int(s[2*y*sw+2*x+1])
						c, e := int(s[(2*y+1)*sw+2*x]), int(s[(2*y+1)*sw+2*x+1])
						if want := byte((a + b + c + e + 2) >> 2); d[y*dw+x] != want {
							t.Fatalf("q%d plane %d (%d,%d) = %d want %d", q, p, x, y, d[y*dw+x], want)
						}
					}
				}
			}
		}
	}
}

func TestScaleAgainstReference(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	sizes := [][2]int{{1, 1}, {3, 5}, {17, 9}, {32, 18}, {16, 9}, {64, 36}, {40, 30}, {7, 64}}
	for _, ss := range sizes {
		src := randI420(rng, ss[0], ss[1], 2)
		for _, ds := range sizes {
			for _, q := range qualities {
				for _, crop := range []image.Rectangle{{}, image.Rect(1, 1, ss[0], ss[1]), image.Rect(-5, 0, ss[0]/2+1, 100)} {
					dst := &Frame{Width: ds[0], Height: ds[1]}
					ScaleI420(dst, src, crop, q)
					if crop.Intersect(image.Rect(0, 0, ss[0], ss[1])).Empty() && !crop.Empty() {
						continue
					}
					compareFrame(t, "scale", dst, refScaleFrame(src, crop, ds[0], ds[1], q))
				}
			}
		}
	}
}

func TestScaleCrop(t *testing.T) {
	rng := rand.New(rand.NewSource(10))
	src := randI420(rng, 32, 24, 4)
	crop := image.Rect(4, 6, 20, 18)
	dst := &Frame{Width: 16, Height: 12}
	ScaleI420(dst, src, crop, ScaleBox)
	for y := 0; y < 12; y++ {
		for x := 0; x < 16; x++ {
			if dst.Y[y*dst.YStride+x] != src.Y[(y+6)*src.YStride+x+4] {
				t.Fatalf("Y(%d,%d)", x, y)
			}
		}
	}
	for y := 0; y < 6; y++ {
		for x := 0; x < 8; x++ {
			if dst.U[y*dst.UVStride+x] != src.U[(y+3)*src.UVStride+x+2] || dst.V[y*dst.UVStride+x] != src.V[(y+3)*src.UVStride+x+2] {
				t.Fatalf("UV(%d,%d)", x, y)
			}
		}
	}
}

func TestScaleSmooth(t *testing.T) {
	// A constant image stays constant under every filter and ratio, and a
	// linear ramp upscaled bilinearly stays within 1 of the float result.
	src := NewI420(23, 11)
	for i := range src.Y {
		src.Y[i] = 77
	}
	for _, ds := range [][2]int{{5, 3}, {23, 11}, {64, 40}, {100, 7}} {
		for _, q := range qualities {
			dst := &Frame{Width: ds[0], Height: ds[1]}
			ScaleI420(dst, src, image.Rectangle{}, q)
			for y := 0; y < ds[1]; y++ {
				for x := 0; x < ds[0]; x++ {
					if dst.Y[y*dst.YStride+x] != 77 {
						t.Fatalf("q%d %v: Y(%d,%d) = %d", q, ds, x, y, dst.Y[y*dst.YStride+x])
					}
				}
			}
			if dst.U[0] != 128 || dst.V[len(dst.V)-1] != 128 {
				t.Fatal("chroma changed")
			}
		}
	}
	ramp := NewI420(16, 2)
	for y := 0; y < 2; y++ {
		for x := 0; x < 16; x++ {
			ramp.Y[y*16+x] = byte(x * 16)
		}
	}
	dst := &Frame{Width: 64, Height: 2}
	ScaleI420(dst, ramp, image.Rectangle{}, ScaleBilinear)
	for x := 0; x < 64; x++ {
		p := math.Min(math.Max((float64(x)+0.5)*16/64-0.5, 0), 15)
		if want := p * 16; math.Abs(float64(dst.Y[x])-want) > 1 {
			t.Fatalf("ramp x=%d: %d want %.1f", x, dst.Y[x], want)
		}
	}
}

func TestScaleInvalid(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	good := randI420(rng, 8, 8, 0)
	black := func(f *Frame) bool {
		for y := 0; y < f.Height; y++ {
			for x := 0; x < f.Width; x++ {
				if f.Y[y*f.YStride+x] != 0 {
					return false
				}
			}
		}
		for i := 0; i < (f.Height+1)/2*f.UVStride; i++ {
			if i%f.UVStride < (f.Width+1)/2 && (f.U[i] != 128 || f.V[i] != 128) {
				return false
			}
		}
		return true
	}
	short := cloneFrame(good)
	short.V = short.V[:5]
	huge := cloneFrame(good)
	huge.UVStride = 1 << 62
	hb := cloneFrame(good)
	hb.BitDepth = 10
	for i, src := range []*Frame{nil, short, huge, hb, {Width: 3, Height: 3}} {
		dst := &Frame{Width: 6, Height: 5}
		ScaleI420(dst, src, image.Rectangle{}, ScaleBox)
		if CheckI420(dst, 6, 5) != nil || !black(dst) {
			t.Errorf("src %d: not black", i)
		}
	}
	dst := &Frame{Width: 6, Height: 5}
	ScaleI420(dst, good, image.Rect(10, 10, 20, 20), ScaleBilinear)
	if !black(dst) {
		t.Error("crop outside: not black")
	}
	// Invalid destination sizes: nothing happens.
	for _, sz := range [][2]int{{0, 5}, {5, -1}, {1 << 20, 1}} {
		d := &Frame{Width: sz[0], Height: sz[1]}
		ScaleI420(d, good, image.Rectangle{}, ScaleBox)
		if d.Y != nil {
			t.Errorf("dst %v allocated", sz)
		}
	}
	ScaleI420(nil, good, image.Rectangle{}, ScaleBox)
	ScaleI420(good, good, image.Rectangle{}, ScaleBox) // in place: no-op
	// Unknown quality behaves as bilinear.
	d1, d2 := &Frame{Width: 3, Height: 3}, &Frame{Width: 3, Height: 3}
	ScaleI420(d1, good, image.Rectangle{}, 42)
	ScaleI420(d2, good, image.Rectangle{}, ScaleBilinear)
	if !bytes.Equal(d1.Y, d2.Y) {
		t.Error("unknown quality differs from bilinear")
	}
}

// ---- allocations ----

func TestConvertNoAllocs(t *testing.T) {
	if yuvRace {
		t.Skip("race detector allocates")
	}
	rng := rand.New(rand.NewSource(12))
	yuy2 := randRaw(rng, PixYUY2, 320, 180, 0)
	rgb := randRaw(rng, PixBGRA, 320, 180, 0)
	nv12 := randRaw(rng, PixNV12, 320, 180, 0)
	dst := NewI420(320, 180)
	rotDst := NewI420(180, 320)
	var nv RawImage
	small := &Frame{Width: 160, Height: 90}
	ScaleI420(small, dst, image.Rectangle{}, ScaleBox)
	odd := &Frame{Width: 213, Height: 120}
	ScaleI420(odd, dst, image.Rectangle{}, ScaleBox)
	if err := I420ToNV12(&nv, dst); err != nil {
		t.Fatal(err)
	}
	rot := *yuy2
	rot.Rotation = 90
	for name, fn := range map[string]func(){
		"YUY2":      func() { _ = ConvertToI420(dst, yuy2) },
		"BGRA":      func() { _ = ConvertToI420(dst, rgb) },
		"YUY2rot90": func() { _ = ConvertToI420(rotDst, &rot) },
		"NV12ToI420": func() {
			_ = NV12ToI420(dst, nv12.Planes[0], nv12.Strides[0], nv12.Planes[1], nv12.Strides[1], 320, 180)
		},
		"I420ToNV12": func() { _ = I420ToNV12(&nv, dst) },
		"ScaleBox2x": func() { ScaleI420(small, dst, image.Rectangle{}, ScaleBox) },
		"ScaleBox":   func() { ScaleI420(odd, dst, image.Rectangle{}, ScaleBox) },
		"ScaleBil":   func() { ScaleI420(odd, dst, image.Rect(3, 3, 300, 170), ScaleBilinear) },
		"ScaleFast":  func() { ScaleI420(odd, dst, image.Rectangle{}, ScaleFast) },
	} {
		if n := testing.AllocsPerRun(20, fn); n != 0 {
			t.Errorf("%s: %v allocs per run", name, n)
		}
	}
}

// ---- SWAR helpers ----

func TestSWARHelpers(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	for range 1000 {
		n := rng.Intn(40)
		u, v := make([]byte, n), make([]byte, n)
		rng.Read(u)
		rng.Read(v)
		uv := make([]byte, 2*n)
		interleaveUV(uv, u, v)
		for i := range n {
			if uv[2*i] != u[i] || uv[2*i+1] != v[i] {
				t.Fatal("interleave")
			}
		}
		u2, v2 := make([]byte, n), make([]byte, n)
		deinterleaveUV(u2, v2, uv)
		if !bytes.Equal(u, u2) || !bytes.Equal(v, v2) {
			t.Fatal("deinterleave")
		}
		a, b := rng.Uint64(), rng.Uint64()
		c := avgBytes(a, b)
		for k := 0; k < 64; k += 8 {
			if byte(c>>k) != byte((int(byte(a>>k))+int(byte(b>>k))+1)>>1) {
				t.Fatal("avgBytes")
			}
		}
		if zip8(unzip8(a)) != a {
			t.Fatal("zip8/unzip8")
		}
		if z := unzip8(a); byte(z) != byte(a) || byte(z>>8) != byte(a>>16) || byte(z>>32) != byte(a>>8) || byte(z>>56) != byte(a>>56) {
			t.Fatal("unzip8 order")
		}
		x := rng.Uint64() & lo8
		if c := compact4(x); byte(c) != byte(x) || byte(c>>8) != byte(x>>16) || byte(c>>16) != byte(x>>32) || byte(c>>24) != byte(x>>48) {
			t.Fatal("compact4")
		}
	}
}

// cloneFrame copies the plane fields of f (Frame holds an atomic and must
// not be copied by value).
func cloneFrame(f *Frame) *Frame {
	return &Frame{Width: f.Width, Height: f.Height, BitDepth: f.BitDepth, ChromaShiftX: f.ChromaShiftX, ChromaShiftY: f.ChromaShiftY,
		Y: f.Y, U: f.U, V: f.V, YStride: f.YStride, UVStride: f.UVStride}
}
