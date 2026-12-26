package engine

import (
	"math"

	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/platform"
)

// selectPopup is the dropdown list of an open <select> (viewport coords).
type selectPopup struct {
	sel      *dom.Node
	opts     []*dom.Node
	rect     geom.Rect
	rowH     float64
	hi       int
	first    int
	rows     int
	dragging bool    // dragging the popup scrollbar thumb
	dragOff  float64 // pointer y minus thumb top when drag began
	// af is set for the autofill dropdown of a text field (sel is the
	// field then; autofill.go)
	af *afMenu
}

// count returns the number of rows.
func (pp *selectPopup) count() int {
	if pp.af != nil {
		return len(pp.af.rows)
	}
	return len(pp.opts)
}

func (pp *selectPopup) disabled(i int) bool {
	return pp.af == nil && pp.opts[i].IsDisabled()
}

const popupMaxRows = 14

func (ds *docState) openSelectPopup(sel *dom.Node) {
	t := ds.layoutTree()
	if t == nil {
		return
	}
	if ds.in.popup != nil && ds.in.popup.sel == sel {
		ds.in.popup = nil
		ds.p.dirty = true
		return
	}
	if ds.touchSelectSheet(sel) { // touchforms.go: the ui's list sheet on touch screens
		return
	}
	bb, ok := t.BorderBox(sel)
	if !ok {
		return
	}
	opts := sel.Options()
	if len(opts) == 0 {
		return
	}
	if len(opts) > 5000 {
		opts = opts[:5000]
	}
	face := ds.p.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	w := bb.W()
	for _, o := range opts {
		if mw := text.Measure(face, 13, o.OptionText(), text.ShapeOptions{}) + 24; mw > w {
			w = mw
		}
	}
	vp := ds.viewport()
	w = math.Min(w, vp.W)
	rowH := 20.0
	rows := len(opts)
	if rows > popupMaxRows {
		rows = popupMaxRows
	}
	h := float64(rows)*rowH + 2
	x := bb.Min.X - ds.scrollX
	y := bb.Max.Y - ds.scrollY
	if y+h > vp.H && bb.Min.Y-ds.scrollY-h >= 0 {
		y = bb.Min.Y - ds.scrollY - h
	}
	if x+w > vp.W {
		x = vp.W - w
	}
	if x < 0 {
		x = 0
	}
	pp := &selectPopup{sel: sel, opts: opts, rect: geom.RectXYWH(x, y, w, h), rowH: rowH, rows: rows}
	pp.hi = sel.SelectedIndex()
	if pp.hi < 0 {
		pp.hi = 0
	}
	pp.ensureVisible()
	ds.in.popup = pp
	ds.p.dirty = true
}

func (pp *selectPopup) ensureVisible() {
	if pp.hi < pp.first {
		pp.first = pp.hi
	}
	if pp.hi >= pp.first+pp.rows {
		pp.first = pp.hi - pp.rows + 1
	}
	if pp.first < 0 {
		pp.first = 0
	}
}

func (pp *selectPopup) rowAt(x, y float64) int {
	if !pp.rect.Contains(geom.Pt(x, y)) {
		return -1
	}
	i := pp.first + int((y-pp.rect.Min.Y-1)/pp.rowH)
	if i < 0 || i >= pp.count() {
		return -1
	}
	return i
}

// scrollTrack returns the scrollbar track hit rectangle and thumb vertical
// bounds when the popup is scrollable.
func (pp *selectPopup) scrollTrack() (track geom.Rect, thumbY, thumbH float64, ok bool) {
	n := len(pp.opts)
	if pp.af != nil || n <= pp.rows || pp.rows <= 0 {
		return geom.Rect{}, 0, 0, false
	}
	r := pp.rect
	trackH := r.H() - 4
	if trackH <= 0 {
		return geom.Rect{}, 0, 0, false
	}
	th := math.Max(16, trackH*float64(pp.rows)/float64(n))
	ty := r.Min.Y + 2 + (trackH-th)*float64(pp.first)/float64(n-pp.rows)
	track = geom.RectXYWH(r.Max.X-10, r.Min.Y+2, 10, trackH)
	return track, ty, th, true
}

// scrollToThumb updates pp.first from pointer y during a scrollbar drag.
func (pp *selectPopup) scrollToThumb(y float64) bool {
	track, _, th, ok := pp.scrollTrack()
	if !ok {
		return false
	}
	maxFirst := len(pp.opts) - pp.rows
	span := track.H() - th
	var frac float64
	if span > 0 {
		frac = (y - pp.dragOff - track.Min.Y) / span
	}
	if frac < 0 {
		frac = 0
	} else if frac > 1 {
		frac = 1
	}
	first := min(max(int(math.Round(frac*float64(maxFirst))), 0), maxFirst)
	if first != pp.first {
		pp.first = first
		return true
	}
	return false
}

// popupMouse handles pointer input while the popup is open.
func (ds *docState) popupMouse(e platform.MouseEvent) bool {
	pp := ds.in.popup
	x, y := ds.in.mx, ds.in.my
	row := pp.rowAt(x, y)
	switch e.Kind {
	case platform.MouseMove:
		if pp.dragging {
			if e.Buttons&1 == 0 {
				pp.dragging = false
				return true
			}
			if pp.scrollToThumb(y) {
				ds.p.dirty = true
			}
			return true
		}
		if row >= 0 && row != pp.hi {
			pp.hi = row
			ds.p.dirty = true
		}
		return row >= 0
	case platform.MouseDown:
		if track, ty, th, ok := pp.scrollTrack(); ok && track.Contains(geom.Pt(x, y)) {
			pp.dragging = true
			if y >= ty && y <= ty+th {
				pp.dragOff = y - ty
			} else {
				pp.dragOff = th / 2
				pp.scrollToThumb(y)
			}
			ds.p.dirty = true
			return true
		}
		if row >= 0 {
			if pp.af != nil {
				// autofill.go: a pick is a press and a release on the
				// same row, both after the delay
				pp.af.pressRow, pp.af.pressOK = row, ds.afCanPick(pp)
			}
			return true
		}
		ds.in.popup = nil
		ds.p.dirty = true
		if pp.af != nil {
			return false // the press goes on to the page (and the field)
		}
		// a press on the select itself just closes the popup
		if t := ds.layoutTree(); t != nil {
			if bb, ok := t.BorderBox(pp.sel); ok && bb.Contains(geom.Pt(x+ds.scrollX, y+ds.scrollY)) {
				return true
			}
		}
		return false
	case platform.MouseUp:
		if pp.dragging {
			pp.dragging = false
			return true
		}
		if pp.af != nil {
			m := pp.af
			pressRow, pressOK := m.pressRow, m.pressOK
			m.pressRow, m.pressOK = -1, false
			if row < 0 {
				return false
			}
			// autofill.go: no picks right after it appeared or moved, from
			// a press that began elsewhere (press-drag-release, a long
			// press on the field), or from a dropdown not fully on screen
			if pressRow == row && pressOK && ds.afCanPick(pp) {
				ds.choosePopup(row)
			}
			return true
		}
		if row >= 0 {
			ds.choosePopup(row)
			return true
		}
	}
	return false
}

func (ds *docState) choosePopup(i int) {
	pp := ds.in.popup
	if pp != nil && pp.af != nil {
		ds.afChoose(i)
		return
	}
	if pp == nil || i < 0 || i >= len(pp.opts) {
		return
	}
	o := pp.opts[i]
	if o.IsDisabled() {
		return
	}
	ds.in.popup = nil
	ds.p.dirty = true
	ds.setSelectIndex(pp.sel, i)
}

func (ds *docState) setSelectIndex(sel *dom.Node, i int) {
	if sel.SelectedIndex() == i {
		return
	}
	sel.SetSelectedIndex(i)
	ds.p.dirty = true
	in := dom.NewEvent("input", true, false)
	in.Composed = true
	ds.dispatch(sel, in)
	ds.dispatch(sel, dom.NewEvent("change", true, false))
}

func (ds *docState) popupKey(k platform.KeyEvent) bool {
	pp := ds.in.popup
	move := func(d int) {
		i := pp.hi
		for step := 0; step < pp.count(); step++ {
			i += d
			if i < 0 || i >= pp.count() {
				return
			}
			if !pp.disabled(i) {
				pp.hi = i
				pp.ensureVisible()
				ds.p.dirty = true
				return
			}
		}
	}
	if pp.af != nil {
		// the autofill dropdown takes navigation keys only; typing goes
		// on to the field
		switch k.Key {
		case "ArrowDown":
			move(1)
		case "ArrowUp":
			move(-1)
		case "Enter":
			if pp.hi < 0 {
				ds.in.popup = nil
				ds.p.dirty = true
				return false
			}
			if k.Repeat || !ds.afCanPick(pp) {
				// autofill.go: the same delay as for clicks (the
				// dropdown may also have been closed by the check)
				return true
			}
			ds.choosePopup(pp.hi)
		case "Escape":
			ds.in.popup = nil
			ds.p.dirty = true
		default:
			if k.Key == "Tab" || k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
				ds.in.popup = nil
				ds.p.dirty = true
			}
			return false
		}
		return true
	}
	switch k.Key {
	case "ArrowDown":
		if k.Mods.Alt() {
			ds.in.popup = nil
			ds.p.dirty = true
			return true
		}
		move(1)
	case "ArrowUp":
		if k.Mods.Alt() {
			ds.in.popup = nil
			ds.p.dirty = true
			return true
		}
		move(-1)
	case "Enter", " ":
		ds.choosePopup(pp.hi)
	case "Escape", "F4":
		ds.in.popup = nil
		ds.p.dirty = true
	case "Tab":
		ds.in.popup = nil
		ds.p.dirty = true
		return false
	default:
		ds.popupNavKey(k) // selectkeys.go: Home, End, PageUp/Down, type-ahead
		return true
	}
	return true
}

// cycleSelect moves a closed select's selection with arrow keys.
func (ds *docState) cycleSelect(sel *dom.Node, down bool) {
	opts := sel.Options()
	i := sel.SelectedIndex()
	for step := 0; step < len(opts); step++ {
		if down {
			i++
		} else {
			i--
		}
		if i < 0 || i >= len(opts) {
			return
		}
		if !opts[i].IsDisabled() {
			ds.setSelectIndex(sel, i)
			return
		}
	}
}

// paintPopup draws the open select popup (canvas in viewport CSS px).
func (ds *docState) paintPopup(c *gfx.Canvas) {
	pp := ds.in.popup
	if pp == nil {
		return
	}
	if pp.af != nil {
		ds.afPaint(c, pp)
		return
	}
	r := pp.rect
	c.SetShadow(gfx.Shadow{OffsetY: 2, Blur: 6, Color: gfx.SolidRGBA(0, 0, 0, 80)})
	c.FillRect(r, gfx.SolidRGBA(255, 255, 255, 255))
	c.SetShadow(gfx.Shadow{})
	c.StrokeRect(r.Inset(0.5, 0.5, 0.5, 0.5), gfx.StrokeStyle{Width: 1}, gfx.SolidRGBA(150, 150, 150, 255))
	face := ds.p.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	m := text.MetricsAt(face, 13)
	c.Save()
	c.ClipRect(r)
	for row := 0; row < pp.rows; row++ {
		i := pp.first + row
		if i >= len(pp.opts) {
			break
		}
		o := pp.opts[i]
		y := r.Min.Y + 1 + float64(row)*pp.rowH
		col := gfx.SolidRGBA(20, 20, 20, 255)
		if i == pp.hi {
			c.FillRect(geom.RectXYWH(r.Min.X+1, y, r.W()-2, pp.rowH), gfx.SolidRGBA(30, 110, 230, 255))
			col = gfx.SolidRGBA(255, 255, 255, 255)
		}
		if o.IsDisabled() {
			col = gfx.SolidRGBA(160, 160, 160, 255)
		}
		indent := 8.0
		if o.Parent != nil && o.Parent.IsHTMLElement("optgroup") {
			indent = 18
		}
		base := y + (pp.rowH-(m.Ascent+m.Descent))/2 + m.Ascent
		drawString(c, face, 13, o.OptionText(), r.Min.X+indent, base, col)
	}
	if n := len(pp.opts); n > pp.rows && pp.rows > 0 {
		// scroll position (the wheel and the keys scroll the list)
		th := math.Max(16, (r.H()-4)*float64(pp.rows)/float64(n))
		ty := r.Min.Y + 2 + (r.H()-4-th)*float64(pp.first)/float64(n-pp.rows)
		c.FillRect(geom.RectXYWH(r.Max.X-6, ty, 4, th), gfx.SolidRGBA(0, 0, 0, 90))
	}
	c.Restore()
}

// drawString draws s with its baseline at (x, y).
func drawString(c *gfx.Canvas, face text.Face, size float64, s string, x, y float64, paint gfx.Paint) {
	if s == "" || face == nil {
		return
	}
	g := text.Shape(face, size, s, text.ShapeOptions{})
	text.DrawText(c, g, geom.Pt(x, y), paint)
}
