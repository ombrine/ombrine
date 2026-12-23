// Package layout implements the CSS box model: box tree generation, block,
// inline, float and positioned layout, flex/grid/table (via the layout/flex,
// layout/grid and layout/table packages), replaced elements, form controls,
// a display list with CSS 2.1 Appendix E painting order, scrolling and
// geometry queries (hit testing, client rects, offsets).
package layout

import (
	"fmt"
	"image"
	"math"
	"runtime/debug"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/resource"
	"browser/style"
)

// Viewport is the initial containing block size in CSS px and the device
// pixel ratio.
type Viewport struct {
	W, H float64
	DPR  float64
	// NoScrollbars: the viewport of a frame with scrolling="no" shows no
	// scrollbars (none painted, no space reserved)
	NoScrollbars bool
}

// Tree is the result of laying out a document.
type Tree struct {
	Root *Box
	doc  *dom.Document
	r    *style.Resolver
	res  resource.Provider
	vp   Viewport

	boxOf map[*dom.Node]*Box // principal box per node

	dl      *displayList
	scrollX float64 // viewport scroll
	scrollY float64
	docW    float64
	docH    float64

	lc       *lctx // fonts for painting
	paintGen int
	err      error // internal error recovered during layout/paint (for tests)

	vsb     float64             // width reserved for the viewport's vertical scrollbar
	gutters map[*dom.Node]uint8 // overflow:auto boxes that need scrollbar gutters (1: vertical, 2: horizontal)

	svgCache      map[svgRasterKey]*image.RGBA // rasterized SVG CSS images
	svgCacheBytes int

	// Selection, when set, is highlighted by Paint (::selection colors).
	Selection *Selection

	// tiled paint cache support (bands.go)
	split       splitInfo
	styleHashes map[*css.ComputedStyle]uint64
	nonce       uint64

	textMaps map[*Box]*textMap // text offset maps (selection queries)
	order    map[*dom.Node]int // DOM preorder index (selection queries)
	orderVer uint64

	// buildRoot, when set, replaces buildTree(doc) in layoutPass (an SVG
	// foreignObject subtree laid out as a root; foreign.go).
	buildRoot func(bd *builder) *Box

	// poll, when set, polls the document's interrupt hook (interrupt.go).
	poll *dom.Poller

	// incremental layout (incremental.go)
	old       *Box               // previous tree's root (first pass of a Relayout)
	oldIdx    map[*dom.Node]*Box // previous tree's principal boxes
	guessed   map[*dom.Node]uint8
	fresh     bool               // never carry boxes (differential test oracle)
	consumed  bool               // boxes were carried into a newer tree
	noReuse   bool               // degraded or abandoned layout: never carried
	langDirty bool               // a lang attribute changed since this layout
	langLeft  map[*dom.Node]bool // nodes removed from a region of another language (NoteMutation)
	quirks    bool
	sbSize    float64 // ScrollbarSize / ThinScrollbarSize of this layout
	sbThin    float64
	anon      map[anonKey]*css.ComputedStyle // memoized anonymous box styles
	prevAnon  map[anonKey]*css.ComputedStyle // the previous tree's
	prop      propClones                     // overflow propagation styles (incremental.go)
	prevProp  propClones                     // the previous tree's
	carried   int                            // subtrees carried (statistics)
	pre       *prebuild                      // subtrees the builder reuses (prebuild.go)
	dlLazy    bool                           // the display list items are still to be built (lazyDisplayList)
	reused    int                            // subtrees the builder reused (statistics)
	hits      int                            // layout cache hits (statistics)
}

// lctx carries per-layout state.
type lctx struct {
	t         *Tree
	r         *style.Resolver
	res       resource.Provider
	fonts     *text.FontDB
	vp        Viewport
	fontLocal map[fontKey]*fontInfo
	fontGen   uint64 // generation of fonts when this layout started
	gen       int
	absq      map[*Box][]*Box // containing block → pending abspos boxes
	fixedq    []*Box
	icb       *Box // root box (initial containing block owner)
	depth     int
	work      int // box layouts performed (bounded by workBudget)
	budget    int
	quirks    bool // quirks-mode document (body/html fill and percentage height quirks)

	clamp *clampState // active -webkit-line-clamp context (lineclamp.go)

	// incremental layout (incremental.go)
	noCache   int    // > 0 inside multicol containers / vertical roots
	degraded  int    // depth limit and work budget fallbacks taken
	hits      int    // layout cache hits
	absLog    []*Box // abspos registrations in order
	pend      []*Box // measurements answered from an earlier layout
	resetList []*Box // boxes freshKids reset
	replayed  []*Box // escaping abspos boxes replayed (replayEsc)
	active    []int  // pend marks of the layouts in progress
	pass      uint32 // unique id of this layout pass
}

var lpassSeq atomic.Uint32

// overBudget reports whether layout has done so much work that it must
// switch to approximations (memoized results) to guarantee termination.
func (l *lctx) overBudget() bool { return l.work > l.budget }

const maxLayoutDepth = 900

// Layout lays out doc for the viewport vp. It never panics: on an internal
// error it returns a tree with whatever was laid out (possibly empty).
func Layout(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) (t *Tree) {
	return layoutWith(doc, r, res, vp, nil, nil, false)
}

// layoutWith is Layout reusing prev (Relayout) or starting from the
// scrollbar guess g (prev's, for the differential tests). fresh disables
// all reuse, also between the passes of this layout.
func layoutWith(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport, prev *Tree, g *layoutGuess, fresh bool) (t *Tree) {
	if res == nil {
		res = resource.Null{}
	}
	vp.W = clampVP(vp.W, 800)
	vp.H = clampVP(vp.H, 600)
	if !(vp.DPR > 0) || vp.DPR > 16 {
		vp.DPR = 1
	}
	t = &Tree{doc: doc, r: r, res: res, vp: vp, boxOf: map[*dom.Node]*Box{}, sbSize: ScrollbarSize, sbThin: ThinScrollbarSize}
	if doc == nil || r == nil {
		return t
	}
	t.quirks = doc.Mode == dom.Quirks
	t.fresh = fresh
	if prev != nil && !fresh {
		if prev.reusable(doc, r, res, vp) {
			t.old, t.oldIdx = prev.Root, prev.boxOf
			t.svgCache, t.svgCacheBytes = prev.svgCache, prev.svgCacheBytes
			t.prevAnon, t.prevProp = prev.anon, prev.prop
			prev.consumed = true
		}
		if g == nil {
			g = prev.guess()
		}
	}
	tr := t
	tr.initPoll(doc)
	defer func() {
		if e := recover(); e != nil {
			tr.noReuse = true
			if tr.interrupted(e) {
				t = nil // abandoned: the caller keeps its previous tree
				if prev != nil && prev.consumed {
					prev.noReuse = true // its boxes may be half laid out
				}
			} else {
				// never propagate a panic from layout; keep a usable tree
				tr.poll = nil
				tr.err = fmt.Errorf("layout panic: %v\n%s", e, debug.Stack())
				tr.dl = nil
				if tr.Root != nil {
					func() {
						defer func() { _ = recover() }()
						tr.buildDisplayList()
					}()
				}
			}
		}
		tr.poll = nil // queries on the finished tree must never poll
	}()
	// Classic (space-reserving) scrollbars need a second pass when an
	// overflow: auto container turns out to overflow, or when the guess
	// for the viewport scrollbar was wrong.
	t.gutters = map[*dom.Node]uint8{}
	vsbKnown := false
	if g != nil {
		// start from the previous layout's scrollbars (Relayout); guessed
		// gutters that turn out unneeded are dropped below
		t.guessed = make(map[*dom.Node]uint8, len(g.gutters))
		for n, v := range g.gutters {
			t.gutters[n] = v
			t.guessed[n] = v
		}
	}
	cqPasses := 0
	prunes := 0
	for pass := 0; pass < 3; pass++ {
		if g != nil && pass == 0 {
			t.vsb = g.vsb
			t.layoutPass(true)
		} else {
			t.layoutPass(vsbKnown)
		}
		if t.Root == nil {
			if t.interrupted(nil) {
				return nil
			}
			return t
		}
		// container query sizes changed: restyle and lay out again (does
		// not count against the scrollbar passes; container.go)
		if cqPasses < maxContainerPasses && t.containerPass() {
			cqPasses++
			pass--
			continue
		}
		redo := false
		if sb := t.viewportScrollbarSize(); sb > 0 {
			need := t.docH > vp.H+0.5 && t.Root.Style.OverflowY != css.OverflowHidden && t.Root.Style.OverflowY != css.OverflowClip
			if t.Root.Style.OverflowY == css.OverflowScroll {
				need = true
			}
			if need != (t.vsb > 0) && !vsbKnown {
				if need {
					t.vsb = sb
				} else {
					t.vsb = 0
				}
				vsbKnown = true
				redo = true
			}
		}
		if t.collectGutters() {
			redo = true
		}
		if !redo && prunes < 2 && t.pruneGutters() {
			// a guessed gutter is not needed: lay out again without it
			prunes++
			pass--
			redo = true
		}
		if !redo {
			break
		}
	}
	if t.lc != nil && t.lc.degraded > 0 {
		t.noReuse = true
	}
	if prev != nil {
		t.lazyDisplayList() // incremental.go: the items are built on first use
	} else {
		t.buildDisplayList()
	}
	if t.interrupted(nil) {
		return nil
	}
	return t
}

// layoutPass builds the box tree and lays it out once. When the viewport
// scrollbar is not known yet, it is guessed from the document size.
func (t *Tree) layoutPass(vsbKnown bool) {
	// the boxes of the previous pass (or of the previous tree) are
	// carried into this one where nothing changed (incremental.go)
	old, oldIdx := t.Root, t.boxOf
	if old == nil {
		old, oldIdx = t.old, t.oldIdx
	}
	t.old, t.oldIdx = nil, nil
	if t.fresh || t.noReuse || t.lc != nil && t.lc.degraded > 0 {
		old = nil
	}
	t.Root, t.boxOf, t.dl, t.textMaps = nil, map[*dom.Node]*Box{}, nil, nil
	t.tick()
	t.pre = nil
	if old != nil && t.buildRoot == nil {
		t.pre = t.prepareReuse(old, oldIdx) // prebuild.go
	}
	vp := t.vp
	bd := &builder{t: t, r: t.r}
	var root *Box
	if t.buildRoot != nil {
		root = t.buildRoot(bd)
	} else {
		root = bd.buildTree(t.doc)
	}
	if root != nil && old != nil && t.buildRoot == nil {
		root = t.carry(root, old, oldIdx)
	}
	if t.pre != nil {
		t.reused += len(t.pre.roots)
		t.pre = nil
	}
	t.Root = root
	if root == nil {
		t.docW, t.docH = vp.W, vp.H
		return
	}
	t.logicalizeVertical(root)
	if !vsbKnown {
		t.vsb = 0
		if bd.nboxes > 400 || root.Style.OverflowY == css.OverflowScroll {
			t.vsb = t.viewportScrollbarSize() // most large documents overflow
		}
	}
	t.indexBoxes()
	t.prefetchImages()
	lvp := vp
	lvp.W = math.Max(0, vp.W-t.vsb)
	l := &lctx{t: t, r: t.r, res: t.res, fonts: t.res.Fonts(), vp: lvp, fontLocal: map[fontKey]*fontInfo{}, gen: 1, absq: map[*Box][]*Box{}, icb: root}
	l.quirks = t.doc != nil && t.doc.Mode == dom.Quirks
	l.budget = 64*bd.nboxes + 100000
	if l.fonts == nil {
		l.fonts = resource.Null{}.Fonts()
	}
	l.fontGen = l.fonts.Generation()
	l.pass = lpassSeq.Add(1)
	t.lc = l
	l.layoutRoot(root)
	l.settlePending(0)
	l.clearUnlaid()
	t.computeOverflow()
	subStats(root, 0) // prebuild.go
}

func clampVP(v, def float64) float64 {
	if !(v > 0) || math.IsInf(v, 0) {
		return def
	}
	if v > 1e6 {
		return 1e6
	}
	return v
}

// indexBoxes records the principal box of every node (first box in tree
// order that is not a pseudo-element box).
func (t *Tree) indexBoxes() {
	walkBoxes(t.Root, func(b *Box) bool {
		t.tick()
		if b.Node != nil && b.pseudo == css.PseudoNone {
			if _, ok := t.boxOf[b.Node]; !ok {
				t.boxOf[b.Node] = b
			}
		}
		return true
	})
}

// walkBoxes visits b and its descendants in pre-order (iteratively).
// fn returns false to skip a box's children. Outside markers are visited
// after their list item.
func walkBoxes(b *Box, fn func(*Box) bool) {
	if b == nil {
		return
	}
	stack := []*Box{b}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !fn(x) {
			continue
		}
		for i := len(x.Kids) - 1; i >= 0; i-- {
			stack = append(stack, x.Kids[i])
		}
		if x.marker != nil {
			stack = append(stack, x.marker)
		}
	}
}

// layoutRoot lays out the root element box against the initial containing
// block.
func (l *lctx) layoutRoot(root *Box) {
	cbW, cbH := l.vp.W, l.vp.H
	l.resolveEdges(root, cbW)
	root.W = l.blockWidth(root, cbW, cbW)
	f := &bfc{}
	res := l.layoutInside(root, f, 0, 0, cbH, -1)
	root.X = root.margin.Left
	root.Y = root.margin.Top
	_ = res
	// the root's margins do not collapse with anything
	l.layoutAbsFor(nil) // initial containing block
}

// DocumentSize returns the scrollable size of the document (at least the
// viewport size).
func (t *Tree) DocumentSize() (w, h float64) {
	if t == nil {
		return 0, 0
	}
	return t.docW, t.docH
}

// Viewport returns the viewport used for layout.
func (t *Tree) Viewport() Viewport { return t.vp }

// BoxOf returns the principal box of node n (nil if it generates none).
func (t *Tree) BoxOf(n *dom.Node) *Box {
	if t == nil {
		return nil
	}
	return t.boxOf[n]
}
