package mc

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The hashes in testdata/golden.txt were produced by a small C program
// linked against libvpx 1.15.2 (configured --enable-vp9-highbitdepth,
// generic C code). For each case it sets up a real struct scale_factors
// with vp9_setup_scale_factors_for_frame (reference and frame sizes drawn
// at random inside VP9's valid 2:1 .. 1:16 range, or equal sizes for the
// unscaled classes) and calls sf->predict / sf->highbd_predict
// [subpel_x != 0][subpel_y != 0][avg] exactly like the decoder's
// inter_predictor(), i.e. vpx_convolve_copy/avg, vpx_convolve8(_avg)
// (_horiz/_vert), vpx_scaled_* and vpx_highbd_convolve8*. That program and
// this test draw exactly the same pseudo-random cases (splitmix64, same
// draw order). Each line is one group of 48 cases:
//
//	mc <kind> <filter> <class> <hash>
//
// kind 0 = 8-bit, 1/2/3 = 16-bit samples with bit depth 8/10/12; class 0 =
// unscaled, 1 = unscaled avg, 2 = scaled, 3 = scaled avg; the hash is
// FNV-1a over the low and high byte of every output sample. Block sizes
// are 2..64 powers of two or random 1..64, phases random (zero with
// probability 1/4 per axis, so every copy / h-only / v-only / 2-D path is
// hit), content uniform, black/white or smooth.
//
// Setting VP9_MC_CASES to the generator's per-case output ("mcase kind
// filter class index hash" lines) makes the test report the first
// mismatching case.

type splitmix struct{ s uint64 }

func (r *splitmix) next() uint64 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func (r *splitmix) n(k int) int { return int(r.next() % uint64(k)) }

const fnvOffset = 0xcbf29ce484222325

func fnv(h uint64, v int) uint64 {
	h ^= uint64(v & 0xff)
	h *= 0x100000001b3
	h ^= uint64((v >> 8) & 0xff)
	h *= 0x100000001b3
	return h
}

func (r *splitmix) fill(p []uint16, maxV int) {
	dist := r.n(3)
	base := r.n(maxV + 1)
	for i := range p {
		switch dist {
		case 0:
			p[i] = uint16(r.n(maxV + 1))
		case 1:
			if r.next()&1 != 0 {
				p[i] = uint16(maxV)
			} else {
				p[i] = 0
			}
		default:
			base = min(max(base+r.n(17)-8, 0), maxV)
			p[i] = uint16(base)
		}
	}
}

const (
	gMS = 352
	gMR = 200
	gDS = 80
)

var gSizes = [6]int{2, 4, 8, 16, 32, 64}

// scaleStep is libvpx's x_step_q4: scaled_x(16) with the 14-bit fixed
// point factor of get_fixed_point_scale_factor.
func scaleStep(other, this int) int {
	return int(int64(16) * int64((other<<14)/this) >> 14)
}

func goldenMCGroup(kind, filter, cls, count int, perCase func(i int, h uint64)) uint64 {
	bd := 8
	if kind > 1 {
		bd = 6 + 2*kind
	}
	maxV := 1<<bd - 1
	avg := cls&1 != 0
	r := &splitmix{s: uint64(0x2000 + kind*100 + filter*10 + cls)}
	h := uint64(fnvOffset)
	src := make([]uint16, gMS*gMR)
	dst := make([]uint16, gDS*70)
	src8 := make([]uint8, gMS*gMR)
	dst8 := make([]uint8, gDS*70)
	for c := 0; c < count; c++ {
		w := 0
		if r.n(4) == 0 {
			w = 1 + r.n(64)
		} else {
			w = gSizes[r.n(6)]
		}
		hh := 0
		if r.n(4) == 0 {
			hh = 1 + r.n(64)
		} else {
			hh = gSizes[r.n(6)]
		}
		subx, suby := r.n(16), r.n(16)
		if r.n(4) == 0 {
			subx = 0
		}
		if r.n(4) == 0 {
			suby = 0
		}
		thisW, thisH, otherW, otherH := 16, 16, 16, 16
		if cls >= 2 {
			thisW, thisH = 8+r.n(300), 8+r.n(300)
			loW, loH := (thisW+15)/16, (thisH+15)/16
			otherW = loW + r.n(2*thisW-loW+1)
			otherH = loH + r.n(2*thisH-loH+1)
			if r.n(4) == 0 {
				otherW = 2 * thisW
			}
			if r.n(4) == 0 {
				otherH = 2 * thisH
			}
		}
		xs, ys := scaleStep(otherW, thisW), scaleStep(otherH, thisH)
		sx, sy := r.n(8), r.n(8)
		so := (8+sy)*gMS + 8 + sx
		r.fill(src, maxV)
		r.fill(dst, maxV)
		const dofs = gDS + 3
		hc := uint64(fnvOffset)
		if kind > 0 {
			if xs == 16 && ys == 16 {
				Predict(dst, dofs, gDS, src, so, gMS, w, hh, subx, suby, filter, avg, bd)
			} else {
				PredictScaled(dst, dofs, gDS, src, so, gMS, w, hh, subx, xs, suby, ys, filter, avg, bd)
			}
			for i := 0; i < hh; i++ {
				for _, v := range dst[dofs+i*gDS : dofs+i*gDS+w] {
					h, hc = fnv(h, int(v)), fnv(hc, int(v))
				}
			}
		} else {
			for i, v := range src {
				src8[i] = uint8(v)
			}
			for i, v := range dst {
				dst8[i] = uint8(v)
			}
			if xs == 16 && ys == 16 {
				Predict(dst8, dofs, gDS, src8, so, gMS, w, hh, subx, suby, filter, avg, bd)
			} else {
				PredictScaled(dst8, dofs, gDS, src8, so, gMS, w, hh, subx, xs, suby, ys, filter, avg, bd)
			}
			for i := 0; i < hh; i++ {
				for _, v := range dst8[dofs+i*gDS : dofs+i*gDS+w] {
					h, hc = fnv(h, int(v)), fnv(hc, int(v))
				}
			}
		}
		if perCase != nil {
			perCase(c, hc)
		}
	}
	return h
}

func TestGoldenLibvpx(t *testing.T) {
	f, err := os.Open("testdata/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var cases map[string]string
	if p := os.Getenv("VP9_MC_CASES"); p != "" {
		cases = readCases(t, p, "mcase")
	}
	sc := bufio.NewScanner(f)
	groups := 0
	for sc.Scan() {
		var kind, filter, cls int
		var want string
		if _, err := fmt.Sscanf(sc.Text(), "mc %d %d %d %s", &kind, &filter, &cls, &want); err != nil {
			t.Fatalf("bad golden line %q: %v", sc.Text(), err)
		}
		reported := false
		got := goldenMCGroup(kind, filter, cls, 48, func(i int, hc uint64) {
			if cases == nil || reported {
				return
			}
			k := fmt.Sprintf("%d %d %d %d", kind, filter, cls, i)
			if w := cases[k]; w != "" && w != fmt.Sprintf("%016x", hc) {
				t.Errorf("first mismatching case: kind %d filter %d class %d index %d", kind, filter, cls, i)
				reported = true
			}
		})
		if g := fmt.Sprintf("%016x", got); g != want {
			t.Errorf("mc kind %d filter %d class %d: hash %s, libvpx %s", kind, filter, cls, g, want)
		}
		groups++
	}
	if groups != 64 {
		t.Fatalf("read %d groups, want 64", groups)
	}
}

func readCases(t *testing.T, path, prefix string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) == 6 && f[0] == prefix {
			m[strings.Join(f[1:5], " ")] = f[5]
		}
	}
	return m
}
