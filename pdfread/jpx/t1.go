package jpx

// Tier-1: the MQ arithmetic decoder (Annex C) and EBCOT code-block
// decoding (Annex D).

// mqEntry is one probability state for a given MPS value; states are
// indexed 2*Qe-index + MPS.
type mqEntry struct {
	qe         uint32
	mps        uint8
	nmps, nlps uint8
}

var mqTable [256]mqEntry // 94 used; sized for a uint8 index without bounds checks

func init() {
	qe := [47]uint32{
		0x5601, 0x3401, 0x1801, 0x0ac1, 0x0521, 0x0221, 0x5601, 0x5401, 0x4801, 0x3801,
		0x3001, 0x2401, 0x1c01, 0x1601, 0x5601, 0x5401, 0x5101, 0x4801, 0x3801, 0x3401,
		0x3001, 0x2801, 0x2401, 0x2201, 0x1c01, 0x1801, 0x1601, 0x1401, 0x1201, 0x1101,
		0x0ac1, 0x09c1, 0x08a1, 0x0521, 0x0441, 0x02a1, 0x0221, 0x0141, 0x0111, 0x0085,
		0x0049, 0x0025, 0x0015, 0x0009, 0x0005, 0x0001, 0x5601,
	}
	nmps := [47]uint8{
		1, 2, 3, 4, 5, 38, 7, 8, 9, 10, 11, 12, 13, 29, 15, 16, 17, 18, 19, 20,
		21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
		41, 42, 43, 44, 45, 45, 46,
	}
	nlps := [47]uint8{
		1, 6, 9, 12, 29, 33, 6, 14, 14, 14, 17, 18, 20, 21, 14, 14, 15, 16, 17, 18,
		19, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37,
		38, 39, 40, 41, 42, 43, 46,
	}
	for i := 0; i < 47; i++ {
		sw := uint8(0)
		if i == 0 || i == 6 || i == 14 {
			sw = 1
		}
		for mps := uint8(0); mps < 2; mps++ {
			mqTable[2*i+int(mps)] = mqEntry{
				qe:   qe[i],
				mps:  mps,
				nmps: nmps[i]*2 + mps,
				nlps: nlps[i]*2 + (mps ^ sw),
			}
		}
	}
	initLUTs()
}

// mqDecoder is the MQ decoder of C.3 (software conventions of openjpeg:
// a 32-bit C register). Bytes past the end of the segment read as 0xFF;
// over counts how many such synthetic bytes were consumed.
type mqDecoder struct {
	data []byte
	bp   int
	a, c uint32
	ct   int
	over int
}

func (m *mqDecoder) byteAt(i int) uint32 {
	if i < len(m.data) {
		return uint32(m.data[i])
	}
	return 0xff
}

func (m *mqDecoder) init(data []byte) {
	m.data = data
	m.bp = 0
	m.over = 0
	m.c = m.byteAt(0) << 16
	m.byteIn()
	m.c <<= 7
	m.ct -= 7
	m.a = 0x8000
}

func (m *mqDecoder) byteIn() {
	if m.byteAt(m.bp) == 0xff {
		if b1 := m.byteAt(m.bp + 1); b1 > 0x8f {
			m.c += 0xff00
			m.ct = 8
			if m.bp+1 >= len(m.data) {
				m.over++
			}
		} else {
			m.bp++
			m.c += b1 << 9
			m.ct = 7
		}
	} else {
		m.bp++
		if m.bp >= len(m.data) {
			m.over++
		}
		m.c += m.byteAt(m.bp) << 8
		m.ct = 8
	}
}

// decode decodes one decision in context cx. The common MPS path is kept
// small enough to be inlined.
func (m *mqDecoder) decode(cx *uint8) int {
	s := &mqTable[*cx]
	if a := m.a - s.qe; m.c>>16 >= s.qe && a&0x8000 != 0 {
		m.a = a
		m.c -= s.qe << 16
		return int(s.mps)
	}
	return m.decodeSlow(cx)
}

func (m *mqDecoder) decodeSlow(cx *uint8) int {
	s := &mqTable[*cx]
	qe := s.qe
	m.a -= qe
	var d int
	if (m.c >> 16) < qe {
		if m.a < qe {
			m.a = qe
			d = int(s.mps)
			*cx = s.nmps
		} else {
			m.a = qe
			d = int(s.mps ^ 1)
			*cx = s.nlps
		}
	} else {
		m.c -= qe << 16
		if m.a&0x8000 != 0 {
			return int(s.mps)
		}
		if m.a < qe {
			d = int(s.mps ^ 1)
			*cx = s.nlps
		} else {
			d = int(s.mps)
			*cx = s.nmps
		}
	}
	for {
		if m.ct == 0 {
			m.byteIn()
		}
		m.a <<= 1
		m.c <<= 1
		m.ct--
		if m.a&0x8000 != 0 {
			break
		}
	}
	return d
}

// rawDecoder reads bypass (lazy) coded bits (D.6).
type rawDecoder struct {
	data []byte
	bp   int
	c    uint32
	ct   int
	over int
}

func (r *rawDecoder) init(data []byte) {
	r.data, r.bp, r.c, r.ct, r.over = data, 0, 0, 0, 0
}

func (r *rawDecoder) byteAt(i int) uint32 {
	if i < len(r.data) {
		return uint32(r.data[i])
	}
	return 0xff
}

func (r *rawDecoder) bit() int {
	if r.ct == 0 {
		if r.c == 0xff {
			if r.byteAt(r.bp) > 0x8f {
				r.c = 0xff
				r.ct = 8
				r.over++
			} else {
				r.c = r.byteAt(r.bp)
				r.bp++
				r.ct = 7
			}
		} else {
			if r.bp >= len(r.data) {
				r.over++
			}
			r.c = r.byteAt(r.bp)
			r.bp++
			r.ct = 8
		}
	}
	r.ct--
	return int(r.c>>uint(r.ct)) & 1
}

// Coefficient state flags: neighbour significance (8 directions), the
// signs of the 4 horizontal/vertical neighbours, and own state.
const (
	fNW      = 1 << 0
	fN       = 1 << 1
	fNE      = 1 << 2
	fW       = 1 << 3
	fE       = 1 << 4
	fSW      = 1 << 5
	fS       = 1 << 6
	fSE      = 1 << 7
	fNs      = 1 << 8
	fWs      = 1 << 9
	fEs      = 1 << 10
	fSs      = 1 << 11
	fSig     = 1 << 12
	fVisit   = 1 << 13
	fRefined = 1 << 14
	fNeg     = 1 << 15

	fNbMask  = 0xff
	fVSCMask = ^uint32(fSW | fS | fSE | fSs)
)

// Contexts (D.3).
const (
	ctxRL  = 17
	ctxUni = 18
)

var (
	zcLUT [3][256]uint8 // orientation: 0 LL/LH, 1 HL, 2 HH
	scLUT [4096]uint8   // ctx | xorbit<<7
)

func zcCtx(h, v, d int) uint8 {
	switch {
	case h == 2:
		return 8
	case h == 1:
		if v >= 1 {
			return 7
		}
		if d >= 1 {
			return 6
		}
		return 5
	default:
		if v == 2 {
			return 4
		}
		if v == 1 {
			return 3
		}
		if d >= 2 {
			return 2
		}
		return uint8(d)
	}
}

func zcCtxHH(hv, d int) uint8 {
	switch {
	case d >= 3:
		return 8
	case d == 2:
		if hv >= 1 {
			return 7
		}
		return 6
	case d == 1:
		if hv >= 2 {
			return 5
		}
		return uint8(3 + hv)
	default:
		if hv >= 2 {
			return 2
		}
		return uint8(hv)
	}
}

func initLUTs() {
	b := func(f, m int) int {
		if f&m != 0 {
			return 1
		}
		return 0
	}
	for f := 0; f < 256; f++ {
		h := b(f, fW) + b(f, fE)
		v := b(f, fN) + b(f, fS)
		d := b(f, fNW) + b(f, fNE) + b(f, fSW) + b(f, fSE)
		zcLUT[0][f] = zcCtx(h, v, d)
		zcLUT[1][f] = zcCtx(v, h, d)
		zcLUT[2][f] = zcCtxHH(h+v, d)
	}
	contrib := func(f, sig, neg int) int {
		if f&sig == 0 {
			return 0
		}
		if f&neg != 0 {
			return -1
		}
		return 1
	}
	clamp := func(x int) int { return max(-1, min(1, x)) }
	for f := 0; f < 4096; f++ {
		h := clamp(contrib(f, fW, fWs) + contrib(f, fE, fEs))
		v := clamp(contrib(f, fN, fNs) + contrib(f, fS, fSs))
		var ctx, xr int
		switch {
		case h == 1:
			ctx = 12 + v
		case h == 0:
			ctx = 9 + v*v
			if v == -1 {
				xr = 1
			}
		default:
			ctx = 12 - v
			xr = 1
		}
		scLUT[f] = uint8(ctx | xr<<7)
	}
}

// t1Decoder holds reusable scratch state for decoding code-blocks.
type t1Decoder struct {
	w, h, stride int
	flags        []uint32
	data         []int32
	ctx          [19]uint8
	mq           mqDecoder
	raw          rawDecoder
	vsc          bool
	zc           *[256]uint8
	buf          []byte
}

func (t *t1Decoder) resetCtx() {
	t.ctx = [19]uint8{}
	t.ctx[0] = 4 * 2
	t.ctx[ctxRL] = 3 * 2
	t.ctx[ctxUni] = 46 * 2
}

func (t *t1Decoder) setSig(idx int, neg bool) {
	s := t.stride
	f := t.flags
	f[idx-s-1] |= fSE
	f[idx-s+1] |= fSW
	f[idx+s-1] |= fNE
	f[idx+s+1] |= fNW
	if neg {
		f[idx-s] |= fS | fSs
		f[idx+s] |= fN | fNs
		f[idx-1] |= fE | fEs
		f[idx+1] |= fW | fWs
		f[idx] |= fSig | fNeg
	} else {
		f[idx-s] |= fS
		f[idx+s] |= fN
		f[idx-1] |= fE
		f[idx+1] |= fW
		f[idx] |= fSig
	}
}

func (t *t1Decoder) decodeSign(f uint32) bool {
	e := scLUT[f&0xfff]
	return t.mq.decode(&t.ctx[e&0x1f])^int(e>>7) != 0
}

func (t *t1Decoder) sigPass(bpno uint, raw bool) {
	one := int32(3) << bpno
	w, h, s := t.w, t.h, t.stride
	for y0 := 0; y0 < h; y0 += 4 {
		ymax := min(y0+4, h)
		full := ymax-y0 == 4
		for x := 0; x < w; x++ {
			idx := (y0+1)*s + x + 1
			if full {
				fl := t.flags[idx : idx+3*s+1]
				// no insignificant coefficient with a significant neighbour
				if (fl[0]|fl[s]|fl[2*s]|fl[3*s])&fNbMask == 0 {
					continue
				}
			}
			for y := y0; y < ymax; y, idx = y+1, idx+s {
				f := t.flags[idx]
				if f&fSig != 0 {
					continue
				}
				if t.vsc && y == y0+3 {
					f &= fVSCMask
				}
				if f&fNbMask == 0 {
					continue
				}
				var bit int
				if raw {
					bit = t.raw.bit()
				} else {
					// t.mq.decode, inlined by hand
					cx := &t.ctx[t.zc[f&fNbMask]]
					st := &mqTable[*cx]
					if a := t.mq.a - st.qe; t.mq.c>>16 >= st.qe && a&0x8000 != 0 {
						t.mq.a = a
						t.mq.c -= st.qe << 16
						bit = int(st.mps)
					} else {
						bit = t.mq.decodeSlow(cx)
					}
				}
				if bit != 0 {
					var neg bool
					if raw {
						neg = t.raw.bit() != 0
					} else {
						neg = t.decodeSign(f)
					}
					t.setSig(idx, neg)
					t.data[y*w+x] = one
				}
				t.flags[idx] |= fVisit
			}
		}
	}
}

func (t *t1Decoder) refPass(bpno uint, raw bool) {
	half := int32(1) << bpno
	w, h, s := t.w, t.h, t.stride
	for y0 := 0; y0 < h; y0 += 4 {
		ymax := min(y0+4, h)
		full := ymax-y0 == 4
		for x := 0; x < w; x++ {
			idx := (y0+1)*s + x + 1
			if full {
				fl := t.flags[idx : idx+3*s+1]
				if (fl[0]|fl[s]|fl[2*s]|fl[3*s])&fSig == 0 {
					continue
				}
			}
			for y := y0; y < ymax; y, idx = y+1, idx+s {
				f := t.flags[idx]
				if f&(fSig|fVisit) != fSig {
					continue
				}
				var bit int
				if raw {
					bit = t.raw.bit()
				} else {
					if t.vsc && y == y0+3 {
						f &= fVSCMask
					}
					ctx := 14
					if f&fRefined != 0 {
						ctx = 16
					} else if f&fNbMask != 0 {
						ctx = 15
					}
					cx := &t.ctx[ctx]
					st := &mqTable[*cx]
					if a := t.mq.a - st.qe; t.mq.c>>16 >= st.qe && a&0x8000 != 0 {
						t.mq.a = a
						t.mq.c -= st.qe << 16
						bit = int(st.mps)
					} else {
						bit = t.mq.decodeSlow(cx)
					}
				}
				if bit != 0 {
					t.data[y*w+x] += half
				} else {
					t.data[y*w+x] -= half
				}
				t.flags[idx] |= fRefined
			}
		}
	}
}

func (t *t1Decoder) cleanupPass(bpno uint) {
	one := int32(3) << bpno
	w, h, s := t.w, t.h, t.stride
	for y0 := 0; y0 < h; y0 += 4 {
		ymax := min(y0+4, h)
		for x := 0; x < w; x++ {
			idx0 := (y0+1)*s + x + 1
			y := y0
			if y0+4 <= h {
				f3 := t.flags[idx0+3*s]
				if t.vsc {
					f3 &= fVSCMask
				}
				if (t.flags[idx0]|t.flags[idx0+s]|t.flags[idx0+2*s]|f3)&(fSig|fVisit|fNbMask) == 0 {
					st := &mqTable[t.ctx[ctxRL]]
					if a := t.mq.a - st.qe; t.mq.c>>16 >= st.qe && a&0x8000 != 0 {
						t.mq.a = a
						t.mq.c -= st.qe << 16
						if st.mps == 0 {
							continue
						}
					} else if t.mq.decodeSlow(&t.ctx[ctxRL]) == 0 {
						continue
					}
					r := t.mq.decode(&t.ctx[ctxUni]) << 1
					r |= t.mq.decode(&t.ctx[ctxUni])
					y = y0 + r
					idx := idx0 + r*s
					f := t.flags[idx]
					if t.vsc && r == 3 {
						f &= fVSCMask
					}
					t.setSig(idx, t.decodeSign(f))
					t.data[y*w+x] = one
					y++
				}
			}
			for idx := idx0 + (y-y0)*s; y < ymax; y, idx = y+1, idx+s {
				f := t.flags[idx]
				if f&(fSig|fVisit) == 0 {
					if t.vsc && y == y0+3 {
						f &= fVSCMask
					}
					cx := &t.ctx[t.zc[f&fNbMask]]
					st := &mqTable[*cx]
					var bit int
					if a := t.mq.a - st.qe; t.mq.c>>16 >= st.qe && a&0x8000 != 0 {
						t.mq.a = a
						t.mq.c -= st.qe << 16
						bit = int(st.mps)
					} else {
						bit = t.mq.decodeSlow(cx)
					}
					if bit != 0 {
						t.setSig(idx, t.decodeSign(f))
						t.data[y*w+x] = one
					}
				}
				t.flags[idx] &^= fVisit
			}
		}
	}
}

// decodeBlock runs the coding passes of cb into t.data (doubled magnitude
// units: bit-plane p of the magnitude is at bit p+1, with a reconstruction
// half-bit below the last decoded plane) and t.flags (signs). numbps is
// the number of magnitude bit-planes to decode. It returns the number of
// passes actually executed.
func (t *t1Decoder) decodeBlock(cb *codeblock, w, h int, orient int, style int, numbps int) int {
	t.w, t.h, t.stride = w, h, w+2
	n := (w + 2) * (h + 2)
	if cap(t.flags) < n {
		t.flags = make([]uint32, n)
	}
	t.flags = t.flags[:n]
	clear(t.flags)
	if cap(t.data) < w*h {
		t.data = make([]int32, w*h)
	}
	t.data = t.data[:w*h]
	clear(t.data)
	t.vsc = style&cbVSC != 0
	t.zc = &zcLUT[orient]
	t.resetCtx()

	total := min(cb.passes, 3*numbps-2)
	bpno := numbps - 1
	ptype := 2 // cleanup first
	seg, segLeft, off := -1, 0, 0
	raw := false
	done := 0
	for pass := 0; pass < total && bpno >= 0; pass++ {
		if segLeft == 0 {
			seg++
			if seg >= len(cb.segs) {
				break
			}
			sl := cb.segs[seg].length
			end := min(off+sl, len(cb.data))
			d := cb.data[min(off, end):end]
			off += sl
			segLeft = cb.segs[seg].passes
			if segLeft == 0 {
				pass--
				continue
			}
			raw = style&cbBypass != 0 && pass >= 10 && ptype != 2
			if raw {
				t.raw.init(d)
			} else {
				t.mq.init(d)
			}
		}
		switch ptype {
		case 0:
			t.sigPass(uint(bpno), raw)
		case 1:
			t.refPass(uint(bpno), raw)
		case 2:
			t.cleanupPass(uint(bpno))
			if style&cbSegSym != 0 {
				for i := 0; i < 4; i++ {
					t.mq.decode(&t.ctx[ctxUni])
				}
			}
		}
		done++
		if style&cbReset != 0 {
			t.resetCtx()
		}
		segLeft--
		ptype++
		if ptype == 3 {
			ptype = 0
			bpno--
		}
		// Truncated data: once a segment has been exhausted for a while,
		// further passes only decode noise.
		if (raw && t.raw.over > 4) || (!raw && t.mq.over > 4) {
			if segLeft > 0 {
				break
			}
		}
	}
	return done
}
