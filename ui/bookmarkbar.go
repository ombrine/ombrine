package ui

import (
	"image"
	"math"
	"net/url"
	"strings"

	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The bookmarks bar under the toolbar (Ctrl+Shift+B, Prefs.ShowBookmarksBar):
// the contents of the "Bookmarks bar" folder as buttons with favicons;
// folders open cascading menus; what does not fit goes to the overflow
// chevron (»); "Other bookmarks" sits at the right end. Right click opens
// a context menu (open, open in new tab, edit, delete, add folder, show
// the bar). Buttons can be dragged to reorder them or dropped onto a
// folder.

const (
	barH        = 30.0
	barItemMaxW = 170.0
	barChevronW = 26.0
	barDragMin  = 5 // device px before a press turns into a drag
)

type barItem struct {
	bm   profile.Bookmark
	rect geom.Rect // chrome px
}

type barState struct {
	gen     uint64 // bookmarks generation of the layout
	w       float64
	items   []barItem          // shown buttons
	over    []profile.Bookmark // overflow (chevron menu)
	chevron geom.Rect
	other   geom.Rect // "Other bookmarks" button (empty: none)
	hover   int       // hovered item (-1), -2 chevron, -3 other
	press   int
	pressX  int
	pressY  int
}

// bmDrag is a bookmark being dragged on the bar.
type bmDrag struct {
	pending bool // pressed on a button, not yet moved far enough
	active  bool
	id      int64
	x0, y0  int
	x, y    float64 // pointer (chrome px)
	label   string
	// drop target
	into  int64 // folder under the pointer (0: none)
	index int   // insertion index in the bar folder (-1: none)
}

func (b *Browser) barShown() bool { return b.fx.barOn && b.chromeShown() && !b.phoneLayout() }

// barRect is the bar in chrome px.
func (b *Browser) barRect() geom.Rect { return geom.RectXYWH(0, chromeH, b.uiW(), barH) }

func (b *Browser) toggleBookmarksBar() {
	on := !b.fx.barOn
	if ps := b.mainPrefs(); ps != nil { // jsbutton.go: the regular profile's, private windows follow
		if err := ps.Update(func(p *profile.Prefs) { p.ShowBookmarksBar = on }); err == nil {
			// the subscription applies it; apply now too (no-op later)
			b.setBarShown(on)
			return
		}
	}
	b.setBarShown(on)
}

func (b *Browser) setBarShown(on bool) {
	if on == b.fx.barOn {
		return
	}
	b.fx.barOn = on
	b.fx.bar.gen = 0
	b.updateChromeHeight()
	b.resizePage()
	b.fxDirty()
}

func (b *Browser) bookmarks() *profile.Bookmarks {
	if b.prof == nil {
		return nil
	}
	return b.prof.Bookmarks()
}

// layoutBar recomputes the bar's buttons when the bookmarks or the window
// width changed.
func (b *Browser) layoutBar(p *painter) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	st := &b.fx.bar
	gen := bm.Gen()
	if st.gen == gen && st.w == b.uiW() && st.items != nil {
		return
	}
	st.gen, st.w = gen, b.uiW()
	st.items, st.over = st.items[:0], nil
	if st.items == nil {
		st.items = []barItem{}
	}
	br := b.barRect()
	right := br.Max.X - 8
	st.other = geom.Rect{}
	if others := bm.Children(profile.OtherFolderID); len(others) > 0 {
		w := 18 + 6 + p.measure(i18n.T("bookmarkbar.other", "Other bookmarks")) + 16
		st.other = geom.RectXYWH(right-w, br.Min.Y+3, w, br.H()-6)
		right = st.other.Min.X - 6
	}
	kids := bm.Children(profile.BarFolderID)
	x := br.Min.X + 8
	for i, k := range kids {
		w := math.Min(barItemMaxW, 10+16+p.measure(barLabel(k))+12)
		if barLabel(k) == "" {
			w = 10 + 16 + 10
		}
		limit := right
		if i < len(kids)-1 {
			limit = right - barChevronW - 4
		}
		if x+w > limit {
			st.over = kids[i:]
			break
		}
		st.items = append(st.items, barItem{bm: k, rect: geom.RectXYWH(x, br.Min.Y+3, w, br.H()-6)})
		x += w + 2
	}
	st.chevron = geom.Rect{}
	if len(st.over) > 0 {
		st.chevron = geom.RectXYWH(right-barChevronW, br.Min.Y+3, barChevronW, br.H()-6)
	}
}

// barLabel is a bookmark's button text (Chrome shows no text for bookmarks
// without a title... we show the host instead).
func barLabel(bm profile.Bookmark) string {
	t := strings.TrimSpace(bm.Title)
	if t == "" && !bm.Folder {
		if u, err := url.Parse(bm.URL); err == nil && u.Host != "" {
			return u.Host
		}
		return clipRunes(bm.URL, 40)
	}
	return clipRunes(t, 200)
}

// paintBookmarkBar draws the bar (called from paintChrome).
func (b *Browser) paintBookmarkBar(p *painter) {
	if !b.barShown() {
		return
	}
	br := b.barRect()
	p.rect(br, colToolbar)
	p.rect(geom.RectXYWH(0, br.Max.Y-1, br.W(), 1), colBorder)
	b.layoutBar(p)
	st := &b.fx.bar
	if len(st.items) == 0 && len(st.over) == 0 {
		msg := i18n.T("bookmarkbar.empty_hint", "For quick access, place your bookmarks here on the bookmarks bar.")
		if b.prof != nil {
			p.text(msg, br.Min.X+12, p.baseline(br.Min.Y, br.H()), br.W()-24-st.other.W(), colTextDim)
		}
	}
	for i, it := range st.items {
		if st.hover == i || b.fx.drag.active && b.fx.drag.into == it.bm.ID {
			p.round(it.rect, 6, colHover)
		}
		ic, g := b.bookmarkIcon(it.bm)
		b.paintIcon(p, ic, g, it.rect.Min.X+8, it.rect.Min.Y+(it.rect.H()-16)/2)
		if lbl := barLabel(it.bm); lbl != "" {
			x := it.rect.Min.X + 8 + 16 + 6
			p.text(lbl, x, p.baseline(it.rect.Min.Y, it.rect.H()), it.rect.Max.X-x-6, colText)
		}
	}
	if !st.chevron.Empty() {
		if st.hover == -2 {
			p.round(st.chevron, 6, colHover)
		}
		cx, cy := st.chevron.Min.X+st.chevron.W()/2, st.chevron.Min.Y+st.chevron.H()/2
		for _, dx := range []float64{-3, 2} {
			p.line(cx+dx-2, cy-4, cx+dx+2, cy, 1.5, colIcon)
			p.line(cx+dx+2, cy, cx+dx-2, cy+4, 1.5, colIcon)
		}
	}
	if !st.other.Empty() {
		if st.hover == -3 {
			p.round(st.other, 6, colHover)
		}
		b.paintIcon(p, nil, glyphFolder, st.other.Min.X+8, st.other.Min.Y+(st.other.H()-16)/2)
		p.text(i18n.T("bookmarkbar.other", "Other bookmarks"), st.other.Min.X+30, p.baseline(st.other.Min.Y, st.other.H()), st.other.W()-34, colText)
	}
	// drop marker
	if d := &b.fx.drag; d.active && d.index >= 0 && d.into == 0 {
		x := br.Min.X + 6
		if d.index < len(st.items) {
			x = st.items[d.index].rect.Min.X - 1.5
		} else if len(st.items) > 0 {
			x = st.items[len(st.items)-1].rect.Max.X + 0.5
		}
		p.rect(geom.RectXYWH(x-1, br.Min.Y+4, 2, br.H()-8), colFocus)
	}
}

// barHit returns the item index under pt (-1 none, -2 chevron, -3 other).
func (b *Browser) barHit(pt geom.Point) int {
	st := &b.fx.bar
	for i, it := range st.items {
		if it.rect.Contains(pt) {
			return i
		}
	}
	if st.chevron.Contains(pt) {
		return -2
	}
	if st.other.Contains(pt) {
		return -3
	}
	return -1
}

// barMouse handles the mouse over the bar. True if consumed.
func (b *Browser) barMouse(e platform.MouseEvent) bool {
	if !b.barShown() {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	st := &b.fx.bar
	in := b.barRect().Contains(pt) && e.Kind != platform.MouseLeave
	if b.pressBtn != "" && b.pressBtn != "bar" {
		in = false // a press that started elsewhere (page, address bar)
	}
	hit := -1
	if in {
		hit = b.barHit(pt)
	}
	if hit != st.hover {
		st.hover = hit
		b.dirtyCh = true
	}
	if !in {
		return false
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if b.addrFocus {
			b.blurAddress()
		}
		b.pressBtn = "bar"
		st.press, st.pressX, st.pressY = hit, e.X, e.Y
		switch {
		case e.Button == platform.ButtonRight:
			b.pressBtn = ""
			b.barContextMenu(hit, pt)
		case e.Button == platform.ButtonLeft && hit >= 0:
			if st.items[hit].bm.Folder {
				// folders open on press, like menus
				b.openFolderMenu(st.items[hit].bm.ID, st.items[hit].rect)
			} else {
				b.fx.drag = bmDrag{pending: true, id: st.items[hit].bm.ID, x0: e.X, y0: e.Y, label: barLabel(st.items[hit].bm)}
			}
		case e.Button == platform.ButtonLeft && hit == -2:
			b.openMenu(b.bookmarkEntries(st.over), st.chevron, false, false)
		case e.Button == platform.ButtonLeft && hit == -3:
			b.openFolderMenu(profile.OtherFolderID, st.other)
		}
	case platform.MouseUp:
		pressed := st.press
		b.pressBtn = ""
		st.press = -1
		if hit != pressed || hit < 0 {
			return true
		}
		it := st.items[hit].bm
		if it.Folder {
			return true
		}
		newTab := e.Button == platform.ButtonMiddle || e.Button == platform.ButtonLeft && accelMods(e.Mods)
		if e.Button == platform.ButtonLeft || e.Button == platform.ButtonMiddle {
			b.openBookmark(it.ID, newTab)
		}
	}
	return true
}

// openBookmark opens a bookmark in the current tab or a new one.
func (b *Browser) openBookmark(id int64, newTab bool) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	x, ok := bm.Get(id)
	if !ok || x.Folder || x.URL == "" {
		return
	}
	t := b.cur()
	if newTab || t == nil {
		cur := b.active
		var nt *tab
		if b.curPrivate() {
			b.withPrivateTab(func() { nt = b.newTab("") })
		} else {
			nt = b.newTab("")
		}
		if nt == nil {
			return
		}
		if newTab && cur >= 0 && cur < len(b.tabs) {
			b.switchTab(cur) // background tab, like a middle click
		}
		b.setAddrOptimistic(nt, x.URL)
		b.userAction(nt).Navigate(x.URL)
		return
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.setAddrOptimistic(t, x.URL)
	b.userAction(t).Navigate(x.URL)
}

// bookmarkEntries builds menu rows for bookmarks (folders cascade).
func (b *Browser) bookmarkEntries(list []profile.Bookmark) []menuEntry {
	var out []menuEntry
	for _, x := range list {
		x := x
		e := menuEntry{label: barLabel(x), bmID: x.ID}
		e.ctx = func(cx, cy float64) { b.bookmarkContextMenu(x.ID, geom.RectXYWH(cx, cy, 1, 1)) }
		if x.Folder {
			e.glyph = glyphFolder
			id := x.ID
			e.sub = func() []menuEntry { return b.folderEntries(id) }
		} else {
			e.icon, e.glyph = b.bookmarkIcon(x)
			id := x.ID
			e.act = func() { b.openBookmark(id, false) }
		}
		out = append(out, e)
	}
	return out
}

// folderEntries lists a folder's contents plus "Open all in new tabs".
func (b *Browser) folderEntries(id int64) []menuEntry {
	bm := b.bookmarks()
	if bm == nil {
		return nil
	}
	kids := bm.Children(id)
	out := b.bookmarkEntries(kids)
	n := 0
	for _, k := range kids {
		if !k.Folder {
			n++
		}
	}
	if n > 1 {
		out = append(out, menuEntry{sep: true}, menuEntry{label: i18n.T("bookmarkbar.open_all_n", "Open all ({n}) in new tabs", "n", n), act: func() { b.openAll(id) }})
	}
	return out
}

func (b *Browser) openFolderMenu(id int64, anchor geom.Rect) {
	entries := b.folderEntries(id)
	if len(entries) == 0 {
		entries = []menuEntry{{label: i18n.T("bookmarkbar.empty", "(empty)"), disabled: true}}
	}
	b.openMenu(entries, anchor, false, false)
}

// openAll opens a folder's bookmarks in new tabs (at most 20 at once).
func (b *Browser) openAll(id int64) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	n := 0
	priv := b.curPrivate()
	for _, k := range bm.Children(id) {
		if k.Folder || n >= 20 {
			continue
		}
		var t *tab
		if priv {
			b.withPrivateTab(func() { t = b.newTab("") })
		} else {
			t = b.newTab("")
		}
		if t == nil {
			return
		}
		b.setAddrOptimistic(t, k.URL)
		b.userAction(t).Navigate(k.URL)
		n++
	}
}

// barContextMenu opens the context menu of bar item hit (or the bar).
func (b *Browser) barContextMenu(hit int, pt geom.Point) {
	st := &b.fx.bar
	anchor := geom.RectXYWH(pt.X, pt.Y, 1, 1)
	if hit >= 0 {
		b.bookmarkContextMenu(st.items[hit].bm.ID, anchor)
		return
	}
	b.openMenu(b.barGeneralEntries(profile.BarFolderID), anchor, false, false)
}

func (b *Browser) barGeneralEntries(parent int64) []menuEntry {
	return []menuEntry{
		{label: i18n.T("bookmarkbar.add_page", "Add page…"), disabled: b.cur() == nil || !bookmarkable(b.cur().url), act: func() { b.addCurrentPageTo(parent) }},
		{label: i18n.T("bookmarkbar.add_folder", "Add folder…"), act: func() { b.addFolderIn(parent) }},
		{sep: true},
		{label: i18n.T("bookmarkbar.manager", "Bookmark manager"), hint: accelLabel(true, "O"), act: func() { b.openInternal("about:bookmarks") }},
		{label: barToggleLabel(b.fx.barOn), hint: accelLabel(true, "B"), act: b.toggleBookmarksBar},
	}
}

func barToggleLabel(on bool) string {
	if on {
		return i18n.T("bookmarkbar.hide_bar", "Hide bookmarks bar")
	}
	return i18n.T("bookmarkbar.show_bar", "Show bookmarks bar")
}

// bookmarkContextMenu is the context menu of a bookmark or folder.
func (b *Browser) bookmarkContextMenu(id int64, anchor geom.Rect) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	x, ok := bm.Get(id)
	if !ok {
		return
	}
	var entries []menuEntry
	if x.Folder {
		entries = append(entries,
			menuEntry{label: i18n.T("bookmarkbar.open_all", "Open all in new tabs"), act: func() { b.openAll(id) }},
			menuEntry{sep: true},
			menuEntry{label: i18n.T("bookmarkbar.rename", "Rename…"), act: func() { b.openEditor(id, false, true) }},
			menuEntry{label: i18n.T("common.delete", "Delete"), act: func() { bm.Remove(id); b.dirtyCh = true }},
		)
	} else {
		entries = append(entries,
			menuEntry{label: i18n.T("common.open", "Open"), act: func() { b.openBookmark(id, false) }},
			menuEntry{label: i18n.T("bookmarkbar.open_new_tab", "Open in new tab"), act: func() { b.openBookmark(id, true) }},
			menuEntry{sep: true},
			menuEntry{label: i18n.T("bookmarkbar.edit", "Edit…"), act: func() { b.openEditor(id, false, true) }},
			menuEntry{label: i18n.T("bookmarkbar.copy_link", "Copy link"), disabled: b.clip == nil, act: func() { _ = b.clip.WriteClipboard(x.URL) }},
			menuEntry{label: i18n.T("common.delete", "Delete"), act: func() { bm.Remove(id); b.dirtyCh = true }},
		)
	}
	parent := x.Parent
	if x.Folder {
		parent = x.ID
	}
	entries = append(entries, menuEntry{sep: true})
	entries = append(entries, b.barGeneralEntries(parent)...)
	b.openMenu(entries, anchor, false, false)
}

// addCurrentPageTo bookmarks the current page in folder parent and opens
// the editor.
func (b *Browser) addCurrentPageTo(parent int64) {
	t := b.cur()
	bm := b.bookmarks()
	if t == nil || bm == nil || !bookmarkable(t.url) {
		return
	}
	title := t.title
	if title == "" {
		title = t.url
	}
	x, err := bm.AddIn(parent, -1, t.url, title)
	if err != nil {
		return
	}
	b.openEditor(x.ID, true, true)
}

// addFolderIn creates "New folder" in parent and opens its editor.
func (b *Browser) addFolderIn(parent int64) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	f, err := bm.AddFolder(parent, -1, i18n.T("bookmarkbar.new_folder", "New folder"))
	if err != nil {
		return
	}
	b.openEditor(f.ID, true, true)
}

// ---------------------------------------------------------------------------
// Drag and drop

// maybeStartMenuDrag starts dragging a bookmark out of a menu.
func (b *Browser) maybeStartMenuDrag(e platform.MouseEvent, id int64) {
	pr := b.fx.press
	if absDist(pr.x, pr.y, e.X, e.Y) < barDragMin*b.scale || !b.barShown() {
		return
	}
	bm := b.bookmarks()
	x, ok := bm.Get(id)
	if !ok {
		return
	}
	b.closeMenus()
	b.fx.drag = bmDrag{active: true, id: id, x0: pr.x, y0: pr.y, label: barLabel(x), index: -1}
	b.pressBtn = "bar"
	b.dragMouse(e)
}

// dragMouse tracks a bookmark drag. True if consumed.
func (b *Browser) dragMouse(e platform.MouseEvent) bool {
	d := &b.fx.drag
	pt := b.devPt(e.X, e.Y)
	switch e.Kind {
	case platform.MouseMove:
		if d.pending && e.Buttons&platform.ButtonsLeft != 0 && absDist(d.x0, d.y0, e.X, e.Y) >= barDragMin*b.scale {
			d.pending, d.active = false, true
			b.closeMenus()
		}
		if !d.active {
			return false
		}
		d.x, d.y = pt.X, pt.Y
		d.into, d.index = 0, -1
		if b.barRect().Inset(0, -12, 0, -12).Contains(pt) {
			st := &b.fx.bar
			d.index = len(st.items)
			for i, it := range st.items {
				if it.bm.ID == d.id {
					continue
				}
				mid := it.rect.Min.X + it.rect.W()/2
				if it.bm.Folder && math.Abs(pt.X-mid) < it.rect.W()/4 && !b.isAncestor(d.id, it.bm.ID) {
					d.into, d.index = it.bm.ID, -1
					break
				}
				if pt.X < mid {
					d.index = i
					break
				}
			}
		}
		b.fxDirty()
		return true
	case platform.MouseUp:
		was := d.active
		drop := *d
		*d = bmDrag{}
		if !was {
			return false
		}
		b.pressBtn = ""
		b.fx.bar.press = -1
		b.dropBookmark(drop)
		b.fxDirty()
		return true
	case platform.MouseDown:
		*d = bmDrag{}
	}
	return d.active
}

// isAncestor reports whether bookmark a is folder b or one of its
// ancestors (dropping a into b would create a cycle).
func (b *Browser) isAncestor(a, f int64) bool {
	bm := b.bookmarks()
	for n := 0; f != 0 && n <= profile.MaxBookmarkDepth+1; n++ {
		if f == a {
			return true
		}
		x, ok := bm.Get(f)
		if !ok {
			return false
		}
		f = x.Parent
	}
	return false
}

// dropBookmark moves the dragged bookmark to its drop target.
func (b *Browser) dropBookmark(d bmDrag) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	if d.into != 0 {
		_ = bm.Move(d.id, d.into, -1)
		b.dirtyCh = true
		return
	}
	if d.index < 0 {
		return
	}
	// the index counts the bar's shown items; convert to an index among
	// the bar folder's children without the dragged one
	idx := 0
	for i, it := range b.fx.bar.items {
		if i >= d.index {
			break
		}
		if it.bm.ID != d.id {
			idx++
		}
	}
	_ = bm.Move(d.id, profile.BarFolderID, idx)
	b.dirtyCh = true
}

func (b *Browser) dragRect() (geom.Rect, bool) {
	d := &b.fx.drag
	if !d.active {
		return geom.Rect{}, false
	}
	return geom.RectXYWH(d.x+8, d.y+6, 180, 24), true
}

// paintDrag draws the dragged bookmark's label under the pointer.
func (b *Browser) paintDrag(p *painter) {
	r, ok := b.dragRect()
	if !ok {
		return
	}
	p.round(r, 5, colGhost)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 5, 1, colPopupLine)
	p.text(b.fx.drag.label, r.Min.X+8, p.baseline(r.Min.Y, r.H()), r.W()-16, colText)
}

// ---------------------------------------------------------------------------
// Favicons

// favOrigin returns scheme://host[:port] of u ("" for URLs without host).
func favOrigin(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" || (p.Scheme != "http" && p.Scheme != "https") {
		return ""
	}
	return strings.ToLower(p.Scheme + "://" + p.Host)
}

// rememberFavicon stores a page's favicon for its origin (OnFavicon).
func (b *Browser) rememberFavicon(pageURL string, img image.Image) {
	o := favOrigin(pageURL)
	if o == "" || img == nil || b.prof == nil {
		return
	}
	ib := img.Bounds()
	if ib.Empty() || ib.Dx() > 4096 || ib.Dy() > 4096 {
		return
	}
	dst := image.NewRGBA(image.Rect(0, 0, profile.FaviconSize, profile.FaviconSize))
	c := gfx.NewCanvas(dst)
	c.DrawImage(img, geom.RectXYWH(float64(ib.Min.X), float64(ib.Min.Y), float64(ib.Dx()), float64(ib.Dy())),
		geom.RectXYWH(0, 0, profile.FaviconSize, profile.FaviconSize), true)
	b.prof.Favicons().Put(o, dst.Pix)
	if b.fx.icons != nil {
		b.fx.icons[o] = dst
	}
}

// iconFor returns the favicon known for u's origin (nil: none).
func (b *Browser) iconFor(u string) image.Image {
	o := favOrigin(u)
	if o == "" {
		return nil
	}
	if b.fx.icons == nil {
		b.fx.icons = map[string]image.Image{}
	}
	if b.prof != nil {
		if g := b.prof.Favicons().Gen(); g != b.fx.iconsGen {
			// another window stored icons: drop cached misses
			for k, v := range b.fx.icons {
				if v == nil {
					delete(b.fx.icons, k)
				}
			}
			b.fx.iconsGen = g
		}
	}
	if ic, ok := b.fx.icons[o]; ok {
		return ic
	}
	var ic image.Image
	if b.prof != nil {
		if pix := b.prof.Favicons().Get(o); pix != nil {
			img := image.NewRGBA(image.Rect(0, 0, profile.FaviconSize, profile.FaviconSize))
			copy(img.Pix, pix)
			ic = img
		}
	}
	if len(b.fx.icons) > 2*profile.MaxFavicons {
		clear(b.fx.icons)
	}
	b.fx.icons[o] = ic
	return ic
}

// bookmarkIcon returns a bookmark's favicon or glyph.
func (b *Browser) bookmarkIcon(x profile.Bookmark) (image.Image, glyph) {
	if x.Folder {
		return nil, glyphFolder
	}
	if ic := b.iconFor(x.URL); ic != nil {
		return ic, glyphNone
	}
	return nil, glyphPage
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
