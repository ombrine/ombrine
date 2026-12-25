package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The tab strip: pinned tabs (icon only) on the left, then the other
// tabs with group chips; tabs shrink down to stripMinW like Chromium's,
// and when even that does not fit the unpinned part scrolls (wheel over
// the strip; the active tab is kept in view). A tab search button
// (Ctrl+Shift+A, tabsearch.go) sits at the right end.

const (
	stripX0   = 8.0
	pinnedW   = 40.0
	stripMinW = 40.0
	plusW     = 32.0
	searchW   = 28.0
	chipPad   = 8.0
	chipGap   = 4.0
	dragSlop  = 6.0  // chrome px before a press becomes a drag
	detachDY  = 40.0 // drag this far below the strip to detach the tab
	// a tab narrower than this shows no title (icon only)
	titleMinW = 60.0
)

type groupChip struct {
	g     *tabGroup
	first int // index of the group's first tab
	r     geom.Rect
}

type stripLayout struct {
	tabs      []geom.Rect // per tab index; empty: hidden (collapsed group)
	chips     []groupChip
	plus      geom.Rect
	search    geom.Rect
	area      geom.Rect // visible part of the unpinned (scrolling) region
	overflow  bool
	maxScroll float64
	tabW      float64
}

// layoutStrip computes the tab strip geometry (chrome px). It clamps the
// scroll offset and, after a tab switch, scrolls the active tab into
// view.
func (b *Browser) layoutStrip() stripLayout {
	var L stripLayout
	n := len(b.tabs)
	L.tabs = make([]geom.Rect, n)
	w := b.uiW()
	L.search = geom.RectXYWH(w-8-searchW-b.csdControlsW(), 4, searchW, tabH-8)
	right := L.search.Min.X - 4
	if b.csdOn() && w >= 420 {
		right -= csdDragGap
	}
	p := b.painter(nil)
	x := stripX0
	np := 0
	for i, t := range b.tabs {
		if !t.x.pinned {
			break
		}
		L.tabs[i] = geom.RectXYWH(x, 4, pinnedW-2, tabH-4)
		x += pinnedW
		np++
	}
	unX := x
	// unpinned: chips + tabs
	chipsW, visible := 0.0, 0
	var chips []groupChip
	for i := np; i < n; i++ {
		t := b.tabs[i]
		if g := t.x.group; g != nil && (i == np || b.tabs[i-1].x.group != g) {
			cw := 16.0
			if g.title != "" {
				cw = math.Min(p.measure(g.title), 120) + 2*chipPad
			}
			chips = append(chips, groupChip{g: g, first: i, r: geom.RectXYWH(0, 6, cw, tabH-10)})
			chipsW += cw + chipGap
		}
		if t.x.group == nil || !t.x.group.collapsed {
			visible++
		}
	}
	avail := right - plusW - unX
	tw := tabMaxW
	if visible > 0 && (avail-chipsW)/float64(visible) < tw {
		tw = math.Max(stripMinW, (avail-chipsW)/float64(visible))
	}
	L.tabW = tw
	content := chipsW + float64(visible)*tw
	areaW := math.Max(0, right-plusW-unX)
	L.overflow = content > areaW+0.5
	if !L.overflow {
		b.tx.scroll = 0
		areaW = content
	}
	L.maxScroll = math.Max(0, content-areaW)
	L.area = geom.RectXYWH(unX, 0, areaW, tabH)
	// positions relative to the scrolling origin
	pos := make([]float64, n)
	cx, ci := 0.0, 0
	for i := np; i < n; i++ {
		t := b.tabs[i]
		if ci < len(chips) && chips[ci].first == i {
			chips[ci].r = geom.RectXYWH(cx, chips[ci].r.Min.Y, chips[ci].r.W(), chips[ci].r.H())
			cx += chips[ci].r.W() + chipGap
			ci++
		}
		pos[i] = cx
		if t.x.group == nil || !t.x.group.collapsed {
			cx += tw
		} else {
			pos[i] = -1
		}
	}
	if b.tx.follow {
		b.tx.follow = false
		if a := b.active; a >= np && a < n && pos[a] >= 0 && L.overflow {
			if pos[a] < b.tx.scroll {
				b.tx.scroll = pos[a]
			} else if pos[a]+tw > b.tx.scroll+areaW {
				b.tx.scroll = pos[a] + tw - areaW
			}
		}
	}
	b.tx.scroll = math.Max(0, math.Min(b.tx.scroll, L.maxScroll))
	off := unX - b.tx.scroll
	for i := np; i < n; i++ {
		if pos[i] >= 0 {
			L.tabs[i] = geom.RectXYWH(off+pos[i], 4, tw-2, tabH-4)
		}
	}
	for i := range chips {
		chips[i].r = chips[i].r.Translate(off, 0)
	}
	L.chips = chips
	if L.overflow {
		L.plus = geom.RectXYWH(right-plusW+4, 6, 24, tabH-10)
	} else {
		L.plus = geom.RectXYWH(unX+content+4, 6, 24, tabH-10)
	}
	return L
}

// tabRects returns the tab rectangles (empty: hidden in a collapsed
// group) and the new-tab button (chrome px).
func (b *Browser) tabRects() ([]geom.Rect, geom.Rect) {
	L := b.layoutStrip()
	return L.tabs, L.plus
}

// tabCloseRect is the close button of tab rect r.
func tabCloseRect(r geom.Rect) geom.Rect {
	if r.W() < titleMinW { // narrow active tab: only the close button, centred
		return geom.RectXYWH(r.Min.X+(r.W()-12)/2, r.Min.Y+(r.H()-12)/2, 12, 12)
	}
	return geom.RectXYWH(r.Max.X-20, r.Min.Y+(r.H()-12)/2, 12, 12)
}

// tabAudioRect is the audio indicator of tab rect r (left of the close
// button; pinned tabs: bottom-right corner of the icon).
func (b *Browser) tabAudioRect(t *tab, r geom.Rect, showClose bool) geom.Rect {
	if t.x.pinned {
		return geom.RectXYWH(r.Min.X+r.W()/2+2, r.Min.Y+r.H()/2, 12, 12)
	}
	x := r.Max.X - 22
	if showClose {
		x -= 18
	}
	return geom.RectXYWH(x, r.Min.Y+(r.H()-14)/2, 16, 14)
}

func (b *Browser) tabShowsClose(i int, r geom.Rect) bool {
	t := b.tabs[i]
	return !t.x.pinned && (r.W() >= titleMinW || i == b.active)
}

// stripHit returns the hit name of point pt (chrome px) in the tab strip:
// tab%d, close%d, audio%d, chip%d (index of the group's first tab),
// newtab, tabsearch; "" for none.
func (b *Browser) stripHit(pt geom.Point) string {
	if pt.Y >= tabH || pt.Y < 0 {
		return ""
	}
	if n := b.csdButtonHit(pt); n != "" {
		return n // csd.go: minimize, maximize/restore, close
	}
	if b.vtabsOn() {
		return b.vtTitleHit(pt) // vtabs_paint.go: the top row of vertical tabs
	}
	L := b.layoutStrip()
	if L.search.Contains(pt) {
		return "tabsearch"
	}
	if L.plus.Contains(pt) {
		return "newtab"
	}
	inArea := func(r geom.Rect) bool { return pt.X >= L.area.Min.X && pt.X < L.area.Max.X }
	for _, c := range L.chips {
		if inArea(c.r) && c.r.Contains(pt) {
			return "chip" + strconv.Itoa(c.first)
		}
	}
	for i, r := range L.tabs {
		if r.Empty() || !r.Contains(pt) {
			continue
		}
		t := b.tabs[i]
		if !t.x.pinned && !inArea(r) {
			continue
		}
		show := b.tabShowsClose(i, r)
		if show && tabCloseRect(r).Inset(-3, -3, -3, -3).Contains(pt) {
			return "close" + strconv.Itoa(i)
		}
		if b.tabAudioShown(t) && b.tabAudioRect(t, r, show).Inset(-2, -2, -2, -2).Contains(pt) && (t.x.pinned || r.W() >= titleMinW) {
			return "audio" + strconv.Itoa(i)
		}
		return "tab" + strconv.Itoa(i)
	}
	return ""
}

// hitTab returns the tab index of a tab%d, close%d or audio%d hit name.
func hitTab(name string) (int, bool) {
	for _, p := range []string{"tab", "close", "audio"} {
		if i, ok := hitIndex(name, p); ok {
			return i, true
		}
	}
	return 0, false
}

// hitIndex parses the index of a hit name with the given prefix.
func hitIndex(name, prefix string) (int, bool) {
	if !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	i, err := strconv.Atoi(name[len(prefix):])
	return i, err == nil
}

// ---------------------------------------------------------------------------
// Mouse

// tabMouse handles mouse events for the tab strip and the tab overlays
// (menus, tab search, group editor) ahead of handleMouse; true if
// consumed.
func (b *Browser) tabMouse(e platform.MouseEvent, inPage bool) bool {
	x, y := float64(e.X)/b.scale, float64(e.Y)/b.scale
	if b.tabOverlayOpen() {
		return b.overlayMouse(e, x, y)
	}
	if b.tx.press.on {
		return b.pressMouse(e, x, y)
	}
	if b.pressBtn == "page" || b.pressBtn == "addr" {
		return false
	}
	inStrip := b.chromeShown() && !b.phoneLayout() && !inPage && y < tabH && e.Kind != platform.MouseLeave
	if !inStrip {
		if b.tx.hoverTab != nil || b.tx.cardTab != nil {
			b.tx.hoverTab, b.tx.cardTab = nil, nil
			b.tx.ovDirty = true
		}
		return false
	}
	name := b.stripHit(geom.Pt(x, y))
	if name != b.hoverBtn {
		b.hoverBtn = name
		b.dirtyCh = true
	}
	b.updateCursor()
	b.trackHover(name)
	switch e.Kind {
	case platform.MouseDown:
		b.tx.cardTab, b.tx.hoverTab = nil, nil
		b.tx.ovDirty = true
		if b.addrFocus && name != "" {
			b.blurAddress()
		}
		b.stripDown(e, name, x, y)
	case platform.MouseUp:
		b.pressBtn = ""
	}
	return true
}

func (b *Browser) stripDown(e platform.MouseEvent, name string, x, y float64) {
	if name == "" && b.csdDragAreaDown(e, x, y) {
		return // csd.go: move, double-click maximize, compositor window menu
	}
	if name != "" {
		b.frame.lastClickAt = time.Time{}
	}
	i, isTab := hitIndex(name, "tab")
	switch e.Button {
	case platform.ButtonRight:
		k, onTab := hitTab(name)
		switch {
		case onTab:
			if k >= 0 && k < len(b.tabs) {
				b.openTabMenu(b.tabs[k], x, y)
			}
		case strings.HasPrefix(name, "chip"):
			if k, ok := hitIndex(name, "chip"); ok && k < len(b.tabs) && b.tabs[k].x.group != nil {
				b.openGroupEditor(b.tabs[k].x.group, x)
			}
		case name == "" || name == "vtoggle":
			b.openStripMenu(x, y) // vtabs_settings.go
		}
		return
	case platform.ButtonLeft, platform.ButtonMiddle:
	default:
		return
	}
	if isTab && e.Button == platform.ButtonLeft && i < len(b.tabs) {
		if i != b.active {
			b.switchTab(i)
		}
	}
	var t *tab
	if k, ok := hitTab(name); ok && k < len(b.tabs) {
		t = b.tabs[k]
	}
	b.tx.press = pressState{on: true, x: x, y: y, tab: t, name: name}
	b.pressBtn = "strip"
	if e.Button == platform.ButtonMiddle {
		b.tx.press.name = "middle:" + name
	}
}

// pressMouse follows a press that started on the tab strip: a drag of a
// tab, or a click released over the same element.
func (b *Browser) pressMouse(e platform.MouseEvent, x, y float64) bool {
	ps := &b.tx.press
	switch e.Kind {
	case platform.MouseMove:
		if b.tx.drag == nil && ps.tab != nil && e.Buttons&platform.ButtonsLeft != 0 && !strings.HasPrefix(ps.name, "middle:") &&
			math.Hypot(x-ps.x, y-ps.y) >= dragSlop {
			b.startDrag(ps.tab, ps.x)
		}
		if b.tx.drag != nil {
			b.dragTo(x, y)
		}
		return true
	case platform.MouseUp:
		press := *ps
		b.tx.press = pressState{}
		b.pressBtn = ""
		if b.tx.drag != nil {
			b.endDrag(x, y)
			return true
		}
		name := b.stripHit(geom.Pt(x, y))
		if !b.chromeShown() || y >= tabH {
			name = ""
		}
		if mid, ok := strings.CutPrefix(press.name, "middle:"); ok {
			if e.Button == platform.ButtonMiddle && name == mid {
				if i, ok := hitIndex(name, "tab"); ok {
					b.closeTabAsk(i)
				}
			}
			return true
		}
		if e.Button != platform.ButtonLeft || name != press.name {
			return true
		}
		b.stripClick(name)
		b.dirtyCh = true
		return true
	case platform.MouseLeave:
		return true
	}
	return true
}

// stripClick runs the click action of a tab-strip element.
func (b *Browser) stripClick(name string) {
	switch {
	case name == "newtab":
		b.openNewTab() // newtab.go
	case name == "tabsearch":
		b.openTabSearch()
	case name == "vtoggle":
		b.vtToggleCollapsed() // vtabs.go
	case name == "winmin":
		if b.frame.wf != nil {
			b.frame.wf.Minimize()
		}
	case name == "winmax":
		if b.frame.wf != nil {
			b.frame.wf.SetMaximized(!b.frame.state.Maximized)
		}
	case name == "winclose":
		b.closeWindowAsk()
	case strings.HasPrefix(name, "close"):
		if i, ok := hitIndex(name, "close"); ok {
			b.closeTabAsk(i)
		}
	case strings.HasPrefix(name, "audio"):
		if i, ok := hitIndex(name, "audio"); ok && i < len(b.tabs) {
			b.toggleTabMute(b.tabs[i])
		}
	case strings.HasPrefix(name, "chip"):
		if i, ok := hitIndex(name, "chip"); ok && i < len(b.tabs) && b.tabs[i].x.group != nil {
			b.toggleGroupCollapsed(b.tabs[i].x.group)
		}
	}
}

// tabWheel scrolls an overflowing tab strip; true if consumed.
func (b *Browser) tabWheel(e platform.WheelEvent) bool {
	if b.tabOverlayOpen() {
		return b.overlayWheel(e)
	}
	y := float64(e.Y) / b.scale
	if !b.chromeShown() || y >= tabH || e.Y >= b.ch {
		return false
	}
	if b.vtabsOn() {
		return true // vtabs.go: nothing scrolls in the top row
	}
	L := b.layoutStrip()
	if !L.overflow {
		return true
	}
	d := e.DY
	if math.Abs(e.DX) > math.Abs(d) {
		d = e.DX
	}
	switch e.DeltaMode {
	case platform.DeltaLine:
		d *= 40
	case platform.DeltaPage:
		d *= L.area.W()
	default:
		d /= b.scale
	}
	b.tx.scroll = math.Max(0, math.Min(b.tx.scroll+d, L.maxScroll))
	b.dirtyCh = true
	return true
}

// ---------------------------------------------------------------------------
// Drag to reorder / detach

type tabDrag struct {
	t      *tab
	grabDX float64 // pointer x minus the tab's left edge at the start
	x      float64 // current left edge of the dragged tab (chrome px)
	detach bool    // dragged below the strip: release opens a new window
}

func (b *Browser) startDrag(t *tab, px float64) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	L := b.layoutStrip()
	r := L.tabs[i]
	b.tx.drag = &tabDrag{t: t, grabDX: px - r.Min.X, x: r.Min.X}
	b.hoverBtn = ""
	b.dirtyCh = true
}

func (b *Browser) dragTo(x, y float64) {
	d := b.tx.drag
	from := b.tabIndex(d.t)
	if from < 0 {
		b.tx.drag = nil
		return
	}
	d.x = x - d.grabDX
	detach := y > tabH+detachDY && b.canOpenWindows() && len(b.tabs) > 1
	if detach != d.detach {
		d.detach = detach
		b.tx.ovDirty = true
	}
	// target slot: the number of other tabs of the same region (pinned
	// or not) whose centre is left of the dragged tab's centre
	L := b.layoutStrip()
	c := d.x + L.tabs[from].W()/2
	lo := 0
	if !d.t.x.pinned {
		lo = b.pinnedCount()
	}
	k := 0
	for i := lo; i < len(b.tabs) && b.tabs[i].x.pinned == d.t.x.pinned; i++ {
		if i == from {
			continue
		}
		r := L.tabs[i]
		if r.Empty() { // collapsed group: its chip stands for its tabs
			for _, ch := range L.chips {
				if ch.g == b.tabs[i].x.group {
					r = ch.r
				}
			}
		}
		if r.Min.X+r.W()/2 < c {
			k++
		}
	}
	to := lo + k
	if to != from {
		b.moveTab(from, to)
	}
	b.dirtyCh = true
}

func (b *Browser) endDrag(x, y float64) {
	d := b.tx.drag
	b.tx.drag = nil
	b.dirtyCh = true
	b.tx.ovDirty = true
	if d.detach && y > tabH+detachDY && len(b.tabs) > 1 {
		b.moveTabToNewWindow(d.t)
	}
}

// ---------------------------------------------------------------------------
// Painting

// paintTabStrip draws the tab strip (paintChrome).
func (b *Browser) paintTabStrip(p *painter) {
	if b.vtabsOn() {
		b.paintVTitleRow(p) // vtabs_paint.go
		b.paintCSDControls(p)
		return
	}
	L := b.layoutStrip()
	drag := b.tx.drag
	clipped := false
	np := b.pinnedCount()
	for i, r := range L.tabs {
		if r.Empty() || (drag != nil && b.tabs[i] == drag.t) {
			continue
		}
		if i >= np && !clipped {
			p.c.Save()
			p.c.ClipRect(geom.RectXYWH(L.area.Min.X, 0, L.area.W(), chromeH))
			clipped = true
			b.paintGroupDecor(p, L)
		}
		b.paintTab(p, i, r)
	}
	if !clipped && len(L.chips) > 0 {
		p.c.Save()
		p.c.ClipRect(geom.RectXYWH(L.area.Min.X, 0, L.area.W(), chromeH))
		clipped = true
		b.paintGroupDecor(p, L)
	}
	if clipped {
		p.c.Restore()
	}
	if drag != nil {
		if i := b.tabIndex(drag.t); i >= 0 {
			r := L.tabs[i]
			if r.Empty() {
				r = geom.RectXYWH(drag.x, 4, L.tabW-2, tabH-4)
			}
			r = geom.RectXYWH(drag.x, r.Min.Y, r.W(), r.H())
			b.paintTab(p, i, r)
		}
	}
	if b.hoverBtn == "newtab" {
		p.round(L.plus, 6, colHover)
	}
	p.plus(L.plus.Min.X+12, L.plus.Min.Y+L.plus.H()/2, 5.5, 1.6, colIcon)
	if b.hoverBtn == "tabsearch" || b.tx.search != nil {
		p.round(L.search, 6, colHover)
	}
	// chevron
	cx, cy := L.search.Min.X+L.search.W()/2, L.search.Min.Y+L.search.H()/2
	p.line(cx-4.5, cy-2, cx, cy+2.5, 1.6, colIcon)
	p.line(cx, cy+2.5, cx+4.5, cy-2, 1.6, colIcon)
	if L.overflow {
		// fade marks at a scrolled edge
		if b.tx.scroll > 0 {
			p.rect(geom.RectXYWH(L.area.Min.X, 6, 1.5, tabH-12), colBorder)
		}
		if b.tx.scroll < L.maxScroll {
			p.rect(geom.RectXYWH(L.area.Max.X-1.5, 6, 1.5, tabH-12), colBorder)
		}
	}
	b.paintCSDControls(p)
}

// paintGroupDecor draws group chips and the coloured line under each
// group's tabs.
func (b *Browser) paintGroupDecor(p *painter, L stripLayout) {
	for _, c := range L.chips {
		col := groupColor(c.g.color)
		end := c.r.Max.X
		for i := c.first; i < len(b.tabs) && b.tabs[i].x.group == c.g; i++ {
			if r := L.tabs[i]; !r.Empty() {
				end = r.Max.X
			}
		}
		if !c.g.collapsed {
			p.rect(geom.RectXYWH(c.r.Min.X+4, tabH-2.5, end-c.r.Min.X-4, 2.5), col)
		}
		if c.g.title == "" {
			p.round(geom.RectXYWH(c.r.Min.X+2, c.r.Min.Y+c.r.H()/2-6, 12, 12), 6, col)
		} else {
			p.round(c.r, 6, col)
			tc := groupTextColor(c.g.color) // theme.go
			p.text(c.g.title, c.r.Min.X+chipPad, p.baseline(c.r.Min.Y, c.r.H()), c.r.W()-2*chipPad+1, tc)
		}
		if b.hoverBtn == "chip"+strconv.Itoa(c.first) {
			p.round(c.r.Inset(-2, -2, -2, -2), 7, colHover)
		}
	}
}

func (b *Browser) paintTab(p *painter, i int, r geom.Rect) {
	t := b.tabs[i]
	col := colTabIdle
	if i == b.active {
		col = colTabActive
	}
	var path gfx.Path
	path.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H()+6, gfx.CornerRadii{{X: 7, Y: 7}, {X: 7, Y: 7}, {}, {}})
	p.c.Fill(&path, gfx.NonZero, col)
	if b.hoverBtn == "tab"+strconv.Itoa(i) && i != b.active {
		p.round(r, 7, colHover)
	}
	if g := t.x.group; g != nil && i != b.active {
		p.rect(geom.RectXYWH(r.Min.X, tabH-2.5, r.W()+2, 2.5), groupColor(g.color))
	}
	if t.priv {
		p.round(geom.RectXYWH(r.Min.X+4, r.Min.Y, r.W()-8, 3), 1.5, themePrivate.Focus)
	}
	b.paintTabContainer(p, t, r) // containers.go: colour stripe
	showClose := b.tabShowsClose(i, r)
	// icon (a narrow active tab shows only its close button, as in
	// Chromium)
	ix := r.Min.X + 8
	if t.x.pinned || r.W() < titleMinW {
		ix = r.Min.X + (r.W()-16)/2
	}
	iy := r.Min.Y + (r.H()-16)/2
	disc := t.x.disc != nil && !t.x.disc.restored // a restored tab not loaded yet looks loaded (sessionrestore.go)
	if !t.x.pinned && r.W() < titleMinW && showClose {
		// no icon
	} else {
		b.paintTabIcon(p, t, ix, iy, disc)
	}
	b.paintTabCaptureBadge(p, t, ix, iy) // capturebar.go
	b.paintAgentTabMark(p, t, r)         // agent_ui.go
	audio := b.tabAudioShown(t)
	if !t.x.pinned && r.W() >= titleMinW {
		title := tabTitle(t)
		tx := ix + 22
		end := r.Max.X - 8
		if showClose {
			end = r.Max.X - 24
		}
		if audio {
			end -= 20
		}
		tc := gfx.Paint(colText)
		if disc {
			tc = colTextDim
		}
		p.text(title, tx, p.baseline(r.Min.Y, r.H()), end-tx, tc)
	}
	if audio && (t.x.pinned || r.W() >= titleMinW) {
		ar := b.tabAudioRect(t, r, showClose)
		if t.x.pinned {
			p.round(ar.Inset(-1, -1, -1, -1), 7, col)
		}
		if b.hoverBtn == "audio"+strconv.Itoa(i) {
			p.round(ar.Inset(-2, -2, -2, -2), 6, colHover)
		}
		p.speaker(ar, b.tabMuted(t), t.x.pinned)
	}
	if showClose {
		cr := tabCloseRect(r)
		if b.hoverBtn == "close"+strconv.Itoa(i) {
			p.round(cr.Inset(-3, -3, -3, -3), 8, colHover)
		}
		p.cross(cr.Min.X+6, cr.Min.Y+6, 3.5, 1.4, colTextDim)
	}
}

// paintTabIcon draws t's favicon (spinner while loading, globe without
// one) at ix, iy; a discarded tab's is faded and ringed (Chromium).
func (b *Browser) paintTabIcon(p *painter, t *tab, ix, iy float64, disc bool) {
	if disc {
		p.c.Save()
		p.c.SetGlobalAlpha(0.55)
	}
	switch {
	case t.loading && !disc:
		b.spinner(p, ix+6, iy+8, t.loadStart)
	case t.priv:
		paintPrivateGlyph(p, ix+8, iy+8, themePrivate.Focus)
	case t.icon != nil:
		ib := t.icon.Bounds()
		p.c.DrawImage(t.icon, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
			geom.RectXYWH(ix, iy, 16, 16), true)
	default:
		p.globe(ix+8, iy+8, colTextDim)
	}
	if disc {
		p.c.Restore()
		var ring gfx.Path
		ring.Arc(ix+8, iy+8, 10, 0, 2*math.Pi, false)
		p.c.Stroke(&ring, gfx.StrokeStyle{Width: 1, Dash: []float64{2, 2}}, colTextDim)
	}
}

// tabTitle is the text shown for t in the strip, menus and tab search.
func tabTitle(t *tab) string {
	title := t.title
	if title == "" {
		title = clipRunes(displayURL(t.url), maxTitleDisplay)
	}
	if title == "" || title == "New Tab" { // "New Tab": the placeholder title of a fresh tab (browser.go)
		title = newTabTitle()
	}
	return title
}

// newTabTitle is the title shown for a blank tab, in the UI language
// (tabs keep the English placeholder "New Tab" as their stored title).
func newTabTitle() string { return i18n.T("tabstrip.new_tab", "New Tab") }

// globe draws the default page icon.
func (p *painter) globe(cx, cy float64, paint gfx.Paint) {
	var c gfx.Path
	c.Circle(cx, cy, 6.5)
	p.c.Stroke(&c, gfx.StrokeStyle{Width: 1.3}, paint)
	var m gfx.Path
	m.EllipseShape(cx, cy, 2.8, 6.5)
	p.c.Stroke(&m, gfx.StrokeStyle{Width: 1.1}, paint)
	p.line(cx-6.5, cy, cx+6.5, cy, 1.1, paint)
}

// speaker draws the audio indicator in r: a speaker with sound waves, or
// struck through when muted.
func (p *painter) speaker(r geom.Rect, muted, small bool) {
	s := 1.0
	if small {
		s = 0.75
	}
	cx, cy := r.Min.X+r.W()/2-2*s, r.Min.Y+r.H()/2
	var body gfx.Path
	body.MoveTo(cx-5*s, cy-2.2*s)
	body.LineTo(cx-2.5*s, cy-2.2*s)
	body.LineTo(cx+1*s, cy-5.5*s)
	body.LineTo(cx+1*s, cy+5.5*s)
	body.LineTo(cx-2.5*s, cy+2.2*s)
	body.LineTo(cx-5*s, cy+2.2*s)
	body.Close()
	col := gfx.Paint(colIcon)
	p.c.Fill(&body, gfx.NonZero, col)
	if muted {
		p.line(cx+3.5*s, cy-3*s, cx+8.5*s, cy+3*s, 1.4*s, col)
		p.line(cx+3.5*s, cy+3*s, cx+8.5*s, cy-3*s, 1.4*s, col)
		return
	}
	for k, rad := range []float64{3.5, 6.5} {
		var w gfx.Path
		w.Arc(cx+1*s, cy, rad*s, -math.Pi/4, math.Pi/4, false)
		p.c.Stroke(&w, gfx.StrokeStyle{Width: (1.4 - 0.1*float64(k)) * s, Cap: gfx.RoundCap}, col)
	}
}

// hoverDelay is how long the pointer rests on a tab before its hover
// card shows; once a card is shown, moving to another tab shows its card
// at once.
const hoverDelay = 500 * time.Millisecond

// trackHover follows the hovered tab for hover cards (hovercard.go).
func (b *Browser) trackHover(name string) {
	var t *tab
	if i, ok := hitTab(name); ok && i < len(b.tabs) {
		t = b.tabs[i]
	}
	if t == b.tx.hoverTab {
		return
	}
	b.tx.hoverTab = t
	b.tx.hoverAt = time.Now()
	if t == nil {
		if b.tx.cardTab != nil {
			b.tx.cardTab = nil
			b.tx.ovDirty = true
		}
		return
	}
	if b.tx.cardTab != nil {
		b.tx.cardTab = t
		b.tx.ovDirty = true
	}
}

// stripDebug describes the strip layout (tests).
func (b *Browser) stripDebug() string {
	L := b.layoutStrip()
	var sb strings.Builder
	for i, r := range L.tabs {
		fmt.Fprintf(&sb, "%d:%.0f+%.0f ", i, r.Min.X, r.W())
	}
	return sb.String()
}
