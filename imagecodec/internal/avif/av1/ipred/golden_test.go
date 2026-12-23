package ipred

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// The golden hashes in testdata/golden.txt were produced by a small C
// program linked against the intra prediction code of the dav1d reference
// decoder (src/ipred_tmpl.c and src/ipred_prepare_tmpl.c, built for 8 and 16
// bits per sample). That program and this test generate exactly the same
// pseudo-random cases (same generator, same draw order); each line holds an
// FNV-1a hash over all predicted blocks of one group:
//
//	pred <bitDepth> <kind> <angleDelta> <hash>
//	cfl  <bitDepth> <layout> <hash>
//
// kind 0..12 is the intra mode, 13..17 is filter intra with
// filter_intra_mode kind-13. Every group covers all transform sizes, all 16
// combinations of haveLeft/haveAbove/haveAboveRight/haveBelowLeft and, for
// directional modes, the edge filter off / on with filterType 0 / on with
// filterType 1, at random block positions relative to the frame edge (so the
// maxX/maxY clamping is exercised) and with uniform, black/white and smooth
// neighbour samples. cfl groups cover 4:2:0 (layout 0), 4:2:2 (1) and 4:4:4
// (2) with random luma padding and alpha in -16..16.
//
// Setting IPRED_CASES to the per-case hash file of the generator makes the
// test report the first mismatching individual cases.

const (
	gStride = 256
	gRows   = 256
)

var gTxW = [19]int{4, 8, 16, 32, 64, 4, 8, 8, 16, 16, 32, 32, 64, 4, 16, 8, 32, 16, 64}
var gTxH = [19]int{4, 8, 16, 32, 64, 8, 4, 16, 8, 32, 16, 64, 32, 16, 4, 32, 8, 64, 16}

type splitmix struct{ s uint64 }

func (r *splitmix) next() uint64 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func (r *splitmix) n(n int) int { return int(r.next() % uint64(n)) }

const fnvOffset = 0xcbf29ce484222325

func fnvBlock(h uint64, p []uint16, pos, stride, w, hh int) uint64 {
	for i := 0; i < hh; i++ {
		for _, v := range p[pos+i*stride : pos+i*stride+w] {
			h ^= uint64(v & 0xff)
			h *= 0x100000001b3
			h ^= uint64(v >> 8)
			h *= 0x100000001b3
		}
	}
	return h
}

func (r *splitmix) sample(dist, base, maxV int) uint16 {
	switch dist {
	case 0:
		return uint16(r.n(maxV + 1))
	case 1:
		if r.next()&1 != 0 {
			return uint16(maxV)
		}
		return 0
	default:
		return uint16(min(max(base+r.n(17)-8, 0), maxV))
	}
}

func (r *splitmix) fillNeigh(pl []uint16, x, y, w, h, maxV int) {
	dist, base := r.n(3), r.n(maxV+1)
	for xx := x - 1; xx < x+2*w; xx++ {
		pl[(y-1)*gStride+xx] = r.sample(dist, base, maxV)
	}
	for yy := y; yy < y+2*h; yy++ {
		pl[yy*gStride+x-1] = r.sample(dist, base, maxV)
	}
}

func loadCases(t *testing.T) map[string]string {
	path := os.Getenv("IPRED_CASES")
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("IPRED_CASES: %v", err)
	}
	defer f.Close()
	m := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		i := strings.LastIndexByte(line, ' ')
		m[line[:i]] = line[i+1:]
	}
	return m
}

// goldenPred regenerates one "pred" group and returns its hash.
func goldenPred(bd, kind, delta int, check func(key string, h uint64)) uint64 {
	var p Predictor
	plane := make([]uint16, gStride*gRows)
	maxV := 1<<bd - 1
	dir := kind >= 1 && kind <= 8
	filt := kind >= 13
	r := splitmix{0x9E3779B97F4A7C15 * uint64(bd*1000+kind*10+delta+3+1)}
	gh := uint64(fnvOffset)
	efModes := 1
	if dir {
		efModes = 3
	}
	for tx := 0; tx < 19; tx++ {
		w, h := gTxW[tx], gTxH[tx]
		if filt && (w > 32 || h > 32) {
			continue
		}
		for avail := 0; avail < 16; avail++ {
			for efm := 0; efm < efModes; efm++ {
				x4, y4 := 1+r.n(16), 1+r.n(16)
				w4 := x4 + 1 + r.n(2*(w/4)+2)
				h4 := y4 + 1 + r.n(2*(h/4)+2)
				x, y := x4*4, y4*4
				r.fillNeigh(plane, x, y, w, h, maxV)
				prm := Params{
					X: x, Y: y,
					HaveLeft: avail&1 != 0, HaveAbove: avail&2 != 0,
					HaveAboveRight: avail&4 != 0, HaveBelowLeft: avail&8 != 0,
					Mode: kind, Log2W: Tx_Width_Log2[tx], Log2H: Tx_Height_Log2[tx],
					MaxX: 4*w4 - 1, MaxY: 4*h4 - 1, BitDepth: bd,
					AngleDelta: delta, EnableIntraEdgeFilter: efm > 0, FilterType: efm / 2,
				}
				if filt {
					prm.Mode = DC_PRED
					prm.UseFilterIntra = true
					prm.FilterIntraMode = kind - 13
				}
				p.Predict(plane, gStride, &prm)
				pos := y*gStride + x
				gh = fnvBlock(gh, plane, pos, gStride, w, h)
				if check != nil {
					check(fmt.Sprintf("%d %d %d %d %d %d", bd, kind, delta, tx, avail, efm),
						fnvBlock(fnvOffset, plane, pos, gStride, w, h))
				}
			}
		}
	}
	return gh
}

// goldenCfL regenerates one "cfl" group and returns its hash.
func goldenCfL(bd, lay int, check func(key string, h uint64)) uint64 {
	var p Predictor
	plane := make([]uint16, gStride*gRows)
	const lStride = 2 * gStride
	luma := make([]uint16, lStride*2*gRows)
	maxV := 1<<bd - 1
	subX, subY := [3]int{1, 1, 0}[lay], [3]int{1, 0, 0}[lay]
	r := splitmix{0x9E3779B97F4A7C15 * uint64(bd*1000+500+lay+1)}
	gh := uint64(fnvOffset)
	for tx := 0; tx < 19; tx++ {
		w, h := gTxW[tx], gTxH[tx]
		if w > 32 || h > 32 {
			continue
		}
		for avail := 0; avail < 4; avail++ {
			for rep := 0; rep < 6; rep++ {
				x4, y4 := 1+r.n(16), 1+r.n(16)
				w4 := x4 + 1 + r.n(2*(w/4)+2)
				h4 := y4 + 1 + r.n(2*(h/4)+2)
				x, y := x4*4, y4*4
				wpad, hpad := r.n(w/4), r.n(h/4)
				alpha := r.n(33) - 16
				r.fillNeigh(plane, x, y, w, h, maxV)
				dist, base := r.n(3), r.n(maxV+1)
				lx, ly := x<<subX, y<<subY
				for i := 0; i < h<<subY; i++ {
					for j := 0; j < w<<subX; j++ {
						luma[(ly+i)*lStride+lx+j] = r.sample(dist, base, maxV)
					}
				}
				prm := Params{
					Plane: 1, X: x, Y: y, HaveLeft: avail&1 != 0, HaveAbove: avail&2 != 0,
					Mode: DC_PRED, Log2W: Tx_Width_Log2[tx], Log2H: Tx_Height_Log2[tx],
					MaxX: 4*w4 - 1, MaxY: 4*h4 - 1, BitDepth: bd,
				}
				p.Predict(plane, gStride, &prm)
				maxLumaW := lx + (w-4*wpad)<<subX
				maxLumaH := ly + (h-4*hpad)<<subY
				PredictCfL(plane, gStride, luma, lStride, x, y, tx, subX, subY, maxLumaW, maxLumaH, alpha, bd)
				pos := y*gStride + x
				gh = fnvBlock(gh, plane, pos, gStride, w, h)
				if check != nil {
					check(fmt.Sprintf("cfl %d %d %d %d %d", bd, lay, tx, avail, rep),
						fnvBlock(fnvOffset, plane, pos, gStride, w, h))
				}
			}
		}
	}
	return gh
}

func TestGoldenDav1d(t *testing.T) {
	f, err := os.Open("testdata/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cases := loadCases(t)
	bad := 0
	var check func(string, uint64)
	if cases != nil {
		check = func(key string, h uint64) {
			want, ok := cases[key]
			if got := fmt.Sprintf("%016x", h); ok && got != want && bad < 20 {
				bad++
				t.Errorf("case %s: got %s want %s", key, got, want)
			}
		}
	}
	sc := bufio.NewScanner(f)
	groups := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		var got uint64
		var want string
		var a, b, c int
		switch {
		case strings.HasPrefix(line, "pred "):
			if _, err := fmt.Sscanf(line, "pred %d %d %d %s", &a, &b, &c, &want); err != nil {
				t.Fatalf("bad line %q: %v", line, err)
			}
			if testing.Short() && b != 0 && b != 3 && b != 13 {
				continue
			}
			got = goldenPred(a, b, c, check)
		case strings.HasPrefix(line, "cfl "):
			if _, err := fmt.Sscanf(line, "cfl %d %d %s", &a, &b, &want); err != nil {
				t.Fatalf("bad line %q: %v", line, err)
			}
			got = goldenCfL(a, b, check)
		default:
			t.Fatalf("bad line %q", line)
		}
		groups++
		if g := fmt.Sprintf("%016x", got); g != want {
			t.Errorf("%s: got %s", line, g)
		}
	}
	if groups == 0 {
		t.Fatal("no golden groups")
	}
}
