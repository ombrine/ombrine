package canvas

import (
	"math"
	"strconv"
	"strings"

	"browser/css"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// fontSpec is the context's resolved font.
type fontSpec struct {
	Style     css.FontStyle
	SmallCaps bool
	Weight    int
	Stretch   float64 // percent
	Size      float64 // px
	Families  []string
}

func defaultFont() fontSpec {
	return fontSpec{Weight: 400, Stretch: 100, Size: 10, Families: []string{"sans-serif"}}
}

var genericNames = map[string]bool{"serif": true, "sans-serif": true, "monospace": true, "cursive": true, "fantasy": true,
	"system-ui": true, "math": true, "emoji": true, "fangsong": true, "ui-serif": true, "ui-sans-serif": true,
	"ui-monospace": true, "ui-rounded": true}

func isIdentStart(r rune) bool {
	return r == '_' || r >= 0x80 || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isIdentChar(r rune) bool {
	return isIdentStart(r) || r == '-' || (r >= '0' && r <= '9')
}

// serializeFamily quotes a family name unless it is a sequence of plain
// identifiers (CSSOM keeps such names unquoted).
func serializeFamily(name string) string {
	if genericNames[name] {
		return name
	}
	words := strings.Split(name, " ")
	plain := true
	for _, w := range words {
		if w == "" {
			plain = false
			break
		}
		rs := []rune(w)
		start := 0
		if rs[0] == '-' {
			start = 1
			if len(rs) == 1 || rs[1] == '-' || !isIdentStart(rs[1]) {
				plain = false
				break
			}
		}
		if !isIdentStart(rs[start]) {
			plain = false
			break
		}
		for _, r := range rs {
			if !isIdentChar(r) {
				plain = false
				break
			}
		}
		if lw := strings.ToLower(w); genericNames[lw] || lw == "inherit" || lw == "initial" || lw == "unset" || lw == "default" || lw == "revert" {
			plain = false
		}
	}
	if plain {
		return name
	}
	return css.SerializeString(name)
}

func stretchKeyword(p float64) (string, bool) {
	for i, v := range fontStretchPct {
		if v == p {
			return fontStretchNames[i], true
		}
	}
	return "", false
}

// serialize returns the CSS font shorthand without line-height.
func (f fontSpec) serialize() string {
	var parts []string
	if f.Style.Kind != css.FontStyleKindNormal {
		parts = append(parts, f.Style.String())
	}
	if f.SmallCaps {
		parts = append(parts, "small-caps")
	}
	switch f.Weight {
	case 400:
	case 700:
		parts = append(parts, "bold")
	default:
		parts = append(parts, strconv.Itoa(f.Weight))
	}
	if f.Stretch != 100 {
		if k, ok := stretchKeyword(f.Stretch); ok {
			parts = append(parts, k)
		}
	}
	parts = append(parts, css.FormatNumber(f.Size)+"px")
	fams := make([]string, len(f.Families))
	for i, n := range f.Families {
		fams[i] = serializeFamily(n)
	}
	parts = append(parts, strings.Join(fams, ", "))
	return strings.Join(parts, " ")
}

// parseFont parses a CSS font shorthand, resolving relative sizes against
// base.
func parseFont(s string, base fontSpec) (fontSpec, bool) {
	cs, ok := computeDecls("font", s, &base)
	if !ok || len(cs.FontFamily) == 0 || !(cs.FontSize >= 0) || math.IsInf(cs.FontSize, 0) {
		return fontSpec{}, false
	}
	f := fontSpec{
		Style:     cs.FontStyle,
		SmallCaps: cs.FontVariantCaps == css.FontVariantCapsSmallCaps,
		Weight:    int(math.Round(cs.FontWeight)),
		Stretch:   cs.FontStretch,
		Size:      cs.FontSize,
		Families:  append([]string(nil), cs.FontFamily...),
	}
	if f.Weight <= 0 {
		f.Weight = 400
	}
	if !(f.Stretch > 0) {
		f.Stretch = 100
	}
	return f, true
}

// Font returns the serialized font ("10px sans-serif" by default).
func (c *Context2D) Font() string { return c.st.font.serialize() }

// SetFont parses a CSS font shorthand (CSS-wide keywords and var() are
// rejected); invalid values are ignored. Relative sizes resolve against
// the element's font (10px sans-serif without one). fontStretch and
// fontVariantCaps follow the shorthand.
func (c *Context2D) SetFont(s string) {
	f, ok := parseFont(s, c.elemFont)
	if !ok {
		return
	}
	c.st.font = f
	c.st.fontStretch = 0
	if k, ok := stretchKeyword(f.Stretch); ok {
		c.st.fontStretch = indexOf(fontStretchNames, k)
	}
	c.st.fontVariant = 0
	if f.SmallCaps {
		c.st.fontVariant = 1
	}
}

// ---- text attributes ----

func (c *Context2D) TextAlign() string { return textAlignNames[c.st.textAlign] }
func (c *Context2D) SetTextAlign(s string) {
	if i := indexOf(textAlignNames, s); i >= 0 {
		c.st.textAlign = i
	}
}

func (c *Context2D) TextBaseline() string { return textBaselineNames[c.st.textBaseline] }
func (c *Context2D) SetTextBaseline(s string) {
	if i := indexOf(textBaselineNames, s); i >= 0 {
		c.st.textBaseline = i
	}
}

func (c *Context2D) Direction() string { return directionNames[c.st.direction] }
func (c *Context2D) SetDirection(s string) {
	if i := indexOf(directionNames, s); i >= 0 {
		c.st.direction = i
	}
}

func (c *Context2D) FontKerning() string { return fontKerningNames[c.st.fontKerning] }
func (c *Context2D) SetFontKerning(s string) {
	if i := indexOf(fontKerningNames, s); i >= 0 {
		c.st.fontKerning = i
	}
}

func (c *Context2D) FontStretch() string { return fontStretchNames[c.st.fontStretch] }

// SetFontStretch accepts the CSS font-stretch keywords and updates the font.
func (c *Context2D) SetFontStretch(s string) {
	if i := indexOf(fontStretchNames, s); i >= 0 {
		c.st.fontStretch = i
		c.st.font.Stretch = fontStretchPct[i]
	}
}

func (c *Context2D) FontVariantCaps() string { return fontVariantNames[c.st.fontVariant] }

// SetFontVariantCaps accepts the CSS font-variant-caps keywords (stored;
// small-caps is reflected in the font shorthand).
func (c *Context2D) SetFontVariantCaps(s string) {
	if i := indexOf(fontVariantNames, s); i >= 0 {
		c.st.fontVariant = i
		c.st.font.SmallCaps = i == 1
	}
}

// Lang returns the lang attribute ("inherit" by default).
func (c *Context2D) Lang() string { return c.st.lang }

// SetLang stores a BCP 47 language tag or "inherit" (used for font
// selection by browsers; stored only here).
func (c *Context2D) SetLang(s string) {
	if len(s) <= 256 {
		c.st.lang = s
	}
}

func (c *Context2D) TextRendering() string { return textRenderNames[c.st.textRendering] }
func (c *Context2D) SetTextRendering(s string) {
	if i := indexOf(textRenderNames, s); i >= 0 {
		c.st.textRendering = i
	}
}

// cssLength is a letterSpacing/wordSpacing value.
type cssLength struct {
	text string
	l    css.Length
}

func (l cssLength) px(fontSize float64) float64 {
	if l.l.Unit == 0 && l.l.Value == 0 && l.l.Calc == nil {
		return 0
	}
	v := l.l.Resolve(0, fontSize, 16, css.Viewport{Width: 300, Height: 150})
	if !allFinite(v) {
		return 0
	}
	return math.Max(-1e4, math.Min(1e4, v))
}

func parseSpacing(s string) (cssLength, bool) {
	if len(s) > maxCSSInput || !cssSafe(s) {
		return cssLength{}, false
	}
	l, ok := css.ParseLength(s)
	if !ok || l.IsKeyword() || l.IsPercent() || l.HasPercent() || l.Unit == css.UnitFr {
		return cssLength{}, false
	}
	if l.Unit == css.UnitNumber {
		if l.Value != 0 {
			return cssLength{}, false
		}
		l = css.Px(0)
	}
	return cssLength{text: l.String(), l: l}, true
}

func (c *Context2D) LetterSpacing() string { return c.st.letterSpacing.text }
func (c *Context2D) WordSpacing() string   { return c.st.wordSpacing.text }

// SetLetterSpacing parses a CSS <length>; invalid values are ignored.
func (c *Context2D) SetLetterSpacing(s string) {
	if l, ok := parseSpacing(s); ok {
		c.st.letterSpacing = l
	}
}

// SetWordSpacing parses a CSS <length>; invalid values are ignored.
func (c *Context2D) SetWordSpacing(s string) {
	if l, ok := parseSpacing(s); ok {
		c.st.wordSpacing = l
	}
}

// ---- shaping and metrics ----

type faceKey struct {
	fam     string
	weight  int
	style   text.Style
	stretch int
}

func (c *Context2D) face() text.Face {
	f := c.st.font
	st := text.StyleNormal
	switch f.Style.Kind {
	case css.FontStyleKindItalic:
		st = text.StyleItalic
	case css.FontStyleKindOblique:
		st = text.StyleOblique
	}
	k := faceKey{strings.Join(f.Families, "\x00"), f.Weight, st, int(math.Round(f.Stretch))}
	gen := c.fonts.Generation()
	if c.faceGen != gen {
		clear(c.faceCache)
		c.faceGen = gen
	}
	if fc, ok := c.faceCache[k]; ok {
		return fc
	}
	fc := c.fonts.MatchLoaded(f.Families, f.Weight, st, k.stretch)
	if c.faceCache == nil || len(c.faceCache) > 64 {
		c.faceCache = map[faceKey]text.Face{}
	}
	c.faceCache[k] = fc
	return fc
}

// TextMetrics is the WHATWG TextMetrics (CSS px; offsets relative to the
// textAlign/textBaseline anchor; baselines positive above the anchor line).
type TextMetrics struct {
	Width                    float64
	ActualBoundingBoxLeft    float64
	ActualBoundingBoxRight   float64
	FontBoundingBoxAscent    float64
	FontBoundingBoxDescent   float64
	ActualBoundingBoxAscent  float64
	ActualBoundingBoxDescent float64
	EmHeightAscent           float64
	EmHeightDescent          float64
	HangingBaseline          float64
	AlphabeticBaseline       float64
	IdeographicBaseline      float64
}

// layout is shaped text with its geometry relative to the anchor.
type layout struct {
	glyphs text.Glyphs // visual order; X relative to the pen start
	width  float64
	startX float64 // pen start relative to the anchor
	baseY  float64 // alphabetic baseline relative to the anchor (y down)
	asc    float64 // font ascent (px, positive)
	desc   float64 // font descent (px, positive)
	emAsc  float64
	emDesc float64
}

// prepareText replaces ASCII whitespace with spaces (spec step) and bounds
// the length.
func prepareText(s string) string {
	if len(s) > maxTextLength {
		s = s[:maxTextLength]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0xC0 {
			s = s[:len(s)-1]
		}
	}
	return strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\f', '\r':
			return ' '
		}
		return r
	}, s)
}

func (c *Context2D) rtl() bool {
	switch c.st.direction {
	case dirRTL:
		return true
	case dirLTR:
		return false
	}
	return c.elem.RTL
}

func (c *Context2D) layoutText(s string) layout {
	s = prepareText(s)
	face := c.face()
	size := c.st.font.Size
	rtl := c.rtl()
	opts := text.ShapeOptions{
		LetterSpacing: c.st.letterSpacing.px(size),
		WordSpacing:   c.st.wordSpacing.px(size),
		NoKerning:     c.st.fontKerning == 2,
	}
	var glyphs text.Glyphs
	if size > 0 && s != "" {
		base := text.LTR
		if rtl {
			base = text.RTL
		}
		runs, _ := text.BidiParagraph(s, base)
		order := text.ReorderRuns(runs)
		pen := 0.0
		for _, i := range order {
			r := runs[i]
			o := opts
			o.RTL = r.Level%2 == 1
			gs := text.Shape(face, size, s[r.Start:r.End], o)
			for _, g := range gs {
				g.X += pen
				g.Cluster += r.Start
				glyphs = append(glyphs, g)
			}
			pen += gs.Width()
		}
	}
	lm := text.MetricsAt(face, math.Max(size, 0))
	l := layout{glyphs: glyphs, width: glyphs.Width(), asc: lm.Ascent, desc: lm.Descent}
	if l.asc+l.desc > 0 {
		l.emAsc = size * l.asc / (l.asc + l.desc)
	} else {
		l.emAsc = size * 0.8
	}
	l.emDesc = size - l.emAsc
	align := c.st.textAlign
	switch align {
	case alignStart:
		align = alignLeft
		if rtl {
			align = alignRight
		}
	case alignEnd:
		align = alignRight
		if rtl {
			align = alignLeft
		}
	}
	switch align {
	case alignRight:
		l.startX = -l.width
	case alignCenter:
		l.startX = -l.width / 2
	}
	switch c.st.textBaseline {
	case baselineTop:
		l.baseY = l.emAsc
	case baselineHanging:
		l.baseY = 0.8 * l.asc
	case baselineMiddle:
		l.baseY = (l.emAsc - l.emDesc) / 2
	case baselineIdeographic:
		l.baseY = -l.desc
	case baselineBottom:
		l.baseY = -l.emDesc
	}
	return l
}

// inkBounds returns the glyph outline bounds (pen-start coordinates, y down,
// alphabetic baseline at 0).
func (l *layout) inkBounds() (geom.Rect, bool) {
	var b geom.Rect
	any := false
	for _, g := range l.glyphs {
		if g.Face == nil {
			continue
		}
		p := g.Face.GlyphPath(g.ID)
		if p.Empty() {
			continue
		}
		gb := p.Bounds()
		gb = geom.Rect{Min: geom.Point{X: g.X + gb.Min.X*g.Size, Y: g.Y + gb.Min.Y*g.Size},
			Max: geom.Point{X: g.X + gb.Max.X*g.Size, Y: g.Y + gb.Max.Y*g.Size}}
		if !allFinite(gb.Min.X, gb.Min.Y, gb.Max.X, gb.Max.Y) {
			continue
		}
		if !any {
			b, any = gb, true
		} else {
			b = b.Union(gb)
		}
	}
	return b, any
}

// MeasureText implements measureText().
func (c *Context2D) MeasureText(s string) TextMetrics {
	l := c.layoutText(s)
	ink, ok := l.inkBounds()
	if !ok {
		ink = geom.Rect{}
	}
	by := l.baseY
	return TextMetrics{
		Width:                    l.width,
		ActualBoundingBoxLeft:    -(l.startX + ink.Min.X),
		ActualBoundingBoxRight:   l.startX + ink.Max.X,
		FontBoundingBoxAscent:    l.asc - by,
		FontBoundingBoxDescent:   l.desc + by,
		ActualBoundingBoxAscent:  -(by + ink.Min.Y),
		ActualBoundingBoxDescent: by + ink.Max.Y,
		EmHeightAscent:           l.emAsc - by,
		EmHeightDescent:          l.emDesc + by,
		HangingBaseline:          0.8*l.asc - by,
		AlphabeticBaseline:       -by,
		IdeographicBaseline:      -l.desc - by,
	}
}

// textTransform returns the matrix and glyph origin for drawing l at
// (x, y), compressing horizontally to maxWidth when needed.
func (c *Context2D) textTransform(l layout, x, y float64, maxWidth []float64) (geom.Matrix, geom.Point, bool) {
	if !allFinite(x, y) {
		return geom.Matrix{}, geom.Point{}, false
	}
	m := c.st.ctm.Mul(geom.Translate(x, y))
	if len(maxWidth) > 0 {
		// Spec: any non-finite argument, or maxWidth <= 0, draws nothing.
		mw := maxWidth[0]
		if !(mw > 0) || math.IsInf(mw, 0) {
			return geom.Matrix{}, geom.Point{}, false
		}
		if l.width > mw {
			m = m.Mul(geom.Scale(mw/l.width, 1))
		}
	}
	return m, geom.Point{X: l.startX, Y: l.baseY}, true
}

func textDevBounds(m geom.Matrix, l layout, origin geom.Point) geom.Rect {
	r := geom.Rect{Min: geom.Point{X: origin.X - l.desc - l.asc, Y: origin.Y - l.asc*1.5 - 2},
		Max: geom.Point{X: origin.X + l.width + l.asc + l.desc, Y: origin.Y + l.desc*1.5 + 2}}
	return m.TransformRect(r)
}

// FillText draws text with fillStyle. maxWidth is optional (at most one
// value); a non-positive or NaN maxWidth draws nothing.
func (c *Context2D) FillText(s string, x, y float64, maxWidth ...float64) {
	l := c.layoutText(s)
	m, origin, ok := c.textTransform(l, x, y, maxWidth)
	if !ok || len(l.glyphs) == 0 || !invertible(m) {
		return
	}
	// The paint follows the CTM, not the text-local translation/compression.
	inv, _ := m.Invert()
	paint := c.paintFor(c.st.fill, inv.Mul(c.st.ctm))
	glyphs := l.glyphs
	c.render(m, textDevBounds(m, l, origin), true, func(g *gfx.Canvas) {
		text.DrawText(g, glyphs, origin, paint)
	})
}

// StrokeText strokes the glyph outlines with strokeStyle and line styles.
func (c *Context2D) StrokeText(s string, x, y float64, maxWidth ...float64) {
	l := c.layoutText(s)
	m, origin, ok := c.textTransform(l, x, y, maxWidth)
	if !ok || len(l.glyphs) == 0 || !invertible(m) {
		return
	}
	inv, _ := m.Invert()
	paint := c.paintFor(c.st.stroke, inv.Mul(c.st.ctm))
	c.strokeUnder(l.glyphs.Path(origin), m, paint)
}
