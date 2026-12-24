package engine

import (
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

// bfEnforceNow runs the cache's enforcement on the page's loop.
func bfEnforceNow(tp *testPage) {
	tp.do(func(d *Doc) { d.ds.p.bfEnforce() })
}

// bfCachedPaths returns the paths of the cached documents, oldest first.
func bfCachedPaths(tp *testPage) string {
	var out []string
	tp.do(func(d *Doc) {
		for _, be := range d.ds.p.bf.entries {
			out = append(out, be.ds.url.Path)
		}
	})
	return strings.Join(out, " ")
}

// bfPinMeasured marks the cached documents as measured, so that the byte
// budget evicts on what they are charged without a heap walk first, and
// returns what each is charged, oldest first.
func bfPinMeasured(tp *testPage) []int64 {
	var out []int64
	tp.do(func(d *Doc) {
		for _, be := range d.ds.p.bf.entries {
			be.measured = true
			out = append(out, be.bytes)
		}
	})
	return out
}

// TestBFCacheSettingOff: with the setting Off nothing is cached, what
// was cached is dropped when the setting changes (and at the next
// navigation when the stored setting changed some other way), other
// profiles are not affected, and Automatic caches again.
func TestBFCacheSettingOff(t *testing.T) {
	bfSaveState(t)
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	s := newBFServer(t, bfPages(""))
	tp := newWebPage(t, withProfile(prof))
	other := newWebPage(t) // no profile: the in-memory setting, Automatic
	for _, p := range []*testPage{tp, other} {
		p.load(s.URL + "/a")
		p.load(s.URL + "/b")
		if n := bfLen(p); n != 1 {
			t.Fatalf("entries after leaving /a = %d, want 1", n)
		}
	}
	if err := SetBFCacheMode(ps, BFCacheOff); err != nil {
		t.Fatal(err)
	}
	// (applied on the page's own loop: no navigation needed)
	tp.waitFor("the cache to empty", func(d *Doc) bool { return d.BFCacheLen() == 0 })
	if n := bfLen(other); n != 1 {
		t.Errorf("a page of another profile has %d entries, want 1", n)
	}
	tp.load(s.URL + "/c")
	if n := bfLen(tp); n != 0 {
		t.Fatalf("Off: %d entries after a navigation", n)
	}
	tp.goBackTo("/b")
	if got := s.hit("/b"); got != 3 { // both pages, then again
		t.Errorf("/b fetched %d times, want 3 (loaded again)", got)
	}
	if got := notRestored(tp); got != `"masked"` {
		t.Errorf("notRestoredReasons = %s, want masked", got)
	}
	if n := bfLen(tp); n != 0 {
		t.Errorf("Off: %d entries after going back", n)
	}
	// Automatic again: the next document left is cached
	if err := SetBFCacheMode(ps, BFCacheAuto); err != nil {
		t.Fatal(err)
	}
	tp.load(s.URL + "/d")
	if n := bfLen(tp); n != 1 {
		t.Fatalf("Automatic again: %d entries, want 1", n)
	}
	// the stored setting changed without SetBFCacheMode (a restored
	// backup, a private window following its regular profile): the cache
	// goes at the next navigation
	raw, _ := json.Marshal(bfModeData{Mode: BFCacheOff})
	if err := ps.SetExtra(bfModeKey, raw); err != nil {
		t.Fatal(err)
	}
	tp.load(s.URL + "/c")
	if n := bfLen(tp); n != 0 {
		t.Errorf("Off in the prefs: %d entries after the next navigation", n)
	}
	if n := bfProcBytes.Load(); n < 0 {
		t.Errorf("cache bytes of the process = %d", n)
	}
}

// TestBFCacheSettingSmaller: Smaller keeps at most two documents per
// page and a quarter of the automatic byte budget, evicting the oldest
// first, also for documents cached before the setting changed.
func TestBFCacheSettingSmaller(t *testing.T) {
	bfSaveState(t)
	bfMeasureWait = 10 * time.Millisecond
	t.Run("entries", func(t *testing.T) {
		prof := profile.OpenInMemory()
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t, withProfile(prof))
		for _, p := range []string{"/a", "/b", "/c", "/d"} {
			tp.load(s.URL + p)
		}
		if got := bfCachedPaths(tp); got != "/a /b /c" {
			t.Fatalf("Automatic: cached %q, want /a /b /c", got)
		}
		if err := SetBFCacheMode(prof.Prefs(), BFCacheSmaller); err != nil {
			t.Fatal(err)
		}
		tp.waitFor("two entries", func(d *Doc) bool { return d.BFCacheLen() == 2 })
		if got := bfCachedPaths(tp); got != "/b /c" {
			t.Errorf("Smaller: cached %q, want /b /c (the oldest evicted)", got)
		}
		tp.load(s.URL + "/a")
		if got := bfCachedPaths(tp); got != "/c /d" {
			t.Errorf("Smaller, after another navigation: cached %q, want /c /d", got)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		bfBudgetFloor = 0 // (test documents are far below the real floor)
		prof := profile.OpenInMemory()
		s := newBFServer(t, bfPages(""))
		tp := newWebPage(t, withProfile(prof))
		left := bfProcBytes.Load() // what other tests' pages still hold
		bfProcBudget = 1 << 40
		for _, p := range []string{"/b", "/c", "/d"} {
			tp.load(s.URL + p)
		}
		sizes := bfPinMeasured(tp)
		if len(sizes) != 2 || sizes[0] <= 0 || sizes[1] <= 0 {
			t.Fatalf("cached sizes %v, want two documents", sizes)
		}
		// a quarter of the automatic budget holds the newer document
		// and half of the older one
		bfProcBudget = 4 * (left + sizes[1] + sizes[0]/2)
		bfEnforceNow(tp)
		if got := bfCachedPaths(tp); got != "/b /c" {
			t.Fatalf("Automatic: cached %q, want /b /c (budget %d, sizes %v)", got, bfProcBudget, sizes)
		}
		if err := SetBFCacheMode(prof.Prefs(), BFCacheSmaller); err != nil {
			t.Fatal(err)
		}
		tp.waitFor("one entry", func(d *Doc) bool { return d.BFCacheLen() == 1 })
		if got := bfCachedPaths(tp); got != "/c" {
			t.Errorf("Smaller: cached %q, want /c (budget %d, sizes %v)", got, bfProcBudget/4, sizes)
		}
		tp.goBackTo("/c")
		if got := s.hit("/c"); got != 1 {
			t.Errorf("/c fetched %d times, want 1 (restored from the cache)", got)
		}
	})
}

// TestBFCachePressureLowersBudget: a memory pressure report halves the
// byte budget for ten minutes: the oldest document over it is evicted
// the next time the bounds are enforced, and after the period the full
// budget applies again. TrimMemory is such a report.
func TestBFCachePressureLowersBudget(t *testing.T) {
	bfSaveState(t)
	advance := bfFakeClock(t)
	bfBudgetFloor = 0 // (test documents are far below the real floor)
	bfPressureHold = 10 * time.Minute
	s := newBFServer(t, bfPages(""))
	tp := newWebPage(t)
	left := bfProcBytes.Load()
	bfProcBudget = 1 << 40
	for _, p := range []string{"/b", "/c", "/d"} {
		tp.load(s.URL + p)
	}
	sizes := bfPinMeasured(tp)
	if len(sizes) != 2 || sizes[0] <= 0 || sizes[1] <= 0 {
		t.Fatalf("cached sizes %v, want two documents", sizes)
	}
	// half of the budget holds the newer document and half of the older
	bfProcBudget = 2 * (left + sizes[1] + sizes[0]/2)
	bfEnforceNow(tp)
	if got := bfCachedPaths(tp); got != "/b /c" {
		t.Fatalf("no pressure: cached %q, want /b /c", got)
	}
	bfNotePressure()
	if got := tp.bfLimitsNow(); got.bytes != bfProcBudget/2 || got.entries != bfMaxEntries || !got.on {
		t.Fatalf("under pressure: limits %+v, want half of %d", got, bfProcBudget)
	}
	bfEnforceNow(tp)
	if got := bfCachedPaths(tp); got != "/c" {
		t.Fatalf("under pressure: cached %q, want /c (the oldest evicted)", got)
	}
	advance(10*time.Minute - time.Second)
	if got := tp.bfLimitsNow(); got.bytes != bfProcBudget/2 {
		t.Fatalf("9:59 after the report: budget %d, want half of %d", got.bytes, bfProcBudget)
	}
	advance(time.Second)
	if got := tp.bfLimitsNow(); got.bytes != bfProcBudget {
		t.Fatalf("ten minutes after the report: budget %d, want %d again", got.bytes, bfProcBudget)
	}
	// the full budget holds two such documents again
	tp.load(s.URL + "/a")
	bfPinMeasured(tp)
	bfEnforceNow(tp)
	if got := bfCachedPaths(tp); got != "/c /d" {
		t.Errorf("after the period: cached %q, want /c /d", got)
	}
	// TrimMemory (the system's or the governor's report) starts a period
	// and empties the page's cache
	tp.TrimMemory(false)
	tp.waitFor("the cache to empty", func(d *Doc) bool { return d.BFCacheLen() == 0 })
	if got := tp.bfLimitsNow(); got.bytes != bfProcBudget/2 {
		t.Errorf("after TrimMemory: budget %d, want half of %d", got.bytes, bfProcBudget)
	}
	// phones keep their policy: no halving
	bfPressureLowers = false
	if got := tp.bfLimitsNow(); got.bytes != bfProcBudget {
		t.Errorf("phone, after TrimMemory: budget %d, want %d", got.bytes, bfProcBudget)
	}
}

// bfLimitsNow returns the page's cache bounds (on its loop).
func (tp *testPage) bfLimitsNow() bfLimits {
	var l bfLimits
	tp.do(func(d *Doc) { l = d.ds.p.bfLimits() })
	return l
}

// TestBFCacheModeStorage: the setting is stored in the profile's prefs
// only when it differs from the default, invalid values are refused or
// read as Automatic, pages without a profile share an in-memory setting,
// and a private profile follows its regular profile.
func TestBFCacheModeStorage(t *testing.T) {
	bfSaveState(t)
	ps := profile.OpenInMemory().Prefs()
	if m := BFCacheModeOf(ps); m != BFCacheAuto {
		t.Fatalf("default mode %q", m)
	}
	for _, m := range []BFCacheMode{BFCacheSmaller, BFCacheOff, BFCacheAuto} {
		if err := SetBFCacheMode(ps, m); err != nil {
			t.Fatal(err)
		}
		if got := BFCacheModeOf(ps); got != m {
			t.Errorf("mode %q after setting %q", got, m)
		}
	}
	if raw := ps.Extra(bfModeKey); len(raw) != 0 {
		t.Errorf("default stored: %s", raw)
	}
	_ = SetBFCacheMode(ps, BFCacheSmaller)
	if raw := string(ps.Extra(bfModeKey)); raw != `{"mode":"smaller"}` {
		t.Errorf("stored %s", raw)
	}
	if err := SetBFCacheMode(ps, "huge"); err == nil {
		t.Error("invalid mode accepted")
	}
	if got := BFCacheModeOf(ps); got != BFCacheSmaller {
		t.Errorf("mode %q after an invalid one", got)
	}
	for _, raw := range []string{`{"mode":"huge"}`, `"off"`, `[1]`, `{"mode":7}`} {
		if err := ps.SetExtra(bfModeKey, json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
		if got := BFCacheModeOf(ps); got != BFCacheAuto {
			t.Errorf("stored %s read as %q, want auto", raw, got)
		}
	}
	// no profile: process memory
	if err := SetBFCacheMode(nil, BFCacheOff); err != nil {
		t.Fatal(err)
	}
	if got := BFCacheModeOf(nil); got != BFCacheOff {
		t.Errorf("in-memory mode %q", got)
	}
	_ = SetBFCacheMode(nil, BFCacheAuto)
	// a private window's profile follows its regular profile
	reg := profile.OpenInMemory()
	priv := profile.OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	priv.LinkRegular(reg)
	defer priv.Close()
	if err := SetBFCacheMode(reg.Prefs(), BFCacheOff); err != nil {
		t.Fatal(err)
	}
	if got := BFCacheModeOf(priv.Prefs()); got != BFCacheOff {
		t.Errorf("the private profile did not follow: %q", got)
	}
}

// TestBFCacheSettingsRow: the "Back/forward cache" row of about:settings
// in the Performance section's form (ui/discard.go: the window's
// section is in this test binary when a test file imports the ui
// package; otherwise a stand-in built the same way is used): shown with
// the stored choice selected, saved when the select changes, applied to
// the open pages, and other values change nothing.
func TestBFCacheSettingsRow(t *testing.T) {
	bfSaveState(t)
	sec := "performance"
	settingsReg.mu.Lock()
	_, real := settingsReg.sections[sec]
	settingsReg.mu.Unlock()
	if !real {
		sec = "zz-perf"
		RegisterSettingsSection(SettingsSection{ID: sec, Title: "Test performance", Order: 1000,
			Render: func(c *SettingsContext) htmltemplate.HTML {
				return htmltemplate.HTML(`<form action="about:settings" method="get" data-apply="change">`) + c.Hidden() + BFCacheSettingsRow(c) + `</form>`
			},
			Action: func(c *SettingsContext, f url.Values) string { return savedMsg(BFCacheSettingsSave(c, f)) },
		})
		defer func() {
			settingsReg.mu.Lock()
			delete(settingsReg.sections, sec)
			settingsReg.mu.Unlock()
		}()
	}
	t.Logf("section %q", sec)
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if txt := docText(tp); !strings.Contains(txt, "Back/forward cache") || !strings.Contains(txt, "Pages you leave stay in memory") {
		t.Fatalf("row missing: %q", txt)
	}
	selected := func() (value string, labels []string) {
		tp.do(func(d *Doc) {
			form := findForm(d, section(sec))
			if form == nil {
				return
			}
			form.Walk(func(n *dom.Node) bool {
				if n.IsHTMLElement("select") && n.GetAttr("name") == "bfcache" {
					for _, o := range n.Options() {
						labels = append(labels, strings.TrimSpace(o.TextContent()))
						if o.Selected() {
							value = o.GetAttr("value")
						}
					}
				}
				return true
			})
		})
		return value, labels
	}
	v, labels := selected()
	if v != "auto" || strings.Join(labels, "|") != "Automatic|Smaller|Off" {
		t.Fatalf("select shows %q of %v, want auto of Automatic, Smaller, Off", v, labels)
	}
	// a web page of the same profile, with a cached document
	s := newBFServer(t, bfPages(""))
	web := newWebPage(t, withProfile(prof))
	for _, p := range []string{"/a", "/b", "/c", "/d"} {
		web.load(s.URL + p)
	}
	if n := bfLen(web); n != 3 {
		t.Fatalf("entries = %d, want 3", n)
	}
	before := ps.Get()
	for _, c := range []struct {
		value   string
		mode    BFCacheMode
		entries int
	}{{"smaller", BFCacheSmaller, 2}, {"off", BFCacheOff, 0}, {"auto", BFCacheAuto, 0}} {
		ipChange(tp, section(sec), "bfcache", c.value)
		if got := BFCacheModeOf(ps); got != c.mode {
			t.Fatalf("after choosing %q: mode %q", c.value, got)
		}
		if v, _ := selected(); v != c.value {
			t.Errorf("after choosing %q the page shows %q", c.value, v)
		}
		web.waitFor("the running page to follow", func(d *Doc) bool { return d.BFCacheLen() == c.entries })
	}
	// (the Memory Saver settings of the same form are left as they were)
	if p := ps.Get(); p.MemorySaver != before.MemorySaver || p.MemorySaverMinutes != before.MemorySaverMinutes ||
		p.MemorySaverKeepPinned != before.MemorySaverKeepPinned {
		t.Errorf("the Memory Saver settings changed: %v %d %v, were %v %d %v", p.MemorySaver, p.MemorySaverMinutes, p.MemorySaverKeepPinned,
			before.MemorySaver, before.MemorySaverMinutes, before.MemorySaverKeepPinned)
	}
	// the page shows the stored choice when loaded again
	_ = SetBFCacheMode(ps, BFCacheSmaller)
	tp.load("about:settings")
	if v, _ := selected(); v != "smaller" {
		t.Errorf("reloaded page shows %q, want smaller", v)
	}
	// values that are not options, and forms without the control
	for _, f := range []url.Values{
		{"do": {"save"}, "section": {sec}, "bfcache": {"huge"}},
		{"do": {"save"}, "section": {sec}},
		{"do": {"save"}, "section": {sec}, "bfcache": {""}},
	} {
		tp.do(func(d *Doc) {
			d.ds.notifyActivation()
			d.ds.ipageRun(f, false, nil)
		})
		if got := BFCacheModeOf(ps); got != BFCacheSmaller {
			t.Errorf("%v changed the mode to %q", f, got)
		}
	}
	// the search box finds the row
	tp.load("about:settings?search=bfcache")
	if txt := docText(tp); !strings.Contains(txt, "Back/forward cache") {
		t.Errorf("search for bfcache: %q", txt)
	}
}
