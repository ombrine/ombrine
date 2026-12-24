package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout/fc"
)

// Custom scrollbars (::-webkit-scrollbar; css/webkitscrollbar.go), as
// Chromium draws them (CustomScrollbar, CustomScrollbarTheme): a scroll
// container that a ::-webkit-scrollbar rule matches, and whose
// scrollbar-width and scrollbar-color are auto, reserves gutters as wide
// as its ::-webkit-scrollbar style's width (vertical bar) and height
// (horizontal bar), auto meaning the default thickness, display: none
// none; the bars paint the bar, track, thumb and corner styles like
// boxes (background, border, border-radius), nothing for a part without
// a style (no arrow buttons, no default track or thumb). With overlay or
// hidden scrollbars (ScrollbarSize 0: the oracle's and WPT's
// Chromium --hide-scrollbars equivalent, text modes) custom scrollbars
// take no space either; an axis they do not hide gets the default
// overlay bar. The viewport takes the root element's
// ::-webkit-scrollbar style, else the body's (Blink).

// maxCustomScrollbar bounds a custom scrollbar's thickness (CSS px).
const maxCustomScrollbar = 512.0

// sbParts are the custom scrollbar styles of a scroll container, read
// when the display list is built (customParts).
type sbParts struct {
	bar, thumb, track, corner *css.ComputedStyle
	// v, h: the vertical bar's width and the horizontal bar's height the
	// bar style asks for (auto: the classic default)
	v, h float64
}

// customBarStyle returns the ::-webkit-scrollbar style of element n
// (style cs) when its scrollbars are custom, else nil.
func (t *Tree) customBarStyle(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	if t == nil || t.r == nil || n == nil || cs == nil || n.Type != dom.ElementNode {
		return nil
	}
	if cs.ScrollbarWidth != css.ScrollbarWidthAuto || cs.ScrollbarColor.Set {
		return nil // standard scrollbars (Chromium 121+)
	}
	return t.r.PseudoBox(n, css.PseudoScrollbar)
}

// customThickness returns the vertical bar width and the horizontal bar
// height of the ::-webkit-scrollbar style ps; def is the thickness for
// auto.
func customThickness(ps *css.ComputedStyle, def float64) (v, h float64) {
	if ps.Display.IsNone() {
		return 0, 0
	}
	return partThickness(ps.Width, ps.MinWidth, ps.MaxWidth, def), partThickness(ps.Height, ps.MinHeight, ps.MaxHeight, def)
}

// partThickness resolves a scrollbar dimension with its min/max
// (percentages resolve against 0, as in Chromium).
func partThickness(l, mn, mx css.Length, def float64) float64 {
	v := def
	if !l.IsAuto() {
		v = fc.LengthOr(l, 0, def)
	}
	if x, ok := fc.Length(mx, 0); ok && v > x {
		v = x
	}
	if x, ok := fc.Length(mn, 0); ok && v < x {
		v = x
	}
	if !(v > 0) {
		return 0
	}
	return math.Min(v, maxCustomScrollbar)
}

// gutterSizes returns the vertical scrollbar width and the horizontal
// scrollbar height that scroll container b reserves when its overflow
// shows those scrollbars.
func (t *Tree) gutterSizes(b *Box) (v, h float64) {
	cs := b.Style
	if b.pseudo == css.PseudoNone {
		if ps := t.customBarStyle(b.Node, cs); ps != nil {
			if t.sbSize <= 0 {
				return 0, 0
			}
			return customThickness(ps, t.sbSize)
		}
	}
	s := t.scrollbarSize(cs)
	return s, s
}

// viewportBarStyle returns the ::-webkit-scrollbar style of the viewport's
// scrollbars and the element it comes from (the root element, else the
// body), nil when they are standard.
func (t *Tree) viewportBarStyle() (*css.ComputedStyle, *dom.Node) {
	root := t.Root
	if root == nil || root.Node == nil || root.Style == nil || t.r == nil {
		return nil, nil
	}
	if ps := t.customBarStyle(root.Node, root.Style); ps != nil {
		return ps, root.Node
	}
	if cs := root.Style; cs.ScrollbarWidth != css.ScrollbarWidthAuto || cs.ScrollbarColor.Set || t.doc == nil {
		return nil, nil
	}
	if body := t.doc.Body(); body != nil {
		if ps := t.r.PseudoBox(body, css.PseudoScrollbar); ps != nil {
			return ps, body
		}
	}
	return nil, nil
}

// partsOf reads the part styles of element n whose ::-webkit-scrollbar
// style is bar; old is returned when nothing changed.
func (t *Tree) partsOf(n *dom.Node, bar *css.ComputedStyle, old *sbParts) *sbParts {
	sp := sbParts{bar: bar,
		thumb:  t.r.PseudoBox(n, css.PseudoScrollbarThumb),
		track:  t.r.PseudoBox(n, css.PseudoScrollbarTrack),
		corner: t.r.PseudoBox(n, css.PseudoScrollbarCorner)}
	def := t.sbSize
	if def <= 0 {
		def = classicScrollbarSize
	}
	sp.v, sp.h = customThickness(bar, def)
	if old != nil && *old == sp {
		return old
	}
	return &sp
}

// customParts returns the custom scrollbar styles of scroll container b
// (nil: standard scrollbars).
func (t *Tree) customParts(b *Box) *sbParts {
	if b.Node == nil || b.pseudo != css.PseudoNone {
		return nil
	}
	ps := t.customBarStyle(b.Node, b.Style)
	if ps == nil {
		return nil
	}
	return t.partsOf(b.Node, ps, b.customSB())
}

// customSB returns the custom scrollbar styles of scroll container b
// (customParts, recorded when the display list is built; nil: standard).
func (b *Box) customSB() *sbParts {
	if b.rare == nil {
		return nil
	}
	return b.rare.sbp
}

func (b *Box) setCustomSB(sp *sbParts) {
	if b.rare == nil && sp == nil {
		return
	}
	b.rareData().sbp = sp
}

// hiddenCustomSB reports whether b has custom scrollbars that hide both
// bars.
func hiddenCustomSB(b *Box) bool {
	sp := b.customSB()
	return sp != nil && sp.v <= 0 && sp.h <= 0
}

// viewportParts returns the custom scrollbar styles of the viewport (nil:
// standard scrollbars).
func (t *Tree) viewportParts() *sbParts {
	ps, n := t.viewportBarStyle()
	if ps == nil {
		return nil
	}
	return t.partsOf(n, ps, t.vsbp)
}

// hashParts adds the custom scrollbar styles sp to a display item hash.
func (t *Tree) hashParts(h *hasher, sp *sbParts) {
	if sp == nil {
		return
	}
	h.wb(7)
	for _, ps := range [...]*css.ComputedStyle{sp.bar, sp.thumb, sp.track, sp.corner} {
		if ps == nil {
			h.wb(0)
			continue
		}
		h.wb(1)
		h.wu(t.styleHash(ps))
	}
}

// paintCustomScrollbars paints the custom scrollbars sp of scroll
// container b (padding box pad, client size cw×ch, scroll size sw×sh).
func (p *painter) paintCustomScrollbars(b *Box, sp *sbParts, pad geom.Rect, cw, ch, sw, sh float64) {
	cs := b.Style
	if b.sbW() > 0 || b.sbH() > 0 {
		vw, hh := b.sbW(), b.sbH()
		if vw > 0 {
			bar := geom.Rect{Min: geom.Pt(pad.Max.X-vw, pad.Min.Y), Max: geom.Pt(pad.Max.X, pad.Max.Y-hh)}
			p.customBar(b, sp, bar, true, ch, sh, b.scrollY())
		}
		if hh > 0 {
			bar := geom.Rect{Min: geom.Pt(pad.Min.X, pad.Max.Y-hh), Max: geom.Pt(pad.Max.X-vw, pad.Max.Y)}
			p.customBar(b, sp, bar, false, cw, sw, b.scrollX())
		}
		if vw > 0 && hh > 0 {
			p.paintPart(b, sp.corner, geom.Rect{Min: geom.Pt(pad.Max.X-vw, pad.Max.Y-hh), Max: pad.Max})
		}
		return
	}
	// no gutters: overlay scrollbars for the axes the styles do not hide
	showY := sp.v > 0 && (cs.OverflowY == css.OverflowScroll || cs.OverflowY == css.OverflowAuto && sh > ch+0.5)
	showX := sp.h > 0 && (cs.OverflowX == css.OverflowScroll || cs.OverflowX == css.OverflowAuto && sw > cw+0.5)
	if showX || showY {
		p.drawBars(p.t.sb(cs), pad, sw, sh, b.scrollX(), b.scrollY(), showX, showY, nil)
	}
}

// customBar paints one custom scrollbar in bar: the bar style, the track
// (inset by its margins along the bar) and the thumb, whose length is
// the visible fraction of the track, at least the thumb's min-height
// (min-width), and which goes away when it does not fit (Chromium
// ScrollbarTheme::ThumbLength).
func (p *painter) customBar(b *Box, sp *sbParts, bar geom.Rect, vertical bool, client, total, pos float64) {
	if bar.Empty() {
		return
	}
	p.paintPart(b, sp.bar, bar)
	track := bar
	if ts := sp.track; ts != nil {
		if vertical {
			track.Min.Y += math.Max(0, fc.LengthOr(ts.MarginTop, bar.H(), 0))
			track.Max.Y -= math.Max(0, fc.LengthOr(ts.MarginBottom, bar.H(), 0))
		} else {
			track.Min.X += math.Max(0, fc.LengthOr(ts.MarginLeft, bar.W(), 0))
			track.Max.X -= math.Max(0, fc.LengthOr(ts.MarginRight, bar.W(), 0))
		}
		if track.Empty() {
			return
		}
		p.paintPart(b, ts, track)
	}
	th := sp.thumb
	if th == nil || !(total > client+0.5) || !(client > 0) {
		return // nothing to scroll: no thumb
	}
	length := track.H()
	minLen := fc.LengthOr(th.MinHeight, 0, 0)
	if !vertical {
		length = track.W()
		minLen = fc.LengthOr(th.MinWidth, 0, 0)
	}
	tl := math.Max(math.Round(length*client/total), minLen)
	if !(tl <= length) || !(tl > 0) {
		return
	}
	off := 0.0
	if mx := total - client; mx > 0 {
		off = math.Round((length - tl) * math.Max(0, math.Min(1, pos/mx)))
	}
	var r geom.Rect
	if vertical {
		r = geom.RectXYWH(track.Min.X, track.Min.Y+off, track.W(), tl)
	} else {
		r = geom.RectXYWH(track.Min.X+off, track.Min.Y, tl, track.H())
	}
	p.paintPart(b, th, r)
}

// paintPart paints a scrollbar part styled ps in r like a box: its
// background and border (the box b provides background images).
func (p *painter) paintPart(b *Box, ps *css.ComputedStyle, r geom.Rect) {
	if ps == nil || r.Empty() || ps.Visibility != css.VisibilityVisible || ps.Display.IsNone() {
		return
	}
	g := makeGeom(ps, r, fc.Border(ps), fc.Edges{})
	p.paintBackground(b, ps, g, g, nil)
	p.paintBorder(ps, g)
}

// sbPal returns the scrollbar palette of a scroll container styled cs:
// its color scheme's, with scrollbar-color applied.
func (t *Tree) sbPal(cs *css.ComputedStyle) *sbColors {
	pal := t.sb(cs)
	sc := cs.ScrollbarColor
	if !sc.Set {
		return pal
	}
	thumb, track := sc.Thumb, sc.Track
	if thumb.Current {
		thumb = cs.Color
	}
	if track.Current {
		track = cs.Color
	}
	c := *pal
	c.thumb, c.arrow, c.overlayThumb = thumb, thumb, thumb
	c.track, c.corner, c.overlayTrack = track, track, track
	return &c
}
