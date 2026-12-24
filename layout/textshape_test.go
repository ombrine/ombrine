package layout

import (
	"math"
	"testing"

	"browser/css"
	"browser/gfx/text"
)

// textFrags returns the text fragments of the IFC rooted at element id.
func textFrags(p *page, id string) []*frag {
	n := p.doc.GetElementByID(id)
	if n == nil {
		p.t.Fatalf("no #%s", id)
	}
	b := p.tr.boxOf[n]
	if b == nil {
		p.t.Fatalf("#%s has no box", id)
	}
	var out []*frag
	for _, ln := range b.lines {
		for _, fr := range ln.frags {
			if fr.kind == fragText && fr.gen == "" {
				out = append(out, fr)
			}
		}
	}
	return out
}

func glyphIDs(gs text.Glyphs) []text.GlyphID {
	var out []text.GlyphID
	for _, g := range gs {
		out = append(out, g.ID)
	}
	return out
}

// Adjacent items with the same font are shaped together, so an Arabic
// letter in a differently colored span keeps its joined (medial) form.
func TestShapeAcrossInlineSameFont(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:32px "DejaVu Sans"}</style>
<div id=a dir=rtl>م<span style="color:blue">ح</span>مد</div><div id=b dir=rtl>محمد</div>`, 800, 600)
	a, b := textFrags(p, "a"), textFrags(p, "b")
	if len(a) != 3 || len(b) != 1 {
		t.Fatalf("frags: %d, %d", len(a), len(b))
	}
	var joined []text.GlyphID
	for _, fr := range a {
		joined = append(joined, glyphIDs(fr.glyphs)...)
	}
	whole := glyphIDs(b[0].glyphs)
	if len(joined) != len(whole) {
		t.Fatalf("glyph counts %d vs %d", len(joined), len(whole))
	}
	// frags are in visual order (RTL): compare as multisets of IDs
	cnt := map[text.GlyphID]int{}
	for _, g := range whole {
		cnt[g]++
	}
	for _, g := range joined {
		cnt[g]--
	}
	for g, c := range cnt {
		if c != 0 {
			t.Errorf("glyph %d count differs by %d: split %v, whole %v", g, c, joined, whole)
		}
	}
}

// Where the font changes inside an Arabic word (<b>), the letters on both
// sides still take their joining forms.
func TestShapeArabicJoinAcrossFontChange(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:32px "DejaVu Sans"}</style>
<div id=a dir=rtl>ب<b>ي</b>ت</div>`, 800, 600)
	fr := textFrags(p, "a")
	if len(fr) != 3 {
		t.Fatalf("frags: %d", len(fr))
	}
	f := fr[0].font
	// isolated forms, shaped separately
	iso := func(s string, f *fontInfo) text.GlyphID {
		g := text.Shape(f.face, f.size, s, text.ShapeOptions{RTL: true})
		if len(g) != 1 {
			t.Fatalf("shape %q: %d glyphs", s, len(g))
		}
		return g[0].ID
	}
	for _, x := range fr {
		s := p.tr.boxOf[p.doc.GetElementByID("a")].ifc.para[x.start:x.end]
		if len(x.glyphs) != 1 {
			t.Fatalf("%q: %d glyphs", s, len(x.glyphs))
		}
		if x.glyphs[0].ID == iso(s, x.font) {
			t.Errorf("%q keeps its isolated form %d across the inline boundary", s, x.glyphs[0].ID)
		}
	}
	_ = f
}

func TestShapeLanguageInherited(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><div id=a lang=tr>x <span>y <span lang=sr-Latn>z</span></span></div>`, 800, 600)
	b := p.tr.boxOf[p.doc.GetElementByID("a")]
	want := []string{"tr", "tr", "sr-Latn"}
	k := 0
	for _, it := range b.ifc.items {
		if it.kind != itText {
			continue
		}
		if k < len(want) && it.lang != want[k] {
			t.Errorf("item %d lang %q, want %q", k, it.lang, want[k])
		}
		k++
	}
	if k != 3 {
		t.Errorf("%d text items", k)
	}
}

func TestFontFeatureMapping(t *testing.T) {
	cs := css.InitialStyle()
	if f := fontFeatures(cs); f != nil {
		t.Errorf("normal: %v", f)
	}
	c := *cs
	c.FontVariantLigatures = "no-common-ligatures discretionary-ligatures"
	c.FontVariantCaps = css.FontVariantCapsAllSmallCaps
	c.FontVariantNumeric = "oldstyle-nums tabular-nums slashed-zero"
	c.FontVariantPosition = css.FontVariantPositionSuper
	c.FontFeatureSettings = []css.FontFeature{{Tag: "liga", Value: 1}, {Tag: "ss01", Value: 2}, {Tag: "bad", Value: 1}}
	got := fontFeatures(&c)
	want := []text.Feature{{Tag: "liga", Value: 0}, {Tag: "clig", Value: 0}, {Tag: "dlig", Value: 1}, {Tag: "smcp", Value: 1}, {Tag: "c2sc", Value: 1},
		{Tag: "onum", Value: 1}, {Tag: "tnum", Value: 1}, {Tag: "zero", Value: 1}, {Tag: "sups", Value: 1}, {Tag: "liga", Value: 1}, {Tag: "ss01", Value: 2}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("feature %d = %v, want %v", i, got[i], want[i])
		}
	}
}

// Disabling ligatures through font-feature-settings changes the glyphs.
func TestFontFeatureSettingsApplied(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:32px "DejaVu Sans"}</style>
<div id=a>fi</div><div id=b style="font-feature-settings:'liga' 0">fi</div>`, 800, 600)
	a, b := textFrags(p, "a"), textFrags(p, "b")
	if len(a[0].glyphs) == len(b[0].glyphs) {
		t.Skip("font has no fi ligature")
	}
	if len(a[0].glyphs) != 1 || len(b[0].glyphs) != 2 {
		t.Errorf("glyphs: liga %d, no liga %d", len(a[0].glyphs), len(b[0].glyphs))
	}
	// the ligature's advance is split between its two characters
	b0 := p.tr.boxOf[p.doc.GetElementByID("a")]
	var it *inlineItem
	for i := range b0.ifc.items {
		if b0.ifc.items[i].kind == itText {
			it = &b0.ifc.items[i]
		}
	}
	if it == nil || math.Abs(it.cum[1]-it.cum[2]/2) > 0.01 {
		t.Errorf("ligature advance not split: %v", it.cum)
	}
	// caret positions divide the ligature evenly
	fr := a[0]
	if x := fragXAt(fr, fr.start+1); math.Abs(x-fr.w/2) > 0.01 {
		t.Errorf("caret inside ligature at %.2f, want %.2f", x, fr.w/2)
	}
	if o := fragOffsetAt(fr, fr.w*0.4); o != fr.start+1 {
		t.Errorf("offset at 40%% = %d, want %d", o, fr.start+1)
	}
}

// break-all never splits a ligature cluster across lines.
func TestNoBreakInsideCluster(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:32px "DejaVu Sans"}</style>
<div id=a>fi</div><div id=b style="word-break:break-all;width:1px">fi</div>`, 800, 600)
	if len(textFrags(p, "a")[0].glyphs) != 1 {
		t.Skip("font has no fi ligature")
	}
	if n := len(textFrags(p, "b")); n != 1 {
		t.Errorf("ligature split over %d lines", n)
	}
}

func TestSynthesizedSmallCaps(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:20px "DejaVu Sans"}</style>
<div id=a style="font-variant:small-caps">Ab</div><div id=b>AB</div>`, 800, 600)
	a, b := textFrags(p, "a")[0], textFrags(p, "b")[0]
	if a.font.hasSmallCaps() {
		t.Skip("font has real small caps")
	}
	if len(a.glyphs) != 2 || len(b.glyphs) != 2 {
		t.Fatalf("glyphs %d %d", len(a.glyphs), len(b.glyphs))
	}
	if a.glyphs[1].ID != b.glyphs[1].ID {
		t.Errorf("b not uppercased: %d vs %d", a.glyphs[1].ID, b.glyphs[1].ID)
	}
	if math.Abs(a.glyphs[1].Size-14) > 0.01 || a.glyphs[0].Size != 20 {
		t.Errorf("sizes %.2f %.2f", a.glyphs[0].Size, a.glyphs[1].Size)
	}
	if a.glyphs[1].Cluster != 1 {
		t.Errorf("cluster %d", a.glyphs[1].Cluster)
	}
}

// Glyph offsets survive slicing and take part in band hashes.
func TestGlyphOffsetsKept(t *testing.T) {
	d := &ifcData{items: []inlineItem{{start: 0, end: 2, glyphs: text.Glyphs{{ID: 1, Advance: 5}, {ID: 2, Cluster: 1, XOffset: 1.5, YOffset: -2}}}}}
	lb := &lineBreaker{d: d, fresh: true}
	g := lb.sliceGlyphs(0, 0, 2, false, false)
	if g[1].XOffset != 1.5 || g[1].YOffset != -2 || g[1].X != 5 {
		t.Errorf("offsets lost: %+v", g[1])
	}
	if c := lb.sliceGlyphs(0, 0, 2, false, true); &c[0] == &d.items[0].glyphs[0] || c[1].YOffset != -2 {
		t.Errorf("own copy: %+v", c)
	}
	h1, h2 := &hasher{}, &hasher{}
	h1.reset()
	h2.reset()
	fr := &frag{kind: fragText, glyphs: g}
	fr2 := &frag{kind: fragText, glyphs: append(text.Glyphs(nil), g...)}
	fr2.glyphs[1].YOffset = -3
	tr := &Tree{}
	tr.hashFrag(h1, fr)
	tr.hashFrag(h2, fr2)
	if h1.Sum64() == h2.Sum64() {
		t.Error("band hash ignores glyph YOffset")
	}
}

// A soft wrap opportunity after a space: the space becomes interior when
// the next word joins the line, so it counts towards the line width.
func TestWrapCountsInteriorSpace(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>div{font:20px/24px "DejaVu Sans Mono";width:100px}</style>
<div id=a>aaaa bbbb cccc</div><div id=b style="white-space:nowrap">aaaa<span style="white-space:normal"> bbbb cccc</span></div>`, 800, 600)
	for _, id := range []string{"a", "b"} {
		if n := len(p.tr.boxOf[p.doc.GetElementByID(id)].lines); n != 3 {
			t.Errorf("#%s: %d lines, want 3", id, n)
		}
	}
}

// Symbol list markers use Blink's geometry: (ascent*2/3+1)/2 px squares.
func TestSymbolMarkerGeometry(t *testing.T) {
	f := &fontInfo{ascent: 15, size: 16}
	if sz, top := symbolMetrics(f); sz != 5 || top != 7 {
		t.Errorf("16px: size %v top %v, want 5, 7", sz, top)
	}
	f = &fontInfo{ascent: 59, size: 64}
	if sz, top := symbolMetrics(f); sz != 20 || top != 30 {
		t.Errorf("64px: size %v top %v, want 20, 30", sz, top)
	}
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}ul{margin:0;padding-left:80px;font:16px "DejaVu Sans"}</style><ul><li id=a>x</li></ul>`, 800, 600)
	m := p.tr.boxOf[p.doc.GetElementByID("a")].marker()
	if m == nil || math.Abs(m.X+18) > 0.01 || math.Abs(m.W-7) > 0.01 {
		t.Errorf("marker box x %v w %v, want -18, 7", m.X, m.W)
	}
}

func TestBorder3DColors(t *testing.T) {
	c := func(r, g, b uint8) css.Color { return css.Color{R: r, G: g, B: b, A: 255} }
	for _, tc := range []struct {
		in          css.Color
		dark, light css.Color
	}{
		{c(128, 128, 128), c(44, 44, 44), c(212, 212, 212)},
		{c(0, 0, 0), c(84, 84, 84), c(168, 168, 168)},
		{c(32, 32, 32), c(116, 116, 116), c(200, 200, 200)},
		{c(240, 240, 240), c(156, 156, 156), c(240, 240, 240)},
		{c(200, 100, 50), c(116, 58, 29), c(255, 127, 63)},
		{css.Color{R: 128, G: 128, B: 128, A: 255, Current: true}, c(154, 154, 154), c(238, 238, 238)},
	} {
		if d, l := border3D(tc.in, true), border3D(tc.in, false); d != tc.dark || l != tc.light {
			t.Errorf("%v: dark %v light %v, want %v %v", tc.in, d, l, tc.dark, tc.light)
		}
	}
}

// unicode-bidi: bidi-override reverses LTR text.
func TestBidiOverride(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0;font:20px/24px "DejaVu Sans Mono"}</style>
<div><bdo dir=rtl><span id=a>ab</span><span id=b>cd</span></bdo></div>`, 800, 600)
	if a, b := p.box("a"), p.box("b"); !(b.Min.X < a.Min.X) {
		t.Errorf("not reversed: a %v b %v", a, b)
	}
}

// Tabs advance to the next tab stop.
func TestTabStops(t *testing.T) {
	p := layoutHTML(t, `<!doctype html><style>body{margin:0}pre{margin:0;font:20px/24px "DejaVu Sans Mono";tab-size:30px}</style>
<pre>	<span id=a>x</span>a	<span id=b>y</span></pre>`, 800, 600)
	if r := p.box("a"); math.Abs(r.Min.X-30) > 0.1 {
		t.Errorf("first stop at %v, want 30", r.Min.X)
	}
	if r := p.box("b"); math.Abs(r.Min.X-90) > 0.1 {
		t.Errorf("second stop at %v, want 90 (60 is closer than half a space)", r.Min.X)
	}
}
