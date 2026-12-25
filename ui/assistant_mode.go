package ui

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"browser/assistant"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The assistant's mode (per chat): Ask (ask before acting), Normal (only
// the always-ask list and the data-flow gate ask) or YOLO (nothing asks;
// the tools' own limits stay: assistant.Config.Yolo). YOLO needs the
// warning dialog each time it is turned on, is never the default and
// ends with the chat, unless "Keep YOLO on" is set in about:settings.
// Also here: the confirmation card (full addresses, form values) and the
// model picker (scrolls), and stopping the loads a run started.

type assistModeState struct {
	mode    string // "" (the settings' default), "ask", "normal", "yolo"
	menu    bool   // the mode menu is open
	menuSel int
	dlg     *yoloDialog

	pickScroll float64 // model picker offset (chrome px)
	pickSel    int     // model picker row with the keyboard

	confirmScroll float64 // confirmation card body offset
	confirmMore   bool    // the card body overflows below

	navTabs map[*tab]bool // tabs the run navigated (Stop stops their loads)

	live atomic.Uint32 // the mode for the run goroutine: 1 ask, 2 YOLO (syncAssistMode)
}

// syncAssistMode publishes the chat's mode to a running message (UI
// goroutine).
func (b *Browser) syncAssistMode() {
	var v uint32
	switch b.assistModeNow() {
	case "ask":
		v = 1
	case "yolo":
		v = 2
	}
	b.as.md.live.Store(v)
}

// liveMode is assistant.Config.Mode (run goroutine).
func (as *assistWin) liveMode() (ask, yolo bool) {
	v := as.md.live.Load()
	return v == 1, v == 2
}

// assistLiveMode is assistant.Config.Mode for the active chat.
func (b *Browser) assistLiveMode() (ask, yolo bool) {
	if b.as == nil {
		return true, false
	}
	return b.as.liveMode()
}

type yoloDialog struct {
	ticked bool
}

const (
	assistYoloBadgeW = 46.0
	assistYoloSteps  = 50 // tool calls per message in YOLO mode
	modeRowH         = 40.0
	assistPickRowH   = 26.0
)

// assistModes lists the modes in menu order (labels: modeInfo, modeDesc).
var assistModes = []struct{ id string }{{"ask"}, {"normal"}, {"yolo"}}

// assistModeNow is the mode of the current chat.
func (b *Browser) assistModeNow() string {
	if m := b.as.md.mode; m != "" {
		return m
	}
	x := b.assistApp()
	if x == nil {
		return "ask"
	}
	s := x.settings()
	if s.KeepYolo && !b.curPrivate() {
		return "yolo"
	}
	if s.AskBeforeActing() {
		return "ask"
	}
	return "normal"
}

func (b *Browser) assistYolo() bool { return b.assistModeNow() == "yolo" }

// assistYoloActing: YOLO mode and a message running (the agent bar turns
// red).
func (b *Browser) assistYoloActing() bool {
	if b.as == nil || (!b.as.open && b.as.md.mode == "") {
		return false
	}
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	return running && b.assistYolo()
}

func modeInfo(id string) (short, label string) {
	switch id {
	case "ask":
		return i18n.T("assistant_mode.ask_short", "Ask"), i18n.T("assistant_mode.ask_label", "Ask before acting")
	case "normal":
		return i18n.T("assistant_mode.normal_short", "Normal"), i18n.T("assistant_mode.normal_label", "Ask for consequential actions")
	case "yolo":
		return "YOLO", i18n.T("assistant_mode.yolo_label", "YOLO: never ask")
	}
	return id, id
}

// modeDesc is the menu description of mode id.
func modeDesc(id string) string {
	switch id {
	case "ask":
		return i18n.T("assistant_mode.ask_desc", "Asks before each click, typing or page opened.")
	case "normal":
		return i18n.T("assistant_mode.normal_desc", "Forms, purchases, downloads, uploads and data sent to other sites ask.")
	case "yolo":
		return i18n.T("assistant_mode.yolo_desc", "Acts without any confirmation.")
	}
	return ""
}

// ---------------------------------------------------------------------------
// Layout

func (b *Browser) layoutAssistMode(p *painter, l *assistLayout) {
	if ok, _ := b.assistEnabled(); !ok {
		return
	}
	short, _ := modeInfo(b.assistModeNow())
	ps := *p
	ps.size = 11
	ps.face = b.as.bold
	w := ps.measure(short) + 26
	l.mode = geom.RectXYWH(l.note.Max.X-w, l.note.Min.Y-1, w, l.note.H()+2)
}

func (b *Browser) modeMenuRect(l assistLayout) geom.Rect {
	r, _, _ := b.modeMenuLayout(l)
	return r
}

// modeMenuLayout lays out the mode menu: its rectangle, the rows and
// each row's label and description lines. The menu widens for a long
// label (up to the panel's width), then long labels and descriptions
// wrap (fitlayout.go).
func (b *Browser) modeMenuLayout(l assistLayout) (geom.Rect, []geom.Rect, [][2][]string) {
	p := b.painter(nil)
	bp, ds := *p, *p
	bp.size, ds.size = 12, 11
	if b.as.bold != nil {
		bp.face = b.as.bold
	}
	cur := b.assistModeNow()
	need := 300.0
	for _, m := range assistModes {
		need = math.Max(need, math.Ceil(bp.measure(modeMenuLabel(m.id, cur))+24))
	}
	w := math.Max(0, math.Min(l.w-2*assistPad, need))
	texts := make([][2][]string, len(assistModes))
	rhs := make([]float64, len(assistModes))
	h := 8.0
	for i, m := range assistModes {
		texts[i] = [2][]string{wrapLines(&bp, modeMenuLabel(m.id, cur), w-24, 2), wrapLines(&ds, modeDesc(m.id), w-24, 5)}
		rhs[i] = modeRowH + 15*float64(len(texts[i][0])-1) + 14*float64(len(texts[i][1])-1)
		h += rhs[i]
	}
	r := geom.RectXYWH(l.w-assistPad-w, l.mode.Min.Y-4-h, w, h)
	rows := make([]geom.Rect, len(assistModes))
	y := r.Min.Y + 4
	for i := range assistModes {
		rows[i] = geom.RectXYWH(r.Min.X+4, y, w-8, rhs[i])
		y += rhs[i]
	}
	return r, rows, texts
}

// modeMenuLabel is mode id's label in the menu, marked when it is the
// current mode.
func modeMenuLabel(id, cur string) string {
	_, label := modeInfo(id)
	if id == cur {
		label += "  " + i18n.T("assistant_mode.on_mark", "(on)")
	}
	return label
}

func (b *Browser) yoloDialogRect(l assistLayout) (card, check, cancel, enable geom.Rect) {
	// the card grows with its translated text and the buttons with
	// their labels; buttons that do not fit side by side stack
	// (fitlayout.go)
	p := b.painter(nil)
	w := l.w - 2*assistPad
	tx := b.yoloTexts(p, w-24)
	text := 26 + 18*float64(len(tx[0])-1) + 18*float64(len(tx[1])) + 16*float64(len(tx[2]))
	ch := 26 + 18*float64(len(tx[3])-1)
	bs, bh := btnRowMin(p, []string{i18n.T("assistant_mode.yolo_enable", "Enable YOLO"), i18n.T("common.cancel", "Cancel")},
		[]float64{100, 90}, 30, 12, 8, 8, assistPad+12, assistPad+w-12, 0)
	h := math.Max(236, 12+text+8+ch+10+bh+12)
	y := math.Max(assistHeadH+8, l.content.Min.Y+(l.content.H()-h)/2)
	card = geom.RectXYWH(assistPad, y, w, h)
	by := card.Max.Y - 12 - bh
	check = geom.RectXYWH(card.Min.X+12, by-10-ch, w-24, ch)
	enable, cancel = bs[0].Translate(0, by), bs[1].Translate(0, by)
	return
}

// yoloTexts are the YOLO dialog's texts wrapped to width w: the title
// (bold, at most three lines), the warning, the note (small) and the
// checkbox label (two lines at most, beside the box).
func (b *Browser) yoloTexts(p *painter, w float64) [4][]string {
	bp, ds := *p, *p
	bp.size, ds.size = 14, 11
	if b.as.bold != nil {
		bp.face = b.as.bold
	}
	return [4][]string{
		wrapLines(&bp, i18n.T("assistant_mode.yolo_title", "Turn on YOLO mode?"), w, 3),
		wrapLines(p, yoloWarningText(), w, 30),
		wrapLines(&ds, yoloNoteText(), w, 30),
		wrapLines(p, i18n.T("assistant_mode.yolo_risks", "I understand the risks"), w-28, 2),
	}
}

// yoloNoteText is the YOLO dialog's note under the warning.
func yoloNoteText() string {
	return i18n.T("assistant_mode.yolo_note", "For this chat only. Stop always works; every action is in the activity log.")
}

// yoloWarningText is the YOLO dialog's warning.
func yoloWarningText() string {
	return i18n.T("assistant_mode.yolo_warning", "The assistant will act without asking: it can submit forms, buy things, download files and send page data to other sites. Prompt injection on any page you visit can take over.")
}

// ---------------------------------------------------------------------------
// Hits, clicks, wheel, keys

// assistModeHit returns the hit of the mode controls; modal is true while
// the YOLO dialog is open (nothing else takes clicks).
func (b *Browser) assistModeHit(l assistLayout, pt geom.Point) (string, bool) {
	md := &b.as.md
	if md.dlg != nil {
		_, check, cancel, enable := b.yoloDialogRect(l)
		switch {
		case check.Contains(pt):
			return "yolo:check", true
		case cancel.Contains(pt):
			return "yolo:cancel", true
		case enable.Contains(pt):
			return "yolo:enable", true
		}
		return "", true
	}
	if md.menu {
		mr, rows, _ := b.modeMenuLayout(l)
		if mr.Contains(pt) {
			for i, r := range rows {
				if pt.Y >= r.Min.Y && pt.Y < r.Max.Y {
					return "mode:" + assistModes[i].id, false
				}
			}
			return "modemenu", false
		}
	}
	if !l.mode.Empty() && l.mode.Contains(pt) {
		return "modebtn", false
	}
	return "", false
}

func (b *Browser) assistModeClick(l assistLayout, hit string) bool {
	md := &b.as.md
	switch {
	case hit == "modebtn":
		md.menu = !md.menu
		md.menuSel = 0
		for i, m := range assistModes {
			if m.id == b.assistModeNow() {
				md.menuSel = i
			}
		}
		b.as.picker = false
		return true
	case hit == "modemenu":
		return true
	case strings.HasPrefix(hit, "mode:"):
		b.setAssistMode(hit[5:])
		return true
	case hit == "yolo:check":
		if md.dlg != nil {
			md.dlg.ticked = !md.dlg.ticked
		}
		return true
	case hit == "yolo:cancel":
		md.dlg = nil
		if strings.HasPrefix(b.as.kf, "yolo:") {
			b.as.kf = "modebtn"
		}
		return true
	case hit == "yolo:enable":
		if md.dlg != nil && md.dlg.ticked {
			md.dlg = nil
			md.mode = "yolo"
			b.syncAssistMode()
			b.assistAnnounce(i18n.T("assistant_mode.yolo_on", "YOLO mode is on: the assistant acts without asking."), true)
			if strings.HasPrefix(b.as.kf, "yolo:") {
				b.as.kf = "modebtn"
			}
		}
		return true
	}
	if md.menu {
		md.menu = false // a click elsewhere closes the menu
	}
	return false
}

// setAssistMode switches the chat's mode; YOLO opens the warning dialog.
func (b *Browser) setAssistMode(id string) {
	md := &b.as.md
	md.menu = false
	if id == b.assistModeNow() {
		return
	}
	switch id {
	case "ask", "normal":
		md.mode = id
		b.syncAssistMode()
		_, label := modeInfo(id)
		b.assistAnnounce(i18n.T("assistant_mode.mode_is", "Mode: {mode}.", "mode", label), false)
	case "yolo":
		md.dlg = &yoloDialog{}
		b.as.focus = true
		b.as.kf, b.as.kfRing = "yolo:check", true
		b.assistAnnounce(i18n.T("assistant_mode.yolo_title", "Turn on YOLO mode?")+" "+yoloWarningText(), true)
	}
}

// assistAnnounce queues a screen reader announcement.
func (b *Browser) assistAnnounce(s string, assertive bool) {
	if assertive {
		b.as.axState.alert = append(b.as.axState.alert, s)
	} else {
		b.as.axState.announce = append(b.as.axState.announce, s)
	}
	b.as.dirty = true
}

// assistModeWheel scrolls the model picker or the confirmation card
// under pt.
func (b *Browser) assistModeWheel(pt geom.Point, dy float64) bool {
	l := b.assistLayout(b.painter(nil))
	if b.as.picker && b.modelPickerRect(l).Contains(pt) {
		b.as.md.pickScroll += dy
		b.clampPickScroll(l)
		return true
	}
	if b.as.confirm != nil && l.confirm.Contains(pt) {
		b.as.md.confirmScroll += dy
		return true
	}
	return false
}

// assistModeKey handles keys of the YOLO dialog, the mode menu and the
// model picker while the panel has the keyboard (true if consumed).
func (b *Browser) assistModeKey(e platform.KeyEvent) bool {
	md := &b.as.md
	if !b.as.focus || b.addrFocus {
		return false
	}
	plain := !e.Mods.Ctrl() && !e.Mods.Alt() && !e.Mods.Meta()
	act := (e.Key == "Enter" || e.Key == " " || e.Code == "Space") && plain
	l := b.assistLayout(b.painter(nil))
	if md.dlg != nil {
		if !e.Down {
			return true
		}
		order := []string{"yolo:check", "yolo:cancel", "yolo:enable"}
		switch {
		case e.Key == "Escape":
			b.assistModeClick(l, "yolo:cancel")
		case e.Key == "Tab" && plain:
			i := 0
			for j, n := range order {
				if n == b.as.kf {
					i = j
				}
			}
			if e.Mods.Shift() {
				i = (i + len(order) - 1) % len(order)
			} else {
				i = (i + 1) % len(order)
			}
			b.as.kf, b.as.kfRing = order[i], true
		case act:
			kf := b.as.kf
			if !strings.HasPrefix(kf, "yolo:") {
				kf = "yolo:check"
			}
			b.assistModeClick(l, kf)
		}
		b.as.dirty = true
		return true // modal
	}
	if !e.Down {
		return false
	}
	if md.menu && b.as.kf == "modebtn" {
		switch {
		case e.Key == "ArrowDown" && plain:
			md.menuSel = min(md.menuSel+1, len(assistModes)-1)
		case e.Key == "ArrowUp" && plain:
			md.menuSel = max(md.menuSel-1, 0)
		case e.Key == "Escape":
			md.menu = false
		case act:
			b.setAssistMode(assistModes[md.menuSel].id)
		case e.Key == "Tab":
			md.menu = false
			return false
		default:
			return false
		}
		b.as.dirty = true
		return true
	}
	if b.as.picker && b.as.kf == "model" {
		x := b.assistApp()
		if x == nil {
			return false
		}
		n := len(x.modelChoices(x.settings()))
		vis := max(1, int((b.modelPickerRect(l).H()-8)/assistPickRowH))
		switch {
		case e.Key == "ArrowDown" && plain:
			md.pickSel++
		case e.Key == "ArrowUp" && plain:
			md.pickSel--
		case e.Key == "PageDown":
			md.pickSel += vis
		case e.Key == "PageUp":
			md.pickSel -= vis
		case e.Key == "Home":
			md.pickSel = 0
		case e.Key == "End":
			md.pickSel = n - 1
		case act:
			b.assistPick(md.pickSel)
			b.as.dirty = true
			return true
		default:
			return false
		}
		md.pickSel = max(0, min(md.pickSel, n-1))
		b.pickerShow(l, md.pickSel)
		b.as.dirty = true
		return true
	}
	if b.as.confirm != nil && (b.as.kf == "allow" || b.as.kf == "deny") {
		switch e.Key {
		case "ArrowDown", "PageDown":
			md.confirmScroll += map[string]float64{"ArrowDown": 40, "PageDown": 200}[e.Key]
		case "ArrowUp", "PageUp":
			md.confirmScroll -= map[string]float64{"ArrowUp": 40, "PageUp": 200}[e.Key]
		default:
			return false
		}
		b.as.dirty = true
		return true
	}
	return false
}

// assistModeRect is a mode control's rectangle (focus ring).
func (b *Browser) assistModeRect(l assistLayout, name string) (geom.Rect, bool) {
	switch name {
	case "modebtn":
		return l.mode, true
	case "yolo:check", "yolo:cancel", "yolo:enable":
		_, check, cancel, enable := b.yoloDialogRect(l)
		return map[string]geom.Rect{"yolo:check": check, "yolo:cancel": cancel, "yolo:enable": enable}[name], true
	}
	return geom.Rect{}, false
}

// ---------------------------------------------------------------------------
// Painting

func (b *Browser) paintYoloBadge(p *painter, l assistLayout) {
	if !b.assistYolo() {
		return
	}
	r := geom.RectXYWH(l.model.Min.X-assistYoloBadgeW+2, 11, 40, 18)
	p.round(r, 9, colError)
	bp := *p
	bp.face, bp.size = b.as.bold, 10
	tw := bp.measure("YOLO")
	bp.text("YOLO", r.Min.X+(r.W()-tw)/2, bp.baseline(r.Min.Y, r.H()), 0, colOnAccent)
}

// paintAssistButtonYolo marks the toolbar button while YOLO is on.
func (b *Browser) paintAssistButtonYolo(p *painter, r geom.Rect) {
	if b.as.md.mode != "yolo" && !(b.as.open && b.assistYolo()) {
		return
	}
	d := geom.RectXYWH(r.Max.X-13, r.Max.Y-11, 12, 9)
	p.round(d, 3, colError)
	bp := *p
	bp.face, bp.size = b.as.bold, 7
	if bp.face == nil {
		bp.face = p.face
	}
	tw := bp.measure("Y")
	bp.text("Y", d.Min.X+(d.W()-tw)/2, bp.baseline(d.Min.Y, d.H()), 0, colOnAccent)
}

func (b *Browser) paintAssistModeButton(p *painter, l assistLayout) {
	r := l.mode
	if r.Empty() {
		return
	}
	id := b.assistModeNow()
	short, _ := modeInfo(id)
	fg := colTextDim
	if id == "yolo" {
		fg = colError
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), r.H()/2, 1, colError)
	} else {
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), r.H()/2, 1, colBorder)
	}
	if b.as.hover == "modebtn" || b.as.md.menu {
		p.round(r.Inset(1, 1, 1, 1), r.H()/2, colHover)
	}
	bp := *p
	bp.face, bp.size = b.as.bold, 11
	bp.text(short, r.Min.X+9, bp.baseline(r.Min.Y, r.H()), 0, fg)
	cx, cy := r.Max.X-10, r.Min.Y+r.H()/2
	p.line(cx-3, cy-1.5, cx, cy+1.5, 1.2, fg)
	p.line(cx, cy+1.5, cx+3, cy-1.5, 1.2, fg)
}

func (b *Browser) paintAssistModeMenu(p *painter, l assistLayout) {
	if !b.as.md.menu || l.mode.Empty() {
		return
	}
	r, rows, texts := b.modeMenuLayout(l)
	p.round(r.Inset(-2, -2, -2, -2), 8, colShadow)
	p.round(r, 8, colPopup)
	for i, m := range assistModes {
		row := rows[i]
		if b.as.hover == "mode:"+m.id || (b.as.kf == "modebtn" && b.as.md.menuSel == i) {
			p.round(row, 4, colPopHover)
		}
		bp := *p
		bp.face, bp.size = b.as.bold, 12
		col := colText
		if m.id == "yolo" {
			col = colError
		}
		ty := row.Min.Y + 16
		for _, s := range texts[i][0] {
			bp.text(s, row.Min.X+8, ty, row.W()-16, col)
			ty += 15
		}
		ds := *p
		ds.size = 11
		for _, s := range texts[i][1] {
			ds.text(s, row.Min.X+8, ty+1, row.W()-16, colTextDim)
			ty += 14
		}
	}
}

func (b *Browser) paintYoloDialog(p *painter, l assistLayout) {
	d := b.as.md.dlg
	if d == nil {
		return
	}
	card, check, cancel, enable := b.yoloDialogRect(l)
	p.rect(geom.RectXYWH(0, assistHeadH, l.w, l.h-assistHeadH), colShadow)
	p.round(card, 10, colPopup)
	p.strokeRound(card.Inset(0.5, 0.5, 0.5, 0.5), 10, 2, colError)
	bp := *p
	bp.face, bp.size = b.as.bold, 14
	y := card.Min.Y + 12
	tx := b.yoloTexts(p, card.W()-24)
	for i, line := range tx[0] {
		if i > 0 {
			y += 18
		}
		bp.text(line, card.Min.X+12, y+14, card.W()-24, colError)
	}
	y += 26
	for _, line := range tx[1] {
		p.text(line, card.Min.X+12, y+13, card.W()-24, colText)
		y += 18
	}
	ds := *p
	ds.size = 11
	for _, line := range tx[2] {
		ds.text(line, card.Min.X+12, y+14, card.W()-24, colTextDim)
		y += 16
	}
	// checkbox
	box := geom.RectXYWH(check.Min.X, check.Min.Y+5, 16, 16)
	if d.ticked {
		p.round(box, 3, colFocus)
		p.line(box.Min.X+3.5, box.Min.Y+8, box.Min.X+7, box.Min.Y+11.5, 2, colOnAccent)
		p.line(box.Min.X+7, box.Min.Y+11.5, box.Min.X+12.5, box.Min.Y+4.5, 2, colOnAccent)
	} else {
		p.round(box, 3, colField)
		p.strokeRound(box.Inset(0.5, 0.5, 0.5, 0.5), 3, 1.2, colTextDim)
	}
	for i, line := range tx[3] {
		p.text(line, box.Max.X+8, p.baseline(check.Min.Y+18*float64(i), 26), check.W()-28, colText)
	}
	for _, n := range []string{"yolo:cancel", "yolo:enable"} {
		br, label, bg, fg := cancel, i18n.T("common.cancel", "Cancel"), colSurface, colText
		if n == "yolo:enable" {
			br, label, bg, fg = enable, i18n.T("assistant_mode.yolo_enable", "Enable YOLO"), colError, colOnAccent
			if !d.ticked {
				bg, fg = colHover, colTextDim
			}
		}
		p.round(br, 6, bg)
		if n == "yolo:cancel" {
			p.strokeRound(br.Inset(0.5, 0.5, 0.5, 0.5), 6, 1, colBorder)
		}
		if b.as.hover == n {
			p.round(br, 6, colHover)
		}
		tw := p.measure(label)
		p.text(label, br.Min.X+max(0, (br.W()-tw)/2), p.baseline(br.Min.Y, br.H()), br.W(), fg)
	}
}

// ---------------------------------------------------------------------------
// Confirmation card: the full address (wrapped, origin in bold), the
// fields and values of a form fill (passwords masked), and why a
// data-flow confirmation asks. The body scrolls when it is taller than
// the room the panel has.

type cLine struct {
	s      string
	kind   int // cHead, cText, cURL, cField, cWarn, cDetail
	origin int // cURL: bytes of s that are the origin
}

const (
	cHead = iota
	cText
	cURL
	cField
	cWarn
	cDetail
)

const maxShownURL = 8 << 10

func (c cLine) h() float64 {
	switch c.kind {
	case cHead:
		return 20
	case cURL, cDetail:
		return 16
	}
	return 18
}

func (b *Browser) confirmBody(p *painter, width float64) []cLine {
	c := b.as.confirm
	if c == nil {
		return nil
	}
	a := c.act
	head := i18n.T("assistant_mode.allow_action", "Allow this action?")
	if a.Risk == assistant.RiskAlways {
		head = assistReasonHead(a.Reason)
	}
	out := []cLine{{s: head, kind: cHead}}
	if a.URL != "" {
		lead := a.Lead
		if lead == "" {
			lead = a.Title
		}
		for _, l := range b.wrapPlain(p, lead, width) {
			out = append(out, cLine{s: l, kind: cText})
		}
		out = append(out, urlLines(b, p, a.URL, width)...)
	} else {
		for _, l := range b.wrapPlain(p, a.Title, width) {
			out = append(out, cLine{s: l, kind: cText})
		}
	}
	for _, f := range a.Lines {
		for i, l := range b.wrapPlain(p, f, width-10) {
			if i > 0 {
				l = "  " + l
			}
			out = append(out, cLine{s: l, kind: cField})
		}
	}
	if a.Warning != "" {
		for _, l := range b.wrapPlain(p, a.Warning, width) {
			out = append(out, cLine{s: l, kind: cWarn})
		}
	}
	if a.Detail != "" {
		ds := *p
		ds.size = 11
		for _, l := range b.wrapPlain(&ds, a.Detail, width) {
			out = append(out, cLine{s: l, kind: cDetail})
		}
	}
	return out
}

// assistReasonHead is the heading of a confirmation that always asks,
// from the assistant's (English) reason.
func assistReasonHead(reason string) string {
	switch reason {
	case "":
		return i18n.T("assistant_mode.allow_consequential", "Allow this consequential action?")
	case "download":
		return i18n.T("assistant_mode.allow_download", "Allow this download?")
	case "file upload":
		return i18n.T("assistant_mode.allow_upload", "Allow this file upload?")
	case "form submission":
		return i18n.T("assistant_mode.allow_form", "Allow this form submission?")
	case "script in the page":
		return i18n.T("assistant_mode.allow_script", "Allow this script in the page?")
	case "deletion":
		return i18n.T("assistant_mode.allow_deletion", "Allow this deletion?")
	case "purchase or payment":
		return i18n.T("assistant_mode.allow_purchase", "Allow this purchase or payment?")
	case "sending":
		return i18n.T("assistant_mode.allow_sending", "Allow this sending?")
	case "sign-up":
		return i18n.T("assistant_mode.allow_signup", "Allow this sign-up?")
	case "booking":
		return i18n.T("assistant_mode.allow_booking", "Allow this booking?")
	case "donation":
		return i18n.T("assistant_mode.allow_donation", "Allow this donation?")
	case "transfer":
		return i18n.T("assistant_mode.allow_transfer", "Allow this transfer?")
	case "confirmation":
		return i18n.T("assistant_mode.allow_confirmation", "Allow this confirmation?")
	case "consequential action":
		return i18n.T("assistant_mode.allow_consequential", "Allow this consequential action?")
	}
	if i18n.Current() == i18n.English {
		return "Allow this " + reason + "?" // i18n:ignore (English only)
	}
	// reasons with a name in them ("action on <server>", "answer to a
	// page's confirm") have no translation: the generic heading
	return i18n.T("assistant_mode.allow_consequential", "Allow this consequential action?")
}

// urlLines breaks an address into lines at any character (an address
// has no spaces), marking the origin.
func urlLines(b *Browser, p *painter, raw string, width float64) []cLine {
	more := 0
	if len(raw) > maxShownURL {
		more = utf8.RuneCountInString(raw[maxShownURL:])
		raw = cutUTF8(raw, maxShownURL)
	}
	origin := 0
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		o := u.Scheme + "://" + u.Host
		if strings.HasPrefix(strings.ToLower(raw), strings.ToLower(o)) {
			origin = len(o)
		}
	}
	ms := *p
	ms.face, ms.size = b.as.mono, 12
	var out []cLine
	off := 0
	for s := raw; s != "" && len(out) < 400; {
		n := fitPrefix(&ms, s, width)
		o := max(0, min(origin-off, n))
		out = append(out, cLine{s: s[:n], kind: cURL, origin: o})
		off += n
		s = s[n:]
	}
	if more > 0 {
		out = append(out, cLine{s: i18n.T("assistant_mode.more_chars", "{n, plural, one {(# more character)} other {(# more characters)}}", "n", more), kind: cDetail})
	}
	return out
}

func cutUTF8(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// fitPrefix is the longest prefix of s (in bytes, on a rune boundary, at
// least one rune) that fits width.
func fitPrefix(p *painter, s string, width float64) int {
	if p.measure(s) <= width {
		return len(s)
	}
	var idx []int
	for i := range s {
		idx = append(idx, i)
	}
	idx = append(idx, len(s))
	lo, hi := 1, len(idx)-1 // runes
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if p.measure(s[:idx[mid]]) <= width {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return idx[lo]
}

func confirmBodyH(ls []cLine) float64 {
	h := 0.0
	for _, l := range ls {
		h += l.h()
	}
	return h
}

// confirmHeight is the card's natural height (the layout caps it).
func (b *Browser) confirmHeight(p *painter, width float64) float64 {
	if b.as.confirm == nil {
		return 0
	}
	return 12 + confirmBodyH(b.confirmBody(p, width)) + 8 + 30 + 12
}

func (b *Browser) paintConfirm(p *painter, l assistLayout, c *assistConfirm) {
	r := l.confirm
	p.round(r, 10, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 10, 1.5, colWarn)
	width := r.W() - 24
	lines := b.confirmBody(p, width)
	body := geom.Rect{Min: geom.Pt(r.Min.X+1, r.Min.Y+8), Max: geom.Pt(r.Max.X-1, r.Max.Y-12-30-6)}
	total := confirmBodyH(lines)
	md := &b.as.md
	md.confirmScroll = math.Max(0, math.Min(md.confirmScroll, total-(body.H()-4)))
	p.c.Save()
	p.c.ClipRect(body)
	y := r.Min.Y + 12 - md.confirmScroll
	x := r.Min.X + 12
	for _, ln := range lines {
		h := ln.h()
		if y+h >= body.Min.Y && y <= body.Max.Y {
			switch ln.kind {
			case cHead:
				bp := *p
				bp.face = b.as.bold
				bp.text(ln.s, x, y+13, width, colText)
			case cText:
				p.text(ln.s, x, y+13, width, colText)
			case cURL:
				ms := *p
				ms.face, ms.size = b.as.mono, 12
				xx := x
				if ln.origin > 0 {
					os := *p
					os.face, os.size = b.as.bold, 12
					os.text(ln.s[:ln.origin], xx, y+12, 0, colText)
					xx += os.measure(ln.s[:ln.origin])
				}
				if ln.origin < len(ln.s) {
					ms.text(ln.s[ln.origin:], xx, y+12, 0, colTextDim)
				}
			case cField:
				p.text(ln.s, x+8, y+13, width-8, colText)
			case cWarn:
				p.text(ln.s, x, y+13, width, colError)
			case cDetail:
				ds := *p
				ds.size = 11
				ds.text(ln.s, x, y+12, width, colTextDim)
			}
		}
		y += h
	}
	p.c.Restore()
	md.confirmMore = md.confirmScroll+body.H()-4 < total-1
	if md.confirmMore {
		ds := *p
		ds.size = 11
		ds.text(i18n.T("assistant_mode.scroll_all", "Scroll to see all of it"), r.Min.X+12, p.baseline(l.deny.Min.Y, l.deny.H()), l.deny.Min.X-r.Min.X-18, colTextDim)
	}
	for _, n := range []string{"deny", "allow"} {
		br := l.deny
		label, bg, fg := i18n.T("assistant_mode.deny", "Deny"), colSurface, colText
		if n == "allow" {
			br, label, bg, fg = l.allow, i18n.T("common.allow", "Allow"), colFocus, colOnAccent
		}
		p.round(br, 6, bg)
		if n == "deny" {
			p.strokeRound(br.Inset(0.5, 0.5, 0.5, 0.5), 6, 1, colBorder)
		}
		if b.as.hover == n {
			p.round(br, 6, colHover)
		}
		tw := p.measure(label)
		p.text(label, br.Min.X+(br.W()-tw)/2, p.baseline(br.Min.Y, br.H()), 0, fg)
	}
}

// confirmSpeech is the card's text for screen readers (full address,
// every field).
func (b *Browser) confirmSpeech() string {
	c := b.as.confirm
	if c == nil {
		return ""
	}
	a := c.act
	var parts []string
	if a.URL != "" {
		lead := a.Lead
		if lead == "" {
			lead = a.Title
		}
		parts = append(parts, lead+" "+a.URL)
	} else {
		parts = append(parts, a.Title)
	}
	parts = append(parts, a.Lines...)
	if a.Warning != "" {
		parts = append(parts, a.Warning)
	}
	if a.Detail != "" {
		parts = append(parts, a.Detail)
	}
	return strings.Join(parts, ". ")
}

// ---------------------------------------------------------------------------
// Model picker (scrolls: a refreshed provider can list dozens of models)

func (b *Browser) modelPickerRect(l assistLayout) geom.Rect {
	n := 0
	if x := b.assistApp(); x != nil {
		n = len(x.modelChoices(x.settings()))
	}
	h := math.Min(float64(max(n, 1))*assistPickRowH+8, l.h-assistHeadH-60)
	r := geom.RectXYWH(l.model.Min.X, l.model.Max.Y+2, math.Max(l.model.W(), 220), h)
	if d := r.Max.X - (l.w - 4); d > 0 {
		r.Min.X -= d
		r.Max.X -= d
	}
	return r
}

func (b *Browser) clampPickScroll(l assistLayout) {
	n := 0
	if x := b.assistApp(); x != nil {
		n = len(x.modelChoices(x.settings()))
	}
	r := b.modelPickerRect(l)
	maxS := math.Max(0, float64(n)*assistPickRowH+8-r.H())
	b.as.md.pickScroll = math.Max(0, math.Min(b.as.md.pickScroll, maxS))
}

// pickerShow scrolls row i into view.
func (b *Browser) pickerShow(l assistLayout, i int) {
	r := b.modelPickerRect(l)
	top := float64(i) * assistPickRowH
	md := &b.as.md
	if top < md.pickScroll {
		md.pickScroll = top
	} else if top+assistPickRowH+8 > md.pickScroll+r.H() {
		md.pickScroll = top + assistPickRowH + 8 - r.H()
	}
	b.clampPickScroll(l)
}

func (b *Browser) modelPickerIndex(l assistLayout, pt geom.Point) int {
	r := b.modelPickerRect(l)
	if !r.Contains(pt) || pt.Y < r.Min.Y+4 || pt.Y > r.Max.Y-4 {
		return -1
	}
	i := int((pt.Y - r.Min.Y - 4 + b.as.md.pickScroll) / assistPickRowH)
	if x := b.assistApp(); x != nil && i >= 0 && i < len(x.modelChoices(x.settings())) {
		return i
	}
	return -1
}

// assistPick chooses model choice i and closes the picker.
func (b *Browser) assistPick(i int) {
	if x := b.assistApp(); x != nil {
		cs := x.modelChoices(x.settings())
		if i >= 0 && i < len(cs) {
			b.as.choice = cs[i]
		}
	}
	b.as.picker = false
}

// assistPickerOpened selects the current model's row (keyboard) and
// scrolls it into view.
func (b *Browser) assistPickerOpened(l assistLayout) {
	b.as.md.pickSel = 0
	if x := b.assistApp(); x != nil {
		cur, _ := b.currentChoice()
		for i, c := range x.modelChoices(x.settings()) {
			if c == cur {
				b.as.md.pickSel = i
			}
		}
	}
	b.pickerShow(l, b.as.md.pickSel)
}

func (b *Browser) paintModelPicker(p *painter, l assistLayout) {
	x := b.assistApp()
	if x == nil {
		return
	}
	cs := x.modelChoices(x.settings())
	r := b.modelPickerRect(l)
	b.clampPickScroll(l)
	p.round(r.Inset(-2, -2, -2, -2), 8, colShadow)
	p.round(r, 8, colPopup)
	p.c.Save()
	p.c.ClipRect(r.Inset(0, 4, 0, 4))
	cur, _ := b.currentChoice()
	sc := b.as.md.pickScroll
	first := max(0, int(sc/assistPickRowH))
	for i := first; i < len(cs); i++ {
		row := geom.RectXYWH(r.Min.X+4, r.Min.Y+4+float64(i)*assistPickRowH-sc, r.W()-12, assistPickRowH)
		if row.Min.Y > r.Max.Y {
			break
		}
		c := cs[i]
		if b.as.hover == "pick:"+strconv.Itoa(i) || (b.as.kf == "model" && b.as.md.pickSel == i) {
			p.round(row, 4, colPopHover)
		}
		col := colText
		if c == cur {
			col = colFocus
		}
		p.text(c.label, row.Min.X+8, p.baseline(row.Min.Y, row.H()), row.W()-16, col)
	}
	p.c.Restore()
	// scroll bar
	if total := float64(len(cs))*assistPickRowH + 8; total > r.H() {
		th := math.Max(20, r.H()*r.H()/total)
		ty := r.Min.Y + (r.H()-th)*sc/(total-r.H())
		p.round(geom.RectXYWH(r.Max.X-6, ty, 4, th), 2, colBorder)
	}
}

// ---------------------------------------------------------------------------
// Stop stops the loads the run started

// assistNoteNav records the tab a navigation call acts on (run goroutine).
func (b *Browser) assistNoteNav(as *assistWin, host *assistHost, e assistant.LoopEvent) {
	switch e.Action.Tool {
	case "browser_navigate", "browser_tabs", "browser_click", "browser_history", "browser_press_key", "browser_type":
	default:
		return
	}
	id := ""
	if d := e.Action.Detail; strings.HasPrefix(d, "tab ") {
		id = d[4:]
	}
	b.post(func() {
		if as == nil {
			return
		}
		var t *tab
		if id != "" && b.ag.aa != nil {
			aa := b.ag.aa
			aa.mu.Lock()
			for tt, at := range aa.tabs {
				if at.id == id {
					t = tt
				}
			}
			aa.mu.Unlock()
		}
		if t == nil {
			t = b.cur()
		}
		if t == nil || (host != nil && b.isTabPrivate(t) != host.private) {
			return
		}
		if as.md.navTabs == nil {
			as.md.navTabs = map[*tab]bool{}
		}
		if len(as.md.navTabs) < 64 {
			as.md.navTabs[t] = true
		}
	})
}

// assistStopLoads stops the loads of the tabs the active run navigated (UI
// goroutine).
func (b *Browser) assistStopLoads() { b.assistStopLoadsIn(b.as) }

// assistStopLoadsIn stops the loads of the tabs the run in as navigated.
func (b *Browser) assistStopLoadsIn(as *assistWin) {
	if as == nil {
		return
	}
	for t := range as.md.navTabs {
		if b.tabIndex(t) >= 0 && t.loading {
			b.userAction(t).Stop()
		}
	}
	as.md.navTabs = nil
}
