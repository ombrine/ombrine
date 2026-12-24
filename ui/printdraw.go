package ui

import (
	"image"
	"math"
	"strconv"
	"strings"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Layout, painting and input of the print preview overlay (print.go).
// Everything is in chrome px (window coordinates), scaled by b.scale.

const (
	printSideW   = 320.0
	printRowH    = 44.0
	printLabelW  = 112.0
	printCtlH    = 30.0
	printPad     = 20.0
	printGap     = 16.0 // between previewed pages
	printMenuRow = 28.0
)

// colPreviewBg, colError and colPrintShadow are theme tokens (theme.go)

type ctlKind int

const (
	ctlSelect ctlKind = iota
	ctlField
	ctlCheck
	ctlButton
)

// pctl is a control of the settings panel.
type pctl struct {
	id       string
	kind     ctlKind
	label    string // row label (left column), "" for none
	r        geom.Rect
	opts     []string // select
	sel      int
	field    *printField
	suffix   string // unit after a field
	checked  bool
	disabled bool
	primary  bool
	lr       geom.Rect // where label is painted (printLayoutRows)
}

type printLayoutT struct {
	area, pane, side geom.Rect
	ctls             []pctl
	summary          string
	msgY             float64
	rows             int     // rows of rowH (printLayoutRows)
	btnY             float64 // where the buttons go when the panel is full
}

func (b *Browser) printArea() geom.Rect {
	return geom.Rect{Min: geom.Pt(0, float64(b.ch)/b.scale), Max: geom.Pt(b.uiW(), b.uiH())}
}

// The options of the preview's menus, in the current language.

func pagesOpts() []string {
	return []string{i18n.T("printdraw.pages_all", "All"), i18n.T("printdraw.pages_odd", "Odd pages only"),
		i18n.T("printdraw.pages_even", "Even pages only"), i18n.T("printdraw.pages_custom", "Custom")}
}

func layoutOpts() []string {
	return []string{i18n.T("printdraw.portrait", "Portrait"), i18n.T("printdraw.landscape", "Landscape")}
}

func marginsOpts() []string {
	return []string{i18n.T("printdraw.margins_default", "Default"), i18n.T("printdraw.margins_none", "None"),
		i18n.T("printdraw.margins_minimum", "Minimum"), i18n.T("printdraw.margins_custom", "Custom")}
}

func scaleOpts() []string {
	return []string{i18n.T("printdraw.scale_default", "Default"), i18n.T("printdraw.scale_custom", "Custom")}
}

func colorOpts() []string {
	return []string{i18n.T("printdraw.color", "Color"), i18n.T("printdraw.black_white", "Black and white")}
}

// printLayout lays the overlay out.
func (b *Browser) printLayout(pp *printPreview) printLayoutT {
	l := b.printLayoutRows(pp, printRowH)
	// a tall panel (a printer with many options, a short window) gets
	// tighter rows rather than buttons below the window
	if over := l.btnY - (l.side.Max.Y - printPad - printCtlH); over > 0 && l.rows > 0 {
		l = b.printLayoutRows(pp, math.Max(printCtlH+4, printRowH-over/float64(l.rows)))
	}
	return l
}

// printLayoutRows lays the overlay out with rows rowH high. The label
// column and the settings panel grow with the translated labels and
// options (fitlayout.go), up to half the window (a narrow window keeps
// 60 px of preview); when the labels leave the controls too little
// room, they go above their controls.
func (b *Browser) printLayoutRows(pp *printPreview, rowH float64) printLayoutT {
	area := b.printArea()
	maxSide := math.Max(200, area.W()*0.5)
	if area.W() < 640 { // a phone: the settings matter more than the preview
		maxSide = math.Max(200, math.Min(360, area.W()-60))
	}
	base := math.Min(printSideW, maxSide)
	l := b.printLayoutCols(pp, rowH, base, printLabelW, false)
	p := b.painter(nil)
	need, mneed, content := printLabelW, 52.0, 0.0
	for _, c := range l.ctls {
		switch {
		case c.label == "":
		case isMarginCtl(c.id):
			mneed = math.Max(mneed, math.Ceil(p.measure(c.label)+8))
		default:
			need = math.Max(need, math.Ceil(p.measure(c.label)+12))
		}
		switch c.kind {
		case ctlSelect:
			for _, o := range c.opts {
				content = math.Max(content, math.Ceil(p.measure(o)+44))
			}
		case ctlCheck:
			content = math.Max(content, math.Ceil(p.measure(c.opts[0])+26))
		case ctlButton:
			if c.id == "more" {
				content = math.Max(content, math.Ceil(p.measure(c.opts[0])+24))
			}
		}
	}
	sw := math.Min(maxSide, math.Max(base, 2*printPad+need+content))
	half := (sw - 2*printPad - 10) / 2
	switch {
	case sw-2*printPad-need < math.Max(120, content) || half-mneed < 56:
		return b.printLayoutCols(pp, rowH, math.Min(maxSide, math.Max(base, 2*printPad+content)), 0, true)
	case sw != base || need > printLabelW || mneed > 52:
		return b.printLayoutCols(pp, rowH, sw, need, false)
	}
	return l
}

// isMarginCtl reports whether id is one of the custom margin fields.
func isMarginCtl(id string) bool { return len(id) == 2 && id[0] == 'm' }

// printLayoutCols lays the overlay out with rows rowH high, a settings
// panel sw wide, a label column labelW wide or (stack) each label above
// its control.
func (b *Browser) printLayoutCols(pp *printPreview, rowH, sw, labelW float64, stack bool) printLayoutT {
	var l printLayoutT
	l.area = b.printArea()
	l.side = geom.Rect{Min: geom.Pt(l.area.Max.X-sw, l.area.Min.Y), Max: l.area.Max}
	l.pane = geom.Rect{Min: l.area.Min, Max: geom.Pt(l.side.Min.X, l.area.Max.Y)}
	x0 := l.side.Min.X + printPad
	inner := l.side.Max.X - printPad - x0
	cx := x0 + labelW
	cw := l.side.Max.X - printPad - cx
	const stackLabelH = 18.0
	y := l.side.Min.Y + 64
	// label places c's label: left of its control, or above it (stack:
	// the control and the rest of the panel move down)
	label := func(c *pctl) {
		if c.label == "" {
			return
		}
		if stack {
			c.lr = geom.RectXYWH(x0, c.r.Min.Y, inner, stackLabelH)
			c.r = c.r.Translate(0, stackLabelH)
			y += stackLabelH
			return
		}
		c.lr = geom.RectXYWH(x0, c.r.Min.Y, labelW-8, c.r.H())
	}
	row := func(c pctl) {
		c.r = geom.RectXYWH(cx, y+(rowH-printCtlH)/2, cw, printCtlH)
		label(&c)
		l.ctls = append(l.ctls, c)
		y += rowH
		l.rows++
	}
	var dn []string
	for _, d := range pp.dests {
		dn = append(dn, d.Name)
	}
	row(pctl{id: "dest", kind: ctlSelect, label: i18n.T("printdraw.destination", "Destination"), opts: dn, sel: pp.destIdx})
	if pp.destIdx > 0 && pp.destIdx < len(pp.dests) {
		d := pp.dests[pp.destIdx]
		row(pctl{id: "copies", kind: ctlField, label: i18n.T("printdraw.copies", "Copies"), field: &pp.copies})
		if d.Color {
			cs := 0
			if pp.mono {
				cs = 1
			}
			row(pctl{id: "color", kind: ctlSelect, label: i18n.T("printdraw.color", "Color"), opts: colorOpts(), sel: cs})
		}
		if d.Duplex {
			c := pctl{id: "duplex", kind: ctlCheck, label: i18n.T("printdraw.two_sided", "Two-sided"), r: geom.RectXYWH(cx, y+10, cw, 24),
				checked: pp.twoSided, opts: []string{i18n.T("printdraw.both_sides", "Print on both sides")}}
			label(&c)
			l.ctls = append(l.ctls, c)
			y += rowH
			l.rows++
		}
		if c, err := strconv.Atoi(pp.copies.String()); d.Collate && err == nil && c > 1 {
			l.ctls = append(l.ctls, pctl{id: "collate", kind: ctlCheck, r: geom.RectXYWH(cx, y+2, cw, 24),
				checked: !pp.uncollate, opts: []string{i18n.T("printdraw.collate", "Collate")}})
			y += 32
		}
		if pp.hasMoreSettings() {
			label := i18n.T("printdraw.more_settings", "More settings")
			if pp.more {
				label = i18n.T("printdraw.fewer_settings", "Fewer settings")
			}
			l.ctls = append(l.ctls, pctl{id: "more", kind: ctlButton, r: geom.RectXYWH(cx, y+(rowH-printCtlH)/2, math.Min(cw, fitW(b.painter(nil), label, 140, 12)), printCtlH),
				opts: []string{label}})
			y += rowH
			l.rows++
			if pp.more {
				pp.printMoreRows(row)
			}
		}
	}
	row(pctl{id: "pages", kind: ctlSelect, label: i18n.T("printdraw.pages", "Pages"), opts: pagesOpts(), sel: pp.pagesMode})
	if pp.pagesMode == pagesCustom {
		row(pctl{id: "ranges", kind: ctlField, field: &pp.ranges})
	}
	lay := 0
	if pp.opts.Landscape {
		lay = 1
	}
	row(pctl{id: "layout", kind: ctlSelect, label: i18n.T("printdraw.layout", "Layout"), opts: layoutOpts(), sel: lay})
	papers := pp.papers()
	pn := make([]string, 0, len(papers))
	for _, p := range papers {
		pn = append(pn, p.name)
	}
	row(pctl{id: "paper", kind: ctlSelect, label: i18n.T("printdraw.paper_size", "Paper size"), opts: pn, sel: max(0, pp.curPaperIndex())})
	row(pctl{id: "margins", kind: ctlSelect, label: i18n.T("printdraw.margins", "Margins"), opts: marginsOpts(), sel: pp.opts.Margins})
	if pp.opts.Margins == int(engine.MarginsCustom) {
		unit := "mm"
		if pp.inches {
			unit = "in"
		}
		names := [4]string{i18n.T("printdraw.top", "Top"), i18n.T("printdraw.right", "Right"),
			i18n.T("printdraw.bottom", "Bottom"), i18n.T("printdraw.left", "Left")}
		half := (l.side.Max.X - printPad - x0 - 10) / 2
		mw := 52.0 // the label left of each field
		for _, n := range names {
			mw = math.Max(mw, math.Ceil(b.painter(nil).measure(n)+8))
		}
		if stack {
			mw = 0
		}
		for r := 0; r < 2; r++ {
			for c := 0; c < 2; c++ {
				k := []int{0, 2, 3, 1}[r*2+c] // top, bottom / left, right
				fx := x0 + float64(c)*(half+10)
				top := y + (rowH-printCtlH)/2
				fr := geom.RectXYWH(fx+mw, top, half-mw, printCtlH)
				lr := geom.RectXYWH(fx, top, mw-6, printCtlH)
				if stack {
					lr = geom.RectXYWH(fx, top, half, stackLabelH)
					fr = fr.Translate(0, stackLabelH)
				}
				l.ctls = append(l.ctls, pctl{id: "m" + strconv.Itoa(k), kind: ctlField, label: names[k], field: &pp.marg[k], suffix: unit, r: fr, lr: lr})
			}
			y += rowH
			if stack {
				y += stackLabelH
			}
			l.rows++
		}
	}
	sc := 0
	if pp.opts.ScalePct != 0 {
		sc = 1
	}
	row(pctl{id: "scale", kind: ctlSelect, label: i18n.T("printdraw.scale", "Scale"), opts: scaleOpts(), sel: sc})
	if sc == 1 {
		row(pctl{id: "scalef", kind: ctlField, field: &pp.scaleF, suffix: "%"})
	}
	y += 6
	noHF := pp.opts.Margins == int(engine.MarginsNone)
	hf := pctl{id: "hf", kind: ctlCheck, label: i18n.T("printdraw.options", "Options"), r: geom.RectXYWH(cx, y+4, cw, 24),
		checked: pp.opts.HeaderFooter && !noHF, disabled: noHF, opts: []string{i18n.T("printdraw.headers_footers", "Headers and footers")}}
	label(&hf)
	l.ctls = append(l.ctls, hf)
	y += 32
	l.ctls = append(l.ctls, pctl{id: "bg", kind: ctlCheck, r: geom.RectXYWH(cx, y+4, cw, 24), checked: pp.opts.Background,
		opts: []string{i18n.T("printdraw.background", "Background graphics")}})
	y += 40
	l.msgY = y
	l.btnY = y + 28
	by := math.Max(y+28, l.side.Max.Y-printPad-printCtlH)
	saveLabel := i18n.T("common.save", "Save")
	if pp.destIdx > 0 {
		saveLabel = i18n.T("printdraw.print", "Print")
	}
	cancel := i18n.T("common.cancel", "Cancel")
	bs, _ := btnRow(b.painter(nil), []string{saveLabel, cancel}, 88, printCtlH, 12, 10, 8, x0, l.side.Max.X-printPad, 0)
	if bs[1].Min.Y > 0 { // stacked: the panel needs the extra height
		l.btnY += bs[1].Max.Y - printCtlH
		by = math.Max(y+28, l.side.Max.Y-printPad-bs[1].Max.Y)
	}
	l.ctls = append(l.ctls,
		pctl{id: "cancel", kind: ctlButton, r: bs[1].Translate(0, by), opts: []string{cancel}},
		pctl{id: "save", kind: ctlButton, primary: true, r: bs[0].Translate(0, by), opts: []string{saveLabel},
			disabled: pp.saving || pp.invalid()})
	n := pp.printTotal()
	if pp.destIdx > 0 {
		// sheets: pages per sheet, two sides when two-sided, times the
		// copies
		if pp.numberUp > 1 {
			n = (n + pp.numberUp - 1) / pp.numberUp
		}
		if pp.twoSided && pp.destIdx < len(pp.dests) && pp.dests[pp.destIdx].Duplex {
			n = (n + 1) / 2
		}
		if c, err := strconv.Atoi(pp.copies.String()); err == nil && c > 1 && c <= 999 {
			n *= c
		}
	}
	switch {
	case pp.loading && len(pp.pages) == 0:
		l.summary = ""
	case pp.destIdx > 0:
		l.summary = i18n.T("printdraw.sheets", "{n, plural, one {# sheet of paper} other {# sheets of paper}}", "n", n)
	default:
		l.summary = i18n.T("printdraw.pages_n", "{n, plural, one {# page} other {# pages}}", "n", n)
	}
	return l
}

// invalid reports whether a setting is invalid (Save is disabled).
func (pp *printPreview) invalid() bool {
	_, err := pp.settings()
	return err != nil
}

func (l *printLayoutT) ctl(id string) *pctl {
	for i := range l.ctls {
		if l.ctls[i].id == id {
			return &l.ctls[i]
		}
	}
	return nil
}

// pageRects places the previewed pages in the pane (scrolled), and
// returns the content height.
func (pp *printPreview) pageRects(pane geom.Rect) ([]geom.Rect, float64) {
	tw := printThumbW(pane.W())
	y := pane.Min.Y + 24 - pp.scroll
	out := make([]geom.Rect, len(pp.pages))
	for i, img := range pp.pages {
		w, h := tw, tw*1.3
		if img != nil && img.Rect.Dx() > 0 {
			h = tw * float64(img.Rect.Dy()) / float64(img.Rect.Dx())
		}
		out[i] = geom.RectXYWH(pane.Min.X+(pane.W()-w)/2, y, w, h)
		y += h + printGap + 14
	}
	return out, y + pp.scroll - pane.Min.Y + 10
}

func (b *Browser) clampPrintScroll(pp *printPreview, l printLayoutT) {
	_, ch := pp.pageRects(l.pane)
	pp.scroll = math.Max(0, math.Min(pp.scroll, ch-l.pane.H()))
}

// dropRect is the open menu of select c.
func (b *Browser) dropRect(l printLayoutT, c *pctl) geom.Rect {
	h := float64(len(c.opts))*printMenuRow + 8
	r := geom.RectXYWH(c.r.Min.X, c.r.Max.Y+2, c.r.W(), h)
	if r.Max.Y > l.area.Max.Y-4 {
		r = geom.RectXYWH(c.r.Min.X, c.r.Min.Y-2-h, c.r.W(), h)
	}
	return r
}

// ---------------------------------------------------------------------------
// Painting

// paintPrint paints the current tab's print preview (or the save
// notice) over the page area when dirty touches it, and returns the
// window rectangle it painted.
func (b *Browser) paintPrint(dirty image.Rectangle) image.Rectangle {
	t := b.cur()
	areaDev := image.Rect(0, b.ch, b.w, b.h)
	if t == nil || t.print == nil {
		if !b.toastShown() || dirty.Empty() {
			return image.Rectangle{}
		}
		return b.paintPrintToast()
	}
	if dirty.Empty() {
		return image.Rectangle{}
	}
	pp := t.print
	p := b.painter(b.buf)
	l := b.printLayout(pp)
	b.clampPrintScroll(pp, l)
	// preview pane
	p.rect(l.pane, colPreviewBg)
	p.c.Save()
	p.c.ClipRect(l.pane)
	rects, _ := pp.pageRects(l.pane)
	for i, r := range rects {
		if r.Max.Y < l.pane.Min.Y || r.Min.Y > l.pane.Max.Y {
			continue
		}
		p.rect(r.Inset(-1, -1, -2, -2), colPrintShadow)
		p.rect(r, colField)
		if img := pp.pages[i]; img != nil {
			ib := img.Rect
			p.c.DrawImage(img, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())), r, true)
		}
		num := i + 1
		if i < len(pp.info.Selected) {
			num = pp.info.Selected[i] + 1
		}
		s := strconv.Itoa(num)
		p.text(s, r.Min.X+(r.W()-p.measure(s))/2, r.Max.Y+15, 0, colTextDim)
	}
	switch {
	case l.pane.W() < 120:
		// a phone: the settings leave the preview a sliver, too narrow
		// for its status
	case pp.err != nil:
		s := i18n.T("printdraw.preview_failed", "Print preview failed")
		p.text(s, l.pane.Min.X+(l.pane.W()-p.measure(s))/2, l.pane.Min.Y+l.pane.H()/2, l.pane.W()-20, colText)
		d := clipRunes(cleanDialogText(pp.err.Error(), true), 200)
		p.text(d, l.pane.Min.X+math.Max(10, (l.pane.W()-p.measure(d))/2), l.pane.Min.Y+l.pane.H()/2+20, l.pane.W()-20, colTextDim)
	case pp.loading && len(pp.pages) == 0:
		s := i18n.T("printdraw.loading", "Loading preview…")
		p.text(s, l.pane.Min.X+(l.pane.W()-p.measure(s))/2, l.pane.Min.Y+l.pane.H()/2, 0, colTextDim)
	case pp.loading:
		s := i18n.T("printdraw.updating", "Updating…")
		p.round(geom.RectXYWH(l.pane.Min.X+10, l.pane.Min.Y+10, math.Max(92, p.measure(s)+20), 24), 12, colToast)
		p.text(s, l.pane.Min.X+20, p.baseline(l.pane.Min.Y+10, 24), 0, colToastText)
	}
	p.c.Restore()
	// settings panel
	p.rect(l.side, colField)
	p.rect(geom.RectXYWH(l.side.Min.X, l.side.Min.Y, 1, l.side.H()), colBorder)
	p.size = 20
	p.text(i18n.T("printdraw.print", "Print"), l.side.Min.X+printPad, l.side.Min.Y+38, 0, colText)
	p.size = 13
	if l.summary != "" {
		p.text(l.summary, l.side.Max.X-printPad-p.measure(l.summary), l.side.Min.Y+38, 0, colTextDim)
	}
	p.rect(geom.RectXYWH(l.side.Min.X+printPad, l.side.Min.Y+54, l.side.W()-2*printPad, 1), colBorder)
	for i := range l.ctls {
		b.paintPrintCtl(p, pp, &l.ctls[i])
	}
	if pp.msg != "" {
		p.text(pp.msg, l.side.Min.X+printPad, l.msgY, l.side.W()-2*printPad, colError)
	} else if pp.saving {
		p.text(i18n.T("printdraw.saving", "Saving…"), l.side.Min.X+printPad, l.msgY, 0, colTextDim)
	}
	if pp.drop != "" {
		if c := l.ctl(pp.drop); c != nil {
			dr := b.dropRect(l, c)
			p.round(dr.Inset(-1, -1, -2, -2), 7, colPrintShadow)
			p.round(dr, 6, colField)
			for i, o := range c.opts {
				rr := geom.RectXYWH(dr.Min.X, dr.Min.Y+4+float64(i)*printMenuRow, dr.W(), printMenuRow)
				if i == pp.dropHover {
					p.rect(rr, colSel)
				}
				col := colText
				if i == c.sel {
					col = colFocus
				}
				p.text(o, rr.Min.X+12, p.baseline(rr.Min.Y, rr.H()), rr.W()-20, col)
			}
		}
	}
	if t.dialog != nil {
		b.paintDialog(t) // a JavaScript dialog stays on top
	}
	return areaDev
}

func (b *Browser) paintPrintCtl(p *painter, pp *printPreview, c *pctl) {
	if c.label != "" && !c.lr.Empty() {
		p.text(c.label, c.lr.Min.X, p.baseline(c.lr.Min.Y, c.lr.H()), c.lr.W(), colText)
	}
	focused := pp.focus == c.id
	switch c.kind {
	case ctlSelect:
		p.round(c.r, 4, colField)
		bc, bw := colBorder, 1.0
		if focused || pp.drop == c.id {
			bc, bw = colFocus, 2
		}
		p.strokeRound(c.r.Inset(bw/2, bw/2, bw/2, bw/2), 4, bw, bc)
		s := ""
		if c.sel >= 0 && c.sel < len(c.opts) {
			s = c.opts[c.sel]
		}
		p.text(s, c.r.Min.X+10, p.baseline(c.r.Min.Y, c.r.H()), c.r.W()-34, colText)
		// chevron
		cx, cy := c.r.Max.X-16, c.r.Min.Y+c.r.H()/2
		p.line(cx-4, cy-2, cx, cy+2, 1.5, colIcon)
		p.line(cx, cy+2, cx+4, cy-2, 1.5, colIcon)
	case ctlField:
		fr := c.r
		if c.suffix != "" {
			fr.Max.X -= 26
			p.text(c.suffix, fr.Max.X+6, p.baseline(c.r.Min.Y, c.r.H()), 0, colTextDim)
		}
		p.round(fr, 4, colField)
		bc, bw := colBorder, 1.0
		invalid := c.id == "ranges" && pp.msg == errPageRange.Error()
		switch {
		case invalid:
			bc, bw = colError, 2
		case focused:
			bc, bw = colFocus, 2
		}
		p.strokeRound(fr.Inset(bw/2, bw/2, bw/2, bw/2), 4, bw, bc)
		p.c.Save()
		p.c.ClipRect(fr.Inset(3, 2, 3, 2))
		f := c.field
		s := string(f.r)
		base := p.baseline(fr.Min.Y, fr.H())
		cxp := p.measure(string(f.r[:min(f.caret, len(f.r))]))
		off := math.Max(0, cxp-(fr.W()-20))
		tx := fr.Min.X + 8 - off
		if s == "" && c.id == "ranges" {
			p.text(i18n.T("printdraw.range_hint", "e.g. 1-5, 8, 11-13"), tx, base, 0, colIconOff)
		}
		p.text(s, tx, base, 0, colText)
		if focused {
			p.rect(geom.RectXYWH(tx+cxp, fr.Min.Y+7, 1.2, fr.H()-14), colText)
		}
		p.c.Restore()
	case ctlCheck:
		box := geom.RectXYWH(c.r.Min.X, c.r.Min.Y+5, 14, 14)
		col := colIcon
		if c.disabled {
			col = colIconOff
		}
		if c.checked {
			p.round(box, 2, colFocus)
			p.line(box.Min.X+3, box.Min.Y+7, box.Min.X+6, box.Min.Y+10, 1.8, colField)
			p.line(box.Min.X+6, box.Min.Y+10, box.Min.X+11, box.Min.Y+4, 1.8, colField)
		} else {
			p.strokeRound(box.Inset(0.6, 0.6, 0.6, 0.6), 2, 1.2, col)
		}
		if focused {
			p.strokeRound(box.Inset(-3, -3, -3, -3), 4, 1.5, colFocus)
		}
		tc := colText
		if c.disabled {
			tc = colIconOff
		}
		p.text(c.opts[0], box.Max.X+8, p.baseline(c.r.Min.Y, c.r.H()), c.r.W()-22, tc)
	case ctlButton:
		bg, fg := colField, colFocus
		if c.primary {
			bg, fg = colFocus, colField
			if c.disabled {
				bg = colIconOff
			}
		}
		p.round(c.r, 4, bg)
		if !c.primary {
			p.strokeRound(c.r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if focused {
			p.strokeRound(c.r.Inset(-2.5, -2.5, -2.5, -2.5), 6, 2, colFocusRing)
		}
		lw := p.measure(c.opts[0])
		p.text(c.opts[0], c.r.Min.X+(c.r.W()-lw)/2, p.baseline(c.r.Min.Y, c.r.H()), c.r.W(), fg)
	}
}

func (b *Browser) paintPrintToast() image.Rectangle {
	p := b.painter(b.buf)
	w := math.Min(p.measure(b.printUI.toast)+40, b.uiW()-16)
	r := geom.RectXYWH((b.uiW()-w)/2, b.uiH()-56, w, 36)
	p.round(r, 8, colToast)
	p.text(b.printUI.toast, r.Min.X+20, p.baseline(r.Min.Y, r.H()), r.W()-40, colToastText)
	return image.Rect(int(r.Min.X*b.scale)-1, int(r.Min.Y*b.scale)-1, int(math.Ceil(r.Max.X*b.scale))+1, int(math.Ceil(r.Max.Y*b.scale))+1)
}

// ---------------------------------------------------------------------------
// Input

// focusOrder lists the focusable controls.
func (l *printLayoutT) focusOrder() []string {
	var out []string
	for _, c := range l.ctls {
		if !c.disabled || c.kind == ctlButton && c.id == "save" {
			out = append(out, c.id)
		}
	}
	return out
}

// printKey handles a key while t's print preview is shown; false lets
// browser shortcuts through.
func (b *Browser) printKey(t *tab, e platform.KeyEvent) bool {
	pp := t.print
	ctrl := accelMods(e.Mods)
	if !e.Down {
		return !ctrl
	}
	l := b.printLayout(pp)
	c := l.ctl(pp.focus)
	defer b.printDirty(t)
	if pp.drop != "" {
		dc := l.ctl(pp.drop)
		if dc == nil || ctrl {
			pp.drop = ""
			return !ctrl
		}
		switch e.Key {
		case "Escape", "Tab":
			pp.drop = ""
		case "ArrowDown":
			pp.dropHover = min(pp.dropHover+1, len(dc.opts)-1)
		case "ArrowUp":
			pp.dropHover = max(pp.dropHover-1, 0)
		case "Home":
			pp.dropHover = 0
		case "End":
			pp.dropHover = len(dc.opts) - 1
		case "Enter", " ":
			b.printSelect(t, dc.id, pp.dropHover)
			pp.drop = ""
		}
		return true
	}
	switch {
	case e.Key == "Escape":
		b.closePrint(t)
		return true
	case e.Key == "Enter":
		if pp.focus == "cancel" {
			b.closePrint(t)
		} else {
			b.printSave(t)
		}
		return true
	case e.Key == "Tab":
		order := l.focusOrder()
		i := -1
		for k, id := range order {
			if id == pp.focus {
				i = k
			}
		}
		d := 1
		if e.Mods.Shift() {
			d = len(order) - 1
		}
		if len(order) > 0 {
			pp.focus = order[(i+d+len(order))%len(order)]
		}
		return true
	case ctrl && strings.EqualFold(e.Key, "p"):
		return true
	}
	if c != nil {
		switch c.kind {
		case ctlSelect:
			switch e.Key {
			case "ArrowDown", "ArrowRight":
				if c.sel < len(c.opts)-1 {
					b.printSelect(t, c.id, c.sel+1)
				}
				return true
			case "ArrowUp", "ArrowLeft":
				if c.sel > 0 {
					b.printSelect(t, c.id, c.sel-1)
				}
				return true
			case " ":
				pp.drop, pp.dropHover = c.id, c.sel
				return true
			}
		case ctlCheck:
			if e.Key == " " {
				b.printToggle(t, c.id)
				return true
			}
		case ctlButton:
			if e.Key == " " {
				b.printButton(t, c.id)
				return true
			}
		case ctlField:
			if b.printFieldKey(t, c, e) {
				return true
			}
		}
	}
	switch e.Key {
	case "PageDown", "ArrowDown", "PageUp", "ArrowUp", "Home", "End":
		step := 40.0
		if strings.HasPrefix(e.Key, "Page") {
			step = l.pane.H() * 0.9
		}
		switch e.Key {
		case "PageDown", "ArrowDown":
			pp.scroll += step
		case "PageUp", "ArrowUp":
			pp.scroll -= step
		case "Home":
			pp.scroll = 0
		case "End":
			pp.scroll = math.Inf(1)
		}
		b.clampPrintScroll(pp, l)
		_, ch := pp.pageRects(l.pane)
		b.maybeMorePages(t, ch, l.pane.H())
		return true
	}
	return !ctrl
}

func (b *Browser) printFieldKey(t *tab, c *pctl, e platform.KeyEvent) bool {
	f := c.field
	ctrl := accelMods(e.Mods)
	changed := false
	switch {
	case e.Key == "Backspace":
		if f.caret > 0 {
			f.r = append(f.r[:f.caret-1], f.r[f.caret:]...)
			f.caret--
			changed = true
		}
	case e.Key == "Delete":
		if f.caret < len(f.r) {
			f.r = append(f.r[:f.caret], f.r[f.caret+1:]...)
			changed = true
		}
	case e.Key == "ArrowLeft":
		f.caret = max(0, f.caret-1)
	case e.Key == "ArrowRight":
		f.caret = min(len(f.r), f.caret+1)
	case e.Key == "Home":
		f.caret = 0
	case e.Key == "End":
		f.caret = len(f.r)
	case ctrl && strings.EqualFold(e.Key, "a"):
		f.caret = len(f.r)
	case ctrl && strings.EqualFold(e.Key, "v"):
		if b.clip != nil {
			if s, err := b.clip.ReadClipboard(); err == nil {
				changed = f.insert(clipRunes(s, 512))
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		changed = f.insert(e.Text)
	default:
		return false
	}
	if changed && c.id == "copies" {
		t.print.msg = ""
		if _, err := t.print.settings(); err != nil {
			t.print.msg = err.Error()
		}
	} else if changed {
		b.settingsChanged(t, true)
	}
	return true
}

// printSelect sets select id to option i.
func (b *Browser) printSelect(t *tab, id string, i int) {
	pp := t.print
	if b.printSelectMore(t, id, i) {
		return
	}
	switch id {
	case "dest":
		// the preview depends on the destination only through its paper
		// sizes (selectPrintDest renders again when the paper changes)
		b.selectPrintDest(t, pp, i)
		b.printDirty(t)
		return
	case "color":
		pp.mono = i == 1
		b.printDirty(t)
		return
	case "pages":
		pp.pagesMode = max(0, min(i, pagesCustom))
		if pp.pagesMode == pagesCustom {
			pp.focus = "ranges"
			if pp.ranges.String() == "" {
				b.printDirty(t)
				pp.msg = ""
				return // wait for a range
			}
		}
	case "layout":
		pp.opts.Landscape = i == 1
		pp.shortEdge = pp.opts.Landscape
	case "paper":
		if papers := pp.papers(); i >= 0 && i < len(papers) {
			pp.opts.Paper = papers[i].name
		}
	case "margins":
		pp.opts.Margins = max(0, min(i, int(engine.MarginsCustom)))
	case "scale":
		if i == 1 {
			v, err := strconv.Atoi(pp.scaleF.String())
			if err != nil || v < 10 || v > 200 {
				v = 100
				pp.scaleF.set("100")
			}
			pp.opts.ScalePct = v
			pp.focus = "scalef"
		} else {
			pp.opts.ScalePct = 0
		}
	}
	b.settingsChanged(t, false)
}

func (b *Browser) printToggle(t *tab, id string) {
	pp := t.print
	switch id {
	case "hf":
		if pp.opts.Margins == int(engine.MarginsNone) {
			return
		}
		pp.opts.HeaderFooter = !pp.opts.HeaderFooter
	case "bg":
		pp.opts.Background = !pp.opts.Background
	case "duplex":
		pp.twoSided = !pp.twoSided
		// landscape pages flip on the short edge by default (calendar
		// style); More settings can change it
		pp.shortEdge = pp.opts.Landscape
		b.printDirty(t)
		return
	case "collate":
		pp.uncollate = !pp.uncollate
		b.printDirty(t)
		return
	}
	b.settingsChanged(t, false)
}

func (b *Browser) printButton(t *tab, id string) {
	switch id {
	case "save":
		b.printSave(t)
	case "cancel":
		b.closePrint(t)
	case "more":
		if pp := t.print; pp != nil {
			pp.more = !pp.more
			b.printDirty(t)
		}
	}
}

// printMouse handles a mouse event over the page area while t's print
// preview is shown (nothing reaches the page).
func (b *Browser) printMouse(t *tab, e platform.MouseEvent) {
	pp := t.print
	if b.cursor != platform.CursorDefault {
		b.cursor = platform.CursorDefault
		b.win.SetCursor(platform.CursorDefault)
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	pt := geom.Pt(x, y)
	l := b.printLayout(pp)
	if pp.drop != "" {
		c := l.ctl(pp.drop)
		if c == nil {
			pp.drop = ""
			return
		}
		dr := b.dropRect(l, c)
		in := dr.Contains(pt)
		i := int((y - dr.Min.Y - 4) / printMenuRow)
		switch e.Kind {
		case platform.MouseMove:
			if in && i >= 0 && i < len(c.opts) && i != pp.dropHover {
				pp.dropHover = i
				b.printDirty(t)
			}
		case platform.MouseDown:
			if !in {
				pp.drop = ""
				pp.pressed = "nodrop"
				b.printDirty(t)
			}
		case platform.MouseUp:
			if in && i >= 0 && i < len(c.opts) && e.Button == platform.ButtonLeft {
				b.printSelect(t, c.id, i)
				pp.drop = ""
				b.printDirty(t)
			}
		}
		return
	}
	hit := ""
	var hc *pctl
	for i := range l.ctls {
		c := &l.ctls[i]
		r := c.r
		if c.kind == ctlCheck {
			r.Max.X = math.Min(r.Max.X, r.Min.X+22+b.painter(nil).measure(c.opts[0]))
		}
		if r.Contains(pt) {
			hit, hc = c.id, c
			break
		}
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button != platform.ButtonLeft {
			return
		}
		pp.pressed = hit
		if hc == nil || hc.disabled {
			return
		}
		pp.focus = hit
		switch hc.kind {
		case ctlSelect:
			pp.drop, pp.dropHover = hit, hc.sel
		case ctlField:
			// caret at the click
			p := b.painter(nil)
			f := hc.field
			best, bd := len(f.r), math.Inf(1)
			for i := 0; i <= len(f.r); i++ {
				if d := math.Abs(hc.r.Min.X + 8 + p.measure(string(f.r[:i])) - x); d < bd {
					best, bd = i, d
				}
			}
			f.caret = best
		}
		b.printDirty(t)
	case platform.MouseUp:
		pressed := pp.pressed
		pp.pressed = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit || hc == nil || hc.disabled {
			return
		}
		switch hc.kind {
		case ctlCheck:
			b.printToggle(t, hit)
		case ctlButton:
			b.printButton(t, hit)
		}
		b.printDirty(t)
	}
}

// printWheel scrolls the previewed pages.
func (b *Browser) printWheel(t *tab, e platform.WheelEvent) {
	pp := t.print
	dy := e.DY
	switch e.DeltaMode {
	case platform.DeltaLine:
		dy *= 40
	case platform.DeltaPage:
		dy *= 400
	default:
		dy /= b.scale
	}
	if !finite(dy) {
		return
	}
	pp.scroll += dy
	l := b.printLayout(pp)
	b.clampPrintScroll(pp, l)
	_, ch := pp.pageRects(l.pane)
	b.maybeMorePages(t, ch, l.pane.H())
	b.printDirty(t)
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
