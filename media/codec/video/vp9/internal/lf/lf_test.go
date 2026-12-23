package lf

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

func splitMix64(s *uint64) uint64 {
	*s += 0x9E3779B97F4A7C15
	z := *s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

const lw = 32 // test buffer: lw x lw samples, stride lw

// edgeAt returns the addressing of the test edge in the lw x lw buffer.
func edgeAt(vertical bool) (off, across, along int) {
	if vertical {
		return 8*lw + 16, 1, lw
	}
	return 16*lw + 8, lw, 1
}

// genLF regenerates the inputs of one golden case (mirrored by the C
// generator): thresholds (vmode 0: derived from a random level and
// sharpness as in spec 8.8.4; vmode 1: arbitrary bytes), then the buffer:
// uniform noise, with the 16 samples across the edge of each of the n
// lines replaced by one of six patterns (flat, nearly flat, step, small
// noise, ramp, full-range noise) so that every filter path is taken.
func genLF(s *uint64, bd, vmode int, vertical bool, n int) (buf []int, blimit, limit, thresh uint8) {
	maxv := 1<<bd - 1
	sh := bd - 8
	if vmode == 0 {
		lvl := int(splitMix64(s) % 64)
		sharp := int(splitMix64(s) % 8)
		shift := 0
		if sharp > 4 {
			shift = 2
		} else if sharp > 0 {
			shift = 1
		}
		var l int
		if sharp > 0 {
			l = min(max(lvl>>shift, 1), 9-sharp)
		} else {
			l = max(1, lvl>>shift)
		}
		limit = uint8(l)
		blimit = uint8(2*(lvl+2) + l)
		thresh = uint8(lvl >> 4)
	} else {
		blimit = uint8(splitMix64(s) % 256)
		limit = uint8(splitMix64(s) % 256)
		thresh = uint8(splitMix64(s) % 256)
	}
	buf = make([]int, lw*lw)
	for i := range buf {
		buf[i] = int(splitMix64(s) % uint64(maxv+1))
	}
	off, across, along := edgeAt(vertical)
	for l := 0; l < n; l++ {
		style := int(splitMix64(s) % 6)
		base := int(splitMix64(s) % uint64(maxv+1))
		delta := int(splitMix64(s)%41) - 20
		for j := -8; j < 8; j++ {
			nz := int(splitMix64(s)%3) - 1
			var v int
			switch style {
			case 0:
				v = base
			case 1:
				v = base + nz*(1<<sh)
			case 2:
				st := 0
				if j >= 0 {
					st = delta
				}
				v = base + st*(1<<sh) + nz
			case 3:
				v = base + nz*3*(1<<sh)
			case 4:
				v = base + j*(delta/8)*(1<<sh)
			default:
				v = int(splitMix64(s) % uint64(maxv+1))
			}
			buf[off+l*along+j*across] = min(max(v, 0), maxv)
		}
	}
	return buf, blimit, limit, thresh
}

// apply runs Filter4/8/16 (w) on a copy of buf as []P.
func apply[P Pixel](buf []int, w int, off, across, along, n int, blimit, limit, thresh uint8, bd int) []int {
	s := make([]P, len(buf))
	for i, v := range buf {
		s[i] = P(v)
	}
	switch w {
	case 4:
		Filter4(s, off, across, along, n, blimit, limit, thresh, bd)
	case 8:
		Filter8(s, off, across, along, n, blimit, limit, thresh, bd)
	default:
		Filter16(s, off, across, along, n, blimit, limit, thresh, bd)
	}
	out := make([]int, len(s))
	for i, v := range s {
		out[i] = int(v)
	}
	return out
}

// TestFilterVsReference compares the filters with the specification
// transcription on generated edges, in both orientations and for the
// sample types the core uses.
func TestFilterVsReference(t *testing.T) {
	iters := 400
	if testing.Short() {
		iters = 50
	}
	for _, bd := range []int{8, 10, 12} {
		for _, w := range []int{4, 8, 16} {
			for _, vertical := range []bool{false, true} {
				for it := 0; it < iters; it++ {
					s := uint64(bd*1000003 + w*7919 + it*31)
					if vertical {
						s ^= 1 << 40
					}
					n := 1 + it%16
					buf, bl, li, th := genLF(&s, bd, it&1, vertical, n)
					off, across, along := edgeAt(vertical)
					want := slices.Clone(buf)
					refFilter(want, off, across, along, n, bl, li, th, bd, w)
					got := apply[uint16](buf, w, off, across, along, n, bl, li, th, bd)
					if !slices.Equal(got, want) {
						t.Fatalf("bd %d w %d vertical %v it %d: uint16 result differs from the reference", bd, w, vertical, it)
					}
					if bd == 8 {
						got8 := apply[uint8](buf, w, off, across, along, n, bl, li, th, bd)
						if !slices.Equal(got8, want) {
							t.Fatalf("bd 8 w %d vertical %v it %d: uint8 result differs from the reference", w, vertical, it)
						}
					}
					// a general (negative) addressing: mirror the edge
					if !vertical {
						gotN := apply[uint16](buf, w, off+(n-1), across, -1, n, bl, li, th, bd)
						wantN := slices.Clone(buf)
						refFilter(wantN, off+(n-1), across, -1, n, bl, li, th, bd, w)
						if !slices.Equal(gotN, wantN) {
							t.Fatalf("bd %d w %d it %d: reversed edge differs", bd, w, it)
						}
					}
				}
			}
		}
	}
}

// TestGoldenLibvpx compares the filters with hashes of libvpx 1.15.2's C
// loop filters (generic-gnu build with --enable-vp9-highbitdepth):
// vpx_highbd_lpf_{horizontal,vertical}_{4,8}[_dual] and
// vpx_highbd_lpf_{horizontal,vertical}_16[_dual] (the _dual forms with the
// same thresholds for both halves give n = 16).
//
// Each line of testdata/libvpx_golden.txt covers one (filter, vertical, n,
// bd) group; for variant v = 0..count-1 genLF runs on a splitMix64 state
// seeded with filter<<24 | vertical<<20 | n<<12 | bd<<8 | v, with
// vmode = v&1, and the libvpx function filters the edge at edgeAt(vertical)
// of the 32x32 buffer. The hash is 64-bit FNV-1a over the whole buffer
// (each sample as low byte then high byte), chained over the variants. At
// bd 8 the last column counts the variants for which libvpx's 8-bit
// functions (vpx_lpf_*) agree with the high-bitdepth ones: all of them.
func TestGoldenLibvpx(t *testing.T) {
	f, err := os.Open("testdata/libvpx_golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	groups := 0
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		var w, vert, n, bd, count int
		var want uint64
		if _, err := fmt.Sscanf(line, "%d %d %d %d %d %x", &w, &vert, &n, &bd, &count, &want); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		h := uint64(14695981039346656037)
		for v := 0; v < count; v++ {
			s := uint64(w)<<24 | uint64(vert)<<20 | uint64(n)<<12 | uint64(bd)<<8 | uint64(v)
			buf, bl, li, th := genLF(&s, bd, v&1, vert == 1, n)
			off, across, along := edgeAt(vert == 1)
			got := apply[uint16](buf, w, off, across, along, n, bl, li, th, bd)
			if bd == 8 {
				got8 := apply[uint8](buf, w, off, across, along, n, bl, li, th, bd)
				if !slices.Equal(got, got8) {
					t.Fatalf("w %d vertical %d n %d variant %d: uint8 and uint16 differ", w, vert, n, v)
				}
			}
			for _, x := range got {
				h ^= uint64(x & 0xff)
				h *= 1099511628211
				h ^= uint64(x>>8) & 0xff
				h *= 1099511628211
			}
		}
		groups++
		if h != want {
			t.Errorf("filter %d vertical %d n %d bd %d: hash %016x, libvpx %016x", w, vert, n, bd, h, want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if groups != 36 {
		t.Fatalf("%d golden groups, want 36", groups)
	}
}

// TestInvalidArgs checks that out-of-range addressing and bad bit depths
// neither panic nor write.
func TestInvalidArgs(t *testing.T) {
	s := make([]uint8, 64*64)
	type c struct{ off, across, along, n, bd int }
	var cases []c
	for _, bd := range []int{8, 10, 9, 0, -1, 16} {
		cases = append(cases, c{8*64 + 8, 1, 64, 8, bd}) // valid addressing: only bd decides
	}
	cases = append(cases,
		c{3, 1, 64, 8, 8},                     // p3 left of the slice
		c{64*64 - 3, 1, 64, 1, 8},             // q3 past the end
		c{60*64 + 8, 1, 64, 8, 8},             // runs off the bottom
		c{3 * 64, 64, 1, 8, 8},                // p3 above the slice
		c{62 * 64, 64, 1, 8, 8},               // q3 below
		c{8*64 + 8, 1, 64, 0, 8},              // n = 0
		c{8*64 + 8, 1, 64, -3, 8},             // n < 0
		c{8*64 + 8, 1, math.MaxInt / 2, 8, 8}, // huge along
		c{8*64 + 8, math.MaxInt / 2, 1, 8, 8}, // huge across
		c{-1, 1, 64, 8, 8},
		c{math.MaxInt / 2, 1, 64, 8, 8},
		c{8*64 + 8, 1, -64, 9, 8}, // negative along past the top
		c{8*64 + 8, 1, 64, 1 << 20, 8},
	)
	// a pattern with steps so that a write would be visible
	for i := range s {
		s[i] = uint8(i * 37)
	}
	ref := slices.Clone(s)
	for _, k := range cases {
		if k.bd == 8 && argsOK(len(s), k.off, k.across, k.along, k.n, 8) {
			continue
		}
		Filter4(s, k.off, k.across, k.along, k.n, 255, 255, 255, k.bd)
		Filter8(s, k.off, k.across, k.along, k.n, 255, 255, 255, k.bd)
		Filter16(s, k.off, k.across, k.along, k.n, 255, 255, 255, k.bd)
	}
	if !slices.Equal(s, ref) {
		t.Fatal("invalid call wrote samples")
	}
	Filter16(s[:0], 0, 1, 1, 1, 1, 1, 1, 8)
	Filter4([]uint16(nil), 0, 0, 0, 1, 1, 1, 1, 10)
}
