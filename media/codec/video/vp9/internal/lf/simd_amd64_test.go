//go:build goexperiment.simd && amd64

package lf

import (
	"slices"
	"testing"
)

// withScalar runs f with the AVX2 kernels disabled.
func withScalar(f func()) {
	old := useAVX2
	useAVX2 = false
	defer func() { useAVX2 = old }()
	f()
}

// filterBoth runs filter w on copies of buf through the AVX2 and the
// scalar kernels and returns both results.
func filterBoth[P Pixel](buf []P, w, off, across, along, n int, bl, li, th uint8, bd int) (simd, scalar []P) {
	run := func() []P {
		s := slices.Clone(buf)
		switch w {
		case 4:
			Filter4(s, off, across, along, n, bl, li, th, bd)
		case 8:
			Filter8(s, off, across, along, n, bl, li, th, bd)
		default:
			Filter16(s, off, across, along, n, bl, li, th, bd)
		}
		return s
	}
	simd = run()
	withScalar(func() { scalar = run() })
	return simd, scalar
}

func toP[P Pixel](buf []int) []P {
	s := make([]P, len(buf))
	for i, v := range buf {
		s[i] = P(v)
	}
	return s
}

func TestSIMDMatchesScalar(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	cases := 0
	for seed := 0; seed < 3000; seed++ {
		s := uint64(seed)*0x9E3779B97F4A7C15 + 1
		bd := [3]int{8, 10, 12}[seed%3]
		w := [3]int{4, 8, 16}[seed/3%3]
		vertical := seed/9%2 == 1
		vmode := seed / 18 % 2
		n := [6]int{8, 16, 24, 9, 15, 23}[seed/36%6]
		buf, bl, li, th := genLF(&s, bd, vmode, vertical, min(n, 16))
		off, across, along := edgeAt(vertical)
		check := func(name string, a, b any) {
			cases++
			if !equalAny(a, b) {
				t.Fatalf("seed %d bd %d w %d vertical %v n %d %s: SIMD differs from scalar (bl %d li %d th %d)", seed, bd, w, vertical, n, name, bl, li, th)
			}
		}
		if bd == 8 {
			a, b := filterBoth(toP[uint8](buf), w, off, across, along, n, bl, li, th, bd)
			check("uint8", a, b)
		}
		a, b := filterBoth(toP[uint16](buf), w, off, across, along, n, bl, li, th, bd)
		check("uint16", a, b)
		// Out-of-range 16-bit samples (scalar fallback per group).
		if seed%5 == 0 {
			u := toP[uint16](buf)
			u[off+int(splitMix64(&s)%8)*along] = uint16(splitMix64(&s))
			a, b := filterBoth(u, w, off, across, along, n, bl, li, th, bd)
			check("uint16 out of range", a, b)
		}
	}
	t.Logf("%d comparisons", cases)
}

// TestSIMDNatural compares on decoded-video-like edges (all paths taken
// by whole groups) with 8 and 16 positions.
func TestSIMDNatural(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	for _, bd := range []int{8, 10, 12} {
		for _, vertical := range []bool{false, true} {
			bufs, th := natEdges(bd, vertical)
			off, across, along := edgeAt(vertical)
			for i, buf := range bufs {
				for _, w := range []int{4, 8, 16} {
					for _, n := range []int{8, 16} {
						if bd == 8 {
							a, b := filterBoth(toP[uint8](buf), w, off, across, along, n, th[i][0], th[i][1], th[i][2], bd)
							if !slices.Equal(a, b) {
								t.Fatalf("bd 8 edge %d w %d vertical %v n %d differs", i, w, vertical, n)
							}
						}
						a, b := filterBoth(toP[uint16](buf), w, off, across, along, n, th[i][0], th[i][1], th[i][2], bd)
						if !slices.Equal(a, b) {
							t.Fatalf("bd %d edge %d w %d vertical %v n %d differs (uint16)", bd, i, w, vertical, n)
						}
					}
				}
			}
		}
	}
}

// TestSIMDFlat checks constant and nearly constant blocks (flat2 paths)
// at every level, including the extremes 0 and the maximum.
func TestSIMDFlat(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	for _, bd := range []int{8, 10, 12} {
		maxv := 1<<bd - 1
		for _, base := range []int{0, 1, maxv / 2, maxv - 1, maxv} {
			for step := -3; step <= 3; step++ {
				for _, vertical := range []bool{false, true} {
					buf := make([]int, lw*lw)
					off, across, along := edgeAt(vertical)
					for i := range buf {
						buf[i] = base
					}
					for l := 0; l < 16; l++ {
						for j := 0; j < 8; j++ {
							buf[off+l*along+j*across] = min(max(base+step<<(bd-8), 0), maxv)
						}
					}
					for _, w := range []int{4, 8, 16} {
						for _, thr := range [][3]uint8{{255, 255, 255}, {0, 0, 0}, {60, 20, 2}} {
							if bd == 8 {
								a, b := filterBoth(toP[uint8](buf), w, off, across, along, 16, thr[0], thr[1], thr[2], bd)
								if !slices.Equal(a, b) {
									t.Fatalf("bd 8 base %d step %d w %d differs", base, step, w)
								}
							}
							a, b := filterBoth(toP[uint16](buf), w, off, across, along, 16, thr[0], thr[1], thr[2], bd)
							if !slices.Equal(a, b) {
								t.Fatalf("bd %d base %d step %d w %d differs (uint16)", bd, base, step, w)
							}
						}
					}
				}
			}
		}
	}
}

func equalAny(a, b any) bool {
	switch a := a.(type) {
	case []uint8:
		return slices.Equal(a, b.([]uint8))
	case []uint16:
		return slices.Equal(a, b.([]uint16))
	}
	return false
}

// FuzzLFSIMD compares the AVX2 and scalar kernels on fuzzer-chosen
// samples, thresholds, widths, orientations, edge lengths and strides.
func FuzzLFSIMD(f *testing.F) {
	for v := 0; v < 16; v++ {
		s := uint64(v * 7919)
		b := make([]byte, 8+2*48*48)
		for j := range b {
			b[j] = byte(splitMix64(&s))
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 8 || !useAVX2 {
			return
		}
		h := data[0]
		w := [4]int{4, 8, 16, 16}[h&3]
		vertical := h>>2&1 != 0
		bd := [4]int{8, 10, 12, 8}[h>>3&3]
		wide := h>>5&1 != 0 // 16-bit samples for bd 8 too
		raw := h>>6&1 != 0  // 16-bit samples not clamped to the bit depth
		n := 1 + int(data[1]&31)
		stride := 16 + int(data[6]&31)
		bl, li, th := data[2], data[3], data[4]
		flat := uint(data[5] & 15)
		rest := data[8:]
		maxv := 1<<bd - 1
		rows := n + 18
		size := stride * rows
		if !vertical {
			size = stride*18 + n + 20
		}
		buf := make([]int, size)
		base := 0
		if len(rest) > 1 {
			base = int(rest[0]) | int(rest[1])<<8
		}
		for i := range buf {
			var v int
			if 2*i+1 < len(rest) {
				v = int(rest[2*i]) | int(rest[2*i+1])<<8
			}
			if flat > 0 && !raw {
				v = base%(maxv+1) + v%int(1+flat) - int(flat)/2
			}
			if !raw {
				v = min(max(v, 0), maxv)
			}
			buf[i] = v
		}
		var off, across, along int
		if vertical {
			off, across, along = 9*stride+8, 1, stride
		} else {
			off, across, along = 9*stride+8, stride, 1
		}
		if bd == 8 && !wide {
			u := make([]uint8, len(buf))
			for i, v := range buf {
				u[i] = uint8(v)
			}
			a, b := filterBoth(u, w, off, across, along, n, bl, li, th, bd)
			if !slices.Equal(a, b) {
				t.Fatalf("uint8 w %d vertical %v n %d stride %d differs", w, vertical, n, stride)
			}
			return
		}
		a, b := filterBoth(toP[uint16](buf), w, off, across, along, n, bl, li, th, bd)
		if !slices.Equal(a, b) {
			t.Fatalf("uint16 bd %d w %d vertical %v n %d stride %d differs", bd, w, vertical, n, stride)
		}
	})
}

// BenchmarkFilterScalar is BenchmarkFilter with the AVX2 kernels off.
func BenchmarkFilterScalar(b *testing.B) {
	withScalar(func() { BenchmarkFilter(b) })
}

func BenchmarkFilterNaturalScalar(b *testing.B) {
	withScalar(func() { BenchmarkFilterNatural(b) })
}
