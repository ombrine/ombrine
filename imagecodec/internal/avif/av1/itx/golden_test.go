package itx

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// splitMix64 is the pseudo-random generator shared with the C program that
// produced testdata/dav1d_golden.txt.
func splitMix64(s *uint64) uint64 {
	*s += 0x9E3779B97F4A7C15
	z := *s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// genCase regenerates the inputs of one golden case: the Dequant values
// dq[i*tw+j], the destination block (w x h, stride w) and whether only the
// DC coefficient can be non-zero. txType 16 means a lossless WHT block.
func genCase(txSz, txType, bd, v int) (dq []int32, dst []uint16, dcOnly bool) {
	s := uint64(txSz)<<24 | uint64(txType)<<16 | uint64(bd)<<8 | uint64(v)
	w, h := 1<<Tx_Width_Log2[txSz], 1<<Tx_Height_Log2[txSz]
	tw, th := min(32, w), min(32, h)
	maxv := uint64(1)<<bd - 1
	dst = make([]uint16, w*h)
	for i := range dst {
		dst[i] = uint16(splitMix64(&s) % (maxv + 1))
	}
	dq = make([]int32, tw*th)
	mode := v % 4
	lossless := txType == 16
	for i := 0; i < th; i++ {
		for j := 0; j < tw; j++ {
			r := splitMix64(&s)
			var m int64
			if lossless {
				if r&1 == 0 {
					m = 1 << (bd - 1 + mode)
				}
			} else {
				switch mode {
				case 0:
					if i == 0 && j == 0 {
						m = 1 << (bd + 4)
					}
				case 1:
					if i+j < 4 && r&1 != 0 {
						m = 1 << (bd + 3)
					}
				case 2:
					if r&1 != 0 {
						m = 1 << (bd - 2)
					}
				default:
					if r&3 != 0 {
						m = (1 << (bd + 4)) >> min(i+j, 12)
					}
				}
			}
			r >>= 2
			if m == 0 {
				continue
			}
			mag := int64((r >> 1) % uint64(m+1))
			if r&1 != 0 {
				mag = -mag
			}
			dq[i*tw+j] = int32(mag)
		}
	}
	return dq, dst, !lossless && mode == 0
}

func fnv1a(p []uint16) uint64 {
	h := uint64(14695981039346656037)
	for _, v := range p {
		h ^= uint64(v & 0xff)
		h *= 1099511628211
		h ^= uint64(v >> 8)
		h *= 1099511628211
	}
	return h
}

// dqDenom returns the dequantisation divisor of spec section 7.12.3.
func dqDenom(txSz int) int32 {
	switch txSz {
	case TX_32X32, TX_16X32, TX_32X16, TX_16X64, TX_64X16:
		return 2
	case TX_64X64, TX_32X64, TX_64X32:
		return 4
	}
	return 1
}

// quantFor turns Dequant values into Quant values that dequantise back to
// them with dcQ = acQ = 1 and no quantizer matrix.
func quantFor(dq []int32, txSz int) []int32 {
	q := make([]int32, len(dq))
	d := dqDenom(txSz)
	for i, v := range dq {
		q[i] = v * d
	}
	return q
}

// TestGoldenDav1d compares Reconstruct with hashes of dav1d's C inverse
// transforms for every transform size and type dav1d implements, at bit
// depths 8, 10 and 12.
func TestGoldenDav1d(t *testing.T) {
	f, err := os.Open("testdata/dav1d_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var s Scratch
	sc := bufio.NewScanner(f)
	cases, fails := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		var txSz, txType, bd, v int
		var want uint64
		if _, err := fmt.Sscanf(line, "%d %d %d %d %x", &txSz, &txType, &bd, &v, &want); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		dq, dst, dcOnly := genCase(txSz, txType, bd, v)
		quant := quantFor(dq, txSz)
		eob := len(quant)
		if dcOnly {
			eob = 1
		}
		lossless := txType == 16
		tt := txType
		if lossless {
			tt = DCT_DCT
		}
		w := 1 << Tx_Width_Log2[txSz]
		s.Reconstruct(dst, w, quant, txSz, tt, 1, 1, nil, lossless, bd, eob)
		cases++
		if got := fnv1a(dst); got != want {
			fails++
			if fails <= 20 {
				t.Errorf("txSz %d txType %d bitDepth %d variant %d: hash %016x, dav1d %016x", txSz, txType, bd, v, got, want)
			}
		}
		for i, q := range quant {
			if q != 0 {
				t.Fatalf("txSz %d txType %d: quant[%d] not cleared", txSz, txType, i)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if cases < 2000 {
		t.Fatalf("only %d golden cases", cases)
	}
	if fails > 0 {
		t.Errorf("%d of %d golden cases differ", fails, cases)
	}
}
