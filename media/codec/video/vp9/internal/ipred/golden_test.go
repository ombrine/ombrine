package ipred

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The hashes in testdata/golden.txt were produced by a small C program
// linked against libvpx 1.15.2 (configured --enable-vp9-highbitdepth,
// generic C code) that calls the decoder's own vp9_predict_intra_block with
// a MACROBLOCKD set up for each case (frame size, block position and size,
// mb_to_*_edge, above_mi/left_mi, subsampling, 8-bit or high-bit-depth
// buffers). That program and this test draw exactly the same pseudo-random
// cases (splitmix64, same draw order). Each line is one group of 64 cases:
//
//	ipred <kind> <mode> <txSize> <hash>
//
// kind 0 = 8-bit buffers, 1/2/3 = 16-bit buffers with bit depth 8/10/12;
// the hash is FNV-1a over the low and high byte of every predicted sample.
// Cases cover 4:4:4 / 4:2:2 / 4:4:0 / 4:2:0 planes, frames of 1..16 mode
// info units per axis (so blocks cross the right/bottom frame edge and the
// MaxX/MaxY replication is exercised), tile-edge left unavailability, and
// uniform, black/white and smooth content.
//
// Setting VP9_IPRED_CASES to the generator's per-case output ("icase kind
// mode tx index hash" lines) makes the test report the first mismatching
// case.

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
	gIS = 256
	gIR = 192
)

func goldenIpredGroup(kind, mode, tx, count int, perCase func(i int, h uint64)) uint64 {
	bd := 8
	if kind > 1 {
		bd = 6 + 2*kind
	}
	maxV := 1<<bd - 1
	r := &splitmix{s: uint64(0x1000 + kind*100 + mode*10 + tx)}
	h := uint64(fnvOffset)
	tmp := make([]uint16, gIS*gIR)
	buf8 := make([]uint8, gIS*gIR)
	for c := 0; c < count; c++ {
		ssx, ssy := r.n(2), r.n(2)
		miCols, miRows := 1+r.n(16), 1+r.n(16)
		minW, minH := max(tx-1+ssx, 0), max(tx-1+ssy, 0)
		wl := minW + r.n(4-minW)
		hl := minH + r.n(4-minH)
		bwMi, bhMi := 1<<wl, 1<<hl
		miCol := r.n((miCols+bwMi-1)/bwMi) * bwMi
		miRow := r.n((miRows+bhMi-1)/bhMi) * bhMi
		leftNull := miCol == 0 || r.n(4) == 0
		aboveNull := miRow == 0
		n4wl, n4hl := wl+1-ssx, hl+1-ssy
		col := r.n((1<<n4wl)>>tx) << tx
		row := r.n((1<<n4hl)>>tx) << tx
		mbr := ((miCols - bwMi - miCol) * 8) * 8
		mbb := ((miRows - bhMi - miRow) * 8) * 8
		if mbr < 0 && col >= (1<<n4wl)+(mbr>>(5+ssx)) {
			col = 0
		}
		if mbb < 0 && row >= (1<<n4hl)+(mbb>>(5+ssy)) {
			row = 0
		}
		pw, ph := (miCols*8)>>ssx, (miRows*8)>>ssy
		r.fill(tmp, maxV)
		x0 := ((miCol * 8) >> ssx) + 4*col
		y0 := ((miRow * 8) >> ssy) + 4*row
		b := Block{
			X: 16 + x0, Y: 16 + y0, TxSize: tx, Mode: mode,
			HaveLeft: col > 0 || !leftNull, HaveAbove: row > 0 || !aboveNull,
			HaveAboveRight: col+(1<<tx) < 1<<n4wl,
			MaxX:           16 + pw - 1, MaxY: 16 + ph - 1, BitDepth: bd,
		}
		bs := 4 << tx
		off := b.Y*gIS + b.X
		hc := uint64(fnvOffset)
		if kind > 0 {
			Predict(tmp, gIS, &b)
			for i := 0; i < bs; i++ {
				for _, v := range tmp[off+i*gIS : off+i*gIS+bs] {
					h, hc = fnv(h, int(v)), fnv(hc, int(v))
				}
			}
		} else {
			for i, v := range tmp {
				buf8[i] = uint8(v)
			}
			Predict(buf8, gIS, &b)
			for i := 0; i < bs; i++ {
				for _, v := range buf8[off+i*gIS : off+i*gIS+bs] {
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
	if p := os.Getenv("VP9_IPRED_CASES"); p != "" {
		cases = readCases(t, p, "icase")
	}
	sc := bufio.NewScanner(f)
	groups := 0
	for sc.Scan() {
		var kind, mode, tx int
		var want string
		if _, err := fmt.Sscanf(sc.Text(), "ipred %d %d %d %s", &kind, &mode, &tx, &want); err != nil {
			t.Fatalf("bad golden line %q: %v", sc.Text(), err)
		}
		reported := false
		got := goldenIpredGroup(kind, mode, tx, 64, func(i int, hc uint64) {
			if cases == nil || reported {
				return
			}
			k := fmt.Sprintf("%d %d %d %d", kind, mode, tx, i)
			if w := cases[k]; w != "" && w != fmt.Sprintf("%016x", hc) {
				t.Errorf("first mismatching case: kind %d mode %d tx %d index %d", kind, mode, tx, i)
				reported = true
			}
		})
		if g := fmt.Sprintf("%016x", got); g != want {
			t.Errorf("ipred kind %d mode %d tx %d: hash %s, libvpx %s", kind, mode, tx, g, want)
		}
		groups++
	}
	if groups != 160 {
		t.Fatalf("read %d groups, want 160", groups)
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
