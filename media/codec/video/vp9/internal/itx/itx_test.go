package itx

import (
	"math"
	"slices"
	"testing"
)

// splitMix64 is the pseudo-random generator shared with the C program that
// produced testdata/libvpx_golden.txt.
func splitMix64(s *uint64) uint64 {
	*s += 0x9E3779B97F4A7C15
	z := *s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// scanFor returns the scan order used with (txSz, txType).
func scanFor(txSz, txType int) []int16 {
	if txSz == TX32x32 {
		return scans[3][0]
	}
	return scans[txSz][scanKind[txType]]
}

// genMode selects the coefficient distribution of genCoefs.
const (
	modeDC      = iota // eob 1
	modeSmall          // eob 2..12, low magnitudes
	modeDecay          // any eob, magnitudes decaying with frequency
	modeLarge          // any eob, magnitudes up to 2^(bd+8)
	modeExtreme        // any eob, values near the 2^25 / fast-path limits and up to +-2^31
	numModes
)

// genCoefs fills the first eob scan positions of a txSz block with random
// values (the rest stay zero) and returns the coefficients and eob.
func genCoefs(s *uint64, txSz, txType, bd, mode int) ([]int32, int) {
	n := 4 << txSz
	coef := make([]int32, n*n)
	scan := scanFor(txSz, txType)
	var eob int
	switch mode {
	case modeDC:
		eob = 1
	case modeSmall:
		eob = 2 + int(splitMix64(s)%11)
	default:
		eob = 1 + int(splitMix64(s)%uint64(n*n))
	}
	eob = min(eob, n*n)
	for i := 0; i < eob; i++ {
		r := splitMix64(s)
		pos := int(scan[i])
		var m int64
		switch mode {
		case modeDC:
			m = 1 << (bd + 6)
		case modeSmall:
			m = 1 << (bd + 2)
		case modeDecay:
			row, col := pos/n, pos%n
			m = (1 << (bd + 5)) >> min(row+col, 20)
		case modeLarge:
			m = 1 << (bd + 8)
		default:
			switch r & 7 {
			case 0:
				m = 1<<31 - 1
			case 1:
				m = 1<<25 + 2
			case 2:
				m = 1 << 22
			default:
				m = 1 << (bd + 6)
			}
		}
		r >>= 3
		if i != eob-1 && r&3 == 0 {
			continue // some zeros inside the coded range
		}
		r >>= 2
		mag := int64((r >> 1) % uint64(m+1))
		if mode == modeExtreme && r&64 != 0 {
			mag = m
		}
		if r&1 != 0 {
			mag = -mag
		}
		coef[pos] = int32(max(mag, -(1 << 31)))
	}
	return coef, eob
}

// genDst returns random samples in [0, 1<<bd).
func genDst(s *uint64, cnt, bd int) []int {
	d := make([]int, cnt)
	for i := range d {
		d[i] = int(splitMix64(s) % (1 << bd))
	}
	return d
}

// runFast reconstructs with Add (or AddWHT) into a padded buffer, checks
// that nothing outside the block changed and that coef was cleared, and
// returns the block.
func runFast[P Pixel](t testing.TB, base []int, coef []int32, txSz, txType, eob, bd int, lossless bool) []int {
	n := 4 << txSz
	const pad = 3
	stride := n + 2*pad + 5
	rows := n + 2*pad
	buf := make([]P, stride*rows)
	for i := range buf {
		buf[i] = P(0x5A)
	}
	off := pad*stride + pad
	for r := 0; r < n; r++ {
		for c := 0; c < n; c++ {
			buf[off+r*stride+c] = P(base[r*n+c])
		}
	}
	cf := append([]int32(nil), coef...)
	if lossless {
		AddWHT(buf, off, stride, cf, eob, bd)
	} else {
		Add(buf, off, stride, cf, txSz, txType, eob, bd)
	}
	out := make([]int, n*n)
	for i := range buf {
		r, c := i/stride-pad, i%stride-pad
		if r >= 0 && r < n && c >= 0 && c < n {
			out[r*n+c] = int(buf[i])
		} else if buf[i] != P(0x5A) {
			t.Fatalf("sample outside the block changed at %d", i)
		}
	}
	for i, v := range cf {
		if v != 0 {
			t.Fatalf("coef[%d] = %d not cleared (txSz %d type %d eob %d)", i, v, txSz, txType, eob)
		}
	}
	return out
}

func checkCase(t testing.TB, s *uint64, txSz, txType, bd, mode int, lossless bool) {
	n := 4 << txSz
	var coef []int32
	var eob int
	if lossless {
		coef, eob = genCoefs(s, 0, DCT_DCT, bd, mode)
	} else {
		coef, eob = genCoefs(s, txSz, txType, bd, mode)
	}
	base := genDst(s, n*n, bd)
	want := append([]int(nil), base...)
	refAdd(want, coef, txSz, txType, eob, bd, lossless)
	got16 := runFast[uint16](t, base, coef, txSz, txType, eob, bd, lossless)
	if !slices.Equal(got16, want) {
		t.Fatalf("uint16 txSz %d txType %d bd %d mode %d eob %d lossless %v: mismatch\ncoef %v\ngot  %v\nwant %v",
			txSz, txType, bd, mode, eob, lossless, coef, got16, want)
	}
	if bd == 8 {
		got8 := runFast[uint8](t, base, coef, txSz, txType, eob, bd, lossless)
		if !slices.Equal(got8, want) {
			t.Fatalf("uint8 txSz %d txType %d mode %d eob %d: mismatch", txSz, txType, mode, eob)
		}
	}
}

func TestAddVsReference(t *testing.T) {
	s := uint64(1)
	iters := 60
	if testing.Short() {
		iters = 10
	}
	for _, bd := range []int{8, 10, 12} {
		for txSz := 0; txSz < 4; txSz++ {
			for txType := 0; txType < 4; txType++ {
				for mode := 0; mode < numModes; mode++ {
					for it := 0; it < iters; it++ {
						checkCase(t, &s, txSz, txType, bd, mode, false)
					}
				}
			}
		}
		for mode := 0; mode < numModes; mode++ {
			for it := 0; it < iters; it++ {
				checkCase(t, &s, 0, 0, bd, mode, true)
			}
		}
	}
}

// TestRegionTables checks the eob -> rows/columns tables against the scans.
func TestRegionTables(t *testing.T) {
	for txSz := 0; txSz < 4; txSz++ {
		n := 4 << txSz
		for kind := 0; kind < 3; kind++ {
			if txSz == 3 && kind > 0 {
				continue
			}
			scan := scans[txSz][kind]
			if len(scan) != n*n {
				t.Fatalf("scan %d/%d has %d entries", txSz, kind, len(scan))
			}
			reg := &regions[txSz][kind]
			maxR, maxC := 0, 0
			for e := 1; e <= n*n; e++ {
				p := int(scan[e-1])
				maxR, maxC = max(maxR, p/n), max(maxC, p%n)
				ri, ci := regionIndex(&reg.rows, e), regionIndex(&reg.cols, e)
				if 1<<ri <= maxR || 1<<ci <= maxC || 1<<ri > n || 1<<ci > n {
					t.Fatalf("txSz %d scan %d eob %d: region %dx%d misses (%d,%d)", txSz, kind, e, 1<<ri, 1<<ci, maxR, maxC)
				}
				// tightness: the next smaller region must not suffice
				if ri > 0 && maxR < 1<<(ri-1) {
					t.Errorf("txSz %d scan %d eob %d: rows region not tight", txSz, kind, e)
				}
				if ci > 0 && maxC < 1<<(ci-1) {
					t.Errorf("txSz %d scan %d eob %d: cols region not tight", txSz, kind, e)
				}
			}
		}
	}
}

// TestInvalidArgs checks that bad arguments neither panic nor write.
func TestInvalidArgs(t *testing.T) {
	buf := make([]uint8, 64*64)
	coef := make([]int32, 1024)
	coef[0] = 1000
	cases := []struct {
		off, stride, txSz, txType, eob, bd int
		ncoef                              int
		whtBad                             bool // also invalid for AddWHT
	}{
		{0, 64, 4, 0, 1, 8, 1024, false},
		{0, 64, -1, 0, 1, 8, 1024, false},
		{0, 64, 0, 4, 1, 8, 1024, false},
		{0, 64, 0, -1, 1, 8, 1024, false},
		{0, 64, 0, 0, 0, 8, 1024, true},
		{0, 64, 0, 0, -5, 8, 1024, true},
		{0, 64, 0, 0, 1, 10, 1024, true}, // 10-bit into uint8
		{0, 64, 0, 0, 1, 9, 1024, true},
		{-1, 64, 0, 0, 1, 8, 1024, true},
		{0, -64, 0, 0, 1, 8, 1024, true},
		{0, 2, 0, 0, 1, 8, 1024, true},
		{64*64 - 3, 64, 0, 0, 1, 8, 1024, true},
		{63 * 64, 64, 1, 0, 1, 8, 1024, true},
		{0, 64, 3, 0, 1, 8, 1023, false},
		{0, 64, 0, 0, 1, 8, 15, true},
		{0, math.MaxInt / 2, 3, 0, 1, 8, 1024, true},
		{math.MaxInt / 2, 64, 3, 0, 1, 8, 1024, true},
	}
	for _, c := range cases {
		Add(buf, c.off, c.stride, coef[:c.ncoef], c.txSz, c.txType, c.eob, c.bd)
		if c.whtBad {
			AddWHT(buf, c.off, c.stride, coef[:c.ncoef], c.eob, c.bd)
		}
	}
	for i, v := range buf {
		if v != 0 {
			t.Fatalf("buf[%d] written", i)
		}
	}
	Add(buf[:0], 0, 0, nil, 0, 0, 1, 8)
	AddWHT(buf[:0], 0, 0, nil, 1, 8)
}
