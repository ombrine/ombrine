// Package ipp is a small Internet Printing Protocol client (IPP/1.1, RFC
// 8010 encoding and RFC 8011 semantics) for printing to the local CUPS
// server on Linux: listing printers, submitting PDF jobs, querying job
// state. Everything is pure Go: the binary message format is encoded and
// decoded here, and the transport is HTTP over the CUPS unix socket (or
// TCP port 631).
//
// Responses come from a local daemon but are still treated as untrusted:
// the decoder bounds attribute counts, value lengths, collection nesting
// and the total size, and never panics.
package ipp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Tag is a delimiter tag (attribute group, < 0x10) or a value tag.
type Tag byte

// Delimiter tags (RFC 8010 §3.5.1).
const (
	TagOperationGroup   Tag = 0x01
	TagJobGroup         Tag = 0x02
	TagEnd              Tag = 0x03
	TagPrinterGroup     Tag = 0x04
	TagUnsupportedGroup Tag = 0x05
	TagSubscriptionGrp  Tag = 0x06
	TagEventNotifGroup  Tag = 0x07
	TagResourceGroup    Tag = 0x08
	TagDocumentGroup    Tag = 0x09
	TagSystemGroup      Tag = 0x0A
)

// Value tags (RFC 8010 §3.5.2).
const (
	TagUnsupportedValue Tag = 0x10
	TagUnknown          Tag = 0x12
	TagNoValue          Tag = 0x13
	TagInteger          Tag = 0x21
	TagBoolean          Tag = 0x22
	TagEnum             Tag = 0x23
	TagOctetString      Tag = 0x30
	TagDateTime         Tag = 0x31
	TagResolution       Tag = 0x32
	TagRange            Tag = 0x33
	TagBeginCollection  Tag = 0x34
	TagTextLang         Tag = 0x35
	TagNameLang         Tag = 0x36
	TagEndCollection    Tag = 0x37
	TagText             Tag = 0x41
	TagName             Tag = 0x42
	TagKeyword          Tag = 0x44
	TagURI              Tag = 0x45
	TagURIScheme        Tag = 0x46
	TagCharset          Tag = 0x47
	TagLanguage         Tag = 0x48
	TagMimeType         Tag = 0x49
	TagMemberName       Tag = 0x4A
	TagExtension        Tag = 0x7F
)

// Operation codes (RFC 8011 §5.4.15, CUPS extensions).
const (
	OpPrintJob             uint16 = 0x0002
	OpValidateJob          uint16 = 0x0004
	OpCancelJob            uint16 = 0x0008
	OpGetJobAttributes     uint16 = 0x0009
	OpGetJobs              uint16 = 0x000A
	OpGetPrinterAttributes uint16 = 0x000B
	OpCUPSGetDefault       uint16 = 0x4001
	OpCUPSGetPrinters      uint16 = 0x4002
)

// Status codes (RFC 8011 §B) used by the client.
const (
	StatusOK                       uint16 = 0x0000
	StatusClientBadRequest         uint16 = 0x0400
	StatusClientForbidden          uint16 = 0x0401
	StatusClientNotAuthenticated   uint16 = 0x0402
	StatusClientNotAuthorized      uint16 = 0x0403
	StatusClientNotFound           uint16 = 0x0406
	StatusClientFormatNotSupported uint16 = 0x040A
)

// Decoder limits. A real CUPS response with a few hundred printers stays
// far below them.
const (
	MaxMessageSize = 8 << 20 // whole response, document data included
	maxAttributes  = 20000   // attributes in a message (collection members included)
	maxValues      = 100000  // values in a message
	maxGroups      = 4096
	maxDepth       = 8 // collection nesting
	maxNameLen     = 1024
)

// Value is one attribute value. Which fields are set depends on Tag:
// Int for integer/enum/boolean (0/1), String for text, name, keyword,
// uri, charset, language, mimeMediaType, octetString and memberAttrName;
// Lang for the *WithLanguage forms; Range for rangeOfInteger;
// Resolution for resolution (cross feed, feed, units); Time for
// dateTime; Members for begCollection. Out-of-band tags (unsupported,
// unknown, no-value) carry nothing. Unknown or extension tags keep their
// bytes in Raw (as String).
type Value struct {
	Tag        Tag
	Int        int32
	String     string
	Lang       string
	Range      [2]int32
	Resolution [3]int32
	Time       time.Time
	Members    []Attribute
}

// Attribute is a named attribute with one or more values (1setOf).
type Attribute struct {
	Name   string
	Values []Value
}

// Group is an attribute group.
type Group struct {
	Tag   Tag
	Attrs []Attribute
}

// Message is an IPP request (Code = operation id) or response (Code =
// status code). Data is the document that follows the attributes.
type Message struct {
	Version   [2]byte // {1, 1} for IPP/1.1 (encoded as given)
	Code      uint16
	RequestID uint32
	Groups    []Group
	Data      []byte
}

// Convenience value constructors.
func Integer(v int32) Value    { return Value{Tag: TagInteger, Int: v} }
func Enum(v int32) Value       { return Value{Tag: TagEnum, Int: v} }
func Keyword(s string) Value   { return Value{Tag: TagKeyword, String: s} }
func Name(s string) Value      { return Value{Tag: TagName, String: s} }
func Text(s string) Value      { return Value{Tag: TagText, String: s} }
func URI(s string) Value       { return Value{Tag: TagURI, String: s} }
func Charset(s string) Value   { return Value{Tag: TagCharset, String: s} }
func Language(s string) Value  { return Value{Tag: TagLanguage, String: s} }
func MimeType(s string) Value  { return Value{Tag: TagMimeType, String: s} }
func RangeOf(a, b int32) Value { return Value{Tag: TagRange, Range: [2]int32{a, b}} }
func Boolean(b bool) Value {
	if b {
		return Value{Tag: TagBoolean, Int: 1}
	}
	return Value{Tag: TagBoolean}
}

// Attr builds an attribute.
func Attr(name string, vals ...Value) Attribute { return Attribute{Name: name, Values: vals} }

// Group returns the first group with tag t (nil if none).
func (m *Message) Group(t Tag) *Group {
	for i := range m.Groups {
		if m.Groups[i].Tag == t {
			return &m.Groups[i]
		}
	}
	return nil
}

// GroupsOf returns every group with tag t (CUPS-Get-Printers answers
// with one printer group per printer).
func (m *Message) GroupsOf(t Tag) []*Group {
	var out []*Group
	for i := range m.Groups {
		if m.Groups[i].Tag == t {
			out = append(out, &m.Groups[i])
		}
	}
	return out
}

// Get returns the attribute named name (nil if none).
func (g *Group) Get(name string) *Attribute {
	if g == nil {
		return nil
	}
	for i := range g.Attrs {
		if g.Attrs[i].Name == name {
			return &g.Attrs[i]
		}
	}
	return nil
}

// String returns the first string value of attribute name ("" if none).
func (g *Group) String(name string) string {
	if a := g.Get(name); a != nil && len(a.Values) > 0 {
		return a.Values[0].String
	}
	return ""
}

// Strings returns the string values of attribute name.
func (g *Group) Strings(name string) []string {
	a := g.Get(name)
	if a == nil {
		return nil
	}
	out := make([]string, 0, len(a.Values))
	for _, v := range a.Values {
		if v.String != "" {
			out = append(out, v.String)
		}
	}
	return out
}

// Int returns the first integer value of attribute name.
func (g *Group) Int(name string) (int32, bool) {
	if a := g.Get(name); a != nil && len(a.Values) > 0 {
		switch a.Values[0].Tag {
		case TagInteger, TagEnum, TagBoolean:
			return a.Values[0].Int, true
		}
	}
	return 0, false
}

// ---- encoding ----

// Encode serializes m. It fails on values that do not fit the format
// (names or values longer than 32767 bytes).
func (m *Message) Encode() ([]byte, error) {
	b := make([]byte, 8, 256+len(m.Data))
	b[0], b[1] = m.Version[0], m.Version[1]
	binary.BigEndian.PutUint16(b[2:], m.Code)
	binary.BigEndian.PutUint32(b[4:], m.RequestID)
	var err error
	for _, g := range m.Groups {
		if g.Tag == 0 || g.Tag >= 0x10 || g.Tag == TagEnd {
			return nil, fmt.Errorf("ipp: bad group tag %#x", byte(g.Tag))
		}
		b = append(b, byte(g.Tag))
		for _, a := range g.Attrs {
			if b, err = appendAttr(b, a, 0); err != nil {
				return nil, err
			}
		}
	}
	b = append(b, byte(TagEnd))
	return append(b, m.Data...), nil
}

func appendAttr(b []byte, a Attribute, depth int) ([]byte, error) {
	if a.Name == "" {
		return nil, errors.New("ipp: attribute without name")
	}
	if len(a.Values) == 0 {
		return nil, fmt.Errorf("ipp: attribute %q without values", a.Name)
	}
	var err error
	for i, v := range a.Values {
		name := ""
		if i == 0 {
			name = a.Name
		}
		if b, err = appendValue(b, name, v, depth); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func appendTLV(b []byte, tag Tag, name string, val []byte) ([]byte, error) {
	if len(name) > 0x7FFF || len(val) > 0x7FFF {
		return nil, errors.New("ipp: name or value too long")
	}
	b = append(b, byte(tag))
	b = binary.BigEndian.AppendUint16(b, uint16(len(name)))
	b = append(b, name...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(val)))
	return append(b, val...), nil
}

func appendValue(b []byte, name string, v Value, depth int) ([]byte, error) {
	var val []byte
	switch v.Tag {
	case TagInteger, TagEnum:
		val = binary.BigEndian.AppendUint32(nil, uint32(v.Int))
	case TagBoolean:
		val = []byte{0}
		if v.Int != 0 {
			val[0] = 1
		}
	case TagRange:
		val = binary.BigEndian.AppendUint32(nil, uint32(v.Range[0]))
		val = binary.BigEndian.AppendUint32(val, uint32(v.Range[1]))
	case TagResolution:
		val = binary.BigEndian.AppendUint32(nil, uint32(v.Resolution[0]))
		val = binary.BigEndian.AppendUint32(val, uint32(v.Resolution[1]))
		val = append(val, byte(v.Resolution[2]))
	case TagDateTime:
		val = encodeDateTime(v.Time)
	case TagTextLang, TagNameLang:
		if len(v.Lang) > 0x7FFF || len(v.String) > 0x7FFF {
			return nil, errors.New("ipp: value too long")
		}
		val = binary.BigEndian.AppendUint16(nil, uint16(len(v.Lang)))
		val = append(val, v.Lang...)
		val = binary.BigEndian.AppendUint16(val, uint16(len(v.String)))
		val = append(val, v.String...)
	case TagBeginCollection:
		if depth >= maxDepth {
			return nil, errors.New("ipp: collection nested too deeply")
		}
		var err error
		if b, err = appendTLV(b, TagBeginCollection, name, nil); err != nil {
			return nil, err
		}
		for _, m := range v.Members {
			if b, err = appendTLV(b, TagMemberName, "", []byte(m.Name)); err != nil {
				return nil, err
			}
			if len(m.Values) == 0 {
				return nil, fmt.Errorf("ipp: member %q without values", m.Name)
			}
			for _, mv := range m.Values {
				if b, err = appendValue(b, "", mv, depth+1); err != nil {
					return nil, err
				}
			}
		}
		return appendTLV(b, TagEndCollection, "", nil)
	default:
		if v.Tag < 0x10 || v.Tag == TagEndCollection || v.Tag == TagExtension {
			return nil, fmt.Errorf("ipp: cannot encode value tag %#x", byte(v.Tag))
		}
		if !outOfBand(v.Tag) {
			val = []byte(v.String)
		}
	}
	return appendTLV(b, v.Tag, name, val)
}

// encodeDateTime is the RFC 2579 DateAndTime (11 bytes).
func encodeDateTime(t time.Time) []byte {
	_, off := t.Zone()
	dir := byte('+')
	if off < 0 {
		dir, off = '-', -off
	}
	y := t.Year()
	return []byte{byte(y >> 8), byte(y), byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()),
		byte(t.Second()), byte(t.Nanosecond() / 100000000), dir, byte(off / 3600), byte(off % 3600 / 60)}
}

func decodeDateTime(p []byte) (time.Time, bool) {
	if len(p) != 11 {
		return time.Time{}, false
	}
	y := int(p[0])<<8 | int(p[1])
	mo, d, h, mi, s, ds := int(p[2]), int(p[3]), int(p[4]), int(p[5]), int(p[6]), int(p[7])
	if mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 60 || ds > 9 || p[9] > 14 || p[10] > 59 {
		return time.Time{}, false
	}
	off := int(p[9])*3600 + int(p[10])*60
	switch p[8] {
	case '+':
	case '-':
		off = -off
	default:
		return time.Time{}, false
	}
	return time.Date(y, time.Month(mo), d, h, mi, s, ds*100000000, time.FixedZone("", off)), true
}

// outOfBand reports whether t is an out-of-band value tag (0x10-0x1F:
// unsupported, unknown, no-value, ...), which carries no value.
func outOfBand(t Tag) bool { return t >= 0x10 && t <= 0x1F }

// ---- decoding ----

// ErrMalformed is wrapped by every decoding error.
var ErrMalformed = errors.New("ipp: malformed message")

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, args...))
}

type decoder struct {
	p      []byte
	pos    int
	attrs  int
	values int
}

func (d *decoder) u16() (int, bool) {
	if d.pos+2 > len(d.p) {
		return 0, false
	}
	v := int(binary.BigEndian.Uint16(d.p[d.pos:]))
	d.pos += 2
	return v, true
}

func (d *decoder) bytes(n int) ([]byte, bool) {
	if n < 0 || d.pos+n > len(d.p) {
		return nil, false
	}
	v := d.p[d.pos : d.pos+n]
	d.pos += n
	return v, true
}

// rawValue is one tag/name/value triple as it appears on the wire.
type rawValue struct {
	tag  Tag
	name string
	val  []byte
}

// next reads the next value triple (the tag byte is already consumed).
// Extension values (TagExtension, whose real tag is in the first 4
// bytes of the value) are kept opaque.
func (d *decoder) next(tag Tag) (rawValue, error) {
	nl, ok := d.u16()
	if !ok {
		return rawValue{}, malformed("truncated name length")
	}
	if nl > maxNameLen {
		return rawValue{}, malformed("name too long (%d)", nl)
	}
	name, ok := d.bytes(nl)
	if !ok {
		return rawValue{}, malformed("truncated name")
	}
	vl, ok := d.u16()
	if !ok {
		return rawValue{}, malformed("truncated value length")
	}
	if vl > 0x7FFF {
		// RFC 8010 3.1.1: value-length is a SIGNED-SHORT
		return rawValue{}, malformed("value length %d", vl)
	}
	val, ok := d.bytes(vl)
	if !ok {
		return rawValue{}, malformed("truncated value")
	}
	return rawValue{tag, string(name), val}, nil
}

// Decode parses an IPP message. Data receives whatever follows the
// end-of-attributes tag.
func Decode(p []byte) (*Message, error) {
	if len(p) > MaxMessageSize {
		return nil, malformed("message too large")
	}
	if len(p) < 9 {
		return nil, malformed("short message")
	}
	m := &Message{Version: [2]byte{p[0], p[1]}, Code: binary.BigEndian.Uint16(p[2:]), RequestID: binary.BigEndian.Uint32(p[4:])}
	d := &decoder{p: p, pos: 8}
	var g *Group
	for {
		if d.pos >= len(d.p) {
			return nil, malformed("missing end-of-attributes tag")
		}
		tag := Tag(d.p[d.pos])
		d.pos++
		if tag == TagEnd {
			break
		}
		if tag < 0x10 {
			if tag == 0 {
				return nil, malformed("reserved group tag 0x00") // as Encode refuses it
			}
			if len(m.Groups) >= maxGroups {
				return nil, malformed("too many groups")
			}
			m.Groups = append(m.Groups, Group{Tag: tag})
			g = &m.Groups[len(m.Groups)-1]
			continue
		}
		if g == nil {
			return nil, malformed("value before any group")
		}
		rv, err := d.next(tag)
		if err != nil {
			return nil, err
		}
		if rv.name == "" {
			// additional value of the previous attribute (1setOf)
			if len(g.Attrs) == 0 {
				return nil, malformed("additional value without attribute")
			}
			a := &g.Attrs[len(g.Attrs)-1]
			v, err := d.value(rv, 0)
			if err != nil {
				return nil, err
			}
			a.Values = append(a.Values, v)
			continue
		}
		if err := d.countAttr(); err != nil {
			return nil, err
		}
		v, err := d.value(rv, 0)
		if err != nil {
			return nil, err
		}
		g.Attrs = append(g.Attrs, Attribute{Name: rv.name, Values: []Value{v}})
	}
	if d.pos < len(d.p) {
		m.Data = d.p[d.pos:]
	}
	return m, nil
}

func (d *decoder) countAttr() error {
	d.attrs++
	if d.attrs > maxAttributes {
		return malformed("too many attributes")
	}
	return nil
}

// value decodes rv; collections consume their members from the stream.
func (d *decoder) value(rv rawValue, depth int) (Value, error) {
	d.values++
	if d.values > maxValues {
		return Value{}, malformed("too many values")
	}
	v := Value{Tag: rv.tag}
	p := rv.val
	if outOfBand(rv.tag) {
		return v, nil // unsupported, unknown, no-value...: no value (any bytes are ignored)
	}
	switch rv.tag {
	case TagInteger, TagEnum:
		if len(p) != 4 {
			return v, malformed("integer of %d bytes", len(p))
		}
		v.Int = int32(binary.BigEndian.Uint32(p))
	case TagBoolean:
		if len(p) != 1 {
			return v, malformed("boolean of %d bytes", len(p))
		}
		if p[0] != 0 {
			v.Int = 1
		}
	case TagRange:
		if len(p) != 8 {
			return v, malformed("rangeOfInteger of %d bytes", len(p))
		}
		v.Range = [2]int32{int32(binary.BigEndian.Uint32(p)), int32(binary.BigEndian.Uint32(p[4:]))}
	case TagResolution:
		if len(p) != 9 {
			return v, malformed("resolution of %d bytes", len(p))
		}
		v.Resolution = [3]int32{int32(binary.BigEndian.Uint32(p)), int32(binary.BigEndian.Uint32(p[4:])), int32(p[8])}
	case TagDateTime:
		t, ok := decodeDateTime(p)
		if !ok {
			return v, malformed("bad dateTime")
		}
		v.Time = t
	case TagTextLang, TagNameLang:
		if len(p) < 4 {
			return v, malformed("short *WithLanguage value")
		}
		ll := int(binary.BigEndian.Uint16(p))
		if 2+ll+2 > len(p) {
			return v, malformed("bad *WithLanguage language length")
		}
		v.Lang = string(p[2 : 2+ll])
		q := p[2+ll:]
		sl := int(binary.BigEndian.Uint16(q))
		if 2+sl != len(q) {
			return v, malformed("bad *WithLanguage text length")
		}
		v.String = string(q[2:])
	case TagBeginCollection:
		if depth >= maxDepth {
			return v, malformed("collection nested too deeply")
		}
		members, err := d.collection(depth + 1)
		if err != nil {
			return v, err
		}
		v.Members = members
	case TagEndCollection, TagMemberName:
		return v, malformed("unexpected tag %#x outside a collection", byte(rv.tag))
	default:
		// strings, and unknown or extension tags
		v.String = string(p)
	}
	return v, nil
}

// collection reads collection members up to endCollection (RFC 8010
// §3.1.6): memberAttrName gives a name, the values after it (with empty
// names) are its values.
func (d *decoder) collection(depth int) ([]Attribute, error) {
	var members []Attribute
	for {
		if d.pos >= len(d.p) {
			return nil, malformed("unterminated collection")
		}
		tag := Tag(d.p[d.pos])
		d.pos++
		if tag < 0x10 {
			return nil, malformed("delimiter tag inside a collection")
		}
		rv, err := d.next(tag)
		if err != nil {
			return nil, err
		}
		if rv.name != "" {
			return nil, malformed("named value inside a collection")
		}
		switch tag {
		case TagEndCollection:
			if len(members) > 0 && len(members[len(members)-1].Values) == 0 {
				return nil, malformed("collection member without a value") // RFC 8010 3.1.6
			}
			return members, nil
		case TagMemberName:
			if len(rv.val) == 0 || len(rv.val) > maxNameLen {
				return nil, malformed("bad member name")
			}
			if len(members) > 0 && len(members[len(members)-1].Values) == 0 {
				return nil, malformed("collection member without a value") // RFC 8010 3.1.6
			}
			if err := d.countAttr(); err != nil {
				return nil, err
			}
			members = append(members, Attribute{Name: string(rv.val)})
		default:
			if len(members) == 0 {
				return nil, malformed("collection value before a member name")
			}
			v, err := d.value(rv, depth)
			if err != nil {
				return nil, err
			}
			last := &members[len(members)-1]
			last.Values = append(last.Values, v)
		}
	}
}

// Dump renders m readably (debugging and test failure messages).
func (m *Message) Dump() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "version %d.%d code %#04x request %d\n", m.Version[0], m.Version[1], m.Code, m.RequestID)
	for _, g := range m.Groups {
		fmt.Fprintf(&sb, "group %#02x\n", byte(g.Tag))
		for _, a := range g.Attrs {
			dumpAttr(&sb, a, "  ")
		}
	}
	if len(m.Data) > 0 {
		fmt.Fprintf(&sb, "data %d bytes\n", len(m.Data))
	}
	return sb.String()
}

func dumpAttr(sb *strings.Builder, a Attribute, indent string) {
	fmt.Fprintf(sb, "%s%s:", indent, a.Name)
	for _, v := range a.Values {
		switch v.Tag {
		case TagInteger, TagEnum, TagBoolean:
			fmt.Fprintf(sb, " %d", v.Int)
		case TagRange:
			fmt.Fprintf(sb, " %d-%d", v.Range[0], v.Range[1])
		case TagResolution:
			fmt.Fprintf(sb, " %dx%d/%d", v.Resolution[0], v.Resolution[1], v.Resolution[2])
		case TagDateTime:
			fmt.Fprintf(sb, " %s", v.Time.Format(time.RFC3339))
		case TagBeginCollection:
			sb.WriteString(" {\n")
			for _, mem := range v.Members {
				dumpAttr(sb, mem, indent+"    ")
			}
			sb.WriteString(indent + "  }")
		default:
			fmt.Fprintf(sb, " %q", v.String)
		}
	}
	sb.WriteString("\n")
}
