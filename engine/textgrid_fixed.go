package engine

import (
	"math"
	"sync"

	"browser/css"
	"browser/dom"
	"browser/layout"
	"browser/textgrid"
)

// Text mode: boxes sized to the viewport.
//
// Text has no scroll bars, so text mode shows scroll boxes whole
// (textStyle). A position: fixed box that then becomes taller than the
// viewport (a consent dialog with a scrolling body, an overlay with
// inset: 0 and overflow: auto) would move along with the screen and keep
// its end out of reach forever. After a layout, every fixed box taller
// than the viewport becomes absolutely positioned at the place of the
// screen it was on (textTallCheck): the reader scrolls through it like
// the rest of the page. A box sized to one viewport that clips its
// content (an app shell: height: 100vh; overflow: hidden around the
// list that scrolls) grows with its content instead.
//
// In a page nobody scrolls (-dump: no OnTextFrame) a box fixed to the
// bottom of the viewport (a cookie bar, a tab bar) would be stamped over
// the middle of the document: it takes its place in the flow instead.

// textTall is the text-mode state of fixed boxes of a document.
type textTall struct {
	mu    sync.Mutex
	fixed map[*dom.Node]struct{} // fixed boxes seen by the style override
	tall  map[*dom.Node]float64  // fixed boxes made absolute: their top
	// image gates (gateStyle, images off): transparent boxes seen by the
	// style override, and those shown (textGateCheck)
	gated map[*dom.Node]struct{}
	shown map[*dom.Node]struct{}
}

// maxTextFixed bounds textTall.fixed and textTall.tall (forgotten boxes
// stay fixed).
const maxTextFixed = 512

// textViewportStyle is the override step before textStyle (it sees the
// page's own overflow, which textStyle changes).
func (ds *docState) textViewportStyle(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	if n == nil || cs == nil || n.Type != dom.ElementNode || ds.parent != nil {
		return cs
	}
	if cs.Display.IsNone() {
		ds.textTall.forget(n) // shown again later: placed where the screen is then
		return cs
	}
	html := n.Namespace == dom.NamespaceHTML
	if html && (n.LocalName == "html" || n.LocalName == "body") {
		return cs // textStyle
	}
	if html && ds.noImages && gateStyle(cs) {
		cs = ds.textTall.gate(n, cs)
	}
	vpH := ds.viewport().H
	if cs.OverflowY == css.OverflowVisible && cs.MaxHeight.Unit == css.UnitPx && cs.MaxHeight.Value >= 4*textgrid.CellH {
		// a dialog box with a max-height around a scroll box that text
		// mode shows whole: it grows with it rather than letting its text
		// spill out of its background and frame
		cs = cs.Clone()
		cs.MaxHeight = css.LengthNone
	}
	if cs.Position == css.PositionFixed {
		return ds.textFixedStyle(n, cs, vpH)
	}
	if cs.OverflowY == css.OverflowVisible && cs.Height.Unit == css.UnitPx && cs.Height.Value >= 4*textgrid.CellH &&
		ds.textTall.underFixed(n) {
		// the frame of a fixed dialog sized to the screen: as tall as its
		// content (textTallCheck then lets it scroll)
		cs = cs.Clone()
		cs.MinHeight, cs.Height = cs.Height, css.LengthAuto
		return cs
	}
	if cs.Position != css.PositionStatic && cs.Position != css.PositionRelative || !cs.Display.IsBlockLevel() {
		return cs
	}
	clips := func(o css.Overflow) bool { return o == css.OverflowHidden || o == css.OverflowClip }
	if !clips(cs.OverflowY) || !(vpH >= 8*textgrid.CellH) {
		return cs
	}
	screen := func(l css.Length) bool {
		return l.Unit == css.UnitPx && math.Abs(l.Value-vpH) <= textgrid.CellH
	}
	shell := screen(cs.Height) || screen(cs.MaxHeight) && !cs.Height.IsAuto() ||
		cs.Height.Unit == css.UnitPercent && cs.Height.Value >= 100 && nearBody(n)
	if !shell {
		return cs
	}
	c := cs.Clone()
	if clips(cs.OverflowX) {
		c.OverflowX = css.OverflowClip // no scroll container, still cut at the sides
	}
	c.OverflowY = css.OverflowVisible
	c.Height, c.MaxHeight = css.LengthAuto, css.LengthNone
	if cs.MinHeight.IsAuto() || cs.MinHeight.Unit == css.UnitPx && cs.MinHeight.Value < vpH {
		c.MinHeight = css.Px(vpH)
	}
	return c
}

// gate shows image gate n if textGateCheck found its content, and
// otherwise remembers it for textGateCheck.
func (t *textTall) gate(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle {
	if t == nil {
		return cs
	}
	t.mu.Lock()
	_, shown := t.shown[n]
	if !shown {
		if t.gated == nil || len(t.gated) >= maxTextFixed {
			t.gated = map[*dom.Node]struct{}{}
		}
		t.gated[n] = struct{}{}
	}
	t.mu.Unlock()
	if !shown {
		return cs
	}
	c := cs.Clone()
	c.Opacity = 1
	return c
}

// textGateCheck returns the image gates (see gate) whose content is now
// in the document, marked shown (t.mu held).
func (t *textTall) textGateCheck(doc *dom.Document) []*dom.Node {
	var out []*dom.Node
	for n := range t.gated {
		if !n.IsConnected() || n.OwnerDocument != doc {
			delete(t.gated, n)
			continue
		}
		if !gateContent(n) {
			continue
		}
		delete(t.gated, n)
		if t.shown == nil || len(t.shown) >= maxTextFixed {
			t.shown = map[*dom.Node]struct{}{}
		}
		t.shown[n] = struct{}{}
		out = append(out, n)
	}
	for n := range t.shown {
		if !n.IsConnected() || n.OwnerDocument != doc {
			delete(t.shown, n)
		}
	}
	return out
}

// forget drops n from the fixed boxes made absolute.
func (t *textTall) forget(n *dom.Node) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if len(t.tall) > 0 {
		delete(t.tall, n)
	}
	t.mu.Unlock()
}

// underFixed reports an element at most three levels below a fixed box
// (styled before it).
func (t *textTall) underFixed(n *dom.Node) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	p := n.Parent
	for i := 0; i < 3 && p != nil; i, p = i+1, p.Parent {
		if _, ok := t.fixed[p]; ok {
			return true
		}
		if _, ok := t.tall[p]; ok {
			return true
		}
	}
	return false
}

// nearBody reports an element at most three levels below body (an app's
// root wrappers).
func nearBody(n *dom.Node) bool {
	p := n.Parent
	for i := 0; i < 3 && p != nil; i++ {
		if p.IsHTMLElement("body") {
			return true
		}
		p = p.Parent
	}
	return false
}

// textFixedStyle handles a position: fixed box.
func (ds *docState) textFixedStyle(n *dom.Node, cs *css.ComputedStyle, vpH float64) *css.ComputedStyle {
	t := ds.textTall
	if t == nil {
		return cs
	}
	t.mu.Lock()
	top, tall := t.tall[n]
	if !tall {
		if t.fixed == nil || len(t.fixed) >= maxTextFixed {
			t.fixed = map[*dom.Node]struct{}{}
		}
		t.fixed[n] = struct{}{}
	}
	t.mu.Unlock()
	if tall {
		c := cs.Clone()
		c.Position = css.PositionAbsolute
		c.Top, c.Bottom = css.Px(top), css.LengthAuto
		if !cs.Top.IsAuto() && !cs.Bottom.IsAuto() || cs.Height.Unit == css.UnitPx && cs.Height.Value >= vpH-textgrid.CellH {
			// stretched over the screen: as tall as its content, at least
			// a screen (an overlay centring its dialog)
			c.Height, c.MaxHeight = css.LengthAuto, css.LengthNone
			c.MinHeight = css.Px(vpH)
		}
		// a dialog centred with translate(-50%, -50%): from its top
		c.Transform = dropTranslateY(cs.Transform)
		if !cs.Translate.None && cs.Translate.Y.Value != 0 {
			c.Translate.Y = css.Px(0)
		}
		return c
	}
	if ds.p.cfg.OnTextFrame == nil && cs.Top.IsAuto() && !cs.Bottom.IsAuto() &&
		!(cs.Bottom.Value < 0) && !hasTranslateY(cs.Transform) && (cs.Translate.None || cs.Translate.Y.Value == 0) {
		// -dump: a bar fixed to the bottom of the screen is printed where
		// it is in the document rather than over its middle (not one
		// parked below the screen until the reader scrolls)
		c := cs.Clone()
		c.Position = css.PositionStatic
		c.Top, c.Right, c.Bottom, c.Left = css.LengthAuto, css.LengthAuto, css.LengthAuto, css.LengthAuto
		return c
	}
	if (cs.OverflowY == css.OverflowAuto || cs.OverflowY == css.OverflowScroll) && !cs.Top.IsAuto() && !cs.Bottom.IsAuto() {
		// an overlay stretched over the screen whose content scrolls:
		// textStyle shows all of the content, so the box grows with it
		// (textTallCheck then sees it taller than the screen)
		c := cs.Clone()
		if cs.Top.Unit == css.UnitPx && cs.Bottom.Unit == css.UnitPx {
			c.MinHeight = css.Px(math.Max(0, vpH-cs.Top.Value-cs.Bottom.Value))
		}
		c.Bottom = css.LengthAuto
		return c
	}
	return cs
}

// hasTranslateY reports a vertical translation in l.
func hasTranslateY(l css.TransformList) bool {
	for _, f := range l {
		if f.Kind == css.TfTranslateY || (f.Kind == css.TfTranslate || f.Kind == css.TfTranslate3d) && f.L[1].Value != 0 {
			return true
		}
	}
	return false
}

// dropTranslateY returns l without its vertical translations.
func dropTranslateY(l css.TransformList) css.TransformList {
	if !hasTranslateY(l) {
		return l
	}
	out := make(css.TransformList, 0, len(l))
	for _, f := range l {
		switch f.Kind {
		case css.TfTranslateY:
			continue
		case css.TfTranslate, css.TfTranslate3d:
			f.L[1] = css.Px(0)
		}
		out = append(out, f)
	}
	return out
}

// textTallCheck makes the fixed boxes of tree that are taller than the
// viewport absolutely positioned (see above), shows the image gates whose
// content has arrived (textGateCheck) and returns the tree laid out again
// if it did either.
func (ds *docState) textTallCheck(tree *layout.Tree) *layout.Tree {
	t := ds.textTall
	if t == nil || tree == nil || ds.parent != nil {
		return tree
	}
	vp := tree.Viewport()
	t.mu.Lock()
	changed := t.textGateCheck(ds.doc)
	for n := range t.tall {
		if !n.IsConnected() || n.OwnerDocument != ds.doc {
			delete(t.tall, n)
		}
	}
	for n := range t.fixed {
		if !n.IsConnected() || n.OwnerDocument != ds.doc {
			delete(t.fixed, n)
			continue
		}
		b := tree.BoxOf(n)
		if b == nil || b.Style == nil || b.Style.Position != css.PositionFixed {
			continue
		}
		r, ok := tree.BorderBox(n)
		if !ok || !(r.H() > vp.H+textgrid.CellH/2) {
			continue
		}
		y := r.Y() - ds.scrollY // on the screen
		if r.X()+r.W() <= 0 || r.X() >= vp.W || y >= vp.H || y+r.H() <= 0 {
			continue // parked off the screen (a closed drawer)
		}
		top := 0.0
		if l := b.Style.Top; l.Unit == css.UnitPx && l.Value > 0 && l.Value < vp.H/2 {
			top = l.Value // under a fixed header
		}
		top += ds.scrollY - textContainerTop(tree, n)
		if len(t.tall) >= maxTextFixed {
			t.tall = nil
		}
		if t.tall == nil {
			t.tall = map[*dom.Node]float64{}
		}
		t.tall[n] = math.Round(top/textgrid.CellH) * textgrid.CellH
		delete(t.fixed, n)
		changed = append(changed, n)
	}
	t.mu.Unlock()
	if len(changed) == 0 {
		return tree
	}
	ds.res.InvalidateElements(changed)
	ds.resGen++
	ds.p.dirty = true
	if nt := ds.layoutTree(); nt != nil {
		return nt
	}
	return tree
}

// textContainerTop returns the document y of the padding box of the
// containing block n would have if it were absolutely positioned (0: the
// initial containing block).
func textContainerTop(tree *layout.Tree, n *dom.Node) float64 {
	k := 0
	for p := n.Parent; p != nil && p.Type == dom.ElementNode && k < 256; p, k = p.Parent, k+1 {
		b := tree.BoxOf(p)
		if b == nil || b.Style == nil {
			continue
		}
		if b.Style.Position == css.PositionStatic && len(b.Style.Transform) == 0 {
			continue
		}
		r, ok := tree.BorderBox(p)
		if !ok {
			return 0
		}
		return r.Y() + b.Style.BorderTopWidth
	}
	return 0
}
