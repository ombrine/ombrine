package sfnt

import (
	"math"
	"sync"

	"browser/gfx/text/otvar"
)

// CFF (version 1) and CFF2 font-level structures: header, INDEXes, Top,
// Font and Private DICTs, FDSelect, charset (for seac accents) and the
// CFF2 variation store. INDEX entries are located on demand from the
// validated offset array, so nothing is materialized per glyph.

type cffFont struct {
	cff2      bool
	data      view
	numGlyphs int

	charStrings index
	gsubrs      index
	gbias       int

	fds      []fdInfo
	fdSelect view // nil: every glyph uses fds[0]
	fdFormat uint8

	cid       bool
	charset   view // custom charset (CFF1), or nil
	charsetID int  // 0 ISOAdobe, 1 Expert, 2 ExpertSubset, -1 custom

	vstore *otvar.ItemVariationStore // CFF2

	dictBytes int // Private DICT bytes parsed so far (bounded by maxDictBytes)
}

type fdInfo struct {
	subrs   index
	bias    int
	vsindex int
}

// index is a CFF INDEX: count objects whose 1-based offsets (offSize bytes
// each) point into dat.
type index struct {
	count   int
	offSize int
	offs    view
	dat     view
}

// parseIndex parses the INDEX at pos and returns it with the offset just
// past it.
func parseIndex(d view, pos int, cff2 bool) (index, int, error) {
	var ix index
	var count, hdr int
	if cff2 {
		count, hdr = toInt(d.u32(pos)), 4
	} else {
		count, hdr = int(d.u16(pos)), 2
	}
	if !d.has(pos, hdr) || count < 0 {
		return ix, 0, ErrFormat
	}
	if count == 0 {
		return ix, pos + hdr, nil
	}
	if count >= len(d) { // every offset takes at least one byte
		return ix, 0, ErrFormat
	}
	offSize := int(d.u8(pos + hdr))
	if offSize < 1 || offSize > 4 {
		return ix, 0, ErrFormat
	}
	offs, ok := d.sub(pos+hdr+1, (count+1)*offSize)
	if !ok {
		return ix, 0, ErrFormat
	}
	first, last := offs.offN(0, offSize), offs.offN(count*offSize, offSize)
	if first != 1 || last < first {
		return ix, 0, ErrFormat
	}
	datPos := pos + hdr + 1 + (count+1)*offSize
	dat, ok := d.sub(datPos, toInt(last-1))
	if !ok {
		return ix, 0, ErrFormat
	}
	ix = index{count: count, offSize: offSize, offs: offs, dat: dat}
	return ix, datPos + len(dat), nil
}

// get returns object i, validating its offsets.
func (ix *index) get(i int) (view, bool) {
	if i < 0 || i >= ix.count {
		return nil, false
	}
	a := toInt(ix.offs.offN(i*ix.offSize, ix.offSize))
	b := toInt(ix.offs.offN((i+1)*ix.offSize, ix.offSize))
	if a < 1 || b < a {
		return nil, false
	}
	return ix.dat.sub(a-1, b-a)
}

func subrBias(n int) int {
	switch {
	case n < 1240:
		return 107
	case n < 33900:
		return 1131
	}
	return 32768
}

// DICT operators (two-byte operators are 1200+second byte).
const (
	opCharset      = 15
	opCharStrings  = 17
	opPrivate      = 18
	opSubrs        = 19
	opVsindex      = 22
	opBlend        = 23
	opVstore       = 24
	opCharstrType  = 1206
	opROS          = 1230
	opFDArray      = 1236
	opFDSelect     = 1237
	maxDictStack   = 48
	maxDictStack2  = 513
	maxRealNibbles = 64
)

// parseDict calls fn for every operator of a DICT with its operands.
// blendRegions (CFF2 Private DICTs) returns the region count of a vsindex
// for the blend operator; operands produced by blend keep their default
// values.
func parseDict(d view, cff2 bool, blendRegions func(vsindex int) int, fn func(op int, args []float64) error) error {
	maxStack := maxDictStack
	if cff2 {
		maxStack = maxDictStack2
	}
	stack := dictStackPool.Get().(*[maxDictStack2]float64)
	defer dictStackPool.Put(stack)
	sp := 0
	vsindex := 0
	push := func(v float64) error {
		if sp >= maxStack {
			return ErrFormat
		}
		stack[sp] = v
		sp++
		return nil
	}
	c := cursor{v: d}
	for !c.done() {
		b0 := c.u8()
		var err error
		switch {
		case b0 >= 32 && b0 <= 246:
			err = push(float64(int(b0) - 139))
		case b0 >= 247 && b0 <= 250:
			err = push(float64((int(b0)-247)*256 + int(c.u8()) + 108))
		case b0 >= 251 && b0 <= 254:
			err = push(float64(-(int(b0)-251)*256 - int(c.u8()) - 108))
		case b0 == 28:
			err = push(float64(int16(c.u16())))
		case b0 == 29:
			err = push(float64(int32(c.u32())))
		case b0 == 30:
			var v float64
			v, err = parseReal(&c)
			if err == nil {
				err = push(v)
			}
		case b0 <= 27 || b0 == 31 || b0 == 255:
			op := int(b0)
			if b0 == 12 {
				op = 1200 + int(c.u8())
			}
			if c.bad {
				return ErrFormat
			}
			switch {
			case cff2 && op == opVsindex:
				if sp < 1 {
					return ErrFormat
				}
				v := stack[sp-1]
				if !(v >= 0 && v <= 65535) || v != math.Trunc(v) {
					return ErrFormat
				}
				vsindex = int(v)
				sp = 0
				if err := fn(op, []float64{float64(vsindex)}); err != nil {
					return err
				}
				continue
			case cff2 && op == opBlend:
				if sp < 1 || blendRegions == nil {
					return ErrFormat
				}
				n := stack[sp-1]
				k := blendRegions(vsindex)
				if !(n >= 0 && n <= float64(sp)) || n != math.Trunc(n) || k < 0 || k > maxBlendRegions {
					return ErrFormat
				}
				ni := int(n)
				need := ni*(k+1) + 1
				if need > sp {
					return ErrFormat
				}
				sp -= need - ni // keep the n defaults
				continue
			}
			err = fn(op, stack[:sp])
			sp = 0
		}
		if err != nil {
			return err
		}
		if c.bad {
			return ErrFormat
		}
	}
	return nil
}

var dictStackPool = sync.Pool{New: func() any { return new([maxDictStack2]float64) }}

// parseReal decodes a DICT real number (BCD nibbles).
func parseReal(c *cursor) (float64, error) {
	var buf [maxRealNibbles + 8]byte
	n := 0
	put := func(s string) bool {
		if n+len(s) > len(buf) {
			return false
		}
		n += copy(buf[n:], s)
		return true
	}
	for i := 0; ; i++ {
		if i >= maxRealNibbles {
			return 0, ErrFormat
		}
		b := c.u8()
		if c.bad {
			return 0, ErrFormat
		}
		for _, nib := range [2]byte{b >> 4, b & 0xF} {
			ok := true
			switch {
			case nib <= 9:
				ok = put(string(rune('0' + nib)))
			case nib == 0xA:
				ok = put(".")
			case nib == 0xB:
				ok = put("E")
			case nib == 0xC:
				ok = put("E-")
			case nib == 0xE:
				ok = put("-")
			case nib == 0xF:
				return atof(buf[:n]), nil
			default:
				return 0, ErrFormat
			}
			if !ok {
				return 0, ErrFormat
			}
		}
	}
}

// atof parses the restricted real syntax produced by parseReal; malformed
// input yields 0.
func atof(s []byte) float64 {
	i := 0
	neg := false
	if i < len(s) && s[i] == '-' {
		neg = true
		i++
	}
	mant := 0.0
	exp := 0
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		if digits < 18 {
			mant = mant*10 + float64(s[i]-'0')
			digits++
		} else {
			exp++
		}
		i++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			if digits < 18 {
				mant = mant*10 + float64(s[i]-'0')
				digits++
				exp--
			}
			i++
		}
	}
	if i < len(s) && s[i] == 'E' {
		i++
		eneg := false
		if i < len(s) && s[i] == '-' {
			eneg = true
			i++
		}
		e := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			if e < 1000 {
				e = e*10 + int(s[i]-'0')
			}
			i++
		}
		if eneg {
			e = -e
		}
		exp += e
	}
	if mant == 0 || exp < -400 {
		return 0
	}
	// DICT reals beyond ±1e300 are meaningless; clamping keeps every
	// operand finite (mant*Pow(10, 400) would be Inf, 0*Inf NaN).
	v := mant * math.Pow(10, float64(min(exp, 300)))
	v = min(v, 1e300)
	if neg {
		v = -v
	}
	return v
}

// dictOffset converts a DICT operand to a non-negative offset or size.
func dictOffset(v float64) (int, bool) {
	if !(v >= 0 && v <= math.MaxInt32) || v != math.Trunc(v) {
		return 0, false
	}
	return int(v), true
}

func parseCFF(d view, cff2 bool, maxpGlyphs int) (*cffFont, error) {
	c := &cffFont{cff2: cff2, data: d, charsetID: 0}
	var topDict view
	var pos int
	if cff2 {
		if len(d) < 5 || d.u8(0) != 2 {
			return nil, ErrUnsupported
		}
		hdr, tl := int(d.u8(2)), int(d.u16(3))
		var ok bool
		if topDict, ok = d.sub(hdr, tl); !ok {
			return nil, ErrFormat
		}
		pos = hdr + tl
	} else {
		if len(d) < 4 || d.u8(0) != 1 {
			return nil, ErrUnsupported
		}
		_, p, err := parseIndex(d, int(d.u8(2)), false) // Name INDEX
		if err != nil {
			return nil, err
		}
		top, p, err := parseIndex(d, p, false)
		if err != nil {
			return nil, err
		}
		var ok bool
		if topDict, ok = top.get(0); !ok {
			return nil, ErrFormat
		}
		_, p, err = parseIndex(d, p, false) // String INDEX
		if err != nil {
			return nil, err
		}
		pos = p
	}
	gs, _, err := parseIndex(d, pos, cff2)
	if err != nil {
		return nil, err
	}
	c.gsubrs, c.gbias = gs, subrBias(gs.count)

	charStringsOff, privSize, privOff := -1, -1, -1
	fdArrayOff, fdSelectOff, vstoreOff := -1, -1, -1
	charsetOff := 0
	csType := 2
	err = parseDict(topDict, cff2, nil, func(op int, a []float64) error {
		last := func(i int) (int, bool) {
			if len(a) < i {
				return 0, false
			}
			return dictOffset(a[len(a)-i])
		}
		var ok bool
		switch op {
		case opCharStrings:
			charStringsOff, ok = last(1)
		case opPrivate:
			if privSize, ok = last(2); ok {
				privOff, ok = last(1)
			}
		case opFDArray:
			fdArrayOff, ok = last(1)
		case opFDSelect:
			fdSelectOff, ok = last(1)
		case opVstore:
			vstoreOff, ok = last(1)
		case opCharset:
			charsetOff, ok = last(1)
		case opROS:
			c.cid, ok = true, true
		case opCharstrType:
			var v int
			v, ok = last(1)
			csType = v
		default:
			ok = true
		}
		if !ok {
			return ErrFormat
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if csType != 2 {
		return nil, ErrUnsupported
	}
	if charStringsOff < 0 {
		return nil, ErrFormat
	}
	cs, _, err := parseIndex(d, charStringsOff, cff2)
	if err != nil {
		return nil, err
	}
	if cs.count == 0 {
		return nil, ErrFormat
	}
	c.charStrings = cs
	c.numGlyphs = min(cs.count, 0xFFFF)
	if maxpGlyphs < c.numGlyphs {
		c.numGlyphs = maxpGlyphs
	}

	if cff2 && vstoreOff > 0 {
		vs, ok := d.tail(vstoreOff)
		if !ok || len(vs) < 2 {
			return nil, ErrFormat
		}
		body, ok := vs.sub(2, int(vs.u16(0)))
		if !ok {
			body = vs[2:] // some fonts store a wrong length
		}
		st, err := otvar.ParseItemVariationStore(body)
		if err != nil {
			return nil, ErrFormat
		}
		c.vstore = st
	}

	if fdArrayOff >= 0 && (cff2 || c.cid) {
		fda, _, err := parseIndex(d, fdArrayOff, cff2)
		if err != nil {
			return nil, err
		}
		n := min(fda.count, MaxFDs)
		if n == 0 {
			return nil, ErrFormat
		}
		c.fds = make([]fdInfo, n)
		for i := 0; i < n; i++ {
			fd, ok := fda.get(i)
			if !ok {
				return nil, ErrFormat
			}
			ps, po := -1, -1
			err := parseDict(fd, cff2, nil, func(op int, a []float64) error {
				if op == opPrivate && len(a) >= 2 {
					var ok1, ok2 bool
					ps, ok1 = dictOffset(a[len(a)-2])
					po, ok2 = dictOffset(a[len(a)-1])
					if !ok1 || !ok2 {
						return ErrFormat
					}
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			if c.fds[i], err = c.parsePrivate(ps, po); err != nil {
				return nil, err
			}
		}
		if fdSelectOff >= 0 {
			fs, ok := d.tail(fdSelectOff)
			if !ok || len(fs) < 1 {
				return nil, ErrFormat
			}
			c.fdFormat = fs.u8(0)
			switch c.fdFormat {
			case 0, 3:
			case 4:
				if !cff2 {
					return nil, ErrFormat
				}
			default:
				return nil, ErrFormat
			}
			c.fdSelect = fs
		} else if len(c.fds) > 1 {
			return nil, ErrFormat
		}
	} else {
		if cff2 {
			return nil, ErrFormat // FDArray is required in CFF2
		}
		fd, err := c.parsePrivate(privSize, privOff)
		if err != nil {
			return nil, err
		}
		c.fds = []fdInfo{fd}
	}

	if !cff2 && !c.cid {
		switch charsetOff {
		case 0, 1, 2:
			c.charsetID = charsetOff
		default:
			cs, ok := d.tail(charsetOff)
			if ok {
				c.charset, c.charsetID = cs, -1
			}
		}
	}
	return c, nil
}

// parsePrivate reads the local Subrs (and CFF2 default vsindex) of the
// Private DICT at off (size bytes). size < 0 means no Private DICT.
// Bounds on Private DICT parsing: real Private DICTs are well under 1 KiB.
const (
	maxPrivateDict = 64 << 10
	maxDictBytes   = 1 << 20
)

func (c *cffFont) parsePrivate(size, off int) (fdInfo, error) {
	var fd fdInfo
	if size <= 0 || off < 0 {
		return fd, nil
	}
	if size > maxPrivateDict {
		return fd, ErrFormat
	}
	pd, ok := c.data.sub(off, size)
	if !ok {
		return fd, ErrFormat
	}
	// FDArray entries may share or overlap Private DICTs; the total DICT
	// bytes parsed per font is bounded so MaxFDs copies of a large one
	// cannot cost quadratic time.
	c.dictBytes += size
	if c.dictBytes > maxDictBytes {
		return fd, ErrBudget
	}
	subrsOff := -1
	err := parseDict(pd, c.cff2, c.regionCount, func(op int, a []float64) error {
		switch op {
		case opSubrs:
			if len(a) < 1 {
				return ErrFormat
			}
			v, ok := dictOffset(a[len(a)-1])
			if !ok {
				return ErrFormat
			}
			subrsOff = v
		case opVsindex:
			if len(a) == 1 && a[0] >= 0 && a[0] < 65536 {
				fd.vsindex = int(a[0])
			}
		}
		return nil
	})
	if err != nil {
		return fd, err
	}
	if subrsOff > 0 {
		// Subrs is relative to the Private DICT start.
		pt, ok := c.data.tail(off)
		if !ok {
			return fd, ErrFormat
		}
		ix, _, err := parseIndex(pt, subrsOff, c.cff2)
		if err != nil {
			return fd, err
		}
		fd.subrs, fd.bias = ix, subrBias(ix.count)
	}
	return fd, nil
}

// regionCount returns the number of regions of ItemVariationData vsindex
// (the number of deltas per blended value), or -1.
func (c *cffFont) regionCount(vsindex int) int {
	if c.vstore == nil {
		return -1
	}
	n := c.vstore.DataRegionCount(vsindex)
	if n < 0 {
		return -1
	}
	return n
}

// fdIndex returns the Font DICT index of glyph g.
func (c *cffFont) fdIndex(g int) (int, bool) {
	if c.fdSelect == nil {
		return 0, len(c.fds) > 0
	}
	s := c.fdSelect
	fd := -1
	switch c.fdFormat {
	case 0:
		if !s.has(1+g, 1) {
			return 0, false
		}
		fd = int(s.u8(1 + g))
	case 3:
		n := int(s.u16(1))
		if !s.has(3, 3*n+2) || n == 0 {
			return 0, false
		}
		// last range whose first glyph <= g
		lo, hi := 0, n
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if int(s.u16(3+3*m)) <= g {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo == 0 {
			return 0, false
		}
		i := lo - 1
		next := int(s.u16(3 + 3*(i+1))) // next range's first or the sentinel
		if g >= next {
			return 0, false
		}
		fd = int(s.u8(3 + 3*i + 2))
	case 4:
		n := toInt(s.u32(1))
		if n <= 0 || n > len(s)/6 || !s.has(5, 6*n+4) {
			return 0, false
		}
		lo, hi := 0, n
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if s.u32(5+6*m) <= uint32(g) {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo == 0 {
			return 0, false
		}
		i := lo - 1
		if uint32(g) >= s.u32(5+6*(i+1)) {
			return 0, false
		}
		fd = int(s.u16(5 + 6*i + 4))
	}
	if fd < 0 || fd >= len(c.fds) {
		return 0, false
	}
	return fd, true
}

// glyphBySID returns the glyph whose charset name is the standard string
// sid (for seac accents in non-CID CFF fonts).
func (c *cffFont) glyphBySID(sid int) (int, bool) {
	if sid <= 0 {
		return 0, false
	}
	switch c.charsetID {
	case 0: // ISOAdobe: glyph i has SID i
		if sid < c.numGlyphs && sid <= 228 {
			return sid, true
		}
		return 0, false
	case -1:
	default:
		return 0, false // Expert charsets have no standard-encoding glyphs
	}
	s := c.charset
	g := 1
	switch s.u8(0) {
	case 0:
		for ; g < c.numGlyphs; g++ {
			if !s.has(1+2*(g-1), 2) {
				return 0, false
			}
			if int(s.u16(1+2*(g-1))) == sid {
				return g, true
			}
		}
	case 1, 2:
		wide := s.u8(0) == 2
		pos := 1
		for g < c.numGlyphs {
			first := int(s.u16(pos))
			var nLeft int
			if wide {
				nLeft = int(s.u16(pos + 2))
				pos += 4
			} else {
				nLeft = int(s.u8(pos + 2))
				pos += 3
			}
			if !s.has(pos-1, 1) {
				return 0, false
			}
			if sid >= first && sid <= first+nLeft {
				if gg := g + sid - first; gg < c.numGlyphs {
					return gg, true
				}
				return 0, false
			}
			g += nLeft + 1
		}
	}
	return 0, false
}

// standardEncoding maps StandardEncoding codes to standard string IDs.
var standardEncoding = func() (t [256]uint8) {
	for c := 32; c <= 126; c++ {
		t[c] = uint8(c - 31)
	}
	hi := []struct{ code, sid uint8 }{
		{161, 96}, {162, 97}, {163, 98}, {164, 99}, {165, 100}, {166, 101}, {167, 102}, {168, 103},
		{169, 104}, {170, 105}, {171, 106}, {172, 107}, {173, 108}, {174, 109}, {175, 110}, {177, 111},
		{178, 112}, {179, 113}, {180, 114}, {182, 115}, {183, 116}, {184, 117}, {185, 118}, {186, 119},
		{187, 120}, {188, 121}, {189, 122}, {191, 123}, {193, 124}, {194, 125}, {195, 126}, {196, 127},
		{197, 128}, {198, 129}, {199, 130}, {200, 131}, {202, 132}, {203, 133}, {205, 134}, {206, 135},
		{207, 136}, {208, 137}, {225, 138}, {227, 139}, {232, 140}, {233, 141}, {234, 142}, {235, 143},
		{241, 144}, {245, 145}, {248, 146}, {249, 147}, {250, 148}, {251, 149},
	}
	for _, e := range hi {
		t[e.code] = e.sid
	}
	return t
}()
