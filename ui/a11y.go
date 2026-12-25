package ui

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"browser/a11y"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
)

// The chrome's accessibility tree. The ui owns the a11y.Hub of the
// window: its root tree is the chrome (window -> tab list, toolbar, menu
// popup, web view), built by hand on the ui goroutine; each tab's page
// builds its own tree (engine.Page.SetAccessibility) that the web view
// node grafts (Node.ChildTree). Nothing is built while the hub is not
// Active (no assistive technology listens).

// Fixed node ids of the chrome tree; tabs get ids from tabIDBase up.
const (
	axWindow     a11y.NodeID = 1
	axTabList    a11y.NodeID = 2
	axToolbar    a11y.NodeID = 3
	axWebView    a11y.NodeID = 4
	axNewTab     a11y.NodeID = 5
	axTabSearch  a11y.NodeID = 6
	axBack       a11y.NodeID = 10
	axForward    a11y.NodeID = 11
	axReload     a11y.NodeID = 12
	axAddr       a11y.NodeID = 13
	axStar       a11y.NodeID = 14
	axMenuBtn    a11y.NodeID = 15
	axSite       a11y.NodeID = 16
	axShield     a11y.NodeID = 17
	axDownloads  a11y.NodeID = 18
	axPrivate    a11y.NodeID = 19 // "Private" label (private.go)
	axMenu       a11y.NodeID = 20
	axMenuRow    a11y.NodeID = 100 // popup rows: axMenuRow + index
	axBar        a11y.NodeID = 21
	axBarChevron a11y.NodeID = 22
	axBarOther   a11y.NodeID = 23
	axBarItem    a11y.NodeID = 200 // bookmarks bar buttons: axBarItem + index
	tabIDBase    a11y.NodeID = 1000
	maxAxRows                = popMaxRows
)

// chromeAX is the accessibility state of a window.
type chromeAX struct {
	hub   *a11y.Hub
	root  *a11y.Mirror
	stop  func()
	unsub func()

	trees  map[*tab]*a11y.Mirror
	tabIDs map[*tab]a11y.NodeID
	nextID a11y.NodeID

	active bool                      // hub active as last seen on the ui goroutine
	last   map[a11y.NodeID]a11y.Node // nodes as last published
	focus  a11y.NodeID
	addr   string
	caret  int
	popup  popupKind

	// names maps node ids to chrome item names for the action handler
	// (written on the ui goroutine, read there too: actions are posted)
	names map[a11y.NodeID]string

	stopMu sync.Mutex
}

// initAccessibility creates the window's hub and root tree and, for a
// real platform window, starts the platform bridge (in the background:
// connecting to the accessibility bus must not delay start-up).
func (b *Browser) initAccessibility() {
	ax := &chromeAX{
		hub: a11y.NewHub(), trees: map[*tab]*a11y.Mirror{}, tabIDs: map[*tab]a11y.NodeID{},
		nextID: tabIDBase, names: map[a11y.NodeID]string{},
	}
	ax.root = ax.hub.NewTree()
	ax.hub.SetRoot(ax.root)
	ax.root.SetHandler(chromeHandler{b}, nil)
	ax.unsub = ax.hub.OnActive(func(bool) {
		b.postUser(func() { b.dirtyCh = true; b.a11ySync() })
	})
	b.acc.ax = ax
	if b.cfg.Window == nil && os.Getenv("BROWSER_NO_A11Y") == "" {
		win := b.win
		go func() {
			stop, err := platform.StartAccessibility(win, ax.hub, platform.AccessibilityOptions{AppName: brand.Name})
			if err != nil {
				if os.Getenv("BROWSER_A11Y_DEBUG") != "" {
					fmt.Fprintln(os.Stderr, "accessibility:", err)
				}
				return
			}
			ax.stopMu.Lock()
			ax.stop = stop
			ax.stopMu.Unlock()
		}()
	}
}

// stopAccessibility stops the platform bridge (Run's exit).
func (b *Browser) stopAccessibility() {
	ax := b.acc.ax
	if ax == nil {
		return
	}
	ax.unsub()
	ax.stopMu.Lock()
	stop := ax.stop
	ax.stop = nil
	ax.stopMu.Unlock()
	if stop != nil {
		stop()
	}
}

// Hub returns the window's accessibility hub (tests, embedding).
func (b *Browser) Hub() *a11y.Hub {
	if b.acc.ax == nil {
		return nil
	}
	return b.acc.ax.hub
}

// a11ySync brings the page trees and the chrome tree up to date (ui
// goroutine; called before every repaint). Cheap when the hub is
// inactive or nothing in the chrome changed.
func (b *Browser) a11ySync() {
	ax := b.acc.ax
	if ax == nil {
		return
	}
	active := ax.hub.Active()
	if !active {
		if ax.active {
			// stop every page tree
			for t := range ax.trees {
				t.page.SetAccessibility(nil)
			}
			ax.active = false
			ax.last = nil
		}
		if len(ax.trees) > 0 {
			// drop the trees of closed tabs (new tabs get one on activation)
			live := make(map[*tab]bool, len(b.tabs))
			for _, t := range b.tabs {
				live[t] = true
			}
			for t, m := range ax.trees {
				if !live[t] {
					ax.hub.RemoveTree(m)
					delete(ax.trees, t)
					delete(ax.tabIDs, t)
				}
			}
		}
		return
	}
	reset := !ax.active
	if reset {
		for t, m := range ax.trees {
			t.page.SetAccessibility(m)
		}
	}
	ax.active = true
	changed := b.reconcileTrees()
	if !reset && !changed && !b.dirtyCh && ax.popup == b.pop.kind && b.pop.kind == popupNone && !b.assistAXDirty() {
		return
	}
	b.publishChrome(reset)
}

// reconcileTrees creates a page tree for every new tab and drops the
// trees of closed tabs; true if the tab set changed.
func (b *Browser) reconcileTrees() bool {
	ax := b.acc.ax
	changed := false
	live := make(map[*tab]bool, len(b.tabs))
	for _, t := range b.tabs {
		live[t] = true
		if ax.trees[t] == nil {
			m := ax.hub.NewTree()
			ax.trees[t] = m
			t.page.SetAccessibility(m)
			changed = true
		}
		if ax.tabIDs[t] == 0 {
			ax.tabIDs[t] = ax.nextID
			ax.nextID += 2 // tab, its close button
		}
	}
	for t, m := range ax.trees {
		if !live[t] {
			ax.hub.RemoveTree(m)
			delete(ax.trees, t)
			delete(ax.tabIDs, t)
			changed = true
		}
	}
	// every tab tree sits below the chrome, in the page area
	px := float64(b.pageX()) // vtabs.go: right of the vertical tabs
	pr := geom.Rect{Min: geom.Pt(px, float64(b.ch)), Max: geom.Pt(float64(b.w), float64(b.h))}
	for _, m := range ax.trees {
		m.SetOrigin(px, float64(b.ch), pr)
	}
	return changed
}

// dev converts a chrome px rectangle to window device px.
func (b *Browser) dev(r geom.Rect) geom.Rect {
	s := b.scale
	return geom.Rect{Min: geom.Pt(r.Min.X*s, r.Min.Y*s), Max: geom.Pt(r.Max.X*s, r.Max.Y*s)}
}

// buildChrome returns the chrome nodes (parents before children) and
// the focused node.
func (b *Browser) buildChrome() ([]a11y.Node, a11y.NodeID) {
	ax := b.acc.ax
	t := b.cur()
	names := map[a11y.NodeID]string{}
	var nodes []a11y.Node
	add := func(n a11y.Node) {
		if n.SelStart == 0 && n.SelEnd == 0 && !n.Role.IsTextField() {
			n.SelStart, n.SelEnd = -1, -1
		}
		nodes = append(nodes, n)
	}
	shown := b.chromeShown()
	focusName := b.focusedItem()
	focus := axWebView
	btn := func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node {
		n := a11y.Node{ID: id, Parent: axToolbar, Role: a11y.RoleButton, Name: name, NameFrom: a11y.NameFromAttribute,
			Bounds: b.dev(r), States: a11y.StateShowing}
		if enabled {
			n.States |= a11y.StateFocusable
			n.Actions = a11y.ActDefault | a11y.ActFocus
		} else {
			n.States |= a11y.StateDisabled
		}
		if focusName == item {
			n.States |= a11y.StateFocused | a11y.StateFocusVisible
			focus = id
		}
		names[id] = item
		return n
	}

	title := brand.Name
	if t != nil {
		title = tabTitle(t) + " - " + brand.Name
	}
	win := a11y.Node{ID: axWindow, Role: a11y.RoleWindow, Name: title, NameFrom: a11y.NameFromAttribute,
		States: a11y.StateActive | a11y.StateShowing,
		Bounds: geom.Rect{Max: geom.Pt(float64(b.w), float64(b.h))}}
	var winKids []a11y.NodeID
	var rest []a11y.Node
	if shown {
		winKids = append(winKids, axTabList, axToolbar)
		// tab strip
		L := b.layoutStrip()
		rects := L.tabs
		tl := a11y.Node{ID: axTabList, Parent: axWindow, Role: a11y.RoleTabList, Name: i18n.T("a11y.tabs", "Tabs"),
			NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal,
			Bounds: b.dev(geom.RectXYWH(0, 0, b.uiW(), tabH))}
		for i, tb := range b.tabs {
			id := ax.tabIDs[tb]
			item := fmt.Sprintf("tab%d", i)
			var r geom.Rect
			if i < len(rects) {
				r = rects[i]
			}
			n := a11y.Node{ID: id, Parent: axTabList, Role: a11y.RoleTab, Name: tabTitle(tb),
				NameFrom: a11y.NameFromContents, Bounds: b.dev(r), PosInSet: int32(i + 1), SetSize: int32(len(b.tabs)),
				States:  a11y.StateFocusable | a11y.StateSelectable,
				Actions: a11y.ActDefault | a11y.ActFocus | a11y.ActSelect}
			if r.Empty() {
				n.States |= a11y.StateInvisible // in a collapsed group
			} else {
				n.States |= a11y.StateShowing
				if r.Max.X <= L.area.Min.X && !tb.x.pinned || r.Min.X >= L.area.Max.X && !tb.x.pinned {
					n.States |= a11y.StateOffscreen // scrolled out of the strip
				}
			}
			if tb.x.pinned {
				n.Description = i18n.T("a11y.pinned", "Pinned")
			}
			if tb.x.group != nil && tb.x.group.title != "" {
				n.Description = strings.TrimSpace(n.Description + " " + i18n.T("a11y.group", "Group {title}", "title", tb.x.group.title))
			}
			if i == b.active {
				n.States |= a11y.StateSelected
			}
			if tb.loading {
				n.States |= a11y.StateBusy
			}
			if focusName == item {
				n.States |= a11y.StateFocused | a11y.StateFocusVisible
				focus = id
			}
			names[id] = item
			tl.Children = append(tl.Children, id)
			var cb a11y.Node
			if !r.Empty() && b.tabShowsClose(i, r) {
				n.Children = []a11y.NodeID{id + 1}
				cb = a11y.Node{ID: id + 1, Parent: id, Role: a11y.RoleButton, Name: i18n.T("common.close", "Close"), NameFrom: a11y.NameFromAttribute,
					Bounds: b.dev(tabCloseRect(r)), States: a11y.StateShowing, Actions: a11y.ActDefault}
				names[id+1] = fmt.Sprintf("close%d", i)
			}
			rest = append(rest, n)
			if cb.ID != 0 {
				rest = append(rest, cb)
			}
		}
		ts := a11y.Node{ID: axTabSearch, Parent: axTabList, Role: a11y.RoleButton, Name: i18n.T("a11y.search_tabs", "Search tabs"),
			NameFrom: a11y.NameFromAttribute, Bounds: b.dev(L.search), KeyShortcuts: accelLabel(true, "A"),
			States: a11y.StateShowing | a11y.StateFocusable, Actions: a11y.ActDefault | a11y.ActFocus}
		if focusName == "tabsearch" {
			ts.States |= a11y.StateFocused | a11y.StateFocusVisible
			focus = axTabSearch
		}
		names[axTabSearch] = "tabsearch"
		nt := a11y.Node{ID: axNewTab, Parent: axTabList, Role: a11y.RoleButton, Name: i18n.T("a11y.new_tab", "New Tab"),
			NameFrom: a11y.NameFromAttribute, Bounds: b.dev(L.plus), KeyShortcuts: accelLabel(false, "T"),
			States: a11y.StateShowing | a11y.StateFocusable, Actions: a11y.ActDefault | a11y.ActFocus}
		if focusName == "newtab" {
			nt.States |= a11y.StateFocused | a11y.StateFocusVisible
			focus = axNewTab
		}
		names[axNewTab] = "newtab"
		tl.Children = append(tl.Children, axNewTab, axTabSearch)
		if b.vtabsOn() {
			rest = b.vtA11yFix(&tl, rest, &nt, names, focusName, &focus) // vtabs_paint.go
		}
		rest = append([]a11y.Node{tl}, append(rest, nt, ts)...)
		winKids, rest = b.csdAXNodes(winKids, rest, names) // csd.go: window control buttons

		// toolbar
		tb := a11y.Node{ID: axToolbar, Parent: axWindow, Role: a11y.RoleToolbar, Name: i18n.T("a11y.navigation", "Navigation"),
			NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal,
			Bounds: b.dev(geom.RectXYWH(0, tabH, b.uiW(), toolH))}
		var kids []a11y.Node
		kids = append(kids, btn(axBack, "back", i18n.T("a11y.back", "Back"), t != nil && t.back, b.buttonRect("back")))
		kids = append(kids, btn(axForward, "forward", i18n.T("a11y.forward", "Forward"), t != nil && t.fwd, b.buttonRect("forward")))
		reload := i18n.T("a11y.reload", "Reload")
		if t != nil && (t.loading || t.hung) {
			reload = i18n.T("a11y.stop", "Stop")
		}
		kids = append(kids, btn(axReload, "reload", reload, t != nil, b.buttonRect("reload")))
		if b.siteIconShown() {
			kids = append(kids, btn(axSite, "siteinfo", i18n.T("a11y.site_info", "View site information"), true, b.siteIconRect()))
			if b.tabSecurityKind(t) == siteSecureUserCA { // siteinfo.go: the state the icon shows
				kids[len(kids)-1].Name = i18n.T("siteinfo.secure_user_ca", "Secure connection, verified by a certificate you added")
				kids[len(kids)-1].Description = i18n.T("a11y.site_info", "View site information")
			}
			kids[len(kids)-1].HasPopup = "dialog"
			kids[len(kids)-1].States |= a11y.StateHasPopup
		}
		addr := a11y.Node{ID: axAddr, Parent: axToolbar, Role: a11y.RoleTextField, Name: i18n.T("a11y.address_bar", "Address and search bar"),
			NameFrom: a11y.NameFromAttribute, Value: string(b.addr), Placeholder: addrPlaceholder(), // browser.go
			Bounds: b.dev(b.addressRect()), KeyShortcuts: accelLabel(false, "L"),
			States:  a11y.StateShowing | a11y.StateFocusable | a11y.StateEditable | a11y.StateSingleLine | a11y.StateAutocomplete,
			Actions: a11y.ActDefault | a11y.ActFocus | a11y.ActSetValue, SelStart: -1, SelEnd: -1, AutoComplete: "both"}
		if b.addrFocus {
			addr.States |= a11y.StateFocused | a11y.StateFocusVisible
			s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
			addr.SelStart, addr.SelEnd = int32(s0), int32(s1)
			focus = axAddr
		}
		names[axAddr] = "addr"
		kids = append(kids, addr)
		if b.readerShown() {
			kids = append(kids, b.readerAX(btn)) // reader.go
		}
		if b.xlChipShown() {
			kids = append(kids, b.xlChipAX(btn)) // translate.go
		}
		if t != nil && bookmarkable(t.url) && b.starShown() {
			s := btn(axStar, "star", i18n.T("a11y.bookmark_tab", "Bookmark this tab"), true, b.starRect())
			s.Role = a11y.RoleToggleButton
			s.States |= a11y.StatePressable
			if b.isBookmarked(t) {
				s.States |= a11y.StatePressed
				s.Name = i18n.T("a11y.edit_bookmark", "Edit bookmark for this tab")
			}
			s.KeyShortcuts = accelLabel(false, "D")
			kids = append(kids, s)
		}
		if b.shieldShown() {
			kids = append(kids, b.shieldAX(btn)) // shield.go
		}
		kids = append(kids, b.jsAX(btn)...) // jsbutton.go: JavaScript, pin, theme
		if b.privateLabelShown() {
			kids = append(kids, b.privateLabelAX()) // private.go
		}
		if b.assistButtonShown() {
			kids = append(kids, b.assistButtonAX(btn)) // toolbar_custom.go
		}
		if b.downloadsButtonShown() {
			kids = append(kids, b.downloadsAX(btn)) // downloads.go
		}
		m := btn(axMenuBtn, "menu", i18n.T("a11y.menu_name", "Customize and control {name}", "name", brand.Name), true, b.menuButtonRect())
		m.HasPopup = "menu"
		m.States |= a11y.StateHasPopup
		if b.pop.kind == popupMenu {
			m.States |= a11y.StateExpanded
		} else {
			m.States |= a11y.StateCollapsed
		}
		kids = append(kids, m)
		b.toolbarAXShortcuts(kids) // toolbar_custom.go: shortcuts and tooltips
		for _, k := range kids {
			tb.Children = append(tb.Children, k.ID)
		}
		rest = append(rest, tb)
		rest = append(rest, kids...)

		// bookmarks bar
		if bar := b.barItems(); len(bar) > 0 {
			st := &b.fx.bar
			bb := a11y.Node{ID: axBar, Parent: axWindow, Role: a11y.RoleToolbar, Name: i18n.T("a11y.bookmarks", "Bookmarks"),
				NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal,
				Bounds: b.dev(b.barRect())}
			for _, item := range bar {
				var id a11y.NodeID
				var n a11y.Node
				switch item {
				case "bmchev":
					id = axBarChevron
					n = btn(id, item, i18n.T("a11y.hidden_bookmarks", "Hidden bookmarks"), true, st.chevron)
					n.HasPopup, n.States = "menu", n.States|a11y.StateHasPopup
				case "bmother":
					id = axBarOther
					n = btn(id, item, i18n.T("a11y.other_bookmarks", "Other bookmarks"), true, st.other)
					n.HasPopup, n.States = "menu", n.States|a11y.StateHasPopup
				default:
					i, _ := hitIndex(item, "bm")
					if i >= maxAxRows || i >= len(st.items) {
						continue
					}
					it := st.items[i].bm
					id = axBarItem + a11y.NodeID(i)
					n = btn(id, item, barLabel(it), true, st.items[i].rect)
					if it.Folder {
						n.HasPopup, n.States = "menu", n.States|a11y.StateHasPopup
					} else {
						n.Role = a11y.RoleLink
						n.URL = it.URL
						n.States |= a11y.StateLinked
					}
				}
				n.Parent = axBar
				bb.Children = append(bb.Children, id)
				rest = append(rest, n)
			}
			winKids = append(winKids, axBar)
			rest = append(rest, bb)
		}
	}
	winKids, rest, focus = b.agentAXNodes(btn, winKids, rest, focus)  // agent_ui.go: agent bar and prompt
	winKids, rest, focus = b.assistPanelAX(btn, winKids, rest, focus) // assistant_a11y.go: AI assistant panel
	winKids, rest = b.sessionBarAXNodes(btn, winKids, rest)           // sessionbar.go
	winKids, rest = b.jsBarAXNodes(btn, winKids, rest)                // jsinfobar.go
	winKids, rest = b.gpuBarAXNodes(btn, winKids, rest)               // gpuinfobar.go
	winKids, rest = b.xlBarAXNodes(btn, winKids, rest)                // translate_bar.go

	// open popup (menu or site information)
	if items := b.popupItems(); len(items) > 0 && b.pop.kind != popupNone {
		pr, rows := b.popupRect(items)
		menu := a11y.Node{ID: axMenu, Parent: axWindow, Role: a11y.RoleMenu, States: a11y.StateShowing | a11y.StateVertical,
			Bounds: b.dev(pr)}
		if b.pop.kind == popupSiteInfo {
			menu.Role = a11y.RoleDialog
			menu.Name = i18n.T("a11y.site_information", "Site information")
		} else if b.pop.kind == popupShield {
			menu.Role = a11y.RoleDialog
			menu.Name = i18n.T("a11y.content_blocking", "Content blocking")
		} else if b.pop.kind == popupTheme {
			menu.Name = i18n.T("a11y.appearance", "Appearance")
		} else if b.pop.kind == popupUAIdentity {
			menu.Role = a11y.RoleDialog
			menu.Name = i18n.T("uaid.site_item", "Browser identity for this site") // uaidentity.go
		} else if b.pop.kind == popupAutoplay {
			menu.Role = a11y.RoleDialog
			menu.Name = i18n.T("autoplay.label", "Autoplay") // autoplay.go
		} else if b.pop.kind == popupJS {
			menu.Name = "JavaScript" // jstier.go
		} else if b.pop.kind == popupToolbar {
			menu.Name = i18n.T("a11y.show_in_toolbar", "Show in toolbar") // toolbar_custom.go
		} else {
			menu.Name = i18n.T("a11y.menu", "Menu")
		}
		var rowNodes []a11y.Node
		for i, it := range items {
			if i >= maxAxRows {
				break
			}
			if it.kind == itemSep {
				continue
			}
			id := axMenuRow + a11y.NodeID(i)
			n := a11y.Node{ID: id, Parent: axMenu, Role: a11y.RoleMenuItem, Name: it.label, NameFrom: a11y.NameFromContents,
				KeyShortcuts: it.hint, States: a11y.StateShowing}
			if i < len(rows) {
				n.Bounds = b.dev(rows[i])
			}
			switch it.kind {
			case itemToggle:
				n.Role = a11y.RoleMenuItemCheckBox
				n.States |= a11y.StateCheckable
				if it.on {
					n.States |= a11y.StateChecked
				}
				n.KeyShortcuts = ""
				n.Description = it.hint
			case itemRadio:
				n.Role = a11y.RoleMenuItemRadio
				n.States |= a11y.StateCheckable
				if it.on {
					n.States |= a11y.StateChecked
				}
			case itemZoom:
				n.Name = i18n.T("a11y.zoom", "Zoom {pct}", "pct", i18n.Percent(b.zoomPercent()))
			case itemHeader, itemSecurity, itemNote:
				n.Role = a11y.RoleStaticText
				if it.hint != "" {
					n.Name = strings.TrimSpace(it.label + " " + it.hint)
				}
			case itemLink:
				n.Role = a11y.RoleLink
			}
			if it.focusable() {
				n.States |= a11y.StateFocusable
				n.Actions = a11y.ActDefault | a11y.ActFocus
			} else if it.disabled {
				n.States |= a11y.StateDisabled
			}
			if b.pop.focus == i {
				n.States |= a11y.StateFocused | a11y.StateFocusVisible
				focus = id
			}
			names[id] = fmt.Sprintf("row%d", i)
			menu.Children = append(menu.Children, id)
			rowNodes = append(rowNodes, n)
		}
		if focus == axWebView || focus == axMenuBtn || focus == axSite {
			focus = axMenu
		}
		winKids = append(winKids, axMenu)
		rest = append(rest, menu)
		rest = append(rest, rowNodes...)
	}

	// the current tab's document
	wv := a11y.Node{ID: axWebView, Parent: axWindow, Role: a11y.RoleWebView, States: a11y.StateShowing | a11y.StateFocusable,
		Bounds: geom.Rect{Min: geom.Pt(float64(b.pageX()), float64(b.ch)), Max: geom.Pt(float64(b.w), float64(b.h))}}
	if t != nil {
		wv.Name = tabTitle(t)
		if m := ax.trees[t]; m != nil {
			wv.ChildTree = m.ID()
		}
		if t.loading {
			wv.States |= a11y.StateBusy
		}
	}
	if focus == axWebView {
		wv.States |= a11y.StateFocused
	}
	winKids = append(winKids, axWebView)
	win.Children = winKids
	add(win)
	for _, n := range rest {
		add(n)
	}
	add(wv)
	ax.names = names
	return nodes, focus
}

// publishChrome builds the chrome tree and sends what changed to the
// root mirror, with events.
func (b *Browser) publishChrome(reset bool) {
	ax := b.acc.ax
	nodes, focus := b.buildChrome()
	u := &a11y.Update{Reset: reset || ax.last == nil, Root: axWindow, Focus: focus, Scale: 1,
		ViewW: float64(b.w), ViewH: float64(b.h)}
	if t := b.cur(); t != nil {
		u.Title, u.URL, u.Loading = tabTitle(t), t.url, t.loading
	}
	if b.addrFocus {
		u.Caret = a11y.Position{Node: axAddr, Offset: b.caret}
	}
	if a, f, ok := b.assistAXSel(); ok { // the assistant chat's selection (assistant_select.go)
		u.SelAnchor, u.SelFocus = a, f
	}
	cur := make(map[a11y.NodeID]a11y.Node, len(nodes))
	for _, n := range nodes {
		cur[n.ID] = n
		old, had := ax.last[n.ID]
		if u.Reset || !had || !sameNode(&old, &n) {
			u.Nodes = append(u.Nodes, n)
		}
		if u.Reset || !had {
			continue
		}
		if old.Name != n.Name && n.Role != a11y.RoleTextField {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventNameChanged, Node: n.ID})
		}
		if d := old.States ^ n.States; d != 0 {
			for bit := a11y.State(1); bit != 0 && bit <= d; bit <<= 1 {
				if d&bit != 0 && bit != a11y.StateFocused && bit != a11y.StateFocusVisible {
					u.Events = append(u.Events, a11y.Event{Kind: a11y.EventStateChanged, Node: n.ID, State: bit, On: n.States&bit != 0})
				}
			}
		}
		if !sameIDs(old.Children, n.Children) {
			u.Events = append(u.Events, childEvents(n.ID, old.Children, n.Children)...)
		}
	}
	if !u.Reset {
		for id := range ax.last {
			if _, ok := cur[id]; !ok {
				if p, ok := ax.last[id]; ok {
					if _, parentKept := cur[p.Parent]; parentKept || p.Parent == 0 {
						u.Removed = append(u.Removed, id)
					}
				}
			}
		}
	}
	// address bar text and caret
	addr := string(b.addr)
	if !u.Reset && addr != ax.addr {
		u.Events = append(u.Events, textEvents(axAddr, ax.addr, addr)...)
	}
	if !u.Reset && b.addrFocus && b.caret != ax.caret {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventCaretMoved, Node: axAddr, Offset: b.caret})
	}
	if focus != ax.focus || u.Reset {
		if !u.Reset || focus != axWebView {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventFocus, Node: focus})
		}
	}
	if b.pop.kind != ax.popup {
		if b.pop.kind != popupNone {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventMenuPopupStart, Node: axMenu})
		} else if !u.Reset {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventMenuPopupEnd, Node: axMenu})
		}
	}
	u.Events = append(u.Events, b.assistAXEvents(u.Reset)...) // assistant_a11y.go: live announcements
	ax.last, ax.focus, ax.addr, ax.caret, ax.popup = cur, focus, addr, b.caret, b.pop.kind
	if u.Reset || len(u.Nodes) > 0 || len(u.Removed) > 0 || len(u.Events) > 0 {
		ax.root.Apply(u)
	}
}

func sameIDs(a, b []a11y.NodeID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameNode(a, b *a11y.Node) bool {
	return a.Parent == b.Parent && sameIDs(a.Children, b.Children) && a.ChildTree == b.ChildTree && a.Role == b.Role &&
		a.Name == b.Name && a.Description == b.Description && a.Value == b.Value && a.States == b.States &&
		a.Bounds == b.Bounds && a.PosInSet == b.PosInSet && a.SetSize == b.SetSize && a.SelStart == b.SelStart &&
		a.SelEnd == b.SelEnd && a.Actions == b.Actions && a.KeyShortcuts == b.KeyShortcuts && a.HasPopup == b.HasPopup
}

// childEvents reports the children added to and removed from parent.
func childEvents(parent a11y.NodeID, old, cur []a11y.NodeID) []a11y.Event {
	var evs []a11y.Event
	in := func(ids []a11y.NodeID, x a11y.NodeID) int {
		for i, y := range ids {
			if y == x {
				return i
			}
		}
		return -1
	}
	for i, id := range old {
		if in(cur, id) < 0 {
			evs = append(evs, a11y.Event{Kind: a11y.EventChildrenChanged, Node: parent, Child: id, Index: i})
		}
	}
	for i, id := range cur {
		if in(old, id) < 0 {
			evs = append(evs, a11y.Event{Kind: a11y.EventChildrenChanged, Node: parent, Child: id, Index: i, On: true})
		}
	}
	return evs
}

// textEvents describes the edit from old to cur as a removal and an
// insertion at the first differing rune.
func textEvents(node a11y.NodeID, old, cur string) []a11y.Event {
	o, c := []rune(old), []rune(cur)
	p := 0
	for p < len(o) && p < len(c) && o[p] == c[p] {
		p++
	}
	s := 0
	for s < len(o)-p && s < len(c)-p && o[len(o)-1-s] == c[len(c)-1-s] {
		s++
	}
	var evs []a11y.Event
	if del := o[p : len(o)-s]; len(del) > 0 {
		evs = append(evs, a11y.Event{Kind: a11y.EventTextRemoved, Node: node, Offset: p, Text: string(del)})
	}
	if ins := c[p : len(c)-s]; len(ins) > 0 {
		evs = append(evs, a11y.Event{Kind: a11y.EventTextInserted, Node: node, Offset: p, Text: string(ins)})
	}
	return evs
}

// chromeHandler performs assistive technology actions on the chrome. Do
// runs on bridge goroutines: the work is posted to the ui goroutine.
type chromeHandler struct{ b *Browser }

func (h chromeHandler) Do(a a11y.Action) bool {
	b := h.b
	ax := b.acc.ax
	if ax == nil || !ax.root.Has(a.Node) {
		return false
	}
	switch a.Kind {
	case a11y.DoDefault, a11y.DoFocus, a11y.DoSelect, a11y.DoSetValue, a11y.DoReplaceText, a11y.DoSetCaret,
		a11y.DoSetSelection, a11y.DoBlur, a11y.DoExpand, a11y.DoCollapse:
	case a11y.DoScrollIntoView, a11y.DoScrollToPoint:
		return true // the chrome is always in view
	default:
		return false
	}
	if len(a.Str) > 8192 {
		a.Str = a.Str[:8192]
	}
	b.postUser(func() { b.chromeAction(a) })
	return true
}

// chromeAction runs an assistive technology action (ui goroutine).
func (b *Browser) chromeAction(a a11y.Action) {
	ax := b.acc.ax
	name := ax.names[a.Node]
	if a.Node == axWebView {
		if a.Kind == a11y.DoFocus || a.Kind == a11y.DoDefault {
			b.focusPage(0)
		}
		return
	}
	if strings.HasPrefix(name, "row") {
		var i int
		if _, err := fmt.Sscanf(name, "row%d", &i); err != nil {
			return
		}
		items := b.popupItems()
		switch a.Kind {
		case a11y.DoDefault, a11y.DoSelect:
			b.activateItem(items, i, 1)
		case a11y.DoFocus:
			if i >= 0 && i < len(items) && items[i].focusable() {
				b.pop.focus = i
				b.pop.dirty, b.dirtyCh = true, true
			}
		}
		return
	}
	if name == "" {
		return
	}
	if strings.HasPrefix(name, "as:") {
		b.assistAXAction(name, a) // assistant_a11y.go
		return
	}
	if name == "addr" {
		b.addrAction(a)
		return
	}
	switch a.Kind {
	case a11y.DoDefault, a11y.DoSelect:
		b.activateChrome(name)
	case a11y.DoExpand:
		if name == "menu" && b.pop.kind != popupMenu || name == "downloads" && !b.dl.open {
			b.activateChrome(name)
		}
	case a11y.DoCollapse:
		if name == "menu" && b.pop.kind == popupMenu {
			b.closePopup()
		}
		if name == "downloads" && b.dl.open {
			b.closeDownloadsBubble()
		}
	case a11y.DoFocus:
		if !strings.HasPrefix(name, "close") && b.itemValid(name) {
			b.setChromeFocus(name)
		}
	case a11y.DoBlur:
		b.focusPage(0)
	}
}

// addrAction edits the address bar for an assistive technology.
func (b *Browser) addrAction(a a11y.Action) {
	clean := func(s string) []rune {
		s = strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, s)
		return []rune(s)
	}
	clamp := func(i int) int { return max(0, min(i, len(b.addr))) }
	switch a.Kind {
	case a11y.DoDefault, a11y.DoFocus:
		b.setChromeFocus("addr")
		return
	case a11y.DoBlur:
		b.focusPage(0)
		return
	case a11y.DoSetValue:
		r := clean(a.Str)
		if len(r) > 8192 {
			r = r[:8192]
		}
		if !b.addrFocus {
			b.setChromeFocus("addr")
		}
		b.addr = r
		b.caret, b.anchor = len(r), len(r)
	case a11y.DoReplaceText:
		s, e := clamp(a.Start), clamp(a.End)
		if s > e {
			s, e = e, s
		}
		ins := clean(a.Str)
		if len(b.addr)-(e-s)+len(ins) > 8192 {
			return
		}
		if !b.addrFocus {
			b.setChromeFocus("addr")
		}
		r := append(append(append([]rune{}, b.addr[:s]...), ins...), b.addr[e:]...)
		b.addr = r
		b.caret = s + len(ins)
		b.anchor = b.caret
	case a11y.DoSetCaret:
		if !b.addrFocus {
			b.setChromeFocus("addr")
		}
		b.caret = clamp(a.Start)
		b.anchor = b.caret
	case a11y.DoSetSelection:
		if !b.addrFocus {
			b.setChromeFocus("addr")
		}
		b.anchor, b.caret = clamp(a.Start), clamp(a.End)
	default:
		return
	}
	if t := b.cur(); t != nil {
		t.typed, t.editing = string(b.addr), true
	}
	b.navSeq++
	b.dirtyCh = true
	b.updateTextInputRect()
}

// addrPlaceholder is the address bar's placeholder (painted by
// browser.go, and its accessible placeholder).
func addrPlaceholder() string {
	return i18n.T("a11y.addr_placeholder", "Search or enter address")
}
