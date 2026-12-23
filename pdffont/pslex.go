package pdffont

import "math"

// A minimal PostScript tokenizer for the Type 1 font dictionary. It never
// allocates: name tokens are sub-slices of the input. Every call consumes
// at least one byte or returns tEOF, so loops over tokens are bounded by
// the input size.

type tokKind uint8

const (
	tEOF      tokKind = iota
	tNum              // number (num, isInt)
	tLit              // literal name /foo (s = "foo")
	tName             // executable name foo
	tString           // (string) or <hex> (contents not decoded)
	tOpen             // [ or {
	tClose            // ] or }
	tDictOpen         // <<
	tDictEnd          // >>
)

type token struct {
	kind  tokKind
	s     []byte
	num   float64
	isInt bool
	brace bool // tOpen/tClose: '{' or '}'
}

func (t token) is(name string) bool { return t.kind == tName && string(t.s) == name }

func (t token) lit(name string) bool { return t.kind == tLit && string(t.s) == name }

// intVal returns the token as an int when it is an integer number.
func (t token) intVal() (int, bool) {
	if t.kind != tNum || !t.isInt || t.num < math.MinInt32 || t.num > math.MaxInt32 {
		return 0, false
	}
	return int(t.num), true
}

type lexer struct {
	d   []byte
	pos int
}

func isPSSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0
}

func isPSDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

// next returns the next token. Strings are scanned in one linear pass.
func (l *lexer) next() token {
	for {
		if t, ok := l.next1(); ok {
			return t
		}
	}
}

// next1 returns the next token, or ok=false after skipping a stray
// delimiter (the caller loops, so runs of them never recurse).
func (l *lexer) next1() (token, bool) {
	d := l.d
	for l.pos < len(d) {
		c := d[l.pos]
		if isPSSpace(c) {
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
	if l.pos >= len(d) {
		return token{kind: tEOF}, true
	}
	c := d[l.pos]
	switch c {
	case '[', '{':
		l.pos++
		return token{kind: tOpen, brace: c == '{'}, true
	case ']', '}':
		l.pos++
		return token{kind: tClose, brace: c == '}'}, true
	case '(':
		depth := 0
		start := l.pos
		for l.pos < len(d) {
			ch := d[l.pos]
			l.pos++
			switch ch {
			case '\\':
				l.pos++ // skip the escaped byte
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				break
			}
		}
		if l.pos > len(d) {
			l.pos = len(d)
		}
		return token{kind: tString, s: d[start:l.pos]}, true
	case '<':
		if l.pos+1 < len(d) && d[l.pos+1] == '<' {
			l.pos += 2
			return token{kind: tDictOpen}, true
		}
		start := l.pos
		for l.pos < len(d) && d[l.pos] != '>' {
			l.pos++
		}
		if l.pos < len(d) {
			l.pos++
		}
		return token{kind: tString, s: d[start:l.pos]}, true
	case '>':
		l.pos++
		if l.pos < len(d) && d[l.pos] == '>' {
			l.pos++
			return token{kind: tDictEnd}, true
		}
		return token{}, false
	case ')':
		l.pos++
		return token{}, false
	case '/':
		l.pos++
		if l.pos < len(d) && d[l.pos] == '/' { // immediately evaluated name
			l.pos++
		}
		start := l.pos
		for l.pos < len(d) && !isPSSpace(d[l.pos]) && !isPSDelim(d[l.pos]) {
			l.pos++
		}
		return token{kind: tLit, s: d[start:l.pos]}, true
	}
	start := l.pos
	for l.pos < len(d) && !isPSSpace(d[l.pos]) && !isPSDelim(d[l.pos]) {
		l.pos++
	}
	s := d[start:l.pos]
	if v, isInt, ok := parsePSNumber(s); ok {
		return token{kind: tNum, num: v, isInt: isInt, s: s}, true
	}
	return token{kind: tName, s: s}, true
}

// parsePSNumber parses a PostScript integer, real or radix number.
func parsePSNumber(s []byte) (v float64, isInt, ok bool) {
	if len(s) == 0 || len(s) > 64 {
		return 0, false, false
	}
	// radix: base#digits
	for i, c := range s {
		if c == '#' {
			base := 0
			for _, b := range s[:i] {
				if b < '0' || b > '9' {
					return 0, false, false
				}
				base = base*10 + int(b-'0')
				if base > 36 {
					return 0, false, false
				}
			}
			if base < 2 || i+1 >= len(s) {
				return 0, false, false
			}
			var n uint64
			for _, b := range s[i+1:] {
				var dv int
				switch {
				case b >= '0' && b <= '9':
					dv = int(b - '0')
				case b >= 'a' && b <= 'z':
					dv = int(b-'a') + 10
				case b >= 'A' && b <= 'Z':
					dv = int(b-'A') + 10
				default:
					return 0, false, false
				}
				if dv >= base {
					return 0, false, false
				}
				n = n*uint64(base) + uint64(dv)
				if n > math.MaxUint32 {
					return 0, false, false
				}
			}
			return float64(int32(uint32(n))), true, true
		}
	}
	i := 0
	neg := false
	if s[0] == '+' || s[0] == '-' {
		neg = s[0] == '-'
		i++
	}
	mant := 0.0
	digits, exp := 0, 0
	sawDigit, sawDot := false, false
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			sawDigit = true
			if digits < 18 {
				mant = mant*10 + float64(c-'0')
				digits++
				if sawDot {
					exp--
				}
			} else if !sawDot {
				exp++
			}
		case c == '.' && !sawDot:
			sawDot = true
		case (c == 'e' || c == 'E') && sawDigit:
			e, eneg := 0, false
			i++
			if i < len(s) && (s[i] == '+' || s[i] == '-') {
				eneg = s[i] == '-'
				i++
			}
			if i >= len(s) {
				return 0, false, false
			}
			for ; i < len(s); i++ {
				if s[i] < '0' || s[i] > '9' {
					return 0, false, false
				}
				if e < 1000 {
					e = e*10 + int(s[i]-'0')
				}
			}
			if eneg {
				e = -e
			}
			exp += e
			sawDot = true // reals
		default:
			return 0, false, false
		}
	}
	if !sawDigit {
		return 0, false, false
	}
	v = mant
	if exp != 0 {
		if exp < -400 {
			v = 0
		} else {
			v = mant * math.Pow(10, float64(min(exp, 300)))
		}
	}
	v = math.Max(-1e300, math.Min(v, 1e300))
	if neg {
		v = -v
	}
	return v, !sawDot, true
}
