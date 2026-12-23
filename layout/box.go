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

	ovUnreach bool   // its overflow left out a box wholly in the unreachable overflow region (overflowOf)
	ovEscP    bool   // its subtree left escaped abspos overflow for a containing block above it (Tree.ovEsc)
	ovAbsOK   bool   // its overflow was computed at a position known in document coordinates (ovPos.absOK)
	pend      bool   // the current lcache entry is a measurement not yet laid out (itemMemo.pendCBH)
	sc        bool   // establishes a stacking context (display list)
	isoGroup  bool   // stacking context with a blending descendant: painted as an isolated group
	hsub      int16  // height of the subtree (subStats)
	depth     int32  // tree depth (maxBoxDepth)
	dlID      uint32 // see dlFirst

	// table data (tables, cells: boxRare.tableRes, cellShift)
	colSpan, rowSpan int32

	domOff int // (text boxes) byte offset of text in the DOM text node's data (::first-letter splits)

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

	// list marker (outside markers are laid out with the list item)
	marker *Box

	// replaced content
	repl *replaced

	// multi-column containers
	mc *multicol

	// grid containers (gridmem.go; nil: none)
	grid *gridData

	// rarely set geometry (vertical roots, tables, positioned boxes);
	// nil while all of it is zero
	rare *boxRare

	anc *anchorState // anchor positioning (anchor.go); nil: not anchored

	// scrolling (scroll containers)
	sbW, sbH         float64 // classic scrollbar gutters (included in padding.Right / padding.Bottom)
	scrollX, scrollY float64
	scrollW, scrollH float64 // scrollable overflow size (padding box based)
	ovfl             geom4   // ink/scrollable overflow rect relative to border-box origin

	// autoH is the border-box height the last layout gave b's contents
	// before its height / min-height / max-height applied (Blink's
	// intrinsic block size; the flex automatic minimum's content size
	// suggestion); < 0 when that layout did not compute one
	autoH float64

	// cached intrinsic sizes (intrinsic.go; nil: none)
	mm *mmCache

	// incremental layout (incremental.go)
	lc      *layoutEntry // inputs and result of the last layoutInside
	reuse   *Box         // carry-over candidate (during carry only)
	attrs   []dom.Attr   // the element's attributes but class, style and id (build time snapshot)
	cpass   uint32       // carry pass that claimed this (old) box
	cdesc   uint32       // carry pass that claimed a descendant of this (old) box
	escMark uint64       // escSeq of the last escaping-abspos scan that saw it
	// flStyle is the element's ::first-line style when it applies (build)
	flStyle *css.ComputedStyle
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
	prebuilt  uint32             // prebuild stamp of the build that reused the subtree
	inLay     int32              // > 0 while layoutInside runs on the box (incremental.go)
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

// boxRare holds box data few boxes have (Box.rare).
type boxRare struct {
	vmat             geom.Matrix  // vertical writing-mode roots (Box.vert)
	tableRes         *tableResult // table grid boxes
	cellShift        float64      // table cells: vertical-align shift of the content
	staticX, staticY float64      // static position relative to parent origin (abspos)
	relX, relY       float64      // relative positioning offset applied
}

func (b *Box) rareData() *boxRare {
	if b.rare == nil {
		b.rare = &boxRare{}
	}
	return b.rare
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
}

// gridAbs returns the grid-area function of grid container b, nil when
// it has none.
func (b *Box) gridAbs() func(cs *css.ComputedStyle) fc.AbsArea {
	if b.grid == nil {
		return nil
	}
	return b.grid.abs
}

// subgridOf returns the parent tracks of subgrid b (nil: none).
func (b *Box) subgridOf() *fc.Subgrid {
	if b.grid == nil {
		return nil
	}
	return b.grid.subgrid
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
	if cs.Display.Inner == css.DisplayInnerFlowRoot {
		return true
	}
	if b.vert != vertNone {
		return true // orthogonal flow roots
	}
	if isMulticol(b) || (cs.ColumnSpan == css.ColumnSpanAll && b.Parent.mc != nil) {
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
func (b *Box) contentBoxGutterW() float64 { return b.sbW }

func (b *Box) contentBoxGutterH() float64 { return b.sbH }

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
type frag struct {
	kind     fragKind
	box      *Box
	x, y     float64 // top-left (for text: content area top)
	w, h     float64
	baseline float64 // baseline y (IFC coords)
	glyphs   text.Glyphs
	font     *fontInfo
	style    *css.ComputedStyle
	// inline box edges present on this fragment
	startEdge, endEdge bool
	// text decoration lines propagated from ancestors
	decos []decoration
	level uint8
	// ellipsis / generated text
	gen string
	// list marker symbol painted in place of the glyphs
	symbol markerSym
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
	cache   [6]layoutCacheEntry
	cur     int                 // index+1 of the entry matching the current tree state
	pass    uint32              // lctx.pass of the entries in cache
	prev    [6]layoutCacheEntry // cache of the previous pass that used the box (incremental.go)
}

type layoutCacheEntry struct {
	gen            int
	pass           uint32 // lctx.pass that computed it
	w, h, cbW, cbH float64
	height, base   float64
	lastBase       float64
	autoH          float64 // Box.autoH of that layout
}
