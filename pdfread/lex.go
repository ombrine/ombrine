package pdfread

import (
	"bytes"
	"errors"
	"math"
)

// Lexer and object parser. The lexer works on a byte slice and never
// allocates for numbers, keywords and delimiters; names and strings
// that need unescaping are copied.

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokInt
	tokReal
	tokName
	tokString // literal or hex string (decoded bytes)
	tokArrayOpen
	tokArrayClose
	tokDictOpen
	tokDictClose
	tokBraceOpen
	tokBraceClose
	tokKeyword
)

type token struct {
	kind tokKind
	i    int
	f    float64
	b    []byte // name (decoded), string (decoded) or keyword bytes
}

// maxNesting bounds array/dictionary nesting in the object parser.
const maxNesting = 64

var errSyntax = errors.New("pdf: syntax error")

func isWhite(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func isDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

// isRegular reports whether c is neither white space nor a delimiter.
func isRegular(c byte) bool { return !isWhite(c) && !isDelim(c) }

type lexer struct {
	data []byte
	pos  int
	// scratch for unescaping (reused when the caller copies)
	buf []byte
	// budget, when set, is polled while long runs of white space,
	// comments and stray delimiters are skipped; a stopped budget ends
	// the data (tokEOF).
	budget *Budget
}

// skipPoll is how many skipped bytes pass between budget polls.
const skipPoll = 1 << 16

func (l *lexer) skipWhite() {
	d := l.data
	for l.pos < len(d) {
		c := d[l.pos]
		if isWhite(c) {
			l.pos++
			continue
		}
		if c == '%' {
			for l.pos < len(d) && d[l.pos] != '\n' && d[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}

// next returns the next token. Malformed bytes are skipped rather than
// reported (PDF readers are lenient); the token's byte slices are only
// valid until the next call when copyOut is false.
func (l *lexer) next() token {
	d := l.data
	// Skip white space, comments, stray ')' and lone '>' in a loop: this
	// used to recurse once per stray byte, so a few MB of ")" overflowed
	// the goroutine stack (fatal, not recoverable).
	mark := l.pos
	for {
		l.skipWhite()
		if l.pos >= len(d) {
			return token{kind: tokEOF}
		}
		c := d[l.pos]
		if c != ')' && (c != '>' || (l.pos+1 < len(d) && d[l.pos+1] == '>')) {
			break
		}
		l.pos++
		if l.budget != nil && l.pos-mark >= skipPoll {
			mark = l.pos
			if l.budget.Err() != nil {
				l.pos = len(d)
				return token{kind: tokEOF}
			}
		}
	}
	c := d[l.pos]
	switch c {
	case '[':
		l.pos++
		return token{kind: tokArrayOpen}
	case ']':
		l.pos++
		return token{kind: tokArrayClose}
	case '{':
		l.pos++
		return token{kind: tokBraceOpen}
	case '}':
		l.pos++
		return token{kind: tokBraceClose}
	case '<':
		if l.pos+1 < len(d) && d[l.pos+1] == '<' {
			l.pos += 2
			return token{kind: tokDictOpen}
		}
		return l.hexString()
	case '>':
		// only ">>" gets here: a lone '>' was skipped above
		l.pos += 2
		return token{kind: tokDictClose}
	case '(':
		return l.litString()
	case '/':
		return l.name()
	}
	if c == '+' || c == '-' || c == '.' || (c >= '0' && c <= '9') {
		if t, ok := l.number(); ok {
			return t
		}
	}
	start := l.pos
	for l.pos < len(d) && isRegular(d[l.pos]) {
		l.pos++
	}
	if l.pos == start { // cannot happen (c is regular), but never loop
		l.pos++
	}
	return token{kind: tokKeyword, b: d[start:l.pos]}
}

// number parses an integer or real. Lenient like pdf.js: repeated signs
// ("--5") count as one, a sign or dot without digits is 0.
func (l *lexer) number() (token, bool) {
	d := l.data
	p := l.pos
	neg := false
	for p < len(d) && (d[p] == '+' || d[p] == '-') {
		if d[p] == '-' {
			neg = true
		}
		p++
	}
	var ip int64
	digits := 0
	overflow := false
	for p < len(d) && d[p] >= '0' && d[p] <= '9' {
		if ip > (math.MaxInt64-9)/10 {
			overflow = true
		} else {
			ip = ip*10 + int64(d[p]-'0')
		}
		digits++
		p++
	}
	real := false
	frac := 0.0
	if p < len(d) && d[p] == '.' {
		real = true
		p++
		scale := 0.1
		for p < len(d) && d[p] >= '0' && d[p] <= '9' {
			frac += float64(d[p]-'0') * scale
			scale *= 0.1
			digits++
			p++
		}
	}
	// exponent forms are not PDF syntax but appear in broken writers
	if real && digits > 0 && p+1 < len(d) && (d[p] == 'e' || d[p] == 'E') && (d[p+1] == '-' || d[p+1] == '+' || d[p+1] >= '0' && d[p+1] <= '9') {
		q := p + 1
		eneg := false
		if d[q] == '-' || d[q] == '+' {
			eneg = d[q] == '-'
			q++
		}
		e := 0
		for q < len(d) && d[q] >= '0' && d[q] <= '9' {
			if e < 400 {
				e = e*10 + int(d[q]-'0')
			}
			q++
		}
		if q < len(d) && isRegular(d[q]) {
			// not a number after all
		} else {
			if eneg {
				e = -e
			}
			v := (float64(ip) + frac) * math.Pow(10, float64(e))
			if neg {
				v = -v
			}
			if math.IsInf(v, 0) || math.IsNaN(v) {
				v = 0
			}
			l.pos = q
			return token{kind: tokReal, f: v}, true
		}
	}
	if digits == 0 {
		// "-" or "." alone; a following regular char makes it a keyword
		if p < len(d) && isRegular(d[p]) {
			return token{}, false
		}
		l.pos = p
		return token{kind: tokInt, i: 0}, true
	}
	// trailing junk glued to a number ("12abc"): treat the number as
	// ending here (pdf.js does the same for e.g. "0.0-1")
	l.pos = p
	if real || overflow || ip > 1<<53 {
		v := float64(ip) + frac
		if overflow {
			v = 1e18
		}
		if neg {
			v = -v
		}
		return token{kind: tokReal, f: v}, true
	}
	v := int(ip)
	if neg {
		v = -v
	}
	return token{kind: tokInt, i: v}, true
}

func unhex(c byte) int {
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

// maxNameBytes caps the bytes of a name object kept by the lexer (the
// rest of a longer name is skipped).
const maxNameBytes = 4096

func (l *lexer) name() token {
	d := l.data
	l.pos++ // '/'
	start := l.pos
	esc := false
	for l.pos < len(d) && isRegular(d[l.pos]) {
		if d[l.pos] == '#' {
			esc = true
		}
		l.pos++
	}
	raw := d[start:l.pos]
	if len(raw) > maxNameBytes {
		raw = raw[:maxNameBytes] // (PDF's own limit is 127 bytes)
	}
	if !esc {
		return token{kind: tokName, b: raw}
	}
	l.buf = l.buf[:0]
	for i := 0; i < len(raw); i++ {
		if raw[i] == '#' && i+2 < len(raw) {
			h, lo := unhex(raw[i+1]), unhex(raw[i+2])
			if h >= 0 && lo >= 0 {
				l.buf = append(l.buf, byte(h<<4|lo))
				i += 2
				continue
			}
		}
		l.buf = append(l.buf, raw[i])
	}
	return token{kind: tokName, b: l.buf}
}

func (l *lexer) hexString() token {
	d := l.data
	l.pos++ // '<'
	l.buf = l.buf[:0]
	hi := -1
	for l.pos < len(d) {
		c := d[l.pos]
		l.pos++
		if c == '>' {
			break
		}
		v := unhex(c)
		if v < 0 {
			continue // white space and junk are ignored
		}
		if hi < 0 {
			hi = v
		} else {
			l.buf = append(l.buf, byte(hi<<4|v))
			hi = -1
		}
	}
	if hi >= 0 {
		l.buf = append(l.buf, byte(hi<<4))
	}
	return token{kind: tokString, b: l.buf}
}

func (l *lexer) litString() token {
	d := l.data
	l.pos++ // '('
	start := l.pos
	// fast path: no escapes, no CR
	depth := 1
	p := l.pos
	simple := true
	for p < len(d) {
		c := d[p]
		if c == '\\' || c == '\r' {
			simple = false
			break
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				break
			}
		}
		p++
	}
	if simple {
		l.pos = min(p+1, len(d))
		return token{kind: tokString, b: d[start:min(p, len(d))]}
	}
	l.buf = l.buf[:0]
	depth = 1
	for l.pos < len(d) {
		c := d[l.pos]
		l.pos++
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return token{kind: tokString, b: l.buf}
			}
		case '\r':
			// end-of-line in a string is a newline
			if l.pos < len(d) && d[l.pos] == '\n' {
				l.pos++
			}
			c = '\n'
		case '\\':
			if l.pos >= len(d) {
				continue
			}
			e := d[l.pos]
			l.pos++
			switch e {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case '\r':
				if l.pos < len(d) && d[l.pos] == '\n' {
					l.pos++
				}
				continue
			case '\n':
				continue
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && l.pos < len(d) && d[l.pos] >= '0' && d[l.pos] <= '7'; k++ {
						v = v*8 + int(d[l.pos]-'0')
						l.pos++
					}
					c = byte(v)
				} else {
					c = e // \( \) \\ and unknown escapes
				}
			}
		}
		l.buf = append(l.buf, c)
	}
	return token{kind: tokString, b: l.buf}
}

// ---- object parser ----

// parser reads objects from a lexer, resolving "n g R" references.
type parser struct {
	lex   lexer
	peek  []token // lookahead (copies of byte slices where needed)
	depth int
	// strings found in an encrypted indirect object are decrypted by the
	// caller after parsing (decryptObject).
}

func newParser(data []byte, pos int) *parser {
	return &parser{lex: lexer{data: data, pos: pos}}
}

func (p *parser) nextTok() token {
	if n := len(p.peek); n > 0 {
		t := p.peek[0]
		p.peek = p.peek[1:]
		return t
	}
	return p.lex.next()
}

// peekTok returns the k-th upcoming token (0-based) without consuming.
func (p *parser) peekTok(k int) token {
	for len(p.peek) <= k {
		t := p.lex.next()
		if t.kind == tokString || t.kind == tokName {
			t.b = append([]byte(nil), t.b...) // l.buf is reused
		}
		p.peek = append(p.peek, t)
	}
	return p.peek[k]
}

// object parses one object. It returns keyword tokens as keyword
// values (the caller decides what they mean) and errSyntax at EOF.
func (p *parser) object() (Object, error) {
	t := p.nextTok()
	return p.objectFrom(t)
}

func (p *parser) objectFrom(t token) (Object, error) {
	switch t.kind {
	case tokEOF:
		return nil, errSyntax
	case tokInt:
		// "n g R" ?
		if t.i >= 0 {
			t1 := p.peekTok(0)
			if t1.kind == tokInt && t1.i >= 0 {
				t2 := p.peekTok(1)
				if t2.kind == tokKeyword && len(t2.b) == 1 && t2.b[0] == 'R' {
					p.peek = p.peek[2:]
					return Ref{Num: t.i, Gen: t1.i}, nil
				}
			}
		}
		return t.i, nil
	case tokReal:
		return t.f, nil
	case tokName:
		return internName(t.b), nil
	case tokString:
		return String(t.b), nil
	case tokArrayOpen:
		if p.depth >= maxNesting {
			return nil, errSyntax
		}
		p.depth++
		defer func() { p.depth-- }()
		arr := Array{}
		for {
			t := p.nextTok()
			switch t.kind {
			case tokArrayClose:
				return arr, nil
			case tokEOF:
				return arr, nil
			case tokDictClose:
				continue
			case tokKeyword:
				if isObjEnd(t.b) {
					p.unread(t)
					return arr, nil
				}
			}
			o, err := p.objectFrom(t)
			if err != nil {
				return arr, err
			}
			arr = append(arr, o)
		}
	case tokDictOpen:
		if p.depth >= maxNesting {
			return nil, errSyntax
		}
		p.depth++
		defer func() { p.depth-- }()
		d := Dict{}
		for {
			t := p.nextTok()
			switch t.kind {
			case tokDictClose, tokEOF:
				return d, nil
			case tokName:
				key := internName(t.b)
				vt := p.nextTok()
				if vt.kind == tokDictClose {
					return d, nil
				}
				if vt.kind == tokKeyword && isObjEnd(vt.b) {
					p.unread(vt)
					return d, nil
				}
				v, err := p.objectFrom(vt)
				if err != nil {
					return d, err
				}
				if _, isKw := v.(keyword); isKw {
					continue // garbage value
				}
				if v != nil { // a null value is the same as no entry
					d[key] = v
				}
			case tokKeyword:
				if isObjEnd(t.b) {
					p.unread(t)
					return d, nil
				}
				// junk key: skip
			default:
				// non-name key: skip it (pdf.js does the same)
				if t.kind == tokArrayOpen || t.kind == tokDictOpen {
					if _, err := p.objectFrom(t); err != nil {
						return d, err
					}
				}
			}
		}
	case tokKeyword:
		switch string(t.b) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
		return keyword(t.b), nil
	case tokArrayClose, tokDictClose, tokBraceOpen, tokBraceClose:
		return keyword(delimText(t.kind)), nil
	}
	return nil, errSyntax
}

func (p *parser) unread(t token) {
	if t.kind == tokString || t.kind == tokName {
		t.b = append([]byte(nil), t.b...)
	}
	p.peek = append([]token{t}, p.peek...)
}

func delimText(k tokKind) string {
	switch k {
	case tokArrayClose:
		return "]"
	case tokDictClose:
		return ">>"
	case tokBraceOpen:
		return "{"
	case tokBraceClose:
		return "}"
	}
	return ""
}

func isObjEnd(b []byte) bool {
	return bytes.Equal(b, kwEndobj) || bytes.Equal(b, kwStream) || bytes.Equal(b, kwObj) || bytes.Equal(b, kwEndstream)
}

var (
	kwEndobj    = []byte("endobj")
	kwStream    = []byte("stream")
	kwEndstream = []byte("endstream")
	kwObj       = []byte("obj")
)

// common names are interned to save allocations
var nameTable = func() map[string]Name {
	m := map[string]Name{}
	for _, s := range []string{"Type", "Subtype", "Length", "Filter", "DecodeParms", "Font", "XObject", "Resources",
		"Contents", "Parent", "Kids", "Count", "Page", "Pages", "MediaBox", "CropBox", "Rotate", "Width", "Height",
		"BitsPerComponent", "ColorSpace", "Image", "Form", "BBox", "Matrix", "FlateDecode", "DCTDecode", "Widths",
		"FirstChar", "LastChar", "FontDescriptor", "Encoding", "BaseFont", "ToUnicode", "DeviceRGB", "DeviceGray",
		"DeviceCMYK", "ExtGState", "Pattern", "Shading", "ProcSet", "Annots", "Rect", "N", "S", "D", "W", "Predictor",
		"Columns", "Colors", "Group", "SMask", "Mask", "Decode", "ImageMask", "Interpolate", "Name", "Ca", "CA",
		"BM", "Normal", "Index", "Size", "Prev", "Root", "Info", "Encrypt", "ID", "First", "Next", "Last", "Title",
		"Dest", "A", "URI", "Font", "Type1", "TrueType", "Type0", "Type3", "CIDFontType0", "CIDFontType2",
		"DescendantFonts", "Identity-H", "FontFile", "FontFile2", "FontFile3", "Flags", "Differences", "WinAnsiEncoding"} {
		m[s] = Name(s)
	}
	return m
}()

func internName(b []byte) Name {
	if n, ok := nameTable[string(b)]; ok {
		return n
	}
	return Name(b)
}
