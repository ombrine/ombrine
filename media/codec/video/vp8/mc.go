// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp8

// Motion compensation filters, bit-exact with libvpx filter.c: the 6-tap
// filter runs a horizontal pass over h+5 rows and a vertical pass, each
// rounded ((x+64)>>7) and clamped to 0..255; a zero offset is the
// identity filter, so that pass is skipped. Odd offsets have zero outer
// taps and use a 4-tap loop.

func pix(v int32) byte { return byte(max(0, min(255, v))) }

func sixtapPredict(s *predScratch, dst []byte, doff, dstride int, src []byte, soff, sstride, fx, fy, w, h int) {
	switch {
	case fy == 0:
		sixtapHFns[fx](dst, doff, dstride, src, soff, sstride, w, h)
	case fx == 0:
		sixtapVFns[fy](dst, doff, dstride, src, soff, sstride, w, h)
	default:
		tmp := s.tmp[:(h+5)*w]
		sixtapHFns[fx](tmp, 0, w, src, soff-2*sstride, sstride, w, h+5)
		sixtapVFns[fy](dst, doff, dstride, tmp, 2*w, w, w, h)
	}
}

// bilinearPredict is libvpx's two-pass bilinear filter (versions 1-3);
// the first pass keeps full precision (no clamp is needed).
func bilinearPredict(s *predScratch, dst []byte, doff, dstride int, src []byte, soff, sstride, fx, fy, w, h int) {
	f0, f1 := bilinearFilters[fx][0], bilinearFilters[fx][1]
	v0, v1 := bilinearFilters[fy][0], bilinearFilters[fy][1]
	tmp := s.btmp[:(h+1)*w]
	for j := 0; j < h+1; j++ {
		o := soff + j*sstride
		r := src[o : o+w+1]
		t := tmp[j*w : j*w+w]
		r1 := r[1:]
		_ = r1[len(t)-1]
		for i := range t {
			t[i] = (int32(r[i])*f0 + int32(r1[i])*f1 + 64) >> 7
		}
	}
	for j := 0; j < h; j++ {
		d := dst[doff+j*dstride : doff+j*dstride+w]
		t0 := tmp[j*w : j*w+w]
		t1 := tmp[(j+1)*w : (j+1)*w+w]
		_, _ = t0[len(d)-1], t1[len(d)-1]
		for i := range d {
			d[i] = byte((t0[i]*v0 + t1[i]*v1 + 64) >> 7)
		}
	}
}
