package woff

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

func read(t testing.TB, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// safeParse wraps sfnt parsing (and any glyph access) with recover.
func safeParse(b []byte) (f *sfnt.Font, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("sfnt panic: %v", r)
		}
	}()
	return sfnt.Parse(b)
}

func outlines(f *sfnt.Font, g int) (segs sfnt.Segments, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("sfnt panic: %v", r)
		}
	}()
	var buf sfnt.Buffer
	s, err := f.LoadGlyph(&buf, sfnt.GlyphIndex(g), fixed.I(int(f.UnitsPerEm())), nil)
	return append(sfnt.Segments(nil), s...), err
}

func sameOutlines(t *testing.T, name string, got, want *sfnt.Font) {
	t.Helper()
	if got.NumGlyphs() != want.NumGlyphs() {
		t.Fatalf("%s: NumGlyphs %d want %d", name, got.NumGlyphs(), want.NumGlyphs())
	}
	var buf sfnt.Buffer
	for g := 0; g < want.NumGlyphs(); g++ {
		a, err1 := outlines(got, g)
		b, err2 := outlines(want, g)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("%s glyph %d: errors differ: %v vs %v", name, g, err1, err2)
		}
		if len(a) != len(b) {
			t.Fatalf("%s glyph %d: %d segments, want %d", name, g, len(a), len(b))
		}
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("%s glyph %d seg %d differs", name, g, i)
			}
		}
		adv1, e1 := got.GlyphAdvance(&buf, sfnt.GlyphIndex(g), fixed.I(1000), 0)
		adv2, e2 := want.GlyphAdvance(&buf, sfnt.GlyphIndex(g), fixed.I(1000), 0)
		if adv1 != adv2 || (e1 == nil) != (e2 == nil) {
			t.Fatalf("%s glyph %d: advance %v want %v", name, g, adv1, adv2)
		}
	}
}

func decodeParse(t *testing.T, name string) *sfnt.Font {
	t.Helper()
	data := read(t, name)
	out, err := Decode(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	f, err := safeParse(out)
	if err != nil {
		t.Fatalf("%s: parse decoded: %v", name, err)
	}
	return f
}

func TestSignatures(t *testing.T) {
	if !IsWOFF(read(t, "goregular.woff")) || IsWOFF2(read(t, "goregular.woff")) {
		t.Error("woff signature")
	}
	if !IsWOFF2(read(t, "goregular.woff2")) || IsWOFF(read(t, "goregular.woff2")) {
		t.Error("woff2 signature")
	}
	out, err := Decode(goregular.TTF)
	if err != nil || !bytes.Equal(out, goregular.TTF) {
		t.Error("plain sfnt should pass through unchanged")
	}
	if _, err := Decode([]byte("hello world")); err == nil {
		t.Error("expected error for junk")
	}
}

func TestWOFF1GoRegular(t *testing.T) {
	want, _ := safeParse(goregular.TTF)
	sameOutlines(t, "goregular.woff", decodeParse(t, "goregular.woff"), want)
}

func TestWOFF2GoRegularGlyfTransform(t *testing.T) {
	want, _ := safeParse(goregular.TTF)
	sameOutlines(t, "goregular.woff2", decodeParse(t, "goregular.woff2"), want)
}

func TestWOFF2HmtxTransform(t *testing.T) {
	want, _ := safeParse(gomono.TTF)
	sameOutlines(t, "gomono-hmtx.woff2", decodeParse(t, "gomono-hmtx.woff2"), want)
}

func TestWOFF2CFFMatchesWOFF1(t *testing.T) {
	a := decodeParse(t, "ComicNeue-Regular.woff2")
	b := decodeParse(t, "ComicNeue-Regular.woff")
	sameOutlines(t, "ComicNeue", a, b)
}

func TestWOFF2RealWorld(t *testing.T) {
	for _, name := range []string{"fontawesome-webfont.woff2", "mjx-ncm-zero.woff2"} {
		f := decodeParse(t, name)
		if f.NumGlyphs() < 1 {
			t.Errorf("%s: no glyphs", name)
		}
		for g := 0; g < f.NumGlyphs(); g++ {
			if _, err := outlines(f, g); err != nil {
				t.Errorf("%s glyph %d: %v", name, g, err)
				break
			}
		}
	}
}

func TestWOFF2Collection(t *testing.T) {
	out, err := Decode(read(t, "gocollection.woff2"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := sfnt.ParseCollection(out)
	if err != nil {
		t.Fatal(err)
	}
	if c.NumFonts() != 2 {
		t.Fatalf("NumFonts %d", c.NumFonts())
	}
	for i, ttf := range [][]byte{gobold.TTF, goitalic.TTF} {
		got, err := c.Font(i)
		if err != nil {
			t.Fatal(err)
		}
		want, _ := safeParse(ttf)
		sameOutlines(t, fmt.Sprintf("collection font %d", i), got, want)
	}
}

func TestChecksums(t *testing.T) {
	out, err := Decode(read(t, "goregular.woff2"))
	if err != nil {
		t.Fatal(err)
	}
	if s := calcChecksum(out); s != 0xB1B0AFBA {
		t.Errorf("whole-file checksum %#x, want 0xB1B0AFBA", s)
	}
}

func TestLimits(t *testing.T) {
	old := MaxDecodedSize
	defer func() { MaxDecodedSize = old }()
	MaxDecodedSize = 10000
	for _, name := range []string{"goregular.woff", "goregular.woff2", "gocollection.woff2"} {
		if _, err := Decode(read(t, name)); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: got %v, want ErrTooLarge", name, err)
		}
	}
}

func TestTruncatedAndCorrupt(t *testing.T) {
	for _, name := range []string{"goregular.woff", "goregular.woff2", "gomono-hmtx.woff2", "ComicNeue-Regular.woff2", "gocollection.woff2"} {
		data := read(t, name)
		for _, cut := range []int{0, 4, 20, 47, 100, len(data) / 2, len(data) - 1} {
			if cut > len(data) {
				continue
			}
			if _, err := Decode(data[:cut]); err == nil {
				t.Errorf("%s cut at %d: expected error", name, cut)
			}
		}
		// Flip bytes throughout; must never panic (Decode recovers, but we
		// also want no hangs), and results must parse or error.
		for i := 48; i < len(data); i += len(data)/50 + 1 {
			c := append([]byte(nil), data...)
			c[i] ^= 0xA5
			if out, err := Decode(c); err == nil {
				safeParse(out)
			}
		}
	}
}

func FuzzDecode(f *testing.F) {
	for _, name := range []string{"goregular.woff2", "mjx-ncm-zero.woff2", "ComicNeue-Regular.woff"} {
		f.Add(read(f, name))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		old := MaxDecodedSize
		MaxDecodedSize = 4 << 20
		defer func() { MaxDecodedSize = old }()
		if len(data) >= 12 && (IsWOFF(data) || IsWOFF2(data)) {
			// Fix up the length field so mutations reach the table parsers.
			data = append([]byte(nil), data...)
			binary.BigEndian.PutUint32(data[8:], uint32(len(data)))
		}
		out, err := Decode(data)
		if err == nil {
			safeParse(out)
		} else if strings.Contains(err.Error(), "internal:") {
			t.Fatalf("recovered panic: %v", err)
		}
	})
}

// transformedGlyf extracts the transformed glyf table from a single-font
// WOFF2 file (test helper for fuzzing the reconstruction directly).
func transformedGlyf(t testing.TB, data []byte) []byte {
	r := &reader{b: data, p: 12}
	n := int(r.u16())
	r.p = 20
	comp := int(r.u32())
	r.p = 48
	var off, glyfOff, glyfLen int
	for i := 0; i < n; i++ {
		fl := r.u8()
		tag := ""
		if fl&63 == 63 {
			tag = string(r.bytes(4))
		} else {
			tag = knownTags[fl&63]
		}
		orig := int(r.base128())
		l := orig
		ver := fl >> 6
		if (tag == "glyf" || tag == "loca") && ver == 0 || tag == "hmtx" && ver == 1 {
			l = int(r.base128())
		}
		if tag == "glyf" {
			glyfOff, glyfLen = off, l
		}
		off += l
	}
	stream, err := brotliDecodeForTest(data[r.p:r.p+comp], off)
	if err != nil || r.err {
		t.Fatal(err)
	}
	return stream[glyfOff : glyfOff+glyfLen]
}

func FuzzReconstructGlyf(f *testing.F) {
	f.Add(transformedGlyf(f, read(f, "mjx-ncm-zero.woff2")))
	f.Fuzz(func(t *testing.T, data []byte) {
		old := MaxDecodedSize
		MaxDecodedSize = 4 << 20
		defer func() { MaxDecodedSize = old }()
		reconstructGlyf(data, MaxDecodedSize) // must not panic
	})
}
