package mc

import (
	"math/rand/v2"
	"testing"

	"browser/imagecodec/internal/avif/av1/spec"
)

// TestKernelsExtremes checks the packed two-lane kernels against a plain
// per-sample computation with extreme samples, intermediate values and
// rounding (the lane extraction must be exact whenever each lane's sum fits
// in int32).
func TestKernelsExtremes(t *testing.T) {
	rng := rand.New(rand.NewPCG(21, 22))
	for it := 0; it < 20000; it++ {
		n := []int{2, 4, 6, 8}[rng.IntN(4)]
		w := 1 + rng.IntN(70)
		f := make([]int, n)
		for i := range f {
			f[i] = rng.IntN(257) - 128
		}
		maxV := []int{255, 1023, 4095, 65535}[rng.IntN(4)]
		src := make([]uint16, w+n-1)
		for i := range src {
			switch rng.IntN(3) {
			case 0:
				src[i] = uint16(maxV)
			case 1:
				src[i] = 0
			default:
				src[i] = uint16(rng.IntN(maxV + 1))
			}
		}
		sh := uint(rng.IntN(12))
		off := rnd(sh)
		pmax := maxV
		scalar := func(i int) int {
			v := off
			for k := 0; k < n; k++ {
				v += f[k] * int(src[i+k])
			}
			return v >> sh
		}
		dI := make([]int32, w)
		dP := make([]uint16, w)
		dQ := make([]int64, (w+1)/2)
		hI(n, dI, w, src, 0, 1, w, f, off, sh)
		hP(n, dP, w, src, 0, 1, w, f, off, sh, pmax)
		hQ(n, dQ, len(dQ), src, 0, 1, w, f, off, sh)
		for i := 0; i < w; i++ {
			want := scalar(i)
			if int(dI[i]) != want || int(dP[i]) != min(max(want, 0), pmax) {
				t.Fatalf("h n=%d w=%d i=%d: %d/%d want %d", n, w, i, dI[i], dP[i], want)
			}
			q := dQ[i>>1]
			lo := int64(int32(q))
			lane := lo
			if i&1 == 1 {
				lane = (q - lo) >> 32
			}
			if int(lane) != want {
				t.Fatalf("hQ n=%d w=%d i=%d: %d want %d", n, w, i, lane, want)
			}
		}
		// Vertical from packed rows.
		nw := (w + 1) / 2
		packed := make([]int64, n*nw)
		vals := make([][]int, n)
		for r := 0; r < n; r++ {
			vals[r] = make([]int, w)
			for c := 0; c < w; c++ {
				vals[r][c] = rng.IntN(1<<21) - 1<<19 // intermediate range for 12-bit, round0 = 0
			}
			for c := 0; c < w; c += 2 {
				v := int64(vals[r][c])
				if c+1 < w {
					v += int64(vals[r][c+1]) << 32
				}
				packed[r*nw+c/2] = v
			}
		}
		vQI(n, dI, w, packed, 0, nw, 1, w, f, off, sh)
		vQP(n, dP, w, packed, 0, nw, 1, w, f, off, sh, pmax)
		for c := 0; c < w; c++ {
			v := off
			for k := 0; k < n; k++ {
				v += f[k] * vals[k][c]
			}
			if int(dI[c]) != v>>sh || int(dP[c]) != min(max(v>>sh, 0), pmax) {
				t.Fatalf("vQ n=%d w=%d c=%d: %d want %d", n, w, c, dI[c], v>>sh)
			}
		}
	}
}

// TestKernels8Bit checks the four-lane 8-bit horizontal kernels against a
// plain computation for every AV1 filter phase, extreme 8-bit samples and
// every shift they accept (others fall back to the generic kernels).
func TestKernels8Bit(t *testing.T) {
	rng := rand.New(rand.NewPCG(23, 24))
	for it := 0; it < 20000; it++ {
		ft := rng.IntN(len(spec.Subpel_Filters))
		lo, n := filterLo[ft], filterN[ft]
		f := spec.Subpel_Filters[ft][rng.IntN(16)][lo : lo+n]
		w := 1 + rng.IntN(stripW)
		if rng.IntN(4) != 0 {
			w &^= 3
			w = max(w, 4)
		}
		src := make([]uint16, w+n-1)
		for i := range src {
			switch rng.IntN(3) {
			case 0:
				src[i] = 255
			case 1:
				src[i] = 0
			default:
				src[i] = uint16(rng.IntN(256))
			}
		}
		sh := uint(rng.IntN(16))
		off := rnd(sh)
		scalar := func(i int) int {
			v := off
			for k := 0; k < n; k++ {
				v += f[k] * int(src[i+k])
			}
			return v >> sh
		}
		dI := make([]int32, w)
		dP := make([]uint16, w)
		dQ := make([]int64, (w+1)/2)
		hIb(n, dI, w, src, 0, 1, w, f, off, sh)
		hPb(n, dP, w, src, 0, 1, w, f, off, sh, 255)
		hQb(n, dQ, len(dQ), src, 0, 1, w, f, off, sh)
		for i := 0; i < w; i++ {
			want := scalar(i)
			q := dQ[i>>1]
			lane := int64(int32(q))
			if i&1 == 1 {
				lane = (q - lane) >> 32
			}
			if int(dI[i]) != want || int(dP[i]) != min(max(want, 0), 255) || int(lane) != want {
				t.Fatalf("ft=%d n=%d w=%d sh=%d i=%d: %d/%d/%d want %d", ft, n, w, sh, i, dI[i], dP[i], lane, want)
			}
		}
	}
}
