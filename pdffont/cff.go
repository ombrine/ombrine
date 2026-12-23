package pdffont

import (
	"math"
	"sync"

	"browser/gfx/text/sfnt"
)

// Bare CFF font programs (FontFile3 /Type1C and /CIDFontType0C). The font
// level structures (Top DICT, charset, Encoding, FDArray/FDSelect, Private
// widths) are parsed here; Type 2 charstrings are executed by gfx/text/sfnt
// on a synthetic 'OTTO' font wrapping the CFF data.

// CFF is a parsed CFF font (the first font of the FontSet). It is
// immutable and safe for concurrent use.
type CFF struct {
	data rd // the CFF bytes (inside sf's buffer)
	name string
	cid  bool

	matrix    [6]float64
	hasMatrix bool
	numGlyphs int

	strings     cffIndex
	gsubrs      cffIndex
	charStrings cffIndex

	charset    []uint16 // gid → SID (name-keyed) or CID; nil for predefined charsets
	predefined int      // 0 ISOAdobe, 1 Expert, 2 ExpertSubset (when charset == nil)
	enc        [256]string

	fds      []cffFD
	fdSelect rd
	fdFormat int

	sf *sfnt.Font

	dictBytes int // Private DICT bytes parsed (bounded by maxPrivateBytes)

	nameOnce sync.Once
	nameMap  map[string]int
	cidOnce  sync.Once
	cidMap   []uint16 // CID → gid+1 (0 = none)
}

type cffFD struct {
	matrix    [6]float64
	hasMatrix bool
	defaultW  float64
	nominalW  float64
	subrs     cffIndex
}

// cffIndex is a CFF INDEX whose offsets have been bounds-checked against
// the data as a whole (each object is re-checked on access).
type cffIndex struct {
	count   int
	offSize int
	offs    rd
	dat     rd
}

func parseCFFIndex(d rd, pos int) (cffIndex, int, bool) {
	var ix cffIndex
	if !d.has(pos, 2) {
		return ix, 0, false
	}
	count := d.u16(pos)
	if count == 0 {
		return ix, pos + 2, true
	}
	offSize := d.u8(pos + 2)
	if offSize < 1 || offSize > 4 {
		return ix, 0, false
	}
	offs, ok := d.sub(pos+3, (count+1)*offSize)
	if !ok {
		return ix, 0, false
	}
	first, last := offs.offN(0, offSize), offs.offN(count*offSize, offSize)
	if first != 1 || last < first {
		return ix, 0, false
	}
	datPos := pos + 3 + (count+1)*offSize
	dat, ok := d.sub(datPos, last-1)
	if !ok {
		return ix, 0, false
	}
	return cffIndex{count: count, offSize: offSize, offs: offs, dat: dat}, datPos + len(dat), true
}

func (ix *cffIndex) get(i int) (rd, bool) {
	if i < 0 || i >= ix.count {
		return nil, false
	}
	a := ix.offs.offN(i*ix.offSize, ix.offSize)
	b := ix.offs.offN((i+1)*ix.offSize, ix.offSize)
	if a < 1 || b < a {
		return nil, false
	}
	return ix.dat.sub(a-1, b-a)
}

// DICT operators (two-byte operators are 1200 + second byte).
const (
	dEncoding     = 16
	dCharset      = 15
	dCharStrings  = 17
	dPrivate      = 18
	dSubrs        = 19
	dDefaultW     = 20
	dNominalW     = 21
	dCharstrType  = 1206
	dFontMatrix   = 1207
	dROS          = 1230
	dFDArray      = 1236
	dFDSelect     = 1237
	cffMaxDictArg = 48
)

// parseCFFDict calls fn for every operator of a DICT with its operands.
func parseCFFDict(d rd, fn func(op int, a []float64) bool) bool {
	var st [cffMaxDictArg]float64
	sp := 0
	for i := 0; i < len(d); {
		b0 := int(d[i])
		i++
		var v float64
		switch {
		case b0 >= 32 && b0 <= 246:
			v = float64(b0 - 139)
		case b0 >= 247 && b0 <= 250:
			if i >= len(d) {
				return false
			}
			v = float64((b0-247)*256 + int(d[i]) + 108)
			i++
		case b0 >= 251 && b0 <= 254:
			if i >= len(d) {
				return false
			}
			v = float64(-(b0-251)*256 - int(d[i]) - 108)
			i++
		case b0 == 28:
			if !d.has(i, 2) {
				return false
			}
			v = float64(int16(d.u16(i)))
			i += 2
		case b0 == 29:
			if !d.has(i, 4) {
				return false
			}
			v = float64(int32(d.u32(i)))
			i += 4
		case b0 == 30:
			var ok bool
			v, i, ok = cffReal(d, i)
			if !ok {
				return false
			}
		case b0 <= 27 || b0 == 31 || b0 == 255: // operators (22-27, 31, 255 reserved: ignored)
			op := b0
			if b0 == 12 {
				if i >= len(d) {
					return false
				}
				op = 1200 + int(d[i])
				i++
			}
			if !fn(op, st[:sp]) {
				return false
			}
			sp = 0
			continue
		}
		if sp >= len(st) {
			return false
		}
		st[sp] = v
		sp++
	}
	return true
}

// cffReal decodes a BCD real starting at d[i].
func cffReal(d rd, i int) (float64, int, bool) {
	var buf [80]byte
	n := 0
	for k := 0; k < 40; k++ {
		if i >= len(d) {
			return 0, i, false
		}
		b := d[i]
		i++
		for _, nib := range [2]byte{b >> 4, b & 15} {
			var s string
			switch {
			case nib <= 9:
				s = string(rune('0' + nib))
			case nib == 0xA:
				s = "."
			case nib == 0xB:
				s = "E"
			case nib == 0xC:
				s = "E-"
			case nib == 0xE:
				s = "-"
			case nib == 0xF:
				v, _, ok := parsePSNumber(buf[:n])
				if !ok {
					v = 0
				}
				return v, i, true
			default:
				return 0, i, false
			}
			if n+len(s) > len(buf) {
				return 0, i, false
			}
			n += copy(buf[n:], s)
		}
	}
	return 0, i, false
}

// dictInt converts a DICT operand to a non-negative int offset/size.
func dictInt(v float64) (int, bool) {
	if !(v >= 0 && v <= math.MaxInt32) || v != math.Trunc(v) {
		return 0, false
	}
	return int(v), true
}

func readMatrix(a []float64) ([6]float64, bool) {
	var m [6]float64
	if len(a) != 6 {
		return m, false
	}
	copy(m[:], a)
	return m, validMatrix(m)
}

// ParseCFF parses a bare CFF font program (the first font of its FontSet).
// It keeps no reference to data.
func ParseCFF(data []byte) (f *CFF, err error) {
	defer recoverErr(&err)
	if len(data) > MaxFontSize {
		return nil, ErrTooLarge
	}
	if len(data) < 4 || data[0] != 1 {
		return nil, ErrUnsupported
	}
	otto := buildOTTO(data)
	sf, err := sfnt.Parse(otto)
	if err != nil {
		if err == sfnt.ErrUnsupported {
			return nil, ErrUnsupported
		}
		return nil, ErrFormat
	}
	f, err = parseCFFTables(rd(sf.Table("CFF ")))
	if err != nil {
		return nil, err
	}
	f.sf = sf
	f.numGlyphs = min(f.numGlyphs, sf.NumGlyphs())
	return f, nil
}

// parseCFFTables parses the font-level CFF structures (no outlines).
func parseCFFTables(d rd) (*CFF, error) {
	f := &CFF{data: d, matrix: DefaultFontMatrix}
	names, p, ok := parseCFFIndex(d, d.u8(2))
	if !ok {
		return nil, ErrFormat
	}
	top, p, ok := parseCFFIndex(d, p)
	if !ok {
		return nil, ErrFormat
	}
	if f.strings, p, ok = parseCFFIndex(d, p); !ok {
		return nil, ErrFormat
	}
	if f.gsubrs, _, ok = parseCFFIndex(d, p); !ok {
		return nil, ErrFormat
	}
	if n, ok := names.get(0); ok {
		f.name = string(n[:min(len(n), MaxNameLen)])
	}
	topDict, ok := top.get(0)
	if !ok {
		return nil, ErrFormat
	}
	charStringsOff, charsetOff, encodingOff := -1, 0, 0
	privSize, privOff, fdArrayOff, fdSelectOff := -1, -1, -1, -1
	csType := 2
	ok = parseCFFDict(topDict, func(op int, a []float64) bool {
		last := func(i int) (int, bool) {
			if len(a) < i {
				return 0, false
			}
			return dictInt(a[len(a)-i])
		}
		switch op {
		case dCharStrings:
			charStringsOff, _ = last(1)
		case dCharset:
			charsetOff, _ = last(1)
		case dEncoding:
			encodingOff, _ = last(1)
		case dPrivate:
			var ok1, ok2 bool
			privSize, ok1 = last(2)
			privOff, ok2 = last(1)
			if !ok1 || !ok2 {
				privSize, privOff = -1, -1
			}
		case dFDArray:
			fdArrayOff, _ = last(1)
		case dFDSelect:
			fdSelectOff, _ = last(1)
		case dROS:
			f.cid = true
		case dCharstrType:
			if v, ok := last(1); ok {
				csType = v
			}
		case dFontMatrix:
			if m, ok := readMatrix(a); ok {
				f.matrix, f.hasMatrix = m, true
			}
		}
		return true
	})
	if !ok {
		return nil, ErrFormat
	}
	if csType != 2 {
		return nil, ErrUnsupported
	}
	if charStringsOff <= 0 {
		return nil, ErrFormat
	}
	if f.charStrings, _, ok = parseCFFIndex(d, charStringsOff); !ok || f.charStrings.count == 0 {
		return nil, ErrFormat
	}
	f.numGlyphs = min(f.charStrings.count, 0xFFFF)

	// Private DICTs and FDArray.
	if f.cid && fdArrayOff > 0 {
		fda, _, ok := parseCFFIndex(d, fdArrayOff)
		if !ok || fda.count == 0 {
			return nil, ErrFormat
		}
		n := min(fda.count, maxFDs)
		f.fds = make([]cffFD, n)
		for i := 0; i < n; i++ {
			fd := cffFD{matrix: DefaultFontMatrix}
			ps, po := -1, -1
			if fdd, ok := fda.get(i); ok {
				parseCFFDict(fdd, func(op int, a []float64) bool {
					switch op {
					case dPrivate:
						if len(a) >= 2 {
							var ok1, ok2 bool
							ps, ok1 = dictInt(a[len(a)-2])
							po, ok2 = dictInt(a[len(a)-1])
							if !ok1 || !ok2 {
								ps, po = -1, -1
							}
						}
					case dFontMatrix:
						if m, ok := readMatrix(a); ok {
							fd.matrix, fd.hasMatrix = m, true
						}
					}
					return true
				})
			}
			f.parsePrivate(&fd, ps, po)
			f.fds[i] = fd
		}
		if fdSelectOff > 0 {
			if fs, ok := d.tail(fdSelectOff); ok && len(fs) > 0 {
				f.fdSelect, f.fdFormat = fs, fs.u8(0)
			}
		}
	} else {
		fd := cffFD{matrix: DefaultFontMatrix}
		f.parsePrivate(&fd, privSize, privOff)
		f.fds = []cffFD{fd}
	}

	f.parseCharset(charsetOff)
	if !f.cid {
		f.parseEncoding(encodingOff)
	}
	return f, nil
}

// maxPrivateBytes bounds the Private DICT bytes parsed per font, so FDArray
// entries sharing a large Private DICT cannot multiply the work.
const maxPrivateBytes = 1 << 20

// parsePrivate reads the widths and local Subrs of a Private DICT.
func (f *CFF) parsePrivate(fd *cffFD, size, off int) {
	if size <= 0 || off < 0 || size > 1<<16 || f.dictBytes+size > maxPrivateBytes {
		return
	}
	f.dictBytes += size
	pd, ok := f.data.sub(off, size)
	if !ok {
		return
	}
	subrsOff := -1
	parseCFFDict(pd, func(op int, a []float64) bool {
		if len(a) == 0 {
			return true
		}
		v := a[len(a)-1]
		switch op {
		case dDefaultW:
			fd.defaultW = v
		case dNominalW:
			fd.nominalW = v
		case dSubrs:
			subrsOff, _ = dictInt(v)
		}
		return true
	})
	if subrsOff > 0 {
		if pt, ok := f.data.tail(off); ok {
			if ix, _, ok := parseCFFIndex(pt, subrsOff); ok {
				fd.subrs = ix
			}
		}
	}
}

// parseCharset reads a custom charset into f.charset (gid → SID/CID).
func (f *CFF) parseCharset(off int) {
	if !f.cid && off <= 2 {
		f.predefined = off
		return
	}
	if f.cid && off == 0 {
		// CID-keyed fonts always have a custom charset; identity is
		// the most useful fallback.
		f.charset = make([]uint16, f.numGlyphs)
		for i := range f.charset {
			f.charset[i] = uint16(i)
		}
		return
	}
	s, ok := f.data.tail(off)
	if !ok || len(s) == 0 {
		f.predefined = 0
		return
	}
	cs := make([]uint16, f.numGlyphs)
	g := 1
	switch s.u8(0) {
	case 0:
		for ; g < f.numGlyphs && s.has(1+2*(g-1), 2); g++ {
			cs[g] = uint16(s.u16(1 + 2*(g-1)))
		}
	case 1, 2:
		wide := s.u8(0) == 2
		pos := 1
		for g < f.numGlyphs {
			step := 3
			if wide {
				step = 4
			}
			if !s.has(pos, step) {
				break
			}
			first := s.u16(pos)
			var nLeft int
			if wide {
				nLeft = s.u16(pos + 2)
			} else {
				nLeft = s.u8(pos + 2)
			}
			pos += step
			for k := 0; k <= nLeft && g < f.numGlyphs; k++ {
				cs[g] = uint16(min(first+k, 0xFFFF))
				g++
			}
		}
	}
	f.charset = cs
}

// parseEncoding fills f.enc from the predefined or custom Encoding.
func (f *CFF) parseEncoding(off int) {
	switch off {
	case 0:
		f.enc = StandardEncoding
		return
	case 1:
		f.enc = cffExpertEncoding
		return
	}
	s, ok := f.data.tail(off)
	if !ok || len(s) == 0 {
		f.enc = StandardEncoding
		return
	}
	format := s.u8(0)
	pos := 1
	switch format & 0x7f {
	case 0:
		n := s.u8(1)
		pos = 2
		for g := 1; g <= n; g++ {
			if s.has(pos, 1) && g < f.numGlyphs {
				f.enc[s.u8(pos)] = f.GlyphName(g)
			}
			pos++
		}
	case 1:
		n := s.u8(1)
		pos = 2
		g := 1
		for r := 0; r < n; r++ {
			if !s.has(pos, 2) {
				break
			}
			first, nLeft := s.u8(pos), s.u8(pos+1)
			pos += 2
			for k := 0; k <= nLeft; k++ {
				if c := first + k; c < 256 && g < f.numGlyphs {
					f.enc[c] = f.GlyphName(g)
				}
				g++
			}
		}
	default:
		f.enc = StandardEncoding
		return
	}
	if format&0x80 != 0 && s.has(pos, 1) {
		n := s.u8(pos)
		pos++
		for i := 0; i < n && s.has(pos, 3); i++ {
			f.enc[s.u8(pos)] = f.sidName(s.u16(pos + 1))
			pos += 3
		}
	}
}

// sidName returns the string of a SID ("" for .notdef or invalid).
func (f *CFF) sidName(sid int) string {
	if sid == 0 {
		return ""
	}
	if sid < len(cffStandardStrings) {
		return cffStandardStrings[sid]
	}
	s, ok := f.strings.get(sid - len(cffStandardStrings))
	if !ok || len(s) > MaxNameLen {
		return ""
	}
	return string(s)
}

// Name returns the font name from the Name INDEX.
func (f *CFF) Name() string { return f.name }

// IsCID reports whether the font is CID-keyed (has a ROS operator).
func (f *CFF) IsCID() bool { return f.cid }

// FontMatrix returns the Top DICT FontMatrix (default [0.001 0 0 0.001 0
// 0]). For CID-keyed fonts use GlyphFontMatrix, which also applies the
// glyph's FDArray FontMatrix.
func (f *CFF) FontMatrix() [6]float64 { return f.matrix }

// GlyphFontMatrix returns the matrix mapping glyph gid's outline to text
// space. For name-keyed fonts it is FontMatrix. For CID-keyed fonts whose
// Font DICT (selected by FDSelect) has its own FontMatrix, it is that
// matrix followed by the Top DICT matrix (FD × Top, as FreeType and the
// CFF specification's note on CIDFonts do) when the Top DICT sets a
// non-default matrix, and the FD matrix alone otherwise; without an FD
// matrix it is the Top DICT matrix.
func (f *CFF) GlyphFontMatrix(gid int) (m [6]float64) {
	defer func() {
		if recover() != nil {
			m = f.matrix
		}
	}()
	if !f.cid {
		return f.matrix
	}
	fd, ok := f.fdIndex(gid)
	if !ok || !f.fds[fd].hasMatrix {
		return f.matrix
	}
	m = f.fds[fd].matrix
	if f.hasMatrix && f.matrix != DefaultFontMatrix {
		if p := mulMatrix(m, f.matrix); validMatrix(p) {
			return p
		}
	}
	return m
}

// NumGlyphs returns the number of glyphs (CharStrings).
func (f *CFF) NumGlyphs() int { return f.numGlyphs }

// Encoding returns the built-in encoding of a name-keyed font as glyph
// names ("" for .notdef): StandardEncoding, the CFF Expert encoding, or
// the custom encoding resolved through the charset (supplements
// included). With the predefined encodings, names may be absent from the
// charset (check GlyphByName). CID-keyed fonts return all "".
func (f *CFF) Encoding() [256]string { return f.enc }

// GlyphName returns the charset name of glyph gid in a name-keyed font
// (".notdef" for gid 0), or "" for CID-keyed fonts and invalid gids.
func (f *CFF) GlyphName(gid int) (name string) {
	defer func() {
		if recover() != nil {
			name = ""
		}
	}()
	if f.cid || gid < 0 || gid >= f.numGlyphs {
		return ""
	}
	if gid == 0 {
		return ".notdef"
	}
	if f.charset == nil {
		switch f.predefined {
		case 0:
			return f.sidName(gid) // ISOAdobe: SID = gid
		case 1:
			if gid < len(cffExpertCharset) {
				return cffExpertCharset[gid]
			}
		case 2:
			if gid < len(cffExpertSubsetCharset) {
				return cffExpertSubsetCharset[gid]
			}
		}
		return ""
	}
	return f.sidName(int(f.charset[gid]))
}

// GlyphByName returns the glyph with the given charset name (name-keyed
// fonts only).
func (f *CFF) GlyphByName(name string) (gid int, ok bool) {
	defer func() {
		if recover() != nil {
			gid, ok = 0, false
		}
	}()
	if f.cid {
		return 0, false
	}
	f.nameOnce.Do(func() {
		m := make(map[string]int, f.numGlyphs)
		for g := f.numGlyphs - 1; g >= 0; g-- { // lowest gid wins
			if n := f.GlyphName(g); n != "" {
				m[n] = g
			}
		}
		f.nameMap = m
	})
	gid, ok = f.nameMap[name]
	return gid, ok
}

// GlyphByCID returns the glyph of CID cid through the charset of a
// CID-keyed font. For name-keyed fonts (a Type1C program used as a
// CIDFontType0 font) CIDs are glyph indices, as in PDF viewers generally:
// the identity is returned for cid < NumGlyphs.
func (f *CFF) GlyphByCID(cid int) (gid int, ok bool) {
	defer func() {
		if recover() != nil {
			gid, ok = 0, false
		}
	}()
	if cid < 0 || cid > 0xFFFF {
		return 0, false
	}
	if !f.cid {
		return cid, cid < f.numGlyphs
	}
	f.cidOnce.Do(func() {
		maxCID := 0
		for _, c := range f.charset {
			maxCID = max(maxCID, int(c))
		}
		m := make([]uint16, maxCID+1)
		for g := len(f.charset) - 1; g >= 0; g-- { // lowest gid wins
			m[f.charset[g]] = uint16(g + 1)
		}
		f.cidMap = m
	})
	if cid >= len(f.cidMap) || f.cidMap[cid] == 0 {
		return 0, false
	}
	return int(f.cidMap[cid]) - 1, true
}

// GlyphCID returns the CID of glyph gid in a CID-keyed font (gid itself
// for name-keyed fonts).
func (f *CFF) GlyphCID(gid int) int {
	if !f.cid || gid < 0 || gid >= len(f.charset) {
		return gid
	}
	return int(f.charset[gid])
}

// fdIndex returns the Font DICT of glyph g.
func (f *CFF) fdIndex(g int) (int, bool) {
	if len(f.fds) == 0 {
		return 0, false
	}
	if f.fdSelect == nil {
		return 0, true
	}
	s := f.fdSelect
	fd := -1
	switch f.fdFormat {
	case 0:
		if !s.has(1+g, 1) {
			return 0, false
		}
		fd = s.u8(1 + g)
	case 3:
		n := s.u16(1)
		if n == 0 || !s.has(3, 3*n+2) {
			return 0, false
		}
		lo, hi := 0, n
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if s.u16(3+3*m) <= g {
				lo = m + 1
			} else {
				hi = m
			}
		}
		if lo == 0 {
			return 0, false
		}
		i := lo - 1
		if g >= s.u16(3+3*(i+1)) {
			return 0, false
		}
		fd = s.u8(3 + 3*i + 2)
	}
	if fd < 0 || fd >= len(f.fds) {
		return 0, false
	}
	return fd, true
}

var sfntBufPool = sync.Pool{New: func() any { return new(sfnt.Buffer) }}

// Glyph returns the outline of glyph gid in glyph space (font units, y
// up, not transformed by the FontMatrix) and its advance width from the
// charstring (nominalWidthX + width operand, or defaultWidthX; glyph
// space). On error segs is nil.
func (f *CFF) Glyph(gid int) (segs []sfnt.Segment, width float64, err error) {
	defer func() {
		if r := recover(); r != nil {
			segs, width, err = nil, 0, errInternal
		}
	}()
	if gid < 0 || gid >= f.numGlyphs {
		return nil, 0, ErrNotFound
	}
	b := sfntBufPool.Get().(*sfnt.Buffer)
	s, err := f.sf.LoadGlyph(b, sfnt.GlyphID(gid))
	segs = copySegs(s)
	sfntBufPool.Put(b)
	if err != nil {
		return nil, 0, mapSfntErr(err)
	}
	return segs, f.Width(gid), nil
}

func mapSfntErr(err error) error {
	switch err {
	case sfnt.ErrBudget:
		return ErrBudget
	case sfnt.ErrNotFound:
		return ErrNotFound
	case sfnt.ErrUnsupported:
		return ErrUnsupported
	}
	return ErrFormat
}

// Width returns the advance width of glyph gid from its charstring
// (glyph space), without loading the outline.
func (f *CFF) Width(gid int) (w float64) {
	defer func() {
		if recover() != nil {
			w = 0
		}
	}()
	fdi, ok := f.fdIndex(gid)
	if !ok {
		return 0
	}
	fd := &f.fds[fdi]
	cs, ok := f.charStrings.get(gid)
	if !ok {
		return fd.defaultW
	}
	ws := widthScan{f: f, fd: fd}
	if v, r := ws.scan(cs, 0); r == wsFound {
		return fd.nominalW + v
	}
	return fd.defaultW
}

// widthScan finds the optional width operand of a Type 2 charstring: the
// extra leading operand of the first stack-clearing operator. It follows
// subroutine calls but gives up (defaultWidthX) on anything else.
type widthScan struct {
	f   *CFF
	fd  *cffFD
	st  [48]float64
	sp  int
	ops int
}

func cffBias(n int) int {
	switch {
	case n < 1240:
		return 107
	case n < 33900:
		return 1131
	}
	return 32768
}

// widthScan results.
const (
	wsCont   = iota // subroutine returned: continue in the caller
	wsFound         // width operand present
	wsAbsent        // no width operand
	wsFail          // cannot tell
)

// scan runs code until the width is known.
func (w *widthScan) scan(code rd, depth int) (float64, int) {
	if depth > MaxSubrDepth {
		return 0, wsFail
	}
	for i := 0; i < len(code); {
		w.ops++
		if w.ops > 2000 {
			return 0, wsFail
		}
		b0 := int(code[i])
		i++
		var v float64
		switch {
		case b0 >= 32 && b0 <= 246:
			v = float64(b0 - 139)
		case b0 >= 247 && b0 <= 250:
			v = float64((b0-247)*256 + code.u8(i) + 108)
			i++
		case b0 >= 251 && b0 <= 254:
			v = float64(-(b0-251)*256 - code.u8(i) - 108)
			i++
		case b0 == 28:
			v = float64(int16(code.u16(i)))
			i += 2
		case b0 == 255:
			v = float64(int32(code.u32(i))) / 65536
			i += 4
		default:
			n := w.sp
			has := false
			switch b0 {
			case 1, 3, 18, 23, 19, 20: // stems, hintmask, cntrmask
				has = n%2 == 1
			case 21: // rmoveto
				has = n > 2
			case 4, 22: // vmoveto, hmoveto
				has = n > 1
			case 14: // endchar (the seac form has 4 operands)
				has = n == 1 || n == 5
			case 10, 29: // callsubr, callgsubr
				if n == 0 {
					return 0, wsFail
				}
				w.sp--
				idx := int(w.st[w.sp])
				var sub rd
				var ok bool
				if b0 == 10 {
					sub, ok = w.fd.subrs.get(idx + cffBias(w.fd.subrs.count))
				} else {
					sub, ok = w.f.gsubrs.get(idx + cffBias(w.f.gsubrs.count))
				}
				if !ok {
					return 0, wsFail
				}
				if v, r := w.scan(sub, depth+1); r != wsCont {
					return v, r
				}
				continue
			case 11: // return
				return 0, wsCont
			default:
				return 0, wsFail
			}
			if has {
				return w.st[0], wsFound
			}
			return 0, wsAbsent
		}
		if w.sp >= len(w.st) {
			return 0, wsFail
		}
		w.st[w.sp] = v
		w.sp++
	}
	return 0, wsCont
}
