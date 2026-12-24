package ui

import (
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// Picker sheets on touch screens (touchsel.go): the <select> list sheet
// and the date, time and color pickers the engine asks for
// (engine/touchforms.go). A sheet rises from the bottom of the page area
// over a dimmed page, full width, with touch-sized rows:
//
//   - a <select>: one row per option (group headings in between), a
//     check mark on the selected ones, drag and fling scrolling; a tap
//     picks an option and closes the sheet, or for a multiple select
//     toggles it, with Cancel and Done at the bottom;
//   - date, time, datetime-local, month and week inputs: a spinner per
//     field (year, month, day, hour, minute, week) with up and down
//     buttons, the value above them, and Clear, Cancel and Done;
//   - color inputs: a grid of swatches; a tap picks one.
//
// A tap outside the sheet or the Back button cancels it. While a sheet
// is open it takes every touch.

const (
	shRowH     = 48.0
	shHeadH    = 36.0
	shFootH    = 52.0
	shPad      = 8.0
	shSpinH    = 48.0
	shLabelH   = 28.0
	shTitleH   = 52.0
	shSwatch   = 48.0
	shMaxFrac  = 0.75 // of the page area's height
	shMaxWidth = 640.0
)

// touchSheet is an open picker sheet (Browser.tch.ov.sheet).
type touchSheet struct {
	t      *tab
	sel    *engine.SelectSheet
	picked []bool // per row (multiple select)
	pick   *engine.PickerSheet
	cols   []spinCol
	scroll float64 // list scroll (chrome px)

	// layout (chrome px), from sheetLayout
	rect  geom.Rect
	list  geom.Rect
	listH float64 // content height of the list
	hits  []sheetHit
}

// spinCol is one field of a date or time picker.
type spinCol struct {
	label    string
	val      int
	min, max int
	width    int // digits shown
}

type sheetHit struct {
	kind int // shHit*
	idx  int // row, column or swatch
	dir  int // spinner: +1 up, -1 down
	r    geom.Rect
}

const (
	shHitRow = iota
	shHitSpin
	shHitSwatch
	shHitDone
	shHitCancel
	shHitClear
)

// openSelectSheet shows the list sheet for a <select> of t's page.
func (b *Browser) openSelectSheet(t *tab, s engine.SelectSheet) {
	if b.cur() != t || len(s.Rows) == 0 {
		return
	}
	sh := &touchSheet{t: t, sel: &s, picked: make([]bool, len(s.Rows))}
	first := -1
	for i, r := range s.Rows {
		sh.picked[i] = r.Selected
		if r.Selected && first < 0 {
			first = i
		}
	}
	b.showSheet(sh)
	if first >= 0 {
		// the selected option in view
		b.sheetLayout(sh)
		y := sh.rowTop(first)
		if y+shRowH > sh.list.H() {
			sh.scroll = y - (sh.list.H()-shRowH)/2
		}
	}
}

// openPickerSheet shows a date, time or color picker for t's page.
func (b *Browser) openPickerSheet(t *tab, s engine.PickerSheet) {
	if b.cur() != t {
		return
	}
	sh := &touchSheet{t: t, pick: &s}
	if s.Kind != "color" {
		sh.cols = pickerCols(s.Kind, s.Value, time.Now())
		if len(sh.cols) == 0 {
			return
		}
	}
	b.showSheet(sh)
}

func (b *Browser) showSheet(sh *touchSheet) {
	ov := &b.tch.ov
	b.stopFling()
	if ov.t != nil && ov.sel.Active {
		ov.t.page.TouchSelectionClear(false)
	}
	ov.sheet = sh
	ov.drawn = nil
	b.dirtyPg, b.dirtyCh = true, true
}

// closeSheet closes the open sheet (cancel: without an answer).
func (b *Browser) closeSheet(cancel bool) {
	ov := &b.tch.ov
	sh := ov.sheet
	if sh == nil {
		return
	}
	ov.sheet = nil
	b.stopFling()
	if cancel && sh.sel != nil {
		sh.t.page.SelectSheetDone(sh.sel.ID, nil)
	}
	b.dirtyPg, b.dirtyCh = true, true
}

// sheetDirty schedules a render of the open sheet.
func (b *Browser) sheetDirty() {
	sh := b.tch.ov.sheet
	if sh == nil || sh.rect.Empty() {
		b.dirtyPg = true
		return
	}
	o := b.pageOrigin()
	r := image.Rect(int(math.Floor(sh.rect.Min.X*b.scale)), int(math.Floor(sh.rect.Min.Y*b.scale)),
		int(math.Ceil(sh.rect.Max.X*b.scale)), int(math.Ceil(sh.rect.Max.Y*b.scale)))
	b.pgRect = b.pgRect.Union(r.Sub(o))
}

func (sh *touchSheet) rowH(i int) float64 {
	if sh.sel.Rows[i].Option < 0 {
		return shHeadH
	}
	return shRowH
}

// rowTop is row i's top in the list content.
func (sh *touchSheet) rowTop(i int) float64 {
	y := 0.0
	for k := 0; k < i && k < len(sh.sel.Rows); k++ {
		y += sh.rowH(k)
	}
	return y
}

// sheetLayout places the sheet and its hit areas (chrome px).
func (b *Browser) sheetLayout(sh *touchSheet) {
	top := float64(b.ch)/b.scale + 8
	px := float64(b.pageX()) / b.scale
	W, H := b.uiW(), b.uiH()
	w := math.Min(W-px, shMaxWidth)
	x := px + (W-px-w)/2
	maxH := math.Max(shRowH*2, (H-top)*shMaxFrac)
	sh.hits = sh.hits[:0]
	var h float64
	switch {
	case sh.sel != nil:
		sh.listH = 0
		for i := range sh.sel.Rows {
			sh.listH += sh.rowH(i)
		}
		foot := 0.0
		if sh.sel.Multiple {
			foot = shFootH
		}
		h = math.Min(sh.listH+2*shPad+foot, maxH)
		sh.rect = geom.RectXYWH(x, H-h, w, h)
		sh.list = geom.Rect{Min: geom.Pt(x, sh.rect.Min.Y+shPad), Max: geom.Pt(x+w, sh.rect.Max.Y-shPad-foot)}
		sh.scroll = math.Max(0, math.Min(sh.scroll, sh.listH-sh.list.H()))
		y := sh.list.Min.Y - sh.scroll
		for i := range sh.sel.Rows {
			rh := sh.rowH(i)
			if y+rh > sh.list.Min.Y && y < sh.list.Max.Y && sh.sel.Rows[i].Option >= 0 {
				sh.hits = append(sh.hits, sheetHit{kind: shHitRow, idx: i, r: geom.RectXYWH(x, y, w, rh)})
			}
			y += rh
			if y > sh.list.Max.Y {
				break
			}
		}
		if sh.sel.Multiple {
			b.sheetFooter(sh, false)
		}
	case sh.pick != nil && sh.pick.Kind == "color":
		cols := max(1, int((w-2*shPad)/shSwatch))
		n := len(shSwatches)
		rows := (n + cols - 1) / cols
		h = math.Min(float64(rows)*shSwatch+2*shPad+shFootH, maxH)
		sh.rect = geom.RectXYWH(x, H-h, w, h)
		gx := x + (w-float64(cols)*shSwatch)/2
		for i := range shSwatches {
			r := geom.RectXYWH(gx+float64(i%cols)*shSwatch, sh.rect.Min.Y+shPad+float64(i/cols)*shSwatch, shSwatch, shSwatch)
			sh.hits = append(sh.hits, sheetHit{kind: shHitSwatch, idx: i, r: r})
		}
		b.sheetFooter(sh, false)
	default:
		h = shTitleH + shLabelH + 3*shSpinH + shFootH + shPad
		sh.rect = geom.RectXYWH(x, H-h, w, h)
		cw := (w - 2*shPad) / float64(len(sh.cols))
		y := sh.rect.Min.Y + shTitleH + shLabelH
		for i := range sh.cols {
			cx := x + shPad + float64(i)*cw
			sh.hits = append(sh.hits,
				sheetHit{kind: shHitSpin, idx: i, dir: 1, r: geom.RectXYWH(cx, y, cw, shSpinH)},
				sheetHit{kind: shHitSpin, idx: i, dir: -1, r: geom.RectXYWH(cx, y+2*shSpinH, cw, shSpinH)})
		}
		b.sheetFooter(sh, true)
	}
}

// sheetFooter adds the bottom buttons: [Clear] … Cancel Done (no Done
// for the color grid: a tap picks).
func (b *Browser) sheetFooter(sh *touchSheet, clear bool) {
	p := b.painter(nil)
	r := sh.rect
	y := r.Max.Y - shFootH
	bw := func(s string) float64 { return p.measure(s) + 32 }
	x := r.Max.X - shPad
	if sh.pick == nil || sh.pick.Kind != "color" {
		w := bw(i18n.T("common.done", "Done"))
		x -= w
		sh.hits = append(sh.hits, sheetHit{kind: shHitDone, r: geom.RectXYWH(x, y, w, shFootH)})
	}
	w := bw(i18n.T("common.cancel", "Cancel"))
	x -= w
	sh.hits = append(sh.hits, sheetHit{kind: shHitCancel, r: geom.RectXYWH(x, y, w, shFootH)})
	if clear {
		sh.hits = append(sh.hits, sheetHit{kind: shHitClear, r: geom.RectXYWH(r.Min.X+shPad, y, bw(i18n.T("touchsheet.clear", "Clear")), shFootH)})
	}
}

// sheetTouchBegin: a finger lands while a sheet is open.
func (b *Browser) sheetTouchBegin(x, y float64) {
	b.stopFling()
}

// sheetGesture handles the gestures of a sheet's touch sequence.
func (b *Browser) sheetGesture(g gesture) {
	sh := b.tch.ov.sheet
	if sh == nil {
		return
	}
	pt := geom.Pt(g.X/b.scale, g.Y/b.scale)
	switch g.Kind {
	case gTap:
		if !sh.rect.Contains(pt) {
			b.closeSheet(true)
			return
		}
		for _, h := range sh.hits {
			if h.r.Contains(pt) && (h.kind != shHitRow || sh.list.Contains(pt)) {
				b.sheetHitAction(sh, h)
				return
			}
		}
	case gPan:
		if sh.sel != nil {
			sh.scroll += g.DY / b.scale
			b.sheetDirty()
		}
	case gPanEnd:
		if sh.sel != nil && g.VY != 0 {
			b.startFling(0, g.VY, func(dx, dy float64) {
				b.postUser(func() {
					if b.tch.ov.sheet == sh {
						sh.scroll += dy / b.scale
						b.sheetDirty()
					}
				})
			})
		}
	}
}

func (b *Browser) sheetHitAction(sh *touchSheet, h sheetHit) {
	page := sh.t.page
	switch h.kind {
	case shHitRow:
		row := sh.sel.Rows[h.idx]
		if row.Disabled || row.Option < 0 {
			return
		}
		if sh.sel.Multiple {
			sh.picked[h.idx] = !sh.picked[h.idx]
			b.sheetDirty()
			return
		}
		page.SelectSheetDone(sh.sel.ID, []int{row.Option})
		b.closeSheet(false)
	case shHitDone:
		switch {
		case sh.sel != nil:
			picked := []int{}
			for i, on := range sh.picked {
				if on && sh.sel.Rows[i].Option >= 0 {
					picked = append(picked, sh.sel.Rows[i].Option)
				}
			}
			page.SelectSheetDone(sh.sel.ID, picked)
		case sh.pick != nil:
			page.PickerSheetDone(sh.pick.ID, clampPick(pickerValue(sh.pick.Kind, sh.cols), sh.pick.Min, sh.pick.Max))
		}
		b.closeSheet(false)
	case shHitCancel:
		b.closeSheet(true)
	case shHitClear:
		page.PickerSheetDone(sh.pick.ID, "")
		b.closeSheet(false)
	case shHitSwatch:
		if h.idx >= 0 && h.idx < len(shSwatches) {
			page.PickerSheetDone(sh.pick.ID, shSwatches[h.idx])
		}
		b.closeSheet(false)
	case shHitSpin:
		spinStep(sh.cols, h.idx, h.dir, sh.pick.Kind)
		b.sheetDirty()
	}
}

// paintSheet draws the open sheet over the dimmed page.
func (b *Browser) paintSheet(dirty image.Rectangle) image.Rectangle {
	sh := b.tch.ov.sheet
	if sh == nil || b.cur() != sh.t {
		if sh != nil {
			b.closeSheet(true) // the tab changed
		}
		return image.Rectangle{}
	}
	o := b.pageOrigin()
	pw, ph := b.pageSize()
	area := image.Rect(o.X, o.Y, o.X+pw, o.Y+ph)
	d := dirty.Intersect(area)
	if d.Empty() {
		return image.Rectangle{}
	}
	b.sheetLayout(sh)
	p := b.painter(b.buf)
	toChrome := func(r image.Rectangle) geom.Rect {
		return geom.Rect{Min: geom.Pt(float64(r.Min.X)/b.scale, float64(r.Min.Y)/b.scale),
			Max: geom.Pt(float64(r.Max.X)/b.scale, float64(r.Max.Y)/b.scale)}
	}
	// the page under d was just copied from its frame: dim it
	p.c.Save()
	p.c.ClipRect(toChrome(d))
	p.rect(toChrome(area), colScrim)
	p.c.Restore()
	r := sh.rect
	var bg gfx.Path
	bg.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H()+12, gfx.UniformRadii(12))
	p.c.Save()
	p.c.ClipRect(toChrome(area))
	p.c.Fill(&bg, gfx.NonZero, colPopup)
	switch {
	case sh.sel != nil:
		b.paintSelectSheet(p, sh)
	case sh.pick.Kind == "color":
		b.paintColorSheet(p, sh)
	default:
		b.paintSpinSheet(p, sh)
	}
	for _, h := range sh.hits {
		var s string
		switch h.kind {
		case shHitDone:
			s = i18n.T("common.done", "Done")
		case shHitCancel:
			s = i18n.T("common.cancel", "Cancel")
		case shHitClear:
			s = i18n.T("touchsheet.clear", "Clear")
		default:
			continue
		}
		tw := p.measure(s)
		p.text(s, h.r.Min.X+(h.r.W()-tw)/2, p.baseline(h.r.Min.Y, h.r.H()), h.r.W(), colFocus)
	}
	p.c.Restore()
	sr := image.Rect(int(math.Floor(r.Min.X*b.scale)), int(math.Floor(r.Min.Y*b.scale)),
		int(math.Ceil(r.Max.X*b.scale)), int(math.Ceil(r.Max.Y*b.scale))).Intersect(area)
	return d.Union(sr)
}

func (b *Browser) paintSelectSheet(p *painter, sh *touchSheet) {
	l := sh.list
	p.c.Save()
	p.c.ClipRect(l)
	y := l.Min.Y - sh.scroll
	for i, row := range sh.sel.Rows {
		rh := sh.rowH(i)
		if y >= l.Max.Y {
			break
		}
		if y+rh > l.Min.Y {
			r := geom.RectXYWH(l.Min.X, y, l.W(), rh)
			on := sh.picked[i]
			if !sh.sel.Multiple {
				on = row.Selected
			}
			x := r.Min.X + 20
			if row.Indent {
				x += 16
			}
			col := colText
			switch {
			case row.Option < 0:
				col = colTextDim
			case row.Disabled:
				col = colIconOff
			}
			if on && row.Option >= 0 {
				p.rect(r, colSelRow)
				cx, cy := r.Max.X-28, r.Min.Y+rh/2
				p.line(cx-7, cy, cx-2, cy+5, 2.2, colFocus)
				p.line(cx-2, cy+5, cx+8, cy-6, 2.2, colFocus)
			}
			p.text(row.Label, x, p.baseline(r.Min.Y, rh), r.Max.X-x-48, col)
		}
		y += rh
	}
	p.c.Restore()
	if sh.listH > l.H() && l.H() > 0 {
		f0, f1 := sh.scroll/sh.listH, (sh.scroll+l.H())/sh.listH
		y0, y1 := thumbSpan(l.Min.Y, l.H(), [2]float64{f0, f1})
		p.round(geom.Rect{Min: geom.Pt(l.Max.X-6, y0), Max: geom.Pt(l.Max.X-2, y1)}, 2, colTextDim)
	}
	if sh.sel.Multiple {
		p.rect(geom.RectXYWH(sh.rect.Min.X, sh.rect.Max.Y-shFootH, sh.rect.W(), 1), colPopupLine)
	}
}

func (b *Browser) paintColorSheet(p *painter, sh *touchSheet) {
	cur := strings.ToLower(sh.pick.Value)
	for _, h := range sh.hits {
		if h.kind != shHitSwatch {
			continue
		}
		c := parseHexColor(shSwatches[h.idx])
		r := h.r.Inset(6, 6, 6, 6)
		p.round(r, 6, c)
		p.strokeRound(r, 6, 1, colPopupLine)
		if shSwatches[h.idx] == cur {
			p.strokeRound(h.r.Inset(2, 2, 2, 2), 8, 2.5, colFocus)
		}
	}
}

func (b *Browser) paintSpinSheet(p *painter, sh *touchSheet) {
	r := sh.rect
	v := pickerValue(sh.pick.Kind, sh.cols)
	tw := p.measure(v)
	p.text(v, r.Min.X+(r.W()-tw)/2, p.baseline(r.Min.Y, shTitleH), r.W(), colText)
	for _, h := range sh.hits {
		if h.kind != shHitSpin {
			continue
		}
		c := sh.cols[h.idx]
		cx := h.r.Min.X + h.r.W()/2
		if h.dir > 0 {
			lw := p.measure(c.label)
			p.text(c.label, cx-lw/2, p.baseline(h.r.Min.Y-shLabelH, shLabelH), h.r.W(), colTextDim)
			cy := h.r.Min.Y + shSpinH/2
			p.line(cx-8, cy+4, cx, cy-4, 2.2, colIcon)
			p.line(cx, cy-4, cx+8, cy+4, 2.2, colIcon)
			s := fmt.Sprintf("%0*d", c.width, c.val)
			sw := p.measure(s)
			p.text(s, cx-sw/2, p.baseline(h.r.Max.Y, shSpinH), h.r.W(), colText)
		} else {
			cy := h.r.Min.Y + shSpinH/2
			p.line(cx-8, cy-4, cx, cy+4, 2.2, colIcon)
			p.line(cx, cy+4, cx+8, cy-4, 2.2, colIcon)
		}
	}
}

// shSwatches are the color picker's choices.
var shSwatches = []string{
	"#000000", "#424242", "#757575", "#bdbdbd", "#eeeeee", "#ffffff",
	"#b71c1c", "#f44336", "#e91e63", "#9c27b0", "#673ab7", "#3f51b5",
	"#2196f3", "#03a9f4", "#00bcd4", "#009688", "#4caf50", "#8bc34a",
	"#cddc39", "#ffeb3b", "#ffc107", "#ff9800", "#ff5722", "#795548",
}

// parseHexColor parses an <input type=color> value (a page colour, not
// a chrome one); anything else is black.
func parseHexColor(s string) gfx.Solid {
	black := gfx.Solid{A: 255}
	if len(s) != 7 || s[0] != '#' {
		return black
	}
	v, err := strconv.ParseUint(s[1:], 16, 32)
	if err != nil {
		return black
	}
	return gfx.Solid{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
}

// --- date and time fields ---

// pickerCols builds the spinners of an input kind from its value (now
// when it has none or it does not parse).
func pickerCols(kind, value string, now time.Time) []spinCol {
	y, mo, d := now.Date()
	hh, mm := now.Hour(), now.Minute()
	_, wk := now.ISOWeek()
	atoi := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	ok := false
	switch kind {
	case "date", "datetime-local":
		if len(value) >= 10 && value[4] == '-' && value[7] == '-' {
			Y, ok1 := atoi(value[:4])
			M, ok2 := atoi(value[5:7])
			D, ok3 := atoi(value[8:10])
			if ok1 && ok2 && ok3 && M >= 1 && M <= 12 && D >= 1 && D <= 31 {
				y, mo, d, ok = Y, time.Month(M), D, true
			}
		}
		if ok && kind == "datetime-local" && len(value) >= 16 && (value[10] == 'T' || value[10] == ' ') && value[13] == ':' {
			H, ok1 := atoi(value[11:13])
			Mi, ok2 := atoi(value[14:16])
			if ok1 && ok2 && H < 24 && Mi < 60 && H >= 0 && Mi >= 0 {
				hh, mm = H, Mi
			}
		}
	case "month":
		if len(value) >= 7 && value[4] == '-' {
			Y, ok1 := atoi(value[:4])
			M, ok2 := atoi(value[5:7])
			if ok1 && ok2 && M >= 1 && M <= 12 {
				y, mo = Y, time.Month(M)
			}
		}
	case "week":
		if len(value) >= 8 && value[4] == '-' && (value[5] == 'W' || value[5] == 'w') {
			Y, ok1 := atoi(value[:4])
			W, ok2 := atoi(value[6:8])
			if ok1 && ok2 && W >= 1 && W <= weeksIn(Y) {
				y, wk = Y, W
			}
		} else {
			y, wk = now.ISOWeek()
		}
	case "time":
		if len(value) >= 5 && value[2] == ':' {
			H, ok1 := atoi(value[:2])
			Mi, ok2 := atoi(value[3:5])
			if ok1 && ok2 && H >= 0 && H < 24 && Mi >= 0 && Mi < 60 {
				hh, mm = H, Mi
			}
		}
	default:
		return nil
	}
	y = max(1, min(9999, y))
	yc := spinCol{label: i18n.T("touchsheet.year", "Year"), val: y, min: 1, max: 9999, width: 4}
	mc := spinCol{label: i18n.T("touchsheet.month", "Month"), val: int(mo), min: 1, max: 12, width: 2}
	dc := spinCol{label: i18n.T("touchsheet.day", "Day"), val: d, min: 1, max: daysIn(y, int(mo)), width: 2}
	dc.val = min(dc.val, dc.max)
	hc := spinCol{label: i18n.T("touchsheet.hour", "Hour"), val: hh, min: 0, max: 23, width: 2}
	mic := spinCol{label: i18n.T("touchsheet.minute", "Minute"), val: mm, min: 0, max: 59, width: 2}
	switch kind {
	case "date":
		return []spinCol{yc, mc, dc}
	case "datetime-local":
		return []spinCol{yc, mc, dc, hc, mic}
	case "month":
		return []spinCol{yc, mc}
	case "week":
		wc := spinCol{label: i18n.T("touchsheet.week", "Week"), val: wk, min: 1, max: weeksIn(y), width: 2}
		wc.val = min(wc.val, wc.max)
		return []spinCol{yc, wc}
	case "time":
		return []spinCol{hc, mic}
	}
	return nil
}

func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 12, 0, 0, 0, time.UTC).Day()
}

func weeksIn(y int) int {
	_, w := time.Date(y, 12, 28, 12, 0, 0, 0, time.UTC).ISOWeek()
	return w
}

// spinStep moves column i by dir, wrapping, and keeps the day (or week)
// within its month (or year).
func spinStep(cols []spinCol, i, dir int, kind string) {
	if i < 0 || i >= len(cols) {
		return
	}
	c := &cols[i]
	c.val += dir
	if c.val > c.max {
		c.val = c.min
	}
	if c.val < c.min {
		c.val = c.max
	}
	switch kind {
	case "date", "datetime-local":
		if len(cols) >= 3 {
			cols[2].max = daysIn(cols[0].val, cols[1].val)
			cols[2].val = min(cols[2].val, cols[2].max)
		}
	case "week":
		if len(cols) == 2 {
			cols[1].max = weeksIn(cols[0].val)
			cols[1].val = min(cols[1].val, cols[1].max)
		}
	}
}

// pickerValue formats the spinners as the input kind's value.
func pickerValue(kind string, c []spinCol) string {
	switch {
	case kind == "date" && len(c) == 3:
		return fmt.Sprintf("%04d-%02d-%02d", c[0].val, c[1].val, c[2].val)
	case kind == "datetime-local" && len(c) == 5:
		return fmt.Sprintf("%04d-%02d-%02dT%02d:%02d", c[0].val, c[1].val, c[2].val, c[3].val, c[4].val)
	case kind == "month" && len(c) == 2:
		return fmt.Sprintf("%04d-%02d", c[0].val, c[1].val)
	case kind == "week" && len(c) == 2:
		return fmt.Sprintf("%04d-W%02d", c[0].val, c[1].val)
	case kind == "time" && len(c) == 2:
		return fmt.Sprintf("%02d:%02d", c[0].val, c[1].val)
	}
	return ""
}

// clampPick keeps v within the input's min and max (same-format values
// compare as strings).
func clampPick(v, lo, hi string) string {
	if lo != "" && len(lo) == len(v) && v < lo {
		v = lo
	}
	if hi != "" && len(hi) == len(v) && v > hi {
		v = hi
	}
	return v
}
