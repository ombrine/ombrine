package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/assistant"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Assistant panel extras: the resizable width (drag the left edge; saved
// in the assistant settings), copy buttons on answers and code blocks,
// and saved chats (Settings, AI assistant, "Save chats": off by default,
// never in private windows) with their list in the panel.

// ---------------------------------------------------------------------------
// Width

// assistResizeMouse drags the panel's left edge.
func (b *Browser) assistResizeMouse(e platform.MouseEvent) {
	x := float64(e.X) / b.scale
	switch e.Kind {
	case platform.MouseMove:
		w := clampAssistW(b.as.resizeW0+(b.as.resizeX0-x), b.uiW())
		if math.Abs(w-b.as.width) < 0.5 {
			return
		}
		b.as.width = w
		b.as.dirty = true
		// the page reflows at most every 40 ms while dragging
		if time.Since(b.as.resizeAt) > 40*time.Millisecond {
			b.as.resizeAt = time.Now()
			b.resizePage()
		} else {
			b.dirtyCh = true
		}
	case platform.MouseUp, platform.MouseLeave:
		if e.Kind == platform.MouseUp {
			b.as.width = clampAssistW(b.as.resizeW0+(b.as.resizeX0-x), b.uiW())
		}
		b.as.resizing = false
		b.as.press = ""
		b.resizePage()
		b.saveAssistWidth()
	}
}

// saveAssistWidth stores the panel width for new windows and restarts.
func (b *Browser) saveAssistWidth() {
	x := b.assistApp()
	if x == nil || b.as.width <= 0 {
		return
	}
	w := int(math.Round(b.as.width))
	s := x.settings()
	if s.PanelWidth == w {
		return
	}
	s.PanelWidth = w
	_ = writeAssistSettings(x.prof.Prefs(), s)
}

// ---------------------------------------------------------------------------
// Copy buttons

type copyRect struct {
	r     geom.Rect // content coordinates
	text  string
	key   string // identifies the button ("Copied" feedback)
	label string // accessible name
}

func copyKey(it *chatItem, what string, off float64) string {
	return fmt.Sprintf("%p:%s:%d", it.ident(), what, int(off))
}

// paintCopyButton draws a copy button at r (panel coordinates) and
// records it (content coordinates in c.r).
func (b *Browser) paintCopyButton(p *painter, r geom.Rect, c copyRect, plain bool) {
	if len(b.as.copies) >= 200 {
		return
	}
	i := len(b.as.copies)
	b.as.copies = append(b.as.copies, c)
	hit := "copy:" + strconv.Itoa(i)
	if b.as.hover == hit {
		p.round(r, 5, colHover)
	}
	col := colTextDim
	if b.as.hover == hit {
		col = colIcon
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	if b.as.copied == c.key && time.Since(b.as.copiedAt) < 1500*time.Millisecond {
		p.line(cx-4, cy, cx-1, cy+3, 1.6, colSecure)
		p.line(cx-1, cy+3, cx+4, cy-3, 1.6, colSecure)
		return
	}
	// two overlapping sheets
	p.strokeRound(geom.RectXYWH(cx-2, cy-5, 7, 8), 1.5, 1.2, col)
	p.c.FillRect(geom.RectXYWH(cx-5.6, cy-2.6, 8.2, 9.2), bgUnder(plain))
	p.strokeRound(geom.RectXYWH(cx-5, cy-2, 7, 8), 1.5, 1.2, col)
}

// bgUnder is the background a copy button sits on (the panel or a code
// block), used to mask the back sheet of the icon.
func bgUnder(plain bool) gfx.Paint {
	if plain {
		return colToolbar
	}
	return colSurface
}

// assistCopy puts a copy button's text on the clipboard.
func (b *Browser) assistCopy(c copyRect) {
	if b.clip == nil || c.text == "" {
		return
	}
	_ = b.clip.WriteClipboard(c.text)
	b.as.copied, b.as.copiedAt = c.key, time.Now()
	b.as.dirty = true
	b.as.axState.announce = append(b.as.axState.announce, i18n.T("assistant_extras.copied", "Copied"))
}

// ---------------------------------------------------------------------------
// Saved chats

type histRow struct {
	name string    // "hist:i" or "histclear"
	r    geom.Rect // content coordinates (history scroll)
	del  geom.Rect
	id   string
}

// assistSaveAllowed reports whether chats of this window may be saved.
func (b *Browser) assistSaveAllowed(s assistant.Settings) bool {
	x := b.assistApp()
	return s.SaveChats && x != nil && x.prof != nil && !x.prof.InMemory() &&
		!b.curPrivate() && b.as == &b.asReg && !b.as.hasTouchedPrivate()
}

// assistHistoryOffered: the history button is shown in regular windows
// once saving is on or saved chats exist.
func (b *Browser) assistHistoryOffered() bool {
	x := b.assistApp()
	if x == nil || x.prof == nil || x.prof.InMemory() || b.curPrivate() {
		return false
	}
	return x.settings().SaveChats || x.chatCount() > 0
}

// chats returns the profile's chat store (nil for in-memory profiles).
func (x *assistApp) chatStore() *assistant.ChatStore {
	if x == nil || x.prof == nil || x.prof.InMemory() {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.chats == nil {
		x.chats = assistant.OpenChatStore(x.prof.Dir())
		x.chatN = -1
	}
	return x.chats
}

// chatCount is the number of saved chats (cached; refreshed on changes).
func (x *assistApp) chatCount() int {
	cs := x.chatStore()
	if cs == nil {
		return 0
	}
	x.mu.Lock()
	n := x.chatN
	x.mu.Unlock()
	if n < 0 {
		n = cs.Count()
		x.mu.Lock()
		x.chatN = n
		x.mu.Unlock()
	}
	return n
}

func (x *assistApp) chatsChanged() {
	x.mu.Lock()
	x.chatN = -1
	x.mu.Unlock()
	x.changed()
}

// assistSaveChat stores the chat of as (run goroutine, after a
// message finished).
func (b *Browser) assistSaveChat(x *assistApp, as *assistWin) {
	cs := x.chatStore()
	// Compare against &b.asReg (immutable field address) instead of reading
	// b.privTabs.as, which the UI goroutine mutates without a lock.
	if cs == nil || as == nil || as != &b.asReg || as.hasTouchedPrivate() {
		return
	}
	as.mu.Lock()
	if as.chatID == "" {
		as.chatID = assistant.NewChatID()
	}
	c := assistant.SavedChat{ID: as.chatID, Model: as.label, Created: as.created.UnixMilli(), Updated: time.Now().UnixMilli()}
	for _, it := range as.chat {
		si := assistant.SavedItem{Text: it.text, Title: it.title, Summary: it.summary, Err: it.isErr}
		switch it.kind {
		case chatUser:
			si.Kind = "user"
		case chatAssistant:
			si.Kind = "assistant"
		case chatTool:
			si.Kind = "tool"
			si.Summary = strings.TrimSpace(it.summary + "  ·  " + it.detail)
		case chatNotice:
			si.Kind = "notice"
		default:
			si.Kind = "error"
		}
		c.Items = append(c.Items, si)
	}
	as.mu.Unlock()
	if err := cs.Put(c); err == nil {
		x.chatsChanged()
	}
}

// toggleAssistHistory shows or hides the saved chats list.
func (b *Browser) toggleAssistHistory() {
	if b.as.history {
		b.as.history = false
		return
	}
	b.as.history = true
	b.as.histScroll = 0
	b.as.histList = b.assistApp().chatStore().List()
}

func (b *Browser) paintAssistHistory(p *painter, l assistLayout) {
	b.as.histRows = b.as.histRows[:0]
	x := b.assistApp()
	width := l.w - 2*assistPad
	y := 12.0
	hs := *p
	hs.face, hs.size = b.as.bold, 13
	top := l.content.Min.Y - b.as.histScroll
	hs.text(i18n.T("assistant_extras.saved_chats", "Saved chats"), assistPad, top+y+13, width, colText)
	y += 26
	if x != nil && !x.settings().SaveChats {
		for _, line := range b.wrapPlain(p, i18n.T("assistant_extras.saving_off", "Saving chats is off: turn it on in Settings, section AI assistant."), width) {
			ds := *p
			ds.size = 12
			ds.text(line, assistPad, top+y+12, 0, colTextDim)
			y += 17
		}
		y += 6
	}
	if len(b.as.histList) == 0 {
		ds := *p
		ds.size = 12
		ds.text(i18n.T("assistant_extras.no_saved", "No saved chats."), assistPad, top+y+12, 0, colTextDim)
		return
	}
	for i, c := range b.as.histList {
		if i >= assistant.MaxSavedChats {
			break
		}
		r := geom.RectXYWH(assistPad-4, y, width+8, 44)
		del := geom.RectXYWH(r.Max.X-32, y+8, 28, 28)
		name := "hist:" + strconv.Itoa(i)
		b.as.histRows = append(b.as.histRows, histRow{name: name, r: r, del: del, id: c.ID})
		pr := geom.Rect{Min: geom.Pt(r.Min.X, r.Min.Y+top), Max: geom.Pt(r.Max.X, r.Max.Y+top)}
		if pr.Max.Y >= l.content.Min.Y && pr.Min.Y <= l.content.Max.Y {
			if b.as.hover == name || b.as.kf == name {
				p.round(pr, 6, colHover)
			}
			title := c.Title
			if title == "" {
				title = i18n.T("assistant_extras.chat", "Chat")
			}
			p.text(title, assistPad, top+y+18, width-40, colText)
			ds := *p
			ds.size = 11
			ds.text(i18n.T("assistant_extras.chat_meta", "{date} · {n, plural, one {# message} other {# messages}}", "date", i18n.DateTime(c.Updated), "n", c.Items), assistPad, top+y+35, width-40, colTextDim)
			dr := geom.Rect{Min: geom.Pt(del.Min.X, del.Min.Y+top), Max: geom.Pt(del.Max.X, del.Max.Y+top)}
			if b.as.hover == "histdel:"+strconv.Itoa(i) {
				p.round(dr, 14, colPopHover)
			}
			p.cross(dr.Min.X+dr.W()/2, dr.Min.Y+dr.H()/2, 4.5, 1.4, colIcon)
		}
		y += 46
	}
	y += 8
	clearLabel := i18n.T("assistant_extras.delete_all", "Delete all saved chats")
	r := geom.RectXYWH(assistPad, y, p.measure(clearLabel)+28, 30)
	b.as.histRows = append(b.as.histRows, histRow{name: "histclear", r: r})
	pr := geom.Rect{Min: geom.Pt(r.Min.X, r.Min.Y+top), Max: geom.Pt(r.Max.X, r.Max.Y+top)}
	bg := colSurface
	if b.as.hover == "histclear" || b.as.kf == "histclear" {
		bg = colHover
	}
	p.round(pr, 6, bg)
	p.strokeRound(pr.Inset(0.5, 0.5, 0.5, 0.5), 6, 1, colBorder)
	p.text(clearLabel, pr.Min.X+14, p.baseline(pr.Min.Y, pr.H()), 0, colText)
	y += 42
	if maxS := math.Max(0, y-l.content.H()); b.as.histScroll > maxS {
		b.as.histScroll = maxS
	}
	if b.as.histScroll < 0 {
		b.as.histScroll = 0
	}
}

// assistHistoryClick opens or deletes a saved chat.
func (b *Browser) assistHistoryClick(hit string) {
	x := b.assistApp()
	cs := x.chatStore()
	if cs == nil {
		return
	}
	row := func(prefix string) (histRow, bool) {
		i, err := strconv.Atoi(strings.TrimPrefix(hit, prefix))
		if err != nil || i < 0 || i >= len(b.as.histRows) {
			return histRow{}, false
		}
		return b.as.histRows[i], b.as.histRows[i].id != ""
	}
	switch {
	case hit == "histclear":
		_ = cs.DeleteAll()
		x.chatsChanged()
		b.as.histList = nil
		b.as.mu.Lock()
		b.as.chatID = ""
		b.as.mu.Unlock()
		b.as.kf = ""
	case strings.HasPrefix(hit, "histdel:"):
		if r, ok := row("histdel:"); ok {
			_ = cs.Delete(r.id)
			x.chatsChanged()
			b.as.mu.Lock()
			if b.as.chatID == r.id {
				b.as.chatID = "" // the open chat is saved again as a new one
			}
			b.as.mu.Unlock()
			b.as.histList = cs.List()
		}
	case strings.HasPrefix(hit, "hist:"):
		if r, ok := row("hist:"); ok {
			if c, ok := cs.Get(r.id); ok {
				b.assistOpenSaved(c)
			}
		}
	}
	b.as.dirty = true
}

// assistOpenSaved replaces the chat with a saved one; the next message
// continues it (with the text of its messages as context).
func (b *Browser) assistOpenSaved(c assistant.SavedChat) {
	b.assistStop()
	var items []*chatItem
	var tr []assistant.TranscriptItem
	for _, si := range c.Items {
		it := &chatItem{text: si.Text, title: si.Title, summary: si.Summary, isErr: si.Err, done: true}
		switch si.Kind {
		case "user":
			it.kind = chatUser
			tr = append(tr, assistant.TranscriptItem{User: true, Text: si.Text})
		case "assistant":
			it.kind = chatAssistant
			tr = append(tr, assistant.TranscriptItem{Text: si.Text})
		case "tool":
			it.kind = chatTool
		case "notice":
			it.kind = chatNotice
		default:
			it.kind = chatError
		}
		items = append(items, it)
	}
	as := b.as
	as.mu.Lock()
	as.chat = nil
	for _, it := range items {
		as.addLocked(it)
	}
	as.conv = assistant.ConversationFromTranscript(tr)
	as.session = ""
	as.usage = assistant.Usage{}
	as.chatID = c.ID
	as.created = time.UnixMilli(c.Created)
	as.touchedPrivate = false
	as.ver++
	as.mu.Unlock()
	as.history = false
	as.kf = ""
	as.scroll, as.stick = 0, true
	as.lay = nil
	as.dirty = true
}
