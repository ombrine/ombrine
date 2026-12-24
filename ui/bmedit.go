package ui

import (
	"strings"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The bookmark editor: the bubble under the star ("Bookmark added" /
// "Edit bookmark": name and folder, Remove and Done, as in Chrome) and the
// same panel with a URL field for "Edit…" from a bookmark's context menu.
// Clicking the star (or Ctrl+D) on a page that is not bookmarked adds it
// to the last used folder and opens the bubble; on a bookmarked page it
// opens the bubble for its bookmark. Enter or Done saves; Escape closes
// (the bubble keeps the bookmark it added, the edit dialog discards
// changes); Remove deletes the bookmark.

const (
	edW     = 340.0
	edRowH  = 34.0
	edLabel = 64.0
)

type bmEditor struct {
	id       int64
	added    bool // opened by adding the bookmark ("Bookmark added")
	dialog   bool // context menu "Edit…" (URL field, Cancel/Save)
	isFolder bool
	name     textField
	url      textField
	folder   int64
	focus    int // index into controls()
	rect     geom.Rect
	hover    string
	press    string
	tab      *tab
	// labelW: the label column; btns: the left and right buttons
	// relative to the bottom-left corner. Both fit their translated
	// labels (openEditor, fitlayout.go).
	labelW float64
	btns   [2]geom.Rect
}

// starClicked implements the star button and Ctrl+D.
func (b *Browser) starClicked(keyboard bool) {
	t := b.cur()
	bm := b.bookmarks()
	if t == nil || bm == nil || !bookmarkable(t.url) {
		return
	}
	if b.fx.edit != nil && !keyboard {
		b.closeEditor(true)
		return
	}
	if x, ok := bm.Find(t.url); ok {
		b.openEditor(x.ID, false, false)
		return
	}
	title := t.title
	if title == "" {
		title = t.url
	}
	x, err := bm.Add(t.url, title)
	if err != nil {
		return
	}
	b.dirtyCh = true
	b.openEditor(x.ID, true, false)
}

// openEditor opens the editor for bookmark id: the star bubble, or the
// edit dialog (URL field) when dialog is set.
func (b *Browser) openEditor(id int64, added, dialog bool) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	x, ok := bm.Get(id)
	if !ok || x.Parent == 0 {
		return
	}
	b.closeMenus()
	b.closePopup()
	if b.addrFocus {
		b.blurAddress()
	}
	b.acc.kfocus = ""
	b.dirtyCh = true
	e := &bmEditor{id: id, added: added, dialog: dialog, isFolder: x.Folder, folder: x.Parent, tab: b.cur()}
	e.name.max, e.url.max = 1024, 8192
	e.name.set(x.Title)
	e.name.selectAll()
	e.url.set(x.URL)
	p := b.painter(nil)
	e.labelW = labelColW(p, e.fieldLabels(), edLabel, 8, (edW-32)/2)
	bs, bh := btnRowMin(p, []string{e.rightLabel(), e.leftLabel()}, []float64{80, 90}, 30, 12, 10, 8, 16, edW-16, 0)
	e.btns = [2]geom.Rect{bs[1].Translate(0, -14-bh), bs[0].Translate(0, -14-bh)}
	h := 46 + edRowH + 52 + bh - 30
	if !x.Folder {
		h += edRowH // folder row
		if dialog {
			h += edRowH // URL row
		}
	}
	if x.Folder && dialog {
		h += edRowH // folder row for folders too (move)
	}
	w := edW
	sr := b.toolbarAnchor("star") // toolbar_layout.go: the menu button while the star is not shown
	var r geom.Rect
	if dialog {
		r = geom.RectXYWH((b.uiW()-w)/2, b.chromeUIH()+40, w, h)
	} else {
		r = geom.RectXYWH(sr.Max.X-w+6, sr.Max.Y+6, w, h)
	}
	r = geom.RectXYWH(clampF(r.Min.X, 4, b.uiW()-w-4), clampF(r.Min.Y, 4, b.uiH()-h-4), w, h)
	e.rect = r
	b.fx.edit = e
	b.fxDirty()
}

func clampF(v, lo, hi float64) float64 {
	if hi < lo {
		return lo
	}
	return max(lo, min(v, hi))
}

// editor geometry
func (e *bmEditor) rows() (name, url, folder geom.Rect) {
	x0 := e.rect.Min.X + 16 + max(e.labelW, edLabel)
	w := e.rect.Max.X - 16 - x0
	y := e.rect.Min.Y + 46
	name = geom.RectXYWH(x0, y, w, edRowH-6)
	y += edRowH
	if e.dialog && !e.isFolder {
		url = geom.RectXYWH(x0, y, w, edRowH-6)
		y += edRowH
	}
	if !e.isFolder || e.dialog {
		folder = geom.RectXYWH(x0, y, w, edRowH-6)
	}
	return
}

func (e *bmEditor) buttons() (left, right geom.Rect) {
	if e.btns[1].Empty() { // not laid out
		y := e.rect.Max.Y - 44
		right = geom.RectXYWH(e.rect.Max.X-16-80, y, 80, 30)
		left = geom.RectXYWH(right.Min.X-10-90, y, 90, 30)
		return
	}
	x, y := e.rect.Min.X, e.rect.Max.Y
	return e.btns[0].Translate(x, y), e.btns[1].Translate(x, y)
}

// fieldLabels are the labels of the name, URL and folder rows.
func (e *bmEditor) fieldLabels() []string {
	return []string{i18n.T("bmedit.name", "Name"), i18n.T("bmedit.url", "URL"), i18n.T("bmedit.folder", "Folder")}
}

func (e *bmEditor) leftRemoves() bool { return e.added || !e.dialog }

func (e *bmEditor) leftLabel() string {
	if e.leftRemoves() {
		return i18n.T("common.remove", "Remove")
	}
	return i18n.T("common.cancel", "Cancel")
}

// bookmarkFolderDisplayName localizes the built-in root folders while keeping
// user-created folder titles verbatim.
func bookmarkFolderDisplayName(id int64, title string) string {
	switch id {
	case profile.BarFolderID:
		return i18n.T("bmedit.bar", "Bookmarks bar")
	case profile.OtherFolderID:
		return i18n.T("bookmarkbar.other", "Other bookmarks")
	}
	return title
}

// isModifierKey reports whether key is a standalone modifier keydown.
// Overlays that close on unhandled browser shortcuts must ignore bare
// modifiers so Ctrl+A/C/V/X still reach their text fields.
func isModifierKey(key string) bool {
	return key == "Control" || key == "Meta" || key == "Shift" || key == "Alt"
}

func (e *bmEditor) rightLabel() string {
	if e.dialog {
		return i18n.T("common.save", "Save")
	}
	return i18n.T("common.done", "Done")
}

func (e *bmEditor) title() string {
	switch {
	case e.isFolder && e.added:
		return i18n.T("bmedit.new_folder", "New folder")
	case e.isFolder:
		return i18n.T("bmedit.rename_folder", "Rename folder")
	case e.added:
		return i18n.T("bmedit.added", "Bookmark added")
	}
	return i18n.T("bmedit.edit", "Edit bookmark")
}

func (b *Browser) closeEditor(save bool) {
	e := b.fx.edit
	if e == nil {
		return
	}
	b.fx.edit = nil
	if b.fx.menu != nil {
		b.closeMenus()
	}
	if save {
		b.saveEditor(e)
	}
	b.dirtyCh = true
	b.fxDirty()
}

func (b *Browser) saveEditor(e *bmEditor) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	x, ok := bm.Get(e.id)
	if !ok {
		return
	}
	name := strings.TrimSpace(e.name.text())
	u := x.URL
	if e.dialog && !x.Folder {
		if nu := strings.TrimSpace(e.url.text()); nu != "" {
			// an address, never omnibox search fixup: input that is not
			// a URL ("exam ple.com") keeps the old URL
			if c := ClassifyInput(nu); (c.Kind == InputURL || c.Kind == InputAmbiguous) && c.URL != "" {
				u = c.URL
			}
		}
	}
	if x.Folder && name == "" {
		name = x.Title
	}
	if name != x.Title || u != x.URL {
		_ = bm.Update(e.id, u, name)
	}
	if e.folder != x.Parent && e.folder != 0 {
		_ = bm.Move(e.id, e.folder, -1)
	}
}

func (e *bmEditor) controls() []string {
	out := []string{"name"}
	if e.dialog && !e.isFolder {
		out = append(out, "url")
	}
	if !e.isFolder || e.dialog {
		out = append(out, "folder")
	}
	return append(out, "left", "right")
}

func (e *bmEditor) curFocus() string {
	cs := e.controls()
	if e.focus < 0 || e.focus >= len(cs) {
		return cs[0]
	}
	return cs[e.focus]
}

func (b *Browser) activateEditorLeft(e *bmEditor) {
	if e.leftRemoves() {
		b.fx.edit = nil
		if bm := b.bookmarks(); bm != nil {
			bm.Remove(e.id)
		}
		b.dirtyCh = true
		b.fxDirty()
		return
	}
	b.closeEditor(false)
}

// editKey handles keys while the editor is open (it takes them all,
// except browser shortcuts that close it first).
func (b *Browser) editKey(ev platform.KeyEvent) bool {
	e := b.fx.edit
	if !ev.Down {
		return true
	}
	b.fxDirty()
	cf := e.curFocus()
	switch {
	case ev.Key == "Escape":
		b.closeEditor(!e.dialog)
		return true
	case ev.Key == "Tab" && !accelMods(ev.Mods) && !ev.Mods.Alt() && !ev.Mods.Meta():
		cs := e.controls()
		d := 1
		if ev.Mods.Shift() {
			d = -1
		}
		e.focus = (e.focus + d + len(cs)) % len(cs)
		return true
	case ev.Key == "Enter":
		switch cf {
		case "folder":
			_, _, fr := e.rows()
			b.openFolderPicker(e, fr)
		case "left":
			b.activateEditorLeft(e)
		default:
			b.closeEditor(true)
		}
		return true
	case (ev.Key == " " || ev.Code == "Space") && !accelMods(ev.Mods) && !ev.Mods.Alt() && cf != "name" && cf != "url":
		switch cf {
		case "folder":
			_, _, fr := e.rows()
			b.openFolderPicker(e, fr)
		case "left":
			b.activateEditorLeft(e)
		case "right":
			b.closeEditor(true)
		}
		return true
	}
	if cf == "name" || cf == "url" {
		f := &e.name
		if cf == "url" {
			f = &e.url
		}
		if used, _ := f.key(ev, b.clip); used {
			return true
		}
	}
	if accelMods(ev.Mods) && !isModifierKey(ev.Key) {
		b.closeEditor(true)
		return false // the shortcut runs
	}
	return true
}

// editMouse handles the mouse while the editor is open. True if consumed.
func (b *Browser) editMouse(ev platform.MouseEvent) bool {
	e := b.fx.edit
	pt := b.devPt(ev.X, ev.Y)
	nr, ur, fr := e.rows()
	lb, rb := e.buttons()
	hit := ""
	switch {
	case lb.Contains(pt):
		hit = "left"
	case rb.Contains(pt):
		hit = "right"
	case !fr.Empty() && fr.Contains(pt):
		hit = "folder"
	case nr.Contains(pt):
		hit = "name"
	case !ur.Empty() && ur.Contains(pt):
		hit = "url"
	}
	if hit != e.hover {
		e.hover = hit
		b.fxDirty()
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	inside := e.rect.Contains(pt)
	switch ev.Kind {
	case platform.MouseDown:
		if !inside {
			// a click outside closes the bubble (saving it) and goes on,
			// except a click on the star, which only closes it
			b.closeEditor(!e.dialog)
			if b.buttonAt(pt.X, pt.Y) == "star" {
				b.fx.menuEat = true
				return true
			}
			return false
		}
		e.press = hit
		p := b.painter(nil)
		switch hit {
		case "name", "url":
			f, r := &e.name, nr
			e.focus = 0
			if hit == "url" {
				f, r, e.focus = &e.url, ur, 1
			}
			f.caret = f.indexAt(p, r.Min.X+8, pt.X)
			if !ev.Mods.Shift() {
				f.anchor = f.caret
			}
		case "folder":
			e.focus = indexOf(e.controls(), "folder")
			b.openFolderPicker(e, fr)
		}
		b.fxDirty()
	case platform.MouseMove:
		if ev.Buttons&platform.ButtonsLeft != 0 && (e.press == "name" || e.press == "url") {
			f, r := &e.name, nr
			if e.press == "url" {
				f, r = &e.url, ur
			}
			f.caret = f.indexAt(b.painter(nil), r.Min.X+8, pt.X)
			b.fxDirty()
		}
	case platform.MouseUp:
		pressed := e.press
		e.press = ""
		if pressed != hit || ev.Button != platform.ButtonLeft {
			return true
		}
		switch hit {
		case "left":
			b.activateEditorLeft(e)
		case "right":
			b.closeEditor(true)
		}
	}
	return true
}

// openFolderPicker lists the folders under the folder row.
func (b *Browser) openFolderPicker(e *bmEditor, row geom.Rect) {
	bm := b.bookmarks()
	if bm == nil {
		return
	}
	var entries []menuEntry
	for _, f := range bm.Folders() {
		f := f
		if e.isFolder && b.isAncestor(e.id, f.ID) {
			continue // not into itself
		}
		label := strings.Repeat("    ", min(f.Depth, 8)) + bookmarkFolderDisplayName(f.ID, f.Title)
		entries = append(entries, menuEntry{label: label, glyph: glyphFolder, bold: f.ID == e.folder, act: func() {
			e.folder = f.ID
			b.fxDirty()
		}})
	}
	m := b.newMenu(entries, row, false)
	if m == nil {
		return
	}
	for i, en := range entries {
		if en.bold {
			m.focus = i
			m.ensureVisible(i)
		}
	}
	b.fx.menu = m
	b.fxDirty()
}

// paintBookmarkEditor draws the editor.
func (b *Browser) paintBookmarkEditor(p *painter) {
	e := b.fx.edit
	if e == nil {
		return
	}
	paintPanel(p, e.rect)
	p.text(e.title(), e.rect.Min.X+16, e.rect.Min.Y+28, e.rect.W()-32, colText)
	nr, ur, fr := e.rows()
	label := func(s string, r geom.Rect) {
		p.text(s, e.rect.Min.X+16, p.baseline(r.Min.Y, r.H()), max(e.labelW, edLabel)-8, colTextDim)
	}
	field := func(f *textField, r geom.Rect, focused bool) {
		p.round(r, 4, colField)
		if focused {
			p.strokeRound(r.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		f.paint(p, r.Inset(8, 2, 8, 2), focused, "")
	}
	labels := e.fieldLabels()
	cf := e.curFocus()
	menuClosed := b.fx.menu == nil
	label(labels[0], nr)
	field(&e.name, nr, cf == "name" && menuClosed)
	if !ur.Empty() {
		label(labels[1], ur)
		field(&e.url, ur, cf == "url" && menuClosed)
	}
	if !fr.Empty() {
		label(labels[2], fr)
		p.round(fr, 4, colField)
		if cf == "folder" && menuClosed {
			p.strokeRound(fr.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(fr.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if e.hover == "folder" {
			p.round(fr, 4, colHover)
		}
		name := i18n.T("bmedit.bar", "Bookmarks bar")
		if bm := b.bookmarks(); bm != nil {
			if f, ok := bm.Get(e.folder); ok {
				name = bookmarkFolderDisplayName(f.ID, f.Title)
			}
		}
		b.paintIcon(p, nil, glyphFolder, fr.Min.X+8, fr.Min.Y+(fr.H()-16)/2)
		p.text(name, fr.Min.X+30, p.baseline(fr.Min.Y, fr.H()), fr.W()-56, colText)
		cx, cy := fr.Max.X-14, fr.Min.Y+fr.H()/2
		p.line(cx-4, cy-2, cx, cy+2, 1.4, colIcon)
		p.line(cx, cy+2, cx+4, cy-2, 1.4, colIcon)
	}
	lb, rb := e.buttons()
	p.round(lb, 15, colField)
	p.strokeRound(lb.Inset(0.5, 0.5, 0.5, 0.5), 15, 1, colBorder)
	if e.hover == "left" {
		p.round(lb, 15, colHover)
	}
	if cf == "left" && menuClosed {
		p.strokeRound(lb.Inset(-2, -2, -2, -2), 17, 2, colFocus)
	}
	lw := p.measure(e.leftLabel())
	p.text(e.leftLabel(), lb.Min.X+max(0, (lb.W()-lw)/2), p.baseline(lb.Min.Y, lb.H()), lb.W(), colFocus)
	p.round(rb, 15, colFocus)
	if e.hover == "right" {
		p.round(rb, 15, colHover)
	}
	if cf == "right" && menuClosed {
		p.strokeRound(rb.Inset(-2, -2, -2, -2), 17, 2, colFocus)
	}
	rw := p.measure(e.rightLabel())
	p.text(e.rightLabel(), rb.Min.X+max(0, (rb.W()-rw)/2), p.baseline(rb.Min.Y, rb.H()), rb.W(), colOnAccent)
}
