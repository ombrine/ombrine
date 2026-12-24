package xpath

import (
	"strconv"
	"unicode"
	"unicode/utf8"
)

type tokKind uint8

const (
	tEOF        tokKind = iota
	tNumber             // num
	tLiteral            // str
	tVar                // $name: str (prefix set: invalid, see parser)
	tName               // name test: prefix, str (local name or "*")
	tNodeType           // comment, text, processing-instruction, node (before '(')
	tFunc               // function name (before '('): prefix, str
	tAxis               // axis name (before '::')
	tOp                 // operator: str
	tLParen             // (
	tRParen             // )
	tLBracket           // [
	tRBracket           // ]
	tDot                // .
	tDotDot             // ..
	tAt                 // @
	tComma              // ,
	tColonColon         // ::
)

type token struct {
	kind   tokKind
	str    string
	prefix string
	num    float64
}

func isXMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isNameStart(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || r >= 0x80 && (unicode.Is(unicode.Nl, r) || r == 0x2070 || r == 0x3001)
}

func isNameChar(r rune) bool {
	return isNameStart(r) || r == '-' || r == '.' || unicode.IsDigit(r) || r == 0xB7 ||
		r >= 0x80 && (unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r) || unicode.Is(unicode.Lm, r) || unicode.Is(unicode.Nd, r))
}

type lexer struct {
	src  string
	pos  int
	toks []token
}

func syntaxErr() error { return &Error{ErrSyntax, "invalid expression"} }

// lex splits src into tokens, resolving the lexical ambiguities of XPath
// 1.0 section 3.7.
func lex(src string) ([]token, error) {
	l := &lexer{src: src}
	for {
		l.skipSpace()
		if l.pos >= len(l.src) {
			l.toks = append(l.toks, token{kind: tEOF})
			return l.toks, nil
		}
		if err := l.next(); err != nil {
			return nil, err
		}
	}
}

func (l *lexer) skipSpace() {
	for l.pos < len(l.src) && isXMLSpace(l.src[l.pos]) {
		l.pos++
	}
}

// operatorContext reports whether the previous token forces '*' to be a
// multiplication and a name to be an operator name.
func (l *lexer) operatorContext() bool {
	if len(l.toks) == 0 {
		return false
	}
	switch l.toks[len(l.toks)-1].kind {
	case tAt, tColonColon, tLParen, tLBracket, tComma, tOp:
		return false
	}
	return true
}

func (l *lexer) emit(k tokKind, s string) {
	l.toks = append(l.toks, token{kind: k, str: s})
}

func (l *lexer) next() error {
	c := l.src[l.pos]
	switch c {
	case '(':
		l.pos++
		l.emit(tLParen, "")
	case ')':
		l.pos++
		l.emit(tRParen, "")
	case '[':
		l.pos++
		l.emit(tLBracket, "")
	case ']':
		l.pos++
		l.emit(tRBracket, "")
	case '@':
		l.pos++
		l.emit(tAt, "")
	case ',':
		l.pos++
		l.emit(tComma, "")
	case ':':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == ':' {
			l.pos += 2
			l.emit(tColonColon, "")
			return nil
		}
		return syntaxErr()
	case '.':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '.' {
			l.pos += 2
			l.emit(tDotDot, "")
			return nil
		}
		if l.pos+1 < len(l.src) && isDigit(l.src[l.pos+1]) {
			return l.number()
		}
		l.pos++
		l.emit(tDot, "")
	case '/':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '/' {
			l.pos += 2
			l.emit(tOp, "//")
			return nil
		}
		l.pos++
		l.emit(tOp, "/")
	case '|', '+', '-', '=':
		l.pos++
		l.emit(tOp, string(c))
	case '!':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '=' {
			l.pos += 2
			l.emit(tOp, "!=")
			return nil
		}
		return syntaxErr()
	case '<', '>':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '=' {
			l.pos += 2
			l.emit(tOp, string(c)+"=")
			return nil
		}
		l.pos++
		l.emit(tOp, string(c))
	case '"', '\'':
		end := -1
		for i := l.pos + 1; i < len(l.src); i++ {
			if l.src[i] == c {
				end = i
				break
			}
		}
		if end < 0 {
			return syntaxErr()
		}
		l.emit(tLiteral, l.src[l.pos+1:end])
		l.pos = end + 1
	case '*':
		l.pos++
		if l.operatorContext() {
			l.emit(tOp, "*")
		} else {
			l.toks = append(l.toks, token{kind: tName, str: "*"})
		}
	case '$':
		l.pos++
		prefix, local, ok := l.qname()
		if !ok || local == "*" {
			return syntaxErr()
		}
		l.toks = append(l.toks, token{kind: tVar, prefix: prefix, str: local})
	default:
		if isDigit(c) {
			return l.number()
		}
		return l.name()
	}
	return nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (l *lexer) number() error {
	start := l.pos
	for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
		l.pos++
	}
	if l.pos < len(l.src) && l.src[l.pos] == '.' {
		l.pos++
		for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
			l.pos++
		}
	}
	f, err := strconv.ParseFloat(l.src[start:l.pos], 64)
	if err != nil {
		// only a range error is possible for these digits: +Inf
		if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
			return syntaxErr()
		}
	}
	l.toks = append(l.toks, token{kind: tNumber, num: f})
	return nil
}

// ncname reads an NCName at the current position.
func (l *lexer) ncname() (string, bool) {
	start := l.pos
	for l.pos < len(l.src) {
		r, n := utf8.DecodeRuneInString(l.src[l.pos:])
		if l.pos == start && !isNameStart(r) || l.pos > start && !isNameChar(r) {
			break
		}
		l.pos += n
	}
	return l.src[start:l.pos], l.pos > start
}

// qname reads NCName (':' (NCName | '*'))?. Chromium accepts
// whitespace around the colon.
func (l *lexer) qname() (prefix, local string, ok bool) {
	first, ok := l.ncname()
	if !ok {
		return "", "", false
	}
	save := l.pos
	l.skipSpace()
	if l.pos < len(l.src) && l.src[l.pos] == ':' && (l.pos+1 >= len(l.src) || l.src[l.pos+1] != ':') {
		l.pos++
		l.skipSpace()
		if l.pos < len(l.src) && l.src[l.pos] == '*' {
			l.pos++
			return first, "*", true
		}
		second, ok := l.ncname()
		if !ok {
			return "", "", false
		}
		return first, second, true
	}
	l.pos = save
	return "", first, true
}

func (l *lexer) name() error {
	opCtx := l.operatorContext()
	prefix, local, ok := l.qname()
	if !ok {
		return syntaxErr()
	}
	if opCtx {
		if prefix == "" {
			switch local {
			case "and", "or", "mod", "div":
				l.emit(tOp, local)
				return nil
			}
		}
		return syntaxErr()
	}
	// look ahead past whitespace for '(' or '::'
	p := l.pos
	for p < len(l.src) && isXMLSpace(l.src[p]) {
		p++
	}
	if local != "*" && p < len(l.src) && l.src[p] == '(' {
		if prefix == "" {
			switch local {
			case "comment", "text", "processing-instruction", "node":
				l.emit(tNodeType, local)
				return nil
			}
		}
		l.toks = append(l.toks, token{kind: tFunc, prefix: prefix, str: local})
		return nil
	}
	if prefix == "" && local != "*" && p+1 < len(l.src) && l.src[p] == ':' && l.src[p+1] == ':' {
		l.emit(tAxis, local)
		return nil
	}
	l.toks = append(l.toks, token{kind: tName, prefix: prefix, str: local})
	return nil
}
