package rtp

import "encoding/binary"

// H.264 NAL unit types used by the payload format (RFC 6184).
const (
	h264NALSlice  = 1
	h264NALIDR    = 5
	h264NALSEI    = 6
	h264NALSPS    = 7
	h264NALPPS    = 8
	h264NALAUD    = 9
	h264NALSTAPA  = 24
	h264NALSTAPB  = 25
	h264NALMTAP16 = 26
	h264NALMTAP24 = 27
	h264NALFUA    = 28
	h264NALFUB    = 29
)

var annexBStart = []byte{0, 0, 0, 1}

// SplitAnnexB calls fn for each NAL unit of an Annex B byte stream (start
// codes 00 00 01 or 00 00 00 01). Data without a leading start code is one
// NAL unit. Empty NAL units are skipped.
func SplitAnnexB(b []byte, fn func(nal []byte)) {
	start, sc := findStartCode(b, 0)
	if start < 0 {
		if len(b) > 0 {
			fn(b)
		}
		return
	}
	lead := b[:start] // bytes before the first start code
	for len(lead) > 0 && lead[len(lead)-1] == 0 {
		lead = lead[:len(lead)-1]
	}
	if len(lead) > 0 {
		fn(lead)
	}
	pos := start + sc
	for pos <= len(b) {
		next, nsc := findStartCode(b, pos)
		end := next
		if next < 0 {
			end = len(b)
		}
		nal := b[pos:end]
		// Trailing zero bytes belong to the next start code (00 00 00 01).
		for len(nal) > 0 && nal[len(nal)-1] == 0 && next >= 0 {
			nal = nal[:len(nal)-1]
		}
		if len(nal) > 0 {
			fn(nal)
		}
		if next < 0 {
			return
		}
		pos = next + nsc
	}
}

// findStartCode returns the index of the next 00 00 01 at or after from and
// its length (3), or -1.
func findStartCode(b []byte, from int) (int, int) {
	for i := from; i+3 <= len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			if b[i+2] == 1 {
				return i, 3
			}
			if b[i+2] != 0 {
				i += 2
			}
		}
	}
	return -1, 0
}

// H264Payloader implements RFC 6184: packetization-mode 1 (single NAL,
// STAP-A aggregation, FU-A fragmentation) or mode 0 (single NAL only; the
// encoder must keep NAL units under the MTU). Input is an Annex B access
// unit. Access unit delimiters are dropped.
type H264Payloader struct {
	Mode int
	buf  []byte
	nals [][]byte
}

// Payload implements Payloader.
func (p *H264Payloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	p.nals = p.nals[:0]
	SplitAnnexB(f.Data, func(nal []byte) {
		if nal[0]&0x1F == h264NALAUD {
			return
		}
		p.nals = append(p.nals, nal)
	})
	if mtu < 3 {
		mtu = 3
	}
	nals := p.nals
	for i := 0; i < len(nals); {
		nal := nals[i]
		lastNAL := i == len(nals)-1
		if p.Mode == 0 {
			emit(nal, lastNAL)
			i++
			continue
		}
		if len(nal) > mtu {
			p.fragment(nal, mtu, lastNAL, emit)
			i++
			continue
		}
		// Aggregate following NAL units while the STAP-A fits.
		size := 1 + 2 + len(nal)
		j := i + 1
		for j < len(nals) && size+2+len(nals[j]) <= mtu {
			size += 2 + len(nals[j])
			j++
		}
		if j == i+1 {
			emit(nal, lastNAL)
			i++
			continue
		}
		var nri byte
		for _, n := range nals[i:j] {
			if n[0]&0x60 > nri {
				nri = n[0] & 0x60
			}
		}
		p.buf = append(p.buf[:0], nri|h264NALSTAPA)
		for _, n := range nals[i:j] {
			p.buf = binary.BigEndian.AppendUint16(p.buf, uint16(len(n)))
			p.buf = append(p.buf, n...)
		}
		emit(p.buf, j == len(nals))
		i = j
	}
}

func (p *H264Payloader) fragment(nal []byte, mtu int, lastNAL bool, emit func([]byte, bool)) {
	ind := nal[0]&0xE0 | h264NALFUA
	typ := nal[0] & 0x1F
	data := nal[1:]
	off := 0
	splitSizes(len(data), mtu-2, func(size int) {
		hdr := typ
		if off == 0 {
			hdr |= 0x80
		}
		end := off+size == len(data)
		if end {
			hdr |= 0x40
		}
		p.buf = append(p.buf[:0], ind, hdr)
		p.buf = append(p.buf, data[off:off+size]...)
		off += size
		emit(p.buf, end && lastNAL)
	})
}

// H264Depacketizer turns RFC 6184 payloads (modes 0 and 1) into Annex B
// with 4-byte start codes. STAP-B, MTAP and FU-B (interleaved mode) are
// refused.
type H264Depacketizer struct {
	limits Limits
	buf    []byte
	lastTS uint32
	seenTS bool
}

// Push implements Depacketizer.
func (d *H264Depacketizer) Push(h *Header, payload []byte) (PacketInfo, error) {
	info := emptyInfo()
	if len(payload) < 1 {
		return info, errPayload
	}
	if payload[0]&0x80 != 0 { // forbidden_zero_bit
		return info, errPayload
	}
	d.buf = d.buf[:0]
	typ := payload[0] & 0x1F
	switch {
	case typ >= 1 && typ <= 23:
		d.addNAL(&info, payload)
	case typ == h264NALSTAPA:
		rest := payload[1:]
		if len(rest) == 0 {
			return info, errPayload
		}
		for len(rest) > 0 {
			if len(rest) < 2 {
				return info, errPayload
			}
			n := int(binary.BigEndian.Uint16(rest))
			rest = rest[2:]
			if n == 0 || n > len(rest) {
				return info, errPayload
			}
			if rest[0]&0x80 != 0 {
				return info, errPayload
			}
			d.addNAL(&info, rest[:n])
			rest = rest[n:]
		}
	case typ == h264NALFUA:
		if len(payload) < 3 {
			return info, errPayload
		}
		fu := payload[1]
		s, e := fu&0x80 != 0, fu&0x40 != 0
		if s && e {
			return info, errPayload
		}
		nalType := fu & 0x1F
		if nalType == 0 || nalType > 23 {
			return info, errPayload
		}
		if s {
			hdr := payload[0]&0xE0 | nalType
			d.buf = append(d.buf, annexBStart...)
			d.buf = append(d.buf, hdr)
			info.H264NALTypes |= 1 << nalType
			if nalType == h264NALIDR {
				info.Key = true
			}
		}
		d.buf = append(d.buf, payload[2:]...)
	default: // 0, STAP-B, MTAP16/24, FU-B, 30, 31
		return info, errPayload
	}
	if len(d.buf) > d.limits.MaxFrameBytes {
		return emptyInfo(), errFrameTooBig
	}
	info.StartOfFrame = !d.seenTS || h.Timestamp != d.lastTS
	d.seenTS, d.lastTS = true, h.Timestamp
	info.EndOfFrame = h.Marker
	info.EndOfPicture = h.Marker
	info.Payload = d.buf
	return info, nil
}

func (d *H264Depacketizer) addNAL(info *PacketInfo, nal []byte) {
	t := nal[0] & 0x1F
	info.H264NALTypes |= 1 << t
	switch t {
	case h264NALIDR:
		info.Key = true
	case h264NALSPS:
		if w, h, ok := ParseH264SPSSize(nal); ok {
			info.Width, info.Height = w, h
		}
	}
	d.buf = append(d.buf, annexBStart...)
	d.buf = append(d.buf, nal...)
}

// bitReader reads an RBSP (emulation prevention bytes removed on the fly).
type bitReader struct {
	b     []byte
	pos   int // byte position
	bit   uint
	zeros int
	cur   byte
	err   bool
}

func (r *bitReader) readByte() (byte, bool) {
	for r.pos < len(r.b) {
		c := r.b[r.pos]
		r.pos++
		if r.zeros >= 2 && c == 3 {
			r.zeros = 0
			continue
		}
		if c == 0 {
			r.zeros++
		} else {
			r.zeros = 0
		}
		return c, true
	}
	return 0, false
}

func (r *bitReader) u1() uint32 {
	if r.err {
		return 0
	}
	if r.bit == 0 {
		c, ok := r.readByte()
		if !ok {
			r.err = true
			return 0
		}
		r.cur = c
		r.bit = 8
	}
	r.bit--
	return uint32(r.cur>>r.bit) & 1
}

func (r *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<1 | r.u1()
	}
	return v
}

func (r *bitReader) ue() uint32 {
	zeros := 0
	for r.u1() == 0 {
		zeros++
		if zeros > 31 || r.err {
			r.err = true
			return 0
		}
	}
	if zeros == 0 {
		return 0
	}
	return (1<<zeros - 1) + r.u(zeros)
}

func (r *bitReader) se() int32 {
	v := r.ue()
	if v&1 != 0 {
		return int32((v + 1) / 2)
	}
	return -int32(v / 2)
}

// ParseH264SPSSize returns the cropped picture size of a sequence parameter
// set NAL unit (with its one-byte header).
func ParseH264SPSSize(nal []byte) (width, height int, ok bool) {
	if len(nal) < 4 || nal[0]&0x1F != h264NALSPS {
		return 0, 0, false
	}
	r := &bitReader{b: nal[1:]}
	profile := r.u(8)
	r.u(8) // constraint flags
	r.u(8) // level
	r.ue() // seq_parameter_set_id
	chroma := uint32(1)
	separate := uint32(0)
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma = r.ue()
		if chroma > 3 {
			return 0, 0, false
		}
		if chroma == 3 {
			separate = r.u1()
		}
		r.ue()           // bit_depth_luma_minus8
		r.ue()           // bit_depth_chroma_minus8
		r.u1()           // qpprime_y_zero_transform_bypass_flag
		if r.u1() == 1 { // seq_scaling_matrix_present_flag
			n := 8
			if chroma == 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				if r.u1() == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					last, next := int32(8), int32(8)
					for j := 0; j < size && !r.err; j++ {
						if next != 0 {
							next = (last + r.se() + 256) % 256
						}
						if next != 0 {
							last = next
						}
					}
				}
			}
		}
	}
	r.ue() // log2_max_frame_num_minus4
	switch r.ue() {
	case 0:
		r.ue()
	case 1:
		r.u1()
		r.se()
		r.se()
		n := r.ue()
		if n > 255 {
			return 0, 0, false
		}
		for i := uint32(0); i < n && !r.err; i++ {
			r.se()
		}
	}
	r.ue() // max_num_ref_frames
	r.u1() // gaps_in_frame_num_value_allowed_flag
	wmbs := r.ue() + 1
	hmap := r.ue() + 1
	frameMbsOnly := r.u1()
	if frameMbsOnly == 0 {
		r.u1()
	}
	r.u1() // direct_8x8_inference_flag
	var cl, cr, ct, cb uint32
	if r.u1() == 1 {
		cl, cr, ct, cb = r.ue(), r.ue(), r.ue(), r.ue()
	}
	if r.err || wmbs > 1024 || hmap > 1024 {
		return 0, 0, false
	}
	cropX, cropY := uint32(1), 2-frameMbsOnly
	if separate == 0 && chroma != 0 {
		subW, subH := uint32(2), uint32(2)
		if chroma == 2 {
			subH = 1
		} else if chroma == 3 {
			subW, subH = 1, 1
		}
		cropX, cropY = subW, subH*(2-frameMbsOnly)
	}
	w := int64(wmbs)*16 - int64(cropX)*int64(cl+cr)
	hh := int64(2-frameMbsOnly)*int64(hmap)*16 - int64(cropY)*int64(ct+cb)
	if w <= 0 || hh <= 0 {
		return 0, 0, false
	}
	return int(w), int(hh), true
}
