package tui

import (
	"strings"

	"browser/engine"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

// handle dispatches an input event to the active mode.
func (a *app) handle(ev vt.Event) {
	if ev.Kind == vt.EvReply {
		a.probeReply(ev) // images.go: the terminal answering a query
		return
	}
	if ev.Kind == vt.EvKey || ev.Kind == vt.EvPaste || ev.Kind == vt.EvMouse && ev.Action == vt.MousePress {
		a.touched = true
	}
	if ev.Kind == vt.EvFocus {
		return
	}
	switch a.mode {
	case modePrompt:
		a.promptEvent(ev)
		return
	case modeEdit:
		a.editEvent(ev)
		return
	case modeArea:
		a.areaEvent(ev)
		return
	case modeSelect:
		a.popupEvent(ev)
		return
	case modeDialog:
		a.dialogEvent(ev)
		return
	case modeHelp:
		if ev.Kind == vt.EvKey {
			a.mode = modeNormal
		}
		return
	}
	if a.hints != nil {
		a.hintEvent(ev) // hints.go
		return
	}
	switch ev.Kind {
	case vt.EvMouse:
		a.mouse(ev)
		return
	case vt.EvPaste:
		// a paste on a text field starts editing it with the text
		if e := a.elem(a.cur); e != nil && e.Kind == textgrid.ElemText {
			a.startEdit(a.cur, "")
			if a.edit != nil {
				a.edit.ed.insert(cleanLine(ev.Text))
				a.editChanged()
			}
		}
		return
	}
	if a.quitAsk {
		a.quitAsk = false
		if ev.Key == vt.KeyRune && (ev.Rune == 'y' || ev.Rune == 'Y' || ev.Rune == 'q') || ev.Key == vt.KeyEnter {
			a.quit = true
		} else {
			a.status = ""
		}
		return
	}
	a.normalKey(ev)
}

func (a *app) askQuit() {
	a.quitAsk = true
	a.status, a.statusErr = i18n.T("tui.keys.quit", "Are you sure you want to quit? (y/n)"), false
	a.statusTill = timeZero
}

// normalKey handles a key in normal (browsing) mode.
func (a *app) normalKey(ev vt.Event) {
	rows := a.pageRows()
	if a.tabKey(ev) { // tabs.go
		return
	}
	if ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0 {
		switch ev.Rune {
		case 'c', 'q':
			a.askQuit()
		case 'l':
			a.scr.Invalidate()
		case 'z':
			a.suspend() // jobctl.go
		case 'f':
			a.scrollBy(rows - 1)
		case 'b':
			a.scrollBy(-(rows - 1))
		case 'd':
			a.scrollBy(rows / 2)
		case 'u':
			a.scrollBy(-rows / 2)
		case 'r':
			a.reload()
		case 'n':
			a.scrollBy(1)
		case 'p':
			a.scrollBy(-1)
		}
		return
	}
	switch ev.Key {
	case vt.KeyDown:
		a.move(1)
	case vt.KeyUp:
		a.move(-1)
	case vt.KeyTab:
		a.tab(1)
	case vt.KeyBacktab:
		a.tab(-1)
	case vt.KeyEnter:
		a.activate()
	case vt.KeyRight:
		if ev.Mod&vt.ModAlt != 0 {
			a.forward()
		} else {
			a.moveHoriz(1)
		}
	case vt.KeyLeft:
		if ev.Mod&vt.ModAlt != 0 {
			a.back()
		} else {
			a.moveHoriz(-1)
		}
	case vt.KeyBackspace:
		a.back()
	case vt.KeyPgDn:
		a.scrollBy(rows - 1)
	case vt.KeyPgUp:
		a.scrollBy(-(rows - 1))
	case vt.KeyHome:
		a.scrollTo(0)
		a.firstVisible(1)
	case vt.KeyEnd:
		if a.grid != nil {
			a.scrollTo(a.grid.Rows)
		}
		a.firstVisible(-1)
	case vt.KeyEscape:
		a.status = ""
		a.search.active = false
		a.search.matches = nil
		a.search.idx = -1
	case vt.KeyF1:
		a.mode = modeHelp
	case vt.KeyRune:
		a.runeKey(ev.Rune)
	}
}

func (a *app) runeKey(r rune) {
	rows := a.pageRows()
	// Letters are commands even on a text field (a page's autofocus must
	// not swallow H, g, Q ...): Enter or i starts editing.
	switch r {
	case 'f', 'F':
		a.startHints(r == 'F') // hints.go
	case 'i':
		if e := a.elem(a.cur); e != nil && (e.Kind == textgrid.ElemText || e.Kind == textgrid.ElemTextArea) && a.visible(a.cur) {
			a.activate() // edit the field (vi's insert)
		} else {
			a.setStatus(i18n.T("tui.keys.no_field", "no text field selected (I: images on/off)"), true)
		}
	case 'I':
		a.toggleImages() // images.go
	case ' ':
		if !a.scrollFocus {
			if e := a.elem(a.cur); r == ' ' && e != nil && (e.Kind == textgrid.ElemCheckbox || e.Kind == textgrid.ElemRadio) && a.visible(a.cur) {
				a.activate()
				return
			}
		}
		a.scrollBy(rows - 1)
	case '-':
		a.scrollBy(-(rows - 1))
	case 'j':
		a.scrollBy(1)
	case 'k':
		a.scrollBy(-1)
	case '<':
		a.left = max(0, a.left-a.cols/2)
	case '>':
		a.left += a.cols / 2
		a.clampScroll()
	case 'q':
		a.askQuit()
	case 'Q':
		a.quit = true
	case 'g', 'o':
		a.openPrompt(i18n.T("tui.keys.url_prompt", "URL: "), "", func(s string) {
			if s != "" {
				a.navigate(s)
			}
		})
	case 'G', 'O':
		a.openPrompt(i18n.T("tui.keys.url_prompt", "URL: "), a.url, func(s string) {
			if s != "" {
				a.navigate(s)
			}
		})
	case 'H', 'h':
		a.back()
	case 'L', 'l':
		a.forward()
	case 'r', 'R':
		a.reload()
	case 'b':
		a.navigate("about:bookmarks")
	case 'B':
		a.navigate("about:history")
	case 'D':
		a.navigate("about:downloads")
	case 'a':
		a.addBookmark()
	case 'd':
		if e := a.elem(a.cur); e != nil && e.Kind == textgrid.ElemLink && e.URL != "" {
			a.download(e)
		} else {
			a.setStatus(i18n.T("tui.keys.no_link", "no link selected"), true)
		}
	case 'c':
		a.pageColors = !a.pageColors
		if a.pageColors {
			a.setStatus(i18n.T("tui.keys.colors_on", "page colors on"), false)
		} else {
			a.setStatus(i18n.T("tui.keys.colors_off", "page colors off"), false)
		}
	case '/':
		a.openPrompt(i18n.T("tui.keys.search_prompt", "Search: "), a.search.query, func(s string) { a.startSearch(s, 1) })
	case '?':
		a.mode = modeHelp
	case 'n':
		a.nextMatch(a.search.dir)
	case 'N':
		a.nextMatch(-a.search.dir)
	case '=':
		a.info()
	case 'J':
		a.toggleScripts()
	case 'v':
		a.toggleReader() // reader.go
	case 'x':
		a.page.Stop()
		a.loading = false
	}
}

// activate acts on the current element: follow a link, press a button,
// toggle a checkbox, edit a field, open a select list.
func (a *app) activate() {
	e := a.elem(a.cur)
	if e == nil {
		return
	}
	if e.Disabled {
		a.setStatus(i18n.T("tui.keys.disabled", "disabled"), true)
		return
	}
	switch e.Kind {
	case textgrid.ElemText:
		if e.ReadOnly {
			a.clickReadOnly(e)
			return
		}
		a.startEdit(a.cur, "")
	case textgrid.ElemTextArea:
		if e.ReadOnly {
			a.clickReadOnly(e)
			return
		}
		a.startArea(a.cur)
	case textgrid.ElemSelect:
		a.openPopup(a.cur)
	case textgrid.ElemFile:
		a.setStatus(i18n.T("tui.keys.no_upload", "file upload is not supported in text mode"), true)
	default:
		// a download attribute is handled by the engine's click (its
		// <a download> rules: schemes, same origin, sandbox, limiter)
		n := e.Node
		if e.Kind == textgrid.ElemLink && !e.Download && !sameDocLink(e.URL, a.url) {
			a.setStatus(i18n.T("tui.keys.loading", "loading {url}", "url", e.URL), false)
		}
		// a user navigation (ends a Ctrl-C dialog block, see setGrid):
		// links and submit buttons, not script buttons and checkboxes
		// that a reload loop could sit behind
		if e.Kind == textgrid.ElemLink || e.Kind == textgrid.ElemButton && (e.Type == "submit" || e.Type == "image") {
			a.userNav = true
		}
		a.do(func(d *engine.Doc) { d.TextActivate(n) })
	}
}

func (a *app) addBookmark() {
	if a.url == "" || a.url == "about:blank" {
		return
	}
	title := a.title
	if title == "" {
		title = a.url
	}
	if _, ok := a.prof.Bookmarks().Find(a.url); ok {
		a.setStatus(i18n.T("tui.keys.already_bookmarked", "already bookmarked"), false)
		return
	}
	if _, err := a.prof.Bookmarks().Add(a.url, title); err != nil {
		a.setStatus(i18n.T("tui.keys.bookmark_failed", "bookmark: {err}", "err", err.Error()), true)
		return
	}
	a.setStatus(i18n.T("tui.keys.bookmarked", "bookmarked {title}", "title", title), false)
}

// info shows the page and link URLs in a dialog box.
func (a *app) info() {
	msg := i18n.T("tui.keys.info_title", "Title: {title}", "title", a.title) + "\n" + i18n.T("tui.keys.info_url", "URL: {url}", "url", a.url)
	if e := a.elem(a.cur); e != nil {
		if e.URL != "" {
			msg += "\n" + i18n.T("tui.keys.info_link", "Link: {url}", "url", e.URL)
		}
		if e.Kind != textgrid.ElemLink {
			msg += "\n" + i18n.T("tui.keys.info_field", "Field: {kind} {name}", "kind", kindName(e), "name", e.Name)
		}
	}
	if a.grid != nil {
		links := 0
		for i := range a.grid.Elems {
			if a.grid.Elems[i].Kind == textgrid.ElemLink {
				links++
			}
		}
		msg += "\n" + i18n.T("tui.keys.info_counts", "Links: {links}, fields: {fields}, lines: {lines}", "links", links, "fields", len(a.grid.Elems)-links, "lines", a.grid.Rows)
	}
	a.showDialog(&jsDialog{kind: "info", title: i18n.T("tui.keys.info", "Page information"), msg: msg})
}

func kindName(e *textgrid.Elem) string {
	switch e.Kind {
	case textgrid.ElemLink:
		return i18n.T("tui.keys.kind_link", "link")
	case textgrid.ElemText:
		if e.Type == "password" {
			return i18n.T("tui.keys.kind_password", "password field")
		}
		return i18n.T("tui.keys.kind_text", "text field")
	case textgrid.ElemTextArea:
		return i18n.T("tui.keys.kind_area", "text area")
	case textgrid.ElemCheckbox:
		return i18n.T("tui.keys.kind_checkbox", "checkbox")
	case textgrid.ElemRadio:
		return i18n.T("tui.keys.kind_radio", "radio button")
	case textgrid.ElemSelect:
		return i18n.T("tui.keys.kind_list", "list")
	case textgrid.ElemButton:
		return i18n.T("tui.keys.kind_button", "button")
	case textgrid.ElemFile:
		return i18n.T("tui.keys.kind_file", "file field")
	}
	return i18n.T("tui.keys.kind_control", "control")
}

// sameDocLink reports a link that loads nothing: a fragment of the
// current document or a javascript: URL (the status would say
// "loading" until the next document, which never comes).
func sameDocLink(link, cur string) bool {
	l := strings.TrimSpace(link)
	if len(l) >= 11 && strings.EqualFold(l[:11], "javascript:") {
		return true
	}
	base, _, ok := strings.Cut(l, "#")
	if !ok {
		return false
	}
	curBase, _, _ := strings.Cut(cur, "#")
	return base == "" || base == curBase
}

// clickReadOnly clicks a read-only field instead of editing it: sites
// open their date and passenger pickers from one.
func (a *app) clickReadOnly(e *textgrid.Elem) {
	a.setStatus(i18n.T("tui.keys.read_only", "read-only field (clicked)"), false)
	n := e.Node
	a.do(func(d *engine.Doc) { d.TextActivate(n) })
}
