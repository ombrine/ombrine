package h264

// A minimal, lossless H.264 writer: every macroblock is I_PCM, so the
// stream is valid Constrained Baseline that any conforming decoder
// reconstructs exactly. It is for tests and fakes (OS decoder round trips,
// WebRTC loopback without a real encoder), not for sending over a network
// (384 bytes per macroblock).

// bitWriter writes RBSP bits.
type bitWriter struct {
	b   []byte
	cur byte
	n   uint
}

func (w *bitWriter) u(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		w.cur = w.cur<<1 | byte(v>>uint(i)&1)
		w.n++
		if w.n == 8 {
			w.b = append(w.b, w.cur)
			w.cur, w.n = 0, 0
		}
	}
}

func (w *bitWriter) ue(v uint32) {
	v++
	n := 0
	for t := v; t > 1; t >>= 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, v)
}

func (w *bitWriter) se(v int32) {
	if v > 0 {
		w.ue(uint32(2*v - 1))
	} else {
		w.ue(uint32(-2 * v))
	}
}

func (w *bitWriter) align0() {
	for w.n != 0 {
		w.u(1, 0)
	}
}

func (w *bitWriter) trailing() {
	w.u(1, 1)
	w.align0()
}

// escape converts an RBSP into a NAL payload (emulation prevention).
func escape(dst []byte, hdr byte, rbsp []byte) []byte {
	dst = append(dst, hdr)
	zeros := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			dst = append(dst, 3)
			zeros = 0
		}
		dst = append(dst, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return dst
}

// Escape converts an RBSP payload into an escaped NAL unit with header
// byte hdr.
func Escape(hdr byte, rbsp []byte) []byte { return escape(nil, hdr, rbsp) }

// Unescape removes emulation prevention bytes from an escaped NAL unit
// (appending to dst).
func Unescape(dst, nal []byte) []byte {
	zeros := 0
	for _, c := range nal {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		dst = append(dst, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return dst
}

// PCMWriter writes I_PCM-only access units for one picture size.
type PCMWriter struct {
	W, H     int // visible size, even (4:2:0 cropping works in 2-pixel units); coded size is rounded up to 16
	frameNum int
	idrID    int
}

func (p *PCMWriter) mbs() (mw, mh int) { return (p.W + 15) / 16, (p.H + 15) / 16 }

func (p *PCMWriter) level() int {
	mw, mh := p.mbs()
	for _, l := range levelLimits {
		if l.level >= 10 && mw*mh <= l.maxFS && mw*mw <= 8*l.maxFS && mh*mh <= 8*l.maxFS {
			return l.level
		}
	}
	return 62
}

// SPS returns the escaped SPS NAL unit.
func (p *PCMWriter) SPS() []byte {
	mw, mh := p.mbs()
	var w bitWriter
	w.u(8, 66)
	w.u(8, 0xc0) // constraint_set0 and 1: Constrained Baseline
	w.u(8, uint32(p.level()))
	w.ue(0) // sps id
	w.ue(0) // log2_max_frame_num_minus4
	w.ue(2) // pic_order_cnt_type 2
	w.ue(1) // max_num_ref_frames
	w.u(1, 0)
	w.ue(uint32(mw - 1))
	w.ue(uint32(mh - 1))
	w.u(1, 1) // frame_mbs_only
	w.u(1, 1) // direct_8x8_inference
	cr, cb := (mw*16-p.W)/2, (mh*16-p.H)/2
	if cr > 0 || cb > 0 {
		w.u(1, 1)
		w.ue(0)
		w.ue(uint32(cr))
		w.ue(0)
		w.ue(uint32(cb))
	} else {
		w.u(1, 0)
	}
	w.u(1, 0) // no VUI
	w.trailing()
	return escape(nil, 0x67, w.b)
}

// PPS returns the escaped PPS NAL unit.
func (p *PCMWriter) PPS() []byte {
	var w bitWriter
	w.ue(0)   // pps id
	w.ue(0)   // sps id
	w.u(1, 0) // CAVLC
	w.u(1, 0)
	w.ue(0) // one slice group
	w.ue(0)
	w.ue(0)
	w.u(1, 0)
	w.u(2, 0)
	w.se(0)
	w.se(0)
	w.se(0)
	w.u(1, 1) // deblocking_filter_control_present
	w.u(1, 0)
	w.u(1, 0)
	w.trailing()
	return escape(nil, 0x68, w.b)
}

// AppendAccessUnit appends one Annex B access unit coding the I420
// picture (visible w x h; planes with the given strides). IDR pictures
// carry SPS and PPS. Samples outside the visible area repeat the edge.
func (p *PCMWriter) AppendAccessUnit(dst []byte, y, u, v []byte, yStride, uvStride int, idr bool) []byte {
	if idr {
		p.frameNum = 0
		dst = AppendAnnexB(dst, p.SPS())
		dst = AppendAnnexB(dst, p.PPS())
	}
	mw, mh := p.mbs()
	var w bitWriter
	w.b = make([]byte, 0, mw*mh*386+16)
	w.ue(0) // first_mb_in_slice
	w.ue(7) // I slice (all slices I)
	w.ue(0) // pps id
	w.u(4, uint32(p.frameNum&15))
	if idr {
		w.ue(uint32(p.idrID & 0xffff))
		p.idrID++
	}
	// nal_ref_idc != 0: dec_ref_pic_marking
	if idr {
		w.u(1, 0)
		w.u(1, 0)
	} else {
		w.u(1, 0)
	}
	w.se(0) // slice_qp_delta
	w.ue(1) // disable_deblocking_filter_idc
	cw, ch := (p.W+1)/2, (p.H+1)/2
	at := func(pl []byte, stride, x, y, maxX, maxY int) byte {
		if x >= maxX {
			x = maxX - 1
		}
		if y >= maxY {
			y = maxY - 1
		}
		return pl[y*stride+x]
	}
	for my := 0; my < mh; my++ {
		for mx := 0; mx < mw; mx++ {
			w.ue(25) // I_PCM
			w.align0()
			for r := 0; r < 16; r++ {
				for c := 0; c < 16; c++ {
					w.b = append(w.b, at(y, yStride, mx*16+c, my*16+r, p.W, p.H))
				}
			}
			for _, pl := range [2][]byte{u, v} {
				for r := 0; r < 8; r++ {
					for c := 0; c < 8; c++ {
						w.b = append(w.b, at(pl, uvStride, mx*8+c, my*8+r, cw, ch))
					}
				}
			}
		}
	}
	w.trailing()
	hdr := byte(0x61) // nal_ref_idc 3, non-IDR slice
	if idr {
		hdr = 0x65
	}
	dst = append(dst, 0, 0, 0, 1)
	dst = escape(dst, hdr, w.b)
	p.frameNum++
	return dst
}

// DecodePCM reconstructs an access unit written by PCMWriter (or any
// I_PCM-only CAVLC picture with one slice per row group) into I420 planes
// of the SPS's visible size. It reports false for anything else.
func DecodePCM(au *AccessUnit, y, u, v []byte, yStride, uvStride int) bool {
	if !au.HasPicture() || au.PPS.EntropyCodingMode {
		return false
	}
	s := au.SPS
	mw, mh := s.PicWidthInMbs, s.FrameHeightInMbs()
	x0, y0, x1, y1 := s.CropRect()
	cw, ch := (x1-x0+1)/2, (y1-y0+1)/2
	var mbuf [384]byte
	for i, sh := range au.Slices {
		nal := au.NALs[au.SliceNAL[i]].Data[1:]
		stop := stopBit(nal)
		r := newBitReader(nal)
		for k := 0; k < sh.HeaderBits; k++ {
			r.u1()
		}
		for mb := sh.FirstMB; mb < mw*mh; mb++ {
			if r.ue() != 25 || r.err != nil {
				return false
			}
			for r.left != 0 {
				r.u1()
			}
			for k := range mbuf {
				mbuf[k] = byte(r.u(8))
			}
			if r.err != nil {
				return false
			}
			mx, my := mb%mw, mb/mw
			for rr := 0; rr < 16; rr++ {
				for c := 0; c < 16; c++ {
					px, py := mx*16+c-x0, my*16+rr-y0
					if px >= 0 && py >= 0 && px < x1-x0 && py < y1-y0 {
						y[py*yStride+px] = mbuf[rr*16+c]
					}
				}
			}
			for k, pl := range [2][]byte{u, v} {
				base := 256 + 64*k
				for rr := 0; rr < 8; rr++ {
					for c := 0; c < 8; c++ {
						px, py := mx*8+c-x0/2, my*8+rr-y0/2
						if px >= 0 && py >= 0 && px < cw && py < ch {
							pl[py*uvStride+px] = mbuf[base+rr*8+c]
						}
					}
				}
			}
			if !r.moreRBSPData(stop) {
				break
			}
		}
	}
	return true
}
