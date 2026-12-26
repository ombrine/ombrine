package layout

import (
	"math"
	"sort"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Selection is a DOM range to highlight when painting (Tree.Selection).
// Boundary points follow the DOM Range conventions: for text nodes the
// offset counts UTF-16 code units, for other nodes it is a child index.
// Start must not be after End (an inverted range paints nothing).
type Selection struct {
	StartNode   *dom.Node
	StartOffset int
	EndNode     *dom.Node
	EndOffset   int
}

// defaultSelectionBG is the highlight color used without a ::selection
// background (Chrome's default on Linux, approximately).
var defaultSelectionBG = css.Color{R: 51, G: 144, B: 255, A: 110}

// textMap maps offsets in the collapsed paragraph text of one text box to
// UTF-16 offsets in its DOM text node.
type textMap struct {
	root *Box
	bs   int     // paragraph offset of the box's first byte
	dom  []int32 // dom[k]: UTF-16 offset for paragraph offset bs+k (len = text length + 1)
}

// textMapOf builds (and caches) the offset map of text box b.
func (t *Tree) textMapOf(b *Box) *textMap {
	if b == nil || b.kind != kindText || b.Node == nil || b.Node.Type != dom.TextNode {
		return nil
	}
	if tm, ok := t.textMaps[b]; ok {
		return tm
	}
	root := b.ifcRoot
	if root == nil || root.ifc == nil {
		return nil
	}
	d := root.ifc
	items := d.base
	if items == nil {
		items = d.items
	}
	bs, be := -1, -1
	for i := range items {
		it := &items[i]
		if it.box != b || it.kind != itText {
			continue
		}
		if bs < 0 || it.start < bs {
			bs = it.start
		}
		if it.end > be {
			be = it.end
		}
	}
	if bs < 0 || be > len(d.para) || bs > be {
		if t.textMaps == nil {
			t.textMaps = map[*Box]*textMap{}
		}
		t.textMaps[b] = nil
		return nil
	}
	proc := d.para[bs:be]
	src := b.text
	data := b.Node.Data
	tm := &textMap{root: root, bs: bs, dom: make([]int32, len(proc)+1)}
	// incremental UTF-16 counter over data
	cpos, cu := 0, 0
	conv := func(j int) int32 {
		target := b.domOff() + j
		if target > len(data) {
			target = len(data)
		}
		if target < cpos {
			cpos, cu = 0, 0
		}
		for cpos < target {
			r, sz := utf8.DecodeRuneInString(data[cpos:])
			if cpos+sz > target {
				break
			}
			cpos += sz
			if r >= 0x10000 {
				cu += 2
			} else {
				cu++
			}
		}
		return int32(cu)
	}
	isWS := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
	i, j := 0, 0
	for i < len(proc) {
		tm.dom[i] = conv(j)
		if j >= len(src) {
			i++
			continue
		}
		pc, sc := proc[i], src[j]
		switch {
		case pc == sc:
			i++
			j++
			if isWS(pc) {
				// a collapsed white-space run maps onto one space
				for j < len(src) && isWS(src[j]) && (i >= len(proc) || proc[i] != src[j]) {
					j++
				}
			}
		case isWS(sc) && pc == ' ':
			i++
			j++
			for j < len(src) && isWS(src[j]) && (i >= len(proc) || proc[i] != src[j]) {
				j++
			}
		case isWS(sc):
			j++ // removed white space
		case pc == ' ':
			i++
		default:
			// text-transform changed the text: advance one rune each
			_, ps := utf8.DecodeRuneInString(proc[i:])
			_, ss := utf8.DecodeRuneInString(src[j:])
			v := conv(j)
			for k := 0; k < ps && i < len(proc); k++ {
				tm.dom[i] = v
				i++
			}
			j += ss
		}
	}
	tm.dom[len(proc)] = conv(j)
	if t.textMaps == nil {
		t.textMaps = map[*Box]*textMap{}
	}
	t.textMaps[b] = tm
	return tm
}

// paraOf converts a UTF-16 DOM offset to a paragraph offset.
func (tm *textMap) paraOf(u16 int) int {
	k := sort.Search(len(tm.dom), func(i int) bool { return int(tm.dom[i]) >= u16 })
	if k >= len(tm.dom) {
		k = len(tm.dom) - 1
	}
	return tm.bs + k
}

// domOf converts a paragraph offset to a UTF-16 DOM offset.
func (tm *textMap) domOf(para int) int {
	k := para - tm.bs
	if k < 0 {
		k = 0
	}
	if k >= len(tm.dom) {
		k = len(tm.dom) - 1
	}
	return int(tm.dom[k])
}

// fragDOMRange returns the DOM text node and UTF-16 range of a text frag.
func (t *Tree) fragDOMRange(fr *frag) (n *dom.Node, a, b int, tm *textMap) {
	if fr.kind != fragText || fr.gen != "" {
		return nil, 0, 0, nil
	}
	tm = t.textMapOf(fr.box)
	if tm == nil {
		return nil, 0, 0, nil
	}
	return fr.box.Node, tm.domOf(fr.start), tm.domOf(fr.end), tm
}

// fragOrigin returns the absolute layout origin of frag coordinates.
func fragOrigin(fr *frag, root *Box) (float64, float64) {
	b := fr.box
	if b == nil || fr.gen != "" {
		return root.ax, root.ay
	}
	if b.kind == kindText && b.Parent != nil {
		return b.Parent.ax + b.X, b.Parent.ay + b.Y
	}
	return b.ax, b.ay
}

// glyphSpans returns, per glyph of fr, its logical paragraph range.
func glyphSpans(fr *frag) [][2]int {
	n := len(fr.glyphs)
	out := make([][2]int, n)
	cl := make([]int, n)
	for i, g := range fr.glyphs {
		cl[i] = fr.cbase + g.Cluster
	}
	sorted := append([]int(nil), cl...)
	sort.Ints(sorted)
	for i, c := range cl {
		k := sort.SearchInts(sorted, c+1)
		end := fr.end
		if k < len(sorted) {
			end = sorted[k]
		}
		if end > fr.end {
			end = fr.end
		}
		out[i] = [2]int{c, end}
	}
	return out
}

// fragSource returns the paragraph text of fr's inline formatting
// context ("" if unknown).
func fragSource(fr *frag) string {
	if fr.box == nil || fr.gen != "" {
		return ""
	}
	r := fr.box.ifcRoot
	if r == nil || r.ifc == nil || fr.end > len(r.ifc.para) || fr.start < 0 || fr.start > fr.end {
		return ""
	}
	return r.ifc.para
}

// clusterStops returns the caret stops inside a glyph span [s0, s1) as
// offsets relative to s0, including 0 and s1-s0. A span drawn by one glyph
// (a ligature) has a stop at every grapheme boundary, so its advance is
// divided evenly among its characters. A span drawn by several glyphs (an
// Indic syllable whose glyphs were reordered) or one grapheme (an emoji
// sequence) has no stops inside.
func clusterStops(fr *frag, spans [][2]int, gi int, para string) []int {
	s0, s1 := spans[gi][0], spans[gi][1]
	whole := []int{0, s1 - s0}
	if s1-s0 < 2 || para == "" || s1 > len(para) {
		return whole
	}
	for k := range spans {
		if k != gi && spans[k][0] == s0 {
			return whole
		}
	}
	gb := text.GraphemeBoundaries(para[s0:s1])
	if len(gb) == 0 || gb[0] != 0 {
		gb = append([]int{0}, gb...)
	}
	if gb[len(gb)-1] != s1-s0 {
		gb = append(gb, s1-s0)
	}
	return gb
}

// fragXAt returns the x offset (frag-relative) of the caret before
// paragraph offset off.
func fragXAt(fr *frag, off int) float64 {
	rtl := fr.level%2 == 1
	if off <= fr.start {
		if rtl {
			return fr.w
		}
		return 0
	}
	if off >= fr.end {
		if rtl {
			return 0
		}
		return fr.w
	}
	spans := glyphSpans(fr)
	for i, g := range fr.glyphs {
		s := spans[i]
		if off >= s[0] && off < s[1] {
			// leftmost (LTR) / rightmost (RTL) glyph of the cluster
			x0, x1 := g.X, g.X+g.Advance
			for k, h := range fr.glyphs {
				if spans[k][0] == s[0] {
					x0, x1 = math.Min(x0, h.X), math.Max(x1, h.X+h.Advance)
				}
			}
			stops := clusterStops(fr, spans, i, fragSource(fr))
			k := sort.SearchInts(stops, off-s[0]+1) - 1 // last stop <= off
			frac := 0.0
			if k > 0 && len(stops) > 1 {
				frac = float64(k) / float64(len(stops)-1)
			}
			if rtl {
				return x1 - (x1-x0)*frac
			}
			return x0 + (x1-x0)*frac
		}
	}
	if rtl {
		return 0
	}
	return fr.w
}

// fragOffsetAt returns the paragraph offset nearest to frag-relative x.
func fragOffsetAt(fr *frag, x float64) int {
	rtl := fr.level%2 == 1
	if len(fr.glyphs) == 0 {
		return fr.start
	}
	spans := glyphSpans(fr)
	for i, g := range fr.glyphs {
		if x < g.X+g.Advance || i == len(fr.glyphs)-1 {
			s := spans[i]
			if stops := clusterStops(fr, spans, i, fragSource(fr)); len(stops) > 2 && g.Advance > 0 {
				t := (x - g.X) / g.Advance
				if rtl {
					t = 1 - t
				}
				t = math.Max(0, math.Min(1, t))
				return s[0] + stops[int(math.Round(t*float64(len(stops)-1)))]
			}
			before := x < g.X+g.Advance/2
			if rtl {
				before = !before
			}
			if before {
				return s[0]
			}
			return s[1]
		}
	}
	return fr.end
}

// ---------------------------------------------------------------------------
// DOM boundary ordering

type bkey struct{ pos, off int }

func (a bkey) less(b bkey) bool {
	if a.pos != b.pos {
		return a.pos < b.pos
	}
	return a.off < b.off
}

// nodeOrder returns the preorder index of every node of the document
// (cached per document version).
func (t *Tree) nodeOrder() map[*dom.Node]int {
	if t.doc == nil {
		return nil
	}
	if t.order != nil && t.orderVer == t.doc.Version {
		return t.order
	}
	m := map[*dom.Node]int{}
	root := t.doc.Root()
	i := 0
	for n := root; n != nil; {
		m[n] = i
		i++
		if n.FirstChild != nil {
			n = n.FirstChild
			continue
		}
		for n != nil && n != root && n.NextSibling == nil {
			n = n.Parent
		}
		if n == nil || n == root {
			break
		}
		n = n.NextSibling
	}
	t.order, t.orderVer = m, t.doc.Version
	return m
}

// boundaryKey converts a DOM boundary point into a comparable key.
func (t *Tree) boundaryKey(n *dom.Node, off int) (bkey, bool) {
	ord := t.nodeOrder()
	if n == nil || ord == nil {
		return bkey{}, false
	}
	o, ok := ord[n]
	if !ok {
		return bkey{}, false
	}
	switch n.Type {
	case dom.TextNode, dom.CDATASectionNode, dom.CommentNode, dom.ProcessingInstructionNode:
		if off < 0 {
			off = 0
		}
		return bkey{o, off}, true
	}
	k := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if k == off {
			return bkey{ord[c], -1}, true
		}
		k++
	}
	// after the last descendant
	last := n
	for depth := 0; last.LastChild != nil && depth < 1<<20; depth++ {
		last = last.LastChild
	}
	return bkey{ord[last] + 1, -1}, true
}

// selRange is a selection resolved into boundary keys.
type selRange struct {
	s, e bkey
	ok   bool
}

func (t *Tree) resolveRange(sn *dom.Node, so int, en *dom.Node, eo int) selRange {
	s, ok1 := t.boundaryKey(sn, so)
	e, ok2 := t.boundaryKey(en, eo)
	if !ok1 || !ok2 || e.less(s) {
		return selRange{}
	}
	return selRange{s: s, e: e, ok: true}
}

// fragSelection returns the selected part [a, b) of a text frag as
// paragraph offsets (ok = false when nothing is selected).
func (t *Tree) fragSelection(fr *frag, sr selRange) (int, int, bool) {
	if !sr.ok {
		return 0, 0, false
	}
	n, da, db, tm := t.fragDOMRange(fr)
	if n == nil {
		return 0, 0, false
	}
	o, ok := t.nodeOrder()[n]
	if !ok {
		return 0, 0, false
	}
	a, b := da, db
	switch {
	case sr.s.pos > o:
		return 0, 0, false
	case sr.s.pos == o && sr.s.off > a:
		a = sr.s.off
	}
	switch {
	case sr.e.pos < o || (sr.e.pos == o && sr.e.off < 0):
		return 0, 0, false
	case sr.e.pos == o && sr.e.off < b:
		b = sr.e.off
	}
	if b <= a {
		return 0, 0, false
	}
	pa, pb := tm.paraOf(a), tm.paraOf(b)
	if pa < fr.start {
		pa = fr.start
	}
	if pb > fr.end {
		pb = fr.end
	}
	if pb <= pa {
		return 0, 0, false
	}
	return pa, pb, true
}

// ---------------------------------------------------------------------------
// public API

// RangeRects returns the document-coordinate rectangles covering the text
// selected by the DOM range (one per selected part of a text fragment), in
// document order. Use it to paint selections or for Range.getClientRects
// of text.
func (t *Tree) RangeRects(startNode *dom.Node, startOff int, endNode *dom.Node, endOff int) []geom.Rect {
	if t == nil || t.Root == nil {
		return nil
	}
	if startNode != nil && t.boxOf[startNode] == nil {
		if rs, ok := t.foreignRangeRects(startNode, startOff, endNode, endOff); ok {
			return rs
		}
	}
	sr := t.resolveRange(startNode, startOff, endNode, endOff)
	if !sr.ok {
		return nil
	}
	gen := t.queryGen()
	var out []geom.Rect
	walkBoxes(t.Root, func(b *Box) bool {
		if len(out) > 100000 {
			return false
		}
		for _, ln := range b.lines {
			for _, fr := range ln.frags {
				a, c, ok := t.fragSelection(fr, sr)
				if !ok {
					continue
				}
				x0, x1 := fragXAt(fr, a), fragXAt(fr, c)
				if x1 < x0 {
					x0, x1 = x1, x0
				}
				ox, oy := fragOrigin(fr, b)
				r := geom.Rect{Min: geom.Pt(ox+fr.x+x0, oy+fr.y), Max: geom.Pt(ox+fr.x+x1, oy+fr.y+fr.h)}
				out = append(out, t.fragDocRectOuter(b, r, gen))
			}
		}
		return true
	})
	return out
}

// fragDocRect maps a rect in the line fragment space of IFC root b to
// document coordinates.
func fragDocRect(b *Box, r geom.Rect, gen int) geom.Rect {
	sp := b.csp
	if sp == nil {
		sp = b.sp
	}
	if sp == nil {
		return r
	}
	return sp.worldMatrix(gen).TransformRect(r)
}

// fragDocRectOuter is fragDocRect with any enclosing foreignObject outer
// transform applied (foreignquery.go).
func (t *Tree) fragDocRectOuter(b *Box, r geom.Rect, gen int) geom.Rect {
	if t.outer == nil {
		return fragDocRect(b, r, gen)
	}
	sp := b.csp
	if sp == nil {
		sp = b.sp
	}
	m := *t.outer
	if sp != nil {
		m = m.Mul(sp.worldMatrix(gen))
	}
	return m.TransformRect(r)
}

// CaretRect returns the caret rectangle (1px wide, line height tall) for
// the DOM position (node, offset) in document coordinates. Element
// positions resolve to the nearest text position; elements without text
// return a rect at their content box start.
func (t *Tree) CaretRect(node *dom.Node, offset int) geom.Rect {
	if t == nil || node == nil || t.Root == nil {
		return geom.Rect{}
	}
	if t.boxOf[node] == nil {
		if r, ok := t.foreignCaretRect(node, offset); ok {
			return r
		}
	}
	tn, to := t.textPositionFor(node, offset)
	if tn != nil {
		if r, ok := t.caretInText(tn, to); ok {
			return r
		}
	}
	// fall back to the element's box
	el := node
	if el.Type != dom.ElementNode {
		el = el.ParentElement()
	}
	for ; el != nil; el = el.ParentElement() {
		if b := t.boxOf[el]; b != nil {
			gen := t.queryGen()
			h := b.Style.FontSize * 1.2
			if lh := t.lc; lh != nil {
				h = lh.lineHeight(b.Style, lh.font(b.Style))
			}
			r := geom.RectXYWH(b.ax+b.contentX(), b.ay+b.contentY(), 1, h)
			return t.docRectOf(b, r, gen)
		}
	}
	return geom.Rect{}
}

// textPositionFor resolves a DOM position to a text node position (the
// node itself if it is a text node with boxes, else the first text node
// at or after the boundary that generated boxes).
func (t *Tree) textPositionFor(node *dom.Node, offset int) (*dom.Node, int) {
	if node.Type == dom.TextNode {
		return node, offset
	}
	var start *dom.Node
	k := 0
	for c := node.FirstChild; c != nil; c = c.NextSibling {
		if k == offset {
			start = c
			break
		}
		k++
	}
	if start == nil {
		// end of the element: last text node inside it, at its end
		var last *dom.Node
		walkDOM(node, func(n *dom.Node) {
			if n.Type == dom.TextNode && t.boxOf[n] != nil {
				last = n
			}
		})
		if last != nil {
			return last, utf16Len(last.Data)
		}
		return nil, 0
	}
	var found *dom.Node
	for n := start; n != nil && found == nil; n = nextInTree(n, node) {
		if n.Type == dom.TextNode && t.boxOf[n] != nil {
			found = n
		}
	}
	return found, 0
}

func utf16Len(s string) int { return text.UTF16Offset(s, len(s)) }

// walkDOM visits the subtree of root in preorder (iteratively).
func walkDOM(root *dom.Node, fn func(*dom.Node)) {
	for n := root; n != nil; n = nextInTree(n, root) {
		fn(n)
	}
}

// nextInTree returns the preorder successor of n within root's subtree.
func nextInTree(n, root *dom.Node) *dom.Node {
	if n.FirstChild != nil {
		return n.FirstChild
	}
	for n != nil && n != root {
		if n.NextSibling != nil {
			return n.NextSibling
		}
		n = n.Parent
	}
	return nil
}

// caretInText returns the caret rect for a text node position.
func (t *Tree) caretInText(tn *dom.Node, off int) (geom.Rect, bool) {
	b := t.boxOf[tn]
	if b == nil || b.ifcRoot == nil {
		return geom.Rect{}, false
	}
	root := b.ifcRoot
	var best *frag
	bestX := 0.0
	for _, ln := range root.lines {
		for _, fr := range ln.frags {
			if fr.kind != fragText || fr.box == nil || fr.box.Node != tn {
				continue
			}
			_, a, c, tm := t.fragDOMRange(fr)
			if tm == nil || off < a || off > c {
				continue
			}
			if best != nil && off == a {
				continue // keep the caret at the end of the previous frag
			}
			best = fr
			bestX = fragXAt(fr, tm.paraOf(off))
		}
	}
	if best == nil {
		return geom.Rect{}, false
	}
	gen := t.queryGen()
	ox, oy := fragOrigin(best, root)
	r := geom.RectXYWH(ox+best.x+bestX, oy+best.y, 1, best.h)
	return t.fragDocRectOuter(root, r, gen), true
}

// TextPositionAt returns the DOM text position (text node and UTF-16
// offset) nearest to document point (x, y), for caret placement and
// selection by mouse. ok is false when there is no text near the point.
func (t *Tree) TextPositionAt(x, y float64) (node *dom.Node, offset int, ok bool) {
	if t == nil || t.Root == nil || !finite(x) || !finite(y) {
		return nil, 0, false
	}
	hb, _, inner := t.hitBox(x, y)
	if inner != nil && t.boxOf[inner] == nil {
		if n, off, ok := t.foreignTextPositionAt(inner, x, y); ok {
			return n, off, true
		}
	}
	root := t.ifcRootNear(hb, x, y)
	if root == nil {
		return nil, 0, false
	}
	gen := t.queryGen()
	sp := root.csp
	if sp == nil {
		sp = root.sp
	}
	inv, invOK := sp.worldMatrix(gen).Invert()
	if !invOK {
		return nil, 0, false
	}
	lp := inv.Apply(geom.Pt(x, y))
	// lines ordered by vertical distance
	type cand struct {
		ln *lineBox
		d  float64
	}
	var cands []cand
	for _, ln := range root.lines {
		y0, y1 := root.ay+ln.y, root.ay+ln.y+ln.h
		d := 0.0
		if lp.Y < y0 {
			d = y0 - lp.Y
		} else if lp.Y >= y1 {
			d = lp.Y - y1 + 0.001
		}
		cands = append(cands, cand{ln, d})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].d < cands[j].d })
	for _, c := range cands {
		var best *frag
		bestD := math.Inf(1)
		for _, fr := range c.ln.frags {
			if n, _, _, _ := t.fragDOMRange(fr); n == nil {
				continue
			}
			ox, _ := fragOrigin(fr, root)
			x0, x1 := ox+fr.x, ox+fr.x+fr.w
			d := 0.0
			if lp.X < x0 {
				d = x0 - lp.X
			} else if lp.X > x1 {
				d = lp.X - x1
			}
			if d < bestD {
				best, bestD = fr, d
			}
		}
		if best == nil {
			continue
		}
		ox, _ := fragOrigin(best, root)
		po := fragOffsetAt(best, lp.X-ox-best.x)
		n, _, _, tm := t.fragDOMRange(best)
		return n, tm.domOf(po), true
	}
	return nil, 0, false
}

// ifcRootNear returns the inline formatting context root to use for a
// point that hit box hb.
func (t *Tree) ifcRootNear(hb *Box, x, y float64) *Box {
	if hb == nil {
		hb = t.Root
	}
	if len(hb.lines) > 0 {
		return hb
	}
	if hb.ifcRoot != nil && len(hb.ifcRoot.lines) > 0 {
		return hb.ifcRoot
	}
	// nearest descendant IFC root
	gen := t.queryGen()
	var best *Box
	bestD := math.Inf(1)
	n := 0
	walkBoxes(hb, func(b *Box) bool {
		n++
		if n > 50000 {
			return false
		}
		if len(b.lines) == 0 || b.csp == nil {
			return true
		}
		first, last := b.lines[0], b.lines[len(b.lines)-1]
		r := geom.Rect{Min: geom.Pt(b.ax+first.x, b.ay+first.y), Max: geom.Pt(b.ax+first.x+math.Max(first.w, 1), b.ay+last.y+last.h)}
		dr := b.csp.worldMatrix(gen).TransformRect(r)
		dx := math.Max(0, math.Max(dr.Min.X-x, x-dr.Max.X))
		dy := math.Max(0, math.Max(dr.Min.Y-y, y-dr.Max.Y))
		d := dy*4 + dx // prefer roots on the same rows
		if d <= bestD {
			best, bestD = b, d
		}
		return true
	})
	if best != nil {
		return best
	}
	for p := hb.Parent; p != nil; p = p.Parent {
		if len(p.lines) > 0 {
			return p
		}
	}
	return nil
}
