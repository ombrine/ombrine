//go:build goexperiment.simd && amd64

package itx

import (
	"encoding/binary"
	"fmt"
	"slices"
	"testing"
)

// withScalar runs f with the vector paths disabled.
func withScalar(f func()) {
	old := useAVX2
	useAVX2 = false
	defer func() { useAVX2 = old }()
	f()
}

// addBoth runs Add on copies of (dst, coef) with and without the vector
// paths and fails on any difference in the pixels or the cleared buffer.
func addBoth[P Pixel](t testing.TB, base []P, stride int, coef []int32, txSz, txType, eob, bd int, what string) {
	t.Helper()
	got, want := slices.Clone(base), slices.Clone(base)
	cg, cw := slices.Clone(coef), slices.Clone(coef)
	Add(got, 0, stride, cg, txSz, txType, eob, bd)
	withScalar(func() { Add(want, 0, stride, cw, txSz, txType, eob, bd) })
	if !slices.Equal(got, want) {
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: txSz %d txType %d bd %d eob %d: pixel %d (row %d col %d) got %d want %d",
					what, txSz, txType, bd, eob, i, i/stride, i%stride, got[i], want[i])
			}
		}
	}
	if !slices.Equal(cg, cw) {
		t.Fatalf("%s: txSz %d txType %d eob %d: coefficient buffer differs after Add", what, txSz, txType, eob)
	}
}

// randCoefs fills the first eob scan positions with values of magnitude up
// to mag (scaled down with frequency when decay is set).
func randCoefs(s *uint64, txSz, txType, eob int, mag int64, decay bool) []int32 {
	n := 4 << txSz
	coef := make([]int32, n*n)
	scan := scanFor(txSz, txType)
	for i := 0; i < eob; i++ {
		pos := int(scan[i])
		m := mag
		if decay {
			m >>= min((pos/n+pos%n)/2, 20)
		}
		if m < 1 {
			m = 1
		}
		coef[pos] = int32(int64(splitMix64(s)%uint64(2*m+1)) - m)
	}
	return coef
}

func randPixels[P Pixel](s *uint64, l, maxv int) []P {
	b := make([]P, l)
	for i := range b {
		switch splitMix64(s) % 8 {
		case 0:
			b[i] = 0
		case 1:
			b[i] = P(maxv)
		default:
			b[i] = P(splitMix64(s) % uint64(maxv+1))
		}
	}
	return b
}

// TestSIMDAddMatchesScalar compares the vector and scalar paths of Add for
// every size, type, bit depth and eob region, with typical, large (around
// the vector bounds) and garbage coefficients.
func TestSIMDAddMatchesScalar(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	s := uint64(1)
	mags := []struct {
		m     int64
		decay bool
	}{{64, true}, {1 << 10, true}, {1 << 13, true}, {1 << 16, false}, {1 << 12, false}, {1 << 19, false}, {1 << 24, false}, {1 << 31, false}}
	iters := 6
	if testing.Short() {
		iters = 2
	}
	for txSz := 0; txSz < 4; txSz++ {
		n := 4 << txSz
		for txType := 0; txType < 4; txType++ {
			if txSz == 3 && txType > 0 {
				continue
			}
			reg := &regions[txSz][scanKind[txType]]
			var eobs []int
			for _, v := range reg.rows {
				if v > 0 {
					eobs = append(eobs, int(v), int(v)+1)
				}
			}
			for _, v := range reg.cols {
				if v > 0 {
					eobs = append(eobs, int(v), int(v)-1)
				}
			}
			eobs = append(eobs, 1, 2, n*n)
			for _, bd := range []int{8, 10, 12} {
				maxv := 1<<bd - 1
				for _, eob := range eobs {
					if eob < 1 || eob > n*n {
						continue
					}
					for _, mg := range mags {
						for it := 0; it < iters; it++ {
							stride := n + int(splitMix64(&s)%9)
							m := mg.m
							if mg.decay {
								m <<= bd - 8
							}
							coef := randCoefs(&s, txSz, txType, eob, m, mg.decay)
							what := fmt.Sprintf("mag %d", mg.m)
							addBoth(t, randPixels[uint16](&s, stride*n, maxv), stride, coef, txSz, txType, eob, bd, what+" u16")
							if bd == 8 {
								addBoth(t, randPixels[uint8](&s, stride*n, maxv), stride, coef, txSz, txType, eob, bd, what+" u8")
							}
						}
					}
				}
			}
		}
	}
}

// TestSIMDKernels drives addResSIMD and addDCSIMD directly with extreme
// residuals and constants.
func TestSIMDKernels(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	s := uint64(2)
	edge := []int32{0, 1, -1, 255, -255, 256, -256, 257, 4095, -4096, 65535, -65536, 65537, -65537, 1 << 30, -1 << 31, 1<<31 - 1}
	for _, n := range []int{4, 8, 16, 32} {
		for _, bd := range []int{8, 10, 12} {
			maxv := 1<<bd - 1
			for it := 0; it < 200; it++ {
				res := make([]int32, n*n)
				for i := range res {
					if splitMix64(&s)%3 == 0 {
						res[i] = edge[splitMix64(&s)%uint64(len(edge))]
					} else {
						res[i] = int32(splitMix64(&s)%uint64(2*maxv+3)) - int32(maxv+1)
					}
				}
				stride := n + int(splitMix64(&s)%5)
				check := func(name string, f func(useVec bool) ([]uint16, []uint8)) {
					g16, g8 := f(true)
					var w16 []uint16
					var w8 []uint8
					withScalar(func() { w16, w8 = f(false) })
					if !slices.Equal(g16, w16) || !slices.Equal(g8, w8) {
						t.Fatalf("%s n %d bd %d: mismatch", name, n, bd)
					}
				}
				b16 := randPixels[uint16](&s, stride*n, maxv)
				b8 := randPixels[uint8](&s, stride*n, 255)
				check("addRes", func(bool) ([]uint16, []uint8) {
					d16, d8 := slices.Clone(b16), slices.Clone(b8)
					addRes(d16, 0, stride, res, n, maxv)
					if bd == 8 {
						addRes(d8, 0, stride, res, n, 255)
					}
					return d16, d8
				})
				a1 := int(edge[it%len(edge)])
				if it&1 != 0 {
					a1 = int(int32(splitMix64(&s))) >> (splitMix64(&s) % 31)
				}
				if a1 == 0 {
					a1 = 3
				}
				check("addDC", func(bool) ([]uint16, []uint8) {
					d16, d8 := slices.Clone(b16), slices.Clone(b8)
					if !addDCSIMD(d16, 0, stride, n, a1, maxv) {
						addDCRef(d16, 0, stride, n, a1, maxv)
					}
					if bd == 8 && !addDCSIMD(d8, 0, stride, n, a1, 255) {
						addDCRef(d8, 0, stride, n, a1, 255)
					}
					return d16, d8
				})
			}
		}
	}
}

// addDCRef is the scalar loop of addDC.
func addDCRef[P Pixel](dst []P, off, stride, n, a1, maxv int) {
	for r := 0; r < n; r++ {
		p := off + r*stride
		d := dst[p : p+n : p+n]
		for k := range d {
			d[k] = P(min(max(int(d[k])+a1, 0), maxv))
		}
	}
}

// FuzzITXSIMD compares the vector and scalar paths on fuzzer-chosen
// blocks: header byte (txSz, txType, bit depth), eob, a coefficient shift
// and coefficients at the first eob scan positions.
func FuzzITXSIMD(f *testing.F) {
	s := uint64(9)
	for i := 0; i < 32; i++ {
		b := make([]byte, 8+4*64)
		for j := range b {
			b[j] = byte(splitMix64(&s))
		}
		b[3] = byte(10 + i%20)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 5 || !useAVX2 {
			return
		}
		h := data[0]
		txSz := int(h & 3)
		txType := int(h>>2) & 3
		bd := [4]int{8, 10, 12, 8}[h>>4&3]
		eob := int(binary.LittleEndian.Uint16(data[1:3]))
		shift := uint(data[3] & 31)
		stride := 4<<txSz + int(data[4]&7)
		rest := data[5:]
		n := 4 << txSz
		eob = 1 + eob%(n*n)
		coef := make([]int32, n*n)
		scan := scanFor(txSz, txType)
		for i := 0; i < eob && len(rest) >= 4; i++ {
			coef[scan[i]] = int32(binary.LittleEndian.Uint32(rest)) >> shift
			rest = rest[4:]
		}
		maxv := 1<<bd - 1
		base := make([]uint16, stride*n)
		for i := range base {
			if len(rest) >= 2 {
				base[i] = binary.LittleEndian.Uint16(rest) & uint16(maxv)
				rest = rest[2:]
			} else {
				base[i] = uint16(i * 37 & maxv)
			}
		}
		addBoth(t, base, stride, coef, txSz, txType, eob, bd, "fuzz u16")
		if bd == 8 {
			b8 := make([]uint8, len(base))
			for i, v := range base {
				b8[i] = uint8(v)
			}
			addBoth(t, b8, stride, coef, txSz, txType, eob, bd, "fuzz u8")
		}
	})
}

// BenchmarkAddScalar is BenchmarkAdd with the vector paths disabled.
func BenchmarkAddScalar(b *testing.B) {
	old := useAVX2
	useAVX2 = false
	defer func() { useAVX2 = old }()
	BenchmarkAdd(b)
}

// TestSIMDColumns drives colsAddSIMD directly for every column transform
// and input count, with column inputs below colVLim (plain path), up to
// 2^25 (wide path) and beyond (must decline), against col1D + addRes.
func TestSIMDColumns(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	s := uint64(3)
	for colT := 0; colT < 8; colT++ {
		log2n := colT&3 + 2
		n := 1 << log2n
		if n < 8 || colT == 7 {
			continue
		}
		for kr := 0; kr <= log2n; kr++ {
			lim := int64(colVLim[colT*8+kr])
			if lim == 0 {
				t.Fatalf("colT %d kr %d: no bound", colT, kr)
			}
			for _, m := range []int64{lim / 64, lim, lim + 1, 4 * lim, validRange/2 - 1, validRange / 2, validRange} {
				for it := 0; it < 20; it++ {
					rows := 1 + int(splitMix64(&s)%uint64(1<<kr))
					tmp := make([]int32, n*n)
					for i := 0; i < rows*n; i++ {
						v := int64(splitMix64(&s)%uint64(2*m+1)) - m
						if it < 4 { // all at the extreme
							v = m
							if splitMix64(&s)&1 != 0 {
								v = -m
							}
						}
						tmp[i] = int32(v)
					}
					if m >= validRange/2 {
						tmp[0] = int32(m)
					}
					maxv := 255
					stride := n + 3
					base := randPixels[uint8](&s, stride*n, maxv)
					got, want := slices.Clone(base), slices.Clone(base)
					tg := slices.Clone(tmp)
					ok := colsAddSIMD(got, 0, stride, tg, n, colT, kr, rows, maxv)
					if m >= validRange/2 {
						if ok {
							t.Fatalf("colT %d kr %d m %d: accepted", colT, kr, m)
						}
						continue
					}
					if !ok {
						t.Fatalf("colT %d kr %d m %d: declined", colT, kr, m)
					}
					tw := slices.Clone(tmp)
					for i := 0; i < n; i++ {
						col1D(colT, kr, tw[i:], tw[i:])
					}
					withScalar(func() { addRes(want, 0, stride, tw, n, maxv) })
					if !slices.Equal(tg, tw) {
						t.Fatalf("colT %d kr %d m %d: column outputs differ", colT, kr, m)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("colT %d kr %d m %d: pixels differ", colT, kr, m)
					}
				}
			}
		}
	}
}

// TestSIMDRows drives rowsSIMD directly against pass2D's scalar row loop
// for every row transform and input count, with inputs below rowVLim
// (plain path), up to the fast-path limit (wide path) and at the limit
// (must report the fallback).
func TestSIMDRows(t *testing.T) {
	if !useAVX2 {
		t.Skip("no AVX2")
	}
	s := uint64(4)
	for rowT := 0; rowT < 8; rowT++ {
		log2n := rowT&3 + 2
		n := 1 << log2n
		if n < 8 || rowT == 7 {
			continue
		}
		lim := fastLimit[rowT]
		for ci := 0; ci <= log2n; ci++ {
			vl := int64(rowVLim[rowT*8+ci])
			for ri := 2; ri <= log2n; ri++ {
				for _, m := range []int64{vl / 32, vl, vl + 1, int64(lim) - 1, int64(lim)} {
					for it := 0; it < 12; it++ {
						c := make([]int32, n*n)
						for i := range c { // garbage outside the region too
							v := int64(splitMix64(&s)%uint64(2*m+1)) - m
							if it < 3 {
								v = m
								if splitMix64(&s)&1 != 0 {
									v = -m
								}
							}
							if it == 3 && i%5 != 0 {
								v = 0 // sparse rows, some all-zero
							}
							c[i] = int32(v)
						}
						if m >= int64(lim) {
							c[0] = int32(m)
						}
						got := make([]int32, n*n)
						last, done := rowsSIMD(c, got, n, rowT, ri, ci, lim)
						want := make([]int32, n*n)
						wlast, fail := -1, false
						for r := 0; r < 1<<ri; r++ {
							nz, mg := row1D(rowT, ci, c[r*n:], want[r*n:])
							if mg >= lim {
								fail = true
								break
							}
							if nz != 0 {
								wlast = r
							}
						}
						if done == 0 && last != -2 {
							t.Fatalf("rowT %d ci %d ri %d: declined", rowT, ci, ri)
						}
						if fail != (last == -2) {
							t.Fatalf("rowT %d ci %d ri %d m %d: fallback %v, want %v", rowT, ci, ri, m, last == -2, fail)
						}
						if fail {
							continue
						}
						if last != wlast || !slices.Equal(got, want) {
							t.Fatalf("rowT %d ci %d ri %d m %d: last %d want %d, outputs equal %v", rowT, ci, ri, m, last, wlast, slices.Equal(got, want))
						}
					}
				}
			}
		}
	}
}
