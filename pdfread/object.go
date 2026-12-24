package pdfread

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Object is a PDF object: nil (null), bool, int, float64, String, Name,
// Array, Dict, *Stream or Ref. Objects returned by the parser are never
// modified afterwards and may be shared between goroutines.
type Object any

// Name is a PDF name object (without the leading slash, #xx escapes
// decoded).
type Name string

// String is a PDF string object: raw bytes (already decrypted).
type String string

// Array is a PDF array.
type Array []Object

// Dict is a PDF dictionary.
type Dict map[Name]Object

// Ref is an indirect reference "Num Gen R".
type Ref struct{ Num, Gen int }

func (r Ref) String() string { return fmt.Sprintf("%d %d R", r.Num, r.Gen) }

// Stream is a stream object: its dictionary and its raw (still encoded,
// already located) data. Decode it with Document.Decode.
type Stream struct {
	Dict Dict
	raw  []byte // undecrypted, encoded bytes
	ref  Ref    // object the stream belongs to (decryption key); Num 0 for inline images
	// plain: raw is not encrypted (inline image data, xref streams,
	// object stream content already decrypted)
	plain bool
}

// Raw returns the stream's undecoded bytes (decrypted if the document
// is encrypted only by Document.Decode; Raw is the bytes as stored).
func (s *Stream) Raw() []byte { return s.raw }

// Ref returns the indirect reference of the stream object (zero for
// inline images).
func (s *Stream) Ref() Ref { return s.ref }

// NewInlineStream wraps inline image data (BI ... ID ... EI) as a
// stream so it can go through the same filter pipeline. The data is
// never decrypted.
func NewInlineStream(dict Dict, data []byte) *Stream {
	return &Stream{Dict: dict, raw: data, plain: true}
}

// NewStream returns a stream object holding data as is: unencoded
// unless dict names filters, never encrypted (generated content such
// as form field appearances; WriteUpdate encrypts it when it writes it
// into an encrypted file).
func NewStream(dict Dict, data []byte) *Stream {
	return &Stream{Dict: dict, raw: data, plain: true}
}

// keyword is an unrecognised bare token returned by the lexer (operators
// in content streams, "obj", "R", ...).
type keyword string

// Keyword is a content-stream operator token. Exported for the content
// parser (ContentParser).
type Keyword = keyword

// ---- typed accessors (no resolving; see Document for resolving ones) ----

// Num returns o as a float64 if it is a number.
func Num(o Object) (float64, bool) {
	switch v := o.(type) {
	case int:
		return float64(v), true
	case float64:
		return v, true
	}
	return 0, false
}

// Int returns o as an int if it is an integer (or an integral real).
func Int(o Object) (int, bool) {
	switch v := o.(type) {
	case int:
		return v, true
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<31 {
			return int(v), true
		}
	}
	return 0, false
}

// (d Dict) helpers operate on already-resolved values only.

// Name returns d[k] as a Name.
func (d Dict) Name(k Name) Name {
	n, _ := d[k].(Name)
	return n
}

// TextString decodes a PDF text string: UTF-16BE (or LE) with a BOM,
// UTF-8 with a BOM (PDF 2.0), else PDFDocEncoding. Control characters
// other than tab/newline are dropped; the result is capped at 64 KiB.
func TextString(s String) string {
	b := []byte(s)
	if len(b) > 1<<17 {
		b = b[:1<<17]
	}
	var out string
	switch {
	case len(b) >= 2 && b[0] == 0xfe && b[1] == 0xff:
		u := make([]uint16, 0, (len(b)-2)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		}
		out = string(utf16.Decode(stripLangEscapes(u)))
	case len(b) >= 2 && b[0] == 0xff && b[1] == 0xfe:
		u := make([]uint16, 0, (len(b)-2)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
		out = string(utf16.Decode(u))
	case len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf:
		out = strings.ToValidUTF8(string(b[3:]), "\uFFFD")
	default:
		var sb strings.Builder
		for _, c := range b {
			sb.WriteRune(pdfDocRune[c])
		}
		out = sb.String()
	}
	return cleanText(out)
}

// stripLangEscapes removes the U+001B language tag escapes of UTF-16
// text strings.
func stripLangEscapes(u []uint16) []uint16 {
	out := u[:0:0]
	for i := 0; i < len(u); i++ {
		if u[i] == 0x1b {
			j := i + 1
			for j < len(u) && u[j] != 0x1b {
				j++
			}
			i = j
			continue
		}
		out = append(out, u[i])
	}
	return out
}

func cleanText(s string) string {
	if len(s) > 1<<16 {
		s = s[:1<<16]
		for !utf8.ValidString(s) && len(s) > 0 {
			s = s[:len(s)-1]
		}
	}
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r == '\r' {
			return '\n'
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// pdfDocRune maps PDFDocEncoding bytes to runes (PDF 32000-1 Annex D).
var pdfDocRune = func() [256]rune {
	var t [256]rune
	for i := range t {
		t[i] = rune(i)
	}
	hi := [...]rune{
		0x18: 0x02d8, 0x19: 0x02c7, 0x1a: 0x02c6, 0x1b: 0x02d9, 0x1c: 0x02dd, 0x1d: 0x02db, 0x1e: 0x02da, 0x1f: 0x02dc,
	}
	for i, r := range hi {
		if r != 0 {
			t[i] = r
		}
	}
	x80 := []rune{0x2022, 0x2020, 0x2021, 0x2026, 0x2014, 0x2013, 0x0192, 0x2044, 0x2039, 0x203a, 0x2212, 0x2030,
		0x201e, 0x201c, 0x201d, 0x2018, 0x2019, 0x201a, 0x2122, 0xfb01, 0xfb02, 0x0141, 0x0152, 0x0160, 0x0178,
		0x017d, 0x0131, 0x0142, 0x0153, 0x0161, 0x017e, 0xfffd}
	for i, r := range x80 {
		t[0x80+i] = r
	}
	t[0xa0] = 0x20ac
	t[0xad] = 0xfffd
	return t
}()

// formatObject renders o for error messages and debugging (bounded).
func formatObject(o Object, depth int) string {
	if depth > 4 {
		return "…"
	}
	switch v := o.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case String:
		if len(v) > 40 {
			v = v[:40]
		}
		return strconv.Quote(string(v))
	case Name:
		return "/" + string(v)
	case Ref:
		return v.String()
	case Array:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, e := range v {
			if i > 8 {
				sb.WriteString(" …")
				break
			}
			if i > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(formatObject(e, depth+1))
		}
		sb.WriteByte(']')
		return sb.String()
	case Dict:
		var sb strings.Builder
		sb.WriteString("<<")
		n := 0
		for k, e := range v {
			if n > 8 {
				sb.WriteString(" …")
				break
			}
			n++
			sb.WriteString(" /" + string(k) + " " + formatObject(e, depth+1))
		}
		sb.WriteString(" >>")
		return sb.String()
	case *Stream:
		return formatObject(v.Dict, depth) + " stream"
	case keyword:
		return string(v)
	}
	return fmt.Sprintf("%T", o)
}

// Format renders an object for debugging (bounded depth and length).
func Format(o Object) string { return formatObject(o, 0) }
