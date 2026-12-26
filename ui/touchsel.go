package ui

import (
	"image"
	"math"
	"strings"
	"time"

	"browser/engine"
	"browser/internal/androidenv"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/internal/iosenv"
	"browser/platform"
)

// Touch text selection, overlay scrollbars and form pickers (phones, as
// in Chrome for Android). The engine does the selecting and reports
// (engine/touchsel.go, touchind.go, touchforms.go); the ui draws over
// the page, in the chrome layer, and takes the touches that land on what
// it drew:
//
//   - A long press on page text or in a field selects a word
//     (Page.TouchLongPress) and gives a haptic tick; on a link or an
//     image it opens the context menu as before. While a touch selection
//     is reported, two teardrop handles hang under its ends and a
//     floating toolbar sits above it (below when there is no room):
//     Copy, Select all, Share and Web search for page text; Cut, Copy,
//     Paste and Select all in a field. Dragging a handle moves that end
//     (Page.TouchSelectionMove), as does dragging on after the long
//     press; a tap elsewhere clears the selection.
//   - Overlay scroll indicators (touchsel_paint.go) show the thumbs of
//     what scrolled and fade out.
//   - <select> lists and date, time and color pickers open as bottom
//     sheets (touchsheet.go).
//
// Everything here is used only on touch windows (touchConfigure); the
// desktop is unchanged.

// Selection handle and toolbar sizes (chrome px, dp on Android).
const (
	tselHandleR   = 11.0 // handle radius
	tselHandleHit = 26.0 // hit radius around a handle's centre
	tselBarH      = 44.0 // toolbar height
	tselBarPad    = 14.0 // horizontal padding of a toolbar button
	tselBarGap    = 10.0 // between the selection and the toolbar
	tselBarMaxW   = 420.0
)

// Overlay scrollbar look and timing.
const (
	tindThick  = 4.0 // dp
	tindMargin = 2.0
	tindMinLen = 24.0
	tindShowMS = 700 // fully shown after the last scroll
	tindFadeMS = 300
)

// touchOverlay is Browser.tch.ov (ui goroutine).
type touchOverlay struct {
	t      *tab
	sel    engine.TouchSelection // the touch selection of t (page-area device px)
	seq    int                   // touch sequence taken by the overlay (tch.gen)
	mode   int                   // what that sequence does (tsel*)
	handle int                   // the handle dragged (0 start, 1 end)
	begun  bool                  // the drag's first move was sent
	grabX  float64               // finger offset from the dragged end's caret (window device px)
	grabY  float64
	lpSeq  int // the sequence of the last long press (drags after it extend the selection)
	lpSel  bool
	btns   []tselButton
	drawn  []image.Rectangle // window device px painted by the overlay
	ind    tindState
	sheet  *touchSheet // touchsheet.go
}

const (
	tselNone = iota
	tselDrag
	tselBar
	tselSheet
)

type tselButton struct {
	id string
	r  geom.Rect // chrome px
}

// tindState is the overlay scroll indicator (touchsel_paint.go).
type tindState struct {
	t     *tab
	s     engine.ScrollIndicator
	at    time.Time // last report
	timer bool      // a fade frame is scheduled
}

// touchConfigure wires a tab's page for touch screens.
func (b *Browser) touchConfigure(t *tab, cfg *engine.Config) {
	_, touch := b.win.(platform.TouchEventer)
	if !touch && !androidenv.Active() && !iosenv.Active() {
		return
	}
	cfg.OnScrollIndicator = func(s engine.ScrollIndicator) { t.post(func(b *Browser) { b.tindReport(t, s) }) }
	cfg.OnTouchSelection = func(s engine.TouchSelection) { t.post(func(b *Browser) { b.tselReport(t, s) }) }
	cfg.OnSelectSheet = func(s engine.SelectSheet) { t.post(func(b *Browser) { b.openSelectSheet(t, s) }) }
	cfg.OnPickerSheet = func(s engine.PickerSheet) { t.post(func(b *Browser) { b.openPickerSheet(t, s) }) }
}

// tselReport takes the engine's report of t's touch selection.
func (b *Browser) tselReport(t *tab, s engine.TouchSelection) {
	ov := &b.tch.ov
	if !s.Active {
		if ov.t == t {
			ov.t, ov.sel = nil, engine.TouchSelection{}
			b.touchOverlayChanged()
		}
		return
	}
	ov.t, ov.sel = t, s
	b.touchOverlayChanged()
}

// tselShown reports whether the touch selection's handles and toolbar
// are shown.
func (b *Browser) tselShown() bool {
	ov := &b.tch.ov
	return ov.t != nil && ov.t == b.cur() && ov.sel.Active && ov.sheet == nil && b.tselPageFree()
}

// tselPageFree reports whether nothing covers the page (touchPageAt's
// conditions without the point).
func (b *Browser) tselPageFree() bool {
	t := b.cur()
	return t != nil && t.dialog == nil && t.print == nil && !b.popupOpen() && b.fx.menu == nil && !b.tabSwitcherOpen() && !b.tabOverlayOpen() && !b.suggestOpen()
}

// tselLongPress handles a long press on t's page at px, py (page-area
// device px).
func (b *Browser) tselLongPress(s *touchSeq, t *tab, px, py int) {
	ov := &b.tch.ov
	ov.lpSeq, ov.lpSel = s.gen, false
	ch := t.page.TouchLongPress(px, py, s.mods)
	gen := s.gen
	go func() {
		select {
		case r := <-ch:
			if r == engine.TouchPressNone {
				return
			}
			b.postUser(func() {
				b.hapticLongPress()
				if ov.lpSeq == gen && r != engine.TouchPressMenu {
					ov.lpSel = true
				}
				if r == engine.TouchPressEditable {
					b.longPressKeyboard() // mobile.go
				}
			})
		case <-time.After(2 * time.Second):
		}
	}()
}

// touchOverlayBegin claims a new touch sequence for the overlay when its
// first finger lands on a picker sheet, a selection handle or the
// selection toolbar.
func (b *Browser) touchOverlayBegin(s *touchSeq, x, y float64) bool {
	ov := &b.tch.ov
	if ov.sheet != nil {
		ov.seq, ov.mode = s.gen, tselSheet
		b.sheetTouchBegin(x, y) // touchsheet.go
		return true
	}
	if !b.tselShown() {
		return false
	}
	pt := geom.Pt(x/b.scale, y/b.scale)
	for _, bt := range ov.btns {
		if bt.r.Contains(pt) {
			ov.seq, ov.mode = s.gen, tselBar
			return true
		}
	}
	best, bestD := -1, tselHandleHit
	for h := 0; h < 2; h++ {
		c, ok := b.tselHandleCenter(h)
		if !ok {
			continue
		}
		if d := math.Hypot(pt.X-c.X, pt.Y-c.Y); d <= bestD {
			best, bestD = h, d
		}
	}
	if best < 0 {
		return false
	}
	cx, cy := b.tselCaretPoint(best)
	ov.seq, ov.mode, ov.handle, ov.begun = s.gen, tselDrag, best, false
	ov.grabX, ov.grabY = x-cx, y-cy
	return true
}

// tselCaretPoint is the middle of an end's caret (window device px).
func (b *Browser) tselCaretPoint(h int) (float64, float64) {
	r := b.tch.ov.sel.Start
	if h == 1 {
		r = b.tch.ov.sel.End
	}
	o := b.pageOrigin()
	return float64(r.Min.X + o.X), float64(r.Min.Y+r.Max.Y)/2 + float64(o.Y)
}

// tselGesture handles the gestures of a sequence the overlay took (and
// drags after a long press that selected); true if it did.
func (b *Browser) tselGesture(s *touchSeq, g gesture) bool {
	ov := &b.tch.ov
	if s.gen == ov.lpSeq && s.t != nil && ov.seq != s.gen {
		switch g.Kind {
		case gPanStart, gPan, gPanEnd:
			// a drag after a long press moves the selection's end rather
			// than scrolling (as in Chrome)
			if ov.lpSel && ov.sel.Active && ov.t == s.t && g.Kind == gPan {
				o := b.pageOrigin()
				ov.t.page.TouchSelectionMove(1, int(g.X)-o.X, int(g.Y)-o.Y, !ov.begun)
				ov.begun = true
			}
			return true
		}
		return false
	}
	if ov.seq != s.gen || s.t != nil {
		return false
	}
	switch ov.mode {
	case tselSheet:
		b.sheetGesture(g) // touchsheet.go
	case tselBar:
		if g.Kind == gTap {
			pt := geom.Pt(g.X/b.scale, g.Y/b.scale)
			for _, bt := range ov.btns {
				if bt.r.Contains(pt) {
					b.tselAction(bt.id)
					break
				}
			}
		}
	case tselDrag:
		t := ov.t
		if t == nil || t != b.cur() {
			return true
		}
		switch g.Kind {
		case gPanStart, gPan:
			o := b.pageOrigin()
			x, y := g.X-ov.grabX-float64(o.X), g.Y-ov.grabY-float64(o.Y)
			t.page.TouchSelectionMove(ov.handle, int(x), int(y), !ov.begun)
			ov.begun = true
			b.touchOverlayChanged() // the toolbar hides while dragging
		case gPanEnd, gCancel, gTap:
			ov.mode = tselNone
			b.touchOverlayChanged()
		}
	}
	return true
}

// tselDragging reports whether a selection handle is being dragged.
func (b *Browser) tselDragging() bool {
	ov := &b.tch.ov
	return ov.mode == tselDrag && b.tch.seq != nil && b.tch.seq.gen == ov.seq
}

// tselTap clears the touch selection before a tap on the page reaches it.
func (b *Browser) tselTap(t *tab) {
	ov := &b.tch.ov
	if ov.t == t && ov.sel.Active {
		t.page.TouchSelectionClear(true)
	}
}

// tselAction runs a toolbar button.
func (b *Browser) tselAction(id string) {
	ov := &b.tch.ov
	t := ov.t
	if t == nil {
		return
	}
	text := ov.sel.Text
	switch id {
	case "copy":
		t.page.TouchSelectionCommand(engine.CmdCopy)
	case "cut":
		t.page.TouchSelectionCommand(engine.CmdCut)
	case "paste":
		t.page.TouchSelectionCommand(engine.CmdPaste)
	case "selectall":
		t.page.TouchSelectionCommand(engine.CmdSelectAll)
	case "share":
		if q := strings.TrimSpace(text); q != "" {
			go platform.ShareText("", q) // the shell's share sheet; bounded by the platform
		}
		t.page.TouchSelectionClear(true)
	case "search":
		if q := strings.Join(strings.Fields(text), " "); q != "" && len(b.tabs) < maxTabs {
			t.page.TouchSelectionClear(true)
			b.openSearchTab(q) // ctxmenu.go
		}
	}
	b.dirtyCh = true
}

// tselButtons are the toolbar's buttons for the current selection.
func (b *Browser) tselButtons() []tselButton {
	s := &b.tch.ov.sel
	var ids []string
	if s.Editable {
		if !s.Collapsed && !s.Password {
			ids = append(ids, "cut", "copy")
		}
		if s.CanPaste {
			ids = append(ids, "paste")
		}
		ids = append(ids, "selectall")
	} else {
		if !s.Password && !s.Collapsed {
			ids = append(ids, "copy")
		}
		ids = append(ids, "selectall")
		if platform.CanShare() && strings.TrimSpace(s.Text) != "" {
			ids = append(ids, "share")
		}
		if strings.TrimSpace(s.Text) != "" {
			ids = append(ids, "search")
		}
	}
	out := make([]tselButton, len(ids))
	for i, id := range ids {
		out[i].id = id
	}
	return out
}

func tselLabel(id string) string {
	switch id {
	case "cut":
		return i18n.T("common.cut", "Cut")
	case "copy":
		return i18n.T("common.copy", "Copy")
	case "paste":
		return i18n.T("common.paste", "Paste")
	case "selectall":
		return i18n.T("common.select_all", "Select all")
	case "share":
		return i18n.T("touchsel.share", "Share")
	case "search":
		return i18n.T("touchsel.web_search", "Web search")
	}
	return id
}

// tselHandleCenter is the centre of a handle's round part (chrome px);
// false when its end is outside the page area.
func (b *Browser) tselHandleCenter(h int) (geom.Point, bool) {
	s := &b.tch.ov.sel
	r := s.Start
	if h == 1 {
		r = s.End
	}
	if s.Collapsed {
		return geom.Point{}, false // a caret: no handles, the toolbar only
	}
	o := b.pageOrigin()
	pw, ph := b.pageSize()
	area := image.Rect(o.X, o.Y, o.X+pw, o.Y+ph)
	x, bot := r.Min.X+o.X, r.Max.Y+o.Y
	if !image.Pt(x, bot-1).In(area) {
		return geom.Point{}, false
	}
	cx, cy := float64(x)/b.scale, float64(bot)/b.scale+tselHandleR
	if h == 0 {
		return geom.Pt(cx-tselHandleR, cy), true
	}
	return geom.Pt(cx+tselHandleR, cy), true
}

// touchBack closes a picker sheet or the touch selection (the system
// Back button); true if it did.
func (b *Browser) touchBack() bool {
	ov := &b.tch.ov
	if ov.sheet != nil {
		b.closeSheet(true) // touchsheet.go
		return true
	}
	if ov.t != nil && ov.sel.Active && ov.t == b.cur() {
		ov.t.page.TouchSelectionClear(true)
		ov.t, ov.sel = nil, engine.TouchSelection{}
		b.touchOverlayChanged()
		return true
	}
	return false
}

// tindReport takes a scroll indicator report of t.
func (b *Browser) tindReport(t *tab, s engine.ScrollIndicator) {
	in := &b.tch.ov.ind
	if b.cur() != t {
		return
	}
	in.t, in.s, in.at = t, s, time.Now()
	b.touchOverlayChanged()
	b.tindSchedule()
}

// tindAlpha is the indicator's opacity now (0: hidden).
func (b *Browser) tindAlpha() float64 {
	in := &b.tch.ov.ind
	if in.t == nil || in.t != b.cur() {
		return 0
	}
	ms := float64(time.Since(in.at).Milliseconds())
	switch {
	case ms < tindShowMS:
		return 1
	case ms < tindShowMS+tindFadeMS:
		return 1 - (ms-tindShowMS)/tindFadeMS
	}
	return 0
}

// tindSchedule keeps frames coming while the indicator fades.
func (b *Browser) tindSchedule() {
	in := &b.tch.ov.ind
	if in.timer {
		return
	}
	in.timer = true
	var step func()
	step = func() {
		b.postUser(func() {
			in.timer = false
			b.touchOverlayChanged()
			if b.tindAlpha() > 0 {
				in.timer = true
				d := 32 * time.Millisecond
				if ms := time.Since(in.at).Milliseconds(); ms < tindShowMS {
					d = time.Duration(tindShowMS-ms) * time.Millisecond
				}
				time.AfterFunc(d, step)
			} else {
				in.t = nil
			}
		})
	}
	time.AfterFunc(tindShowMS*time.Millisecond, step)
}
