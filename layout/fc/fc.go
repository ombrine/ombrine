// Package fc defines the contract between the core layout engine (package
// layout) and the formatting-context algorithms that live in their own
// packages (layout/flex, layout/grid, layout/table).
//
// The algorithms never see layout's box tree. They operate on Items: opaque
// children that can report intrinsic sizes, be laid out at a given size and
// be positioned. All lengths are CSS px. Positions are relative to the
// container's border-box origin (top-left corner of its border box).
//
// Conventions:
//   - A negative size (use Indefinite) means "indefinite / auto".
//   - Item sizes passed to Layout and returned from it are border-box sizes.
//   - Baselines are measured from the item's border-box top; NaN = none.
//   - Algorithms must never panic and must tolerate NaN/Inf/huge values in
//     styles (clamp with Clamp).
package fc

import (
	"math"

	"browser/css"
)

// Indefinite marks an unknown (auto) size.
const Indefinite = -1.0

// MaxSize bounds every computed length (px).
const MaxSize = 1e7

// Edges holds per-side values (margins, borders, paddings).
type Edges struct{ Top, Right, Bottom, Left float64 }

// H returns Left+Right; V returns Top+Bottom.
func (e Edges) H() float64 { return e.Left + e.Right }
func (e Edges) V() float64 { return e.Top + e.Bottom }

// Add returns the per-side sum.
func (e Edges) Add(o Edges) Edges {
	return Edges{e.Top + o.Top, e.Right + o.Right, e.Bottom + o.Bottom, e.Left + o.Left}
}

// Result is what laying out an item produces.
type Result struct {
	Height       float64 // border-box height actually used
	Baseline     float64 // first baseline from the border-box top (NaN if none)
	LastBaseline float64 // last baseline from the border-box top (NaN if none)
	// ContentHeight is the border-box height of the item's contents
	// before its own height / min-height / max-height applied (the
	// intrinsic block size: the flex automatic minimum's content size
	// suggestion), valid when HasContentHeight.
	ContentHeight    float64
	HasContentHeight bool
}

// Item is one child box participating in a flex, grid or table formatting
// context. It is implemented by package layout. Items may be laid out any
// number of times (for measuring); the last Layout call and the last
// SetPosition call define the final geometry.
type Item interface {
	// Style is the computed style of the item (never nil). For anonymous
	// items (e.g. a run of text wrapped in an anonymous flex item) it is an
	// anonymous style inheriting from the container.
	Style() *css.ComputedStyle

	// ContentWidths returns the min-content and max-content widths of the
	// item's border box: content-based sizes plus padding and border, but
	// IGNORING the item's own width / min-width / max-width properties (the
	// algorithm applies those itself). Replaced items return their natural
	// width (plus padding/border) for both. cbW is the containing block
	// width used to resolve percentage padding (Indefinite resolves them
	// to 0).
	ContentWidths(cbW float64) (minContent, maxContent float64)

	// Layout lays out the item's contents with the given border-box width w.
	// If h >= 0 the border-box height is forced to h (stretched / flexed /
	// grid-area size); otherwise the height is auto (content-based, still
	// honoring the item's height / min-height / max-height properties,
	// resolved against cbH). cbW/cbH are the containing block size for
	// percentage resolution inside the item (cbH < 0 = indefinite).
	Layout(w, h, cbW, cbH float64) Result

	// SetPosition places the item's border box relative to the container's
	// border-box origin.
	SetPosition(x, y float64)

	// AspectRatio is the preferred aspect ratio (width/height) from the
	// aspect-ratio property or a replaced element's natural ratio; 0 = none.
	AspectRatio() float64

	// IsReplaced reports replaced elements (img, canvas, video, ...), whose
	// automatic minimum size and stretch behaviour differ.
	IsReplaced() bool
}

// Compressible is optionally implemented by Items. A compressible replaced
// element (CSS Sizing 3 §5.2.2: an image, video, iframe, text input,
// select, ... whose width or max-width is a percentage) has a smaller
// min-content contribution than its min-content size: the percentage
// would resolve against the very size being computed.
type Compressible interface {
	// CompressedMinContent returns the item's border-box min-content
	// contribution before min/max-width and margins are applied, and
	// ok=false when the item is not compressible. ContentWidths keeps
	// returning the uncompressed sizes (used for the flex automatic
	// minimum's content size suggestion).
	CompressedMinContent() (w float64, ok bool)
}

// HeightAwareWidths is optionally implemented by Items whose intrinsic
// widths depend on the height their percentage heights resolve against
// (an image with max-height: 100% transfers that height through its
// ratio).
type HeightAwareWidths interface {
	ContentWidthsH(cbW, cbH float64) (minContent, maxContent float64)
}

// ContentWidthsH returns it's content widths with percentage heights
// resolved against cbH (< 0: indefinite, plain ContentWidths).
func ContentWidthsH(it Item, cbW, cbH float64) (float64, float64) {
	if h, ok := it.(HeightAwareWidths); ok && cbH >= 0 {
		return h.ContentWidthsH(cbW, cbH)
	}
	return it.ContentWidths(cbW)
}

// DefiniteHeightWidths is optionally implemented by Items whose intrinsic
// widths can be computed with a forced/stretched definite content height
// (e.g., a stretched flex item whose children resolve percentage heights
// against its stretched height).
type DefiniteHeightWidths interface {
	ContentWidthsForcedH(cbW, contentH float64) (minContent, maxContent float64)
}

// ContentWidthsForcedH returns it's content widths treating contentH (>= 0)
// as the item's own definite content-box height for its children's percentage
// heights (CSS Flexbox §9.8 / CSS Sizing 3).
func ContentWidthsForcedH(it Item, cbW, contentH float64) (float64, float64) {
	if h, ok := it.(DefiniteHeightWidths); ok && contentH >= 0 {
		return h.ContentWidthsForcedH(cbW, contentH)
	}
	return it.ContentWidths(cbW)
}

// IndefiniteHeightLayout is optionally implemented by Items so a column flex
// container can lay out an item at its flexed border-box height h while
// treating that height as indefinite for its descendants' percentage heights
// (CSS Flexbox §9.8).
type IndefiniteHeightLayout interface {
	LayoutIndefiniteH(w, h, cbW, cbH float64) Result
}

// LayoutIndefiniteH lays out it at border-box size (w, h) while keeping its
// own height indefinite for descendants' percentage height resolution.
func LayoutIndefiniteH(it Item, w, h, cbW, cbH float64) Result {
	if ih, ok := it.(IndefiniteHeightLayout); ok {
		return ih.LayoutIndefiniteH(w, h, cbW, cbH)
	}
	return it.Layout(w, h, cbW, cbH)
}

// TableItem is optionally implemented by Items that are table wrappers
// (CSS Tables 3: a table's used size cannot shrink below its min-content size
// even when a smaller min-width / min-height is specified).
type TableItem interface {
	IsTable() bool
}

// IsTable reports whether it is a table wrapper item.
func IsTable(it Item) bool {
	if t, ok := it.(TableItem); ok {
		return t.IsTable()
	}
	return false
}

// CompressedMinContent returns it's compressed min-content contribution
// when it is a compressible replaced element (see Compressible).
func CompressedMinContent(it Item) (float64, bool) {
	if c, ok := it.(Compressible); ok {
		w, ok := c.CompressedMinContent()
		return Clamp(math.Max(w, 0)), ok
	}
	return 0, false
}

// Container describes a flex or grid container being laid out.
type Container struct {
	Style *css.ComputedStyle

	// ContentW is the definite content-box width (the layout core resolves
	// shrink-to-fit widths before calling Layout).
	ContentW float64
	// ContentH is the definite content-box height, or Indefinite.
	ContentH float64
	// MinH / MaxH bound the content-box height (MaxH = +Inf when none).
	// They apply when ContentH is indefinite.
	MinH, MaxH float64

	// OffsetX/OffsetY: content-box origin relative to the border-box origin
	// (border-left+padding-left, border-top+padding-top). Item positions
	// passed to SetPosition must include them.
	OffsetX, OffsetY float64

	// Subgrid (grid containers) carries the parent grid's tracks when the
	// container is a subgrid (set by the parent through SubgridItem); nil
	// otherwise, in which case grid-template-*: subgrid behaves as none.
	Subgrid *Subgrid

	// Tracks (grid containers), when set, meters the tracks of the grid
	// containers being laid out at once (nested in each other's items).
	Tracks *TrackMeter

	// CentralBaseline reports whether the container uses a central baseline
	// (vertical-rl / vertical-lr without text-orientation: sideways), so
	// synthesized item baselines lie at the border-box center (h/2).
	CentralBaseline bool
}

// TrackMeter bounds the tracks of the grid containers whose layouts are in
// progress at the same time: a grid laid out inside the item of another
// keeps the other's tracks alive, so nested grids at the track clamp
// would hold depth x clamp tracks. A grid that does not fit is laid out
// with a smaller line clamp. The zero value refuses everything; nil
// allows everything.
type TrackMeter struct {
	Live, Max int
}

// Take reserves n tracks and reports whether they fit.
func (m *TrackMeter) Take(n int) bool {
	if m == nil {
		return true
	}
	if m.Live+n > m.Max {
		return false
	}
	m.Live += n
	return true
}

// Force reserves n tracks whether or not they fit.
func (m *TrackMeter) Force(n int) {
	if m != nil {
		m.Live += n
	}
}

// Put releases n tracks.
func (m *TrackMeter) Put(n int) {
	if m != nil {
		m.Live -= n
	}
}

// Room returns the number of tracks still available (0 when none).
func (m *TrackMeter) Room() int {
	if m == nil {
		return math.MaxInt32
	}
	return max(0, m.Max-m.Live)
}

// Subgrid passes a parent grid's tracks to a grid item that is a subgrid
// (CSS Grid 2 §9) in one or both of its axes.
type Subgrid struct {
	// Cols / Rows are the subgridded axes (nil: the axis has its own
	// tracks). They are in the subgrid's own axes and direction.
	Cols, Rows *SubgridAxis
	// Depth is the subgrid's nesting depth (1 = child of a non-subgrid);
	// the grid algorithm bounds it.
	Depth int
}

// SubgridAxis describes the n parent tracks a subgrid spans along one
// axis, in the subgrid's direction (track 0 at the subgrid's start edge).
type SubgridAxis struct {
	// Names are the parent's line names for each of the n+1 lines.
	Names [][]string
	// Gap is the parent's gutter along the axis.
	Gap float64
	// Start / End are the edges of each track in the subgrid's content
	// box (Start[0] = 0, End[n-1] = the content size), before the
	// subgrid's own gap adjustment; nil while the tracks are being sized.
	Start, End []float64
	// BaseFirst / BaseLast (rows) are, per track, the parent's shared
	// first / last baseline offset from Start[t] / to End[t] (NaN: none),
	// so that the subgrid's items align with the parent's baseline-sharing
	// groups.
	BaseFirst, BaseLast []float64
}

// Equal reports whether s and o describe the same tracks.
func (s *Subgrid) Equal(o *Subgrid) bool {
	if s == nil || o == nil {
		return s == o
	}
	return s.Depth == o.Depth && s.Cols.equal(o.Cols) && s.Rows.equal(o.Rows)
}

func (a *SubgridAxis) equal(o *SubgridAxis) bool {
	if a == nil || o == nil {
		return a == o
	}
	if a.Gap != o.Gap || len(a.Names) != len(o.Names) || !floatsEq(a.Start, o.Start) || !floatsEq(a.End, o.End) ||
		!floatsEq(a.BaseFirst, o.BaseFirst) || !floatsEq(a.BaseLast, o.BaseLast) {
		return false
	}
	for i := range a.Names {
		if len(a.Names[i]) != len(o.Names[i]) {
			return false
		}
		for j := range a.Names[i] {
			if a.Names[i][j] != o.Names[i][j] {
				return false
			}
		}
	}
	return true
}

// floatsEq compares float slices (NaN equals NaN).
func floatsEq(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && !(a[i] != a[i] && b[i] != b[i]) {
			return false
		}
	}
	return true
}

// SubgridItem is optionally implemented by Items that are grid containers
// able to be subgrids (CSS Grid 2 §9).
type SubgridItem interface {
	// SubgridItems returns the in-flow children of the item, or ok=false
	// when the item cannot be a subgrid (not a grid container, or forced
	// to establish an independent formatting context).
	SubgridItems() (items []Item, ok bool)
	// SetSubgrid sets the parent tracks used by the item's next Layout
	// calls (nil: not a subgrid).
	SetSubgrid(s *Subgrid)
}

// ContainerResult is returned by the flex and grid algorithms.
type ContainerResult struct {
	ContentH float64 // used content-box height
	// Baseline / LastBaseline of the container measured from the top of its
	// content box (NaN if none). Used when the container participates in
	// baseline alignment (inline-flex in a line, nested flex/grid).
	Baseline, LastBaseline float64
	// AbsArea (grid containers) resolves the grid area of an absolutely
	// positioned child from its grid-placement properties (CSS Grid §9.1).
	AbsArea func(cs *css.ComputedStyle) AbsArea
	// Columns / Rows (grid containers) are the used track sizes in px, in
	// track order, implicit and collapsed (0) tracks included.
	Columns, Rows []float64
	// ColumnNames / RowNames (grid containers) are the names given by the
	// track lists to each line of Columns / Rows (len(tracks)+1 entries;
	// nil when no line has a name).
	ColumnNames, RowNames [][]string
	// GridW / GridH (grid containers) are the inline / block extent of
	// the grid tracks in content-box coordinates (for scrollable overflow).
	GridW, GridH float64
}

// AbsArea is the containing block of an absolutely positioned grid child
// in the container's content-box coordinates. Edges whose Has flag is
// false are "auto": the container's padding edge.
type AbsArea struct {
	X0, X1, Y0, Y1             float64
	HasX0, HasX1, HasY0, HasY1 bool
}

// ---------------------------------------------------------------------------
// helpers shared by the algorithms

// Clamp makes v finite and within ±MaxSize (NaN → 0).
func Clamp(v float64) float64 {
	if v != v {
		return 0
	}
	if v > MaxSize {
		return MaxSize
	}
	if v < -MaxSize {
		return -MaxSize
	}
	return v
}

// Length resolves a computed length against a percentage base. ok is false
// for keywords (auto, none, min-content, ...), for fr, and for percentages
// (or calc with percentages) when base < 0.
func Length(l css.Length, base float64) (v float64, ok bool) {
	switch l.Unit {
	case css.UnitPx:
		return Clamp(l.Value), true
	case css.UnitPercent:
		if base < 0 {
			return 0, false
		}
		return Clamp(l.Value * base / 100), true
	case css.UnitCalc:
		if base < 0 && l.HasPercent() {
			return 0, false
		}
		return Clamp(l.ResolvePx(math.Max(base, 0))), true
	case css.UnitNumber:
		return Clamp(l.Value), true
	}
	if l.IsKeyword() || l.Unit == css.UnitFr {
		return 0, false
	}
	return Clamp(l.ResolvePx(math.Max(base, 0))), true
}

// LengthOr resolves l, returning def when it is not resolvable.
func LengthOr(l css.Length, base, def float64) float64 {
	if v, ok := Length(l, base); ok {
		return v
	}
	return def
}

// Margins resolves the margins (auto → 0) against cbW (percentages of the
// containing block width, also for top/bottom). auto reports which sides
// are auto.
func Margins(cs *css.ComputedStyle, cbW float64) (m Edges, auto [4]bool) {
	b := math.Max(cbW, 0)
	m.Top = LengthOr(cs.MarginTop, b, 0)
	m.Right = LengthOr(cs.MarginRight, b, 0)
	m.Bottom = LengthOr(cs.MarginBottom, b, 0)
	m.Left = LengthOr(cs.MarginLeft, b, 0)
	auto = [4]bool{cs.MarginTop.IsAuto(), cs.MarginRight.IsAuto(), cs.MarginBottom.IsAuto(), cs.MarginLeft.IsAuto()}
	return
}

// Border returns the used border widths.
// A side whose style is none or hidden has zero width (css.InitialStyle()
// keeps the initial 'medium' width with style none).
func Border(cs *css.ComputedStyle) Edges {
	w := func(v float64, s css.BorderStyle) float64 {
		if s == css.BorderStyleNone || s == css.BorderStyleHidden || !(v > 0) {
			return 0
		}
		return Clamp(v)
	}
	return Edges{w(cs.BorderTopWidth, cs.BorderTopStyle), w(cs.BorderRightWidth, cs.BorderRightStyle),
		w(cs.BorderBottomWidth, cs.BorderBottomStyle), w(cs.BorderLeftWidth, cs.BorderLeftStyle)}
}

// Padding resolves paddings against cbW (Indefinite → percentages are 0).
func Padding(cs *css.ComputedStyle, cbW float64) Edges {
	b := math.Max(cbW, 0)
	return Edges{
		math.Max(0, LengthOr(cs.PaddingTop, b, 0)),
		math.Max(0, LengthOr(cs.PaddingRight, b, 0)),
		math.Max(0, LengthOr(cs.PaddingBottom, b, 0)),
		math.Max(0, LengthOr(cs.PaddingLeft, b, 0)),
	}
}

// BorderPadding returns border+padding.
func BorderPadding(cs *css.ComputedStyle, cbW float64) Edges {
	return Border(cs).Add(Padding(cs, cbW))
}

// toBorderBox converts a specified size to a border-box size honoring
// box-sizing. bp is the border+padding sum along that axis.
func toBorderBox(cs *css.ComputedStyle, v, bp float64) float64 {
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return math.Max(v, bp)
	}
	return v + bp
}

// specSize resolves a width/height-like property to a border-box size.
func specSize(cs *css.ComputedStyle, l css.Length, base, bp float64) (float64, bool) {
	v, ok := Length(l, base)
	if !ok {
		return 0, false
	}
	return toBorderBox(cs, math.Max(v, 0), bp), true
}

// Width resolves the width property to a border-box width; ok=false when
// auto (or a keyword, or a percentage against an indefinite base).
// bpH = horizontal border+padding.
func Width(cs *css.ComputedStyle, cbW, bpH float64) (float64, bool) {
	return specSize(cs, cs.Width, cbW, bpH)
}

// Height resolves the height property to a border-box height.
func Height(cs *css.ComputedStyle, cbH, bpV float64) (float64, bool) {
	return specSize(cs, cs.Height, cbH, bpV)
}

// MinMaxWidth returns the border-box min-width (0 when auto/unresolvable)
// and max-width (+Inf when none/unresolvable).
func MinMaxWidth(cs *css.ComputedStyle, cbW, bpH float64) (lo, hi float64) {
	lo, ok := specSize(cs, cs.MinWidth, cbW, bpH)
	if !ok {
		lo = bpH
	}
	hi, ok = specSize(cs, cs.MaxWidth, cbW, bpH)
	if !ok {
		hi = math.Inf(1)
	}
	return lo, hi
}

// MinMaxHeight is MinMaxWidth for heights.
func MinMaxHeight(cs *css.ComputedStyle, cbH, bpV float64) (lo, hi float64) {
	lo, ok := specSize(cs, cs.MinHeight, cbH, bpV)
	if !ok {
		lo = bpV
	}
	hi, ok = specSize(cs, cs.MaxHeight, cbH, bpV)
	if !ok {
		hi = math.Inf(1)
	}
	return lo, hi
}

// ClampSize applies max then min (CSS: min-* wins over max-*).
func ClampSize(v, lo, hi float64) float64 {
	if v > hi {
		v = hi
	}
	if v < lo {
		v = lo
	}
	return v
}

// Gap resolves row-gap / column-gap ("normal" → 0) against base.
func Gap(l css.Length, base float64) float64 {
	if l.IsNormal() {
		return 0
	}
	return math.Max(0, LengthOr(l, math.Max(base, 0), 0))
}
