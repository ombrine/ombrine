package tui

import (
	"fmt"

	"browser/engine"
	"browser/textgrid"
	"browser/tui/vt"
)

// handle dispatches an input event to the active mode.
func (a *app) handle(ev vt.Event) {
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
	a.status, a.statusErr = "Are you sure you want to quit? (y/n)", false
	a.statusTill = timeZero
}

// normalKey handles a key in normal (browsing) mode.
func (a *app) normalKey(ev vt.Event) {
	rows := a.pageRows()
	if ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0 {
		switch ev.Rune {
		case 'c', 'q':
			a.askQuit()
		case 'l':
			a.scr.Invalidate()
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
		if e := a.elem(a.cur); e != nil && a.visible(a.cur) {
			a.activate()
		} else {
			a.forward()
		}
	case vt.KeyLeft, vt.KeyBackspace:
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
		a.search.matches = nil
	case vt.KeyF1:
		a.mode = modeHelp
	case vt.KeyRune:
		a.runeKey(ev.Rune)
	}
}

func (a *app) runeKey(r rune) {
	rows := a.pageRows()
	// typing on a text field edits it (lynx)
	if e := a.elem(a.cur); e != nil && e.Kind == textgrid.ElemText && a.visible(a.cur) && r >= ' ' && r != ' ' {
		if !e.Disabled && !e.ReadOnly {
			a.startEdit(a.cur, string(r))
			return
		}
	}
	switch r {
	case ' ', 'f':
		if e := a.elem(a.cur); r == ' ' && e != nil && (e.Kind == textgrid.ElemCheckbox || e.Kind == textgrid.ElemRadio) && a.visible(a.cur) {
			a.activate()
			return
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
		a.openPrompt("URL: ", "", func(s string) {
			if s != "" {
				a.navigate(s)
			}
		})
	case 'G', 'O':
		a.openPrompt("URL: ", a.url, func(s string) {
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
			a.setStatus("no link selected", true)
		}
	case 'c':
		a.pageColors = !a.pageColors
		if a.pageColors {
			a.setStatus("page colours on", false)
		} else {
			a.setStatus("page colours off", false)
		}
	case '/':
		a.openPrompt("Search: ", a.search.query, func(s string) { a.startSearch(s, 1) })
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
		a.setStatus("disabled", true)
		return
	}
	switch e.Kind {
	case textgrid.ElemText:
		if e.ReadOnly {
			a.setStatus("read-only field", true)
			return
		}
		a.startEdit(a.cur, "")
	case textgrid.ElemTextArea:
		if e.ReadOnly {
			a.setStatus("read-only field", true)
			return
		}
		a.startArea(a.cur)
	case textgrid.ElemSelect:
		a.openPopup(a.cur)
	case textgrid.ElemFile:
		a.setStatus("file upload is not supported in text mode", true)
	default:
		// a download attribute is handled by the engine's click (its
		// <a download> rules: schemes, same origin, sandbox, limiter)
		n := e.Node
		if e.Kind == textgrid.ElemLink && !e.Download {
			a.setStatus("loading "+e.URL, false)
		}
		a.userNav = true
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
		a.setStatus("already bookmarked", false)
		return
	}
	if _, err := a.prof.Bookmarks().Add(a.url, title); err != nil {
		a.setStatus("bookmark: "+err.Error(), true)
		return
	}
	a.setStatus("bookmarked "+title, false)
}

// info shows the page and link URLs in a dialog box.
func (a *app) info() {
	msg := "Title: " + a.title + "\nURL: " + a.url
	if e := a.elem(a.cur); e != nil {
		if e.URL != "" {
			msg += "\nLink: " + e.URL
		}
		if e.Kind != textgrid.ElemLink {
			msg += fmt.Sprintf("\nField: %s %s", kindName(e), e.Name)
		}
	}
	if a.grid != nil {
		links := 0
		for i := range a.grid.Elems {
			if a.grid.Elems[i].Kind == textgrid.ElemLink {
				links++
			}
		}
		msg += fmt.Sprintf("\nLinks: %d, fields: %d, lines: %d", links, len(a.grid.Elems)-links, a.grid.Rows)
	}
	a.showDialog(&jsDialog{kind: "info", title: "Page information", msg: msg})
}

func kindName(e *textgrid.Elem) string {
	switch e.Kind {
	case textgrid.ElemLink:
		return "link"
	case textgrid.ElemText:
		if e.Type == "password" {
			return "password field"
		}
		return "text field"
	case textgrid.ElemTextArea:
		return "text area"
	case textgrid.ElemCheckbox:
		return "checkbox"
	case textgrid.ElemRadio:
		return "radio button"
	case textgrid.ElemSelect:
		return "list"
	case textgrid.ElemButton:
		return "button"
	case textgrid.ElemFile:
		return "file field"
	}
	return "control"
}
