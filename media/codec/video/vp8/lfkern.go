// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Loop filter kernels (libvpx loopfilter_filters.c), one function per
// filter and edge direction so the 8 taps are read through fixed slices.
// Pixel values are kept as signed ints (x-128 for the filter arithmetic).
// *V functions filter a vertical edge (across columns, one row per step);
// *H functions a horizontal edge (across rows, one column per step).

func abs32(v int32) int32 {
	m := v >> 31
	return (v ^ m) - m
}

func sclamp(v int32) int32 { return max(-128, min(127, v)) }

func mbFilterV(s []byte, o, stride, n int, lim, blim, thr int32) {
	for k := 0; k < n; k++ {
		p := s[o-4 : o+4 : o+4]
		p3, p2, p1, p0 := int32(p[0]), int32(p[1]), int32(p[2]), int32(p[3])
		q0, q1, q2, q3 := int32(p[4]), int32(p[5]), int32(p[6]), int32(p[7])
		o += stride
		if max(abs32(p3-p2), abs32(p2-p1), abs32(p1-p0), abs32(q1-q0), abs32(q2-q1), abs32(q3-q2)) > lim ||
			abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		ps1, ps0, qs0, qs1 := p1-128, p0-128, q0-128, q1-128
		f := sclamp(sclamp(ps1-qs1) + 3*(qs0-ps0))
		if abs32(p1-p0) > thr || abs32(q1-q0) > thr {
			f1 := sclamp(f+4) >> 3
			f2 := sclamp(f+3) >> 3
			p[4] = byte(sclamp(qs0-f1) + 128)
			p[3] = byte(sclamp(ps0+f2) + 128)
			continue
		}
		u := sclamp((63 + f*27) >> 7)
		p[4] = byte(sclamp(qs0-u) + 128)
		p[3] = byte(sclamp(ps0+u) + 128)
		u = sclamp((63 + f*18) >> 7)
		p[5] = byte(sclamp(qs1-u) + 128)
		p[2] = byte(sclamp(ps1+u) + 128)
		u = sclamp((63 + f*9) >> 7)
		p[6] = byte(sclamp(q2-128-u) + 128)
		p[1] = byte(sclamp(p2-128+u) + 128)
	}
}

func mbFilterH(s []byte, o, stride, n int, lim, blim, thr int32) {
	r0 := s[o-4*stride : o-4*stride+n]
	r1 := s[o-3*stride : o-3*stride+n]
	r2 := s[o-2*stride : o-2*stride+n]
	r3 := s[o-stride : o-stride+n]
	r4 := s[o : o+n]
	r5 := s[o+stride : o+stride+n]
	r6 := s[o+2*stride : o+2*stride+n]
	r7 := s[o+3*stride : o+3*stride+n]
	_, _, _, _, _, _, _ = r0[len(r7)-1], r1[len(r7)-1], r2[len(r7)-1], r3[len(r7)-1], r4[len(r7)-1], r5[len(r7)-1], r6[len(r7)-1]
	for i := range r7 {
		p3, p2, p1, p0 := int32(r0[i]), int32(r1[i]), int32(r2[i]), int32(r3[i])
		q0, q1, q2, q3 := int32(r4[i]), int32(r5[i]), int32(r6[i]), int32(r7[i])
		if max(abs32(p3-p2), abs32(p2-p1), abs32(p1-p0), abs32(q1-q0), abs32(q2-q1), abs32(q3-q2)) > lim ||
			abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		ps1, ps0, qs0, qs1 := p1-128, p0-128, q0-128, q1-128
		f := sclamp(sclamp(ps1-qs1) + 3*(qs0-ps0))
		if abs32(p1-p0) > thr || abs32(q1-q0) > thr {
			f1 := sclamp(f+4) >> 3
			f2 := sclamp(f+3) >> 3
			r4[i] = byte(sclamp(qs0-f1) + 128)
			r3[i] = byte(sclamp(ps0+f2) + 128)
			continue
		}
		u := sclamp((63 + f*27) >> 7)
		r4[i] = byte(sclamp(qs0-u) + 128)
		r3[i] = byte(sclamp(ps0+u) + 128)
		u = sclamp((63 + f*18) >> 7)
		r5[i] = byte(sclamp(qs1-u) + 128)
		r2[i] = byte(sclamp(ps1+u) + 128)
		u = sclamp((63 + f*9) >> 7)
		r6[i] = byte(sclamp(q2-128-u) + 128)
		r1[i] = byte(sclamp(p2-128+u) + 128)
	}
}

func innerFilterV(s []byte, o, stride, n int, lim, blim, thr int32) {
	for k := 0; k < n; k++ {
		p := s[o-4 : o+4 : o+4]
		p3, p2, p1, p0 := int32(p[0]), int32(p[1]), int32(p[2]), int32(p[3])
		q0, q1, q2, q3 := int32(p[4]), int32(p[5]), int32(p[6]), int32(p[7])
		o += stride
		if max(abs32(p3-p2), abs32(p2-p1), abs32(p1-p0), abs32(q1-q0), abs32(q2-q1), abs32(q3-q2)) > lim ||
			abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		ps1, ps0, qs0, qs1 := p1-128, p0-128, q0-128, q1-128
		hev := abs32(p1-p0) > thr || abs32(q1-q0) > thr
		var f int32
		if hev {
			f = sclamp(ps1 - qs1)
		}
		f = sclamp(f + 3*(qs0-ps0))
		f1 := sclamp(f+4) >> 3
		f2 := sclamp(f+3) >> 3
		p[4] = byte(sclamp(qs0-f1) + 128)
		p[3] = byte(sclamp(ps0+f2) + 128)
		if !hev {
			a := (f1 + 1) >> 1
			p[5] = byte(sclamp(qs1-a) + 128)
			p[2] = byte(sclamp(ps1+a) + 128)
		}
	}
}

func innerFilterH(s []byte, o, stride, n int, lim, blim, thr int32) {
	r0 := s[o-4*stride : o-4*stride+n]
	r1 := s[o-3*stride : o-3*stride+n]
	r2 := s[o-2*stride : o-2*stride+n]
	r3 := s[o-stride : o-stride+n]
	r4 := s[o : o+n]
	r5 := s[o+stride : o+stride+n]
	r6 := s[o+2*stride : o+2*stride+n]
	r7 := s[o+3*stride : o+3*stride+n]
	_, _, _, _, _, _, _ = r0[len(r7)-1], r1[len(r7)-1], r2[len(r7)-1], r3[len(r7)-1], r4[len(r7)-1], r5[len(r7)-1], r6[len(r7)-1]
	for i := range r7 {
		p3, p2, p1, p0 := int32(r0[i]), int32(r1[i]), int32(r2[i]), int32(r3[i])
		q0, q1, q2, q3 := int32(r4[i]), int32(r5[i]), int32(r6[i]), int32(r7[i])
		if max(abs32(p3-p2), abs32(p2-p1), abs32(p1-p0), abs32(q1-q0), abs32(q2-q1), abs32(q3-q2)) > lim ||
			abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		ps1, ps0, qs0, qs1 := p1-128, p0-128, q0-128, q1-128
		hev := abs32(p1-p0) > thr || abs32(q1-q0) > thr
		var f int32
		if hev {
			f = sclamp(ps1 - qs1)
		}
		f = sclamp(f + 3*(qs0-ps0))
		f1 := sclamp(f+4) >> 3
		f2 := sclamp(f+3) >> 3
		r4[i] = byte(sclamp(qs0-f1) + 128)
		r3[i] = byte(sclamp(ps0+f2) + 128)
		if !hev {
			a := (f1 + 1) >> 1
			r5[i] = byte(sclamp(qs1-a) + 128)
			r2[i] = byte(sclamp(ps1+a) + 128)
		}
	}
}

func simpleV(s []byte, o, stride int, blim int32) {
	for k := 0; k < 16; k++ {
		p := s[o-2 : o+2 : o+2]
		p1, p0, q0, q1 := int32(p[0]), int32(p[1]), int32(p[2]), int32(p[3])
		o += stride
		if abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		f := sclamp(sclamp(p1-q1) + 3*(q0-p0))
		f1 := sclamp(f+4) >> 3
		f2 := sclamp(f+3) >> 3
		p[2] = byte(sclamp(q0-128-f1) + 128)
		p[1] = byte(sclamp(p0-128+f2) + 128)
	}
}

func simpleH(s []byte, o, stride int, blim int32) {
	r0 := s[o-2*stride : o-2*stride+16]
	r1 := s[o-stride : o-stride+16]
	r2 := s[o : o+16]
	r3 := s[o+stride : o+stride+16]
	for i := 0; i < 16; i++ {
		p1, p0, q0, q1 := int32(r0[i]), int32(r1[i]), int32(r2[i]), int32(r3[i])
		if abs32(p0-q0)*2+abs32(p1-q1)>>1 > blim {
			continue
		}
		f := sclamp(sclamp(p1-q1) + 3*(q0-p0))
		f1 := sclamp(f+4) >> 3
		f2 := sclamp(f+3) >> 3
		r2[i] = byte(sclamp(q0-128-f1) + 128)
		r1[i] = byte(sclamp(p0-128+f2) + 128)
	}
}
