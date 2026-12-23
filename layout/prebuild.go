package layout

import (
	"sync/atomic"
	"unsafe"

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
// whose values depend on the rest of the document; form controls and
// other replaced elements with state outside the DOM; images still
// loading; vertical writing modes, collapsed table borders, ...). An
// element under a ::first-letter or vertical-writing-mode ancestor is
// never reused (the builder and logicalizeVertical change such boxes
// after building them), nor are display: contents elements, shadow hosts
// and slots, the root and the body.

type prebuild struct {
	stamp uint32
	idx   map[*dom.Node]*Box // the old tree's principal boxes
	roots []*Box             // the old boxes the builder reused
}

var prebuildSeq atomic.Uint32

// prepareReuse marks the old boxes (tree old, index idx) whose subtrees
// the builder may reuse.
func (t *Tree) prepareReuse(old *Box, idx map[*dom.Node]*Box) *prebuild {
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
	p := &prebuild{stamp: st, idx: idx}
	w := cleanWalk{t: t, r: t.r, p: p}
	w.visit(root, 0, false)
	return p
}

type cleanWalk struct {
	t *Tree
	r *style.Resolver
	p *prebuild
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
	if ok {
		a, l := attrSigs(n)
		ok = a == ob.asig && l == ob.lsig
	}
	var fl *css.ComputedStyle
	if ok {
		if ps := w.r.PseudoStyle(n, css.PseudoFirstLine); ps != nil && pseudoMatches(w.r, n, css.PseudoFirstLine) {
			fl = ps
		}
		ok = pseudoSig(w.r, n, cs, fl) == ob.psig && childSig(n) == ob.csig
	}
	under = under || cs.WritingMode != css.WritingModeHorizontalTb || w.r.PseudoStyle(n, css.PseudoFirstLetter) != nil
	if ob != nil && ob.kind == kindReplaced && ob.Node == n {
		// the DOM children of a replaced element are its content,
		// not boxes (subStats decides which ones may be reused)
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
	if ob == nil || ob.clean != p.stamp || ob.prebuilt == p.stamp || ob.src != cs || ob.Style == nil || ob.nsub <= 0 || ob.vol != 0 {
		return nil
	}
	if c == bd.body || c.IsHTMLElement("body") || cs.Display.Outer == css.DisplayOuterInternal {
		return nil
	}
	switch ob.kind {
	case kindBlock, kindFlex, kindGrid, kindTableWrapper, kindReplaced:
	default:
		return nil // inline boxes may have continuations; internal boxes
	}
	if parent.depth+1+int(ob.hsub) > maxBoxDepth || bd.nboxes+int(ob.nsub) > maxBoxes {
		return nil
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

// Box.vol bits.
const (
	volAny uint8 = 1 << iota // nothing in the subtree is reused
	// the subtree holds list items counted by a list outside it, or its
	// root is a list whose counter scope continues after it (the
	// subtree's boxes depend on the rest of the document, or the other
	// way round): the subtree is not reused, a larger one may be
	volList
	volListRoot
)

// subStats records the size, height and reusability of every subtree.
func subStats(b *Box, depth int) {
	if depth > maxBoxDepth+64 {
		b.nsub, b.hsub, b.vol = 1, 0, volAny
		return
	}
	n, h := int32(1), int16(0)
	self := boxVolatile(b)
	vol := self
	for _, k := range b.Kids {
		subStats(k, depth+1)
		n += k.nsub
		if k.hsub >= h {
			h = k.hsub + 1
		}
		vol |= k.vol &^ volListRoot // the scope of a child list ends with b
	}
	if m := b.marker; m != nil {
		subStats(m, depth+1)
		n += m.nsub
		vol |= m.vol &^ volListRoot
	}
	if self&volListRoot != 0 {
		vol &^= volList // the list items inside count with this list
	}
	b.nsub, b.hsub, b.vol = n, h, vol
}

// boxVolatile reports why the builder may not reuse a subtree because
// of box b itself (Box.vol). Counters other than the list-item counter
// of lists inside the subtree, and quotes, depend on the document order
// of everything before them.
func boxVolatile(b *Box) uint8 {
	if b.vert != vertNone || b.collapsedBorder || b.mirrored || b.pseudo == css.PseudoFirstLetter {
		return volAny
	}
	if b.kind == kindCell && b.Style != nil && b.Style.BorderCollapse == css.BorderCollapseCollapse {
		return volAny
	}
	if r := b.repl; r != nil && (r.kind != replImage || b.Node == nil || !b.Node.IsHTMLElement("img")) {
		return volAny // state outside the DOM (form controls, frames, media, canvas)
	}
	cs := b.Style
	if cs == nil {
		return volAny
	}
	var v uint8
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
		return 0 // anonymous boxes have no counter properties; text shares its parent's style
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
	if cs.Display.ListItem || len(cs.CounterIncrement) > 0 {
		v |= volList
	}
	return v
}

const (
	fnv64Offset = 14695981039346656037
	fnv64Prime  = 1099511628211
)

func mix64(h, v uint64) uint64 {
	for i := 0; i < 8; i++ {
		h ^= v & 0xff
		h *= fnv64Prime
		v >>= 8
	}
	return h
}

func fnv64String(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnv64Prime
	}
	h ^= 0xff
	h *= fnv64Prime
	return h
}

func ptrBits[T any](p *T) uint64 { return uint64(uintptr(unsafe.Pointer(p))) }

// pseudoSig hashes the identity of the pseudo-element styles the builder
// reads for element n with style cs (fl: its ::first-line style when it
// applies).
func pseudoSig(r *style.Resolver, n *dom.Node, cs, fl *css.ComputedStyle) uint64 {
	h := uint64(fnv64Offset)
	h = mix64(h, ptrBits(r.PseudoBox(n, css.PseudoBefore)))
	h = mix64(h, ptrBits(r.PseudoBox(n, css.PseudoAfter)))
	h = mix64(h, ptrBits(r.PseudoStyle(n, css.PseudoFirstLetter)))
	if cs.Display.ListItem {
		h = mix64(h, ptrBits(r.PseudoStyle(n, css.PseudoMarker)))
	}
	return mix64(h, ptrBits(fl))
}

// childSig hashes the flat-tree children of n: their identity and type,
// and the data of character data.
func childSig(n *dom.Node) uint64 {
	h := uint64(fnv64Offset)
	i := 0
	for c := range dom.FlatTreeChildren(n) {
		if i++; i > 1<<20 {
			break
		}
		h = mix64(h, ptrBits(c)^uint64(c.Type)<<56)
		switch c.Type {
		case dom.TextNode, dom.CDATASectionNode, dom.CommentNode, dom.ProcessingInstructionNode:
			h = fnv64String(h, c.Data)
		}
	}
	return h
}
