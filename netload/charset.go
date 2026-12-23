package netload

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
)

// Confidence of an encoding decision (HTML parsing "tentative"/"certain").
type Confidence int

const (
	Tentative Confidence = iota
	Certain
	Irrelevant
)

// ErrUnknownEncoding is returned for labels that are not WHATWG encoding
// labels.
var ErrUnknownEncoding = errors.New("netload: unknown character encoding label")

const (
	prescanLen    = 1024     // WHATWG meta prescan window
	utf8DetectLen = 64 << 10 // bounded UTF-8 autodetection window
)

// LookupEncoding returns the encoding for a WHATWG label (see
// EncodingForLabel: the exact label table, ASCII whitespace trimmed, ASCII
// case-insensitive) and its canonical name (e.g. "windows-1252", "UTF-8",
// "Shift_JIS", "replacement"). The x/text encoding is informational only:
// decode with DecodeBytes or NewDecoder, which follow the standard.
func LookupEncoding(label string) (encoding.Encoding, string, bool) {
	name, ok := EncodingForLabel(label)
	if !ok {
		return nil, "", false
	}
	enc, err := htmlindex.Get(name)
	if err != nil {
		enc = nil
	}
	return enc, name, true
}

// canonicalName maps htmlindex names (lowercase) to the WHATWG Encoding
// Standard's canonical names.
func canonicalName(n string) string {
	switch n {
	case "utf-8":
		return "UTF-8"
	case "utf-16be":
		return "UTF-16BE"
	case "utf-16le":
		return "UTF-16LE"
	case "shift_jis":
		return "Shift_JIS"
	case "big5":
		return "Big5"
	case "gbk":
		return "GBK"
	case "euc-jp":
		return "EUC-JP"
	case "euc-kr":
		return "EUC-KR"
	case "iso-2022-jp":
		return "ISO-2022-JP"
	case "koi8-r":
		return "KOI8-R"
	case "koi8-u":
		return "KOI8-U"
	case "ibm866":
		return "IBM866"
	}
	if strings.HasPrefix(n, "iso-8859-") {
		return "ISO-8859-" + n[len("iso-8859-"):]
	}
	return n
}

func isUTF16Name(n string) bool { return n == "UTF-16BE" || n == "UTF-16LE" }

// bomSniff returns the encoding indicated by a byte order mark and the
// BOM length.
func bomSniff(b []byte) (name string, n int) {
	switch {
	case len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf:
		return "UTF-8", 3
	case len(b) >= 2 && b[0] == 0xfe && b[1] == 0xff:
		return "UTF-16BE", 2
	case len(b) >= 2 && b[0] == 0xff && b[1] == 0xfe:
		return "UTF-16LE", 2
	}
	return "", 0
}

// CharsetFromContentType returns the charset parameter of a Content-Type
// value ("" if none).
func CharsetFromContentType(ct string) string {
	if ct == "" {
		return ""
	}
	m, ok := ExtractMIMEType([]string{ct})
	if !ok {
		return ""
	}
	return m.Param("charset")
}

// SniffHTMLEncoding implements the WHATWG encoding sniffing algorithm for
// HTML documents: BOM, transport-layer charset, <meta> prescan of the
// first 1024 bytes, bounded UTF-8 detection, then windows-1252. It
// returns the canonical encoding name and confidence.
func SniffHTMLEncoding(body []byte, contentType string) (name string, conf Confidence) {
	return sniffHTMLEnc(body, contentType, "", true)
}

// SniffHTMLEncodingParent is SniffHTMLEncoding for a document in a frame:
// parentEncoding is the encoding of the parent document when it is same
// origin with the frame's document ("" otherwise, or for top-level
// documents). It is used after the prescan and before UTF-8 detection,
// unless it is UTF-16. UTF-8 is never detected from the content (as in
// browsers for web documents: pages must not come to rely on it); use
// SniffHTMLEncoding for local files.
func SniffHTMLEncodingParent(body []byte, contentType, parentEncoding string) (name string, conf Confidence) {
	return sniffHTMLEnc(body, contentType, parentEncoding, false)
}

func sniffHTMLEnc(body []byte, contentType, parentEncoding string, detectUTF8 bool) (name string, conf Confidence) {
	if n, _ := bomSniff(body); n != "" {
		return n, Certain
	}
	if cs := CharsetFromContentType(contentType); cs != "" {
		if _, n, ok := LookupEncoding(cs); ok {
			return n, Certain
		}
	}
	if n := prescanEncoding(body); n != "" {
		return n, Tentative
	}
	if parentEncoding != "" {
		if _, n, ok := LookupEncoding(parentEncoding); ok && !isUTF16Name(n) && n != "replacement" {
			return n, Tentative
		}
	}
	if detectUTF8 && looksUTF8(body) {
		return "UTF-8", Tentative
	}
	return "windows-1252", Tentative
}

// looksUTF8 reports whether the first utf8DetectLen bytes contain
// non-ASCII and are valid UTF-8 (a truncated trailing sequence is OK).
func looksUTF8(b []byte) bool {
	if len(b) > utf8DetectLen {
		b = b[:utf8DetectLen]
		// Drop a sequence cut off by the window.
		for i := 0; i < utf8.UTFMax && len(b) > 0; i++ {
			if utf8.RuneStart(b[len(b)-1]) {
				b = b[:len(b)-1]
				break
			}
			b = b[:len(b)-1]
		}
	}
	nonASCII := false
	for _, c := range b {
		if c >= 0x80 {
			nonASCII = true
			break
		}
	}
	return nonASCII && utf8.Valid(b)
}

// DecodeHTML decodes an HTML document body to UTF-8 using the WHATWG
// encoding sniffing algorithm. contentType is the Content-Type header
// value (may be "").
func DecodeHTML(body []byte, contentType string) (string, error) {
	s, _, err := DecodeHTMLWithName(body, contentType)
	return s, err
}

// DecodeHTMLWithName is DecodeHTML that also returns the encoding name
// used (for document.characterSet).
func DecodeHTMLWithName(body []byte, contentType string) (string, string, error) {
	name, _ := SniffHTMLEncoding(body, contentType)
	s, err := decodeWith(body, name)
	return s, name, err
}

// DecodeHTMLParent decodes a navigated-to HTML document: parentEncoding
// is the encoding of its same-origin parent document ("" for top-level
// documents; see SniffHTMLEncodingParent), and detectUTF8 allows UTF-8
// detection from the content (browsers do it for file: URLs only).
func DecodeHTMLParent(body []byte, contentType, parentEncoding string, detectUTF8 bool) (string, string, error) {
	name, _ := sniffHTMLEnc(body, contentType, parentEncoding, detectUTF8)
	s, err := decodeWith(body, name)
	return s, name, err
}

// DecodeText decodes body using the encoding for a WHATWG label; a BOM
// overrides the label (the Encoding Standard "decode" algorithm). An
// empty label means UTF-8. Unknown labels return ErrUnknownEncoding.
func DecodeText(body []byte, label string) (string, error) {
	if n, _ := bomSniff(body); n != "" {
		return decodeWith(body, n)
	}
	if label == "" {
		return decodeWith(body, "UTF-8")
	}
	_, name, ok := LookupEncoding(label)
	if !ok {
		return "", ErrUnknownEncoding
	}
	return decodeWith(body, name)
}

// DecodeTextWithName is DecodeText that also returns the encoding used
// (for document.characterSet of text documents); an unknown label means
// UTF-8.
func DecodeTextWithName(body []byte, label string) (string, string) {
	name, _ := bomSniff(body)
	if name == "" && label != "" {
		if _, n, ok := LookupEncoding(label); ok {
			name = n
		}
	}
	if name == "" {
		name = "UTF-8"
	}
	s, err := decodeWith(body, name)
	if err != nil {
		return DecodeUTF8(body), "UTF-8"
	}
	return s, name
}

// decodeWith decodes with a canonical encoding name, stripping a BOM that
// matches it.
func decodeWith(body []byte, name string) (string, error) {
	if bn, n := bomSniff(body); bn != "" && bn == name {
		body = body[n:]
	}
	switch name {
	case "UTF-8":
		return DecodeUTF8(body), nil
	case "replacement":
		// the replacement encoding: any input is one U+FFFD
		if len(body) == 0 {
			return "", nil
		}
		return "\uFFFD", nil
	}
	out, ok := DecodeBytes(body, name)
	if !ok {
		return "", ErrUnknownEncoding
	}
	return out, nil
}

// DecodeUTF8 converts bytes to a valid UTF-8 string, replacing each
// maximal invalid subpart with U+FFFD (WHATWG UTF-8 decode, no BOM
// handling).
func DecodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) + 16)
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			sb.WriteByte(c)
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.Write(b[i : i+size])
			i += size
			continue
		}
		// Invalid: consume the maximal subpart of a valid sequence.
		n := 1
		var need int
		lo, hi := byte(0x80), byte(0xbf)
		switch {
		case c >= 0xc2 && c <= 0xdf:
			need = 1
		case c >= 0xe0 && c <= 0xef:
			need = 2
			if c == 0xe0 {
				lo = 0xa0
			} else if c == 0xed {
				hi = 0x9f
			}
		case c >= 0xf0 && c <= 0xf4:
			need = 3
			if c == 0xf0 {
				lo = 0x90
			} else if c == 0xf4 {
				hi = 0x8f
			}
		}
		for k := 0; k < need && i+n < len(b); k++ {
			cc := b[i+n]
			if cc < lo || cc > hi {
				break
			}
			lo, hi = 0x80, 0xbf
			n++
		}
		sb.WriteString("\uFFFD")
		i += n
	}
	return sb.String()
}

// --- <meta> prescan (HTML §13.2.3.2) ---

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 0x20
	}
	return c
}

func hasPrefixFold(b []byte, p string) bool {
	if len(b) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if lowerASCII(b[i]) != p[i] {
			return false
		}
	}
	return true
}

func isASCIIAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// encodingFromMetaContent implements "extract a character encoding from a
// meta element" on a content attribute value.
func encodingFromMetaContent(s string) string {
	b := []byte(s)
	pos := 0
	for {
		i := indexFold(b[pos:], "charset")
		if i < 0 {
			return ""
		}
		pos += i + len("charset")
		for pos < len(b) && isWS(b[pos]) {
			pos++
		}
		if pos >= len(b) || b[pos] != '=' {
			continue
		}
		pos++
		for pos < len(b) && isWS(b[pos]) {
			pos++
		}
		if pos >= len(b) {
			return ""
		}
		if q := b[pos]; q == '"' || q == '\'' {
			end := bytes.IndexByte(b[pos+1:], q)
			if end < 0 {
				return ""
			}
			return string(b[pos+1 : pos+1+end])
		}
		start := pos
		for pos < len(b) && !isWS(b[pos]) && b[pos] != ';' {
			pos++
		}
		return string(b[start:pos])
	}
}

func indexFold(b []byte, p string) int {
	for i := 0; i+len(p) <= len(b); i++ {
		if hasPrefixFold(b[i:], p) {
			return i
		}
	}
	return -1
}

// --- CSS (css-syntax §3.2 "determine the fallback encoding") ---

// CSSEncoding determines a stylesheet's encoding: BOM, protocol charset,
// @charset rule, environment (referring document) encoding, else UTF-8.
func CSSEncoding(body []byte, protocolCharset, envEncoding string) string {
	if n, _ := bomSniff(body); n != "" {
		return n
	}
	if protocolCharset != "" {
		if _, n, ok := LookupEncoding(protocolCharset); ok {
			return n
		}
	}
	if n := cssCharsetRule(body); n != "" {
		return n
	}
	if envEncoding != "" {
		if _, n, ok := LookupEncoding(envEncoding); ok {
			return n
		}
	}
	return "UTF-8"
}

// cssCharsetRule reads `@charset "label";` at the very start (first 1024
// bytes).
func cssCharsetRule(b []byte) string {
	const prefix = `@charset "`
	if !bytes.HasPrefix(b, []byte(prefix)) {
		return ""
	}
	rest := b[len(prefix):]
	if len(rest) > prescanLen {
		rest = rest[:prescanLen]
	}
	end := bytes.Index(rest, []byte(`";`))
	if end < 0 {
		return ""
	}
	_, n, ok := LookupEncoding(string(rest[:end]))
	if !ok {
		return ""
	}
	if isUTF16Name(n) {
		return "UTF-8"
	}
	return n
}

// DecodeCSS decodes a stylesheet per CSSEncoding.
func DecodeCSS(body []byte, protocolCharset, envEncoding string) (string, error) {
	return decodeWith(body, CSSEncoding(body, protocolCharset, envEncoding))
}
