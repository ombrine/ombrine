package text

import (
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func requireFamily(t testing.TB, db *FontDB, fam string) Face {
	f := db.Match([]string{fam}, 400, StyleNormal, 100)
	if f == nil || !strings.EqualFold(baseFace(f).Family(), fam) {
		t.Skipf("%s not installed", fam)
	}
	return f
}

func TestUTF16Helpers(t *testing.T) {
	s := "a😀é\u0301b"
	cases := []struct{ b, u int }{{0, 0}, {1, 1}, {5, 3}, {7, 4}, {9, 5}, {10, 6}}
	for _, c := range cases {
		if got := UTF16Offset(s, c.b); got != c.u {
			t.Errorf("UTF16Offset(%d)=%d want %d", c.b, got, c.u)
		}
		if got := ByteOffset(s, c.u); got != c.b {
			t.Errorf("ByteOffset(%d)=%d want %d", c.u, got, c.b)
		}
	}
	if UTF16Offset(s, 3) != 1 || ByteOffset(s, 2) != 1 || UTF16Offset(s, -4) != 0 || ByteOffset(s, 99) != len(s) {
		t.Error("mid-sequence or clamped offsets")
	}
	gs := Glyphs{{Cluster: 0}, {Cluster: 1}, {Cluster: 5}, {Cluster: 9}, {Cluster: 400}}
	got := gs.UTF16Clusters(s)
	want := []int{0, 1, 3, 5, 6}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("UTF16Clusters = %v want %v", got, want)
		}
	}
}

func monotonic(gs Glyphs, rtl bool) bool {
	for i := 1; i < len(gs); i++ {
		if (!rtl && gs[i].Cluster < gs[i-1].Cluster) || (rtl && gs[i].Cluster > gs[i-1].Cluster) {
			return false
		}
	}
	return true
}

// TestShapeEmojiSegmentation: emoji sequences are one cluster drawn from
// the color emoji font; text presentation stays in the text font.
func TestShapeEmojiSegmentation(t *testing.T) {
	db := NewFontDB()
	sans := requireFamily(t, db, "DejaVu Sans")
	requireFamily(t, db, "Noto Color Emoji")
	cases := []struct {
		s      string
		glyphs int
		emoji  bool
	}{
		{"😀", 1, true},
		{"👍🏽", 1, true},              // skin tone modifier
		{"👨\u200d👩\u200d👧", 1, true}, // ZWJ family
		{"🏳\uFE0F\u200d🌈", 1, true},  // ZWJ with VS16
		{"🇫🇷", 1, true},              // regional indicator pair
		{"1\uFE0F\u20E3", 1, true},   // keycap
		{"\u2764\uFE0F", 1, true},    // VS16 → emoji presentation
		{"\u2764", 1, false},         // text-default
		{"\u263A\uFE0E", 1, false},   // VS15 → text presentation
	}
	for _, c := range cases {
		gs := Shape(sans, 20, c.s, ShapeOptions{})
		if len(gs) != c.glyphs {
			t.Errorf("%+q: %d glyphs, want %d", c.s, len(gs), c.glyphs)
			continue
		}
		if got := isColorFace(gs[0].Face); got != c.emoji {
			t.Errorf("%+q: color face %v (%s), want %v", c.s, got, gs[0].Face.Family(), c.emoji)
		}
		if gs[0].Cluster != 0 {
			t.Errorf("%+q: cluster %d", c.s, gs[0].Cluster)
		}
	}
	// two flags are two clusters; spaces around emoji stay in the text font
	gs := Shape(sans, 20, "a 🇫🇷🇩🇪 b", ShapeOptions{})
	if len(gs) != 6 || gs[3].Cluster != 10 {
		t.Fatalf("flags: %+v", gs)
	}
	for _, i := range []int{1, 4} {
		if isColorFace(gs[i].Face) {
			t.Errorf("space %d shaped with the emoji font", i)
		}
	}
}

// TestShapeEmojiAfterIndic: an emoji cluster after Indic text is shaped
// as Common script with the emoji font (a ZWJ sequence stays one glyph, a
// flag is one glyph, not the letters of its regional indicators).
func TestShapeEmojiAfterIndic(t *testing.T) {
	db := NewFontDB()
	requireFamily(t, db, "Noto Color Emoji")
	tested := 0
	for _, fam := range []string{"FreeSerif", "Noto Sans Bengali", "Noto Sans Devanagari", "DejaVu Sans"} {
		face := db.Match([]string{fam}, 400, StyleNormal, 100)
		if !strings.EqualFold(baseFace(face).Family(), fam) {
			continue
		}
		tested++
		for _, prefix := range []string{"हिन्दी ", "বাংলা "} {
			s := prefix + "👩🏽\u200d💻 🇯🇵"
			gs := Shape(face, 20, s, ShapeOptions{})
			var color []Glyph
			for _, g := range gs {
				if g.Cluster >= len(prefix) && isColorFace(g.Face) {
					color = append(color, g)
				}
			}
			if len(color) != 2 {
				t.Errorf("%s %+q: %d color glyphs after the Indic text, want 2 (%+v)", fam, s, len(color), gs)
			}
		}
	}
	if tested == 0 {
		t.Skip("no Indic-capable font installed")
	}
}

// TestShapeSpaceAfterFallback: as in Blink, every cluster takes the first
// face of the chain that covers it, so spaces and digits after fallback
// text (Hebrew in a Latin-only font) use the primary font again.
func TestShapeSpaceAfterFallback(t *testing.T) {
	db := NewFontDB()
	mono := requireFamily(t, db, "DejaVu Sans Mono")
	s := "אבג 12 דה, ab"
	gs := Shape(mono, 20, s, ShapeOptions{})
	heb := 0
	for _, g := range gs {
		r, _ := utf8.DecodeRuneInString(s[g.Cluster:])
		isHeb := r >= 0x590 && r <= 0x5FF
		primary := baseFace(g.Face).Family() == "DejaVu Sans Mono"
		if isHeb {
			heb++
			if primary {
				t.Skip("DejaVu Sans Mono covers Hebrew here")
			}
		} else if !primary {
			t.Errorf("%q at %d shaped with %s, want the primary DejaVu Sans Mono", r, g.Cluster, baseFace(g.Face).Family())
		}
	}
	if heb == 0 {
		t.Fatalf("no Hebrew glyphs in %+v", gs)
	}
}

// TestShapeComplexScripts checks script shaping through the public API:
// Arabic joins and is reversed into visual order, Devanagari reorders the
// i-matra, Hangul jamo compose; clusters stay monotonic.
func TestShapeComplexScripts(t *testing.T) {
	db := NewFontDB()
	sans := requireFamily(t, db, "DejaVu Sans")
	ar := Shape(sans, 20, "لا سلام", ShapeOptions{RTL: true})
	if !monotonic(ar, true) {
		t.Errorf("Arabic clusters not monotonic: %v", clustersOf(ar))
	}
	if len(ar) != 5 || ar[len(ar)-1].Cluster != 0 { // two lam-alef ligatures; the first is at the right end
		t.Errorf("Arabic: %d glyphs, clusters %v", len(ar), clustersOf(ar))
	}
	for i := 1; i < len(ar); i++ {
		if ar[i].X < ar[i-1].X {
			t.Errorf("RTL glyph X not increasing in visual order")
		}
	}
	if _, err := os.Stat("/usr/share/fonts/truetype/freefont/FreeSerif.ttf"); err == nil {
		serif := requireFamily(t, db, "FreeSerif")
		hi := Shape(serif, 20, "हिन्दी", ShapeOptions{})
		if !monotonic(hi, false) || len(hi) != 5 {
			t.Errorf("Devanagari: %d glyphs, clusters %v", len(hi), clustersOf(hi))
		}
		if i, ok := serif.GlyphIndex(0x093F); ok && hi[0].ID != i {
			t.Errorf("first glyph %d, want the reordered i-matra %d", hi[0].ID, i)
		}
	}
	if f := db.Match([]string{"Noto Sans CJK KR"}, 400, StyleNormal, 100); f != nil && strings.Contains(baseFace(f).Family(), "CJK") {
		ko := Shape(f, 20, "\u1112\u1161\u11AB", ShapeOptions{})
		pre := Shape(f, 20, "한", ShapeOptions{})
		if len(ko) != 1 || len(pre) != 1 || ko[0].ID != pre[0].ID {
			t.Errorf("jamo not composed: %d glyphs", len(ko))
		}
	}
}

func clustersOf(gs Glyphs) []int {
	var c []int
	for _, g := range gs {
		c = append(c, g.Cluster)
	}
	return c
}

// TestShapeFeatures: user features toggle ligatures and kerning.
func TestShapeFeatures(t *testing.T) {
	db := NewFontDB()
	sans := requireFamily(t, db, "DejaVu Sans")
	if n := len(Shape(sans, 20, "ffi", ShapeOptions{})); n != 1 {
		t.Errorf("ffi ligature: %d glyphs", n)
	}
	if n := len(Shape(sans, 20, "ffi", ShapeOptions{Features: []Feature{{"liga", 0}}})); n != 3 {
		t.Errorf("liga=0: %d glyphs", n)
	}
	k := Shape(sans, 20, "AV", ShapeOptions{}).Width()
	nk := Shape(sans, 20, "AV", ShapeOptions{Features: []Feature{{"kern", 0}}}).Width()
	if !(k < nk) {
		t.Errorf("kern: %v vs %v", k, nk)
	}
	// marks get GPOS offsets: q + tilde
	q := Shape(sans, 20, "q\u0303", ShapeOptions{})
	if len(q) != 2 || q[1].Advance != 0 || q[1].XOffset == 0 || q[1].Cluster != 0 {
		t.Errorf("mark positioning: %+v", q)
	}
}

// TestShapeHostileText: long, mark-heavy and mixed input shapes quickly
// without panics.
func TestShapeHostileText(t *testing.T) {
	db := NewFontDB()
	sans := requireFamily(t, db, "DejaVu Sans")
	inputs := []string{
		"a" + strings.Repeat("\u0301", 20000),
		strings.Repeat("\u200d", 5000) + strings.Repeat("🏽", 3000),
		strings.Repeat("🇫", 10001),
		strings.Repeat("क्", 5000),
		strings.Repeat("ل", 10000) + strings.Repeat("ا", 10),
		strings.Repeat("\uFE0F", 10000),
		strings.Repeat("\u1100\u1161\u11A8", 3000),
		"\xff\xfe\x00\x01\U0010FFFF\uFFFE",
	}
	for _, s := range inputs {
		start := time.Now()
		for _, rtl := range []bool{false, true} {
			gs := Shape(sans, 16, s, ShapeOptions{RTL: rtl})
			if len(gs) > 32*len(s)+64 {
				t.Errorf("%d glyphs for %d bytes", len(gs), len(s))
			}
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("input %.10q took %v", s, d)
		}
	}
}

func TestSmallTextContrast(t *testing.T) {
	defer func(c float64) { SmallTextContrast = c }(SmallTextContrast)
	SmallTextContrast = 0.25
	l := smallTextLUT(12)
	if l == nil || l[0] != 0 || l[255] != 255 {
		t.Fatalf("endpoints: %v", l)
	}
	for i := 1; i < 256; i++ {
		if l[i] < l[i-1] {
			t.Fatalf("not monotonic at %d", i)
		}
	}
	if l[128] <= 128 {
		t.Errorf("partial coverage not boosted: %d", l[128])
	}
	if m := smallTextLUT(20); m == nil || m[128] >= l[128] {
		t.Errorf("boost should fade between 14 and 24px")
	}
	if smallTextLUT(24) != nil || smallTextLUT(48) != nil {
		t.Error("large text must use linear coverage")
	}
	SmallTextContrast = 0
	if smallTextLUT(12) != nil {
		t.Error("0 disables the boost")
	}
}
