package ipred

import "testing"

// FuzzPredict calls Predict with arbitrary block parameters (out-of-range
// sizes, modes, bit depths, positions, MaxX/MaxY, strides and short
// buffers). It must never panic; blocks satisfying the decoder's
// invariants must match the libvpx transcription in ref_test.go, and
// invalid calls must not write.
func FuzzPredict(f *testing.F) {
	f.Add(int16(8), int16(8), int8(1), int8(9), uint8(7), int16(63), int16(63), uint8(0), int16(64), uint16(4096), uint64(1))
	f.Add(int16(4), int16(4), int8(0), int8(3), uint8(15), int16(9), int16(7), uint8(1), int16(32), uint16(2048), uint64(2))
	f.Add(int16(0), int16(0), int8(3), int8(0), uint8(0), int16(31), int16(31), uint8(2), int16(32), uint16(1024), uint64(3))
	f.Add(int16(100), int16(2), int8(2), int8(8), uint8(3), int16(120), int16(3), uint8(3+8), int16(128), uint16(9000), uint64(4))
	f.Fuzz(func(t *testing.T, x, y int16, tx, mode int8, flags uint8, maxX, maxY int16, kind uint8, stride int16, blen uint16, seed uint64) {
		bd := [4]int{8, 10, 12, 9}[kind&3]
		use8 := kind&8 != 0
		b := Block{
			X: int(x), Y: int(y), TxSize: int(tx), Mode: int(mode),
			HaveLeft: flags&1 != 0, HaveAbove: flags&2 != 0, HaveAboveRight: flags&4 != 0,
			MaxX: int(maxX), MaxY: int(maxY), BitDepth: bd,
		}
		maxV := 1<<min(bd, 12) - 1
		if use8 {
			maxV = 255
		}
		r := splitmix{s: seed}
		buf := make([]int, int(blen)%20000)
		dist := int(flags>>4) % 3
		base := r.n(maxV + 1)
		for i := range buf {
			switch dist {
			case 0:
				buf[i] = r.n(maxV + 1)
			case 1:
				buf[i] = maxV * int(r.next()&1)
			default:
				base = min(max(base+r.n(17)-8, 0), maxV)
				buf[i] = base
			}
		}
		S := int(stride)
		n := 4 << (b.TxSize & 3)
		// The libvpx transcription needs the decoder's invariants.
		refOK := b.TxSize >= 0 && b.TxSize <= 3 && b.Mode >= 0 && b.Mode <= 9 && bd != 9 && !(use8 && bd != 8) &&
			S >= 1 && b.X >= 0 && b.Y >= 0 && b.X+n <= S && (b.Y+n-1)*S+b.X+n <= len(buf) &&
			b.MaxX >= b.X && b.MaxX < S && b.MaxY >= b.Y && (!b.HaveLeft || b.X >= 1) && (!b.HaveAbove || b.Y >= 1)
		want := append([]int(nil), buf...)
		if refOK {
			refBuild(want, S, &b)
		}
		var got []int
		if use8 {
			g := make([]uint8, len(buf))
			for i, v := range buf {
				g[i] = uint8(v)
			}
			Predict(g, S, &b)
			got = make([]int, len(g))
			for i, v := range g {
				got[i] = int(v)
			}
		} else {
			g := make([]uint16, len(buf))
			for i, v := range buf {
				g[i] = uint16(v)
			}
			Predict(g, S, &b)
			got = make([]int, len(g))
			for i, v := range g {
				got[i] = int(v)
			}
		}
		if refOK {
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("block %+v stride %d: buf[%d] = %d, want %d", b, S, i, got[i], want[i])
				}
			}
			return
		}
		// Outside the transcription's domain: any write must stay inside
		// the n x n block at (X, Y).
		for i := range buf {
			if got[i] != buf[i] {
				if S < 1 || i%S < b.X || i%S >= b.X+n || i/S < b.Y || i/S >= b.Y+n {
					t.Fatalf("block %+v stride %d: wrote buf[%d] outside the block", b, S, i)
				}
			}
		}
	})
}
