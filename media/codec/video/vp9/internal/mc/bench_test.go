package mc

import (
	"fmt"
	"testing"
)

func benchPlane[P Pixel](maxV int) []P {
	// Smooth content (2-D random walk), closer to natural video than
	// noise (noise drives most 8-tap sums out of range).
	p := make([]P, 256*256)
	r := splitmix{s: 99}
	for i := range p {
		v := maxV / 2
		if i >= 256 {
			v = (int(p[i-256]) + int(p[max(i-1, 0)])) / 2
		}
		p[i] = P(min(max(v+r.n(9)-4, 0), maxV))
	}
	return p
}

func benchPredict[P Pixel](b *testing.B, bd int) {
	maxV := 1<<bd - 1
	ref := benchPlane[P](maxV)
	dst := benchPlane[P](maxV)
	classes := []struct {
		name   string
		mx, my int
		avg    bool
	}{
		{"copy", 0, 0, false}, {"avg", 0, 0, true}, {"h", 5, 0, false}, {"v", 0, 11, false},
		{"hv", 5, 11, false}, {"hvavg", 5, 11, true},
	}
	for _, sz := range []int{4, 8, 16, 64} {
		for _, c := range classes {
			for _, f := range []int{EightTap, Bilinear} {
				if f == Bilinear && (c.mx == 0 && c.my == 0) {
					continue
				}
				name := fmt.Sprintf("%dx%d/%s/f%d", sz, sz, c.name, f)
				b.Run(name, func(b *testing.B) {
					b.SetBytes(int64(sz * sz))
					for i := 0; i < b.N; i++ {
						Predict(dst, 8*256+8, 256, ref, 16*256+16, 256, sz, sz, c.mx, c.my, f, c.avg, bd)
					}
				})
			}
		}
	}
}

func BenchmarkPredict8(b *testing.B)  { benchPredict[uint8](b, 8) }
func BenchmarkPredict10(b *testing.B) { benchPredict[uint16](b, 10) }

func benchScaled[P Pixel](b *testing.B, bd int) {
	maxV := 1<<bd - 1
	ref := benchPlane[P](maxV)
	dst := benchPlane[P](maxV)
	for _, sz := range []int{8, 16, 64} {
		b.Run(fmt.Sprintf("%dx%d/2to1", sz, sz), func(b *testing.B) {
			b.SetBytes(int64(sz * sz))
			for i := 0; i < b.N; i++ {
				PredictScaled(dst, 8*256+8, 256, ref, 16*256+16, 256, sz, sz, 3, 32, 7, 32, EightTap, false, bd)
			}
		})
	}
}

func BenchmarkScaled8(b *testing.B)  { benchScaled[uint8](b, 8) }
func BenchmarkScaled10(b *testing.B) { benchScaled[uint16](b, 10) }

// px8 is a named 8-bit sample type: it takes the generic (non-SWAR) code
// path, for A/B comparisons.
type px8 uint8

func BenchmarkPredict8Generic(b *testing.B) { benchPredict[px8](b, 8) }
