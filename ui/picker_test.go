package ui

import (
	"image"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/platform"
	"browser/profile"
)

// The element picker: while it is on the page gets no clicks; hovering
// highlights, a click picks, the panel's choices change the filter and
// its preview, "Create" saves the filter to My filters. The shield popup
// opens it and the request log.
func TestElementPicker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Picker</title><body style="margin:0;font:16px sans-serif" onclick="document.title='page clicked'">
<h1 style="margin:16px 24px">News of the day</h1>
<div class="ad-box sponsored" style="margin:0 24px;width:420px;height:90px;background:#fc0;font-size:28px">Buy now! Big sale!</div>
<p style="margin:16px 24px">Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt.</p>
<img src="http://ads.test/banner.png" width=300 height=50><script src="http://tracker.test/t.js"></script>
<div class="ad-box sponsored" style="margin:0 24px;width:300px;height:60px;background:#fc0">Another ad</div>
<p style="margin:16px 24px">Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris.</p></body>`))
	}))
	defer srv.Close()
	prof := profile.OpenInMemory()
	pol := contentblock.PolicyFromPrefs(prof.Prefs())
	svc := contentblock.New(contentblock.Options{Dir: t.TempDir(), Rules: "||ads.test^\n||tracker.test^\n", Policy: &pol})
	win := newFancy(1000, 700, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true, ContentBlock: svc})
	defer quitUI(t, win, done)
	waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Picker") })
	waitUntil(t, "blocked", func() bool {
		n := 0
		onUI(t, b, func() { n, _, _ = b.cur().page.ContentBlocking() })
		return n == 2
	})
	// the shield popup offers the picker and the request log
	var pick, logID bool
	onUI(t, b, func() {
		b.openPopup(popupShield, false)
		for _, it := range b.popupItems() {
			pick = pick || it.id == "cbpick" && !it.disabled
			logID = logID || it.id == "cblog"
		}
		b.closePopup()
	})
	if !pick || !logID {
		t.Fatalf("shield popup: pick %v log %v", pick, logID)
	}
	var ch int
	onUI(t, b, func() {
		ch = b.ch
		b.startEPick(b.cur(), image.Point{}, false)
	})
	// hover the big ad
	win.Inject(platform.MouseEvent{X: 100, Y: ch + 100, Kind: platform.MouseMove})
	waitUntil(t, "hover", func() bool {
		ok := false
		onUI(t, b, func() { ok = b.epick.hover.OK && b.epick.hover.Label == "div.ad-box.sponsored" })
		return ok
	})
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "picker-hover.png")
	click(win, 100, ch+100)
	var filters []string
	waitUntil(t, "picked", func() bool {
		ok := false
		onUI(t, b, func() { ok, filters = b.epick.sel.OK && b.epick.count == 1, b.epick.sel.Filters })
		return ok
	})
	if strings.HasPrefix(win.Title(), "page clicked") {
		t.Fatal("the page got the picker's click")
	}
	// the generic choice: both ads
	gen := len(filters) - 1
	if !strings.HasSuffix(filters[gen], "##.ad-box") {
		t.Fatalf("filters %q", filters)
	}
	onUI(t, b, func() { b.epickAct("row:" + strconv.Itoa(gen)) })
	waitUntil(t, "preview", func() bool {
		n := 0
		onUI(t, b, func() { n = b.epick.count })
		return n == 2
	})
	time.Sleep(150 * time.Millisecond)
	saveShot(t, win, "picker.png")
	var create [2]int
	onUI(t, b, func() {
		for _, c := range b.epick.ctl {
			if c.id == "create" {
				create = [2]int{int((c.r.Min.X + c.r.W()/2) * b.scale), int((c.r.Min.Y + c.r.H()/2) * b.scale)}
			}
		}
	})
	click(win, create[0], create[1])
	waitUntil(t, "filter saved", func() bool { return strings.Contains(svc.UserRules(), "##.ad-box") })
	onUI(t, b, func() {
		if b.epick.on {
			t.Error("picker still on after Create")
		}
	})
	if strings.HasPrefix(win.Title(), "page clicked") {
		t.Fatal("the page got the picker's click")
	}
	var id uint64
	onUI(t, b, func() { id = b.cur().page.ContentBlockLogID() })
	_ = svc.SetUserRules(svc.UserRules() + "\n! from the picker\n||bad.test^$frobnicate\nexample.com##p{color:red}\n||tracker2.test^$third-party")
	onUI(t, b, func() { b.openSettings("about:settings#my-filters") })
	waitUntil(t, "settings", func() bool { return strings.HasPrefix(win.Title(), "Settings") })
	time.Sleep(400 * time.Millisecond)
	saveShot(t, win, "my-filters.png")
	onUI(t, b, func() { b.newTab("about:blocked?page=" + strconv.FormatUint(id, 10)) })
	waitUntil(t, "request log", func() bool { return strings.HasPrefix(win.Title(), "Request log") })
	time.Sleep(400 * time.Millisecond)
	saveShot(t, win, "request-log.png")
}
