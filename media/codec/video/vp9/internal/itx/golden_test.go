package itx

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestGoldenLibvpx compares Add/AddWHT with hashes of libvpx 1.15.2's C
// reconstruction (a generic-gnu build with --enable-vp9-highbitdepth,
// calling the decoder's dispatch functions vp9_highbd_iht{4x4,8x8,16x16}_add,
// vp9_highbd_idct32x32_add and vp9_highbd_iwht4x4_add, which pick the
// eob-reduced vpx_highbd_* variants exactly as the decoder does).
//
// Each line of testdata/libvpx_golden.txt covers one (txSz, txType, bd,
// mode) group: txType 4 is the lossless WHT. For variant v = 0..count-1 the
// inputs come from a splitMix64 state seeded with
// txSz<<24 | txType<<20 | bd<<12 | mode<<8 | v: first genCoefs (with the
// block's scan, coefficients only at scan positions < eob), then the n*n
// destination samples, each splitMix64() % (1<<bd). The hash is FNV-1a
// (64-bit, each sample as low byte then high byte) chained over the
// reconstructed blocks of all variants. For bd 8 the last column counts the
// variants for which libvpx's 8-bit functions (vp9_iht*_add on uint8, int16
// intermediates) give the same result as the high-bitdepth ones; they differ
// only for coefficient magnitudes no valid stream produces (modes 3 and 4).
// Add follows the high-bitdepth functions at every depth.
func TestGoldenLibvpx(t *testing.T) {
	f, err := os.Open("testdata/libvpx_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	groups, fails := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		var txSz, txType, bd, mode, count int
		var want uint64
		if _, err := fmt.Sscanf(line, "%d %d %d %d %d %x", &txSz, &txType, &bd, &mode, &count, &want); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		lossless := txType == 4
		h := uint64(fnvInit)
		for v := 0; v < count; v++ {
			s := uint64(txSz)<<24 | uint64(txType)<<20 | uint64(bd)<<12 | uint64(mode)<<8 | uint64(v)
			var coef []int32
			var eob int
			if lossless {
				coef, eob = genCoefs(&s, 0, 0, bd, mode)
			} else {
				coef, eob = genCoefs(&s, txSz, txType, bd, mode)
			}
			n := 4 << txSz
			base := genDst(&s, n*n, bd)
			got := runFast[uint16](t, base, coef, txSz, txType%4, eob, bd, lossless)
			if bd == 8 {
				got8 := runFast[uint8](t, base, coef, txSz, txType%4, eob, bd, lossless)
				if !slices.Equal(got8, got) {
					t.Errorf("txSz %d txType %d mode %d variant %d: uint8 and uint16 results differ", txSz, txType, mode, v)
				}
			}
			h = fnvChain(h, got)
		}
		groups++
		if h != want {
			fails++
			t.Errorf("txSz %d txType %d bd %d mode %d: hash %016x, libvpx %016x", txSz, txType, bd, mode, h, want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if groups != 255 {
		t.Fatalf("%d golden groups, want 255", groups)
	}
	if fails > 0 {
		t.Errorf("%d of %d golden groups differ", fails, groups)
	}
}

const fnvInit = 14695981039346656037

func fnvChain(h uint64, p []int) uint64 {
	for _, v := range p {
		h ^= uint64(v & 0xff)
		h *= 1099511628211
		h ^= uint64(v>>8) & 0xff
		h *= 1099511628211
	}
	return h
}
