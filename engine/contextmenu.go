package engine

import (
	"image"
	"image/draw"
	"strings"
	"time"
	"unicode/utf8"

	"browser/dom"
	"browser/platform"
)

// Context menu (right click).
//
// A right click the page does not cancel (contextmenu event) builds a
// ContextMenu describing what is under the pointer: link, image,
// selection, and for editable fields the edit commands and, on a
// misspelled word, its suggestions (computed off the event loop). As in
// Chromium, a right click in a field focuses it, moves the caret to the
// click unless it is inside the selection, and selects a misspelled
// word. The UI shows the menu and answers with Page.ContextCommand,
// naming the menu by its ID; commands for a menu whose target changed
// are ignored.

// ContextMenu describes the target of a right click.
type ContextMenu struct {
	ID       uint64 // pass to Page.ContextCommand
	PageURL  string // the top-level document
	FrameURL string // the document clicked (== PageURL outside frames)
	LinkURL  string // absolute URL of the link under the pointer ("" if none)
	LinkText string
	ImageURL string // absolute URL of the image under the pointer (its currentSrc)
	// ImageLoaded: the image is decoded (Page.ContextImage can copy it).
	ImageLoaded bool
	// Selection is the selected text (page or field; at most 4 KiB).
	Selection string

	Editable     bool // the click hit an editable field
	CanCut       bool
	CanCopy      bool
	CanPaste     bool
	CanDelete    bool
	CanSelectAll bool
	CanUndo      bool // the field has edits to undo / redo
	CanRedo      bool

	// Media is the video or audio element under the pointer (nil if
	// none; media_ui.go).
	Media *MediaMenu

	// Misspelled is the misspelled word clicked ("" if none), with up to
	// five corrections, best first.
	Misspelled  string
	Suggestions []string
	SpellLang   string
}

// Context menu commands (Page.ContextCommand).
const (
	CmdCut       = "cut"
	CmdCopy      = "copy"
	CmdPaste     = "paste"
	CmdDelete    = "delete"
	CmdSelectAll = "selectall"
	CmdReplace   = "replace" // arg: the correction
	CmdUndo      = "undo"
	CmdRedo      = "redo"
)

type ctxMenuState struct {
	id     uint64
	node   *dom.Node // text control or editing host ("" for page content)
	ce     bool
	text   string // the field's text when the menu opened
	word   [2]int // misspelled word (byte range in text); word[1] == 0: none
	segs   []spellSeg
	img    *dom.Node // the <img> under the pointer (nil if none)
	media  *dom.Node // the <video>/<audio> under the pointer (media_ui.go)
	target *dom.Node // the node clicked ("Inspect", inspectpage.go)
	opened time.Time
}

var ctxMenuSeq uint64

// openContextMenu runs the default action of an uncancelled contextmenu
// event on target.
func (ds *docState) openContextMenu(target *dom.Node) {
	p := ds.p
	cb := p.cfg.OnContextMenu
	if cb == nil || target == nil {
		return
	}
	ctxMenuSeq++
	m := ContextMenu{ID: ctxMenuSeq, PageURL: p.urlStr}
	if ds.url != nil {
		m.FrameURL = ds.url.String()
	}
	if l := linkAncestor(target); l != nil {
		m.LinkURL = l.ResolveURLAttr("href")
		if m.LinkURL == "" {
			m.LinkURL = l.ResolveURLAttr("xlink:href")
		}
		m.LinkText = clipText(strings.Join(strings.Fields(l.TextContent()), " "), 200)
	}
	ms := ctxMenuState{id: m.ID, opened: time.Now(), target: target}
	if target.IsHTMLElement("img") {
		m.ImageURL = target.ResolveURLAttr("src")
		if u, ok := ds.imgCurrentURL(target); ok && u != "" {
			m.ImageURL = u // currentSrc (srcset / <picture>), as Chromium
		}
		ms.img = target
		m.ImageLoaded = ds.ctxImage(target) != nil
	}
	m.Media, ms.media = mediaMenuFor(target)
	in := &ds.in
	f := focusableAncestor(target)
	host := editingHost(target)
	var field *spellField
	pos := -1
	switch {
	case f != nil && isTextControl(f) && !f.IsReadOnly() && !f.IsDisabled():
		if ds.doc.Focused() != f {
			ds.focus(f, false)
			if !ds.current() || ds.doc.Focused() != f {
				return
			}
		}
		r := ds.syncEdit(f)
		idx, ok := ds.caretFromPoint(f)
		s0, s1 := in.selection()
		if ok && (idx < s0 || idx > s1 || s0 == s1) {
			in.caret, in.anchor = idx, idx
			in.blinkStart = time.Now()
			p.dirty = true
		}
		text := string(r)
		ms.node, ms.text = f, text
		if ok {
			pos = runeToByte(text, idx)
		}
		field = ds.spell.fields[f]
		m.Editable = true
		s0, s1 = in.selection()
		password := f.InputType() == "password"
		m.CanCut = s0 != s1 && !password
		m.CanCopy = m.CanCut
		m.CanDelete = s0 != s1
		m.CanPaste = p.cfg.Clipboard != nil
		m.CanSelectAll = len(r) > 0 && !(s0 == 0 && s1 == len(r))
		if s0 != s1 && !password {
			m.Selection = clipText(string(r[s0:s1]), 4096)
		}
		m.SpellLang = spellLangTag(f.Lang())
		m.CanUndo, m.CanRedo = ds.ctxUndoState(f)
	case host != nil:
		if ds.doc.Focused() != host {
			ds.focus(host, false)
			if !ds.current() {
				return
			}
		}
		sel := ds.doc.Selection()
		tp, ok := ds.textPosAt(in.mx+ds.scrollX, in.my+ds.scrollY)
		if ok && host.IsInclusiveAncestorOf(tp.node) && (sel.IsCollapsed() || !sel.ContainsNode(tp.node, true)) {
			_ = sel.Collapse(tp.node, tp.off)
			in.blinkStart = time.Now()
			p.dirty = true
		}
		ms.node, ms.ce = host, true
		if text, segs, tok := ds.spellCEText(host); tok {
			ms.text, ms.segs = text, segs
			if ok {
				for _, s := range segs {
					if s.node == tp.node {
						pos = s.start + utf16ToByte(s.data, tp.off)
					}
				}
			}
		}
		field = ds.spell.fields[host]
		m.Editable = true
		m.Selection = clipText(ds.selectedText(), 4096)
		m.CanCut = m.Selection != ""
		m.CanCopy = m.CanCut
		m.CanDelete = m.CanCut
		m.CanPaste = p.cfg.Clipboard != nil
		m.CanSelectAll = true
		m.SpellLang = spellLangTag(host.Lang())
		m.CanUndo, m.CanRedo = ds.ctxUndoState(host)
	default:
		m.Selection = clipText(ds.selectedText(), 4096)
		m.CanCopy = m.Selection != ""
		m.CanSelectAll = true
	}
	// a misspelled word under the pointer
	if field != nil && pos >= 0 && field.text == ms.text {
		if w, ok := field.misspelledAt(pos); ok && w[1] <= len(ms.text) {
			ms.word = w
			m.Misspelled = ms.text[w[0]:w[1]]
			ds.ctxSelectWord(ms)
			m.CanCut, m.CanCopy, m.CanDelete = true, true, true
			m.Selection = m.Misspelled
		}
	}
	ds.ctxMenu = ms
	sc := ds.spellChecker()
	if m.Misspelled == "" || sc == nil {
		cb(m)
		return
	}
	word, lang := m.Misspelled, m.SpellLang
	go func() {
		m.Suggestions = sc.Suggest(word, lang, 5)
		ds.post("user-interaction", func() {
			if ds.ctxMenu.id == m.ID && ds.current() {
				cb(m)
			}
		})
	}()
}

// ctxUndoState reports whether n's edit history has steps to undo and
// redo (editundo.go).
func (ds *docState) ctxUndoState(n *dom.Node) (undo, redo bool) {
	st := &ds.in.undo
	if st.node != n {
		return false, false
	}
	if isTextControl(n) {
		if n.Value() != st.tcAfter {
			return false, false // changed by script: the history is dropped
		}
		return len(st.tc) > 0, len(st.tcRe) > 0
	}
	if st.ceDirty {
		return false, false
	}
	return len(st.ce) > 0, len(st.ceRe) > 0
}

// ctxImage returns the decoded image of <img> n (nil while it loads,
// for SVG images and broken ones).
func (ds *docState) ctxImage(n *dom.Node) image.Image {
	if n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc {
		return nil
	}
	img, _, ok := provider{ds: ds}.ElementImage(n)
	if !ok || img == nil {
		return nil
	}
	return img
}

// maxCopyImagePixels bounds the bitmap copied by "Copy image" (web
// images decode to at most 24 MP).
const maxCopyImagePixels = 32 << 20

// ContextImage calls fn (on the page goroutine) with a copy of the
// decoded image under the pointer of context menu id, or nil if there is
// none (any more). Goroutine-safe; fn must not block.
func (p *Page) ContextImage(id uint64, fn func(*image.RGBA)) {
	if fn == nil {
		return
	}
	ok := p.post("user-interaction", func() {
		for _, ds := range p.allDocs() {
			if ds.ctxMenu.id == id && id != 0 && ds.current() {
				fn(copyRGBA(ds.ctxImage(ds.ctxMenu.img)))
				return
			}
		}
		fn(nil)
	})
	if !ok {
		fn(nil)
	}
}

// copyRGBA returns a copy of img as RGBA (nil for nil or oversized
// images).
func copyRGBA(img image.Image) *image.RGBA {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	if b.Empty() || int64(b.Dx())*int64(b.Dy()) > maxCopyImagePixels {
		return nil
	}
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Rect, img, b.Min, draw.Src)
	return out
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// ctxSelectWord selects the context menu's misspelled word.
func (ds *docState) ctxSelectWord(ms ctxMenuState) {
	in := &ds.in
	if !ms.ce {
		in.anchor = byteToRune(ms.text, ms.word[0])
		in.caret = byteToRune(ms.text, ms.word[1])
		ds.p.dirty = true
		return
	}
	an, ao, fn, fo := ceRangeOf(ms.segs, ms.word)
	if an != nil && fn != nil {
		_ = ds.doc.Selection().SetBaseAndExtent(an, ao, fn, fo)
		ds.p.dirty = true
	}
}

// ceRangeOf maps a byte range of a host's text to DOM boundary points.
func ceRangeOf(segs []spellSeg, w [2]int) (an *dom.Node, ao int, fn *dom.Node, fo int) {
	for _, s := range segs {
		end := s.start + len(s.data)
		if an == nil && w[0] >= s.start && w[0] <= end {
			an, ao = s.node, byteToUTF16(s.data, w[0]-s.start)
		}
		if w[1] >= s.start && w[1] <= end {
			fn, fo = s.node, byteToUTF16(s.data, w[1]-s.start)
			if an != nil {
				break
			}
		}
	}
	return
}

// ContextCommand runs a context menu command (Cmd*) for the menu with
// the given ID. Goroutine-safe.
func (p *Page) ContextCommand(id uint64, cmd, arg string) {
	if len(arg) > 4096 {
		return
	}
	p.post("user-interaction", func() {
		for _, ds := range p.allDocs() {
			if ds.ctxMenu.id == id && id != 0 && ds.current() {
				ds.contextCommand(cmd, arg)
				return
			}
		}
	})
}

func (ds *docState) contextCommand(cmd, arg string) {
	ms := ds.ctxMenu
	if ds.mediaMenuCommand(ms.media, cmd) { // media_ui.go
		return
	}
	n := ms.node
	accel := platform.ModCtrl
	if ds.p.macKeys() {
		accel = platform.ModMeta // the macOS bindings (editkeys.go) use ⌘
	}
	ctrl := func(key string) platform.KeyEvent {
		return platform.KeyEvent{Key: key, Mods: accel, Down: true}
	}
	if n == nil {
		switch cmd {
		case CmdCopy:
			ds.copySelection()
		case CmdSelectAll:
			ds.selectAll()
		}
		return
	}
	if !n.IsConnected() || n.OwnerDocument != ds.doc {
		return
	}
	if ds.doc.Focused() != n {
		ds.focus(n, false)
		if !ds.current() || ds.doc.Focused() != n {
			return
		}
	}
	if !ms.ce {
		if !isTextControl(n) || ds.in.editNode != n {
			return
		}
		switch cmd {
		case CmdCut:
			ds.editKey(n, ctrl("x"), false)
		case CmdCopy:
			ds.editKey(n, ctrl("c"), false)
		case CmdPaste:
			ds.editKey(n, ctrl("v"), false)
		case CmdSelectAll:
			ds.editKey(n, ctrl("a"), false)
		case CmdUndo, CmdRedo:
			ds.syncEdit(n)
			ds.tcHistory(n, cmd == CmdRedo)
		case CmdDelete:
			r := ds.syncEdit(n)
			if s0, s1 := ds.in.selection(); s0 != s1 {
				ds.edit(n, r, "", "deleteContentBackward", s0, s1)
			}
		case CmdReplace:
			r := ds.syncEdit(n)
			if string(r) != ms.text || ms.word[1] == 0 || arg == "" {
				return // the text changed since the menu opened
			}
			a, b := byteToRune(ms.text, ms.word[0]), byteToRune(ms.text, ms.word[1])
			ds.in.anchor, ds.in.caret = a, b
			ds.edit(n, r, arg, "insertReplacementText", a, b)
		}
		ds.ctxMenu.id = 0
		return
	}
	if editingHost(n) != n {
		return
	}
	switch cmd {
	case CmdCut:
		ds.ceKey(n, ctrl("x"), false)
	case CmdCopy:
		ds.ceKey(n, ctrl("c"), false)
	case CmdPaste:
		ds.ceKey(n, ctrl("v"), false)
	case CmdSelectAll:
		ds.ceKey(n, ctrl("a"), false)
	case CmdUndo, CmdRedo:
		ds.ceHistory(n, cmd == CmdRedo)
	case CmdDelete:
		if !ds.doc.Selection().IsCollapsed() {
			ds.ceDelete(n, false, false, "deleteContentBackward")
		}
	case CmdReplace:
		text, segs, ok := ds.spellCEText(n)
		if !ok || text != ms.text || ms.word[1] == 0 || arg == "" {
			return
		}
		an, ao, fn, fo := ceRangeOf(segs, ms.word)
		if an == nil || fn == nil {
			return
		}
		_ = ds.doc.Selection().SetBaseAndExtent(an, ao, fn, fo)
		ds.ceInsertText(n, arg, "insertReplacementText")
	}
	ds.ctxMenu.id = 0
}
