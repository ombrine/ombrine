// Package layout implements the CSS box model: box tree generation, block,
// inline, float and positioned layout, flex/grid/table (via the layout/flex,
// layout/grid and layout/table packages), replaced elements, form controls,
// a display list with CSS 2.1 Appendix E painting order, scrolling and
// geometry queries (hit testing, client rects, offsets).
package layout

import (
	"fmt"
	"image"
	"maps"
	"math"
	"runtime/debug"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/layout/fc"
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
	// ClassicScrollbars lays this viewport out with the default classic
	// scrollbar sizes (15px, thin 11px) even when ScrollbarSize and
	// ThinScrollbarSize were zeroed for the process (oracle runs compare
	// scrollbars of single cases this way).
	ClassicScrollbars bool
	// OverlayScrollbars: the scroll containers of this layout have
	// mobile overlay scrollbars, as in Chrome for Android: no space
	// reserved and none painted (custom ::-webkit-scrollbar styles
	// included). Takes precedence over ClassicScrollbars.
	OverlayScrollbars bool
}

// Tree is the result of laying out a document.
type Tree struct {
	Root *Box
	doc  *dom.Document
	r    *style.Resolver
	res  resource.Provider
	vp   Viewport

	boxOf map[*dom.Node]*Box // principal box per node

	backdrops map[*dom.Node]*Box // ::backdrop boxes of the top layer (toplayer.go)

	dl      *displayList
	scrollX float64 // viewport scroll
	scrollY float64
	docW    float64
	docH    float64
	ovEsc   []ovEscape // computeOverflow: escaped abspos overflow awaiting its containing block

	anchorMem *anchorMem // last successful position options (anchor.go), shared along the lineage
	anchored  bool       // an anchor-positioned box was laid out in this tree's lineage (RestylePaint)

	lc       *lctx // fonts for painting
	paintGen int
	err      error // internal error recovered during layout/paint (for tests)

	outer foreignOuter // during foreignObject queries: maps this tree's document coordinates into the host document's (foreignquery.go)

	vsb     float64             // width reserved for the viewport's vertical scrollbar
	vsbp    *sbParts            // the viewport's custom scrollbar styles (display list build; webkitscrollbar.go)
	gutters map[*dom.Node]uint8 // overflow:auto boxes that need scrollbar gutters (1: vertical, 2: horizontal)

	svgCache      map[svgRasterKey]*image.RGBA // rasterized SVG CSS images
	svgCacheBytes int

	// grid memory (gridmem.go): estimated bytes the grid containers'
	// track data keeps alive, and the pass that last recounted it
	gridBytes   int
	gridRecount uint32

	// Selection, when set, is highlighted by Paint (::selection colors).
	Selection *Selection

	// Highlights, when set, are painted as find-in-page matches (find.go):
	// sorted in document order, not overlapping. HighlightGen must change
	// whenever Highlights does (the resolved form is cached per value).
	Highlights   []Highlight
	HighlightGen uint64
	hl           *hlIndex

	// tiled paint cache support (bands.go)
	split       splitInfo
	styleHashes map[*css.ComputedStyle]uint64
	vmemo       [2]*viewMemo // ViewItems, ViewportItems (damage.go)
	bmemo       *bandMemo    // band scans (bandmemo.go)
	splitWhy    string       // SplitFailure (bands.go)
	// oldStyleHashes are the hashes of earlier trees of the lineage, the
	// newest first (read only: styles carry over between layouts, their
	// hashes too). Trees that hashed nothing (layouts forced by script
	// between frames) are skipped, so their next tree keeps the cache.
	oldStyleHashes [2]map[*css.ComputedStyle]uint64
	nonce          uint64

	textMaps map[*Box]*textMap // text offset maps (selection queries)
	order    map[*dom.Node]int // DOM preorder index (selection queries)
	orderVer uint64

	// buildRoot, when set, replaces buildTree(doc) in layoutPass (an SVG
	// foreignObject subtree laid out as a root; foreign.go).
	buildRoot func(bd *builder) *Box

	// poll, when set, polls the document's interrupt hook (interrupt.go).
	poll *dom.Poller

	// incremental layout (incremental.go)
	old      *Box               // previous tree's root (first pass of a Relayout)
	oldIdx   map[*dom.Node]*Box // previous tree's principal boxes
	oldEpoch uint64             // previous tree's epoch
	oldImg   map[*dom.Node]bool // <img> elements whose image changed since the previous tree (NoteImagesChanged)
	imgDirty map[*dom.Node]bool // NoteImagesChanged since this layout
	// fontDirty are the families NoteFontsChanged named since this
	// layout (familyKey), fontNoteGen the font database generation they
	// bring it to; oldFonts is the previous tree's fontDirty (first pass
	// of a Relayout)
	fontDirty   map[string]bool
	fontNoteGen uint64
	oldFonts    map[string]bool
	epoch       uint64   // resolver change epoch the boxes were built at (style.Resolver.ChangeEpoch)
	unrec       uint64   // the document's UnrecordedVersion then (form control state; prebuild.go)
	oldUnrec    uint64   // the previous tree's unrec
	keepPass    uint32   // carry pass of this layout pass (Box.kept; 0: nothing kept)
	geo         uint32   // layout pass whose clean roots the whole-tree passes skip (cleanRoot; 0: none; noPass: RestylePaint)
	ovScroll    bool     // overflowOf changed a scroll size (RestylePaint)
	env         *spEnv   // shared with the trees of the same lineage (display.go)
	rootSp      *spatial // root and fixed spatial nodes of the lineage
	fixedSp     *spatial
	guessed     map[*dom.Node]uint8
	fresh       bool               // never carry boxes (differential test oracle)
	consumed    bool               // boxes were carried into a newer tree
	noReuse     bool               // degraded or abandoned layout: never carried
	langDirty   bool               // a lang attribute changed since this layout
	langLeft    map[*dom.Node]bool // nodes removed from a region of another language (NoteMutation)
	quirks      bool
	sbSize      float64 // ScrollbarSize / ThinScrollbarSize of this layout
	sbThin      float64
	anon        map[anonKey]*css.ComputedStyle // memoized anonymous box styles
	prevAnon    map[anonKey]*css.ComputedStyle // the previous tree's
	prop        propClones                     // overflow propagation styles (incremental.go)
	prevProp    propClones                     // the previous tree's
	carried     int                            // subtrees carried (statistics)
	pre         *prebuild                      // subtrees the builder reuses (prebuild.go)
	dlLazy      bool                           // the display list items are still to be built (lazyDisplayList)
	print       *printState                    // painted for print (paged.go): set by Paginate
	reused      int                            // subtrees the builder reused (statistics)
	hits        int                            // layout cache hits (statistics)
	hix         *hitIndex                      // hit-test index of dl (hitindex.go)
	scrollGen   uint64                         // counts SetScroll calls (HitState)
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
	absIn     map[*Box]*Box   // pending abspos box → the containing block it is queued with (registerAbs)
	tracks    *trackMeter     // tracks of the grid layouts in progress (gridmem.go)
	fixedq    []*Box
	icb       *Box // root box (initial containing block owner)
	depth     int
	work      int // box layouts performed (bounded by workBudget)
	budget    int
	quirks    bool // quirks-mode document (body/html fill and percentage height quirks)

	clamp *clampState // active -webkit-line-clamp context (lineclamp.go)

	anchors *anchorIndex // anchor names and tree order of this pass (anchor.go; built on first use)

	// vertCB, when set during layoutVertical, is the vertical root
	// currently laying out its abspos descendants in logical space, and
	// vertPad is its logical padding.
	vertCB  *Box
	vertPad fc.Edges

	// mmH is the percentage-resolution height (containing block content
	// height) of the box whose intrinsic widths are being computed, when
	// mmHOK (intrinsic.go basisH): replaced descendants resolve
	// percentage (min-/max-)heights against it, as Blink's min/max sizes
	// use the percentage resolution block size.
	mmH   float64
	mmHOK bool

	// indefH, when non-nil, marks a column flex item whose flexed height is
	// indefinite for its descendants' percentage height resolution (§9.8).
	indefH *Box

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

	// annoDeps: boxes in layout whose result depends on the line box
	// before them (prevLineAnno; consumed by layoutDone)
	annoDeps map[*Box]annoDep

	// itemBuf is collectInline's buffer (inline.go; empty between calls,
	// dropped when the pass ends)
	itemBuf []inlineItem
}

var lpassSeq atomic.Uint32

// noPass is a layout pass number no layout pass gets: Tree.geo outside
// layoutWith (RestylePaint), where every recorded layout is from an
// earlier pass.
const noPass = ^uint32(0)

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
	t = &Tree{doc: doc, r: r, res: res, vp: vp, boxOf: map[*dom.Node]*Box{}}
	t.sbSize, t.sbThin = vp.scrollbarSizes()
	if doc == nil || r == nil {
		return t
	}
	t.quirks = doc.Mode == dom.Quirks
	t.fresh = fresh
	if prev != nil && !fresh {
		if prev.doc == doc {
			t.anchorMem = prev.anchorMem // anchor.go
			t.anchored = prev.anchored
		}
		// style hashes depend on the (immutable) styles only
		if len(prev.styleHashes) == 0 {
			t.oldStyleHashes = prev.oldStyleHashes
		} else {
			t.oldStyleHashes = [2]map[*css.ComputedStyle]uint64{prev.styleHashes, prev.oldStyleHashes[0]}
		}
		if prev.reusable(doc, r, res, vp) {
			t.old, t.oldIdx, t.oldEpoch, t.oldUnrec = prev.Root, prev.boxOf, prev.epoch, prev.unrec
			t.oldImg, t.oldFonts = prev.imgDirty, prev.fontDirty
			// carried boxes keep their spatial nodes, which reach the tree
			// through the lineage's env (assign points it at t)
			t.env, t.rootSp, t.fixedSp = prev.env, prev.rootSp, prev.fixedSp
			if prev.fontDirty == nil {
				// (SVG images may draw text in the changed fonts)
				t.svgCache, t.svgCacheBytes = prev.svgCache, prev.svgCacheBytes
			}
			t.gridBytes = prev.gridBytes // carried grid boxes keep their tracks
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
		tr.geo = 0    // later whole-tree passes (RestylePaint) see changes no layout made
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
		if sb := t.viewportScrollbarSize(); sb > 0 || t.vsb > 0 {
			// (a guess taken over from the previous layout may have the
			// wrong size, or none: custom scrollbars, webkitscrollbar.go)
			need := sb > 0 && t.docH > vp.H+0.5 && t.Root.Style.OverflowY != css.OverflowHidden && t.Root.Style.OverflowY != css.OverflowClip
			if sb > 0 && t.Root.Style.OverflowY == css.OverflowScroll {
				need = true
			}
			want := 0.0
			if need {
				want = sb
			}
			if want != t.vsb && !vsbKnown {
				t.vsb = want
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
	old, oldIdx, since, unrec := t.Root, t.boxOf, t.epoch, t.unrec
	var imgs map[*dom.Node]bool // (later passes: no image or font changed since the previous pass)
	var fonts map[string]bool
	if old == nil {
		old, oldIdx, since, imgs, fonts, unrec = t.old, t.oldIdx, t.oldEpoch, t.oldImg, t.oldFonts, t.oldUnrec
	}
	t.old, t.oldIdx, t.oldImg, t.oldFonts = nil, nil, nil, nil
	if t.fresh || t.noReuse || t.lc != nil && t.lc.degraded > 0 {
		old = nil
	}
	if old != nil && len(fonts) > 0 {
		// the elements whose boxes use those families are built again
		// like those of changed images (and not carried: carry), or
		// everything when most do
		if imgs = fontNodes(old, fonts, imgs); imgs == nil {
			old = nil
		}
	}
	t.Root, t.boxOf, t.dl, t.textMaps = nil, map[*dom.Node]*Box{}, nil, nil
	t.tick()
	t.pre = nil
	t.epoch = 0
	if t.r != nil && t.doc != nil && t.buildRoot == nil {
		// what changes after this point is reported to the next layout
		// (prebuild.go: unchanged subtrees are not visited)
		t.epoch = t.r.ChangeEpoch()
	}
	if t.doc != nil {
		t.unrec = t.doc.UnrecordedVersion()
	}
	if old != nil && t.buildRoot == nil {
		t.pre = t.prepareReuse(old, oldIdx, since, imgs, since == 0 || unrec != t.unrec) // prebuild.go
	}
	vp := t.vp
	bd := &builder{t: t, r: t.r}
	var root *Box
	if t.buildRoot != nil {
		root = t.buildRoot(bd)
	} else {
		root = bd.buildTree(t.doc)
	}
	t.keepPass = 0
	if root != nil && old != nil && t.buildRoot == nil {
		root = t.carry(root, old, oldIdx, fonts)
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
	t.indexBoxes(old, oldIdx)
	t.prefetchImages(nil)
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
	for l.pass == 0 || l.pass == noPass {
		l.pass = lpassSeq.Add(1)
	}
	t.lc = l
	t.geo = 0
	l.layoutRoot(root)
	l.settlePending(0)
	l.clearUnlaid()
	l.itemBuf = nil
	if !t.fresh {
		t.geo = l.pass // unchanged subtrees are skipped below (cleanRoot)
	}
	t.computeOverflow()
	t.subStats(root, 0) // prebuild.go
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
// order that is not a pseudo-element box). With the previous tree old
// (index oldIdx) it updates a copy of the old index instead: the entries
// of the old boxes this pass did not keep are dropped and those of the
// new boxes added, so only the changed parts of both trees are visited.
func (t *Tree) indexBoxes(old *Box, oldIdx map[*dom.Node]*Box) {
	if old != nil && t.keepPass != 0 && len(oldIdx) > 0 && t.indexChanges(old, oldIdx) {
		return
	}
	t.boxOf = map[*dom.Node]*Box{}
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

// indexChanges is the incremental part of indexBoxes. It returns false
// (t.boxOf is then rebuilt) when it cannot tell the principal box of a
// node: an element with several boxes (inline continuations) split
// between kept and rebuilt parts.
func (t *Tree) indexChanges(old *Box, oldIdx map[*dom.Node]*Box) bool {
	idx := maps.Clone(oldIdx)
	keep := t.keepPass
	var inl []*dom.Node
	walkBoxes(old, func(b *Box) bool {
		t.tick()
		if b.kept == keep {
			return false // in the new tree, with its subtree
		}
		if n := b.Node; n != nil && b.pseudo == css.PseudoNone && idx[n] == b {
			delete(idx, n)
			if b.kind == kindInline {
				inl = append(inl, n)
			}
		}
		return true
	})
	ok := true
	walkBoxes(t.Root, func(b *Box) bool {
		t.tick()
		if !ok || b.kept == keep {
			return false
		}
		if n := b.Node; n != nil && b.pseudo == css.PseudoNone {
			if e, have := idx[n]; have {
				if e.idxMark != keep {
					ok = false // also in a kept subtree: which comes first?
				}
				return true
			}
			idx[n] = b
			b.idxMark = keep
		}
		return true
	})
	for _, n := range inl {
		if _, have := idx[n]; !have && n.IsConnected() {
			if cs := t.r.Style(n); cs != nil && !cs.Display.IsNone() {
				ok = false // its other boxes may lie in a kept subtree
			}
		}
	}
	if ok {
		t.boxOf = idx
	}
	return ok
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
		if x.marker() != nil {
			stack = append(stack, x.marker())
		}
	}
}

// layoutRoot lays out the root element box against the initial containing
// block.
func (l *lctx) layoutRoot(root *Box) {
	cbW, cbH := l.vp.W, l.vp.H
	l.resolveEdges(root, cbW)
	root.W = l.blockWidthCB(root, cbW, cbW, cbH)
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
