package pagesave

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// RewriteCSSURLs returns css with the URL of every url(...) token and
// every @import string passed through fn: fn gets the URL as written
// (CSS escapes decoded, surrounding white space trimmed) and returns the
// replacement and true, or false to keep the original text. Comments and
// other strings are left alone. The scan is linear and never fails: text
// it does not understand is copied unchanged.
func RewriteCSSURLs(css string, fn func(raw string) (string, bool)) string {
	var out strings.Builder
	last := 0 // css[last:i] not yet copied
	n := len(css)
	for i := 0; i < n; {
		c := css[i]
		switch {
		case c == '/' && i+1 < n && css[i+1] == '*':
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += 2 + end + 2
			}
		case c == '"' || c == '\'':
			i = skipString(css, i)
		case c == '\\':
			i += 2 // an escaped character is never a token start
		case (c == 'u' || c == 'U') && hasFoldPrefix(css[i:], "url(") && (i == 0 || !isNameByte(css[i-1])):
			start := i
			raw, end, ok := scanURLToken(css, i+4)
			if !ok {
				i = start + 4
				continue
			}
			if repl, ok := fn(raw); ok {
				out.WriteString(css[last:start])
				out.WriteString(`url("`)
				out.WriteString(cssStringEscape(repl))
				out.WriteString(`")`)
				last = end
			}
			i = end
		case c == '@' && hasFoldPrefix(css[i:], "@import") && i+7 < n && isCSSSpace(css[i+7]):
			j := i + 7
			for j < n && isCSSSpace(css[j]) {
				j++
			}
			if j < n && (css[j] == '"' || css[j] == '\'') {
				end := skipString(css, j)
				if end <= n && end > j+1 && css[end-1] == css[j] {
					raw := cssUnescape(css[j+1 : end-1])
					if repl, ok := fn(strings.TrimSpace(raw)); ok {
						out.WriteString(css[last:j])
						out.WriteString(`"`)
						out.WriteString(cssStringEscape(repl))
						out.WriteString(`"`)
						last = end
					}
				}
				i = end
				continue
			}
			i = j
		default:
			i++
		}
	}
	if last == 0 {
		return css
	}
	out.WriteString(css[last:])
	return out.String()
}

// scanURLToken scans the argument of url( starting at i (just past the
// parenthesis). It returns the decoded URL and the index past ')'.
func scanURLToken(css string, i int) (string, int, bool) {
	n := len(css)
	for i < n && isCSSSpace(css[i]) {
		i++
	}
	if i < n && (css[i] == '"' || css[i] == '\'') {
		q := css[i]
		end := skipString(css, i)
		if end > n || end <= i+1 || css[end-1] != q {
			return "", 0, false
		}
		raw := cssUnescape(css[i+1 : end-1])
		j := end
		for j < n && isCSSSpace(css[j]) {
			j++
		}
		if j >= n || css[j] != ')' {
			return "", 0, false // url("a" x): a function we do not rewrite
		}
		return strings.TrimSpace(raw), j + 1, true
	}
	start := i
	for i < n {
		c := css[i]
		switch {
		case c == ')':
			return strings.TrimSpace(cssUnescape(css[start:i])), i + 1, true
		case c == '\\':
			i += 2
		case c == '"' || c == '\'' || c == '(' || c < 0x20 && !isCSSSpace(c):
			return "", 0, false // bad url token
		default:
			i++
		}
	}
	return "", 0, false
}

// skipString returns the index past the string starting with the quote
// at css[i] (or past the line end of an unterminated one).
func skipString(css string, i int) int {
	q := css[i]
	n := len(css)
	for j := i + 1; j < n; j++ {
		switch css[j] {
		case '\\':
			j++
		case q:
			return j + 1
		case '\n':
			return j
		}
	}
	return n
}

func hasFoldPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80 || c == '\\'
}

func isCSSSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// cssUnescape decodes CSS escapes (\XXXXXX hex with one optional white
// space, \<char>, escaped newline dropped).
func cssUnescape(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(s) {
			break
		}
		if s[i] == '\n' {
			continue
		}
		j := i
		for j < len(s) && j-i < 6 && isHex(s[j]) {
			j++
		}
		if j > i {
			v, _ := strconv.ParseUint(s[i:j], 16, 32)
			r := rune(v)
			if r == 0 || r > utf8.MaxRune || (r >= 0xd800 && r <= 0xdfff) {
				r = utf8.RuneError
			}
			b.WriteRune(r)
			if j < len(s) && isCSSSpace(s[j]) {
				j++
			}
			i = j - 1
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

// cssStringEscape escapes s for a double-quoted CSS string.
func cssStringEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\22 `)
		case r == '\\':
			b.WriteString(`\5c `)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\` + strconv.FormatInt(int64(r), 16) + " ")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
