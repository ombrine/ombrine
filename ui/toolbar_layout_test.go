package ui

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/contentblock"
	"browser/download"
	"browser/engine"
	"browser/internal/geom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// layoutBrowser is a Browser with just what the toolbar layout reads.
func layoutBrowser(w float64, scale float64, shield, private, downloads bool) *Browser {
	b := &Browser{scale: scale, prof: profile.OpenInMemory(), cfg: Config{Scripting: true, Private: private}}
	b.w, b.h = int(w*scale), int(400*scale)
	b.ch = int(chromeH * scale)
	b.tabs = []*tab{{url: "https://example.test/"}} // a web page: the star is offered
	if shield {
		svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
		b.loader = &netload.Loader{Blocker: svc}
	}
	if downloads {
		b.dl.items = []download.Item{{ID: 1}}
	}
	return b
}

func onDeviceGrid(v, scale float64) bool {
	d := v * scale
	return math.Abs(d-math.Round(d)) < 1e-6
}

func TestToolbarLayoutGeometry(t *testing.T) {
	for _, scale := range []float64{1, 1.25, 1.5, 2} {
		for _, w := range []float64{360, 520, 700, 900, 1400} {
			for _, private := range []bool{false, true} {
				b := layoutBrowser(w, scale, true, private, true)
				L := b.toolbarLayout()
				name := func() string {
					return strings.Join([]string{ftoa(w), ftoa(scale), map[bool]string{true: "private"}[private]}, "/")
				}
				// the nav buttons and every icon button share one hit target size
				var rs []geom.Rect
				for _, n := range []string{"back", "forward", "reload"} {
					rs = append(rs, b.buttonRect(n))
				}
				rs = append(rs, L.addr)
				for i := tbItem(0); i < tbCount; i++ {
					r := L.r[i]
					if r.Empty() {
						if L.vis&(1<<i) != 0 {
							t.Errorf("%s: %s visible but empty", name(), tbNames[i])
						}
						continue
					}
					rs = append(rs, r)
					if i == tbPrivate {
						continue
					}
					if math.Abs(r.W()-tbBtnS) > 1/scale+1e-9 || math.Abs(r.H()-tbBtnS) > 1/scale+1e-9 {
						t.Errorf("%s: %s is %vx%v, want %vx%v", name(), tbNames[i], r.W(), r.H(), tbBtnS, tbBtnS)
					}
					if r.Min.Y != L.r[tbMenu].Min.Y {
						t.Errorf("%s: %s top %v, menu top %v", name(), tbNames[i], r.Min.Y, L.r[tbMenu].Min.Y)
					}
				}
				for k, r := range rs {
					for _, v := range []float64{r.Min.X, r.Max.X, r.Min.Y, r.Max.Y} {
						if !onDeviceGrid(v, scale) {
							t.Errorf("%s: edge %v of rect %d not on the device pixel grid", name(), v, k)
						}
					}
					if k > 0 && r.Min.X < rs[k-1].Max.X {
						t.Errorf("%s: rect %d %v overlaps the previous %v", name(), k, r, rs[k-1])
					}
				}
				if last := rs[len(rs)-1]; last.Max.X > w-5 {
					t.Errorf("%s: menu %v past the right edge", name(), last)
				}
				// the address bar keeps its minimum while something can collapse
				collapsible := uint16(0)
				for _, it := range tbOverflowOrder {
					collapsible |= 1 << it
				}
				if L.addr.W() < tbMinAddrW(w)-1 && L.vis&collapsible != 0 {
					t.Errorf("%s: address %v narrower than %v with %b still collapsible", name(), L.addr.W(), tbMinAddrW(w), L.vis&collapsible)
				}
				// the JavaScript button, its pin and the menu never collapse
				for _, it := range []tbItem{tbJS, tbPin, tbMenu} {
					if L.r[it].Empty() {
						t.Errorf("%s: %s collapsed", name(), tbNames[it])
					}
				}
				if L.r[tbPin].Min.X < L.r[tbJS].Max.X || L.r[tbPin].Min.X-L.r[tbJS].Max.X > tbSlotW-tbBtnS+1 {
					t.Errorf("%s: pin %v not next to the JS button %v", name(), L.r[tbPin], L.r[tbJS])
				}
			}
		}
	}
}

func ftoa(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func TestToolbarOverflowOrder(t *testing.T) {
	wide := layoutBrowser(1400, 1, true, false, true).toolbarLayout()
	if wide.over != 0 {
		t.Fatalf("1400 px: %b collapsed", wide.over)
	}
	// shrinking the window collapses theme, assistant, shield, star,
	// downloads in that order
	var seen []tbItem
	for w := 1400.0; w >= 240; w -= 4 {
		L := layoutBrowser(w, 1, true, false, true).toolbarLayout()
		for _, it := range tbOverflowOrder {
			if L.over&(1<<it) != 0 && !containsItem(seen, it) {
				seen = append(seen, it)
			}
		}
		if L.over&^(1<<tbTheme|1<<tbAssist|1<<tbShield|1<<tbStar|1<<tbDownloads) != 0 {
			t.Fatalf("%v px: non-collapsible items collapsed: %b", w, L.over)
		}
	}
	if len(seen) != len(tbOverflowOrder) {
		t.Fatalf("collapsed %v, want all of %v", seen, tbOverflowOrder)
	}
	for i := range seen {
		if seen[i] != tbOverflowOrder[i] {
			t.Fatalf("collapse order %v, want %v", seen, tbOverflowOrder)
		}
	}
	// at 700 px the review's layout keeps every button
	if L := layoutBrowser(700, 1, true, false, false).toolbarLayout(); L.over != 0 {
		t.Errorf("700 px: %b collapsed", L.over)
	}
	// user-hidden buttons free their slot for the address bar
	b := layoutBrowser(900, 1, true, false, false)
	before := b.toolbarLayout().addr.W()
	b.tb.hidden = 1<<tbTheme | 1<<tbAssist
	L := b.toolbarLayout()
	if got := L.addr.W() - before; math.Abs(got-2*tbSlotW) > 0.5 {
		t.Errorf("hiding two buttons widened the address bar by %v, want %v", got, 2*tbSlotW)
	}
	if !L.r[tbTheme].Empty() || !L.r[tbAssist].Empty() || b.toolbarShows("theme") || !b.toolbarShows("js") {
		t.Errorf("hidden buttons still placed: %+v", L.r)
	}
	if L.over != 0 {
		t.Errorf("user-hidden buttons counted as overflow: %b", L.over)
	}
	// internal pages have no star: no empty slot (and no tooltip for it)
	b.tb.hidden = 0
	b.tabs[0].url = "about:settings"
	if L := b.toolbarLayout(); !L.r[tbStar].Empty() || L.addr.W()-before < tbSlotW-0.5 {
		t.Errorf("about:settings: star %v, address %v (web page %v)", L.r[tbStar], L.addr.W(), before)
	}
}

func containsItem(l []tbItem, it tbItem) bool {
	for _, x := range l {
		if x == it {
			return true
		}
	}
	return false
}

func TestToolbarPrefsParse(t *testing.T) {
	m := parseToolbarPrefs(json.RawMessage(`{"hidden":["theme","assistant","js","menu","nope","private","downloads"]}`))
	if m != 1<<tbTheme|1<<tbAssist|1<<tbDownloads {
		t.Fatalf("parsed %b", m)
	}
	if got := parseToolbarPrefs(toolbarPrefsJSON(m)); got != m {
		t.Fatalf("round trip %b -> %b", m, got)
	}
	if toolbarPrefsJSON(0) != nil {
		t.Error("defaults should drop the section")
	}
	for _, bad := range []string{``, `null`, `[]`, `{"hidden":"theme"}`, `{"hidden":[1,2]}`, `{`} {
		if parseToolbarPrefs(json.RawMessage(bad)) != 0 {
			t.Errorf("%q parsed as non-empty", bad)
		}
	}
}

func FuzzParseToolbarPrefs(f *testing.F) {
	f.Add([]byte(`{"hidden":["theme","jspin"]}`))
	f.Add([]byte(`{"hidden":[]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m := parseToolbarPrefs(raw)
		if m&^tbOptionalMask != 0 {
			t.Fatalf("non-optional bits %b", m)
		}
		if parseToolbarPrefs(toolbarPrefsJSON(m)) != m {
			t.Fatal("round trip")
		}
	})
}

// The toolbar's context menu hides and shows buttons (saved in the
// prefs, followed live), the ☰ menu lists what did not fit, the
// settings section writes the same prefs, and tooltips name shortcuts.
func TestToolbarCustomise(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Custom</title><body>page`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	prof.Prefs().SetJavaScriptDefault(false)
	win := newFancy(900, 400, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true})
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Custom") })

	var th, ar geom.Rect
	onUI(t, b, func() {
		th, ar = b.jsButtonRect("theme"), b.addressRect()
		items := b.toolbarItems()
		if !containsStr(items, "theme") || !containsStr(items, "assistant") || !containsStr(items, "star") {
			t.Errorf("Tab order %v", items)
		}
		// Tab order follows the visual order
		last := -1.0
		for _, n := range items {
			if n == "siteinfo" {
				continue // inside the address bar
			}
			r, ok := b.chromeItemRect(n)
			if !ok || r.Empty() {
				t.Errorf("%s has no rectangle", n)
				continue
			}
			if r.Min.X < last {
				t.Errorf("Tab order %v: %s at %v is left of the previous item", items, n, r.Min.X)
			}
			last = r.Min.X
		}
	})
	if th.Empty() {
		t.Fatal("no theme button")
	}
	// right click between the buttons opens the customise popup
	x, y := int(th.Max.X+1), int(th.Min.Y+th.H()/2)
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonRight, Buttons: platform.ButtonsRight})
	win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonRight})
	waitUntil(t, "customise popup", func() bool { return popKind(t, b) == popupToolbar })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "toolbar-customise.png")
	var row geom.Rect
	onUI(t, b, func() {
		items := b.popupItems()
		_, rows := b.popupRect(items)
		for i, it := range items {
			if it.id == "tb-theme" {
				row = rows[i]
				if !it.on {
					t.Error("theme toggle off by default")
				}
			}
			if it.id == "tb-shield" {
				t.Error("shield offered without a content blocker")
			}
		}
	})
	if row.Empty() {
		t.Fatal("no theme row")
	}
	click(win, int(row.Max.X-30), int(row.Min.Y+row.H()/2))
	waitUntil(t, "theme hidden and saved", func() bool {
		return parseToolbarPrefs(prof.Prefs().Extra(toolbarPrefsKey)) == 1<<tbTheme
	})
	onUI(t, b, func() {
		if !b.jsButtonRect("theme").Empty() || containsStr(b.toolbarItems(), "theme") {
			t.Error("theme button still in the toolbar")
		}
		if b.addressRect().W() <= ar.W() {
			t.Errorf("address bar did not grow: %v -> %v", ar.W(), b.addressRect().W())
		}
		if b.pop.kind != popupToolbar {
			t.Error("popup closed by the toggle")
		}
		b.closePopup()
	})
	// another window's change (or about:settings) is followed live
	prof.Prefs().SetExtra(toolbarPrefsKey, json.RawMessage(`{"hidden":["assistant"]}`))
	waitUntil(t, "assistant hidden, theme back", func() bool {
		var ok bool
		onUI(t, b, func() { ok = !b.assistButtonShown() && !b.jsButtonRect("theme").Empty() })
		return ok
	})
	onUI(t, b, func() {
		for _, n := range b.toolbarItems() {
			if n == "assistant" {
				t.Error("hidden assistant in the Tab order")
			}
		}
	})

	// about:settings → Toolbar writes the same section
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	if html := string(renderToolbarSettings(c)); !strings.Contains(html, `value="assistant" aria-label="Show AI assistant">`) ||
		!strings.Contains(html, `value="theme" aria-label="Show Theme" checked`) {
		t.Errorf("settings section: %s", html)
	}
	msg := toolbarSettingsAction(c, url.Values{"op": {"buttons"}, "show": {"star", "shield", "jspin", "theme", "assistant"}})
	if msg != "Settings saved." || parseToolbarPrefs(prof.Prefs().Extra(toolbarPrefsKey)) != 1<<tbDownloads {
		t.Errorf("settings action %q -> %s", msg, prof.Prefs().Extra(toolbarPrefsKey))
	}
	waitUntil(t, "assistant back", func() bool {
		var ok bool
		onUI(t, b, func() { ok = b.assistButtonShown() })
		return ok
	})

	// a narrow window collapses the theme button into the ☰ menu
	win.Resize(520, 400)
	waitUntil(t, "narrow layout", func() bool {
		var ok bool
		onUI(t, b, func() { ok = b.toolbarLayout().over&(1<<tbTheme) != 0 })
		return ok
	})
	onUI(t, b, func() {
		if ar := b.addressRect(); ar.W() < tbMinAddrW(b.uiW())-1 {
			t.Errorf("address %v at 520 px", ar.W())
		}
		var ids []string
		for _, it := range b.menuItems() {
			ids = append(ids, it.id)
		}
		if len(ids) == 0 || ids[0] != "tb-theme" && ids[0] != "tb-assistant" {
			t.Errorf("menu rows %v: want the collapsed buttons first", ids)
		}
		if !containsStr(ids, "tb-theme") {
			t.Errorf("menu rows %v: no theme row", ids)
		}
		b.openPopup(popupMenu, false)
	})
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "toolbar-overflow-menu.png")
	onUI(t, b, func() {
		items := b.popupItems()
		for i, it := range items {
			if it.id == "tb-theme" {
				b.activateItem(items, i, 1)
			}
		}
		if b.pop.kind != popupTheme {
			t.Errorf("theme row opened popup %v", b.pop.kind)
		}
		pr, _ := b.popupRect(b.popupItems())
		if m := b.menuButtonRect(); pr.Max.X < m.Min.X-1 {
			t.Errorf("theme popup %v not under the menu button %v", pr, m)
		}
		b.closePopup()
	})
	win.Resize(900, 400)

	// tooltips with shortcuts, after a short rest
	var rr geom.Rect
	waitUntil(t, "wide layout", func() bool {
		onUI(t, b, func() { rr = b.buttonRect("reload") })
		return true
	})
	cx, cy := centerOf(rr, 1)
	win.Inject(platform.MouseEvent{X: cx, Y: cy, Kind: platform.MouseMove})
	waitUntil(t, "reload tooltip", func() bool {
		var key string
		onUI(t, b, func() { key = b.jsui.shownKey })
		return strings.HasPrefix(key, "Reload (")
	})
	// the accessibility tree has the shortcuts
	onUI(t, b, func() {
		nodes, _ := b.buildChrome()
		for _, n := range nodes {
			switch n.ID {
			case axReload:
				if n.KeyShortcuts == "" {
					t.Error("reload node without a shortcut")
				}
			case axAssistBtn:
				if n.Name != "AI assistant" || n.Role != a11y.RoleToggleButton || n.KeyShortcuts == "" {
					t.Errorf("assistant node %+v", n)
				}
			}
		}
	})
	quitUI(t, win, done)
}
