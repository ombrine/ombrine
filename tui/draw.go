package tui

import (
	"fmt"
	"strings"
	"time"

	"browser/textgrid"
	"browser/tui/vt"
)

// Colours of the TUI's own parts (palette indexes: they follow the
// terminal's theme and degrade to 16 colours).
var (
	colLink     = vt.Indexed(12)
	colField    = vt.Indexed(3)
	colMatch    = vt.Indexed(3)
	colMatchCur = vt.Indexed(11)
	colBlack    = vt.Indexed(0)
	colErr      = vt.Indexed(9)
	colBar      = vt.Indexed(4)
	colBarText  = vt.Indexed(15)
	white       = vt.RGB(255, 255, 255)
	black       = vt.RGB(0, 0, 0)
)

func vtColor(c textgrid.Color) vt.Color {
	r, g, b := c.RGB()
	return vt.RGB(r, g, b)
}

// draw composes the screen and flushes the changes to the terminal.
func (a *app) draw() {
	s := a.scr
	s.Clear()
	s.HideCursor()
	if a.cols < 10 || a.rows < 4 {
		s.Text(0, 0, "terminal too small", 0, 0, 0)
		s.Flush()
		return
	}
	a.drawPage()
	a.drawTitle()
	a.drawStatus()
	switch a.mode {
	case modeEdit:
		a.drawEdit()
	case modeArea:
		a.drawArea()
	case modeSelect:
		a.drawPopup()
	case modeDialog:
		a.drawDialog()
	case modeHelp:
		a.drawHelp()
	}
	s.Flush()
}

func (a *app) drawPage() {
	g := a.grid
	if g == nil {
		return
	}
	s := a.scr
	pageBG := g.CanvasBG
	for y := 0; y < a.pageRows(); y++ {
		row := a.top + y
		if row >= g.Rows {
			if a.pageColors {
				for x := 0; x < a.cols; x++ {
					s.Set(x, y+1, vt.Cell{R: ' ', W: 1, BG: pageColorBG(pageBG)})
				}
			}
			continue
		}
		for x := 0; x < a.cols; x++ {
			col := a.left + x
			if col >= g.Cols {
				if a.pageColors {
					s.Set(x, y+1, vt.Cell{R: ' ', W: 1, BG: pageColorBG(pageBG)})
				}
				continue
			}
			s.Set(x, y+1, a.cellAt(g, col, row, x == 0))
		}
	}
}

func pageColorBG(c textgrid.Color) vt.Color {
	if c.Valid() {
		return vtColor(c)
	}
	return white
}

// cellAt maps grid cell (col, row) to a screen cell.
func (a *app) cellAt(g *textgrid.Grid, col, row int, leftEdge bool) vt.Cell {
	c := g.Cells[row*g.Cols+col]
	out := vt.Cell{R: ' ', W: 1}
	switch {
	case c.R != 0:
		out.R, out.W = c.R, max(1, c.W)
		if g.Comb != nil {
			out.Comb = g.Comb[row*g.Cols+col]
		}
	case c.Line != 0:
		out.R = textgrid.BoxRune(c.Line)
	case col > 0 && g.Cells[row*g.Cols+col-1].W == 2:
		if leftEdge {
			out.R = ' ' // right half of a wide character cut by the scroll
		} else {
			out = vt.Cell{W: 0}
		}
	}
	if c.Attr&textgrid.Bold != 0 {
		out.Attr |= vt.AttrBold
	}
	if c.Attr&textgrid.Italic != 0 {
		out.Attr |= vt.AttrItalic
	}
	if c.Attr&textgrid.Underline != 0 {
		out.Attr |= vt.AttrUnderline
	}
	if c.Attr&textgrid.Strike != 0 {
		out.Attr |= vt.AttrStrike
	}
	if c.Attr&textgrid.Dim != 0 {
		out.Attr |= vt.AttrDim
	}
	elem := int(c.Elem) - 1
	if a.pageColors {
		out.BG = pageColorBG(g.CanvasBG)
		if c.BG.Valid() {
			out.BG = vtColor(c.BG)
		}
		switch {
		case c.R != 0 && c.FG.Valid():
			out.FG = vtColor(c.FG)
		case c.Line != 0 && c.LineFG.Valid():
			out.FG = vtColor(c.LineFG)
		default:
			out.FG = black
		}
	} else if elem >= 0 && elem < len(g.Elems) {
		if g.Elems[elem].Kind == textgrid.ElemLink {
			out.FG = colLink
		} else if g.Elems[elem].IsField() {
			out.FG = colField
		}
	}
	if elem >= 0 && elem == a.cur && a.mode != modeEdit {
		out.Attr |= vt.AttrReverse
	}
	if in, cur := a.search.matchAt(col, row); in {
		out.FG, out.BG = colBlack, colMatch
		if cur {
			out.BG = colMatchCur
		}
		out.Attr &^= vt.AttrReverse
	}
	return out
}

func (a *app) drawTitle() {
	s := a.scr
	for x := 0; x < a.cols; x++ {
		s.Set(x, 0, vt.Cell{R: ' ', W: 1, FG: colBarText, BG: colBar})
	}
	right := a.position()
	if a.loading {
		el := time.Since(a.loadStart).Seconds()
		right = fmt.Sprintf("loading %.0fs", el)
		if el < 1 {
			right = "loading"
		}
	}
	rw := textWidth(right)
	avail := a.cols - rw - 3
	x := 1
	// The page's real origin comes first, in inverted bar colours that page
	// content cannot produce on this row (T-1, UI-01: the omnibox). It is
	// cut on the left so that the registrable end of a long host shows.
	if org := originText(a.url); org != "" && avail > 4 {
		org = elideLeft(org, avail-2)
		x += s.Text(x, 0, " "+org+" ", colBar, colBarText, vt.AttrBold)
		x++
	}
	if title := strings.TrimSpace(a.title); title != "" {
		if tw := a.cols - rw - 2 - x; tw > 3 {
			s.Text(x, 0, truncate(title, tw), colBarText, colBar, 0)
		}
	}
	s.Text(a.cols-rw-1, 0, right, colBarText, colBar, 0)
}

// position describes the scroll position (Top, Bot, All, NN%).
func (a *app) position() string {
	g := a.grid
	if g == nil {
		return ""
	}
	rows := a.pageRows()
	switch {
	case g.Rows <= rows+1: // (the grid has a row more than the document)
		return "All"
	case a.top == 0:
		return "Top"
	case a.top+rows >= g.Rows:
		return "Bot"
	}
	return fmt.Sprintf("%d%%", a.top*100/max(1, g.Rows-rows))
}

func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if textWidth(s) <= w {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		rw := max(1, vt.RuneWidth(r))
		if n+rw > w-1 {
			break
		}
		b.WriteRune(r)
		n += rw
	}
	return b.String() + "…"
}

func (a *app) drawStatus() {
	s := a.scr
	y := a.rows - 1
	if a.mode == modePrompt && a.prompt != nil {
		p := a.prompt
		lw := s.Text(0, y, p.label, 0, 0, vt.AttrBold)
		txt, cur := p.ed.view(a.cols-lw-1, false)
		s.Text(lw, y, txt, 0, 0, 0)
		s.ShowCursor(lw+cur, y)
		return
	}
	if a.status != "" {
		var fg vt.Color
		if a.statusErr {
			fg = colErr
		}
		s.Text(0, y, truncate(a.status, a.cols-1), fg, 0, 0)
		return
	}
	if a.mode == modeEdit {
		s.Text(0, y, truncate("Editing: Enter submits, Tab/arrows leave, Esc cancels", a.cols-1), 0, 0, vt.AttrDim)
		return
	}
	if e := a.elem(a.cur); e != nil {
		s.Text(0, y, truncate(a.describe(e), a.cols-1), 0, 0, 0)
		return
	}
	s.Text(0, y, truncate(a.url, a.cols-1), 0, 0, vt.AttrDim)
}

// describe is the status line text for the current element.
func (a *app) describe(e *textgrid.Elem) string {
	switch e.Kind {
	case textgrid.ElemLink:
		// marked as a link target, so that it cannot be taken for the
		// location (which the title row shows)
		u := "-> " + e.URL
		if e.Download {
			u = "-> (download) " + e.URL
		}
		return u
	case textgrid.ElemText:
		return kindName(e) + nameOf(e) + ": type to edit, Enter to edit/submit"
	case textgrid.ElemTextArea:
		return "text area" + nameOf(e) + ": Enter to edit"
	case textgrid.ElemCheckbox, textgrid.ElemRadio:
		return kindName(e) + nameOf(e) + ": Enter or space to toggle"
	case textgrid.ElemSelect:
		return "list" + nameOf(e) + " (" + e.Value + "): Enter to choose"
	case textgrid.ElemButton:
		t := e.Text
		if t == "" {
			t = e.Label
		}
		return "button [" + t + "]: Enter to press"
	}
	if e.Label != "" {
		return e.Label + ": Enter to activate"
	}
	return "Enter to activate"
}

func nameOf(e *textgrid.Elem) string {
	if e.Label != "" && e.Label != e.Name {
		return " \"" + truncate(e.Label, 40) + "\""
	}
	if e.Name != "" {
		return " " + truncate(e.Name, 40)
	}
	return ""
}

// drawEdit draws the field being edited over its cells.
func (a *app) drawEdit() {
	fe := a.edit
	e := a.elem(fe.idx)
	if e == nil {
		return
	}
	f := e.Field
	if f.Empty() && len(e.Rects) > 0 {
		f = e.Rects[0]
	}
	y := f.R0 - a.top + 1
	if y < 1 || y > a.pageRows() {
		return
	}
	x0 := max(0, f.C0-a.left)
	w := min(f.C1-a.left, a.cols) - x0
	if w < 1 {
		return
	}
	txt, cur := fe.ed.view(w, fe.mask)
	for x := 0; x < w; x++ {
		a.scr.Set(x0+x, y, vt.Cell{R: ' ', W: 1, Attr: vt.AttrUnderline | vt.AttrReverse})
	}
	a.scr.Text(x0, y, txt, 0, 0, vt.AttrUnderline|vt.AttrReverse)
	a.scr.ShowCursor(x0+min(cur, w-1), y)
}

// box draws a framed box with an optional title and returns the inner
// area.
func (a *app) box(x, y, w, h int, title string) {
	s := a.scr
	for r := 0; r < h; r++ {
		for c := 0; c < w; c++ {
			ch := ' '
			switch {
			case r == 0 && c == 0:
				ch = '┌'
			case r == 0 && c == w-1:
				ch = '┐'
			case r == h-1 && c == 0:
				ch = '└'
			case r == h-1 && c == w-1:
				ch = '┘'
			case r == 0 || r == h-1:
				ch = '─'
			case c == 0 || c == w-1:
				ch = '│'
			}
			s.Set(x+c, y+r, vt.Cell{R: ch, W: 1})
		}
	}
	if title != "" {
		s.Text(x+2, y, " "+truncate(title, w-6)+" ", 0, 0, vt.AttrBold)
	}
}

func (a *app) drawPopup() {
	pp := a.popup
	x, y, w, h := a.popupBox()
	a.box(x, y, w, h, "")
	n := h - 2
	if pp.sel < pp.top {
		pp.top = pp.sel
	}
	if pp.sel >= pp.top+n {
		pp.top = pp.sel - n + 1
	}
	for i := 0; i < n && pp.top+i < len(pp.opts); i++ {
		k := pp.top + i
		o := pp.opts[k]
		mark := "  "
		if pp.multiple {
			mark = "[ ]"
			if pp.chosen[k] {
				mark = "[x]"
			}
		} else if o.Selected {
			mark = "* "
		}
		var attr vt.Attr
		if k == pp.sel {
			attr |= vt.AttrReverse
		}
		if o.Disabled {
			attr |= vt.AttrDim
		}
		line := mark + o.Label
		for c := 1; c < w-1; c++ {
			a.scr.Set(x+c, y+1+i, vt.Cell{R: ' ', W: 1, Attr: attr})
		}
		a.scr.Text(x+1, y+1+i, truncate(line, w-2), 0, 0, attr)
	}
	if len(pp.opts) > n {
		a.scr.Text(x+w-6, y+h-1, fmt.Sprintf("%d/%d", pp.sel+1, len(pp.opts)), 0, 0, vt.AttrDim)
	}
}

func (a *app) drawDialog() {
	d := a.dialog
	w := max(30, min(a.cols-4, 70))
	lines := wrapText(d.msg, w-4, max(1, a.rows-8))
	h := len(lines) + 4
	if d.kind == "prompt" {
		h += 2
	}
	h = min(h, a.rows-1)
	x, y := (a.cols-w)/2, max(1, (a.rows-h)/2)
	title := d.title
	if d.origin != "" {
		title = elideLeft(d.origin, w-11) + " says"
	}
	a.box(x, y, w, h, title)
	if d.reply != nil && w > 12 {
		a.scr.Text(x+2, y+h-1, truncate(dialogHint, w-4), 0, 0, vt.AttrDim)
	}
	for i, l := range lines {
		if 1+i >= h-2 {
			break
		}
		a.scr.Text(x+2, y+1+i, l, 0, 0, 0)
	}
	var buttons string
	switch d.kind {
	case "confirm":
		buttons = "[ OK (y) ]  [ Cancel (n) ]"
	case "prompt":
		buttons = "[ OK (Enter) ]  [ Cancel (Esc) ]"
		fy := y + h - 4
		fw := w - 4
		txt, cur := d.ed.view(fw, false)
		for c := 0; c < fw; c++ {
			a.scr.Set(x+2+c, fy, vt.Cell{R: ' ', W: 1, Attr: vt.AttrUnderline})
		}
		a.scr.Text(x+2, fy, txt, 0, 0, vt.AttrUnderline)
		a.scr.ShowCursor(x+2+min(cur, fw-1), fy)
	default:
		buttons = "[ OK ]"
	}
	a.scr.Text(x+(w-textWidth(buttons))/2, y+h-2, buttons, 0, 0, vt.AttrBold)
}

func (a *app) drawArea() {
	ae := a.area
	x, y, w, h := a.areaBox()
	a.box(x, y, w, h, "Edit text (Ctrl-S done, Esc cancel)")
	tw, th := w-2, h-2
	starts := areaLines(ae.buf, tw)
	line := lineOf(starts, ae.pos)
	if line < ae.scroll {
		ae.scroll = line
	}
	if line >= ae.scroll+th {
		ae.scroll = line - th + 1
	}
	for i := 0; i < th && ae.scroll+i < len(starts); i++ {
		l := ae.scroll + i
		end := len(ae.buf)
		if l+1 < len(starts) {
			end = starts[l+1]
		}
		seg := strings.TrimRight(string(ae.buf[starts[l]:end]), "\n")
		seg = strings.ReplaceAll(seg, "\t", " ")
		a.scr.Text(x+1, y+1+i, seg, 0, 0, 0)
	}
	cx := textWidth(strings.ReplaceAll(string(ae.buf[starts[line]:ae.pos]), "\t", " "))
	a.scr.ShowCursor(x+1+min(cx, tw-1), y+1+line-ae.scroll)
}

var helpText = `Arrows Up/Down  previous/next link or field
Enter           follow link, press button, edit field
Right / Left    follow link / back       H, L  back, forward
Tab, Shift-Tab  next/previous link in document order
Space, PgDn     page down     -, PgUp  page up
Home, End       top, bottom   j, k     line down/up
/  n  N         search, next/previous match
g  G            go to URL / edit the current URL
r  x  J         reload / stop / JavaScript for this site (session)
a  b  B         bookmark page / bookmarks / history
d  D            download link / downloads
c               page colours on/off
=               page information
< >             scroll left/right
q  Q            quit (asks) / quit now       ?, F1  this help
Mouse           click a link or field, wheel scrolls`

func (a *app) drawHelp() {
	lines := strings.Split(helpText, "\n")
	w := min(a.cols-2, 62)
	h := min(a.rows-2, len(lines)+2)
	x, y := (a.cols-w)/2, max(1, (a.rows-h)/2)
	a.box(x, y, w, h, "Keys (any key closes)")
	for i := 0; i < h-2 && i < len(lines); i++ {
		a.scr.Text(x+2, y+1+i, truncate(lines[i], w-4), 0, 0, 0)
	}
}
