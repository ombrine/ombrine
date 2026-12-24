package winprint

import (
	"encoding/binary"
	"image"
	"strings"
	"testing"
	"unicode/utf16"
)

// The DEVMODEW offsets of wingdi.h (pointer-free, identical on 386,
// amd64 and arm64).
func TestDevmodeLayout(t *testing.T) {
	want := map[string][2]int{
		"dmDeviceName": {dmOffDeviceName, 0}, "dmSpecVersion": {dmOffSpecVersion, 64},
		"dmDriverVersion": {dmOffDriverVersion, 66}, "dmSize": {dmOffSize, 68},
		"dmDriverExtra": {dmOffDriverExtra, 70}, "dmFields": {dmOffFields, 72},
		"dmOrientation": {dmOffOrientation, 76}, "dmPaperSize": {dmOffPaperSize, 78},
		"dmPaperLength": {dmOffPaperLength, 80}, "dmPaperWidth": {dmOffPaperWidth, 82},
		"dmScale": {dmOffScale, 84}, "dmCopies": {dmOffCopies, 86},
		"dmDefaultSource": {dmOffDefaultSource, 88}, "dmPrintQuality": {dmOffPrintQuality, 90},
		"dmColor": {dmOffColor, 92}, "dmDuplex": {dmOffDuplex, 94}, "dmYResolution": {dmOffYResolution, 96},
		"dmTTOption": {dmOffTTOption, 98}, "dmCollate": {dmOffCollate, 100}, "dmFormName": {dmOffFormName, 102},
		"dmLogPixels": {dmOffLogPixels, 166}, "dmNup": {dmOffNup, 180}, "sizeof": {devmodeSize, 220},
	}
	for k, v := range want {
		if v[0] != v[1] {
			t.Errorf("%s at %d, want %d", k, v[0], v[1])
		}
	}
}

func newDevmode(extra int) devmode {
	b := make([]byte, devmodeSize+extra)
	binary.LittleEndian.PutUint16(b[dmOffSize:], devmodeSize)
	binary.LittleEndian.PutUint16(b[dmOffDriverExtra:], uint16(extra))
	return devmode(b)
}

func TestValidDevmode(t *testing.T) {
	if !validDevmode(newDevmode(100)) {
		t.Fatal("valid devmode refused")
	}
	d := newDevmode(0)
	binary.LittleEndian.PutUint16(d[dmOffDriverExtra:], 50) // claims more than the buffer
	if validDevmode(d) {
		t.Fatal("overlong driver extra accepted")
	}
	d = newDevmode(0)
	binary.LittleEndian.PutUint16(d[dmOffSize:], 80) // too old to hold dmCollate
	if validDevmode(d) {
		t.Fatal("short dmSize accepted")
	}
	if validDevmode(make([]byte, 10)) {
		t.Fatal("tiny buffer accepted")
	}
}

func TestApply(t *testing.T) {
	p := &Printer{MaxCopies: 10, Papers: []Paper{{Name: "A4", ID: 9, W: 210, H: 297}}}
	d := newDevmode(0)
	d.apply(JobOptions{Copies: 3, Uncollate: true, PaperW: 297, PaperH: 210, Landscape: true, Duplex: DuplexShort,
		SetColor: true, Color: false, DPI: 300, Bin: 7}, p)
	check := func(name string, off int, v int16) {
		t.Helper()
		if got := d.i16(off); got != v {
			t.Errorf("%s = %d, want %d", name, got, v)
		}
	}
	check("orientation", dmOffOrientation, dmorientLandscape)
	check("paper", dmOffPaperSize, 9)
	check("copies", dmOffCopies, 3)
	check("collate", dmOffCollate, dmcollateFalse)
	check("duplex", dmOffDuplex, dmdupHorizontal)
	check("color", dmOffColor, dmcolorMono)
	check("quality", dmOffPrintQuality, 300)
	check("yres", dmOffYResolution, 300)
	check("source", dmOffDefaultSource, 7)
	want := uint32(dmOrientation | dmPaperSize | dmCopies | dmCollate | dmDuplex | dmColor | dmPrintQuality | dmYResolution | dmDefaultSource)
	if d.fields() != want {
		t.Errorf("fields %#x, want %#x", d.fields(), want)
	}

	// custom size; copies the driver cannot make become one driver copy
	d = newDevmode(0)
	d.apply(JobOptions{Copies: 50, PaperW: 100, PaperH: 150, Duplex: -1}, p)
	check("custom paper", dmOffPaperSize, 256)
	check("width", dmOffPaperWidth, 1000)
	check("length", dmOffPaperLength, 1500)
	check("copies", dmOffCopies, 1)
	if d.fields()&dmDuplex != 0 || d.fields()&dmColor != 0 {
		t.Errorf("driver defaults overridden: %#x", d.fields())
	}
	// absurd values stay in range
	d = newDevmode(0)
	d.apply(JobOptions{PaperID: 1 << 20, DPI: 1 << 20, Bin: -5}, p)
	check("paper", dmOffPaperSize, 32767)
	check("quality", dmOffPrintQuality, 32767)
	if d.fields()&dmDefaultSource != 0 {
		t.Error("negative bin written")
	}
}

func TestCopyPlan(t *testing.T) {
	p := &Printer{MaxCopies: 5}
	for _, c := range []struct {
		o         JobOptions
		pass, rep int
	}{
		{JobOptions{Copies: 0}, 1, 1},
		{JobOptions{Copies: 4}, 1, 1}, // the driver makes them
		{JobOptions{Copies: 7}, 7, 1}, // collated passes
		{JobOptions{Copies: 7, Uncollate: true}, 1, 7},
		{JobOptions{Copies: 100000}, maxCopies, 1},
	} {
		if a, b := copyPlan(c.o, p); a != c.pass || b != c.rep {
			t.Errorf("%+v: %d,%d want %d,%d", c.o, a, b, c.pass, c.rep)
		}
	}
}

func utf16Bytes(s string, width int) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*width)
	for i := 0; i < len(u) && i < width; i++ {
		binary.LittleEndian.PutUint16(b[2*i:], u[i])
	}
	return b
}

func TestCapabilityBuffers(t *testing.T) {
	var names []byte
	for _, s := range []string{"Letter", "A4\x01\u202e evil", "", "Letter dup"} {
		names = append(names, utf16Bytes(s, 64)...)
	}
	ids := []byte{1, 0, 9, 0, 70, 0, 1, 0}
	var sizes []byte
	for _, p := range [][2]int32{{2159, 2794}, {2970, 2100}, {1000, 1500}, {2159, 2794}} {
		sizes = binary.LittleEndian.AppendUint32(sizes, uint32(p[0]))
		sizes = binary.LittleEndian.AppendUint32(sizes, uint32(p[1]))
	}
	got := buildPapers(parseWords(ids, 4), parseNames(names, 4, 64), parsePoints(sizes, 4))
	if len(got) != 3 {
		t.Fatalf("papers %+v", got)
	}
	if got[0].Name != "Letter" || got[0].ID != 1 || got[0].W != 215.9 || got[0].H != 279.4 {
		t.Errorf("letter %+v", got[0])
	}
	if got[1].Name != "A4 evil" || got[1].W != 210 || got[1].H != 297 {
		t.Errorf("a4 (cleaned, portrait) %+v", got[1])
	}
	if got[2].Name != "100 x 150 mm" {
		t.Errorf("unnamed %+v", got[2])
	}
	// counts larger than the buffers are clamped
	if n := len(parseWords(ids, 1000)); n != 4 {
		t.Errorf("words %d", n)
	}
	if n := len(parseNames(names[:100], 5, 64)); n != 0 {
		t.Errorf("names %d", n)
	}
	// long names are cut
	if s := cleanName(utf16.Encode([]rune(strings.Repeat("x", 500)))); len([]rune(s)) != maxNameRunes {
		t.Errorf("name len %d", len(s))
	}

	bins := buildBins([]int{15, 7, 7, 0}, []string{"Auto", "Tray 1", "Tray 1 again", "Zero"})
	if len(bins) != 2 || bins[1].Name != "Tray 1" {
		t.Errorf("bins %+v", bins)
	}
	res := buildResolutions([][2]int32{{600, 600}, {300, 300}, {1200, 600}, {-1, 5}, {300, 300}})
	if len(res) != 2 || res[0] != 300 || res[1] != 600 {
		t.Errorf("resolutions %v", res)
	}
}

func TestPlacePageAndBands(t *testing.T) {
	// Letter at 600 dpi, printable area offset 100,120
	dc := deviceCaps{dpiX: 600, dpiY: 600, physW: 5100, physH: 6600, offX: 100, offY: 120, horzRes: 4900, vertR: 6360}
	r := placePage(612, 792, dc)
	if r != (rect{-100, -120, 5100, 6600}) {
		t.Errorf("1:1 %+v", r)
	}
	// A4 page on Letter paper: shrunk to fit and centred
	r = placePage(595.3, 841.9, dc)
	if r.h != 6600 || r.w >= 5100 || r.x <= -100 {
		t.Errorf("fit %+v", r)
	}
	// a small page is centred, not enlarged
	r = placePage(288, 432, dc)
	if r.w != 2400 || r.h != 3600 || r.x != (5100-2400)/2-100 {
		t.Errorf("small %+v", r)
	}
	if renderDPI(dc) != 600 || renderDPI(deviceCaps{dpiX: 1200, dpiY: 2400}) != MaxDPI {
		t.Error("render dpi")
	}

	dst := rect{0, -120, 5100, 6600}
	bs := bands(3300, dst, 256)
	y := dst.y
	rows := 0
	for _, b := range bs {
		if b.dy != y || b.dh <= 0 {
			t.Fatalf("band gap at %+v (want dy %d)", b, y)
		}
		y += b.dh
		rows += b.y1 - b.y0
	}
	if y != dst.y+dst.h || rows != 3300 {
		t.Errorf("bands end at %d rows %d", y, rows)
	}
	if bands(0, dst, 256) != nil || bands(10, dst, 0) != nil {
		t.Error("degenerate bands")
	}
}

func TestToBGRAndHeader(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	buf := toBGR(img.Pix, img.Stride, 3, 1, 2, nil)
	if len(buf) != dibStride(3) || dibStride(3) != 12 {
		t.Fatalf("len %d", len(buf))
	}
	// row 1 starts at Pix[12]: R=12 G=13 B=14
	if buf[0] != 14 || buf[1] != 13 || buf[2] != 12 || buf[9] != 0 {
		t.Errorf("bgr %v", buf)
	}
	h := bitmapInfoHeader(3, 2)
	if int32(binary.LittleEndian.Uint32(h[8:])) != -2 || binary.LittleEndian.Uint16(h[14:]) != 24 {
		t.Errorf("header %v", h)
	}
}

func TestDocName(t *testing.T) {
	if got := docName("a\x00b\x1bc\u0085d"); got != "a b c d" {
		t.Errorf("%q", got)
	}
	if docName("  ") != "Untitled" {
		t.Error("empty")
	}
	if n := len([]rune(docName(strings.Repeat("é", 1000)))); n != 200 {
		t.Errorf("len %d", n)
	}
}

func TestMatchPaper(t *testing.T) {
	p := &Printer{Papers: []Paper{{Name: "A4", ID: 9, W: 210, H: 297}}}
	if pp, ok := matchPaper(p, 297.4, 210.2); !ok || pp.ID != 9 {
		t.Error("landscape A4 not matched")
	}
	if _, ok := matchPaper(p, 216, 279); ok {
		t.Error("letter matched A4")
	}
	if _, ok := matchPaper(nil, 1, 1); ok {
		t.Error("nil printer")
	}
}

func FuzzCapabilityBuffers(f *testing.F) {
	f.Add([]byte{1, 0, 9, 0}, []byte("A\x00"), []byte{0x6f, 8, 0, 0, 0xea, 0x0a, 0, 0}, 2)
	f.Fuzz(func(t *testing.T, ids, names, sizes []byte, n int) {
		if n < 0 || n > 10000 {
			return
		}
		ps := buildPapers(parseWords(ids, n), parseNames(names, n, 64), parsePoints(sizes, n))
		if len(ps) > maxPapers {
			t.Fatal("too many papers")
		}
		for _, p := range ps {
			if p.W > p.H || p.W < 10 || p.H > 10000 || len([]rune(p.Name)) > maxNameRunes+20 {
				t.Fatalf("bad paper %+v", p)
			}
		}
		_ = buildResolutions(parsePoints(sizes, n))
		_ = buildBins(parseWords(ids, n), parseNames(names, n, 24))
		if validDevmode(sizes) {
			devmode(sizes).apply(JobOptions{Copies: n, PaperW: 100, PaperH: 100, DPI: n}, &Printer{Papers: ps})
		}
	})
}
