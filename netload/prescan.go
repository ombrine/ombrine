package netload

import (
	"bytes"
	"strconv"
	"unicode/utf8"
)

// The <meta> charset scan. It follows what WebKit and Blink do (and what
// whatwg/html#6962 proposes, which WPT html/syntax/charset tests): the
// input is tokenized with HTML tokenizer rules, so a <meta> inside a
// comment, <title>, <script>, <style>, <textarea> and the like is not
// seen, and character references in attribute values are decoded. The
// first 1024 bytes are always scanned; after that, the scan continues
// while the parser would still be in the head (only head-ish tags seen)
// and stops at the first token that ends at or after byte 1024 outside
// the head. metaScanMax bounds the scan of a huge head.
const metaScanMax = 1 << 20

// PrescanMeta scans the start of an HTML document for a <meta> charset
// declaration (see above) and returns the canonical encoding name, or "".
func PrescanMeta(body []byte) string {
	if len(body) > metaScanMax {
		body = body[:metaScanMax]
	}
	s := metaScanner{b: body, inHead: true}
	return s.run()
}

type metaAttr struct{ name, value string }

type metaScanner struct {
	b      []byte
	pos    int
	inHead bool
	attrs  []metaAttr
	buf    []byte
}

// done reports whether the scan should stop after a token ending at s.pos.
func (s *metaScanner) done() bool {
	return !s.inHead && s.pos >= prescanLen
}

func (s *metaScanner) run() string {
	b := s.b
	for s.pos < len(b) {
		// Character data up to the next markup.
		i := s.nextMarkup(s.pos)
		if i < 0 {
			return ""
		}
		if i > s.pos {
			s.pos = i
			if s.done() {
				return ""
			}
		}
		switch {
		case hasPrefixFold(b[s.pos:], "<!--"):
			if !s.skipComment() {
				return ""
			}
		case b[s.pos+1] == '!' || b[s.pos+1] == '?':
			if !s.skipBogus(s.pos + 2) {
				return ""
			}
		case b[s.pos+1] == '/':
			if s.pos+2 >= len(b) {
				return ""
			}
			if isASCIIAlpha(b[s.pos+2]) {
				s.pos += 2
				name, ok := s.tag()
				if !ok {
					return ""
				}
				s.noteTag(name, true)
			} else if b[s.pos+2] == '>' {
				s.pos += 3
			} else if !s.skipBogus(s.pos + 2) {
				return ""
			}
		default: // '<' + ASCII letter
			s.pos++
			name, ok := s.tag()
			if !ok {
				return ""
			}
			if name == "meta" {
				if cs := metaCharset(s.attrs); cs != "" {
					return cs
				}
			}
			s.noteTag(name, false)
			if s.done() {
				return ""
			}
			if !s.skipText(name) {
				return ""
			}
			continue
		}
		if s.done() {
			return ""
		}
	}
	return ""
}

// nextMarkup returns the offset of the next '<' at or after i that starts
// a tag, end tag, comment, DOCTYPE or bogus comment, or -1.
func (s *metaScanner) nextMarkup(i int) int {
	b := s.b
	for {
		j := bytes.IndexByte(b[i:], '<')
		if j < 0 || i+j+1 >= len(b) {
			return -1
		}
		i += j
		switch c := b[i+1]; {
		case isASCIIAlpha(c), c == '!', c == '?', c == '/':
			return i
		}
		i++
	}
}

// noteTag tracks whether the parser would still be in the head (Blink's
// HTMLMetaCharsetParser rule).
func (s *metaScanner) noteTag(name string, end bool) {
	switch name {
	case "script", "noscript", "style", "link", "meta", "object", "title", "base":
		return
	case "html", "head":
		if !end {
			return
		}
	}
	s.inHead = false
}

// skipComment skips a comment starting at s.pos ("<!--").
func (s *metaScanner) skipComment() bool {
	b := s.b
	i := s.pos + 4
	if i < len(b) && b[i] == '>' { // <!-->
		s.pos = i + 1
		return true
	}
	if i+1 < len(b) && b[i] == '-' && b[i+1] == '>' { // <!--->
		s.pos = i + 2
		return true
	}
	for {
		j := bytes.Index(b[i:], []byte("--"))
		if j < 0 {
			return false
		}
		k := i + j + 2
		if k < len(b) && b[k] == '>' {
			s.pos = k + 1
			return true
		}
		if k+1 < len(b) && b[k] == '!' && b[k+1] == '>' {
			s.pos = k + 2
			return true
		}
		i = i + j + 1
	}
}

// skipBogus skips a bogus comment (or DOCTYPE) up to the next '>'.
func (s *metaScanner) skipBogus(from int) bool {
	if from > len(s.b) {
		return false
	}
	j := bytes.IndexByte(s.b[from:], '>')
	if j < 0 {
		return false
	}
	s.pos = from + j + 1
	return true
}

// skipText skips the content of elements whose text the tokenizer does not
// tokenize as markup (RAWTEXT, RCDATA, script data, PLAINTEXT).
func (s *metaScanner) skipText(name string) bool {
	switch name {
	case "script":
		return s.skipScript()
	case "style", "xmp", "iframe", "noembed", "noframes", "noscript", "title", "textarea":
	case "plaintext":
		return false
	default:
		return true
	}
	b := s.b
	i := s.pos
	for {
		j := bytes.Index(b[i:], []byte("</"))
		if j < 0 {
			return false
		}
		i += j
		e := i + 2 + len(name)
		if e < len(b) && hasPrefixFold(b[i+2:], name) && (isWS(b[e]) || b[e] == '/' || b[e] == '>') {
			s.pos = i
			return true
		}
		i += 2
	}
}

// skipScript skips <script> content following HTML5 script data, script data
// escaped (<!--) and script data double-escaped (<!-- <script ... </script>)
// states so an inner </script> inside a double-escaped block does not exit
// the script element prematurely.
func (s *metaScanner) skipScript() bool {
	b := s.b
	i := s.pos
	const (
		stNormal = iota
		stEscaped
		stDoubleEscaped
	)
	state := stNormal
	isScriptDelim := func(pos int) bool {
		return pos < len(b) && (isWS(b[pos]) || b[pos] == '/' || b[pos] == '>')
	}
	for i < len(b) {
		switch state {
		case stNormal:
			j := bytes.IndexByte(b[i:], '<')
			if j < 0 {
				return false
			}
			i += j
			if i+4 <= len(b) && b[i+1] == '!' && b[i+2] == '-' && b[i+3] == '-' {
				i += 4
				for i < len(b) && b[i] == '-' {
					i++
				}
				if i < len(b) && b[i] == '>' {
					// <!-->, <!--->, ... immediately exit back to script data
					// (HTML5 §13.2.5.17-22).
					i++
					continue
				}
				state = stEscaped
				continue
			}
			if i+8 < len(b) && b[i+1] == '/' && hasPrefixFold(b[i+2:], "script") && isScriptDelim(i+8) {
				s.pos = i
				return true
			}
			i++
		case stEscaped:
			if b[i] == '-' && i+2 < len(b) && b[i+1] == '-' && b[i+2] == '>' {
				state = stNormal
				i += 3
				continue
			}
			if b[i] == '<' {
				if i+8 < len(b) && b[i+1] == '/' && hasPrefixFold(b[i+2:], "script") && isScriptDelim(i+8) {
					s.pos = i
					return true
				}
				if i+7 < len(b) && hasPrefixFold(b[i+1:], "script") && isScriptDelim(i+7) {
					state = stDoubleEscaped
					i += 7
					continue
				}
			}
			i++
		case stDoubleEscaped:
			if b[i] == '-' && i+2 < len(b) && b[i+1] == '-' && b[i+2] == '>' {
				state = stNormal
				i += 3
				continue
			}
			if b[i] == '<' && i+8 < len(b) && b[i+1] == '/' && hasPrefixFold(b[i+2:], "script") && isScriptDelim(i+8) {
				state = stEscaped
				i += 8
				continue
			}
			i++
		}
	}
	return false
}

// tag reads a tag name and attributes starting at s.pos (just after "<" or
// "</"); it leaves s.pos after the closing '>' and the attributes in
// s.attrs. ok is false when the input ends inside the tag.
func (s *metaScanner) tag() (name string, ok bool) {
	b := s.b
	start := s.pos
	for s.pos < len(b) && !isWS(b[s.pos]) && b[s.pos] != '/' && b[s.pos] != '>' {
		s.pos++
	}
	if s.pos >= len(b) {
		return "", false
	}
	nb := s.buf[:0]
	for _, c := range b[start:s.pos] {
		nb = append(nb, lowerASCII(c))
	}
	name = string(nb)
	s.attrs = s.attrs[:0]
	for {
		// before attribute name
		for s.pos < len(b) && isWS(b[s.pos]) {
			s.pos++
		}
		if s.pos >= len(b) {
			return "", false
		}
		switch b[s.pos] {
		case '>':
			s.pos++
			return name, true
		case '/':
			s.pos++
			continue
		}
		// attribute name (a leading '=' is part of the name)
		nb = s.buf[:0]
		nb = append(nb, lowerASCII(b[s.pos]))
		s.pos++
		for s.pos < len(b) && !isWS(b[s.pos]) && b[s.pos] != '/' && b[s.pos] != '>' && b[s.pos] != '=' {
			nb = append(nb, lowerASCII(b[s.pos]))
			s.pos++
		}
		an := string(nb)
		// after attribute name
		for s.pos < len(b) && isWS(b[s.pos]) {
			s.pos++
		}
		if s.pos >= len(b) {
			return "", false
		}
		if b[s.pos] != '=' {
			s.addAttr(an, "")
			continue
		}
		s.pos++
		for s.pos < len(b) && isWS(b[s.pos]) {
			s.pos++
		}
		if s.pos >= len(b) {
			return "", false
		}
		var v []byte
		switch q := b[s.pos]; q {
		case '"', '\'':
			s.pos++
			j := bytes.IndexByte(b[s.pos:], q)
			if j < 0 {
				return "", false
			}
			v = decodeAttrRefs(b[s.pos : s.pos+j])
			s.pos += j + 1
		case '>':
			s.addAttr(an, "")
			s.pos++
			return name, true
		default:
			vs := s.pos
			for s.pos < len(b) && !isWS(b[s.pos]) && b[s.pos] != '>' {
				s.pos++
			}
			if s.pos >= len(b) {
				return "", false
			}
			v = decodeAttrRefs(b[vs:s.pos])
		}
		s.addAttr(an, string(v))
	}
}

// addAttr records an attribute; duplicates are dropped as the tokenizer
// does. The scan only cares about a few names, and their count is bounded.
func (s *metaScanner) addAttr(name, value string) {
	switch name {
	case "charset", "content", "http-equiv":
	default:
		return
	}
	for _, a := range s.attrs {
		if a.name == name {
			return
		}
	}
	s.attrs = append(s.attrs, metaAttr{name, value})
}

// decodeAttrRefs decodes numeric character references and the basic named
// ones (amp, lt, gt, quot, apos) in an attribute value.
func decodeAttrRefs(v []byte) []byte {
	if bytes.IndexByte(v, '&') < 0 {
		return v
	}
	out := make([]byte, 0, len(v))
	for i := 0; i < len(v); {
		if v[i] != '&' {
			out = append(out, v[i])
			i++
			continue
		}
		r, n := attrRef(v[i:])
		if n == 0 {
			out = append(out, '&')
			i++
			continue
		}
		out = utf8.AppendRune(out, r)
		i += n
	}
	return out
}

// attrRef parses a character reference at the start of v ("&...").
func attrRef(v []byte) (rune, int) {
	if len(v) > 2 && v[1] == '#' {
		i, base := 2, 10
		if v[i] == 'x' || v[i] == 'X' {
			i, base = 3, 16
		}
		j := i
		for j < len(v) && j-i < 8 && (v[j] >= '0' && v[j] <= '9' || base == 16 && (v[j]|0x20 >= 'a' && v[j]|0x20 <= 'f')) {
			j++
		}
		if j == i {
			return 0, 0
		}
		n, err := strconv.ParseUint(string(v[i:j]), base, 32)
		r := rune(n)
		if err != nil || r == 0 || r > utf8.MaxRune || r >= 0xD800 && r <= 0xDFFF {
			r = utf8.RuneError
		}
		if j < len(v) && v[j] == ';' {
			j++
		}
		return r, j
	}
	for _, e := range [...]struct {
		name string
		r    rune
	}{{"amp;", '&'}, {"lt;", '<'}, {"gt;", '>'}, {"quot;", '"'}, {"apos;", '\''}} {
		if bytes.HasPrefix(v[1:], []byte(e.name)) {
			return e.r, 1 + len(e.name)
		}
	}
	return 0, 0
}

// metaCharset implements the <meta> part of the prescan ("get an
// attribute" loop, need pragma) on a tag's attributes.
func metaCharset(attrs []metaAttr) string {
	gotPragma := false
	needPragma := 0 // 0 null, 1 true, 2 false
	charset := ""
	for _, a := range attrs {
		switch a.name {
		case "http-equiv":
			if equalFoldASCII(a.value, "content-type") {
				gotPragma = true
			}
		case "content":
			if charset == "" {
				if cs := encodingFromMetaContent(a.value); cs != "" {
					if _, n, ok := LookupEncoding(cs); ok {
						charset = n
						needPragma = 1
					}
				}
			}
		case "charset":
			if _, n, ok := LookupEncoding(a.value); ok {
				charset = n
			} else {
				charset = ""
			}
			needPragma = 2
		}
	}
	if needPragma == 0 || (needPragma == 1 && !gotPragma) || charset == "" {
		return ""
	}
	return metaFixup(charset)
}

// metaFixup applies the prescan's final substitutions.
func metaFixup(charset string) string {
	switch charset {
	case "UTF-16BE", "UTF-16LE":
		return "UTF-8"
	case "x-user-defined":
		return "windows-1252"
	}
	return charset
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

// xmlDeclEncoding implements HTML's "get an XML encoding": the encoding
// named by an XML declaration at the very start of an HTML document.
func xmlDeclEncoding(b []byte) string {
	if !bytes.HasPrefix(b, []byte("<?xml")) {
		return ""
	}
	if len(b) > metaScanMax {
		b = b[:metaScanMax]
	}
	end := bytes.IndexByte(b, '>')
	if end < 0 {
		return ""
	}
	d := b[:end]
	i := bytes.Index(d, []byte("encoding"))
	if i < 0 {
		return ""
	}
	i += len("encoding")
	for i < len(d) && d[i] <= 0x20 {
		i++
	}
	if i >= len(d) || d[i] != '=' {
		return ""
	}
	i++
	for i < len(d) && d[i] <= 0x20 {
		i++
	}
	if i >= len(d) || (d[i] != '"' && d[i] != '\'') {
		return ""
	}
	q := d[i]
	i++
	j := bytes.IndexByte(d[i:], q)
	if j < 0 {
		return ""
	}
	label := d[i : i+j]
	for _, c := range label {
		if c <= 0x20 {
			return ""
		}
	}
	_, n, ok := LookupEncoding(string(label))
	if !ok {
		return ""
	}
	return metaFixup(n)
}

// prescanEncoding is the whole prescan: UTF-16 XML declaration patterns,
// <meta>, then the XML declaration.
func prescanEncoding(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{'<', 0, '?', 0, 'x', 0}):
		return "UTF-16LE"
	case bytes.HasPrefix(b, []byte{0, '<', 0, '?', 0, 'x'}):
		return "UTF-16BE"
	}
	if n := PrescanMeta(b); n != "" {
		return n
	}
	return xmlDeclEncoding(b)
}

// DecodeHTMLForXHR decodes an HTML document fetched by XMLHttpRequest
// (responseType "document"): a BOM, else the (override or response)
// charset label, else the prescan, else UTF-8 — no UTF-8 detection and no
// locale fallback (XHR "document response"). It returns the text and the
// encoding name for document.characterSet.
func DecodeHTMLForXHR(body []byte, label string) (string, string) {
	name, _ := bomSniff(body)
	if name == "" && label != "" {
		if _, n, ok := LookupEncoding(label); ok {
			name = n
		}
	}
	if name == "" {
		name = prescanEncoding(body)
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
