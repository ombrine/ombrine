package layout

import (
	"math"
	"strconv"
	"strings"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout/fc"
	"browser/resource"
	"browser/style"
)

// Incremental layout.
//
// Relayout lays out a document again after DOM or style changes, reusing
// what the previous tree computed for the parts that did not change. It
// produces exactly the tree that a from-scratch layout would (the
// differential tests in incremental_test.go check this after random DOM
// and style mutations), only faster:
//
//  1. Box tree reuse ("carry-over"). The box tree is built anew from the
//     DOM and the resolver's (incrementally invalidated) styles, which is
//     cheap compared to layout. Each new box is then matched with the old
//     box for the same node; a new subtree that equals the old one in
//     every build-time input (node, style, kind, generated text, replaced
//     content, attribute signature, ...) is replaced by the old subtree,
//     which keeps its layout results and caches. A subtree is only
//     carried when its layout context matches as well (parent kind and
//     the parent properties a child's layout reads, text decorations
//     propagated from ancestors, ::first-line from ancestors). Fresh
//     boxes are exactly the changed boxes and their ancestors: that is
//     the "needs layout / child needs layout" marking of other engines,
//     derived from the data rather than maintained by hand.
//
//  2. Constraint-keyed layout caching. layoutInside records its inputs
//     (border-box width, edges, containing block size, forced height,
//     scrollbar gutters) and result on the box. A carried box laid out
//     again with the same inputs returns the recorded result without
//     touching its subtree, like Blink's LayoutNG layout result cache.
//     Boxes that do not establish a block formatting context are cached
//     only when their layout added no float and no float of the
//     enclosing BFC reached down to the highest float query (line space,
//     clearance, float avoidance) their subtree made (floats are the only
//     outside state block layout reads): qRel, bfc.noteQuery. Content
//     below the floats of a long article is reused.
//     The flex/grid/table item memo (fcglue lcache) and intrinsic sizes
//     (contentWidths, keyed by the containing block width) survive across
//     layouts on carried boxes in the same way. Absolutely positioned
//     descendants whose containing block lies outside a cached subtree
//     are queued again for their containing block on a cache hit.
//
//  3. Relayout boundaries fall out of 1 and 2: a subtree whose inputs do
//     not change (fixed-size or overflow-clipped boxes, contain: layout /
//     size / strict, independent formatting contexts, abspos boxes) stops
//     the relayout at its root.
//
// Scrolling never relays out: scroll offsets and sticky / fixed positions
// are applied by spatial nodes at paint time (display.go).
//
// Not cached (always laid out when an ancestor is): boxes inside
// multi-column containers and vertical writing-mode roots (their layout
// moves content after the fact), and cells of border-collapse tables
// (their borders are table state); such boxes are never carried. A
// layout that hit the depth limit or the work budget is never reused.

// layoutEntry records the inputs and result of a box's last layoutInside.
type layoutEntry struct {
	valid   bool
	w       float64
	cbH     float64
	forcedH float64
	cbW     float64 // lastCBW
	margin  fc.Edges
	border  fc.Edges
	padding fc.Edges
	sbW     float64
	sbH     float64
	res     blockResult
	h       float64 // outputs restored on a hit (callers may reset them)
	base    float64
	hasBase bool
	lastOff float64
	// qRel is the highest float query of the layout of a box that does
	// not establish a BFC, relative to its border-box top (+Inf: none):
	// the entry answers while no float of the enclosing BFC reaches below
	// that position (the queries all answered "no float" when recorded,
	// and answer the same at any position where that still holds)
	qRel float64
	// esc are the absolutely positioned descendants whose containing
	// block is outside the box, queued during that layout (replayed on a
	// cache hit, and by fc item memo hits)
	esc []*Box
	// hit is the lctx.pass of the last cache hit on a layout made in an
	// earlier pass (made: the pass of the layout recorded)
	hit, made uint32
	// style is the style of an anchor-positioned box when the layout
	// was recorded (nil for other boxes): such a box is laid out with
	// resolved styles (anchor functions, position-try options) whose
	// sizes may differ from one layout to the next (sameSizing)
	style *css.ComputedStyle
	// moved is the assignSeq value when the box was last placed
	// somewhere else or with another size by its containing block
	// (escaping abspos boxes: cleanEscRoot), or its entry was created
	moved uint64
	// ovCB and ovDec are how the last overflow computation of an abspos
	// box's parent counted the box (overflowOf: its containing block,
	// ovDec* bits), which replayOvEsc checks
	ovCB  *Box
	ovDec uint8

	// anno: the layout used the annotation space of the line box before
	// the box in the block flow (text-emphasis, emphasis.go): the entry
	// answers while prevLineAnno still gives annoV, annoOK
	anno, annoOK bool
	annoV        float64
}

// layoutEntry.ovDec bits.
const (
	ovDecSet   uint8 = 1 << iota // recorded
	ovDecFixed                   // fixed to the viewport: in no overflow
	ovDecEsc                     // escaped a clipper: in its containing block's overflow
)

// sameSizing reports whether styles a and b give a box laid out at the
// same width the same layout as far as the properties position-try
// options and anchor functions may change go (sizes; insets and margins
// are inputs of the entry or outside the box's layout).
func sameSizing(a, b *css.ComputedStyle) bool {
	return a == b || a != nil && b != nil && a.Height == b.Height && a.MinHeight == b.MinHeight && a.MaxHeight == b.MaxHeight &&
		a.Width == b.Width && a.MinWidth == b.MinWidth && a.MaxWidth == b.MaxWidth
}

// Relayout lays out doc like Layout, reusing the boxes and layout results
// of prev, the previous layout of the same document with the same
// resolver. prev must not be used after the call (its boxes may move to
// the new tree), except when Relayout returns nil (interrupted), in which
// case prev stays usable for painting and queries but is not reused.
// prev may be nil.
func Relayout(prev *Tree, doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) *Tree {
	return layoutWith(doc, r, res, vp, prev, nil, false)
}

// NoteImagesChanged records that the current image of the <img> elements
// nodes changed (an image arrived, a cached image became current) for the
// next Relayout: their old boxes are not reused as they are (prebuild.go;
// the carry-over compares the rebuilt boxes' images). Other elements'
// images (CSS images, generated content, list markers, form controls)
// are read at paint time or make their subtrees volatile. Too many nodes
// make the next Relayout start from scratch.
func (t *Tree) NoteImagesChanged(nodes []*dom.Node) {
	if t == nil || len(nodes) == 0 {
		return
	}
	if len(t.imgDirty)+len(nodes) > 4096 {
		t.noReuse = true
		return
	}
	if t.imgDirty == nil {
		t.imgDirty = map[*dom.Node]bool{}
	}
	for _, n := range nodes {
		if n != nil {
			t.imgDirty[n] = true
		}
	}
}

// maxFontNotes bounds the families NoteFontsChanged records for one
// Relayout (more: it starts from scratch).
const maxFontNotes = 256

// NoteFontsChanged records for the next Relayout that the web faces of
// families changed since t was laid out (faces added, removed, loaded or
// failed, block periods ended), bringing the font database to generation
// gen. When the database is still at gen then, the boxes using other
// families are reused: a document database matches a family name only
// against faces of that name (and system fonts, which do not change),
// so text using none of these families keeps its fonts. Boxes using one
// of them are built and laid out again. A database at another
// generation (a change not noted) or too many families make the next
// Relayout start from scratch.
func (t *Tree) NoteFontsChanged(families []string, gen uint64) {
	if t == nil {
		return
	}
	if len(t.fontDirty)+len(families) > maxFontNotes {
		t.noReuse = true
		return
	}
	if t.fontDirty == nil {
		t.fontDirty = map[string]bool{}
	}
	for _, f := range families {
		if k := familyKey(f); k != "" {
			t.fontDirty[k] = true
		}
	}
	t.fontNoteGen = gen
}

// familyKey normalizes a font family name as the font database matches
// it (gfx/text normKey: case, quotes, white space).
func familyKey(s string) string {
	s = strings.Trim(strings.TrimSpace(strings.ToLower(s)), `"'`)
	return strings.Join(strings.Fields(s), " ")
}

// fontSet tells which boxes use one of a set of font families (familyKey
// names), memoized per style.
type fontSet struct {
	fams map[string]bool
	memo map[*css.ComputedStyle]bool
}

// usedBy reports whether b's fonts (its style's, its ::first-line
// style's) include one of the families.
func (s *fontSet) usedBy(b *Box) bool {
	return s.uses(b.Style) || b.flStyle() != nil && s.uses(b.flStyle())
}

func (s *fontSet) uses(cs *css.ComputedStyle) bool {
	if cs == nil || len(cs.FontFamily) == 0 {
		return false
	}
	if v, ok := s.memo[cs]; ok {
		return v
	}
	v := false
	for _, f := range cs.FontFamily {
		if s.fams[familyKey(f)] {
			v = true
			break
		}
	}
	if s.memo == nil {
		s.memo = map[*css.ComputedStyle]bool{}
	}
	s.memo[cs] = v
	return v
}

// fontNodes returns imgs (a new map) plus the elements of the boxes of
// tree old that use one of the font families fams: their boxes are built
// again (prebuild.go treats them as elements whose image changed). It
// returns nil when most boxes use them (the body text's family): a
// layout from scratch is cheaper than matching the old tree then.
func fontNodes(old *Box, fams map[string]bool, imgs map[*dom.Node]bool) map[*dom.Node]bool {
	out := make(map[*dom.Node]bool, len(imgs))
	for n := range imgs {
		out[n] = true
	}
	s := &fontSet{fams: fams}
	all, used := 0, 0
	walkBoxes(old, func(b *Box) bool {
		all++
		if !s.usedBy(b) {
			return true
		}
		used++
		// the element whose build makes the box (text, anonymous and
		// pseudo-element boxes belong to an ancestor's)
		for a, d := b, 0; a != nil && d <= maxBoxDepth+64; a, d = a.Parent, d+1 {
			if a.Node != nil && a.Node.Type == dom.ElementNode {
				out[a.Node] = true
				break
			}
		}
		return true
	})
	if 2*used > all {
		return nil
	}
	return out
}

// NoteMutation records a DOM mutation of the tree's document for the next
// Relayout. Optional: Relayout compares the rebuilt box tree with the old
// one, so records only make it notice changes that leave no trace in the
// box tree (lang attributes inherited by descendants).
func (t *Tree) NoteMutation(rec dom.MutationRecord) {
	if t == nil {
		return
	}
	if rec.Type == dom.MutationAttributes && rec.AttributeName == "lang" && (rec.Target == nil || rec.Target.IsConnected()) {
		// (a detached element has no boxes; inserting it checks again)
		t.langDirty = true
	}
	if rec.Type == dom.MutationChildList && len(rec.RemovedNodes) > 0 && !t.langDirty {
		// nodes leaving a region whose language differs from the
		// document's: inserted again elsewhere (a move), their boxes were
		// laid out for that language
		if tg := rec.Target; tg != nil && tg.OwnerDocument != nil && tg.IsConnected() {
			if de := tg.OwnerDocument.DocumentElement(); de != nil && tg.Lang() != de.Lang() {
				if t.langLeft == nil {
					t.langLeft = map[*dom.Node]bool{}
				}
				for _, n := range rec.RemovedNodes {
					t.langLeft[n] = true
				}
				if len(t.langLeft) > 4096 {
					t.langDirty = true
				}
			}
		}
	}
	if rec.Type == dom.MutationChildList && len(rec.AddedNodes) > 0 {
		// Only nodes that already have boxes (moves) can bring boxes laid
		// out for another language: freshly created ones are built for
		// the language they are inserted into. (github's blame view and
		// relative-time shadow trees insert new nodes where the language
		// differs from the document's on every scroll step.)
		other := false // inserted where the language differs from the document's
		for _, n := range rec.AddedNodes {
			if t.langLeft[n] {
				t.langDirty = true
			} else if n.Type == dom.ElementNode && (n.HasAttribute("lang") || n.HasAttributeNS(dom.NamespaceXML, "lang")) {
				other = true
			}
		}
		// a subtree inserted (or moved) where the language differs from
		// the document's: its boxes may have been laid out for another
		// language (inline.go reads the language of the IFC roots).
		// Insertions into a detached subtree (a row built with innerHTML
		// before it is appended) have no boxes yet: the language they
		// end up in is checked when that subtree is inserted
		if tg := rec.Target; tg != nil && tg.OwnerDocument != nil && !t.langDirty && !other && tg.IsConnected() {
			if de := tg.OwnerDocument.DocumentElement(); de != nil && tg.Lang() != de.Lang() {
				other = true
			}
		}
		if other && !t.langDirty && t.hadBoxes(rec.AddedNodes) {
			t.langDirty = true
		}
	}
}

// hadBoxes reports whether an element of the subtrees nodes has a box in
// t (or the subtrees are too large to tell cheaply).
func (t *Tree) hadBoxes(nodes []*dom.Node) bool {
	count := 0
	found := false
	for _, n := range nodes {
		n.WalkShadowIncluding(func(x *dom.Node) bool {
			if count++; count > 4096 || t.boxOf[x] != nil {
				found = true
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// layoutGuess is the initial scrollbar guess of a layout: the viewport
// scrollbar and the overflow: auto boxes that get a gutter.
type layoutGuess struct {
	vsb     float64
	gutters map[*dom.Node]uint8
}

// guess returns the scrollbar state of t as the starting guess of the
// next layout of the same document.
func (t *Tree) guess() *layoutGuess {
	if t == nil || t.Root == nil {
		return nil
	}
	g := &layoutGuess{vsb: t.vsb, gutters: make(map[*dom.Node]uint8, len(t.gutters))}
	for n, v := range t.gutters {
		if v != 0 && n.IsConnected() {
			g.gutters[n] = v
		}
	}
	return g
}

// reusable reports whether t's boxes may be carried into a new layout of
// doc with resolver r and viewport vp.
func (t *Tree) reusable(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) bool {
	if t == nil || t.Root == nil || t.consumed || t.noReuse || t.langDirty || t.err != nil || t.buildRoot != nil {
		return false
	}
	if t.doc != doc || t.r != r || t.vp != vp || t.lc == nil {
		return false
	}
	if t.quirks != (doc.Mode == dom.Quirks) || !t.sameScrollbarSizes(vp) {
		return false
	}
	fonts := res.Fonts()
	if fonts == nil || fonts != t.lc.fonts {
		return false
	}
	if g := fonts.Generation(); g != t.lc.fontGen && (t.fontDirty == nil || g != t.fontNoteGen) {
		return false // fonts changed in a way NoteFontsChanged did not tell
	}
	return true
}

// ---------------------------------------------------------------------------
// carry-over

// carrier matches a freshly built box tree against the previous one.
type carrier struct {
	t      *Tree
	oldIdx map[*dom.Node]*Box
	pass   uint32
	n      int // boxes carried (roots of carried subtrees)
	// lang marks that a lang attribute changed above: nothing below the
	// changed element is carried
	lang int
	// up memoizes the ancestor context of boxes (decorations)
	up map[*Box][]*css.ComputedStyle
	// swap maps old styles of carried boxes to their new (paint-level
	// different) styles; roots are the line box owners to patch
	swap    map[*css.ComputedStyle]*css.ComputedStyle
	roots   map[*Box]bool
	swapped []swapRec          // the boxes whose style was swapped, with their old style
	scratch *css.ComputedStyle // paintCompatible
	pcMemo  map[[2]*css.ComputedStyle]bool
	// pre is the stamp of the boxes the builder reused (prebuild);
	// replaced lists the new boxes replaced by old ones then
	pre      uint32
	replaced map[*Box]bool
	// kidIdx indexes the children of old parents with many children by
	// sameKey fields (find), built on first use
	kidIdx map[*Box]map[kidKey]*Box
	// fonts are the families whose faces changed (NoteFontsChanged):
	// boxes using them are not carried
	fonts *fontSet
}

// kidKey holds the fields sameKey compares.
type kidKey struct {
	node   *dom.Node
	kind   boxKind
	pseudo css.PseudoElement
	anon   bool
	domOff int
}

func keyOf(b *Box) kidKey {
	return kidKey{b.Node, b.kind, b.pseudo, b.anon, b.domOff()}
}

// oldKid returns the first child of op with k's key: an index for parents
// with many children, so that replacing all N children of one element is
// not O(N^2).
func (c *carrier) oldKid(k, op *Box) *Box {
	if len(op.Kids) <= 32 {
		for _, ok := range op.Kids {
			if sameKey(k, ok) {
				return ok
			}
		}
		return nil
	}
	ix := c.kidIdx[op]
	if ix == nil {
		ix = make(map[kidKey]*Box, len(op.Kids))
		for _, ok := range op.Kids {
			if kk := keyOf(ok); ix[kk] == nil {
				ix[kk] = ok
			}
		}
		if c.kidIdx == nil {
			c.kidIdx = map[*Box]map[kidKey]*Box{}
		}
		c.kidIdx[op] = ix
	}
	return ix[keyOf(k)]
}

// swapRec is a box whose style a paint-level change replaced.
type swapRec struct {
	b   *Box
	old *css.ComputedStyle
}

var carryPass atomic.Uint32

// escSeq numbers the escaping-abspos scans of layoutDone (Box.escMark).
var escSeq atomic.Uint64

// carry replaces subtrees of the new tree nroot by equal subtrees of the
// old tree oroot and returns the root to use.
func (t *Tree) carry(nroot, oroot *Box, oldIdx map[*dom.Node]*Box, fonts map[string]bool) *Box {
	pass := carryPass.Add(1)
	if pass == 0 {
		pass = carryPass.Add(1)
	}
	c := &carrier{t: t, oldIdx: oldIdx, pass: pass, up: map[*Box][]*css.ComputedStyle{}}
	if len(fonts) > 0 {
		c.fonts = &fontSet{fams: fonts}
	}
	t.keepPass = pass
	if p := t.pre; p != nil {
		c.pre = p.stamp
		for _, r := range p.roots {
			// the builder placed these old subtrees already: nothing
			// in them is carried elsewhere (claimedAbove)
			r.cpass = pass
		}
	}
	c.match(nroot, oroot, 0)
	r := c.apply(nroot, false)
	if p := t.pre; p != nil {
		// a reused subtree inside a carried old subtree (an old
		// ancestor matched: the reused one sits at the same place in
		// it) is a child of its old parent again; the others have a new
		// parent (dropOuterIFC)
		for _, rb := range p.roots {
			back := false
			for a, n := rb.Parent, 0; len(c.replaced) > 0 && a != nil && n < maxBoxDepth+64; a, n = a.Parent, n+1 {
				if c.replaced[a] {
					rb.Parent, rb.inline = rb.oldPar, rb.oldInline
					back = true
					break
				}
			}
			if !back {
				dropOuterIFC(rb)
			}
		}
	}
	c.patch()
	c.markSwaps()
	t.carried += c.n
	return r
}

// markSwaps stamps the boxes whose style was swapped and their ancestors
// (Box.swapAt): their subtrees are not unchanged even when their layout
// is (cleanRoot), since paint-level properties such as transforms count
// in overflow and in the spatial tree.
func (c *carrier) markSwaps() {
	if len(c.swapped) == 0 {
		return
	}
	seq := assignSeq.Add(1)
	for _, sw := range c.swapped {
		for a, n := sw.b, 0; a != nil && a.swapAt != seq && n < maxBoxDepth+64; a, n = a.Parent, n+1 {
			a.swapAt = seq
		}
		if sw.b.Style.MixBlendMode != sw.old.MixBlendMode {
			// sflags (subStats) record blend modes: conservatively
			for a, n := sw.b, 0; a != nil && n < maxBoxDepth+64; a, n = a.Parent, n+1 {
				a.sflags |= subBlend
			}
		}
	}
	c.swapped = c.swapped[:0]
}

// sameKey reports whether nb and ob are boxes of the same origin.
func sameKey(nb, ob *Box) bool {
	return nb.Node == ob.Node && nb.kind == ob.kind && nb.pseudo == ob.pseudo && nb.anon == ob.anon && nb.domOff() == ob.domOff()
}

// match records in nb.reuse the old box whose subtree equals nb's subtree
// (nil when none) and reports whether nb's subtree equals ob's.
func (c *carrier) match(nb, ob *Box, depth int) bool {
	c.t.tick()
	nb.reuse, nb.sdiff = nil, false
	if depth > maxBoxDepth+16 {
		return false
	}
	if c.pre != 0 && nb.prebuilt == c.pre {
		// a subtree the builder reused: equal to itself (apply checks
		// its layout context)
		if nb == ob && c.lang == 0 {
			nb.reuse = ob
			return true
		}
		return false
	}
	eq := ob != nil && c.shallowEq(nb, ob)
	sdiff := eq && nb.Style != ob.Style
	lang := false
	if ob != nil && !sameLang(nb.attrs, ob.attrs) {
		c.lang++
		lang = true
	}
	if ob != nil && len(nb.Kids) == len(ob.Kids) {
		for i, k := range nb.Kids {
			ok := ob.Kids[i]
			if !sameKey(k, ok) {
				ok = c.find(k, ob)
				eq = false
			}
			if !c.match(k, ok, depth+1) || ok != ob.Kids[i] {
				eq = false
			}
			sdiff = sdiff || k.sdiff
		}
	} else {
		eq = false
		for _, k := range nb.Kids {
			c.match(k, c.find(k, ob), depth+1)
		}
	}
	if nb.marker() != nil || (ob != nil && ob.marker() != nil) {
		var om *Box
		if ob != nil {
			om = ob.marker()
		}
		if nb.marker() == nil || om == nil || !sameKey(nb.marker(), om) || !c.match(nb.marker(), om, depth+1) {
			eq = false
		} else {
			sdiff = sdiff || nb.marker().sdiff
		}
	}
	if lang {
		c.lang--
	}
	if c.lang > 0 || noLayoutKids(nb) {
		eq = false
	}
	if eq {
		nb.reuse, nb.sdiff = ob, sdiff
	}
	return eq
}

// find returns the old box that k (a child of the new box whose old
// counterpart is op, possibly nil) corresponds to, or nil.
func (c *carrier) find(k *Box, op *Box) *Box {
	if op != nil && len(op.Kids) <= 32 {
		if ok := c.oldKid(k, op); ok != nil {
			return ok
		}
	}
	if k.Node != nil && !k.anon {
		if ob := c.oldIdx[k.Node]; ob != nil && sameKey(k, ob) {
			return ob
		}
		if op != nil && len(op.Kids) > 32 {
			return c.oldKid(k, op)
		}
		return nil
	}
	// anonymous box: locate the old box of its first non-anonymous
	// descendant and go up as many levels
	d, levels := k, 0
	for d != nil && (d.anon || d.Node == nil) && levels < 16 {
		if len(d.Kids) == 0 {
			return nil
		}
		d = d.Kids[0]
		levels++
	}
	if d == nil || d.anon || d.Node == nil {
		return nil
	}
	od := c.oldIdx[d.Node]
	if od == nil || !sameKey(d, od) {
		return nil
	}
	for ; levels > 0 && od != nil; levels-- {
		od = od.Parent
	}
	if od != nil && sameKey(k, od) {
		return od
	}
	return nil
}

// shallowEq compares the build-time inputs of nb and ob (not their
// children).
func (c *carrier) shallowEq(nb, ob *Box) bool {
	if nb == ob || ob.cpass == c.pass || !sameKey(nb, ob) {
		return false
	}
	if nb.inline != ob.inline || nb.float != ob.float || nb.abspos != ob.abspos || nb.fixed != ob.fixed ||
		nb.text != ob.text || nb.symbol != ob.symbol || nb.colSpan != ob.colSpan || nb.rowSpan != ob.rowSpan ||
		!sameAttrs(nb.attrs, ob.attrs) || !sameFL(nb.flStyle(), ob.flStyle()) {
		return false
	}
	if ob.vert != vertNone || ob.collapsedBorder || ob.mirrored {
		return false
	}
	if ob.kind == kindCell && ob.Style.BorderCollapse == css.BorderCollapseCollapse {
		return false // its borders come from its neighbours (also when they were zero)
	}
	if (nb.repl == nil) != (ob.repl == nil) || nb.repl != nil && !replEq(nb.repl, ob.repl) {
		return false
	}
	if nb.Style != ob.Style && !c.paintCompatible(ob.Style, nb.Style) {
		return false
	}
	if c.t.anchored && nb.Style != ob.Style && nb.Style.Visibility != ob.Style.Visibility {
		// position-visibility: anchors-visible hides the boxes whose
		// default anchor is invisible (anchor.go): laid out again
		return false
	}
	if c.fonts != nil && c.fonts.usedBy(nb) {
		return false // its font changed: shaped and laid out again
	}
	return true
}

// paintCompatible is paintCompatible without comparing custom properties:
// they only matter through the properties that use them (compared) and
// the styles of descendants (compared at their boxes). Pages with
// hundreds of inherited custom properties (design systems) made the map
// comparison most of a forced layout.
func (c *carrier) paintCompatible(a, b *css.ComputedStyle) bool {
	if a == nil || b == nil {
		return false
	}
	// boxes share computed styles (siblings with the same rules): the
	// answer for a pair is memoized for the pass
	key := [2]*css.ComputedStyle{a, b}
	if ok, found := c.pcMemo[key]; found {
		return ok
	}
	var ok bool
	if a.Custom == b.Custom {
		ok = paintCompatible(a, b)
	} else {
		if c.scratch == nil {
			c.scratch = new(css.ComputedStyle)
		}
		*c.scratch = *b
		c.scratch.Custom = a.Custom
		ok = paintCompatible(a, c.scratch)
		*c.scratch = css.ComputedStyle{} // keep nothing alive
	}
	if c.pcMemo == nil {
		c.pcMemo = map[[2]*css.ComputedStyle]bool{}
	}
	if len(c.pcMemo) < 1<<16 {
		c.pcMemo[key] = ok
	}
	return ok
}

// paintCompatible reports whether a box laid out with style a has the
// same layout with style b: they differ at most in paint-level properties
// (css.DiffStyles) that layout does not read either (text decorations are
// copied into line fragments, transforms and filters make containing
// blocks for fixed descendants).
func paintCompatible(a, b *css.ComputedStyle) bool {
	if a == nil || b == nil {
		return false
	}
	d := css.DiffStyles(a, b)
	if d == 0 {
		return true
	}
	if d&css.StyleLayout != 0 {
		return false
	}
	if a.TextDecorationLine != b.TextDecorationLine || a.TextDecorationStyle != b.TextDecorationStyle ||
		a.TextDecorationColor != b.TextDecorationColor || a.TextDecorationThickness != b.TextDecorationThickness ||
		a.TextUnderlineOffset != b.TextUnderlineOffset || a.TextUnderlinePosition != b.TextUnderlinePosition ||
		a.TextDecorationSkipInk != b.TextDecorationSkipInk {
		return false
	}
	if (a.TextDecorationLine != 0 || b.TextDecorationLine != 0) && a.Color != b.Color {
		return false // decoration color (currentColor)
	}
	if a.Visibility != b.Visibility && (a.Visibility == css.VisibilityCollapse || b.Visibility == css.VisibilityCollapse) {
		return false // collapsed table rows and columns take no space
	}
	if (a.BorderCollapse == css.BorderCollapseCollapse || b.BorderCollapse == css.BorderCollapseCollapse) &&
		(a.BorderTopColor != b.BorderTopColor || a.BorderRightColor != b.BorderRightColor ||
			a.BorderBottomColor != b.BorderBottomColor || a.BorderLeftColor != b.BorderLeftColor) {
		return false // collapsed table borders are resolved by the table layout
	}
	// for both box kinds establishesFixedCB tells apart: the answer is
	// memoized per style pair, and a non-atomic inline ignores some of
	// the properties (a span with contain:layout that gets a filter is a
	// containing block before and after as a block, only after as a span)
	return fixedCBStyle(a, kindBlock) == fixedCBStyle(b, kindBlock) &&
		fixedCBStyle(a, kindInline) == fixedCBStyle(b, kindInline)
}

// fixedCBStyle is establishesFixedCB for a style and box kind.
func fixedCBStyle(cs *css.ComputedStyle, kind boxKind) bool {
	return establishesFixedCB(&Box{Style: cs, kind: kind})
}

func replEq(a, b *replaced) bool {
	return a.kind == b.kind && a.url == b.url && a.img == b.img && a.svgDoc == b.svgDoc && a.broken == b.broken && a.pending == b.pending &&
		a.alt == b.alt && a.label == b.label && a.isPlace == b.isPlace && a.dom == b.dom &&
		a.vidW == b.vidW && a.vidH == b.vidH // (media.go: a video's intrinsic size)
}

// apply performs the replacements decided by match, top-down, checking
// the layout context of each carried subtree.
func (c *carrier) apply(nb *Box, unlaid bool) *Box {
	if c.pre != 0 && nb.prebuilt == c.pre {
		// an old subtree the builder reused: it keeps its layouts when
		// its context did not change, else it is laid out as new
		ok := nb.reuse == nb && !unlaid && c.ctxEq(nb, nb)
		nb.reuse = nil
		if ok {
			c.n++
		} else {
			clearLayout(nb, 0)
		}
		nb.kept = c.pass
		return nb
	}
	if ob := nb.reuse; ob != nil {
		nb.reuse = nil
		if !unlaid && ob.cpass != c.pass && ob.cdesc != c.pass && !c.claimedAbove(ob) && c.ctxEq(nb, ob) {
			// an old box goes to one place only: neither it nor its
			// descendants nor its ancestors were carried already
			for a, n := ob.Parent, 0; a != nil && a.cdesc != c.pass && n < maxBoxDepth+64; a, n = a.Parent, n+1 {
				a.cdesc = c.pass
			}
			ob.cpass = c.pass
			ob.Parent = nb.Parent
			ob.depth = nb.depth
			if c.pre != 0 {
				if c.replaced == nil {
					c.replaced = map[*Box]bool{}
				}
				c.replaced[nb] = true
			}
			if nb.sdiff {
				c.swapStyles(nb, ob, 0)
			}
			dropOuterIFC(ob)
			c.n++
			ob.kept = c.pass
			ob.sdiff = nb.sdiff // its styles changed (paint level): keptStyles
			return ob
		}
	}
	for i, k := range nb.Kids {
		// children of table columns are never laid out: a carried box
		// would keep geometry a fresh one does not have
		u := unlaid || nb.kind == kindCol || nb.kind == kindColGroup && k.kind != kindCol
		if r := c.apply(k, u); r != k {
			nb.Kids[i] = r
			r.Parent = nb
		}
	}
	if m := nb.marker(); m != nil {
		if r := c.apply(m, unlaid); r != m {
			nb.setMarker(r)
			r.Parent = nb
		}
	}
	return nb
}

// dropOuterIFC forgets the inline formatting context root that carried
// box r (and its inline descendants) belonged to at its old place: its new
// parent is laid out afresh, and sets it again when r is still in an IFC
// (collectInline). A stale root would paint r's old fragments (inlineLayer).
func dropOuterIFC(r *Box) {
	outer := r.ifcRoot
	if outer == nil {
		return
	}
	r.ifcRoot = nil
	if r.kind != kindInline {
		return
	}
	stack := append(make([]*Box, 0, 16), r.Kids...)
	for n := 0; len(stack) > 0 && n < maxBoxes; n++ {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if x.ifcRoot == outer {
			x.ifcRoot = nil
		}
		if x.kind == kindInline {
			stack = append(stack, x.Kids...)
		}
	}
}

// claimedAbove reports whether an ancestor of old box ob was carried in
// this carry pass.
func (c *carrier) claimedAbove(ob *Box) bool {
	for a, n := ob.Parent, 0; a != nil && n < maxBoxDepth+64; a, n = a.Parent, n+1 {
		if a.cpass == c.pass {
			return true
		}
	}
	return false
}

// ctxEq reports whether old box ob, carried to nb's place, has the same
// layout context: what the layout of its subtree reads from outside it.
func (c *carrier) ctxEq(nb, ob *Box) bool {
	np, op := nb.Parent, ob.Parent
	obInline := ob.inline
	if nb == ob {
		// reused by the builder: its old context is where it was
		op, obInline = ob.oldPar, ob.oldInline
	}
	if (np == nil) != (op == nil) {
		return false
	}
	if np == nil {
		return true
	}
	if np.kind != op.kind || (np.Parent == nil) != (op.Parent == nil) {
		return false
	}
	if !ctxStyleEq(np.Style, op.Style) {
		return false
	}
	if vertKind(np.Style.WritingMode) != vertNone || vertKind(nb.Style.WritingMode) != vertNone {
		return false
	}
	// text decorations propagated from block ancestors (inheritedDecos)
	if !decoStops(nb) {
		if !sameStyles(c.upChain(np), c.upChain(op)) {
			return false
		}
	}
	// ::first-line from ancestors (firstLineStyle)
	return sameWalk(firstLineWalk(nb), firstLineWalkAt(ob, op, obInline))
}

// ctxStyleEq compares the parent style properties read by a child's
// layout.
func ctxStyleEq(a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	return a.WritingMode == b.WritingMode && a.Direction == b.Direction && a.TextAlign == b.TextAlign &&
		a.TextWrapMode == b.TextWrapMode && a.ColumnCount == b.ColumnCount && a.ColumnWidth == b.ColumnWidth &&
		a.Display == b.Display
}

// decoStops reports whether text decoration propagation stops at b
// (inheritedDecos).
func decoStops(b *Box) bool {
	return b.Parent == nil || b.abspos || b.float != css.FloatNone || b.inline || b.kind == kindMarker
}

// upChain returns the styles of p and its ancestors that propagate text
// decorations to a child of p (in inheritedDecos order, innermost first).
func (c *carrier) upChain(p *Box) []*css.ComputedStyle {
	if s, ok := c.up[p]; ok {
		return s
	}
	var out []*css.ComputedStyle
	for b, n := p, 0; b != nil && n < maxBoxDepth+16; b, n = b.Parent, n+1 {
		if b.Style.TextDecorationLine != 0 && b.kind != kindMarker {
			out = append(out, b.Style)
		}
		if decoStops(b) {
			break
		}
	}
	c.up[p] = out
	return out
}

func sameStyles(a, b []*css.ComputedStyle) bool {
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

// firstLineWalk returns the ancestors of b that firstLineStyle visits when
// it walks up from a box inside b (nil when the walk stops at b).
func firstLineWalk(b *Box) []*Box { return firstLineWalkAt(b, b.Parent, b.inline) }

// firstLineWalkAt is firstLineWalk for b as a child of p, inline or not.
func firstLineWalkAt(b, p *Box, inline bool) []*Box {
	var out []*Box
	for depth := 0; b != nil && depth < 32; depth++ {
		if depth > 0 {
			p, inline = b.Parent, b.inline
		}
		if p == nil || !p.isBlockContainer() || inline || !b.inFlow() {
			return out
		}
		for _, c := range p.Kids {
			if c == b {
				break
			}
			if c.inFlow() && !isCollapsibleWS(c) {
				return out
			}
		}
		out = append(out, p)
		b = p
	}
	return out
}

func sameWalk(a, b []*Box) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Node != b[i].Node || a[i].Style != b[i].Style || a[i].anon != b[i].anon || a[i].pseudo != b[i].pseudo || !sameFL(a[i].flStyle(), b[i].flStyle()) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// layout result cache

// cacheable reports whether b's layoutInside result may be recorded and
// reused in the current state of the layout.
func (l *lctx) cacheable(b *Box) bool {
	return l.noCache == 0 && b.vert == vertNone && !isMulticol(b) && b.Style != nil &&
		vertKind(b.Style.WritingMode) == vertNone
}

// cachedLayout returns b's recorded result when b is laid out again with
// the same inputs.
func (l *lctx) cachedLayout(b *Box, f *bfc, by, cbH, forcedH float64) (blockResult, bool) {
	e := b.lc
	if e == nil || !e.valid || !l.cacheable(b) {
		return blockResult{}, false
	}
	nonBFC := f != nil && !b.establishesBFC()
	if nonBFC && len(f.floats) > 0 && f.maxBottom() > by+e.qRel {
		return blockResult{}, false // a float reaches the subtree's float queries
	}
	if e.w != b.W || e.cbW != b.lastCBW || e.margin != b.margin ||
		e.border != b.border || e.padding != b.padding || e.sbW != b.sbW() || e.sbH != b.sbH() ||
		(e.style != nil || b.anc() != nil) && !sameSizing(e.style, b.Style) {
		return blockResult{}, false
	}
	if (e.cbH != cbH || e.forcedH != forcedH) && !l.sizeOnlyHit(b, e, cbH, forcedH) {
		return blockResult{}, false // sizecache.go
	}
	if e.anno {
		if v, ok := prevLineAnno(b, nil); ok != e.annoOK || v != e.annoV {
			return blockResult{}, false // emphasis.go: the line box before it changed
		}
	}
	if nonBFC {
		f.noteQuery(by + e.qRel) // the queries the reused layout made, for the enclosing boxes
	}
	l.hits++
	b.H, b.baseline, b.hasBase, b.lastOff = e.h, e.base, e.hasBase, e.lastOff
	b.ipass = l.pass
	if e.made != l.pass {
		e.hit = l.pass
	}
	l.replayEsc(b)
	return e.res, true
}

// freshKids gives the children of b (and the boxes inside its inline
// boxes) the geometry of freshly built boxes when b is laid out for the
// first time in this pass and they still hold geometry from an earlier
// layout: layout code reads a child's previous size before laying it out
// again (block.go: the float band of a BFC root), which a fresh box has
// as zero. A box whose layout completed in this pass (ipass), or that
// lies inside such a box or a reused subtree (for an abspos box: inside
// its containing block), holds current geometry.
func (l *lctx) freshKids(b *Box) {
	for x, n := b, 0; x != nil && n < maxBoxDepth+64; n++ {
		if x.ipass == l.pass {
			return
		}
		if x.abspos {
			// laid out by its containing block (after the boxes in
			// between, the initial one after the root)
			x = absCB(x)
		} else {
			x = x.Parent
		}
	}
	var reset func(p *Box, depth int)
	reset = func(p *Box, depth int) {
		for _, k := range p.Kids {
			if k.ipass == l.pass {
				continue
			}
			k.X, k.Y, k.W, k.H = 0, 0, 0, 0
			// the static position too: b's layout (it follows) gives
			// it again when it places k; a parent that places nothing
			// (a table column) leaves it as on a fresh box
			k.setStatic(0, 0)
			if laidOut(k) {
				l.resetList = append(l.resetList, k)
			} else if depth < maxBoxDepth {
				reset(k, depth+1) // laid out by b's layout
			}
		}
	}
	reset(b, 0)
	if m := b.marker(); m != nil && m.ipass != l.pass {
		m.X, m.Y, m.W, m.H = 0, 0, 0, 0
	}
}

// laidOut reports boxes that layoutInside lays out (the others get their
// geometry from their parent's layout).
func laidOut(b *Box) bool {
	switch b.kind {
	case kindBlock, kindReplaced, kindFlex, kindGrid, kindTableWrapper, kindCell:
		return true
	}
	return false
}

// clearUnlaid gives the boxes that freshKids reset but this pass never
// laid out (an absolutely positioned box whose containing block does not
// lay it out, ...) the state of fresh boxes, subtree included.
func (l *lctx) clearUnlaid() {
	for _, b := range l.resetList {
		if b.ipass != l.pass {
			clearLayout(b, 0)
		}
	}
	l.resetList = l.resetList[:0]
	// replayed escaping abspos boxes that no layout of their containing
	// block took (one that does not lay out abspos boxes: internal table
	// boxes) are fresh boxes too, unless the layout of the containing
	// block, or of a box around it, was reused: it covers them (a
	// measurement replayed them before)
	for _, c := range l.replayed {
		l.clearUncovered(c)
	}
	l.replayed = l.replayed[:0]
	// the same for carried abspos boxes registered with a containing
	// block that never laid them out (a table row with a transform)
	for _, q := range l.absq {
		for _, c := range q {
			l.clearUncovered(c)
		}
	}
}

// clearUncovered clears the layout of abspos box c when this pass did not
// lay it out and no reused layout around its containing block covers it.
func (l *lctx) clearUncovered(c *Box) {
	if c.ipass == l.pass {
		return
	}
	for x, n := absCB(c), 0; x != nil && n < maxBoxDepth+64; x, n = x.Parent, n+1 {
		if x.lc != nil && x.lc.hit == l.pass {
			return
		}
	}
	clearLayout(c, 0)
}

func clearLayout(b *Box, depth int) {
	b.X, b.Y, b.W, b.H = 0, 0, 0, 0
	b.margin, b.border, b.padding = fc.Edges{}, fc.Edges{}, fc.Edges{}
	b.lines, b.ifc, b.baseline, b.hasBase, b.lastOff = nil, nil, 0, false, 0
	b.setMC(nil)
	b.mirrored = false
	if g := b.grid(); g != nil {
		g.abs, g.cols, g.rows = nil, nil, nil
	}
	b.collapsedBorder = false
	if r := b.rare; r != nil {
		r.vmat, r.tableRes, r.cellShift, r.relX, r.relY = geom.Matrix{}, nil, 0, 0, 0
	}
	if depth > 0 {
		// the static position of a box that is not laid out is still
		// the one its parent's layout (it ran) gave it, or zero when
		// that layout placed nothing (freshKids reset it before)
		b.setStatic(0, 0)
	}
	b.setGutters(0, 0)
	b.setScrollSize(0, 0)
	b.ovfl = geom4{}
	b.mmReset()
	b.lastCBW = 0
	b.memo, b.lc = nil, nil
	// anchor placement (position-visibility hides the box from the
	// display list): set again by its layout, absent without one (a box
	// under display:table-column is never laid out)
	b.setAnc(nil)
	if r := b.repl; r != nil {
		r.sized, r.natW, r.natH, r.hasW, r.hasH, r.ratio = false, 0, 0, false, false, 0
	}
	if depth > maxBoxDepth {
		return
	}
	for _, k := range b.Kids {
		clearLayout(k, depth+1)
	}
	if b.marker() != nil {
		clearLayout(b.marker(), depth+1)
	}
}

// replayEsc queues again the absolutely positioned descendants of b whose
// containing block is outside b (b's layout is reused).
func (l *lctx) replayEsc(b *Box) {
	if b.lc == nil {
		return
	}
	for _, c := range b.lc.esc {
		l.registerAbs(c)
		l.replayed = append(l.replayed, c)
	}
}

// logEsc records, for the layouts in progress (layoutDone), that b's
// escaping abspos descendants belong to them: a memo hit in this pass
// does not register them again (the earlier layout did).
func (l *lctx) logEsc(b *Box) {
	if b.lc != nil {
		l.absLog = append(l.absLog, b.lc.esc...)
	}
}

// layoutStart is called by layoutInside before laying out b; layoutDone
// records the result.
type layoutMark struct {
	log      int
	pend     int
	degraded int
	floats   int
	by, qMin float64 // border-box top, the enclosing layout's float queries (bfc.qMin)
}

func (l *lctx) layoutStart(b *Box, f *bfc, by float64) layoutMark {
	if b.lc != nil {
		b.lc.valid = false
	}
	touchUp(b.Parent)
	l.freshKids(b)
	b.inLay++
	m := layoutMark{log: len(l.absLog), degraded: l.degraded, floats: -1, pend: len(l.pend)}
	l.active = append(l.active, m.pend)
	if f != nil {
		m.floats = len(f.floats)
		m.by, m.qMin = by, f.qMin
		f.qMin = math.Inf(1)
	}
	return m
}

func (l *lctx) layoutDone(b *Box, f *bfc, cbH, forcedH float64, res blockResult, m layoutMark) {
	if n := len(l.active); n > 0 {
		l.active = l.active[:n-1]
	}
	l.settlePending(m.pend)
	b.inLay--
	b.ipass = l.pass
	e := b.lc
	if e == nil {
		e = &layoutEntry{moved: assignSeq.Add(1)}
		b.lc = e
	}
	e.made, e.hit = l.pass, 0
	e.esc = e.esc[:0]
	if log := l.absLog[m.log:]; len(log) > 0 {
		stamp := escSeq.Add(1)
		for _, c := range log {
			if c.escMark() == stamp {
				continue // listed already
			}
			c.setEscMark(stamp)
			if cb := absCB(c); cb != b && !isDescendant(cb, b) {
				e.esc = append(e.esc, c)
			}
		}
	}
	e.valid = l.degraded == m.degraded && l.cacheable(b)
	e.qRel = math.Inf(1)
	e.anno = false
	if d, ok := l.annoDeps[b]; ok {
		e.anno, e.annoV, e.annoOK = true, d.v, d.ok
		delete(l.annoDeps, b)
	}
	if m.floats >= 0 {
		q := f.qMin
		f.qMin = math.Min(m.qMin, q) // the enclosing layout depends on these queries too
		if e.valid && !b.establishesBFC() {
			// floats of the enclosing BFC took part: added by the
			// subtree, or reaching down to one of its float queries
			if len(f.floats) != m.floats || (m.floats > 0 && f.maxBottom() > q) {
				e.valid = false
			}
			e.qRel = q - m.by
		}
	}
	if !e.valid {
		return
	}
	e.w, e.cbH, e.forcedH, e.cbW = b.W, cbH, forcedH, b.lastCBW
	e.style = nil
	if b.anc() != nil {
		e.style = b.Style // (anchored boxes only: no old styles kept alive)
	}
	e.margin, e.border, e.padding, e.sbW, e.sbH = b.margin, b.border, b.padding, b.sbW(), b.sbH()
	e.res = res
	e.h, e.base, e.hasBase, e.lastOff = b.H, b.baseline, b.hasBase, b.lastOff
}

// settlePending lays out the boxes whose measurement (item.Layout) was
// answered from an earlier layout since l.pend[from:] and that no later
// call laid out: a fresh layout leaves them in that state.
func (l *lctx) settlePending(from int) {
	if from > len(l.pend) {
		from = len(l.pend)
	}
	for i := from; i < len(l.pend); i++ {
		b := l.pend[i]
		if !b.pend || b.memo == nil || b.memo.cur == 0 {
			b.pend = false
			continue
		}
		b.pend = false
		e := b.memo.entry(b.memo.cur - 1)
		cur := b.memo.cur
		x, y := b.X, b.Y
		(&item{l: l, b: b}).layout(e.w, e.h, e.cbW, b.memo.pendCBH)
		b.X, b.Y = x, y
		b.memo.cur = cur
	}
	l.pend = l.pend[:from]
}

// settleBeforeAbs materializes the pending measurements of the layout in
// progress before it lays out the abspos boxes of cb (layoutAbsFor):
// their layouts register abspos boxes and move them.
func (l *lctx) settleBeforeAbs(cb *Box) {
	if cb != nil && len(l.active) > 0 {
		l.settlePending(l.active[len(l.active)-1])
	}
}

// touchUp records that the subtree of b changed outside b's own layout
// (a measurement laid out or moved a descendant): the recorded layouts
// of b and its ancestors no longer describe their subtrees. Ancestors
// being laid out stop the walk; they record their layout when done.
func touchUp(b *Box) {
	for n := 0; b != nil && b.inLay == 0 && n < maxBoxDepth+64; b, n = b.Parent, n+1 {
		if b.lc != nil {
			b.lc.valid = false
		}
	}
}

// isDescendant reports whether x is a proper descendant of b (x nil: no).
func isDescendant(x, b *Box) bool {
	if x == nil {
		return false
	}
	for p, n := x.Parent, 0; p != nil && n < maxBoxDepth+64; p, n = p.Parent, n+1 {
		if p == b {
			return true
		}
	}
	return false
}

// invalidateUp drops the layout caches of b and its ancestors (a layout
// input of b changed outside the box tree comparison, e.g. its scrollbar
// gutter).
func invalidateUp(b *Box) {
	for x, n := b, 0; x != nil && n < maxBoxDepth+64; x, n = x.Parent, n+1 {
		if x.lc != nil {
			x.lc.valid = false
		}
		x.memo = nil
	}
}

// pruneGutters drops the guessed scrollbar gutters (taken over from the
// previous layout) of boxes that do not overflow even with the gutter. It
// reports whether the layout must run again.
func (t *Tree) pruneGutters() bool {
	changed := false
	for n, g := range t.guessed {
		keep := t.gutters[n] & g
		if keep == 0 {
			delete(t.guessed, n)
			continue
		}
		b := t.boxOf[n]
		if b != nil && b.kind == kindTableWrapper {
			b = tableGrid(b) // the grid box scrolls (collectGutters)
		}
		if b == nil {
			continue // unused
		}
		cw, ch := b.clientSize()
		var need uint8
		if keep&1 != 0 && b.sbW() > 0 && b.scrollH() > ch+0.5 && ch > 0 {
			need |= 1
		}
		if keep&2 != 0 && b.sbH() > 0 && b.scrollW() > cw+0.5 && cw > 0 {
			need |= 2
		}
		if drop := keep &^ need; drop != 0 {
			if b.isScrollContainer() && (drop&1 != 0 && b.sbW() > 0 || drop&2 != 0 && b.sbH() > 0) {
				changed = true
				invalidateUp(b)
			}
			t.gutters[n] &^= drop
		}
		delete(t.guessed, n) // decided
	}
	return changed
}

// ---------------------------------------------------------------------------
// build-time snapshots
//
// What the carry-over and the builder's subtree reuse (prebuild.go)
// compare beyond the style pointers is recorded exactly, not as hashes:
// a hash collision (attribute values are page-controlled, and a 32-bit
// unseeded FNV pair is found in about a second) would reuse stale boxes.
// Snapshots share the strings of the DOM (no copying), are taken over from
// the previous tree's box when they still match (no allocation in a
// relayout of unchanged elements) and are otherwise carved out of small
// chunks (snapChunk: a reused subtree pins little memory).

// snapChunk is the entries per allocation of snapshot storage.
const snapChunk = 64

// maxSnapKids bounds the flat-tree children recorded per element; an
// element with more never matches (its subtree is not reused).
const maxSnapKids = 1 << 16

// childSnap records one flat-tree child: its identity (which implies its
// type) and, for character data, its data.
type childSnap struct {
	n    *dom.Node
	data string
}

// overflowKids is the snapshot of an element with more than maxSnapKids
// children: a nil node matches no child.
var overflowKids = []childSnap{{}}

// pseudoSnap records the pseudo-element styles the builder reads for an
// element: ::before, ::after, ::first-letter, ::marker (list items only),
// the ::first-line style it gives its first line and, for scroll
// containers, ::-webkit-scrollbar (the gutters: webkitscrollbar.go).
type pseudoSnap [6]*css.ComputedStyle

// incrSnaps is the builder's snapshot storage.
type incrSnaps struct {
	attrs []dom.Attr
	kids  []childSnap
	// the attribute snapshot of the element of the previous box (an
	// element can have several boxes)
	lastN     *dom.Node
	lastAttrs []dom.Attr
}

func (s *incrSnaps) attrSlice(k int) []dom.Attr {
	if cap(s.attrs)-len(s.attrs) < k {
		s.attrs = make([]dom.Attr, 0, max(snapChunk, k))
	}
	i := len(s.attrs)
	s.attrs = s.attrs[:i+k]
	return s.attrs[i : i+k : i+k]
}

func (s *incrSnaps) kidSlice(k int) []childSnap {
	if cap(s.kids)-len(s.kids) < k {
		s.kids = make([]childSnap, 0, max(snapChunk, k))
	}
	i := len(s.kids)
	s.kids = s.kids[:i+k]
	return s.kids[i : i+k : i+k]
}

// layoutAttr reports whether layout may read attribute a: all but class,
// style and id, which only matter through the computed style.
func layoutAttr(a *dom.Attr) bool {
	if a.Namespace != "" {
		return true
	}
	switch a.Name {
	case "class", "style", "id":
		return false
	}
	return true
}

func langAttr(a *dom.Attr) bool {
	return a.Name == "lang" && (a.Namespace == "" || a.Namespace == dom.NamespaceXML)
}

// snapAttrs returns the layout attributes of n (layoutAttr), nil when
// there are none.
func (s *incrSnaps) snapAttrs(n *dom.Node) []dom.Attr {
	k := 0
	for i := range n.Attrs {
		if layoutAttr(&n.Attrs[i]) {
			k++
		}
	}
	if k == 0 {
		return nil
	}
	out := s.attrSlice(k)
	j := 0
	for i := range n.Attrs {
		if a := &n.Attrs[i]; layoutAttr(a) {
			out[j] = *a
			j++
		}
	}
	return out
}

// attrsMatch reports whether n's layout attributes are snap.
func attrsMatch(n *dom.Node, snap []dom.Attr) bool {
	j := 0
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if !layoutAttr(a) {
			continue
		}
		if j >= len(snap) || *a != snap[j] {
			return false
		}
		j++
	}
	return j == len(snap)
}

// sameAttrs compares two attribute snapshots.
func sameAttrs(x, y []dom.Attr) bool {
	if len(x) != len(y) {
		return false
	}
	if len(x) == 0 || &x[0] == &y[0] {
		return true
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// sameLang compares the lang / xml:lang attributes of two attribute
// snapshots.
func sameLang(x, y []dom.Attr) bool {
	if len(x) == len(y) && (len(x) == 0 || &x[0] == &y[0]) {
		return true
	}
	i, j := 0, 0
	for {
		for i < len(x) && !langAttr(&x[i]) {
			i++
		}
		for j < len(y) && !langAttr(&y[j]) {
			j++
		}
		if i == len(x) || j == len(y) {
			return i == len(x) && j == len(y)
		}
		if x[i].Namespace != y[j].Namespace || x[i].Value != y[j].Value {
			return false
		}
		i, j = i+1, j+1
	}
}

func charData(c *dom.Node) bool {
	switch c.Type {
	case dom.TextNode, dom.CDATASectionNode, dom.CommentNode, dom.ProcessingInstructionNode:
		return true
	}
	return false
}

// snapKids records the flat-tree children of n.
func (s *incrSnaps) snapKids(n *dom.Node) []childSnap {
	k := 0
	for range dom.FlatTreeChildren(n) {
		if k++; k > maxSnapKids {
			return overflowKids
		}
	}
	if k == 0 {
		return nil
	}
	out := s.kidSlice(k)
	j := 0
	for c := range dom.FlatTreeChildren(n) {
		if j == k {
			return overflowKids // changed while iterating (cannot happen)
		}
		out[j].n = c
		if charData(c) {
			out[j].data = c.Data
		}
		j++
	}
	if j != k {
		return overflowKids
	}
	return out
}

// kidsMatch reports whether the flat-tree children of n are snap.
func kidsMatch(n *dom.Node, snap []childSnap) bool {
	j := 0
	for c := range dom.FlatTreeChildren(n) {
		if j >= len(snap) || snap[j].n != c {
			return false
		}
		if charData(c) && snap[j].data != c.Data {
			return false
		}
		j++
	}
	return j == len(snap)
}

// readPseudo returns the pseudo-element styles the builder reads for
// element n with style cs (fl: its ::first-line style when it applies).
func readPseudo(r *style.Resolver, n *dom.Node, cs, fl *css.ComputedStyle) pseudoSnap {
	p := pseudoSnap{r.PseudoBox(n, css.PseudoBefore), r.PseudoBox(n, css.PseudoAfter),
		r.PseudoBox(n, css.PseudoFirstLetter), nil, fl}
	if cs.Display.ListItem {
		p[3] = r.PseudoStyle(n, css.PseudoMarker)
	}
	if ox, oy := cs.OverflowX, cs.OverflowY; ox == css.OverflowAuto || ox == css.OverflowScroll || oy == css.OverflowAuto || oy == css.OverflowScroll {
		p[5] = r.PseudoBox(n, css.PseudoScrollbar)
	}
	return p
}

// pseudoMatch reports whether the pseudo-element styles of n are those
// recorded in snap (nil: none).
func pseudoMatch(r *style.Resolver, n *dom.Node, cs, fl *css.ComputedStyle, snap *pseudoSnap) bool {
	p := readPseudo(r, n, cs, fl)
	if snap == nil {
		return p == pseudoSnap{}
	}
	return p == *snap
}

// replDOM returns the DOM content (other than the element's attributes) a
// replaced element's natural size depends on: the option labels of a
// select, length-prefixed (compared exactly by replEq).
func replDOM(n *dom.Node, k replKind) string {
	if k != replSelect {
		return ""
	}
	var b []byte
	for i, o := range n.Options() {
		if i > 4096 {
			b = append(b, "\xff\xff"...) // more than recorded: never equal to a shorter list
			break
		}
		t := o.OptionText()
		b = strconv.AppendInt(b, int64(len(t)), 10)
		b = append(b, ':')
		b = append(b, t...)
	}
	return string(b)
}

// incrSigs records what the carry-over compares of element n's box b
// beyond its style: attributes, and the ::first-line style it gives its
// first line (firstLineStyle reads it during layout); for the element's
// principal box also what the builder's subtree reuse compares
// (prebuild): pseudo-element styles and flat-tree children.
func (bd *builder) incrSigs(b *Box, n *dom.Node) {
	var ob *Box // the previous tree's box of n (its snapshots may still hold)
	if p := bd.t.pre; p != nil {
		if x := p.idx[n]; x != nil && x.Node == n {
			ob = x
		}
	}
	s := &bd.snaps
	switch {
	case s.lastN == n:
		b.attrs = s.lastAttrs
	case ob != nil && attrsMatch(n, ob.attrs):
		b.attrs = ob.attrs
	default:
		b.attrs = s.snapAttrs(n)
	}
	s.lastN, s.lastAttrs = n, b.attrs
	b.src = b.Style
	if bd.r != nil {
		if ps := bd.r.PseudoBox(n, css.PseudoFirstLine); ps != nil {
			b.setFLStyle(ps)
		}
		if b.Style != nil && b.Style == bd.r.Style(n) {
			// the element's principal box: what the builder's reuse
			// of its subtree compares (prebuild)
			p := readPseudo(bd.r, n, b.Style, b.flStyle())
			switch {
			case p == pseudoSnap{}:
				b.pse = nil
			case ob != nil && ob.pse != nil && *ob.pse == p:
				b.pse = ob.pse
			default:
				b.pse = &p
			}
			if ob != nil && kidsMatch(n, ob.kids) {
				b.kids = ob.kids
			} else {
				b.kids = s.snapKids(n)
			}
		}
	}
}

// sameFL compares recorded ::first-line styles.
func sameFL(a, b *css.ComputedStyle) bool {
	return a == b || a != nil && b != nil && css.DiffStyles(a, b) == 0
}

// propClones memoizes the root and body styles of overflow propagation
// (propagateOverflow) by their sources, so that they keep their pointers
// from one layout to the next while the sources do.
type propClones struct {
	root, body, rs, nb *css.ComputedStyle
}

// propagated returns the root style cs with the body's overflow and the
// body style bs with overflow: visible.
func (bd *builder) propagated(cs, bs *css.ComputedStyle) (rs, nb *css.ComputedStyle) {
	if t := bd.t; t != nil {
		for _, p := range [2]propClones{t.prop, t.prevProp} {
			if p.root == cs && p.body == bs && p.rs != nil {
				t.prop = p
				return p.rs, p.nb
			}
		}
	}
	rs = cs.Clone()
	rs.OverflowX, rs.OverflowY = bs.OverflowX, bs.OverflowY
	nb = bs.Clone()
	nb.OverflowX, nb.OverflowY = css.OverflowVisible, css.OverflowVisible
	if t := bd.t; t != nil {
		t.prop = propClones{cs, bs, rs, nb}
	}
	return rs, nb
}

// anonKey identifies an anonymous box style: anonStyle(parent, d).
type anonKey struct {
	parent *css.ComputedStyle
	d      css.Display
}

// anonStyle is anonStyle memoized per tree (and carried over from the
// previous tree), so that anonymous boxes of an unchanged parent keep
// their style pointer and compare equal cheaply. The result must not be
// modified.
func (bd *builder) anonStyle(parent *css.ComputedStyle, d css.Display) *css.ComputedStyle {
	t := bd.t
	if t == nil || parent == nil {
		return anonStyle(parent, d)
	}
	k := anonKey{parent, d}
	if s := t.anon[k]; s != nil {
		return s
	}
	s := t.prevAnon[k]
	if s == nil {
		s = anonStyle(parent, d)
	}
	if t.anon == nil {
		t.anon = map[anonKey]*css.ComputedStyle{}
	}
	if len(t.anon) < 1<<20 {
		t.anon[k] = s
	}
	return s
}

// noLayoutKids reports boxes with children that layout never positions
// (they must not keep geometry from an earlier layout).
func noLayoutKids(b *Box) bool {
	switch b.kind {
	case kindCol:
		return len(b.Kids) > 0
	case kindColGroup:
		for _, k := range b.Kids {
			if k.kind != kindCol {
				return true
			}
		}
	}
	return false
}

// swapStyles gives the boxes of carried subtree ob the styles of the
// equal new subtree nb where they differ (paint level only), and records
// the owners of the line boxes whose fragments refer to the old styles.
func (c *carrier) swapStyles(nb, ob *Box, depth int) {
	if c.t.keepPass == c.pass {
		// a box of a kept subtree whose descendants the whole-tree
		// passes may visit (keptTree, keptStyles): the subtrees below
		// boxes without style changes are kept as they were
		ob.kept, ob.sdiff = c.pass, nb.sdiff
	}
	if nb.Style != ob.Style {
		if c.swap == nil {
			c.swap = map[*css.ComputedStyle]*css.ComputedStyle{}
			c.roots = map[*Box]bool{}
		}
		c.swap[ob.Style] = nb.Style
		c.swapped = append(c.swapped, swapRec{b: ob, old: ob.Style})
		ob.Style = nb.Style
		ob.src = nb.src
		// the fragments of ob are in the lines of its IFC root (inline
		// boxes, text, atomic inlines), and in its own (block
		// containers, outside markers)
		r := ob.Parent
		for n := 0; r != nil && n < maxBoxDepth+16 && r.kind == kindInline; n++ {
			r = r.Parent
		}
		if r != nil {
			c.roots[r] = true
		}
		c.roots[ob] = true
	}
	if !nb.sdiff || depth > maxBoxDepth+16 {
		return
	}
	for i, k := range nb.Kids {
		if i < len(ob.Kids) {
			c.swapStyles(k, ob.Kids[i], depth+1)
		}
	}
	if nb.marker() != nil && ob.marker() != nil {
		c.swapStyles(nb.marker(), ob.marker(), depth+1)
	}
}

// patch replaces the swapped styles in the line fragments and inline
// items of the recorded roots. Fragments styled for ::first-line hold
// derived styles: such roots are laid out again instead.
func (c *carrier) patch() {
	for r := range c.roots {
		if r.ifc != nil && c.t.r != nil {
			if fl, _ := (&lctx{r: c.t.r}).firstLineStyle(r); fl != nil {
				invalidateUp(r)
			}
		}
		for _, ln := range r.lines {
			for _, fr := range ln.frags {
				if s := c.swap[fr.style]; s != nil {
					fr.style = s
				}
			}
		}
		if d := r.ifc; d != nil {
			for i := range d.items {
				if s := c.swap[d.items[i].style]; s != nil {
					d.items[i].style = s
				}
			}
			for i := range d.base {
				if s := c.swap[d.base[i].style]; s != nil {
					d.base[i].style = s
				}
			}
		}
	}
}

// lazyDisplayList prepares the display list of a new layout: the spatial
// and clip nodes and the absolute positions of the boxes, which geometry
// queries read, now; the items, which only painting and hit testing read,
// on first use (displayList). A script that changes styles and reads
// geometry in a loop (forced layouts) then never builds them.
func (t *Tree) lazyDisplayList() {
	if t.Root == nil {
		t.buildDisplayList()
		t.dlLazy = false
		return
	}
	db := t.newDLBuilder()
	db.assign()
	t.dlLazy = true
}

// displayList returns the display list, building it when needed.
func (t *Tree) displayList() *displayList {
	if t.dlLazy {
		t.dlLazy = false
		func() {
			defer func() {
				if e := recover(); e != nil {
					t.dl = nil // never propagate a panic from layout
				}
			}()
			t.buildDisplayList()
		}()
	}
	return t.dl
}

// ReuseStats reports what the layout of t reused: subtrees carried over
// from the previous tree (of which the builder did not build reused
// ones again), and layouts answered from the layout cache.
func (t *Tree) ReuseStats() (carried, reused, hits int) {
	if t == nil {
		return 0, 0, 0
	}
	if t.lc != nil {
		hits = t.lc.hits
	}
	return t.carried, t.reused, hits
}

// ---------------------------------------------------------------------------
// skipping unchanged subtrees in the whole-tree passes

// keptTree reports whether b is the root of an old subtree that the
// current layout pass placed in the new tree unchanged in structure (box
// tree shape and layout-level styles; paint-level styles may differ, see
// keptStyles). Data that depends only on that (subStats, the index of
// boxes, writing modes) is still valid for the whole subtree.
func (t *Tree) keptTree(b *Box) bool {
	return t.keepPass != 0 && b.kept == t.keepPass
}

// keptStyles is keptTree with unchanged styles too.
func (t *Tree) keptStyles(b *Box) bool {
	return t.keptTree(b) && !b.sdiff
}

// cleanRoot reports whether the subtree of b is unchanged in geometry by
// the current layout pass (Tree.geo; 0: unknown, never): b's recorded
// layout (its layout cache entry) was made in an earlier pass and is
// still valid (it was answered from the cache, or an ancestor's was, or
// a measurement memo kept the subtree as it was; touchUp invalidates the
// entry when something lays out or moves one of its descendants, and
// boxes that freshKids reset are either laid out again or cleared), no
// absolutely positioned descendant escapes to a containing block outside
// (it may have been placed again), and no style in it was swapped since
// its overflow was computed (swapAt, ovSeq). b's own position may have changed. Per-box results computed
// from the geometry of the subtree (overflow, scroll sizes, scrollbar
// gutters) are still valid for its descendants.
func (t *Tree) cleanRoot(b *Box) bool {
	e := b.lc
	pass := t.geo
	return pass != 0 && e != nil && e.valid && e.made != pass && len(e.esc) == 0 && b.inLay == 0 &&
		b.swapAt <= b.ovSeq
}
