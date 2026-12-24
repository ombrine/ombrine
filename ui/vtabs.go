package ui

import (
	"encoding/json"
	"image"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// Vertical tabs: an optional tab list in a sidebar left of the page,
// instead of the horizontal tab strip (Chromium "Show tabs on the side",
// Firefox and Safari vertical tabs). Pinned tabs form an icon grid at
// the top, tab groups are collapsible sections with their colour, and a
// "New tab" row ends the list. The sidebar is resizable (drag its right
// edge) and has a collapsed, icons-only mode that expands over the page
// while the pointer rests on it. It is toggled from the tab strip's
// context menu (and the tab context menu) and on about:settings, and
// remembered in the preferences (profile.PrefStore extra section
// "verticalTabs", shared by every window of the profile).
//
// The page area starts right of the sidebar: Browser.pageOrigin is the
// window position (device px) of the page frame's origin, and every
// page coordinate conversion goes through it. The sidebar is painted
// into its own image (vtabs_paint.go) and copied over the window buffer
// after the page, like the assistant panel, so page repaints never cover
// it. While vertical tabs are on, the top row (where the tab strip was)
// shows the window title, a sidebar button and tab search.

const vtabsPrefsKey = "verticalTabs"

// vtabsPrefs is the saved state of the sidebar.
type vtabsPrefs struct {
	On        bool    `json:"on"`
	Width     float64 `json:"width,omitempty"` // expanded width (chrome px; 0: default)
	Collapsed bool    `json:"collapsed,omitempty"`
}

// parseVTabsPrefs decodes the saved state; anything malformed is the
// default (off).
func parseVTabsPrefs(raw []byte) vtabsPrefs {
	var p vtabsPrefs
	if len(raw) == 0 || len(raw) > 4096 || json.Unmarshal(raw, &p) != nil {
		return vtabsPrefs{}
	}
	if math.IsNaN(p.Width) || math.IsInf(p.Width, 0) || p.Width <= 0 {
		p.Width = 0
	} else {
		p.Width = math.Round(math.Max(vtMinW, math.Min(p.Width, vtMaxW)))
	}
	return p
}

// Sidebar geometry (chrome px).
const (
	vtMinW     = 160.0
	vtMaxW     = 480.0
	vtDefaultW = 240.0
	vtIconW    = 52.0 // collapsed: icons only
	vtRowH     = 34.0
	vtGroupH   = 30.0
	vtGroupIH  = 18.0 // group header in the icons-only mode
	vtPinW     = 44.0 // pinned grid cell
	vtPinH     = 36.0
	vtNewH     = 34.0
	vtTopPad   = 6.0
	vtIndent   = 12.0 // tabs of a group
	vtHandleW  = 5.0  // resize handle at the right edge
	vtDetachDX = 60.0 // drag this far right of the sidebar to detach the tab
	vtLineStep = 40.0 // wheel line (chrome px)

	vtExpandDelay = 400 * time.Millisecond
)

// vtabsWin is a window's sidebar state (UI goroutine).
type vtabsWin struct {
	loaded bool
	prefs  vtabsPrefs

	scroll float64 // list scroll offset (chrome px)
	follow bool    // bring the active tab into view at the next layout

	hover      string    // hit name under the pointer
	inside     bool      // the pointer is over the sidebar
	enteredAt  time.Time // when it entered (expand on hover)
	expanded   bool      // collapsed mode: shown expanded over the page
	press      vtPress
	drag       *vtDrag
	resizeFrom float64 // width at the start of a resize (pointer x at press in press.x)

	img      *image.RGBA // painted sidebar (device px)
	theme    *Theme      // theme of img
	dirty    bool
	paintDur time.Duration // last paint (measurement, tests)
}

type vtPress struct {
	on     bool
	name   string // hit name at the press ("middle:" prefix: middle button)
	t      *tab
	x, y   float64 // window chrome px
	resize bool
}

type vtDrag struct {
	t      *tab
	x, y   float64 // pointer, sidebar px
	grabDY float64 // pointer y minus the row's top at the start
	drop   vtDrop
	detach bool
}

// vtLoad reads the saved state once (after initSettings).
func (b *Browser) vtLoad() {
	if b.vt.loaded || b.set.prefs == nil {
		return
	}
	b.vt.loaded = true
	b.vt.prefs = parseVTabsPrefs(b.set.prefs.Extra(vtabsPrefsKey))
}

// vtReload re-reads the saved state after a preferences change (another
// window or about:settings changed it) and relayouts the page.
func (b *Browser) vtReload() {
	if b.set.prefs == nil {
		return
	}
	if ps := b.mainPrefs(); ps != nil && vtWriting(ps) {
		// our own writes are still landing: the store may hold an older
		// state of ours (collapsing right after turning the list on
		// flipped back for a while); the change of the last write comes
		// after it is done
		return
	}
	b.vtLoad()
	p := parseVTabsPrefs(b.set.prefs.Extra(vtabsPrefsKey))
	if p == b.vt.prefs {
		return
	}
	b.vtApply(p)
}

// vtApply switches to state p in this window (not saved).
func (b *Browser) vtApply(p vtabsPrefs) {
	oldW := b.vtabsDevW()
	b.vt.loaded = true
	b.vt.prefs = p
	b.vt.expanded = false
	b.vt.press, b.vt.drag = vtPress{}, nil
	b.vt.follow = true
	b.vt.dirty = true
	b.tx.follow = true
	if !p.On && strings.HasPrefix(b.acc.kfocus, "tabgroup") {
		b.acc.kfocus = ""
	}
	if b.vtabsDevW() != oldW {
		b.resizePage()
	}
	b.overlayChanged()
}

// vtSet changes the state of every window of the profile and saves it.
func (b *Browser) vtSet(p vtabsPrefs) {
	b.vtLoad()
	if p == b.vt.prefs {
		return
	}
	b.vtApply(p)
	b.vtSave()
}

// setVerticalTabs turns vertical tabs on or off.
func (b *Browser) setVerticalTabs(on bool) {
	b.vtLoad()
	p := b.vt.prefs
	p.On = on
	b.vtSet(p)
}

// vtToggleCollapsed switches between the full and the icons-only list.
func (b *Browser) vtToggleCollapsed() {
	b.vtLoad()
	p := b.vt.prefs
	p.Collapsed = !p.Collapsed
	b.vtSet(p)
}

// vtPersist writes the state off the UI goroutine (the preferences file
// is written synchronously); writes are ordered, the newest wins.
var vtWrites struct {
	sync.Mutex
	pending map[*profile.PrefStore][]byte
	running map[*profile.PrefStore]bool
}

// vtWriting reports whether writes to ps are queued or in progress.
func vtWriting(ps *profile.PrefStore) bool {
	vtWrites.Lock()
	defer vtWrites.Unlock()
	return vtWrites.running[ps]
}

func vtPersist(ps *profile.PrefStore, raw []byte) {
	vtWrites.Lock()
	if vtWrites.pending == nil {
		vtWrites.pending = map[*profile.PrefStore][]byte{}
		vtWrites.running = map[*profile.PrefStore]bool{}
	}
	vtWrites.pending[ps] = raw
	if vtWrites.running[ps] {
		vtWrites.Unlock()
		return
	}
	vtWrites.running[ps] = true
	vtWrites.Unlock()
	go func() {
		for {
			vtWrites.Lock()
			raw, ok := vtWrites.pending[ps]
			if !ok {
				delete(vtWrites.running, ps)
				vtWrites.Unlock()
				return
			}
			delete(vtWrites.pending, ps)
			vtWrites.Unlock()
			_ = ps.SetExtra(vtabsPrefsKey, raw)
		}
	}()
}

// ---------------------------------------------------------------------------
// Geometry

// vtabsOn reports whether this window shows the sidebar.
func (b *Browser) vtabsOn() bool {
	b.vtLoad()
	return b.vt.prefs.On && b.chromeShown() && !b.phoneLayout()
}

// vtFullW is the expanded width (chrome px): the saved width, at most
// half the window.
func (b *Browser) vtFullW() float64 {
	w := b.vt.prefs.Width
	if w <= 0 {
		w = vtDefaultW
	}
	lim := math.Max(vtIconW, math.Min(vtMaxW, b.uiW()*0.5))
	return math.Round(math.Max(math.Min(w, lim), math.Min(vtMinW, lim)))
}

// vtabsW is the width the sidebar takes from the page (chrome px; 0 when
// off). The expanded-on-hover list covers the page instead.
func (b *Browser) vtabsW() float64 {
	if !b.vtabsOn() {
		return 0
	}
	if b.vt.prefs.Collapsed {
		return vtIconW
	}
	return b.vtFullW()
}

// vtabsDevW is vtabsW in device px.
func (b *Browser) vtabsDevW() int {
	w := b.vtabsW()
	if w <= 0 {
		return 0
	}
	return int(math.Round(w * b.scale))
}

// vtShownDevW is the painted width (device px): wider than vtabsDevW
// while the collapsed list is expanded on hover.
func (b *Browser) vtShownDevW() int {
	w := b.vtabsDevW()
	if w > 0 && b.vt.prefs.Collapsed && b.vt.expanded {
		return max(w, int(math.Round(b.vtFullW()*b.scale)))
	}
	return w
}

// vtabsDev is the sidebar's window rectangle (device px).
func (b *Browser) vtabsDev() image.Rectangle {
	w := b.vtShownDevW()
	if w <= 0 || b.h <= b.ch {
		return image.Rectangle{}
	}
	return image.Rect(0, b.ch, w, b.h)
}

// pageX is the page frame's left edge in the window (device px).
func (b *Browser) pageX() int { return b.vtabsDevW() }

// pageOrigin is the window position (device px) of the page frame's
// origin: page coordinates + pageOrigin = window coordinates.
func (b *Browser) pageOrigin() image.Point { return image.Pt(b.pageX(), b.ch) }

// vtTop is the sidebar's top in window chrome px.
func (b *Browser) vtTop() float64 { return float64(b.ch) / b.scale }

// ---------------------------------------------------------------------------
// Layout

type vtItemKind uint8

const (
	vtKindTab vtItemKind = iota
	vtKindGroup
	vtKindNew
)

// vtItem is a row of the list: a tab (pinned ones are grid cells), a
// group header or the new tab button.
type vtItem struct {
	kind vtItemKind
	i    int       // tab index (tab), index of the group's first tab (group)
	g    *tabGroup // the row's group (tab rows: the tab's group)
	r    geom.Rect // sidebar px, content coordinates (view y = y - scroll)
}

type vtLayout struct {
	w, h      float64 // painted size (chrome px)
	icons     bool    // icons only
	np        int     // pinned tabs: the first np items
	items     []vtItem
	pinBottom float64 // bottom of the pinned grid (0: none)
	contentH  float64
	maxScroll float64
	scroll    float64
}

// vtLayout lays the list out, clamps the scroll offset and brings the
// active tab into view after a tab switch.
func (b *Browser) vtLayout() vtLayout {
	var L vtLayout
	dw := b.vtShownDevW()
	if dw <= 0 {
		return L
	}
	L.w = float64(dw) / b.scale
	L.h = math.Max(0, float64(b.h-b.ch)/b.scale)
	L.icons = b.vt.prefs.Collapsed && !b.vt.expanded
	L.items = make([]vtItem, 0, len(b.tabs)+8)
	y := vtTopPad
	// pinned grid
	cols := 1
	if !L.icons {
		cols = max(1, int((L.w-8)/vtPinW))
	}
	cw := (L.w - 8) / float64(cols)
	for i, t := range b.tabs {
		if !t.x.pinned {
			break
		}
		c, r := L.np%cols, L.np/cols
		L.items = append(L.items, vtItem{kind: vtKindTab, i: i, r: geom.RectXYWH(4+float64(c)*cw, y+float64(r)*vtPinH, cw-2, vtPinH-2)})
		L.np++
	}
	if L.np > 0 {
		y += float64((L.np+cols-1)/cols) * vtPinH
		L.pinBottom = y
		y += 7 // separator
	}
	var cur *tabGroup
	for i := L.np; i < len(b.tabs); i++ {
		t := b.tabs[i]
		g := t.x.group
		if g != nil && g != cur {
			h := vtGroupH
			if L.icons {
				h = vtGroupIH
			}
			L.items = append(L.items, vtItem{kind: vtKindGroup, i: i, g: g, r: geom.RectXYWH(4, y, L.w-8, h-2)})
			y += h
		}
		cur = g
		if g != nil && g.collapsed {
			continue
		}
		x0 := 4.0
		if g != nil && !L.icons {
			x0 = vtIndent
		}
		L.items = append(L.items, vtItem{kind: vtKindTab, i: i, g: g, r: geom.RectXYWH(x0, y, L.w-4-x0, vtRowH-2)})
		y += vtRowH
	}
	y += 2
	L.items = append(L.items, vtItem{kind: vtKindNew, i: -1, r: geom.RectXYWH(4, y, L.w-8, vtNewH-2)})
	y += vtNewH
	L.contentH = y + vtTopPad
	L.maxScroll = math.Max(0, L.contentH-L.h)
	if b.vt.follow {
		b.vt.follow = false
		if it, ok := L.tabItem(b.active); ok {
			b.vtReveal(&L, it.r)
		}
	}
	b.vt.scroll = math.Max(0, math.Min(b.vt.scroll, L.maxScroll))
	L.scroll = b.vt.scroll
	return L
}

// vtReveal scrolls content rectangle r into view.
func (b *Browser) vtReveal(L *vtLayout, r geom.Rect) {
	if r.Min.Y-4 < b.vt.scroll {
		b.vt.scroll = r.Min.Y - 4
	} else if r.Max.Y+4 > b.vt.scroll+L.h {
		b.vt.scroll = r.Max.Y + 4 - L.h
	}
	b.vt.scroll = math.Max(0, math.Min(b.vt.scroll, L.maxScroll))
	L.scroll = b.vt.scroll
}

// tabItem returns the row of tab index i (false: hidden in a collapsed
// group).
func (L *vtLayout) tabItem(i int) (vtItem, bool) {
	for _, it := range L.items {
		if it.kind == vtKindTab && it.i == i {
			return it, true
		}
	}
	return vtItem{}, false
}

// view converts a content rectangle to sidebar px.
func (L *vtLayout) view(r geom.Rect) geom.Rect { return r.Translate(0, -L.scroll) }

// visible reports whether content rectangle r is (partly) in view.
func (L *vtLayout) visible(r geom.Rect) bool {
	return r.Max.Y > L.scroll && r.Min.Y < L.scroll+L.h
}

// vtCloseShown reports whether a tab row shows its close button: rows
// with titles, when hovered or active.
func (b *Browser) vtCloseShown(L *vtLayout, it vtItem) bool {
	if L.icons || it.kind != vtKindTab || b.tabs[it.i].x.pinned {
		return false
	}
	return it.i == b.active || b.vt.hover == "vtab"+strconv.Itoa(it.i) ||
		b.vt.hover == "vclose"+strconv.Itoa(it.i) || b.vt.hover == "vaudio"+strconv.Itoa(it.i)
}

// vtCloseRect is the close button of row r.
func vtCloseRect(r geom.Rect) geom.Rect {
	return geom.RectXYWH(r.Max.X-24, r.Min.Y+(r.H()-16)/2, 16, 16)
}

// vtAudioRect is the audio indicator of row r: left of the close button,
// or at the icon's corner for icon cells.
func vtAudioRect(r geom.Rect, icon bool) geom.Rect {
	if icon {
		return geom.RectXYWH(r.Min.X+r.W()/2+2, r.Min.Y+r.H()/2, 12, 12)
	}
	return geom.RectXYWH(r.Max.X-48, r.Min.Y+(r.H()-14)/2, 18, 14)
}

// vtIconCell reports whether tab row it is drawn as an icon only.
func (L *vtLayout) iconCell(b *Browser, it vtItem) bool {
	return L.icons || b.tabs[it.i].x.pinned
}

func (b *Browser) vtResizable() bool { return b.vtabsOn() && !b.vt.prefs.Collapsed }

// vtHit names the element at pt (sidebar px): vtab%d, vclose%d,
// vaudio%d, vgroup%d (first tab of the group), vnew, vresize; "" for the
// background.
func (b *Browser) vtHit(L *vtLayout, pt geom.Point) string {
	if pt.X < 0 || pt.X >= L.w || pt.Y < 0 || pt.Y >= L.h {
		return ""
	}
	if b.vtResizable() && pt.X >= L.w-vtHandleW {
		return "vresize"
	}
	cp := geom.Pt(pt.X, pt.Y+L.scroll)
	for _, it := range L.items {
		if !it.r.Contains(cp) {
			continue
		}
		switch it.kind {
		case vtKindGroup:
			return "vgroup" + strconv.Itoa(it.i)
		case vtKindNew:
			return "vnew"
		}
		if it.i < 0 || it.i >= len(b.tabs) {
			return ""
		}
		t := b.tabs[it.i]
		icon := L.iconCell(b, it)
		s := strconv.Itoa(it.i)
		if !icon && vtCloseRect(it.r).Inset(-3, -3, -3, -3).Contains(cp) {
			return "vclose" + s
		}
		if b.tabAudioShown(t) && vtAudioRect(it.r, icon).Inset(-2, -2, -2, -2).Contains(cp) {
			return "vaudio" + s
		}
		return "vtab" + s
	}
	return ""
}

// vtTabOf returns the tab of a vtab/vclose/vaudio hit name.
func (b *Browser) vtTabOf(name string) *tab {
	for _, p := range []string{"vtab", "vclose", "vaudio"} {
		if i, ok := hitIndex(name, p); ok && i >= 0 && i < len(b.tabs) {
			return b.tabs[i]
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Mouse

// vtabsMouse handles pointer events over the sidebar and drags that
// started there; true if consumed.
func (b *Browser) vtabsMouse(e platform.MouseEvent) bool {
	if !b.vtabsOn() || b.tabOverlayOpen() {
		return false
	}
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	if b.vt.press.on {
		b.vtPressMouse(e, x, y)
		return true
	}
	if b.pressBtn != "" && e.Kind != platform.MouseDown && (e.Buttons != 0 || e.Kind == platform.MouseUp) {
		return false // a button held elsewhere (page, toolbar) keeps going there
	}
	dev := b.vtabsDev()
	in := e.Kind != platform.MouseLeave && image.Pt(e.X, e.Y).In(dev)
	if !in {
		b.vtLeave()
		return false
	}
	if !b.vt.inside {
		b.vt.inside, b.vt.enteredAt = true, time.Now()
	}
	if t := b.cur(); b.inPage && t != nil {
		t.page.SendInput(platform.MouseEvent{X: e.X - b.pageX(), Y: e.Y - b.ch, Kind: platform.MouseLeave, Mods: e.Mods})
	}
	b.inPage = false
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	L := b.vtLayout()
	pt := geom.Pt(x, y-b.vtTop())
	hit := b.vtHit(&L, pt)
	b.vtSetHover(hit)
	cur := platform.CursorDefault
	if hit == "vresize" {
		cur = platform.CursorEWResize
	}
	if cur != b.cursor {
		b.cursor = cur
		b.win.SetCursor(cur)
	}
	if e.Kind != platform.MouseDown {
		return true
	}
	b.chromeFocusMouse(e)
	if b.addrFocus {
		b.blurAddress()
	}
	switch e.Button {
	case platform.ButtonRight:
		switch {
		case b.vtTabOf(hit) != nil:
			b.openTabMenu(b.vtTabOf(hit), x, y)
		case strings.HasPrefix(hit, "vgroup"):
			if i, ok := hitIndex(hit, "vgroup"); ok && i < len(b.tabs) && b.tabs[i].x.group != nil {
				b.openGroupEditor(b.tabs[i].x.group, L.w+4)
			}
		default:
			b.openStripMenu(x, y)
		}
		return true
	case platform.ButtonLeft, platform.ButtonMiddle:
	default:
		return true
	}
	t := b.vtTabOf(hit)
	if e.Button == platform.ButtonLeft && strings.HasPrefix(hit, "vtab") && t != nil {
		if i := b.tabIndex(t); i != b.active && i >= 0 {
			b.switchTab(i)
		}
	}
	name := hit
	if e.Button == platform.ButtonMiddle {
		name = "middle:" + hit
	}
	b.vt.press = vtPress{on: true, name: name, t: t, x: x, y: y,
		resize: hit == "vresize" && e.Button == platform.ButtonLeft}
	if b.vt.press.resize {
		b.vt.resizeFrom = b.vtFullW()
	}
	b.pressBtn = "vtabs"
	return true
}

// vtLeave runs when the pointer leaves the sidebar.
func (b *Browser) vtLeave() {
	if !b.vt.inside && b.vt.hover == "" && !b.vt.expanded {
		return
	}
	b.vt.inside = false
	b.vtSetHover("")
	b.vtCollapseHover()
}

// vtCollapseHover ends the expanded-on-hover state.
func (b *Browser) vtCollapseHover() {
	if b.vt.expanded {
		b.vt.expanded = false
		b.dirtyPg = true // the page under the expanded list
		b.vt.dirty, b.dirtyCh = true, true
	}
}

func (b *Browser) vtSetHover(h string) {
	if h != b.vt.hover {
		b.vt.hover = h
		b.vt.dirty, b.dirtyCh = true, true
	}
}

// vtPressMouse follows a press that started in the sidebar: a resize, a
// tab drag, or a click released over the same element.
func (b *Browser) vtPressMouse(e platform.MouseEvent, x, y float64) {
	ps := &b.vt.press
	switch e.Kind {
	case platform.MouseMove:
		switch {
		case ps.resize:
			p := b.vt.prefs
			p.Width = math.Round(math.Max(vtMinW, math.Min(b.vt.resizeFrom+x-ps.x, vtMaxW)))
			if p.Width != b.vt.prefs.Width {
				b.vt.prefs = p
				b.resizePage()
				b.vt.dirty = true
			}
		case b.vt.drag == nil && ps.t != nil && e.Buttons&platform.ButtonsLeft != 0 && !strings.HasPrefix(ps.name, "middle:") &&
			math.Hypot(x-ps.x, y-ps.y) >= dragSlop:
			b.vtStartDrag(ps.t, ps.y)
		}
		if b.vt.drag != nil {
			b.vtDragTo(x, y)
		}
	case platform.MouseUp:
		press := *ps
		b.vt.press = vtPress{}
		b.pressBtn = ""
		if press.resize {
			b.vtSave() // the live updates were not saved
			return
		}
		if b.vt.drag != nil {
			b.vtEndDrag(x, y)
			return
		}
		L := b.vtLayout()
		name := b.vtHit(&L, geom.Pt(x, y-b.vtTop()))
		if mid, ok := strings.CutPrefix(press.name, "middle:"); ok {
			if e.Button == platform.ButtonMiddle && name == mid && strings.HasPrefix(name, "vtab") {
				if t := b.vtTabOf(name); t != nil {
					b.closeTab(b.tabIndex(t))
				}
			}
			return
		}
		if e.Button != platform.ButtonLeft || name != press.name {
			return
		}
		b.vtClick(name)
	case platform.MouseLeave:
	}
}

// vtSave saves this window's state (other windows follow it).
func (b *Browser) vtSave() {
	if ps := b.mainPrefs(); ps != nil { // jsbutton.go: the regular profile's, from a private window too
		if raw, err := json.Marshal(b.vt.prefs); err == nil {
			vtPersist(ps, raw)
		}
	}
}

// vtClick runs the click action of a sidebar element.
func (b *Browser) vtClick(name string) {
	switch {
	case name == "vnew":
		b.openNewTab() // newtab.go
	case strings.HasPrefix(name, "vclose"):
		if t := b.vtTabOf(name); t != nil {
			b.closeTab(b.tabIndex(t))
		}
	case strings.HasPrefix(name, "vaudio"):
		if t := b.vtTabOf(name); t != nil {
			b.toggleTabMute(t)
		}
	case strings.HasPrefix(name, "vgroup"):
		if i, ok := hitIndex(name, "vgroup"); ok && i >= 0 && i < len(b.tabs) && b.tabs[i].x.group != nil {
			b.toggleGroupCollapsed(b.tabs[i].x.group)
		}
	}
	b.vt.dirty, b.dirtyCh = true, true
}

// vtabsWheel scrolls the list under the pointer; true if consumed.
func (b *Browser) vtabsWheel(e platform.WheelEvent) bool {
	if !b.vtabsOn() || b.tabOverlayOpen() || !image.Pt(e.X, e.Y).In(b.vtabsDev()) {
		return false
	}
	if e.Mods.Ctrl() || accelMods(e.Mods) {
		return true // no zoom over the sidebar
	}
	L := b.vtLayout()
	d := e.DY
	if d == 0 {
		d = e.DX
	}
	switch e.DeltaMode {
	case platform.DeltaLine:
		d *= vtLineStep
	case platform.DeltaPage:
		d *= math.Max(vtRowH, L.h-vtRowH)
	default:
		d /= b.scale
	}
	if math.IsNaN(d) || math.IsInf(d, 0) {
		return true
	}
	if s := math.Max(0, math.Min(b.vt.scroll+d, L.maxScroll)); s != b.vt.scroll {
		b.vt.scroll = s
		b.vt.dirty, b.dirtyCh = true, true
	}
	return true
}

// vtabsTick runs on the UI ticker: the collapsed list expands after the
// pointer rested on it for vtExpandDelay.
func (b *Browser) vtabsTick() {
	if !b.vtabsOn() || !b.vt.prefs.Collapsed || b.vt.expanded || !b.vt.inside || b.vt.press.on {
		return
	}
	if time.Since(b.vt.enteredAt) >= vtExpandDelay {
		b.vt.expanded = true
		b.vt.dirty, b.dirtyCh = true, true
	}
}

// ---------------------------------------------------------------------------
// Drag to reorder, into and out of groups, to pin, to detach

// vtDrop is where a dragged tab would go.
type vtDrop struct {
	ok   bool
	to   int       // insertion index in b.tabs (dragged tab still in place)
	g    *tabGroup // group to join (nil: none)
	pin  bool      // into the pinned grid
	mark geom.Rect // insertion mark (content coordinates)
}

func (b *Browser) vtStartDrag(t *tab, py float64) {
	L := b.vtLayout()
	i := b.tabIndex(t)
	it, ok := L.tabItem(i)
	if !ok {
		return
	}
	top := b.vtTop() + L.view(it.r).Min.Y
	b.vt.drag = &vtDrag{t: t, grabDY: py - top}
	b.vt.dirty, b.dirtyCh = true, true
}

func (b *Browser) vtDragTo(x, y float64) {
	d := b.vt.drag
	if b.tabIndex(d.t) < 0 {
		b.vt.drag = nil
		return
	}
	L := b.vtLayout()
	d.x, d.y = x, y-b.vtTop()
	// autoscroll near the ends
	if d.y < 12 && b.vt.scroll > 0 {
		b.vt.scroll = math.Max(0, b.vt.scroll-12)
	} else if d.y > L.h-12 && b.vt.scroll < L.maxScroll {
		b.vt.scroll = math.Min(L.maxScroll, b.vt.scroll+12)
	}
	L.scroll = b.vt.scroll
	detach := x > L.w+vtDetachDX && b.canOpenWindows() && len(b.tabs) > 1
	if detach != d.detach {
		d.detach = detach
		if detach {
			b.tx.drag = &tabDrag{t: d.t, grabDX: 24, detach: true} // tabs_overlay.go: the ghost
		} else {
			b.tx.drag = nil
		}
		b.overlayChanged()
	}
	d.drop = b.vtDropAt(&L, d.t, geom.Pt(d.x, d.y))
	b.vt.dirty, b.dirtyCh = true, true
}

func (b *Browser) vtEndDrag(x, y float64) {
	d := b.vt.drag
	b.vt.drag = nil
	if b.tx.drag != nil {
		b.tx.drag = nil
		b.overlayChanged()
	}
	b.vt.dirty, b.dirtyCh = true, true
	if b.tabIndex(d.t) < 0 {
		return
	}
	if d.detach {
		if len(b.tabs) > 1 {
			b.moveTabToNewWindow(d.t)
		}
		return
	}
	b.vtApplyDrop(d.t, d.drop)
}

// vtDropAt computes where tab t goes when dropped at pt (sidebar px).
// Over the pinned grid it is pinned at the cell under the pointer;
// over the list it goes between the rows around the pointer, joining the
// group of the row whose half it is over (the lower half of a group
// header joins that group at its top, or at its end when collapsed).
func (b *Browser) vtDropAt(L *vtLayout, t *tab, pt geom.Point) vtDrop {
	cy := pt.Y + L.scroll
	np := L.np
	if np > 0 && cy < L.pinBottom+3 {
		k := np
		for j := 0; j < np; j++ {
			r := L.items[j].r
			if cy < r.Min.Y || cy < r.Max.Y+2 && pt.X < r.Min.X+r.W()/2 {
				k = j
				break
			}
		}
		var mark geom.Rect
		if k < np {
			r := L.items[k].r
			mark = geom.RectXYWH(r.Min.X-2, r.Min.Y+4, 2, r.H()-8)
		} else {
			r := L.items[np-1].r
			mark = geom.RectXYWH(r.Max.X, r.Min.Y+4, 2, r.H()-8)
		}
		return vtDrop{ok: true, to: L.items[min(k, np-1)].i + boolInt(k >= np), pin: true, mark: mark}
	}
	var prev, before *vtItem
	for k := np; k < len(L.items); k++ {
		it := &L.items[k]
		if it.kind == vtKindNew {
			break
		}
		if it.r.Min.Y+it.r.H()/2 > cy {
			before = it
			break
		}
		prev = it
	}
	d := vtDrop{ok: true, to: len(b.tabs)}
	if before != nil {
		d.to = before.i
	}
	lower := prev != nil && cy < prev.r.Max.Y+2
	switch {
	case lower && prev.kind == vtKindTab:
		d.g = prev.g
	case lower && prev.kind == vtKindGroup:
		d.g = prev.g
		if prev.g.collapsed {
			d.to = prev.i
			for d.to < len(b.tabs) && b.tabs[d.to].x.group == prev.g {
				d.to++
			}
		}
	case before != nil && before.kind == vtKindTab:
		d.g = before.g
	}
	d.to = max(d.to, b.pinnedCount())
	my := vtTopPad
	switch {
	case before != nil && !(lower && prev.kind == vtKindGroup && prev.g.collapsed):
		my = before.r.Min.Y - 1
	case prev != nil:
		my = prev.r.Max.Y + 1
	}
	mx := 4.0
	if d.g != nil && !L.icons {
		mx = vtIndent
	}
	d.mark = geom.RectXYWH(mx, my-1, L.w-4-mx, 2)
	return d
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// vtApplyDrop moves t as drop d says and restores the order invariants.
func (b *Browser) vtApplyDrop(t *tab, d vtDrop) {
	from := b.tabIndex(t)
	if from < 0 || !d.ok {
		return
	}
	cur := b.cur()
	to := d.to
	if to > from {
		to--
	}
	rest := append(append(make([]*tab, 0, len(b.tabs)), b.tabs[:from]...), b.tabs[from+1:]...)
	np := b.pinnedCountIn(rest)
	if d.pin {
		t.x.pinned, t.x.group = true, nil
		to = min(to, np)
	} else {
		t.x.pinned = false
		to = max(to, np)
		t.x.group = d.g
		if d.g != nil && d.g.collapsed && t == cur {
			d.g.collapsed = false
		}
	}
	to = max(0, min(to, len(rest)))
	b.tabs = append(append(append(make([]*tab, 0, len(b.tabs)), rest[:to]...), t), rest[to:]...)
	if i := b.tabIndex(cur); i >= 0 {
		b.active = i
	}
	b.fixTabOrder()
	b.vt.dirty = true
}

// ---------------------------------------------------------------------------
// Keyboard (focus.go): the list's items are the tab strip's focus items

// vtFocusItems lists the sidebar's keyboard focus items in order: tabs
// (tab%d), group headers (tabgroup%d), new tab; then tab search (top
// row).
func (b *Browser) vtFocusItems() []string {
	L := b.vtLayout()
	out := make([]string, 0, len(L.items)+1)
	for _, it := range L.items {
		switch it.kind {
		case vtKindTab:
			out = append(out, "tab"+strconv.Itoa(it.i))
		case vtKindGroup:
			out = append(out, "tabgroup"+strconv.Itoa(it.i))
		case vtKindNew:
			out = append(out, "newtab")
		}
	}
	return append(out, "tabsearch")
}

// vtItemFor returns the row of a focus item name.
func (b *Browser) vtItemFor(L *vtLayout, name string) (vtItem, bool) {
	for _, it := range L.items {
		switch {
		case it.kind == vtKindTab && name == "tab"+strconv.Itoa(it.i),
			it.kind == vtKindGroup && name == "tabgroup"+strconv.Itoa(it.i),
			it.kind == vtKindNew && name == "newtab":
			return it, true
		}
	}
	return vtItem{}, false
}

// vtabsFocusKey handles the keys of a focused sidebar item that the
// chrome focus code does not (Up/Down, Left/Right on a group header,
// Delete); true if consumed. Key-downs only.
func (b *Browser) vtabsFocusKey(e platform.KeyEvent, focus string) bool {
	if !b.vtabsOn() || !isStripItem(focus) {
		return false
	}
	m := e.Mods
	if m.Ctrl() || m.Alt() || m.Meta() {
		return false
	}
	switch e.Key {
	case "ArrowUp", "ArrowDown":
		dir := 1
		if e.Key == "ArrowUp" {
			dir = -1
		}
		b.arrowMove(dir)
	case "ArrowLeft", "ArrowRight":
		i, ok := hitIndex(focus, "tabgroup")
		if !ok || i < 0 || i >= len(b.tabs) || b.tabs[i].x.group == nil {
			return false
		}
		if g := b.tabs[i].x.group; g.collapsed == (e.Key == "ArrowRight") {
			b.toggleGroupCollapsed(g)
		}
	case "Delete":
		i, ok := hitIndex(focus, "tab")
		if !ok || i < 0 || i >= len(b.tabs) {
			return false
		}
		b.closeTab(i)
		if !b.itemValid(focus) {
			b.acc.kfocus = "tab" + strconv.Itoa(b.active)
		}
	default:
		return false
	}
	L := b.vtLayout()
	if it, ok := b.vtItemFor(&L, b.acc.kfocus); ok {
		b.vtReveal(&L, it.r)
	}
	b.vt.dirty, b.dirtyCh = true, true
	return true
}

// vtActivate runs a sidebar-only focus item (Enter/Space, accessibility
// default action).
func (b *Browser) vtActivate(name string) {
	if i, ok := hitIndex(name, "tabgroup"); ok && i >= 0 && i < len(b.tabs) && b.tabs[i].x.group != nil {
		b.toggleGroupCollapsed(b.tabs[i].x.group)
		if !b.itemValid(name) {
			b.acc.kfocus = "tab" + strconv.Itoa(b.active)
		}
		b.vt.dirty, b.dirtyCh = true, true
	}
}

// vtEditorX is the x of the group editor opened from the sidebar.
func (b *Browser) vtEditorX() float64 { return float64(b.vtShownDevW())/b.scale + 4 }

// vtEditorY is the top of the group editor of g: next to its header.
func (b *Browser) vtEditorY(g *tabGroup) float64 {
	L := b.vtLayout()
	for _, it := range L.items {
		if it.kind == vtKindGroup && it.g == g {
			return math.Max(b.vtTop(), b.vtTop()+L.view(it.r).Min.Y)
		}
	}
	return b.vtTop() + 4
}
