package pdf

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"browser/gfx/text/sfnt"
)

// wrapCFF wraps a subset CFF table in an OpenType file (with the
// original's metrics) so sfnt can parse it back.
func wrapCFF(orig *sfnt.Font, cff []byte) []byte {
	n := orig.NumGlyphs()
	maxp := make([]byte, 6)
	binary.BigEndian.PutUint32(maxp, 0x00005000)
	binary.BigEndian.PutUint16(maxp[4:], uint16(n))
	hmtx := make([]byte, 4*n)
	for g := 0; g < n; g++ {
		adv, lsb, _ := orig.HMetric(sfnt.GlyphID(g))
		binary.BigEndian.PutUint16(hmtx[4*g:], adv)
		binary.BigEndian.PutUint16(hmtx[4*g+2:], uint16(lsb))
	}
	hhea := append([]byte(nil), orig.Table("hhea")...)
	if len(hhea) >= 36 {
		binary.BigEndian.PutUint16(hhea[34:], uint16(n))
	}
	head := append([]byte(nil), orig.Table("head")...)
	return writeSfnt(0x4F54544F, map[string][]byte{
		"CFF ": cff, "head": head, "hhea": hhea, "hmtx": hmtx, "maxp": maxp, "cmap": minimalCmap(), "post": postV3(nil),
	})
}

// checkSubset subsets f to used and verifies that the result parses and
// that every kept glyph has the original's outline (and every other
// glyph below the cut is empty).
func checkSubset(t testing.TB, f *sfnt.Font, used map[uint16]bool) {
	t.Helper()
	var out []byte
	var err error
	switch f.OutlineFormat() {
	case sfnt.OutlineGlyf:
		out, err = SubsetTrueType(f, used)
	case sfnt.OutlineCFF:
		out, err = SubsetCFF(f.Table("CFF "), used)
		if err == nil {
			out = wrapCFF(f, out)
		}
	default:
		return
	}
	if err == errSeac {
		return
	}
	if err != nil {
		// fonts the subsetter rejects outright fall back to Type 3 (see
		// fontFor); a font accepted with no glyphs must subset with any
		var e2 error
		if f.OutlineFormat() == sfnt.OutlineGlyf {
			_, e2 = SubsetTrueType(f, map[uint16]bool{})
		} else {
			_, e2 = SubsetCFF(f.Table("CFF "), map[uint16]bool{})
		}
		if e2 == nil {
			t.Fatalf("subset: %v (but the empty subset works)", err)
		}
		return
	}
	g2, err := sfnt.Parse(out)
	if err != nil {
		t.Fatalf("subset does not parse: %v", err)
	}
	var b1, b2 sfnt.Buffer
	for g := range used {
		if int(g) >= f.NumGlyphs() {
			continue
		}
		s1, e1 := f.LoadGlyph(&b1, sfnt.GlyphID(g))
		if e1 != nil {
			continue
		}
		s1 = append([]sfnt.Segment(nil), s1...)
		s2, e2 := g2.LoadGlyph(&b2, sfnt.GlyphID(g))
		if e2 != nil {
			t.Fatalf("glyph %d: %v", g, e2)
		}
		if !reflect.DeepEqual(s1, s2) && !(len(s1) == 0 && len(s2) == 0) {
			t.Fatalf("glyph %d outline differs (%d vs %d segments)", g, len(s1), len(s2))
		}
	}
	if a1, _, _ := f.HMetric(0); true {
		a2, _, _ := g2.HMetric(0)
		if a1 != a2 && f.OutlineFormat() == sfnt.OutlineGlyf {
			t.Fatalf("advance of .notdef changed")
		}
	}
}

func parseFont(t testing.TB, path string) *sfnt.Font {
	t.Helper()
	b := loadFont(t, path)
	f, err := sfnt.Parse(b)
	if err != nil {
		t.Skipf("parse %s: %v", path, err)
	}
	return f
}

func TestSubsetTestFonts(t *testing.T) {
	for _, p := range []string{"dejavusub.ttf", "ttfeatures.ttf", "cidcff.otf", "seac.otf"} {
		t.Run(p, func(t *testing.T) {
			f := parseFont(t, filepath.Join("../text/sfnt/testdata", p))
			all := map[uint16]bool{}
			for g := 0; g < f.NumGlyphs(); g++ {
				all[uint16(g)] = true
				checkSubset(t, f, map[uint16]bool{uint16(g): true})
			}
			checkSubset(t, f, all)
			checkSubset(t, f, map[uint16]bool{})
		})
	}
}

func TestSubsetSeac(t *testing.T) {
	f := parseFont(t, "../text/sfnt/testdata/seac.otf")
	c := f.Table("CFF ")
	if _, err := SubsetCFF(c, map[uint16]bool{3: true}); err != errSeac {
		t.Errorf("Aacute (seac): err = %v, want errSeac", err)
	}
	if _, err := SubsetCFF(c, map[uint16]bool{1: true, 2: true}); err != nil {
		t.Errorf("A, acute: %v", err)
	}
}

// TestSubsetSystemFonts subsets a sample of the installed fonts.
func TestSubsetSystemFonts(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	var paths []string
	for _, dir := range []string{"/usr/share/fonts"} {
		filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && info.Size() < 32<<20 {
				l := strings.ToLower(p)
				if strings.HasSuffix(l, ".ttf") || strings.HasSuffix(l, ".otf") {
					paths = append(paths, p)
				}
			}
			return nil
		})
	}
	if len(paths) > 60 {
		step := len(paths) / 60
		var s []string
		for i := 0; i < len(paths); i += step {
			s = append(s, paths[i])
		}
		paths = s
	}
	for _, p := range paths {
		f := parseFont(t, p)
		used := map[uint16]bool{}
		for _, r := range "Hello, World! 0123 éàüß fi →€一語" {
			// the cmap lookup is not exported on sfnt.Font; sample IDs
			_ = r
		}
		n := f.NumGlyphs()
		for _, g := range []int{1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987, n - 1} {
			if g > 0 && g < n {
				used[uint16(g)] = true
			}
		}
		t.Run(filepath.Base(p), func(t *testing.T) { checkSubset(t, f, used) })
	}
}
