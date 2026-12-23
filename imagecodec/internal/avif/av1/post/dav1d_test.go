package post

// Checks the single filter applications against dav1d's C reference
// kernels: an offline harness compiled dav1d's loopfilter, cdef,
// looprestoration and resize C templates, drove them with the pseudo-random
// inputs generated below (same generator, same order of draws) and recorded
// hashes of the outputs in dav1d_golden_test.go.

import (
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

type splitmix struct{ s uint64 }

func (r *splitmix) next() uint64 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func (r *splitmix) rnd(n int) int { return int(r.next() % uint64(n)) }

const (
	fnv0 = 1469598103934665603
	fnvP = 1099511628211
)

func hadd(h uint64, v int) uint64 {
	h ^= uint64(v & 0xff)
	h *= fnvP
	h ^= uint64((v >> 8) & 0xff)
	h *= fnvP
	return h
}

// chunker folds per-case hashes into the per-chunk hashes of the golden
// table.
type chunker struct {
	h      uint64
	n      int
	chunks []uint64
}

func newChunker() *chunker { return &chunker{h: fnv0} }

func (c *chunker) add(h uint64) {
	for i := 0; i < 8; i++ {
		c.h ^= (h >> (8 * i)) & 0xff
		c.h *= fnvP
	}
	c.n++
	if c.n == 50 {
		c.chunks = append(c.chunks, c.h)
		c.h, c.n = fnv0, 0
	}
}

func (c *chunker) done() []uint64 {
	if c.n > 0 {
		c.chunks = append(c.chunks, c.h)
	}
	return c.chunks
}

func checkGolden(t *testing.T, name string, got []uint64) {
	t.Helper()
	want := dav1dGolden[name]
	if len(got) != len(want) {
		t.Fatalf("%s: %d chunks, golden has %d", name, len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s: chunk %d (cases %d..%d) differs from dav1d", name, i, i*50, i*50+49)
		}
	}
}

var testBitDepths = [3]int{8, 10, 12}

func (r *splitmix) sample(base, x, y, gx, gy, amp, bd int) int {
	v := base + ((x*gx + y*gy) << uint(bd-8)) + r.rnd(2*amp+1) - amp
	return clip3(0, (1<<bd)-1, v)
}

func TestDav1dLoopFilterEdges(t *testing.T) {
	r := &splitmix{1}
	wds := [4]int{4, 6, 8, 16}
	amps := [3]int{1, 4, 32}
	ch := newChunker()
	for c := 0; c < 3000; c++ {
		bd := testBitDepths[r.rnd(3)]
		wd := wds[r.rnd(4)]
		vert := r.rnd(2) == 1
		lvl := 1 + r.rnd(63)
		sharp := r.rnd(8)
		amp := amps[r.rnd(3)]
		base := r.rnd(1 << bd)
		step := (r.rnd(9) - 4) << uint(bd-8)
		var buf [256]uint16
		for y := 0; y < 16; y++ {
			for x := 0; x < 16; x++ {
				q := y >= 8
				if vert {
					q = x >= 8
				}
				v := base + ((r.rnd(2*amp+1) - amp) << uint(bd-8))
				if q {
					v += step
				}
				buf[y*16+x] = uint16(clip3(0, (1<<bd)-1, v))
			}
		}
		f := &Frame{BitDepth: bd, LoopFilterSharpness: sharp}
		var lf loopFilter
		lf.init(f)
		lim := &lf.limits[lvl]
		pos, along, st := 8*16+6, 1, 16
		if vert {
			pos, along, st = 6*16+8, 16, 1
		}
		for i := 0; i < 4; i++ {
			switch wd {
			case 4:
				lf.filter4(buf[:], pos+i*along, st, lim)
			case 6:
				lf.filter6(buf[:], pos+i*along, st, lim)
			case 8:
				lf.filter8(buf[:], pos+i*along, st, lim)
			default:
				lf.filter16(buf[:], pos+i*along, st, lim)
			}
		}
		h := uint64(fnv0)
		for _, v := range buf {
			h = hadd(h, int(v))
		}
		ch.add(h)
	}
	checkGolden(t, "lf", ch.done())
}

func TestDav1dCdefBlocks(t *testing.T) {
	r := &splitmix{2}
	secs := [4]int{0, 1, 2, 4}
	amps := [3]int{2, 8, 64}
	ch := newChunker()
	var c cdef
	for n := 0; n < 3000; n++ {
		bd := testBitDepths[r.rnd(3)]
		bd8 := bd - 8
		shape := r.rnd(3)
		w, h := 4, 8
		if shape == 0 {
			w = 8
		}
		if shape == 2 {
			h = 4
		}
		chroma := true
		if shape == 0 {
			chroma = r.rnd(2) == 1
		}
		pri := r.rnd(16) << uint(bd8)
		sec := secs[r.rnd(4)] << uint(bd8)
		if !chroma {
			adj := 4 + r.rnd(13)
			pri = (pri*adj + 8) >> 4
		}
		if pri == 0 && sec == 0 {
			sec = 1 << uint(bd8)
		}
		damping := 3 + r.rnd(4) + bd8
		if chroma {
			damping--
		}
		dir := r.rnd(8)
		edges := r.rnd(16)
		amp := amps[r.rnd(3)] << uint(bd8)
		base := r.rnd(1 << bd)
		gx, gy := r.rnd(9)-4, r.rnd(9)-4
		rw, rh := w+4, h+4
		band := make([]int16, rw*rh)
		dst := make([]uint16, w*h)
		for y := 0; y < rh; y++ {
			for x := 0; x < rw; x++ {
				v := r.sample(base, x, y, gx, gy, amp, bd)
				unavail := (y < 2 && edges&4 == 0) || (y >= h+2 && edges&8 == 0) ||
					(x < 2 && edges&1 == 0) || (x >= w+2 && edges&2 == 0)
				if unavail {
					band[y*rw+x] = cdefUnavail
				} else {
					band[y*rw+x] = int16(v)
				}
				if y >= 2 && y < h+2 && x >= 2 && x < w+2 {
					dst[(y-2)*w+x-2] = uint16(v)
				}
			}
		}
		c.lutR = (1 << bd) - 1
		c.luts = nil
		c.lastLut = [2]*cdefLut{}
		c.filterBlock(dst, w, band, 2*rw+2, rw, w, h, pri, sec, damping, bd8, dir, edges != 15)
		hh := uint64(fnv0)
		for _, v := range dst {
			hh = hadd(hh, int(v))
		}
		ch.add(hh)
	}
	checkGolden(t, "cdef", ch.done())
}

func TestDav1dCdefDirection(t *testing.T) {
	r := &splitmix{3}
	amps := [3]int{2, 16, 128}
	ch := newChunker()
	for n := 0; n < 1000; n++ {
		bd := testBitDepths[r.rnd(3)]
		amp := amps[r.rnd(3)] << uint(bd-8)
		base := r.rnd(1 << bd)
		gx, gy := r.rnd(17)-8, r.rnd(17)-8
		var reg [64]uint16
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				reg[y*8+x] = uint16(r.sample(base, x, y, gx, gy, amp, bd))
			}
		}
		dir, vr := cdefDirection(reg[:], 8, bd)
		h := uint64(fnv0)
		h = hadd(h, dir)
		h = hadd(h, vr&0xffff)
		h = hadd(h, vr>>16)
		ch.add(h)
	}
	checkGolden(t, "cdefdir", ch.done())
}

func testLr(t *testing.T, sgr bool) {
	seed, name := uint64(4), "wiener"
	if sgr {
		seed, name = 5, "sgr"
	}
	r := &splitmix{seed}
	amps := [3]int{2, 8, 64}
	wmin, wmax := Wiener_Taps_Min, Wiener_Taps_Max
	ch := newChunker()
	for n := 0; n < 600; n++ {
		bd := testBitDepths[r.rnd(3)]
		chroma := r.rnd(2) == 1
		w := 1 + r.rnd(100)
		h := 1 + r.rnd(64)
		edges := r.rnd(16)
		if edges&8 != 0 && h < 8 {
			h = 8 // dav1d's kernels only see LR_HAVE_BOTTOM on full-height stripes
		}
		if edges&8 != 0 {
			h += h & 1 // such stripes are 64 or 56 rows high (subsampled: 32, 28)
		}
		var u LrUnit
		if !sgr {
			u.Type = RESTORE_WIENER
			for p := 0; p < 2; p++ {
				for k := 0; k < 3; k++ {
					u.Wiener[p][k] = int8(wmin[k] + r.rnd(wmax[k]-wmin[k]+1))
				}
			}
			if chroma {
				u.Wiener[0][0], u.Wiener[1][0] = 0, 0
			}
		} else {
			u.Type = RESTORE_SGRPROJ
			u.SgrSet = uint8(r.rnd(16))
			u.SgrXqd[0] = int8(-96 + r.rnd(128))
			u.SgrXqd[1] = int8(-32 + r.rnd(128))
		}
		// Region rows -3..h+2, columns -4..w+3.
		amp := amps[r.rnd(3)] << uint(bd-8)
		base := r.rnd(1 << bd)
		gx, gy := r.rnd(9)-4, r.rnd(9)-4
		rw := w + 8
		reg := make([]uint16, (h+6)*rw)
		for y := 0; y < h+6; y++ {
			for x := 0; x < rw; x++ {
				reg[y*rw+x] = uint16(r.sample(base, x, y, gx, gy, amp, bd))
			}
		}
		at := func(x, y int) uint16 { return reg[(y+3)*rw+x+4] }
		// The stripe buffer as the get source sample process sees it for a
		// unit whose neighbours exist according to edges (LR_HAVE_LEFT 1,
		// RIGHT 2, TOP 4, BOTTOM 8): rows above/below come from the two
		// saved lines, a missing side replicates the edge sample.
		lp := &lrPlane{
			bitDepth: bd, pixMax: (1 << bd) - 1, interRound0: 3, interRound1: 11,
			sbs: w + 6, bufY0: -3, out: make([]uint16, w*h), outStride: w,
		}
		if bd == 12 {
			lp.interRound0, lp.interRound1 = 5, 9
		}
		lp.buf = make([]uint16, (h+6)*lp.sbs)
		for y := -3; y < h+3; y++ {
			sy := y
			switch {
			case y < 0 && edges&4 != 0:
				sy = max(y, -2)
			case y < 0:
				sy = 0
			case y >= h && edges&8 != 0:
				sy = min(y, h+1)
			case y >= h:
				sy = h - 1
			}
			for x := -3; x < w+3; x++ {
				sx := x
				if x < 0 && edges&1 == 0 {
					sx = 0
				}
				if x >= w && edges&2 == 0 {
					sx = w - 1
				}
				lp.buf[(y+3)*lp.sbs+x+3] = at(sx, sy)
			}
		}
		if sgr {
			lp.selfGuided(&u, 0, w, 0, h, w)
		} else {
			lp.wiener(&u, 0, w, 0, h, w)
		}
		hh := uint64(fnv0)
		for _, v := range lp.out {
			hh = hadd(hh, int(v))
		}
		ch.add(hh)
	}
	checkGolden(t, name, ch.done())
}

func TestDav1dWiener(t *testing.T)     { testLr(t, false) }
func TestDav1dSelfGuided(t *testing.T) { testLr(t, true) }

func TestDav1dSuperres(t *testing.T) {
	r := &splitmix{6}
	amps := [3]int{2, 16, 128}
	ch := newChunker()
	for n := 0; n < 500; n++ {
		bd := testBitDepths[r.rnd(3)]
		dstW := 16 + r.rnd(300)
		denom := 9 + r.rnd(8)
		srcW := (dstW*8 + denom/2) / denom
		srcWp := (srcW + 7) &^ 7
		amp := amps[r.rnd(3)] << uint(bd-8)
		base := r.rnd(1 << bd)
		gx := r.rnd(9) - 4
		src := make([]uint16, srcWp)
		for x := range src {
			src[x] = uint16(r.sample(base, x, 0, gx, 0, amp, bd))
		}
		f := &Frame{FrameWidth: srcW, UpscaledWidth: dstW, MiCols: srcWp / 4, BitDepth: bd}
		u := newUpscaler(f, 0)
		dst := make([]uint16, dstW)
		u.row(dst, src)
		h := uint64(fnv0)
		for _, v := range dst {
			h = hadd(h, int(v))
		}
		ch.add(h)
	}
	checkGolden(t, "resize", ch.done())
}
