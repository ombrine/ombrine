// Package table implements CSS 2.1 table layout (§17): automatic and fixed
// table layout, column/row spans, the separated and collapsing border
// models, row/column sizing and vertical alignment of cells, on top of the
// formatting-context contract in package layout/fc.
//
// The caller (package layout) builds a well-formed table structure (all
// anonymous table objects already generated) and lays out the table *grid
// box* only; captions and the table wrapper box are handled by the caller.
package table

import (
	"math"

	"browser/css"
	"browser/layout/fc"
)

// Positioner receives the final rectangle of a non-item table part (rows,
// row groups), relative to the table grid box's border-box origin.
type Positioner interface {
	SetRect(x, y, w, h float64)
}

// Cell is a table cell (display: table-cell).
type Cell interface {
	fc.Item
	// SetCollapsedBorder sets the cell's used border widths for the
	// collapsing border model (half of each resolved collapsed border, per
	// CSS 2.1 §17.6.2). It is called before ContentWidths/Layout. It is
	// never called in the separated border model.
	SetCollapsedBorder(e fc.Edges)
	// ShiftContent moves the cell's in-flow content down by dy inside its
	// border box (vertical-align: middle/bottom/baseline). Called after the
	// final Layout call; calling it again replaces the previous shift.
	ShiftContent(dy float64)
}

// Slot is a cell with its spans as given by the colspan/rowspan attributes
// (already clamped by the caller: ColSpan 1..1000, RowSpan 0..65534 where 0
// means "span to the end of the row group").
type Slot struct {
	Cell             Cell
	ColSpan, RowSpan int
}

// Row is a table row (display: table-row).
type Row struct {
	Box   Positioner // may be nil
	Style *css.ComputedStyle
	Cells []Slot
}

// GroupKind distinguishes row groups.
type GroupKind int

const (
	Body GroupKind = iota
	Header
	Footer
)

// RowGroup is a row group (thead/tbody/tfoot or anonymous).
type RowGroup struct {
	Box   Positioner // may be nil (e.g. anonymous groups)
	Style *css.ComputedStyle
	Kind  GroupKind
	Rows  []Row
}

// Column is one grid column described by <col>/<colgroup> (spans already
// expanded, one entry per column). Style is the column's style (nil when
// the column only comes from a colgroup without cols), GroupStyle the style
// of the enclosing column group (nil if none).
type Column struct {
	Style      *css.ComputedStyle
	GroupStyle *css.ComputedStyle
}

// Table is the input of Layout.
type Table struct {
	// Style is the table grid box style: border, padding, width/height,
	// border-spacing, border-collapse, table-layout, direction, etc. Its
	// margins are already zero (they belong to the wrapper box).
	Style *css.ComputedStyle
	// Columns from <col>/<colgroup>; may be shorter or longer than the
	// number of columns implied by the cells.
	Columns []Column
	// Groups in document order. The first header group is laid out at the
	// top and the first footer group at the bottom regardless of position;
	// other header/footer groups are treated as bodies.
	Groups []RowGroup
	// MinWidth is a lower bound for the grid box's border-box width (the
	// captions' min-content widths: a caption wider than the columns
	// widens the grid, as in browsers). 0 = none.
	MinWidth float64
	// ForcedWidth, when HasForcedWidth is true, sets the grid box's target
	// border-box width (still floored by min-content and MinWidth), overriding
	// Style.Width (used when a table is a flex item).
	ForcedWidth    float64
	HasForcedWidth bool
	// ForcedHeight, when HasForcedHeight is true, sets the grid box's target
	// border-box height (still floored by row content heights), overriding
	// Style.Height and Style.MinHeight (used when a table is a flex item).
	ForcedHeight    float64
	HasForcedHeight bool
}

// BorderSegment is a resolved collapsed border to paint: a straight segment
// along its center line (X0,Y0)-(X1,Y1) of the given width, in the grid
// box's border-box coordinates.
type BorderSegment struct {
	X0, Y0, X1, Y1 float64
	Width          float64
	Style          css.BorderStyle
	Color          css.Color
}

// Result is the outcome of Layout.
type Result struct {
	Width, Height float64   // used border-box size of the grid box
	ContentHeight float64   // natural border-box height before Style.Height / ForcedHeight
	ColX, ColW    []float64 // column x positions / widths (border-box coords)
	RowY, RowH    []float64 // row y positions / heights in visual order
	// Borders holds every collapsed border (including the table's outer
	// border) when border-collapse is collapse; the caller then paints
	// neither the table's nor the cells' own borders. Empty otherwise.
	Borders []BorderSegment
	// Baseline is the first row's baseline from the border-box top (NaN if
	// the table has no rows).
	Baseline float64
}

// Layout lays out the table grid box. cbW/cbH are the containing block
// size (percentage base; cbH < 0 = indefinite); availW is the border-box
// width available to the grid box (containing block width minus the
// wrapper's margins). The used width follows CSS 2.1 §17.5.2: a specified
// width is a minimum (never below the minimum content width); an auto width
// is min(availW, max-content) but at least min-content.
func Layout(t *Table, cbW, cbH, availW float64) Result {
	res := Result{Baseline: math.NaN()}
	if t == nil {
		return res
	}
	cbW, cbH = sanitizeBase(cbW), sanitizeBase(cbH)
	g := build(t)
	g.setupBorders(cbW)
	W, colW := g.widths(cbW, availW)
	return g.layout(W, colW, cbH)
}

// IntrinsicWidths returns the min-content and max-content border-box widths
// of the grid box (used for shrink-to-fit contexts such as floats and
// inline-tables).
func IntrinsicWidths(t *Table, cbW float64) (minContent, maxContent float64) {
	if t == nil {
		return 0, 0
	}
	cbW = sanitizeBase(cbW)
	g := build(t)
	g.setupBorders(cbW)
	bpH := g.bp.H()
	spec, hasSpec := g.specWidth(cbW)
	if hasSpec && g.cs.TableLayout == css.TableLayoutFixed {
		w, _ := g.widths(cbW, fc.Indefinite)
		return w, w
	}
	if !hasSpec && g.cs.TableLayout == css.TableLayoutFixed && g.cs.Width.HasPercent() {
		return g.pctFixedIntrinsic(cbW)
	}
	mn, mx := gridMinMax(g.visConstraints())
	sp := g.spacingH()
	tmin, tmax := nonNeg(mn+sp+bpH), nonNeg(mx+sp+bpH)
	if hasSpec {
		v := math.Max(spec, tmin)
		return v, v
	}
	lo, hi := fc.MinMaxWidth(g.cs, cbW, bpH)
	if lo > tmin {
		tmin = nonNeg(lo)
	}
	tmax = math.Max(fc.ClampSize(tmax, lo, hi), tmin)
	return tmin, nonNeg(tmax)
}

// ContentWidths returns the content-based min-content and max-content
// border-box widths of the grid box, ignoring Style.Width / MinWidth /
// MaxWidth (fc.Item.ContentWidths semantics for flex items).
func ContentWidths(t *Table, cbW float64) (minContent, maxContent float64) {
	if t == nil {
		return 0, 0
	}
	cbW = sanitizeBase(cbW)
	g := build(t)
	g.setupBorders(cbW)
	if cbW < 0 && g.cs.TableLayout == css.TableLayoutFixed && g.cs.Width.HasPercent() {
		return g.pctFixedIntrinsic(cbW)
	}
	bpH := g.bp.H()
	mn, mx := gridMinMax(g.visConstraints())
	sp := g.spacingH()
	tmin, tmax := nonNeg(mn+sp+bpH), nonNeg(mx+sp+bpH)
	if tmax < tmin {
		tmax = tmin
	}
	return tmin, tmax
}

// pctFixedTableMax is the max-content width Blink gives a fixed-layout table
// whose percentage width cannot resolve (kTableMaxWidth); Gecko uses
// nscoord_MAX. Shrink-to-fit ancestors (flex items, floats, inline-blocks)
// therefore fill the space they are offered, as `width: 100%` intends.
const pctFixedTableMax = 1e6

// pctFixedIntrinsic returns the intrinsic widths of a fixed-layout table
// with a percentage width against an indefinite containing block: the
// min-content width is what the fixed algorithm gives with no space at all
// (the specified column / first-row cell widths, plus spacing, border and
// padding; content is ignored), the max-content width is pctFixedTableMax.
func (g *grid) pctFixedIntrinsic(cbW float64) (float64, float64) {
	bpH := g.bp.H()
	sum := 0.0
	for _, v := range g.fixedColumns(0) {
		sum += v
	}
	mn := nonNeg(sum + g.spacingH() + bpH)
	lo, hi := fc.MinMaxWidth(g.cs, cbW, bpH)
	if lo > mn {
		mn = nonNeg(lo)
	}
	mx := math.Max(fc.ClampSize(pctFixedTableMax, lo, hi), mn)
	return mn, nonNeg(mx)
}

func sanitizeBase(v float64) float64 {
	if !finite(v) || v < 0 {
		return fc.Indefinite
	}
	return fc.Clamp(v)
}
