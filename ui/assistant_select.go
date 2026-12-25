package ui

import (
	"math"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/a11y"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Text selection in the assistant panel's chat, as in a native chat app
// or Chromium's side panel:
//
//   - Mouse: a drag selects across words, lines and messages (user and
//     assistant turns, tool rows, notices, code blocks); a double click
//     selects a word, a triple click a paragraph (a Markdown block, a
//     code line, a tool row line); Shift+click extends; dragging past
//     the top or bottom edge scrolls. A drag that starts on a link
//     selects once the pointer moved; a plain click still opens it.
//   - Keys (while the panel has the keyboard and the chat has a
//     selection): Ctrl+C / Ctrl+Insert (⌘C) copies, Ctrl+A (⌘A)
//     selects the whole chat, Escape clears, the Menu key or Shift+F10
//     opens the context menu. Everything else still goes to the input
//     (assistant_input.go), and focus rules are unchanged: the panel
//     gets the keyboard on a click.
//   - Right click in the chat: Copy and Select all (the chat only).
//   - On X11 and Wayland the selection becomes PRIMARY when the mouse
//     is released (middle-click paste), like the address bar.
//
// What is copied is the text as displayed: rendered Markdown becomes
// plain text (bullets and numbers as shown, code blocks with their line
// breaks, links as their text: the clipboard is plain text, and
// Chromium's plain-text copy of a link is its text; "Copy answer" keeps
// the Markdown with the URLs), messages are separated by a blank line,
// and nothing that is not drawn as text (buttons, the usage line) is
// included.
//
// Positions are (item, byte offset in the item's display text). Items
// are identified by their live pointer, so a selection survives output
// streamed into or appended after it; it is dropped when an item it
// ends in leaves the chat (New chat, a saved chat, the history limit).
// Only trusted input (the window's own mouse and key events and the
// chrome's context menu) copies; pages cannot see the panel.

// layLine.brk: what separates a line's text from the text above.
const (
	brkSoft = iota // a wrapped line: nothing
	brkLine        // a line break (list items, code lines, tool rows)
	brkPara        // a blank line (paragraphs, headings, blocks)
)

const (
	selUnitChar = iota
	selUnitWord
	selUnitPara
)

// assistSelMax bounds the text copied from the chat (bytes).
const assistSelMax = 4 << 20

// assistAXTextMax bounds a chat row's text leaf (bytes).
const assistAXTextMax = 64 << 10

// axAssistText is the first id of the chat rows' text leaves (+ index,
// assistAXItems): above the tab ids, which grow from tabIDBase by two
// per tab.
const axAssistText a11y.NodeID = 1 << 24

// chatPos is a position in the chat.
type chatPos struct {
	it  *chatItem // live item (chatItem.ident)
	off int       // byte offset in the item's display text
}

// selItem is an item's place in the chat as painted last.
type selItem struct {
	key *chatItem
	it  *chatItem // snapshot copy (kind, text) painted
	lay *itemLayout
	y   float64 // content y of the item's top
}

// assistSel is the chat selection (assistWin.sel; UI goroutine).
type assistSel struct {
	anchor, focus chatPos
	unit          int
	lo, hi        chatPos // the word or paragraph a double/triple click picked
	dragging      bool
	moved         bool
	link          bool // the press started on a link
	downPt        geom.Point
	dragPt        geom.Point // last pointer position (panel px, may be outside)
	lastDown      time.Time
	lastPt        geom.Point
	clicks        int

	// painted geometry (paintChat)
	items  []selItem
	width  float64
	i0, o0 int // ordered endpoints: item index (in the paint) and offset
	i1, o1 int
	curLo  int
	curHi  int
	curTxt *selText
}

// selText is the display text of an item layout and where each line's
// text sits in it.
type selText struct {
	s       string
	pre     []int   // start of the line's bullet prefix (== line when none)
	line    []int   // start of the line's segment text (-1: no text)
	lineEnd []int   // end of the line's text
	seg     [][]int // start of each segment
}

func (s *assistSel) has() bool { return s.anchor.it != nil }

func (s *assistSel) empty() bool {
	return s.anchor.it == nil || s.anchor == s.focus
}

// assistSelClear drops the chat selection.
func (b *Browser) assistSelClear() {
	s := &b.as.sel
	if s.anchor.it != nil {
		b.as.dirty = true
	}
	s.anchor, s.focus, s.lo, s.hi = chatPos{}, chatPos{}, chatPos{}, chatPos{}
	s.dragging, s.moved, s.unit = false, false, selUnitChar
	s.curTxt = nil
}

// lineHasText reports whether a layout line contributes to the text
// (spacers and rules do not; an empty code line is a line break).
func lineHasText(ln layLine) bool {
	return len(ln.segs) > 0 || ln.codeBg || ln.bullet != ""
}

// bulletPrefix is the text of a list line's marker, with two spaces per
// nesting level.
func bulletPrefix(ln layLine) string {
	lvl := int(math.Round((ln.indent - 16) / 14))
	lvl = max(0, min(lvl, 8))
	return strings.Repeat("  ", lvl) + ln.bullet + " "
}

// selTextOf returns (and caches) the display text of a layout.
func selTextOf(lay *itemLayout) *selText {
	if lay.sel != nil {
		return lay.sel
	}
	st := &selText{pre: make([]int, len(lay.lines)), line: make([]int, len(lay.lines)),
		lineEnd: make([]int, len(lay.lines)), seg: make([][]int, len(lay.lines))}
	var sb strings.Builder
	first := true
	for k, ln := range lay.lines {
		if !lineHasText(ln) {
			st.pre[k], st.line[k], st.lineEnd[k] = sb.Len(), -1, sb.Len()
			continue
		}
		if !first {
			switch ln.brk {
			case brkLine:
				sb.WriteByte('\n')
			case brkPara:
				sb.WriteString("\n\n")
			}
		}
		first = false
		st.pre[k] = sb.Len()
		if ln.bullet != "" {
			sb.WriteString(bulletPrefix(ln))
		}
		st.line[k] = sb.Len()
		offs := make([]int, len(ln.segs))
		for j, sg := range ln.segs {
			offs[j] = sb.Len()
			sb.WriteString(sg.s)
		}
		st.seg[k] = offs
		st.lineEnd[k] = sb.Len()
	}
	st.s = sb.String()
	lay.sel = st
	return st
}

// segX is the x of byte offset off of line k (relative to the line's
// text origin).
func segX(lay *itemLayout, st *selText, k, off int) float64 {
	ln := lay.lines[k]
	if len(ln.segs) == 0 || off <= st.line[k] {
		return 0
	}
	for j := len(ln.segs) - 1; j >= 0; j-- {
		so := st.seg[k][j]
		if off < so {
			continue
		}
		sg := ln.segs[j]
		n := min(off-so, len(sg.s))
		for n > 0 && n < len(sg.s) && !utf8.RuneStart(sg.s[n]) {
			n--
		}
		return sg.x + text.Measure(sg.face, sg.size, sg.s[:n], text.ShapeOptions{})
	}
	return 0
}

// lineOffAt is the offset in line k closest to x (relative to the line's
// text origin).
func lineOffAt(lay *itemLayout, st *selText, k int, x float64) int {
	ln := lay.lines[k]
	if st.line[k] < 0 {
		return st.lineEnd[k]
	}
	if len(ln.segs) == 0 || x < ln.segs[0].x {
		if ln.bullet != "" && x < -2 {
			return st.pre[k]
		}
		return st.line[k]
	}
	for j, sg := range ln.segs {
		w := text.Measure(sg.face, sg.size, sg.s, text.ShapeOptions{})
		if x > sg.x+w && j < len(ln.segs)-1 {
			continue
		}
		if x >= sg.x+w {
			return st.seg[k][j] + len(sg.s)
		}
		// closest rune boundary (segments are one line long)
		best, bd := 0, math.Inf(1)
		for i := 0; i <= len(sg.s); {
			cw := text.Measure(sg.face, sg.size, sg.s[:i], text.ShapeOptions{})
			if d := math.Abs(sg.x + cw - x); d < bd {
				best, bd = i, d
			}
			if sg.x+cw > x+40 || i == len(sg.s) {
				break
			}
			_, sz := utf8.DecodeRuneInString(sg.s[i:])
			i += sz
		}
		return st.seg[k][j] + best
	}
	return st.lineEnd[k]
}

// itemTextOrigin is where paintItem draws an item's lines: x of the text
// (before the line indent) and the extra y offset (the user bubble).
func (b *Browser) itemTextOrigin(it *chatItem, lay *itemLayout, width float64) (float64, float64) {
	x0 := assistPad
	switch it.kind {
	case chatUser:
		maxW := 0.0
		for _, ln := range lay.lines {
			for _, s := range ln.segs {
				maxW = math.Max(maxW, s.x+text.Measure(s.face, s.size, s.s, text.ShapeOptions{}))
			}
		}
		return x0 + width - (maxW + 20) + 10, itemTextDY(it)
	case chatTool:
		return x0 + 20, 0
	}
	return x0, 0
}

// itemTextDY is the y offset of an item's first line (the user bubble).
func itemTextDY(it *chatItem) float64 {
	if it.kind == chatUser {
		return 4
	}
	return 0
}

// ---------------------------------------------------------------------------
// Painting hooks (paintChat, paintItem)

// assistSelBegin starts a chat paint: it drops a selection whose items
// left the chat and resets the painted geometry.
func (b *Browser) assistSelBegin(items []*chatItem, width float64) {
	s := &b.as.sel
	s.items = s.items[:0]
	s.width = width
	s.curTxt = nil
	s.i0, s.i1 = -1, -1
	if !s.has() {
		return
	}
	ia, ifo := -1, -1
	for i, it := range items {
		k := it.ident()
		if k == s.anchor.it {
			ia = i
		}
		if k == s.focus.it {
			ifo = i
		}
	}
	if ia < 0 || ifo < 0 {
		b.assistSelClear()
		return
	}
	s.i0, s.o0, s.i1, s.o1 = ia, s.anchor.off, ifo, s.focus.off
	if ia > ifo || ia == ifo && s.anchor.off > s.focus.off {
		s.i0, s.o0, s.i1, s.o1 = ifo, s.focus.off, ia, s.anchor.off
	}
}

// assistSelItem records item i's geometry (y: content y of its top) and
// what of it is selected, before it is painted.
func (b *Browser) assistSelItem(i int, it *chatItem, lay *itemLayout, y float64) {
	s := &b.as.sel
	s.items = append(s.items, selItem{key: it.ident(), it: it, lay: lay, y: y})
	s.curTxt = nil
	if s.i0 < 0 || i < s.i0 || i > s.i1 || s.empty() {
		return
	}
	st := selTextOf(lay)
	lo, hi := 0, len(st.s)
	if i == s.i0 {
		lo = min(s.o0, len(st.s))
	}
	if i == s.i1 {
		hi = min(s.o1, len(st.s))
	}
	if lo < hi {
		s.curLo, s.curHi, s.curTxt = lo, hi, st
	}
}

// assistSelPaintLine highlights the selected part of line k of the item
// being painted (x: the line's text origin, ly its top; seg >= 0 only
// that segment, over an inline code background).
func (b *Browser) assistSelPaintLine(p *painter, lay *itemLayout, k int, x, ly, h float64, seg int) {
	s := &b.as.sel
	st := s.curTxt
	if st == nil || lay.sel != st || k >= len(st.line) || st.line[k] < 0 {
		return
	}
	ps, ls, le := st.pre[k], st.line[k], st.lineEnd[k]
	a, c := max(s.curLo, ps), min(s.curHi, le)
	if seg >= 0 {
		if seg >= len(st.seg[k]) {
			return
		}
		so := st.seg[k][seg]
		a, c = max(a, so), min(c, so+len(lay.lines[k].segs[seg].s))
	}
	more := s.curHi > le && seg < 0 // the selection goes on past the line
	if a > c || a == c && !more {
		return
	}
	x0 := x + segX(lay, st, k, a)
	if a < ls {
		x0 = x - 14 // the bullet
	}
	x1 := x + segX(lay, st, k, c)
	if more {
		x1 += 4
	}
	if x1 > x0 {
		p.rect(geom.RectXYWH(x0, ly, x1-x0, h), colSel)
	}
}

// ---------------------------------------------------------------------------
// Hit testing

func (b *Browser) assistSelIndex(key *chatItem) int {
	for i, si := range b.as.sel.items {
		if si.key == key {
			return i
		}
	}
	return -1
}

// assistSelArea reports whether pt (panel px) is in the chat text area.
func (b *Browser) assistSelArea(l assistLayout, pt geom.Point) bool {
	if b.as.history || b.as.md.dlg != nil || !l.content.Contains(pt) {
		return false
	}
	if ok, _ := b.assistEnabled(); !ok {
		return false
	}
	return len(b.as.sel.items) > 0
}

// assistSelHit maps a panel point to a chat position (points above or
// below the chat go to its start or end; gaps between items to the end
// of the item above).
func (b *Browser) assistSelHit(l assistLayout, pt geom.Point) (chatPos, bool) {
	s := &b.as.sel
	if len(s.items) == 0 {
		return chatPos{}, false
	}
	cy := pt.Y - l.content.Min.Y + b.as.scroll
	if cy < s.items[0].y {
		return chatPos{it: s.items[0].key}, true
	}
	for i, si := range s.items {
		top := si.y + itemTextDY(si.it)
		if cy >= top+si.lay.h {
			if i+1 < len(s.items) && cy < s.items[i+1].y || i+1 == len(s.items) {
				return chatPos{it: si.key, off: len(selTextOf(si.lay).s)}, true
			}
			continue
		}
		x0, _ := b.itemTextOrigin(si.it, si.lay, s.width)
		st := selTextOf(si.lay)
		ly := top
		k := 0
		for k = 0; k < len(si.lay.lines)-1; k++ {
			if cy < ly+si.lay.lines[k].h {
				break
			}
			ly += si.lay.lines[k].h
		}
		if k >= len(si.lay.lines) {
			return chatPos{it: si.key}, true
		}
		if st.line[k] < 0 {
			// a spacer or rule: the end of the text above, else the start
			for j := k - 1; j >= 0; j-- {
				if st.line[j] >= 0 {
					return chatPos{it: si.key, off: st.lineEnd[j]}, true
				}
			}
			return chatPos{it: si.key, off: st.lineEnd[k]}, true
		}
		x := pt.X - (x0 + si.lay.lines[k].indent)
		return chatPos{it: si.key, off: lineOffAt(si.lay, st, k, x)}, true
	}
	last := s.items[len(s.items)-1]
	return chatPos{it: last.key, off: len(selTextOf(last.lay).s)}, true
}

// assistSelOverText reports whether pt is over chat text (I-beam).
func (b *Browser) assistSelOverText(l assistLayout, pt geom.Point) bool {
	if !b.assistSelArea(l, pt) {
		return false
	}
	s := &b.as.sel
	cy := pt.Y - l.content.Min.Y + b.as.scroll
	for _, si := range s.items {
		ly := si.y + itemTextDY(si.it)
		if cy < ly || cy >= ly+si.lay.h {
			continue
		}
		x0, _ := b.itemTextOrigin(si.it, si.lay, s.width)
		for _, ln := range si.lay.lines {
			if cy < ly+ln.h {
				if len(ln.segs) == 0 {
					return ln.codeBg
				}
				last := ln.segs[len(ln.segs)-1]
				right := x0 + ln.indent + last.x + text.Measure(last.face, last.size, last.s, text.ShapeOptions{})
				left := x0 + ln.indent
				if ln.bullet != "" {
					left -= 14
				}
				return pt.X >= left-2 && pt.X <= right+6
			}
			ly += ln.h
		}
		return false
	}
	return false
}

// item text and ordering helpers

func (b *Browser) assistItemText(key *chatItem) string {
	if i := b.assistSelIndex(key); i >= 0 {
		return selTextOf(b.as.sel.items[i].lay).s
	}
	return ""
}

// selCmp orders two positions (-1, 0, 1) by the painted chat.
func (b *Browser) selCmp(a, c chatPos) int {
	ia, ic := b.assistSelIndex(a.it), b.assistSelIndex(c.it)
	switch {
	case ia < ic:
		return -1
	case ia > ic:
		return 1
	case a.off < c.off:
		return -1
	case a.off > c.off:
		return 1
	}
	return 0
}

type runeClass int

const (
	rcWord runeClass = iota
	rcSpace
	rcBreak
	rcOther
)

func classOf(r rune) runeClass {
	switch {
	case r == '\n':
		return rcBreak
	case isWordRune(r):
		return rcWord
	case unicode.IsSpace(r):
		return rcSpace
	}
	return rcOther
}

// wordRange is the word (or run of spaces, or single other character)
// at off in s.
func wordRange(s string, off int) (int, int) {
	off = max(0, min(off, len(s)))
	for off > 0 && off < len(s) && !utf8.RuneStart(s[off]) {
		off--
	}
	if s == "" {
		return 0, 0
	}
	if off == len(s) {
		_, sz := utf8.DecodeLastRuneInString(s)
		off -= sz
	}
	r, sz := utf8.DecodeRuneInString(s[off:])
	c := classOf(r)
	lo, hi := off, off+sz
	if c == rcBreak || c == rcOther {
		return lo, hi
	}
	for n := 0; lo > 0 && n < 1<<16; n++ {
		pr, psz := utf8.DecodeLastRuneInString(s[:lo])
		if classOf(pr) != c {
			break
		}
		lo -= psz
	}
	for n := 0; hi < len(s) && n < 1<<16; n++ {
		nr, nsz := utf8.DecodeRuneInString(s[hi:])
		if classOf(nr) != c {
			break
		}
		hi += nsz
	}
	return lo, hi
}

// paraRange is the line (paragraph, list item, code line) at off in s.
func paraRange(s string, off int) (int, int) {
	off = max(0, min(off, len(s)))
	lo := strings.LastIndexByte(s[:off], '\n') + 1
	hi := len(s)
	if i := strings.IndexByte(s[off:], '\n'); i >= 0 {
		hi = off + i
	}
	return lo, hi
}

// unitRange expands pos to the word or paragraph around it.
func (b *Browser) unitRange(pos chatPos, unit int) (chatPos, chatPos) {
	s := b.assistItemText(pos.it)
	var lo, hi int
	if unit == selUnitWord {
		lo, hi = wordRange(s, pos.off)
	} else {
		lo, hi = paraRange(s, pos.off)
	}
	return chatPos{pos.it, lo}, chatPos{pos.it, hi}
}

// ---------------------------------------------------------------------------
// Mouse

// assistSelDown starts a selection on a left press in the chat (true if
// it did). hit is the control under the pointer ("" or a link).
func (b *Browser) assistSelDown(l assistLayout, pt geom.Point, hit string, mods platform.Mods) bool {
	if hit != "" && !strings.HasPrefix(hit, "link:") || !b.assistSelArea(l, pt) {
		return false
	}
	pos, ok := b.assistSelHit(l, pt)
	if !ok {
		return false
	}
	s := &b.as.sel
	now := time.Now()
	if s.clicks > 0 && now.Sub(s.lastDown) < 500*time.Millisecond && math.Abs(pt.X-s.lastPt.X) <= 4 && math.Abs(pt.Y-s.lastPt.Y) <= 4 {
		s.clicks = s.clicks%3 + 1
	} else {
		s.clicks = 1
	}
	s.lastDown, s.lastPt = now, pt
	// one selection in the panel: the input's collapses
	f := &b.as.field
	if f.anchor != f.caret {
		f.anchor = f.caret
		f.ver++
		f.layVer = f.ver
	}
	s.dragging, s.moved, s.link = true, false, hit != ""
	s.downPt, s.dragPt = pt, pt
	switch {
	case s.clicks == 1 && mods.Shift() && s.has() && b.assistSelIndex(s.anchor.it) >= 0:
		s.focus, s.unit, s.moved = pos, selUnitChar, true
		b.as.press = "" // not a link click
	case s.clicks == 1:
		s.anchor, s.focus, s.unit = pos, pos, selUnitChar
	default:
		s.unit = selUnitWord
		if s.clicks == 3 {
			s.unit = selUnitPara
		}
		s.lo, s.hi = b.unitRange(pos, s.unit)
		s.anchor, s.focus = s.lo, s.hi
		s.moved = true
		b.as.press = "" // a link opens once, on the first click
	}
	b.as.dirty = true
	return true
}

// assistSelExtend moves the selection's focus to pt (panel px, clamped
// to the chat).
func (b *Browser) assistSelExtend(l assistLayout, pt geom.Point) {
	pt.X = math.Max(0, math.Min(pt.X, l.w))
	pt.Y = math.Max(l.content.Min.Y, math.Min(pt.Y, l.content.Max.Y-1))
	pos, ok := b.assistSelHit(l, pt)
	if !ok {
		return
	}
	s := &b.as.sel
	if s.unit == selUnitChar {
		s.focus = pos
	} else {
		lo, hi := b.unitRange(pos, s.unit)
		if b.selCmp(pos, s.lo) < 0 {
			s.anchor, s.focus = s.hi, lo
		} else {
			s.anchor, s.focus = s.lo, hi
		}
	}
	b.as.dirty = true
}

// assistSelDrag handles pointer events while a selection drag is on
// (true if consumed; a release without a move goes on to the click
// handling, which opens a link).
func (b *Browser) assistSelDrag(e platform.MouseEvent) bool {
	s := &b.as.sel
	r := b.assistRect()
	pt := geom.Pt(float64(e.X)/b.scale-r.Min.X, float64(e.Y)/b.scale-r.Min.Y)
	l := b.assistLayout(b.painter(nil))
	end := e.Kind == platform.MouseUp && e.Button == platform.ButtonLeft ||
		e.Kind == platform.MouseMove && e.Buttons&platform.ButtonsLeft == 0
	if end {
		s.dragging = false
		if !s.moved {
			return false // a click
		}
		b.as.press = ""
		b.assistSelPrimary()
		return e.Kind == platform.MouseUp
	}
	if e.Kind != platform.MouseMove {
		return true
	}
	s.dragPt = pt
	if !s.moved {
		if math.Abs(pt.X-s.downPt.X) < 4 && math.Abs(pt.Y-s.downPt.Y) < 4 {
			return true
		}
		s.moved = true
		s.clicks = 0    // a drag is not a click: the next press starts over
		b.as.press = "" // a drag from a link selects
	}
	if b.cursor != platform.CursorText {
		b.cursor = platform.CursorText
		b.win.SetCursor(platform.CursorText)
	}
	b.assistSelExtend(l, pt)
	return true
}

// assistSelTick scrolls while a drag is past the chat's top or bottom
// edge (assistTick, every 50 ms).
func (b *Browser) assistSelTick() {
	s := &b.as.sel
	if !s.dragging || !s.moved || b.as.history {
		return
	}
	l := b.assistLayout(b.painter(nil))
	d := 0.0
	switch {
	case s.dragPt.Y < l.content.Min.Y:
		d = s.dragPt.Y - l.content.Min.Y
	case s.dragPt.Y >= l.content.Max.Y:
		d = s.dragPt.Y - l.content.Max.Y + 1
	default:
		return
	}
	step := math.Copysign(math.Max(4, math.Min(math.Abs(d)/2, 80)), d)
	old := b.as.scroll
	b.as.scroll = math.Max(0, math.Min(b.as.scroll+step, math.Max(0, b.as.contentH-l.content.H())))
	if b.as.scroll != old {
		b.as.stick = false
	}
	b.assistSelExtend(l, s.dragPt)
}

// ---------------------------------------------------------------------------
// Copy, select all, menu

// assistSelText is the selected chat text as displayed.
func (b *Browser) assistSelText() string {
	s := &b.as.sel
	if s.empty() || s.width <= 0 {
		return ""
	}
	b.as.mu.Lock()
	items := b.as.chatSnapshot()
	b.as.mu.Unlock()
	i0, i1 := -1, -1
	for i, it := range items {
		if it.ident() == s.anchor.it {
			i0 = i
		}
		if it.ident() == s.focus.it {
			i1 = i
		}
	}
	if i0 < 0 || i1 < 0 {
		return ""
	}
	p0, p1 := s.anchor, s.focus
	if i0 > i1 || i0 == i1 && p0.off > p1.off {
		p0, p1, i0, i1 = p1, p0, i1, i0
	}
	p := b.painter(nil)
	var sb strings.Builder
	for i := i0; i <= i1 && sb.Len() < assistSelMax; i++ {
		st := selTextOf(b.itemLayoutFor(p, items[i], items[i].ver, s.width))
		lo, hi := 0, len(st.s)
		if i == i0 {
			lo = min(p0.off, hi)
		}
		if i == i1 {
			hi = min(p1.off, hi)
		}
		for lo > 0 && lo < len(st.s) && !utf8.RuneStart(st.s[lo]) {
			lo--
		}
		for hi > 0 && hi < len(st.s) && !utf8.RuneStart(st.s[hi]) {
			hi--
		}
		if i > i0 {
			sb.WriteString("\n\n")
		}
		if lo < hi {
			sb.WriteString(st.s[lo:hi])
		}
	}
	out := sb.String()
	if len(out) > assistSelMax {
		out = out[:assistSelMax]
		for len(out) > 0 && !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return out
}

// assistSelCopy puts the selection on the clipboard (trusted input only:
// a key, the context menu).
func (b *Browser) assistSelCopy() {
	t := b.assistSelText()
	if b.clip == nil || t == "" {
		return
	}
	_ = b.clip.WriteClipboard(t)
	b.as.axState.announce = append(b.as.axState.announce, "Copied")
}

// assistSelPrimary publishes the selection as PRIMARY (X11, Wayland).
func (b *Browser) assistSelPrimary() {
	if b.primary == nil {
		return
	}
	t := b.assistSelText()
	if t == "" {
		return
	}
	b.lastPrim = t
	b.writePrimary(t)
}

// assistSelectAll selects the whole chat (not the input or the chrome).
func (b *Browser) assistSelectAll() {
	s := &b.as.sel
	if len(s.items) == 0 {
		return
	}
	first, last := s.items[0], s.items[len(s.items)-1]
	s.anchor = chatPos{it: first.key}
	s.focus = chatPos{it: last.key, off: len(selTextOf(last.lay).s)}
	s.unit, s.dragging = selUnitChar, false
	f := &b.as.field
	if f.anchor != f.caret {
		f.anchor = f.caret
		f.ver++
		f.layVer = f.ver
	}
	b.as.dirty = true
	b.assistSelPrimary()
}

// assistSelMenu opens the chat's context menu at panel point pt (true if
// pt is in the chat).
func (b *Browser) assistSelMenu(l assistLayout, pt geom.Point, keyboard bool) bool {
	if !keyboard && !b.assistSelArea(l, pt) {
		return false
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.as.focus = true
	r := b.assistRect()
	anchor := geom.RectXYWH(r.Min.X+pt.X, r.Min.Y+pt.Y-2, 0, 0)
	can := !b.as.sel.empty() && b.clip != nil
	es := []menuEntry{
		{label: i18n.T("common.copy", "Copy"), hint: accelLabel(false, "C"), disabled: !can, act: func() { b.assistSelCopy() }},
		{sep: true},
		{label: i18n.T("common.select_all", "Select all"), hint: accelLabel(false, "A"), disabled: len(b.as.sel.items) == 0, act: func() { b.assistSelectAll() }},
	}
	b.openMenu(es, anchor, false, keyboard)
	b.as.dirty = true
	return true
}

// assistSelKey handles the selection's keys while the panel has the
// keyboard (true if consumed).
func (b *Browser) assistSelKey(e platform.KeyEvent, ctrl bool) bool {
	s := &b.as.sel
	if !e.Down || b.as.history || b.as.md.dlg != nil {
		return false
	}
	alt, shift := e.Mods.Alt(), e.Mods.Shift()
	if s.empty() {
		return false
	}
	switch {
	case ctrl && !alt && !shift && strings.EqualFold(e.Key, "c"),
		ctrl && !alt && !shift && e.Key == "Insert" && runtime.GOOS != "darwin":
		b.assistSelCopy()
		return true
	case ctrl && !alt && !shift && strings.EqualFold(e.Key, "a"):
		b.assistSelectAll()
		return true
	case e.Key == "Escape" && !ctrl && !alt && !shift && !b.as.picker:
		b.assistSelClear()
		return true
	case e.Key == "ContextMenu" || e.Key == "F10" && shift && !ctrl && !alt:
		l := b.assistLayout(b.painter(nil))
		return b.assistSelMenu(l, geom.Pt(l.content.Min.X+24, l.content.Min.Y+24), true)
	}
	return false
}

// ---------------------------------------------------------------------------
// Accessibility: the chat rows' text and the selection in it

// assistAXText returns the text leaf of chat row k (the row's display
// text) and its node id.
func (b *Browser) assistAXText(it *chatItem, k int, width float64, bounds geom.Rect) (a11y.Node, bool) {
	if width <= 0 {
		return a11y.Node{}, false
	}
	st := selTextOf(b.itemLayoutFor(b.painter(nil), it, it.ver, width))
	if st.s == "" {
		return a11y.Node{}, false
	}
	return a11y.Node{ID: axAssistText + a11y.NodeID(k), Parent: axAssistItem + a11y.NodeID(k), Role: a11y.RoleStaticText,
		Name: axTextClip(st.s), NameFrom: a11y.NameFromContents, States: a11y.StateShowing, Bounds: bounds}, true
}

// assistAXSel returns the chat selection as document positions in the
// rows' text leaves (ok false: none, or not among the exposed rows).
func (b *Browser) assistAXSel() (a11y.Position, a11y.Position, bool) {
	if b.as == nil {
		return a11y.Position{}, a11y.Position{}, false
	}
	s := &b.as.sel
	if s.empty() || !b.as.open || b.as.history {
		return a11y.Position{}, a11y.Position{}, false
	}
	b.as.mu.Lock()
	n := len(b.as.chat)
	start := max(0, n-assistAXItems)
	ia, ifo := -1, -1
	for i := start; i < n; i++ {
		if b.as.chat[i] == s.anchor.it {
			ia = i
		}
		if b.as.chat[i] == s.focus.it {
			ifo = i
		}
	}
	b.as.mu.Unlock()
	if ia < 0 || ifo < 0 {
		return a11y.Position{}, a11y.Position{}, false
	}
	pos := func(p chatPos, i int) a11y.Position {
		t := axTextClip(b.assistItemText(p.it))
		off := min(p.off, len(t))
		return a11y.Position{Node: axAssistText + a11y.NodeID(i-start), Offset: utf8.RuneCountInString(t[:off])}
	}
	return pos(s.anchor, ia), pos(s.focus, ifo), true
}

// axTextClip cuts a text leaf at assistAXTextMax (on a rune boundary).
func axTextClip(s string) string {
	if len(s) <= assistAXTextMax {
		return s
	}
	n := assistAXTextMax
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
