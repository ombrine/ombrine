package ipp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
)

// Resolutions with units other than 3 (dpi) or 4 (dots/cm) are ignored.
func TestCapsResolutionUnits(t *testing.T) {
	g := &Group{Tag: TagPrinterGroup, Attrs: []Attribute{
		Attr("pwg-raster-document-resolution-supported",
			Value{Tag: TagResolution, Resolution: [3]int32{300, 300, 0}},
			Value{Tag: TagResolution, Resolution: [3]int32{600, 600, 99}},
			Value{Tag: TagResolution, Resolution: [3]int32{150, 150, 3}},
			Value{Tag: TagResolution, Resolution: [3]int32{118, 118, 4}},
		),
	}}
	var p Printer
	parseCaps(g, &p)
	if !slices.Equal(p.RasterResolutions, []int{150, 300}) {
		t.Fatalf("resolutions %v, want [150 300]", p.RasterResolutions)
	}
}

// Decode rejects what Encode refuses: group tag 0x00 and value lengths
// above 0x7FFF (a SIGNED-SHORT).
func TestDecodeSpecLimits(t *testing.T) {
	if _, err := Decode([]byte{1, 1, 0, 0, 0, 0, 0, 1, 0x00, byte(TagEnd)}); !errors.Is(err, ErrMalformed) {
		t.Errorf("group tag 0x00: %v", err)
	}
	msg := func(n int) []byte {
		var b bytes.Buffer
		b.Write([]byte{1, 1, 0, 0, 0, 0, 0, 1, byte(TagOperationGroup), byte(TagText)})
		binary.Write(&b, binary.BigEndian, uint16(1))
		b.WriteByte('a')
		binary.Write(&b, binary.BigEndian, uint16(n))
		b.Write(bytes.Repeat([]byte{'x'}, n))
		b.WriteByte(byte(TagEnd))
		return b.Bytes()
	}
	if _, err := Decode(msg(0x8000)); !errors.Is(err, ErrMalformed) {
		t.Errorf("value length 0x8000: %v", err)
	}
	m, err := Decode(msg(0x7FFF))
	if err != nil {
		t.Fatalf("value length 0x7FFF: %v", err)
	}
	if _, err := m.Encode(); err != nil {
		t.Errorf("re-encode: %v", err)
	}
}
