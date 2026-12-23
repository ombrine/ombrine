package ui

import (
	"image"
	"math"
	"strconv"
	"strings"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/platform"
)

// The element picker ("Block element…" in the shield popup and the page
// context menu), uBlock Origin's element picker and zapper in small.
//
// While it is on, the pointer over the page goes to the picker instead
// of the page: the page sees no events (only the wheel still scrolls
// it), and the highlight and the panel are drawn by the browser over the
// page's frame, so the page can neither observe nor spoof them. Hovering
// highlights an element; a click picks it and the panel proposes
// cosmetic filters from specific to generic, with a live preview and
// the number of elements each hides. "Create" adds the filter to My
// filters (applied to every page from then on), "Zap" hides the element
// on this page only. Esc, a right click or "Quit" leave.

type epickUI struct {
	on      bool
	t       *tab
	url     string // the page picked on: leaving it ends the picker
	seq     int    // drops callbacks of an earlier picker
	hover   engine.PickInfo
	hovPend bool        // a hover request is out
	hovNext image.Point // the latest pointer position while one is out
	hovHave bool
	sel     engine.PickInfo // the picked element (sel.OK)
	choice  int             // index in sel.Filters
	preview bool
	matches []image.Rectangle
	count   int
	msg     string
	press   string // the panel control pressed
	ctl     []pickCtl
	panel   geom.Rect // chrome px
	lastPt  image.Point
}

type pickCtl struct {
	id string
	r  geom.Rect
}

const (
	pickPanelW = 440.0
	pickRowH   = 24.0
	pickRows   = 7
)

// colPickHover, colPickLine, colPickSel, colPickSelLn, colPickMatch: theme.go

// startEPick enters the picker on tab t; with at, the element at that
// page frame point (a context menu's) is picked at once.
func (b *Browser) startEPick(t *tab, at image.Point, pick bool) {
	if t == nil || t.page == nil || b.contentBlocker() == nil {
		return
	}
	b.endEPick()
	pk := &b.epick
	pk.seq++
	*pk = epickUI{on: true, t: t, url: t.url, seq: pk.seq, preview: true}
	b.closePopup()
	b.dirtyPg = true
	if pick {
		b.epickSelect(at)
	}
}

// endEPick leaves the picker (the preview goes; created filters and
// zapped elements stay).
func (b *Browser) endEPick() {
	pk := &b.epick
	if !pk.on {
		return
	}
	if pk.t != nil && pk.t.page != nil && b.hasTab(pk.t) {
		pk.t.page.PickerEnd()
	}
	seq := pk.seq
	*pk = epickUI{seq: seq + 1}
	b.dirtyPg = true
}

// pickerLive ends the picker when its tab is no longer shown or left the
// page.
func (b *Browser) epickLive() bool {
	pk := &b.epick
	if !pk.on {
		return false
	}
	if t := b.cur(); t != pk.t || t == nil || t.url != pk.url || t.dialog != nil || t.print != nil {
		b.endEPick()
		return false
	}
	return true
}

// pickerCallback wraps a page callback: run on the UI goroutine, dropped
// if the picker changed meanwhile.
func (b *Browser) epickCallback(fn func(engine.PickInfo)) func(engine.PickInfo) {
	seq := b.epick.seq
	return func(info engine.PickInfo) {
		b.post(func() {
			if b.epick.on && b.epick.seq == seq {
				fn(info)
				b.dirtyPg = true
			}
		})
	}
}

func (b *Browser) epickHover(pt image.Point) {
	pk := &b.epick
	if pk.hovPend {
		pk.hovNext, pk.hovHave = pt, true
		return
	}
	pk.hovPend = true
	pk.t.page.PickerHover(pt.X, pt.Y, b.epickCallback(func(info engine.PickInfo) {
		pk.hovPend = false
		pk.hover = info
		if pk.hovHave {
			pk.hovHave = false
			b.epickHover(pk.hovNext)
		}
	}))
}

func (b *Browser) epickSelect(pt image.Point) {
	pk := &b.epick
	pk.t.page.PickerSelect(pt.X, pt.Y, b.epickCallback(b.epickPicked))
}

// pickerPicked shows a picked element's filters (the most specific
// chosen first, as uBO's slider starts).
func (b *Browser) epickPicked(info engine.PickInfo) {
	pk := &b.epick
	pk.msg = ""
	if !info.OK || len(info.Filters) == 0 {
		pk.sel, pk.matches, pk.count = engine.PickInfo{}, nil, 0
		pk.msg = "Nothing to block here."
		return
	}
	pk.sel = info
	pk.choice = 0
	b.epickPreview()
}

func (b *Browser) epickFilter() string {
	pk := &b.epick
	if !pk.sel.OK || pk.choice < 0 || pk.choice >= len(pk.sel.Filters) {
		return ""
	}
	return pk.sel.Filters[pk.choice]
}

func (b *Browser) epickPreview() {
	pk := &b.epick
	pk.t.page.PickerPreview(b.epickFilter(), pk.preview, b.epickCallback(func(info engine.PickInfo) {
		pk.matches, pk.count = info.Matches, info.Count
	}))
}

func (b *Browser) epickCreate() {
	pk := &b.epick
	f := b.epickFilter()
	svc := b.contentBlocker()
	if f == "" || svc == nil {
		return
	}
	if err := svc.AddUserRule(f); err != nil {
		pk.msg = "Not saved: " + err.Error()
		if b.prof != nil && b.prof.InMemory() {
			pk.msg = "Filters cannot be saved in a private window."
		}
		b.dirtyPg = true
		return
	}
	pk.t.page.PickerCommit(f)
	b.epick.on = false // PickerCommit ended the page side
	b.endEPickQuiet()
}

func (b *Browser) epickZap() {
	pk := &b.epick
	pt := pk.lastPt
	pk.t.page.PickerZap(pt.X, pt.Y, nil)
	b.endEPickQuiet()
}

// endEPickQuiet resets the UI state without telling the page (it was
// told already).
func (b *Browser) endEPickQuiet() {
	seq := b.epick.seq
	b.epick = epickUI{seq: seq + 1}
	b.dirtyPg = true
}

// pickerMouse handles the pointer while the picker is on.
func (b *Browser) epickMouse(e platform.MouseEvent) bool {
	if !b.epickLive() {
		return false
	}
	pk := &b.epick
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	inPanel := pk.panel.Contains(geom.Pt(x, y))
	if e.Y < b.ch && !inPanel {
		if e.Kind == platform.MouseDown {
			b.endEPick() // a click in the toolbar leaves the picker
		}
		return false
	}
	pt := image.Pt(e.X, e.Y-b.ch)
	switch e.Kind {
	case platform.MouseMove:
		if !inPanel && !pk.sel.OK {
			b.epickHover(pt)
		}
	case platform.MouseDown:
		pk.press = ""
		if e.Button == platform.ButtonRight {
			b.endEPick()
			return true
		}
		if inPanel {
			pk.press = b.epickCtlAt(x, y)
		}
	case platform.MouseUp:
		if e.Button != platform.ButtonLeft {
			return true
		}
		if inPanel {
			if id := b.epickCtlAt(x, y); id != "" && id == pk.press {
				b.epickAct(id)
			}
			pk.press = ""
			return true
		}
		pk.lastPt = pt
		b.epickSelect(pt)
	}
	return true
}

func (b *Browser) epickCtlAt(x, y float64) string {
	for _, c := range b.epick.ctl {
		if c.r.Contains(geom.Pt(x, y)) {
			return c.id
		}
	}
	return ""
}

func (b *Browser) epickAct(id string) {
	pk := &b.epick
	switch {
	case id == "quit":
		b.endEPick()
	case id == "create":
		b.epickCreate()
	case id == "zap":
		b.epickZap()
	case id == "preview":
		pk.preview = !pk.preview
		b.epickPreview()
	case id == "up" || id == "down":
		d := 1
		if id == "down" {
			d = -1
		}
		pk.t.page.PickerParent(d, b.epickCallback(b.epickPicked))
	case id == "more", id == "less":
		if id == "more" && pk.choice > 0 {
			pk.choice--
		} else if id == "less" && pk.choice < len(pk.sel.Filters)-1 {
			pk.choice++
		}
		b.epickPreview()
	case len(id) > 4 && id[:4] == "row:":
		if n, err := strconv.Atoi(id[4:]); err == nil && n >= 0 && n < len(pk.sel.Filters) {
			pk.choice = n
			b.epickPreview()
		}
	}
	b.dirtyPg = true
}

// pickerKey: Esc leaves, Enter creates, arrows change the filter.
func (b *Browser) epickKey(e platform.KeyEvent) bool {
	if !b.epickLive() || !e.Down || b.addrFocus {
		return false
	}
	switch e.Key {
	case "Escape":
		b.endEPick()
	case "Enter":
		if b.epickFilter() != "" {
			b.epickCreate()
		}
	case "ArrowUp":
		b.epickAct("more")
	case "ArrowDown":
		b.epickAct("less")
	case "PageUp":
		b.epickAct("up")
	case "PageDown":
		b.epickAct("down")
	default:
		return false
	}
	return true
}

// paintEPick draws the highlight and the panel over the page frame.
func (b *Browser) paintEPick(dirty image.Rectangle) image.Rectangle {
	pk := &b.epick
	if !pk.on || b.buf == nil {
		return image.Rectangle{}
	}
	if !b.epickLive() {
		return image.Rect(0, b.ch, b.w, b.h) // the page was repainted (dirtyPg)
	}
	area := image.Rect(0, b.ch, b.w, b.h)
	if !dirty.Overlaps(area) {
		return image.Rectangle{}
	}
	if dirty.Intersect(area) != area {
		b.paintPage() // the overlay covers the whole page frame
	}
	p := b.painter(b.buf)
	toChrome := func(r image.Rectangle) geom.Rect {
		return geom.Rect{Min: geom.Pt(float64(r.Min.X)/b.scale, float64(r.Min.Y+b.ch)/b.scale),
			Max: geom.Pt(float64(r.Max.X)/b.scale, float64(r.Max.Y+b.ch)/b.scale)}
	}
	top := float64(b.ch) / b.scale
	p.c.Save()
	p.c.ClipRect(geom.Rect{Min: geom.Pt(0, top), Max: geom.Pt(b.uiW(), b.uiH())})
	if pk.sel.OK && (!pk.preview || pk.count == 0) {
		// with the preview the elements are gone: nothing to mark
		for _, m := range pk.matches {
			p.c.StrokeRect(toChrome(m).Inset(1, 1, 1, 1), gfx.StrokeStyle{Width: 2}, colPickMatch)
		}
		r := toChrome(pk.sel.Rect)
		p.rect(r, colPickSel)
		p.c.StrokeRect(r, gfx.StrokeStyle{Width: 2}, colPickSelLn)
	} else if !pk.sel.OK && pk.hover.OK {
		r := toChrome(pk.hover.Rect)
		p.rect(r, colPickHover)
		p.c.StrokeRect(r, gfx.StrokeStyle{Width: 1.5}, colPickLine)
		b.epickTag(p, r, pk.hover.Label, top)
	}
	p.c.Restore()
	b.paintEPickPanel(p, top)
	return area
}

// pickerTag labels the hovered element ("div.ad-box").
func (b *Browser) epickTag(p *painter, r geom.Rect, label string, top float64) {
	if label == "" {
		return
	}
	old := p.size
	p.size = 11
	w := math.Min(p.measure(label)+10, 360)
	y := r.Min.Y - 18
	if y < top {
		y = math.Min(r.Max.Y, b.uiH()-18)
	}
	tr := geom.RectXYWH(math.Max(0, math.Min(r.Min.X, b.uiW()-w)), y, w, 17)
	p.round(tr, 3, colPickLine)
	p.text(label, tr.Min.X+5, p.baseline(tr.Min.Y, tr.H()), w-8, colOnAccent)
	p.size = old
}

func (b *Browser) paintEPickPanel(p *painter, top float64) {
	pk := &b.epick
	pk.ctl = pk.ctl[:0]
	w := math.Min(pickPanelW, b.uiW()-24)
	rows := 0
	if pk.sel.OK {
		rows = min(len(pk.sel.Filters), pickRows)
	}
	h := 70.0
	if pk.sel.OK {
		h = 170 + float64(rows)*pickRowH
	}
	if pk.msg != "" {
		h += 20
	}
	x := b.uiW() - w - 24 // clear of the page's scroll bar
	y := b.uiH() - h - 12
	if y < top+8 {
		y = top + 8
	}
	panel := geom.RectXYWH(x, y, w, h)
	// keep the panel away from the element being picked
	if hr := pk.hover.Rect; !pk.sel.OK && pk.hover.OK {
		c := geom.Rect{Min: geom.Pt(float64(hr.Min.X)/b.scale, float64(hr.Min.Y+b.ch)/b.scale),
			Max: geom.Pt(float64(hr.Max.X)/b.scale, float64(hr.Max.Y+b.ch)/b.scale)}
		if !c.Intersect(panel).Empty() && c.W() < b.uiW()/2 {
			panel = geom.RectXYWH(12, y, w, h)
		}
	}
	pk.panel = panel
	p.round(panel.Inset(-1, -1, -1, -1), 9, colPopupLine)
	p.round(panel, 8, colPopup)
	cx, cy := panel.Min.X+14, panel.Min.Y+10
	inner := w - 28
	p.text("Block element", cx, cy+13, inner-120, colText)
	b.epickButton(p, "quit", "Quit", geom.RectXYWH(panel.Max.X-14-56, cy-2, 56, 24), false)
	cy += 26
	if !pk.sel.OK {
		hint := "Point at an element of the page and click to pick it. Esc to leave."
		if pk.hover.OK {
			hint = "Click to pick " + pk.hover.Label
		}
		p.text(hint, cx, cy+13, inner, colTextDim)
		cy += 22
		if pk.msg != "" {
			p.text(pk.msg, cx, cy+13, inner, colError)
		}
		return
	}
	p.text("Picked "+pk.sel.Label, cx, cy+13, inner-140, colTextDim)
	b.epickButton(p, "up", "Parent", geom.RectXYWH(panel.Max.X-14-136, cy-2, 64, 22), !pk.sel.Up)
	b.epickButton(p, "down", "Child", geom.RectXYWH(panel.Max.X-14-66, cy-2, 66, 22), !pk.sel.Down)
	cy += 28
	p.text("More specific", cx, cy+10, 0, colTextDim)
	old := p.size
	p.size = 11
	// the filters, specific to generic (a vertical slider of choices)
	first := 0
	if pk.choice >= pickRows {
		first = pk.choice - pickRows + 1
	}
	cy += 16
	for i := first; i < len(pk.sel.Filters) && i < first+pickRows; i++ {
		r := geom.RectXYWH(cx, cy, inner, pickRowH-2)
		if i == pk.choice {
			p.round(r, 4, colSelRow)
		}
		// the slider track and knob
		p.rect(geom.RectXYWH(cx+7, cy, 2, pickRowH), colTrack)
		knob := colIconOff
		if i == pk.choice {
			knob = colFocus
		}
		p.round(geom.RectXYWH(cx+3, cy+pickRowH/2-6, 10, 10), 5, knob)
		p.text(pk.sel.Filters[i], cx+22, p.baseline(cy, pickRowH-2), inner-26, colText)
		pk.ctl = append(pk.ctl, pickCtl{id: "row:" + strconv.Itoa(i), r: r})
		cy += pickRowH
	}
	p.size = old
	p.text("More generic", cx, cy+10, 0, colTextDim)
	cy += 18
	n := "Hides no element on this page"
	switch {
	case pk.count == 1:
		n = "Hides 1 element on this page"
	case pk.count > 1:
		n = "Hides " + strconv.Itoa(pk.count) + " elements on this page"
	}
	p.text(n, cx, cy+14, inner-110, colText)
	b.epickCheck(p, "preview", "Preview", pk.preview, geom.RectXYWH(panel.Max.X-14-96, cy, 96, 20))
	cy += 26
	if pk.msg != "" {
		p.text(pk.msg, cx, cy+12, inner, colError)
		cy += 20
	}
	b.epickButton(p, "create", "Create", geom.RectXYWH(panel.Max.X-14-80, cy, 80, 26), false)
	b.epickButton(p, "zap", "Zap", geom.RectXYWH(panel.Max.X-14-80-8-64, cy, 64, 26), false)
	p.size = 11
	p.text("Create: add to My filters. Zap: hide on this page only.", cx, cy+17, inner-170, colTextDim)
	p.size = old
}

func (b *Browser) epickButton(p *painter, id, label string, r geom.Rect, disabled bool) {
	primary := id == "create"
	switch {
	case primary:
		p.round(r, 4, colFocus)
	default:
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
	}
	c := colLink
	if primary {
		c = colOnAccent
	}
	if disabled {
		c = colIconOff
	}
	tw := p.measure(label)
	p.text(label, r.Min.X+(r.W()-tw)/2, p.baseline(r.Min.Y, r.H()), r.W(), c)
	if !disabled {
		b.epick.ctl = append(b.epick.ctl, pickCtl{id: id, r: r})
	}
}

func (b *Browser) epickCheck(p *painter, id, label string, on bool, r geom.Rect) {
	box := geom.RectXYWH(r.Min.X, r.Min.Y+3, 14, 14)
	if on {
		p.round(box, 3, colFocus)
		p.line(box.Min.X+3, box.Min.Y+7, box.Min.X+6, box.Min.Y+10, 1.6, colOnAccent)
		p.line(box.Min.X+6, box.Min.Y+10, box.Min.X+11, box.Min.Y+4, 1.6, colOnAccent)
	} else {
		p.strokeRound(box, 3, 1.2, colIconOff)
	}
	p.text(label, box.Max.X+6, p.baseline(r.Min.Y, r.H()), r.W()-20, colText)
	b.epick.ctl = append(b.epick.ctl, pickCtl{id: id, r: r})
}

// pickerMenuEntry adds "Block element…" to the page context menu of a
// web page with content blocking on: the element under the pointer is
// picked at once (a menu opened from the keyboard just enters the
// picker).
func (b *Browser) epickMenuEntry(t *tab, m engine.ContextMenu, es []menuEntry) []menuEntry {
	if t == nil || t.page == nil || m.Editable || b.contentBlocker() == nil {
		return es
	}
	if _, enabled, active := t.page.ContentBlocking(); !active || !enabled {
		return es
	}
	if !strings.HasPrefix(t.url, "http://") && !strings.HasPrefix(t.url, "https://") {
		return es
	}
	at := image.Pt(b.mouseX, b.mouseY-b.ch)
	pick := at.Y >= 0 && b.inPage
	if len(es) > 0 && !es[len(es)-1].sep {
		es = append(es, menuEntry{sep: true})
	}
	return append(es, menuEntry{label: "Block element…", act: func() {
		if b.hasTab(t) && b.cur() == t {
			b.startEPick(t, at, pick)
		}
	}})
}
