package sfnt

import (
	"os"
	"testing"

	xsfnt "golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"golang.org/x/image/font/gofont/goregular"
)

// Benchmarks against golang.org/x/image/font/sfnt:
//
//	go test ./gfx/text/sfnt -run X -bench . -benchmem
var benchFonts = []struct{ name, path string }{
	{"goregular", ""},
	{"DejaVuSans", "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"},
	{"NimbusSans-CFF", "/usr/share/fonts/opentype/urw-base35/NimbusSans-Regular.otf"},
	{"NotoSansCJK-CID", "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"},
}

func benchData(b *testing.B, path string) []byte {
	if path == "" {
		return goregular.TTF
	}
	d, err := os.ReadFile(path)
	if err != nil {
		b.Skip(err)
	}
	return d
}

func xParseBench(data []byte) (*xsfnt.Font, error) {
	if IsCollection(data) {
		c, err := xsfnt.ParseCollection(data)
		if err != nil {
			return nil, err
		}
		return c.Font(0)
	}
	return xsfnt.Parse(data)
}

func BenchmarkParse(b *testing.B) {
	for _, bf := range benchFonts {
		data := benchData(b, bf.path)
		b.Run(bf.name+"/ours", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := Parse(data); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(bf.name+"/ximage", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := xParseBench(data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkOutline loads every glyph once per iteration; ns/op divided by
// the glyph count gives the per-glyph cost (reported as ns/glyph).
func BenchmarkOutline(b *testing.B) {
	for _, bf := range benchFonts {
		data := benchData(b, bf.path)
		f, err := Parse(data)
		if err != nil {
			b.Fatal(err)
		}
		xf, err := xParseBench(data)
		if err != nil {
			b.Fatal(err)
		}
		n := min(f.NumGlyphs(), 4000)
		b.Run(bf.name+"/ours", func(b *testing.B) {
			var buf Buffer
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for g := 0; g < n; g++ {
					f.LoadGlyph(&buf, GlyphID(g))
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/glyph")
		})
		b.Run(bf.name+"/ximage", func(b *testing.B) {
			var buf xsfnt.Buffer
			ppem := fixed.Int26_6(f.UnitsPerEm())
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for g := 0; g < n; g++ {
					xf.LoadGlyph(&buf, xsfnt.GlyphIndex(g), ppem, nil)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/glyph")
		})
	}
}

func BenchmarkCmap(b *testing.B) {
	data := benchData(b, "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf")
	f, _ := Parse(data)
	xf, _ := xsfnt.Parse(data)
	b.Run("ours", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			f.GlyphIndex(rune(i & 0xFFFF))
		}
	})
	b.Run("ximage", func(b *testing.B) {
		var buf xsfnt.Buffer
		for i := 0; i < b.N; i++ {
			xf.GlyphIndex(&buf, rune(i&0xFFFF))
		}
	})
}
