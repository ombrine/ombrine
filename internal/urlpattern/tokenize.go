package urlpattern

import "unicode"

// Tokenizing (URL Pattern Standard section 2.1.2). Indices are code point
// indices into the pattern string.

type tokenType uint8

const (
	tInvalidChar tokenType = iota
	tOpen
	tClose
	tRegexp
	tName
	tChar
	tEscapedChar
	tOtherModifier
	tAsterisk
	tEnd
)

type token struct {
	typ   tokenType
	index int
	value string
}

type tokenizer struct {
	input  []rune
	strict bool
	tokens []token
	index  int
	next   int
	cp     rune
}

// tokenize runs the tokenizer; with strict set a tokenizing error is
// returned as an error, otherwise it becomes an invalid-char token.
func tokenize(input []rune, strict bool) ([]token, error) {
	t := &tokenizer{input: input, strict: strict}
	n := len(input)
	for t.index < n {
		t.seek(t.index)
		switch t.cp {
		case '*':
			t.addDefault(tAsterisk)
			continue
		case '+', '?':
			t.addDefault(tOtherModifier)
			continue
		case '\\':
			if t.index == n-1 {
				if err := t.tokError(t.next, t.index); err != nil {
					return nil, err
				}
				continue
			}
			escaped := t.next
			t.getNext()
			t.addLen(tEscapedChar, t.next, escaped)
			continue
		case '{':
			t.addDefault(tOpen)
			continue
		case '}':
			t.addDefault(tClose)
			continue
		case ':':
			pos := t.next
			start := pos
			for pos < n {
				t.seek(pos)
				if !isValidNameCodePoint(t.cp, pos == start) {
					break
				}
				pos = t.next
			}
			if pos <= start {
				if err := t.tokError(start, t.index); err != nil {
					return nil, err
				}
				continue
			}
			t.addLen(tName, pos, start)
			continue
		case '(':
			depth := 1
			pos := t.next
			start := pos
			failed := false
			for pos < n {
				t.seek(pos)
				if t.cp >= 0x80 {
					failed = true
					break
				}
				if pos == start && t.cp == '?' {
					failed = true
					break
				}
				if t.cp == '\\' {
					if pos == n-1 {
						failed = true
						break
					}
					t.getNext()
					if t.cp >= 0x80 {
						failed = true
						break
					}
					pos = t.next
					continue
				}
				if t.cp == ')' {
					depth--
					if depth == 0 {
						pos = t.next
						break
					}
				} else if t.cp == '(' {
					depth++
					if pos == n-1 {
						failed = true
						break
					}
					tmp := t.next
					t.getNext()
					if t.cp != '?' {
						failed = true
						break
					}
					t.next = tmp
				}
				pos = t.next
			}
			if failed || depth != 0 {
				if err := t.tokError(start, t.index); err != nil {
					return nil, err
				}
				continue
			}
			length := pos - start - 1
			if length == 0 {
				if err := t.tokError(start, t.index); err != nil {
					return nil, err
				}
				continue
			}
			t.add(tRegexp, pos, start, length)
			continue
		}
		t.addDefault(tChar)
	}
	t.addLen(tEnd, t.index, t.index)
	return t.tokens, nil
}

func (t *tokenizer) getNext() {
	t.cp = t.input[t.next]
	t.next++
}

func (t *tokenizer) seek(i int) {
	t.next = i
	t.getNext()
}

func (t *tokenizer) add(typ tokenType, nextPos, valuePos, valueLen int) {
	t.tokens = append(t.tokens, token{typ: typ, index: t.index, value: string(t.input[valuePos : valuePos+valueLen])})
	t.index = nextPos
}

func (t *tokenizer) addLen(typ tokenType, nextPos, valuePos int) {
	t.add(typ, nextPos, valuePos, nextPos-valuePos)
}

func (t *tokenizer) addDefault(typ tokenType) { t.addLen(typ, t.next, t.index) }

func (t *tokenizer) tokError(nextPos, valuePos int) error {
	if t.strict {
		return errorf("invalid pattern syntax at index %d", valuePos)
	}
	t.addLen(tInvalidChar, nextPos, valuePos)
	return nil
}

// isValidNameCodePoint implements "is a valid name code point":
// IdentifierStart / IdentifierPart without escapes.
func isValidNameCodePoint(c rune, first bool) bool {
	if c < 0x80 {
		switch {
		case c == '$' || c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			return true
		case c >= '0' && c <= '9':
			return !first
		}
		return false
	}
	if !first && (c == 0x200C || c == 0x200D) {
		return true
	}
	if unicode.In(c, unicode.Pattern_Syntax, unicode.Pattern_White_Space) {
		return false
	}
	if unicode.IsLetter(c) || unicode.In(c, unicode.Nl, unicode.Other_ID_Start) {
		return true
	}
	if first {
		return false
	}
	return unicode.In(c, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Continue)
}
