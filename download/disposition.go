package download

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/unicode/norm"
)

// Content-Disposition parsing follows Chromium's net::HttpContentDisposition
// (net/http/http_content_disposition.cc) and the name/value iterator of
// net::HttpUtil, so that pages name their downloads the way they do in
// Chromium:
//
//   - The disposition type is the text before the first ';'. If it is not a
//     valid token (for example the header starts directly with a parameter,
//     "filename=x"), there is no type, the whole header is parsed as
//     parameters and the disposition counts as inline. "inline" is inline;
//     "attachment" and every unknown type count as attachment.
//   - Parameters are separated by ';' outside quoted-strings; quoted-strings
//     use backslash escapes. A malformed parameter (no name, empty value, a
//     quote before '=') ends parsing, as in Chromium. Parameter names are
//     case-insensitive; for each of filename and filename* the first one
//     that decodes to a non-empty name wins.
//   - filename* (RFC 5987/8187: charset'language'percent-encoded) is
//     preferred over filename. It must be ASCII and unquoted; UTF-8 and
//     ISO-8859-1 are supported, plus the WHATWG encoding labels. RFC 2231
//     continuations (filename*0, filename*1*) are not supported, like
//     Chromium.
//   - The plain filename parameter accepts raw UTF-8 (other non-ASCII bytes
//     are read as ISO-8859-1), RFC 2047 encoded-words (=?charset?B|Q?...?=)
//     and %-encoded UTF-8; a value that fails to decode is ignored.
//
// Headers longer than maxHeaderBytes are truncated before parsing.

// maxHeaderBytes caps the Content-Disposition header that is parsed.
const maxHeaderBytes = 16 << 10

// Disposition is a parsed Content-Disposition header.
type Disposition struct {
	// Attachment is true when the disposition type is anything other than
	// "inline" (Chromium: unknown types count as attachment; a header that
	// starts directly with a parameter such as `filename=x` counts as
	// inline).
	Attachment bool
	// Filename is the decoded file name, not sanitized: filename* is
	// preferred over filename; "" if none.
	Filename string
}

// ParseContentDisposition parses a Content-Disposition header value. It never
// fails: malformed parts are ignored the way Chromium ignores them.
func ParseContentDisposition(h string) Disposition {
	if len(h) > maxHeaderBytes {
		h = h[:maxHeaderBytes]
	}
	var d Disposition
	rest := h
	typ := h
	if i := strings.IndexByte(typ, ';'); i >= 0 {
		typ = typ[:i]
	}
	if t := trimLWS(typ); t != "" && isToken(t) {
		d.Attachment = !strings.EqualFold(t, "inline")
		rest = h[len(typ):]
	}

	var filename, extFilename string
	pos := 0
	for {
		item, next, ok := nextListItem(rest, pos)
		if !ok {
			break
		}
		pos = next
		p, valid := parseParam(item)
		if !valid {
			break // Chromium's iterator stops at the first malformed pair.
		}
		switch {
		case filename == "" && strings.EqualFold(p.name, "filename"):
			if v, ok := decodeFilenameValue(p.value); ok {
				filename = v
			}
		case extFilename == "" && strings.EqualFold(p.name, "filename*"):
			if v, ok := decodeExtValue(p.raw); ok {
				extFilename = v
			}
		}
	}
	if extFilename != "" {
		d.Filename = extFilename
	} else {
		d.Filename = filename
	}
	return d
}

// trimLWS trims HTTP linear white space (space and tab).
func trimLWS(s string) string {
	return strings.Trim(s, " \t")
}

// isToken reports whether s consists only of RFC 7230 tchars.
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return false
		}
	}
	return true
}

// nextListItem returns the next non-empty ';'-separated item of s starting
// at pos, honouring quoted-strings with backslash escapes (an unterminated
// quote runs to the end). It returns the position after the item.
func nextListItem(s string, pos int) (item string, next int, ok bool) {
	for pos < len(s) {
		inQuote, escaped := false, false
		end := pos
		for ; end < len(s); end++ {
			c := s[end]
			if inQuote {
				switch {
				case escaped:
					escaped = false
				case c == '\\':
					escaped = true
				case c == '"':
					inQuote = false
				}
				continue
			}
			if c == '"' {
				inQuote = true
			} else if c == ';' {
				break
			}
		}
		item = trimLWS(s[pos:end])
		pos = end + 1
		if item != "" {
			return item, pos, true
		}
	}
	return "", len(s), false
}

type param struct {
	name  string
	value string // unquoted value
	raw   string // value as written (quotes kept)
}

// parseParam splits one name=value item like HttpUtil::NameValuePairsIterator
// (values required, non-strict quotes).
func parseParam(item string) (param, bool) {
	eq := strings.IndexByte(item, '=')
	if eq <= 0 {
		return param{}, false // no name or no '='
	}
	if strings.IndexByte(item[:eq], '"') >= 0 {
		return param{}, false // quote before '='
	}
	p := param{name: trimLWS(item[:eq])}
	v := trimLWS(item[eq+1:])
	if v == "" {
		return param{}, false
	}
	p.raw, p.value = v, v
	if v[0] == '"' {
		if len(v) < 2 || v[len(v)-1] != '"' {
			// Mismatched quotes: Chromium drops the opening quote only.
			p.raw = v[1:]
			p.value = p.raw
		} else {
			p.value = unquote(v[1 : len(v)-1])
		}
	}
	return p, true
}

// unquote removes quoted-pair backslashes.
func unquote(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && !escaped {
			escaped = true
			continue
		}
		escaped = false
		b.WriteByte(c)
	}
	return b.String()
}

// decodeExtValue decodes an RFC 5987/8187 ext-value: charset'lang'value.
// ok is false when the value is invalid (the parameter is then ignored).
func decodeExtValue(raw string) (string, bool) {
	if strings.IndexByte(raw, '"') >= 0 || !isASCII(raw) {
		return "", false
	}
	first := strings.IndexByte(raw, '\'')
	if first < 0 {
		return "", false
	}
	second := strings.IndexByte(raw[first+1:], '\'')
	if second < 0 {
		return "", false
	}
	second += first + 1
	if strings.IndexByte(raw[second+1:], '\'') >= 0 {
		return "", false // more than three parts
	}
	charset := strings.TrimSpace(raw[:first])
	value := raw[second+1:]
	out, ok := toUTF8(percentDecode(value), charset)
	if !ok {
		return "", false
	}
	return norm.NFC.String(out), true
}

// decodeFilenameValue decodes the plain filename parameter like Chromium's
// DecodeFilenameValue: whitespace-separated words, each raw UTF-8, an RFC
// 2047 encoded-word or %-encoded UTF-8. Whitespace between two encoded-words
// is dropped; other whitespace characters become spaces.
func decodeFilenameValue(v string) (string, bool) {
	var b strings.Builder
	b.Grow(len(v))
	prevEncoded := true
	for i := 0; i < len(v); {
		if isFilenameSpace(v[i]) {
			if !prevEncoded {
				b.WriteByte(' ')
			}
			i++
			continue
		}
		j := i
		for j < len(v) && !isFilenameSpace(v[j]) {
			j++
		}
		word, encoded, ok := decodeWord(v[i:j])
		if !ok {
			return "", false
		}
		prevEncoded = encoded
		b.WriteString(word)
		i = j
	}
	return b.String(), true
}

func isFilenameSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// decodeWord decodes one word of a filename parameter. encoded reports an
// RFC 2047 encoded-word; ok is false when the word cannot be decoded.
func decodeWord(w string) (out string, encoded, ok bool) {
	if !isASCII(w) {
		if utf8.ValidString(w) {
			return w, false, true
		}
		return latin1ToUTF8(w), false, true
	}
	if out, matched, ok := decodeEncodedWord(w); matched {
		return out, true, ok
	}
	d := percentDecode(w)
	if !utf8.ValidString(d) {
		return "", false, false
	}
	return d, false, true
}

// decodeEncodedWord decodes "=?charset?B|Q?text?=" with the state machine
// of Chromium's DecodeWord: it splits w on '?' (skipping empty pieces).
// matched is false when w is not an encoded-word (it is then treated as
// plain text); ok is false when decoding fails (the parameter is ignored).
func decodeEncodedWord(w string) (out string, matched, ok bool) {
	state := 0
	charset := ""
	isB := false
	for pos := 0; pos < len(w); {
		end := strings.IndexByte(w[pos:], '?')
		if end < 0 {
			end = len(w)
		} else {
			end += pos
		}
		p := w[pos:end]
		pos = end + 1
		if p == "" {
			continue
		}
		switch state {
		case 0:
			if p != "=" {
				return "", false, false
			}
		case 1:
			charset = p
		case 2:
			if len(p) != 1 || strings.IndexByte("bBqQ", p[0]) < 0 {
				return "", false, false
			}
			isB = p[0] == 'b' || p[0] == 'B'
		case 3:
			if out, ok = decodeBQ(p, isB, charset); !ok {
				return "", true, false
			}
		case 4:
			if p != "=" {
				return "", true, false
			}
		default:
			return "", true, false
		}
		state++
	}
	if w[len(w)-1] != '=' {
		return "", true, false
	}
	return out, true, true
}

// decodeBQ decodes the text of an encoded-word and converts it to UTF-8.
func decodeBQ(text string, isB bool, charset string) (string, bool) {
	var raw []byte
	if isB {
		var err error
		if raw, err = base64.StdEncoding.DecodeString(text); err != nil {
			return "", false
		}
	} else {
		var good bool
		if raw, good = qpDecode(text); !good {
			return "", false
		}
	}
	if len(raw) == 0 {
		return "", true
	}
	return toUTF8(string(raw), charset)
}

// qpDecode decodes the RFC 2047 "Q" encoding.
func qpDecode(s string) ([]byte, bool) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_':
			out = append(out, ' ')
		case c == '=':
			if i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2]) {
				return nil, false
			}
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
		case c > 0x20 && c < 0x7f && c != '?':
			out = append(out, c)
		default:
			return nil, false
		}
	}
	return out, true
}

// toUTF8 converts s from the named charset to UTF-8. Invalid UTF-8 in a
// UTF-8 value and unknown charsets fail.
func toUTF8(s, charset string) (string, bool) {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8":
		return s, utf8.ValidString(s)
	case "iso-8859-1", "latin1", "iso_8859-1", "l1":
		return latin1ToUTF8(s), true
	case "us-ascii", "ascii":
		return s, isASCII(s)
	case "":
		return "", false
	}
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return "", false
	}
	out, err := enc.NewDecoder().String(s)
	if err != nil || !utf8.ValidString(out) {
		return "", false
	}
	return out, true
}

// percentDecode decodes every valid %XX escape (like Chromium's
// UnescapeBinaryURLComponent); invalid escapes are kept as written.
func percentDecode(s string) string {
	i := strings.IndexByte(s, '%')
	if i < 0 {
		return s
	}
	b := make([]byte, 0, len(s))
	b = append(b, s[:i]...)
	for ; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, c)
	}
	return string(b)
}

// latin1ToUTF8 decodes ISO-8859-1 bytes.
func latin1ToUTF8(s string) string {
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		b.WriteRune(rune(s[i]))
	}
	return b.String()
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}
