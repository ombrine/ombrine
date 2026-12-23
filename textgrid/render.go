package textgrid

import (
	"image"
	"math"

	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout"
	"browser/style"
)

// Options control Render.
type Options struct {
	// Cols is the grid width in cells (default: the layout viewport
	// width / CellW).
	Cols int
	// Images keeps images (their cells are left to an image renderer)
	// instead of drawing [alt] placeholders.
	Images bool
}

type renderer struct {
	g    *Grid
	tree *layout.Tree
	doc  *dom.Document
	res  *style.Resolver
	opts Options
	p    *cellPainter
	hits int // overlay hit tests (elems.go covered)
}

func runeWidth(r rune) int { return text.CellWidth(r) }

// Render renders a document laid out with cell metrics into a grid. It
// must run on the goroutine that owns the document (the page's event
// loop). It never panics on hostile documents: sizes and work are
// bounded.
func Render(tree *layout.Tree, doc *dom.Document, res *style.Resolver, opts Options) (g *Grid) {
	g = &Grid{Focus: -1}
	if tree == nil || doc == nil || res == nil {
		return g
	}
	defer func() {
		if e := recover(); e != nil {
			// a bug must not take the browser down: return what there is
			g.Elems = nil
			g.Focus = -1
		}
	}()
	vp := tree.Viewport()
	cols := opts.Cols
	if cols <= 0 {
		cols = int(math.Floor(vp.W/CellW + 0.01))
	}
	cols = clampInt(cols, 1, MaxCols)
	dw, dh := tree.DocumentSize()
	if !(dh >= 0) || math.IsInf(dh, 0) {
		dh = 0
	}
	if !(dw >= 0) || math.IsInf(dw, 0) {
		dw = 0
	}
	rows := int(math.Ceil(dh/CellH)) + 1
	maxRows := min(MaxRows, MaxCells/cols)
	if rows > maxRows {
		rows = maxRows
		g.Truncated = true
	}
	g.Cols, g.Rows = cols, rows
	g.Cells = make([]Cell, cols*rows)
	g.Title = doc.Title()
	g.URL = doc.URL
	r := &renderer{g: g, tree: tree, doc: doc, res: res, opts: opts}
	r.p = &cellPainter{g: g, base: make([]uint8, cols*rows), docW: math.Max(dw, vp.W), docH: dh}

	r.borders()
	r.paint(dw, dh)
	r.p.applyDecos()
	r.elems()
	return g
}

// paint runs the layout's painter over the whole document with the cell
// sink.
func (r *renderer) paint(dw, dh float64) {
	g := r.g
	w := int(math.Ceil(math.Max(dw, float64(g.Cols)*CellW)))
	h := int(math.Ceil(math.Min(math.Max(dh, CellH), float64(g.Rows)*CellH)))
	w, h = max(w, 1), max(h, 1)
	// the canvas only needs bounds: all rows alias one (stride 0)
	img := &image.RGBA{Pix: make([]uint8, 4*w), Stride: 0, Rect: image.Rect(0, 0, w, h)}
	c := gfx.NewCanvas(img)
	c.SetVectorSink(r.p)
	r.tree.Paint(c, geom.Rect{Max: geom.Pt(float64(w), float64(h))})
}
