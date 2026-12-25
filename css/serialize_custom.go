package css

import (
	"strings"
	"unicode/utf8"
)

// serializeCustomValue serializes a custom property value: like
// SerializeValue, but whitespace and single-quoted strings are written as
// they appeared in the source (Chromium preserves the original text of
// custom property values, trimmed).
func serializeCustomValue(v []ComponentValue) string {
	var b strings.Builder
	var prev *Token
	writeCVsRaw(&b, trimWS(v), &prev, 0)
	return trimCSS(b.String())
}

func writeCVsRaw(b *strings.Builder, v []ComponentValue, prev **Token, depth int) {
	if depth > maxCVDepth {
		return
	}
	for i := range v {
		if b.Len() >= maxCustomBytes {
			return
		}
		cv := &v[i]
		if *prev != nil && needsComment(**prev, cv.Token) {
			b.WriteString("/**/")
		}
		switch {
		case cv.Type == WhitespaceToken && cv.Value != "":
			b.WriteString(cv.Value)
		case cv.Type == StringToken && cv.Repr == "'":
			writeSingleQuoted(b, cv.Value)
		case cv.Type == DelimToken && cv.Value == "\\" && i+1 < len(v) && v[i+1].Type == WhitespaceToken && strings.HasPrefix(v[i+1].Value, "\n"):
			// the newline that keeps "\\" a delim follows as raw whitespace;
			// writing another one grew the value on every round trip
			b.WriteByte('\\')
		default:
			cv.Token.write(b)
		}
		t := cv.Token
		*prev = &t
		switch cv.Type {
		case FunctionToken, LeftParenToken, LeftBracketToken, LeftBraceToken:
			*prev = nil
			writeCVsRaw(b, cv.Children, prev, depth+1)
			closer := Token{Type: mirror(cv.Type)}
			closer.write(b)
			*prev = &closer
		}
	}
}

func writeSingleQuoted(b *strings.Builder, s string) {
	b.WriteByte('\'')
	for _, r := range s {
		switch {
		case r == 0:
			b.WriteRune(utf8.RuneError)
		case r >= 1 && r <= 0x1F || r == 0x7F:
			writeHexEscape(b, r)
		case r == '\'' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
}
