// Package textgrid renders a laid-out document as a grid of character
// cells for text mode (cmd/browser -text / -dump, package tui).
//
// The document must have been laid out with cell metrics (text.CellFace,
// see engine's text mode): every character is CellW px wide (East Asian
// wide characters twice that) and every line CellH px tall. Render paints
// the whole layout tree on a vector-mode canvas whose sink places the
// glyphs into cells (the glyph IDs of a CellFace encode their
// characters), turns solid fills into cell backgrounds and text
// decorations into attributes, draws box borders with box-drawing
// characters and collects the interactive elements (links, form
// controls) with the cells they cover.
//
// Cell (c, r) is the device rectangle [c*CellW, (c+1)*CellW) x [r*CellH,
// (r+1)*CellH). A glyph whose pen is at x goes to column floor((x +
// CellW/2) / CellW); a line whose top is at y goes to row floor((y +
// CellH/2) / CellH): lines and glyphs that do not overlap in the layout
// never share a cell.
package textgrid

import (
	"strings"

	"browser/dom"
)

// Cell size in CSS px (the engine's text mode lays out with these).
const (
	CellW = 8.0
	CellH = 16.0
)

// Limits: grids never exceed these, whatever the document.
const (
	MaxCols  = 1000
	MaxRows  = 50000
	MaxCells = 2 << 20
	maxElems = 20000
	maxComb  = 4 // combining marks kept per cell
)

// Color is an opaque RGB colour; 0 means none (transparent / default).
type Color uint32

// RGB returns the opaque colour (r, g, b).
func RGB(r, g, b uint8) Color { return Color(0xff000000 | uint32(r)<<16 | uint32(g)<<8 | uint32(b)) }

// Valid reports whether c is a colour (not none).
func (c Color) Valid() bool { return c != 0 }

// RGB returns the components of c.
func (c Color) RGB() (r, g, b uint8) { return uint8(c >> 16), uint8(c >> 8), uint8(c) }

// Attr are text attributes of a cell.
type Attr uint8

const (
	Bold Attr = 1 << iota
	Italic
	Underline
	Strike
	Dim    // placeholders, disabled controls
	Border // the cell is part of a box border (Line holds its strokes)
)

// Box-drawing strokes of a cell (Cell.Line): which edges the line
// segments reach, and their style.
const (
	LineUp uint8 = 1 << iota
	LineRight
	LineDown
	LineLeft
	LineDouble // double lines (border-style: double)
	LineRound  // rounded corner (border-radius)
	LineHeavy  // thick borders
)

// Cell is one character cell.
type Cell struct {
	R      rune  // character (0: blank)
	W      uint8 // 1 or 2 (wide); 0: blank or right half of a wide character
	Attr   Attr
	Line   uint8 // box-drawing strokes (Line*), drawn when R is 0
	FG, BG Color // text colour (none: default) and background (none: transparent)
	LineFG Color // border colour
	Elem   int32 // 1-based index into Grid.Elems (0: none)
}

// Grid is a rendered document.
type Grid struct {
	Cols, Rows int
	Cells      []Cell // Rows*Cols, row-major
	// Comb holds combining marks drawn with the character of a cell
	// (cell index → marks).
	Comb map[int]string
	// Elems are the interactive elements in document order.
	Elems []Elem
	// Focus is the index of the focused element in Elems (-1: none).
	Focus int
	Title string
	URL   string
	// CanvasBG is the page background (the root element's), none if
	// transparent.
	CanvasBG Color
	// Truncated: the document was taller than the cell limits allow.
	Truncated bool
	// Images are the pictures drawn over blank cells (Options.Images),
	// top-most first, not overlapping each other or any text.
	Images []Image
}

// At returns the cell at (col, row) (a blank cell outside the grid).
func (g *Grid) At(col, row int) Cell {
	if col < 0 || row < 0 || col >= g.Cols || row >= g.Rows {
		return Cell{}
	}
	return g.Cells[row*g.Cols+col]
}

// Glyph returns the character drawn in a cell: its character with any
// combining marks, a box-drawing character for border strokes, "" for a
// blank cell or the right half of a wide character.
func (g *Grid) Glyph(col, row int) string {
	c := g.At(col, row)
	if c.R != 0 {
		s := string(c.R)
		if g.Comb != nil {
			s += g.Comb[row*g.Cols+col]
		}
		return s
	}
	if c.Line != 0 {
		return string(BoxRune(c.Line))
	}
	return ""
}

// RowText returns row r as text (blank cells as spaces, wide characters
// once), trailing spaces trimmed.
func (g *Grid) RowText(r int) string {
	if r < 0 || r >= g.Rows {
		return ""
	}
	var b strings.Builder
	for c := 0; c < g.Cols; c++ {
		cell := g.Cells[r*g.Cols+c]
		if cell.R == 0 && cell.W == 0 && cell.Line == 0 {
			if c > 0 && g.Cells[r*g.Cols+c-1].W == 2 {
				continue // right half of a wide character
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteString(g.Glyph(c, r))
	}
	return strings.TrimRight(b.String(), " \u00a0") // (a row of no-break spaces is blank)
}

// ElemKind is the kind of an interactive element.
type ElemKind uint8

const (
	ElemLink ElemKind = iota
	ElemText          // single-line text field (text, search, email, url, tel, number, password, ...)
	ElemTextArea
	ElemCheckbox
	ElemRadio
	ElemSelect
	ElemButton // buttons, submit/reset/image inputs
	ElemFile   // file inputs
	ElemOther  // other focusable or clickable elements (summary, [tabindex], role=button)
)

// Rect is a rectangle of cells: columns [C0, C1), rows [R0, R1).
type Rect struct{ C0, R0, C1, R1 int }

// Empty reports whether r covers no cell.
func (r Rect) Empty() bool { return r.C1 <= r.C0 || r.R1 <= r.R0 }

// Contains reports whether cell (c, row) is in r.
func (r Rect) Contains(c, row int) bool { return c >= r.C0 && c < r.C1 && row >= r.R0 && row < r.R1 }

// Option is an option of a select element.
type Option struct {
	Label    string
	Selected bool
	Disabled bool
	Group    string // optgroup label
}

// Elem is an interactive element.
type Elem struct {
	Kind ElemKind
	// Node is the element. It belongs to the page's event loop: other
	// goroutines must only hand it back to the engine (engine.Doc text
	// mode methods), never read it.
	Node *dom.Node
	// N is the link number (1-based, links only; 0 otherwise).
	N     int
	URL   string // links: resolved href
	Text  string // visible text (links, buttons) or label
	Label string // accessible label: aria-label, title, alt, name (when the text is empty)
	Value string // text fields: value; select: selected option label
	Type  string // input type ("" for other elements)
	Name  string // form control name
	// Placeholder of an empty text field.
	Placeholder string
	Focus       bool // the element has focus
	Checked     bool
	Disabled    bool
	ReadOnly    bool
	Multiple    bool // select multiple
	Options     []Option
	MaxLength   int // -1: none
	Rects       []Rect
	Target      string // links: target attribute
	Download    bool   // links: download attribute
	// Current: a link marked aria-current="page" (the page itself, in
	// a site's nav): text mode does not focus it first.
	Current bool
	// Empty: a link with no content of its own (an overlay over other
	// text): Dump lists it without a marker in the text.
	Empty bool
	// Field is the editable area of a text field or the label area of
	// a select (inside the brackets).
	Field Rect
}

// Bounds returns the union of the element's rectangles.
func (e *Elem) Bounds() Rect {
	var u Rect
	for i, r := range e.Rects {
		if i == 0 {
			u = r
			continue
		}
		u.C0, u.R0 = min(u.C0, r.C0), min(u.R0, r.R0)
		u.C1, u.R1 = max(u.C1, r.C1), max(u.R1, r.R1)
	}
	return u
}

// IsField reports whether the element is a form control.
func (e *Elem) IsField() bool { return e.Kind != ElemLink && e.Kind != ElemOther }

// BoxRune returns the box-drawing character for strokes (Line* bits).
func BoxRune(l uint8) rune {
	dirs := l & 15
	double := l&LineDouble != 0
	heavy := l&LineHeavy != 0
	if l&LineRound != 0 && !double {
		switch dirs {
		case LineRight | LineDown:
			return '╭'
		case LineLeft | LineDown:
			return '╮'
		case LineRight | LineUp:
			return '╰'
		case LineLeft | LineUp:
			return '╯'
		}
	}
	var tab *[16]rune
	switch {
	case double:
		tab = &boxDouble
	case heavy:
		tab = &boxHeavy
	default:
		tab = &boxLight
	}
	return tab[dirs]
}

// index: up=1 right=2 down=4 left=8
var boxLight = [16]rune{
	' ', '╵', '╶', '└', '╷', '│', '┌', '├',
	'╴', '┘', '─', '┴', '┐', '┤', '┬', '┼',
}

var boxHeavy = [16]rune{
	' ', '╹', '╺', '┗', '╻', '┃', '┏', '┣',
	'╸', '┛', '━', '┻', '┓', '┫', '┳', '╋',
}

var boxDouble = [16]rune{
	' ', '║', '═', '╚', '║', '║', '╔', '╠',
	'═', '╝', '═', '╩', '╗', '╣', '╦', '╬',
}
