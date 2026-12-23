package xml

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
)

// input is the decoded, normalized document text.
type input struct {
	src     string // UTF-8, line ends normalized, truncated at the first bad character
	bad     int    // offset of the first invalid character / byte, or -1
	badMsg  string
	charset string
}

// decodeInput detects the encoding of b, converts it to UTF-8, normalizes
// line ends and validates the Char production. transport is the
// Content-Type charset label ("" if none): a BOM wins over it, and it wins
// over UTF-16 sniffing and the XML declaration.
func decodeInput(b []byte, lim Limits, transport string) (input, error) {
	var text string
	charset := "UTF-8"
	var bad = -1
	var badMsg string
	tenc, tname := lookupLabel(transport)
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		text = string(b[3:])
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		text, bad, badMsg = decodeUTF16(b[2:], true)
		charset = "UTF-16BE"
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}):
		if bytes.HasPrefix(b, []byte{0xFF, 0xFE, 0, 0}) {
			return input{}, &SyntaxError{Line: 1, Col: 1, Msg: "unsupported encoding UTF-32"}
		}
		text, bad, badMsg = decodeUTF16(b[2:], false)
		charset = "UTF-16LE"
	case tenc != nil && (tname == "utf-16le" || tname == "utf-16be"):
		text, bad, badMsg = decodeUTF16(b, tname == "utf-16be")
		charset = canonicalName(tname)
	case tenc != nil && tname == "replacement":
		return input{}, &SyntaxError{Line: 1, Col: 1, Msg: fmt.Sprintf("unsupported encoding %q", transport)}
	case tenc != nil && tname == "utf-8":
		text = string(b)
	case tenc != nil:
		out, err := tenc.NewDecoder().Bytes(b)
		if err != nil {
			return input{}, &SyntaxError{Line: 1, Col: 1, Msg: fmt.Sprintf("cannot decode %s input: %v", tname, err)}
		}
		if len(out) > 4*lim.MaxInputSize {
			return input{}, &SyntaxError{Line: 1, Col: 1, Msg: "decoded input too large"}
		}
		text = string(out)
		charset = canonicalName(tname)
	case bytes.HasPrefix(b, []byte{0, 0, 0, '<'}), bytes.HasPrefix(b, []byte{'<', 0, 0, 0}),
		bytes.HasPrefix(b, []byte{0, 0, 0xFE, 0xFF}):
		return input{}, &SyntaxError{Line: 1, Col: 1, Msg: "unsupported encoding UTF-32"}
	case bytes.HasPrefix(b, []byte{'<', 0, '?', 0}):
		text, bad, badMsg = decodeUTF16(b, false)
		charset = "UTF-16LE"
	case bytes.HasPrefix(b, []byte{0, '<', 0, '?'}):
		text, bad, badMsg = decodeUTF16(b, true)
		charset = "UTF-16BE"
	default:
		name, off := sniffDeclEncoding(b)
		if name == "" {
			text = string(b)
			break
		}
		enc, err := htmlindex.Get(name)
		if err != nil {
			return input{}, newSyntaxError(string(b[:off]), off, fmt.Sprintf("unsupported encoding %q", name))
		}
		canon, _ := htmlindex.Name(enc)
		switch canon {
		case "utf-8":
			text = string(b)
		case "utf-16le", "utf-16be", "replacement":
			return input{}, newSyntaxError(string(b[:off]), off, fmt.Sprintf("encoding declaration %q does not match the document's encoding", name))
		default:
			out, err := enc.NewDecoder().Bytes(b)
			if err != nil {
				return input{}, newSyntaxError(string(b[:off]), off, fmt.Sprintf("cannot decode %s input: %v", canon, err))
			}
			if len(out) > 4*lim.MaxInputSize {
				return input{}, &SyntaxError{Line: 1, Col: 1, Msg: "decoded input too large"}
			}
			text = string(out)
			charset = canonicalName(canon)
		}
	}
	src, nbad, nmsg := normalize(text)
	if bad >= 0 && nbad < 0 {
		// Bad UTF-16 sequence: the decoded text stops there.
		nbad, nmsg = len(src), badMsg
	}
	return input{src: src, bad: nbad, badMsg: nmsg, charset: charset}, nil
}

// lookupLabel resolves a WHATWG encoding label (ASCII whitespace trimmed,
// case-insensitive) to an x/text encoding and its htmlindex name.
func lookupLabel(label string) (encoding.Encoding, string) {
	label = strings.Trim(label, "\t\n\f\r ")
	if label == "" || len(label) > 64 || strings.ContainsAny(label, "\v\x00") {
		return nil, ""
	}
	enc, err := htmlindex.Get(label)
	if err != nil || enc == nil {
		return nil, ""
	}
	name, err := htmlindex.Name(enc)
	if err != nil {
		return nil, ""
	}
	return enc, name
}

// canonicalName maps an htmlindex name (lower case) to the Encoding
// Standard's canonical name, as document.characterSet reports it.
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

// decodeText prepares already-decoded text: a leading U+FEFF is dropped,
// line ends are normalized and characters validated.
func decodeText(b []byte) input {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	src, bad, msg := normalize(string(b))
	return input{src: src, bad: bad, badMsg: msg, charset: "UTF-8"}
}

// decodeUTF16 converts UTF-16 to UTF-8, stopping at the first unpaired
// surrogate or odd trailing byte.
func decodeUTF16(b []byte, be bool) (string, int, string) {
	var sb strings.Builder
	sb.Grow(len(b))
	unit := func(i int) uint16 {
		if be {
			return uint16(b[i])<<8 | uint16(b[i+1])
		}
		return uint16(b[i+1])<<8 | uint16(b[i])
	}
	i := 0
	for ; i+1 < len(b); i += 2 {
		u := unit(i)
		switch {
		case u < 0xD800 || u > 0xDFFF:
			sb.WriteRune(rune(u))
		case u <= 0xDBFF && i+3 < len(b):
			u2 := unit(i + 2)
			r := utf16.DecodeRune(rune(u), rune(u2))
			if r == utf8.RuneError {
				return sb.String(), sb.Len(), "invalid UTF-16: unpaired surrogate"
			}
			sb.WriteRune(r)
			i += 2
		default:
			return sb.String(), sb.Len(), "invalid UTF-16: unpaired surrogate"
		}
	}
	if i < len(b) {
		return sb.String(), sb.Len(), "invalid UTF-16: odd number of bytes"
	}
	return sb.String(), -1, ""
}

// sniffDeclEncoding returns the encoding= value of an XML declaration at the
// start of b (an ASCII-compatible encoding) and its byte offset.
func sniffDeclEncoding(b []byte) (string, int) {
	if len(b) < 6 || !bytes.HasPrefix(b, []byte("<?xml")) || !isSpace(b[5]) {
		return "", 0
	}
	if len(b) > 1024 {
		b = b[:1024]
	}
	end := bytes.Index(b, []byte("?>"))
	if end < 0 {
		return "", 0
	}
	d := b[:end]
	i := bytes.Index(d, []byte("encoding"))
	if i < 0 {
		return "", 0
	}
	i += len("encoding")
	for i < len(d) && isSpace(d[i]) {
		i++
	}
	if i >= len(d) || d[i] != '=' {
		return "", 0
	}
	i++
	for i < len(d) && isSpace(d[i]) {
		i++
	}
	if i >= len(d) || (d[i] != '"' && d[i] != '\'') {
		return "", 0
	}
	q := d[i]
	i++
	j := bytes.IndexByte(d[i:], q)
	if j < 0 {
		return "", 0
	}
	return string(d[i : i+j]), i
}

// normalize converts \r\n and lone \r to \n and checks that every character
// matches the Char production. It returns the text up to the first invalid
// character (bad = its offset in the result) or the whole text (bad = -1).
func normalize(t string) (string, int, string) {
	var buf []byte
	last := 0
	finish := func(i int) string {
		if buf == nil {
			return t[:i]
		}
		buf = append(buf, t[last:i]...)
		return string(buf)
	}
	for i := 0; i < len(t); {
		c := t[i]
		if c < 0x80 {
			if c >= 0x20 || c == '\n' || c == '\t' {
				i++
				continue
			}
			if c == '\r' {
				if buf == nil {
					buf = make([]byte, 0, len(t))
				}
				buf = append(buf, t[last:i]...)
				buf = append(buf, '\n')
				i++
				if i < len(t) && t[i] == '\n' {
					i++
				}
				last = i
				continue
			}
			s := finish(i)
			return s, len(s), fmt.Sprintf("illegal character U+%04X", c)
		}
		r, sz := utf8.DecodeRuneInString(t[i:])
		if r == utf8.RuneError && sz == 1 {
			s := finish(i)
			return s, len(s), "invalid UTF-8"
		}
		if !isXMLChar(r) {
			s := finish(i)
			return s, len(s), fmt.Sprintf("illegal character U+%04X", r)
		}
		i += sz
	}
	return finish(len(t)), -1, ""
}
