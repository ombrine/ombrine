package layout

import (
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Subtree reuse by the builder (part of incremental layout, see
// incremental.go).
//
// The carry-over of incremental.go builds the whole box tree again and
// then replaces equal subtrees by the old ones. Building is the largest
// cost of a relayout after a small change (box allocation, style and
// pseudo-element lookups, garbage), so before building, prepareReuse
// walks the DOM once and marks the old boxes whose subtree provably
// builds the same boxes again (clean); the builder then puts such an old
// subtree in the new tree instead of building it (prebuilt), and the
// carrier treats it as carried: it keeps its layouts when its layout
// context is unchanged (ctxEq), and is reset to the state of new boxes
// (clearLayout) otherwise.
//
// An element's subtree is clean when, for the element and every element
// in its flat-tree subtree: the resolver gives the style the old box was
// built from (pointer identity: the resolver keeps the pointer of a style
// that did not change), the attributes, the flat-tree children (identity,
// and the data of character data), the pseudo-element styles the builder
// reads (::before, ::after, ::first-letter, ::first-line) are those the
// old box recorded (incrSigs), and the subtree holds nothing whose boxes
// depend on more than that (subStats: counters, quotes and list items,
// whose values depend on the rest of the document; replaced elements
// with state outside the DOM other than form controls; images still
// loading; vertical writing modes, collapsed table borders, ...). Form
// controls are reused when what the builder reads of their state outside
// the DOM (controlLabel: value, selected option) is unchanged: subtrees
// holding controls are visited (not skipped as unchanged) when such state
// may have changed since the old boxes were built (dom.Document.
// UnrecordedVersion). An
// element under a ::first-letter or vertical-writing-mode ancestor is
// never reused (the builder and logicalizeVertical change such boxes
// after building them), nor are display: contents elements, shadow hosts
// and slots, the root and the body.

type prebuild struct {
	stamp uint32
	idx   map[*dom.Node]*Box // the old tree's principal boxes
	roots []*Box             // the old boxes the builder reused
	// imgs are the <img> elements whose image changed since the old
	// boxes were built (Tree.NoteImagesChanged), imgPath them and their
	// flat-tree ancestors (whose subtrees changed)
	imgs, imgPath map[*dom.Node]bool
	// ctlDirty: form control state (values, selectedness) may have
	// changed since the old boxes were built
	ctlDirty bool
}

var prebuildSeq atomic.Uint32

// prepareReuse marks the old boxes (tree old, index idx) whose subtrees
// the builder may reuse.
//
// since is the resolver change epoch the old boxes were built at (0:
// unknown): subtrees in which nothing changed since then
// (style.Resolver.SubtreeChangedSince) are marked without visiting their
// descendants (cleanDeep; the builder marks the children of such a box
// when it cannot reuse the box itself).
func (t *Tree) prepareReuse(old *Box, idx map[*dom.Node]*Box, since uint64, imgs map[*dom.Node]bool, ctlDirty bool) *prebuild {
	if t.r == nil || t.doc == nil || old == nil || len(idx) == 0 {
		return nil
	}
	root := t.doc.DocumentElement()
	if root == nil {
		return nil
	}
	st := prebuildSeq.Add(1)
	if st == 0 {
		st = prebuildSeq.Add(1)
	}
	p := &prebuild{stamp: st, idx: idx, ctlDirty: ctlDirty}
	if len(imgs) > 0 {
		p.imgs, p.imgPath = imgs, map[*dom.Node]bool{}
		for n := range imgs {
			for a, d := n, 0; a != nil && d <= maxBoxDepth+64 && !p.imgPath[a]; a, d = a.FlatTreeParent(), d+1 {
				p.imgPath[a] = true
			}
		}
	}
	w := cleanWalk{t: t, r: t.r, p: p, since: since}
	w.visit(root, 0, false)
	return p
}

type cleanWalk struct {
	t     *Tree
	r     *style.Resolver
	p     *prebuild
	since uint64
}

// visit reports whether the subtree of element n builds the boxes of
// the old tree again, and marks the old boxes of the subtrees that may
// be reused (not under: no ancestor forbids it).
func (w *cleanWalk) visit(n *dom.Node, depth int, under bool) bool {
	w.t.tick()
	if depth > maxBoxDepth {
		return false
	}
	cs := w.r.Style(n)
	ob := w.p.idx[n]
	if cs == nil || cs.Display.IsNone() {
		// not rendered: unchanged when it was not rendered either
		// (display: contents before would have rendered its children)
		if ob != nil {
			return false
		}
		for c := range dom.FlatTreeChildren(n) {
			if w.p.idx[c] != nil {
				return false
			}
		}
		return true
	}
	ok := ob != nil && ob.Node == n && !ob.anon && ob.pseudo == css.PseudoNone && ob.src == cs && ob.vol&volAny == 0 &&
		!cs.Display.IsContents() && n.ShadowRoot() == nil && !n.IsHTMLElement("slot")
	if ok && !under && w.since != 0 && !w.p.imgPath[n] && (ob.sflags&subControl == 0 || !w.p.ctlDirty) && !w.r.SubtreeChangedSince(n, w.since) &&
		cs.WritingMode == css.WritingModeHorizontalTb && w.r.PseudoBox(n, css.PseudoFirstLetter) == nil {
		// nothing in the subtree changed since the old boxes were built:
		// they are what the builder would build again
		ob.clean, ob.cleanDeep = w.p.stamp, w.p.stamp
		return true
	}
	if ok && w.p.imgs[n] {
		ok = false // its image changed: built again (and compared by the carry-over)
	}
	if ok {
		ok = attrsMatch(n, ob.attrs)
	}
	var fl *css.ComputedStyle
	if ok {
		if ps := w.r.PseudoBox(n, css.PseudoFirstLine); ps != nil {
			fl = ps
		}
		ok = pseudoMatch(w.r, n, cs, fl, ob.pse) && kidsMatch(n, ob.kids)
	}
	under = under || cs.WritingMode != css.WritingModeHorizontalTb || w.r.PseudoBox(n, css.PseudoFirstLetter) != nil
	if ob != nil && ob.kind == kindReplaced && ob.Node == n {
		// the DOM children of a replaced element are its content,
		// not boxes (subStats decides which ones may be reused)
		if ok && ob.repl != nil && isControl(ob.repl.kind) {
			ok = controlMatches(n, ob)
		}
		if ok && !under {
			ob.clean = w.p.stamp
		}
		return ok
	}
	for c := range dom.FlatTreeChildren(n) {
		if c.Type == dom.ElementNode && !w.visit(c, depth+1, under) {
			ok = false
		}
	}
	if ok && !under {
		ob.clean = w.p.stamp
	}
	return ok
}

// prebuilt returns the old box of element c (style cs, to be added to
// parent) when the builder may use its subtree as it is, or nil.
func (bd *builder) prebuilt(c *dom.Node, cs *css.ComputedStyle, parent *Box) *Box {
	p := bd.t.pre
	if p == nil || parent == nil {
		return nil
	}
	ob := p.idx[c]
	if ob == nil || ob.clean != p.stamp || ob.prebuilt == p.stamp || ob.src != cs || ob.Style == nil {
		return nil
	}
	if ob.nsub <= 0 || ob.vol&^volItem != 0 || c == bd.body || c.IsHTMLElement("body") || cs.Display.Outer == css.DisplayOuterInternal {
		return bd.deepen(c, cs, ob)
	}
	switch ob.kind {
	case kindBlock, kindFlex, kindGrid, kindTableWrapper, kindReplaced:
	default:
		return bd.deepen(c, cs, ob) // inline boxes may have continuations; internal boxes
	}
	if int(parent.depth)+1+int(ob.hsub) > maxBoxDepth || bd.nboxes+int(ob.nsub) > maxBoxes {
		return bd.deepen(c, cs, ob)
	}
	if ob.vol&volItem != 0 {
		// a list item: its counter changes, as building it applies them
		// (nothing inside it uses or changes the counters: volList)
		bd.counters.enter(c, cs, bd)
		bd.counters.leave(c)
	}
	ob.oldPar, ob.oldInline = ob.Parent, ob.inline
	ob.prebuilt = p.stamp
	// as elementBox sets it (the old parent may have blockified it)
	ob.inline = cs.Display.Outer == css.DisplayOuterInline
	ob.depth = parent.depth + 1
	bd.nboxes += int(ob.nsub)
	p.roots = append(p.roots, ob)
	return ob
}

// deepen is called when the builder builds element c (style cs, old box
// ob) instead of reusing ob's subtree: when the clean walk did not visit
// c's descendants (cleanDeep), it marks the old boxes of c's flat-tree
// children as the walk would have (they are unchanged too). Returns nil.
func (bd *builder) deepen(c *dom.Node, cs *css.ComputedStyle, ob *Box) *Box {
	p := bd.t.pre
	if ob.cleanDeep != p.stamp {
		return nil
	}
	ob.cleanDeep = 0
	if cs.WritingMode != css.WritingModeHorizontalTb || bd.r.PseudoBox(c, css.PseudoFirstLetter) != nil {
		return nil // the walk marks nothing below these (under)
	}
	bd.deepenKids(c, 0)
	return nil
}

func (bd *builder) deepenKids(c *dom.Node, depth int) {
	p := bd.t.pre
	for k := range dom.FlatTreeChildren(c) {
		if k.Type != dom.ElementNode {
			continue
		}
		ks := bd.r.Style(k)
		if ks == nil || ks.Display.IsNone() {
			continue
		}
		if ks.Display.IsContents() {
			// its children are built into c's box
			if depth < 32 && k.ShadowRoot() == nil && !k.IsHTMLElement("slot") &&
				ks.WritingMode == css.WritingModeHorizontalTb && bd.r.PseudoBox(k, css.PseudoFirstLetter) == nil {
				bd.deepenKids(k, depth+1)
			}
			continue
		}
		kb := p.idx[k]
		if kb == nil || kb.Node != k || kb.anon || kb.pseudo != css.PseudoNone || kb.src != ks || kb.vol&volAny != 0 ||
			k.ShadowRoot() != nil || k.IsHTMLElement("slot") {
			continue
		}
		kb.clean, kb.cleanDeep = p.stamp, p.stamp
	}
}

// Box.vol bits.
const (
	volAny uint8 = 1 << iota // nothing in the subtree is reused
	// the subtree holds list items counted by a list outside it, or its
	// root is a list whose counter scope continues after it (the
	// subtree's boxes depend on the rest of the document, or the other
	// way round): the subtree is not reused, a larger one may be
	volList
	volListRoot
	// the subtree holds cells of a border-collapse table outside it: their
	// borders come from their neighbours (resolved by the table's layout),
	// so they are not reused unless the whole table is
	volCollapse
	// (the root only) a list item whose boxes do not depend on its
	// ordinal (its marker is none, a string or a bullet): reused, the
	// builder replays its list-item counter changes (prebuilt); for
	// its ancestors it is volList
	volItem
)

// Box.sflags bits: what a subtree contains (subStats).
const (
	subVert      uint8 = 1 << iota // a box with a vertical writing mode
	subContainer                   // a size container (container-type size / inline-size)
	subScroller                    // a scroll container that may need scrollbar gutters (overflow: auto; collectGutters)
	subBlend                       // a box with mix-blend-mode
	subControl                     // a form control (isControl)
)

// boxFlags returns the sflags bits of b itself.
func boxFlags(b *Box) uint8 {
	cs := b.Style
	if cs == nil {
		return 0
	}
	var f uint8
	if cs.WritingMode != css.WritingModeHorizontalTb || b.vert != vertNone {
		f |= subVert
	}
	if cs.ContainerType == css.ContainerTypeSize || cs.ContainerType == css.ContainerTypeInlineSize {
		f |= subContainer
	}
	if (cs.OverflowX == css.OverflowAuto || cs.OverflowY == css.OverflowAuto) && cs.ScrollbarWidth != css.ScrollbarWidthNone {
		f |= subScroller
	}
	if cs.MixBlendMode != css.BlendModeNormal {
		f |= subBlend
	}
	if b.repl != nil && isControl(b.repl.kind) {
		f |= subControl
	}
	return f
}

// subStats records the size, height, reusability and contents (sflags)
// of every subtree. Subtrees the layout pass kept from the previous tree
// keep what was recorded for them (keptStyles: sflags read paint-level
// properties).
func (t *Tree) subStats(b *Box, depth int) {
	if t.keptStyles(b) && b.nsub > 0 {
		return
	}
	if depth > maxBoxDepth+64 {
		b.nsub, b.hsub, b.vol, b.sflags = 1, 0, volAny, 0xff
		return
	}
	n, h := int32(1), int16(0)
	self := boxVolatile(b)
	vol := self
	fl := boxFlags(b)
	for _, k := range b.Kids {
		t.subStats(k, depth+1)
		n += k.nsub
		if k.hsub >= h {
			h = k.hsub + 1
		}
		vol |= kidVol(k.vol) // the scope of a child list ends with b
		fl |= k.sflags
	}
	if m := b.marker(); m != nil {
		t.subStats(m, depth+1)
		n += m.nsub
		vol |= kidVol(m.vol)
		fl |= m.sflags
	}
	if self&volListRoot != 0 {
		vol &^= volList // the list items inside count with this list
	}
	if b.kind == kindTableWrapper {
		vol &^= volCollapse // the table resolves its collapsed borders itself
	}
	b.nsub, b.hsub, b.vol, b.sflags = n, h, vol, fl
}

// kidVol is what a child's vol bits make of its parent's: the scope of
// a list ends with it, and a reusable list item (volItem) is one the
// parent's reuse would have to replay (volList).
func kidVol(v uint8) uint8 {
	v &^= volListRoot
	if v&volItem != 0 {
		v = v&^volItem | volList
	}
	return v
}

// ordinalFree reports list-style-type values whose marker does not
// depend on the list item's ordinal (markerText).
func ordinalFree(lt css.CounterStyleRef) bool {
	if lt.None || lt.IsString {
		return true
	}
	switch lt.Name {
	case "disc", "circle", "square", "disclosure-open", "disclosure-closed", "none":
		return true
	}
	return false
}

// replStable reports replaced boxes that the builder builds from the
// element's attributes and style only (and controlLabel for form
// controls), as subtree reuse requires: <img> elements (image changes are
// reported: NoteImagesChanged), form controls, inline SVG roots (natural
// size from their attributes and font size; their content is painted
// from the DOM), canvases (natural size from attributes; the bitmap is
// read when painting), frames, embeds and audio (fixed natural sizes; the
// content is painted by the embedder). Not video posters and image
// inputs, whose images layout loads itself.
func replStable(b *Box) bool {
	r := b.repl
	switch {
	case r == nil:
		return true
	case isControl(r.kind):
		return true
	case r.kind == replImage:
		return b.Node != nil && b.Node.IsHTMLElement("img")
	case r.kind == replSVG, r.kind == replCanvas, r.kind == replIframe, r.kind == replEmbed, r.kind == replAudio:
		return true
	}
	return false
}

// boxVolatile reports why the builder may not reuse a subtree because
// of box b itself (Box.vol). Counters other than the list-item counter
// of lists inside the subtree, and quotes, depend on the document order
// of everything before them.
func boxVolatile(b *Box) uint8 {
	if b.vert != vertNone || b.mirrored || b.pseudo == css.PseudoFirstLetter {
		return volAny
	}
	var v uint8
	if b.collapsedBorder || b.kind == kindCell && b.Style != nil && b.Style.BorderCollapse == css.BorderCollapseCollapse {
		v = volCollapse
	}
	if r := b.repl; r != nil && !replStable(b) {
		return volAny // state outside the DOM (a video poster, an <input type=image>)
	}
	cs := b.Style
	if cs == nil {
		return volAny
	}
	if b.pseudo != css.PseudoNone || b.kind == kindMarker {
		for _, it := range cs.Content.Items {
			switch it.Kind {
			case css.ContentCounter, css.ContentCounters:
				if it.Name != "list-item" {
					return volAny
				}
				v |= volList
			case css.ContentOpenQuote, css.ContentCloseQuote, css.ContentNoOpenQuote, css.ContentNoCloseQuote:
				return volAny
			}
		}
		if len(cs.CounterReset) > 0 || len(cs.CounterIncrement) > 0 || len(cs.CounterSet) > 0 {
			return volAny
		}
		return v
	}
	n := b.Node
	if n == nil || b.anon || b.kind == kindText || n.Type != dom.ElementNode {
		return v // anonymous boxes have no counter properties; text shares its parent's style
	}
	if n.IsHTMLElement("q") {
		return volAny
	}
	if n.IsHTMLElement("ol") || n.IsHTMLElement("ul") || n.IsHTMLElement("menu") {
		// the user agent's counter-reset: list-item only: a new
		// list-item counter for the list items inside
		ops := len(cs.CounterReset) + len(cs.CounterIncrement) + len(cs.CounterSet)
		if ops == 1 && len(cs.CounterReset) == 1 && cs.CounterReset[0].Name == "list-item" {
			v |= volListRoot
			if cs.Display.ListItem {
				v |= volList
			}
			return v
		}
		if ops > 0 || n.HasAttribute("start") || n.HasAttribute("reversed") {
			return volAny
		}
	}
	if len(cs.CounterReset) > 0 || len(cs.CounterSet) > 0 || len(cs.CounterIncrement) > 1 ||
		len(cs.CounterIncrement) == 1 && cs.CounterIncrement[0].Name != "list-item" {
		return volAny
	}
	switch {
	case cs.Display.ListItem && ordinalFree(cs.ListStyleType) &&
		(len(cs.CounterIncrement) == 0 || cs.CounterIncrement[0].Name == "list-item"):
		v |= volItem
	case cs.Display.ListItem || len(cs.CounterIncrement) > 0:
		v |= volList
	}
	if cs.Display.ListItem && cs.ListStyleImage != nil {
		// the marker is an image or a bullet depending on whether the
		// image is loaded (an arrival is not reported for it)
		return volAny
	}
	return v
}
