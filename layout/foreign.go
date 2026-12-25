package layout

import (
	"fmt"
	"math"
	"runtime/debug"
	"sync"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/resource"
	"browser/style"
	"browser/svg"
)

// SVG <foreignObject> (SVG 2 §15.2). Package svg cannot import layout, so
// it renders and hit-tests foreignObject content through the hook
// variables svg.RenderForeignObject and svg.HitTestForeignObject, which
// InstallSVGHooks points at PaintForeignObject and HitTestForeignObject.
//
// The children of a foreignObject are laid out as their own Tree whose
// root box is the foreignObject itself, with its inherited properties and
// initial non-inherited ones (display: block, width × height = the
// foreignObject box), against a "viewport" of the box size: it is a
// stacking context and the containing block of absolutely and fixed
// positioned descendants. The main document's box tree never contains
// these children (the <svg> is replaced content).

// InstallSVGHooks wires package svg's foreignObject hooks to layout, and
// layout's inline SVG hit testing to svg.HitTestWith.
func InstallSVGHooks() {
	svg.RenderForeignObject = PaintForeignObject
	svg.HitTestForeignObject = HitTestForeignObject
	SVGHitTestWith = svg.HitTestWith
}

// SVGHitTestWith, when set, replaces SVGHitTest with a variant that gets
// the tree's resource provider: foreignObject content inside the <svg> is
// then hit-tested on the same cached layout as painted (same fonts and
// images) instead of being laid out again without resources.
var SVGHitTestWith func(root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect, p geom.Point) *dom.Node

// svgHitTest hit-tests the inline <svg> root at p (viewport coordinates).
func (t *Tree) svgHitTest(root *dom.Node, viewport geom.Rect, p geom.Point) *dom.Node {
	if SVGHitTestWith != nil {
		return SVGHitTestWith(root, t.r, t.res, viewport, p)
	}
	return SVGHitTest(root, t.r, viewport, p)
}

// PaintForeignObject lays out the children of fo (an SVG <foreignObject>)
// as an independent block formatting context whose containing block is
// box.W()×box.H() CSS px and paints it with its top-left corner at
// box.Min, under c's current transform (which may scale, rotate or skew).
// The overflow clip and fo's opacity/filter/clip/mask are applied by svg.
// Styles come from r; res is the document's resource provider.
func PaintForeignObject(c *gfx.Canvas, fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect) {
	if c == nil || !foreignArgsOK(fo, r, box) {
		return
	}
	fc := foreignCacheOf(fo)
	d := fc.depth.Add(1)
	if d > maxForeignDepth {
		fc.depth.Add(-1)
		return
	}
	defer fc.depth.Add(-1)
	if d == 1 {
		fc.nestedCalls.Store(0)
	} else if fc.nestedCalls.Add(1) > maxForeignNestedCalls {
		return
	}
	defer func() { _ = recover() }()
	e := acquireForeign(fo, r, res, box)
	if e == nil {
		return
	}
	defer e.mu.Unlock()
	t := e.tree
	if t == nil {
		return
	}
	saved := c.Transform()
	c.Save()
	defer func() {
		c.Restore()
		c.SetTransform(saved)
	}()
	c.SetTransform(saved.Mul(geom.Translate(box.Min.X, box.Min.Y)))
	if bg := e.bg; !bg.IsTransparent() {
		c.FillRect(geom.RectXYWH(0, 0, box.W(), box.H()), solid(bg))
	}
	t.Paint(c, geom.Rect{})
}

// HitTestForeignObject returns the deepest node under p (in box's
// coordinate space) among fo's laid-out children: an element, or the
// parent element of a text node (fo itself for text directly inside it).
// It returns nil when nothing but the foreignObject's own area is hit. It
// is pointer-events and visibility aware, like Tree.HitTest; nodes inside
// a nested inline <svg> come from the SVG hit test hook.
func HitTestForeignObject(fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect, p geom.Point) (hit *dom.Node) {
	if !foreignArgsOK(fo, r, box) || !finite(p.X) || !finite(p.Y) {
		return nil
	}
	fc := foreignCacheOf(fo)
	d := fc.depth.Add(1)
	if d > maxForeignDepth {
		fc.depth.Add(-1)
		return nil
	}
	defer fc.depth.Add(-1)
	if d == 1 {
		fc.nestedCalls.Store(0)
	} else if fc.nestedCalls.Add(1) > maxForeignNestedCalls {
		return nil
	}
	defer func() {
		if recover() != nil {
			hit = nil
		}
	}()
	e := acquireForeign(fo, r, res, box)
	if e == nil {
		return nil
	}
	defer e.mu.Unlock()
	t := e.tree
	if t == nil || t.Root == nil {
		return nil
	}
	b, _, inner := t.hitBox(p.X-box.Min.X, p.Y-box.Min.Y)
	if inner != nil {
		return inner
	}
	if b == nil || b == t.Root {
		return nil
	}
	return nodeOf(b)
}

func foreignArgsOK(fo *dom.Node, r *style.Resolver, box geom.Rect) bool {
	if fo == nil || r == nil || fo.Type != dom.ElementNode || fo.OwnerDocument == nil {
		return false
	}
	w, h := box.W(), box.H()
	return finiteRect(box) && w > 0 && h > 0 && w <= 1e6 && h <= 1e6
}

// ---------------------------------------------------------------------------
// cache

// maxForeignDepth bounds nested foreignObject → svg → foreignObject
// rendering (each level recurses on the Go stack).
const maxForeignDepth = 8

// maxForeignNestedCalls caps total nested (depth > 1) foreignObject
// visits within one top-level foreignObject paint/hit-test, stopping
// exponential fan-out via <foreignObject><svg><use .../></svg></foreignObject>.
const maxForeignNestedCalls = 256

// foreignCacheMax bounds the number of cached foreignObject trees per
// document. Chat apps wrap every avatar and server icon in a
// foreignObject (often over a hundred on screen): a smaller cache would
// lay all of them out again on every frame (LRU thrashing).
const foreignCacheMax = 256

// maxPendingImages bounds the images re-checked per cache validation.
const maxPendingImages = 64

// foreignCacheT holds the cached foreignObject trees and recursion budgets
// of one document (dom.Document.Attached). Per-document budgets prevent
// concurrent tabs from colliding on depth or nested-call limits.
type foreignCacheT struct {
	mu          sync.Mutex
	m           map[*dom.Node]*foreignEntry
	tick        uint64
	depth       atomic.Int32
	nestedCalls atomic.Int64
}

type foreignCacheID struct{}

var noDocForeign foreignCacheT // nodes without an owner document

func foreignCacheOf(n *dom.Node) *foreignCacheT {
	if n.OwnerDocument == nil {
		return &noDocForeign
	}
	return n.OwnerDocument.Attached(foreignCacheID{}, func() any { return &foreignCacheT{} }).(*foreignCacheT)
}

// foreignKey identifies the inputs of a cached foreignObject layout.
type foreignKey struct {
	ver     uint64             // fo.OwnerDocument.Version
	r       *style.Resolver    // resolver
	cs      *css.ComputedStyle // r.Style(fo): replaced on every style invalidation
	w, h    float64            // box size
	fonts   *text.FontDB
	fontGen uint64
}

type styleRef struct {
	n  *dom.Node
	cs *css.ComputedStyle
}

type pendingImage struct {
	n   *dom.Node
	url string
}

// foreignEntry is a cached foreignObject layout. mu is held while the tree
// is (re)built, painted or hit-tested.
type foreignEntry struct {
	mu      sync.Mutex
	key     foreignKey
	res     resource.Provider
	styles  []styleRef     // element styles the layout used
	pending []pendingImage // images not available at layout time
	tree    *Tree
	bg      css.Color // fo's background color
	used    uint64
}

// acquireForeign returns the locked cache entry for fo, laid out for the
// current inputs, or nil when the entry is busy (re-entrant use).
func acquireForeign(fo *dom.Node, r *style.Resolver, res resource.Provider, box geom.Rect) *foreignEntry {
	if res == nil {
		res = resource.Null{}
	}
	cs := r.Style(fo)
	if cs == nil {
		return nil
	}
	fonts := res.Fonts()
	if fonts == nil {
		fonts = resource.Null{}.Fonts()
	}
	key := foreignKey{ver: fo.OwnerDocument.Version, r: r, cs: cs, w: box.W(), h: box.H(), fonts: fonts, fontGen: fonts.Generation()}

	fc := foreignCacheOf(fo)
	fc.mu.Lock()
	if fc.m == nil {
		fc.m = map[*dom.Node]*foreignEntry{}
	}
	e := fc.m[fo]
	if e == nil {
		if len(fc.m) >= foreignCacheMax {
			// evict the least recently used entry
			var victim *dom.Node
			oldest := uint64(math.MaxUint64)
			for n, x := range fc.m {
				if x.used < oldest {
					victim, oldest = n, x.used
				}
			}
			delete(fc.m, victim)
		}
		e = &foreignEntry{}
		fc.m[fo] = e
	}
	fc.tick++
	e.used = fc.tick
	fc.mu.Unlock()

	if !e.mu.TryLock() {
		return nil
	}
	done := false
	defer func() {
		if !done { // panicking: leave the entry invalid and unlocked
			e.tree = nil
			e.mu.Unlock()
		}
	}()
	if e.tree == nil || e.key != key || !sameProvider(e.res, res) || !e.valid(r, res) {
		e.tree, e.styles, e.pending = nil, nil, nil
		e.key, e.res, e.bg = key, res, cs.BackgroundColor
		e.tree, e.styles, e.pending = layoutForeign(fo, r, res, cs, key.w, key.h)
	}
	done = true
	return e
}

// valid reports whether the element styles and image availability the
// cached layout depended on are unchanged.
func (e *foreignEntry) valid(r *style.Resolver, res resource.Provider) bool {
	for _, s := range e.styles {
		if r.Style(s.n) != s.cs {
			return false
		}
	}
	for _, p := range e.pending {
		if img, doc, ok := elementImage(res, p.n); ok {
			if img != nil || doc != nil {
				return false
			}
			continue
		}
		if img, ok := res.Image(p.n, p.url); ok && img != nil {
			return false
		}
	}
	return true
}

// sameProvider compares providers (interface values whose dynamic type
// may not be comparable).
func sameProvider(a, b resource.Provider) (eq bool) {
	defer func() {
		if recover() != nil {
			eq = false
		}
	}()
	return a == b
}

// layoutForeign lays out fo's children as a root of size w×h. It never
// panics.
func layoutForeign(fo *dom.Node, r *style.Resolver, res resource.Provider, cs *css.ComputedStyle, w, h float64) (t *Tree, styles []styleRef, pending []pendingImage) {
	t = &Tree{doc: fo.OwnerDocument, r: r, res: res, vp: Viewport{W: w, H: h, DPR: 1}, boxOf: map[*dom.Node]*Box{}}
	rs := foreignRootStyle(cs, w, h)
	t.buildRoot = func(bd *builder) *Box {
		root := bd.elementBox(fo, rs, nil)
		if root == nil {
			return nil
		}
		root.inline = false
		styles, pending = foreignDeps(root, r)
		return root
	}
	defer func() {
		if e := recover(); e != nil {
			t.err = fmt.Errorf("foreignObject layout panic: %v\n%s", e, debug.Stack())
			t.dl = nil
			if t.Root != nil {
				func() {
					defer func() { _ = recover() }()
					t.buildDisplayList()
				}()
			}
		}
	}()
	// As in Layout: overflow: auto boxes that turn out to overflow get
	// scrollbar gutters in another pass.
	t.gutters = map[*dom.Node]uint8{}
	for pass := 0; pass < 3; pass++ {
		t.layoutPass(true)
		if t.Root == nil || !t.collectGutters() {
			break
		}
	}
	t.buildDisplayList()
	return t, styles, pending
}

// foreignRootStyle is the style of the root box standing for fo: fo's
// inherited properties with initial non-inherited ones (fo's transform,
// opacity, filters, clipping and masking are applied by svg), a block of
// exactly w×h with no viewport scrollbars.
func foreignRootStyle(cs *css.ComputedStyle, w, h float64) *css.ComputedStyle {
	s := anonStyle(cs, css.DisplayBlock)
	s.Width = css.Px(w)
	s.Height = css.Px(h)
	s.ScrollbarWidth = css.ScrollbarWidthNone
	return s
}

// foreignDeps records the computed style of every element with a box under
// root, and the images that were not available.
func foreignDeps(root *Box, r *style.Resolver) (styles []styleRef, pending []pendingImage) {
	seen := map[*dom.Node]bool{}
	walkBoxes(root, func(b *Box) bool {
		if b == root || b.Node == nil {
			return true
		}
		if b.repl != nil && b.repl.kind == replImage && b.repl.img == nil && b.repl.svgDoc == nil && b.repl.url != "" && len(pending) < maxPendingImages {
			pending = append(pending, pendingImage{b.Node, b.repl.url})
		}
		if b.Node.Type == dom.ElementNode && !seen[b.Node] {
			seen[b.Node] = true
			if s := r.Style(b.Node); s != nil {
				styles = append(styles, styleRef{b.Node, s})
			}
		}
		return true
	})
	return styles, pending
}
