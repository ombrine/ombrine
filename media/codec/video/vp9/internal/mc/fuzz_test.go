package mc

import "testing"

// FuzzConvolve calls Predict / PredictScaled with arbitrary parameters
// (sizes, phases, steps, filters, bit depths, offsets and strides near or
// past the slice ends). It must never panic; when the call is valid the
// result must equal the libvpx transcription in ref_test.go, and when it
// is invalid dst must be left untouched.
func FuzzConvolve(f *testing.F) {
	f.Add(int8(8), int8(8), int8(5), int8(11), int8(16), int8(16), int8(0), uint8(0), int16(400), int16(40), int16(0), int16(16), uint16(4000), uint64(1))
	f.Add(int8(64), int8(64), int8(3), int8(7), int8(32), int8(32), int8(2), uint8(8+3), int16(1000), int16(200), int16(70), int16(64), uint16(60000), uint64(2))
	f.Add(int8(4), int8(4), int8(0), int8(0), int8(16), int8(16), int8(3), uint8(4+16), int16(3), int16(10), int16(0), int16(4), uint16(100), uint64(3))
	f.Add(int8(2), int8(2), int8(15), int8(15), int8(5), int8(80), int8(1), uint8(8+1), int16(33), int16(12), int16(1), int16(3), uint16(1500), uint64(4))
	f.Fuzz(func(t *testing.T, w, h, mx, my, xs, ys, filter int8, flags uint8, refOff, refStride, dstOff, dstStride int16, plen uint16, seed uint64) {
		bd := [4]int{8, 10, 12, 9}[flags&3]
		avg := flags&4 != 0
		scaled := flags&8 != 0
		use8 := flags&16 != 0
		maxV := 1<<min(bd, 12) - 1
		if use8 {
			maxV = 255
		}
		r := splitmix{s: seed}
		ref := make([]int, int(plen)%40000)
		dist := int(flags>>5) % 3
		base := r.n(maxV + 1)
		for i := range ref {
			switch dist {
			case 0:
				ref[i] = r.n(maxV + 1)
			case 1:
				ref[i] = maxV * int(r.next()&1)
			default:
				base = min(max(base+r.n(9)-4, 0), maxV)
				ref[i] = base
			}
		}
		dst := make([]int, 80*70)
		for i := range dst {
			dst[i] = r.n(maxV + 1)
		}
		W, H, MX, MY, XS, YS, F := int(w), int(h), int(mx), int(my), int(xs), int(ys), int(filter)
		RO, RS, DO, DS := int(refOff), int(refStride), int(dstOff), int(dstStride)

		valid := W >= 1 && W <= 64 && H >= 1 && H <= 64 && F >= 0 && F <= 3 && bd != 9 && !(use8 && bd != 8) &&
			areaOK(len(dst), DO, DS, W, H, 0, 0, 0, 0) && DS >= W
		if scaled {
			valid = valid && MX >= 0 && MX <= 15 && MY >= 0 && MY <= 15 && XS >= 1 && XS <= MaxStepQ4 && YS >= 1 && YS <= MaxStepQ4
			if valid {
				xEnd := ((W-1)*XS + MX) >> 4
				yEnd := ((H-1)*YS + MY) >> 4
				valid = areaOK(len(ref), RO, RS, xEnd+1, yEnd+1, 3, 4, 3, 4)
			}
		} else {
			XS, YS = 16, 16
			valid = valid && MX >= 0 && MX <= 15 && MY >= 0 && MY <= 15
			if valid {
				l, rr, tp, b := 0, 0, 0, 0
				if MX != 0 {
					l, rr = 3, 4
				}
				if MY != 0 {
					tp, b = 3, 4
				}
				valid = areaOK(len(ref), RO, RS, W, H, l, rr, tp, b)
			}
		}
		want := append([]int(nil), dst...)
		if valid {
			refPredict(ref, RO, RS, want, DO, DS, F, MX, XS, MY, YS, W, H, avg, bd)
		}
		var got []int
		if use8 {
			g := toP[uint8](dst)
			if scaled {
				PredictScaled(g, DO, DS, toP[uint8](ref), RO, RS, W, H, MX, XS, MY, YS, F, avg, bd)
			} else {
				Predict(g, DO, DS, toP[uint8](ref), RO, RS, W, H, MX, MY, F, avg, bd)
			}
			got = toInt(g)
		} else {
			g := toP[uint16](dst)
			if scaled {
				PredictScaled(g, DO, DS, toP[uint16](ref), RO, RS, W, H, MX, XS, MY, YS, F, avg, bd)
			} else {
				Predict(g, DO, DS, toP[uint16](ref), RO, RS, W, H, MX, MY, F, avg, bd)
			}
			got = toInt(g)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("valid=%v: dst[%d] = %d, want %d", valid, i, got[i], want[i])
			}
		}
	})
}
