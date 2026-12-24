package ipp

import (
	"slices"
	"testing"
)

// FuzzPrinterCaps decodes arbitrary Get-Printer-Attributes responses
// from a hostile device and checks the capability invariants.
func FuzzPrinterCaps(f *testing.F) {
	resp := &Message{Version: [2]byte{2, 0}, Code: 0, RequestID: 1, Groups: []Group{
		{Tag: TagOperationGroup, Attrs: []Attribute{Attr("attributes-charset", Charset("utf-8"))}},
		{Tag: TagPrinterGroup, Attrs: []Attribute{
			Attr("number-up-supported", RangeOf(1, 16)),
			Attr("print-quality-supported", Enum(3), Enum(5)),
			Attr("pwg-raster-document-resolution-supported", Value{Tag: TagResolution, Resolution: [3]int32{118, 118, 4}}),
			Attr("printer-uuid", URI("urn:uuid:0a1b2c3d-0000-4000-8000-00000000abcd")),
			Attr("media-source-supported", Keyword("tray-1"), Keyword("BAD KW")),
		}},
	}}
	seed, _ := resp.Encode()
	f.Add(seed)
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := Decode(data)
		if err != nil {
			return
		}
		g := m.Group(TagPrinterGroup)
		if g == nil {
			return
		}
		p := printerFrom(g)
		if len(p.NumberUp) > 64 || len(p.Sources) > 64 || len(p.RasterResolutions) > 64 || len(p.RasterTypes) > 64 || len(p.Qualities) > 3 {
			t.Fatalf("unbounded: %+v", p)
		}
		for _, n := range p.NumberUp {
			if n < 2 || n > 16 {
				t.Fatal(n)
			}
		}
		if d := p.RasterDPI(); len(p.RasterResolutions) > 0 && !slices.Contains(p.RasterResolutions, d) {
			t.Fatal(d)
		}
		if p.UUID != "" && len(p.UUID) != 36 {
			t.Fatal(p.UUID)
		}
	})
}
