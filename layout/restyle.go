package layout

import (
	"math"
	"reflect"

	"browser/css"
	"browser/dom"
)

// RestylePaint updates the tree in place after style changes that affect
// paint only (style.Resolver.PaintChanges lists the elements whose
// computed style changed in paint-level properties). The boxes of each
// element are built again from the resolver's styles and compared with
// the current ones (incremental.go carry-over rules): when they are equal
// but for paint-level properties, the boxes and line fragments take the
// new styles and the display list is rebuilt; geometry is kept. It
// reports false, possibly after updating some boxes, when the change
// needs a layout (Relayout then lays out what is needed).
func (t *Tree) RestylePaint(nodes []*dom.Node) bool {
	if t == nil || t.Root == nil || t.r == nil || t.doc == nil || t.consumed || t.noReuse || t.err != nil ||
		t.buildRoot != nil || t.langDirty || t.lc == nil {
		return false
	}
	if len(nodes) > 4096 {
		return false
	}
	pass := carryPass.Add(1)
	if pass == 0 {
		pass = carryPass.Add(1)
	}
	c := &carrier{t: t, oldIdx: t.boxOf, pass: pass, up: map[*Box][]*css.ComputedStyle{}}
	bd := &builder{t: t, r: t.r}
	root := t.doc.DocumentElement()
	done := map[*dom.Node]bool{}
	transform := false
	// fail keeps the tree consistent for Relayout: the boxes updated so
	// far get their fragments patched (Relayout carries them)
	fail := func() bool {
		c.patch()
		c.markSwaps()
		return false
	}
	for _, n := range nodes {
		if n == nil || done[n] || n.Type != dom.ElementNode || !n.IsConnected() {
			continue
		}
		done[n] = true
		ob := t.boxOf[n]
		if ob == nil {
			// not rendered: nothing to update unless it is now, or its
			// style is used by the boxes of its contents (display:
			// contents: text children take it)
			if cs := t.r.Style(n); cs != nil && !cs.Display.IsNone() && t.rendered(n) {
				return fail()
			}
			continue
		}
		if n == root || n.IsHTMLElement("body") || ob.Parent == nil || ob.anon || ob.pseudo != css.PseudoNone {
			return fail() // overflow propagation, the root's canvas
		}
		cs := t.r.Style(n)
		if cs == nil || cs.Display.IsNone() || cs.Display.IsContents() {
			return fail()
		}
		if t.hasContinuation(ob) {
			return fail()
		}
		nb := bd.elementBox(n, cs, ob.Parent)
		if nb == nil || !c.match(nb, ob, ob.depth) {
			return fail()
		}
		if nb.sdiff {
			c.swapStyles(nb, ob, 0)
		}
	}
	if len(c.swap) == 0 {
		return true
	}
	for r := range c.roots {
		if r.ifc != nil {
			if fl, _ := (&lctx{r: t.r}).firstLineStyle(r); fl != nil {
				return fail() // fragments hold derived styles (patch invalidates)
			}
		}
	}
	c.patch()
	only := make([]*Box, 0, len(c.swapped))
	for _, sw := range c.swapped {
		only = append(only, sw.b)
	}
	recs := append([]swapRec(nil), c.swapped...)
	c.markSwaps()
	for o, n := range c.swap {
		if transformChanged(o, n) {
			transform = true // (also of descendants: the swap covers subtrees)
			break
		}
	}
	if transform {
		// transforms count in scrollable overflow: a layout decides
		// scrollbars when the document or a scroller's size changes
		docW, docH := t.docW, t.docH
		before := t.scrollSizes()
		t.computeOverflow()
		if t.docW != docW || t.docH != docH || !sameSizes(before, t.scrollSizes()) {
			return false
		}
		if sb := t.viewportScrollbarSize(); sb > 0 {
			// the viewport scrollbar a layout would choose now (layoutWith)
			oy := t.Root.Style.OverflowY
			need := t.docH > t.vp.H+0.5 && oy != css.OverflowHidden && oy != css.OverflowClip || oy == css.OverflowScroll
			if need != (t.vsb > 0) {
				return false
			}
		}
	}
	t.prefetchImages(only)
	t.patchDisplayList(recs, c.swap)
	return true
}

// patchDisplayList brings the display list up to date after the style
// swaps recs (swap: old style -> new style) of RestylePaint. When no swap
// changes what the builder emits (dlStyleEq: stacking contexts, paint
// order, item kinds and their spatial and clip nodes), the items are kept
// and patched in place: the effect values of the swapped boxes' groups,
// and their ink margins (shadows, outlines) are computed again. Otherwise
// the list is rebuilt on first use (lazyDisplayList). A CSS animation of
// a few boxes (a skeleton shimmer, an opacity fade) then costs a pass
// over the items instead of a rebuild of the list.
func (t *Tree) patchDisplayList(recs []swapRec, swap map[*css.ComputedStyle]*css.ComputedStyle) {
	if t.dlLazy || t.dl == nil || len(t.dl.items) == 0 || t.Root == nil || len(recs) > 1<<16 {
		t.lazyDisplayList()
		return
	}
	type nodes struct {
		sc          bool
		sp, csp     *spatial
		clip, cclip *clipNode
		iso         bool
	}
	before := make(map[*Box]nodes, len(recs))
	for _, sw := range recs {
		b := sw.b
		if !dlStyleEq(sw.old, b.Style) {
			t.lazyDisplayList()
			return
		}
		before[b] = nodes{sc: b.sc, sp: b.sp, csp: b.csp, clip: b.clip, cclip: b.cclip, iso: b.isoGroup}
	}
	// positions, spatial and clip nodes (transform matrices, clip-path
	// shapes) are updated in place by assign
	db := t.newDLBuilder()
	db.assign()
	for b, n := range before {
		if b.sc != n.sc || b.sp != n.sp || b.csp != n.csp || b.clip != n.clip || b.cclip != n.cclip || b.isoGroup != n.iso {
			t.dlLazy = true // the structure changed: build it again
			return
		}
	}
	fresh := make(map[*css.ComputedStyle]bool, len(swap))
	for _, s := range swap {
		fresh[s] = true
	}
	items := t.dl.items
	for i := range items {
		it := &items[i]
		b := it.box
		_, sw := before[b]
		if !sw && (it.fr == nil || !fresh[it.fr.style]) {
			continue
		}
		it.inkP1 = 0
		if it.kind == dPush && sw {
			cs := b.Style
			op := cs.Opacity
			if !(op >= 0) {
				op = 0
			}
			it.opacity = math.Min(op, 1)
			it.blend = blendOp(cs.MixBlendMode)
			it.filters = cs.Filter
			it.mask = b.kind != kindInline && b.kind != kindText && (cs.ClipPath.Kind == css.ShapeURL || cs.MaskLayers() != nil)
		}
	}
	// a new generation: the layer split and band hashes are computed
	// again (fixed backgrounds and blur filters decide the split)
	t.dl.gen++
}

// dlStyleEq reports whether boxes with styles a and b emit the same
// display items (pushEffects, boxItem, outlines, paint order, hit
// testing), given the same stacking context and spatial/clip node
// structure (patchDisplayList checks those after assign).
func dlStyleEq(a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.ZIndex == b.ZIndex && a.Order == b.Order && a.Visibility == b.Visibility &&
		a.PointerEvents == b.PointerEvents && a.Position == b.Position &&
		(a.Opacity >= 1) == (b.Opacity >= 1) && a.MixBlendMode == b.MixBlendMode &&
		(len(a.Filter) > 0) == (len(b.Filter) > 0) && a.ClipPath.Kind == b.ClipPath.Kind &&
		(a.MaskLayers() != nil) == (b.MaskLayers() != nil) && a.Isolation == b.Isolation &&
		hasTransform(a) == hasTransform(b) && a.Clip.Auto == b.Clip.Auto &&
		(a.OutlineWidth > 0 && a.OutlineStyle != css.BorderStyleNone) == (b.OutlineWidth > 0 && b.OutlineStyle != css.BorderStyleNone) &&
		hasBackground(a) == hasBackground(b)
}

// rendered reports whether element n lies under an element with a box
// (an unrendered element whose ancestors are display: none stays so).
func (t *Tree) rendered(n *dom.Node) bool {
	for p, d := n.StyleParent(), 0; p != nil && d < maxBoxDepth+64; p, d = p.StyleParent(), d+1 {
		if t.boxOf[p] != nil {
			return true
		}
		if cs := t.r.Style(p); cs == nil || cs.Display.IsNone() {
			return false
		}
	}
	return false
}

// hasContinuation reports whether the element of box b has other boxes
// beside its principal box (an inline split around blocks).
func (t *Tree) hasContinuation(b *Box) bool {
	p := b.Parent
	if p == nil {
		return false
	}
	for _, k := range p.Kids {
		if k != b && k.Node == b.Node && k.pseudo == css.PseudoNone {
			return true
		}
	}
	if b.inline {
		// continuations of an inline box live in anonymous blocks
		// beside the one holding it
		if gp := p.Parent; gp != nil && p.anon {
			for _, a := range gp.Kids {
				if a == p || !a.anon {
					continue
				}
				for _, k := range a.Kids {
					if k.Node == b.Node && k.pseudo == css.PseudoNone {
						return true
					}
				}
			}
		}
	}
	return false
}

// transformChanged reports whether the transform-related properties
// (they count in scrollable overflow) differ.
func transformChanged(a, b *css.ComputedStyle) bool {
	if a == b {
		return false
	}
	return !reflect.DeepEqual(a.Transform, b.Transform) || a.TransformOrigin != b.TransformOrigin ||
		!reflect.DeepEqual(a.Translate, b.Translate) || !reflect.DeepEqual(a.Rotate, b.Rotate) ||
		!reflect.DeepEqual(a.Scale, b.Scale) || a.TransformBox != b.TransformBox ||
		!reflect.DeepEqual(a.Perspective, b.Perspective) || !reflect.DeepEqual(a.PerspectiveOrigin, b.PerspectiveOrigin)
}

// scrollSizes lists the scrollable overflow sizes of the scroll
// containers.
func (t *Tree) scrollSizes() []float64 {
	var out []float64
	walkBoxes(t.Root, func(b *Box) bool {
		if b.isScrollContainer() {
			out = append(out, b.scrollW, b.scrollH)
		}
		return true
	})
	return out
}

func sameSizes(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
