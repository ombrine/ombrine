// Package jpeg is a from-scratch JPEG decoder: baseline and progressive
// Huffman-coded, 8-bit precision, any legal sampling factors, restart
// markers, grayscale/YCbCr/RGB/CMYK/YCCK, with libjpeg-style fancy
// upsampling. It is written for untrusted input: all sizes are checked
// against limits before allocation and no input causes a panic or an
// unbounded loop.
package jpeg

import (
	"image"
	"image/color"

	"browser/imagecodec/internal/common"
)

// zigzag[k] is the natural-order index of the k-th coefficient in zigzag
// order.
var zigzag = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

const (
	maxScans = 1000
	// Work budget: every block decode costs the number of coefficient
	// positions its scan covers (64 for sequential scans). The total is
	// capped at visitFactor full-spectrum passes over every block of the
	// image, which bounds CPU for pathological progressive files made of
	// many cheap scans. Real files need about 2 passes (libjpeg's default
	// progressive script) and at most a handful.
	visitFactor = 16
	// seqVisitFactor is the budget for sequential (non-progressive) files,
	// in which every component is coded by exactly one scan: a single pass
	// is all a legitimate file needs, and a sequential block is the most
	// expensive kind (up to 63 Huffman symbols plus an IDCT), so repeated
	// scans over the same components are not given 16 passes.
	seqVisitFactor = 2
	// minBlockVisits is the least a block decode is charged: entering a
	// block costs about as much as visiting this many coefficients, however
	// narrow the scan's spectral band is. Without it, DC scans and
	// one-coefficient AC scans made of EOB runs were charged 1/64 of a block
	// and ~1000 of them (maxScans) could each walk the whole image.
	minBlockVisits = 8
)

type colorSpace int

const (
	csGray colorSpace = iota
	csYCbCr
	csRGB
	csCMYK
	csYCCK
)

type component struct {
	id       uint8
	h, v     int
	tq       int
	bpl, bpc int // blocks per line / column in the MCU-padded plane
	cw, ch   int // real component size in samples
	quant    [64]int32
	latched  bool
	coef     []int16 // progressive coefficients, natural order per block
	plane    []byte
	stride   int
	dcPred   int32
	td, ta   int
}

type decoder struct {
	data []byte
	opts common.Options

	w, h        int
	comps       []component
	progressive bool
	sofSeen     bool
	hmax, vmax  int
	mcux, mcuy  int

	qt        [4][64]int32 // natural order
	qtDefined [4]bool
	dc, ac    [4]huffTable

	ri             int
	adobe          bool
	adobeTransform int
	jfif           bool

	allocated   bool
	scans       int
	visits      int64
	visitBudget int64
	eobrun      int32
	br          bitReader
	blk         [64]int32
}

func (d *decoder) errTrunc(what string) error {
	return common.Errorf(common.ErrTruncated, "jpeg: %s", what)
}

// nextMarker finds the next marker at or after pos, skipping garbage and
// fill bytes. It returns the marker code, the position of its 0xFF byte,
// and ok=false at end of data.
func nextMarker(data []byte, pos int) (m byte, at int, ok bool) {
	for pos < len(data) {
		if data[pos] != 0xFF {
			pos++
			continue
		}
		for pos+1 < len(data) && data[pos+1] == 0xFF {
			pos++
		}
		if pos+1 >= len(data) {
			return 0, 0, false
		}
		if m := data[pos+1]; m != 0 {
			return m, pos, true
		}
		pos += 2
	}
	return 0, 0, false
}

func (d *decoder) parseSOF(seg []byte, m byte) error {
	if d.sofSeen {
		return common.Errorf(common.ErrFormat, "jpeg: multiple SOF markers")
	}
	if len(seg) < 6 {
		return common.Errorf(common.ErrFormat, "jpeg: short SOF")
	}
	if seg[0] != 8 {
		return common.Errorf(common.ErrUnsupported, "jpeg: %d-bit precision", seg[0])
	}
	d.h = int(seg[1])<<8 | int(seg[2])
	d.w = int(seg[3])<<8 | int(seg[4])
	nf := int(seg[5])
	switch nf {
	case 1, 3, 4:
	case 0:
		return common.Errorf(common.ErrFormat, "jpeg: no components")
	default:
		return common.Errorf(common.ErrUnsupported, "jpeg: %d components", nf)
	}
	if len(seg) < 6+3*nf {
		return common.Errorf(common.ErrFormat, "jpeg: short SOF")
	}
	if err := common.CheckDims(d.w, d.h, d.opts.Limits); err != nil {
		return err
	}
	d.comps = make([]component, nf)
	d.hmax, d.vmax = 1, 1
	for i := 0; i < nf; i++ {
		c := &d.comps[i]
		c.id = seg[6+3*i]
		c.h = int(seg[7+3*i] >> 4)
		c.v = int(seg[7+3*i] & 15)
		c.tq = int(seg[8+3*i])
		if c.h < 1 || c.h > 4 || c.v < 1 || c.v > 4 {
			return common.Errorf(common.ErrFormat, "jpeg: bad sampling factors %dx%d", c.h, c.v)
		}
		if c.tq > 3 {
			return common.Errorf(common.ErrFormat, "jpeg: bad quant table index %d", c.tq)
		}
		for j := 0; j < i; j++ {
			if d.comps[j].id == c.id {
				return common.Errorf(common.ErrFormat, "jpeg: duplicate component id %d", c.id)
			}
		}
		if c.h > d.hmax {
			d.hmax = c.h
		}
		if c.v > d.vmax {
			d.vmax = c.v
		}
	}
	if nf == 1 {
		// A single-component image is always non-interleaved; its
		// sampling factors are irrelevant.
		d.comps[0].h, d.comps[0].v = 1, 1
		d.hmax, d.vmax = 1, 1
	}
	d.mcux = (d.w + 8*d.hmax - 1) / (8 * d.hmax)
	d.mcuy = (d.h + 8*d.vmax - 1) / (8 * d.vmax)
	for i := range d.comps {
		c := &d.comps[i]
		c.cw = (d.w*c.h + d.hmax - 1) / d.hmax
		c.ch = (d.h*c.v + d.vmax - 1) / d.vmax
		c.bpl = d.mcux * c.h
		c.bpc = d.mcuy * c.v
	}
	d.progressive = m == 0xC2
	d.sofSeen = true
	return nil
}

func (d *decoder) parseDHT(seg []byte) error {
	for len(seg) > 0 {
		if len(seg) < 17 {
			return common.Errorf(common.ErrFormat, "jpeg: short DHT")
		}
		tc, th := seg[0]>>4, seg[0]&15
		if tc > 1 || th > 3 {
			return common.Errorf(common.ErrFormat, "jpeg: bad DHT class/id")
		}
		var counts [16]int
		total := 0
		for i := 0; i < 16; i++ {
			counts[i] = int(seg[1+i])
			total += counts[i]
		}
		if total > 256 || len(seg) < 17+total {
			return common.Errorf(common.ErrFormat, "jpeg: bad DHT length")
		}
		t := &d.dc[th]
		if tc == 1 {
			t = &d.ac[th]
		}
		if err := t.build(counts, seg[17:17+total], tc == 0); err != nil {
			return err
		}
		seg = seg[17+total:]
	}
	return nil
}

func (d *decoder) parseDQT(seg []byte) error {
	for len(seg) > 0 {
		pq, tq := seg[0]>>4, seg[0]&15
		if pq > 1 || tq > 3 {
			return common.Errorf(common.ErrFormat, "jpeg: bad DQT")
		}
		n := 64
		if pq == 1 {
			n = 128
		}
		if len(seg) < 1+n {
			return common.Errorf(common.ErrFormat, "jpeg: short DQT")
		}
		for k := 0; k < 64; k++ {
			var v int32
			if pq == 0 {
				v = int32(seg[1+k])
			} else {
				v = int32(seg[1+2*k])<<8 | int32(seg[2+2*k])
			}
			d.qt[tq][zigzag[k]] = v
		}
		d.qtDefined[tq] = true
		seg = seg[1+n:]
	}
	return nil
}

func (d *decoder) parseAPP(m byte, seg []byte) {
	switch m {
	case 0xE0:
		if len(seg) >= 5 && string(seg[:5]) == "JFIF\x00" {
			d.jfif = true
		}
	case 0xEE:
		if len(seg) >= 12 && string(seg[:5]) == "Adobe" {
			d.adobe = true
			d.adobeTransform = int(seg[11])
		}
	}
}

func (d *decoder) colorSpace() colorSpace {
	switch len(d.comps) {
	case 1:
		return csGray
	case 3:
		if d.jfif {
			return csYCbCr
		}
		if d.adobe {
			if d.adobeTransform == 0 {
				return csRGB
			}
			return csYCbCr
		}
		if d.comps[0].id == 'R' && d.comps[1].id == 'G' && d.comps[2].id == 'B' {
			return csRGB
		}
		return csYCbCr
	default:
		// As libjpeg-turbo (jdapimin.c): Adobe transform 0 is CMYK, 2 is
		// YCCK and any other value is assumed to be YCCK.
		if d.adobe && d.adobeTransform != 0 {
			return csYCCK
		}
		return csCMYK
	}
}

// run parses the stream. With configOnly it stops after the SOF.
func (d *decoder) run(configOnly bool) error {
	data := d.data
	if len(data) < 2 {
		return d.errTrunc("missing SOI")
	}
	if data[0] != 0xFF || data[1] != 0xD8 {
		return common.Errorf(common.ErrFormat, "jpeg: missing SOI marker")
	}
	pos := 2
	for {
		m, at, ok := nextMarker(data, pos)
		if !ok {
			if configOnly || !d.allocated {
				return d.errTrunc("unexpected end of data")
			}
			return d.errTrunc("missing EOI")
		}
		pos = at + 2
		switch {
		case m == 0xD9: // EOI
			if configOnly {
				return common.Errorf(common.ErrFormat, "jpeg: no SOF before EOI")
			}
			return nil
		case m >= 0xD0 && m <= 0xD7, m == 0x01, m == 0xD8:
			continue // parameterless markers
		}
		if pos+2 > len(data) {
			return d.errTrunc("marker length")
		}
		l := int(data[pos])<<8 | int(data[pos+1])
		if l < 2 {
			return common.Errorf(common.ErrFormat, "jpeg: bad marker length")
		}
		if pos+l > len(data) {
			return d.errTrunc("marker segment")
		}
		seg := data[pos+2 : pos+l]
		pos += l
		var err error
		switch m {
		case 0xC0, 0xC1, 0xC2:
			if err = d.parseSOF(seg, m); err == nil && configOnly {
				return nil
			}
		case 0xC3, 0xC5, 0xC6, 0xC7:
			err = common.Errorf(common.ErrUnsupported, "jpeg: lossless/hierarchical JPEG (SOF%d)", m-0xC0)
		case 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF:
			err = common.Errorf(common.ErrUnsupported, "jpeg: arithmetic coding (SOF%d)", m-0xC0)
		case 0xC4:
			err = d.parseDHT(seg)
		case 0xDB:
			err = d.parseDQT(seg)
		case 0xDD:
			if len(seg) < 2 {
				err = common.Errorf(common.ErrFormat, "jpeg: short DRI")
			} else {
				d.ri = int(seg[0])<<8 | int(seg[1])
			}
		case 0xDA:
			if configOnly || !d.sofSeen {
				return common.Errorf(common.ErrFormat, "jpeg: SOS before SOF")
			}
			pos, err = d.scan(seg, pos)
		default:
			if m >= 0xE0 && m <= 0xEF {
				d.parseAPP(m, seg)
			}
		}
		if err != nil {
			return err
		}
	}
}

func (d *decoder) allocate() error {
	var total int64
	for i := range d.comps {
		c := &d.comps[i]
		c.stride = c.bpl * 8
		n, ok := common.MulSize(c.bpl, c.bpc, 64)
		if !ok {
			return common.Errorf(common.ErrLimit, "jpeg: plane too large")
		}
		total += int64(n)
	}
	// Every padded plane is at most (w+8*hmax)*(h+8*vmax) samples; still,
	// bound the sum to a sane multiple of the pixel limit.
	if total > 4*d.opts.Limits.MaxPixels+(1<<20) {
		return common.Errorf(common.ErrLimit, "jpeg: component planes too large")
	}
	for i := range d.comps {
		c := &d.comps[i]
		n := c.bpl * c.bpc * 64
		if d.progressive {
			c.coef = make([]int16, n)
		} else {
			c.plane = make([]byte, n)
			for j := range c.plane {
				c.plane[j] = 128
			}
		}
	}
	factor := int64(visitFactor)
	if !d.progressive {
		factor = seqVisitFactor
	}
	d.visitBudget = factor*total + 1<<20
	d.allocated = true
	return nil
}

// scan parses an SOS header and decodes the following entropy-coded
// segment. It returns the position from which to search for the next
// marker.
func (d *decoder) scan(seg []byte, pos int) (int, error) {
	if len(seg) < 1 {
		return pos, common.Errorf(common.ErrFormat, "jpeg: short SOS")
	}
	ns := int(seg[0])
	if ns < 1 || ns > 4 || len(seg) < 1+2*ns+3 {
		return pos, common.Errorf(common.ErrFormat, "jpeg: bad SOS")
	}
	d.scans++
	if d.scans > maxScans {
		return pos, common.Errorf(common.ErrLimit, "jpeg: more than %d scans", maxScans)
	}
	var sc [4]*component
	for i := 0; i < ns; i++ {
		id := seg[1+2*i]
		tdta := seg[2+2*i]
		var c *component
		for j := range d.comps {
			if d.comps[j].id == id {
				c = &d.comps[j]
				break
			}
		}
		if c == nil {
			return pos, common.Errorf(common.ErrFormat, "jpeg: unknown component %d in SOS", id)
		}
		for j := 0; j < i; j++ {
			if sc[j] == c {
				return pos, common.Errorf(common.ErrFormat, "jpeg: duplicate component in SOS")
			}
		}
		c.td, c.ta = int(tdta>>4), int(tdta&15)
		if c.td > 3 || c.ta > 3 {
			return pos, common.Errorf(common.ErrFormat, "jpeg: bad Huffman table selector")
		}
		sc[i] = c
	}
	ss := int(seg[1+2*ns])
	se := int(seg[2+2*ns])
	ah := uint(seg[3+2*ns] >> 4)
	al := uint(seg[3+2*ns] & 15)
	comps := sc[:ns]

	if ns > 1 {
		blocks := 0
		for _, c := range comps {
			blocks += c.h * c.v
		}
		if blocks > 10 {
			return pos, common.Errorf(common.ErrFormat, "jpeg: too many blocks per MCU")
		}
	}

	if d.progressive {
		if ss > 63 || se > 63 || ss > se || ah > 13 || al > 13 {
			return pos, common.Errorf(common.ErrFormat, "jpeg: bad progressive scan parameters")
		}
		if ss == 0 && se != 0 {
			return pos, common.Errorf(common.ErrFormat, "jpeg: DC scan with AC coefficients")
		}
		if ss > 0 && ns != 1 {
			return pos, common.Errorf(common.ErrFormat, "jpeg: interleaved AC scan")
		}
	} else {
		ss, se, ah, al = 0, 63, 0, 0
	}

	// Check the needed tables exist and latch quantization tables.
	for _, c := range comps {
		if !c.latched {
			if !d.qtDefined[c.tq] {
				return pos, common.Errorf(common.ErrFormat, "jpeg: missing quantization table %d", c.tq)
			}
			c.quant = d.qt[c.tq]
			c.latched = true
		}
		needDC := ss == 0 && ah == 0
		needAC := se > 0
		if needDC && !d.dc[c.td].defined {
			return pos, common.Errorf(common.ErrFormat, "jpeg: missing DC Huffman table %d", c.td)
		}
		if needAC && !d.ac[c.ta].defined {
			return pos, common.Errorf(common.ErrFormat, "jpeg: missing AC Huffman table %d", c.ta)
		}
	}

	if !d.allocated {
		if err := d.allocate(); err != nil {
			return pos, err
		}
	}

	for _, c := range comps {
		c.dcPred = 0
	}
	d.eobrun = 0
	br := &d.br
	br.reset(d.data, pos)

	// Iterate MCUs.
	var mcusX, mcusY int
	if ns == 1 {
		c := comps[0]
		mcusX = (c.cw + 7) / 8
		mcusY = (c.ch + 7) / 8
	} else {
		mcusX, mcusY = d.mcux, d.mcuy
	}
	expectRST := 0
	total := mcusX * mcusY
	for mcu := 0; mcu < total; mcu++ {
		if d.ri > 0 && mcu > 0 && mcu%d.ri == 0 {
			st, err := d.restart(&expectRST, comps)
			if err != nil {
				return br.resumePos(), err
			}
			if st == rstEndOfScan {
				break
			}
			if st == rstNoData {
				// The restart marker for this interval is missing: leave
				// its MCUs untouched (as libjpeg does) and resynchronize at
				// the next interval.
				mcu += d.ri - 1
				continue
			}
		}
		mx, my := mcu%mcusX, mcu/mcusX
		if ns == 1 {
			if err := d.block(comps[0], mx, my, ss, se, ah, al); err != nil {
				return br.resumePos(), err
			}
		} else {
			for _, c := range comps {
				for by := 0; by < c.v; by++ {
					for bx := 0; bx < c.h; bx++ {
						if err := d.block(c, mx*c.h+bx, my*c.v+by, ss, se, ah, al); err != nil {
							return br.resumePos(), err
						}
					}
				}
			}
		}
		if !br.overrun {
			continue
		}
		if br.eof {
			return br.resumePos(), d.errTrunc("entropy-coded data ends early")
		}
		// The entropy-coded data ended at a marker before the scan was
		// complete, and this MCU was (partly) decoded from zero padding.
		// Nothing but padding can follow until a restart marker is
		// consumed, so do not "decode" the remaining MCUs from it: that
		// would let a few bytes of input (an SOS header directly followed
		// by another marker) buy a walk over the whole image. Like libjpeg
		// (insufficient_data), leave them untouched.
		if d.ri == 0 {
			break
		}
		mcu += d.ri - 1 - mcu%d.ri // resume at the next restart boundary
	}
	return br.resumePos(), nil
}

// resumePos is where marker scanning resumes after a scan.
func (br *bitReader) resumePos() int {
	if br.pos > len(br.data) {
		return len(br.data)
	}
	return br.pos
}

// Outcome of a restart interval boundary.
const (
	rstOK        = iota // restart marker consumed; entropy-coded data follows
	rstNoData           // a later restart marker is pending: this interval has no data
	rstEndOfScan        // a non-restart marker is pending: the scan has no more data
)

// restart handles a restart interval boundary with libjpeg's resync
// strategy.
func (d *decoder) restart(expect *int, comps []*component) (int, error) {
	br := &d.br
	br.acc, br.n, br.pad, br.overrun = 0, 0, 0, false
	pos := br.pos
	state := rstOK
	for {
		m, at, ok := nextMarker(br.data, pos)
		if !ok {
			br.eof = true
			br.pos = len(br.data)
			return rstOK, d.errTrunc("missing restart marker")
		}
		action := 1
		switch {
		case m < 0xC0:
			action = 2
		case m < 0xD0 || m > 0xD7:
			action = 3
		case m == byte(0xD0+(*expect+1)&7) || m == byte(0xD0+(*expect+2)&7):
			action = 3
		case m == byte(0xD0+(*expect+7)&7) || m == byte(0xD0+(*expect+6)&7):
			action = 2
		}
		if action == 2 {
			pos = at + 2
			continue
		}
		if action == 1 {
			br.pos = at + 2
			br.marker = false
		} else {
			// Leave the marker unread. Until it is consumed the bit reader
			// can only supply padding, so the caller skips the MCUs
			// instead of decoding them: one interval for a restart marker
			// that is ahead of the expected one, the rest of the scan for
			// any other marker (no restart marker can precede it).
			br.pos = at
			br.marker = true
			state = rstNoData
			if m < 0xD0 || m > 0xD7 {
				state = rstEndOfScan
			}
		}
		br.eof = false
		break
	}
	*expect = (*expect + 1) & 7
	for _, c := range comps {
		c.dcPred = 0
	}
	d.eobrun = 0
	return state, nil
}

// block decodes one 8x8 block of component c at block coordinates (bx,
// by).
func (d *decoder) block(c *component, bx, by, ss, se int, ah, al uint) error {
	if bx >= c.bpl || by >= c.bpc {
		// Outside the plane: cannot happen with consistent geometry.
		return common.Errorf(common.ErrFormat, "jpeg: block out of range")
	}
	if n := se - ss + 1; n > minBlockVisits {
		d.visits += int64(n)
	} else {
		d.visits += minBlockVisits
	}
	if d.visits > d.visitBudget {
		return common.Errorf(common.ErrLimit, "jpeg: decode work budget exceeded")
	}
	br := &d.br
	if !d.progressive {
		blk := &d.blk
		*blk = [64]int32{}
		s := br.decode(&d.dc[c.td])
		c.dcPred += br.receiveExtend(uint(s))
		blk[0] = c.dcPred * c.quant[0]
		act := &d.ac[c.ta]
		for k := 1; k < 64; k++ {
			rs := br.decode(act)
			r, s := rs>>4, uint(rs&15)
			if s == 0 {
				if r != 15 {
					break
				}
				k += 15
				continue
			}
			k += r
			if k > 63 {
				break
			}
			z := zigzag[k]
			blk[z] = br.receiveExtend(s) * c.quant[z]
		}
		off := by*8*c.stride + bx*8
		if off < 0 || off+7*c.stride+8 > len(c.plane) {
			return common.Errorf(common.ErrFormat, "jpeg: block out of range")
		}
		idct8x8(blk, c.plane[off:], c.stride)
		return nil
	}

	idx := (by*c.bpl + bx) * 64
	if idx < 0 || idx+64 > len(c.coef) {
		return common.Errorf(common.ErrFormat, "jpeg: block out of range")
	}
	coef := c.coef[idx : idx+64 : idx+64]
	if ss == 0 {
		// DC scan.
		if ah == 0 {
			s := br.decode(&d.dc[c.td])
			c.dcPred += br.receiveExtend(uint(s))
			coef[0] = int16(c.dcPred << al)
		} else if br.bit() {
			coef[0] |= int16(1) << al
		}
		return nil
	}
	act := &d.ac[c.ta]
	if ah == 0 {
		// AC first pass.
		if d.eobrun > 0 {
			d.eobrun--
			return nil
		}
		for k := ss; k <= se; k++ {
			rs := br.decode(act)
			r, s := rs>>4, uint(rs&15)
			if s == 0 {
				if r < 15 {
					d.eobrun = int32(1) << uint(r)
					if r > 0 {
						d.eobrun += br.bits(uint(r))
					}
					d.eobrun--
					break
				}
				k += 15
				continue
			}
			k += r
			if k > 63 {
				break
			}
			coef[zigzag[k]] = int16(br.receiveExtend(s) << al)
		}
		return nil
	}
	// AC refinement pass.
	p1 := int16(1) << al
	m1 := int16(-1) << al
	k := ss
	if d.eobrun == 0 {
		for ; k <= se; k++ {
			rs := br.decode(act)
			r, s := rs>>4, rs&15
			var val int16
			if s != 0 {
				if br.bit() {
					val = p1
				} else {
					val = m1
				}
			} else if r != 15 {
				d.eobrun = int32(1) << uint(r)
				if r > 0 {
					d.eobrun += br.bits(uint(r))
				}
				break
			}
			for k <= se {
				z := zigzag[k]
				if coef[z] != 0 {
					if br.bit() && coef[z]&p1 == 0 {
						if coef[z] >= 0 {
							coef[z] += p1
						} else {
							coef[z] += m1
						}
					}
				} else {
					r--
					if r < 0 {
						break
					}
				}
				k++
			}
			if val != 0 && k <= 63 {
				coef[zigzag[k]] = val
			}
		}
	}
	if d.eobrun > 0 {
		for ; k <= se; k++ {
			z := zigzag[k]
			if coef[z] != 0 {
				if br.bit() && coef[z]&p1 == 0 {
					if coef[z] >= 0 {
						coef[z] += p1
					} else {
						coef[z] += m1
					}
				}
			}
		}
		d.eobrun--
	}
	return nil
}

// finish runs the IDCT for progressive images and produces the output
// image.
func (d *decoder) finish() image.Image {
	if d.progressive {
		for i := range d.comps {
			c := &d.comps[i]
			c.stride = c.bpl * 8
			c.plane = make([]byte, len(c.coef))
			blk := &d.blk
			for by := 0; by < c.bpc; by++ {
				for bx := 0; bx < c.bpl; bx++ {
					idx := (by*c.bpl + bx) * 64
					co := c.coef[idx : idx+64 : idx+64]
					for k := 0; k < 64; k++ {
						blk[k] = int32(co[k]) * c.quant[k]
					}
					off := by*8*c.stride + bx*8
					idct8x8(blk, c.plane[off:], c.stride)
				}
			}
			c.coef = nil
		}
	}
	return d.convert()
}

func newDecoder(data []byte, o common.Options) *decoder {
	o = o.Norm()
	return &decoder{data: data, opts: o}
}

// DecodeConfig parses the header up to the frame header.
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	d := newDecoder(data, o)
	if err := d.run(true); err != nil {
		return image.Config{}, err
	}
	var cm color.Model = color.RGBAModel
	if len(d.comps) == 1 {
		cm = color.GrayModel
	}
	return image.Config{ColorModel: cm, Width: d.w, Height: d.h}, nil
}

// Decode decodes a JPEG image. On truncated input it returns the partial
// image together with an error wrapping common.ErrTruncated.
func Decode(data []byte, o common.Options) (image.Image, error) {
	d := newDecoder(data, o)
	err := d.run(false)
	if !d.allocated {
		if err == nil {
			err = common.Errorf(common.ErrFormat, "jpeg: no image data")
		}
		return nil, err
	}
	img := d.finish()
	return img, err
}

// DecodeAll returns the image as a single-frame animation.
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	img, err := Decode(data, o)
	if img == nil {
		return nil, err
	}
	return common.SingleFrame(img), err
}

// Orientation returns the EXIF orientation (1..8) stored in an APP1 Exif
// segment, or 1 if there is none.
func Orientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	pos := 2
	for i := 0; i < 1000; i++ {
		m, at, ok := nextMarker(data, pos)
		if !ok {
			return 1
		}
		pos = at + 2
		if m == 0xD9 || m == 0xDA {
			return 1
		}
		if (m >= 0xD0 && m <= 0xD7) || m == 0x01 || m == 0xD8 {
			continue
		}
		if pos+2 > len(data) {
			return 1
		}
		l := int(data[pos])<<8 | int(data[pos+1])
		if l < 2 || pos+l > len(data) {
			return 1
		}
		seg := data[pos+2 : pos+l]
		pos += l
		if m == 0xE1 && len(seg) >= 6 && string(seg[:6]) == "Exif\x00\x00" {
			return common.ExifOrientation(seg)
		}
	}
	return 1
}
