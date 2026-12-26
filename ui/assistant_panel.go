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
	"browser/internal/i18n"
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
	assistDefaultW  = 380.0
	assistMinW      = 280.0
	assistMaxW      = 760.0 // and at most 60% of the window
	assistHeadH     = 40.0
	assistTitleIcon = 24.0 // the glyph left of the header title
	assistInputH    = 40.0 // one line; the box grows (assistant_input.go)
	assistChipH     = 26.0
	assistNoteH     = 18.0
	assistPad       = 12.0
	assistMaxItems  = 400
	assistMaxInput  = 8000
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
	retry   bool // error: the message can be retried (Retry button)
	ver     int
	// key is the live item a paint snapshot copies (chatSnapshot): the
	// identity of layout caches and copy buttons. nil in live items.
	key *chatItem
}

// ident is the item's identity across snapshots.
func (it *chatItem) ident() *chatItem {
	if it.key != nil {
		return it.key
	}
	return it
}

// chatSnapshot copies the chat items (mu held): the run goroutine keeps
// writing the live ones (streamed text, tool results), so painting and
// the accessibility tree read copies.
func (as *assistWin) chatSnapshot() []*chatItem {
	cp := make([]chatItem, len(as.chat))
	out := make([]*chatItem, len(as.chat))
	for i, it := range as.chat {
		cp[i] = *it
		cp[i].key = it
		out[i] = &cp[i]
	}
	return out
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
	field  mlField
	kf     string  // keyboard focus inside the panel ("" = the input; assistant_a11y.go)
	kfRing bool    // kf was reached with the keyboard (focus ring shown)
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

	width              float64 // chrome px (0: the saved width; assistant_extras.go)
	resizing           bool
	resizeX0, resizeW0 float64
	resizeAt           time.Time
	history            bool // the saved chats list replaces the chat
	histList           []assistant.ChatInfo
	histScroll         float64
	histRows           []histRow
	copies             []copyRect // copy buttons as painted (content coordinates)
	copied             string     // key of the copy button that just copied
	copiedAt           time.Time
	retryBtn           geom.Rect // Retry under the last error (content coordinates)
	italic, boldItalic text.Face
	axState            assistAXState
	md                 assistModeState // mode menu, YOLO, picker scroll (assistant_mode.go)
	sel                assistSel       // chat text selection (assistant_select.go)

	mu             sync.Mutex
	chat           []*chatItem
	ver            int
	running        bool
	touchedPrivate bool // true once any turn in this chat ran from a private tab
	usage          assistant.Usage
	conv           *assistant.Conversation
	session        string
	cancel         func()
	runID          int
	chatID         string          // saved chat id ("" until saved)
	created        time.Time       // first message of the chat
	label          string          // model label of the chat (saved chats)
	pageSent       map[string]bool // hashes of the page contents sent in this chat
	// streamBuf holds the text of streamItem, the answer being streamed
	// (assistEvent; under mu)
	streamBuf  strings.Builder
	streamItem *chatItem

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
	if b.as == nil || !b.as.open || b.fullscreen {
		return 0
	}
	if b.phoneLayout() {
		return b.uiW() // a full-width sheet over the page (phone_chrome.go assistPageDevW)
	}
	uw := b.uiW()
	w := b.as.width
	if w <= 0 {
		w = math.Min(assistDefaultW, math.Max(assistMinW, uw*0.45))
	}
	return math.Round(clampAssistW(w, uw))
}

// clampAssistW bounds a panel width for a window uw chrome px wide: at
// least assistMinW, at most assistMaxW and 60% of the window, and the
// page keeps 200 px.
func clampAssistW(w, uw float64) float64 {
	if math.IsNaN(w) || math.IsInf(w, 0) {
		w = assistDefaultW
	}
	w = math.Max(assistMinW, math.Min(w, math.Min(assistMaxW, uw*0.6)))
	if w > uw-200 {
		w = math.Max(0, uw-200)
	}
	return w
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
	history               geom.Rect // saved chats (empty when not offered)
	content               geom.Rect
	confirm               geom.Rect
	allow, deny           geom.Rect
	note                  geom.Rect
	chips                 []assistChip // quick actions (assistant_actions.go)
	input, send           geom.Rect
	text                  geom.Rect // the input's text area
	resize                geom.Rect // the draggable left edge
	settings              geom.Rect // "Open settings" (not configured)
	mode                  geom.Rect // the mode button (Ask / Normal / YOLO; assistant_mode.go)
}

func (b *Browser) assistLayout(p *painter) assistLayout {
	r := b.assistRect()
	l := assistLayout{w: r.W(), h: r.H()}
	l.head = geom.RectXYWH(0, 0, l.w, assistHeadH)
	l.resize = geom.RectXYWH(0, 0, 5, l.h)
	l.close = geom.RectXYWH(l.w-36, 5, 30, 30)
	l.newChat = geom.RectXYWH(l.w-68, 5, 30, 30)
	right := l.newChat.Min.X
	if b.assistHistoryOffered() {
		l.history = geom.RectXYWH(l.w-100, 5, 30, 30)
		right = l.history.Min.X
	}
	mx := assistPad + assistTitleIcon + 86
	if b.assistYolo() {
		mx += assistYoloBadgeW // the YOLO badge after the title
	}
	l.model = geom.RectXYWH(mx, 7, math.Max(40, right-2-mx), 26)
	bottom := l.h - assistPad
	tw := l.w - 2*assistPad - 10 - 38 // text area: padding left, send button right
	th := b.as.field.height(p, tw)
	ih := th + 2*assistInputPadY
	l.input = geom.RectXYWH(assistPad, bottom-ih, l.w-2*assistPad, ih)
	l.text = geom.RectXYWH(l.input.Min.X+10, l.input.Min.Y+assistInputPadY, tw, th)
	l.send = geom.RectXYWH(l.input.Max.X-34, l.input.Max.Y-35, 30, 30)
	top := b.layoutChips(p, &l, l.input.Min.Y-6)
	l.note = geom.RectXYWH(assistPad, top-4-assistNoteH, l.w-2*assistPad, assistNoteH)
	b.layoutAssistMode(p, &l) // the mode button at the right of the note line
	cb := l.note.Min.Y - 6
	if c := b.as.confirm; c != nil {
		// the card's body scrolls beyond the room left for it
		h := math.Min(b.confirmHeight(p, l.w-2*assistPad-24), math.Max(150, cb-assistHeadH-40))
		l.confirm = geom.RectXYWH(assistPad, cb-h, l.w-2*assistPad, h)
		l.allow = geom.RectXYWH(l.confirm.Max.X-12-90, l.confirm.Max.Y-12-30, 90, 30)
		l.deny = geom.RectXYWH(l.allow.Min.X-8-90, l.allow.Min.Y, 90, 30)
		cb = l.confirm.Min.Y - 6
	}
	l.content = geom.Rect{Min: geom.Pt(0, assistHeadH), Max: geom.Pt(l.w, math.Max(assistHeadH, cb))}
	l.settings = geom.RectXYWH(assistPad, assistHeadH+120, math.Min(p.measure(i18n.T("assistant_panel.open_settings", "Open settings"))+32, l.w-2*assistPad), 32)
	return l
}

// local converts a window event position (device px) to panel chrome px.
func (b *Browser) assistLocal(x, y int) (geom.Point, bool) {
	if b.as == nil || !b.as.open {
		return geom.Point{}, false
	}
	r := b.assistRect()
	pt := geom.Pt(float64(x)/b.scale, float64(y)/b.scale)
	if r.W() <= 0 || !r.Contains(pt) {
		return geom.Point{}, false
	}
	return geom.Pt(pt.X-r.Min.X, pt.Y-r.Min.Y), true
}

// ---------------------------------------------------------------------------
// Toolbar button

// assistButtonW is the toolbar space the button takes (addressRect).
func (b *Browser) assistButtonW() float64 { return btnW + 2 }

// assistButtonRect is left of the downloads button (or the menu button);
// empty while hidden or collapsed into the menu (toolbar_layout.go).
func (b *Browser) assistButtonRect() geom.Rect { return b.toolbarItemRect(tbAssist) }

func (b *Browser) paintAssistButton(p *painter) {
	if !b.assistButtonShown() { // toolbar_layout.go
		return
	}
	open := b.as != nil && b.as.open
	r := b.assistButtonRect()
	if b.hoverBtn == "assistant" || open {
		p.round(r.Inset(1, 1, 1, 1), 14, colHover)
	}
	col := colIcon
	if open {
		col = colFocus
	}
	// a speech bubble with a fin (assistant_icon.go)
	paintAssistGlyph(p, r.Min.X+r.W()/2, r.Min.Y+r.H()/2, 16, col)
	b.paintAssistButtonYolo(p, r) // assistant_mode.go
}

// ---------------------------------------------------------------------------
// Opening and closing

func (b *Browser) assistApp() *assistApp {
	if b.as == nil {
		return nil
	}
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
	b.syncAssistSession()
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
	b.syncAssistSession()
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
			if b.as.width <= 0 {
				b.as.width = float64(x.settings().PanelWidth)
			}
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
	ok, why, _ := b.assistStatus()
	return ok, why
}

// assistEnabledFor reports whether the assistant can run for tab t.
func (b *Browser) assistEnabledFor(t *tab) (bool, string) {
	ok, why, _ := b.assistStatusFor(t)
	return ok, why
}

// assistStatus is assistEnabled plus whether the fix is in Settings (the
// panel then shows an "Open settings" button).
func (b *Browser) assistStatus() (ok bool, why string, inSettings bool) {
	return b.assistStatusFor(b.cur())
}

// assistStatusFor is assistStatus evaluated for tab t.
func (b *Browser) assistStatusFor(t *tab) (ok bool, why string, inSettings bool) {
	x := b.assistApp()
	if x == nil {
		return false, i18n.T("assistant_panel.unavailable", "The assistant is not available in this window."), false
	}
	s := x.settings()
	if b.isTabPrivate(t) && !s.PrivateWindows {
		return false, i18n.T("assistant_panel.off_private", "The AI assistant is off in private windows. You can allow it in Settings, section AI assistant."), true
	}
	if !x.configured(s) {
		if x.keyStore(0) == nil && len(s.Providers) > 0 {
			return false, i18n.T("assistant_panel.loading_keys", "Loading the assistant's saved keys…"), false
		}
		return false, i18n.T("assistant_panel.off_setup", "The AI assistant is off until you set up a model provider (Anthropic, OpenAI, Google Gemini, Mistral, xAI, OpenRouter, OpenCode or a server on this computer) in Settings. Nothing is sent anywhere before that."), true
	}
	return true, "", false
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
	if b.as == nil || !b.as.open {
		return false
	}
	if b.as.resizing { // dragging the edge: the pointer may be over the page
		b.assistResizeMouse(e)
		return true
	}
	if b.as.sel.dragging && b.assistSelDrag(e) { // selecting chat text (assistant_select.go)
		return true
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
	switch {
	case hit == "input":
		cur = platform.CursorText
	case hit == "resize":
		cur = platform.CursorEWResize
	case strings.HasPrefix(hit, "link:"):
		cur = platform.CursorPointer
	case b.as.sel.dragging && b.as.sel.moved || hit == "" && b.assistSelOverText(l, pt):
		cur = platform.CursorText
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
			if e.Button == platform.ButtonRight && (hit == "" || strings.HasPrefix(hit, "link:")) {
				b.as.kfRing = false
				b.assistSelMenu(l, pt, false) // Copy, Select all (assistant_select.go)
			}
			return true
		}
		b.as.press = hit
		b.as.kfRing = false
		if b.addrFocus {
			b.blurAddress()
		}
		b.as.focus = true // a click in the panel keeps the keyboard in it
		switch hit {
		case "resize":
			b.as.resizing = true
			b.as.resizeX0, b.as.resizeW0 = float64(e.X)/b.scale, b.assistW()
		case "input":
			b.as.kf = ""
			b.assistSelClear()
			f := &b.as.field
			f.caret = f.indexAt(p, l.text.W(), geom.Pt(pt.X-l.text.Min.X, pt.Y-l.text.Min.Y))
			if !e.Mods.Shift() {
				f.anchor = f.caret
			}
			f.hasGoal = false
			f.blink = time.Now()
			f.ver++
			f.layVer = f.ver
			b.updateTextInputRect()
		default:
			b.assistSelDown(l, pt, hit, e.Mods) // assistant_select.go
		}
		b.as.dirty = true
	case platform.MouseMove:
		if b.as.press == "input" && e.Buttons&platform.ButtonsLeft != 0 {
			f := &b.as.field
			f.caret = f.indexAt(p, l.text.W(), geom.Pt(pt.X-l.text.Min.X, pt.Y-l.text.Min.Y))
			f.ver++
			f.layVer = f.ver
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
	if h, modal := b.assistModeHit(l, pt); h != "" || modal {
		return h
	}
	if b.as.picker {
		if i := b.modelPickerIndex(l, pt); i >= 0 {
			return "pick:" + strconv.Itoa(i)
		}
		if b.modelPickerRect(l).Contains(pt) {
			return "picker"
		}
	}
	switch {
	case l.resize.Contains(pt):
		return "resize"
	case l.close.Contains(pt):
		return "close"
	case l.newChat.Contains(pt):
		return "new"
	case !l.history.Empty() && l.history.Contains(pt):
		return "history"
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
	}
	for _, c := range l.chips {
		if c.r.Contains(pt) {
			if c.disabled {
				return ""
			}
			return "chip:" + c.name
		}
	}
	if ok, _ := b.assistEnabled(); !ok && b.as.settingsBtn.Contains(pt) {
		return "settings"
	}
	if l.content.Contains(pt) {
		cp := geom.Pt(pt.X, pt.Y-l.content.Min.Y+b.as.scroll)
		if b.as.history && b.assistHistoryOffered() {
			hp := geom.Pt(pt.X, pt.Y-l.content.Min.Y+b.as.histScroll)
			for i, r := range b.as.histRows {
				if r.del.Contains(hp) {
					return "histdel:" + strconv.Itoa(i)
				}
				if r.r.Contains(hp) {
					return r.name
				}
			}
			return ""
		}
		if b.as.retryBtn.Contains(cp) {
			return "retry"
		}
		for i, c := range b.as.copies {
			if c.r.Contains(cp) {
				return "copy:" + strconv.Itoa(i)
			}
		}
		for i, lk := range b.as.links {
			if lk.r.Contains(cp) {
				return "link:" + strconv.Itoa(i)
			}
		}
	}
	return ""
}

func (b *Browser) assistClick(l assistLayout, hit string, pt geom.Point) {
	if b.assistModeClick(l, hit) {
		b.as.dirty = true
		return
	}
	switch {
	case hit == "close":
		b.setAssistOpen(false)
	case hit == "new":
		if ok, _ := b.assistEnabled(); ok {
			b.assistNewChat()
		}
	case hit == "history":
		b.toggleAssistHistory()
	case hit == "model":
		b.as.picker = !b.as.picker
		if b.as.picker {
			b.assistPickerOpened(l)
		}
	case strings.HasPrefix(hit, "pick:"):
		i, _ := strconv.Atoi(hit[5:])
		b.assistPick(i)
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
	case strings.HasPrefix(hit, "chip:"):
		b.assistQuickAction(hit[5:])
	case hit == "retry":
		b.assistRetry()
	case strings.HasPrefix(hit, "copy:"):
		i, _ := strconv.Atoi(hit[5:])
		if i >= 0 && i < len(b.as.copies) {
			b.assistCopy(b.as.copies[i])
		}
	case strings.HasPrefix(hit, "hist"):
		b.assistHistoryClick(hit)
	case hit == "settings":
		b.openSettings("about:settings#assistant")
	case strings.HasPrefix(hit, "link:"):
		i, _ := strconv.Atoi(hit[5:])
		if i >= 0 && i < len(b.as.links) {
			u := b.as.links[i].url
			if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
				var t *tab
				if b.curPrivate() {
					b.withPrivateTab(func() { t = b.newTab("") })
				} else {
					t = b.newTab("")
				}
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
	dy = math.Max(-5000, math.Min(5000, dy))
	if b.assistModeWheel(pt, dy) {
		b.as.dirty = true
		return true
	}
	if b.as.history {
		b.as.histScroll += dy
	} else {
		b.as.scroll += dy
		b.as.stick = false
	}
	b.as.dirty = true
	return true
}

// assistKey handles keys while the panel has focus (true if consumed).
func (b *Browser) assistKey(e platform.KeyEvent) bool {
	if b.as == nil || !b.as.open || b.fx.menu != nil { // an open list menu takes the keys (browse.go)
		return false
	}
	if b.assistModeKey(e) { // the YOLO dialog (assistant_mode.go)
		return true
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
	if e.Key == "F6" && !e.Mods.Alt() && !e.Mods.Meta() {
		return false // focus.go cycles the panes (the panel is one)
	}
	if !e.Down {
		return true
	}
	b.as.dirty = true
	ctrl := accelMods(e.Mods)
	if b.assistSelKey(e, ctrl) { // the chat selection (assistant_select.go)
		return true
	}
	if b.as.kf != "" {
		return b.assistFocusKey(e) // a button has the keyboard (assistant_a11y.go)
	}
	f := &b.as.field
	switch {
	case e.Key == "Escape":
		if b.as.picker {
			b.as.picker = false
		} else if b.as.history {
			b.as.history = false
		} else {
			b.as.focus = false
		}
		return true
	case e.Key == "Tab" && !ctrl && !e.Mods.Alt():
		b.assistTabMove(e.Mods.Shift())
		return true
	case e.Key == "Enter" && !e.Mods.Shift() && !ctrl && !e.Mods.Alt():
		if f.preedit == "" {
			b.assistSubmit(false)
		}
		return true
	case e.Key == "PageUp" || e.Key == "PageDown":
		d := 300.0
		if e.Key == "PageUp" {
			d = -d
		}
		b.as.scroll += d
		b.as.stick = false
		return true
	}
	if ok, _ := b.assistEnabled(); !ok {
		// the input is disabled until a provider is set up
		if ctrl || e.Mods.Alt() || isCopilotKey(e) || strings.HasPrefix(e.Key, "F") && len(e.Key) > 1 {
			return b.shortcut(e) || true
		}
		return true
	}
	p := b.painter(nil)
	l := b.assistLayout(p)
	if used, _ := f.key(e, b.clip, p, l.text.W()); used {
		if s0, s1 := f.sel(); s0 != s1 {
			b.assistSelClear() // one selection in the panel
		}
		f.blink = time.Now()
		b.updateTextInputRect()
		return true
	}
	if ctrl || e.Mods.Alt() || isCopilotKey(e) || strings.HasPrefix(e.Key, "F") && len(e.Key) > 1 {
		return b.shortcut(e) || true // browser shortcuts still work; nothing reaches the page
	}
	return true
}

// assistTick repaints while output streams or the caret blinks.
func (b *Browser) assistTick() {
	if b.as == nil || !b.as.open {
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
	b.assistSelTick() // drag past the edge scrolls (assistant_select.go)
}

// ---------------------------------------------------------------------------
// Chat state

func (as *assistWin) hasTouchedPrivate() bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.touchedPrivate
}

func (b *Browser) assistNewChat() {
	b.assistStop()
	b.as.mu.Lock()
	b.as.chat = nil
	b.as.conv = nil
	b.as.session = ""
	b.as.usage = assistant.Usage{}
	b.as.chatID, b.as.created, b.as.label = "", time.Time{}, ""
	b.as.touchedPrivate = false
	b.as.pageSent = nil
	b.as.streamItem, b.as.streamBuf = nil, strings.Builder{}
	b.as.ver++
	b.as.mu.Unlock()
	b.as.md.mode = "" // YOLO is per chat (unless kept in settings)
	b.as.history = false
	b.as.scroll, b.as.stick = 0, true
	b.as.lay = nil
	b.assistSelClear()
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
	if b.as == nil || !b.as.open || b.assistW() <= 0 {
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
		// italic and bold italic: the font's italic face, else a
		// synthetic oblique of the regular face (gfx/text faceFor)
		b.as.italic = b.fonts.Match([]string{"sans-serif"}, 400, text.StyleItalic, 100)
		b.as.boldItalic = b.fonts.Match([]string{"sans-serif"}, 700, text.StyleItalic, 100)
	}
	if b.as.bold == nil {
		b.as.bold = b.face
	}
	if b.as.mono == nil {
		b.as.mono = b.face
	}
	if b.as.italic == nil {
		b.as.italic = b.face
	}
	if b.as.boldItalic == nil {
		b.as.boldItalic = b.as.bold
	}
}

func (b *Browser) paintAssistPanel(img *image.RGBA) {
	b.assistFaces()
	b.syncAssistMode() // assistant_mode.go: settings may have changed
	p := b.painter(img)
	l := b.assistLayout(p)
	p.rect(geom.RectXYWH(0, 0, l.w, l.h), colToolbar)
	edge := colBorder
	if b.as.hover == "resize" || b.as.resizing {
		edge = colFocus
		p.rect(geom.RectXYWH(0, 0, 3, l.h), edge)
	} else {
		p.rect(geom.RectXYWH(0, 0, 1, l.h), edge)
	}
	// header
	bp := *p
	bp.face, bp.size = b.as.bold, 14
	paintAssistGlyph(p, assistPad+8, assistHeadH/2, 16, colIcon) // the toolbar button's glyph
	bp.text(i18n.T("assistant_panel.title", "Assistant"), assistPad+assistTitleIcon, bp.baseline(0, assistHeadH), 80, colText)
	b.paintYoloBadge(p, l) // assistant_mode.go
	ok, why, inSettings := b.assistStatus()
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
	for _, n := range []string{"history", "new", "close"} {
		var r geom.Rect
		switch n {
		case "history":
			r = l.history
		case "new":
			r = l.newChat
		default:
			r = l.close
		}
		if r.Empty() {
			continue
		}
		if (b.as.hover == n && (ok || n != "new")) || n == "history" && b.as.history {
			p.round(r.Inset(1, 1, 1, 1), 14, colHover)
		}
		cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
		switch n {
		case "history":
			paintClockIcon(p, cx, cy, colIcon)
		case "new":
			col := colIcon
			if !ok {
				col = colIconOff // nothing to start while the assistant is off
			}
			p.plus(cx, cy, 6, 1.6, col)
		default:
			p.cross(cx, cy, 5, 1.6, colIcon)
		}
	}
	p.rect(geom.RectXYWH(1, assistHeadH-1, l.w, 1), colBorder)

	// content
	showHistory := b.as.history && b.assistHistoryOffered()
	p.c.Save()
	p.c.ClipRect(l.content)
	switch {
	case !ok && !showHistory:
		b.paintAssistOff(p, l, why, inSettings)
	case showHistory:
		b.paintAssistHistory(p, l)
	default:
		b.paintChat(p, l)
	}
	p.c.Restore()

	// confirmation
	if c := b.as.confirm; c != nil {
		b.paintConfirm(p, l, c)
	}
	// privacy note, quick actions, input
	ns := *p
	ns.size = 11
	if c, have := b.currentChoice(); have && ok {
		x := b.assistApp()
		s := x.settings()
		note := i18n.T("assistant_panel.privacy_note", "Messages and the pages the assistant reads go to {provider}", "provider", providerName(s, c.provider))
		if h := providerHost(s, c.provider); h != "" {
			note = i18n.T("assistant_panel.privacy_note_host", "Messages and the pages the assistant reads go to {provider} ({host})", "provider", providerName(s, c.provider), "host", h)
		}
		nw := l.note.W()
		if !l.mode.Empty() {
			nw = l.mode.Min.X - 6 - l.note.Min.X
		}
		ns.text(note, l.note.Min.X, ns.baseline(l.note.Min.Y, l.note.H()), nw, colTextDim)
		b.paintAssistModeButton(p, l)
	}
	if ok {
		b.paintChips(p, l)
	}
	ir := l.input
	// off (no provider): the input looks disabled, without the focus
	// ring or a caret over its placeholder
	inputFocused := ok && b.as.focus && b.as.kf == ""
	p.round(ir, 8, colField)
	if !ok {
		p.round(ir, 8, colHover)
	}
	if inputFocused {
		p.strokeRound(ir.Inset(1, 1, 1, 1), 7, 2, colFocus)
	} else {
		p.strokeRound(ir.Inset(0.5, 0.5, 0.5, 0.5), 8, 1, colBorder)
	}
	ph := i18n.T("assistant_panel.placeholder", "Ask anything, or tell the assistant what to do")
	if !ok {
		ph = i18n.T("assistant_panel.placeholder_off", "Set up a provider in Settings first")
	}
	b.as.field.paint(p, l.text, inputFocused, ph)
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
	b.paintAssistModeMenu(p, l) // assistant_mode.go
	b.paintYoloDialog(p, l)
	b.paintAssistFocusRing(p, l) // assistant_a11y.go
}

// paintClockIcon draws the saved-chats (history) icon.
func paintClockIcon(p *painter, cx, cy float64, col gfx.Paint) {
	var ring gfx.Path
	ring.Arc(cx, cy, 7, 0, 2*math.Pi, false)
	ring.Close()
	p.c.Stroke(&ring, gfx.StrokeStyle{Width: 1.6}, col)
	p.line(cx, cy-4, cx, cy, 1.6, col)
	p.line(cx, cy, cx+3, cy+2, 1.6, col)
}

func (b *Browser) paintAssistOff(p *painter, l assistLayout, why string, inSettings bool) {
	y := l.content.Min.Y + 24
	for _, line := range b.wrapPlain(p, why, l.w-2*assistPad) {
		p.text(line, assistPad, y+13, 0, colTextDim)
		y += 19
	}
	b.as.settingsBtn = geom.Rect{}
	if inSettings {
		r := l.settings
		r.Min.Y, r.Max.Y = y+12, y+44
		b.as.settingsBtn = r
		bg := colFocus
		p.round(r, 6, bg)
		label := i18n.T("assistant_panel.open_settings", "Open settings")
		lw := p.measure(label)
		p.text(label, r.Min.X+math.Max(8, (r.W()-lw)/2), p.baseline(r.Min.Y, r.H()), r.W()-16, colOnAccent)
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

// confirmHeight and paintConfirm: assistant_mode.go

// picker geometry
// modelPickerRect, modelPickerIndex, paintModelPicker: assistant_mode.go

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
	copy   string // first line of a code block: its code (copy button)
	brk    uint8  // separator from the text above (assistant_select.go)
}

type itemLayout struct {
	ver   int
	lines []layLine
	h     float64
	sel   *selText // display text (assistant_select.go)
}

// itemLayoutFor lays out an item at width (cached per version).
func (b *Browser) itemLayoutFor(p *painter, it *chatItem, ver int, width float64) *itemLayout {
	if b.as.lay == nil || b.as.layW != width {
		b.as.lay = map[*chatItem]*itemLayout{}
		b.as.layW = width
	}
	if l := b.as.lay[it.ident()]; l != nil && l.ver == ver {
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
			sum = i18n.T("assistant_panel.running", "running…")
		}
		if it.detail != "" {
			sum = strings.TrimSpace(sum + "  ·  " + it.detail)
		}
		if sum != "" {
			ls := b.wrapSpans(p, []assistant.MDSpan{{Text: sum}}, width-24, b.face, 11, col)
			ls[0].brk = brkLine
			l.lines = append(l.lines, ls...)
		}
	case chatNotice:
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.text, Italic: true}}, width, b.face, 12, colTextDim)
	case chatError:
		l.lines = b.wrapSpans(p, []assistant.MDSpan{{Text: it.text}}, width, b.face, 12, colError)
	}
	for _, ln := range l.lines {
		l.h += ln.h
	}
	b.as.lay[it.ident()] = l
	return l
}

func (b *Browser) layoutMarkdown(p *painter, src string, width float64) []layLine {
	var out []layLine
	prev, prevLevel := assistant.MDKind(-1), 0
	for i, blk := range assistant.ParseMarkdown(src) {
		if i > 0 {
			out = append(out, layLine{h: 6})
		}
		start := len(out)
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
			first := len(out)
			for _, cl := range strings.Split(strings.TrimRight(blk.Code, "\n"), "\n") {
				ls := b.wrapRunes(p, cl, width-16-26, b.as.mono, 12)
				for j := range ls {
					ls[j].indent, ls[j].codeBg = 8, true
				}
				ls[0].brk = brkLine
				out = append(out, ls...)
			}
			if first < len(out) {
				out[first].copy = strings.TrimRight(blk.Code, "\n")
			}
		case assistant.MDRule:
			out = append(out, layLine{h: 12, rule: true})
		default:
			out = append(out, b.wrapSpans(p, blk.Spans, width, b.face, 13, colText)...)
		}
		if start < len(out) {
			out[start].brk = brkPara
			if isList(blk.Kind) && isList(prev) && (blk.Kind == prev || blk.Level != prevLevel) {
				out[start].brk = brkLine // the next item of a list
			}
		}
		prev, prevLevel = blk.Kind, blk.Level
	}
	return out
}

func isList(k assistant.MDKind) bool { return k == assistant.MDBullet || k == assistant.MDNumbered }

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
		switch {
		case sp.Bold && (sp.Italic || face == b.as.italic):
			f = b.as.boldItalic
		case sp.Bold:
			f = b.as.bold
		case sp.Italic && face == b.as.bold:
			f = b.as.boldItalic
		case sp.Italic:
			f = b.as.italic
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
	items := b.as.chatSnapshot()
	vers := make([]int, len(items))
	for i, it := range items {
		vers[i] = it.ver
	}
	running := b.as.running
	usage := b.as.usage
	b.as.painted = b.as.ver
	b.as.mu.Unlock()
	width := l.w - 2*assistPad
	// total height
	total := 12.0
	lays := make([]*itemLayout, len(items))
	for i, it := range items {
		lays[i] = b.itemLayoutFor(p, it, vers[i], width)
		total += lays[i].h + b.itemPad(it, i == len(items)-1 && !running)
	}
	if running {
		total += 24
	}
	usageText := ""
	if !running && len(items) > 0 {
		usageText = usageLine(usage)
		if usageText != "" {
			total += 20
		}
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
	b.as.copies = b.as.copies[:0]
	b.as.retryBtn = geom.Rect{}
	top := l.content.Min.Y - b.as.scroll
	y := 12.0
	b.assistSelBegin(items, width) // assistant_select.go
	for i, it := range items {
		lay := lays[i]
		pad := b.itemPad(it, i == len(items)-1 && !running)
		b.assistSelItem(i, it, lay, y)
		if top+y+lay.h+pad >= l.content.Min.Y && top+y <= l.content.Max.Y {
			b.paintItem(p, it, lay, top+y, y, width, i == len(items)-1 && !running)
		}
		y += lay.h + pad
	}
	if running {
		cy := top + y + 10
		b.spinner(p, assistPad+7, cy, time.Now().Add(-time.Duration(time.Now().UnixNano()%int64(time.Second))))
		ds := *p
		ds.size = 12
		ds.text(i18n.T("assistant_panel.working", "Working…"), assistPad+20, cy+4, 0, colTextDim)
	}
	if usageText != "" {
		us := *p
		us.size = 11
		us.text(usageText, assistPad, top+y+12, width, colTextDim)
	}
	// scrollbar
	if total > viewH {
		h := math.Max(24, viewH*viewH/total)
		sy := l.content.Min.Y + (viewH-h)*b.as.scroll/maxScroll
		p.round(geom.RectXYWH(l.w-6, sy, 3, h), 1.5, colTrack)
	}
}

// usageLine describes the chat's token use as the provider reported it
// ("" if it reported none), with the cost when the provider gives it.
func usageLine(u assistant.Usage) string {
	if u.InputTokens <= 0 && u.OutputTokens <= 0 {
		return ""
	}
	s := i18n.T("assistant_panel.usage", "This chat: {in} tokens in · {out} out", "in", u.InputTokens, "out", u.OutputTokens)
	if u.CachedInputTokens > 0 {
		s = i18n.T("assistant_panel.usage_cached", "This chat: {in} tokens in ({cached} cached) · {out} out",
			"in", u.InputTokens, "cached", u.CachedInputTokens, "out", u.OutputTokens)
	}
	if u.Cost > 0 {
		s += " · " + i18n.T("assistant_panel.cost_usd", "${cost}", "cost", i18n.Fixed{V: u.Cost, Frac: costDecimals(u.Cost)})
	}
	return s
}

func costDecimals(c float64) int {
	switch {
	case c >= 1:
		return 2
	case c >= 0.01:
		return 3
	}
	return 4
}

// groupDigits writes n with thousands separators (12,345).
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

// itemPad is the space below an item (last: the newest item, with the
// Retry button of an error).
func (b *Browser) itemPad(it *chatItem, last bool) float64 {
	switch it.kind {
	case chatUser:
		return 26
	case chatAssistant:
		if it.done && strings.TrimSpace(it.text) != "" {
			return 12 + 24 // copy button row
		}
	case chatError:
		if it.retry && last {
			return 12 + 36
		}
	}
	return 12
}

func (b *Browser) paintEmptyChat(p *painter, l assistLayout) {
	y := l.content.Min.Y + 30
	lines := []string{
		i18n.T("assistant_panel.empty_intro", "Ask a question, ask about the page you are on, or tell the assistant what to do in this window: “find the cheapest flight on this page”, “fill this form with my work address”."),
		i18n.T("assistant_panel.empty_confirm", "It asks before clicking, typing or opening pages, and always before submitting forms, buying, downloading or uploading."),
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
func (b *Browser) paintItem(p *painter, it *chatItem, lay *itemLayout, y, cy, width float64, last bool) {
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
	for k, ln := range lay.lines {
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
		b.assistSelPaintLine(p, lay, k, x, ly, ln.h, -1) // assistant_select.go
		if ln.bullet != "" {
			p.text(ln.bullet, x0+ln.indent-14, ly+ln.h*0.72, 0, colText)
		}
		if ln.copy != "" {
			r := geom.RectXYWH(x0+width-24, ly, 22, math.Max(18, ln.h))
			b.paintCopyButton(p, r, copyRect{r: geom.RectXYWH(r.Min.X, cy+(ly-y), r.W(), r.H()), text: ln.copy, key: copyKey(it, "code", ly-y), label: i18n.T("assistant_panel.copy_code", "Copy code")}, false)
		}
		for j, s := range ln.segs {
			sp := *p
			sp.face, sp.size = s.face, s.size
			base := ly + ln.h*0.72
			if s.code && !ln.codeBg {
				w := text.Measure(s.face, s.size, s.s, text.ShapeOptions{})
				p.round(geom.RectXYWH(x+s.x-2, ly+2, w+4, ln.h-4), 3, colSurface)
				b.assistSelPaintLine(p, lay, k, x, ly+2, ln.h-4, j)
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
	switch {
	case it.kind == chatAssistant && it.done && strings.TrimSpace(it.text) != "":
		r := geom.RectXYWH(x0-4, ly+2, 24, 22)
		b.paintCopyButton(p, r, copyRect{r: geom.RectXYWH(r.Min.X, cy+(ly-y)+2, r.W(), r.H()), text: it.text, key: copyKey(it, "answer", 0), label: i18n.T("assistant_panel.copy_answer", "Copy answer")}, true)
	case it.kind == chatError && it.retry && last:
		r := geom.RectXYWH(x0, ly+6, 0, 28)
		retry := i18n.T("assistant_panel.retry", "Retry")
		r.Max.X = r.Min.X + p.measure(retry) + 28
		bg := colSurface
		if b.as.hover == "retry" {
			bg = colHover
		}
		p.round(r, 6, bg)
		p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 6, 1, colBorder)
		p.text(retry, r.Min.X+14, p.baseline(r.Min.Y, r.H()), 0, colText)
		b.as.retryBtn = geom.RectXYWH(r.Min.X, cy+(ly-y)+6, r.W(), r.H())
	}
}
