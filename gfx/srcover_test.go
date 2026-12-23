package gfx

import (
	"bytes"
	"math/rand"
	"testing"
)

// srcOverSpanRef is the per-pixel masked source-over srcOverSpan must
// equal (runs of full coverage take the unmasked path).
func srcOverSpanRef(dst, src, m []uint8, n int) {
	for i := 0; i < n; i++ {
		cv := uint8(255)
		if m != nil {
			cv = m[i]
		}
		if cv != 0 {
			srcOverPix(dst[4*i:4*i+4:4*i+4], src[4*i:4*i+4:4*i+4], cv)
		}
	}
}

func TestSrcOverSpanCoverageRuns(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for iter := 0; iter < 2000; iter++ {
		n := 1 + rng.Intn(70)
		src := make([]uint8, 4*n)
		dst := make([]uint8, 4*n)
		m := make([]uint8, n)
		for i := 0; i < n; i++ {
			a := uint8(rng.Intn(256))
			switch rng.Intn(4) {
			case 0:
				a = 255
			case 1:
				a = 0
			}
			for k := 0; k < 3; k++ {
				v := uint8(rng.Intn(256))
				if rng.Intn(8) != 0 && v > a {
					v = a // mostly premultiplied (invalid sources clamp)
				}
				src[4*i+k] = v
			}
			src[4*i+3] = a
			for k := 0; k < 4; k++ {
				dst[4*i+k] = uint8(rng.Intn(256))
			}
		}
		// coverage in runs: full, empty, partial
		for i := 0; i < n; {
			l := 1 + rng.Intn(20)
			v := []uint8{255, 255, 0, uint8(rng.Intn(256))}[rng.Intn(4)]
			for ; l > 0 && i < n; l, i = l-1, i+1 {
				m[i] = v
			}
		}
		want := append([]uint8(nil), dst...)
		srcOverSpanRef(want, src, m, n)
		got := append([]uint8(nil), dst...)
		srcOverSpan(got, src, m, n)
		if !bytes.Equal(got, want) {
			t.Fatalf("iter %d: masked span differs\nm %v\ngot  %v\nwant %v", iter, m, got, want)
		}
		want = append(want[:0], dst...)
		srcOverSpanRef(want, src, nil, n)
		got = append(got[:0], dst...)
		srcOverSpan(got, src, nil, n)
		if !bytes.Equal(got, want) {
			t.Fatalf("iter %d: unmasked span differs", iter)
		}
	}
}

// An opaque image row under full coverage (the inside of a clipped
// image draw).
func BenchmarkSrcOverSpanFullCoverage(b *testing.B) {
	const n = 1280
	src := make([]uint8, 4*n)
	for i := range src {
		src[i] = 200
	}
	for i := 3; i < len(src); i += 4 {
		src[i] = 255
	}
	dst := make([]uint8, 4*n)
	m := bytes.Repeat([]uint8{255}, n)
	m[0], m[n-1] = 128, 128
	b.SetBytes(4 * n)
	for i := 0; i < b.N; i++ {
		srcOverSpan(dst, src, m, n)
	}
}
