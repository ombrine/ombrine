package layout

import (
	"testing"

	"browser/css"
	"browser/gfx"
	"browser/gfx/text"
)

// metricFace is a face with given metrics (em units) and no glyphs.
type metricFace struct {
	m  text.Metrics
	id uint64
}

func (f *metricFace) Metrics() text.Metrics                  { return f.m }
func (f *metricFace) Family() string                         { return "metric" }
func (f *metricFace) Weight() int                            { return 400 }
func (f *metricFace) Style() text.Style                      { return text.StyleNormal }
func (f *metricFace) Stretch() int                           { return 100 }
func (f *metricFace) GlyphIndex(r rune) (text.GlyphID, bool) { return 0, false }
func (f *metricFace) Advance(g text.GlyphID) float64         { return 0.5 }
func (f *metricFace) Kern(a, b text.GlyphID) float64         { return 0 }
func (f *metricFace) GlyphPath(g text.GlyphID) *gfx.Path     { return nil }
func (f *metricFace) ID() uint64                             { return f.id }

// With line-height: normal, a fallback font with a taller ascent and
// descent than the primary font widens the inline box (Chromium: a
// Latin-font button with a CJK label centres a taller line box); with
// an explicit line-height, or for characters of the primary font, the
// bounds stay those of the primary font.
func TestUsedFontsWidenLineHeightNormal(t *testing.T) {
	// Liberation Sans and Noto Sans CJK metrics
	lat := &metricFace{m: text.Metrics{Ascent: 0.905, Descent: 0.212, LineGap: 0.033}, id: 1}
	cjk := &metricFace{m: text.Metrics{Ascent: 1.16, Descent: 0.288}, id: 2}
	f := &fontInfo{face: lat, size: 16}
	f.ascent, f.descent, f.gap = roundFontMetrics(14.48, 3.392, 0.528) // 14, 3, 1
	normal := css.InitialStyle()
	normal.LineHeight = css.LineHeight{Kind: css.LineHeightNormal}
	fixed := css.InitialStyle()
	fixed.LineHeight = css.LineHeight{Kind: css.LineHeightLength, Value: 18}
	// "+关注": the + from the primary face, the rest from the CJK face
	glyphs := text.Glyphs{{Face: lat, Size: 16, Cluster: 0}, {Face: cjk, Size: 16, Cluster: 1}, {Face: cjk, Size: 16, Cluster: 4}}
	lb := &lineBreaker{}
	run := func(cs *css.ComputedStyle, from, to int) (float64, float64) {
		it := &inlineItem{kind: itText, style: cs, font: f, glyphs: glyphs, start: 10, end: 17}
		n := vnode{font: f, lh: f.normalLineHeight()}
		lb.setBounds(&n, cs)
		lb.addUsedFonts(&n, it, from, to)
		return n.top, n.bot
	}
	if top, bot := run(normal, 10, 17); top != -19 || bot != 5 {
		t.Errorf("normal, CJK used: bounds %v..%v, want -19..5", top, bot)
	}
	if top, bot := run(normal, 10, 11); top != -14 || bot != 4 {
		t.Errorf("normal, only the primary font: bounds %v..%v, want -14..4", top, bot)
	}
	if top, bot := run(fixed, 10, 17); top != -14 || bot != 4 {
		t.Errorf("line-height 18px: bounds %v..%v, want -14..4", top, bot)
	}
	// hostile metrics are ignored, never NaN bounds
	bad := &metricFace{m: text.Metrics{Ascent: -1, Descent: 0}, id: 3}
	glyphs = text.Glyphs{{Face: bad, Size: 16, Cluster: 0}}
	if top, bot := run(normal, 10, 17); top != -14 || bot != 4 {
		t.Errorf("bad fallback metrics: bounds %v..%v, want -14..4", top, bot)
	}
}
