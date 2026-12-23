package pdffont

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/gfx/text/sfnt"
)

// TestDevDumpType1 writes glyph outlines of the Type 1 font named by
// $PDFFONT_T1_DUMP to $PDFFONT_DUMP_OUT in a line format shared with a
// dev-only fontTools script (outline oracle). Skipped normally.
func TestDevDumpType1(t *testing.T) {
	path, out := os.Getenv("PDFFONT_T1_DUMP"), os.Getenv("PDFFONT_DUMP_OUT")
	if path == "" || out == "" {
		t.Skip("dev only")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ParseType1(data)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, n := range f.GlyphNames() {
		segs, _, err := f.Glyph(n)
		if err != nil {
			fmt.Fprintf(&b, "%s ERR %v\n", n, err)
			continue
		}
		fmt.Fprintf(&b, "%s %s\n", n, devSegStr(segs))
	}
	os.WriteFile(out, []byte(b.String()), 0o644)
}

func devNum(v float64) string {
	v = math.Round(v*1e4) / 1e4
	if v == math.Trunc(v) {
		return strconv.Itoa(int(v))
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func devSegStr(segs []sfnt.Segment) string {
	var parts []string
	for _, s := range segs {
		a := s.Args
		switch s.Op {
		case sfnt.SegMoveTo:
			parts = append(parts, "M"+devNum(a[0].X)+","+devNum(a[0].Y))
		case sfnt.SegLineTo:
			parts = append(parts, "L"+devNum(a[0].X)+","+devNum(a[0].Y))
		case sfnt.SegQuadTo:
			parts = append(parts, "Q"+devNum(a[0].X)+","+devNum(a[0].Y)+","+devNum(a[1].X)+","+devNum(a[1].Y))
		case sfnt.SegCubeTo:
			parts = append(parts, "C"+devNum(a[0].X)+","+devNum(a[0].Y)+","+devNum(a[1].X)+","+devNum(a[1].Y)+","+devNum(a[2].X)+","+devNum(a[2].Y))
		}
	}
	return strings.Join(parts, " ")
}

// TestDevCorpusTiming times the fuzz bodies over a go fuzz cache
// directory ($PDFFONT_CORPUS, files in "go test fuzz v1" format) and
// $PDFFONT_CORPUS_KIND (type1, cff, truetype). Skipped normally.
func TestDevCorpusTiming(t *testing.T) {
	dir, kind := os.Getenv("PDFFONT_CORPUS"), os.Getenv("PDFFONT_CORPUS_KIND")
	if dir == "" {
		t.Skip("dev only")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		raw, err := os.ReadFile(dir + "/" + e.Name())
		if err != nil {
			continue
		}
		lines := strings.SplitN(string(raw), "\n", 2)
		if len(lines) < 2 {
			continue
		}
		lit := strings.TrimSpace(lines[1])
		lit = strings.TrimSuffix(strings.TrimPrefix(lit, "[]byte("), ")")
		s, err := strconv.Unquote(lit)
		if err != nil {
			t.Logf("%s: %v", e.Name(), err)
			continue
		}
		data := []byte(s)
		start := time.Now()
		switch kind {
		case "cff":
			if c, err := ParseCFF(data); err == nil {
				for g := 0; g < min(c.NumGlyphs(), maxFuzzGlyphs); g++ {
					c.Glyph(g)
					c.GlyphByName(c.GlyphName(g))
				}
			}
		case "truetype":
			if tt, err := ParseTrueType(data); err == nil {
				for g := 0; g < min(tt.NumGlyphs(), maxFuzzGlyphs); g++ {
					tt.Glyph(g)
					tt.GlyphByName(tt.GlyphName(g))
				}
			}
		default:
			if ft, err := ParseType1(data); err == nil {
				for i, n := range ft.GlyphNames() {
					if i >= maxFuzzGlyphs {
						break
					}
					ft.Glyph(n)
				}
			}
		}
		if d := time.Since(start); d > 20*time.Millisecond {
			t.Logf("%s: %d bytes, %v", e.Name(), len(data), d)
		}
		n++
	}
	t.Logf("%d inputs", n)
}
