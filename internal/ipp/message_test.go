package ipp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// wire builds IPP bytes field by field, independently of the encoder.
type wire struct{ b []byte }

func (w *wire) u8(v byte) *wire    { w.b = append(w.b, v); return w }
func (w *wire) u16(v int) *wire    { w.b = binary.BigEndian.AppendUint16(w.b, uint16(v)); return w }
func (w *wire) u32(v uint32) *wire { w.b = binary.BigEndian.AppendUint32(w.b, v); return w }
func (w *wire) str(s string) *wire { w.b = append(w.b, s...); return w }

// tlv appends a value: tag, name-length, name, value-length, value.
func (w *wire) tlv(tag Tag, name string, val []byte) *wire {
	w.u8(byte(tag)).u16(len(name)).str(name).u16(len(val))
	w.b = append(w.b, val...)
	return w
}

func be32(v int32) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

// RFC 8010 Appendix A.1: Print-Job request (with the document data).
func rfcPrintJob() []byte {
	w := &wire{}
	w.u8(1).u8(1).u16(0x0002).u32(1)
	w.u8(0x01)
	w.tlv(TagCharset, "attributes-charset", []byte("utf-8"))
	w.tlv(TagLanguage, "attributes-natural-language", []byte("en-us"))
	w.tlv(TagURI, "printer-uri", []byte("ipp://printer.example.com/ipp/print/pinetree"))
	w.tlv(TagName, "job-name", []byte("foobar"))
	w.tlv(TagBoolean, "ipp-attribute-fidelity", []byte{1})
	w.u8(0x02)
	w.tlv(TagInteger, "copies", be32(20))
	w.tlv(TagKeyword, "sides", []byte("two-sided-long-edge"))
	w.u8(0x03)
	w.str("%!PDF-1.7\n...")
	return w.b
}

func TestGoldenPrintJob(t *testing.T) {
	raw := rfcPrintJob()
	m, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.Code != OpPrintJob || m.RequestID != 1 || m.Version != [2]byte{1, 1} {
		t.Fatalf("header: %+v", m)
	}
	op := m.Group(TagOperationGroup)
	if op.String("printer-uri") != "ipp://printer.example.com/ipp/print/pinetree" || op.String("job-name") != "foobar" {
		t.Fatalf("operation group:\n%s", m.Dump())
	}
	if v, ok := op.Int("ipp-attribute-fidelity"); !ok || v != 1 {
		t.Fatal("fidelity")
	}
	job := m.Group(TagJobGroup)
	if v, _ := job.Int("copies"); v != 20 || job.String("sides") != "two-sided-long-edge" {
		t.Fatalf("job group:\n%s", m.Dump())
	}
	if string(m.Data) != "%!PDF-1.7\n..." {
		t.Fatalf("data %q", m.Data)
	}
	// the encoder reproduces the RFC bytes
	built := &Message{Version: [2]byte{1, 1}, Code: OpPrintJob, RequestID: 1, Groups: []Group{
		{Tag: TagOperationGroup, Attrs: []Attribute{
			Attr("attributes-charset", Charset("utf-8")),
			Attr("attributes-natural-language", Language("en-us")),
			Attr("printer-uri", URI("ipp://printer.example.com/ipp/print/pinetree")),
			Attr("job-name", Name("foobar")),
			Attr("ipp-attribute-fidelity", Boolean(true)),
		}},
		{Tag: TagJobGroup, Attrs: []Attribute{Attr("copies", Integer(20)), Attr("sides", Keyword("two-sided-long-edge"))}},
	}, Data: []byte("%!PDF-1.7\n...")}
	enc, err := built.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(enc, raw) {
		t.Fatalf("encoding differs:\n got %x\nwant %x", enc, raw)
	}
}

// RFC 8010 A.4-style response: unsupported attributes group, 1setOf with
// additional values, and a media-col collection (§3.1.6).
func TestGoldenResponseSetOfAndCollection(t *testing.T) {
	w := &wire{}
	w.u8(1).u8(1).u16(0x0001).u32(7) // successful-ok-ignored-or-substituted
	w.u8(0x01)
	w.tlv(TagCharset, "attributes-charset", []byte("utf-8"))
	w.tlv(TagLanguage, "attributes-natural-language", []byte("en-us"))
	w.tlv(TagText, "status-message", []byte("successful-ok-ignored-or-substituted-attributes"))
	w.u8(0x05)
	w.tlv(TagInteger, "copies", be32(1000))
	w.tlv(TagUnsupportedValue, "sides", nil)
	w.u8(0x04)
	w.tlv(TagKeyword, "sides-supported", []byte("one-sided"))
	w.tlv(TagKeyword, "", []byte("two-sided-long-edge"))
	w.tlv(TagKeyword, "", []byte("two-sided-short-edge"))
	w.tlv(TagBeginCollection, "media-col-default", nil)
	w.tlv(TagMemberName, "", []byte("media-size"))
	w.tlv(TagBeginCollection, "", nil)
	w.tlv(TagMemberName, "", []byte("x-dimension"))
	w.tlv(TagInteger, "", be32(21000))
	w.tlv(TagMemberName, "", []byte("y-dimension"))
	w.tlv(TagInteger, "", be32(29700))
	w.tlv(TagEndCollection, "", nil)
	w.tlv(TagMemberName, "", []byte("media-type"))
	w.tlv(TagKeyword, "", []byte("stationery"))
	w.tlv(TagEndCollection, "", nil)
	w.tlv(TagRange, "copies-supported", append(be32(1), be32(999)...))
	w.tlv(TagNameLang, "printer-info", []byte("\x00\x02fr\x00\x06Bureau"))
	w.u8(0x03)
	raw := w.b
	m, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	p := m.Group(TagPrinterGroup)
	if got := p.Strings("sides-supported"); len(got) != 3 || got[2] != "two-sided-short-edge" {
		t.Fatalf("sides %v", got)
	}
	mc := p.Get("media-col-default")
	if mc == nil || len(mc.Values) != 1 || len(mc.Values[0].Members) != 2 {
		t.Fatalf("media-col:\n%s", m.Dump())
	}
	size := mc.Values[0].Members[0]
	if size.Name != "media-size" || len(size.Values[0].Members) != 2 || size.Values[0].Members[1].Values[0].Int != 29700 {
		t.Fatalf("media-size:\n%s", m.Dump())
	}
	if a := p.Get("copies-supported"); a.Values[0].Range != [2]int32{1, 999} {
		t.Fatal("range")
	}
	if a := p.Get("printer-info"); a.Values[0].Lang != "fr" || a.Values[0].String != "Bureau" {
		t.Fatal("nameWithLanguage")
	}
	if u := m.Group(TagUnsupportedGroup); u.Get("sides").Values[0].Tag != TagUnsupportedValue {
		t.Fatal("unsupported")
	}
	enc, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(enc, raw) {
		t.Fatalf("re-encoding differs:\n got %x\nwant %x", enc, raw)
	}
}

func TestRoundTripValues(t *testing.T) {
	when := time.Date(2026, 12, 23, 14, 5, 9, 300000000, time.FixedZone("", -(5*3600+30*60)))
	m := &Message{Version: [2]byte{1, 1}, Code: OpGetJobs, RequestID: 42, Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{
		Attr("attributes-charset", Charset("utf-8")),
		Attr("when", Value{Tag: TagDateTime, Time: when}),
		Attr("res", Value{Tag: TagResolution, Resolution: [3]int32{600, 1200, 3}}),
		Attr("t", Value{Tag: TagTextLang, Lang: "de", String: "Grüße"}),
		Attr("e", Enum(-7), Enum(1<<30)),
		Attr("none", Value{Tag: TagNoValue}),
		Attr("col", Value{Tag: TagBeginCollection, Members: []Attribute{
			Attr("a", Keyword("x"), Keyword("y")),
			Attr("b", Value{Tag: TagBeginCollection, Members: []Attribute{Attr("c", Integer(3))}}),
		}}),
	}}}}
	enc, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	d, err := Decode(enc)
	if err != nil {
		t.Fatal(err)
	}
	if d.Dump() != m.Dump() {
		t.Fatalf("round trip:\n%s\nvs\n%s", d.Dump(), m.Dump())
	}
	g := d.Group(TagOperationGroup)
	if got := g.Get("when").Values[0].Time; !got.Equal(when) {
		t.Fatalf("time %v != %v", got, when)
	}
}

func TestEncodeErrors(t *testing.T) {
	bad := []*Message{
		{Groups: []Group{{Tag: TagEnd}}},
		{Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{{Name: ""}}}}},
		{Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{{Name: "x"}}}}},
		{Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{Attr("x", Text(string(make([]byte, 40000))))}}}},
		{Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{Attr("x", Value{Tag: TagExtension})}}}},
	}
	for i, m := range bad {
		if _, err := m.Encode(); err == nil {
			t.Errorf("%d: no error", i)
		}
	}
	deep := Value{Tag: TagBeginCollection, Members: []Attribute{Attr("m", Integer(1))}}
	for i := 0; i < maxDepth+1; i++ {
		deep = Value{Tag: TagBeginCollection, Members: []Attribute{Attr("m", deep)}}
	}
	if _, err := (&Message{Groups: []Group{{Tag: TagOperationGroup, Attrs: []Attribute{Attr("d", deep)}}}}).Encode(); err == nil {
		t.Error("deep collection encoded")
	}
}

func TestDecodeMalformed(t *testing.T) {
	hdr := []byte{1, 1, 0, 0, 0, 0, 0, 1}
	cases := map[string][]byte{
		"empty":             nil,
		"header only":       hdr,
		"no end":            append(append([]byte{}, hdr...), 0x01),
		"value before grp":  append(append([]byte{}, hdr...), 0x21, 0, 1, 'a', 0, 4, 0, 0, 0, 1, 3),
		"short integer":     append(append([]byte{}, hdr...), 1, 0x21, 0, 1, 'a', 0, 2, 0, 0, 3),
		"truncated value":   append(append([]byte{}, hdr...), 1, 0x41, 0, 1, 'a', 0, 9, 'x'),
		"orphan add. value": append(append([]byte{}, hdr...), 1, 0x41, 0, 0, 0, 1, 'x', 3),
		"end collection":    append(append([]byte{}, hdr...), 1, 0x37, 0, 1, 'a', 0, 0, 3),
		"unterminated col":  append(append([]byte{}, hdr...), 1, 0x34, 0, 1, 'a', 0, 0, 3),
		"bad bool":          append(append([]byte{}, hdr...), 1, 0x22, 0, 1, 'a', 0, 2, 0, 0, 3),
		"bad lang":          append(append([]byte{}, hdr...), 1, 0x35, 0, 1, 'a', 0, 4, 0, 9, 0, 0, 3),
		"bad date":          append(append([]byte{}, hdr...), 1, 0x31, 0, 1, 'a', 0, 11, 7, 0xE0, 13, 1, 0, 0, 0, 0, '+', 0, 0, 3),
		"col value no name": append(append([]byte{}, hdr...), 1, 0x34, 0, 1, 'a', 0, 0, 0x21, 0, 0, 0, 4, 0, 0, 0, 1, 0x37, 0, 0, 0, 0, 3),
	}
	for name, b := range cases {
		if _, err := Decode(b); err == nil {
			t.Errorf("%s: decoded", name)
		} else if !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: error %v is not ErrMalformed", name, err)
		}
	}
}

func TestDecodeLimits(t *testing.T) {
	// nesting beyond maxDepth
	w := &wire{}
	w.u8(1).u8(1).u16(0).u32(1).u8(1)
	w.tlv(TagBeginCollection, "a", nil)
	for i := 0; i < 50; i++ {
		w.tlv(TagMemberName, "", []byte("m"))
		w.tlv(TagBeginCollection, "", nil)
	}
	if _, err := Decode(w.b); err == nil {
		t.Error("deep nesting decoded")
	}
	// attribute count
	w = &wire{}
	w.u8(1).u8(1).u16(0).u32(1).u8(1)
	for i := 0; i < maxAttributes+1; i++ {
		w.tlv(TagInteger, "a", be32(1))
	}
	w.u8(3)
	if _, err := Decode(w.b); err == nil {
		t.Error("too many attributes decoded")
	}
	// value count (additional values)
	w = &wire{}
	w.u8(1).u8(1).u16(0).u32(1).u8(1)
	w.tlv(TagInteger, "a", be32(1))
	for i := 0; i < maxValues; i++ {
		w.tlv(TagInteger, "", be32(1))
	}
	w.u8(3)
	if _, err := Decode(w.b); err == nil {
		t.Error("too many values decoded")
	}
	// name length
	w = &wire{}
	w.u8(1).u8(1).u16(0).u32(1).u8(1)
	w.tlv(TagInteger, string(make([]byte, maxNameLen+1)), be32(1))
	w.u8(3)
	if _, err := Decode(w.b); err == nil {
		t.Error("long name decoded")
	}
	// size
	if _, err := Decode(make([]byte, MaxMessageSize+1)); err == nil {
		t.Error("huge message decoded")
	}
}

func TestMedia(t *testing.T) {
	if n := MediaName(210, 297); n != MediaA4 {
		t.Errorf("A4: %s", n)
	}
	if n := MediaName(279.4, 215.9); n != MediaLetter {
		t.Errorf("landscape letter: %s", n)
	}
	if n := MediaName(100, 150.5); n != "custom_100x150.5mm_100x150.5mm" {
		t.Errorf("custom: %s", n)
	}
	if MediaName(-1, 3) != "" || MediaName(0, 0) != "" {
		t.Error("bad sizes named")
	}
	for name, want := range map[string][2]float64{
		MediaA4:                          {210, 297},
		MediaLetter:                      {215.9, 279.4},
		"custom_100x150.5mm_100x150.5mm": {100, 150.5},
	} {
		w, h, ok := MediaSize(name)
		if !ok || abs(w-want[0]) > 0.01 || abs(h-want[1]) > 0.01 {
			t.Errorf("%s: %v %v %v", name, w, h, ok)
		}
	}
	for _, bad := range []string{"", "a4", "iso_a4_x", "iso_a4_210x297", "x_-1x2mm", "x_1x2e9mm", "x_NaNx2mm"} {
		if _, _, ok := MediaSize(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func FuzzDecode(f *testing.F) {
	f.Add(rfcPrintJob())
	m := &Message{Code: 0, RequestID: 3, Groups: []Group{{Tag: TagPrinterGroup, Attrs: []Attribute{
		Attr("col", Value{Tag: TagBeginCollection, Members: []Attribute{Attr("a", Keyword("x"))}}),
		Attr("t", Value{Tag: TagTextLang, Lang: "en", String: "hi"}),
		Attr("d", Value{Tag: TagDateTime, Time: time.Unix(0, 0).UTC()}),
		Attr("r", Value{Tag: TagResolution, Resolution: [3]int32{300, 300, 3}}, RangeOf(1, 2)),
	}}}}
	enc, _ := m.Encode()
	f.Add(enc)
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Decode(b)
		if err != nil {
			return
		}
		enc, err := m.Encode()
		if err != nil {
			return // extension tags, odd group tags: not re-encodable
		}
		m2, err := Decode(enc)
		if err != nil {
			t.Fatalf("re-decode: %v\n%s", err, m.Dump())
		}
		if m2.Dump() != m.Dump() {
			t.Fatalf("unstable:\n%s\nvs\n%s", m.Dump(), m2.Dump())
		}
	})
}
