package textgrid

import (
	"image"
	"image/color"
	"math"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Limits on the work one paint does (hostile documents).
const (
	maxFillCells  = 1 << 16 // cells tested with Path.Contains per fill (more: bounds only)
	maxDecos      = 1 << 16
	maxLayerDepth = 256
)

// cellPainter is the vector sink: it receives the drawing operations of
// Tree.Paint and puts them into the grid.
type cellPainter struct {
	g      *Grid
	base   []uint8 // per cell: glyph baseline - row top + 1 (0: no glyph)
	decos  []deco
	alpha  []float64 // layer opacity stack
	images []imageRect
	// canvasDone: the first fill covering the whole canvas (the root
	// background) was seen
	canvasDone bool
	docW, docH float64
	vocc       []bool // cells taken by sideways characters (vertical writing)
	// borders in paint order (borders.go): the boxes, the list of the
	// boxes stroking each cell (head: per cell, an index into links), the
	// work done
	bx    []borderBox
	head  []uint32
	links []borderLink
	bwork int
}

// deco is a thin horizontal fill: a text decoration line candidate.
type deco struct {
	x0, x1, y float64
	col       Color
}

type imageRect struct {
	r   geom.Rect // device px, visible part (clipped)
	dst geom.Rect // device px, the whole image
	src geom.Rect // source pixels drawn into dst
	img image.Image
}

func (p *cellPainter) opacity() float64 {
	a := 1.0
	for _, v := range p.alpha {
		a *= v
	}
	return a
}

// colorOf returns the colour of a paint (gradients: the average of their
// stops; patterns: none) and its alpha.
func colorOf(paint gfx.Paint) (Color, float64) {
	var c color.Color
	switch v := paint.(type) {
	case gfx.Solid:
		if v.A == 0 {
			return 0, 0
		}
		return RGB(v.R, v.G, v.B), float64(v.A) / 255
	case color.NRGBA:
		if v.A == 0 {
			return 0, 0
		}
		return RGB(v.R, v.G, v.B), float64(v.A) / 255
	case color.Color:
		c = v
	case *gfx.LinearGradient:
		return stopsColor(v.Stops)
	case *gfx.RadialGradient:
		return stopsColor(v.Stops)
	case *gfx.ConicGradient:
		return stopsColor(v.Stops)
	}
	if c == nil {
		return 0, 0
	}
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	if n.A == 0 {
		return 0, 0
	}
	return RGB(n.R, n.G, n.B), float64(n.A) / 255
}

func stopsColor(stops []gfx.GradientStop) (Color, float64) {
	var r, g, b, a float64
	n := 0
	for _, s := range stops {
		if s.Color == nil {
			continue
		}
		c := color.NRGBAModel.Convert(s.Color).(color.NRGBA)
		w := float64(c.A) / 255
		r += float64(c.R) * w
		g += float64(c.G) * w
		b += float64(c.B) * w
		a += w
		n++
		if n > 64 {
			break
		}
	}
	if n == 0 || a == 0 {
		return 0, 0
	}
	return RGB(uint8(r/a), uint8(g/a), uint8(b/a)), a / float64(n)
}

// blend composes c with alpha a over dst.
func blend(dst, c Color, a float64) Color {
	if a >= 0.999 || !dst.Valid() {
		if a < 0.35 && !dst.Valid() {
			return 0 // faint tint over the default background: ignore
		}
		return c
	}
	r0, g0, b0 := dst.RGB()
	r1, g1, b1 := c.RGB()
	mix := func(x, y uint8) uint8 { return uint8(float64(x)*(1-a) + float64(y)*a + 0.5) }
	return RGB(mix(r0, r1), mix(g0, g1), mix(b0, b1))
}

// clipBounds returns the device bounds of the clip chain of st (an
// infinite rectangle when unclipped).
func clipBounds(st *gfx.VectorState) geom.Rect {
	r := geom.Rect{Min: geom.Pt(-1e9, -1e9), Max: geom.Pt(1e9, 1e9)}
	for c, n := st.Clip, 0; c != nil && n < 300; c, n = c.Parent, n+1 {
		if c.Path == nil {
			continue
		}
		r = r.Intersect(c.CTM.TransformRect(c.Path.Bounds()))
	}
	return r
}

// lastClip returns device rectangle r clipped by the last clip of st
// only (a border side's own clip, not the overflow clips around it).
func lastClip(r geom.Rect, st *gfx.VectorState) geom.Rect {
	if c := st.Clip; c != nil && c.Path != nil {
		r = r.Intersect(c.CTM.TransformRect(c.Path.Bounds()))
	}
	return r
}

// cellRange returns the cells whose centres are in device rectangle r.
func (p *cellPainter) cellRange(r geom.Rect) (c0, r0, c1, r1 int) {
	g := p.g
	c0 = clampInt(int(math.Ceil((r.Min.X-CellW/2)/CellW)), 0, g.Cols)
	c1 = clampInt(int(math.Ceil((r.Max.X-CellW/2)/CellW)), 0, g.Cols)
	r0 = clampInt(int(math.Ceil((r.Min.Y-CellH/2)/CellH)), 0, g.Rows)
	r1 = clampInt(int(math.Ceil((r.Max.Y-CellH/2)/CellH)), 0, g.Rows)
	return
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func finiteRect(r geom.Rect) bool {
	for _, v := range []float64{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

// isRect reports whether p is a single axis-aligned rectangle (in user
// space) and returns it.
func isRect(p *gfx.Path) (geom.Rect, bool) {
	vs, pts := p.Verbs(), p.Points()
	if n := len(vs); n > 1 && vs[n-1] == gfx.VerbMoveTo && vs[n-2] == gfx.VerbClose {
		vs = vs[:n-1] // Path.Rect ends with a move back to the start
	}
	if len(vs) < 4 || len(vs) > 6 || len(pts) < 4 {
		return geom.Rect{}, false
	}
	if vs[0] != gfx.VerbMoveTo {
		return geom.Rect{}, false
	}
	n := 0
	for _, v := range vs[1:] {
		switch v {
		case gfx.VerbLineTo:
			n++
		case gfx.VerbClose:
		default:
			return geom.Rect{}, false
		}
	}
	if n < 3 || n > 4 || len(pts) < n+1 {
		return geom.Rect{}, false
	}
	q := pts[:n+1]
	if n == 4 && q[4] != q[0] {
		return geom.Rect{}, false
	}
	for i := 0; i < 4; i++ {
		a, b := q[i], q[(i+1)%4]
		if a.X != b.X && a.Y != b.Y {
			return geom.Rect{}, false
		}
	}
	b := p.Bounds()
	return b, true
}

// Fill implements gfx.VectorSink: solid fills become cell backgrounds;
// thin horizontal fills are text decoration candidates.
func (p *cellPainter) Fill(path *gfx.Path, rule gfx.FillRule, paint gfx.Paint, st *gfx.VectorState) {
	if path == nil || path.Empty() {
		return
	}
	col, a := colorOf(paint)
	a *= st.Alpha * p.opacity()
	visible := col.Valid() && a >= 0.05
	ctm := st.CTM
	ub := path.Bounds()
	full := ctm.TransformRect(ub)
	db := full.Intersect(clipBounds(st))
	side := lastClip(full, st)
	if !finiteRect(db) || db.Empty() || !visible {
		// a border painted invisibly (opacity 0) or clipped out by an
		// overflow clip
		if finiteRect(side) && !side.Empty() {
			p.borderEvent(side, side, false)
		}
		return
	}
	if turned(ctm) && db.W() < 3*CellW && db.H() < 2*CellH {
		// a small turned shape: a part of an icon (a chevron drawn as
		// two sides of a box turned by 45 degrees) has no character
		p.hideTurned(db)
		return
	}
	if p.borderEvent(db, side, true) {
		// the cells of a box's border: its box-drawing characters show it
		return
	}
	g := p.g
	if !p.canvasDone {
		// the first fill covering the whole canvas is the root background
		if db.Min.X <= 0 && db.Min.Y <= 0 && db.Max.X >= p.docW-1 && db.Max.Y >= math.Min(p.docH, CellH*float64(g.Rows))-1 {
			p.canvasDone = true
			if a > 0.5 {
				g.CanvasBG = col
			}
		}
	}
	if db.W() < CellW && db.H() < CellH*0.6 && db.W() >= 2 && db.H() >= 2 && squarish(db) {
		// a small shape: list bullet (disc or square)
		mark := '•'
		if _, ok := isRect(path); ok {
			mark = '▪'
		}
		p.bullet(db, mark, col)
		return
	}
	if db.H() < 5 && db.W() >= 4 {
		if len(p.decos) < maxDecos {
			p.decos = append(p.decos, deco{db.Min.X, db.Max.X, (db.Min.Y + db.Max.Y) / 2, col})
		}
		return
	}
	c0, r0, c1, r1 := p.cellRange(db)
	if c0 >= c1 || r0 >= r1 {
		return
	}
	axis := ctm.B == 0 && ctm.C == 0
	_, rect := isRect(path)
	exact := rect && axis || (c1-c0)*(r1-r0) > maxFillCells
	var inv geom.Matrix
	if !exact {
		var ok bool
		if inv, ok = ctm.Invert(); !ok {
			return
		}
	}
	for r := r0; r < r1; r++ {
		row := g.Cells[r*g.Cols : (r+1)*g.Cols]
		for c := c0; c < c1; c++ {
			if !exact {
				pt := inv.Apply(geom.Pt(float64(c)*CellW+CellW/2, float64(r)*CellH+CellH/2))
				if !path.Contains(pt, rule) {
					continue
				}
			}
			cell := &row[c]
			cell.BG = blend(cell.BG, col, a)
			if a >= 0.9 && p.head != nil && float64(c)*CellW+CellW/2 > db.Min.X && float64(r)*CellH+CellH/2 > db.Min.Y {
				// an opaque box painted over borders hides them (not
				// one covering only half of the cell: the background
				// of a box inside a border half a cell off the grid)
				p.cover(r*g.Cols + c)
			}
			if a >= 0.9 && (cell.R != 0 || c > 0 && row[c-1].W == 2) {
				// an opaque box painted over text hides it (overlays,
				// dialogs, sticky headers)
				p.clearWide(r, c)
				cell.R, cell.W = 0, 0
				cell.Attr &^= Bold | Italic | Underline | Strike | Dim
				if g.Comb != nil {
					delete(g.Comb, r*g.Cols+c)
				}
			}
		}
	}
}

// Stroke implements gfx.VectorSink (outlines, dashed borders, check
// marks: borders come from the boxes, see borders.go); small strokes are
// list bullets (circle).
func (p *cellPainter) Stroke(path *gfx.Path, s gfx.StrokeStyle, paint gfx.Paint, st *gfx.VectorState) {
	if path == nil || path.Empty() {
		return
	}
	col, a := colorOf(paint)
	a *= st.Alpha * p.opacity()
	if p.head != nil && s.Width > 0 && s.Width < 1e4 {
		// dashed and dotted borders: a stroke along the middle of the
		// band
		b := path.Bounds()
		hw := s.Width / 2
		b = geom.Rect{Min: geom.Pt(b.Min.X-hw, b.Min.Y-hw), Max: geom.Pt(b.Max.X+hw, b.Max.Y+hw)}
		full := st.CTM.TransformRect(b)
		db := full.Intersect(clipBounds(st))
		side := lastClip(full, st)
		if finiteRect(db) && !db.Empty() && col.Valid() && a >= 0.05 {
			if p.borderEvent(db, side, true) {
				return
			}
		} else if finiteRect(side) && !side.Empty() && p.borderEvent(side, side, false) {
			return
		}
	}
	if !col.Valid() || a < 0.2 {
		return
	}
	db := st.CTM.TransformRect(path.Bounds()).Intersect(clipBounds(st))
	if finiteRect(db) && db.W() < CellW && db.H() < CellH*0.6 && db.W() >= 2 && db.H() >= 2 && squarish(db) && !turned(st.CTM) && isCurve(path) {
		p.bullet(db, '◦', col)
	}
}

// isCurve reports whether p contains a curved segment (a circle list
// marker, not an open polyline such as a checkbox check mark).
func isCurve(p *gfx.Path) bool {
	for _, v := range p.Verbs() {
		if v == gfx.VerbCubicTo || v == gfx.VerbQuadTo {
			return true
		}
	}
	return false
}

// squarish reports a rectangle about as wide as tall (a list marker's
// box, not a bar or a sliver of an icon).
func squarish(r geom.Rect) bool {
	return math.Abs(r.W()-r.H()) <= math.Max(1, 0.35*math.Max(r.W(), r.H()))
}

// turned reports a transform that is neither axis-aligned nor a quarter
// turn (vertical writing).
func turned(m geom.Matrix) bool {
	return !(m.B == 0 && m.C == 0) && !(math.Abs(m.A) < 1e-6 && math.Abs(m.D) < 1e-6)
}

// hideTurned hides the borders of the small boxes under the centre of
// device rectangle d, a part of a turned icon: drawn upright they would
// be stray lines.
func (p *cellPainter) hideTurned(d geom.Rect) {
	g := p.g
	c, row := int(math.Floor((d.Min.X+d.Max.X)/2/CellW)), int(math.Floor((d.Min.Y+d.Max.Y)/2/CellH))
	if p.head == nil || c < 0 || row < 0 || c >= g.Cols || row >= g.Rows {
		return
	}
	l := p.head[row*g.Cols+c] &^ ownerCovered
	for n := 0; l != 0 && n < maxCellBoxes; n++ {
		if x := &p.bx[p.links[l].box-1]; x.state == boxPending && x.px.W() <= 4*CellW && x.px.H() <= 3*CellH {
			x.state = boxHidden
		}
		l = p.links[l].next
	}
}

// bullet puts mark into the empty cell under the centre of device
// rectangle r.
func (p *cellPainter) bullet(r geom.Rect, mark rune, col Color) {
	g := p.g
	cx, cy := (r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2
	c, row := int(math.Floor(cx/CellW)), int(math.Floor(cy/CellH))
	if c < 0 || row < 0 || c >= g.Cols || row >= g.Rows {
		return
	}
	cell := &g.Cells[row*g.Cols+c]
	if cell.R != 0 || cell.W != 0 || c > 0 && g.Cells[row*g.Cols+c-1].W == 2 {
		return
	}
	cell.R, cell.W, cell.FG = mark, 1, col
}

// Image implements gfx.VectorSink: images are remembered with their
// device rectangles (optional pixel rendering).
func (p *cellPainter) Image(src image.Image, srcRect, dstRect geom.Rect, f gfx.Filter, st *gfx.VectorState) {
	if src == nil || len(p.images) >= 4096 {
		return
	}
	d := st.CTM.TransformRect(dstRect)
	r := d.Intersect(clipBounds(st))
	if !finiteRect(r) || r.Empty() || !finiteRect(srcRect) {
		return
	}
	p.images = append(p.images, imageRect{r: r, dst: d, src: srcRect, img: src})
}

// Mask implements gfx.VectorSink (shadows, masks: ignored).
func (p *cellPainter) Mask(*image.Alpha, int, int, gfx.Paint, *gfx.VectorState) {}

// PushLayer implements gfx.VectorSink: group opacity scales colours.
func (p *cellPainter) PushLayer(o gfx.LayerOptions, st *gfx.VectorState) {
	a := o.Opacity
	if !(a >= 0) {
		a = 0
	}
	if len(p.alpha) < maxLayerDepth {
		p.alpha = append(p.alpha, math.Min(a, 1))
	} else {
		p.alpha = append(p.alpha, 1)
	}
}

// PopLayer implements gfx.VectorSink.
func (p *cellPainter) PopLayer() {
	if len(p.alpha) > 0 {
		p.alpha = p.alpha[:len(p.alpha)-1]
	}
}

// DrawGlyphs implements text.GlyphSink: the characters of a run of
// CellFace glyphs go into the cells under their pen positions.
func (p *cellPainter) DrawGlyphs(run text.ShapedRun, src string, origin geom.Point, paint gfx.Paint, stroke *gfx.StrokeStyle, st *gfx.VectorState) bool {
	if stroke != nil {
		return true // -webkit-text-stroke outlines: the fill draws the text
	}
	col, a := colorOf(paint)
	a *= st.Alpha * p.opacity()
	if !col.Valid() || a < 0.2 {
		return true // invisible text (opacity: 0, transparent colour)
	}
	clip := clipBounds(st)
	g := p.g
	ctm := st.CTM
	last := -1 // cell index of the previous glyph (combining marks)
	for _, gl := range run {
		cf, ok := gl.Face.(*text.CellFace)
		if !ok {
			continue
		}
		r := cf.CellRune(gl.ID)
		if r == 0 {
			continue
		}
		w := text.CellWidth(r)
		if w == 0 {
			if last >= 0 && isMark(r) {
				p.addComb(last, r)
			}
			continue
		}
		pt := geom.Pt(origin.X+gl.X+gl.XOffset, origin.Y+gl.Y+gl.YOffset)
		row, c, sideways, ok := p.place(ctm, pt, w, clip)
		last = -1
		if !ok {
			continue
		}
		i := row*g.Cols + c
		if privateUse(r) {
			// icon fonts put their pictures in the Private Use Areas:
			// there is no character to show (a blank cell, which leaves
			// room for the element's label)
			for k := 0; k < w; k++ {
				p.clearWide(row, c+k)
				cell := &g.Cells[i+k]
				cell.R, cell.W = 0, 0
				cell.Attr &^= Bold | Italic | Underline | Strike
				if g.Comb != nil {
					delete(g.Comb, i+k)
				}
			}
			continue
		}
		p.clearWide(row, c)
		if w == 2 {
			p.clearWide(row, c+1)
		}
		cell := &g.Cells[i]
		cell.R, cell.W = r, uint8(w)
		cell.FG = col
		if a < 0.6 && cell.BG.Valid() {
			cell.FG = blend(cell.BG, col, a)
		}
		cell.Attr &^= Bold | Italic | Underline | Strike
		if cf.Bold() {
			cell.Attr |= Bold
		}
		if cf.Italic() {
			cell.Attr |= Italic
		}
		if g.Comb != nil {
			delete(g.Comb, i)
		}
		if w == 2 {
			// the right half: no border stroke or mark of its own (it
			// would be drawn over the wide character)
			n := &g.Cells[i+1]
			n.R, n.W, n.Line = 0, 0, 0
			n.Attr &^= Border
			n.FG = col
			if g.Comb != nil {
				delete(g.Comb, i+1)
			}
		}
		if !sideways {
			pen := ctm.Apply(pt)
			if off := pen.Y - float64(row)*CellH; off >= 0 && off < 250 {
				p.base[i] = uint8(off) + 1
			}
		}
		last = i
	}
	return true
}

// place returns the cell (row, c) of a glyph w cells wide whose pen is
// at pt (user space). ok is false when it is clipped out or off the
// grid.
//
// Vertical writing modes set text sideways (the painter turns lines
// 90°): a character then advances half a row (narrow) or a row (wide)
// down a column two cells wide. Narrow characters go two to a row, side
// by side in reading order ("20" / "26" for 2026): the column keeps its
// width and every character its cell; a wide character takes a whole
// row (the next one when the previous narrow character took half of
// its row).
func (p *cellPainter) place(ctm geom.Matrix, pt geom.Point, w int, clip geom.Rect) (row, c int, sideways, ok bool) {
	g := p.g
	pen := ctm.Apply(pt)
	if math.IsNaN(pen.X) || math.IsNaN(pen.Y) || math.Abs(pen.X) > 1e7 || math.Abs(pen.Y) > 1e8 {
		return 0, 0, false, false
	}
	sideways = math.Abs(ctm.A) < 1e-6 && math.Abs(ctm.D) < 1e-6 && math.Abs(math.Abs(ctm.B)-1) < 1e-3 && math.Abs(math.Abs(ctm.C)-1) < 1e-3
	if !sideways {
		if !clip.Contains(geom.Pt(pen.X+float64(w)*CellW/2, pen.Y-CellH/4)) {
			return 0, 0, false, false
		}
		c = int(math.Floor((pen.X + CellW/2) / CellW))
		row = int(math.Floor((pen.Y - CellH*0.75 + CellH/2) / CellH))
		ok = row >= 0 && row < g.Rows && c >= 0 && c+w <= g.Cols
		return row, c, false, ok
	}
	// the centre of the glyph's cell box, turned
	cen := ctm.Apply(geom.Pt(pt.X+float64(w)*CellW/2, pt.Y-CellH/4))
	if !clip.Contains(cen) {
		return 0, 0, true, false
	}
	// half rows down the page; the column's left cell
	u := int(math.Floor((cen.Y-float64(w)*CellW/2)/CellW + 0.5))
	c0 := int(math.Floor((cen.X-CellW)/CellW + 0.5))
	if c0 < 0 || c0+2 > g.Cols || u < -2 || u > 2*g.Rows+2 {
		return 0, 0, true, false
	}
	step := 1
	if ctm.B < 0 {
		step = -1 // sideways-lr: bottom to top
	}
	if p.vocc == nil {
		p.vocc = make([]bool, len(g.Cells))
	}
	// the next free place (the layout gives narrow characters half a
	// row: a wide one after an odd number of them starts mid-row, and
	// takes the row it starts in if that is free, else the next one)
	if w == 2 && u&1 != 0 {
		if r := (u - step) >> 1; r >= 0 && r < g.Rows && !p.vocc[r*g.Cols+c0] && !p.vocc[r*g.Cols+c0+1] {
			u -= step
		}
	}
	for try := 0; try < 4; try++ {
		if w == 2 && u&1 != 0 {
			u += step
		}
		row = u >> 1
		c = c0 + u&1
		if step < 0 {
			c = c0 + 1 - u&1 // the earlier character (lower) on the left
		}
		if w == 2 {
			c = c0
		}
		if row < 0 || row >= g.Rows {
			return 0, 0, true, false
		}
		i := row*g.Cols + c
		if !p.vocc[i] && (w == 1 || !p.vocc[i+1]) {
			p.vocc[i] = true
			if w == 2 {
				p.vocc[i+1] = true
			}
			return row, c, true, true
		}
		u += step * w
	}
	return 0, 0, true, false
}

// privateUse reports a Private Use Area character (U+E000-U+F8FF,
// planes 15 and 16).
func privateUse(r rune) bool {
	return r >= 0xe000 && r <= 0xf8ff || r >= 0xf0000 && r <= 0x10fffd
}

// clearWide blanks the other half of a wide character that cell (row, c)
// is part of, before the cell is overwritten.
func (p *cellPainter) clearWide(row, c int) {
	g := p.g
	i := row*g.Cols + c
	cell := g.Cells[i]
	if cell.W == 2 && c+1 < g.Cols {
		g.Cells[i+1].R, g.Cells[i+1].W = 0, 0
	} else if cell.R == 0 && c > 0 && g.Cells[i-1].W == 2 {
		g.Cells[i-1].R, g.Cells[i-1].W = 0, 0
	}
}

func (p *cellPainter) addComb(i int, r rune) {
	g := p.g
	if g.Comb == nil {
		g.Comb = map[int]string{}
	}
	s := g.Comb[i]
	if len([]rune(s)) >= maxComb || len(g.Comb) > MaxCells/4 {
		return
	}
	g.Comb[i] = s + string(r)
}

func isMark(r rune) bool {
	return r >= 0x300 && text.CellWidth(r) == 0 && !(r >= 0x200b && r <= 0x200f) && !(r >= 0x2028 && r <= 0x206f) && r != 0xfeff
}

// applyDecos turns the thin fills recorded during painting into
// underline and line-through attributes of the text cells they run
// through.
func (p *cellPainter) applyDecos() {
	g := p.g
	for _, d := range p.decos {
		// the row whose glyph baseline is just above (underline) or
		// below (line-through) the line
		c0, _, c1, _ := p.cellRange(geom.Rect{Min: geom.Pt(d.x0, 0), Max: geom.Pt(d.x1, 1)})
		for _, cand := range []struct {
			row  int
			attr Attr
		}{
			{int(math.Floor((d.y - 2 - CellH*0.75 + CellH/2) / CellH)), Underline},
			{int(math.Floor((d.y + 5 - CellH*0.75 + CellH/2) / CellH)), Strike},
		} {
			row := cand.row
			if row < 0 || row >= g.Rows {
				continue
			}
			hit := false
			for c := c0; c < c1; c++ {
				i := row*g.Cols + c
				if p.base[i] == 0 || g.Cells[i].R == 0 && g.Cells[i].W == 0 {
					continue
				}
				b := float64(row)*CellH + float64(p.base[i]-1)
				dy := d.y - b
				if cand.attr == Underline && dy >= -0.5 && dy <= 5 || cand.attr == Strike && dy <= -1.5 && dy >= -9 {
					g.Cells[i].Attr |= cand.attr
					hit = true
				}
			}
			if hit {
				break
			}
		}
	}
}
