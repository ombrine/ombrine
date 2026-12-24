package text

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"browser/gfx"
	"browser/internal/geom"

	"golang.org/x/image/font/gofont/goregular"
)

// bigSbixFont returns a plain sfnt (Go Regular renamed to family) with an
// sbix table holding a red 16x16 PNG for glyph g at 20 ppem, the table
// last in the file so that growTable can declare it larger than it is.
func bigSbixFont(t *testing.T, family string, g GlyphID) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	var pb bytes.Buffer
	if err := png.Encode(&pb, img); err != nil {
		t.Fatal(err)
	}
	src := renamed(t, goregular.TTF, family, "Regular")
	f, err := newSFNTFace(src, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	n := f.numGlyphs()
	// sbix: header, one strike at 12 (ppem 20), one PNG record for g
	var sb []byte
	sb = binary.BigEndian.AppendUint16(sb, 1)
	sb = binary.BigEndian.AppendUint16(sb, 1)
	sb = binary.BigEndian.AppendUint32(sb, 1)
	sb = binary.BigEndian.AppendUint32(sb, 12)
	strike := binary.BigEndian.AppendUint16(nil, 20)
	strike = binary.BigEndian.AppendUint16(strike, 72)
	dataStart := 4 + 4*(n+1)
	rec := binary.BigEndian.AppendUint16(nil, 0)
	rec = binary.BigEndian.AppendUint16(rec, 0xFFFC) // originOffsetY -4
	rec = append(rec, "png "...)
	rec = append(rec, pb.Bytes()...)
	for i := 0; i <= n; i++ {
		o := dataStart
		if i > int(g) {
			o += len(rec)
		}
		strike = binary.BigEndian.AppendUint32(strike, uint32(o))
	}
	strike = append(strike, rec...)
	sb = append(sb, strike...)

	d, err := openDir(bytes.NewReader(src), int64(len(src)), 0)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string][]byte{"sbix": sb}
	for tag := range d.tables {
		if tag > "sbix" {
			t.Fatalf("table %q would follow sbix", tag)
		}
		b, err := d.table(tag, len(src))
		if err != nil {
			t.Fatal(err)
		}
		tables[tag] = b
	}
	return buildSFNT(0x00010000, tables)
}

// growTable declares the table tag of the sfnt at dirOff in b to be
// newLen bytes long (it must be the last table) and returns the file size
// that makes the declaration valid.
func growTable(t *testing.T, b []byte, dirOff int, tag string, newLen uint32) int64 {
	t.Helper()
	n := int(binary.BigEndian.Uint16(b[dirOff+4:]))
	for i := 0; i < n; i++ {
		r := b[dirOff+12+16*i:]
		if string(r[:4]) == tag {
			binary.BigEndian.PutUint32(r[12:], newLen)
			return int64(binary.BigEndian.Uint32(r[8:])) + int64(newLen)
		}
	}
	t.Fatalf("no %s table", tag)
	return 0
}

// writeSparse writes b to path and extends the file to size (a sparse
// tail on most file systems).
func writeSparse(t *testing.T, path string, b []byte, size int64) {
	t.Helper()
	writeFile(t, path, b)
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

// TestLazySystemColorFont: a system color font larger than maxFontBytes
// (Apple Color Emoji is 192 MB, nearly all sbix) is loaded with its sbix
// table left in the file and read per glyph; plain and collection files.
func TestLazySystemColorFont(t *testing.T) {
	gA, ok := goOnlyDB().Match([]string{"Go"}, 400, StyleNormal, 100).GlyphIndex('A')
	if !ok {
		t.Fatal("no glyph for A")
	}
	dir := t.TempDir()
	plain := bigSbixFont(t, "Big Emoji", gA)
	size := growTable(t, plain, 0, "sbix", maxFontBytes+(1<<20))
	writeSparse(t, filepath.Join(dir, "big.ttf"), plain, size)

	coll := buildTTC(bigSbixFont(t, "Big Emoji Coll", gA))
	csize := growTable(t, coll, int(binary.BigEndian.Uint32(coll[12:])), "sbix", maxFontBytes+(2<<20))
	writeSparse(t, filepath.Join(dir, "big.ttc"), coll, csize)

	db := NewFontDB()
	db.SetSystemFontDirs([]string{dir})
	for _, fam := range []string{"Big Emoji", "Big Emoji Coll"} {
		f := db.Match([]string{fam}, 400, StyleNormal, 100)
		if f.Family() != fam {
			t.Fatalf("Match(%q) → %q", fam, f.Family())
		}
		sf, ok := baseFace(f).(*sfntFace)
		if !ok || sf.lazy == nil || !sf.lazy.has("sbix") {
			t.Fatalf("%s: not loaded with a lazy sbix table", fam)
		}
		if len(sf.data) > 1<<20 {
			t.Errorf("%s: %d bytes resident", fam, len(sf.data))
		}
		if !isColorFace(f) {
			t.Errorf("%s: not a color face", fam)
		}
		g, _ := f.GlyphIndex('A')
		if !IsColorGlyph(f, g) {
			t.Fatalf("%s: glyph A is not a color glyph", fam)
		}
		if gb, _ := f.GlyphIndex('B'); IsColorGlyph(f, gb) {
			t.Errorf("%s: glyph B is a color glyph", fam)
		}
		for pass := 0; pass < 2; pass++ { // the second draw hits the caches
			c, img := whiteCanvas(60, 60)
			DrawText(c, Glyphs{{Face: f, ID: g, Size: 20}}, geom.Pt(10, 40), gfx.SolidRGBA(0, 0, 255, 255))
			red := 0
			for y := 0; y < 60; y++ {
				for x := 0; x < 60; x++ {
					if p := px(img, x, y); p.R > 200 && p.G < 60 && p.B < 60 {
						red++
					}
				}
			}
			if red < 200 {
				t.Errorf("%s pass %d: %d red pixels, want the 16x16 bitmap", fam, pass, red)
			}
		}
	}
}

// TestWebFontCapUnchanged: the in-memory limit still rejects fonts over
// maxFontBytes that do not come from the system font scan.
func TestWebFontCapUnchanged(t *testing.T) {
	gA, _ := goOnlyDB().Match([]string{"Go"}, 400, StyleNormal, 100).GlyphIndex('A')
	b := bigSbixFont(t, "Web Big", gA)
	size := growTable(t, b, 0, "sbix", maxFontBytes)
	big := make([]byte, size)
	copy(big, b)
	if _, err := newSFNTFace(big, 0, nil); err == nil {
		t.Error("newSFNTFace accepted a font over maxFontBytes")
	}
	if _, err := goOnlyDB().AddWebFont("Web Big", big, WebFontDescriptor{}); err == nil {
		t.Error("AddWebFont accepted a font over maxFontBytes")
	}
	// the lazy path is for system faces only
	dir := t.TempDir()
	path := filepath.Join(dir, "big.ttf")
	writeSparse(t, path, b, size)
	if _, _, _, err := readFaceData(&faceEntry{path: path, size: size, extract: true, origin: 2}); err == nil {
		t.Error("non-system entry loaded lazily")
	}
}

// TestLazyFontTruncated: a lazily read font file that shrinks while in
// use gives missing glyphs, not a crash.
func TestLazyFontTruncated(t *testing.T) {
	gA, _ := goOnlyDB().Match([]string{"Go"}, 400, StyleNormal, 100).GlyphIndex('A')
	dir := t.TempDir()
	path := filepath.Join(dir, "big.ttf")
	b := bigSbixFont(t, "Shrinking Emoji", gA)
	size := growTable(t, b, 0, "sbix", maxFontBytes+(1<<20))
	writeSparse(t, path, b, size)
	db := NewFontDB()
	db.SetSystemFontDirs([]string{dir})
	f := db.Match([]string{"Shrinking Emoji"}, 400, StyleNormal, 100)
	if f.Family() != "Shrinking Emoji" {
		t.Fatalf("Match → %q", f.Family())
	}
	g, _ := f.GlyphIndex('A')
	if !IsColorGlyph(f, g) { // loads the face and the sbix strike offsets
		t.Fatal("glyph A is not a color glyph")
	}
	if err := os.Truncate(path, 1000); err != nil {
		t.Fatal(err)
	}
	c, _ := whiteCanvas(40, 40)
	DrawText(c, Glyphs{{Face: f, ID: g, Size: 20}}, geom.Pt(5, 30), gfx.SolidRGBA(0, 0, 0, 255))
}

// TestAppleEmojiShift: sbix bitmaps of Apple Color Emoji are drawn
// appleEmojiShift em lower than the font's data places them (CoreText's
// placement), those of other sbix fonts where the data says.
func TestAppleEmojiShift(t *testing.T) {
	gA, ok := goOnlyDB().Match([]string{"Go"}, 400, StyleNormal, 100).GlyphIndex('A')
	if !ok {
		t.Fatal("no glyph for A")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "apple.ttf"), bigSbixFont(t, "Apple Color Emoji", gA))
	writeFile(t, filepath.Join(dir, "other.ttf"), bigSbixFont(t, "Other Emoji", gA))
	db := NewFontDB()
	db.SetSystemFontDirs([]string{dir})
	top := func(fam string) int {
		f := db.Match([]string{fam}, 400, StyleNormal, 100)
		if f.Family() != fam {
			t.Fatalf("Match(%q) → %q", fam, f.Family())
		}
		g, _ := f.GlyphIndex('A')
		c, img := whiteCanvas(80, 80)
		DrawText(c, Glyphs{{Face: f, ID: g, Size: 40}}, geom.Pt(10, 50), gfx.SolidRGBA(0, 0, 255, 255))
		for y := 0; y < 80; y++ {
			for x := 0; x < 80; x++ {
				if p := px(img, x, y); p.R > 200 && p.G < 60 && p.B < 60 {
					return y
				}
			}
		}
		t.Fatalf("%s: bitmap not drawn", fam)
		return 0
	}
	a, o := top("Apple Color Emoji"), top("Other Emoji")
	if d := a - o; d < 4 || d > 6 { // 0.125 em at 40 px = 5 px
		t.Errorf("Apple Color Emoji drawn %d px lower than another sbix font, want 5", d)
	}
}
