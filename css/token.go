// Package css implements the CSS engine: tokenizer and parser (CSS Syntax 3),
// selectors (Level 4), the cascade, computed values, media queries, and a
// CSSOM-style declaration block API. It does not depend on the dom package;
// element matching goes through the Element interface.
package css

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// TokenType identifies a CSS Syntax 3 token.
type TokenType uint8

const (
	EOFToken TokenType = iota
	IdentToken
	FunctionToken
	AtKeywordToken
	HashToken
	StringToken
	BadStringToken
	URLToken
	BadURLToken
	DelimToken
	NumberToken
	PercentageToken
	DimensionToken
	UnicodeRangeToken
	WhitespaceToken
	CDOToken
	CDCToken
	ColonToken
	SemicolonToken
	CommaToken
	LeftBracketToken
	RightBracketToken
	LeftParenToken
	RightParenToken
	LeftBraceToken
	RightBraceToken
)

var tokenTypeNames = [...]string{
	"EOF", "ident", "function", "at-keyword", "hash", "string", "bad-string",
	"url", "bad-url", "delim", "number", "percentage", "dimension",
	"unicode-range", "whitespace", "CDO", "CDC", "colon", "semicolon", "comma",
	"[", "]", "(", ")", "{", "}",
}

func (t TokenType) String() string {
	if int(t) < len(tokenTypeNames) {
		return tokenTypeNames[t]
	}
	return "token(" + strconv.Itoa(int(t)) + ")"
}

// Token is a single CSS token.
//
// Value holds: the name for ident/function/at-keyword/hash tokens (escapes
// resolved, no "(" / "@" / "#"), the contents for string/url tokens, and the
// code point for delim tokens. Numeric tokens carry Num, IsInt, Repr (the
// source representation of the number) and, for dimensions, Unit.
type Token struct {
	Type   TokenType
	Value  string
	Num    float64
	Unit   string
	Repr   string
	IsInt  bool // number type flag "integer"
	HashID bool // hash type flag "id"
	// Tainted marks a token produced by attr() substitution (css-values-5
	// attr() security: such tokens must not end up in a URL).
	Tainted bool
	// Unicode range bounds (UnicodeRangeToken only).
	RangeStart, RangeEnd rune
}

// Delim reports whether t is the delim token c.
func (t Token) Delim(c rune) bool {
	return t.Type == DelimToken && t.Value == string(c)
}

// IsIdent reports whether t is an ident matching name ASCII case-insensitively.
func (t Token) IsIdent(name string) bool {
	return t.Type == IdentToken && strings.EqualFold(t.Value, name)
}

// TokenizerOptions modify tokenization.
type TokenizerOptions struct {
	// UnicodeRange enables production of <unicode-range-token> (only valid
	// in the unicode-range descriptor of @font-face).
	UnicodeRange bool
}

// Preprocess applies the CSS Syntax input preprocessing: CR, FF and CRLF
// become LF, NUL and invalid code points become U+FFFD.
func Preprocess(s string) []rune {
	return preprocessAppend(make([]rune, 0, len(s)), s)
}

// preprocessAppend appends the preprocessed s to out.
func preprocessAppend(out []rune, s string) []rune {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\r':
			if i < len(s) && s[i] == '\n' {
				i++
			}
			r = '\n'
		case r == '\f':
			r = '\n'
		case r == 0 || (r >= 0xD800 && r <= 0xDFFF):
			r = utf8.RuneError
		}
		out = append(out, r)
	}
	return out
}

// Tokenizer converts preprocessed CSS input into tokens.
type Tokenizer struct {
	in   []rune
	pos  int
	opts TokenizerOptions
	sb   strings.Builder
	// ws interns whitespace runs (formatted style sheets repeat a few
	// indentation strings many times).
	ws    map[string]string
	wsBuf []byte
	// names interns ident-like names (intern); nb is consumeName's buffer
	names map[string]string
	nb    []byte
}

// NewTokenizer returns a tokenizer over src (preprocessing is applied).
func NewTokenizer(src string) *Tokenizer {
	return &Tokenizer{in: Preprocess(src)}
}

// NewTokenizerOpts is NewTokenizer with options.
func NewTokenizerOpts(src string, opts TokenizerOptions) *Tokenizer {
	return &Tokenizer{in: Preprocess(src), opts: opts}
}

// Tokenize returns all tokens of src, excluding the final EOF token.
func Tokenize(src string) []Token {
	t := NewTokenizer(src)
	// real sheets have about one token per 5-6 bytes (amazon, wikipedia;
	// minified CSS included); pre-size to avoid repeated growth on big
	// sheets without zeroing far more than is used (capped: the hint is
	// not a limit)
	n := len(src)/5 + 8
	if n > 1<<20 {
		n = 1 << 20
	}
	toks := make([]Token, 0, n)
	for {
		tok := t.Next()
		if tok.Type == EOFToken {
			return toks
		}
		toks = append(toks, tok)
	}
}

// tokenizeOffs is Tokenize, also returning the preprocessed input and the
// start of every token in it (offs[i]: the rune offset where the scan of
// toks[i] began, so that in[offs[i]:offs[j]] is the source of toks[i:j],
// comments before toks[i] included). offs is nil for inputs too long for
// 32-bit offsets.
func tokenizeOffs(src string) (toks []Token, in []rune, offs []int32) {
	t := NewTokenizer(src)
	n := len(src)/5 + 8
	if n > 1<<20 {
		n = 1 << 20
	}
	toks = make([]Token, 0, n)
	if len(t.in) < 1<<31-1 {
		offs = make([]int32, 0, n)
	}
	for {
		start := t.pos
		tok := t.Next()
		if tok.Type == EOFToken {
			return toks, t.in, offs
		}
		toks = append(toks, tok)
		if offs != nil {
			offs = append(offs, int32(start))
		}
	}
}

func (t *Tokenizer) at(i int) rune {
	if p := t.pos + i; p < len(t.in) && p >= 0 {
		return t.in[p]
	}
	return -1 // EOF
}

func isNameStart(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r >= 0x80
}
func isName(r rune) bool  { return isNameStart(r) || isDigit(r) || r == '-' }
func isDigit(r rune) bool { return r >= '0' && r <= '9' }
func isHex(r rune) bool {
	return isDigit(r) || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}
func isWS(r rune) bool { return r == ' ' || r == '\t' || r == '\n' }
func isNonPrintable(r rune) bool {
	return r >= 0 && r <= 8 || r == 0xB || r >= 0xE && r <= 0x1F || r == 0x7F
}

// validEscape implements "check if two code points are a valid escape".
// A backslash before EOF is a valid escape (it yields U+FFFD); treating it
// as a delim made a trailing backslash re-serialize as an escape of whatever
// followed the value (lab fuzz finding: grid-area:1/ + backslash did not
// round-trip).
func validEscape(a, b rune) bool { return a == '\\' && b != '\n' }

func startsIdent(a, b, c rune) bool {
	switch {
	case a == '-':
		return isNameStart(b) || b == '-' || validEscape(b, c)
	case isNameStart(a):
		return true
	case a == '\\':
		return validEscape(a, b)
	}
	return false
}

func startsNumber(a, b, c rune) bool {
	if a == '+' || a == '-' {
		if isDigit(b) {
			return true
		}
		return b == '.' && isDigit(c)
	}
	if a == '.' {
		return isDigit(b)
	}
	return isDigit(a)
}

// Next returns the next token; EOFToken at end of input.
func (t *Tokenizer) Next() Token {
	// comments
	for t.at(0) == '/' && t.at(1) == '*' {
		t.pos += 2
		for {
			if t.pos >= len(t.in) {
				break
			}
			if t.in[t.pos] == '*' && t.at(1) == '/' {
				t.pos += 2
				break
			}
			t.pos++
		}
	}
	if t.pos >= len(t.in) {
		return Token{Type: EOFToken}
	}
	c := t.in[t.pos]
	switch {
	case isWS(c):
		start := t.pos
		for isWS(t.at(0)) {
			t.pos++
		}
		// Value keeps the source whitespace (custom property values
		// serialize it as written); a lone space needs no allocation.
		if t.pos-start == 1 && c == ' ' {
			return Token{Type: WhitespaceToken, Value: " "}
		}
		return Token{Type: WhitespaceToken, Value: t.internWS(t.in[start:t.pos])}
	case c == '"' || c == '\'':
		t.pos++
		return t.consumeString(c)
	case c == '#':
		if isName(t.at(1)) || validEscape(t.at(1), t.at(2)) {
			t.pos++
			tok := Token{Type: HashToken}
			if startsIdent(t.at(0), t.at(1), t.at(2)) {
				tok.HashID = true
			}
			tok.Value = t.consumeName()
			return tok
		}
	case c == '(':
		t.pos++
		return Token{Type: LeftParenToken, Value: "("}
	case c == ')':
		t.pos++
		return Token{Type: RightParenToken, Value: ")"}
	case c == '+' || c == '.':
		if startsNumber(c, t.at(1), t.at(2)) {
			return t.consumeNumeric()
		}
	case c == ',':
		t.pos++
		return Token{Type: CommaToken, Value: ","}
	case c == '-':
		if startsNumber(c, t.at(1), t.at(2)) {
			return t.consumeNumeric()
		}
		if t.at(1) == '-' && t.at(2) == '>' {
			t.pos += 3
			return Token{Type: CDCToken, Value: "-->"}
		}
		if startsIdent(c, t.at(1), t.at(2)) {
			return t.consumeIdentLike()
		}
	case c == ':':
		t.pos++
		return Token{Type: ColonToken, Value: ":"}
	case c == ';':
		t.pos++
		return Token{Type: SemicolonToken, Value: ";"}
	case c == '<':
		if t.at(1) == '!' && t.at(2) == '-' && t.at(3) == '-' {
			t.pos += 4
			return Token{Type: CDOToken, Value: "<!--"}
		}
	case c == '@':
		if startsIdent(t.at(1), t.at(2), t.at(3)) {
			t.pos++
			return Token{Type: AtKeywordToken, Value: t.consumeName()}
		}
	case c == '[':
		t.pos++
		return Token{Type: LeftBracketToken, Value: "["}
	case c == '\\':
		if validEscape(c, t.at(1)) {
			return t.consumeIdentLike()
		}
	case c == ']':
		t.pos++
		return Token{Type: RightBracketToken, Value: "]"}
	case c == '{':
		t.pos++
		return Token{Type: LeftBraceToken, Value: "{"}
	case c == '}':
		t.pos++
		return Token{Type: RightBraceToken, Value: "}"}
	case isDigit(c):
		return t.consumeNumeric()
	case (c == 'u' || c == 'U') && t.opts.UnicodeRange && t.at(1) == '+' && (isHex(t.at(2)) || t.at(2) == '?'):
		t.pos += 2
		return t.consumeUnicodeRange()
	case isNameStart(c):
		return t.consumeIdentLike()
	}
	t.pos++
	return Token{Type: DelimToken, Value: string(c)}
}

func (t *Tokenizer) consumeEscape() rune {
	// assumes '\' already consumed
	if t.pos >= len(t.in) {
		return utf8.RuneError
	}
	c := t.in[t.pos]
	t.pos++
	if isHex(c) {
		v := hexVal(c)
		for n := 1; n < 6 && isHex(t.at(0)); n++ {
			v = v*16 + hexVal(t.at(0))
			t.pos++
		}
		if isWS(t.at(0)) {
			t.pos++
		}
		if v == 0 || (v >= 0xD800 && v <= 0xDFFF) || v > 0x10FFFF {
			return utf8.RuneError
		}
		return rune(v)
	}
	return c
}

func hexVal(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0')
	case r >= 'a' && r <= 'f':
		return int(r-'a') + 10
	case r >= 'A' && r <= 'F':
		return int(r-'A') + 10
	}
	return 0
}

func (t *Tokenizer) consumeName() string {
	nb := t.nb[:0]
	for t.pos < len(t.in) {
		c := t.in[t.pos]
		if c < utf8.RuneSelf && isName(c) {
			nb = append(nb, byte(c))
			t.pos++
		} else if isName(c) {
			nb = utf8.AppendRune(nb, c)
			t.pos++
		} else if validEscape(c, t.at(1)) {
			t.pos++
			nb = utf8.AppendRune(nb, t.consumeEscape())
		} else {
			break
		}
	}
	t.nb = nb
	return t.intern(nb)
}

// internMinInput is the input length (runes) from which a tokenizer
// keeps its own table of names seen before: below it (style attributes,
// el.style writes, media and supports strings, insertRule texts) names
// rarely repeat enough to pay for the map.
const internMinInput = 2048

// intern returns b as a string. Common CSS names (properties, keywords,
// units, functions, pseudo-classes, tag names) come from a static
// read-only table without allocating; in larger inputs other short names
// seen before in this input are shared too (names repeat a lot:
// classes, custom properties); that table is bounded.
func (t *Tokenizer) intern(b []byte) string {
	if len(b) > 48 {
		return string(b)
	}
	if s, ok := staticNames()[string(b)]; ok {
		return s
	}
	if len(t.in) < internMinInput {
		return string(b)
	}
	if s, ok := t.names[string(b)]; ok {
		return s
	}
	s := string(b)
	if t.names == nil {
		t.names = map[string]string{}
	}
	if len(t.names) < 1<<14 {
		t.names[s] = s
	}
	return s
}

// internWS returns the whitespace run ws (ASCII) as a string, reusing
// earlier strings for short runs.
func (t *Tokenizer) internWS(ws []rune) string {
	if len(ws) > 32 {
		return string(ws)
	}
	t.wsBuf = t.wsBuf[:0]
	for _, r := range ws {
		t.wsBuf = append(t.wsBuf, byte(r))
	}
	if s, ok := t.ws[string(t.wsBuf)]; ok {
		return s
	}
	s := string(t.wsBuf)
	if t.ws == nil {
		t.ws = map[string]string{}
	}
	if len(t.ws) < 64 {
		t.ws[s] = s
	}
	return s
}

func (t *Tokenizer) consumeString(quote rune) Token {
	t.sb.Reset()
	// Repr records a single-quoted string (custom property values keep
	// the original quotes).
	repr := ""
	if quote == '\'' {
		repr = "'"
	}
	for {
		if t.pos >= len(t.in) {
			return Token{Type: StringToken, Value: t.sb.String(), Repr: repr}
		}
		c := t.in[t.pos]
		switch {
		case c == quote:
			t.pos++
			return Token{Type: StringToken, Value: t.sb.String(), Repr: repr}
		case c == '\n':
			// do not consume
			return Token{Type: BadStringToken}
		case c == '\\':
			if t.pos+1 >= len(t.in) {
				t.pos++
				continue
			}
			if t.in[t.pos+1] == '\n' {
				t.pos += 2
				continue
			}
			t.pos++
			t.sb.WriteRune(t.consumeEscape())
		default:
			t.sb.WriteRune(c)
			t.pos++
		}
	}
}

func (t *Tokenizer) consumeNumber() (float64, string, bool) {
	start := t.pos
	isInt := true
	if c := t.at(0); c == '+' || c == '-' {
		t.pos++
	}
	for isDigit(t.at(0)) {
		t.pos++
	}
	if t.at(0) == '.' && isDigit(t.at(1)) {
		isInt = false
		t.pos += 2
		for isDigit(t.at(0)) {
			t.pos++
		}
	}
	if c := t.at(0); c == 'e' || c == 'E' {
		n := t.at(1)
		if isDigit(n) || ((n == '+' || n == '-') && isDigit(t.at(2))) {
			isInt = false
			t.pos += 2
			for isDigit(t.at(0)) {
				t.pos++
			}
		}
	}
	repr := string(t.in[start:t.pos])
	v, err := strconv.ParseFloat(repr, 64)
	if err != nil {
		// out of range: ParseFloat returns ±Inf; clamp to large finite
		if math.IsInf(v, 0) {
			v = math.Copysign(math.MaxFloat32, v)
		} else {
			v = 0
		}
	}
	if math.IsInf(v, 0) {
		v = math.Copysign(math.MaxFloat32, v)
	}
	return v, repr, isInt
}

func (t *Tokenizer) consumeNumeric() Token {
	v, repr, isInt := t.consumeNumber()
	if startsIdent(t.at(0), t.at(1), t.at(2)) {
		unit := t.consumeName()
		return Token{Type: DimensionToken, Num: v, Repr: repr, IsInt: isInt, Unit: unit}
	}
	if t.at(0) == '%' {
		t.pos++
		return Token{Type: PercentageToken, Num: v, Repr: repr}
	}
	return Token{Type: NumberToken, Num: v, Repr: repr, IsInt: isInt}
}

func (t *Tokenizer) consumeIdentLike() Token {
	name := t.consumeName()
	if strings.EqualFold(name, "url") && t.at(0) == '(' {
		t.pos++
		// skip whitespace, but look whether a quote follows
		save := t.pos
		for isWS(t.at(0)) && isWS(t.at(1)) {
			t.pos++
		}
		a, b := t.at(0), t.at(1)
		if a == '"' || a == '\'' || (isWS(a) && (b == '"' || b == '\'')) {
			return Token{Type: FunctionToken, Value: name}
		}
		t.pos = save
		return t.consumeURL()
	}
	if t.at(0) == '(' {
		t.pos++
		return Token{Type: FunctionToken, Value: name}
	}
	return Token{Type: IdentToken, Value: name}
}

func (t *Tokenizer) consumeURL() Token {
	t.sb.Reset()
	for isWS(t.at(0)) {
		t.pos++
	}
	for {
		if t.pos >= len(t.in) {
			return Token{Type: URLToken, Value: t.sb.String()}
		}
		c := t.in[t.pos]
		switch {
		case c == ')':
			t.pos++
			return Token{Type: URLToken, Value: t.sb.String()}
		case isWS(c):
			for isWS(t.at(0)) {
				t.pos++
			}
			if t.at(0) == ')' {
				t.pos++
				return Token{Type: URLToken, Value: t.sb.String()}
			}
			if t.at(0) == -1 {
				return Token{Type: URLToken, Value: t.sb.String()}
			}
			t.consumeBadURLRemnants()
			return Token{Type: BadURLToken}
		case c == '"' || c == '\'' || c == '(' || isNonPrintable(c):
			t.consumeBadURLRemnants()
			return Token{Type: BadURLToken}
		case c == '\\':
			if validEscape(c, t.at(1)) {
				t.pos++
				t.sb.WriteRune(t.consumeEscape())
			} else {
				t.consumeBadURLRemnants()
				return Token{Type: BadURLToken}
			}
		default:
			t.sb.WriteRune(c)
			t.pos++
		}
	}
}

func (t *Tokenizer) consumeBadURLRemnants() {
	for t.pos < len(t.in) {
		c := t.in[t.pos]
		if c == ')' {
			t.pos++
			return
		}
		if validEscape(c, t.at(1)) {
			t.pos++
			t.consumeEscape()
			continue
		}
		t.pos++
	}
}

func (t *Tokenizer) consumeUnicodeRange() Token {
	// "u+" consumed
	var digits []rune
	for len(digits) < 6 && isHex(t.at(0)) {
		digits = append(digits, t.at(0))
		t.pos++
	}
	q := 0
	for len(digits)+q < 6 && t.at(0) == '?' {
		q++
		t.pos++
	}
	var lo, hi int
	if q > 0 {
		s := string(digits)
		lo = parseHexInt(s + strings.Repeat("0", q))
		hi = parseHexInt(s + strings.Repeat("F", q))
	} else {
		lo = parseHexInt(string(digits))
		hi = lo
		if t.at(0) == '-' && isHex(t.at(1)) {
			t.pos++
			var d2 []rune
			for len(d2) < 6 && isHex(t.at(0)) {
				d2 = append(d2, t.at(0))
				t.pos++
			}
			hi = parseHexInt(string(d2))
		}
	}
	return Token{Type: UnicodeRangeToken, RangeStart: rune(lo), RangeEnd: rune(hi)}
}

func parseHexInt(s string) int {
	v := 0
	for _, r := range s {
		v = v*16 + hexVal(r)
	}
	return v
}

// ---------------------------------------------------------------------------
// Serialization

// SerializeIdent escapes s as a CSS identifier.
func SerializeIdent(s string) string {
	var b strings.Builder
	writeIdent(&b, s)
	return b.String()
}

func writeIdent(b *strings.Builder, s string) {
	if plainIdent(s) {
		b.WriteString(s)
		return
	}
	rs := []rune(s)
	if len(rs) == 1 && rs[0] == '-' {
		b.WriteString("\\-")
		return
	}
	for i, r := range rs {
		switch {
		case r == 0:
			b.WriteRune(utf8.RuneError)
		case r >= 1 && r <= 0x1F || r == 0x7F:
			writeHexEscape(b, r)
		case i == 0 && isDigit(r):
			writeHexEscape(b, r)
		case i == 1 && isDigit(r) && rs[0] == '-':
			writeHexEscape(b, r)
		case r >= 0x80 || r == '-' || r == '_' || isDigit(r) || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			b.WriteRune(r)
		default:
			b.WriteByte('\\')
			b.WriteRune(r)
		}
	}
}

// plainIdent reports whether s serializes as itself: ASCII letters,
// digits, '-' and '_' only, not starting with a digit or "-digit", and
// not "-" alone (the cases writeIdent escapes).
func plainIdent(s string) bool {
	if s == "" || s == "-" {
		return s == ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-':
		case c >= '0' && c <= '9':
			if i == 0 || i == 1 && s[0] == '-' {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func writeHexEscape(b *strings.Builder, r rune) {
	b.WriteByte('\\')
	b.WriteString(strconv.FormatInt(int64(r), 16))
	b.WriteByte(' ')
}

// SerializeString returns s as a double-quoted CSS string.
func SerializeString(s string) string {
	var b strings.Builder
	writeString(&b, s)
	return b.String()
}

func writeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == 0:
			b.WriteRune(utf8.RuneError)
		case r >= 1 && r <= 0x1F || r == 0x7F:
			writeHexEscape(b, r)
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// FormatNumber formats a float the way CSSOM serializes numbers: shortest
// representation, up to 6 decimal places, no exponent.
func FormatNumber(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "infinity"
	}
	if math.IsInf(v, -1) {
		return "-infinity"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	s := strconv.FormatFloat(v, 'f', 6, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimSuffix(s, ".")
	if s == "-0" {
		s = "0"
	}
	return s
}

func (t Token) numString() string {
	if t.Repr != "" {
		return t.Repr
	}
	return FormatNumber(t.Num)
}

// String serializes a single token.
func (t Token) String() string {
	var b strings.Builder
	t.write(&b)
	return b.String()
}

func (t Token) write(b *strings.Builder) {
	switch t.Type {
	case IdentToken:
		writeIdent(b, t.Value)
	case FunctionToken:
		writeIdent(b, t.Value)
		b.WriteByte('(')
	case AtKeywordToken:
		b.WriteByte('@')
		writeIdent(b, t.Value)
	case HashToken:
		b.WriteByte('#')
		if t.HashID {
			writeIdent(b, t.Value)
		} else {
			for _, r := range t.Value {
				switch {
				case isName(r):
					b.WriteRune(r)
				case r < 0x20 || r == 0x7F:
					// "\" + newline is not an escape (lab fuzz finding)
					writeHexEscape(b, r)
				default:
					b.WriteByte('\\')
					b.WriteRune(r)
				}
			}
		}
	case StringToken:
		writeString(b, t.Value)
	case BadStringToken:
		b.WriteString("\"\n")
	case URLToken:
		b.WriteString("url(")
		for _, r := range t.Value {
			if r == ')' || r == '(' || r == '\\' || r == '"' || r == '\'' || isWS(r) || isNonPrintable(r) {
				writeHexEscape(b, r)
			} else {
				b.WriteRune(r)
			}
		}
		b.WriteByte(')')
	case BadURLToken:
		b.WriteString("url(\\)")
	case DelimToken:
		if t.Value == "\\" {
			b.WriteString("\\\n")
		} else {
			b.WriteString(t.Value)
		}
	case NumberToken:
		b.WriteString(t.numString())
	case PercentageToken:
		b.WriteString(t.numString())
		b.WriteByte('%')
	case DimensionToken:
		b.WriteString(t.numString())
		u := t.Unit
		// a unit that starts with e followed by digit (or "e-" digit) would
		// be re-read as exponent; escape the e.
		if len(u) > 0 && (u[0] == 'e' || u[0] == 'E') && len(u) > 1 && (isDigit(rune(u[1])) || u[1] == '-' && len(u) > 2 && isDigit(rune(u[2]))) {
			writeHexEscape(b, rune(u[0]))
			writeIdent(b, u[1:])
		} else {
			writeIdent(b, u)
		}
	case UnicodeRangeToken:
		b.WriteString("U+")
		b.WriteString(strconv.FormatInt(int64(t.RangeStart), 16))
		if t.RangeEnd != t.RangeStart {
			b.WriteByte('-')
			b.WriteString(strconv.FormatInt(int64(t.RangeEnd), 16))
		}
	case WhitespaceToken:
		b.WriteByte(' ')
	case CDOToken:
		b.WriteString("<!--")
	case CDCToken:
		b.WriteString("-->")
	case ColonToken:
		b.WriteByte(':')
	case SemicolonToken:
		b.WriteByte(';')
	case CommaToken:
		b.WriteByte(',')
	case LeftBracketToken:
		b.WriteByte('[')
	case RightBracketToken:
		b.WriteByte(']')
	case LeftParenToken:
		b.WriteByte('(')
	case RightParenToken:
		b.WriteByte(')')
	case LeftBraceToken:
		b.WriteByte('{')
	case RightBraceToken:
		b.WriteByte('}')
	}
}
