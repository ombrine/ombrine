package itx

import (
	"fmt"
	"testing"
)

// benchInputs returns 64 coefficient sets for (txSz, txType) with eob
// chosen by kind: "dc" (eob 1), "low" (eob <= ~n/2+... small), "full" (all
// positions coded), using modeDecay magnitudes.
func benchInputs(txSz, txType, bd int, kind string) ([][]int32, []int) {
	n := 4 << txSz
	s := uint64(txSz*131 + txType*17 + bd)
	scan := scanFor(txSz, txType)
	var cs [][]int32
	var eobs []int
	for len(cs) < 64 {
		var eob int
		switch kind {
		case "dc":
			eob = 1
		case "low":
			eob = 2 + int(splitMix64(&s)%uint64(max(1, n*n/16)))
		default:
			eob = n * n
		}
		coef := make([]int32, n*n)
		for i := 0; i < eob; i++ {
			pos := int(scan[i])
			r, c := pos/n, pos%n
			m := (1 << (bd + 4)) >> min(r+c, 16)
			coef[pos] = int32(int(splitMix64(&s)%uint64(2*m+1)) - m)
		}
		if coef[scan[eob-1]] == 0 {
			coef[scan[eob-1]] = 1
		}
		cs = append(cs, coef)
		eobs = append(eobs, eob)
	}
	return cs, eobs
}

func benchAdd[P Pixel](b *testing.B, txSz, txType, bd int, kind string) {
	n := 4 << txSz
	cs, eobs := benchInputs(txSz, txType, bd, kind)
	stride := 64
	dst := make([]P, stride*n)
	for i := range dst {
		dst[i] = P(i * 7 % (1 << bd))
	}
	work := make([]int32, n*n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := i & 63
		copy(work, cs[k])
		Add(dst, 0, stride, work, txSz, txType, eobs[k], bd)
	}
}

func BenchmarkAdd(b *testing.B) {
	for _, bd := range []int{8, 10} {
		for txSz := 0; txSz < 4; txSz++ {
			for txType := 0; txType < 4; txType++ {
				if txSz == 3 && txType > 0 {
					continue
				}
				for _, kind := range []string{"dc", "low", "full"} {
					if kind == "dc" && txType != DCT_DCT {
						continue
					}
					name := fmt.Sprintf("bd%d/%dx%d/type%d/%s", bd, 4<<txSz, 4<<txSz, txType, kind)
					b.Run(name, func(b *testing.B) {
						if bd == 8 {
							benchAdd[uint8](b, txSz, txType, bd, kind)
						} else {
							benchAdd[uint16](b, txSz, txType, bd, kind)
						}
					})
				}
			}
		}
	}
}

func BenchmarkAddWHT(b *testing.B) {
	dst := make([]uint8, 64*4)
	s := uint64(5)
	var cs [64][16]int32
	for k := range cs {
		for i := range cs[k] {
			cs[k][i] = int32(splitMix64(&s)%512) - 256
		}
	}
	var work [16]int32
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		work = cs[i&63]
		AddWHT(dst, 0, 64, work[:], 16, 8)
	}
}
