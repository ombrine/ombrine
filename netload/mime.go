package netload

import (
	"bytes"
	"strings"
)

// MIMEType is a parsed MIME type (WHATWG mimesniff §4). Type and Subtype
// are ASCII-lowercase; parameter names are lowercase and unique; values
// keep their case.
type MIMEType struct {
	Type, Subtype string
	Params        []MIMEParam
}

// MIMEParam is one MIME type parameter.
type MIMEParam struct{ Name, Value string }

// maxMIMELen bounds MIME type strings we parse.
const maxMIMELen = 4096

func isHTTPWhitespace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isTokenByte(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenByte(s[i]) {
			return false
		}
	}
	return true
}

// isQuotedStringCP reports whether all bytes are HTTP quoted-string token
// code points (tab, 0x20-0x7E, 0x80-0xFF).
func isQuotedStringCP(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == '\t' || (c >= 0x20 && c != 0x7f)) {
			return false
		}
	}
	return true
}

func trimHTTPWhitespace(s string) string {
	i, j := 0, len(s)
	for i < j && isHTTPWhitespace(s[i]) {
		i++
	}
	for j > i && isHTTPWhitespace(s[j-1]) {
		j--
	}
	return s[i:j]
}

// ParseMIMEType parses a MIME type string per WHATWG mimesniff. ok is
// false on failure.
func ParseMIMEType(s string) (m MIMEType, ok bool) {
	if len(s) > maxMIMELen {
		// Parse the bounded prefix rather than failing: the essence comes
		// first, and treating an over-long value as "no type" would make
		// the body eligible for content sniffing (e.g. as text/html).
		s = s[:maxMIMELen]
	}
	s = trimHTTPWhitespace(s)
	slash := strings.IndexByte(s, '/')
	if slash < 0 {
		return m, false
	}
	typ := s[:slash]
	if !isToken(typ) {
		return m, false
	}
	rest := s[slash+1:]
	semi := strings.IndexByte(rest, ';')
	sub := rest
	if semi >= 0 {
		sub = rest[:semi]
		rest = rest[semi:]
	} else {
		rest = ""
	}
	sub = trimHTTPWhitespace(sub)
	if !isToken(sub) {
		return m, false
	}
	m.Type, m.Subtype = strings.ToLower(typ), strings.ToLower(sub)
	pos := 0
	for pos < len(rest) {
		pos++ // skip ';'
		for pos < len(rest) && isHTTPWhitespace(rest[pos]) {
			pos++
		}
		start := pos
		for pos < len(rest) && rest[pos] != ';' && rest[pos] != '=' {
			pos++
		}
		name := strings.ToLower(rest[start:pos])
		if pos < len(rest) && rest[pos] == ';' {
			continue
		}
		if pos >= len(rest) {
			break
		}
		pos++ // skip '='
		var value string
		if pos < len(rest) && rest[pos] == '"' {
			value, pos = collectQuoted(rest, pos)
			for pos < len(rest) && rest[pos] != ';' {
				pos++
			}
		} else {
			start := pos
			for pos < len(rest) && rest[pos] != ';' {
				pos++
			}
			value = strings.TrimRight(rest[start:pos], " \t\n\r")
			if value == "" {
				continue
			}
		}
		if isToken(name) && isQuotedStringCP(value) && !m.hasParam(name) {
			m.Params = append(m.Params, MIMEParam{name, value})
		}
	}
	return m, true
}

// collectQuoted collects an HTTP quoted string starting at s[pos]=='"'
// (extract-value mode) and returns the value and the new position.
func collectQuoted(s string, pos int) (string, int) {
	var b strings.Builder
	pos++
	for pos < len(s) {
		c := s[pos]
		if c == '"' {
			return b.String(), pos + 1
		}
		if c == '\\' {
			pos++
			if pos >= len(s) {
				b.WriteByte('\\')
				return b.String(), pos
			}
			b.WriteByte(s[pos])
			pos++
			continue
		}
		b.WriteByte(c)
		pos++
	}
	return b.String(), pos
}

func (m MIMEType) hasParam(name string) bool {
	for _, p := range m.Params {
		if p.Name == name {
			return true
		}
	}
	return false
}

// Param returns the value of a parameter ("" if absent).
func (m MIMEType) Param(name string) string {
	for _, p := range m.Params {
		if p.Name == name {
			return p.Value
		}
	}
	return ""
}

// Essence returns "type/subtype".
func (m MIMEType) Essence() string {
	if m.Type == "" {
		return ""
	}
	return m.Type + "/" + m.Subtype
}

// String serializes the MIME type.
func (m MIMEType) String() string {
	var b strings.Builder
	b.WriteString(m.Essence())
	for _, p := range m.Params {
		b.WriteByte(';')
		b.WriteString(p.Name)
		b.WriteByte('=')
		if isToken(p.Value) {
			b.WriteString(p.Value)
		} else {
			b.WriteByte('"')
			for i := 0; i < len(p.Value); i++ {
				if c := p.Value[i]; c == '"' || c == '\\' {
					b.WriteByte('\\')
				}
				b.WriteByte(p.Value[i])
			}
			b.WriteByte('"')
		}
	}
	return b.String()
}

// IsHTML reports whether the essence is text/html.
func (m MIMEType) IsHTML() bool { return m.Essence() == "text/html" }

// IsXML reports whether m is an XML MIME type.
func (m MIMEType) IsXML() bool {
	e := m.Essence()
	return strings.HasSuffix(m.Subtype, "+xml") || e == "text/xml" || e == "application/xml"
}

// IsJavaScript reports whether m is a JavaScript MIME type essence.
func (m MIMEType) IsJavaScript() bool {
	switch m.Essence() {
	case "application/ecmascript", "application/javascript", "application/x-ecmascript",
		"application/x-javascript", "text/ecmascript", "text/javascript", "text/javascript1.0",
		"text/javascript1.1", "text/javascript1.2", "text/javascript1.3", "text/javascript1.4",
		"text/javascript1.5", "text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// IsJSON reports whether m is a JSON MIME type.
func (m MIMEType) IsJSON() bool {
	e := m.Essence()
	return strings.HasSuffix(m.Subtype, "+json") || e == "application/json" || e == "text/json"
}

// splitHeaderValues splits a combined header value on commas outside
// quoted strings (Fetch "get, decode, and split").
func splitHeaderValues(s string) []string {
	var out []string
	start, inQ := 0, false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQ = !inQ
		case '\\':
			if inQ {
				i++
			}
		case ',':
			if !inQ {
				out = append(out, trimHTTPWhitespace(s[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, trimHTTPWhitespace(s[start:]))
}

// ExtractMIMEType implements Fetch's "extract a MIME type" over one or
// more Content-Type header values.
func ExtractMIMEType(values []string) (MIMEType, bool) {
	var charset, essence string
	var mt MIMEType
	found := false
	if len(values) > 64 {
		values = values[:64]
	}
	for _, v := range values {
		if len(v) > maxMIMELen {
			v = v[:maxMIMELen] // see ParseMIMEType
		}
		for _, part := range splitHeaderValues(v) {
			t, ok := ParseMIMEType(part)
			if !ok || t.Essence() == "*/*" {
				continue
			}
			mt, found = t, true
			if t.Essence() != essence {
				charset = t.Param("charset")
				essence = t.Essence()
			} else if !t.hasParam("charset") && charset != "" {
				mt.Params = append(mt.Params, MIMEParam{"charset", charset})
			}
		}
	}
	return mt, found
}

// --- sniffing (WHATWG mimesniff §7) ---

// sniffLen is the resource header length used for sniffing.
const sniffLen = 1445

func isWS(c byte) bool { return c == 0x09 || c == 0x0a || c == 0x0c || c == 0x0d || c == 0x20 }

func isBinaryDataByte(c byte) bool {
	return c <= 0x08 || c == 0x0b || (c >= 0x0e && c <= 0x1a) || (c >= 0x1c && c <= 0x1f)
}

type sniffPattern struct {
	pattern, mask []byte
	ignoreWS      bool
	mime          string
}

func (p *sniffPattern) match(b []byte) bool {
	i := 0
	if p.ignoreWS {
		for i < len(b) && isWS(b[i]) {
			i++
		}
	}
	if len(b)-i < len(p.pattern) {
		return false
	}
	for j := range p.pattern {
		m := byte(0xff)
		if p.mask != nil {
			m = p.mask[j]
		}
		if b[i+j]&m != p.pattern[j] {
			return false
		}
	}
	return true
}

// htmlSniffTags are matched case-insensitively after leading whitespace,
// followed by a tag-terminating byte (space or '>').
var htmlSniffTags = []string{"<!DOCTYPE HTML", "<HTML", "<HEAD", "<SCRIPT", "<IFRAME", "<H1",
	"<DIV", "<FONT", "<TABLE", "<A", "<STYLE", "<TITLE", "<B", "<BODY", "<BR", "<P", "<!--"}

func sniffHTML(b []byte) bool {
	i := 0
	for i < len(b) && isWS(b[i]) {
		i++
	}
	b = b[i:]
	for _, tag := range htmlSniffTags {
		if len(b) < len(tag)+1 {
			continue
		}
		if !bytes.EqualFold(b[:len(tag)], []byte(tag)) {
			continue
		}
		if c := b[len(tag)]; c == ' ' || c == '>' {
			return true
		}
	}
	return false
}

var scriptablePatterns = []sniffPattern{
	{pattern: []byte("<?xml"), ignoreWS: true, mime: "text/xml"},
	{pattern: []byte("%PDF-"), mime: "application/pdf"},
}

var imagePatterns = []sniffPattern{
	{pattern: []byte{0, 0, 1, 0}, mime: "image/x-icon"},
	{pattern: []byte{0, 0, 2, 0}, mime: "image/x-icon"},
	{pattern: []byte("BM"), mime: "image/bmp"},
	{pattern: []byte("GIF87a"), mime: "image/gif"},
	{pattern: []byte("GIF89a"), mime: "image/gif"},
	{pattern: []byte("RIFF\x00\x00\x00\x00WEBPVP"), mask: []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, mime: "image/webp"},
	{pattern: []byte("\x89PNG\r\n\x1a\n"), mime: "image/png"},
	{pattern: []byte{0xff, 0xd8, 0xff}, mime: "image/jpeg"},
}

var avPatterns = []sniffPattern{
	{pattern: []byte("FORM\x00\x00\x00\x00AIFF"), mask: []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, mime: "audio/aiff"},
	{pattern: []byte("ID3"), mime: "audio/mpeg"},
	{pattern: []byte("OggS\x00"), mime: "application/ogg"},
	{pattern: []byte("MThd\x00\x00\x00\x06"), mime: "audio/midi"},
	{pattern: []byte("RIFF\x00\x00\x00\x00AVI "), mask: []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, mime: "video/avi"},
	{pattern: []byte("RIFF\x00\x00\x00\x00WAVE"), mask: []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, mime: "audio/wave"},
}

var archivePatterns = []sniffPattern{
	{pattern: []byte{0x1f, 0x8b, 0x08}, mime: "application/x-gzip"},
	{pattern: []byte("PK\x03\x04"), mime: "application/zip"},
	{pattern: []byte("Rar!\x1a\x07\x00"), mime: "application/x-rar-compressed"},
}

var fontPatterns = []sniffPattern{
	{pattern: []byte("\x00\x01\x00\x00"), mime: "font/ttf"},
	{pattern: []byte("OTTO"), mime: "font/otf"},
	{pattern: []byte("ttcf"), mime: "font/collection"},
	{pattern: []byte("wOFF"), mime: "font/woff"},
	{pattern: []byte("wOF2"), mime: "font/woff2"},
}

func matchTable(t []sniffPattern, b []byte) string {
	for i := range t {
		if t[i].match(b) {
			return t[i].mime
		}
	}
	return ""
}

// sniffMP4 implements the mimesniff "matches the signature for MP4".
func sniffMP4(b []byte) bool {
	if len(b) < 12 {
		return false
	}
	boxSize := int(b[0])<<24 | int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if len(b) < boxSize || boxSize%4 != 0 || boxSize < 12 {
		return false
	}
	if string(b[4:8]) != "ftyp" {
		return false
	}
	if string(b[8:11]) == "mp4" {
		return true
	}
	for i := 16; i+3 <= boxSize; i += 4 {
		if string(b[i:i+3]) == "mp4" {
			return true
		}
	}
	return false
}

// sniffWebM checks for the EBML header with DocType "webm".
func sniffWebM(b []byte) bool {
	if len(b) < 4 || !bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return false
	}
	for i := 4; i+2 < len(b) && i < 38; i++ {
		if b[i] == 0x42 && b[i+1] == 0x82 {
			rest := b[i+2:]
			// Skip the vint size byte(s).
			if len(rest) < 1 {
				return false
			}
			n := 1
			for n <= 8 && rest[0]&(0x80>>(n-1)) == 0 {
				n++
			}
			if n > 8 || len(rest) < n+4 {
				return false
			}
			return string(rest[n:n+4]) == "webm"
		}
	}
	return false
}

var (
	mp3Rates       = [16]int{0, 32000, 40000, 48000, 56000, 64000, 80000, 96000, 112000, 128000, 160000, 192000, 224000, 256000, 320000, 0}
	mp25Rates      = [16]int{0, 8000, 16000, 24000, 32000, 40000, 48000, 56000, 64000, 80000, 96000, 112000, 128000, 144000, 160000, 0}
	mp3SampleRates = [4]int{44100, 48000, 32000, 0}
)

// matchMP3Header implements WHATWG mimesniff §6.2.1 "match an mp3 header".
func matchMP3Header(b []byte, s int) bool {
	if len(b)-s < 4 {
		return false
	}
	if b[s] != 0xff || b[s+1]&0xe0 != 0xe0 {
		return false
	}
	layer := (b[s+1] & 0x06) >> 1
	if layer == 0 {
		return false
	}
	if (b[s+2]&0xf0)>>4 == 15 {
		return false
	}
	if (b[s+2]&0x0c)>>2 == 3 {
		return false
	}
	return (4-layer)&3 == 3
}

// sniffMP3 implements WHATWG mimesniff §6.2.1 "matches the signature for
// MP3 without ID3".
func sniffMP3(b []byte) bool {
	if !matchMP3Header(b, 0) {
		return false
	}
	version := (b[1] & 0x18) >> 3
	bitrateIdx := (b[2] & 0xf0) >> 4
	var bitrate int
	if version&0x01 == 0 {
		bitrate = mp25Rates[bitrateIdx]
	} else {
		bitrate = mp3Rates[bitrateIdx]
	}
	freq := mp3SampleRates[(b[2]&0x0c)>>2]
	pad := int((b[2] & 0x02) >> 1)
	scale := 144
	if version == 1 {
		scale = 72
	}
	skip := (bitrate*scale)/freq + pad
	if skip < 4 || skip > len(b) {
		return false
	}
	return matchMP3Header(b, skip)
}

func sniffAV(b []byte) string {
	if m := matchTable(avPatterns, b); m != "" {
		return m
	}
	if sniffMP4(b) {
		return "video/mp4"
	}
	if sniffWebM(b) {
		return "video/webm"
	}
	if sniffMP3(b) {
		return "audio/mpeg"
	}
	return ""
}

func sniffBOM(b []byte) bool {
	return len(b) >= 2 && (b[0] == 0xfe && b[1] == 0xff || b[0] == 0xff && b[1] == 0xfe) ||
		len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf
}

func sniffUnknown(b []byte, sniffScriptable bool) string {
	if sniffScriptable {
		if sniffHTML(b) {
			return "text/html"
		}
		if m := matchTable(scriptablePatterns, b); m != "" {
			return m
		}
	}
	if bytes.HasPrefix(b, []byte("%!PS-Adobe-")) {
		return "application/postscript"
	}
	if sniffBOM(b) {
		return "text/plain"
	}
	if m := matchTable(imagePatterns, b); m != "" {
		return m
	}
	if m := sniffAV(b); m != "" {
		return m
	}
	if m := matchTable(archivePatterns, b); m != "" {
		return m
	}
	for _, c := range b {
		if isBinaryDataByte(c) {
			return "application/octet-stream"
		}
	}
	return "text/plain"
}

func sniffTextOrBinary(b []byte) string {
	if sniffBOM(b) {
		return "text/plain"
	}
	for _, c := range b {
		if isBinaryDataByte(c) {
			return sniffUnknown(b, false)
		}
	}
	return "text/plain"
}

// SniffMIME implements the WHATWG MIME type sniffing algorithm. header is
// the raw Content-Type header value ("" if absent); noSniff reflects
// X-Content-Type-Options: nosniff. Only the first 1445 bytes of data are
// examined. It returns the computed MIME type (essence plus the supplied
// parameters when the supplied type is kept).
func SniffMIME(header string, noSniff bool, data []byte) string {
	if header == "" {
		return SniffMIMEValues(nil, noSniff, data)
	}
	return SniffMIMEValues([]string{header}, noSniff, data)
}

// SniffMIMEValues implements the WHATWG MIME type sniffing algorithm over one
// or more raw Content-Type header values (e.g. h.Values("Content-Type")) so
// each header is bounded independently without truncating trailing headers.
func SniffMIMEValues(headers []string, noSniff bool, data []byte) string {
	if len(data) > sniffLen {
		data = data[:sniffLen]
	}
	supplied, ok := ExtractMIMEType(headers)
	if !ok {
		return sniffUnknown(data, !noSniff)
	}
	switch supplied.Essence() {
	case "unknown/unknown", "application/unknown", "*/*":
		return sniffUnknown(data, !noSniff)
	}
	if noSniff {
		return supplied.String()
	}
	if len(headers) == 1 {
		switch headers[0] {
		case "text/plain", "text/plain; charset=ISO-8859-1", "text/plain; charset=iso-8859-1", "text/plain; charset=UTF-8":
			// Apache bug compatibility: servers that label everything text/plain.
			if t := sniffTextOrBinary(data); t != "text/plain" {
				return t
			}
			return supplied.String()
		}
	}
	if supplied.IsXML() || supplied.IsHTML() {
		return supplied.String()
	}
	if supplied.Type == "image" {
		if m := matchTable(imagePatterns, data); m != "" {
			return m
		}
	}
	if supplied.Type == "audio" || supplied.Type == "video" {
		if m := sniffAV(data); m != "" {
			return m
		}
	}
	return supplied.String()
}

// SniffImage returns the image MIME type matching data's signature, or "".
func SniffImage(data []byte) string {
	if len(data) > sniffLen {
		data = data[:sniffLen]
	}
	return matchTable(imagePatterns, data)
}

// SniffFont returns the font MIME type matching data's signature, or "".
func SniffFont(data []byte) string {
	return matchTable(fontPatterns, data)
}
