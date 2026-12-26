package pdffont

import (
	"bytes"
	"errors"
	"sort"

	"browser/gfx/text/sfnt"
)

// Type 1 font programs: PFB segments, PFA or PDF FontFile cleartext, the
// eexec-encrypted private part (binary or hex, located by content: the
// PDF Length1/Length2/Length3 values are ignored), the Private dictionary
// (lenIV, Subrs) and CharStrings.

// Type1 is a parsed Type 1 font. It is immutable and safe for concurrent
// use.
type Type1 struct {
	name      string
	matrix    [6]float64
	bbox      [4]float64
	enc       [256]string
	weightVec []float64 // Multiple Master /WeightVector (nil for single-master fonts)

	priv   []byte            // owned buffer holding the decrypted charstrings
	subrs  [][]byte          // decrypted Subrs (lenIV bytes removed); nil entries are missing
	glyphs map[string][]byte // decrypted CharStrings (lenIV bytes removed)
	names  []string          // sorted glyph names
}

const maxMMMasters = 16

const (
	eexecKey      = 55665
	charstringKey = 4330
)

// decrypt deciphers src into dst (len(dst) >= len(src)) with the Type 1
// encryption algorithm and key r. dst may alias src.
func decrypt(dst, src []byte, r uint16) {
	for i, c := range src {
		dst[i] = c ^ byte(r>>8)
		r = (uint16(c)+r)*52845 + 22719
	}
}

// ParseType1 parses a Type 1 font program: a PDF FontFile stream (cleartext
// part followed by the binary or hex eexec part, whatever the stream's
// Length1/Length2 say), a PFA or a PFB file. It keeps no reference to data.
//
// A font whose private part is damaged keeps the Subrs and CharStrings
// read before the damage; ParseType1 fails only when no glyph at all could
// be read.
func ParseType1(data []byte) (f *Type1, err error) {
	defer recoverErr(&err)
	if len(data) > MaxFontSize {
		return nil, ErrTooLarge
	}
	f, err = parseType1(data, false)
	if err == errRetryBinary {
		// Binary eexec data whose first four bytes happen to be hex
		// digits.
		f, err = parseType1(data, true)
	}
	return f, err
}

var errRetryBinary = errors.New("pdffont: retry eexec as binary")

func parseType1(data []byte, forceBinary bool) (f *Type1, err error) {
	clear, priv, owned, hex := splitType1(data, forceBinary)
	f = &Type1{matrix: DefaultFontMatrix, enc: StandardEncoding}
	var st t1state
	f.parseDict(clear, &st, false)
	if priv == nil {
		// No eexec section: an unencrypted font (rare); the whole
		// program is parsed as one dictionary.
		priv = clear
	}
	if !owned {
		priv = bytes.Clone(priv) // charstrings are decrypted in place
	}
	f.priv = priv
	f.parseDict(priv, &st, true)
	if len(f.glyphs) == 0 {
		if hex {
			return nil, errRetryBinary
		}
		return nil, ErrFormat
	}
	// Decrypt the charstrings in place now that lenIV is known.
	lenIV := 4
	if st.haveLenIV {
		lenIV = st.lenIV
	}
	fix := func(cs []byte) []byte {
		if lenIV < 0 {
			return cs
		}
		decrypt(cs, cs, charstringKey)
		if lenIV >= len(cs) {
			return cs[:0]
		}
		return cs[lenIV:]
	}
	for i, s := range f.subrs {
		if s != nil {
			f.subrs[i] = fix(s)
		}
	}
	f.names = make([]string, 0, len(f.glyphs))
	for n, cs := range f.glyphs {
		f.glyphs[n] = fix(cs)
		f.names = append(f.names, n)
	}
	sort.Strings(f.names)
	return f, nil
}

// splitType1 separates the cleartext part from the decrypted eexec part.
// priv is nil when there is no eexec section; owned reports whether priv
// is a fresh buffer; hex reports that the eexec part was read as hex.
func splitType1(data []byte, forceBinary bool) (clear, priv []byte, owned, hex bool) {
	if len(data) >= 6 && data[0] == 0x80 && (data[1] == 1 || data[1] == 2) {
		if c, enc, ok := splitPFB(data); ok {
			if enc != nil {
				return c, eexecDecrypt(enc), true, false
			}
			data = c // ASCII-only PFB: treat as PFA
		}
	}
	i := findEexec(data)
	if i < 0 {
		return data, nil, false, false
	}
	clear = data[:i]
	rest := data[i+len("eexec"):]
	// Skip the whitespace after eexec. Hex is recognised by its first
	// four digits; binary data may itself start with whitespace bytes,
	// so candidate start offsets are checked for plausible plaintext.
	j := 0
	for j < len(rest) && isPSSpace(rest[j]) {
		j++
	}
	if !forceBinary && isHexStart(rest[j:]) {
		return clear, eexecDecrypt(decodeHex(rest[j:])), true, true
	}
	one := 0
	if len(rest) > 0 && isPSSpace(rest[0]) {
		one = 1
		if rest[0] == '\r' && len(rest) > 1 && rest[1] == '\n' {
			one = 2
		}
	}
	for _, start := range []int{one, j, 0} {
		if start <= len(rest) && plausibleEexec(rest[start:]) {
			return clear, eexecDecrypt(rest[start:]), true, false
		}
	}
	return clear, eexecDecrypt(rest[one:]), true, false
}

// splitPFB concatenates the ASCII segments before the first binary segment
// (clear) and the binary segments (enc). Truncated segments are clamped.
func splitPFB(data []byte) (clear, enc []byte, ok bool) {
	pos := 0
	var c, e []byte
	for pos+6 <= len(data) && data[pos] == 0x80 {
		typ := data[pos+1]
		n := int(uint32(data[pos+2]) | uint32(data[pos+3])<<8 | uint32(data[pos+4])<<16 | uint32(data[pos+5])<<24)
		pos += 6
		if n < 0 || n > len(data)-pos {
			n = len(data) - pos
		}
		seg := data[pos : pos+n]
		pos += n
		switch typ {
		case 1:
			if e == nil {
				c = append(c, seg...)
			}
		case 2:
			e = append(e, seg...)
		default: // 3 = EOF
			return c, e, c != nil
		}
	}
	return c, e, c != nil
}

// findEexec returns the offset of the "eexec" operator, or -1.
func findEexec(d []byte) int {
	off := 0
	for {
		i := bytes.Index(d[off:], []byte("eexec"))
		if i < 0 {
			return -1
		}
		i += off
		end := i + 5
		if (i == 0 || isPSSpace(d[i-1]) || isPSDelim(d[i-1])) && (end == len(d) || isPSSpace(d[end])) {
			return i
		}
		off = i + 5
	}
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func isHexStart(d []byte) bool {
	if len(d) < 4 {
		return false
	}
	for _, c := range d[:4] {
		if hexVal(c) < 0 {
			return false
		}
	}
	return true
}

// decodeHex decodes hex digits, skipping whitespace and stopping at the
// first other byte.
func decodeHex(d []byte) []byte {
	out := make([]byte, 0, len(d)/2+1)
	hi := -1
	for _, c := range d {
		v := hexVal(c)
		if v < 0 {
			if isPSSpace(c) {
				continue
			}
			break
		}
		if hi < 0 {
			hi = v
		} else {
			out = append(out, byte(hi<<4|v))
			hi = -1
		}
	}
	return out
}

// plausibleEexec reports whether d decrypts to mostly printable text.
func plausibleEexec(d []byte) bool {
	if len(d) < 8 {
		return false
	}
	var buf [68]byte
	n := min(len(d), len(buf))
	decrypt(buf[:n], d[:n], eexecKey)
	good := 0
	for _, c := range buf[4:n] {
		if c >= 32 && c < 127 || c == '\r' || c == '\n' || c == '\t' {
			good++
		}
	}
	return good*10 >= (n-4)*9
}

// eexecDecrypt returns the decrypted eexec section without its 4 random
// leading bytes.
func eexecDecrypt(enc []byte) []byte {
	out := make([]byte, len(enc))
	decrypt(out, enc, eexecKey)
	if len(out) < 4 {
		return out[:0]
	}
	return out[4:]
}

// t1state carries values found while scanning the font dictionaries.
type t1state struct {
	haveName, haveMatrix, haveBBox, haveEnc, haveWeightVec bool
	lenIV                                                  int
	haveLenIV                                              bool
}

// parseDict scans one part of the font (cleartext or decrypted private
// part) for the entries we need. The first occurrence of each wins.
func (f *Type1) parseDict(d []byte, st *t1state, private bool) {
	l := lexer{d: d}
	for {
		t := l.next()
		switch t.kind {
		case tEOF:
			return
		case tName:
			if t.is("closefile") || (!private && t.is("eexec")) {
				return
			}
			continue
		case tLit:
		default:
			continue
		}
		switch string(t.s) {
		case "FontName":
			if st.haveName {
				continue
			}
			if n := l.next(); n.kind == tLit && len(n.s) > 0 {
				f.name = string(n.s[:min(len(n.s), MaxNameLen)])
				st.haveName = true
			}
		case "FontMatrix":
			if st.haveMatrix {
				continue
			}
			var v [6]float64
			if readNums(&l, v[:]) && validMatrix(v) {
				f.matrix = v
				st.haveMatrix = true
			}
		case "FontBBox":
			if st.haveBBox {
				continue
			}
			var v [4]float64
			if readNums(&l, v[:]) {
				f.bbox = v
				st.haveBBox = true
			}
		case "Encoding":
			if st.haveEnc {
				continue
			}
			st.haveEnc = f.parseEncoding(&l)
		case "WeightVector":
			if st.haveWeightVec {
				continue
			}
			if v, ok := readNumSlice(&l, maxMMMasters); ok {
				f.weightVec = v
				st.haveWeightVec = true
			}
		case "lenIV":
			if !private || st.haveLenIV {
				continue
			}
			if v, ok := l.next().intVal(); ok {
				st.lenIV = max(-1, min(v, 255))
				st.haveLenIV = true
			}
		case "Subrs":
			if !private || f.subrs != nil {
				continue
			}
			save := l.pos
			n, ok := l.next().intVal()
			if !ok || n < 0 || !l.next().is("array") {
				l.pos = save
				continue
			}
			f.parseSubrs(&l, n)
		case "CharStrings":
			if !private || f.glyphs != nil {
				continue
			}
			save := l.pos
			n, ok := l.next().intVal()
			if !ok || n < 0 {
				l.pos = save
				continue
			}
			f.parseCharStrings(&l, n)
		}
	}
}

// readNums reads an array or procedure of exactly len(v) numbers.
func readNums(l *lexer, v []float64) bool {
	if l.next().kind != tOpen {
		return false
	}
	n := 0
	for i := 0; i <= len(v); i++ {
		t := l.next()
		switch t.kind {
		case tClose:
			return n == len(v)
		case tNum:
			if n >= len(v) {
				return false
			}
			v[n] = t.num
			n++
		default:
			return false
		}
	}
	return false
}

// readNumSlice reads an array or procedure of 1..maxN finite numbers.
func readNumSlice(l *lexer, maxN int) ([]float64, bool) {
	if l.next().kind != tOpen {
		return nil, false
	}
	var out []float64
	for i := 0; i <= maxN; i++ {
		t := l.next()
		switch t.kind {
		case tClose:
			return out, len(out) > 0
		case tNum:
			if len(out) >= maxN || !finite(t.num) {
				return nil, false
			}
			out = append(out, t.num)
		default:
			return nil, false
		}
	}
	return nil, false
}

// maxEncodingTokens bounds the scan of a custom /Encoding array.
const maxEncodingTokens = 256*8 + 64

// parseEncoding reads the value of /Encoding: StandardEncoding,
// ISOLatin1Encoding, an "n array ... dup code /name put ... def" sequence
// or a literal [/name ...] array.
func (f *Type1) parseEncoding(l *lexer) bool {
	t := l.next()
	switch {
	case t.kind == tName:
		if t.is("ISOLatin1Encoding") {
			f.enc = ISOLatin1Encoding
		}
		return true
	case t.kind == tOpen:
		var enc [256]string
		code := 0
		for i := 0; i < maxEncodingTokens; i++ {
			t := l.next()
			switch t.kind {
			case tLit:
				if code < 256 {
					enc[code] = glyphNameString(t.s)
				}
				code++
			case tClose, tEOF:
				f.enc = enc
				return true
			}
		}
		f.enc = enc
		return true
	case t.kind == tNum:
		var enc [256]string
		for i := 0; i < maxEncodingTokens; i++ {
			save := l.pos
			t := l.next()
			switch {
			case t.kind == tEOF:
				f.enc = enc
				return true
			case t.is("def"), t.is("eexec"), t.is("currentdict"), t.is("closefile"):
				f.enc = enc
				return true
			case t.kind == tLit && (string(t.s) == "CharStrings" || string(t.s) == "Private" ||
				string(t.s) == "FontName" || string(t.s) == "FontMatrix" || string(t.s) == "FontBBox"):
				l.pos = save // missing def: let the caller see this key
				f.enc = enc
				return true
			case t.is("dup"):
				save2 := l.pos
				c, ok := l.next().intVal()
				n := l.next()
				if ok && n.kind == tLit && l.next().is("put") {
					if c >= 0 && c < 256 {
						enc[c] = glyphNameString(n.s)
					}
				} else {
					l.pos = save2
				}
			}
		}
		f.enc = enc
		return true
	}
	return false
}

// glyphNameString converts a glyph name token to the stored form
// (".notdef" is stored as "").
func glyphNameString(s []byte) string {
	if len(s) > MaxNameLen || string(s) == ".notdef" {
		return ""
	}
	return string(s)
}

// readBinary reads "len RD <space> bytes" after the length token: the
// next token (RD, -| or any other name) is skipped, then one byte, then
// n bytes. ok=false when the structure does not match; the data is
// truncated to what is present.
func readBinary(l *lexer, n int) ([]byte, bool) {
	if n < 0 {
		return nil, false
	}
	if t := l.next(); t.kind != tName {
		return nil, false
	}
	start := l.pos + 1
	if start > len(l.d) {
		return nil, false
	}
	if n > len(l.d)-start {
		l.pos = len(l.d)
		return l.d[start:], false // truncated
	}
	l.pos = start + n
	return l.d[start : start+n : start+n], true
}

// isTrailer reports whether t is one of the operators that follow a
// Subrs or CharStrings entry (NP, ND, |, |-, noaccess put/def, readonly).
func isTrailer(t token) bool {
	if t.kind != tName {
		return false
	}
	switch string(t.s) {
	case "NP", "ND", "|", "|-", "noaccess", "readonly", "put", "def", "executeonly":
		return true
	}
	return false
}

// parseSubrs reads "dup i len RD <bytes> NP" entries.
func (f *Type1) parseSubrs(l *lexer, count int) {
	// Each entry takes at least ~10 bytes: cap the array by the input
	// size so a tiny hostile font cannot allocate MaxSubrs slots.
	count = min(count, MaxSubrs, (len(l.d)-l.pos)/8+1)
	f.subrs = make([][]byte, count)
	for {
		save := l.pos
		t := l.next()
		switch {
		case t.is("dup"):
			idx, ok1 := l.next().intVal()
			n, ok2 := l.next().intVal()
			if !ok1 || !ok2 {
				l.pos = save
				return
			}
			b, ok := readBinary(l, n)
			if b != nil && idx >= 0 && idx < count && f.subrs[idx] == nil {
				f.subrs[idx] = b
			}
			if !ok {
				return
			}
		case isTrailer(t):
		default:
			l.pos = save
			return
		}
	}
}

// parseCharStrings reads "/name len RD <bytes> ND" entries up to "end".
func (f *Type1) parseCharStrings(l *lexer, count int) {
	hint := min(count, MaxGlyphs, (len(l.d)-l.pos)/8+1)
	f.glyphs = make(map[string][]byte, hint)
	// Skip "dict dup begin" (any non-literal tokens) before the first
	// entry, within a small budget.
	for i := 0; ; i++ {
		save := l.pos
		t := l.next()
		if t.kind == tLit || t.kind == tEOF || i > 16 {
			l.pos = save
			break
		}
	}
	for {
		save := l.pos
		t := l.next()
		switch {
		case t.kind == tLit:
			n, ok := l.next().intVal()
			if !ok {
				l.pos = save
				return
			}
			b, ok := readBinary(l, n)
			if b != nil && len(t.s) > 0 && len(t.s) <= MaxNameLen {
				name := string(t.s)
				if _, dup := f.glyphs[name]; !dup {
					if len(f.glyphs) >= MaxGlyphs {
						return
					}
					f.glyphs[name] = b
				}
			}
			if !ok {
				return
			}
		case isTrailer(t):
		default:
			// "end" or anything unexpected ends the dictionary.
			l.pos = save
			return
		}
	}
}

// Name returns the PostScript font name (/FontName), or "".
func (f *Type1) Name() string { return f.name }

// FontMatrix returns the font matrix (default [0.001 0 0 0.001 0 0]).
// Outlines are in glyph space; the renderer applies this matrix.
func (f *Type1) FontMatrix() [6]float64 { return f.matrix }

// FontBBox returns the /FontBBox [llx lly urx ury] in glyph space (zero if
// absent).
func (f *Type1) FontBBox() [4]float64 { return f.bbox }

// Encoding returns the font's built-in encoding as glyph names ("" for
// .notdef): StandardEncoding unless the font defines its own /Encoding
// array.
func (f *Type1) Encoding() [256]string { return f.enc }

// HasGlyph reports whether the font has a charstring named name.
func (f *Type1) HasGlyph(name string) bool {
	_, ok := f.glyphs[name]
	return ok
}

// GlyphNames returns the CharStrings names in sorted order (a new slice).
func (f *Type1) GlyphNames() []string {
	return append([]string(nil), f.names...)
}

// NumGlyphs returns the number of CharStrings entries.
func (f *Type1) NumGlyphs() int { return len(f.glyphs) }

// Glyph returns the outline of the named glyph in glyph space (font units,
// y up, not transformed by the FontMatrix) and its advance width (hsbw/sbw
// wx, glyph space). seac accented glyphs are composed from their base and
// accent (looked up through StandardEncoding). Every contour starts with
// sfnt.SegMoveTo and ends at its start point. Hints are ignored.
//
// When the charstring is malformed or exceeds a limit, Glyph returns the
// closed contours decoded so far together with the error; callers may draw
// them. A missing glyph returns ErrNotFound.
func (f *Type1) Glyph(name string) (segs []sfnt.Segment, width float64, err error) {
	defer func() {
		if r := recover(); r != nil {
			segs, width, err = nil, 0, errInternal
		}
	}()
	cs, ok := f.glyphs[name]
	if !ok {
		return nil, 0, ErrNotFound
	}
	in := &t1interp{f: f}
	err = in.glyph(cs)
	return in.segs, in.width, err
}
