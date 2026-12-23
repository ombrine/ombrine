package video

import (
	"bytes"
	"encoding/binary"
	"image"
	"math/rand"
	"testing"
)

func benchConvert(b *testing.B, f PixelFormat, w, h, rot int) {
	src := randRaw(rand.New(rand.NewSource(1)), f, w, h, 0)
	src.Rotation = rot
	n := 0
	for _, p := range src.Planes {
		n += len(p)
	}
	var dst Frame
	if err := ConvertToI420(&dst, src); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(n))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = ConvertToI420(&dst, src)
	}
}

func BenchmarkConvertYUY2_720p(b *testing.B)      { benchConvert(b, PixYUY2, 1280, 720, 0) }
func BenchmarkConvertYUY2_1080p(b *testing.B)     { benchConvert(b, PixYUY2, 1920, 1080, 0) }
func BenchmarkConvertUYVY_720p(b *testing.B)      { benchConvert(b, PixUYVY, 1280, 720, 0) }
func BenchmarkConvertNV12_720p(b *testing.B)      { benchConvert(b, PixNV12, 1280, 720, 0) }
func BenchmarkConvertNV12_1080p(b *testing.B)     { benchConvert(b, PixNV12, 1920, 1080, 0) }
func BenchmarkConvertI420_720p(b *testing.B)      { benchConvert(b, PixI420, 1280, 720, 0) }
func BenchmarkConvertBGRA_720p(b *testing.B)      { benchConvert(b, PixBGRA, 1280, 720, 0) }
func BenchmarkConvertBGRA_1080p(b *testing.B)     { benchConvert(b, PixBGRA, 1920, 1080, 0) }
func BenchmarkConvertRGB24_720p(b *testing.B)     { benchConvert(b, PixRGB24, 1280, 720, 0) }
func BenchmarkConvertYUY2Rot90_720p(b *testing.B) { benchConvert(b, PixYUY2, 1280, 720, 90) }
func BenchmarkConvertNV12Rot180_720p(b *testing.B) {
	benchConvert(b, PixNV12, 1280, 720, 180)
}

func benchNV12ToI420(b *testing.B, w, h int) {
	src := randRaw(rand.New(rand.NewSource(1)), PixNV12, w, h, 0)
	dst := NewI420(w, h)
	b.SetBytes(int64(len(src.Planes[0]) + len(src.Planes[1])))
	b.ReportAllocs()
	for range b.N {
		_ = NV12ToI420(dst, src.Planes[0], src.Strides[0], src.Planes[1], src.Strides[1], w, h)
	}
}

func BenchmarkNV12ToI420_720p(b *testing.B)  { benchNV12ToI420(b, 1280, 720) }
func BenchmarkNV12ToI420_1080p(b *testing.B) { benchNV12ToI420(b, 1920, 1080) }

func benchI420ToNV12(b *testing.B, w, h int) {
	src := randI420(rand.New(rand.NewSource(1)), w, h, 0)
	var dst RawImage
	_ = I420ToNV12(&dst, src)
	b.SetBytes(int64(len(src.Y) + len(src.U) + len(src.V)))
	b.ReportAllocs()
	for range b.N {
		_ = I420ToNV12(&dst, src)
	}
}

func BenchmarkI420ToNV12_720p(b *testing.B)  { benchI420ToNV12(b, 1280, 720) }
func BenchmarkI420ToNV12_1080p(b *testing.B) { benchI420ToNV12(b, 1920, 1080) }

func BenchmarkConvertMJPEG_720p(b *testing.B) {
	data := encodeJPEG(b, gradientRGBA(1280, 720))
	src := &RawImage{Format: PixMJPEG, Width: 1280, Height: 720, Planes: [3][]byte{data}}
	var dst Frame
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for range b.N {
		if err := ConvertToI420(&dst, src); err != nil {
			b.Fatal(err)
		}
	}
}

func benchScale(b *testing.B, sw, sh, dw, dh int, q ScaleQuality) {
	src := randI420(rand.New(rand.NewSource(1)), sw, sh, 0)
	dst := &Frame{Width: dw, Height: dh}
	ScaleI420(dst, src, image.Rectangle{}, q)
	b.SetBytes(int64(len(src.Y) + len(src.U) + len(src.V)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ScaleI420(dst, src, image.Rectangle{}, q)
	}
}

func BenchmarkScale720to360Box(b *testing.B)      { benchScale(b, 1280, 720, 640, 360, ScaleBox) }
func BenchmarkScale720to360Bilinear(b *testing.B) { benchScale(b, 1280, 720, 640, 360, ScaleBilinear) }
func BenchmarkScale720to360Fast(b *testing.B)     { benchScale(b, 1280, 720, 640, 360, ScaleFast) }
func BenchmarkScale720to180Box(b *testing.B)      { benchScale(b, 1280, 720, 320, 180, ScaleBox) }
func BenchmarkScale1080to720Box(b *testing.B)     { benchScale(b, 1920, 1080, 1280, 720, ScaleBox) }
func BenchmarkScale1080to720Bilinear(b *testing.B) {
	benchScale(b, 1920, 1080, 1280, 720, ScaleBilinear)
}
func BenchmarkScale1080to540Box(b *testing.B) { benchScale(b, 1920, 1080, 960, 540, ScaleBox) }
func BenchmarkScale720to1080Bilinear(b *testing.B) {
	benchScale(b, 1280, 720, 1920, 1080, ScaleBilinear)
}

// Row-kernel alternatives, kept (and tested equal) to document the
// kernel choices in convert.go; compare with the Plane benchmarks below.

// avgBytes is the per-byte rounded-up average (a+b+1)>>1.
func avgBytes(a, b uint64) uint64 { return (a | b) - ((a ^ b) >> 1 & 0x7f7f7f7f7f7f7f7f) }

// swarPacked422 is the SWAR form of packed422 (slower on amd64).
func swarPacked422(a, b, y0, y1, u, v []byte, ysh uint) {
	ysh &= 8
	csh := 8 - ysh
	for len(a) >= 8 && len(b) >= 8 && len(y0) >= 4 && len(y1) >= 4 && len(u) >= 2 && len(v) >= 2 {
		xa := binary.LittleEndian.Uint64(a)
		xb := binary.LittleEndian.Uint64(b)
		binary.LittleEndian.PutUint32(y0, compact4(xa>>ysh&lo8))
		binary.LittleEndian.PutUint32(y1, compact4(xb>>ysh&lo8))
		c := avgBytes(xa, xb) >> csh // 16-bit lanes: U0, V0, U1, V1
		u[0], v[0], u[1], v[1] = byte(c), byte(c>>16), byte(c>>32), byte(c>>48)
		a, b, y0, y1, u, v = a[8:], b[8:], y0[4:], y1[4:], u[2:], v[2:]
	}
	packed422(a, b, y0, y1, u, v, ysh)
}

func TestKernelAlternatives(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for n := 0; n < 50; n++ {
		u, v := make([]byte, n), make([]byte, n)
		rng.Read(u)
		rng.Read(v)
		uv, uv2 := make([]byte, 2*n), make([]byte, 2*n)
		interleaveUV(uv, u, v)
		interleaveUVBytes(uv2, u, v)
		u2, v2 := make([]byte, n), make([]byte, n)
		deinterleaveUV(u2, v2, uv)
		u3, v3 := make([]byte, n), make([]byte, n)
		deinterleaveUVBytes(u3, v3, uv)
		if !bytes.Equal(uv, uv2) || !bytes.Equal(u, u2) || !bytes.Equal(v, v2) || !bytes.Equal(u, u3) || !bytes.Equal(v, v3) {
			t.Fatal("interleave", n)
		}
		o, o2 := make([]byte, n), make([]byte, n)
		half2x2(o, uv, uv2)
		half2x2Bytes(o2, uv, uv2)
		if !bytes.Equal(o, o2) {
			t.Fatal("half2x2", n)
		}
		for _, ysh := range []uint{0, 8} {
			w := 2*n + 1
			cw := (w + 1) / 2
			a, b := make([]byte, 4*cw), make([]byte, 4*cw)
			rng.Read(a)
			rng.Read(b)
			var g [2][4][]byte
			for i := range g {
				g[i] = [4][]byte{make([]byte, w), make([]byte, w), make([]byte, cw), make([]byte, cw)}
			}
			packed422(a, b, g[0][0], g[0][1], g[0][2], g[0][3], ysh)
			swarPacked422(a, b, g[1][0], g[1][1], g[1][2], g[1][3], ysh)
			for i := range 4 {
				if !bytes.Equal(g[0][i], g[1][i]) {
					t.Fatal("packed422", n, ysh, i)
				}
			}
		}
	}
}

// Plane benchmarks: one 720p frame's worth of rows over full-size planes
// (small hot buffers give misleading results for these kernels).

func benchPlaneDeint(b *testing.B, fn func(u, v, uv []byte)) {
	const cw, ch = 640, 360
	uv := make([]byte, 2*cw*ch)
	u, v := make([]byte, cw*ch), make([]byte, cw*ch)
	rand.New(rand.NewSource(1)).Read(uv)
	b.SetBytes(int64(len(uv)))
	for range b.N {
		for j := range ch {
			fn(u[j*cw:(j+1)*cw], v[j*cw:(j+1)*cw], uv[2*j*cw:2*(j+1)*cw])
		}
	}
}

func benchPlaneInt(b *testing.B, fn func(uv, u, v []byte)) {
	const cw, ch = 640, 360
	uv := make([]byte, 2*cw*ch)
	u, v := make([]byte, cw*ch), make([]byte, cw*ch)
	rand.New(rand.NewSource(1)).Read(u)
	b.SetBytes(int64(len(uv)))
	for range b.N {
		for j := range ch {
			fn(uv[2*j*cw:2*(j+1)*cw], u[j*cw:(j+1)*cw], v[j*cw:(j+1)*cw])
		}
	}
}

func benchPlaneYUY2(b *testing.B, fn func(a, c, y0, y1, u, v []byte, ysh uint)) {
	const w, h = 1280, 720
	src := make([]byte, 2*w*h)
	y, u, v := make([]byte, w*h), make([]byte, w*h/4), make([]byte, w*h/4)
	rand.New(rand.NewSource(1)).Read(src)
	b.SetBytes(int64(len(src)))
	for range b.N {
		for j := range h / 2 {
			fn(src[2*j*2*w:(2*j+1)*2*w], src[(2*j+1)*2*w:(2*j+2)*2*w], y[2*j*w:(2*j+1)*w], y[(2*j+1)*w:(2*j+2)*w],
				u[j*w/2:(j+1)*w/2], v[j*w/2:(j+1)*w/2], 0)
		}
	}
}

func benchPlaneHalf(b *testing.B, fn func(o, a, c []byte)) {
	const w, h = 1280, 720
	src, o := make([]byte, w*h), make([]byte, w*h/4)
	rand.New(rand.NewSource(1)).Read(src)
	b.SetBytes(int64(len(src)))
	for range b.N {
		for j := range h / 2 {
			fn(o[j*w/2:(j+1)*w/2], src[2*j*w:(2*j+1)*w], src[(2*j+1)*w:(2*j+2)*w])
		}
	}
}

func BenchmarkPlaneDeinterleave720p(b *testing.B)      { benchPlaneDeint(b, deinterleaveUV) }
func BenchmarkPlaneDeinterleave720pBytes(b *testing.B) { benchPlaneDeint(b, deinterleaveUVBytes) }
func BenchmarkPlaneInterleave720p(b *testing.B)        { benchPlaneInt(b, interleaveUV) }
func BenchmarkPlaneInterleave720pBytes(b *testing.B)   { benchPlaneInt(b, interleaveUVBytes) }
func BenchmarkPlaneYUY2720p(b *testing.B)              { benchPlaneYUY2(b, packed422) }
func BenchmarkPlaneYUY2720pSWAR(b *testing.B)          { benchPlaneYUY2(b, swarPacked422) }
func BenchmarkPlaneHalf2x2720p(b *testing.B)           { benchPlaneHalf(b, half2x2) }
func BenchmarkPlaneHalf2x2720pBytes(b *testing.B)      { benchPlaneHalf(b, half2x2Bytes) }
