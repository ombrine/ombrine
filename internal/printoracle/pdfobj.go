package printoracle

// A minimal PDF object model and parser, enough to extract positioned
// text from the PDFs Chromium (Skia) and our gfx/pdf writer produce.
// Developer/test tool only, but hardened like any parser of foreign
// bytes: every loop and allocation is bounded and malformed input yields
// errors (or empty results), never panics.

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
)

// Limits.
const (
	maxDepth       = 64       // nesting of arrays/dicts
	maxObjects     = 1 << 20  // xref entries considered
	maxStreamBytes = 64 << 20 // decoded stream size
	maxArrayLen    = 1 << 20
	maxStringLen   = 16 << 20
)

var errSyntax = errors.New("pdf: syntax error")

// recoverPanics turns internal panics into errors (defense in depth);
// the fuzz test turns it off so bugs surface.
var recoverPanics = true

// Object kinds.
type (
	// Name is a PDF name (without the slash).
	Name string
	// Ref is an indirect reference.
	Ref struct{ Num, Gen int }
	// Dict is a PDF dictionary.
	Dict map[Name]any
	// Array is a PDF array.
	Array []any
	// Stream is a stream object (raw, undecoded data).
	Stream struct {
		Dict Dict
		Raw  []byte
	}
	// keyword is a bare keyword (operators in content streams, true/false/null handled).
	keyword string
)

// PDF strings are []byte; numbers are float64 or int64; booleans bool;
// null is nil.

// lexer tokenizes PDF syntax.
type lexer struct {
	b   []byte
	pos int
}

func isWhite(c byte) bool {
	return c == 0 || c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func isDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func (l *lexer) skipWS() {
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		if isWhite(c) {
			l.pos++
			continue
		}
		if c == '%' {
			for l.pos < len(l.b) && l.b[l.pos] != '\n' && l.b[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}

// token kinds returned by next
type tokKind int

const (
	tEOF tokKind = iota
	tNum
	tName
	tString
	tKeyword
	tArrOpen
	tArrClose
	tDictOpen
	tDictClose
)

type token struct {
	k   tokKind
	s   string  // name / keyword
	b   []byte  // string
	n   float64 // number
	i   int64
	int bool
}

func (l *lexer) next() token {
	l.skipWS()
	if l.pos >= len(l.b) {
		return token{k: tEOF}
	}
	c := l.b[l.pos]
	switch {
	case c == '[':
		l.pos++
		return token{k: tArrOpen}
	case c == ']':
		l.pos++
		return token{k: tArrClose}
	case c == '<' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '<':
		l.pos += 2
		return token{k: tDictOpen}
	case c == '>' && l.pos+1 < len(l.b) && l.b[l.pos+1] == '>':
		l.pos += 2
		return token{k: tDictClose}
	case c == '<':
		l.pos++
		return token{k: tString, b: l.hexString()}
	case c == '(':
		l.pos++
		return token{k: tString, b: l.litString()}
	case c == '/':
		l.pos++
		return token{k: tName, s: l.name()}
	case c == '+' || c == '-' || c == '.' || (c >= '0' && c <= '9'):
		start := l.pos
		l.pos++
		for l.pos < len(l.b) {
			d := l.b[l.pos]
			if (d >= '0' && d <= '9') || d == '.' || d == '-' || d == '+' {
				l.pos++
				continue
			}
			break
		}
		s := string(l.b[start:l.pos])
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return token{k: tNum, n: float64(i), i: i, int: true}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			f = 0
		}
		return token{k: tNum, n: f}
	case c == ')' || c == '>' || c == '{' || c == '}':
		l.pos++
		return token{k: tKeyword, s: string(c)}
	}
	start := l.pos
	for l.pos < len(l.b) && !isWhite(l.b[l.pos]) && !isDelim(l.b[l.pos]) {
		l.pos++
	}
	if l.pos == start { // defensive: always advance
		l.pos++
	}
	return token{k: tKeyword, s: string(l.b[start:l.pos])}
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func (l *lexer) name() string {
	var out []byte
	for l.pos < len(l.b) && !isWhite(l.b[l.pos]) && !isDelim(l.b[l.pos]) {
		c := l.b[l.pos]
		if c == '#' && l.pos+2 < len(l.b) {
			h, ok1 := unhex(l.b[l.pos+1])
			lo, ok2 := unhex(l.b[l.pos+2])
			if ok1 && ok2 {
				out = append(out, h<<4|lo)
				l.pos += 3
				continue
			}
		}
		out = append(out, c)
		l.pos++
	}
	return string(out)
}

func (l *lexer) hexString() []byte {
	var out []byte
	var hi byte
	half := false
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		l.pos++
		if c == '>' {
			break
		}
		v, ok := unhex(c)
		if !ok {
			continue
		}
		if half {
			if len(out) < maxStringLen {
				out = append(out, hi<<4|v)
			}
			half = false
		} else {
			hi, half = v, true
		}
	}
	if half && len(out) < maxStringLen {
		out = append(out, hi<<4)
	}
	return out
}

func (l *lexer) litString() []byte {
	var out []byte
	depth := 1
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		l.pos++
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return out
			}
		case '\\':
			if l.pos >= len(l.b) {
				return out
			}
			e := l.b[l.pos]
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
				if l.pos < len(l.b) && l.b[l.pos] == '\n' {
					l.pos++
				}
				continue
			case '\n':
				continue
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '7'; k++ {
						v = v*8 + int(l.b[l.pos]-'0')
						l.pos++
					}
					c = byte(v)
				} else {
					c = e
				}
			}
		}
		if len(out) < maxStringLen {
			out = append(out, c)
		}
	}
	return out
}

// parser builds objects from tokens.
type parser struct {
	lex  lexer
	peek []token
}

func (p *parser) tok() token {
	if n := len(p.peek); n > 0 {
		t := p.peek[n-1]
		p.peek = p.peek[:n-1]
		return t
	}
	return p.lex.next()
}

func (p *parser) unread(t token) { p.peek = append(p.peek, t) }

// object parses one object. Integers followed by "G R" become Refs.
func (p *parser) object(depth int) (any, error) {
	if depth > maxDepth {
		return nil, errSyntax
	}
	t := p.tok()
	switch t.k {
	case tEOF:
		return nil, errSyntax
	case tNum:
		if t.int && t.i >= 0 {
			t2 := p.tok()
			if t2.k == tNum && t2.int && t2.i >= 0 {
				t3 := p.tok()
				if t3.k == tKeyword && t3.s == "R" {
					return Ref{int(clampInt(t.i)), int(clampInt(t2.i))}, nil
				}
				p.unread(t3)
			}
			p.unread(t2)
			return t.i, nil
		}
		if t.int {
			return t.i, nil
		}
		return t.n, nil
	case tName:
		return Name(t.s), nil
	case tString:
		return t.b, nil
	case tArrOpen:
		var a Array
		for {
			t2 := p.tok()
			if t2.k == tArrClose {
				return a, nil
			}
			if t2.k == tEOF {
				return a, errSyntax
			}
			p.unread(t2)
			v, err := p.object(depth + 1)
			if err != nil {
				return a, err
			}
			if len(a) < maxArrayLen {
				a = append(a, v)
			}
		}
	case tDictOpen:
		d := Dict{}
		for {
			t2 := p.tok()
			if t2.k == tDictClose {
				return d, nil
			}
			if t2.k == tEOF {
				return d, errSyntax
			}
			if t2.k != tName {
				continue // tolerate garbage keys
			}
			v, err := p.object(depth + 1)
			if err != nil {
				return d, err
			}
			if len(d) < maxArrayLen {
				d[Name(t2.s)] = v
			}
		}
	case tKeyword:
		switch t.s {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
		return keyword(t.s), nil
	}
	return nil, errSyntax
}

func clampInt(i int64) int64 {
	if i > 1<<30 {
		return 1 << 30
	}
	return i
}

// Helpers to read typed values.

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

func numOr(v any, def float64) float64 {
	if f, ok := num(v); ok {
		return f
	}
	return def
}

func (d Dict) name(k Name) Name {
	n, _ := d[k].(Name)
	return n
}

func (s *Stream) String() string { return fmt.Sprintf("stream(%d bytes)", len(s.Raw)) }

// indexAfter returns the index just past the first occurrence of sep at
// or after from, or -1.
func indexAfter(b []byte, from int, sep string) int {
	if from < 0 || from > len(b) {
		return -1
	}
	i := bytes.Index(b[from:], []byte(sep))
	if i < 0 {
		return -1
	}
	return from + i + len(sep)
}
