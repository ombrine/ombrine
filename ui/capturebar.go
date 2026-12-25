package ui

import (
	"math"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Capture indicators (PERM-UI, design b' "Permission model" 6). They are
// driven only by the engine's capture registry (engine.Config.
// OnCaptureState, re-read from Page.CaptureState when handled, so a late
// notification cannot show a stale state), never by page state:
//
//   - a badge on the tab's icon in the strip (red: camera or microphone,
//     blue: screen sharing), shown for background tabs too;
//   - a red capture icon at the right end of the address bar for the
//     current tab, whose menu says what is used and has a Stop button
//     (Page.StopCapture);
//   - while a tab of the window shares a screen, window or tab, a bar at
//     the bottom of the page area: "Sharing … with <origin>" and Stop
//     sharing (Page.StopDisplayCapture).
//
// The page cannot cover or remove them: they are chrome or chrome-drawn
// overlays, and they disappear only when the engine reports the devices
// closed.

// captureStateOf reads the authoritative capture state of t's page
// (tests replace it).
var captureStateOf = func(t *tab) engine.CaptureState {
	if t == nil || t.page == nil {
		return engine.CaptureState{}
	}
	return t.page.CaptureState()
}

// stopCapture stops t's captures (display only: the sharing bar). Tests
// replace it.
var stopCapture = func(t *tab, displayOnly bool) {
	if t == nil || t.page == nil {
		return
	}
	if displayOnly {
		t.page.StopDisplayCapture()
	} else {
		t.page.StopCapture()
	}
}

// capMenu is the address-bar capture icon's menu.
type capMenu struct {
	tab   *tab
	rect  geom.Rect
	hover string
}

// permGotState records a capture state change of t's page.
func (b *Browser) permGotState(t *tab, _ engine.CaptureState) {
	if !b.hasTab(t) {
		return
	}
	st := captureStateOf(t)
	s := b.permTab(t)
	if s.state == st {
		return
	}
	s.state = st
	if m := b.perm.capMenu; m != nil && m.tab == t && !st.Any() {
		b.perm.capMenu = nil
	}
	b.dirtyCh = true
	b.tx.ovDirty = true
	b.fxDirty()
}

// tabCapture returns t's capture state.
func (b *Browser) tabCapture(t *tab) engine.CaptureState {
	if s := b.perm.tabs[t]; s != nil {
		return s.state
	}
	return engine.CaptureState{}
}

// paintTabCaptureBadge draws the capture badge at the corner of a tab's
// icon at ix, iy (tabstrip.go paintTab).
func (b *Browser) paintTabCaptureBadge(p *painter, t *tab, ix, iy float64) {
	st := b.tabCapture(t)
	if !st.Any() {
		return
	}
	col := colError
	if !st.Camera && !st.Microphone {
		col = colFocus
	}
	var ring gfx.Path
	ring.Circle(ix+14, iy+13, 5.5)
	p.c.Fill(&ring, gfx.NonZero, colOnAccent)
	var dot gfx.Path
	dot.Circle(ix+14, iy+13, 4)
	p.c.Fill(&dot, gfx.NonZero, col)
}

// captureIconShown reports whether the current tab captures, or had a
// capture request refused by a block (the "blocked" icon, from which the
// block can be lifted, as Chromium's crossed-camera icon).
func (b *Browser) captureIconShown() bool {
	st := b.tabCapture(b.cur())
	return b.chromeShown() && (st.Any() || capBlocked(st))
}

// capBlocked reports a blocked request with no capture running.
func capBlocked(st engine.CaptureState) bool {
	return !st.Any() && (st.CameraBlocked || st.MicrophoneBlocked)
}

// captureIconRect is the capture icon inside the right end of the
// address bar, left of the key icon when that is shown.
func (b *Browser) captureIconRect() geom.Rect {
	kr := b.pwKeyRect()
	x := kr.Min.X
	if b.pwKeyShown() {
		x -= 30
	}
	w, h := 28.0, kr.H()
	y := kr.Min.Y
	if h > 30 {
		y += (h - 30) / 2
		h = 30
		w = 30
	}
	return geom.RectXYWH(x, y, w, h)
}

// paintCaptureIcon draws the address-bar capture icon (paintChrome).
func (b *Browser) paintCaptureIcon(p *painter) {
	if !b.captureIconShown() {
		return
	}
	st := b.tabCapture(b.cur())
	r := b.captureIconRect()
	if capBlocked(st) {
		// neutral, crossed out
		if b.hoverBtn == "capture" || b.perm.capMenu != nil {
			p.round(r, r.H()/2, colHover)
		}
		cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
		if st.CameraBlocked {
			paintCameraGlyph(p, cx, cy, colTextDim)
		} else {
			paintMicGlyph(p, cx, cy, colTextDim)
		}
		p.line(cx-8, cy+7, cx+8, cy-7, 2, colError)
		return
	}
	p.round(r, r.H()/2, colError)
	if b.hoverBtn == "capture" || b.perm.capMenu != nil {
		p.round(r, r.H()/2, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	switch {
	case st.Camera:
		paintCameraGlyph(p, cx, cy, colOnAccent)
	case st.Microphone:
		paintMicGlyph(p, cx, cy, colOnAccent)
	default:
		paintScreenGlyph(p, cx, cy, colOnAccent)
	}
}

// capMenuLines are the lines of the capture menu.
func capMenuLines(st engine.CaptureState) []string {
	var l []string
	if capBlocked(st) {
		switch {
		case st.CameraBlocked && st.MicrophoneBlocked:
			l = append(l, i18n.T("capturebar.cam_mic_blocked", "Camera and microphone blocked on this site"))
		case st.CameraBlocked:
			l = append(l, i18n.T("capturebar.cam_blocked", "Camera blocked on this site"))
		default:
			l = append(l, i18n.T("capturebar.mic_blocked", "Microphone blocked on this site"))
		}
		return append(l, i18n.T("capturebar.allow_reload", "Allow, then reload the page to use it"))
	}
	switch {
	case st.Camera && st.Microphone:
		l = append(l, i18n.T("capturebar.using_cam_mic", "Using your camera and microphone"))
	case st.Camera:
		l = append(l, i18n.T("capturebar.using_cam", "Using your camera"))
	case st.Microphone:
		l = append(l, i18n.T("capturebar.using_mic", "Using your microphone"))
	}
	if st.Screen {
		l = append(l, sharingWhat(st.Surface))
	}
	return l
}

func sharingWhat(surface string) string {
	switch surface {
	case "browser":
		return i18n.T("capturebar.sharing_this_tab", "Sharing this tab")
	case "window":
		return i18n.T("capturebar.sharing_window", "Sharing a window")
	}
	return i18n.T("capturebar.sharing_screen", "Sharing your screen")
}

func (b *Browser) capMenuLayout(m *capMenu) {
	st := b.tabCapture(m.tab)
	h := 16 + 22 + 20*float64(len(capMenuLines(st))) + 12 + 30 + 14
	ir := b.captureIconRect()
	w := 300.0
	x := clampF(ir.Max.X-w+12, 4, b.uiW()-w-4)
	m.rect = geom.RectXYWH(x, ir.Max.Y+8, w, h)
}

func (m *capMenu) stopRect() geom.Rect {
	return geom.RectXYWH(m.rect.Max.X-16-96, m.rect.Max.Y-44, 96, 30)
}

// sharingTab returns the tab of the window that shares a display, if any
// (the current tab first).
func (b *Browser) sharingTab() *tab {
	if t := b.cur(); t != nil && b.tabCapture(t).Screen {
		return t
	}
	for _, t := range b.tabs {
		if b.tabCapture(t).Screen {
			return t
		}
	}
	return nil
}

// shareBarRect is the sharing bar at the bottom of the page area.
func (b *Browser) shareBarRect() (geom.Rect, bool) {
	if b.sharingTab() == nil {
		return geom.Rect{}, false
	}
	w := minF(520, b.uiW()-16)
	return geom.RectXYWH((b.uiW()-w)/2, b.uiH()-56, w, 42), true
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func (b *Browser) shareBarButtons(r geom.Rect, other bool) (stop, show geom.Rect) {
	// the buttons grow with their (translated) labels
	p := b.painter(nil)
	sw := math.Max(112, math.Ceil(p.measure(i18n.T("capturebar.stop_sharing", "Stop sharing"))+24))
	stop = geom.RectXYWH(r.Max.X-10-sw, r.Min.Y+6, sw, 30)
	if other {
		hw := math.Max(70, math.Ceil(p.measure(i18n.T("capturebar.show", "Show"))+24))
		show = geom.RectXYWH(stop.Min.X-8-hw, r.Min.Y+6, hw, 30)
	}
	return
}

// captureRects returns the capture overlays' rectangles (permRects).
func (b *Browser) captureRects() []geom.Rect {
	var rs []geom.Rect
	if m := b.perm.capMenu; m != nil {
		if st := b.tabCapture(m.tab); m.tab != b.cur() || !(st.Any() || capBlocked(st)) || !b.chromeShown() {
			b.perm.capMenu = nil
		} else {
			b.capMenuLayout(m)
			rs = append(rs, m.rect)
		}
	}
	if r, ok := b.shareBarRect(); ok {
		rs = append(rs, r)
	}
	return rs
}

// captureMouse handles the capture icon, its menu and the sharing bar.
func (b *Browser) captureMouse(e platform.MouseEvent) bool {
	pt := b.devPt(e.X, e.Y)
	down := e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft
	if m := b.perm.capMenu; m != nil {
		inside := m.rect.Contains(pt)
		h := ""
		if m.stopRect().Contains(pt) {
			h = "stop"
		}
		if h != m.hover {
			m.hover = h
			b.fxDirty()
		}
		if down {
			if h == "stop" {
				if st := b.tabCapture(m.tab); capBlocked(st) {
					b.allowBlockedCapture(m.tab, st)
				} else {
					stopCapture(m.tab, false)
				}
				b.perm.capMenu = nil
				b.fxDirty()
				return true
			}
			if !inside {
				b.perm.capMenu = nil
				b.fxDirty()
				if b.captureIconShown() && b.captureIconRect().Contains(pt) {
					return true // the icon toggles the menu closed
				}
				return false
			}
		}
		if inside {
			return true
		}
	}
	if r, ok := b.shareBarRect(); ok && r.Contains(pt) {
		st := b.sharingTab()
		stop, show := b.shareBarButtons(r, st != b.cur())
		if down {
			switch {
			case stop.Contains(pt):
				stopCapture(st, true)
				b.fxDirty()
			case st != b.cur() && show.Contains(pt):
				if i := b.tabIndex(st); i >= 0 {
					b.switchTab(i)
				}
			}
		}
		return true
	}
	if b.captureIconShown() && b.captureIconRect().Contains(pt) {
		if b.hoverBtn != "capture" {
			b.hoverBtn = "capture"
			b.dirtyCh = true
		}
		if down {
			m := &capMenu{tab: b.cur()}
			b.closeMenus()
			b.closePopup()
			b.capMenuLayout(m)
			b.perm.capMenu = m
			b.fxDirty()
		}
		return true
	}
	if b.hoverBtn == "capture" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	return false
}

// paintCaptureOverlays draws the capture menu and the sharing bar
// (paintPerm).
func (b *Browser) paintCaptureOverlays(p *painter) {
	if m := b.perm.capMenu; m != nil {
		r := m.rect
		paintPanel(p, r)
		st := b.tabCapture(m.tab)
		origin, label, btn := st.Origin, i18n.T("capturebar.stop", "Stop"), colError
		if capBlocked(st) {
			origin, label, btn = st.BlockedOrigin, i18n.T("common.allow", "Allow"), colFocus
		}
		p.text(permOriginLine(p, origin, r.W()-32, ""), r.Min.X+16, r.Min.Y+30, r.W()-32, colText)
		for i, l := range capMenuLines(st) {
			p.text(l, r.Min.X+16, r.Min.Y+52+20*float64(i), r.W()-32, colTextDim)
		}
		sr := m.stopRect()
		p.round(sr, 15, btn)
		if m.hover == "stop" {
			p.round(sr, 15, colHover)
		}
		sw := p.measure(label)
		p.text(label, sr.Min.X+(sr.W()-sw)/2, p.baseline(sr.Min.Y, sr.H()), 0, colOnAccent)
	}
	if r, ok := b.shareBarRect(); ok {
		t := b.sharingTab()
		st := b.tabCapture(t)
		other := t != b.cur()
		p.round(r, 8, colToast)
		stop, show := b.shareBarButtons(r, other)
		what := sharingWhat(st.Surface)
		if st.Surface == "browser" && other {
			what = i18n.T("capturebar.sharing_a_tab", "Sharing a tab")
		}
		maxW := (stop.Min.X - 12) - (r.Min.X + 36)
		if other {
			maxW = (show.Min.X - 12) - (r.Min.X + 36)
		}
		paintScreenGlyph(p, r.Min.X+20, r.Min.Y+r.H()/2, colToastText)
		// the origin is shortened to the room the rest of the line leaves
		rest := p.measure(i18n.T("capturebar.sharing_with", "{what} with {origin}", "what", what, "origin", ""))
		line := i18n.T("capturebar.sharing_with", "{what} with {origin}", "what", what,
			"origin", permOriginLine(p, st.Origin, maxW-rest, ""))
		p.text(line, r.Min.X+36, p.baseline(r.Min.Y, r.H()), maxW, colToastText)
		p.round(stop, 15, colError)
		stopL := i18n.T("capturebar.stop_sharing", "Stop sharing")
		sw := p.measure(stopL)
		p.text(stopL, stop.Min.X+(stop.W()-sw)/2, p.baseline(stop.Min.Y, stop.H()), 0, colOnAccent)
		if other {
			p.round(show, 15, colField)
			showL := i18n.T("capturebar.show", "Show")
			hw := p.measure(showL)
			p.text(showL, show.Min.X+(show.W()-hw)/2, p.baseline(show.Min.Y, show.H()), 0, colFocus)
		}
	}
}

// allowBlockedCapture lifts the blocks shown by the blocked icon (the
// engine then clears the page's blocked state; the page asks again).
func (b *Browser) allowBlockedCapture(t *tab, st engine.CaptureState) {
	if st.BlockedOrigin == "" {
		return
	}
	ps := b.permPrefs(t)
	if st.CameraBlocked {
		_ = engine.SetMediaPermission(ps, st.BlockedOrigin, engine.PermissionCamera, profile.ToggleAllow)
	}
	if st.MicrophoneBlocked {
		_ = engine.SetMediaPermission(ps, st.BlockedOrigin, engine.PermissionMicrophone, profile.ToggleAllow)
	}
}
