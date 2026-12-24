package engine

import (
	htmltemplate "html/template"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// settingsGroupsOnPage returns the group headings and, per section card,
// the group it is in.
func settingsGroupsOnPage(tp *testPage) (heads []string, cardGroup map[string]string) {
	cardGroup = map[string]string{}
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("h2") && n.HasClass("group") {
				heads = append(heads, n.TextContent())
			}
			if n.IsHTMLElement("section") && n.HasClass("card") {
				for p := n.Parent; p != nil; p = p.Parent {
					if p.IsHTMLElement("section") && p.HasClass("group") {
						cardGroup[n.GetAttr("id")] = strings.TrimPrefix(p.GetAttr("id"), "grp-")
						break
					}
				}
			}
			return true
		})
	})
	return heads, cardGroup
}

func TestSettingsGroups(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	heads, cards := settingsGroupsOnPage(tp)
	seen := map[string]bool{}
	last := -1
	for _, h := range heads {
		if seen[h] {
			t.Errorf("group %q appears twice: %v", h, heads)
		}
		seen[h] = true
		idx := -1
		for i, g := range settingsGroups {
			if g.title == h {
				idx = i
			}
		}
		if idx < 0 || idx < last {
			t.Errorf("group %q unknown or out of order: %v", h, heads)
		}
		last = idx
	}
	for id, want := range map[string]string{"profile": "you", "startup": "you", "privacy": "privacy", "clear-data": "privacy",
		"sites": "sites", "appearance": "appearance", "search": "search", "downloads": "downloads",
		"content-blocking": "blocker", "reset": "advanced", "about": "about"} {
		if got := cards[id]; got != want {
			t.Errorf("section %s in group %q, want %q", id, got, want)
		}
	}
	// the sidebar lists the groups and links to their headings
	var links []string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") && n.Parent != nil && n.Parent.HasClass("side") {
				links = append(links, n.GetAttr("href"))
				if d.Document().GetElementByID(strings.TrimPrefix(n.GetAttr("href"), "#")) == nil {
					t.Errorf("sidebar link %s has no target", n.GetAttr("href"))
				}
			}
			return true
		})
	})
	if len(links) != len(heads) || len(links) < 8 {
		t.Errorf("sidebar %v, groups %v", links, heads)
	}
}

func TestSettingsGroupIndex(t *testing.T) {
	idx := func(id, g string) string {
		return settingsGroups[settingsGroupIndex(SettingsSection{ID: id, Group: g})].title
	}
	for _, c := range []struct{ id, group, want string }{
		{"media", "Privacy and security", SettingsGroupSites}, // placed by the layout table
		{"agent-control", "Advanced", SettingsGroupAutomation},
		{"new-thing", SettingsGroupPrivacy, SettingsGroupPrivacy},
		{"new-thing", "privacy and SECURITY", SettingsGroupPrivacy},
		{"new-thing", "Languages", SettingsGroupAdvanced},
		{"new-thing", "Updates", SettingsGroupAbout},
		{"new-thing", "", SettingsGroupAdvanced},
		{"new-thing", "Something else", SettingsGroupAdvanced},
	} {
		if got := idx(c.id, c.group); got != c.want {
			t.Errorf("%s/%q → %q, want %q", c.id, c.group, got, c.want)
		}
	}
}

// visibleText reports whether an element with text (matches may be
// split by <mark>) is present and shown (no hidden ancestor): the first
// innermost element whose text contains it.
func visibleText(tp *testPage, text string) (present, visible bool) {
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if present || n.Type != dom.ElementNode && n.Type != dom.DocumentNode {
				return false
			}
			if n.Type == dom.ElementNode && (n.IsHTMLElement("style") || !strings.Contains(n.TextContent(), text)) {
				return false
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == dom.ElementNode && !c.IsHTMLElement("mark") && strings.Contains(c.TextContent(), text) {
					return true // an inner element has it
				}
			}
			if n.Type != dom.ElementNode {
				return true
			}
			present, visible = true, true
			for p := n; p != nil; p = p.Parent {
				if p.Type == dom.ElementNode && p.HasAttribute("hidden") {
					visible = false
				}
			}
			return false
		})
	})
	return
}

func countMarks(tp *testPage) int {
	n := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(x *dom.Node) bool {
			if x.IsHTMLElement("mark") && x.HasClass("hit") {
				n++
			}
			return true
		})
	})
	return n
}

func TestSettingsSearch(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings?search=global+privacy+control")
	txt := docText(tp)
	if !strings.Contains(txt, "for “global privacy control”") {
		t.Fatalf("no search status: %q", txt)
	}
	if p, v := visibleText(tp, "Send a Global Privacy Control signal"); !p || !v {
		t.Errorf("matching row: present %v visible %v", p, v)
	}
	if p, v := visibleText(tp, "Third-party cookies"); p && v {
		t.Error("non-matching row of a matching section is visible")
	}
	if p, _ := visibleText(tp, "Show bookmarks bar"); p {
		t.Error("section without matches is shown")
	}
	if countMarks(tp) == 0 {
		t.Error("matches are not highlighted")
	}
	// the section title matches: the whole section is shown
	tp.load("about:settings?search=Search+engine")
	if p, v := visibleText(tp, "Custom search URL"); !p || !v {
		t.Errorf("section matched by title: row present %v visible %v", p, v)
	}
	// keywords
	tp.load("about:settings?search=telemetry")
	if p, v := visibleText(tp, "No telemetry"); !p || !v {
		t.Errorf("row matched by data-keywords: present %v visible %v", p, v)
	}
	// option labels match; several terms must all match
	tp.load("about:settings?search=force+dark")
	if p, v := visibleText(tp, "Force dark on pages"); !p || !v {
		t.Error("two-term search lost its row")
	}
	tp.load("about:settings?search=zzqqxx")
	if txt := docText(tp); !strings.Contains(txt, "No settings match") {
		t.Errorf("no-result message missing: %q", txt)
	}
	// sidebar groups without matches are dimmed (and not links)
	dim := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") && n.HasClass("dim") {
				t.Error("dimmed sidebar group is still a link")
			}
			if n.IsHTMLElement("span") && n.HasClass("dim") {
				dim++
			}
			return true
		})
	})
	if dim == 0 {
		t.Error("no dimmed sidebar group for a search without results")
	}
}

// A change applied while the page is filtered still submits the hidden
// rows of its form unchanged.
func TestSettingsSearchKeepsHiddenControls(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	_ = ps.Update(func(p *profile.Prefs) { p.Images = false; p.ThirdPartyCookies = profile.CookiesBlock; p.GPC = false })
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings?search=global+privacy")
	if p, v := visibleText(tp, "Third-party cookies"); p && v {
		t.Fatal("cookies row visible")
	}
	ipChange(tp, section("privacy"), "gpc", "on")
	p := ps.Get()
	if !p.GPC || p.Images || p.ThirdPartyCookies != profile.CookiesBlock {
		t.Fatalf("filtered change clobbered hidden settings: %+v", p)
	}
	if !strings.Contains(tp.url(), "search=") {
		t.Errorf("the filter was lost: %s", tp.url())
	}
}

func TestSettingsLiveFilter(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	typeFilter := func(v string) {
		tp.do(func(d *Doc) {
			in := d.Document().GetElementByID("ssearch")
			if in == nil {
				t.Fatal("no search box")
			}
			d.ds.focus(in, true)
			in.SetValue(v)
			d.ds.dispatch(in, dom.NewEvent("input", true, false))
		})
		tp.idle()
	}
	typeFilter("zoom")
	if u := tp.url(); u != "about:settings?search=zoom" {
		t.Errorf("URL = %s", u)
	}
	if _, v := visibleText(tp, "Show bookmarks bar"); v {
		t.Error("filter not applied")
	}
	if p, v := visibleText(tp, "Page "); !p || !v {
		t.Error("zoom row hidden")
	}
	var val string
	var focused bool
	tp.do(func(d *Doc) {
		in := d.Document().GetElementByID("ssearch")
		val, focused = in.Value(), d.Document().Focused() == in
	})
	if val != "zoom" || !focused {
		t.Errorf("search box value %q focused %v after the update", val, focused)
	}
	// untrusted input events are ignored
	tp.do(func(d *Doc) {
		in := d.Document().GetElementByID("ssearch")
		in.SetValue("cookies")
		ev := dom.NewEvent("input", true, false)
		d.ds.win.DispatchEvent(in, ev) // as a script would: not trusted
	})
	tp.idle()
	if u := tp.url(); u != "about:settings?search=zoom" {
		t.Errorf("untrusted input changed the filter: %s", u)
	}
	typeFilter("")
	if u := tp.url(); u != "about:settings" {
		t.Errorf("cleared filter URL = %s", u)
	}
	if p, v := visibleText(tp, "Show bookmarks bar"); !p || !v {
		t.Error("clearing the filter did not show everything")
	}
}

func TestSettingsAccessibleNames(t *testing.T) {
	prof := profile.OpenInMemory()
	_ = prof.Prefs().UpdateSite("example.com", func(s *profile.SiteSettings) { s.Images = profile.ToggleBlock })
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	tp.do(func(d *Doc) {
		doc := d.Document()
		var dark, radios, siteSel *dom.Node
		doc.Walk(func(n *dom.Node) bool {
			switch {
			case n.IsHTMLElement("input") && n.GetAttr("name") == "forceddark":
				dark = n
			case n.HasClass("radio") && radios == nil:
				radios = n
			case n.IsHTMLElement("select") && n.GetAttr("name") == "images" && siteSel == nil && n.Parent != nil && n.Parent.IsHTMLElement("label"):
				siteSel = n
			}
			return true
		})
		if dark == nil || dark.GetAttr("aria-label") != "Force dark on pages" {
			t.Fatalf("checkbox name: %v", dark)
		}
		if id := dark.GetAttr("aria-describedby"); id == "" || doc.GetElementByID(id) == nil ||
			!strings.Contains(doc.GetElementByID(id).TextContent(), "Forces a dark") {
			t.Errorf("checkbox description %q", id)
		}
		if radios == nil || radios.GetAttr("role") != "radiogroup" || radios.GetAttr("aria-label") == "" {
			t.Errorf("radio group: %v", radios)
		}
		if siteSel == nil || !strings.Contains(siteSel.Parent.TextContent(), "Images") {
			t.Error("site grid select without a label")
		}
		// landmarks
		if doc.GetElementByID("main") == nil || !doc.GetElementByID("main").IsHTMLElement("main") {
			t.Error("no main landmark")
		}
		if s := doc.GetElementByID("ssearch-form"); s == nil || s.GetAttr("role") != "search" {
			t.Error("no search landmark")
		}
	})
}

func TestSettingsSearchTerms(t *testing.T) {
	if got := settingsSearchTerms("  Cookies  cookies BLOCK "); strings.Join(got, ",") != "cookies,block" {
		t.Errorf("terms = %v", got)
	}
	long := strings.Repeat("a ", 500)
	if got := settingsSearchTerms(long); len(got) > maxSearchTerms {
		t.Errorf("%d terms", len(got))
	}
	if got := settingsSearchTerms(strings.Repeat("é", 200)); len(got) != 1 || len(got[0]) > maxSettingsSearch {
		t.Errorf("long term %d bytes", len(got[0]))
	}
}

func TestSettingsPassHostile(t *testing.T) {
	deep := strings.Repeat("<div class=opt><span class=lab>x", 5000) + "<input type=checkbox>"
	for _, body := range []string{deep, strings.Repeat("<tr><td>cookie</td></tr>", 20000), "<mark>a</mark><select><option>cookie</select>",
		"<div class=opt><span class=lab>İstanbul cookie</span><input></div>"} {
		sp := &settingsPass{section: "t", terms: []string{"cookie"}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = safePass(sp, body)
		}()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("settings pass hangs")
		}
		if sp.marks > maxSearchMarks {
			t.Errorf("%d marks", sp.marks)
		}
	}
	// overlapping terms make one mark
	sp := &settingsPass{section: "t", terms: []string{"third-party", "party cookies"}}
	out, n := sp.run(`<div class="opt"><span class="lab">Third-party cookies</span></div>`)
	if n != 1 || strings.Count(out, "<mark") != 1 || !strings.Contains(out, `<mark class="hit">Third-party cookies</mark>`) {
		t.Errorf("merged marks: %d %s", n, out)
	}
	if got := markedTitle("A <b> & cookies", []string{"cookies"}); !strings.Contains(string(got), "&lt;b&gt;") ||
		!strings.Contains(string(got), `<mark class="hit">cookies</mark>`) {
		t.Errorf("markedTitle = %s", got)
	}
}

// Sections registered by other features join their group; the duplicate
// heading of the old flat list ("Privacy and security" before and after
// Site settings) is gone.
func TestSettingsRegisteredSectionGroup(t *testing.T) {
	RegisterSettingsSection(SettingsSection{ID: "zz-late", Title: "Late privacy thing", Group: SettingsGroupPrivacy, Order: 700,
		Keywords: "zebra",
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return `<div class="opt"><span class="lab">Late row</span><input type="checkbox" name="x"></div>`
		}})
	defer func() {
		settingsReg.mu.Lock()
		delete(settingsReg.sections, "zz-late")
		settingsReg.mu.Unlock()
	}()
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	heads, cards := settingsGroupsOnPage(tp)
	if cards["zz-late"] != "privacy" {
		t.Errorf("late section in %q", cards["zz-late"])
	}
	n := 0
	for _, h := range heads {
		if h == SettingsGroupPrivacy {
			n++
		}
	}
	if n != 1 {
		t.Errorf("privacy heading %d times: %v", n, heads)
	}
	tp.load("about:settings?search=zebra")
	if p, v := visibleText(tp, "Late row"); !p || !v {
		t.Error("section keywords do not match")
	}
}

func TestContentBlockListState(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	st := contentblock.Status{Enabled: true, Storage: "profile"}
	l := func(mod func(*contentblock.ListStatus)) contentblock.ListStatus {
		ls := contentblock.ListStatus{Enabled: true}
		mod(&ls)
		return ls
	}
	for _, c := range []struct {
		name         string
		l            contentblock.ListStatus
		st           contentblock.Status
		status, want string
		err          bool
	}{
		{"off", l(func(x *contentblock.ListStatus) { x.Enabled = false }), st, "Off", "Not downloaded yet", false},
		{"queued", l(func(x *contentblock.ListStatus) {}), st, "Queued", "in a moment", false},
		{"downloading", l(func(x *contentblock.ListStatus) { x.Downloading = true }), st, "Downloading…", "", false},
		{"ok", l(func(x *contentblock.ListStatus) {
			x.Stored, x.Network, x.Cosmetic, x.Updated, x.NextUpdate = true, 40000, 2345, now.Add(-2*time.Hour), now.Add(70*time.Hour)
		}), st, "Up to date", "42,345 rules · updated 2 hours ago", false},
		{"failed", l(func(x *contentblock.ListStatus) {
			x.Stored, x.Error, x.Updated, x.NextUpdate = true, "HTTP 503", now.Add(-50*time.Hour), now.Add(20*time.Minute)
		}), st, "Update failed", "updated 2 days ago", true},
		{"blocker off", l(func(x *contentblock.ListStatus) {}), contentblock.Status{Storage: "profile"}, "Not downloaded", "when content blocking is on", false},
		{"private", l(func(x *contentblock.ListStatus) {}), contentblock.Status{Enabled: true, Storage: "read-only"}, "Not downloaded", "regular windows", false},
	} {
		detail, status, errText, _ := cbListState(c.st, c.l, now)
		if status != c.status || !strings.Contains(strings.ToLower(detail), strings.ToLower(c.want)) || (errText != "") != c.err {
			t.Errorf("%s: %q / %q / %q", c.name, status, detail, errText)
		}
		if c.err && (!strings.Contains(errText, "HTTP 503") || !strings.Contains(errText, "stored copy") || !strings.Contains(errText, "in 20 minutes")) {
			t.Errorf("%s: error text %q", c.name, errText)
		}
	}
	if groupDigits(1234567) != "1,234,567" || groupDigits(12) != "12" || groupDigits64(-1000) != "-1,000" {
		t.Error("groupDigits")
	}
}

func TestPopupSiteSetting(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<p>page</p>`, "/x": `x`})
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load(s.URL + "/p")
	tabs := func() int { tp.mu.Lock(); defer tp.mu.Unlock(); return len(tp.tabs) }
	open := func(gesture, script bool) {
		tp.do(func(d *Doc) {
			if gesture {
				d.ds.notifyActivation()
			}
			if script {
				webHost{&host{ds: d.ds}}.OpenWindow("/x", "", false)
			} else {
				d.ds.navigateNamed("_blank", navRequest{url: "/x"})
			}
		})
		tp.idle()
	}
	// default: only with a gesture
	open(false, true)
	if tabs() != 0 {
		t.Fatal("pop-up without a gesture opened by default")
	}
	open(true, true)
	if tabs() != 1 {
		t.Fatal("pop-up with a gesture refused by default")
	}
	site := profile.SiteOf(s.URL)
	_ = prof.Prefs().UpdateSite(site, func(ss *profile.SiteSettings) { ss.Popups = profile.ToggleAllow })
	open(false, true)
	if tabs() != 2 {
		t.Fatal("Allow: pop-up without a gesture refused")
	}
	_ = prof.Prefs().UpdateSite(site, func(ss *profile.SiteSettings) { ss.Popups = profile.ToggleBlock })
	open(true, true)
	if tabs() != 2 {
		t.Fatal("Block: window.open with a gesture opened a tab")
	}
	open(true, false) // a link the user activates still opens
	if tabs() != 3 {
		t.Fatal("Block: user-activated target=_blank link refused")
	}
	open(false, false)
	if tabs() != 3 {
		t.Fatal("Block: new tab without a gesture")
	}
}

// Changes made elsewhere (the toolbar's theme button, another window)
// show up in an open about:settings without a reload; an open dialog is
// not closed by the refresh.
func TestSettingsLiveUpdate(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	_ = ps.Update(func(p *profile.Prefs) { p.Theme = profile.ThemeLight })
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	themeIs := func(want string) func(d *Doc) bool {
		return func(d *Doc) bool {
			ok := false
			d.Document().Walk(func(n *dom.Node) bool {
				if n.IsHTMLElement("select") && n.GetAttr("name") == "theme" {
					ok = n.Value() == want
				}
				return true
			})
			return ok
		}
	}
	tp.waitFor("light theme shown", themeIs(profile.ThemeLight))
	_ = ps.Update(func(p *profile.Prefs) { p.Theme = profile.ThemeDark })
	tp.waitFor("dark theme shown without a reload", themeIs(profile.ThemeDark))
	_ = ps.UpdateSite("pinned.example", func(s *profile.SiteSettings) { s.JavaScript = profile.ToggleAllow })
	tp.waitFor("remembered JavaScript choice shown", func(d *Doc) bool { return d.Document().GetElementByID("js-site-pinned.example") != nil })

	ipAct(tp, section("clear-data"), nil, "step=dialog")
	if !strings.Contains(docText(tp), "Time range") {
		t.Fatal("no dialog")
	}
	_ = ps.Update(func(p *profile.Prefs) { p.Theme = profile.ThemeLight })
	time.Sleep(2500 * time.Millisecond)
	if !strings.Contains(docText(tp), "Time range") {
		t.Fatal("the live refresh closed the dialog")
	}
}

func TestSettingsAutofillAppliesOnChange(t *testing.T) {
	prof := profile.OpenInMemory()
	_ = prof.Prefs().Update(func(p *profile.Prefs) { p.OfferSavePasswords = true })
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	ipChange(tp, section("autofill"), "save", "")
	if prof.Prefs().Get().OfferSavePasswords {
		t.Fatal("unticking 'Offer to save passwords' did not apply")
	}
	if hasElement(tp, func(n *dom.Node) bool {
		f := n.FormOwner()
		return f != nil && formWith("section", "autofill")(f) && n.GetAttr("value") == "Save"
	}) {
		t.Error("autofill section still has a Save button")
	}
}

// The history count of the Clear browsing data row is the dialog's.
func TestSettingsHistoryCountsAgree(t *testing.T) {
	prof := profile.OpenInMemory()
	h := prof.History()
	// history lists one entry per URL and local day: visits a few minutes
	// apart must not straddle midnight (the test failed when run then)
	y := time.Now().AddDate(0, 0, -1)
	now := time.Date(y.Year(), y.Month(), y.Day(), 12, 0, 0, 0, time.Local)
	for i := 0; i < 5; i++ {
		h.Add("https://a.example/", "A", now.Add(-time.Duration(i)*time.Minute)) // one entry, five visits
	}
	h.Add("https://b.example/", "B", now)
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if txt := docText(tp); !strings.Contains(txt, "2 entries in your history") {
		t.Fatalf("row count: %q", txt)
	}
	ipAct(tp, section("clear-data"), nil, "step=dialog")
	ipChange(tp, allOf(section("clear-data"), formWith("dlg", "1")), "range", "all")
	if txt := docText(tp); !strings.Contains(txt, "2 entries") {
		t.Fatalf("dialog count: %q", txt)
	}
}

// TestSettingsSidebarCurrentGroup: the sidebar marks the group of the
// targeted heading or card with CSS only (:has + :target, no scripts).
func TestSettingsSidebarCurrentGroup(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	bg := func(d *Doc, group string) string {
		var out string
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") && n.Parent != nil && n.Parent.HasClass("side") && n.GetAttr("href") == "#g-"+group {
				if cs := d.ds.res.Style(n); cs != nil {
					out = cs.GetPropertyValue("background-color")
				}
				return false
			}
			return true
		})
		return out
	}
	const cur = "rgb(232, 240, 254)"
	tp.load("about:settings#g-privacy")
	tp.waitFor("privacy current", func(d *Doc) bool { return bg(d, "privacy") == cur })
	tp.do(func(d *Doc) {
		if got := bg(d, "you"); got == cur {
			t.Errorf("an untargeted group is marked current")
		}
	})
	// a card's fragment marks its group; the previous group is released
	tp.load("about:settings#sites")
	tp.waitFor("sites current", func(d *Doc) bool { return bg(d, "sites") == cur && bg(d, "privacy") != cur })
}

// TestSettingsDialogPrimaryAndDangerStyles: section.card button rules
// must not override .dlg button.primary or button.danger, and toasts
// must not capture pointer events over underlying controls.
func TestSettingsDialogPrimaryAndDangerStyles(t *testing.T) {
	prof := siteDataProfile(t, "example.com")
	tp := newTestPage(t, false, withProfile(prof))

	tp.load("about:settings#clear-data")
	var primBG, primCol string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("button") && n.HasClass("primary") {
				if cs := d.ds.res.Style(n); cs != nil {
					primBG = cs.GetPropertyValue("background-color")
					primCol = cs.GetPropertyValue("color")
				}
				return false
			}
			return true
		})
	})
	if primBG != "rgb(26, 115, 232)" || primCol != "rgb(255, 255, 255)" {
		t.Errorf("clear-data primary button: bg=%q color=%q, want rgb(26, 115, 232) / rgb(255, 255, 255)", primBG, primCol)
	}

	tp.load("about:settings?page=sitedata")
	var dangerCol string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("button") && n.HasClass("danger") && !n.HasClass("link") {
				if cs := d.ds.res.Style(n); cs != nil {
					dangerCol = cs.GetPropertyValue("color")
				}
				return false
			}
			return true
		})
	})
	if dangerCol != "rgb(197, 34, 31)" {
		t.Errorf("sitedata danger button color=%q, want rgb(197, 34, 31)", dangerCol)
	}

	// trigger a toast and verify pointer-events: none
	tp.load("about:settings")
	ipAct(tp, section("reset"), nil, "op=reset")
	var pe string
	tp.do(func(d *Doc) {
		if toast := d.Document().GetElementByID("toast"); toast != nil {
			if cs := d.ds.res.Style(toast); cs != nil {
				pe = cs.GetPropertyValue("pointer-events")
			}
		}
	})
	if pe != "none" {
		t.Errorf("toast pointer-events=%q, want none", pe)
	}
}

// TestSettingsListsHeldBeforeConsent: while the first-run network gate
// is closed, about:settings must not claim filter lists are downloading
// or queued to start in a moment; clicking "Update now" opens the gate.
func TestSettingsListsHeldBeforeConsent(t *testing.T) {
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	if err := FirstRunHoldNetwork(prof); err != nil {
		t.Fatal(err)
	}
	defer FirstRunRelease(prof)
	if err := FirstRunBegin(prof); err != nil {
		t.Fatal(err)
	}
	svc, unsub := contentblock.NewForProfile(prof, nil)
	defer unsub()
	l := netload.NewLoader()
	prof.ConfigureLoader(l)
	l.Blocker = svc

	tp := newTestPage(t, false, func(c *Config) {
		c.Profile = prof
		c.Loader = l
	})
	tp.load("about:settings")
	var cbText, thrText string
	var hasProg bool
	tp.do(func(d *Doc) {
		if el := d.Document().GetElementByID("content-blocking"); el != nil {
			cbText = el.TextContent()
		}
		if el := d.Document().GetElementByID("threat-protection"); el != nil {
			thrText = el.TextContent()
		}
		hasProg = d.Document().GetElementByID("cb-progress") != nil
	})
	if hasProg {
		t.Error("cb-progress bar shown while first-run network gate is closed")
	}
	for _, bad := range []string{"Downloading filter lists", "Download starts in a moment", "Queued"} {
		if strings.Contains(cbText, bad) {
			t.Errorf("content-blocking before consent contains %q", bad)
		}
	}
	if strings.Contains(thrText, "Queued") {
		t.Errorf("threat-protection before consent still says Queued")
	}
	if !strings.Contains(cbText, "Not downloaded") || !strings.Contains(thrText, "Not downloaded") {
		t.Errorf("expected 'Not downloaded' status before consent")
	}

	// Clicking "Update now" counts as user consent and opens the gate.
	ipAct(tp, allOf(section("content-blocking"), formWith("op", "update")), nil, "")
	if FirstRunNetworkHeld(prof) {
		t.Error("clicking Update now did not open the first-run network gate")
	}
}
