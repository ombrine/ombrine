package jpx

import (
	"bytes"
	"fmt"
)

// Codestream markers (ISO/IEC 15444-1 Annex A).
const (
	mSOC = 0xff4f
	mSIZ = 0xff51
	mCOD = 0xff52
	mCOC = 0xff53
	mQCD = 0xff5c
	mQCC = 0xff5d
	mRGN = 0xff5e
	mPOC = 0xff5f
	mPPM = 0xff60
	mPPT = 0xff61
	mSOT = 0xff90
	mSOP = 0xff91
	mEPH = 0xff92
	mSOD = 0xff93
	mEOC = 0xffd9
	// TLM, PLM, PLT, CRG, COM, CAP, CPF and unknown segments are skipped.
)

// Code-block style flags (Table A.19).
const (
	cbBypass  = 0x01
	cbReset   = 0x02
	cbTermAll = 0x04
	cbVSC     = 0x08
	cbPredict = 0x10
	cbSegSym  = 0x20
	cbHT      = 0x40
)

// Progression orders.
const (
	progLRCP = iota
	progRLCP
	progRPCL
	progPCRL
	progCPRL
)

const maxPOCs = 256

type compSiz struct {
	prec   int
	signed bool
	dx, dy int64
}

// sizInfo is the SIZ marker. Reference grid coordinates are kept in int64.
type sizInfo struct {
	x1, y1, x0, y0   int64 // Xsiz, Ysiz, XOsiz, YOsiz
	tw, th, tx0, ty0 int64 // XTsiz, YTsiz, XTOsiz, YTOsiz
	ntx, nty         int
	comps            []compSiz
}

type stepSize struct{ exp, mant int }

// compStyle is the coding (COD/COC), quantisation (QCD/QCC) and ROI (RGN)
// parameters of one component in one tile.
type compStyle struct {
	levels     int
	xcb, ycb   uint // log2 of the nominal code-block size
	cbStyle    int
	reversible bool
	precincts  [MaxLevels + 1]uint8 // PPx | PPy<<4 per resolution

	qstyle int // 0 none, 1 scalar derived, 2 scalar expounded
	guard  int
	steps  []stepSize

	roiShift int
}

type pocEntry struct{ rs, cs, lye, re, ce, order int }

// headerState is the set of coding parameters in force for a tile.
type headerState struct {
	order, layers, mct int
	sop, eph           bool
	comps              []compStyle
	pocs               []pocEntry
	haveCOD, haveQCD   bool
}

// headerMarkers collects the marker segments of a main or tile header so
// they can be applied in precedence order regardless of their order in
// the stream.
type headerMarkers struct {
	cod              []byte
	qcd              []byte
	cocs, qccs, rgns [][]byte
	pocs             [][]byte
}

type tileInfo struct {
	parts [][]byte // tile-part bodies (after SOD), in codestream order
	ppt   []byte   // concatenated PPT packet headers (or nil)
	ppm   []byte   // concatenated PPM packet headers for this tile (or nil)
	hm    headerMarkers
}

type codestream struct {
	siz   sizInfo
	main  headerState
	tiles []*tileInfo // nil entries for tiles without tile-parts
	ppm   bool
}

func ceilDiv(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	q := a / b
	if a%b != 0 && (a > 0) == (b > 0) {
		q++
	}
	return q
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// ceilShift is ceil(a / 2^n) for any sign of a.
func ceilShift(a int64, n uint) int64 { return -((-a) >> n) }

func parseSIZ(seg []byte) (sizInfo, error) {
	var s sizInfo
	if len(seg) < 36 {
		return s, fmt.Errorf("%w: short SIZ", ErrFormat)
	}
	u := func(i int) int64 { return int64(be32(seg[i:])) }
	s.x1, s.y1, s.x0, s.y0 = u(2), u(6), u(10), u(14)
	s.tw, s.th, s.tx0, s.ty0 = u(18), u(22), u(26), u(30)
	nc := be16(seg[34:])
	if s.x1 <= s.x0 || s.y1 <= s.y0 || s.tw == 0 || s.th == 0 ||
		s.tx0 > s.x0 || s.ty0 > s.y0 || s.tx0+s.tw <= s.x0 || s.ty0+s.th <= s.y0 {
		return s, fmt.Errorf("%w: bad SIZ geometry", ErrFormat)
	}
	if nc == 0 {
		return s, fmt.Errorf("%w: no components", ErrFormat)
	}
	if nc > MaxComponents {
		return s, fmt.Errorf("%w: %d components", ErrUnsupported, nc)
	}
	if len(seg) < 36+3*nc {
		return s, fmt.Errorf("%w: short SIZ", ErrFormat)
	}
	s.comps = make([]compSiz, nc)
	for i := range s.comps {
		b := seg[36+3*i:]
		c := &s.comps[i]
		c.signed = b[0]&0x80 != 0
		c.prec = int(b[0]&0x7f) + 1
		c.dx, c.dy = int64(b[1]), int64(b[2])
		if c.dx == 0 || c.dy == 0 || c.prec > 38 {
			return s, fmt.Errorf("%w: bad component %d", ErrFormat, i)
		}
		if c.prec > MaxPrecision {
			return s, fmt.Errorf("%w: %d-bit samples", ErrUnsupported, c.prec)
		}
	}
	if s.x1-s.x0 > maxSide || s.y1-s.y0 > maxSide {
		return s, fmt.Errorf("%w: %dx%d image", ErrLimit, s.x1-s.x0, s.y1-s.y0)
	}
	ntx := ceilDiv(s.x1-s.tx0, s.tw)
	nty := ceilDiv(s.y1-s.ty0, s.th)
	if ntx > MaxTiles || nty > MaxTiles || ntx*nty > MaxTiles {
		return s, fmt.Errorf("%w: %dx%d tiles", ErrLimit, ntx, nty)
	}
	s.ntx, s.nty = int(ntx), int(nty)
	return s, nil
}

// parseSIZOnly reads just the SIZ marker (for DecodeConfig).
func parseSIZOnly(cs []byte) (sizInfo, error) {
	if len(cs) < 6 || !bytes.Equal(cs[:4], socSiz) {
		return sizInfo{}, fmt.Errorf("%w: missing SOC/SIZ", ErrFormat)
	}
	l := be16(cs[4:])
	if l < 2 || 4+l > len(cs) {
		return sizInfo{}, fmt.Errorf("%w: truncated SIZ", ErrFormat)
	}
	return parseSIZ(cs[6 : 4+l])
}

// parseCodestream reads the main header and indexes all tile-parts.
func parseCodestream(data []byte) (*codestream, error) {
	siz, err := parseSIZOnly(data)
	if err != nil {
		return nil, err
	}
	cs := &codestream{siz: siz}
	nc := len(siz.comps)
	p := 4 + be16(data[4:])
	var mm headerMarkers
	var ppm [][]byte
	for {
		if p+2 > len(data) {
			break
		}
		m := be16(data[p:])
		if m == mSOT || m == mEOC {
			break
		}
		if m>>8 != 0xff {
			return nil, fmt.Errorf("%w: bad marker %04x in main header", ErrFormat, m)
		}
		if m >= 0xff30 && m <= 0xff3f {
			p += 2
			continue
		}
		if p+4 > len(data) {
			break
		}
		l := be16(data[p+2:])
		if l < 2 || p+2+l > len(data) {
			return nil, fmt.Errorf("%w: truncated main header", ErrFormat)
		}
		seg := data[p+4 : p+2+l]
		switch m {
		case mCOD:
			mm.cod = seg
		case mCOC:
			mm.cocs = append(mm.cocs, seg)
		case mQCD:
			mm.qcd = seg
		case mQCC:
			mm.qccs = append(mm.qccs, seg)
		case mRGN:
			mm.rgns = append(mm.rgns, seg)
		case mPOC:
			mm.pocs = append(mm.pocs, seg)
		case mPPM:
			if len(seg) > 1 {
				ppm = append(ppm, seg[1:])
			}
		}
		p += 2 + l
	}
	cs.main.comps = make([]compStyle, nc)
	if err := cs.main.apply(&mm, nc); err != nil {
		return nil, err
	}
	if !cs.main.haveCOD || !cs.main.haveQCD {
		return nil, fmt.Errorf("%w: missing COD or QCD", ErrFormat)
	}

	cs.tiles = make([]*tileInfo, siz.ntx*siz.nty)
	cs.ppm = len(ppm) > 0
	ppmData := bytes.Join(ppm, nil)
	ppmPos := 0
	for p+12 <= len(data) {
		if be16(data[p:]) != mSOT || be16(data[p+2:]) != 10 {
			// Damaged Psot: resynchronise on the next plausible SOT.
			q := bytes.Index(data[p:], []byte{0xff, 0x90, 0x00, 0x0a})
			if q < 0 {
				break
			}
			p += q
			continue
		}
		start := p
		isot := be16(data[p+4:])
		psot := int64(be32(data[p+6:]))
		q := p + 12
		var hm headerMarkers
		var ppt [][]byte
		sod := false
		for q+2 <= len(data) {
			m := be16(data[q:])
			if m == mSOD {
				q += 2
				sod = true
				break
			}
			if m>>8 != 0xff || q+4 > len(data) {
				break
			}
			l := be16(data[q+2:])
			if l < 2 || q+2+l > len(data) {
				break
			}
			seg := data[q+4 : q+2+l]
			switch m {
			case mCOD:
				hm.cod = seg
			case mCOC:
				hm.cocs = append(hm.cocs, seg)
			case mQCD:
				hm.qcd = seg
			case mQCC:
				hm.qccs = append(hm.qccs, seg)
			case mRGN:
				hm.rgns = append(hm.rgns, seg)
			case mPOC:
				hm.pocs = append(hm.pocs, seg)
			case mPPT:
				if len(seg) > 1 {
					ppt = append(ppt, seg[1:])
				}
			}
			q += 2 + l
		}
		if !sod {
			break
		}
		end := int64(len(data))
		if psot != 0 {
			end = int64(start) + psot
			if end > int64(len(data)) {
				end = int64(len(data))
			}
		} else if end-2 >= int64(q) && be16(data[end-2:]) == mEOC {
			end -= 2
		}
		if end < int64(q) {
			end = int64(q)
		}
		body := data[q:end]
		var ppmPart []byte
		if cs.ppm {
			if ppmPos+4 <= len(ppmData) {
				n64 := int64(be32(ppmData[ppmPos:]))
				ppmPos += 4
				if rem := int64(len(ppmData) - ppmPos); n64 > rem {
					n64 = rem
				}
				n := int(n64)
				ppmPart = ppmData[ppmPos : ppmPos+n]
				ppmPos += n
			}
		}
		if isot < len(cs.tiles) {
			t := cs.tiles[isot]
			if t == nil {
				t = &tileInfo{}
				cs.tiles[isot] = t
			}
			t.parts = append(t.parts, body)
			t.hm.merge(&hm)
			for _, s := range ppt {
				t.ppt = append(t.ppt, s...)
			}
			if cs.ppm {
				t.ppm = append(t.ppm, ppmPart...)
			}
		}
		if psot == 0 {
			break
		}
		p = int(end)
	}
	return cs, nil
}

// merge adds the markers of a later tile-part header (COD/QCD normally
// only appear in the first one; later ones win if repeated).
func (h *headerMarkers) merge(o *headerMarkers) {
	if o.cod != nil {
		h.cod = o.cod
	}
	if o.qcd != nil {
		h.qcd = o.qcd
	}
	h.cocs = append(h.cocs, o.cocs...)
	h.qccs = append(h.qccs, o.qccs...)
	h.rgns = append(h.rgns, o.rgns...)
	h.pocs = append(h.pocs, o.pocs...)
}

// copyTo copies h into dst, reusing dst's component slice.
func (h *headerState) copyTo(dst *headerState) {
	comps := append(dst.comps[:0], h.comps...)
	*dst = *h
	dst.comps = comps
}

// compIndex reads a component index (1 byte, or 2 when Csiz > 256).
func compIndex(seg []byte, nc int) (int, []byte, bool) {
	if nc > 256 {
		if len(seg) < 2 {
			return 0, nil, false
		}
		return be16(seg), seg[2:], true
	}
	if len(seg) < 1 {
		return 0, nil, false
	}
	return int(seg[0]), seg[1:], true
}

// apply applies collected marker segments in precedence order: COD, then
// COC (per component), QCD, QCC, RGN; POC replaces earlier POCs.
func (h *headerState) apply(m *headerMarkers, nc int) error {
	if m.cod != nil {
		s := m.cod
		if len(s) < 5 {
			return fmt.Errorf("%w: short COD", ErrFormat)
		}
		scod := s[0]
		h.order = int(s[1])
		h.layers = be16(s[2:])
		h.mct = int(s[4])
		h.sop = scod&2 != 0
		h.eph = scod&4 != 0
		if h.order > progCPRL {
			return fmt.Errorf("%w: progression order %d", ErrFormat, h.order)
		}
		if h.layers == 0 {
			return fmt.Errorf("%w: zero layers", ErrFormat)
		}
		var cs compStyle
		if err := parseSPcod(s[5:], scod&1 != 0, &cs); err != nil {
			return err
		}
		for i := range h.comps {
			q := h.comps[i]
			h.comps[i] = cs
			h.comps[i].qstyle, h.comps[i].guard, h.comps[i].steps, h.comps[i].roiShift = q.qstyle, q.guard, q.steps, q.roiShift
		}
		h.haveCOD = true
	}
	for _, s := range m.cocs {
		c, rest, ok := compIndex(s, nc)
		if !ok || len(rest) < 1 {
			return fmt.Errorf("%w: short COC", ErrFormat)
		}
		if c >= nc {
			continue
		}
		cs := h.comps[c]
		if err := parseSPcod(rest[1:], rest[0]&1 != 0, &cs); err != nil {
			return err
		}
		h.comps[c] = cs
	}
	if m.qcd != nil {
		var cs compStyle
		if err := parseQuant(m.qcd, &cs); err != nil {
			return err
		}
		for i := range h.comps {
			h.comps[i].qstyle, h.comps[i].guard, h.comps[i].steps = cs.qstyle, cs.guard, cs.steps
		}
		h.haveQCD = true
	}
	for _, s := range m.qccs {
		c, rest, ok := compIndex(s, nc)
		if !ok {
			return fmt.Errorf("%w: short QCC", ErrFormat)
		}
		if c >= nc {
			continue
		}
		if err := parseQuant(rest, &h.comps[c]); err != nil {
			return err
		}
	}
	for _, s := range m.rgns {
		c, rest, ok := compIndex(s, nc)
		if !ok || len(rest) < 2 {
			return fmt.Errorf("%w: short RGN", ErrFormat)
		}
		if c < nc && rest[0] == 0 {
			h.comps[c].roiShift = int(rest[1])
		}
	}
	if len(m.pocs) > 0 {
		h.pocs = nil
		ew := 7
		if nc > 256 {
			ew = 9
		}
		for _, s := range m.pocs {
			for len(s) >= ew && len(h.pocs) < maxPOCs {
				var e pocEntry
				e.rs = int(s[0])
				if nc > 256 {
					e.cs, e.lye, e.re, e.ce, e.order = be16(s[1:]), be16(s[3:]), int(s[5]), be16(s[6:]), int(s[8])
				} else {
					e.cs, e.lye, e.re, e.ce, e.order = int(s[1]), be16(s[2:]), int(s[4]), int(s[5]), int(s[6])
					if e.ce == 0 {
						e.ce = 256
					}
				}
				if e.order <= progCPRL {
					h.pocs = append(h.pocs, e)
				}
				s = s[ew:]
			}
		}
	}
	return nil
}

func parseSPcod(s []byte, userPrecincts bool, cs *compStyle) error {
	if len(s) < 5 {
		return fmt.Errorf("%w: short SPcod", ErrFormat)
	}
	cs.levels = int(s[0])
	cs.xcb = uint(s[1]&0xf) + 2
	cs.ycb = uint(s[2]&0xf) + 2
	cs.cbStyle = int(s[3])
	if cs.levels > MaxLevels {
		return fmt.Errorf("%w: %d decomposition levels", ErrFormat, cs.levels)
	}
	if cs.xcb > 10 || cs.ycb > 10 || cs.xcb+cs.ycb > 12 {
		return fmt.Errorf("%w: code-block size", ErrFormat)
	}
	if cs.cbStyle&cbHT != 0 {
		return fmt.Errorf("%w: HTJ2K code-blocks", ErrUnsupported)
	}
	switch s[4] {
	case 0:
		cs.reversible = false
	case 1:
		cs.reversible = true
	default:
		return fmt.Errorf("%w: wavelet transform %d", ErrUnsupported, s[4])
	}
	for r := 0; r <= cs.levels; r++ {
		v := uint8(0xff)
		if userPrecincts {
			if 5+r < len(s) {
				v = s[5+r]
			} else {
				v = 0xff // tolerate a short list: maximal precincts
			}
			if r > 0 {
				// PPx/PPy of 0 are only allowed at resolution 0.
				if v&0x0f == 0 {
					v |= 0x01
				}
				if v&0xf0 == 0 {
					v |= 0x10
				}
			}
		}
		cs.precincts[r] = v
	}
	return nil
}

func parseQuant(s []byte, cs *compStyle) error {
	if len(s) < 1 {
		return fmt.Errorf("%w: short QCD/QCC", ErrFormat)
	}
	style := int(s[0] & 0x1f)
	guard := int(s[0] >> 5)
	s = s[1:]
	var steps []stepSize
	switch style {
	case 0:
		for _, b := range s {
			steps = append(steps, stepSize{int(b >> 3), 0})
		}
	case 1, 2:
		for len(s) >= 2 {
			v := be16(s)
			steps = append(steps, stepSize{v >> 11, v & 0x7ff})
			s = s[2:]
			if style == 1 {
				break
			}
		}
	default:
		return fmt.Errorf("%w: quantisation style %d", ErrFormat, style)
	}
	if len(steps) == 0 {
		return fmt.Errorf("%w: empty quantisation table", ErrFormat)
	}
	cs.qstyle, cs.guard, cs.steps = style, guard, steps
	return nil
}
