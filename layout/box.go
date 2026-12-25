package layout

import (
	"math"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout/fc"
)

// boxKind is the kind of a box in the box tree.
type boxKind uint8

const (
	kindBlock        boxKind = iota // block container (flow / flow-root), list items, captions, cells' inner flow
	kindInline                      // non-atomic inline box (span)
	kindText                        // run of text
	kindBR                          // <br>: forced line break
	kindWBR                         // <wbr>: break opportunity
	kindReplaced                    // replaced element (img, canvas, svg, video, iframe, form controls)
	kindFlex                        // flex container
	kindGrid                        // grid container
	kindTableWrapper                // table wrapper box (captions + grid box)
	kindTable                       // table grid box
	kindRowGroup                    // table-row-group / header / footer
	kindRow                         // table-row
	kindCell                        // table-cell (a block container)
	kindColGroup                    // table-column-group
	kindCol                         // table-column
	kindMarker                      // outside list marker (inline content laid out separately)
)

// Box is a node of the box tree. Geometry is in CSS px. X, Y are the
// border-box origin relative to the parent box's coordinate origin (its
// border-box top-left). Non-atomic inline boxes and text boxes have no
// border box of their own: their origin is the origin of their inline
// formatting context root shifted by relative positioning offsets, and
// their fragments (frags in line boxes) are expressed in that space.
type Box struct {
	Node   *dom.Node // element or text node; nil for anonymous boxes
	Style  *css.ComputedStyle
	Parent *Box
	Kids   []*Box

	// (small fields are grouped to pack the struct: TestBoxSize)
	kind   boxKind
	pseudo css.PseudoElement
	anon   bool
	inline bool      // inline-level (outer display inline): atomic inline or inline box
	float  css.Float // out of flow: FloatLeft / FloatRight (resolved), FloatNone
	abspos bool      // absolute or fixed
	fixed  bool
	symbol markerSym // (text boxes) ::marker text of list-style-type disc/circle/square (painted as a shape)

	hasBase bool // (IFC roots) baseline is set
	// vertical writing-mode roots: content laid out in a logical space
	// mapped to the box by boxRare.vmat (border-box relative)
	vert            uint8
	mirrored        bool  // vertical-lr: content already mirrored since the last layout
	collapsedBorder bool  // table cells: borders resolved by the border-collapse model
	sdiff           bool  // (new box) its subtree has paint-only style changes (incremental.go)
	vol             uint8 // why the builder may not reuse the subtree (subStats)
	oldInline       bool  // (prebuilt) inline before the builder reused it
	sflags          uint8 // what the subtree contains (subStats: sub* bits)

	ovUnreach bool  // its overflow left out a box wholly in the unreachable overflow region (overflowOf)
	ovEscP    bool  // its subtree left escaped abspos overflow for a containing block above it (Tree.ovEsc)
	ovAbsOK   bool  // its overflow was computed at a position known in document coordinates (ovPos.absOK)
	pend      bool  // the current lcache entry is a measurement not yet laid out (itemMemo.pendCBH)
	sc        bool  // establishes a stacking context (display list)
	isoGroup  bool  // stacking context with a blending descendant: painted as an isolated group
	hsub      int16 // height of the subtree (subStats)
	depth     int16 // tree depth (maxBoxDepth)

	// table data (tables, cells: boxRare.tableRes, cellShift); the
	// builder bounds the spans (cellSpans: 1000 columns, 65534 rows)
	colSpan, rowSpan uint16

	inLay    int16  // > 0 while layoutInside runs on the box (incremental.go; nesting is bounded by maxLayoutDepth)
	dlID     uint32 // see dlFirst
	prebuilt uint32 // prebuild stamp of the build that reused the subtree

	X, Y, W, H float64
	margin     fc.Edges
	border     fc.Edges
	padding    fc.Edges

	// text boxes
	text string

	// IFC root data
	lines    []*lineBox
	ifc      *ifcData
	ifcRoot  *Box // for inline-level descendants: their IFC root
	baseline float64
	// lastOff is the last baseline of a flex or grid container relative
	// to its first (baseline)
	lastOff float64

	// replaced content
	repl *replaced

	// what few boxes have, read and written through accessors (boxRare):
	// the outside list marker (marker), multi-column and grid container
	// data (mc, grid), anchor positioning (anc), scrolling (sbW, sbH,
	// scrollX, scrollY, scrollW, scrollH), rarely set geometry (vertical
	// roots, tables, positioned boxes), domOff, flStyle, escMark; nil
	// while all of it is zero
	rare *boxRare

	ovfl geom4 // ink/scrollable overflow rect relative to border-box origin

	// autoH is the border-box height the last layout gave b's contents
	// before its height / min-height / max-height applied (Blink's
	// intrinsic block size; the flex automatic minimum's content size
	// suggestion); < 0 when that layout did not compute one
	autoH float64

	// cached intrinsic sizes (intrinsic.go; nil: none)
	mm *mmCache

	// incremental layout (incremental.go)
	lc    *layoutEntry // inputs and result of the last layoutInside
	reuse *Box         // carry-over candidate (during carry only)
	attrs []dom.Attr   // the element's attributes but class, style and id (build time snapshot)
	cpass uint32       // carry pass that claimed this (old) box
	cdesc uint32       // carry pass that claimed a descendant of this (old) box
	// subtree reuse by the builder (incremental.go prebuilt)
	src       *css.ComputedStyle // the resolver's style of the element (build time)
	pse       *pseudoSnap        // pseudo-element styles (build time; nil: none)
	kids      []childSnap        // flat-tree children (build time snapshot)
	nsub      int32              // boxes in the subtree (subStats)
	clean     uint32             // prebuild stamp of the walk that found the subtree unchanged
	cleanDeep uint32             // prebuild stamp: unchanged since the previous build, descendants not visited
	kept      uint32             // carry pass that placed this old subtree in the new tree (Tree.keepPass)
	idxMark   uint32             // carry pass whose index update added this box (indexChanges)
	amade     uint32             // its layout entry's pass at the last assign (lc.made; 0: none)
	swapAt    uint64             // assignSeq when a style in the subtree was last swapped (markSwaps)
	ovSeq     uint64             // assignSeq when its overflow was last computed (overflowOf)
	aseq      uint64             // assignSeq of the last assign that reached the box (display.go)
	oldPar    *Box               // (prebuilt) parent in the previous tree

	// per-pass layout scratch
	lastCBW float64
	memo    *itemMemo // fc item layout results (fcglue.go item.Layout)
	ipass   uint32    // lctx.pass in which its layout last completed or was reused
	dlFirst int32     // its first item in the display list numbered dlID (displayList.indexItems)

	// display list data (absolute layout position of the border box, the
	// spatial/clip nodes for the box itself and for its content)
	ax, ay      float64
	sp, csp     *spatial
	clip, cclip *clipNode
}

// mmCache holds a box's intrinsic sizes (generation-tagged), keyed by
// the containing block width: one slot for an indefinite one (cbW < 0),
// one for the last definite one (cbW2). Table columns use gen as a flag
// (fcglue.go).
type mmCache struct {
	gen        int
	min, max   float64
	gen2       int
	min2, max2 float64
	cbW2       float64
}

// mmReset forgets b's cached intrinsic sizes.
func (b *Box) mmReset() {
	if b.mm != nil {
		b.mm.gen, b.mm.gen2 = 0, 0
	}
}

// boxRare holds box data few boxes have (Box.rare): on real pages one
// box in ten to twenty has any of it. Every reader goes through a
// nil-safe accessor of Box, and the setters allocate only for a
// non-zero value, so that an ordinary box pays one pointer for all of
// it (TestBoxSize).
type boxRare struct {
	vmat             geom.Matrix  // vertical writing-mode roots (Box.vert)
	tableRes         *tableResult // table grid boxes
	cellShift        float64      // table cells: vertical-align shift of the content
	staticX, staticY float64      // static position relative to parent origin (abspos)
	relX, relY       float64      // relative positioning offset applied
	sbp              *sbParts     // custom scrollbar styles (display list build; webkitscrollbar.go)

	marker *Box         // list marker (outside markers are laid out with the list item)
	mc     *multicol    // multi-column containers
	grid   *gridData    // grid containers (gridmem.go; nil: none)
	anc    *anchorState // anchor positioning (anchor.go); nil: not anchored

	// scrolling (scroll containers)
	sbW, sbH         float64 // classic scrollbar gutters (included in padding.Right / padding.Bottom)
	scrollX, scrollY float64
	scrollW, scrollH float64 // scrollable overflow size (padding box based)

	domOff  int                // (text boxes) byte offset of text in the DOM text node's data (::first-letter splits)
	flStyle *css.ComputedStyle // the element's ::first-line style when it applies (build)
	escMark uint64             // escSeq of the last escaping-abspos scan that saw it
}

// zero2 reports whether a and b are both +0. (A negative zero counts as
// a value: what a setter stores must read back as it was.)
func zero2(a, b float64) bool { return math.Float64bits(a)|math.Float64bits(b) == 0 }

func (b *Box) rareData() *boxRare {
	if b.rare == nil {
		b.rare = &boxRare{}
	}
	return b.rare
}

// marker returns the outside list marker box of list item b (nil: none).
func (b *Box) marker() *Box {
	if b.rare == nil {
		return nil
	}
	return b.rare.marker
}

func (b *Box) setMarker(m *Box) {
	if b.rare == nil && m == nil {
		return
	}
	b.rareData().marker = m
}

// mc returns the column data of multi-column container b (nil: none).
func (b *Box) mc() *multicol {
	if b.rare == nil {
		return nil
	}
	return b.rare.mc
}

func (b *Box) setMC(m *multicol) {
	if b.rare == nil && m == nil {
		return
	}
	b.rareData().mc = m
}

// grid returns what grid container b keeps of its layout (nil: nothing).
func (b *Box) grid() *gridData {
	if b.rare == nil {
		return nil
	}
	return b.rare.grid
}

// gridOrNew returns b's grid data, creating it.
func (b *Box) gridOrNew() *gridData {
	r := b.rareData()
	if r.grid == nil {
		r.grid = &gridData{}
	}
	return r.grid
}

// anc returns the anchor positioning state of b (nil: not anchored).
func (b *Box) anc() *anchorState {
	if b.rare == nil {
		return nil
	}
	return b.rare.anc
}

func (b *Box) setAnc(a *anchorState) {
	if b.rare == nil && a == nil {
		return
	}
	b.rareData().anc = a
}

// sbW and sbH return the classic scrollbar gutters of scroll container b
// (included in padding.Right / padding.Bottom).
func (b *Box) sbW() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.sbW
}

func (b *Box) sbH() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.sbH
}

func (b *Box) setGutters(w, h float64) {
	if b.rare == nil && zero2(w, h) {
		return
	}
	r := b.rareData()
	r.sbW, r.sbH = w, h
}

// scrollX and scrollY return the scroll offsets of scroll container b.
func (b *Box) scrollX() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.scrollX
}

func (b *Box) scrollY() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.scrollY
}

func (b *Box) setScrollPos(x, y float64) {
	if b.rare == nil && zero2(x, y) {
		return
	}
	r := b.rareData()
	r.scrollX, r.scrollY = x, y
}

// scrollW and scrollH return the scrollable overflow size of b (padding
// box based).
func (b *Box) scrollW() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.scrollW
}

func (b *Box) scrollH() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.scrollH
}

func (b *Box) setScrollSize(w, h float64) {
	if b.rare == nil && zero2(w, h) {
		return
	}
	r := b.rareData()
	r.scrollW, r.scrollH = w, h
}

// domOff returns the byte offset of text box b's text in the DOM text
// node's data (::first-letter splits).
func (b *Box) domOff() int {
	if b.rare == nil {
		return 0
	}
	return b.rare.domOff
}

func (b *Box) setDomOff(v int) {
	if b.rare == nil && v == 0 {
		return
	}
	b.rareData().domOff = v
}

// flStyle returns the ::first-line style of b's element when it applies
// (build time; nil: none).
func (b *Box) flStyle() *css.ComputedStyle {
	if b.rare == nil {
		return nil
	}
	return b.rare.flStyle
}

func (b *Box) setFLStyle(cs *css.ComputedStyle) {
	if b.rare == nil && cs == nil {
		return
	}
	b.rareData().flStyle = cs
}

// escMark returns the escSeq of the last escaping-abspos scan that saw b.
func (b *Box) escMark() uint64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.escMark
}

func (b *Box) setEscMark(v uint64) {
	if b.rare == nil && v == 0 {
		return
	}
	b.rareData().escMark = v
}

// static returns the static position of abspos box b.
func (b *Box) static() (x, y float64) {
	if b.rare == nil {
		return 0, 0
	}
	return b.rare.staticX, b.rare.staticY
}

func (b *Box) setStatic(x, y float64) {
	if b.rare == nil && x == 0 && y == 0 {
		return
	}
	r := b.rareData()
	r.staticX, r.staticY = x, y
}

// rel returns the relative positioning offset applied to b.
func (b *Box) rel() (x, y float64) {
	if b.rare == nil {
		return 0, 0
	}
	return b.rare.relX, b.rare.relY
}

func (b *Box) setRel(x, y float64) {
	if b.rare == nil && x == 0 && y == 0 {
		return
	}
	r := b.rareData()
	r.relX, r.relY = x, y
}

// vmat returns the logical-to-box matrix of vertical writing-mode root b.
func (b *Box) vmat() geom.Matrix {
	if b.rare == nil {
		return geom.Matrix{}
	}
	return b.rare.vmat
}

// tableRes returns the layout result of table grid box b (nil: none).
func (b *Box) tableRes() *tableResult {
	if b.rare == nil {
		return nil
	}
	return b.rare.tableRes
}

// cellShift returns the content shift of table cell b.
func (b *Box) cellShift() float64 {
	if b.rare == nil {
		return 0
	}
	return b.rare.cellShift
}

func (b *Box) setCellShift(v float64) {
	if b.rare == nil && v == 0 {
		return
	}
	b.rareData().cellShift = v
}

// gridData is what a grid container keeps of its layout.
type gridData struct {
	abs                func(cs *css.ComputedStyle) fc.AbsArea // grid areas of abspos children
	cols, rows         []float64                              // used track sizes (GridTracks)
	colNames, rowNames [][]string                             // line names (GridLineNames)
	subgrid            *fc.Subgrid                            // parent tracks when a subgrid (fcglue.go SetSubgrid)
	gridW, gridH       float64                                // track extent in content-box coords (overflow.go)
}

// gridAbs returns the grid-area function of grid container b, nil when
// it has none.
func (b *Box) gridAbs() func(cs *css.ComputedStyle) fc.AbsArea {
	g := b.grid()
	if g == nil {
		return nil
	}
	return g.abs
}

// subgridOf returns the parent tracks of subgrid b (nil: none).
func (b *Box) subgridOf() *fc.Subgrid {
	g := b.grid()
	if g == nil {
		return nil
	}
	return g.subgrid
}

type geom4 struct{ x0, y0, x1, y1 float64 }

func (g geom4) empty() bool { return g.x1 <= g.x0 || g.y1 <= g.y0 }

func (g geom4) union(o geom4) geom4 {
	if o.empty() {
		return g
	}
	if g.empty() {
		return o
	}
	return geom4{math.Min(g.x0, o.x0), math.Min(g.y0, o.y0), math.Max(g.x1, o.x1), math.Max(g.y1, o.y1)}
}

func (b *Box) isBlockContainer() bool {
	return b.kind == kindBlock || b.kind == kindCell
}

// establishesBFC reports whether b is a block formatting context root.
func (b *Box) establishesBFC() bool {
	if b.Parent == nil {
		return true
	}
	cs := b.Style
	if b.float != css.FloatNone || b.abspos {
		return true
	}
	if b.kind != kindBlock {
		return true // cells, flex/grid containers, tables, replaced
	}
	if b.inline {
		return true // inline-block
	}
	if b.Node != nil && b.Node.IsHTMLElement("button") {
		return true // buttons are always independent formatting contexts
	}
	if cs.Display.Inner == css.DisplayInnerFlowRoot {
		return true
	}
	if b.vert != vertNone {
		return true // orthogonal flow roots
	}
	if isMulticol(b) || (cs.ColumnSpan == css.ColumnSpanAll && b.Parent.mc() != nil) {
		return true // multicol containers and spanners
	}
	if cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowClip {
		return true
	}
	if b.Parent != nil && (b.Parent.kind == kindFlex || b.Parent.kind == kindGrid) {
		return true
	}
	if cs.Contain&(css.ContainLayout|css.ContainPaint) != 0 || cs.ContentVisibility != css.ContentVisibilityVisible {
		return true // content-visibility auto/hidden imply layout containment
	}
	if cs.Display.ListItem && cs.Display.Inner == css.DisplayInnerFlowRoot {
		return true
	}
	return false
}

// isScrollContainer reports overflow other than visible/clip.
func (b *Box) isScrollContainer() bool {
	cs := b.Style
	if b.kind == kindInline || b.kind == kindText {
		return false
	}
	return (cs.OverflowX != css.OverflowVisible && cs.OverflowX != css.OverflowClip) ||
		(cs.OverflowY != css.OverflowVisible && cs.OverflowY != css.OverflowClip)
}

// clipsOverflow reports whether b clips its content (scroll containers,
// overflow: clip and paint containment).
func (b *Box) clipsOverflow() bool {
	x, y := b.clipAxes()
	return x || y
}

// clipAxes reports the axes in which b clips its content: those whose
// overflow is not visible, both under paint containment (contain: paint,
// content-visibility: auto/hidden), which clips to the padding box.
func (b *Box) clipAxes() (x, y bool) {
	if b.kind == kindInline || b.kind == kindText {
		return false, false
	}
	cs := b.Style
	if cs.Contain&css.ContainPaint != 0 || cs.ContentVisibility != css.ContentVisibilityVisible {
		return true, true
	}
	return cs.OverflowX != css.OverflowVisible, cs.OverflowY != css.OverflowVisible
}

func (b *Box) isPositioned() bool { return b.Style.Position != css.PositionStatic }

// inFlow reports in-flow boxes (not floated, not absolutely positioned).
func (b *Box) inFlow() bool { return b.float == css.FloatNone && !b.abspos }

// contentBoxGutterW returns the vertical scrollbar gutter, which is taken
// out of the content box of a sized box (as in browsers, whatever the
// box-sizing): specified sizes exclude it.
func (b *Box) contentBoxGutterW() float64 { return b.sbW() }

func (b *Box) contentBoxGutterH() float64 { return b.sbH() }

func (b *Box) contentX() float64 { return b.border.Left + b.padding.Left }
func (b *Box) contentY() float64 { return b.border.Top + b.padding.Top }
func (b *Box) contentW() float64 { return math.Max(0, b.W-b.border.H()-b.padding.H()) }
func (b *Box) contentH() float64 { return math.Max(0, b.H-b.border.V()-b.padding.V()) }

// marginBoxW returns the margin-box width.
func (b *Box) marginBoxW() float64 { return b.W + b.margin.H() }
func (b *Box) marginBoxH() float64 { return b.H + b.margin.V() }

func (b *Box) element() *dom.Node {
	for x := b; x != nil; x = x.Parent {
		if x.Node != nil {
			if x.Node.Type == dom.ElementNode {
				return x.Node
			}
			return x.Node.ParentElement()
		}
	}
	return nil
}

// lineBox is one line of an inline formatting context. Coordinates are
// relative to the IFC root's border-box origin.
type lineBox struct {
	x, y, w, h float64
	baseline   float64 // absolute y of the baseline (IFC coords)
	frags      []*frag
	width      float64 // used content width (sum of advances)
	hasContent bool
	ellX1      float64 // text-overflow: right edge of the content before truncation (0: none)
}

type fragKind uint8

const (
	fragText   fragKind = iota
	fragBox             // inline box fragment (background/border/padding)
	fragAtomic          // atomic inline (its Box carries its own geometry)
	fragMarker          // outside list marker text
)

// frag is a piece of inline content on a line, in IFC-root coordinates.
// (The small fields are grouped to pack the struct: a page keeps a
// fragment per word, TestInlineSizes.)
type frag struct {
	kind  fragKind
	level uint8
	// list marker symbol painted in place of the glyphs
	symbol markerSym
	// inline box edges present on this fragment
	startEdge, endEdge bool
	box                *Box
	x, y               float64 // top-left (for text: content area top)
	w, h               float64
	baseline           float64 // baseline y (IFC coords)
	// text: the glyphs, rebased to x=0. They may be part of the glyphs
	// of the inline item (lineBreaker.sliceGlyphs): never write them
	// in place, nor append to them; make a copy.
	glyphs text.Glyphs
	font   *fontInfo
	style  *css.ComputedStyle
	// text decoration lines propagated from ancestors
	decos []decoration
	// ellipsis / generated text
	gen string
	// text: byte range in the IFC paragraph (ifcData.para) and item index
	start, end int
	item       int
	cbase      int // paragraph offset of glyph clusters (Cluster is relative to it)
}

type decoration struct {
	line      css.TextDecorationLine
	style     css.TextDecorationStyle
	color     css.Color
	thickness float64
	offset    float64 // underline offset
	offAuto   bool    // text-underline-offset: auto
	font      *fontInfo
	baseline  float64
}

func clampf(v float64) float64 { return fc.Clamp(v) }

func finite(v float64) bool { return v-v == 0 } // NaN and ±Inf give NaN

// layoutCacheEntry memoizes an fc.Item Layout call so nested flex/grid/table
// containers (which measure then lay out each item) stay linear instead of
// exponential in nesting depth.
// itemMemo memoizes the layouts of a formatting-context item (flex and
// grid items, table cells) in the current layout pass.
type itemMemo struct {
	pendCBH float64 // the containing block height of a pending measurement (Box.pend)
	// cache holds up to memoSlots entries. It grows on demand (most
	// items are laid out in two or three ways; a memo with both arrays
	// inline was 1 KB per item): the entries past its length are empty.
	cache []layoutCacheEntry
	cur   int                // index+1 of the entry matching the current tree state
	pass  uint32             // lctx.pass of the entries in cache
	prev  []layoutCacheEntry // cache of the previous pass that used the box (incremental.go)
}

// memoSlots is the number of layouts an itemMemo keeps per pass.
const memoSlots = 6

// entry returns cache entry i (the empty entry past the cache's length).
func (m *itemMemo) entry(i int) layoutCacheEntry {
	if i < 0 || i >= len(m.cache) {
		return layoutCacheEntry{}
	}
	return m.cache[i]
}

// nextPass starts a layout pass: the entries of the previous one become
// prev, and the cache is empty (it reuses prev's storage).
func (m *itemMemo) nextPass() {
	m.prev, m.cache = m.cache, m.prev[:0]
	m.cur = 0
}

// reset empties the memo.
func (m *itemMemo) reset() {
	m.cache, m.prev, m.cur = m.cache[:0], m.prev[:0], 0
}

type layoutCacheEntry struct {
	gen            int32  // lctx.gen of the layout (0: empty)
	pass           uint32 // lctx.pass that computed it
	w, h, cbW, cbH float64
	height, base   float64
	lastBase       float64
	autoH          float64 // Box.autoH of that layout
}
