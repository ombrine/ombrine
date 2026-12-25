package pdf

import (
	"encoding/binary"
	"errors"

	"browser/gfx/text/sfnt"
)

// CFF subsetting. The subset keeps glyph IDs (unused charstrings become a
// bare endchar, the font is cut after the highest used glyph) and is
// always CID-keyed with an identity charset (CID = GID, registry
// Adobe-Identity-0), so the PDF can select glyphs with Identity-H codes
// equal to glyph IDs whatever the original font was. Global and local
// subroutines are kept whole. Fonts using seac accented characters (which
// name glyphs through the standard encoding and the charset) cannot be
// converted; the caller then falls back to a Type 3 font.

var errSeac = errors.New("pdf: CFF font uses seac")

// cffIndex is a parsed INDEX.
type cffIndex struct {
	items [][]byte
	end   int // offset just past the INDEX
}

const maxCFFItems = 1 << 17

func parseCFFIndex(b []byte, pos int) (cffIndex, error) {
	var ix cffIndex
	if pos < 0 || pos+2 > len(b) {
		return ix, errSubset
	}
	count := int(binary.BigEndian.Uint16(b[pos:]))
	if count == 0 {
		ix.end = pos + 2
		return ix, nil
	}
	if count > maxCFFItems || pos+3 > len(b) {
		return ix, errSubset
	}
	osz := int(b[pos+2])
	if osz < 1 || osz > 4 {
		return ix, errSubset
	}
	offs := pos + 3
	data := offs + (count+1)*osz - 1 // offsets are 1-based
	if offs+(count+1)*osz > len(b) {
		return ix, errSubset
	}
	read := func(i int) int {
		v := 0
		for k := 0; k < osz; k++ {
			v = v<<8 | int(b[offs+i*osz+k])
		}
		return v
	}
	prev := read(0)
	if prev != 1 {
		return ix, errSubset
	}
	ix.items = make([][]byte, count)
	for i := 0; i < count; i++ {
		o := read(i + 1)
		if o < prev || data+o > len(b) {
			return ix, errSubset
		}
		ix.items[i] = b[data+prev : data+o : data+o]
		prev = o
	}
	ix.end = data + prev
	return ix, nil
}

func writeCFFIndex(items [][]byte) []byte {
	if len(items) == 0 {
		return []byte{0, 0}
	}
	total := 1
	for _, it := range items {
		total += len(it)
	}
	osz := 1
	for total >= 1<<(8*osz) {
		osz++
	}
	out := make([]byte, 0, 3+(len(items)+1)*osz+total)
	out = append(out, byte(len(items)>>8), byte(len(items)), byte(osz))
	put := func(v int) {
		for k := osz - 1; k >= 0; k-- {
			out = append(out, byte(v>>(8*k)))
		}
	}
	o := 1
	put(o)
	for _, it := range items {
		o += len(it)
		put(o)
	}
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

// dictEntry is one DICT operator with its raw operand bytes and values.
type dictEntry struct {
	op   int // 0-21, or 1200+n for escaped operators
	raw  []byte
	vals []float64
}

func parseCFFDict(b []byte) ([]dictEntry, error) {
	var out []dictEntry
	start := 0
	var vals []float64
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c <= 21:
			op := int(c)
			n := 1
			if c == 12 {
				if i+1 >= len(b) {
					return nil, errSubset
				}
				op = 1200 + int(b[i+1])
				n = 2
			}
			out = append(out, dictEntry{op: op, raw: b[start:i], vals: vals})
			vals = nil
			i += n
			start = i
			if len(out) > 4096 {
				return nil, errSubset
			}
		case c == 28:
			if i+3 > len(b) {
				return nil, errSubset
			}
			vals = append(vals, float64(int16(binary.BigEndian.Uint16(b[i+1:]))))
			i += 3
		case c == 29:
			if i+5 > len(b) {
				return nil, errSubset
			}
			vals = append(vals, float64(int32(binary.BigEndian.Uint32(b[i+1:]))))
			i += 5
		case c == 30:
			i++
			for i < len(b) && b[i]&0x0f != 0x0f && b[i]>>4 != 0x0f {
				i++
			}
			i++
			vals = append(vals, 0) // reals are never offsets
		case c >= 32 && c <= 246:
			vals = append(vals, float64(int(c)-139))
			i++
		case c >= 247 && c <= 250:
			if i+2 > len(b) {
				return nil, errSubset
			}
			vals = append(vals, float64((int(c)-247)*256+int(b[i+1])+108))
			i += 2
		case c >= 251 && c <= 254:
			if i+2 > len(b) {
				return nil, errSubset
			}
			vals = append(vals, float64(-(int(c)-251)*256-int(b[i+1])-108))
			i += 2
		default:
			return nil, errSubset
		}
		if len(vals) > 48 {
			return nil, errSubset
		}
	}
	return out, nil
}

func dictInt(v int) []byte {
	return []byte{29, byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}

func appendOp(b []byte, op int) []byte {
	if op >= 1200 {
		return append(b, 12, byte(op-1200))
	}
	return append(b, byte(op))
}

func (e dictEntry) bytes() []byte {
	return appendOp(append([]byte(nil), e.raw...), e.op)
}

func (e dictEntry) offset(i int) (int, bool) {
	if i >= len(e.vals) {
		return 0, false
	}
	v := e.vals[i]
	if v < 0 || v > 1<<30 {
		return 0, false
	}
	return int(v), true
}

func findOp(es []dictEntry, op int) (dictEntry, bool) {
	for _, e := range es {
		if e.op == op {
			return e, true
		}
	}
	return dictEntry{}, false
}

type cffPrivate struct {
	dict  []dictEntry
	subrs [][]byte
	raw   []byte // local subrs INDEX (nil: none)
}

func parsePrivate(cff []byte, pe dictEntry) (cffPrivate, error) {
	var p cffPrivate
	size, ok1 := pe.offset(0)
	off, ok2 := pe.offset(1)
	if !ok1 || !ok2 || off > len(cff) || size > len(cff)-off {
		return p, errSubset
	}
	es, err := parseCFFDict(cff[off : off+size])
	if err != nil {
		return p, err
	}
	p.dict = es
	if se, ok := findOp(es, 19); ok {
		so, ok := se.offset(0)
		if !ok {
			return p, errSubset
		}
		ix, err := parseCFFIndex(cff, off+so)
		if err != nil {
			return p, err
		}
		p.subrs = ix.items
		p.raw = cff[off+so : ix.end]
	}
	return p, nil
}

// SubsetCFF subsets a CFF (version 1) table to the glyphs in used plus
// .notdef; see the package comment above for the output form.
func SubsetCFF(cff []byte, used map[uint16]bool) ([]byte, error) {
	if len(cff) < 4 || cff[0] != 1 {
		return nil, errSubset
	}
	hdr := int(cff[2])
	if hdr < 4 || hdr > len(cff) {
		return nil, errSubset
	}
	nameIx, err := parseCFFIndex(cff, hdr)
	if err != nil || len(nameIx.items) == 0 {
		return nil, errSubset
	}
	topIx, err := parseCFFIndex(cff, nameIx.end)
	if err != nil || len(topIx.items) == 0 {
		return nil, errSubset
	}
	strIx, err := parseCFFIndex(cff, topIx.end)
	if err != nil {
		return nil, errSubset
	}
	gsubrIx, err := parseCFFIndex(cff, strIx.end)
	if err != nil {
		return nil, errSubset
	}
	top, err := parseCFFDict(topIx.items[0])
	if err != nil {
		return nil, err
	}
	if ct, ok := findOp(top, 1206); ok && len(ct.vals) > 0 && ct.vals[0] != 2 {
		return nil, errSubset // Type 1 charstrings
	}
	cse, ok := findOp(top, 17)
	if !ok {
		return nil, errSubset
	}
	csOff, ok := cse.offset(0)
	if !ok {
		return nil, errSubset
	}
	csIx, err := parseCFFIndex(cff, csOff)
	if err != nil || len(csIx.items) == 0 {
		return nil, errSubset
	}
	nGlyphs := len(csIx.items)
	_, isCID := findOp(top, 1230)

	// font dicts and private dicts
	var fds [][]dictEntry
	var privs []cffPrivate
	fdOf := func(g int) int { return 0 }
	if isCID {
		fae, ok := findOp(top, 1236)
		if !ok {
			return nil, errSubset
		}
		faOff, ok := fae.offset(0)
		if !ok {
			return nil, errSubset
		}
		faIx, err := parseCFFIndex(cff, faOff)
		if err != nil || len(faIx.items) == 0 || len(faIx.items) > 256 {
			return nil, errSubset
		}
		for _, it := range faIx.items {
			es, err := parseCFFDict(it)
			if err != nil {
				return nil, err
			}
			pe, ok := findOp(es, 18)
			if !ok {
				return nil, errSubset
			}
			pv, err := parsePrivate(cff, pe)
			if err != nil {
				return nil, err
			}
			fds = append(fds, es)
			privs = append(privs, pv)
		}
		fse, ok := findOp(top, 1237)
		if !ok {
			return nil, errSubset
		}
		fsOff, ok := fse.offset(0)
		if !ok {
			return nil, errSubset
		}
		sel, err := parseFDSelect(cff, fsOff, nGlyphs, len(fds))
		if err != nil {
			return nil, err
		}
		fdOf = func(g int) int { return int(sel[g]) }
	} else {
		pe, ok := findOp(top, 18)
		if !ok {
			return nil, errSubset
		}
		pv, err := parsePrivate(cff, pe)
		if err != nil {
			return nil, err
		}
		fds = append(fds, nil)
		privs = append(privs, pv)
	}

	keep := map[int]bool{0: true}
	maxG := 0
	for g := range used {
		if int(g) < nGlyphs {
			keep[int(g)] = true
			if int(g) > maxG {
				maxG = int(g)
			}
		}
	}
	if !isCID {
		for g := range keep {
			if usesSeac(csIx.items[g], gsubrIx.items, privs[0].subrs) {
				return nil, errSeac
			}
		}
	}
	nn := maxG + 1

	// strings: the originals plus the ROS registry and ordering
	if len(strIx.items) > 0xFFFF-2 {
		return nil, errSubset // no room for the two ROS strings in a CFF INDEX
	}
	strs := append(append([][]byte(nil), strIx.items...), []byte("Adobe"), []byte("Identity"))
	sidAdobe := 391 + len(strIx.items)

	// charset: identity (format 2, one range), CIDs 1..nn-1
	var charset []byte
	if nn > 1 {
		charset = []byte{2, 0, 1, byte((nn - 2) >> 8), byte(nn - 2)}
	} else {
		charset = []byte{0}
	}
	// FDSelect format 3
	fdsel := []byte{3, 0, 0}
	nr := 0
	last := -1
	for g := 0; g < nn; g++ {
		fd := fdOf(g)
		if fd != last {
			fdsel = append(fdsel, byte(g>>8), byte(g), byte(fd))
			nr++
			last = fd
		}
	}
	fdsel = append(fdsel, byte(nn>>8), byte(nn))
	binary.BigEndian.PutUint16(fdsel[1:], uint16(nr))
	// charstrings
	cs := make([][]byte, nn)
	for g := 0; g < nn; g++ {
		if keep[g] {
			cs[g] = csIx.items[g]
		} else {
			cs[g] = []byte{14} // endchar
		}
	}
	csData := writeCFFIndex(cs)
	// private dicts (Subrs right after each)
	privData := make([][]byte, len(privs))
	totalPriv := 0
	for i, pv := range privs {
		var b []byte
		for _, e := range pv.dict {
			if e.op != 19 {
				eb := e.bytes()
				if totalPriv+len(b)+len(eb) > maxFontProgram {
					return nil, errSubset
				}
				b = append(b, eb...)
			}
		}
		if pv.raw != nil {
			if totalPriv+len(b)+6+len(pv.raw) > maxFontProgram {
				return nil, errSubset
			}
			b = append(b, dictInt(len(b)+6)...)
			b = append(b, 19)
			b = append(b, pv.raw...)
		}
		totalPriv += len(b)
		privData[i] = b
	}
	privDictSize := func(i int) int {
		if privs[i].raw == nil {
			return len(privData[i])
		}
		return len(privData[i]) - len(privs[i].raw)
	}
	// font dicts (Private operands filled once offsets are known)
	fdDict := func(i int, privOff int) []byte {
		var b []byte
		for _, e := range fds[i] {
			if e.op != 18 {
				b = append(b, e.bytes()...)
			}
		}
		b = append(b, dictInt(privDictSize(i))...)
		b = append(b, dictInt(privOff)...)
		return append(b, 18)
	}
	topDict := func(charsetOff, fdselOff, csOff, faOff int) []byte {
		b := append(dictInt(sidAdobe), dictInt(sidAdobe+1)...)
		b = append(b, 139) // supplement 0
		b = append(b, 12, 30)
		for _, e := range top {
			switch e.op {
			case 15, 16, 17, 18, 1230, 1234, 1236, 1237, 1220:
				continue
			}
			b = append(b, e.bytes()...)
		}
		b = append(b, dictInt(nn)...)
		b = append(b, 12, 34)
		b = append(b, dictInt(charsetOff)...)
		b = append(b, 15)
		b = append(b, dictInt(csOff)...)
		b = append(b, 17)
		b = append(b, dictInt(faOff)...)
		b = append(b, 12, 36)
		b = append(b, dictInt(fdselOff)...)
		b = append(b, 12, 37)
		return b
	}
	nameData := cff[hdr:nameIx.end]
	if len(nameIx.items) != 1 {
		// a FontSet: the output holds one Top DICT, so one name
		nameData = writeCFFIndex(nameIx.items[:1])
	}
	strData := writeCFFIndex(strs)
	gsubrData := cff[strIx.end:gsubrIx.end]
	// layout pass with placeholder offsets (all offsets are 5 bytes)
	topData := writeCFFIndex([][]byte{topDict(0, 0, 0, 0)})
	pos := 4 + len(nameData) + len(topData) + len(strData) + len(gsubrData)
	charsetOff := pos
	pos += len(charset)
	fdselOff := pos
	pos += len(fdsel)
	csOff2 := pos
	pos += len(csData)
	faOff := pos
	fdItems := make([][]byte, len(fds))
	for i := range fds {
		fdItems[i] = fdDict(i, 0)
	}
	pos += len(writeCFFIndex(fdItems))
	privOffs := make([]int, len(privs))
	for i := range privs {
		privOffs[i] = pos
		pos += len(privData[i])
	}
	if pos > maxFontProgram {
		return nil, errSubset
	}
	for i := range fds {
		fdItems[i] = fdDict(i, privOffs[i])
	}
	topData = writeCFFIndex([][]byte{topDict(charsetOff, fdselOff, csOff2, faOff)})
	out := make([]byte, 0, pos)
	out = append(out, 1, 0, 4, 4)
	out = append(out, nameData...)
	out = append(out, topData...)
	out = append(out, strData...)
	out = append(out, gsubrData...)
	out = append(out, charset...)
	out = append(out, fdsel...)
	out = append(out, csData...)
	out = append(out, writeCFFIndex(fdItems)...)
	for i := range privs {
		out = append(out, privData[i]...)
	}
	if len(out) != pos {
		return nil, errSubset
	}
	return out, nil
}

func parseFDSelect(b []byte, pos, n, nfd int) ([]uint8, error) {
	if pos >= len(b) {
		return nil, errSubset
	}
	sel := make([]uint8, n)
	switch b[pos] {
	case 0:
		if pos+1+n > len(b) {
			return nil, errSubset
		}
		for g := 0; g < n; g++ {
			fd := b[pos+1+g]
			if int(fd) >= nfd {
				return nil, errSubset
			}
			sel[g] = fd
		}
	case 3:
		if pos+3 > len(b) {
			return nil, errSubset
		}
		nr := int(binary.BigEndian.Uint16(b[pos+1:]))
		if nr == 0 || pos+3+3*nr+2 > len(b) {
			return nil, errSubset
		}
		for i := 0; i < nr; i++ {
			p := pos + 3 + 3*i
			first := int(binary.BigEndian.Uint16(b[p:]))
			fd := b[p+2]
			next := int(binary.BigEndian.Uint16(b[p+3:]))
			if int(fd) >= nfd || next < first {
				return nil, errSubset
			}
			for g := first; g < next && g < n; g++ {
				sel[g] = fd
			}
		}
	default:
		return nil, errSubset
	}
	return sel, nil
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

// usesSeac reports whether a Type 2 charstring ends with a seac-style
// endchar (4 or 5 operands), following subroutine calls.
func usesSeac(cs []byte, gsubrs, lsubrs [][]byte) bool {
	st := seacScan{gsubrs: gsubrs, lsubrs: lsubrs, budget: 200000}
	st.run(cs, 0)
	return st.seac
}

type seacScan struct {
	gsubrs, lsubrs [][]byte
	stack          []float64
	stems          int
	seac, done     bool
	budget         int
	width          bool // the width operand was seen (first stack-clearing op)
}

func (s *seacScan) run(cs []byte, depth int) {
	if depth > 10 {
		s.done = true
		return
	}
	for i := 0; i < len(cs) && !s.done; {
		s.budget--
		if s.budget < 0 {
			s.done = true
			return
		}
		c := cs[i]
		switch {
		case c == 28:
			if i+3 > len(cs) {
				s.done = true
				return
			}
			s.push(float64(int16(binary.BigEndian.Uint16(cs[i+1:]))))
			i += 3
			continue
		case c >= 32 && c <= 246:
			s.push(float64(int(c) - 139))
			i++
			continue
		case c >= 247 && c <= 250:
			if i+2 > len(cs) {
				s.done = true
				return
			}
			s.push(float64((int(c)-247)*256 + int(cs[i+1]) + 108))
			i += 2
			continue
		case c >= 251 && c <= 254:
			if i+2 > len(cs) {
				s.done = true
				return
			}
			s.push(float64(-(int(c)-251)*256 - int(cs[i+1]) - 108))
			i += 2
			continue
		case c == 255:
			if i+5 > len(cs) {
				s.done = true
				return
			}
			s.push(float64(int32(binary.BigEndian.Uint32(cs[i+1:]))) / 65536)
			i += 5
			continue
		}
		i++
		switch c {
		case 1, 3, 18, 23: // hstem vstem hstemhm vstemhm
			s.stems += len(s.stack) / 2
			s.stack = s.stack[:0]
		case 19, 20: // hintmask cntrmask
			s.stems += len(s.stack) / 2
			s.stack = s.stack[:0]
			i += (s.stems + 7) / 8
		case 10, 29: // callsubr callgsubr
			if len(s.stack) == 0 {
				s.done = true
				return
			}
			subrs := s.lsubrs
			if c == 29 {
				subrs = s.gsubrs
			}
			idx := int(s.stack[len(s.stack)-1]) + subrBias(len(subrs))
			s.stack = s.stack[:len(s.stack)-1]
			if idx < 0 || idx >= len(subrs) {
				s.done = true
				return
			}
			s.run(subrs[idx], depth+1)
		case 11: // return
			return
		case 14: // endchar
			if len(s.stack) >= 4 {
				s.seac = true
			}
			s.done = true
			return
		case 12:
			if i >= len(cs) {
				s.done = true
				return
			}
			s.escape(cs[i])
			i++
		default:
			s.stack = s.stack[:0]
		}
	}
}

// escape applies a two-byte (12 x) operator: the Type 2 arithmetic and
// stack operators keep (part of) the stack, so an endchar after them can
// still be a seac-style accent; the others (flex, dotsection) clear it.
func (s *seacScan) escape(op byte) {
	n := len(s.stack)
	pop := func(k int) bool {
		if n < k {
			s.stack = s.stack[:0]
			return false
		}
		return true
	}
	switch op {
	case 3, 4, 10, 11, 12, 15, 24: // and or add sub div eq mul
		if pop(2) {
			a, b := s.stack[n-2], s.stack[n-1]
			v := 0.0
			switch op {
			case 10:
				v = a + b
			case 11:
				v = a - b
			case 12:
				if b != 0 {
					v = a / b
				}
			case 24:
				v = a * b
			}
			s.stack = append(s.stack[:n-2], v)
		}
	case 5, 9, 14, 26, 21: // not abs neg sqrt get
		if pop(1) {
			switch op {
			case 9:
				if s.stack[n-1] < 0 {
					s.stack[n-1] = -s.stack[n-1]
				}
			case 14:
				s.stack[n-1] = -s.stack[n-1]
			default:
				s.stack[n-1] = 0
			}
		}
	case 18: // drop
		if pop(1) {
			s.stack = s.stack[:n-1]
		}
	case 27: // dup
		if pop(1) {
			s.push(s.stack[n-1])
		}
	case 28: // exch
		if pop(2) {
			s.stack[n-2], s.stack[n-1] = s.stack[n-1], s.stack[n-2]
		}
	case 29: // index (approximate: the value is not tracked)
		if pop(1) {
			s.stack[n-1] = 0
		}
	case 30, 20: // roll put
		if pop(2) {
			s.stack = s.stack[:n-2]
		}
	case 22: // ifelse
		if pop(4) {
			s.stack = append(s.stack[:n-4], 0)
		}
	case 23: // random
		s.push(0)
	default:
		s.stack = s.stack[:0]
	}
}

func (s *seacScan) push(v float64) {
	if len(s.stack) < 48 {
		s.stack = append(s.stack, v)
	}
}

// cffOf returns the CFF table of a font with CFF outlines.
func cffOf(f *sfnt.Font) []byte {
	if f == nil || f.OutlineFormat() != sfnt.OutlineCFF {
		return nil
	}
	return f.Table("CFF ")
}

// seacInfo holds what the per-glyph seac check needs.
type seacInfo struct {
	cs, gsubrs, lsubrs [][]byte
	cid                bool
}

// parseSeacInfo parses the charstrings and subroutines of a CFF table
// (an empty info on error: SubsetCFF validated the table already).
func parseSeacInfo(cff []byte) *seacInfo {
	si := &seacInfo{}
	if len(cff) < 4 {
		return si
	}
	hdr := int(cff[2])
	nameIx, err := parseCFFIndex(cff, hdr)
	if err != nil {
		return si
	}
	topIx, err := parseCFFIndex(cff, nameIx.end)
	if err != nil || len(topIx.items) == 0 {
		return si
	}
	strIx, err := parseCFFIndex(cff, topIx.end)
	if err != nil {
		return si
	}
	gsubrIx, err := parseCFFIndex(cff, strIx.end)
	if err != nil {
		return si
	}
	top, err := parseCFFDict(topIx.items[0])
	if err != nil {
		return si
	}
	if _, ok := findOp(top, 1230); ok {
		si.cid = true
		return si
	}
	cse, ok := findOp(top, 17)
	if !ok {
		return si
	}
	off, ok := cse.offset(0)
	if !ok {
		return si
	}
	csIx, err := parseCFFIndex(cff, off)
	if err != nil {
		return si
	}
	if pe, ok := findOp(top, 18); ok {
		if pv, err := parsePrivate(cff, pe); err == nil {
			si.lsubrs = pv.subrs
		}
	}
	si.cs, si.gsubrs = csIx.items, gsubrIx.items
	return si
}
