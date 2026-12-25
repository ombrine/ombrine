package ui

import (
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Permission prompt for camera and microphone (PERM-UI, videoconferencing
// design b' "Permission model" 3). The engine asks through
// engine.Config.OnPermissionRequest; the bubble is drawn by the browser,
// anchored under the left end of the address bar, never inside page
// content. Display capture requests go to the screen picker
// (screenpicker.go); the capture indicators are in capturebar.go.
//
// Rules:
//   - Only the selected tab's prompt is shown; other tabs keep theirs
//     until they are selected (the engine also holds requests of hidden
//     pages). A request whose Cancel channel closes (document gone, page
//     closed) disappears.
//   - Input is ignored for permInputDelay after the bubble appeared or
//     moved (Chromium's InputEventActivationProtector), so a click or key
//     aimed at the page cannot land on Allow.
//   - The bubble takes no keys until the user clicks into it: keys typed
//     into the page while it appeared go on to the page. Once focused,
//     the default button is Block, Escape dismisses, and Enter or Space
//     presses the focused button (never Allow by default).
//   - The origin is the serialized top-level origin (ASCII; an IDN host
//     stays in punycode as in the address bar), cut on the left when too
//     long so the registrable domain always shows; device labels are OS
//     text with control and bidi characters removed.

// permInputDelay: input to the bubble and the picker is ignored this long
// after they appear or change layout.
var permInputDelay = 500 * time.Millisecond

const (
	permW    = 372.0
	permRowH = 30.0
)

// permUI is the permission and capture UI state of a window.
type permUI struct {
	tabs    map[*tab]*permTab
	bubble  *permBubble
	picker  *screenPicker
	capMenu *capMenu
}

// permTab holds a tab's pending requests and capture state.
type permTab struct {
	pending []*permPending
	state   engine.CaptureState
}

// permPending is one request waiting for the user.
type permPending struct {
	req    engine.PermissionRequest
	decide func(engine.PermissionDecision)
	done   bool
}

// finish answers the request once.
func (pp *permPending) finish(d engine.PermissionDecision) {
	if pp.done {
		return
	}
	pp.done = true
	if pp.decide != nil {
		pp.decide(d)
	}
}

// cancelled reports whether the engine withdrew the request.
func (pp *permPending) cancelled() bool {
	if pp.req.Cancel == nil {
		return false
	}
	select {
	case <-pp.req.Cancel:
		return true
	default:
		return false
	}
}

// permBubble is the shown camera/microphone prompt.
type permBubble struct {
	tab     *tab
	pp      *permPending
	rect    geom.Rect
	shown   time.Time
	focused bool
	focus   string // focused control: "block", "once", "always", "close", "cam", "mic"
	hover   string
	press   string
	cam     int // selected device indices
	mic     int
}

func (bb *permBubble) early() bool { return time.Since(bb.shown) < permInputDelay }

// permConfigure wires the permission and capture callbacks of t's page.
func (b *Browser) permConfigure(t *tab, cfg *engine.Config) {
	cfg.OnPermissionRequest = func(r engine.PermissionRequest, decide func(engine.PermissionDecision)) {
		// never dropped: a lost request would leave the page's prompt
		// pending until the document goes away
		t.postUser(func(b *Browser) { b.permGotRequest(t, r, decide) })
	}
	cfg.OnCaptureState = func(s engine.CaptureState) {
		t.postUser(func(b *Browser) { b.permGotState(t, s) })
	}
	cfg.OnCaptureNotice = func(n engine.CaptureNotice) {
		t.postUser(func(b *Browser) {
			if b.cur() == t {
				b.showToast(captureNoticeText(n))
			}
		})
	}
}

// captureNoticeText is the browser's hint for a getUserMedia call that
// found no device (the page gets NotFoundError).
func captureNoticeText(n engine.CaptureNotice) string {
	switch {
	case n.NoCamera && n.NoMicrophone:
		return i18n.T("permission.no_devices", "No camera or microphone found. Connect one and try again.")
	case n.NoCamera:
		return i18n.T("permission.no_camera", "No camera found. Connect a camera and try again.")
	default:
		return i18n.T("permission.no_mic", "No microphone found. Connect a microphone and try again.")
	}
}

func (b *Browser) permTab(t *tab) *permTab {
	if b.perm.tabs == nil {
		b.perm.tabs = map[*tab]*permTab{}
	}
	s := b.perm.tabs[t]
	if s == nil {
		s = &permTab{}
		b.perm.tabs[t] = s
	}
	return s
}

// permGotRequest queues a request of t's page.
func (b *Browser) permGotRequest(t *tab, r engine.PermissionRequest, decide func(engine.PermissionDecision)) {
	pp := &permPending{req: r, decide: decide}
	if !b.hasTab(t) {
		pp.finish(engine.PermissionDecision{})
		return
	}
	s := b.permTab(t)
	if len(s.pending) >= 8 {
		pp.finish(engine.PermissionDecision{}) // the engine shows one at a time; this is a bound only
		return
	}
	s.pending = append(s.pending, pp)
	b.permSync()
}

// permTick drops withdrawn requests and closed tabs (UI ticker).
func (b *Browser) permTick() {
	if len(b.perm.tabs) == 0 {
		return
	}
	changed := false
	for t, s := range b.perm.tabs {
		if !b.hasTab(t) {
			for _, pp := range s.pending {
				pp.finish(engine.PermissionDecision{})
			}
			delete(b.perm.tabs, t)
			changed = true
			continue
		}
		keep := s.pending[:0]
		for _, pp := range s.pending {
			if pp.done || pp.cancelled() {
				changed = true
				continue
			}
			keep = append(keep, pp)
		}
		s.pending = keep
	}
	if changed {
		b.dirtyCh = true
	}
	b.permSync()
}

// permSync shows the current tab's first pending request (bubble or
// picker) and hides prompts of other tabs or withdrawn requests.
func (b *Browser) permSync() {
	t := b.cur()
	if bb := b.perm.bubble; bb != nil && (bb.tab != t || bb.pp.done || bb.pp.cancelled()) {
		b.perm.bubble = nil
		b.fxDirty()
	}
	if pk := b.perm.picker; pk != nil && (pk.tab != t || pk.pp.done || pk.pp.cancelled()) {
		b.perm.picker = nil
		b.fxDirty()
	}
	if t == nil || b.perm.bubble != nil || b.perm.picker != nil || b.perm.tabs == nil {
		return
	}
	s := b.perm.tabs[t]
	if s == nil {
		return
	}
	for len(s.pending) > 0 && (s.pending[0].done || s.pending[0].cancelled()) {
		s.pending = s.pending[1:]
	}
	if len(s.pending) == 0 {
		return
	}
	pp := s.pending[0]
	if b.fullscreen {
		b.escapeFullscreen()
	}
	if pp.req.Display {
		b.openPicker(t, pp) // screenpicker.go
		return
	}
	bb := &permBubble{tab: t, pp: pp, focus: "block"}
	bb.cam = defaultChoice(pp.req.Cameras)
	bb.mic = defaultChoice(pp.req.Microphones)
	b.perm.bubble = bb
	b.permLayout()
	b.fxDirty()
}

func defaultChoice(cs []engine.DeviceChoice) int {
	for i, c := range cs {
		if c.Default {
			return i
		}
	}
	return 0
}

// permLayout positions the bubble.
func (b *Browser) permLayout() {
	bb := b.perm.bubble
	if bb == nil {
		return
	}
	r := bb.pp.req
	h := 16.0 + 22 // title
	if r.Origin != "" && r.Origin != r.TopOrigin {
		h += 20
	}
	if r.Camera {
		h += permRowH + 6
	}
	if r.Microphone {
		h += permRowH + 6
	}
	if r.StorageAccess || r.ClipboardRead || r.Notifications {
		h += permRowH + 6 // permission_storage.go, permission_clipboard.go
	}
	h += 12 + 30 + 14 // buttons
	x, y := 8.0, 8.0
	if b.chromeShown() {
		ar := b.addressRect()
		x, y = ar.Min.X, ar.Max.Y+8
	}
	x = clampF(x, 4, math.Max(4, b.uiW()-permW-4))
	y = clampF(y, 4, math.Max(4, b.uiH()-h-4))
	if nr := geom.RectXYWH(x, y, permW, h); nr != bb.rect {
		bb.rect = nr
		bb.shown = time.Now() // moved buttons: the input delay starts again
	}
}

// geometry
func (bb *permBubble) closeRect() geom.Rect {
	return geom.RectXYWH(bb.rect.Max.X-34, bb.rect.Min.Y+8, 26, 26)
}

func (bb *permBubble) rowsTop() float64 {
	y := bb.rect.Min.Y + 16 + 22
	r := bb.pp.req
	if r.Origin != "" && r.Origin != r.TopOrigin {
		y += 20
	}
	return y
}

func (bb *permBubble) camRect() geom.Rect {
	return geom.RectXYWH(bb.rect.Min.X+130, bb.rowsTop(), bb.rect.W()-146, permRowH-4)
}

func (bb *permBubble) micRect() geom.Rect {
	y := bb.rowsTop()
	if bb.pp.req.Camera {
		y += permRowH + 6
	}
	return geom.RectXYWH(bb.rect.Min.X+130, y, bb.rect.W()-146, permRowH-4)
}

// buttonRects: Block, Allow this time, Allow always (zero if not offered).
func (bb *permBubble) buttonRects() (block, once, always geom.Rect) {
	y := bb.rect.Max.Y - 44
	x := bb.rect.Max.X - 16
	if bb.pp.req.CanRemember {
		always = geom.RectXYWH(x-104, y, 104, 30)
		x -= 104 + 8
	}
	once = geom.RectXYWH(x-118, y, 118, 30)
	x -= 118 + 8
	block = geom.RectXYWH(x-82, y, 82, 30)
	return
}

func (bb *permBubble) controls() []string {
	var c []string
	if bb.pp.req.Camera && len(bb.pp.req.Cameras) > 1 {
		c = append(c, "cam")
	}
	if bb.pp.req.Microphone && len(bb.pp.req.Microphones) > 1 {
		c = append(c, "mic")
	}
	c = append(c, "block", "once")
	if bb.pp.req.CanRemember {
		c = append(c, "always")
	}
	return append(c, "close")
}

func (bb *permBubble) hit(pt geom.Point) string {
	blk, once, alw := bb.buttonRects()
	switch {
	case bb.closeRect().Contains(pt):
		return "close"
	case blk.Contains(pt):
		return "block"
	case once.Contains(pt):
		return "once"
	case bb.pp.req.CanRemember && alw.Contains(pt):
		return "always"
	case bb.pp.req.Camera && bb.camRect().Contains(pt):
		return "cam"
	case bb.pp.req.Microphone && bb.micRect().Contains(pt):
		return "mic"
	}
	return ""
}

// permDecide answers the shown bubble's request.
func (b *Browser) permDecide(bb *permBubble, d engine.PermissionDecision) {
	r := bb.pp.req
	if d.Allow {
		if r.Camera && bb.cam < len(r.Cameras) {
			d.Camera = r.Cameras[bb.cam].Token
		}
		if r.Microphone && bb.mic < len(r.Microphones) {
			d.Microphone = r.Microphones[bb.mic].Token
		}
	}
	if !r.CanRemember {
		d.Remember = false
	}
	bb.pp.finish(d)
	if b.perm.bubble == bb {
		b.perm.bubble = nil
	}
	b.dirtyCh = true
	b.fxDirty()
	b.permSync()
}

// permActivate runs control c of the bubble.
func (b *Browser) permActivate(bb *permBubble, c string) {
	r := bb.pp.req
	switch c {
	case "block":
		// Chromium remembers Block for the origin
		b.permDecide(bb, engine.PermissionDecision{Remember: r.CanRemember})
	case "once":
		b.permDecide(bb, engine.PermissionDecision{Allow: true})
	case "always":
		b.permDecide(bb, engine.PermissionDecision{Allow: true, Remember: true})
	case "close":
		b.permDecide(bb, engine.PermissionDecision{Dismissed: true})
	case "cam":
		if n := len(r.Cameras); n > 0 {
			bb.cam = (bb.cam + 1) % n
			b.fxDirty()
		}
	case "mic":
		if n := len(r.Microphones); n > 0 {
			bb.mic = (bb.mic + 1) % n
			b.fxDirty()
		}
	}
}

// permKey routes keys to the bubble or the picker. True if consumed.
func (b *Browser) permKey(e platform.KeyEvent) bool {
	b.permSync()
	if pk := b.perm.picker; pk != nil {
		return b.pickerKey(pk, e) // screenpicker.go
	}
	if m := b.perm.capMenu; m != nil && e.Down && e.Key == "Escape" {
		b.perm.capMenu = nil
		b.fxDirty()
		return true
	}
	bb := b.perm.bubble
	if bb == nil || !bb.focused {
		return false // an unfocused bubble takes no keys
	}
	if accelMods(e.Mods) || e.Key == "F6" && !e.Mods.Alt() && !e.Mods.Meta() {
		return false // browser shortcuts and F6 pane cycle still work
	}
	if !e.Down {
		return true
	}
	if bb.early() || e.Repeat {
		return true
	}
	cs := bb.controls()
	switch {
	case e.Key == "Escape":
		b.permActivate(bb, "close")
	case e.Key == "Tab" || e.Key == "ArrowRight" || e.Key == "ArrowLeft":
		i := indexOf(cs, bb.focus)
		d := 1
		if e.Key == "ArrowLeft" || e.Key == "Tab" && e.Mods.Shift() {
			d = -1
		}
		bb.focus = cs[(i+d+len(cs))%len(cs)]
		b.fxDirty()
	case e.Key == "Enter" || e.Key == " " || e.Code == "Space":
		b.permActivate(bb, bb.focus)
	}
	return true
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return 0
}

// permMouse handles the mouse for the bubble, the picker, the capture
// icon and its menu and the sharing bar. True if consumed.
func (b *Browser) permMouse(e platform.MouseEvent) bool {
	b.permSync()
	if pk := b.perm.picker; pk != nil {
		return b.pickerMouse(pk, e) // screenpicker.go
	}
	if b.captureMouse(e) { // capturebar.go
		return true
	}
	bb := b.perm.bubble
	if bb == nil {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	inside := bb.rect.Contains(pt)
	h := bb.hit(pt)
	if h != bb.hover {
		bb.hover = h
		b.fxDirty()
	}
	switch e.Kind {
	case platform.MouseDown:
		if !inside {
			bb.focused = false // keys go back to the page; the prompt stays
			b.fxDirty()
			return false
		}
		if bb.early() {
			bb.press = ""
			return true // too soon after it appeared: ignored
		}
		bb.focused = true
		bb.press = h
		if h != "" {
			bb.focus = h
		}
		b.fxDirty()
		return true
	case platform.MouseUp:
		pressed := bb.press
		bb.press = ""
		if pressed == "" || pressed != h || e.Button != platform.ButtonLeft || bb.early() {
			return inside
		}
		b.permActivate(bb, h)
		return true
	}
	return inside
}

// permRects returns the rectangles of the visible permission overlays
// (overlayRects).
func (b *Browser) permRects() []geom.Rect {
	b.permSync()
	var rs []geom.Rect
	if bb := b.perm.bubble; bb != nil {
		b.permLayout()
		rs = append(rs, bb.rect)
	}
	if pk := b.perm.picker; pk != nil {
		b.pickerLayout(pk)
		rs = append(rs, pk.rect)
	}
	return append(rs, b.captureRects()...) // capturebar.go
}

// paintPerm draws the bubble, the picker and the capture overlays
// (paintBrowse).
func (b *Browser) paintPerm(p *painter) {
	b.paintCaptureOverlays(p) // capturebar.go
	if pk := b.perm.picker; pk != nil {
		b.paintPicker(p, pk)
	}
	if bb := b.perm.bubble; bb != nil {
		b.paintPermBubble(p, bb)
	}
}

func (b *Browser) paintPermBubble(p *painter, bb *permBubble) {
	r := bb.rect
	req := bb.pp.req
	paintPanel(p, r)
	x := r.Min.X + 16
	w := r.W() - 32 - 30
	// the origin is shortened to the room the rest of the line leaves
	rest := p.measure(i18n.T("permission.wants_to", "{origin} wants to", "origin", ""))
	p.text(i18n.T("permission.wants_to", "{origin} wants to", "origin", permOriginLine(p, req.TopOrigin, w-rest, "")), x, r.Min.Y+30, w, colText)
	cr := bb.closeRect()
	if bb.hover == "close" || bb.focused && bb.focus == "close" {
		p.round(cr, 6, colHover)
	}
	if bb.focused && bb.focus == "close" {
		p.strokeRound(cr.Inset(-1, -1, -1, -1), 7, 2, colFocus)
	}
	p.cross(cr.Min.X+cr.W()/2, cr.Min.Y+cr.H()/2, 4.5, 1.5, colTextDim)
	if req.Origin != "" && req.Origin != req.TopOrigin {
		rest := p.measure(i18n.T("permission.embedded_asks", "{origin} asks (embedded)", "origin", ""))
		p.text(i18n.T("permission.embedded_asks", "{origin} asks (embedded)", "origin", permOriginLine(p, req.Origin, r.W()-32-rest, "")), x, r.Min.Y+50, r.W()-32, colTextDim)
	}
	row := func(label string, rr geom.Rect, choices []engine.DeviceChoice, sel int, name string, cam bool) {
		cy := rr.Min.Y + rr.H()/2
		if cam {
			paintCameraGlyph(p, x+8, cy, colIcon)
		} else {
			paintMicGlyph(p, x+8, cy, colIcon)
		}
		p.text(label, x+24, p.baseline(rr.Min.Y, rr.H()), 90, colText)
		p.round(rr, 4, colField)
		if bb.focused && bb.focus == name {
			p.strokeRound(rr.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if bb.hover == name && len(choices) > 1 {
			p.round(rr, 4, colHover)
		}
		lbl := i18n.T("permission.default_device", "Default device")
		if sel < len(choices) {
			lbl = safeLabel(choices[sel].Label, 80)
			if lbl == "" {
				lbl = i18n.T("permission.device_n", "Device {n}", "n", sel+1)
			}
		}
		p.text(lbl, rr.Min.X+8, p.baseline(rr.Min.Y, rr.H()), rr.W()-30, colText)
		if len(choices) > 1 {
			ax := rr.Max.X - 14
			p.line(ax-4, cy-2, ax, cy+2, 1.4, colTextDim)
			p.line(ax, cy+2, ax+4, cy-2, 1.4, colTextDim)
		}
	}
	if req.Camera {
		row(i18n.T("permission.camera", "Camera"), bb.camRect(), req.Cameras, bb.cam, "cam", true)
	}
	if req.Microphone {
		row(i18n.T("permission.microphone", "Microphone"), bb.micRect(), req.Microphones, bb.mic, "mic", false)
	}
	if req.StorageAccess {
		paintStorageAccessRow(p, bb, x) // permission_storage.go
	}
	if req.ClipboardRead {
		paintClipboardReadRow(p, bb, x) // permission_clipboard.go
	}
	if req.Notifications {
		paintNotificationsRow(p, bb, x) // permission_clipboard.go
	}
	blk, once, alw := bb.buttonRects()
	btn := func(rr geom.Rect, label, name string, primary bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colOnAccent
		}
		p.round(rr, 15, bg)
		if !primary {
			p.strokeRound(rr.Inset(0.5, 0.5, 0.5, 0.5), 15, 1, colBorder)
		}
		if bb.hover == name {
			p.round(rr, 15, colHover)
		}
		if bb.focused && bb.focus == name {
			p.strokeRound(rr.Inset(-2, -2, -2, -2), 17, 2, colFocus)
		}
		lw := p.measure(label)
		p.text(label, rr.Min.X+(rr.W()-lw)/2, p.baseline(rr.Min.Y, rr.H()), rr.W()-8, fg)
	}
	btn(blk, i18n.T("common.block", "Block"), "block", false)
	btn(once, permOnceLabel(req), "once", false)
	if req.CanRemember {
		btn(alw, i18n.T("permission.allow_always", "Allow always"), "always", false)
	}
}

// permOriginLine is "<host><suffix>" fitting maxW: the origin as the
// address bar shows it (ASCII; http and non-default ports kept), cut on
// the left so the end of the host always shows.
func permOriginLine(p *painter, origin string, maxW float64, suffix string) string {
	host := permOriginText(origin)
	if p.measure(host+suffix) <= maxW {
		return host + suffix
	}
	r := []rune(host)
	lo, hi := 0, len(r)
	for lo < hi {
		mid := (lo + hi) / 2
		if p.measure("…"+string(r[mid:])+suffix) <= maxW {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return "…" + string(r[lo:]) + suffix
}

// permOriginText is the display form of a serialized origin: the host
// (with port), "http://" kept for insecure origins. Anything that is not
// printable ASCII is escaped, so no Unicode lookalike or bidi control can
// reach the prompt.
func permOriginText(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return asciiOnly(origin)
	}
	s := u.Host
	if u.Scheme != "https" {
		s = u.Scheme + "://" + s
	}
	return asciiOnly(s)
}

func asciiOnly(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 300; i++ {
		c := s[i]
		if c >= 0x21 && c < 0x7f {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(string("0123456789abcdef"[c>>4])+string("0123456789abcdef"[c&15])))
		}
	}
	return b.String()
}

// safeLabel clips untrusted OS text (device labels, window titles) and
// removes control, format (bidi) and other invisible characters.
func safeLabel(s string, n int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	k := 0
	for _, r := range s {
		if k >= n {
			b.WriteString("…")
			break
		}
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029':
			continue
		}
		b.WriteRune(r)
		k++
	}
	return strings.TrimSpace(b.String())
}

// paintCameraGlyph draws a 14px camera centred at cx, cy.
func paintCameraGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	p.round(geom.RectXYWH(cx-7, cy-4.5, 9.5, 9), 2, col)
	var tri gfx.Path
	tri.MoveTo(cx+3, cy-0.5)
	tri.LineTo(cx+7, cy-3.5)
	tri.LineTo(cx+7, cy+3.5)
	tri.LineTo(cx+3, cy+0.5)
	tri.Close()
	p.c.Fill(&tri, gfx.NonZero, col)
}

// paintMicGlyph draws a 14px microphone centred at cx, cy.
func paintMicGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	p.round(geom.RectXYWH(cx-2.5, cy-7, 5, 9), 2.5, col)
	var arc gfx.Path
	arc.Arc(cx, cy, 4.5, 0, math.Pi, false)
	p.c.Stroke(&arc, gfx.StrokeStyle{Width: 1.3}, col)
	p.line(cx, cy+4.5, cx, cy+7, 1.3, col)
}

// paintScreenGlyph draws a 14px screen centred at cx, cy.
func paintScreenGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	p.strokeRound(geom.RectXYWH(cx-7, cy-5.5, 14, 9.5), 1.5, 1.4, col)
	p.line(cx-3, cy+6, cx+3, cy+6, 1.4, col)
}

// ---------------------------------------------------------------------------
// Site information helpers (for ui/siteinfo.go; see ui/TODO.md)

// SitePermissionRow is one camera/microphone row of the site-info popup.
type SitePermissionRow struct {
	Kind  string         // engine.PermissionCamera or engine.PermissionMicrophone
	Label string         // "Camera", "Microphone"
	Value profile.Toggle // ask (""), allow, block
	Live  bool           // the current tab uses the device now
}

// sitePermissionRows returns the camera and microphone rows for the
// current tab's top-level origin (nil for non-http(s) pages).
func (b *Browser) sitePermissionRows() []SitePermissionRow {
	t := b.cur()
	if t == nil {
		return nil
	}
	o := originForPerm(tabDocURL(t)) // the document on screen, also while a navigation is pending (siteinfo.go)
	if o == "" {
		return nil
	}
	ps := b.permPrefs(t)
	st := engine.CaptureState{}
	if s := b.perm.tabs[t]; s != nil {
		st = s.state
	}
	return []SitePermissionRow{
		{engine.PermissionCamera, i18n.T("permission.camera", "Camera"), engine.MediaPermission(ps, o, engine.PermissionCamera), st.Camera},
		{engine.PermissionMicrophone, i18n.T("permission.microphone", "Microphone"), engine.MediaPermission(ps, o, engine.PermissionMicrophone), st.Microphone},
	}
}

// sitePermItems are the site-info popup's camera and microphone rows:
// shown while the site has a stored decision or the tab uses the device
// (Chromium). The switch allows or blocks; blocking a device in use
// stops the tab's capture. "Reset permissions" forgets the decisions (the
// site asks again).
func (b *Browser) sitePermItems() []popItem {
	var items []popItem
	stored := false
	for _, r := range b.sitePermissionRows() {
		if r.Value == profile.ToggleDefault && !r.Live {
			continue
		}
		stored = stored || r.Value != profile.ToggleDefault
		on := r.Value == profile.ToggleAllow || (r.Live && r.Value != profile.ToggleBlock)
		hint := i18n.T("permission.blocked", "Blocked")
		switch {
		case r.Live:
			hint = i18n.T("permission.in_use", "In use")
		case on:
			hint = i18n.T("permission.allowed", "Allowed")
		}
		kind, next := r.Kind, profile.ToggleBlock
		if !on {
			next = profile.ToggleAllow
		}
		items = append(items, popItem{kind: itemToggle, id: "perm-" + r.Kind, label: r.Label, on: on, hint: hint,
			act: func() {
				_ = b.setSitePermission(kind, next)
				b.pop.dirty, b.dirtyCh = true, true
			}})
	}
	if stored {
		items = append(items, popItem{kind: itemLink, id: "perm-reset", label: i18n.T("permission.reset", "Reset permissions"), act: func() {
			for _, k := range []string{engine.PermissionCamera, engine.PermissionMicrophone} {
				_ = b.setSitePermission(k, profile.ToggleDefault)
			}
			b.pop.dirty, b.dirtyCh = true, true
		}})
	}
	return items
}

// setSitePermission stores a site-info choice for the current tab's
// origin. Revoking (block or ask) while the device is in use stops the
// tab's captures, as Chromium does.
func (b *Browser) setSitePermission(kind string, v profile.Toggle) error {
	t := b.cur()
	if t == nil {
		return nil
	}
	o := originForPerm(t.url)
	if o == "" {
		return nil
	}
	if err := engine.SetMediaPermission(b.permPrefs(t), o, kind, v); err != nil {
		return err
	}
	if v != profile.ToggleAllow {
		if s := b.perm.tabs[t]; s != nil && (kind == engine.PermissionCamera && s.state.Camera || kind == engine.PermissionMicrophone && s.state.Microphone) {
			stopCapture(t, false)
		}
	}
	return nil
}

// permPrefs is the prefs store decisions are kept in (nil without a
// profile: the engine's in-memory store).
func (b *Browser) permPrefs(t *tab) *profile.PrefStore {
	if b.prof == nil {
		return nil
	}
	return b.tabProfile(t).PermissionPrefs() // a container tab's own decisions
}

// originForPerm is the serialized http(s) origin of a URL ("" if none).
func originForPerm(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + strings.ToLower(u.Host)
}
