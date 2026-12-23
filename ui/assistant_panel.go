package ui

import (
	"image"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/assistant"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/platform"
)

// The AI assistant side panel: browser chrome at the right of the page
// area (pages cannot read, cover or drive it: it is drawn by the UI into
// the window buffer outside the page's frame, and only trusted input
// events reach it). Toggled by the toolbar button and Ctrl+Shift+Y
// (⌘⇧Y). It shows the chat (model output rendered as a small Markdown
// subset: never HTML), each tool call inline, the model picker, Stop,
// New chat and "Ask about this page", and asks for confirmations.

const (
	assistDefaultW = 380.0
	assistMinW     = 280.0
	assistHeadH    = 40.0
	assistInputH   = 40.0
	assistChipH    = 26.0
	assistNoteH    = 18.0
	assistPad      = 12.0
	assistMaxItems = 400
	assistMaxInput = 8000
)

// assistConfirmGuard: Allow is ignored right after a confirmation appears
// (a click meant for something else). A variable for tests.
var assistConfirmGuard = 500 * time.Millisecond

type chatKind int

const (
	chatUser chatKind = iota
	chatAssistant
	chatTool
	chatNotice
	chatError
)

type chatItem struct {
	kind    chatKind
	text    string
	title   string
	detail  string
	summary string
	callID  string
	isErr   bool
	running bool
	done    bool // assistant text: the model call finished
	ver     int
}

type assistConfirm struct {
	act   assistant.Action
	ch    chan bool
	shown time.Time
	done  bool
}

// assistWin is a window's panel state (Browser.as). Fields are owned by
// the UI goroutine except those under mu, which the run goroutine writes.
type assistWin struct {
	x      *assistApp
	open   bool
	focus  bool
	field  textField
	scroll float64 // content offset from the top (chrome px)
	stick  bool    // follow new output
	hover  string
	press  string
	picker bool
	dirty  bool

	blinkPhase  int       // caret phase painted last (-1: no caret)
	settingsBtn geom.Rect // "Open settings" as painted (panel coordinates)

	choice  modelChoice
	confirm *assistConfirm

	mu      sync.Mutex
	chat    []*chatItem
	ver     int
	running bool
	usage   assistant.Usage
	conv    *assistant.Conversation
	session string
	cancel  func()
	runID   int

	painted  int    // ver painted last
	theme    *Theme // chrome theme of the painted image
	img      *image.RGBA
	lay      map[*chatItem]*itemLayout
	layW     float64
	links    []linkRect
	bold     text.Face
	mono     text.Face
	contentH float64
}

type linkRect struct {
	r   geom.Rect // content coordinates
	url string
}

// ---------------------------------------------------------------------------
// Geometry (chrome px)

// assistW is the panel width (0 when closed or fullscreen).
func (b *Browser) assistW() float64 {
	if !b.as.open || b.fullscreen {
		return 0
	}
	w := assistDefaultW
	if uw := b.uiW(); w > uw*0.45 {
		w = math.Max(assistMinW, uw*0.45)
		if w > uw-200 {
			w = math.Max(0, uw-200)
		}
	}
	return math.Round(w)
}

// assistDevW is the panel width in device px (the page area shrinks by it).
func (b *Browser) assistDevW() int {
	w := b.assistW()
	if w <= 0 {
		return 0
	}
	return int(math.Round(w * b.scale))
}

// assistRect is the panel in window chrome px.
func (b *Browser) assistRect() geom.Rect {
	top := float64(b.ch) / b.scale
	return geom.Rect{Min: geom.Pt(float64(b.w-b.assistDevW())/b.scale, top), Max: geom.Pt(b.uiW(), b.uiH())}
}

// panel-local layout
type assistLayout struct {
	w, h                  float64
	head                  geom.Rect
	model, newChat, close geom.Rect
	content               geom.Rect
	confirm               geom.Rect
	allow, deny           geom.Rect
	note                  geom.Rect
	chip                  geom.Rect
	input, send           geom.Rect
	settings              geom.Rect // "Open settings" (not configured)
}

func (b *Browser) assistLayout(p *painter) assistLayout {
	r := b.assistRect()
	l := assistLayout{w: r.W(), h: r.H()}
	l.head = geom.RectXYWH(0, 0, l.w, assistHeadH)
	l.close = geom.RectXYWH(l.w-36, 5, 30, 30)
	l.newChat = geom.RectXYWH(l.w-68, 5, 30, 30)
	l.model = geom.RectXYWH(assistPad+86, 7, math.Max(40, l.w-68-assistPad-90), 26)
	bottom := l.h - assistPad
	l.input = geom.RectXYWH(assistPad, bottom-assistInputH, l.w-2*assistPad, assistInputH)
	l.send = geom.RectXYWH(l.input.Max.X-34, l.input.Min.Y+5, 30, 30)
	l.chip = geom.RectXYWH(assistPad, l.input.Min.Y-6-assistChipH, 0, assistChipH)
	l.chip.Max.X = l.chip.Min.X + p.measure("Ask about this page") + 30
	l.note = geom.RectXYWH(assistPad, l.chip.Min.Y-4-assistNoteH, l.w-2*assistPad, assistNoteH)
	cb := l.note.Min.Y - 6
	if c := b.as.confirm; c != nil {
		h := b.confirmHeight(p, l.w-2*assistPad-24)
		l.confirm = geom.RectXYWH(assistPad, cb-h, l.w-2*assistPad, h)
		l.allow = geom.RectXYWH(l.confirm.Max.X-12-90, l.confirm.Max.Y-12-30, 90, 30)
		l.deny = geom.RectXYWH(l.allow.Min.X-8-90, l.allow.Min.Y, 90, 30)
		cb = l.confirm.Min.Y - 6
	}
	l.content = geom.Rect{Min: geom.Pt(0, assistHeadH), Max: geom.Pt(l.w, math.Max(assistHeadH, cb))}
	l.settings = geom.RectXYWH(assistPad, assistHeadH+120, 140, 32)
	return l
}

// local converts a window event position (device px) to panel chrome px.
func (b *Browser) assistLocal(x, y int) (geom.Point, bool) {
	r := b.assistRect()
	pt := geom.Pt(float64(x)/b.scale, float64(y)/b.scale)
	if !b.as.open || r.W() <= 0 || !r.Contains(pt) {
		return geom.Point{}, false
	}
	return geom.Pt(pt.X-r.Min.X, pt.Y-r.Min.Y), true
}

// ---------------------------------------------------------------------------
// Toolbar button

// assistButtonW is the toolbar space the button takes (addressRect).
func (b *Browser) assistButtonW() float64 { return btnW + 2 }

// assistButtonRect is left of the downloads button (or the menu button).
func (b *Browser) assistButtonRect() geom.Rect {
	r := b.menuButtonRect()
	if b.downloadsButtonShown() {
		r = b.downloadsButtonRect()
	}
	return geom.RectXYWH(r.Min.X-btnW-2, r.Min.Y, btnW, r.H())
}

func (b *Browser) paintAssistButton(p *painter) {
	r := b.assistButtonRect()
	if b.hoverBtn == "assistant" || b.as.open {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	col := colIcon
	if b.as.open {
		col = colFocus
	}
	// a sparkle: four-pointed star
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	var path gfx.Path
	s, k := 8.0, 2.0
	path.MoveTo(cx, cy-s)
	path.LineTo(cx+k, cy-k)
	path.LineTo(cx+s, cy)
	path.LineTo(cx+k, cy+k)
	path.LineTo(cx, cy+s)
	path.LineTo(cx-k, cy+k)
	path.LineTo(cx-s, cy)
	path.LineTo(cx-k, cy-k)
	path.Close()
	p.c.Fill(&path, gfx.NonZero, col)
	var small gfx.Path
	small.Arc(cx+7, cy-7, 1.8, 0, 2*math.Pi, false)
	small.Close()
	p.c.Fill(&small, gfx.NonZero, col)
}

// ---------------------------------------------------------------------------
// Opening and closing

func (b *Browser) assistApp() *assistApp {
	if b.as.x == nil && b.app != nil {
		prof := b.app.prof
		if prof == nil {
			prof = b.prof
		}
		b.as.x = assistAppFor(b.app, prof)
	}
	return b.as.x
}

// toggleAssistant opens (and focuses) or closes the panel.
func (b *Browser) toggleAssistant() {
	if b.as.open && b.as.focus {
		b.setAssistOpen(false)
		return
	}
	b.setAssistOpen(true)
	b.as.focus = true
	if b.addrFocus {
		b.blurAddress()
	}
}

func (b *Browser) setAssistOpen(open bool) {
	if b.as.open == open {
		return
	}
	b.as.open = open
	if !open {
		b.as.focus = false
		b.as.picker = false
	} else {
		if x := b.assistApp(); x != nil {
			x.openKeys()
		}
		b.as.stick = true
		b.as.field.max = assistMaxInput
	}
	b.as.dirty = true
	b.resizePage()
}

// assistEnabled reports whether the assistant can run in this window and
// why not.
func (b *Browser) assistEnabled() (bool, string) {
	x := b.assistApp()
	if x == nil {
		return false, "The assistant is not available in this window."
	}
	s := x.settings()
	if (b.privateWindow() || b.cfg.Private) && !s.PrivateWindows {
		return false, "The AI assistant is off in private windows. You can allow it in Settings, section AI assistant."
	}
	if !x.configured(s) {
		if x.keyStore(0) == nil && len(s.Providers) > 0 {
			return false, "Loading the assistant's saved keys…"
		}
		return false, "The AI assistant is off until you set up a model provider (Anthropic, OpenAI, Google Gemini, Mistral, xAI, OpenRouter, OpenCode or a server on this computer) in Settings. Nothing is sent anywhere before that."
	}
	return true, ""
}

// currentChoice is the model the next message uses.
func (b *Browser) currentChoice() (modelChoice, bool) {
	x := b.assistApp()
	if x == nil {
		return modelChoice{}, false
	}
	s := x.settings()
	if c := b.as.choice; c.provider != "" {
		if _, ok := s.Provider(c.provider); ok {
			return c, true
		}
	}
	return x.defaultChoice(s)
}

// ---------------------------------------------------------------------------
// Input

// assistMouse handles pointer events over the panel (true if consumed).
func (b *Browser) assistMouse(e platform.MouseEvent) bool {
	if !b.as.open {
		return false
	}
	if b.pressBtn == "page" && e.Kind != platform.MouseDown {
		return false // a button held over the page keeps going to the page
	}
	pt, in := b.assistLocal(e.X, e.Y)
	if e.Kind == platform.MouseLeave {
		in = false
	}
	if !in {
		if e.Kind == platform.MouseDown && b.as.focus {
			b.as.focus = false
			b.as.dirty = true
		}
		if b.as.hover != "" {
			b.as.hover = ""
			b.as.dirty = true
		}
		if e.Kind == platform.MouseDown && b.as.picker {
			b.as.picker = false
			b.as.dirty = true
		}
		return false
	}
	if t := b.cur(); b.inPage && t != nil {
		t.page.SendInput(platform.MouseEvent{X: e.X, Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
	}
	b.inPage = false
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	p := b.painter(nil)
	l := b.assistLayout(p)
	hit := b.assistHit(l, pt)
	cur := platform.CursorDefault
	if hit == "input" {
		cur = platform.CursorText
	} else if strings.HasPrefix(hit, "link:") {
		cur = platform.CursorPointer
	}
	if cur != b.cursor {
		b.cursor = cur
		b.win.SetCursor(cur)
	}
	if hit != b.as.hover {
		b.as.hover = hit
		b.as.dirty = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button != platform.ButtonLeft {
			return true
		}
		b.as.press = hit
		if b.addrFocus {
			b.blurAddress()
		}
		if hit == "input" {
			b.as.focus = true
			f := &b.as.field
			f.caret = f.indexAt(p, l.input.Min.X+10, pt.X)
			if !e.Mods.Shift() {
				f.anchor = f.caret
			}
			f.blink = time.Now()
		} else {
			b.as.focus = true // a click in the panel keeps the keyboard in it
		}
		b.as.dirty = true
	case platform.MouseMove:
		if b.as.press == "input" && e.Buttons&platform.ButtonsLeft != 0 {
			b.as.field.caret = b.as.field.indexAt(p, l.input.Min.X+10, pt.X)
			b.as.dirty = true
		}
	case platform.MouseUp:
		pressed := b.as.press
		b.as.press = ""
		if e.Button != platform.ButtonLeft || pressed != hit {
			return true
		}
		b.assistClick(l, hit, pt)
	}
	return true
}

// assistHit names the control at pt (panel coordinates).
func (b *Browser) assistHit(l assistLayout, pt geom.Point) string {
	if b.as.picker {
		if i := b.modelPickerIndex(l, pt); i >= 0 {
			return "pick:" + strconv.Itoa(i)
		}
		if b.modelPickerRect(l).Contains(pt) {
			return "picker"
		}
	}
	switch {
	case l.close.Contains(pt):
		return "close"
	case l.newChat.Contains(pt):
		return "new"
	case l.model.Contains(pt):
		return "model"
	case b.as.confirm != nil && l.allow.Contains(pt):
		return "allow"
	case b.as.confirm != nil && l.deny.Contains(pt):
		return "deny"
	case l.send.Contains(pt):
		return "send"
	case l.input.Contains(pt):
		return "input"
	case l.chip.Contains(pt):
		return "chip"
	}
	if ok, _ := b.assistEnabled(); !ok && b.as.settingsBtn.Contains(pt) {
		return "settings"
	}
	if l.content.Contains(pt) {
		cp := geom.Pt(pt.X, pt.Y-l.content.Min.Y+b.as.scroll)
		for i, lk := range b.as.links {
			if lk.r.Contains(cp) {
				return "link:" + strconv.Itoa(i)
			}
		}
	}
	return ""
}

func (b *Browser) assistClick(l assistLayout, hit string, pt geom.Point) {
	switch {
	case hit == "close":
		b.setAssistOpen(false)
	case hit == "new":
		b.assistNewChat()
	case hit == "model":
		b.as.picker = !b.as.picker
	case strings.HasPrefix(hit, "pick:"):
		i, _ := strconv.Atoi(hit[5:])
		if x := b.assistApp(); x != nil {
			cs := x.modelChoices(x.settings())
			if i >= 0 && i < len(cs) {
				b.as.choice = cs[i]
			}
		}
		b.as.picker = false
	case hit == "allow" || hit == "deny":
		b.answerConfirm(hit == "allow")
	case hit == "send":
		b.as.mu.Lock()
		running := b.as.running
		b.as.mu.Unlock()
		if running {
			b.assistStop()
		} else {
			b.assistSubmit(false)
		}
	case hit == "chip":
		b.assistSubmit(true)
	case hit == "settings":
		b.openSettings("about:settings#assistant")
	case strings.HasPrefix(hit, "link:"):
		i, _ := strconv.Atoi(hit[5:])
		if i >= 0 && i < len(b.as.links) {
			u := b.as.links[i].url
			if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
				t := b.newTab("")
				if t != nil {
					b.setAddrOptimistic(t, displayURL(u))
					b.userAction(t).Navigate(u)
				}
			}
		}
	}
	b.as.dirty = true
}

// assistWheel scrolls the chat (true if the wheel is over the panel).
func (b *Browser) assistWheel(e platform.WheelEvent) bool {
	pt, in := b.assistLocal(e.X, e.Y)
	if !in {
		return false
	}
	_ = pt
	dy := e.DY / b.scale
	switch e.DeltaMode {
	case platform.DeltaLine:
		dy = e.DY * 40
	case platform.DeltaPage:
		dy = math.Copysign(300, e.DY)
	}
	if math.IsNaN(dy) || math.IsInf(dy, 0) {
		return true
	}
	b.as.scroll += math.Max(-5000, math.Min(5000, dy))
	b.as.stick = false
	b.as.dirty = true
	return true
}

// assistKey handles keys while the panel has focus (true if consumed).
func (b *Browser) assistKey(e platform.KeyEvent) bool {
	if !b.as.open {
		return false
	}
	if b.as.confirm != nil && e.Down && e.Key == "Escape" {
		b.answerConfirm(false)
		return true
	}
	if b.addrFocus {
		b.as.focus = false
	}
	if !b.as.focus {
		return false
	}
	if !e.Down {
		return true
	}
	ctrl := accelMods(e.Mods)
	switch {
	case e.Key == "Escape":
		if b.as.picker {
			b.as.picker = false
		} else {
			b.as.focus = false
		}
		b.as.dirty = true
		return true
	case e.Key == "Enter" && !e.Mods.Shift():
		b.assistSubmit(false)
		return true
	case e.Key == "PageUp" || e.Key == "PageDown":
		d := 300.0
		if e.Key == "PageUp" {
			d = -d
		}
		b.as.scroll += d
		b.as.stick = false
		b.as.dirty = true
		return true
	}
	if used, _ := b.as.field.key(e, b.clip); used {
		b.as.field.blink = time.Now()
		b.as.dirty = true
		return true
	}
	if ctrl || e.Mods.Alt() || strings.HasPrefix(e.Key, "F") && len(e.Key) > 1 {
		return b.shortcut(e) || true // browser shortcuts still work; nothing reaches the page
	}
	return true
}

// assistTick repaints while output streams or the caret blinks.
func (b *Browser) assistTick() {
	if !b.as.open {
		return
	}
	b.as.mu.Lock()
	changed := b.as.ver != b.as.painted
	running := b.as.running
	b.as.mu.Unlock()
	// the caret blinks every 530 ms: repaint on phase changes only
	phase := -1
	if b.as.focus {
		phase = int((time.Since(b.as.field.blink) / (530 * time.Millisecond)) % 2)
	}
	if changed || running || phase != b.as.blinkPhase {
		b.as.blinkPhase = phase
		b.as.dirty = true
	}
}

// ---------------------------------------------------------------------------
// Chat state

func (b *Browser) assistNewChat() {
	b.assistStop()
	b.as.mu.Lock()
	b.as.chat = nil
	b.as.conv = nil
	b.as.session = ""
	b.as.usage = assistant.Usage{}
	b.as.ver++
	b.as.mu.Unlock()
	b.as.scroll, b.as.stick = 0, true
	b.as.lay = nil
	b.as.dirty = true
}

// addItem appends a chat item (run goroutine or UI; mu not held).
func (as *assistWin) addItem(it *chatItem) {
	as.mu.Lock()
	as.addLocked(it)
	as.mu.Unlock()
}

func (as *assistWin) addLocked(it *chatItem) {
	if len(as.chat) >= assistMaxItems {
		as.chat = append(as.chat[:0], as.chat[len(as.chat)-assistMaxItems/2:]...)
	}
	as.ver++
	it.ver = as.ver
	as.chat = append(as.chat, it)
}

// ---------------------------------------------------------------------------
// Painting

// assistDev is the panel's window rectangle (device px).
func (b *Browser) assistDev() image.Rectangle {
	if !b.as.open || b.assistW() <= 0 {
		return image.Rectangle{}
	}
	return image.Rect(b.w-b.assistDevW(), b.ch, b.w, b.h)
}

// paintAssist repaints the panel when it changed and copies it to the
// window buffer (render, after the page); it returns the window rectangle
// drawn (overlays above it repaint where it overlaps them).
func (b *Browser) paintAssist() image.Rectangle {
	dev := b.assistDev()
	if dev.Empty() {
		return image.Rectangle{}
	}
	img := b.as.img
	if !b.as.dirty && b.as.theme == b.chromeTheme() && img != nil && img.Rect.Dx() == dev.Dx() && img.Rect.Dy() == dev.Dy() {
		return image.Rectangle{}
	}
	if img == nil || img.Rect.Dx() != dev.Dx() || img.Rect.Dy() != dev.Dy() {
		b.as.img = image.NewRGBA(image.Rect(0, 0, dev.Dx(), dev.Dy()))
	}
	if b.as.theme != b.chromeTheme() {
		b.as.lay = nil // laid-out lines hold theme colours
	}
	b.paintAssistPanel(b.as.img)
	b.as.dirty, b.as.theme = false, b.chromeTheme()
	blit(b.buf, b.as.img, dev.Min.X, dev.Min.Y)
	return dev
}

// blitAssistRect copies the painted panel over window rectangle r (the
// page painters call it so that the page never covers the panel).
func (b *Browser) blitAssistRect(r image.Rectangle) {
	dev := b.assistDev()
	img := b.as.img
	if dev.Empty() || img == nil || b.buf == nil || img.Rect.Dx() != dev.Dx() || img.Rect.Dy() != dev.Dy() || b.as.theme != b.chromeTheme() {
		if !dev.Empty() {
			b.as.dirty = true
		}
		return
	}
	r = r.Intersect(dev).Intersect(b.buf.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		so := img.PixOffset(r.Min.X-dev.Min.X, y-dev.Min.Y)
		do := b.buf.PixOffset(r.Min.X, y)
		copy(b.buf.Pix[do:do+4*r.Dx()], img.Pix[so:so+4*r.Dx()])
	}
}

// blitAssist is blitAssistRect over the whole page area.
func (b *Browser) blitAssist() { b.blitAssistRect(image.Rect(0, b.ch, b.w, b.h)) }

func (b *Browser) assistFaces() {
	if b.as.bold == nil && b.fonts != nil {
		b.as.bold = b.fonts.Match([]string{"sans-serif"}, 700, text.StyleNormal, 100)
		b.as.mono = b.fonts.Match([]string{"monospace"}, 400, text.StyleNormal, 100)
	}
	if b.as.bold == nil {
		b.as.bold = b.face
	}
	if b.as.mono == nil {
		b.as.mono = b.face
	}
}

func (b *Browser) paintAssistPanel(img *image.RGBA) {
	b.assistFaces()
	p := b.painter(img)
	l := b.assistLayout(p)
	p.rect(geom.RectXYWH(0, 0, l.w, l.h), colToolbar)
	p.rect(geom.RectXYWH(0, 0, 1, l.h), colBorder)
	// header
	bp := *p
	bp.face, bp.size = b.as.bold, 14
	bp.text("Assistant", assistPad, bp.baseline(0, assistHeadH), 80, colText)
	ok, why := b.assistEnabled()
	if c, have := b.currentChoice(); have && ok {
		mr := l.model
		if b.as.hover == "model" || b.as.picker {
			p.round(mr, 6, colHover)
		}
		ps := *p
		ps.size = 12
		ps.text(c.label, mr.Min.X+8, ps.baseline(mr.Min.Y, mr.H()), mr.W()-26, colTextDim)
		p.line(mr.Max.X-15, mr.Min.Y+11, mr.Max.X-11, mr.Min.Y+15, 1.4, colTextDim)
		p.line(mr.Max.X-11, mr.Min.Y+15, mr.Max.X-7, mr.Min.Y+11, 1.4, colTextDim)
	}
	for _, n := range []string{"new", "close"} {
		r := l.newChat
		if n == "close" {
			r = l.close
		}
		if b.as.hover == n {
			p.round(r.Inset(1, 1, 1, 1), 14, colHover)
		}
		cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
		if n == "new" {
			p.plus(cx, cy, 6, 1.6, colIcon)
		} else {
			p.cross(cx, cy, 5, 1.6, colIcon)
		}
	}
	p.rect(geom.RectXYWH(1, assistHeadH-1, l.w, 1), colBorder)

	// content
	p.c.Save()
	p.c.ClipRect(l.content)
	if !ok {
		b.paintAssistOff(p, l, why)
	} else {
		b.paintChat(p, l)
	}
	p.c.Restore()

	// confirmation
	if c := b.as.confirm; c != nil {
		b.paintConfirm(p, l, c)
	}
	// privacy note, chip, input
	ns := *p
	ns.size = 11
	if c, have := b.currentChoice(); have && ok {
		x := b.assistApp()
		s := x.settings()
		note := "Messages and the pages the assistant reads go to " + providerName(s, c.provider)
		if h := providerHost(s, c.provider); h != "" {
			note += " (" + h + ")"
		}
		ns.text(note, l.note.Min.X, ns.baseline(l.note.Min.Y, l.note.H()), l.note.W(), colTextDim)
	}
	if ok {
		cr := l.chip
		bg := colSurface
		if b.as.hover == "chip" {
			bg = colHover
		}
		p.round(cr, cr.H()/2, bg)
		p.strokeRound(cr.Inset(0.5, 0.5, 0.5, 0.5), cr.H()/2, 1, colBorder)
		cs := *p
		cs.size = 12
		cs.text("Ask about this page", cr.Min.X+15, cs.baseline(cr.Min.Y, cr.H()), cr.W()-20, colText)
	}
	ir := l.input
	p.round(ir, 8, colField)
	if b.as.focus {
		p.strokeRound(ir.Inset(1, 1, 1, 1), 7, 2, colFocus)
	} else {
		p.strokeRound(ir.Inset(0.5, 0.5, 0.5, 0.5), 8, 1, colBorder)
	}
	ph := "Ask anything, or tell the assistant what to do"
	if !ok {
		ph = "Set up a provider in Settings first"
	}
	b.as.field.paint(p, geom.Rect{Min: geom.Pt(ir.Min.X+10, ir.Min.Y+6), Max: geom.Pt(l.send.Min.X-4, ir.Max.Y-6)}, b.as.focus, ph)
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	sr := l.send
	if b.as.hover == "send" {
		p.round(sr, 15, colHover)
	}
	cx, cy := sr.Min.X+sr.W()/2, sr.Min.Y+sr.H()/2
	if running {
		p.round(geom.RectXYWH(cx-5, cy-5, 10, 10), 2, colIcon)
	} else {
		col := colIconOff
		if ok && strings.TrimSpace(b.as.field.text()) != "" {
			col = colFocus
		}
		p.arrow(cx, cy, 1, col)
	}
	if b.as.picker {
		b.paintModelPicker(p, l)
	}
}

func (b *Browser) paintAssistOff(p *painter, l assistLayout, why string) {
	y := l.content.Min.Y + 24
	for _, line := range b.wrapPlain(p, why, l.w-2*assistPad) {
		p.text(line, assistPad, y+13, 0, colTextDim)
		y += 19
	}
	b.as.settingsBtn = geom.Rect{}
	if strings.Contains(why, "Settings") {
		r := l.settings
		r.Min.Y, r.Max.Y = y+12, y+44
		b.as.settingsBtn = r
		bg := colFocus
		p.round(r, 6, bg)
		p.text("Open settings", r.Min.X+16, p.baseline(r.Min.Y, r.H()), r.W()-20, colOnAccent)
	}
}

// wrapPlain wraps s at width (plain text, the panel's face).
func (b *Browser) wrapPlain(p *painter, s string, width float64) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, w := range strings.Fields(para) {
			try := w
			if line != "" {
				try = line + " " + w
			}
			if p.measure(try) > width && line != "" {
				out = append(out, line)
				line = w
			} else {
				line = try
			}
		}
		out = append(out, line)
	}
	return out
}

func (b *Browser) confirmHeight(p *painter, width float64) float64 {
	c := b.as.confirm
	if c == nil {
		return 0
	}
	n := len(b.wrapPlain(p, c.act.Title, width))
	h := 12 + 18 + float64(n)*18 + 8 + 30 + 12
	if c.act.Detail != "" {
		h += 18
	}
	return h
}

func (b *Browser) paintConfirm(p *painter, l assistLayout, c *assistConfirm) {
	r := l.confirm
	p.round(r, 10, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 10, 1.5, colWarn)
	bp := *p
	bp.face = b.as.bold
	head := "Allow this action?"
	if c.act.Risk == assistant.RiskAlways {
		head = "Allow this " + c.act.Reason + "?"
		if c.act.Reason == "" {
			head = "Allow this consequential action?"
		}
	}
	y := r.Min.Y + 12
	bp.text(head, r.Min.X+12, y+13, r.W()-24, colText)
	y += 20
	for _, line := range b.wrapPlain(p, c.act.Title, r.W()-24) {
		p.text(line, r.Min.X+12, y+13, r.W()-24, colText)
		y += 18
	}
	if c.act.Detail != "" {
		ds := *p
		ds.size = 11
		ds.text(c.act.Detail, r.Min.X+12, y+12, r.W()-24, colTextDim)
	}
	for _, n := range []string{"deny", "allow"} {
		br := l.deny
		label, bg, fg := "Deny", colSurface, colText
		if n == "allow" {
			br, label, bg, fg = l.allow, "Allow", colFocus, colOnAccent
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

// picker geometry
func (b *Browser) modelPickerRect(l assistLayout) geom.Rect {
	n := 0
	if x := b.assistApp(); x != nil {
		n = len(x.modelChoices(x.settings()))
	}
	h := math.Min(float64(max(n, 1))*26+8, l.h-assistHeadH-60)
	r := geom.RectXYWH(l.model.Min.X, l.model.Max.Y+2, math.Max(l.model.W(), 220), h)
	if d := r.Max.X - (l.w - 4); d > 0 {
		r.Min.X -= d
		r.Max.X -= d
	}
	return r
}

func (b *Browser) modelPickerIndex(l assistLayout, pt geom.Point) int {
	r := b.modelPickerRect(l)
	if !r.Contains(pt) {
		return -1
	}
	i := int((pt.Y - r.Min.Y - 4) / 26)
	if x := b.assistApp(); x != nil && i >= 0 && i < len(x.modelChoices(x.settings())) && float64(i)*26+30 < r.H() {
		return i
	}
	return -1
}

func (b *Browser) paintModelPicker(p *painter, l assistLayout) {
	x := b.assistApp()
	if x == nil {
		return
	}
	cs := x.modelChoices(x.settings())
	r := b.modelPickerRect(l)
	p.round(r.Inset(-2, -2, -2, -2), 8, colShadow)
	p.round(r, 8, colPopup)
	p.c.Save()
	p.c.ClipRect(r)
	cur, _ := b.currentChoice()
	for i, c := range cs {
		row := geom.RectXYWH(r.Min.X+4, r.Min.Y+4+float64(i)*26, r.W()-8, 26)
		if row.Max.Y > r.Max.Y {
			break
		}
		if b.as.hover == "pick:"+strconv.Itoa(i) {
			p.round(row, 4, colPopHover)
		}
		col := colText
		if c == cur {
			col = colFocus
		}
		p.text(c.label, row.Min.X+8, p.baseline(row.Min.Y, row.H()), row.W()-16, col)
	}
	p.c.Restore()
}

// ---------------------------------------------------------------------------
// Chat layout and painting

// seg is a run of styled text on a line.
type seg struct {
	s      string
	x      float64
	face   text.Face
	size   float64
	col    gfx.Paint
	code   bool
	url    string
	strike bool
}

type layLine struct {
	segs   []seg
	h      float64
	indent float64
	bullet string
	quote  bool
	codeBg bool
	rule   bool
}

type itemLayout struct {
	ver   int
	lines []layLine
	h     float64
}

// itemLayoutFor lays out an item at width (cached per version).
func (b *Browser) itemLayoutFor(p *painter, it *chatItem, ver int, width float64) *itemLayout {
	if b.as.lay == nil || b.as.layW != width {
		b.as.lay = map[*chatItem]*itemLayout{}
		b.as.layW = width
	}
	if l := b.as.lay[it]; l != nil && l.ver == ver {
		return l
	}
	l := &itemLayout{ver: ver}
	switch it.kind {
	case chatUser:
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.text}}, width*0.82-20, b.face, 13, colText)
	case chatAssistant:
		l.lines = b.layoutMarkdown(p, it.text, width)
	case chatTool:
		col := colTextDim
		if it.isErr {
			col = colError
		}
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.title}}, width-24, b.face, 12, colText)
		sum := it.summary
		if it.running {
			sum = "running…"
		}
		if it.detail != "" {
			sum = strings.TrimSpace(sum + "  ·  " + it.detail)
		}
		if sum != "" {
			l.lines = append(l.lines, b.wrapSpans(p, []assistant.MDSpan{{Text: sum}}, width-24, b.face, 11, col)...)
		}
	case chatNotice:
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.text, Italic: true}}, width, b.face, 12, colTextDim)
	case chatError:
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.text}}, width, b.face, 12, colError)
	}
	for _, ln := range l.lines {
		l.h += ln.h
	}
	b.as.lay[it] = l
	return l
}

func (b *Browser) layoutMarkdown(p *painter, src string, width float64) []layLine {
	var out []layLine
	for i, blk := range assistant.ParseMarkdown(src) {
		if i > 0 {
			out = append(out, layLine{h: 6})
		}
		switch blk.Kind {
		case assistant.MDHeading:
			size := 16.0 - float64(blk.Level)
			out = append(out, b.wrapSpans(p, boldSpans(blk.Spans), width, b.as.bold, size, colText)...)
		case assistant.MDBullet, assistant.MDNumbered:
			ind := 16 + float64(blk.Level)*14
			mark := "•"
			if blk.Kind == assistant.MDNumbered {
				mark = strconv.Itoa(blk.Number) + "."
			}
			ls := b.wrapSpans(p, blk.Spans, width-ind, b.face, 13, colText)
			for j := range ls {
				ls[j].indent = ind
				if j == 0 {
					ls[j].bullet = mark
				}
			}
			out = append(out, ls...)
		case assistant.MDQuote:
			ls := b.wrapSpans(p, blk.Spans, width-14, b.face, 13, colTextDim)
			for j := range ls {
				ls[j].indent, ls[j].quote = 14, true
			}
			out = append(out, ls...)
		case assistant.MDCode:
			for _, cl := range strings.Split(strings.TrimRight(blk.Code, "\n"), "\n") {
				ls := b.wrapRunes(p, cl, width-16, b.as.mono, 12)
				for j := range ls {
					ls[j].indent, ls[j].codeBg = 8, true
				}
				out = append(out, ls...)
			}
		case assistant.MDRule:
			out = append(out, layLine{h: 12, rule: true})
		default:
			out = append(out, b.wrapSpans(p, blk.Spans, width, b.face, 13, colText)...)
		}
	}
	return out
}

func boldSpans(ss []assistant.MDSpan) []assistant.MDSpan {
	out := make([]assistant.MDSpan, len(ss))
	for i, s := range ss {
		s.Bold = true
		out[i] = s
	}
	return out
}

// wrapSpans breaks styled spans into lines at width.
func (b *Browser) wrapSpans(p *painter, spans []assistant.MDSpan, width float64, face text.Face, size float64, col gfx.Paint) []layLine {
	width = math.Max(width, 40)
	lh := math.Round(size * 1.45)
	var out []layLine
	cur := layLine{h: lh}
	x := 0.0
	words := 0
	flush := func() {
		out = append(out, cur)
		cur = layLine{h: lh}
		x = 0
	}
	for _, sp := range spans {
		f, c := face, col
		if sp.Bold {
			f = b.as.bold
		}
		if sp.Code {
			f = b.as.mono
		}
		if sp.URL != "" {
			c = colLink
		}
		sz := size
		if sp.Code {
			sz = size - 1
		}
		// split keeping spaces attached to the preceding word
		t := sp.Text
		for len(t) > 0 {
			words++
			if words > 20000 {
				break
			}
			i := strings.IndexByte(t, ' ')
			var w string
			if i < 0 {
				w, t = t, ""
			} else {
				w, t = t[:i+1], t[i+1:]
			}
			ww := text.Measure(f, sz, strings.TrimRight(w, " "), text.ShapeOptions{})
			if x > 0 && x+ww > width {
				flush()
				w = strings.TrimLeft(w, " ")
			}
			if ww > width { // a long word: hard break
				for _, piece := range b.breakWord(f, sz, w, width) {
					if x > 0 {
						flush()
					}
					cur.segs = append(cur.segs, seg{s: piece, x: x, face: f, size: sz, col: c, code: sp.Code, url: sp.URL})
					x += text.Measure(f, sz, piece, text.ShapeOptions{})
				}
				continue
			}
			// merge with the previous segment of the same style
			if n := len(cur.segs); n > 0 && cur.segs[n-1].face == f && cur.segs[n-1].url == sp.URL && cur.segs[n-1].code == sp.Code && cur.segs[n-1].size == sz {
				cur.segs[n-1].s += w
			} else {
				cur.segs = append(cur.segs, seg{s: w, x: x, face: f, size: sz, col: c, code: sp.Code, url: sp.URL})
			}
			x += text.Measure(f, sz, w, text.ShapeOptions{})
		}
	}
	flush()
	return out
}

// breakWord splits a word wider than width.
func (b *Browser) breakWord(f text.Face, size float64, w string, width float64) []string {
	var out []string
	for len(w) > 0 && len(out) < 1000 {
		n := len(w)
		lo, hi := 1, utf8.RuneCountInString(w)
		r := []rune(w)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if text.Measure(f, size, string(r[:mid]), text.ShapeOptions{}) <= width {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		out = append(out, string(r[:lo]))
		w = string(r[lo:])
		if len(w) == n {
			break
		}
	}
	return out
}

// wrapRunes wraps preformatted text by characters.
func (b *Browser) wrapRunes(p *painter, s string, width float64, f text.Face, size float64) []layLine {
	s = strings.ReplaceAll(s, "\t", "    ")
	lh := math.Round(size * 1.5)
	if s == "" {
		return []layLine{{h: lh}}
	}
	var out []layLine
	for _, piece := range b.breakWord(f, size, s, math.Max(width, 40)) {
		out = append(out, layLine{h: lh, segs: []seg{{s: piece, face: f, size: size, col: colText, code: true}}})
	}
	return out
}

// paintChat draws the chat items in the content area.
func (b *Browser) paintChat(p *painter, l assistLayout) {
	b.as.mu.Lock()
	items := append([]*chatItem(nil), b.as.chat...)
	vers := make([]int, len(items))
	for i, it := range items {
		vers[i] = it.ver
	}
	running := b.as.running
	b.as.painted = b.as.ver
	b.as.mu.Unlock()
	width := l.w - 2*assistPad
	// total height
	total := 12.0
	lays := make([]*itemLayout, len(items))
	for i, it := range items {
		lays[i] = b.itemLayoutFor(p, it, vers[i], width)
		total += lays[i].h + b.itemPad(it)
	}
	if running {
		total += 24
	}
	if len(items) == 0 {
		b.paintEmptyChat(p, l)
	}
	viewH := l.content.H()
	maxScroll := math.Max(0, total-viewH)
	if b.as.stick || b.as.scroll > maxScroll {
		b.as.scroll = maxScroll
	}
	if b.as.scroll < 0 {
		b.as.scroll = 0
	}
	if b.as.scroll >= maxScroll-1 {
		b.as.stick = true
	}
	b.as.contentH = total
	b.as.links = b.as.links[:0]
	top := l.content.Min.Y - b.as.scroll
	y := 12.0
	for i, it := range items {
		lay := lays[i]
		pad := b.itemPad(it)
		if top+y+lay.h+pad >= l.content.Min.Y && top+y <= l.content.Max.Y {
			b.paintItem(p, it, lay, top+y, y, width)
		}
		y += lay.h + pad
	}
	if running {
		cy := top + y + 10
		b.spinner(p, assistPad+7, cy, time.Now().Add(-time.Duration(time.Now().UnixNano()%int64(time.Second))))
		ds := *p
		ds.size = 12
		ds.text("Working…", assistPad+20, cy+4, 0, colTextDim)
	}
	// scrollbar
	if total > viewH {
		h := math.Max(24, viewH*viewH/total)
		sy := l.content.Min.Y + (viewH-h)*b.as.scroll/maxScroll
		p.round(geom.RectXYWH(l.w-6, sy, 3, h), 1.5, colTrack)
	}
}

func (b *Browser) itemPad(it *chatItem) float64 {
	switch it.kind {
	case chatUser:
		return 26
	case chatTool:
		return 12
	}
	return 12
}

func (b *Browser) paintEmptyChat(p *painter, l assistLayout) {
	y := l.content.Min.Y + 30
	lines := []string{
		"Ask a question, ask about the page you are on, or tell the assistant what to do in this window: “find the cheapest flight on this page”, “fill this form with my work address”.",
		"It asks before clicking, typing or opening pages, and always before submitting forms, buying, downloading or uploading.",
	}
	for _, s := range lines {
		for _, line := range b.wrapPlain(p, s, l.w-2*assistPad) {
			p.text(line, assistPad, y+13, 0, colTextDim)
			y += 19
		}
		y += 10
	}
}

// paintItem draws one item at window-local y (panel coords); cy is its
// content offset (link hit rectangles).
func (b *Browser) paintItem(p *painter, it *chatItem, lay *itemLayout, y, cy, width float64) {
	x0 := assistPad
	switch it.kind {
	case chatUser:
		maxW := 0.0
		for _, ln := range lay.lines {
			w := 0.0
			for _, s := range ln.segs {
				w = math.Max(w, s.x+text.Measure(s.face, s.size, s.s, text.ShapeOptions{}))
			}
			maxW = math.Max(maxW, w)
		}
		bw := maxW + 20
		bx := x0 + width - bw
		p.round(geom.RectXYWH(bx, y-2, bw, lay.h+12), 12, colSurface)
		x0 = bx + 10
		y += 4
	case chatTool:
		// status icon
		cx, cy2 := x0+6, y+9
		switch {
		case it.running:
			b.spinner(p, cx, cy2, time.Now())
		case it.isErr:
			p.cross(cx, cy2, 4, 1.6, colError)
		default:
			p.line(cx-4, cy2, cx-1, cy2+3, 1.6, colSecure)
			p.line(cx-1, cy2+3, cx+4, cy2-3, 1.6, colSecure)
		}
		x0 += 20
	}
	ly := y
	for _, ln := range lay.lines {
		x := x0 + ln.indent
		if ln.rule {
			p.rect(geom.RectXYWH(x0, ly+ln.h/2, width, 1), colBorder)
		}
		if ln.codeBg {
			p.rect(geom.RectXYWH(x0, ly, width, ln.h), colSurface)
		}
		if ln.quote {
			p.rect(geom.RectXYWH(x0+2, ly+2, 3, ln.h-4), colBorder)
		}
		if ln.bullet != "" {
			p.text(ln.bullet, x0+ln.indent-14, ly+ln.h*0.72, 0, colText)
		}
		for _, s := range ln.segs {
			sp := *p
			sp.face, sp.size = s.face, s.size
			base := ly + ln.h*0.72
			if s.code && !ln.codeBg {
				w := text.Measure(s.face, s.size, s.s, text.ShapeOptions{})
				p.round(geom.RectXYWH(x+s.x-2, ly+2, w+4, ln.h-4), 3, colSurface)
			}
			sp.text(s.s, x+s.x, base, 0, s.col)
			if s.url != "" {
				w := text.Measure(s.face, s.size, s.s, text.ShapeOptions{})
				p.rect(geom.RectXYWH(x+s.x, base+2, w, 1), s.col)
				if len(b.as.links) < 500 {
					b.as.links = append(b.as.links, linkRect{r: geom.RectXYWH(x+s.x, cy+(ly-y), w, ln.h), url: s.url})
				}
			}
		}
		ly += ln.h
	}
}
