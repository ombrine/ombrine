package ui

import (
	"image"
	"math"
	"time"

	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Screen picker for getDisplayMedia (PERM-UI, design b' "Permission
// model" 5): a browser-drawn modal over the tab's content listing "This
// tab" first, then the screens and windows the OS offers (with
// thumbnails, fetched off the UI goroutine), and the OS picker when the
// platform has one (Wayland portal, macOS). Nothing is preselected: Share
// stays disabled until the user picks a source with the mouse or the
// arrow keys, and Enter never shares (only a click on Share, or Space on
// a focused Share button). Cancel refuses; Escape dismisses. Input is
// ignored for permInputDelay after the picker appears or changes layout.
// While it is shown the page takes no mouse or key input.

const (
	pickTileW = 176.0
	pickTileH = 132.0
	pickThumb = 160 // thumbnail box (px), 160x100
)

type screenPicker struct {
	tab     *tab
	pp      *permPending
	rect    geom.Rect
	shown   time.Time
	sel     int  // selected choice, -1 none
	audio   bool // share audio checkbox
	focus   string
	hover   string
	press   string
	scroll  int // first visible row
	choices []pickChoice
}

type pickChoice struct {
	token, kind, title string
	thumb              *image.RGBA
}

func (pk *screenPicker) early() bool { return time.Since(pk.shown) < permInputDelay }

// openPicker shows the picker for pp (permSync).
func (b *Browser) openPicker(t *tab, pp *permPending) {
	pk := &screenPicker{tab: t, pp: pp, sel: -1, focus: "cancel"}
	var thumbs []func(image.Point) *image.RGBA
	for _, d := range pp.req.Displays {
		title := safeLabel(d.Title, 120)
		switch d.Kind {
		case "browser":
			title = i18n.T("screenpicker.this_tab", "This tab: {title}", "title", title)
		case "monitor", "window":
		default:
			continue
		}
		pk.choices = append(pk.choices, pickChoice{token: d.Token, kind: d.Kind, title: title})
		thumbs = append(thumbs, d.Thumbnail)
		if len(pk.choices) >= 64 {
			break
		}
	}
	if pp.req.SystemPicker {
		pk.choices = append(pk.choices, pickChoice{token: engine.SystemPickerToken, kind: "system", title: i18n.T("screenpicker.system_picker", "Use the system picker…")})
	}
	if b.fullscreen {
		b.escapeFullscreen()
	}
	b.closeMenus()
	b.closePopup()
	b.perm.picker = pk
	b.pickerLayout(pk)
	b.fxDirty()
	// thumbnails: off the UI goroutine (OS capture may block)
	for i, fn := range thumbs {
		if fn == nil {
			continue
		}
		go func() {
			var img *image.RGBA
			func() {
				defer func() { _ = recover() }()
				img = fn(image.Pt(pickThumb, 100))
			}()
			if img == nil || img.Bounds().Dx() > 4*pickThumb || img.Bounds().Dy() > 400 {
				return
			}
			b.post(func() {
				if b.perm.picker == pk && i < len(pk.choices) {
					pk.choices[i].thumb = img
					b.fxDirty()
				}
			})
		}()
	}
}

// pickerLayout centres the picker over the page area.
func (b *Browser) pickerLayout(pk *screenPicker) {
	top := b.chromeUIH()
	if !b.chromeShown() {
		top = 0
	}
	w := math.Min(3*pickTileW+3*12+20, b.uiW()-24)
	h := math.Min(64+2*(pickTileH+12)+6+20+32+56, b.uiH()-top-24) // two rows of tiles, hint, audio, buttons
	w, h = math.Max(w, 220), math.Max(h, 200)
	x := (b.uiW() - w) / 2
	y := top + math.Max(12, (b.uiH()-top-h)/3)
	if r := geom.RectXYWH(x, y, w, h); r != pk.rect {
		pk.rect = r
		pk.shown = time.Now()
	}
}

func (pk *screenPicker) cols() int {
	return max(1, int((pk.rect.W()-20)/(pickTileW+12)))
}

func (pk *screenPicker) gridTop() float64 { return pk.rect.Min.Y + 64 }

func (pk *screenPicker) visibleRows() int {
	avail := pk.footerTop() - pk.gridTop() - 6
	return max(1, int(avail/(pickTileH+12)))
}

func (pk *screenPicker) footerTop() float64 {
	y := pk.rect.Max.Y - 56
	if pk.pp.req.DisplayAudio {
		y -= 32
	}
	return y
}

// tileRect returns the rectangle of choice i (ok false when scrolled out).
func (pk *screenPicker) tileRect(i int) (geom.Rect, bool) {
	c := pk.cols()
	row := i/c - pk.scroll
	if row < 0 || row >= pk.visibleRows() {
		return geom.Rect{}, false
	}
	x := pk.rect.Min.X + 16 + float64(i%c)*(pickTileW+12)
	y := pk.gridTop() + float64(row)*(pickTileH+12)
	return geom.RectXYWH(x, y, pickTileW, pickTileH), true
}

// audioShown reports whether the audio checkbox is offered: only for a
// tab (the engine captures a tab's own audio). Screens and windows have
// no system audio capture on any OS yet (no Pulse monitor, WASAPI
// loopback or ScreenCaptureKit audio), so they get no checkbox rather
// than one that does nothing; Chromium also has none on Linux.
func (pk *screenPicker) audioShown() bool {
	return pk.pp.req.DisplayAudio && pk.sel >= 0 && pk.sel < len(pk.choices) && pk.choices[pk.sel].kind == "browser"
}

func (pk *screenPicker) audioRect() geom.Rect {
	return geom.RectXYWH(pk.rect.Min.X+16, pk.footerTop()+4, pk.rect.W()-32, 24)
}

func (pk *screenPicker) buttons() (cancel, share geom.Rect) {
	y := pk.rect.Max.Y - 46
	share = geom.RectXYWH(pk.rect.Max.X-16-96, y, 96, 30)
	cancel = geom.RectXYWH(share.Min.X-10-96, y, 96, 30)
	return
}

func (pk *screenPicker) hit(pt geom.Point) string {
	cr, sr := pk.buttons()
	switch {
	case cr.Contains(pt):
		return "cancel"
	case sr.Contains(pt):
		return "share"
	case pk.audioShown() && pk.audioRect().Contains(pt):
		return "audio"
	}
	for i := range pk.choices {
		if r, ok := pk.tileRect(i); ok && r.Contains(pt) {
			return "tile" + itoa(i)
		}
	}
	return ""
}

// pickerFinish answers the picker's request.
func (b *Browser) pickerFinish(pk *screenPicker, d engine.PermissionDecision) {
	pk.pp.finish(d)
	if b.perm.picker == pk {
		b.perm.picker = nil
	}
	b.dirtyCh, b.dirtyPg = true, true
	b.fxDirty()
	b.permSync()
}

func (b *Browser) pickerActivate(pk *screenPicker, c string) {
	switch {
	case c == "cancel":
		b.pickerFinish(pk, engine.PermissionDecision{})
	case c == "share":
		if pk.sel < 0 || pk.sel >= len(pk.choices) {
			return
		}
		b.pickerFinish(pk, engine.PermissionDecision{Allow: true, DisplaySource: pk.choices[pk.sel].token,
			ShareAudio: pk.audio && pk.audioShown()})
	case c == "audio":
		pk.audio = !pk.audio
		b.fxDirty()
	case len(c) > 4 && c[:4] == "tile":
		i := 0
		for _, ch := range c[4:] {
			i = i*10 + int(ch-'0')
		}
		if i >= 0 && i < len(pk.choices) {
			pk.sel = i
			b.fxDirty()
		}
	}
}

// pickerKey: the picker is modal for its tab, so every key is consumed
// (browser shortcuts excepted).
func (b *Browser) pickerKey(pk *screenPicker, e platform.KeyEvent) bool {
	if accelMods(e.Mods) {
		return false
	}
	if !e.Down || e.Repeat || pk.early() {
		return true
	}
	ctl := []string{"cancel", "share"}
	if pk.audioShown() {
		ctl = []string{"audio", "cancel", "share"}
	}
	switch e.Key {
	case "Escape":
		b.pickerFinish(pk, engine.PermissionDecision{Dismissed: true})
	case "Tab":
		i := indexOf(ctl, pk.focus)
		d := 1
		if e.Mods.Shift() {
			d = -1
		}
		pk.focus = ctl[(i+d+len(ctl))%len(ctl)]
		b.fxDirty()
	case "ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp":
		if len(pk.choices) == 0 {
			return true
		}
		d := map[string]int{"ArrowRight": 1, "ArrowLeft": -1, "ArrowDown": pk.cols(), "ArrowUp": -pk.cols()}[e.Key]
		n := pk.sel + d
		if pk.sel < 0 {
			n = 0
		}
		pk.sel = max(0, min(n, len(pk.choices)-1))
		row := pk.sel / pk.cols()
		if row < pk.scroll {
			pk.scroll = row
		} else if row >= pk.scroll+pk.visibleRows() {
			pk.scroll = row - pk.visibleRows() + 1
		}
		b.fxDirty()
	case " ":
		b.pickerActivate(pk, pk.focus) // Enter does nothing: sharing needs a deliberate press
	}
	return true
}

// pickerMouse: modal for the page area; clicks on the chrome still work.
func (b *Browser) pickerMouse(pk *screenPicker, e platform.MouseEvent) bool {
	pt := b.devPt(e.X, e.Y)
	inside := pk.rect.Contains(pt)
	h := ""
	if inside {
		h = pk.hit(pt)
	}
	if h != pk.hover {
		pk.hover = h
		b.fxDirty()
	}
	inPage := e.Y >= b.ch
	switch e.Kind {
	case platform.MouseDown:
		if !inside || pk.early() {
			pk.press = ""
			return inPage || inside
		}
		pk.press = h
		if h == "cancel" || h == "share" || h == "audio" {
			pk.focus = h
		}
		return true
	case platform.MouseUp:
		pressed := pk.press
		pk.press = ""
		if pressed != "" && pressed == h && e.Button == platform.ButtonLeft && !pk.early() {
			b.pickerActivate(pk, h)
		}
		return inPage || inside
	}
	return inPage || inside
}

func (b *Browser) paintPicker(p *painter, pk *screenPicker) {
	r := pk.rect
	paintPanel(p, r)
	x := r.Min.X + 16
	// the origin is shortened to the room the rest of the line leaves
	rest := p.measure(i18n.T("screenpicker.choose", "Choose what to share with {origin}", "origin", ""))
	p.text(i18n.T("screenpicker.choose", "Choose what to share with {origin}",
		"origin", permOriginLine(p, pk.pp.req.TopOrigin, r.W()-32-rest, "")), x, r.Min.Y+30, r.W()-32, colText)
	p.text(i18n.T("screenpicker.site_sees", "The site will be able to see the contents of what you share."), x, r.Min.Y+50, r.W()-32, colTextDim)
	for i, c := range pk.choices {
		tr, ok := pk.tileRect(i)
		if !ok {
			continue
		}
		if i == pk.sel {
			p.round(tr, 6, colSelRow)
			p.strokeRound(tr.Inset(1, 1, 1, 1), 6, 2, colFocus)
		} else if pk.hover == "tile"+itoa(i) {
			p.round(tr, 6, colHover)
		}
		box := geom.RectXYWH(tr.Min.X+8, tr.Min.Y+6, pickThumb, 100)
		p.rect(box, colPreviewBg)
		if c.thumb != nil {
			ib := c.thumb.Bounds()
			sc := math.Min(box.W()/float64(ib.Dx()), box.H()/float64(ib.Dy()))
			dw, dh := float64(ib.Dx())*sc, float64(ib.Dy())*sc
			p.c.DrawImage(c.thumb, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
				geom.RectXYWH(box.Min.X+(box.W()-dw)/2, box.Min.Y+(box.H()-dh)/2, dw, dh), true)
		} else {
			cx, cy := box.Min.X+box.W()/2, box.Min.Y+box.H()/2
			switch c.kind {
			case "browser":
				b.paintIcon(p, nil, glyphTab, cx-8, cy-8)
			default:
				paintScreenGlyph(p, cx, cy, colTextDim)
			}
		}
		p.text(c.title, tr.Min.X+8, tr.Max.Y-10, tr.W()-16, colText)
	}
	if n := len(pk.choices); n > pk.cols()*pk.visibleRows() {
		p.text(i18n.T("screenpicker.arrows_more", "Use the arrow keys for more"), x, pk.footerTop()-2, r.W()-32, colTextDim)
	}
	if pk.audioShown() {
		ar := pk.audioRect()
		bx := geom.RectXYWH(ar.Min.X, ar.Min.Y+4, 16, 16)
		p.round(bx, 3, colField)
		p.strokeRound(bx.Inset(0.5, 0.5, 0.5, 0.5), 3, 1, colBorder)
		if pk.audio {
			p.line(bx.Min.X+3.5, bx.Min.Y+8, bx.Min.X+7, bx.Min.Y+11.5, 1.8, colFocus)
			p.line(bx.Min.X+7, bx.Min.Y+11.5, bx.Min.X+12.5, bx.Min.Y+4.5, 1.8, colFocus)
		}
		if pk.focus == "audio" {
			p.strokeRound(bx.Inset(-2, -2, -2, -2), 4, 2, colFocusRing)
		}
		p.text(i18n.T("screenpicker.share_audio", "Share tab audio"), bx.Max.X+8, p.baseline(ar.Min.Y, ar.H()), ar.W()-30, colText)
	}
	cr, sr := pk.buttons()
	p.round(cr, 15, colField)
	p.strokeRound(cr.Inset(0.5, 0.5, 0.5, 0.5), 15, 1, colBorder)
	if pk.hover == "cancel" {
		p.round(cr, 15, colHover)
	}
	if pk.focus == "cancel" {
		p.strokeRound(cr.Inset(-2, -2, -2, -2), 17, 2, colFocusRing)
	}
	cancelL := i18n.T("common.cancel", "Cancel")
	cw := p.measure(cancelL)
	p.text(cancelL, cr.Min.X+(cr.W()-cw)/2, p.baseline(cr.Min.Y, cr.H()), 0, colFocus)
	enabled := pk.sel >= 0
	bg, fg := colFocus, colOnAccent
	if !enabled {
		bg, fg = colToggleDisabled, colTextDim
	}
	p.round(sr, 15, bg)
	if enabled && pk.hover == "share" {
		p.round(sr, 15, colHover)
	}
	if pk.focus == "share" {
		p.strokeRound(sr.Inset(-2, -2, -2, -2), 17, 2, colFocusRing)
	}
	shareL := i18n.T("screenpicker.share", "Share")
	sw := p.measure(shareL)
	p.text(shareL, sr.Min.X+(sr.W()-sw)/2, p.baseline(sr.Min.Y, sr.H()), 0, fg)
}
