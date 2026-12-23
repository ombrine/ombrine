package lf

import (
	"fmt"
	"testing"
)

// benchEdges returns 64 generated edges (n = 8) of the 32x32 test buffer
// for the given orientation, mixing all filter paths.
func benchEdges(bd int, vertical bool) ([][]int, [][3]uint8) {
	var bufs [][]int
	var th [][3]uint8
	for v := 0; v < 64; v++ {
		s := uint64(v*131 + bd)
		buf, bl, li, t := genLF(&s, bd, 0, vertical, 8)
		bufs = append(bufs, buf)
		th = append(th, [3]uint8{bl, li, t})
	}
	return bufs, th
}

// natEdges returns 64 edges that look more like decoded video: per edge
// one random step across the edge on a gentle gradient with small noise,
// so that neighbouring lines usually take the same filter path.
func natEdges(bd int, vertical bool) ([][]int, [][3]uint8) {
	var bufs [][]int
	var th [][3]uint8
	maxv := 1<<bd - 1
	for v := 0; v < 64; v++ {
		s := uint64(v*7907 + bd)
		lvl := 8 + int(splitMix64(&s)%40)
		limit := max(1, lvl>>1)
		th = append(th, [3]uint8{uint8(2*(lvl+2) + limit), uint8(limit), uint8(lvl >> 4)})
		step := int(splitMix64(&s)%24) - 12
		base := 64 + int(splitMix64(&s)%128)
		buf := make([]int, lw*lw)
		for y := 0; y < lw; y++ {
			for x := 0; x < lw; x++ {
				e := x
				if !vertical {
					e = y
				}
				val := base + (x+y)/8 + int(splitMix64(&s)%3) - 1
				if e >= 16 {
					val += step
				}
				buf[y*lw+x] = min(max(val<<(bd-8), 0), maxv)
			}
		}
		bufs = append(bufs, buf)
	}
	return bufs, th
}

func benchFilter[P Pixel](b *testing.B, w, bd int, vertical bool) {
	bufs, th := benchEdges(bd, vertical)
	if natural {
		bufs, th = natEdges(bd, vertical)
	}
	src := make([][]P, len(bufs))
	for k, buf := range bufs {
		src[k] = make([]P, len(buf))
		for i, v := range buf {
			src[k][i] = P(v)
		}
	}
	work := make([]P, lw*lw)
	off, across, along := edgeAt(vertical)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := i & 63
		copy(work, src[k])
		t := th[k]
		switch w {
		case 4:
			Filter4(work, off, across, along, 8, t[0], t[1], t[2], bd)
		case 8:
			Filter8(work, off, across, along, 8, t[0], t[1], t[2], bd)
		default:
			Filter16(work, off, across, along, 8, t[0], t[1], t[2], bd)
		}
	}
}

// BenchmarkFilter measures one 8-sample edge (plus a 32x32 buffer copy,
// see BenchmarkCopy).
var natural bool

func BenchmarkFilter(b *testing.B) {
	natural = false
	benchFilters(b)
}

// BenchmarkFilterNatural uses natEdges (predictable branches).
func BenchmarkFilterNatural(b *testing.B) {
	natural = true
	benchFilters(b)
	natural = false
}

func benchFilters(b *testing.B) {
	for _, bd := range []int{8, 10} {
		for _, w := range []int{4, 8, 16} {
			for _, vertical := range []bool{true, false} {
				dir := "h"
				if vertical {
					dir = "v"
				}
				b.Run(fmt.Sprintf("bd%d/f%d/%s", bd, w, dir), func(b *testing.B) {
					if bd == 8 {
						benchFilter[uint8](b, w, bd, vertical)
					} else {
						benchFilter[uint16](b, w, bd, vertical)
					}
				})
			}
		}
	}
}

func BenchmarkCopy(b *testing.B) {
	src := make([]uint8, lw*lw)
	work := make([]uint8, lw*lw)
	for i := 0; i < b.N; i++ {
		copy(work, src)
	}
}
