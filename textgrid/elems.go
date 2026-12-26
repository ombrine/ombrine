package textgrid

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
)

// isControl reports the form controls that are drawn lynx-style.
func isControl(n *dom.Node) bool {
	switch {
	case n.IsHTMLElement("input"):
		return n.InputType() != "hidden"
	case n.IsHTMLElement("select"), n.IsHTMLElement("button"):
		return true
	}
	return false
}

func textType(t string) bool {
	switch t {
	case "text", "search", "url", "tel", "email", "password", "number", "", "date", "time", "datetime-local",
		"month", "week", "color", "range":
		return true
	}
	return false
}

// kindOf classifies an interactive element; ok is false for elements
// that are not interactive.
func kindOf(n *dom.Node) (ElemKind, bool) {
	if n.Namespace != dom.NamespaceHTML {
		if n.Namespace == dom.NamespaceSVG && n.LocalName == "a" && n.IsFocusableByDefault() {
			return ElemLink, true
		}
		return 0, false
	}
	switch n.LocalName {
	case "a", "area":
		if n.HasAttribute("href") {
			return ElemLink, true
		}
	case "iframe", "frame":
		// frames are not painted in text mode: a link to the document
		if u := n.ResolveURLAttr("src"); strings.HasPrefix(u, "http:") || strings.HasPrefix(u, "https:") || strings.HasPrefix(u, "file:") {
			return ElemLink, true
		}
	case "input":
		switch t := n.InputType(); t {
		case "hidden":
			return 0, false
		case "checkbox":
			return ElemCheckbox, true
		case "radio":
			return ElemRadio, true
		case "submit", "reset", "button", "image":
			return ElemButton, true
		case "file":
			return ElemFile, true
		default:
			return ElemText, true
		}
	case "textarea":
		return ElemTextArea, true
	case "select":
		return ElemSelect, true
	case "button":
		return ElemButton, true
	case "summary":
		if n.IsFocusableByDefault() {
			return ElemOther, true
		}
	}
	if n.IsContentEditable() && (n.Parent == nil || !n.Parent.IsContentEditable()) {
		return ElemTextArea, true
	}
	if v, ok := n.GetAttribute("tabindex"); ok {
		if i, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && i >= 0 {
			return ElemOther, true
		}
	}
	switch n.GetAttr("role") {
	case "button", "link", "checkbox", "tab", "menuitem", "option", "switch":
		return ElemOther, true
	}
	return 0, false
}

func clipText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		r := []rune(s)
		s = string(r[:n])
	}
	return s
}

// isPUA reports a Private Use Area character: icon fonts map their
// pictures there, and text mode never draws web fonts, so such a
// character is no text (a cell of tofu at best).
func isPUA(r rune) bool {
	return r >= 0xE000 && r <= 0xF8FF || r >= 0xF0000 && r <= 0xFFFFD || r >= 0x100000 && r <= 0x10FFFD
}

// noPUA removes Private Use Area characters from s.
func noPUA(s string) string {
	if !strings.ContainsFunc(s, isPUA) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isPUA(r) {
			return ' '
		}
		return r
	}, s)
}

// labelKey names the <label for=id> elements of one tree (the document
// or a shadow root: ids are tree-scoped).
type labelKey struct {
	root *dom.Node
	id   string
}

// maxLabels bounds the labels with a for attribute remembered per render.
const maxLabels = 20000

// elemCtx is the state of one elems run.
type elemCtx struct {
	r *renderer
	// labels maps the trees' ids to the first label for them
	labels map[labelKey]*dom.Node
	// relabel are the bracketed button labels to redraw once all
	// elements are drawn (they may run on into blank cells after the
	// button, which must not belong to a later element)
	relabel []relabel
	// altRects are the image labels drawn ([alt]): an overlapping image
	// does not write its label over another's
	altRects []Rect
	// layer marks the cells under an opaque box of a positioned layer
	// (fixed, absolute, sticky or z-indexed: dialogs, banners, menus):
	// only there can an element be covered (nil: nowhere); layerAll:
	// too many such boxes to mark, every cell may be
	layer    []bool
	layerAll bool
	marked   int
}

// maxLayerCells bounds the cells marked for positioned layers.
const maxLayerCells = 8 << 20

// maxImgs bounds the images labelled per render.
const maxImgs = 50000

type relabel struct {
	i     int // index into Grid.Elems
	row   int
	end   int // the old label ran to column end (text overflowing the box)
	label string
}

// elems collects the interactive elements, marks their cells and draws
// the form controls. It walks the flat tree: controls in shadow trees
// (web components, consent banners) are elements too.
func (r *renderer) elems() {
	g := r.g
	x := &elemCtx{r: r}
	focused := r.doc.Focused()
	links := 0
	var empty []int // elements showing no text (labelEmpty)
	k := 0
	root := &r.doc.Node
	var imgs []*dom.Node
	walkFlat(root, func(n *dom.Node) bool {
		if k++; k > 1000000 {
			return false
		}
		if n.Type != dom.ElementNode {
			return true
		}
		switch {
		case n.IsHTMLElement("img"):
			if len(imgs) < maxImgs {
				imgs = append(imgs, n)
			}
		case n.IsHTMLElement("label"):
			x.addLabel(n)
		case RaisedCents(n):
			r.cents(n) // cents.go
		}
		if iconLigature(n) {
			r.blankIcon(n)
		}
		x.addLayer(n)
		return true
	})
	for _, n := range imgs {
		x.image(n)
	}
	walkFlat(root, func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if len(g.Elems) >= maxElems {
			return false
		}
		kind, ok := kindOf(n)
		if !ok {
			return true
		}
		cs := r.res.Style(n)
		if cs == nil || cs.Visibility != css.VisibilityVisible || cs.PointerEvents == css.PointerEventsNone && kind == ElemLink {
			return kind != ElemSelect
		}
		// a form control under opacity 0 is reachable only when it is
		// laid over visible content of its own widget (a shop's submit
		// input over a styled label, a menu's checkbox over its heading,
		// a native select over its styled value), or through its label;
		// invisible links stay hidden (skip links, closed menus)
		overlay := false
		if t := r.transparentAt(n); t != nil {
			if cs.PointerEvents == css.PointerEventsNone || kind == ElemText || kind == ElemTextArea || kind == ElemLink ||
				kind == ElemOther || !ownOverlay(n, t) {
				if kind == ElemCheckbox || kind == ElemRadio {
					x.labelEntry(n, kind, cs, focused)
				}
				return kind != ElemSelect
			}
			overlay = true
		}
		e := Elem{Kind: kind, Node: n, MaxLength: -1, Focus: n == focused}
		var rects []Rect
		// the parts an overflow clip hides are not the element's cells
		// (links of a nav bar wrapped below its fixed height, carousel
		// cards scrolled out of their strip)
		clips, _ := r.tree.ClipChain(n, nil)
		if kind == ElemLink || kind == ElemOther {
			for _, cr := range r.tree.ClientRects(n) {
				cc := clipTo(cr, clips)
				if cc.W() <= 2 || cc.H() <= 2 {
					continue // a pixel: visually hidden (sr-only skip links)
				}
				if rr := g.clip(cellRect(cc)); !rr.Empty() {
					rects = append(rects, rr)
				}
				if len(rects) > 64 {
					break
				}
			}
		} else if bb, ok := r.tree.BorderBox(n); ok && !bb.Empty() && bb.W() > 2 && bb.H() > 2 {
			// (a control of 1-2 px is visually hidden: sr-only)
			if rr := g.clip(cellRect(clipTo(bb, clips))); !rr.Empty() {
				rects = append(rects, rr)
			}
		} else if ok && kind == ElemButton && bb.W() >= 2*CellW && bb.H() <= 2 {
			// an empty button (an icon one whose picture is not drawn)
			// has no line of its own: the row its bracket cells sit on,
			// when nothing else is there
			cb := clipTo(bb, clips)
			row := int(math.Floor(cb.Min.Y / CellH))
			if rr := g.clip(Rect{C0: edgeCol(cb.Min.X), R0: row, C1: edgeCol(cb.Max.X), R1: row + 1}); !rr.Empty() && cb.W() > 0 {
				free := true
				for c := rr.C0; c < rr.C1 && free; c++ {
					free = r.freeCell(c, rr.R0) || g.Cells[rr.R0*g.Cols+c].Line != 0
				}
				if free {
					rects = append(rects, rr)
				}
			}
		}
		if kind == ElemLink && len(rects) == 0 && n.Namespace == dom.NamespaceSVG {
			rects = x.svgLinkRects(n)
		}
		if n.IsHTMLElement("area") {
			rects = nil // image maps: listed, no cells
		}
		frame := n.IsHTMLElement("iframe") || n.IsHTMLElement("frame")
		if frame {
			if len(rects) == 0 || rects[0].C1-rects[0].C0 < 3 || rects[0].R1-rects[0].R0 < 1 {
				return true // hidden frames (trackers) are not listed
			}
			rects = []Rect{{C0: rects[0].C0, R0: rects[0].R0, C1: rects[0].C1, R1: rects[0].R0 + 1}}
		}
		// under an opaque overlay (a dialog, a cookie banner, an open
		// menu): links lose the parts it covers, controls all of it
		if kind == ElemLink || kind == ElemOther {
			rects = x.uncovered(n, rects)
		} else if len(rects) > 0 && x.covered(n, rects[0]) {
			rects = nil
		}
		if overlay && (len(rects) == 0 || !x.showsText(rects)) {
			// an invisible control over nothing visible: a decoy, or a
			// checkbox whose label is elsewhere
			if kind == ElemCheckbox || kind == ElemRadio {
				x.labelEntry(n, kind, cs, focused)
			}
			return kind != ElemSelect
		}
		if len(rects) == 0 && kind != ElemLink {
			return kind != ElemSelect
		}
		e.Rects = rects
		idx := int32(len(g.Elems) + 1)
		switch kind {
		case ElemLink:
			links++
			e.N = links
			e.URL = n.ResolveURLAttr("href")
			e.Empty = !frame && emptyElement(n)
			if frame {
				e.URL = n.ResolveURLAttr("src")
			} else if e.URL == "" {
				e.URL = strings.TrimSpace(n.GetAttr("href"))
			}
			e.Target = n.GetAttr("target")
			e.Download = n.HasAttribute("download")
			e.Current = strings.EqualFold(strings.TrimSpace(n.GetAttr("aria-current")), "page")
		default:
			x.control(&e, cs, !overlay)
		}
		e.Label = x.accLabel(n)
		if frame {
			l := e.Label
			if l == "" {
				if u, err := url.Parse(e.URL); err == nil && u.Host != "" {
					l = u.Host
				} else {
					l = clipText(e.URL, 60)
				}
			}
			e.Label = "frame: " + l
		}
		// an empty link laid over a card (a stretched link) does not
		// take the cells of the elements it covers: their text keeps
		// its own element (and its -dump marker)
		x.mark(rects, idx, !(kind == ElemLink && e.Empty) && !overlay)
		switch {
		case overlay:
			// the text under it is its label
			if t := clipText(noPUA(r.cellsText(rects)), 500); t != "" {
				e.Text = t
			}
		case kind == ElemLink || kind == ElemOther:
			e.Text = clipText(noPUA(r.cellsText(rects)), 500)
		case kind == ElemButton && n.IsHTMLElement("button") && e.Text == "":
			// a borderless button (control sets the text of bordered
			// ones) or an empty one: its text, an image label inside it
			// unwrapped
			e.Text = clipText(noPUA(r.cellsText(rects)), 500)
			if strings.HasPrefix(e.Text, "[") && strings.HasSuffix(e.Text, "]") {
				e.Text = strings.TrimSpace(e.Text[1 : len(e.Text)-1])
			}
		}
		if e.Text == "" && len(rects) > 0 && (kind == ElemLink || kind == ElemOther || kind == ElemButton) {
			empty = append(empty, len(g.Elems))
		}
		if e.Focus {
			g.Focus = len(g.Elems)
		}
		g.Elems = append(g.Elems, e)
		return kind != ElemSelect // options are listed in the element
	})
	// labels last, so that they run on only into cells no element uses:
	// buttons whose text did not fit first, then icon elements
	for _, rl := range x.relabel {
		e := &g.Elems[rl.i]
		r.bracketLabel(e, int32(rl.i+1), rl.row, rl.end, rl.label)
	}
	for _, i := range empty {
		r.labelEmpty(&g.Elems[i], int32(i+1))
	}
}

// mark gives the cells of rects to element idx; with steal false only
// the cells no element has yet.
func (x *elemCtx) mark(rects []Rect, idx int32, steal bool) {
	g := x.r.g
	for _, rr := range rects {
		for row := rr.R0; row < rr.R1; row++ {
			for c := rr.C0; c < rr.C1; c++ {
				if cell := &g.Cells[row*g.Cols+c]; steal || cell.Elem == 0 {
					cell.Elem = idx
				}
			}
		}
	}
}

// showsText reports whether rects hold characters that no element has
// taken: the visible content an invisible control is laid over.
func (x *elemCtx) showsText(rects []Rect) bool {
	g := x.r.g
	for _, rr := range rects {
		for row := rr.R0; row < rr.R1; row++ {
			for c := rr.C0; c < rr.C1; c++ {
				cell := g.Cells[row*g.Cols+c]
				if cell.R != 0 && cell.R != ' ' && !isPUA(cell.R) && cell.Elem == 0 {
					return true
				}
			}
		}
	}
	return false
}

// ownOverlay reports whether the transparent element t (n or an
// ancestor of it) hides n alone: n itself, or a wrapper with no text or
// other interactive element of its own. A whole menu or panel at opacity
// 0 (closed, fading in) is hidden, whatever shows under it.
func ownOverlay(n, t *dom.Node) bool {
	if t == n {
		return true
	}
	ok := true
	k := 0
	walkFlat(t, func(c *dom.Node) bool {
		if k++; k > 200 || !ok {
			ok = false
			return false
		}
		if c == n {
			return false
		}
		switch c.Type {
		case dom.TextNode:
			if strings.TrimSpace(c.Data) != "" {
				ok = false
			}
		case dom.ElementNode:
			if c != t {
				if _, interactive := kindOf(c); interactive {
					ok = false
				}
			}
		}
		return true
	})
	return ok
}

// addLabel remembers a <label for=id>.
func (x *elemCtx) addLabel(n *dom.Node) {
	id, ok := n.GetAttribute("for")
	if !ok || id == "" {
		return
	}
	if x.labels == nil {
		x.labels = map[labelKey]*dom.Node{}
	}
	if len(x.labels) >= maxLabels {
		return
	}
	key := labelKey{root: n.Root(), id: id}
	if _, dup := x.labels[key]; !dup {
		x.labels[key] = n
	}
}

// labelOf returns the label of a labelable control: the label that
// contains it, else the first label for its id in its tree.
func (x *elemCtx) labelOf(n *dom.Node) *dom.Node {
	for p, d := n.Parent, 0; p != nil && d < 32; p, d = p.Parent, d+1 {
		if p.IsHTMLElement("label") {
			return p
		}
	}
	if id, ok := n.GetAttribute("id"); ok && id != "" && x.labels != nil {
		return x.labels[labelKey{root: n.Root(), id: id}]
	}
	return nil
}

// labelEntry lists an invisible checkbox or radio through its visible
// label (menu toggles styled as headings): an element of n's kind whose
// cells are the label's. It reports whether it did.
func (x *elemCtx) labelEntry(n *dom.Node, kind ElemKind, cs *css.ComputedStyle, focused *dom.Node) bool {
	r, g := x.r, x.r.g
	if len(g.Elems) >= maxElems {
		return false
	}
	l := x.labelOf(n)
	if l == nil {
		return false
	}
	if _, interactive := kindOf(l); interactive {
		return false // listed on its own
	}
	ls := r.res.Style(l)
	if ls == nil || ls.Visibility != css.VisibilityVisible || r.transparentAt(l) != nil {
		return false
	}
	var rects []Rect
	clips, _ := r.tree.ClipChain(l, nil)
	for _, cr := range r.tree.ClientRects(l) {
		if rr := g.clip(cellRect(clipTo(cr, clips))); !rr.Empty() {
			rects = append(rects, rr)
		}
		if len(rects) > 64 {
			break
		}
	}
	rects = x.uncovered(l, rects)
	if len(rects) == 0 || !x.showsText(rects) {
		return false
	}
	e := Elem{Kind: kind, Node: n, MaxLength: -1, Focus: n == focused, Rects: rects}
	x.control(&e, cs, false)
	e.Text = clipText(noPUA(r.cellsText(rects)), 500)
	e.Label = x.accLabel(n)
	idx := int32(len(g.Elems) + 1)
	x.mark(rects, idx, false)
	if e.Focus {
		g.Focus = len(g.Elems)
	}
	g.Elems = append(g.Elems, e)
	return true
}

// clipTo cuts r (document px) to the overflow clips of its element
// (layout.Tree.ClipChain).
func clipTo(r geom.Rect, clips []layout.ClipAncestor) geom.Rect {
	for _, c := range clips {
		if c.ClipX {
			r.Min.X, r.Max.X = max(r.Min.X, c.Rect.Min.X), min(r.Max.X, c.Rect.Max.X)
		}
		if c.ClipY {
			r.Min.Y, r.Max.Y = max(r.Min.Y, c.Rect.Min.Y), min(r.Max.Y, c.Rect.Max.Y)
		}
	}
	return r
}

// maxHitTests bounds the overlay tests of a rendering (only elements on
// cells of a positioned layer are tested).
const maxHitTests = 8000

// maxRectTests bounds the rectangles of one element tested for an overlay
// (the rest share the last result).
const maxRectTests = 8

// flatParent returns n's parent in the flat tree (a shadow tree's
// children have their host as parent, slotted nodes their slot).
func flatParent(n *dom.Node) *dom.Node {
	if p := n.FlatTreeParent(); p != nil {
		return p
	}
	return n.ShadowIncludingParent()
}

// flatContains reports whether a is b or a flat-tree ancestor of b.
func flatContains(a, b *dom.Node) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Contains(b) {
		return true
	}
	for x, d := b, 0; x != nil && d < 512; x, d = flatParent(x), d+1 {
		if x == a {
			return true
		}
	}
	return false
}

// covered reports whether the middle of rr (a cell rectangle of element
// n) is under an opaque box that is neither n's ancestor nor inside it:
// a dialog or banner painted over the element, whose text the painter
// has already hidden. Controls and labels drawn by elems must not show
// through either.
func (x *elemCtx) covered(n *dom.Node, rr Rect) bool {
	r := x.r
	if !x.layerAll {
		c, row := (rr.C0+rr.C1)/2, (rr.R0+rr.R1)/2
		if x.layer == nil || c < 0 || row < 0 || c >= r.g.Cols || row >= r.g.Rows || !x.layer[row*r.g.Cols+c] {
			return false // no opaque layer there
		}
	}
	if r.hits++; r.hits > maxHitTests {
		return false
	}
	px := (float64(rr.C0+rr.C1) / 2) * CellW
	py := (float64(rr.R0+rr.R1) / 2) * CellH
	hit, _ := r.tree.HitTest(px, py)
	if hit == nil || hit == n || flatContains(n, hit) || flatContains(hit, n) {
		return false
	}
	for d, e := 0, hit; e != nil && d < 64; d, e = d+1, flatParent(e) {
		if flatContains(e, n) {
			return false // a common ancestor: nothing opaque on the way
		}
		if e.Type != dom.ElementNode {
			continue
		}
		if cs := r.res.Style(e); cs != nil && cs.BackgroundColor.A >= 230 {
			return true
		}
	}
	return false
}

// uncovered returns the rectangles of rects (element n's) that no opaque
// overlay covers.
func (x *elemCtx) uncovered(n *dom.Node, rects []Rect) []Rect {
	out := rects[:0]
	cov := false
	for i, rr := range rects {
		if i < maxRectTests {
			cov = x.covered(n, rr)
		}
		if !cov {
			out = append(out, rr)
		}
	}
	return out
}

// addLayer marks the cells of n's box when n is an opaque box in a
// positioned layer (elemCtx.layer).
func (x *elemCtx) addLayer(n *dom.Node) {
	r, g := x.r, x.r.g
	if x.layerAll {
		return
	}
	cs := r.res.Style(n)
	if cs == nil || cs.BackgroundColor.A < 230 || !x.inLayer(n) {
		return
	}
	bb, ok := r.tree.BorderBox(n)
	if !ok || bb.Empty() || bb.H() > 1.5*math.Max(r.tree.Viewport().H, 24*CellH) {
		// (taller than the viewport: a page wrapper, not an overlay)
		return
	}
	b := g.clip(cellRect(bb))
	if b.Empty() {
		return
	}
	area := (b.C1 - b.C0) * (b.R1 - b.R0)
	if x.marked += area; x.marked > maxLayerCells {
		x.layerAll, x.layer = true, nil
		return
	}
	if x.layer == nil {
		x.layer = make([]bool, len(g.Cells))
	}
	for row := b.R0; row < b.R1; row++ {
		l := x.layer[row*g.Cols+b.C0 : row*g.Cols+b.C1]
		for i := range l {
			l[i] = true
		}
	}
}

// inLayer reports whether n or a near flat-tree ancestor is positioned
// out of flow (fixed, absolute), sticky, or positioned with a z-index:
// boxes that may be painted over other content.
func (x *elemCtx) inLayer(n *dom.Node) bool {
	for e, d := n, 0; e != nil && d < 32; e, d = flatParent(e), d+1 {
		if e.Type != dom.ElementNode {
			if e.Type == dom.DocumentNode {
				break
			}
			continue
		}
		cs := x.r.res.Style(e)
		if cs == nil {
			continue
		}
		switch cs.Position {
		case css.PositionFixed, css.PositionAbsolute, css.PositionSticky:
			return true
		case css.PositionStatic:
		default:
			if !cs.ZIndex.Auto {
				return true
			}
		}
	}
	return false
}

// transparentAt returns the element under opacity 0 that hides n (n
// itself or a flat-tree ancestor), nil if none: hidden controls overlaid
// on a styled label, as Wikipedia's menu checkboxes.
func (r *renderer) transparentAt(n *dom.Node) *dom.Node {
	for d := 0; n != nil && d < 64; d, n = d+1, flatParent(n) {
		if n.Type != dom.ElementNode {
			if n.Type == dom.DocumentNode {
				break
			}
			continue // a shadow root
		}
		if cs := r.res.Style(n); cs != nil && cs.Opacity < 0.05 {
			return n
		}
	}
	return nil
}

// cellsText returns the characters in the cells of rects.
func (r *renderer) cellsText(rects []Rect) string {
	var b strings.Builder
	for i, rr := range rects {
		if i > 0 {
			b.WriteByte(' ')
		}
		for row := rr.R0; row < rr.R1; row++ {
			if row > rr.R0 {
				b.WriteByte(' ')
			}
			for c := rr.C0; c < rr.C1; c++ {
				cell := r.g.Cells[row*r.g.Cols+c]
				if cell.R != 0 {
					b.WriteRune(cell.R)
				} else if cell.W == 0 && cell.Line == 0 && !(c > 0 && r.g.Cells[row*r.g.Cols+c-1].W == 2) {
					b.WriteByte(' ')
				}
			}
			if b.Len() > 4000 {
				return b.String()
			}
		}
	}
	return b.String()
}

// accLabel returns an element's label for when it shows no text.
func (x *elemCtx) accLabel(n *dom.Node) string {
	if v := strings.TrimSpace(noPUA(n.GetAttr("aria-label"))); v != "" {
		return clipText(v, 200)
	}
	labelable := n.IsHTMLElement("input") && !buttonType(n.InputType()) || n.IsHTMLElement("select") || n.IsHTMLElement("textarea")
	if labelable {
		// a field's label is its <label>, never a checkbox's or radio's
		// value (often a URL or an id)
		if l := x.labelOf(n); l != nil {
			if v := strings.TrimSpace(noPUA(hiddenText(l))); v != "" {
				return clipText(v, 200)
			}
		}
		if v := strings.TrimSpace(n.GetAttr("title")); v != "" {
			return clipText(v, 200)
		}
		if t := n.InputType(); n.IsHTMLElement("input") && t != "checkbox" && t != "radio" {
			// (a text field: its value, what the status line shows)
			return clipText(strings.TrimSpace(n.GetAttr("value")), 200)
		}
		return ""
	}
	for _, a := range []string{"title", "alt", "value"} {
		if v := strings.TrimSpace(noPUA(n.GetAttr(a))); v != "" {
			return clipText(v, 200)
		}
	}
	// an image inside (icon links)
	var alt string
	k := 0
	walkFlat(n, func(c *dom.Node) bool {
		if k++; alt != "" || k > 200 {
			return false
		}
		if c.Type == dom.ElementNode && c != n {
			if v := strings.TrimSpace(c.GetAttr("alt")); v != "" && c.IsHTMLElement("img") {
				alt = v
			} else if v := strings.TrimSpace(noPUA(c.GetAttr("aria-label"))); v != "" {
				alt = v
			} else if v := strings.TrimSpace(c.GetAttr("title")); v != "" {
				alt = v
			} else if c.Namespace == dom.NamespaceSVG && c.LocalName == "title" {
				alt = strings.TrimSpace(c.TextContent())
			}
		}
		return true
	})
	if alt == "" {
		// its text, which shows no characters (clipped away or
		// transparent: a rating's "4,3 sur 5 étoiles" over a sprite; an
		// icon font's ligature, "shopping_cart")
		alt = strings.TrimSpace(noPUA(hiddenText(n)))
		if iconName(alt) {
			alt = strings.ReplaceAll(alt, "_", " ")
		}
	}
	return clipText(alt, 200)
}

func buttonType(t string) bool {
	switch t {
	case "submit", "reset", "button", "image":
		return true
	}
	return false
}

// hiddenText returns the first 200 or so bytes of n's text (flat tree),
// spaces collapsed.
func hiddenText(n *dom.Node) string {
	var b strings.Builder
	k := 0
	walkFlat(n, func(c *dom.Node) bool {
		if k++; k > 200 || b.Len() > 200 {
			return false
		}
		if c.Type == dom.TextNode && c.Parent != nil && !c.Parent.IsHTMLElement("script") && !c.Parent.IsHTMLElement("style") {
			b.WriteString(c.Data)
			b.WriteByte(' ')
		}
		return true
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// iconName reports an icon font ligature name: one lowercase ASCII word,
// digits and underscores allowed ("expand_more", "shopping_cart").
func iconName(s string) bool {
	if s == "" || len(s) > 40 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// iconLigature reports an element of a ligature icon font (Material
// Icons and Symbols, by class or Angular's mat-icon) whose whole text is
// one icon name: text mode draws no web fonts, so the name would show as
// a word.
func iconLigature(n *dom.Node) bool {
	if n.Namespace != dom.NamespaceHTML {
		return false
	}
	icon := n.LocalName == "mat-icon"
	if !icon {
		cls := n.GetAttr("class")
		if cls == "" || !strings.Contains(cls, "symbols") && !strings.Contains(cls, "icons") {
			return false
		}
		for _, c := range strings.Fields(cls) {
			if strings.HasPrefix(c, "material-icons") || strings.HasPrefix(c, "material-symbols") ||
				strings.HasPrefix(c, "google-symbols") {
				icon = true
				break
			}
		}
	}
	if !icon {
		return false
	}
	t := n.FirstChild
	if t == nil || t.Type != dom.TextNode || t.NextSibling != nil {
		return false
	}
	return iconName(strings.TrimSpace(t.Data))
}

// blankIcon clears the cells of an icon font ligature (iconLigature).
func (r *renderer) blankIcon(n *dom.Node) {
	g := r.g
	for i, cr := range r.tree.ClientRects(n) {
		if i >= 4 {
			break
		}
		rr := g.clip(cellRect(cr))
		for row := rr.R0; row < rr.R1 && row-rr.R0 < 4; row++ {
			for c := rr.C0; c < rr.C1; c++ {
				cell := &g.Cells[row*g.Cols+c]
				if cell.R != 0 && (cell.R == '_' || cell.R >= 'a' && cell.R <= 'z' || cell.R >= '0' && cell.R <= '9') {
					cell.R, cell.W = 0, 0
					cell.Attr &^= Bold | Italic | Underline | Strike | Dim
				}
			}
		}
	}
}

// strWidth returns the cells lbl takes.
func strWidth(lbl []rune) int {
	w := 0
	for _, ch := range lbl {
		w += cellWidthOf(ch)
	}
	return w
}

// freeCell reports a cell a label may run on into: no character (or an
// icon font's tofu), no border, no element.
func (r *renderer) freeCell(c, row int) bool {
	g := r.g
	cell := g.Cells[row*g.Cols+c]
	return (cell.R == 0 && cell.Line == 0 || isPUA(cell.R)) && cell.Elem == 0 && !(c > 0 && g.Cells[row*g.Cols+c-1].W == 2)
}

// roomCell reports a cell a new label (a button's, an image's) may run on
// into: a free cell or a space, with the cell after it also one (a blank
// stays between the label and the text that follows).
func (r *renderer) roomCell(c, row int) bool {
	g := r.g
	sp := func(c int) bool {
		if c >= g.Cols {
			return true
		}
		cell := g.Cells[row*g.Cols+c]
		return r.freeCell(c, row) || cell.R == ' ' && cell.Elem == 0
	}
	return c < g.Cols && sp(c) && sp(c+1)
}

// labelEmpty writes the label of an element that shows no text (an icon
// link or button: "[label]"). The label may run on into blank cells to
// the right of the element, which then belong to it; with no room for a
// bracketed label a "*" marks the element.
func (r *renderer) labelEmpty(e *Elem, idx int32) {
	g := r.g
	rr := e.Rects[0]
	row := rr.R0 + (rr.R1-rr.R0-1)/2
	if rr.C1 <= rr.C0 || row < 0 || row >= g.Rows {
		return
	}
	if e.Kind == ElemButton && (rr.C1-rr.C0 >= 3 && g.Cells[row*g.Cols+rr.C0].R == '[' || rr.C1-rr.C0 == 2 && rr.R1-rr.R0 == 1) {
		// an icon button: the label between its brackets
		r.bracketLabel(e, idx, row, rr.C1, e.Label)
		return
	}
	// Keep the element's own vertical box borders intact so an icon-only
	// link's label does not overwrite its side lines.
	c0, c1 := rr.C0, rr.C1
	hasRightBorder := false
	if c0 < c1 && g.Cells[row*g.Cols+c0].R == 0 && g.Cells[row*g.Cols+c0].Line != 0 {
		c0++
	}
	if c1 > c0 && g.Cells[row*g.Cols+c1-1].R == 0 && g.Cells[row*g.Cols+c1-1].Line != 0 {
		c1--
		hasRightBorder = true
	}
	if c1 <= c0 {
		return
	}
	lbl := []rune(e.Label)
	generic := false
	if len(lbl) == 0 && e.Kind == ElemLink {
		lbl, generic = []rune("link"), true
	}
	lw := strWidth(lbl)
	// room: the element's interior cells plus the blank cells after them
	end := c1
	if !hasRightBorder {
		for end < g.Cols && end-c0 < lw+2 && r.freeCell(end, row) {
			end++
		}
	}
	text := []rune{'*'}
	if len(lbl) > 0 && end-c0 >= 3 {
		if lw <= end-c0-2 {
			text = append(append([]rune{'['}, lbl...), ']')
		} else if !generic {
			if fit := fitLabel(lbl, end-c0-2); len(fit) >= 4 {
				// "[4,3 sur…]" rather than "[4,3 sur ]"
				text = append(append([]rune{'['}, fit...), ']')
			}
		}
	}
	c := c0
	for _, ch := range text {
		cw := cellWidthOf(ch)
		if c+cw > end {
			break
		}
		r.put(c, row, ch, 0)
		for k := c; k < c+cw; k++ {
			g.Cells[row*g.Cols+k].Elem = idx
		}
		c += cw
	}
	if c > rr.C1 {
		e.Rects = append(e.Rects, Rect{C0: rr.C1, R0: row, C1: c, R1: row + 1})
	}
}

// fitLabel returns lbl cut to room cells: whole words and "…" when they
// do not all fit ("Ouvrir le…"), a word cut anywhere when the words
// would leave too much room unused ("Natural Langua…", "Ouvr…"); leading opening punctuation is dropped from a cut
// label ("新着…", not "「新…"). It never returns more than room cells.
func fitLabel(lbl []rune, room int) []rune {
	if room <= 0 || len(lbl) == 0 {
		return nil
	}
	if strWidth(lbl) <= room {
		return lbl
	}
	for len(lbl) > 1 && (unicode.In(lbl[0], unicode.Ps, unicode.Pi) || lbl[0] == ' ') {
		lbl = lbl[1:]
	}
	if room == 1 {
		if cellWidthOf(lbl[0]) == 1 {
			return lbl[:1]
		}
		return []rune{'…'}
	}
	k, w := 0, 0
	for k < len(lbl) && w+cellWidthOf(lbl[k]) <= room-1 {
		w += cellWidthOf(lbl[k])
		k++
	}
	cut := wordCut(lbl, k)
	if cut < 3 && k >= 3 || cut == 0 || 3*cut < 2*k {
		cut = k // (whole words would lose too much)
	}
	for cut > 0 && lbl[cut-1] == ' ' {
		cut--
	}
	if cut == 0 {
		return []rune{'…'}
	}
	return append(append([]rune{}, lbl[:cut]...), '…')
}

// bracketLabel writes label between the brackets of a bordered button
// on row: in the button when it fits, else running on into the blank
// cells after it (which then belong to the button), else cut with "…".
// The cells [C0, end) of row held the old label and are cleared first.
func (r *renderer) bracketLabel(e *Elem, idx int32, row, end int, label string) {
	g := r.g
	rr := e.Rects[0]
	if row < 0 || row >= g.Rows || rr.C1-rr.C0 < 2 {
		return
	}
	end = clampInt(max(end, rr.C1), rr.C1, g.Cols)
	for c := rr.C0; c < end; c++ {
		if cell := g.Cells[row*g.Cols+c]; cell.Elem == idx || cell.Elem == 0 {
			r.put(c, row, ' ', 0)
		}
	}
	lbl := []rune(label)
	lw := strWidth(lbl)
	stop := rr.C1 // the closing bracket's cell + 1
	if lw+2 > rr.C1-rr.C0 {
		stop = end
		for stop < g.Cols && stop-rr.C0 < lw+2 && (stop < end || r.roomCell(stop, row)) {
			stop++
		}
		lbl = fitLabel(lbl, stop-rr.C0-2)
		if w := strWidth(lbl); w+2 < stop-rr.C0 {
			stop = max(rr.C1, rr.C0+w+2)
		}
	}
	r.put(rr.C0, row, '[', 0)
	c := rr.C0 + 1
	for _, ch := range lbl {
		if c+cellWidthOf(ch) > stop-1 {
			break
		}
		c += r.put(c, row, ch, 0)
	}
	r.put(stop-1, row, ']', 0)
	for k := rr.C0; k < stop; k++ {
		g.Cells[row*g.Cols+k].Attr &^= Border
		if k >= rr.C1 {
			g.Cells[row*g.Cols+k].Elem = idx
		}
	}
	if stop > rr.C1 {
		e.Rects = append(e.Rects, Rect{C0: rr.C1, R0: row, C1: stop, R1: row + 1})
	}
}

// wordCut returns the length of the longest run of whole words of lbl
// that ends at or before rune k (lbl[:k] itself when no space is in it:
// a single long word is cut anywhere), without trailing spaces.
func wordCut(lbl []rune, k int) int {
	k = min(max(k, 0), len(lbl))
	cut := k
	if k < len(lbl) && lbl[k] != ' ' {
		for cut > 0 && lbl[cut-1] != ' ' {
			cut--
		}
		if cut == 0 {
			cut = k
		}
	}
	for cut > 0 && lbl[cut-1] == ' ' {
		cut--
	}
	return cut
}

func cellWidthOf(r rune) int {
	if w := runeWidth(r); w > 0 {
		return w
	}
	return 1
}

// put writes a character into cell (c, row), keeping its colours unless
// attr asks otherwise.
func (r *renderer) put(c, row int, ch rune, attr Attr) int {
	g := r.g
	if ch < 0x20 || ch >= 0x7f && ch < 0xa0 {
		// C0/C1 controls and DEL from a field value or label (set by
		// script) never reach the cells: Dump writes them out raw
		ch = '\uFFFD'
	}
	w := cellWidthOf(ch)
	if c < 0 || row < 0 || row >= g.Rows || c+w > g.Cols {
		return w
	}
	i := row*g.Cols + c
	// no orphaned half of a wide character: writing over its right half
	// drops its left half, and over its left half its right half
	if g.Cells[i].W == 2 && c+1 < g.Cols {
		g.Cells[i+1].R, g.Cells[i+1].W = 0, 0
	} else if g.Cells[i].R == 0 && c > 0 && g.Cells[i-1].W == 2 {
		g.Cells[i-1].R, g.Cells[i-1].W = 0, 0
	}
	cell := &g.Cells[i]
	cell.R, cell.W = ch, uint8(w)
	cell.Attr = cell.Attr&^(Bold|Italic|Underline|Strike|Dim) | attr
	cell.Line = 0
	if g.Comb != nil {
		delete(g.Comb, i)
	}
	if w == 2 {
		g.Cells[i+1].R, g.Cells[i+1].W, g.Cells[i+1].Line = 0, 0, 0
	}
	return w
}

// control fills in a form control's state and, with draw, draws it into
// its cells: text fields [value___], checkboxes [x], radios (*), selects
// [label v], buttons [label]. (Controls laid invisible over content of
// their own are not drawn.)
func (x *elemCtx) control(e *Elem, cs *css.ComputedStyle, draw bool) {
	r := x.r
	n := e.Node
	e.Disabled = n.IsDisabled()
	e.Name = n.GetAttr("name")
	if n.IsHTMLElement("input") {
		e.Type = n.InputType()
	}
	b := e.Rects[0]
	row := b.R0 + (b.R1-b.R0-1)/2
	if e.Kind == ElemTextArea {
		row = b.R0
	}
	inner := Rect{C0: b.C0, R0: row, C1: b.C1, R1: row + 1}
	_, bw, _, _ := r.tree.BoxEdges(n)
	brackets := bw[3] > 0 && bw[1] > 0 && b.C1-b.C0 >= 3
	if brackets && e.Kind != ElemTextArea {
		inner.C0++
		inner.C1--
	}
	var attr Attr
	if e.Disabled {
		attr = Dim
	}
	open, close := '[', ']'
	switch e.Kind {
	case ElemText, ElemFile:
		e.Value = n.Value()
		e.ReadOnly = n.HasAttribute("readonly")
		e.Placeholder = clipText(n.GetAttr("placeholder"), 200)
		if v, ok := n.GetAttribute("maxlength"); ok {
			if m, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && m >= 0 {
				e.MaxLength = m
			}
		}
		e.Field = inner
		if e.Kind == ElemFile || !draw {
			break // layout draws "No file chosen"
		}
		shown, fattr := e.Value, attr
		if e.Type == "password" {
			shown = strings.Repeat("*", utf8.RuneCountInString(e.Value))
		}
		if shown == "" && e.Placeholder != "" {
			shown, fattr = e.Placeholder, attr|Dim
		}
		c := inner.C0
		for _, ch := range shown {
			if c+cellWidthOf(ch) > inner.C1 {
				break
			}
			c += r.put(c, row, ch, fattr|Underline)
		}
		for ; c < inner.C1; c++ {
			r.put(c, row, '_', attr)
		}
	case ElemTextArea:
		e.Value, e.Type = n.Value(), "textarea"
		if !n.IsHTMLElement("textarea") {
			e.Value, e.Type = n.TextContent(), "contenteditable"
		}
		e.ReadOnly = n.HasAttribute("readonly")
		e.Placeholder = clipText(n.GetAttr("placeholder"), 200)
		e.Field = Rect{C0: b.C0 + 1, R0: b.R0 + 1, C1: b.C1 - 1, R1: b.R1 - 1}
		if e.Field.Empty() {
			e.Field = b
		}
		if bw[1] == 0 && bw[3] == 0 && draw {
			// a borderless text area (a one-line search box): marked
			// like a text field, its text (painted) underlined and the
			// rest of its first row a ____ line
			e.Field = Rect{C0: b.C0, R0: b.R0, C1: b.C1, R1: b.R1}
			for c := b.C0; c < b.C1; c++ {
				cell := &r.g.Cells[b.R0*r.g.Cols+c]
				if cell.R == 0 && cell.Line == 0 && !(c > 0 && r.g.Cells[b.R0*r.g.Cols+c-1].W == 2) {
					r.put(c, b.R0, '_', attr)
				} else {
					cell.Attr |= Underline
				}
			}
		}
		brackets = false
	case ElemCheckbox, ElemRadio:
		e.Checked = n.Checked()
		if !draw {
			break
		}
		mark := ' '
		if e.Checked {
			mark = 'x'
			if e.Kind == ElemRadio {
				mark = '*'
			}
		}
		if e.Kind == ElemRadio {
			open, close = '(', ')'
		}
		for rr := b.R0; rr < b.R1; rr++ {
			for c := inner.C0; c < inner.C1; c++ {
				r.put(c, rr, ' ', attr)
				r.g.Cells[rr*r.g.Cols+c].BG = 0
			}
		}
		r.put(inner.C0+(inner.C1-inner.C0-1)/2, row, mark, attr|Bold)
		if !brackets && b.C1-b.C0 < 3 {
			// no room for brackets: the mark alone
			r.put(b.C0, row, mark, attr|Bold)
		}
	case ElemSelect:
		e.Multiple = n.IsMultipleSelect()
		group := ""
		for _, o := range n.Options() {
			if len(e.Options) >= 2000 {
				break
			}
			if p := o.Parent; p != nil && p.IsHTMLElement("optgroup") {
				group = clipText(p.GetAttr("label"), 100)
			} else {
				group = ""
			}
			e.Options = append(e.Options, Option{Label: clipText(o.OptionText(), 200), Selected: o.Selected(),
				Disabled: o.IsDisabled(), Group: group})
		}
		if so := n.SelectedOption(); so != nil {
			e.Value = clipText(so.OptionText(), 200)
		}
		e.Field = inner
		if e.Multiple && b.R1-b.R0 > 1 {
			// A multi-row listbox keeps its box border rather than
			// bracketing its middle option.
			brackets = false
		}
		if !e.Multiple && b.R1-b.R0 <= 2 && draw {
			c := inner.C0
			for _, ch := range e.Value {
				if c+cellWidthOf(ch) > inner.C1-1 {
					break
				}
				c += r.put(c, row, ch, attr)
			}
			for ; c < inner.C1-1; c++ {
				r.put(c, row, ' ', attr)
			}
			if inner.C1-1 >= inner.C0 {
				r.put(inner.C1-1, row, 'v', attr)
			}
		}
	case ElemButton:
		if n.IsHTMLElement("input") {
			e.Value = n.GetAttr("value")
			if e.Value == "" {
				switch e.Type {
				case "submit":
					e.Value = "Submit"
				case "reset":
					e.Value = "Reset"
				case "image":
					e.Value = n.GetAttr("alt")
				}
			}
			e.Text = clipText(e.Value, 200)
		}
		if brackets && draw {
			x.buttonBrackets(e, b, attr)
			return
		}
	}
	if brackets && draw {
		r.brackets(b, row, row, open, close, attr)
	}
}

// brackets draws open at the left edge of box b on row ro and close at
// its right edge on row rc, blanking the edges of its other rows (their
// border strokes).
func (r *renderer) brackets(b Rect, ro, rc int, open, close rune, attr Attr) {
	for rr := b.R0; rr < b.R1; rr++ {
		o, cl := ' ', ' '
		if rr == ro {
			o = open
		}
		if rr == rc {
			cl = close
		}
		r.put(b.C0, rr, o, attr)
		r.put(b.C1-1, rr, cl, attr)
		r.g.Cells[rr*r.g.Cols+b.C0].Attr &^= Border
		r.g.Cells[rr*r.g.Cols+b.C1-1].Attr &^= Border
	}
}

// rowText returns the characters of row in columns [c0, c1), one rune
// per cell (wide characters once), with blanks, icon font tofu and the
// drawings of form fields (a text field's ____ under a button laid over
// it) as spaces.
func (r *renderer) rowText(row, c0, c1 int) []rune {
	g := r.g
	out := make([]rune, 0, max(0, c1-c0))
	for c := max(c0, 0); c < min(c1, g.Cols); c++ {
		cell := g.Cells[row*g.Cols+c]
		switch {
		case cell.R == 0 && c > 0 && g.Cells[row*g.Cols+c-1].W == 2:
			continue
		case cell.R == 0 || isPUA(cell.R) || cell.Elem > 0 && int(cell.Elem) <= len(g.Elems) && g.Elems[cell.Elem-1].IsField():
			out = append(out, ' ')
		default:
			out = append(out, cell.R)
		}
	}
	return out
}

// buttonBrackets draws the brackets of a bordered button (box b) around
// the rows that hold its label, "[" before the first and "]" after the
// last, and sets e.Text to the label. A label the brackets would cut
// (text wider than the box sized for a proportional font: "[ €2]" for
// "€25"), the [alt] of an image in the button, or a box with no text is
// left to bracketLabel, after all elements are drawn.
func (x *elemCtx) buttonBrackets(e *Elem, b Rect, attr Attr) {
	r, g := x.r, x.r.g
	n := e.Node
	first, last := -1, -1
	var parts []string
	for row := b.R0; row < b.R1 && row-b.R0 < 64; row++ {
		if s := strings.TrimSpace(string(r.rowText(row, b.C0, b.C1))); s != "" {
			if first < 0 {
				first = row
			}
			last = row
			parts = append(parts, s)
		}
	}
	mid := b.R0 + (b.R1-b.R0-1)/2
	if first < 0 {
		// no text: an icon button (labelEmpty) or an input whose value
		// does not show
		r.brackets(b, mid, mid, '[', ']', attr)
		for c := b.C0 + 1; c < b.C1-1; c++ {
			if g.Cells[mid*g.Cols+c].Elem != 0 {
				r.put(c, mid, ' ', attr) // another field's ____
			}
		}
		if !n.IsHTMLElement("input") {
			e.Text = ""
		}
		return
	}
	text := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	if first != last {
		// a label on several rows: bracketed as one
		r.brackets(b, first, last, '[', ']', attr)
		if !n.IsHTMLElement("input") {
			e.Text = clipText(text, 500)
		}
		return
	}
	row := first
	label := text
	full := clipText(noPUA(hiddenText(n)), 200)
	if n.IsHTMLElement("input") {
		full = e.Text
	}
	if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		// an image's [alt] (or "[alt…]") inside the button
		label = strings.TrimSpace(strings.TrimSuffix(text[1:len(text)-1], "…"))
		if alt := imgAlt(n); alt != "" {
			label = alt
		}
		full = label
		text = "" // (redrawn)
	}
	collide := r.charAt(b.C0, row) || r.charAt(b.C1-1, row)
	if full != label && full != "" && strings.Contains(full, label) &&
		(collide || r.charAt(b.C1, row) || r.charAt(b.C1-2, row) && strings.HasPrefix(full, label)) {
		// the whole label: the brackets would cut it, it ran out of the
		// box, or the box clipped it (text sized for a proportional font)
		label = full
	}
	if !n.IsHTMLElement("input") || e.Text == "" {
		e.Text = clipText(label, 500)
	}
	// the cells the old label takes, overflow past the box included
	end := b.C1
	lr := []rune(label)
	if line := r.rowText(row, b.C0, min(g.Cols, b.C1+strWidth(lr)+1)); len(line) > 0 {
		if i := strings.Index(string(line), label); i >= 0 {
			if e := b.C0 + strWidth([]rune(string(line)[:i])) + strWidth(lr); e > end {
				end = e
			}
		}
	}
	if !collide && end == b.C1 && label == text {
		r.brackets(b, row, row, '[', ']', attr)
		return
	}
	// edges of the other rows now, the label row later
	for rr := b.R0; rr < b.R1; rr++ {
		if rr != row {
			r.put(b.C0, rr, ' ', attr)
			r.put(b.C1-1, rr, ' ', attr)
			g.Cells[rr*g.Cols+b.C0].Attr &^= Border
			g.Cells[rr*g.Cols+b.C1-1].Attr &^= Border
		}
	}
	x.relabel = append(x.relabel, relabel{i: len(g.Elems), row: row, end: end, label: label})
}

// svgLinkRects returns the cells of a link in an inline SVG (SVG content
// has no boxes of its own): where its text shows in the cells of the
// outermost <svg>, which no element has taken yet.
func (x *elemCtx) svgLinkRects(n *dom.Node) []Rect {
	r, g := x.r, x.r.g
	var root *dom.Node
	for p, d := n.Parent, 0; p != nil && d < 64; p, d = p.Parent, d+1 {
		if p.Namespace == dom.NamespaceSVG && p.LocalName == "svg" {
			root = p
		}
		if p.Type != dom.ElementNode || p.Namespace == dom.NamespaceHTML {
			break
		}
	}
	if root == nil {
		return nil
	}
	text := strings.TrimSpace(noPUA(hiddenText(n)))
	if text == "" || len(text) > 200 {
		return nil
	}
	bb, ok := r.tree.BorderBox(root)
	if !ok || bb.Empty() {
		return nil
	}
	clips, _ := r.tree.ClipChain(root, nil)
	b := g.clip(cellRect(clipTo(bb, clips)))
	w := strWidth([]rune(text))
	for row := b.R0; row < b.R1 && row-b.R0 < 200; row++ {
		line := string(r.rowText(row, b.C0, b.C1))
		for off := 0; off < len(line); {
			i := strings.Index(line[off:], text)
			if i < 0 {
				break
			}
			c := b.C0 + strWidth([]rune(line[:off+i]))
			free := true
			for k := c; k < c+w && k < g.Cols; k++ {
				free = free && g.Cells[row*g.Cols+k].Elem == 0
			}
			if free {
				return []Rect{{C0: c, R0: row, C1: min(c+w, g.Cols), R1: row + 1}}
			}
			off += i + len(text)
		}
	}
	return nil
}

// charAt reports a character in cell (c, row) (not a blank, a border or
// an icon font's tofu).
func (r *renderer) charAt(c, row int) bool {
	g := r.g
	if c < 0 || c >= g.Cols || row < 0 || row >= g.Rows {
		return false
	}
	cell := g.Cells[row*g.Cols+c]
	return cell.R != 0 && cell.R != ' ' && !isPUA(cell.R)
}

// imgAlt returns the alt text of the first image in n.
func imgAlt(n *dom.Node) string {
	var alt string
	k := 0
	walkFlat(n, func(c *dom.Node) bool {
		if k++; alt != "" || k > 200 {
			return false
		}
		if c.IsHTMLElement("img") {
			alt = clipText(c.GetAttr("alt"), 200)
		}
		return true
	})
	return alt
}

// image draws an image's alternative text as [alt] over its box (the
// layout's broken-image box holds the alt text plus a little room),
// running on into blank cells after the box when the box is too narrow.
// The layout's own drawing of the alt text (the top row of the box) is
// cleared, also when no label fits (small avatars).
func (x *elemCtx) image(n *dom.Node) {
	r, g := x.r, x.r.g
	if r.opts.Images {
		return
	}
	alt, has := n.GetAttribute("alt")
	alt = clipText(alt, 300)
	if !has || alt == "" {
		return
	}
	if cs := r.res.Style(n); cs == nil || cs.Visibility != css.VisibilityVisible {
		return // (text mode's small icons)
	}
	if r.transparentAt(n) != nil {
		return // under opacity 0 (a box kept hidden until its picture loads)
	}
	bb, ok := r.tree.BorderBox(n)
	if !ok || bb.Empty() {
		return
	}
	clips, _ := r.tree.ClipChain(n, nil)
	b := g.clip(cellRect(clipTo(bb, clips)))
	if b.Empty() {
		return
	}
	row := b.R0 + (b.R1-b.R0-1)/2
	if x.covered(n, Rect{C0: b.C0, R0: row, C1: b.C1, R1: row + 1}) {
		return // under a dialog: nothing of it shows
	}
	r.clearAlt(b, alt)
	label := []rune("[" + alt + "]")
	w := strWidth(label)
	end := b.C1
	if w > b.C1-b.C0 {
		// too long for the box: the blank cells after it, then the
		// words that fit, "[alt…]"
		for end < g.Cols && end-b.C0 < w && b.C1-b.C0 >= 6 && r.roomCell(end, row) {
			// (not from small pictures: an avatar beside a name)
			end++
		}
		if w > end-b.C0 {
			if end-b.C0-2 < 4 {
				return // no room for a label (a small avatar)
			}
			lbl := fitLabel(label[1:len(label)-1], end-b.C0-2)
			label = append(append([]rune{'['}, lbl...), ']')
		}
		end = min(end, b.C0+strWidth(label))
	}
	lr := Rect{C0: b.C0, R0: row, C1: max(end, b.C1), R1: row + 1}
	for _, o := range x.altRects {
		if o.R0 == row && o.C0 < lr.C1 && lr.C0 < o.C1 {
			return // an image over another (a collage): one label
		}
	}
	if len(x.altRects) < 4096 {
		x.altRects = append(x.altRects, lr)
	}
	for c2 := b.C0; c2 < b.C1; c2++ {
		r.put(c2, row, ' ', 0)
	}
	c := b.C0
	for _, ch := range label {
		c += r.put(c, row, ch, 0)
	}
}

// clearAlt clears the rows of image box b that show (the start of) the
// alt text: the layout draws it at the top of a broken image's box.
func (r *renderer) clearAlt(b Rect, alt string) {
	g := r.g
	for row := b.R0; row < b.R1 && row-b.R0 < 3; row++ {
		s := strings.Join(strings.Fields(string(r.rowText(row, b.C0, b.C1))), " ")
		if s == "" || !strings.HasPrefix(alt, s) {
			continue
		}
		for c := b.C0; c < b.C1; c++ {
			cell := &g.Cells[row*g.Cols+c]
			if cell.R != 0 && cell.Elem == 0 {
				r.put(c, row, ' ', 0)
				cell.R, cell.W = 0, 0
			}
		}
	}
}

// emptyElement reports an element with no content: no child but
// whitespace text (and comments), so nothing a marker could follow.
func emptyElement(n *dom.Node) bool {
	k := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if k++; k > 64 {
			return false
		}
		switch c.Type {
		case dom.TextNode:
			if strings.TrimSpace(c.Data) != "" {
				return false
			}
		case dom.CommentNode:
		default:
			return false
		}
	}
	return true
}
