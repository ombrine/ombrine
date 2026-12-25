package webapi

import (
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
)

// Resolved values (CSSOM §6.7.2 "resolved value") for getComputedStyle.
//
// For the layout-dependent properties below, the resolved value of an
// element that generates a box is its used value in px, as Chromium
// reports it:
//
//   - width/height: the used content-box size (border-box size for
//     box-sizing:border-box). Non-replaced inline boxes report the
//     computed value.
//   - margin-*: the used margin unless the computed value is a fixed
//     length (percentages resolve against the containing block width;
//     auto margins report the space they absorbed).
//   - padding-*: percentages resolved against the containing block width.
//   - top/right/bottom/left: percentages resolve against the containing
//     block for positioned boxes; auto offsets of relatively positioned
//     boxes are the negated opposite offset (or 0px); auto offsets of
//     absolutely positioned boxes are their distance from the containing
//     block's padding edge. Static and sticky boxes keep "auto".
//   - grid-template-columns/rows: the used track sizes of grid containers.
//
// Layout geometry comes from Host.Layout(), which forces a style and
// layout flush (as browsers do for these properties).

// resolvedLonghands are the properties with layout-dependent resolved
// values.
var resolvedLonghands = map[string]bool{
	"width": true, "height": true,
	"margin-top": true, "margin-right": true, "margin-bottom": true, "margin-left": true,
	"padding-top": true, "padding-right": true, "padding-bottom": true, "padding-left": true,
	"top": true, "right": true, "bottom": true, "left": true,
	"grid-template-columns": true, "grid-template-rows": true,
	"transform": true, "transform-origin": true, "perspective-origin": true,
}

// resolvedShorthands are shorthands built from resolvedLonghands.
var resolvedShorthands = map[string]bool{"margin": true, "padding": true, "inset": true}

// usedValue returns the resolved value of layout-dependent properties.
// ok is false when the computed value is the answer.
func (s *styleDecl) usedValue(name string) (string, bool) {
	if s.pseudo != css.PseudoNone || s.el == nil {
		return "", false
	}
	if resolvedShorthands[name] {
		cs := s.computedStyle()
		if cs == nil {
			return "", false
		}
		vals := map[string]string{}
		any := false
		for _, lh := range css.Longhands(name) {
			if v, ok := s.usedValue(lh); ok {
				vals[lh] = v
				any = true
			} else {
				vals[lh] = cs.GetPropertyValue(lh)
			}
		}
		if !any {
			return "", false
		}
		return css.SerializeShorthand(name, vals), true
	}
	if name == "min-width" || name == "min-height" {
		return s.minSizeAuto(name == "min-width")
	}
	if !resolvedLonghands[name] {
		return "", false
	}
	cs := s.computedStyle()
	if cs == nil || layoutIndependent(name, cs) {
		return "", false
	}
	t := s.w.layoutTree()
	if t == nil {
		return "", false
	}
	b := t.BoxOf(s.el)
	if b == nil || b.Node != s.el {
		return "", false
	}
	bb, ok := t.BorderBox(s.el)
	if !ok {
		return "", false
	}
	u := &usedBox{w: s.w, t: t, el: s.el, b: b, cs: cs, bb: bb}
	if !u.isBox() {
		// non-replaced inline boxes: only relative offsets are resolved
		isOffset := name == "top" || name == "right" || name == "bottom" || name == "left"
		if !isOffset || cs.Position != css.PositionRelative {
			return "", false
		}
	}
	if !boxTransformed(b) {
		u.flat = true
	} else if x, y, ok := layoutPos(t, s.el); ok {
		// under a transform, offsets and margins use untransformed layout
		// coordinates (as for offsetLeft/offsetTop)
		u.bb = geom.RectXYWH(x, y, b.W, b.H)
		u.layoutPos = true
	} else {
		// untransformed border-box size; the position stays approximate
		u.bb = geom.RectXYWH(bb.Min.X, bb.Min.Y, b.W, b.H)
	}
	switch name {
	case "width", "height":
		return u.size(name == "width")
	case "margin-top":
		return u.margin(sideTop)
	case "margin-right":
		return u.margin(sideRight)
	case "margin-bottom":
		return u.margin(sideBottom)
	case "margin-left":
		return u.margin(sideLeft)
	case "padding-top":
		return u.padding(sideTop)
	case "padding-right":
		return u.padding(sideRight)
	case "padding-bottom":
		return u.padding(sideBottom)
	case "padding-left":
		return u.padding(sideLeft)
	case "top":
		return u.offset(sideTop)
	case "right":
		return u.offset(sideRight)
	case "bottom":
		return u.offset(sideBottom)
	case "left":
		return u.offset(sideLeft)
	case "transform":
		w, h := u.transformRefBox()
		return u.cs.ResolvedTransform(w, h), true
	case "transform-origin":
		w, h := u.transformRefBox()
		o := u.cs.TransformOrigin
		v := pxValue(o.X.ResolvePx(w)) + " " + pxValue(o.Y.ResolvePx(h))
		if o.Z != 0 {
			v += " " + pxValue(o.Z)
		}
		return v, true
	case "perspective-origin":
		w, h := u.borderSize()
		o := u.cs.PerspectiveOrigin
		return pxValue(o.X.ResolvePx(w)) + " " + pxValue(o.Y.ResolvePx(h)), true
	case "grid-template-columns":
		return u.gridTracks(true)
	case "grid-template-rows":
		return u.gridTracks(false)
	}
	return "", false
}

// layoutIndependent reports whether the resolved value of property name
// is its computed value whatever the layout (no box, px lengths, offsets
// of static boxes), so that reading it needs no layout flush. It mirrors
// the early returns of usedValue's helpers (padding, margin, offset), as
// Blink's IsLayoutDependent does: scripts that poll such values must not
// force a layout per read.
// minSizeAuto is the resolved value of min-width/min-height: auto
// (CSS Sizing 3 §3.2, as Chromium): 0px, except that boxes with a
// non-default aspect-ratio and flex/grid items keep auto; without a box
// (display: none on the element or an ancestor) it is always 0px.
func (s *styleDecl) minSizeAuto(width bool) (string, bool) {
	cs := s.computedStyle()
	if cs == nil {
		return "", false
	}
	l := cs.MinHeight
	if width {
		l = cs.MinWidth
	}
	if l.Unit != css.UnitAuto || l.Calc != nil {
		return "", false
	}
	r := s.w.host.Resolver()
	if r == nil {
		return "", false
	}
	n := s.el
	for depth := 0; n != nil && depth < 4096; depth++ {
		if st := r.Style(n); st != nil && st.Display.Outer == css.DisplayOuterNone {
			return "0px", true
		}
		n = n.ParentElement()
	}
	if ar := cs.AspectRatio; !ar.Auto || ar.Ratio != 0 || ar.W != 0 || ar.H != 0 {
		return "auto", true
	}
	if p := s.el.ParentElement(); p != nil {
		if ps := r.Style(p); ps != nil && (ps.Display.Inner == css.DisplayInnerFlex || ps.Display.Inner == css.DisplayInnerGrid) {
			return "auto", true
		}
	}
	return "0px", true
}

func layoutIndependent(name string, cs *css.ComputedStyle) bool {
	if cs.Display.Outer == css.DisplayOuterNone {
		return true // no box
	}
	switch name {
	case "padding-top":
		return cs.PaddingTop.Unit == css.UnitPx
	case "padding-right":
		return cs.PaddingRight.Unit == css.UnitPx
	case "padding-bottom":
		return cs.PaddingBottom.Unit == css.UnitPx
	case "padding-left":
		return cs.PaddingLeft.Unit == css.UnitPx
	case "margin-top":
		return cs.MarginTop.Unit == css.UnitPx
	case "margin-right":
		return cs.MarginRight.Unit == css.UnitPx
	case "margin-bottom":
		return cs.MarginBottom.Unit == css.UnitPx
	case "margin-left":
		return cs.MarginLeft.Unit == css.UnitPx
	case "top":
		return cs.Position == css.PositionStatic || cs.Top.Unit == css.UnitPx
	case "right":
		return cs.Position == css.PositionStatic || cs.Right.Unit == css.UnitPx
	case "bottom":
		return cs.Position == css.PositionStatic || cs.Bottom.Unit == css.UnitPx
	case "left":
		return cs.Position == css.PositionStatic || cs.Left.Unit == css.UnitPx
	}
	return false
}

type boxSide int

const (
	sideTop boxSide = iota
	sideRight
	sideBottom
	sideLeft
)

func (sd boxSide) horizontal() bool { return sd == sideLeft || sd == sideRight }

func (sd boxSide) opposite() boxSide { return (sd + 2) % 4 }

// usedBox carries the layout data of one element for resolved values.
type usedBox struct {
	w    *Window
	t    *layout.Tree
	el   *dom.Node
	b    *layout.Box
	cs   *css.ComputedStyle
	bb   geom.Rect // border box, document coordinates
	flat bool      // no transform on the box or its ancestors
	// layoutPos: bb's position is in untransformed layout coordinates
	// (a transformed ancestor; see layoutPos)
	layoutPos bool

	cbDone bool
	cb     cbInfo
}

// cbInfo is a containing block rectangle: the content box for in-flow
// boxes, the padding box for absolutely positioned ones.
type cbInfo struct {
	r     geom.Rect
	posOK bool // r's position is known (its size always is)
}

func pxValue(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	v = math.Round(v*1000) / 1000
	if v == 0 {
		v = 0 // no "-0px"
	}
	return css.FormatNumber(v) + "px"
}

// replacedElements are elements whose display:inline box is atomic.
var replacedElements = map[string]bool{
	"img": true, "video": true, "canvas": true, "iframe": true, "embed": true,
	"object": true, "audio": true, "input": true, "select": true, "textarea": true,
	"button": true, "meter": true, "progress": true, "svg": true,
}

// isBox reports whether the element generates a block-like box (Blink's
// LayoutBox): everything but non-replaced inline boxes.
func (u *usedBox) isBox() bool {
	if u.cs.Display.IsInlineFlow() {
		return replacedElements[u.el.LocalName] && (u.el.Namespace == dom.NamespaceHTML || u.el.LocalName == "svg")
	}
	return true
}

// boxTransformed reports whether b or an ancestor box is transformed.
func boxTransformed(b *layout.Box) bool {
	for i := 0; b != nil && i < 4096; i, b = i+1, b.Parent {
		if styleTransformed(b.Style) {
			return true
		}
	}
	return false
}

func styleTransformed(st *css.ComputedStyle) bool {
	return st != nil && (len(st.Transform) > 0 || !st.Translate.None || !st.Rotate.None || !st.Scale.None)
}

func borderH(st *css.ComputedStyle) float64 { return st.BorderLeftWidth + st.BorderRightWidth }
func borderV(st *css.ComputedStyle) float64 { return st.BorderTopWidth + st.BorderBottomWidth }

// contentWidth is the content-box width of box p (untransformed),
// resolving percentage paddings against p's own containing block.
func (u *usedBox) contentWidth(p *layout.Box, depth int) float64 {
	st := p.Style
	if st == nil {
		return p.W
	}
	if p.Node != nil && u.flat {
		if r, ok := u.t.ContentBox(p.Node); ok && u.t.BoxOf(p.Node) == p {
			return r.W()
		}
	}
	cbw := 0.0
	if (st.PaddingLeft.HasPercent() || st.PaddingRight.HasPercent()) && depth < 64 {
		cbw = u.flowCBWidth(p, depth+1)
	}
	return math.Max(0, p.W-borderH(st)-st.PaddingLeft.ResolvePx(cbw)-st.PaddingRight.ResolvePx(cbw))
}

// flowCBWidth is the width of the containing block of an in-flow box p.
func (u *usedBox) flowCBWidth(p *layout.Box, depth int) float64 {
	for q := p.Parent; q != nil; q = q.Parent {
		if q.Style != nil && q.Style.Display.IsInlineFlow() {
			continue
		}
		return u.contentWidth(q, depth)
	}
	return u.t.Viewport().W
}

// contentRect is box p's content box (position known only for element
// boxes).
func (u *usedBox) contentRect(p *layout.Box) cbInfo {
	if p.Node != nil && u.t.BoxOf(p.Node) == p {
		if r, ok := u.t.ContentBox(p.Node); ok {
			if u.flat {
				return cbInfo{r: r, posOK: true}
			}
			w := u.contentWidth(p, 0)
			h := math.Max(0, p.H-borderV(p.Style)-p.Style.PaddingTop.ResolvePx(w)-p.Style.PaddingBottom.ResolvePx(w))
			return cbInfo{r: geom.RectXYWH(r.Min.X, r.Min.Y, w, h)}
		}
	}
	w := u.contentWidth(p, 0)
	h := p.H
	if p.Style != nil {
		cbw := u.flowCBWidth(p, 1)
		h = math.Max(0, p.H-borderV(p.Style)-p.Style.PaddingTop.ResolvePx(cbw)-p.Style.PaddingBottom.ResolvePx(cbw))
	}
	return cbInfo{r: geom.RectXYWH(0, 0, w, h)}
}

// layoutPos returns the border-box origin of n's box in untransformed
// layout coordinates, from the offsetParent chain of Tree.Offset (which
// ignores transforms and scrolling).
func layoutPos(t *layout.Tree, n *dom.Node) (x, y float64, ok bool) {
	for depth := 0; n != nil && depth < 256; depth++ {
		p, r := t.Offset(n)
		if t.BoxOf(n) == nil {
			return 0, 0, false
		}
		x += r.Min.X
		y += r.Min.Y
		if p == nil {
			return x, y, true
		}
		pb := t.BoxOf(p)
		if pb == nil || pb.Style == nil {
			return 0, 0, false
		}
		if p.IsHTMLElement("body") && pb.Style.Position == css.PositionStatic {
			return x, y, true // Offset reports document coordinates here
		}
		// r is relative to p's padding edge
		x += pb.Style.BorderLeftWidth
		y += pb.Style.BorderTopWidth
		n = p
	}
	return 0, 0, false
}

// paddingRect is box p's padding box.
func (u *usedBox) paddingRect(p *layout.Box) cbInfo {
	st := p.Style
	if p.Node != nil && u.layoutPos && st != nil && u.t.BoxOf(p.Node) == p {
		if x, y, ok := layoutPos(u.t, p.Node); ok {
			r := geom.RectXYWH(x, y, p.W, p.H)
			return cbInfo{r: r.Inset(st.BorderTopWidth, st.BorderRightWidth, st.BorderBottomWidth, st.BorderLeftWidth), posOK: true}
		}
	}
	if p.Node != nil {
		if r, ok := u.t.BorderBox(p.Node); ok && st != nil {
			if !u.flat {
				r = geom.RectXYWH(r.Min.X, r.Min.Y, p.W, p.H)
			}
			return cbInfo{r: r.Inset(st.BorderTopWidth, st.BorderRightWidth, st.BorderBottomWidth, st.BorderLeftWidth), posOK: u.flat}
		}
	}
	r := geom.RectXYWH(0, 0, p.W, p.H)
	if st != nil {
		r = r.Inset(st.BorderTopWidth, st.BorderRightWidth, st.BorderBottomWidth, st.BorderLeftWidth)
	}
	return cbInfo{r: r}
}

func (u *usedBox) viewportRect(fixed bool) cbInfo {
	vp := u.t.Viewport()
	x, y := 0.0, 0.0
	if fixed {
		x, y = u.w.host.Scroll()
	}
	return cbInfo{r: geom.RectXYWH(x, y, vp.W, vp.H), posOK: true}
}

// containingBlock finds the element's containing block.
func (u *usedBox) containingBlock() cbInfo {
	if u.cbDone {
		return u.cb
	}
	u.cbDone = true
	switch u.cs.Position {
	case css.PositionAbsolute, css.PositionFixed:
		fixed := u.cs.Position == css.PositionFixed
		u.cb = u.viewportRect(fixed)
		for q := u.b.Parent; q != nil; q = q.Parent {
			if q.Style == nil || q.Node == nil {
				continue
			}
			if styleTransformed(q.Style) || (!fixed && q.Style.Position != css.PositionStatic) {
				u.cb = u.paddingRect(q)
				break
			}
		}
	default:
		u.cb = cbInfo{r: geom.RectXYWH(0, 0, u.t.Viewport().W, u.t.Viewport().H), posOK: true}
		for q := u.b.Parent; q != nil; q = q.Parent {
			if q.Style != nil && q.Style.Display.IsInlineFlow() {
				continue
			}
			u.cb = u.contentRect(q)
			break
		}
	}
	return u.cb
}

func (u *usedBox) isGridChild() bool {
	p := u.b.Parent
	return p != nil && p.Style != nil && p.Style.Display.IsGridContainer()
}

func (u *usedBox) paddingLength(sd boxSide) css.Length {
	switch sd {
	case sideTop:
		return u.cs.PaddingTop
	case sideRight:
		return u.cs.PaddingRight
	case sideBottom:
		return u.cs.PaddingBottom
	}
	return u.cs.PaddingLeft
}

func (u *usedBox) size(width bool) (string, bool) {
	if !u.isBox() {
		return "", false
	}
	cs := u.cs
	var v float64
	if u.isGridChild() && cs.BoxSizing != css.BoxSizingBorderBox &&
		(cs.PaddingLeft.HasPercent() || cs.PaddingRight.HasPercent() || cs.PaddingTop.HasPercent() || cs.PaddingBottom.HasPercent()) {
		if _, bo, pad, ok := u.t.BoxEdges(u.el); ok {
			if width {
				v = u.bb.W() - bo[sideLeft] - bo[sideRight] - pad[sideLeft] - pad[sideRight]
			} else {
				v = u.bb.H() - bo[sideTop] - bo[sideBottom] - pad[sideTop] - pad[sideBottom]
			}
			return pxValue(math.Max(0, v)), true
		}
	}
	cbw := 0.0
	if cs.PaddingLeft.HasPercent() || cs.PaddingRight.HasPercent() || cs.PaddingTop.HasPercent() || cs.PaddingBottom.HasPercent() {
		cbw = u.containingBlock().r.W()
	}
	if width {
		v = u.bb.W()
		if cs.BoxSizing != css.BoxSizingBorderBox {
			v -= borderH(cs) + cs.PaddingLeft.ResolvePx(cbw) + cs.PaddingRight.ResolvePx(cbw)
		}
	} else {
		v = u.bb.H()
		if cs.BoxSizing != css.BoxSizingBorderBox {
			v -= borderV(cs) + cs.PaddingTop.ResolvePx(cbw) + cs.PaddingBottom.ResolvePx(cbw)
		}
	}
	return pxValue(math.Max(0, v)), true
}

func (u *usedBox) padding(sd boxSide) (string, bool) {
	l := u.paddingLength(sd)
	if l.Unit == css.UnitPx {
		return "", false
	}
	if u.isGridChild() {
		if _, _, pad, ok := u.t.BoxEdges(u.el); ok {
			return pxValue(math.Max(0, pad[sd])), true
		}
	}
	return pxValue(math.Max(0, l.ResolvePx(u.containingBlock().r.W()))), true
}

func (u *usedBox) marginLength(sd boxSide) css.Length {
	switch sd {
	case sideTop:
		return u.cs.MarginTop
	case sideRight:
		return u.cs.MarginRight
	case sideBottom:
		return u.cs.MarginBottom
	}
	return u.cs.MarginLeft
}

func (u *usedBox) offsetLength(sd boxSide) css.Length {
	switch sd {
	case sideTop:
		return u.cs.Top
	case sideRight:
		return u.cs.Right
	case sideBottom:
		return u.cs.Bottom
	}
	return u.cs.Left
}

// usedMargin is the used margin in px.
func (u *usedBox) usedMargin(sd boxSide) float64 {
	l := u.marginLength(sd)
	if !l.IsAuto() {
		if u.isGridChild() {
			if mar, _, _, ok := u.t.BoxEdges(u.el); ok {
				return mar[sd]
			}
		}
		return l.ResolvePx(u.containingBlock().r.W())
	}
	cb := u.containingBlock()
	if !cb.posOK {
		return 0
	}
	switch u.cs.Position {
	case css.PositionAbsolute, css.PositionFixed:
		off := u.offsetLength(sd)
		if off.IsAuto() {
			return 0
		}
		base := cb.r.H()
		if sd.horizontal() {
			base = cb.r.W()
		}
		o := off.ResolvePx(base)
		switch sd {
		case sideLeft:
			return u.bb.Min.X - cb.r.Min.X - o
		case sideTop:
			return u.bb.Min.Y - cb.r.Min.Y - o
		case sideRight:
			return cb.r.Max.X - u.bb.Max.X - o
		default:
			return cb.r.Max.Y - u.bb.Max.Y - o
		}
	}
	if p := u.b.Parent; p != nil && p.Style != nil && p.Node != nil && p.Style.Display.IsFlexContainer() {
		return u.flexAutoMargin(p, sd, cb)
	}
	if u.cs.Float != css.FloatNone || !sd.horizontal() || !u.cs.Display.IsBlockLevel() {
		return 0
	}
	// in-flow block-level box in a block container: the auto margin is the
	// distance to the containing block's content edge
	p := u.b.Parent
	if p == nil || p.Style == nil || p.Style.Display.IsFlexContainer() || p.Style.Display.IsGridContainer() || p.Style.Display.IsTable() {
		return 0
	}
	relX := 0.0
	if u.cs.Position == css.PositionRelative {
		relX = u.relOffset(sideLeft)
	}
	if sd == sideLeft {
		return u.bb.Min.X - relX - cb.r.Min.X
	}
	return cb.r.Max.X - (u.bb.Max.X - relX)
}

func (u *usedBox) margin(sd boxSide) (string, bool) {
	l := u.marginLength(sd)
	if l.Unit == css.UnitPx {
		return "", false
	}
	return pxValue(u.usedMargin(sd)), true
}

// relOffset is the used offset of a relatively positioned box on side sd
// (left/top positive moves right/down).
func (u *usedBox) relOffset(sd boxSide) float64 {
	cb := u.containingBlock()
	base := cb.r.H()
	if sd.horizontal() {
		base = cb.r.W()
	}
	if l := u.offsetLength(sd); !l.IsAuto() {
		return l.ResolvePx(base)
	}
	if o := u.offsetLength(sd.opposite()); !o.IsAuto() {
		return -o.ResolvePx(base)
	}
	return 0
}

func (u *usedBox) offset(sd boxSide) (string, bool) {
	l := u.offsetLength(sd)
	pos := u.cs.Position
	if pos == css.PositionStatic || l.Unit == css.UnitPx {
		return "", false
	}
	cb := u.containingBlock()
	if pos == css.PositionSticky {
		// sticky offsets resolve against the nearest scrollport
		cb = u.stickyScrollport()
	}
	base := cb.r.H()
	if sd.horizontal() {
		base = cb.r.W()
	}
	if !l.IsAuto() {
		return pxValue(l.ResolvePx(base)), true
	}
	switch pos {
	case css.PositionSticky:
		return "", false
	case css.PositionRelative:
		return pxValue(u.relOffset(sd)), true
	}
	if !cb.posOK {
		return "", false
	}
	m := u.usedMargin(sd)
	switch sd {
	case sideLeft:
		return pxValue(u.bb.Min.X - cb.r.Min.X - m), true
	case sideTop:
		return pxValue(u.bb.Min.Y - cb.r.Min.Y - m), true
	case sideRight:
		return pxValue(cb.r.Max.X - u.bb.Max.X - m), true
	default:
		return pxValue(cb.r.Max.Y - u.bb.Max.Y - m), true
	}
}

// stickyScrollport is the content box of the nearest scroll container
// ancestor (the viewport if none), against which sticky offsets resolve.
func (u *usedBox) stickyScrollport() cbInfo {
	for q := u.b.Parent; q != nil; q = q.Parent {
		if q.Node != nil && u.t.BoxOf(q.Node) == q && u.t.IsScrollContainer(q.Node) {
			return u.contentRect(q)
		}
	}
	return u.viewportRect(false)
}

// gridTrackSizer is an optional layout.Tree method (requested in
// layout/TODO.md): the used sizes of a grid container's columns and rows
// (implicit tracks included), in px.
type gridTrackSizer interface {
	GridTracks(n *dom.Node) (cols, rows []float64, ok bool)
}

// gridLineNamer is an optional layout.Tree method: the track-list line
// names of each line of GridTracks' columns and rows.
type gridLineNamer interface {
	GridLineNames(n *dom.Node) (cols, rows [][]string, ok bool)
}

// gridSubgridder is an optional layout.Tree method: whether a grid
// container is a subgrid in its column / row axis.
type gridSubgridder interface {
	GridSubgridAxes(n *dom.Node) (cols, rows bool)
}

// subgridLines serializes the resolved value of a subgridded axis with n
// tracks: subgrid followed by the subgrid's own names of each line.
func (u *usedBox) subgridLines(cols bool, n int) string {
	var names [][]string
	if gn, ok := any(u.t).(gridLineNamer); ok {
		if cn, rn, ok := gn.GridLineNames(u.el); ok {
			names = rn
			if cols {
				names = cn
			}
		}
	}
	var sb strings.Builder
	sb.WriteString("subgrid")
	for i := 0; i <= n; i++ {
		sb.WriteString(" [")
		if i < len(names) {
			sb.WriteString(strings.Join(names[i], " "))
		}
		sb.WriteString("]")
	}
	return sb.String()
}

func (u *usedBox) gridTracks(cols bool) (string, bool) {
	if !u.cs.Display.IsGridContainer() {
		return "", false
	}
	list := u.cs.GridTemplateRows
	if cols {
		list = u.cs.GridTemplateColumns
	}
	if list.Masonry {
		return "", false
	}
	if g, ok := any(u.t).(gridTrackSizer); ok {
		c, r, ok := g.GridTracks(u.el)
		if ok {
			sizes := r
			if cols {
				sizes = c
			}
			if list.Subgrid {
				sc, sr := false, false
				if sa, ok := any(u.t).(gridSubgridder); ok {
					sc, sr = sa.GridSubgridAxes(u.el)
				}
				if cols && sc || !cols && sr {
					return u.subgridLines(cols, len(sizes)), true
				}
				list = css.GridTrackList{} // not a subgrid: behaves as none
			}
			if len(sizes) == 0 {
				return "none", true
			}
			if gn, ok := any(u.t).(gridLineNamer); ok {
				if cn, rn, ok := gn.GridLineNames(u.el); ok {
					names := rn
					if cols {
						names = cn
					}
					if names == nil {
						names = [][]string{} // no named lines
					}
					return serializeTracks(list, sizes, names), true
				}
			}
			return serializeTracks(list, sizes, nil), true
		}
	}
	if list.None {
		return "", false
	}
	// Fallback without layout track data: expand the explicit track list
	// when every track has a definite size (px, %, or fr sharing the free
	// space of an otherwise fixed list).
	avail := u.contentSize(cols)
	gap := u.cs.ColumnGap
	if !cols {
		gap = u.cs.RowGap
	}
	gapPx := 0.0
	if !gap.IsNormal() {
		gapPx = gap.ResolvePx(avail)
	}
	var mt []css.TrackSize
	autoRepeat := false
	for _, e := range list.Entries {
		n := 1
		switch e.Repeat {
		case css.RepeatCount:
			n = e.Count
		case css.RepeatAutoFill, css.RepeatAutoFit:
			if e.Repeat == css.RepeatAutoFit {
				return "", false // collapsed empty tracks need item placement
			}
			autoRepeat = true
			sum := 0.0
			for _, t := range e.Tracks {
				if t.Kind != css.TrackBreadth || !t.Max.IsDefinite() || t.Max.Unit == css.UnitFr {
					return "", false
				}
				sum += t.Max.ResolvePx(avail) + gapPx
			}
			if sum <= 0 {
				return "", false
			}
			n = int(math.Floor((avail + gapPx) / sum))
			if n < 1 {
				n = 1
			}
		}
		if n > 1000 || len(mt)+n*len(e.Tracks) > 1000 {
			return "", false
		}
		for i := 0; i < n; i++ {
			mt = append(mt, e.Tracks...)
		}
	}
	if len(mt) == 0 {
		return "", false
	}
	var names [][]string
	if !autoRepeat {
		names = explicitLineNames(list, len(mt))
	} else {
		names = make([][]string, len(mt)+1)
	}
	sizes := make([]float64, len(mt))
	fixed, fr := 0.0, 0.0
	for i, t := range mt {
		if t.Kind != css.TrackBreadth {
			return "", false
		}
		switch {
		case t.Max.Unit == css.UnitFr:
			fr += t.Max.Value
		case t.Max.IsDefinite():
			sizes[i] = math.Max(0, t.Max.ResolvePx(avail))
			fixed += sizes[i]
		default:
			return "", false
		}
	}
	if fr > 0 {
		if !cols || u.gridHasItems() {
			return "", false // fr sizes depend on content
		}
		free := avail - fixed - gapPx*float64(len(mt)-1)
		if free < 0 {
			free = 0
		}
		if fr < 1 {
			fr = 1
		}
		for i, t := range mt {
			if t.Max.Unit == css.UnitFr {
				sizes[i] = free * t.Max.Value / fr
			}
		}
	}
	if !cols && u.gridHasItems() {
		// implicit rows may follow the explicit ones
		return "", false
	}
	return serializeTracks(list, sizes, names), true
}

func (u *usedBox) gridHasItems() bool {
	for _, k := range u.b.Kids {
		if k.Style != nil && k.Style.Position != css.PositionAbsolute && k.Style.Position != css.PositionFixed {
			return true
		}
	}
	return false
}

// contentSize is the element's content-box width (cols) or height.
func (u *usedBox) contentSize(cols bool) float64 {
	cbw := u.containingBlock().r.W()
	cs := u.cs
	if cols {
		return math.Max(0, u.bb.W()-borderH(cs)-cs.PaddingLeft.ResolvePx(cbw)-cs.PaddingRight.ResolvePx(cbw))
	}
	return math.Max(0, u.bb.H()-borderV(cs)-cs.PaddingTop.ResolvePx(cbw)-cs.PaddingBottom.ResolvePx(cbw))
}

// serializeTracks writes track sizes with line names. names (len(sizes)+1
// entries) gives the names before each line; when nil, names come from
// the explicit list (one entry per explicit track, repeat() expanded).
func serializeTracks(list css.GridTrackList, sizes []float64, names [][]string) string {
	if names == nil {
		names = explicitLineNames(list, len(sizes))
	}
	var parts []string
	for i, s := range sizes {
		if i < len(names) && len(names[i]) > 0 {
			parts = append(parts, "["+strings.Join(names[i], " ")+"]")
		}
		parts = append(parts, pxValue(s))
	}
	if len(sizes) < len(names) && len(names[len(sizes)]) > 0 {
		parts = append(parts, "["+strings.Join(names[len(sizes)], " ")+"]")
	}
	return strings.Join(parts, " ")
}

// explicitLineNames expands the line names of a track list for n tracks
// (only lists without auto repetition; otherwise no names).
func explicitLineNames(list css.GridTrackList, n int) [][]string {
	out := make([][]string, 0, n+1)
	var pending []string
	for _, e := range list.Entries {
		cnt := 1
		if e.Repeat == css.RepeatCount {
			cnt = e.Count
		} else if e.Repeat != css.RepeatNone {
			return nil
		}
		for i := 0; i < cnt && len(out) <= n; i++ {
			for j := range e.Tracks {
				var ln []string
				if j < len(e.LineNames) {
					ln = e.LineNames[j]
				}
				out = append(out, append(pending, ln...))
				pending = nil
			}
			if len(e.LineNames) > len(e.Tracks) {
				pending = append(pending, e.LineNames[len(e.Tracks)]...)
			}
		}
	}
	pending = append(pending, list.TrailingNames...)
	for len(out) < n {
		out = append(out, pending)
		pending = nil
	}
	if len(out) > n {
		out = out[:n]
		pending = nil
	}
	return append(out, pending)
}

// flexAutoMargin is the used value of an auto margin of a flex item of the
// single-line flex container p: auto margins share the free space of the
// line equally (main axis), or of the cross size (cross axis).
func (u *usedBox) flexAutoMargin(p *layout.Box, sd boxSide, cb cbInfo) float64 {
	pst := p.Style
	rowDir := pst.FlexDirection == css.FlexDirectionRow || pst.FlexDirection == css.FlexDirectionRowReverse
	main := sd.horizontal() == rowDir
	axisSize := func(r geom.Rect, horiz bool) float64 {
		if horiz {
			return r.W()
		}
		return r.H()
	}
	start, end := sideTop, sideBottom
	if sd.horizontal() {
		start, end = sideLeft, sideRight
	}
	horiz := sd.horizontal()
	if !main {
		used := axisSize(u.bb, horiz)
		autos := 0
		for _, s := range []boxSide{start, end} {
			if l := u.marginLength(s); l.IsAuto() {
				autos++
			} else {
				used += l.ResolvePx(cb.r.W())
			}
		}
		free := axisSize(cb.r, horiz) - used
		if autos == 0 || free <= 0 {
			return 0
		}
		return free / float64(autos)
	}
	if pst.FlexWrap != css.FlexWrapNowrap {
		return 0
	}
	gap := pst.ColumnGap
	if !rowDir {
		gap = pst.RowGap
	}
	used, autos, items := 0.0, 0, 0
	for _, k := range p.Kids {
		if k.Node == nil || k.Node.Type != dom.ElementNode || k.Style == nil ||
			k.Style.Position == css.PositionAbsolute || k.Style.Position == css.PositionFixed {
			continue
		}
		kb, ok := u.t.BorderBox(k.Node)
		if !ok {
			continue
		}
		if !u.flat {
			kb = geom.RectXYWH(kb.Min.X, kb.Min.Y, k.W, k.H)
		}
		items++
		used += axisSize(kb, horiz)
		ks := k.Style
		ms := []css.Length{ks.MarginTop, ks.MarginBottom}
		if horiz {
			ms = []css.Length{ks.MarginLeft, ks.MarginRight}
		}
		for _, m := range ms {
			if m.IsAuto() {
				autos++
			} else {
				used += m.ResolvePx(cb.r.W())
			}
		}
		if items > 10000 {
			return 0
		}
	}
	if items > 1 && !gap.IsNormal() {
		used += gap.ResolvePx(axisSize(cb.r, horiz)) * float64(items-1)
	}
	free := axisSize(cb.r, horiz) - used
	if autos == 0 || free <= 0 {
		return 0
	}
	return free / float64(autos)
}

// borderSize is the untransformed border-box size.
func (u *usedBox) borderSize() (w, h float64) { return u.bb.W(), u.bb.H() }

// transformRefBox is the size of the transform reference box (CSS
// Transforms §transform-box; for CSS boxes fill-box maps to content-box
// and stroke-box/view-box to border-box).
func (u *usedBox) transformRefBox() (w, h float64) {
	w, h = u.borderSize()
	switch u.cs.TransformBox {
	case css.TransformBoxContentBox, css.TransformBoxFillBox:
		cbw := u.containingBlock().r.W()
		cs := u.cs
		w = math.Max(0, w-borderH(cs)-cs.PaddingLeft.ResolvePx(cbw)-cs.PaddingRight.ResolvePx(cbw))
		h = math.Max(0, h-borderV(cs)-cs.PaddingTop.ResolvePx(cbw)-cs.PaddingBottom.ResolvePx(cbw))
	}
	return w, h
}
