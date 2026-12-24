package engine

import (
	"context"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// ---- helpers: the internal page channel as the user drives it ----

// formWith matches a form containing a control (input, button, select)
// named name whose value attribute is value ("" = any value).
func formWith(name, value string) func(*dom.Node) bool {
	return func(f *dom.Node) bool {
		for _, el := range f.FormElements() {
			if el.GetAttr("name") == name && (value == "" || el.GetAttr("value") == value) {
				return true
			}
		}
		return false
	}
}

func allOf(ps ...func(*dom.Node) bool) func(*dom.Node) bool {
	return func(f *dom.Node) bool {
		for _, p := range ps {
			if !p(f) {
				return false
			}
		}
		return true
	}
}

func findForm(d *Doc, pred func(*dom.Node) bool) *dom.Node {
	var form *dom.Node
	d.Document().Walk(func(n *dom.Node) bool {
		if form == nil && n.IsHTMLElement("form") && pred(n) {
			form = n
		}
		return form == nil
	})
	return form
}

// setControls sets the controls of form: checkboxes "on"/"", radio
// buttons and selects by value, text fields to the text.
func setControls(form *dom.Node, set map[string]string) {
	for _, el := range form.FormElements() {
		v, ok := set[el.GetAttr("name")]
		if !ok {
			continue
		}
		switch {
		case el.IsHTMLElement("select"):
			for _, o := range el.Options() {
				o.SetSelected(o.Value() == v)
			}
		case el.IsHTMLElement("input") && el.InputType() == "checkbox":
			el.SetChecked(v == "on")
		case el.IsHTMLElement("input") && el.InputType() == "radio":
			if el.GetAttr("value") == v {
				el.SetChecked(true)
			}
		case el.IsHTMLElement("input") && (el.InputType() == "hidden" || isSubmitButton(el)):
		default:
			el.SetValue(v)
		}
	}
}

// ipAct submits a form of the current internal page as the user would
// (with user activation), pressing the button "name=value" ("" for an
// implicit submission). Guarded buttons get their input delay elapsed.
func ipAct(tp *testPage, pred func(*dom.Node) bool, set map[string]string, button string) {
	tp.t.Helper()
	ok := true
	tp.do(func(d *Doc) {
		form := findForm(d, pred)
		if form == nil {
			ok = false
			return
		}
		setControls(form, set)
		var btn *dom.Node
		if button != "" {
			name, value, _ := strings.Cut(button, "=")
			for _, el := range form.FormElements() {
				if isSubmitButton(el) && el.GetAttr("name") == name && el.GetAttr("value") == value {
					btn = el
				}
			}
			if btn == nil {
				ok = false
				return
			}
			if btn.HasAttribute("data-guard") && d.ds.ipage != nil {
				d.ds.shownAt = time.Now().Add(-time.Second)
				d.ds.ipage.guardAt = time.Now().Add(-time.Second)
			}
		}
		pastInputDelay(d)
		d.ds.notifyActivation()
		d.ds.submitForm(form, btn, false)
	})
	if !ok {
		tp.t.Fatalf("no form/button %q on %s: %q", button, tp.url(), docText(tp))
	}
	tp.idle()
}

// pastInputDelay makes an internal page act as if it had been shown (and
// last moved by a live refresh) longer than the channel's input
// protection ago (channelInputOK), as a user's deliberate input would be.
func pastInputDelay(d *Doc) {
	if d.ds.ipage == nil {
		return
	}
	// (zero: no rendering step has shown it yet, which a loaded machine
	// may run after this task)
	if past := time.Now().Add(-time.Second); d.ds.shownAt.IsZero() || d.ds.shownAt.After(past) {
		d.ds.shownAt = past
	}
	d.ds.ipage.shiftAt = time.Time{}
}

// ipChange changes control name of the matching form and fires the
// trusted change event (data-apply="change" forms apply it).
func ipChange(tp *testPage, pred func(*dom.Node) bool, name, value string) {
	tp.t.Helper()
	ok := false
	tp.do(func(d *Doc) {
		form := findForm(d, pred)
		if form == nil {
			return
		}
		setControls(form, map[string]string{name: value})
		pastInputDelay(d)
		for _, el := range form.FormElements() {
			if el.GetAttr("name") == name && (el.InputType() != "radio" || el.GetAttr("value") == value) {
				ok = true
				d.ds.dispatch(el, dom.NewEvent("change", true, false))
				break
			}
		}
	})
	if !ok {
		tp.t.Fatalf("no control %q", name)
	}
	tp.idle()
}

// section matches the form(s) of an about:settings section.
func section(id string) func(*dom.Node) bool { return formWith("section", id) }

// nodeBox returns the viewport rectangle (CSS px) of the first node
// matching pick, after scrolling it into view when scroll is set.
func nodeBox(tp *testPage, pick func(*dom.Node) bool, scroll bool) (x0, y0, x1, y1 float64) {
	tp.t.Helper()
	find := func(d *Doc) *dom.Node {
		var n *dom.Node
		d.Document().Walk(func(x *dom.Node) bool {
			if n == nil && x.Type == dom.ElementNode && pick(x) {
				n = x
			}
			return n == nil
		})
		return n
	}
	if scroll {
		tp.do(func(d *Doc) {
			if n := find(d); n != nil {
				d.ds.scrollIntoViewIfNeeded(n)
			}
		})
		tp.idle()
	}
	found := false
	tp.do(func(d *Doc) {
		n := find(d)
		if n == nil {
			return
		}
		bb, ok := d.Layout().BorderBox(n)
		if !ok {
			return
		}
		sx, sy := d.Scroll()
		x0, y0, x1, y1 = bb.Min.X-sx, bb.Min.Y-sy, bb.Max.X-sx, bb.Max.Y-sy
		found = true
	})
	if !found {
		tp.t.Fatalf("no box for the element (%q)", docText(tp))
	}
	return
}

// clickWhere clicks the middle of the first element matching pick with
// real mouse input.
func clickWhere(tp *testPage, pick func(*dom.Node) bool) {
	tp.t.Helper()
	x0, y0, x1, y1 := nodeBox(tp, pick, true)
	x, y := int((x0+x1)/2), int((y0+y1)/2)
	tp.do(pastInputDelay) // a deliberate click (sec3_internal_test.go tests the early ones)
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.idle()
}

func named(tag, name, value string) func(*dom.Node) bool {
	return func(n *dom.Node) bool {
		return n.IsHTMLElement(tag) && n.GetAttr("name") == name && (value == "" || n.GetAttr("value") == value)
	}
}

func scrollY(tp *testPage) float64 {
	var y float64
	tp.do(func(d *Doc) { _, y = d.Scroll() })
	return y
}

func sessLen(tp *testPage) int {
	var n int
	tp.do(func(d *Doc) { n = len(d.ds.p.hist) })
	return n
}

func hasElement(tp *testPage, pick func(*dom.Node) bool) bool {
	found := false
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if !found && n.Type == dom.ElementNode && pick(n) {
				found = true
			}
			return !found
		})
	})
	return found
}

func toastText(tp *testPage) string {
	var s string
	tp.do(func(d *Doc) {
		if t := d.Document().GetElementByID("toast"); t != nil {
			s = t.TextContent()
		}
	})
	return s
}

// ---- regression tests ----

// TestSettingsApplyPerControl: every settings control applies when it
// changes, nothing another section holds is lost, and nothing navigates
// (dogfood: a section's Save dropped the other sections' edits, jumped to
// the top and left ?do=save&token= in the address bar).
func TestSettingsApplyPerControl(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	_ = ps.Update(func(p *profile.Prefs) { p.GPC = false }) // on by default: the test ticks it on
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	hist := sessLen(tp)
	// no Save buttons, no tokens
	if hasElement(tp, func(n *dom.Node) bool {
		if f := n.FormOwner(); f != nil && formWith("section", "autofill")(f) {
			return false // internalpages_passwords.go (not converted yet)
		}
		return (n.IsHTMLElement("input") || n.IsHTMLElement("button")) && (n.GetAttr("value") == "Save" || n.GetAttr("name") == "token")
	}) {
		t.Fatal("about:settings still has Save buttons or tokens")
	}
	// Appearance: zoom 125 % applies on its own
	ipChange(tp, section("appearance"), "zoom", "125")
	if z := ps.Get().DefaultZoom; z != 1.25 {
		t.Fatalf("zoom after change = %v", z)
	}
	// the GPC checkbox, clicked with the mouse further down the page
	clickWhere(tp, named("input", "gpc", ""))
	sy := scrollY(tp)
	if sy <= 0 {
		t.Logf("page did not need scrolling to reach GPC")
	}
	p := ps.Get()
	if !p.GPC || p.DefaultZoom != 1.25 {
		t.Fatalf("after ticking GPC: gpc=%v zoom=%v (an edit of another section was lost)", p.GPC, p.DefaultZoom)
	}
	if u := tp.url(); u != "about:settings" {
		t.Fatalf("URL after applying = %q", u)
	}
	if got := scrollY(tp); got != sy {
		t.Fatalf("scroll position moved from %v to %v", sy, got)
	}
	if sessLen(tp) != hist {
		t.Fatal("applying a setting made a history entry")
	}
	if toastText(tp) != "" {
		t.Errorf("a successful change shows a toast: %q", toastText(tp))
	}
	// the checkbox shows the stored state and keeps focus after the update
	tp.do(func(d *Doc) {
		f := d.Document().Focused()
		if f == nil || f.GetAttr("name") != "gpc" || !f.Checked() {
			t.Errorf("focus/state after update: %v", f)
		}
	})
	// unchecking applies too
	clickWhere(tp, named("input", "gpc", ""))
	if ps.Get().GPC {
		t.Fatal("unticking GPC did not apply")
	}
	// radio buttons and text fields (on change: Enter or blur)
	ipChange(tp, section("privacy"), "js", "block")
	if ps.Get().JavaScript {
		t.Fatal("JavaScript radio did not apply")
	}
	ipChange(tp, section("startup"), "home", "example.com")
	if p := ps.Get(); p.HomePage != "https://example.com" {
		t.Fatalf("home page = %q", p.HomePage)
	}
	// an invalid value is refused with a message; the stored value stays
	ipChange(tp, section("search"), "custom", "javascript:alert(%s)")
	if ps.Get().CustomSearchURL != "" || !strings.Contains(toastText(tp), "must be an HTTP(S) URL") {
		t.Fatalf("invalid custom search URL: %q, toast %q", ps.Get().CustomSearchURL, toastText(tp))
	}
	// reload shows the stored settings, no "expired" message
	tp.Reload()
	tp.idle()
	if strings.Contains(docText(tp), "expired") {
		t.Fatal("reload reports an expired link")
	}
	if p := ps.Get(); p.DefaultZoom != 1.25 || p.JavaScript || p.HomePage != "https://example.com" {
		t.Fatalf("after reload: %+v", p)
	}
}

// TestInternalChannelSecurity: actions never come from URLs, need a user
// gesture, and guarded buttons ignore input right after they appear.
func TestInternalChannelSecurity(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	_ = ps.Update(func(p *profile.Prefs) { p.GPC = false }) // on by default: the test tries to turn it on
	h := prof.History()
	h.Add("https://a.example/", "A", time.Now().Add(-time.Minute))
	tp := newTestPage(t, false, withProfile(prof))
	act := "about:settings?do=save&section=privacy&js=block&images=allow&cookies3p=block&gpc=on"
	tp.load(act) // typed
	navFromPage(tp, act)
	if p := ps.Get(); !p.JavaScript || p.GPC || p.ThirdPartyCookies == profile.CookiesBlock {
		t.Fatalf("an action URL changed settings: %+v", p)
	}
	tp.load("about:history?rm=" + url.QueryEscape(rowKey(time.Now().Format("2006-01-02"), "https://a.example/")))
	if h.Len() != 1 {
		t.Fatal("an action URL removed history")
	}
	// a submission without user activation is ignored
	tp.load("about:settings")
	tp.do(func(d *Doc) {
		form := findForm(d, section("privacy"))
		setControls(form, map[string]string{"gpc": "on"})
		d.ds.lastActivation = time.Time{}
		d.ds.submitForm(form, nil, false)
	})
	tp.idle()
	if ps.Get().GPC {
		t.Fatal("submission without a user gesture applied")
	}
	if u := tp.url(); u != "about:settings" {
		t.Fatalf("refused submission navigated to %q", u)
	}
	// guarded button right after it appeared: ignored
	tp.load("about:history?host=a.example")
	ipAct(tp, formWith("op", "confirmhost"), nil, "op=confirmhost")
	tp.waitFor("the delete dialog", func(d *Doc) bool { return findForm(d, formWith("op", "delhost")) != nil })
	tp.do(func(d *Doc) {
		form := findForm(d, formWith("op", "delhost"))
		var btn *dom.Node
		for _, el := range form.FormElements() {
			if el.GetAttr("value") == "delhost" {
				btn = el
			}
		}
		if d.ds.ipage == nil || d.ds.ipage.guardAt.IsZero() {
			t.Error("the update that inserted the guarded button set no guard time")
			return
		}
		d.ds.shownAt = time.Now().Add(-time.Minute)
		// within the input delay of the dialog (as if it had just been
		// inserted: a loaded machine may run this task later than that)
		d.ds.ipage.guardAt = time.Now()
		d.ds.notifyActivation()
		d.ds.submitForm(form, btn, false)
	})
	tp.idle()
	if h.Len() != 1 {
		t.Fatal("guarded button acted within its input delay")
	}
	tp.do(func(d *Doc) {
		form := findForm(d, formWith("op", "delhost"))
		var btn *dom.Node
		for _, el := range form.FormElements() {
			if el.GetAttr("value") == "delhost" {
				btn = el
			}
		}
		// after the delay
		d.ds.ipage.guardAt = time.Now().Add(-interstitialInputDelay - 50*time.Millisecond)
		d.ds.notifyActivation()
		d.ds.submitForm(form, btn, false)
	})
	tp.idle()
	if h.Len() != 0 {
		t.Fatalf("guarded button after its delay did nothing: %q", docText(tp))
	}
	// a web page's form aimed at about:settings is a navigation the policy blocks
	s := newServer(t, map[string]string{"/f": `<form id=f action="about:settings" method="get"><input type=hidden name=do value=save><input type=hidden name=section value=privacy><input type=hidden name=gpc value=on><input id=b type=submit></form>`})
	tp.load(s.URL + "/f")
	tp.click("b")
	time.Sleep(50 * time.Millisecond)
	tp.idle()
	if ps.Get().GPC || strings.HasPrefix(tp.url(), "about:") {
		t.Fatalf("web page reached about:settings: %q gpc=%v", tp.url(), ps.Get().GPC)
	}
}

// TestClearBrowsingDataDialog: Ctrl+Shift+Delete's about:settings#clear-data
// shows Chromium's dialog in view, with a time range; clearing honours it.
func TestClearBrowsingDataDialog(t *testing.T) {
	prof := profile.OpenInMemory()
	h := prof.History()
	now := time.Now()
	h.Add("https://old.example/", "Old", now.Add(-3*time.Hour))
	h.Add("https://new.example/", "New", now.Add(-10*time.Minute))
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Downloads = m })
	tp.load("about:settings#clear-data")
	if !hasElement(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "modal" }) {
		t.Fatalf("no dialog for #clear-data: %q", docText(tp))
	}
	txt := docText(tp)
	for _, want := range []string{"Time range", "Last hour", "Last 24 hours", "Last 7 days", "Last 4 weeks", "All time",
		"Browsing history", "Download history", "Cookies and other site data", "Cached images and files", "1 entry"} {
		if !strings.Contains(txt, want) {
			t.Errorf("dialog lacks %q", want)
		}
	}
	// the dialog is inside the viewport
	x0, y0, x1, y1 := nodeBox(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "dlg" }, false)
	if x0 < 0 || y0 < 0 || x1 > 800 || y1 > 600 {
		t.Fatalf("dialog box %v,%v-%v,%v not in the 800x600 viewport", x0, y0, x1, y1)
	}
	// the counter follows the time range
	ipChange(tp, formWith("dlg", "1"), "range", "all")
	if !strings.Contains(docText(tp), "2 entries") {
		t.Fatalf("counter for all time: %q", docText(tp))
	}
	ipChange(tp, formWith("dlg", "1"), "range", "hour")
	// cookies: one set long ago is kept
	jar := prof.Cookies()
	u, _ := url.Parse("https://new.example/")
	uo, _ := url.Parse("https://old.example/")
	jar.Import([]netload.Cookie{{Name: "n", Value: "1", Domain: "new.example", Path: "/", Created: now.Add(-time.Minute), LastAccess: now}, {Name: "o", Value: "1", Domain: "old.example", Path: "/", Created: now.Add(-5 * time.Hour), LastAccess: now}})
	ipAct(tp, formWith("dlg", "1"), nil, "step=clear")
	if vs := h.Visits(); len(vs) != 1 || vs[0].URL != "https://old.example/" {
		t.Fatalf("last-hour clear left %+v", vs)
	}
	if len(jar.Cookies(u)) != 0 || len(jar.Cookies(uo)) != 1 {
		t.Fatalf("cookies after last-hour clear: new %v old %v", jar.Cookies(u), jar.Cookies(uo))
	}
	if hasElement(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "modal" }) {
		t.Fatal("dialog still open after clearing")
	}
	if u := tp.url(); u != "about:settings" {
		t.Fatalf("URL after closing the dialog = %q", u)
	}
	if !strings.Contains(toastText(tp), "Cleared browsing history") {
		t.Fatalf("toast %q", toastText(tp))
	}
	// opening from the section while scrolled down: in view; Escape cancels
	clickWhere(tp, named("button", "step", "dialog"))
	_, y0, _, y1 = nodeBox(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "dlg" }, false)
	if y0 < 0 || y1 > 600 {
		t.Fatalf("dialog opened from the section is off-screen: %v-%v", y0, y1)
	}
	tp.key("Escape", 0)
	tp.idle()
	if hasElement(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "modal" }) {
		t.Fatal("Escape did not close the dialog")
	}
	// all time clears everything selected, downloads included
	ipAct(tp, section("clear-data"), nil, "step=dialog")
	ipAct(tp, formWith("dlg", "1"), map[string]string{"range": "all"}, "step=clear")
	if h.Len() != 0 || len(jar.All()) != 0 {
		t.Fatalf("all-time clear left %d visits, %d cookies", h.Len(), len(jar.All()))
	}
	// same-document Ctrl+Shift+Delete (fragment navigation) opens it again
	tp.load("about:settings")
	tp.Navigate("about:settings#clear-data")
	tp.idle()
	if !hasElement(tp, func(n *dom.Node) bool { return n.GetAttr("class") == "modal" }) {
		t.Fatal("fragment navigation to #clear-data did not open the dialog")
	}
}

// TestClearDownloadHistory: "Download history" removes finished downloads
// in the time range (the files stay).
func TestClearDownloadHistory(t *testing.T) {
	srv := downloadServer(t, nil)
	m, _ := newDownloadManager(t)
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/file.zip")
	items := waitDownloads(t, m, 1)
	tp.load("about:settings#clear-data")
	if !strings.Contains(docText(tp), "1 download") {
		t.Fatalf("download counter: %q", docText(tp))
	}
	ipAct(tp, formWith("dlg", "1"), map[string]string{"history": "", "cookies": "", "cache": ""}, "step=clear")
	if len(m.List()) != 0 {
		t.Fatalf("download history not cleared: %+v", m.List())
	}
	_ = items
}

// TestHistoryActionsInPlace: about:history acts without navigating: the
// URL keeps no token, the page stays where it was, rows above do not
// move, and reload shows no "expired" message.
func TestHistoryActionsInPlace(t *testing.T) {
	prof := profile.OpenInMemory()
	h := prof.History()
	base := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 60; i++ {
		h.Add("https://r.example/"+itoa(i), "Row "+itoa(i), base.Add(time.Duration(i)*time.Second))
	}
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:history")
	hist := sessLen(tp)
	// remove a row far down with the mouse
	target := rowKey(base.Local().Format("2006-01-02"), "https://r.example/10")
	clickWhere(tp, named("button", "rm", target))
	sy := scrollY(tp)
	_, aboveY, _, _ := nodeBox(tp, func(n *dom.Node) bool {
		return n.GetAttr("id") == rowID(rowKey(base.Local().Format("2006-01-02"), "https://r.example/11"))
	}, false)
	if countVisits(h, "https://r.example/10") != 0 || h.Len() != 59 {
		t.Fatalf("row not removed (%d visits)", h.Len())
	}
	if u := tp.url(); u != "about:history" || sessLen(tp) != hist {
		t.Fatalf("action navigated: %q, %d history entries", u, sessLen(tp))
	}
	if sy == 0 {
		t.Fatal("the row was in view without scrolling: the test does not check the scroll position")
	}
	if !strings.Contains(toastText(tp), "Removed") {
		t.Fatalf("toast %q", toastText(tp))
	}
	// a second removal: the page does not move, the row above stays put
	clickWhere(tp, named("button", "rm", rowKey(base.Local().Format("2006-01-02"), "https://r.example/9")))
	if got := scrollY(tp); got != sy {
		t.Fatalf("scroll moved %v -> %v", sy, got)
	}
	_, y2, _, _ := nodeBox(tp, func(n *dom.Node) bool {
		return n.GetAttr("id") == rowID(rowKey(base.Local().Format("2006-01-02"), "https://r.example/11"))
	}, false)
	if y2 != aboveY {
		t.Fatalf("row above moved %v -> %v", aboveY, y2)
	}
	// selections survive a row action; delete selected
	tp.do(func(d *Doc) {
		form := findForm(d, formWith("op", "delsel"))
		for _, el := range form.FormElements() {
			if v := el.GetAttr("value"); el.GetAttr("name") == "sel" && (strings.HasSuffix(v, "/20") || strings.HasSuffix(v, "/21")) {
				el.SetChecked(true)
			}
		}
	})
	ipAct(tp, formWith("op", "delsel"), nil, "rm="+rowKey(base.Local().Format("2006-01-02"), "https://r.example/30"))
	checked := 0
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, formWith("op", "delsel")).FormElements() {
			if el.GetAttr("name") == "sel" && el.Checked() {
				checked++
			}
		}
	})
	if checked != 2 {
		t.Fatalf("%d selections after a row removal, want 2", checked)
	}
	ipAct(tp, formWith("op", "delsel"), nil, "op=delsel")
	if h.Len() != 55 || countVisits(h, "https://r.example/20") != 0 {
		t.Fatalf("delete selected: %d left", h.Len())
	}
	tp.Reload()
	tp.idle()
	if strings.Contains(docText(tp), "expired") || h.Len() != 55 {
		t.Fatalf("reload: %q", docText(tp))
	}
}

// TestDownloadsPageInPlace: about:downloads acts through the channel and
// refreshes itself in place (no meta refresh, no navigation).
func TestDownloadsPageInPlace(t *testing.T) {
	srv := downloadServer(t, nil)
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/file.zip")
	waitDownloads(t, m, 1)
	tp.load("about:downloads")
	if hasElement(tp, func(n *dom.Node) bool { return n.IsHTMLElement("meta") && n.HasAttribute("http-equiv") }) {
		t.Fatal("about:downloads still uses meta refresh")
	}
	hist := sessLen(tp)
	clickWhere(tp, named("button", "do", "remove"))
	if len(m.List()) != 0 {
		t.Fatalf("remove from list did not act: %q", docText(tp))
	}
	if tp.url() != "about:downloads" || sessLen(tp) != hist {
		t.Fatalf("action navigated: %q", tp.url())
	}
	if !strings.Contains(docText(tp), "Files you download appear here") {
		t.Fatalf("page not updated: %q", docText(tp))
	}
	// a new download shows up without reloading
	tp2 := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp2.load(srv.URL + "/file.zip")
	waitDownloads(t, m, 1)
	tp.waitFor("live refresh", func(d *Doc) bool {
		b := d.Document().Body()
		return b != nil && strings.Contains(b.TextContent(), "file.zip")
	})
}

// TestInternalChannelScreenshots saves screenshots of the channel's
// dialogs and toasts, light and dark, when BROWSERGO_PAGES_SHOT names a
// directory.
func TestInternalChannelScreenshots(t *testing.T) {
	dir := os.Getenv("BROWSERGO_PAGES_SHOT")
	if dir == "" {
		t.Skip("BROWSERGO_PAGES_SHOT not set")
	}
	for _, dark := range []bool{false, true} {
		sfx := ".png"
		if dark {
			sfx = "-dark.png"
		}
		prof := profile.OpenInMemory()
		historyFixture(prof.History())
		for i := 0; i < 40; i++ {
			prof.History().Add("https://r.example/"+itoa(i), "Row "+itoa(i), atDay(0, 8, i))
		}
		bm := prof.Bookmarks()
		work, _ := bm.AddFolder(profile.BarFolderID, -1, "Work")
		bm.AddIn(work.ID, -1, "https://go.dev/doc/", "Go documentation")
		b, _ := bm.AddIn(profile.BarFolderID, -1, "https://news.ycombinator.com/", "Hacker News")
		tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Width, c.Height, c.PrefersDark = 1100, 760, dark })
		shot := func(name string) {
			tp.idle()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			img, err := tp.Screenshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(dir, name+sfx))
			if err != nil {
				t.Fatal(err)
			}
			png.Encode(f, img)
			f.Close()
		}
		tp.load("about:settings")
		ipChange(tp, section("appearance"), "zoom", "125")
		clickWhere(tp, named("input", "gpc", ""))
		shot("settings-after-gpc")
		tp.load("about:settings#clear-data")
		shot("clear-data-dialog")
		tp.load("about:settings")
		clickWhere(tp, named("button", "step", "dialog"))
		shot("clear-data-dialog-from-section")
		ipAct(tp, formWith("dlg", "1"), map[string]string{"range": "all", "history": ""}, "step=clear")
		shot("clear-data-done")
		tp.load("about:history")
		clickWhere(tp, named("button", "rm", rowKey(atDay(0, 0, 0).Format("2006-01-02"), "https://r.example/20")))
		shot("history-after-remove")
		tp.load("about:history?host=a.example")
		ipAct(tp, formWith("op", "confirmhost"), nil, "op=confirmhost")
		shot("history-confirm-host")
		tp.load("about:bookmarks")
		ipAct(tp, allOf(formWith("op", "edit"), formWith("id", strconv.FormatInt(b.ID, 10))), nil, "op=edit")
		shot("bookmarks-edit-dialog")
		ipAct(tp, allOf(formWith("op", "delete"), formWith("id", strconv.FormatInt(work.ID, 10))), nil, "op=delete")
		shot("bookmarks-delete-folder")

		srv := downloadServer(t, nil)
		m, _ := newDownloadManager(t)
		dp := newTestPage(t, false, func(c *Config) { c.Downloads = m; c.Width, c.Height, c.PrefersDark = 1100, 500, dark })
		for i := 0; i < 3; i++ {
			dp.load(srv.URL + "/file.zip")
			waitDownloads(t, m, i+1)
		}
		dp.load("about:downloads")
		tp = dp
		clickWhere(tp, named("button", "do", "remove"))
		shot("downloads-after-remove")
	}
}
