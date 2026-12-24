package syntax

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"browser/js/internal/wtf8"
)

// Error is a syntax error with a source position.
type Error struct {
	Msg  string
	File string
	Pos  int
	Line int // 1-based
	Col  int // 1-based (in UTF-16 code units)
}

func (e *Error) Error() string {
	if e.File != "" {
		return fmt.Sprintf("SyntaxError: %s (%s:%d:%d)", e.Msg, e.File, e.Line, e.Col)
	}
	return fmt.Sprintf("SyntaxError: %s (line %d:%d)", e.Msg, e.Line, e.Col)
}

// Source holds program text and a lazily built index for position lookup.
type Source struct {
	Name string
	Text string

	// Interrupt, when set, is polled periodically while the source is
	// parsed, analyzed and compiled; returning true aborts the work with
	// ErrInterrupted. It lets an embedder bound the time spent on huge or
	// pathological inputs.
	Interrupt func() bool
	polls     uint32

	posMu sync.Mutex
	pos   *posIndex
}

// ErrInterrupted is the error reported when Source.Interrupt asks parsing
// or compilation to stop.
var ErrInterrupted = &Error{Msg: "interrupted"}

// Poll panics with ErrInterrupted when the source's Interrupt hook reports
// true. It is cheap enough to call once per token or AST node: the hook is
// only consulted every 1024 calls.
func (s *Source) Poll() {
	s.polls++
	if s.polls&0x3ff == 0 && s.Interrupt != nil && s.Interrupt() {
		panic(ErrInterrupted)
	}
}

// NewSource creates a Source.
func NewSource(name, text string) *Source {
	return &Source{Name: name, Text: text}
}

// posIndex maps byte offsets to (line, column). Line starts are found by
// binary search. Columns count UTF-16 code units, as V8 and JSC report
// them; for lines longer than colStride bytes that are not pure ASCII, a
// checkpoint table (built on first use) bounds the counting to colStride
// bytes, so minified bundles (one line of megabytes) cost O(log n) per
// lookup instead of O(line length).
type posIndex struct {
	lines []int // offsets of line starts
	ascii bool  // the whole text is ASCII: column = byte distance + 1
	cps   map[int][]colCheckpoint
}

// colCheckpoint records the UTF-16 length of line[:off-lineStart].
type colCheckpoint struct {
	off   int // byte offset in Text (a rune boundary)
	units int // UTF-16 units from the line start to off
}

const colStride = 256

func (s *Source) index() *posIndex {
	if s.pos != nil {
		return s.pos
	}
	lines := []int{0}
	t := s.Text
	var hi byte
	for i := 0; i < len(t); i++ {
		c := t[i]
		hi |= c
		switch c {
		case '\n':
			lines = append(lines, i+1)
		case '\r':
			if i+1 < len(t) && t[i+1] == '\n' {
				i++
			}
			lines = append(lines, i+1)
		case 0xE2:
			// U+2028 / U+2029: E2 80 A8 / E2 80 A9
			if i+2 < len(t) && t[i+1] == 0x80 && (t[i+2] == 0xA8 || t[i+2] == 0xA9) {
				i += 2
				lines = append(lines, i+1)
			}
		}
	}
	s.pos = &posIndex{lines: lines, ascii: hi < 0x80}
	return s.pos
}

// utf16Len returns the number of UTF-16 code units in the (WTF-8) text b:
// one per rune, two for supplementary-plane runes. Invalid bytes count as
// one unit each, except stray continuation bytes.
func utf16Len(b string) int {
	n := 0
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c < 0x80 {
			n++
		} else if c >= 0xF0 {
			n += 2
		} else if c >= 0xC0 {
			n++
		}
	}
	return n
}

// lineCheckpoints returns the checkpoint table of the line [start, end).
func (s *Source) lineCheckpoints(ix *posIndex, line, start, end int) []colCheckpoint {
	if cp, ok := ix.cps[line]; ok {
		return cp
	}
	t := s.Text
	cp := make([]colCheckpoint, 0, (end-start)/colStride+1)
	cp = append(cp, colCheckpoint{off: start})
	units := 0
	prev := start
	for next := start + colStride; next < end; next += colStride {
		// move to a rune boundary
		for next < end && t[next]&0xC0 == 0x80 {
			next++
		}
		if next >= end {
			break
		}
		units += utf16Len(t[prev:next])
		cp = append(cp, colCheckpoint{off: next, units: units})
		prev = next
	}
	if ix.cps == nil {
		ix.cps = map[int][]colCheckpoint{}
	}
	ix.cps[line] = cp
	return cp
}

// Position converts a byte offset to a 1-based line and a 1-based column
// in UTF-16 code units.
func (s *Source) Position(off int) (line, col int) {
	s.posMu.Lock()
	defer s.posMu.Unlock()
	ix := s.index()
	if off < 0 {
		off = 0
	}
	if off > len(s.Text) {
		off = len(s.Text)
	}
	lines := ix.lines
	i := sort.Search(len(lines), func(i int) bool { return lines[i] > off }) - 1
	if i < 0 {
		i = 0
	}
	start := lines[i]
	if ix.ascii {
		return i + 1, off - start + 1
	}
	if off-start <= colStride {
		return i + 1, utf16Len(s.Text[start:off]) + 1
	}
	end := len(s.Text)
	if i+1 < len(lines) {
		end = lines[i+1]
	}
	cp := s.lineCheckpoints(ix, i, start, end)
	k := sort.Search(len(cp), func(k int) bool { return cp[k].off > off }) - 1
	if k < 0 {
		k = 0
	}
	return i + 1, cp[k].units + utf16Len(s.Text[cp[k].off:off]) + 1
}

// Lexer tokenizes ECMAScript source text.
type Lexer struct {
	src    *Source
	s      string
	pos    int
	strict bool
	// set when lexing script goal (enables HTML-like comments)
	htmlComments bool
	afterNewline bool
	// tmplErr maps the start of a template token with an invalid escape
	// to the message an untagged use of it reports.
	tmplErr map[int]string
}

// NewLexer creates a lexer over src.
func NewLexer(src *Source) *Lexer {
	l := &Lexer{src: src, s: src.Text, htmlComments: true, afterNewline: true}
	// skip hashbang
	if strings.HasPrefix(l.s, "#!") {
		for l.pos < len(l.s) && !l.isLineTerm() {
			l.pos++
		}
	}
	return l
}

func (l *Lexer) errorf(pos int, format string, args ...any) {
	line, col := l.src.Position(pos)
	panic(&Error{Msg: fmt.Sprintf(format, args...), File: l.src.Name, Pos: pos, Line: line, Col: col})
}

func (l *Lexer) peekRune() (rune, int) {
	if l.pos >= len(l.s) {
		return -1, 0
	}
	c := l.s[l.pos]
	if c < 0x80 {
		return rune(c), 1
	}
	return utf8.DecodeRuneInString(l.s[l.pos:])
}

func (l *Lexer) isLineTerm() bool {
	c := l.s[l.pos]
	if c == '\n' || c == '\r' {
		return true
	}
	if c == 0xE2 && l.pos+2 < len(l.s) && l.s[l.pos+1] == 0x80 && (l.s[l.pos+2] == 0xA8 || l.s[l.pos+2] == 0xA9) {
		return true
	}
	return false
}

func isLineTermRune(r rune) bool {
	return r == '\n' || r == '\r' || r == 0x2028 || r == 0x2029
}

func isWhiteSpaceRune(r rune) bool {
	switch r {
	case '\t', '\v', '\f', ' ', 0xA0, 0xFEFF:
		return true
	}
	return r > 0x7F && unicode.Is(unicode.Zs, r)
}

// IsIDStart reports whether r may start an identifier.
func IsIDStart(r rune) bool {
	if r < 0x80 {
		return r == '$' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
	}
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_ID_Start, r)
}

// IsIDPart reports whether r may continue an identifier.
func IsIDPart(r rune) bool {
	if r < 0x80 {
		return r == '$' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	if r == 0x200C || r == 0x200D {
		return true
	}
	return unicode.IsLetter(r) || unicode.Is(unicode.Nl, r) || unicode.Is(unicode.Other_ID_Start, r) ||
		unicode.In(r, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Continue)
}

// skipSpace skips whitespace and comments; reports whether a line terminator was seen.
func (l *Lexer) skipSpace() bool {
	nl := false
	for l.pos < len(l.s) {
		c := l.s[l.pos]
		switch c {
		case ' ', '\t', '\v', '\f':
			l.pos++
			continue
		case '\n', '\r':
			l.pos++
			nl = true
			l.afterNewline = true
			continue
		case '/':
			if l.pos+1 < len(l.s) {
				if l.s[l.pos+1] == '/' {
					l.skipLineComment()
					continue
				}
				if l.s[l.pos+1] == '*' {
					start := l.pos
					l.pos += 2
					closed := false
					for l.pos < len(l.s) {
						if l.s[l.pos] == '*' && l.pos+1 < len(l.s) && l.s[l.pos+1] == '/' {
							l.pos += 2
							closed = true
							break
						}
						if l.isLineTerm() {
							nl = true
							l.afterNewline = true
						}
						l.pos++
					}
					if !closed {
						l.errorf(start, "Invalid or unexpected token")
					}
					continue
				}
			}
			return nl
		case '<':
			if l.htmlComments && strings.HasPrefix(l.s[l.pos:], "<!--") {
				l.skipLineComment()
				continue
			}
			return nl
		case '-':
			if l.htmlComments && (nl || l.afterNewline) && strings.HasPrefix(l.s[l.pos:], "-->") {
				l.skipLineComment()
				continue
			}
			return nl
		}
		if c < 0x80 {
			return nl
		}
		r, size := utf8.DecodeRuneInString(l.s[l.pos:])
		if r == 0x2028 || r == 0x2029 {
			nl = true
			l.afterNewline = true
			l.pos += size
			continue
		}
		if isWhiteSpaceRune(r) {
			l.pos += size
			continue
		}
		return nl
	}
	return nl
}

func (l *Lexer) skipLineComment() {
	for l.pos < len(l.s) && !l.isLineTerm() {
		l.pos++
	}
}

// Next scans the next token. prevSlashIsRegex is not used; the parser
// re-scans '/' tokens as regular expressions when appropriate.
func (l *Lexer) Next() Token {
	var t Token
	l.NextInto(&t)
	return t
}

// NextInto scans the next token into *t (which it overwrites), saving the
// copy of Next's result.
func (l *Lexer) NextInto(t *Token) {
	nl := l.skipSpace()
	*t = Token{}
	t.NewlineBefore = nl
	t.Pos = l.pos
	if l.pos >= len(l.s) {
		t.Type = TEOF
		t.End = l.pos
		return
	}
	l.afterNewline = false
	c := l.s[l.pos]
	switch {
	case c == '"' || c == '\'':
		l.scanString(t, c)
	case c >= '0' && c <= '9':
		l.scanNumber(t)
	case c == '.' && l.pos+1 < len(l.s) && l.s[l.pos+1] >= '0' && l.s[l.pos+1] <= '9':
		l.scanNumber(t)
	case c == '`':
		l.pos++
		l.scanTemplate(t)
	case c == '#':
		l.pos++
		if l.pos < len(l.s) {
			r, _ := l.peekRune()
			if IsIDStart(r) || r == '\\' {
				l.scanIdentifier(t)
				t.Type = TPrivateName
				t.Kw = KwNone
				break
			}
		}
		l.errorf(t.Pos, "Invalid or unexpected token")
	case c < 0x80 && (IsIDStart(rune(c)) || c == '\\'):
		l.scanIdentifier(t)
	case c >= 0x80:
		r, _ := l.peekRune()
		if IsIDStart(r) {
			l.scanIdentifier(t)
		} else {
			l.errorf(l.pos, "Invalid or unexpected token")
		}
	default:
		l.scanPunct(t)
	}
	t.End = l.pos
}

func (l *Lexer) scanPunct(t *Token) {
	s := l.s[l.pos:]
	t.Type = TPunct
	c := s[0]
	at := func(i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	n := 1
	var p Punct
	switch c {
	case '{':
		p = PLBrace
	case '}':
		p = PRBrace
	case '(':
		p = PLParen
	case ')':
		p = PRParen
	case '[':
		p = PLBrack
	case ']':
		p = PRBrack
	case ';':
		p = PSemi
	case ',':
		p = PComma
	case ':':
		p = PColon
	case '~':
		p = PTilde
	case '@':
		p = PAt
	case '.':
		if at(1) == '.' && at(2) == '.' {
			p, n = PEllipsis, 3
		} else {
			p = PDot
		}
	case '<':
		switch {
		case at(1) == '<' && at(2) == '=':
			p, n = PShlAssign, 3
		case at(1) == '<':
			p, n = PShl, 2
		case at(1) == '=':
			p, n = PLe, 2
		default:
			p = PLt
		}
	case '>':
		switch {
		case at(1) == '>' && at(2) == '>' && at(3) == '=':
			p, n = PShrAssign, 4
		case at(1) == '>' && at(2) == '>':
			p, n = PShr, 3
		case at(1) == '>' && at(2) == '=':
			p, n = PSarAssign, 3
		case at(1) == '>':
			p, n = PSar, 2
		case at(1) == '=':
			p, n = PGe, 2
		default:
			p = PGt
		}
	case '=':
		switch {
		case at(1) == '=' && at(2) == '=':
			p, n = PSeq, 3
		case at(1) == '=':
			p, n = PEq, 2
		case at(1) == '>':
			p, n = PArrow, 2
		default:
			p = PAssign
		}
	case '!':
		switch {
		case at(1) == '=' && at(2) == '=':
			p, n = PSne, 3
		case at(1) == '=':
			p, n = PNe, 2
		default:
			p = PNot
		}
	case '+':
		switch at(1) {
		case '+':
			p, n = PInc, 2
		case '=':
			p, n = PAddAssign, 2
		default:
			p = PPlus
		}
	case '-':
		switch at(1) {
		case '-':
			p, n = PDec, 2
		case '=':
			p, n = PSubAssign, 2
		default:
			p = PMinus
		}
	case '*':
		switch {
		case at(1) == '*' && at(2) == '=':
			p, n = PExpAssign, 3
		case at(1) == '*':
			p, n = PExp, 2
		case at(1) == '=':
			p, n = PMulAssign, 2
		default:
			p = PStar
		}
	case '/':
		if at(1) == '=' {
			p, n = PDivAssign, 2
		} else {
			p = PSlash
		}
	case '%':
		if at(1) == '=' {
			p, n = PModAssign, 2
		} else {
			p = PPercent
		}
	case '&':
		switch {
		case at(1) == '&' && at(2) == '=':
			p, n = PAndAndAssign, 3
		case at(1) == '&':
			p, n = PAndAnd, 2
		case at(1) == '=':
			p, n = PAndAssign, 2
		default:
			p = PAmp
		}
	case '|':
		switch {
		case at(1) == '|' && at(2) == '=':
			p, n = POrOrAssign, 3
		case at(1) == '|':
			p, n = POrOr, 2
		case at(1) == '=':
			p, n = POrAssign, 2
		default:
			p = PPipe
		}
	case '^':
		if at(1) == '=' {
			p, n = PXorAssign, 2
		} else {
			p = PCaret
		}
	case '?':
		switch {
		case at(1) == '?' && at(2) == '=':
			p, n = PNullishAssign, 3
		case at(1) == '?':
			p, n = PNullish, 2
		case at(1) == '.' && !(at(2) >= '0' && at(2) <= '9'):
			p, n = POptChain, 2
		default:
			p = PQuestion
		}
	default:
		l.errorf(l.pos, "Invalid or unexpected token")
	}
	t.P = p
	l.pos += n
}

func hexVal(c rune) int {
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

// readUnicodeEscape reads after "\u"; returns code point or -1 on error.
func (l *Lexer) readUnicodeEscape() rune {
	if l.pos < len(l.s) && l.s[l.pos] == '{' {
		l.pos++
		var v rune
		digits := 0
		for l.pos < len(l.s) && l.s[l.pos] != '}' {
			h := hexVal(rune(l.s[l.pos]))
			if h < 0 {
				return -1
			}
			v = v*16 + rune(h)
			if v > 0x10FFFF {
				return -2
			}
			digits++
			l.pos++
		}
		if l.pos >= len(l.s) || digits == 0 {
			return -1
		}
		l.pos++
		return v
	}
	if l.pos+4 > len(l.s) {
		return -1
	}
	var v rune
	for i := 0; i < 4; i++ {
		h := hexVal(rune(l.s[l.pos+i]))
		if h < 0 {
			return -1
		}
		v = v*16 + rune(h)
	}
	l.pos += 4
	return v
}

// asciiID classifies ASCII bytes: 1 = identifier start, 2 = identifier
// part only (digits).
var asciiID = func() (t [256]uint8) {
	for c := 'a'; c <= 'z'; c++ {
		t[c] = 1
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] = 1
	}
	t['$'], t['_'] = 1, 1
	for c := '0'; c <= '9'; c++ {
		t[c] = 2
	}
	return
}()

func (l *Lexer) scanIdentifier(t *Token) {
	start := l.pos
	// fast path: ASCII identifier without escapes
	if s := l.s; asciiID[s[start]] == 1 {
		i := start + 1
		for i < len(s) && asciiID[s[i]] != 0 {
			i++
		}
		if i == len(s) || s[i] < 0x80 && s[i] != '\\' {
			l.pos = i
			t.Type = TName
			t.Value = s[start:i]
			t.Kw = lookupKeyword(t.Value)
			return
		}
	}
	var buf []byte
	escaped := false
	first := true
	for l.pos < len(l.s) {
		c := l.s[l.pos]
		var r rune
		size := 1
		if c == '\\' {
			escPos := l.pos
			if l.pos+1 >= len(l.s) || l.s[l.pos+1] != 'u' {
				l.errorf(escPos, "Invalid or unexpected token")
			}
			if buf == nil {
				buf = append([]byte{}, l.s[start:l.pos]...)
			}
			l.pos += 2
			r = l.readUnicodeEscape()
			if r < 0 {
				l.errorf(escPos, "%s", unicodeEscapeMsg(r))
			}
			if (first && !IsIDStart(r)) || (!first && !IsIDPart(r)) {
				l.errorf(escPos, "Invalid or unexpected token")
			}
			escaped = true
			buf = utf8.AppendRune(buf, r)
			first = false
			continue
		}
		if c < 0x80 {
			r = rune(c)
		} else {
			r, size = utf8.DecodeRuneInString(l.s[l.pos:])
		}
		if first {
			if !IsIDStart(r) {
				break
			}
		} else if !IsIDPart(r) {
			break
		}
		if buf != nil {
			buf = append(buf, l.s[l.pos:l.pos+size]...)
		}
		l.pos += size
		first = false
	}
	t.Type = TName
	if buf != nil {
		t.Value = string(buf)
	} else {
		t.Value = l.s[start:l.pos]
	}
	t.Escaped = escaped
	t.Kw = lookupKeyword(t.Value)
}

func (l *Lexer) scanString(t *Token, quote byte) {
	start := l.pos
	l.pos++
	segStart := l.pos
	var buf []byte
	for {
		if l.pos >= len(l.s) {
			l.errorf(start, "Invalid or unexpected token")
		}
		c := l.s[l.pos]
		if c == quote {
			break
		}
		if c == '\n' || c == '\r' {
			l.errorf(start, "Invalid or unexpected token")
		}
		if c == '\\' {
			if buf == nil {
				buf = make([]byte, 0, l.pos-segStart+16)
			}
			buf = append(buf, l.s[segStart:l.pos]...)
			l.pos++
			buf = l.readEscape(buf, t, false)
			segStart = l.pos
			continue
		}
		l.pos++
	}
	if buf != nil {
		buf = append(buf, l.s[segStart:l.pos]...)
		if utf8.Valid(buf) {
			t.Value = string(buf)
		} else {
			t.Value = normalizeWTF8(buf)
		}
	} else {
		t.Value = wtf8.FromGo(l.s[segStart:l.pos])
	}
	l.pos++
	t.Type = TString
}

// normalizeWTF8 rebuilds canonical WTF-8 from a buffer that may contain
// separately-encoded surrogate halves.
func normalizeWTF8(b []byte) string {
	out := make([]byte, 0, len(b))
	s := string(b)
	for i := 0; i < len(s); {
		r, size := wtf8.DecodeRune(s[i:])
		if r == wtf8.RuneError && size == 1 {
			out = append(out, 0xEF, 0xBF, 0xBD)
			i++
			continue
		}
		i += size
		if r >= 0xDC00 && r <= 0xDFFF {
			out = wtf8.AppendUnit(out, uint16(r))
			continue
		}
		out = wtf8.AppendRune(out, r)
	}
	return string(out)
}

// readEscape reads an escape sequence after the backslash and appends the
// cooked value. In template mode, returns nil-able error via ok flag.
func (l *Lexer) readEscape(buf []byte, t *Token, template bool) []byte {
	if l.pos >= len(l.s) {
		l.errorf(l.pos, "Invalid or unexpected token")
	}
	c := l.s[l.pos]
	escPos := l.pos - 1
	switch c {
	case 'n':
		l.pos++
		return append(buf, '\n')
	case 't':
		l.pos++
		return append(buf, '\t')
	case 'r':
		l.pos++
		return append(buf, '\r')
	case 'b':
		l.pos++
		return append(buf, '\b')
	case 'f':
		l.pos++
		return append(buf, '\f')
	case 'v':
		l.pos++
		return append(buf, '\v')
	case '\r':
		l.pos++
		if l.pos < len(l.s) && l.s[l.pos] == '\n' {
			l.pos++
		}
		return buf
	case '\n':
		l.pos++
		return buf
	case 'x':
		l.pos++
		if l.pos+2 > len(l.s) || hexVal(rune(l.s[l.pos])) < 0 || hexVal(rune(l.s[l.pos+1])) < 0 {
			if template {
				panic(templateEscapeError{"Invalid hexadecimal escape sequence"})
			}
			l.errorf(escPos, "Invalid hexadecimal escape sequence")
		}
		v := hexVal(rune(l.s[l.pos]))*16 + hexVal(rune(l.s[l.pos+1]))
		l.pos += 2
		return wtf8.AppendRune(buf, rune(v))
	case 'u':
		l.pos++
		r := l.readUnicodeEscape()
		if r < 0 {
			if template {
				panic(templateEscapeError{unicodeEscapeMsg(r)})
			}
			l.errorf(escPos, "%s", unicodeEscapeMsg(r))
		}
		if r >= 0xDC00 && r <= 0xDFFF {
			return wtf8.AppendUnit(buf, uint16(r))
		}
		return wtf8.AppendRune(buf, r)
	case '0', '1', '2', '3', '4', '5', '6', '7':
		// \0 not followed by digit is NUL
		if c == '0' && (l.pos+1 >= len(l.s) || l.s[l.pos+1] < '0' || l.s[l.pos+1] > '9') {
			l.pos++
			return append(buf, 0)
		}
		if template {
			panic(templateEscapeError{"Octal escape sequences are not allowed in template strings."})
		}
		t.Octal = true
		// legacy octal escape
		v := int(c - '0')
		l.pos++
		maxLen := 2
		if c >= '4' {
			maxLen = 1
		}
		for i := 0; i < maxLen && l.pos < len(l.s) && l.s[l.pos] >= '0' && l.s[l.pos] <= '7'; i++ {
			v = v*8 + int(l.s[l.pos]-'0')
			l.pos++
		}
		return wtf8.AppendRune(buf, rune(v))
	case '8', '9':
		if template {
			panic(templateEscapeError{"\\8 and \\9 are not allowed in template strings."})
		}
		t.Octal = true
		l.pos++
		return append(buf, c)
	}
	// line separators as continuation
	r, size := utf8.DecodeRuneInString(l.s[l.pos:])
	l.pos += size
	if r == 0x2028 || r == 0x2029 {
		return buf
	}
	return utf8.AppendRune(buf, r)
}

type templateEscapeError struct{ msg string }

// unicodeEscapeMsg is the message for a failed \u escape (r is the
// negative result of readUnicodeEscape).
func unicodeEscapeMsg(r rune) string {
	if r == -2 {
		return "Undefined Unicode code-point"
	}
	return "Invalid Unicode escape sequence"
}

// TemplateEscapeError returns the message for the invalid escape of the
// template token starting at pos ("" if unknown).
func (l *Lexer) TemplateEscapeError(pos int) string {
	return l.tmplErr[pos]
}

// scanTemplate scans template characters after ` or }.
func (l *Lexer) scanTemplate(t *Token) {
	t.Type = TTemplate
	start := l.pos
	var cooked []byte
	var raw []byte
	valid := true
	segStart := l.pos
	for {
		if l.pos >= len(l.s) {
			l.errorf(l.pos, "Unexpected end of input")
		}
		c := l.s[l.pos]
		if c == '`' {
			t.TemplateEnd = true
			break
		}
		if c == '$' && l.pos+1 < len(l.s) && l.s[l.pos+1] == '{' {
			break
		}
		if c == '\\' {
			cooked = append(cooked, l.s[segStart:l.pos]...)
			l.pos++
			func() {
				defer func() {
					if r := recover(); r != nil {
						if te, ok := r.(templateEscapeError); ok {
							if valid {
								if l.tmplErr == nil {
									l.tmplErr = map[int]string{}
								}
								l.tmplErr[t.Pos] = te.msg
							}
							valid = false
							// skip the bad escape char(s): continue scanning normally
							return
						}
						panic(r)
					}
				}()
				var dummy Token
				cooked = l.readEscape(cooked, &dummy, true)
			}()
			segStart = l.pos
			continue
		}
		if c == '\r' {
			// normalize CRLF and CR to LF in cooked
			cooked = append(cooked, l.s[segStart:l.pos]...)
			cooked = append(cooked, '\n')
			l.pos++
			if l.pos < len(l.s) && l.s[l.pos] == '\n' {
				l.pos++
			}
			segStart = l.pos
			continue
		}
		l.pos++
	}
	cooked = append(cooked, l.s[segStart:l.pos]...)
	rawSrc := l.s[start:l.pos]
	if strings.IndexByte(rawSrc, '\r') >= 0 {
		raw = make([]byte, 0, len(rawSrc))
		for i := 0; i < len(rawSrc); i++ {
			if rawSrc[i] == '\r' {
				raw = append(raw, '\n')
				if i+1 < len(rawSrc) && rawSrc[i+1] == '\n' {
					i++
				}
				continue
			}
			raw = append(raw, rawSrc[i])
		}
		t.Raw = wtf8.FromGo(string(raw))
	} else {
		t.Raw = wtf8.FromGo(rawSrc)
	}
	t.CookedValid = valid
	if valid {
		t.Value = normalizeWTF8(cooked)
	}
	if t.TemplateEnd {
		l.pos++
	} else {
		l.pos += 2
	}
}

// ContinueTemplate scans the next template part after a substitution's
// closing '}'. tok must be the '}' token.
func (l *Lexer) ContinueTemplate(tok Token) Token {
	l.pos = tok.Pos + 1
	t := Token{Pos: tok.Pos}
	l.scanTemplate(&t)
	t.End = l.pos
	return t
}

// RescanRegExp re-scans a '/' or '/=' token as a regular expression literal.
func (l *Lexer) RescanRegExp(tok Token) Token {
	l.pos = tok.Pos + 1
	t := Token{Pos: tok.Pos, NewlineBefore: tok.NewlineBefore, Type: TRegExp}
	inClass := false
	start := l.pos
	for {
		if l.pos >= len(l.s) || l.isLineTerm() {
			l.errorf(tok.Pos, "Invalid regular expression: missing /")
		}
		c := l.s[l.pos]
		if c == '\\' {
			l.pos++
			if l.pos >= len(l.s) || l.isLineTerm() {
				l.errorf(tok.Pos, "Invalid regular expression: missing /")
			}
			_, size := utf8.DecodeRuneInString(l.s[l.pos:])
			l.pos += size
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			break
		}
		_, size := utf8.DecodeRuneInString(l.s[l.pos:])
		l.pos += size
	}
	t.Value = wtf8.FromGo(l.s[start:l.pos])
	l.pos++
	fstart := l.pos
	for l.pos < len(l.s) {
		r, size := l.peekRune()
		if r == '\\' {
			l.errorf(l.pos, "Invalid regular expression flags")
		}
		if !IsIDPart(r) {
			break
		}
		l.pos += size
	}
	t.Flags = l.s[fstart:l.pos]
	t.End = l.pos
	return t
}

func isDigitOf(c byte, base int) bool {
	switch base {
	case 2:
		return c == '0' || c == '1'
	case 8:
		return c >= '0' && c <= '7'
	case 10:
		return c >= '0' && c <= '9'
	case 16:
		return hexVal(rune(c)) >= 0
	}
	return false
}

// scanDigits scans digits with numeric separators; returns digits without '_'.
func (l *Lexer) scanDigits(base int, allowSep bool) string {
	start := l.pos
	hasSep := false
	for l.pos < len(l.s) {
		c := l.s[l.pos]
		if c == '_' && allowSep {
			if l.pos == start {
				l.errorf(l.pos, "Invalid or unexpected token")
			}
			if l.pos+1 < len(l.s) && l.s[l.pos+1] == '_' {
				l.errorf(l.pos, "Only one underscore is allowed as numeric separator")
			}
			if l.pos+1 >= len(l.s) || !isDigitOf(l.s[l.pos+1], base) {
				l.errorf(l.pos, "Numeric separators are not allowed at the end of numeric literals")
			}
			hasSep = true
			l.pos++
			continue
		}
		if !isDigitOf(c, base) {
			break
		}
		l.pos++
	}
	d := l.s[start:l.pos]
	if hasSep {
		d = strings.ReplaceAll(d, "_", "")
	}
	return d
}

func (l *Lexer) scanNumber(t *Token) {
	start := l.pos
	t.Type = TNumber
	c := l.s[l.pos]
	if c == '0' && l.pos+1 < len(l.s) {
		n := l.s[l.pos+1] | 0x20
		base := 0
		switch n {
		case 'x':
			base = 16
		case 'o':
			base = 8
		case 'b':
			base = 2
		}
		if base != 0 {
			l.pos += 2
			d := l.scanDigits(base, true)
			if d == "" {
				l.errorf(start, "Invalid or unexpected token")
			}
			if l.pos < len(l.s) && l.s[l.pos] == 'n' {
				l.pos++
				t.Type = TBigInt
				l.checkBigIntDigits(start, d, base)
				bi, _ := new(big.Int).SetString(d, base)
				t.Value = bi.String()
			} else {
				t.Num = parseIntBase(d, base)
			}
			l.checkAfterNumber()
			return
		}
		if l.s[l.pos+1] >= '0' && l.s[l.pos+1] <= '9' || l.s[l.pos+1] == '_' {
			if l.s[l.pos+1] == '_' {
				l.errorf(l.pos+1, "Numeric separator can not be used after leading 0.")
			}
			// legacy octal or noctal decimal
			t.Octal = true
			l.pos++
			ds := l.pos
			octal := true
			for l.pos < len(l.s) && l.s[l.pos] >= '0' && l.s[l.pos] <= '9' {
				if l.s[l.pos] >= '8' {
					octal = false
				}
				l.pos++
			}
			if octal {
				t.Num = parseIntBase(l.s[ds:l.pos], 8)
				l.checkAfterNumber()
				return
			}
			// noctal decimal: may have fraction / exponent
			l.pos = start
			for l.pos < len(l.s) && l.s[l.pos] >= '0' && l.s[l.pos] <= '9' {
				l.pos++
			}
			l.scanFracExp(start, t, false)
			return
		}
	}
	intPart := ""
	if c != '.' {
		intPart = l.scanDigits(10, true)
	}
	if l.pos < len(l.s) && l.s[l.pos] == 'n' {
		l.pos++
		t.Type = TBigInt
		l.checkBigIntDigits(start, intPart, 10)
		bi, _ := new(big.Int).SetString(intPart, 10)
		t.Value = bi.String()
		l.checkAfterNumber()
		return
	}
	_ = intPart
	l.scanFracExp(start, t, true)
}

func (l *Lexer) scanFracExp(start int, t *Token, allowSep bool) {
	if l.pos < len(l.s) && l.s[l.pos] == '.' {
		l.pos++
		if l.pos < len(l.s) && l.s[l.pos] == '_' {
			l.errorf(l.pos, "Invalid or unexpected token")
		}
		l.scanDigits(10, allowSep)
	}
	if l.pos < len(l.s) && (l.s[l.pos] == 'e' || l.s[l.pos] == 'E') {
		l.pos++
		if l.pos < len(l.s) && (l.s[l.pos] == '+' || l.s[l.pos] == '-') {
			l.pos++
		}
		if l.pos >= len(l.s) || l.s[l.pos] < '0' || l.s[l.pos] > '9' {
			l.errorf(start, "Invalid or unexpected token")
		}
		l.scanDigits(10, allowSep)
	}
	text := strings.ReplaceAll(l.s[start:l.pos], "_", "")
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			// f is ±Inf or 0 appropriately
		} else {
			l.errorf(start, "Invalid or unexpected token")
		}
	}
	t.Num = f
	l.checkAfterNumber()
}

func (l *Lexer) checkAfterNumber() {
	if l.pos < len(l.s) {
		r, _ := l.peekRune()
		if IsIDStart(r) || (r >= '0' && r <= '9') || r == '\\' {
			l.errorf(l.pos, "Invalid or unexpected token")
		}
	}
}

// maxBigIntLiteralBits bounds BigInt literals (the engine's BigInt size
// limit). Converting longer decimal literals is quadratic and would stall
// the lexer on hostile input.
const maxBigIntLiteralBits = 1 << 20

func (l *Lexer) checkBigIntDigits(start int, d string, base int) {
	n := len(strings.TrimLeft(d, "0"))
	bits := n
	switch base {
	case 8:
		bits = n * 3
	case 16:
		bits = n * 4
	case 10:
		bits = n * 1000 / 301
	}
	if bits > maxBigIntLiteralBits {
		l.errorf(start, "BigInt literal too large")
	}
}

func parseIntBase(d string, base int) float64 {
	if len(d) <= 12 {
		v, _ := strconv.ParseUint(d, base, 64)
		return float64(v)
	}
	bi, ok := new(big.Int).SetString(d, base)
	if !ok {
		return math.NaN()
	}
	f, _ := new(big.Float).SetInt(bi).Float64()
	return f
}
