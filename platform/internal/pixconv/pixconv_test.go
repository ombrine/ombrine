package pixconv

import (
	"math/rand"
	"testing"
)

func TestConvert(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 40; n++ {
		for _, extra := range []int{0, 1, 3} {
			src := make([]byte, 4*n+extra)
			r.Read(src)
			bgrx := make([]byte, 4*n+8)
			xrgb := make([]byte, 4*n+8)
			for i := range bgrx {
				bgrx[i], xrgb[i] = 0xaa, 0xaa
			}
			RGBAToBGRX(bgrx[:4*n+extra], src)
			RGBAToXRGB(xrgb[:4*n+extra], src)
			for p := 0; p < n; p++ {
				s := src[4*p:]
				if b := bgrx[4*p:]; b[0] != s[2] || b[1] != s[1] || b[2] != s[0] || b[3] != 0xff {
					t.Fatalf("BGRX n=%d p=%d: % x from % x", n, p, b[:4], s[:4])
				}
				if b := xrgb[4*p:]; b[0] != 0xff || b[1] != s[0] || b[2] != s[1] || b[3] != s[2] {
					t.Fatalf("XRGB n=%d p=%d: % x from % x", n, p, b[:4], s[:4])
				}
			}
			for i := 4 * n; i < len(bgrx); i++ {
				if bgrx[i] != 0xaa || xrgb[i] != 0xaa {
					t.Fatalf("n=%d: wrote past the pixels at %d", n, i)
				}
			}
		}
	}
	// Shorter destination: only that many pixels.
	src := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	dst := make([]byte, 4)
	RGBAToBGRX(dst, src)
	if dst[0] != 3 || dst[2] != 1 {
		t.Fatalf("short dst: % x", dst)
	}
}

func BenchmarkBGRX(b *testing.B) {
	src := make([]byte, 1280*800*4)
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		RGBAToBGRX(dst, src)
	}
}

func BenchmarkCopy(b *testing.B) {
	src := make([]byte, 1280*800*4)
	dst := make([]byte, len(src))
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		copy(dst, src)
	}
}
