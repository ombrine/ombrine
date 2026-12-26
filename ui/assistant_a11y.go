package ui

import (
	"image"
	"math"
	"strconv"
	"strings"

	"browser/a11y"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// Keyboard and accessibility of the assistant panel:
//
//   - The toolbar button is a toggle button in the toolbar's Tab order
//     (toolbar_custom.go assistButtonAX).
//   - F6 cycles address bar, bookmarks bar, page and the open panel
//     (focus.go paneCycle); in the panel, Tab / Shift+Tab walk its
//     controls (confirmation, input, Send/Stop, quick actions, copy and
//     Retry buttons or the saved chats, header buttons) and wrap; Enter
//     or Space activates; Escape returns to the input; Escape in the
//     input leaves the panel.
//   - The accessibility tree has the panel as a complementary region
//     with its buttons, the chat as a log (polite live region: finished
//     answers, tool results and notices are announced; errors and
//     confirmations assertively), the input as a multi-line text field
//     and a confirmation as an alert dialog.
//   - Input methods: the preedit is drawn in the input and the candidate
//     window follows its caret (features.go handleComposition and
//     updateTextInputRect call in here).

const (
	axAssistPanel   a11y.NodeID = 601
	axAssistModel   a11y.NodeID = 602
	axAssistHistory a11y.NodeID = 603
	axAssistNew     a11y.NodeID = 604
	axAssistClose   a11y.NodeID = 605
	axAssistLog     a11y.NodeID = 606
	axAssistRetry   a11y.NodeID = 607
	axAssistHList   a11y.NodeID = 608
	axAssistHClear  a11y.NodeID = 609
	axAssistConfirm a11y.NodeID = 610
	axAssistAllow   a11y.NodeID = 611
	axAssistDeny    a11y.NodeID = 612
	axAssistChip    a11y.NodeID = 613 // + index (3)
	axAssistInput   a11y.NodeID = 616
	axAssistSend    a11y.NodeID = 617
	axAssistNote    a11y.NodeID = 618
	axAssistOff     a11y.NodeID = 619
	axAssistSettBtn a11y.NodeID = 620
	axAssistPicker  a11y.NodeID = 621
	axAssistItem    a11y.NodeID = 700 // chat rows / saved chats: + index (150)
	axAssistCopy    a11y.NodeID = 850 // copy / delete buttons: + index (50)
	axAssistOption  a11y.NodeID = 400 // model picker options: + index (99; 900 is vtabs_paint.go's)
	axAssistModeBtn a11y.NodeID = 520 // mode button (assistant_mode.go)
	axAssistModeMnu a11y.NodeID = 521
	axAssistModeOpt a11y.NodeID = 522 // + index (3)
	axAssistYolo    a11y.NodeID = 525 // YOLO dialog
	axAssistYoloChk a11y.NodeID = 526
	axAssistYoloNo  a11y.NodeID = 527
	axAssistYoloYes a11y.NodeID = 528

	assistAXItems   = 150
	assistAXCopies  = 50
	assistAXOptions = 99
)

// assistAXState tracks what was announced.
type assistAXState struct {
	announced map[*chatItem]bool
	announce  []string // pending announcements (polite)
	alert     []string // pending assertive announcements
	confirm   *assistConfirm
	ver       int    // chat version last published
	val       string // input text last published
	caret     int
}

// ---------------------------------------------------------------------------
// Keyboard focus inside the panel

// assistFocusOrder lists the panel's controls in Tab order ("" is the
// input).
func (b *Browser) assistFocusOrder(l assistLayout) []string {
	var out []string
	if b.as.confirm != nil {
		out = append(out, "deny", "allow") // as painted: Deny left of Allow
	}
	out = append(out, "")
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	if running || strings.TrimSpace(b.as.field.text()) != "" {
		out = append(out, "send")
	}
	for _, c := range l.chips {
		if !c.disabled {
			out = append(out, "chip:"+c.name)
		}
	}
	ok, _ := b.assistEnabled()
	switch {
	case b.as.history:
		for _, r := range b.as.histRows {
			out = append(out, r.name)
		}
	case ok:
		for i := range b.as.copies {
			out = append(out, "copy:"+strconv.Itoa(i))
		}
		if !b.as.retryBtn.Empty() {
			out = append(out, "retry")
		}
	case !b.as.settingsBtn.Empty():
		out = append(out, "settings")
	}
	if !l.mode.Empty() {
		out = append(out, "modebtn")
	}
	if ok {
		out = append(out, "model")
	}
	if !l.history.Empty() {
		out = append(out, "history")
	}
	if ok {
		out = append(out, "new") // disabled while the assistant is off
	}
	return append(out, "close")
}

// assistTabMove moves the panel's keyboard focus one control.
func (b *Browser) assistTabMove(back bool) {
	l := b.assistLayout(b.painter(nil))
	order := b.assistFocusOrder(l)
	i := 0
	for j, n := range order {
		if n == b.as.kf {
			i = j
		}
	}
	if back {
		i = (i + len(order) - 1) % len(order)
	} else {
		i = (i + 1) % len(order)
	}
	b.assistSetKF(order[i], l)
}

func (b *Browser) assistSetKF(name string, l assistLayout) {
	b.as.kf, b.as.kfRing = name, name != ""
	b.as.picker = false
	// scroll a focused row of the content into view
	if r, ok := b.assistContentRect(name); ok {
		h := l.content.H()
		sc := &b.as.scroll
		if b.as.history {
			sc = &b.as.histScroll
		}
		if r.Min.Y < *sc {
			*sc = math.Max(0, r.Min.Y-8)
		} else if r.Max.Y > *sc+h {
			*sc = r.Max.Y - h + 8
		}
		if !b.as.history {
			b.as.stick = false
		}
	}
	b.as.dirty = true
	b.updateTextInputRect()
}

// assistContentRect returns the content-coordinate rectangle of a
// control inside the scrolled content.
func (b *Browser) assistContentRect(name string) (geom.Rect, bool) {
	switch {
	case name == "retry":
		return b.as.retryBtn, !b.as.retryBtn.Empty()
	case strings.HasPrefix(name, "copy:"):
		i, err := strconv.Atoi(name[5:])
		if err == nil && i >= 0 && i < len(b.as.copies) {
			return b.as.copies[i].r, true
		}
	case strings.HasPrefix(name, "hist"):
		for _, r := range b.as.histRows {
			if r.name == name {
				return r.r, true
			}
		}
	}
	return geom.Rect{}, false
}

// assistItemRect returns a control's panel-local rectangle.
func (b *Browser) assistItemRect(l assistLayout, name string) geom.Rect {
	if r, ok := b.assistModeRect(l, name); ok { // assistant_mode.go
		return r
	}
	switch {
	case name == "":
		return l.input
	case name == "allow":
		return l.allow
	case name == "deny":
		return l.deny
	case name == "send":
		return l.send
	case name == "model":
		return l.model
	case name == "history":
		return l.history
	case name == "new":
		return l.newChat
	case name == "close":
		return l.close
	case name == "settings":
		return b.as.settingsBtn
	case strings.HasPrefix(name, "chip:"):
		for _, c := range l.chips {
			if "chip:"+c.name == name {
				return c.r
			}
		}
	}
	if r, ok := b.assistContentRect(name); ok {
		sc := b.as.scroll
		if b.as.history {
			sc = b.as.histScroll
		}
		r.Min.Y += l.content.Min.Y - sc
		r.Max.Y += l.content.Min.Y - sc
		return r
	}
	return geom.Rect{}
}

// assistFocusKey handles keys while a panel button has the keyboard.
func (b *Browser) assistFocusKey(e platform.KeyEvent) bool {
	mods := e.Mods
	plain := !mods.Ctrl() && !mods.Alt() && !mods.Meta()
	l := b.assistLayout(b.painter(nil))
	switch {
	case e.Key == "Tab" && plain:
		b.assistTabMove(mods.Shift())
	case e.Key == "Escape":
		if b.as.picker {
			b.as.picker = false
		} else {
			b.assistSetKF("", l)
		}
	case (e.Key == "ArrowDown" || e.Key == "ArrowUp") && plain && strings.HasPrefix(b.as.kf, "hist"):
		rows := b.as.histRows
		for i, r := range rows {
			if r.name == b.as.kf {
				j := i + 1
				if e.Key == "ArrowUp" {
					j = i - 1
				}
				if j >= 0 && j < len(rows) {
					b.assistSetKF(rows[j].name, l)
				}
				break
			}
		}
	case e.Key == "Delete" && strings.HasPrefix(b.as.kf, "hist:"):
		name := "histdel:" + strings.TrimPrefix(b.as.kf, "hist:")
		b.assistHistoryClick(name)
		b.as.kf = ""
		if len(b.as.histRows) > 0 {
			b.assistTabMove(false)
		}
	case (e.Key == "Enter" || e.Key == " " || e.Code == "Space") && plain:
		name := b.as.kf
		if name == "model" {
			b.as.picker = !b.as.picker
			if b.as.picker {
				b.assistPickerOpened(l)
			}
		} else {
			b.assistClick(l, name, geom.Point{})
		}
		if name == "close" || !b.as.open {
			return true
		}
		// the control may be gone (Send became Stop, chip ran)
		valid := false
		for _, n := range b.assistFocusOrder(b.assistLayout(b.painter(nil))) {
			valid = valid || n == b.as.kf
		}
		if !valid {
			b.as.kf = ""
		}
	default:
		if accelMods(mods) || mods.Alt() || isCopilotKey(e) || strings.HasPrefix(e.Key, "F") && len(e.Key) > 1 {
			b.shortcut(e)
		}
	}
	b.as.dirty = true
	return true
}

// paintAssistFocusRing draws the keyboard focus ring of a panel button.
func (b *Browser) paintAssistFocusRing(p *painter, l assistLayout) {
	if !b.as.focus || b.as.kf == "" || !b.as.kfRing {
		return
	}
	r := b.assistItemRect(l, b.as.kf)
	if r.Empty() {
		return
	}
	rad := 6.0
	if strings.HasPrefix(b.as.kf, "chip:") {
		rad = r.H() / 2
	}
	p.strokeRound(r.Inset(-1, -1, -1, -1), rad, 2, colFocus)
}

// focusAssistPane gives the keyboard to the panel's input (F6).
func (b *Browser) focusAssistPane() {
	if !b.as.open {
		return
	}
	if b.addrFocus {
		b.blurAddress()
	}
	b.acc.kfocus = ""
	b.as.focus, b.as.kf, b.as.kfRing = true, "", false
	b.as.dirty, b.dirtyCh = true, true
	b.updateTextInputRect()
}

// ---------------------------------------------------------------------------
// Input methods

// assistComposition shows the preedit in the panel's input (true if the
// input has the keyboard).
func (b *Browser) assistComposition(e platform.CompositionEvent) bool {
	if b.as == nil || !b.as.open || !b.as.focus || b.as.kf != "" || b.addrFocus {
		return false
	}
	f := &b.as.field
	switch e.Kind {
	case platform.CompositionUpdate:
		if len(e.Text) <= 1024 {
			f.preedit = cleanMultiline(strings.ReplaceAll(e.Text, "\n", " "))
		}
	default:
		f.preedit = ""
	}
	f.ver++
	b.as.dirty = true
	b.updateTextInputRect()
	return true
}

// assistCaretDev is the input's caret in window device px (ok false when
// the input does not have the keyboard).
func (b *Browser) assistCaretDev() (image.Rectangle, bool) {
	if b.as == nil || !b.as.open || !b.as.focus || b.as.kf != "" || b.addrFocus {
		return image.Rectangle{}, false
	}
	p := b.painter(nil)
	l := b.assistLayout(p)
	c := b.as.field.caretRect(p, l.text.W())
	c = c.Translate(l.text.Min.X, l.text.Min.Y)
	return b.assistDevRect(c), true
}

// ---------------------------------------------------------------------------
// Accessibility tree

// assistPanelAX adds the open panel's nodes (a11y.go buildChrome).
func (b *Browser) assistPanelAX(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node, focus a11y.NodeID) ([]a11y.NodeID, []a11y.Node, a11y.NodeID) {
	if b.as == nil || !b.as.open || b.assistW() <= 0 {
		return kids, rest, focus
	}
	p := b.painter(nil)
	l := b.assistLayout(p)
	pr := b.assistRect()
	win := func(r geom.Rect) geom.Rect { return r.Translate(pr.Min.X, pr.Min.Y) }
	panel := a11y.Node{ID: axAssistPanel, Parent: axWindow, Role: a11y.RoleComplementary, Name: i18n.T("assistant_a11y.panel", "AI assistant"),
		NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateVertical, Bounds: b.dev(pr)}
	var nodes []a11y.Node
	add := func(n a11y.Node, parent a11y.NodeID) {
		n.Parent = parent
		nodes = append(nodes, n)
		if parent == axAssistPanel {
			panel.Children = append(panel.Children, n.ID)
		}
	}
	focused := func(n *a11y.Node, name string) {
		if b.as.focus && b.as.kf == name && !b.addrFocus {
			n.States |= a11y.StateFocused
			if b.as.kfRing {
				n.States |= a11y.StateFocusVisible
			}
			focus = n.ID
		}
	}
	button := func(id a11y.NodeID, name, label string, r geom.Rect) a11y.Node {
		n := btn(id, "as:"+name, label, true, win(r))
		n.States &^= a11y.StateFocused | a11y.StateFocusVisible
		focused(&n, name)
		return n
	}
	ok, why := b.assistEnabled()
	// header
	if c, have := b.currentChoice(); have && ok {
		n := button(axAssistModel, "model", i18n.T("assistant_a11y.model", "Model: {model}", "model", c.label), l.model)
		n.HasPopup = "listbox"
		n.States |= a11y.StateHasPopup
		if b.as.picker {
			n.States |= a11y.StateExpanded
		} else {
			n.States |= a11y.StateCollapsed
		}
		add(n, axAssistPanel)
	}
	if !l.history.Empty() {
		n := button(axAssistHistory, "history", i18n.T("assistant_a11y.saved_chats", "Saved chats"), l.history)
		n.Role = a11y.RoleToggleButton
		n.States |= a11y.StatePressable
		if b.as.history {
			n.States |= a11y.StatePressed
		}
		add(n, axAssistPanel)
	}
	nc := button(axAssistNew, "new", i18n.T("assistant_a11y.new_chat", "New chat"), l.newChat)
	if !ok {
		nc.States &^= a11y.StateFocusable
		nc.States |= a11y.StateDisabled
		nc.Actions = 0
	}
	add(nc, axAssistPanel)
	cl := button(axAssistClose, "close", i18n.T("assistant_a11y.close", "Close the assistant"), l.close)
	cl.KeyShortcuts = assistShortcut()
	add(cl, axAssistPanel)
	// model picker
	if b.as.picker {
		if x := b.assistApp(); x != nil {
			lb := a11y.Node{ID: axAssistPicker, Role: a11y.RoleListBox, Name: i18n.T("assistant_a11y.models", "Models"), NameFrom: a11y.NameFromAttribute,
				States: a11y.StateShowing | a11y.StateVertical, Bounds: b.dev(win(b.modelPickerRect(l)))}
			cur, _ := b.currentChoice()
			var opts []a11y.Node
			for i, c := range x.modelChoices(x.settings()) {
				if i >= assistAXOptions {
					break
				}
				o := btn(axAssistOption+a11y.NodeID(i), "as:pick:"+strconv.Itoa(i), c.label, true, win(geom.RectXYWH(0, 0, 0, 0)))
				o.Role = a11y.RoleOption
				o.Parent = axAssistPicker
				o.PosInSet, o.SetSize = int32(i+1), int32(min(len(x.modelChoices(x.settings())), assistAXOptions))
				o.States |= a11y.StateSelectable
				if c == cur {
					o.States |= a11y.StateSelected
				}
				lb.Children = append(lb.Children, o.ID)
				opts = append(opts, o)
			}
			add(lb, axAssistPanel)
			nodes = append(nodes, opts...)
		}
	}
	// content: chat log, saved chats or the reason the assistant is off
	switch {
	case b.as.history:
		lst := a11y.Node{ID: axAssistHList, Role: a11y.RoleList, Name: i18n.T("assistant_a11y.saved_chats", "Saved chats"), NameFrom: a11y.NameFromAttribute,
			States: a11y.StateShowing | a11y.StateVertical, Bounds: b.dev(win(l.content))}
		var rows []a11y.Node
		k := 0
		for i, hr := range b.as.histRows {
			if hr.name == "histclear" {
				continue
			}
			if k >= assistAXItems || i >= len(b.as.histList) {
				break
			}
			c := b.as.histList[i]
			r := b.assistItemRect(l, hr.name)
			n := button(axAssistItem+a11y.NodeID(k), hr.name, i18n.T("assistant_a11y.open_chat", "Open chat: {title}", "title", c.Title), r)
			n.Description = i18n.T("assistant_a11y.chat_meta", "{date}, {n, plural, one {# message} other {# messages}}", "date", i18n.DateTime(c.Updated), "n", c.Items)
			n.Parent = axAssistHList
			lst.Children = append(lst.Children, n.ID)
			rows = append(rows, n)
			if k < assistAXCopies {
				d := button(axAssistCopy+a11y.NodeID(k), "histdel:"+strconv.Itoa(i), i18n.T("assistant_a11y.delete_chat", "Delete chat: {title}", "title", c.Title), geom.Rect{})
				d.Parent = axAssistHList
				lst.Children = append(lst.Children, d.ID)
				rows = append(rows, d)
			}
			k++
		}
		add(lst, axAssistPanel)
		nodes = append(nodes, rows...)
		if len(b.as.histRows) > 0 && b.as.histRows[len(b.as.histRows)-1].name == "histclear" {
			add(button(axAssistHClear, "histclear", i18n.T("assistant_extras.delete_all", "Delete all saved chats"), b.assistItemRect(l, "histclear")), axAssistPanel)
		}
	case !ok:
		add(a11y.Node{ID: axAssistOff, Role: a11y.RoleStaticText, Name: why, NameFrom: a11y.NameFromContents,
			States: a11y.StateShowing, Bounds: b.dev(win(l.content))}, axAssistPanel)
		if !b.as.settingsBtn.Empty() {
			add(button(axAssistSettBtn, "settings", i18n.T("assistant_panel.open_settings", "Open settings"), b.as.settingsBtn), axAssistPanel)
		}
	default:
		lg := a11y.Node{ID: axAssistLog, Role: a11y.RoleLog, Name: i18n.T("assistant_extras.chat", "Chat"), NameFrom: a11y.NameFromAttribute,
			States: a11y.StateShowing | a11y.StateVertical, Bounds: b.dev(win(l.content)), Live: "polite", LiveRelevant: "additions"}
		b.as.mu.Lock()
		items := b.as.chatSnapshot()
		running := b.as.running
		b.as.mu.Unlock()
		if running {
			lg.States |= a11y.StateBusy
		}
		start := max(0, len(items)-assistAXItems)
		var rows []a11y.Node
		for k, it := range items[start:] {
			n := a11y.Node{ID: axAssistItem + a11y.NodeID(k), Parent: axAssistLog, Role: a11y.RoleArticle,
				NameFrom: a11y.NameFromContents, States: a11y.StateShowing, Live: "polite"}
			n.Name = assistItemSpeech(it)
			n.Description = assistItemRole(it)
			// the text as displayed, where the chat selection is exposed
			// (assistant_select.go assistAXSel)
			txt, hasText := b.assistAXText(it, k, l.w-2*assistPad, geom.Rect{})
			if hasText {
				n.Children = []a11y.NodeID{txt.ID}
			}
			lg.Children = append(lg.Children, n.ID)
			rows = append(rows, n)
			if hasText {
				rows = append(rows, txt)
			}
		}
		for i, c := range b.as.copies {
			if i >= assistAXCopies {
				break
			}
			n := button(axAssistCopy+a11y.NodeID(i), "copy:"+strconv.Itoa(i), c.label, b.assistItemRect(l, "copy:"+strconv.Itoa(i)))
			n.Parent = axAssistLog
			lg.Children = append(lg.Children, n.ID)
			rows = append(rows, n)
		}
		if !b.as.retryBtn.Empty() {
			n := button(axAssistRetry, "retry", i18n.T("assistant_panel.retry", "Retry"), b.assistItemRect(l, "retry"))
			n.Parent = axAssistLog
			lg.Children = append(lg.Children, n.ID)
			rows = append(rows, n)
		}
		add(lg, axAssistPanel)
		nodes = append(nodes, rows...)
	}
	// confirmation
	if c := b.as.confirm; c != nil {
		dlg := a11y.Node{ID: axAssistConfirm, Role: a11y.RoleAlertDialog, Name: assistConfirmHead(c), NameFrom: a11y.NameFromAttribute,
			Description: b.confirmSpeech(), States: a11y.StateShowing, Bounds: b.dev(win(l.confirm))}
		al := button(axAssistAllow, "allow", i18n.T("common.allow", "Allow"), l.allow)
		dn := button(axAssistDeny, "deny", i18n.T("assistant_mode.deny", "Deny"), l.deny)
		al.Parent, dn.Parent = axAssistConfirm, axAssistConfirm
		dlg.Children = []a11y.NodeID{axAssistDeny, axAssistAllow}
		add(dlg, axAssistPanel)
		nodes = append(nodes, dn, al)
	}
	// mode button and menu, YOLO dialog
	if !l.mode.Empty() {
		id := b.assistModeNow()
		_, label := modeInfo(id)
		n := button(axAssistModeBtn, "modebtn", i18n.T("assistant_a11y.mode_btn", "Mode: {mode}", "mode", label), l.mode)
		n.HasPopup = "menu"
		n.States |= a11y.StateHasPopup
		if b.as.md.menu {
			n.States |= a11y.StateExpanded
		} else {
			n.States |= a11y.StateCollapsed
		}
		add(n, axAssistPanel)
		if b.as.md.menu {
			mn := a11y.Node{ID: axAssistModeMnu, Role: a11y.RoleMenu, Name: i18n.T("assistant_a11y.mode", "Mode"), NameFrom: a11y.NameFromAttribute,
				States: a11y.StateShowing | a11y.StateVertical, Bounds: b.dev(win(b.modeMenuRect(l)))}
			var opts []a11y.Node
			for i, m := range assistModes {
				_, mlabel := modeInfo(m.id)
				o := btn(axAssistModeOpt+a11y.NodeID(i), "as:mode:"+m.id, mlabel, true, win(geom.RectXYWH(0, 0, 0, 0)))
				o.Role = a11y.RoleMenuItemRadio
				o.Description = modeDesc(m.id)
				o.Parent = axAssistModeMnu
				o.PosInSet, o.SetSize = int32(i+1), int32(len(assistModes))
				o.States |= a11y.StateCheckable
				if m.id == id {
					o.States |= a11y.StateChecked
				}
				if b.as.md.menuSel == i && b.as.kf == "modebtn" {
					o.States |= a11y.StateFocused
				}
				mn.Children = append(mn.Children, o.ID)
				opts = append(opts, o)
			}
			add(mn, axAssistPanel)
			nodes = append(nodes, opts...)
		}
	}
	if d := b.as.md.dlg; d != nil {
		card, check, cancel, enable := b.yoloDialogRect(l)
		dlg := a11y.Node{ID: axAssistYolo, Role: a11y.RoleAlertDialog, Name: i18n.T("assistant_mode.yolo_title", "Turn on YOLO mode?"), NameFrom: a11y.NameFromAttribute,
			Description: yoloWarningText(), States: a11y.StateShowing | a11y.StateModal, Bounds: b.dev(win(card))}
		ck := button(axAssistYoloChk, "yolo:check", i18n.T("assistant_mode.yolo_risks", "I understand the risks"), check)
		ck.Role = a11y.RoleCheckBox
		ck.States |= a11y.StateCheckable
		if d.ticked {
			ck.States |= a11y.StateChecked
		}
		no := button(axAssistYoloNo, "yolo:cancel", i18n.T("common.cancel", "Cancel"), cancel)
		yes := button(axAssistYoloYes, "yolo:enable", i18n.T("assistant_mode.yolo_enable", "Enable YOLO"), enable)
		if !d.ticked {
			yes.States |= a11y.StateDisabled
		}
		ck.Parent, no.Parent, yes.Parent = axAssistYolo, axAssistYolo, axAssistYolo
		dlg.Children = []a11y.NodeID{axAssistYoloChk, axAssistYoloNo, axAssistYoloYes}
		add(dlg, axAssistPanel)
		nodes = append(nodes, ck, no, yes)
	}
	// privacy note, chips, input, send
	if c, have := b.currentChoice(); have && ok {
		if x := b.assistApp(); x != nil {
			s := x.settings()
			note := i18n.T("assistant_panel.privacy_note", "Messages and the pages the assistant reads go to {provider}", "provider", providerName(s, c.provider))
			if h := providerHost(s, c.provider); h != "" {
				note = i18n.T("assistant_panel.privacy_note_host", "Messages and the pages the assistant reads go to {provider} ({host})", "provider", providerName(s, c.provider), "host", h)
			}
			add(a11y.Node{ID: axAssistNote, Role: a11y.RoleStaticText, NameFrom: a11y.NameFromContents, States: a11y.StateShowing,
				Name: note, Bounds: b.dev(win(l.note))}, axAssistPanel)
		}
	}
	for i, c := range l.chips {
		if i >= 3 {
			break
		}
		n := button(axAssistChip+a11y.NodeID(i), "chip:"+c.name, c.label, c.r)
		if c.disabled {
			n.States = n.States&^(a11y.StateFocusable|a11y.StateFocused) | a11y.StateDisabled
			n.Actions = 0
		}
		add(n, axAssistPanel)
	}
	in := btn(axAssistInput, "as:input", i18n.T("assistant_a11y.input", "Message to the assistant"), true, win(l.input))
	in.States &^= a11y.StateFocused | a11y.StateFocusVisible
	in.Role = a11y.RoleTextField
	in.Value = b.as.field.text()
	in.Placeholder = i18n.T("assistant_a11y.placeholder", "Ask anything, or tell the assistant what to do")
	in.States |= a11y.StateEditable | a11y.StateMultiline
	in.Actions = a11y.ActDefault | a11y.ActFocus | a11y.ActSetValue
	in.Description = i18n.T("assistant_a11y.input_desc", "Enter sends, Shift+Enter adds a line")
	if !ok {
		in.States = in.States&^(a11y.StateEditable) | a11y.StateReadOnly
	}
	s0, s1 := b.as.field.sel()
	in.SelStart, in.SelEnd = int32(s0), int32(s1)
	focused(&in, "")
	add(in, axAssistPanel)
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	label := i18n.T("assistant_a11y.send", "Send")
	if running {
		label = i18n.T("assistant_a11y.stop", "Stop")
	}
	sn := button(axAssistSend, "send", label, l.send)
	if !running && (!ok || strings.TrimSpace(b.as.field.text()) == "") {
		sn.States = sn.States&^a11y.StateFocusable | a11y.StateDisabled
	}
	add(sn, axAssistPanel)
	kids = append(kids, axAssistPanel)
	rest = append(rest, panel)
	rest = append(rest, nodes...)
	return kids, rest, focus
}

func assistConfirmHead(c *assistConfirm) string {
	if c.act.Reason != "" {
		return assistReasonHead(c.act.Reason)
	}
	return i18n.T("assistant_mode.allow_action", "Allow this action?")
}

// assistItemRole describes a chat row's kind for screen readers.
func assistItemRole(it *chatItem) string {
	switch it.kind {
	case chatUser:
		return i18n.T("assistant_a11y.role_you", "You")
	case chatAssistant:
		return i18n.T("assistant_a11y.role_assistant", "Assistant")
	case chatTool:
		return i18n.T("assistant_a11y.role_action", "Action")
	case chatError:
		return i18n.T("assistant_a11y.role_error", "Error")
	}
	return i18n.T("assistant_a11y.role_note", "Note")
}

// assistItemSpeech is a chat row's text for screen readers (at most 4000
// runes; Markdown markers are left as they are).
func assistItemSpeech(it *chatItem) string {
	s := it.text
	if it.kind == chatTool {
		s = it.title
		sum := it.summary
		if it.running {
			sum = i18n.T("assistant_a11y.running", "running")
		}
		if sum != "" {
			s += ": " + sum
		}
		if it.detail != "" {
			s += " (" + it.detail + ")"
		}
	}
	return cleanAgentText(s, 4000)
}

// assistAXDirty reports whether the panel's nodes may have changed since
// they were published (a11y.go a11ySync).
func (b *Browser) assistAXDirty() bool {
	if b.as == nil || (!b.as.open && b.as.axState.ver == 0) {
		return false
	}
	b.as.mu.Lock()
	v := b.as.ver
	b.as.mu.Unlock()
	st := &b.as.axState
	return b.as.dirty || v != st.ver || st.val != b.as.field.text() || st.caret != b.as.field.caret || len(st.announce) > 0 || len(st.alert) > 0 || st.confirm != b.as.confirm
}

// assistAXEvents returns the announcements since the last publish
// (finished answers and tool rows, notices and errors; confirmations as
// alerts). reset: the tree was rebuilt; nothing old is announced.
func (b *Browser) assistAXEvents(reset bool) []a11y.Event {
	if b.as == nil {
		return nil
	}
	st := &b.as.axState
	if st.announced == nil {
		st.announced = map[*chatItem]bool{}
	}
	b.as.mu.Lock()
	items := b.as.chat
	st.ver = b.as.ver
	var polite, assertive []string
	keep := make(map[*chatItem]bool, len(items))
	for _, it := range items {
		final := it.kind != chatUser && !(it.kind == chatAssistant && !it.done) && !(it.kind == chatTool && it.running)
		if !final {
			continue
		}
		keep[it] = true
		if st.announced[it] || reset || !b.as.open {
			continue
		}
		s := assistItemSpeech(it)
		if s == "" {
			continue
		}
		if it.kind == chatError {
			assertive = append(assertive, s)
		} else {
			polite = append(polite, s)
		}
	}
	b.as.mu.Unlock()
	st.announced = keep
	polite = append(polite, st.announce...)
	assertive = append(assertive, st.alert...)
	st.announce, st.alert = nil, nil
	var evs []a11y.Event
	if !b.as.open {
		st.confirm = nil
		return nil
	}
	if c := b.as.confirm; c != nil && c != st.confirm && !reset {
		evs = append(evs, a11y.Event{Kind: a11y.EventAlert, Node: axAssistConfirm})
		assertive = append(assertive, assistConfirmHead(c)+" "+c.act.Title)
	}
	st.confirm = b.as.confirm
	// the input's text and caret
	val, caret := b.as.field.text(), b.as.field.caret
	if !reset && val != st.val {
		evs = append(evs, textEvents(axAssistInput, st.val, val)...)
	}
	if !reset && b.as.focus && b.as.kf == "" && (caret != st.caret || val != st.val) {
		evs = append(evs, a11y.Event{Kind: a11y.EventCaretMoved, Node: axAssistInput, Offset: caret})
	}
	st.val, st.caret = val, caret
	node := axAssistLog
	if b.as.history {
		node = axAssistPanel
	}
	if len(polite) > 0 {
		evs = append(evs, a11y.Event{Kind: a11y.EventLiveRegionChanged, Node: node, Text: cleanAgentText(strings.Join(polite, "\n"), 8000), Str: "polite"})
	}
	if len(assertive) > 0 {
		evs = append(evs, a11y.Event{Kind: a11y.EventLiveRegionChanged, Node: axAssistPanel, Text: cleanAgentText(strings.Join(assertive, "\n"), 4000), Str: "assertive"})
	}
	return evs
}

// assistAXAction runs an assistive technology action on a panel node
// (names "as:…"; a11y.go chromeAction).
func (b *Browser) assistAXAction(name string, a a11y.Action) {
	name = strings.TrimPrefix(name, "as:")
	if b.as == nil || !b.as.open {
		return
	}
	l := b.assistLayout(b.painter(nil))
	if name == "input" {
		f := &b.as.field
		switch a.Kind {
		case a11y.DoDefault, a11y.DoFocus:
			b.focusAssistPane()
		case a11y.DoSetValue:
			b.focusAssistPane()
			f.set(a.Str)
		case a11y.DoBlur:
			b.as.focus = false
		}
		b.as.dirty = true
		return
	}
	switch a.Kind {
	case a11y.DoDefault, a11y.DoSelect:
		b.as.focus = true
		if name == "model" {
			b.as.picker = !b.as.picker
			b.as.dirty = true
			return
		}
		b.assistClick(l, name, geom.Point{})
	case a11y.DoFocus:
		if b.addrFocus {
			b.blurAddress()
		}
		b.as.focus = true
		b.assistSetKF(name, l)
	case a11y.DoBlur:
		b.as.focus = false
	case a11y.DoExpand:
		if name == "model" {
			b.as.picker = true
		}
	case a11y.DoCollapse:
		if name == "model" {
			b.as.picker = false
		}
	}
	b.as.dirty = true
}
