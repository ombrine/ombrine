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

	kind   boxKind
	pseudo css.PseudoElement
	anon   bool
	inline bool // inline-level (outer display inline): atomic inline or inline box
	depth  int

	// out of flow
	float  css.Float // FloatLeft / FloatRight (resolved), FloatNone
	abspos bool      // absolute or fixed
	fixed  bool

	X, Y, W, H float64
	margin     fc.Edges
	border     fc.Edges
	padding    fc.Edges

	// text boxes
	text   string
	domOff int       // byte offset of text in the DOM text node's data (::first-letter splits)
	symbol markerSym // ::marker text of list-style-type disc/circle/square (painted as a shape)

	// IFC root data
	lines    []*lineBox
	ifc      *ifcData
	ifcRoot  *Box // for inline-level descendants: their IFC root
	baseline float64
	hasBase  bool
	// lastOff is the last baseline of a flex or grid container relative
	// to its first (baseline)
	lastOff float64

	// list marker (outside markers are laid out with the list item)
	marker *Box

	// replaced content
	repl *replaced

	// multi-column containers
	mc *multicol

	// vertical writing-mode roots: content laid out in a logical space
	// mapped to the box by vmat (border-box relative)
	vert     uint8
	vmat     geom.Matrix
	mirrored bool // vertical-lr: content already mirrored since the last layout

	// grid containers: grid areas of abspos children
	gridAbs            func(cs *css.ComputedStyle) fc.AbsArea
	gridCols, gridRows []float64  // used track sizes (GridTracks)
	gridColNames       [][]string // line names of gridCols (GridLineNames)
	gridRowNames       [][]string
	subgrid            *fc.Subgrid // parent tracks when a subgrid (fcglue.go SetSubgrid)

	// table data
	colSpan, rowSpan int
	tableRes         *tableResult
	cellShift        float64
	collapsedBorder  bool

	// positioning
	staticX, staticY float64 // static position relative to parent origin (abspos)
	relX, relY       float64 // relative positioning offset applied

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

	// cached intrinsic sizes (generation-tagged), keyed by the containing
	// block width: one slot for an indefinite one (cbW < 0), one for the
	// last definite one (mmCBW2)
	mmGen        int
	mmMin, mmMax float64
	mmGen2       int
	mmMin2       float64
	mmMax2       float64
	mmCBW2       float64

	// incremental layout (incremental.go)
	lc      *layoutEntry // inputs and result of the last layoutInside
	reuse   *Box         // carry-over candidate (during carry only)
	attrs   []dom.Attr   // the element's attributes but class, style and id (build time snapshot)
	cpass   uint32       // carry pass that claimed this (old) box
	cdesc   uint32       // carry pass that claimed a descendant of this (old) box
	escMark uint64       // escSeq of the last escaping-abspos scan that saw it
	sdiff   bool         // (new box) its subtree has paint-only style changes
	// flStyle is the element's ::first-line style when it applies (build)
	flStyle *css.ComputedStyle
	// subtree reuse by the builder (incremental.go prebuilt)
	src       *css.ComputedStyle // the resolver's style of the element (build time)
	pse       *pseudoSnap        // pseudo-element styles (build time; nil: none)
	kids      []childSnap        // flat-tree children (build time snapshot)
	nsub      int32              // boxes in the subtree (subStats)
	hsub      int16              // height of the subtree (subStats)
	vol       uint8              // why the builder may not reuse the subtree (subStats)
	oldInline bool               // (prebuilt) inline before the builder reused it
	clean     uint32             // prebuild stamp of the walk that found the subtree unchanged
	cleanDeep uint32             // prebuild stamp: unchanged since the previous build, descendants not visited
	kept      uint32             // carry pass that placed this old subtree in the new tree (Tree.keepPass)
	idxMark   uint32             // carry pass whose index update added this box (indexChanges)
	swapAt    uint64             // assignSeq when a style in the subtree was last swapped (markSwaps)
	ovSeq     uint64             // assignSeq when its overflow was last computed (overflowOf)
	ovUnreach bool               // its overflow left out a box wholly in the unreachable overflow region (overflowOf)
	aseq      uint64             // assignSeq of the last assign that reached the box (display.go)
	amade     uint32             // its layout entry's pass then (lc.made; 0: none)
	sflags    uint8              // what the subtree contains (subStats: sub* bits)
	prebuilt  uint32             // prebuild stamp of the build that reused the subtree
	oldPar    *Box               // (prebuilt) parent in the previous tree

	// per-pass layout scratch
	lastCBW float64
	memo    *itemMemo // fc item layout results (fcglue.go item.Layout)
	pend    bool      // the current lcache entry is a measurement not yet laid out
	pendCBH float64   // its containing block height
	inLay   int32     // > 0 while layoutInside runs on the box (incremental.go)
	ipass   uint32    // lctx.pass in which its layout last completed or was reused

	// display list data (absolute layout position of the border box, the
	// spatial/clip nodes for the box itself and for its content)
	ax, ay      float64
	sp, csp     *spatial
	clip, cclip *clipNode
	sc          bool // establishes a stacking context
	isoGroup    bool // stacking context with a blending descendant: painted as an isolated group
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

// clipsOverflow reports whether b clips its content (scroll containers and
// overflow: clip).
func (b *Box) clipsOverflow() bool {
	if b.kind == kindInline || b.kind == kindText {
		return false
	}
	cs := b.Style
	return cs.OverflowX != css.OverflowVisible || cs.OverflowY != css.OverflowVisible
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

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// layoutCacheEntry memoizes an fc.Item Layout call so nested flex/grid/table
// containers (which measure then lay out each item) stay linear instead of
// exponential in nesting depth.
// itemMemo memoizes the layouts of a formatting-context item (flex and
// grid items, table cells) in the current layout pass.
type itemMemo struct {
	cache [6]layoutCacheEntry
	cur   int                 // index+1 of the entry matching the current tree state
	pass  uint32              // lctx.pass of the entries in cache
	prev  [6]layoutCacheEntry // cache of the previous pass that used the box (incremental.go)
}

type layoutCacheEntry struct {
	gen            int
	pass           uint32 // lctx.pass that computed it
	w, h, cbW, cbH float64
	height, base   float64
	lastBase       float64
	autoH          float64 // Box.autoH of that layout
}
