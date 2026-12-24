package ui

import (
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/engine"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

// Vertical tabs tests: the sidebar's layout and page offset, clicks,
// drags (reorder, groups, pinning), collapsed mode with expand on hover,
// scrolling, keyboard, accessibility, settings, paint time.

func TestVTabsPrefsParse(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want vtabsPrefs
	}{
		{``, vtabsPrefs{}},
		{`{`, vtabsPrefs{}},
		{`[]`, vtabsPrefs{}},
		{`{"on":true}`, vtabsPrefs{On: true}},
		{`{"on":true,"width":10}`, vtabsPrefs{On: true, Width: vtMinW}},
		{`{"on":true,"width":1e300}`, vtabsPrefs{On: true, Width: vtMaxW}},
		{`{"on":true,"width":-5,"collapsed":true}`, vtabsPrefs{On: true, Collapsed: true}},
		{`{"on":true,"width":"x"}`, vtabsPrefs{}},
		{`{"on":true,"width":300.4}`, vtabsPrefs{On: true, Width: 300}},
		{`{"on":true,"pad":"` + strings.Repeat("x", 5000) + `"}`, vtabsPrefs{}},
	} {
		if got := parseVTabsPrefs([]byte(c.raw)); got != c.want {
			t.Errorf("parse %.40q = %+v, want %+v", c.raw, got, c.want)
		}
	}
}

// vtCenter returns the device-px centre of sidebar element name (vtab%d,
// vgroup%d, vnew), false if it is not laid out.
func (h *tabsHarness) vtCenter(name string) (int, int, bool) {
	h.t.Helper()
	var x, y int
	ok := false
	h.on(func() {
		L := h.b.vtLayout()
		for _, it := range L.items {
			n := ""
			switch it.kind {
			case vtKindTab:
				n = fmt.Sprintf("vtab%d", it.i)
			case vtKindGroup:
				n = fmt.Sprintf("vgroup%d", it.i)
			case vtKindNew:
				n = "vnew"
			}
			if n != name {
				continue
			}
			r := L.view(it.r).Translate(0, h.b.vtTop())
			x, y, ok = int((r.Min.X+r.W()/2)*h.b.scale), int((r.Min.Y+r.H()/2)*h.b.scale), true
		}
	})
	return x, y, ok
}

func (h *tabsHarness) vtClick(name string, btn, buttons int) {
	h.t.Helper()
	x, y, ok := h.vtCenter(name)
	if !ok {
		h.t.Fatalf("no sidebar element %s", name)
	}
	h.mouse(platform.MouseMove, x, y, 0, 0)
	h.mouse(platform.MouseDown, x, y, btn, buttons)
	h.mouse(platform.MouseUp, x, y, btn, 0)
}

// vtDrag drags from (x0, y0) to (x1, y1) (device px) in steps.
func (h *tabsHarness) vtDrag(x0, y0, x1, y1 int) {
	h.mouse(platform.MouseMove, x0, y0, 0, 0)
	h.mouse(platform.MouseDown, x0, y0, platform.ButtonLeft, platform.ButtonsLeft)
	n := 8
	for i := 1; i <= n; i++ {
		h.mouse(platform.MouseMove, x0+(x1-x0)*i/n, y0+(y1-y0)*i/n, 0, platform.ButtonsLeft)
	}
	h.waitFor("drag", func() bool { return h.b.vt.drag != nil })
	h.mouse(platform.MouseUp, x1, y1, platform.ButtonLeft, 0)
	h.waitFor("drop", func() bool { return h.b.vt.drag == nil && !h.b.vt.press.on })
}

func (h *tabsHarness) menuLabels() map[string]func() {
	act := map[string]func(){}
	h.on(func() {
		if h.b.fx.menu == nil {
			return
		}
		for _, e := range h.b.fx.menu.entries {
			if !e.sep && !e.disabled {
				act[e.label] = e.act
			}
		}
	})
	return act
}

func TestVTabsBasics(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	// the tab strip's context menu (empty area) turns vertical tabs on
	h.waitFor("first tab", func() bool { return h.b.cur().title == "P0" })
	h.mouse(platform.MouseMove, 600, 15, 0, 0)
	h.mouse(platform.MouseDown, 600, 15, platform.ButtonRight, platform.ButtonsRight)
	h.mouse(platform.MouseUp, 600, 15, platform.ButtonRight, 0)
	h.waitFor("strip menu", func() bool { return h.b.fx.menu != nil })
	act := h.menuLabels()
	if act["Show tabs on the side"] == nil || act["New tab"] == nil || act["Close"] != nil {
		t.Fatalf("strip menu entries: %v", act)
	}
	h.on(func() { h.b.closeMenus() })
	h.openTabs(srv, 1, 3)
	h.shot("vtabs-before.png")
	h.on(func() { h.b.closeMenus(); act["Show tabs on the side"]() })
	h.waitFor("saved", func() bool { return parseVTabsPrefs(h.b.set.prefs.Extra(vtabsPrefsKey)).On })
	h.on(func() {
		if !h.b.vtabsOn() || h.b.vtabsDevW() != int(vtDefaultW*h.b.scale) {
			t.Fatalf("on=%v width %d", h.b.vtabsOn(), h.b.vtabsDevW())
		}
		pw, _ := h.b.pageSize()
		if pw != h.b.w-h.b.vtabsDevW() {
			t.Errorf("page width %d, window %d, sidebar %d", pw, h.b.w, h.b.vtabsDevW())
		}
		if o := h.b.pageOrigin(); o.X != h.b.vtabsDevW() || o.Y != h.b.ch {
			t.Errorf("page origin %v", o)
		}
		// the top row: sidebar button, tab search; no tabs
		if got := h.b.stripHit(geom.Pt(20, 15)); got != "vtoggle" {
			t.Errorf("top row hit %q", got)
		}
		if got := h.b.stripHit(geom.Pt(100, 15)); got != "" {
			t.Errorf("top row hit over the old tabs %q", got)
		}
		if got := h.b.stripHit(geom.Pt(h.b.uiW()-20, 15)); got != "tabsearch" {
			t.Errorf("top row search hit %q", got)
		}
		items := h.b.tabStripItems()
		if strings.Join(items, " ") != "tab0 tab1 tab2 tab3 newtab tabsearch" {
			t.Errorf("focus items %v", items)
		}
	})
	// the page frame is drawn right of the sidebar
	h.waitFor("sidebar painted", func() bool { return h.b.vt.img != nil })
	h.shot("vtabs-light.png")
	h.on(func() {
		img := h.win.Image()
		bg := img.RGBAAt(int(100*h.b.scale), h.b.h-5)
		if want := color.RGBA(colorOf(themeLight.Chrome)); bg != want {
			t.Errorf("sidebar background %v, want %v", bg, want)
		}
	})
	// click a row: switches; middle click: closes; new tab row
	h.vtClick("vtab1", platform.ButtonLeft, platform.ButtonsLeft)
	h.waitFor("switch", func() bool { return h.b.active == 1 })
	h.vtClick("vtab2", platform.ButtonMiddle, platform.ButtonsMiddle)
	h.waitFor("middle close", func() bool { return len(h.b.tabs) == 3 })
	if got := h.titles(); got != "P0 [P1] P3" {
		t.Fatalf("after middle click: %q", got)
	}
	h.vtClick("vnew", platform.ButtonLeft, platform.ButtonsLeft)
	h.waitFor("new tab", func() bool { return len(h.b.tabs) == 4 && h.b.active == 3 })
	// the close button of the hovered row
	x, y, _ := h.vtCenter("vtab0")
	var cx, cy int
	h.on(func() {
		L := h.b.vtLayout()
		it, _ := L.tabItem(0)
		cr := vtCloseRect(L.view(it.r).Translate(0, h.b.vtTop()))
		cx, cy = int((cr.Min.X+8)*h.b.scale), int((cr.Min.Y+8)*h.b.scale)
	})
	h.mouse(platform.MouseMove, x, y, 0, 0)
	h.mouse(platform.MouseMove, cx, cy, 0, 0)
	h.waitFor("close hover", func() bool { return h.b.vt.hover == "vclose0" })
	h.mouse(platform.MouseDown, cx, cy, platform.ButtonLeft, platform.ButtonsLeft)
	h.mouse(platform.MouseUp, cx, cy, platform.ButtonLeft, 0)
	h.waitFor("close", func() bool { return len(h.b.tabs) == 3 })
	if got := h.titles(); !strings.HasPrefix(got, "P1 P3") {
		t.Fatalf("after close: %q", got)
	}
	// right click on the list background: the strip menu with the layout entries
	h.mouse(platform.MouseMove, 100, 560, 0, 0)
	h.mouse(platform.MouseDown, 100, 560, platform.ButtonRight, platform.ButtonsRight)
	h.mouse(platform.MouseUp, 100, 560, platform.ButtonRight, 0)
	h.waitFor("side menu", func() bool { return h.b.fx.menu != nil })
	act = h.menuLabels()
	if act["Show tabs at the top"] == nil || act["Collapse tab list"] == nil {
		t.Fatalf("side menu lacks entries: %v", act)
	}
	// the tab context menu has the entry too
	h.on(func() { h.b.closeMenus(); h.b.openTabMenu(h.b.tabs[0], 50, 100) })
	if a := h.menuLabels(); a["Show tabs at the top"] == nil {
		t.Errorf("tab menu lacks the layout entry")
	}
	h.on(func() { h.b.closeMenus(); act["Show tabs at the top"]() })
	h.on(func() {
		if h.b.vtabsOn() || h.b.pageX() != 0 {
			t.Errorf("still on")
		}
		if pw, _ := h.b.pageSize(); pw != h.b.w {
			t.Errorf("page width %d after off", pw)
		}
	})
	h.waitFor("saved off", func() bool { return !parseVTabsPrefs(h.b.set.prefs.Extra(vtabsPrefsKey)).On })
}

// plainTitles is h.titles without the active tab's brackets.
func plainTitles(h *tabsHarness) string {
	return strings.NewReplacer("[", "", "]", "").Replace(h.titles())
}

// colorOf converts a theme colour (opaque) to RGBA.
func colorOf(c interface{ RGBA() (r, g, b, a uint32) }) color.RGBA {
	r, g, b, a := c.RGBA()
	return color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
}

func TestVTabsDragGroupsPinned(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 5)
	var g *tabGroup
	h.on(func() {
		h.b.setVerticalTabs(true)
		h.b.setPinned(h.b.tabs[0], true) // P0
		g = h.b.addToNewGroup(h.b.tabs[1])
		h.b.closeTabOverlays()
		g.title = "work"
		h.b.addToGroup(h.b.tabs[2], g)
		checkOrder(t, h.b)
	})
	if got := plainTitles(h); got != "*P0 P1@work P2@work P3 P4 P5" {
		t.Fatalf("setup %q", got)
	}
	h.on(func() {
		L := h.b.vtLayout()
		var kinds []string
		for _, it := range L.items {
			kinds = append(kinds, [...]string{"t", "g", "n"}[it.kind])
		}
		if s := strings.Join(kinds, ""); s != "tgtttttn" || L.np != 1 {
			t.Errorf("layout %s np %d", s, L.np)
		}
		// a pinned cell is narrower than a row; group rows are indented
		pin, _ := L.tabItem(0)
		row, _ := L.tabItem(1)
		if pin.r.W() >= row.r.W() || row.r.Min.X != vtIndent {
			t.Errorf("pin %v row %v", pin.r, row.r)
		}
	})
	h.shot("vtabs-groups.png")
	// drag P4 onto the lower half of P1: joins the group after P1
	x4, y4, _ := h.vtCenter("vtab4")
	_, y1, _ := h.vtCenter("vtab1")
	h.vtDrag(x4, y4, x4, y1+int(8*h.b.scale))
	if got := plainTitles(h); got != "*P0 P1@work P4@work P2@work P3 P5" {
		t.Fatalf("after drag into group: %q", got)
	}
	// drag P2 (last of the group) to the upper half of P5: leaves the group
	x2, y2, _ := h.vtCenter("vtab3")
	_, y5, _ := h.vtCenter("vtab5")
	h.vtDrag(x2, y2, x2, y5-int(8*h.b.scale))
	if got := plainTitles(h); got != "*P0 P1@work P4@work P3 P2 P5" {
		t.Fatalf("after drag out of group: %q", got)
	}
	// drag P3 to the pinned grid, right of P0: pinned
	x3, y3, _ := h.vtCenter("vtab3")
	px, py, _ := h.vtCenter("vtab0")
	h.vtDrag(x3, y3, px+int(30*h.b.scale), py)
	if got := plainTitles(h); got != "*P0 *P3 P1@work P4@work P2 P5" {
		t.Fatalf("after drag to pinned: %q", got)
	}
	// and back out below the group header's upper half: unpinned before the group
	x3, y3, _ = h.vtCenter("vtab1")
	_, gy, _ := h.vtCenter("vgroup2")
	h.vtDrag(x3, y3, x3, gy-int(6*h.b.scale))
	if got := plainTitles(h); got != "*P0 P3 P1@work P4@work P2 P5" {
		t.Fatalf("after drag out of pinned: %q", got)
	}
	h.on(func() { checkOrder(t, h.b) })
	// the group header collapses and expands the group
	h.vtClick("vgroup2", platform.ButtonLeft, platform.ButtonsLeft)
	h.waitFor("collapsed", func() bool { return g.collapsed })
	h.on(func() {
		L := h.b.vtLayout()
		if _, ok := L.tabItem(2); ok {
			t.Errorf("collapsed group's tab shown")
		}
	})
	h.shot("vtabs-group-collapsed.png")
	// dropping on a collapsed group's header (lower half) joins it at its end
	x5, y5, _ := h.vtCenter("vtab5")
	_, gy, _ = h.vtCenter("vgroup2")
	h.vtDrag(x5, y5, x5, gy+int(5*h.b.scale))
	if got := plainTitles(h); got != "*P0 P3 P1@work P4@work P5@work P2" {
		t.Fatalf("after drop on collapsed group: %q", got)
	}
	h.on(func() {
		if g.collapsed {
			t.Errorf("the active tab joined a collapsed group: it must expand")
		}
		checkOrder(t, h.b)
	})
	// detach: a drag far right of the sidebar shows the ghost
	h.on(func() {
		L := h.b.vtLayout()
		h.b.vt.drag = &vtDrag{t: h.b.tabs[1]}
		h.b.vtDragTo(L.w+vtDetachDX+40, 200)
		if h.b.vt.drag.detach {
			t.Errorf("detach without windows")
		}
		h.b.vt.drag = nil
	})
}

func TestVTabsDropTargets(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 3)
	h.on(func() {
		b := h.b
		b.setVerticalTabs(true)
		g := b.addToNewGroup(b.tabs[1])
		b.closeTabOverlays()
		b.addToGroup(b.tabs[2], g) // P0 [P1 P2] P3
		L := b.vtLayout()
		row := func(i int) geom.Rect { it, _ := L.tabItem(i); return L.view(it.r) }
		var hdr geom.Rect
		for _, it := range L.items {
			if it.kind == vtKindGroup {
				hdr = L.view(it.r)
			}
		}
		cases := []struct {
			name string
			y    float64
			to   int
			g    *tabGroup
		}{
			{"top", 1, 0, nil},
			{"lower P0", row(0).Max.Y - 3, 1, nil},
			{"upper header", hdr.Min.Y + 3, 1, nil},
			{"lower header", hdr.Max.Y - 3, 1, g},
			{"lower P1", row(1).Max.Y - 3, 2, g},
			{"lower P2", row(2).Max.Y - 3, 3, g},
			{"upper P3", row(3).Min.Y + 3, 3, nil},
			{"end", L.h - 5, 4, nil},
		}
		for _, c := range cases {
			d := b.vtDropAt(&L, b.tabs[3], geom.Pt(50, c.y))
			if !d.ok || d.to != c.to || d.g != c.g || d.pin {
				t.Errorf("%s: drop %+v, want to=%d g=%v", c.name, d, c.to, c.g != nil)
			}
		}
		// a collapsed group: the header's lower half joins at the end
		g.collapsed = true
		b.switchTab(0)
		L = b.vtLayout()
		for _, it := range L.items {
			if it.kind == vtKindGroup {
				hdr = L.view(it.r)
			}
		}
		if d := b.vtDropAt(&L, b.tabs[0], geom.Pt(50, hdr.Max.Y-3)); d.to != 3 || d.g != g {
			t.Errorf("collapsed header drop %+v", d)
		}
		g.collapsed = false
	})
}

func TestVTabsCollapsedHover(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 4)
	h.on(func() {
		h.b.setVerticalTabs(true)
		g := h.b.addToNewGroup(h.b.tabs[2])
		h.b.closeTabOverlays()
		g.title = "news"
		h.b.addToGroup(h.b.tabs[3], g)
		h.b.setPinned(h.b.tabs[0], true)
	})
	// the sidebar button in the top row collapses the list to icons
	h.mouse(platform.MouseMove, 22, 15, 0, 0)
	h.mouse(platform.MouseDown, 22, 15, platform.ButtonLeft, platform.ButtonsLeft)
	h.mouse(platform.MouseUp, 22, 15, platform.ButtonLeft, 0)
	h.waitFor("collapsed", func() bool { return h.b.vt.prefs.Collapsed })
	h.on(func() {
		if h.b.vtabsW() != vtIconW || h.b.vtShownDevW() != h.b.vtabsDevW() {
			t.Errorf("collapsed width %v shown %d", h.b.vtabsW(), h.b.vtShownDevW())
		}
		if pw, _ := h.b.pageSize(); pw != h.b.w-int(vtIconW*h.b.scale) {
			t.Errorf("page width %d", pw)
		}
	})
	h.mouse(platform.MouseMove, 400, 300, 0, 0)
	h.waitFor("painted", func() bool { return h.b.vt.img != nil && h.b.vt.img.Rect.Dx() == h.b.vtabsDevW() })
	h.shot("vtabs-collapsed.png")
	// resting on it expands it over the page (the page keeps its size)
	x, y, _ := h.vtCenter("vtab1")
	h.mouse(platform.MouseMove, x, y, 0, 0)
	h.waitFor("expanded", func() bool { return h.b.vt.expanded })
	h.on(func() {
		if h.b.vtShownDevW() <= h.b.vtabsDevW() {
			t.Errorf("not wider: %d", h.b.vtShownDevW())
		}
		if pw, _ := h.b.pageSize(); pw != h.b.w-int(vtIconW*h.b.scale) {
			t.Errorf("page resized by the hover expansion: %d", pw)
		}
	})
	h.mouse(platform.MouseMove, x+1, y, 0, 0)
	h.shot("vtabs-collapsed-hover.png")
	// leaving collapses it again
	h.mouse(platform.MouseMove, 600, 300, 0, 0)
	h.waitFor("collapsed again", func() bool { return !h.b.vt.expanded })
	// resizing is only for the full list
	h.on(func() {
		if h.b.vtResizable() {
			t.Error("collapsed list resizable")
		}
		h.b.vtToggleCollapsed()
	})
	// drag the right edge: wider, saved on release
	var ex int
	h.on(func() { ex = h.b.vtabsDevW() - 2 })
	h.mouse(platform.MouseMove, ex, 300, 0, 0)
	h.waitFor("resize hover", func() bool { return h.b.vt.hover == "vresize" })
	h.mouse(platform.MouseDown, ex, 300, platform.ButtonLeft, platform.ButtonsLeft)
	h.mouse(platform.MouseMove, ex+30, 300, 0, platform.ButtonsLeft)
	h.mouse(platform.MouseMove, ex+60, 300, 0, platform.ButtonsLeft)
	h.mouse(platform.MouseUp, ex+60, 300, platform.ButtonLeft, 0)
	h.waitFor("resized", func() bool {
		return parseVTabsPrefs(h.b.set.prefs.Extra(vtabsPrefsKey)).Width == vtDefaultW+60/h.b.scale
	})
	h.on(func() {
		if pw, _ := h.b.pageSize(); pw != h.b.w-h.b.vtabsDevW() || h.b.vtabsW() != vtDefaultW+60/h.b.scale {
			t.Errorf("after resize: page %d sidebar %v", pw, h.b.vtabsW())
		}
	})
}

func TestVTabsScrollKeyboardA11y(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, false)
	h.openTabs(srv, 1, 19)
	h.on(func() {
		h.b.setVerticalTabs(true)
		h.b.switchTab(0)
	})
	h.on(func() {
		L := h.b.vtLayout()
		if L.maxScroll <= 0 {
			t.Fatalf("20 tabs do not overflow: content %v view %v", L.contentH, L.h)
		}
	})
	// the wheel over the list scrolls it
	h.win.Inject(platform.WheelEvent{X: 100, Y: 300, DY: 3, DeltaMode: platform.DeltaLine})
	h.waitFor("scrolled", func() bool { return h.b.vt.scroll > 0 })
	// switching to the last tab brings it into view
	h.on(func() { h.b.vt.scroll = 0; h.b.switchTab(19) })
	h.on(func() {
		L := h.b.vtLayout()
		it, _ := L.tabItem(19)
		if !L.visible(it.r) || L.view(it.r).Max.Y > L.h {
			t.Errorf("active tab not revealed: %v scroll %v h %v", it.r, L.scroll, L.h)
		}
	})
	// keyboard: Up/Down walk the list, group headers are items
	h.on(func() {
		g := h.b.addToNewGroup(h.b.tabs[2])
		h.b.closeTabOverlays()
		g.title = "kb"
		h.b.addToGroup(h.b.tabs[3], g)
		h.b.setChromeFocus("tab1")
	})
	h.key("ArrowDown", "", 0)
	h.waitFor("focus header", func() bool { return h.b.acc.kfocus == "tabgroup2" })
	h.key("ArrowLeft", "", 0)
	h.waitFor("collapse by key", func() bool { return h.b.tabs[2].x.group.collapsed })
	h.key("Enter", "", 0)
	h.waitFor("expand by Enter", func() bool { return !h.b.tabs[2].x.group.collapsed })
	h.key("ArrowDown", "", 0)
	h.waitFor("focus tab2", func() bool { return h.b.acc.kfocus == "tab2" })
	h.key("ArrowUp", "", 0)
	h.key("ArrowUp", "", 0)
	h.waitFor("focus tab1", func() bool { return h.b.acc.kfocus == "tab1" })
	h.shot("vtabs-keyboard.png")
	h.key("Delete", "", 0)
	h.waitFor("deleted", func() bool { return len(h.b.tabs) == 19 })
	h.on(func() {
		if !h.b.itemValid(h.b.acc.kfocus) {
			t.Errorf("focus %q invalid after delete", h.b.acc.kfocus)
		}
		if _, ok := h.b.chromeItemRect("tab0"); ok {
			t.Errorf("the chrome draws a focus ring for a side list item")
		}
	})
	h.key("Escape", "", 0)
	// accessibility: a vertical tab list with group headers
	hub := h.b.Hub()
	root := hub.Root()
	hub.SetActive(true)
	defer hub.SetActive(false)
	deadline := time.Now().Add(10 * time.Second)
	var ok bool
	for !ok && time.Now().Before(deadline) {
		h.on(func() { h.b.dirtyCh = true })
		time.Sleep(50 * time.Millisecond)
		root.Read(func(v a11y.View) {
			tl := v.Node(axTabList)
			if tl == nil || !tl.States.Has(a11y.StateVertical) {
				return
			}
			grp := v.Node(axVGroup)
			if grp == nil || grp.Name != "Group kb" || !grp.States.Has(a11y.StateExpanded) {
				return
			}
			var tabs, off int
			for _, id := range tl.Children {
				n := v.Node(id)
				if n != nil && n.Role == a11y.RoleTab {
					tabs++
					if n.States.Has(a11y.StateOffscreen) {
						off++
					}
					if n.Bounds.Min.X != 0 && n.Bounds.Min.X > float64(h.b.vtabsDevW()) {
						return
					}
				}
			}
			ok = tabs == 19 && off > 0
		})
	}
	if !ok {
		t.Error("vertical accessibility tree not published")
	}
}

func TestVTabsPageInputOffset(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>start</title><body style="margin:0;height:2000px" onmousedown="document.title='X'+event.clientX+'Y'+event.clientY">`))
	}))
	t.Cleanup(srv.Close)
	h := startTabs(t, Config{Home: srv.URL + "/"}, false)
	h.waitFor("load", func() bool { return h.b.cur().title == "start" })
	h.on(func() { h.b.setVerticalTabs(true) })
	var wx, wy, px, py int
	h.on(func() {
		o := h.b.pageOrigin()
		wx, wy = o.X+100, o.Y+50
		px, py = int(float64(100)/h.b.cur().zoom), int(float64(50)/h.b.cur().zoom)
	})
	h.mouse(platform.MouseMove, wx, wy, 0, 0)
	h.mouse(platform.MouseDown, wx, wy, platform.ButtonLeft, platform.ButtonsLeft)
	h.mouse(platform.MouseUp, wx, wy, platform.ButtonLeft, 0)
	want := fmt.Sprintf("X%dY%d", px, py)
	h.waitFor("click in the page at the offset", func() bool { return h.b.cur().title == want })
	// a press in the sidebar never reaches the page
	h.mouse(platform.MouseMove, 30, wy+300, 0, 0)
	h.mouse(platform.MouseDown, 30, wy+300, platform.ButtonLeft, platform.ButtonsLeft)
	h.mouse(platform.MouseUp, 30, wy+300, platform.ButtonLeft, 0)
	time.Sleep(200 * time.Millisecond)
	if got := h.b.cur().title; got != want {
		t.Errorf("sidebar press reached the page: %q", got)
	}
	// overlays closing over the sidebar repaint it (paintPageRect with negative x)
	h.on(func() {
		r := h.b.paintPageRect(image.Rect(-h.b.pageX(), 0, 10, 10))
		if r.Min.X != 0 {
			t.Errorf("repaint rect %v does not reach the sidebar", r)
		}
	})
}

func TestVTabsDarkAndPaintTime(t *testing.T) {
	srv := tabServer(t)
	prof := profile.OpenInMemory()
	h := startTabs(t, Config{Home: srv.URL + "/p/0", Profile: prof}, false)
	h.openTabs(srv, 1, 5)
	h.on(func() {
		_ = prof.Prefs().Update(func(p *profile.Prefs) { p.Theme = profile.ThemeDark })
	})
	h.on(func() {
		h.b.setVerticalTabs(true)
		h.b.setPinned(h.b.tabs[0], true)
		h.b.setPinned(h.b.tabs[1], true)
		g := h.b.addToNewGroup(h.b.tabs[3])
		h.b.closeTabOverlays()
		g.title = "reading"
		g2 := h.b.addToNewGroup(h.b.tabs[5])
		h.b.closeTabOverlays()
		g2.collapsed = true
		_ = g2
		h.b.tabs[2].x.muted = true
	})
	h.waitFor("dark", func() bool { return h.b.chromeTheme().Dark })
	h.waitFor("sidebar painted dark", func() bool {
		return h.b.vt.img != nil && h.b.vt.theme != nil && h.b.vt.theme.Dark
	})
	h.shot("vtabs-dark.png")
	h.on(func() {
		bg := h.win.Image().RGBAAt(int(100*h.b.scale), h.b.h-5)
		if want := colorOf(themeDark.Chrome); bg != want {
			t.Errorf("dark sidebar background %v, want %v", bg, want)
		}
	})
	// paint time with 100 tabs (fake tabs: painted directly, never rendered)
	h.on(func() {
		b := h.b
		saved, active := b.tabs, b.active
		groups := []*tabGroup{{title: "one", color: 1}, {title: "two", color: 3}, {color: 5}}
		fake := append([]*tab{}, saved...)
		for i := len(fake); i < 100; i++ {
			ft := &tab{title: fmt.Sprintf("A fairly long tab title number %d — with some more words", i), url: "https://example.com/"}
			if i%2 == 0 {
				ft.title = strings.Repeat("Very long page-controlled title ", 32)[:maxTitleDisplay] // the longest a title gets
			}
			if i >= 40 && i < 70 {
				ft.x.group = groups[(i-40)/10]
			}
			fake = append(fake, ft)
		}
		b.tabs, b.active = fake, 50
		b.vt.follow = true
		img := image.NewRGBA(image.Rect(0, 0, b.vtShownDevW(), b.h-b.ch))
		b.paintVTabsImage(img) // warm the glyph caches
		const n = 30
		start := time.Now()
		for i := 0; i < n; i++ {
			b.vt.hover = fmt.Sprintf("vtab%d", 45+i%10)
			b.paintVTabsImage(img)
		}
		per := time.Since(start) / n
		t.Logf("sidebar paint with 100 tabs: %v per frame (%dx%d device px)", per, img.Rect.Dx(), img.Rect.Dy())
		// scrolled to the end
		b.vt.scroll = 1e9
		start = time.Now()
		for i := 0; i < n; i++ {
			b.paintVTabsImage(img)
		}
		t.Logf("sidebar paint with 100 tabs, scrolled to the end: %v per frame", time.Since(start)/n)
		if per > 50*time.Millisecond {
			t.Errorf("sidebar paint too slow: %v", per)
		}
		b.tabs, b.active, b.vt.hover, b.vt.scroll = saved, active, "", 0
		b.vt.dirty, b.dirtyCh = true, true
	})
}

func TestVTabsSettingsSection(t *testing.T) {
	ps := profile.OpenInMemory().Prefs()
	c := &engine.SettingsContext{Prefs: ps}
	html := string(renderVTabsSettings(c))
	if !strings.Contains(html, `name="vertical"`) || strings.Contains(html, `name="vertical" aria-label="Show tabs on the side" checked`) {
		t.Fatalf("render: %s", html)
	}
	_ = ps.SetExtra(vtabsPrefsKey, []byte(`{"on":false,"width":300}`))
	if msg := vtabsSettingsAction(c, url.Values{"vertical": {"on"}}); msg != "Settings saved." {
		t.Fatalf("action: %q", msg)
	}
	if p := parseVTabsPrefs(ps.Extra(vtabsPrefsKey)); p != (vtabsPrefs{On: true, Width: 300}) {
		t.Errorf("saved %+v (the width must be kept)", p)
	}
	if html := string(renderVTabsSettings(c)); !strings.Contains(html, `aria-label="Show tabs on the side" checked`) {
		t.Errorf("not checked after save: %s", html)
	}
	vtabsSettingsAction(c, url.Values{"vertical": {"on"}, "collapsible": {"1"}, "collapsed": {"on"}})
	if p := parseVTabsPrefs(ps.Extra(vtabsPrefsKey)); p != (vtabsPrefs{On: true, Collapsed: true, Width: 300}) {
		t.Errorf("saved %+v", p)
	}
	// while the list is off the collapse box is disabled (not submitted): the choice is kept
	vtabsSettingsAction(c, url.Values{})
	if p := parseVTabsPrefs(ps.Extra(vtabsPrefsKey)); p != (vtabsPrefs{Collapsed: true, Width: 300}) {
		t.Errorf("saved %+v (collapsed must be kept while off)", p)
	}
	if html := string(renderVTabsSettings(c)); !strings.Contains(html, ` checked disabled>`) {
		t.Errorf("collapse box not disabled while the list is off: %s", html)
	}
	// a corrupt saved value renders as off and is replaced on save
	_ = ps.SetExtra(vtabsPrefsKey, []byte(`"junk"`))
	if html := string(renderVTabsSettings(c)); strings.Contains(html, " checked") {
		t.Errorf("corrupt value rendered checked")
	}
}

func TestVTabsOtherWindowFollows(t *testing.T) {
	srv := tabServer(t)
	h := startTabs(t, Config{Home: srv.URL + "/p/0"}, true)
	h.on(func() {
		if _, err := h.b.openWindow(nil, nil); err != nil {
			t.Fatal(err)
		}
	})
	var other *Browser
	h.waitFor("second window", func() bool {
		for _, w := range h.b.app.windows() {
			if w != h.b {
				other = w
			}
		}
		return other != nil
	})
	h.on(func() { h.b.setVerticalTabs(true) })
	deadline := time.Now().Add(10 * time.Second)
	on := false
	for !on && time.Now().Before(deadline) {
		tabsOnUI(t, other, func() { on = other.vtabsOn() })
		time.Sleep(20 * time.Millisecond)
	}
	if !on {
		t.Fatal("the other window did not follow")
	}
	tabsOnUI(t, other, func() {
		if pw, _ := other.pageSize(); pw != other.w-other.vtabsDevW() {
			t.Errorf("other window page width %d", pw)
		}
	})
}
