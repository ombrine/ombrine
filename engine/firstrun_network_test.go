package engine

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/platform"
	"browser/profile"
)

// No network until the user acts (owner decision 2026-12-24): the
// first-run network gate of a new profile, and the welcome page's paths
// that open it.

func heldProfile(t *testing.T) *profile.Profile {
	t.Helper()
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	t.Cleanup(func() { FirstRunRelease(prof) }) // (runs first)
	if err := FirstRunHoldNetwork(prof); err != nil {
		t.Fatal(err)
	}
	if !FirstRunNetworkHeld(prof) {
		t.Fatal("a new profile's first run is not held")
	}
	return prof
}

func waitGateOpen(t *testing.T, prof *profile.Profile, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for FirstRunNetworkHeld(prof) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not open the network gate", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFirstRunNetworkGateState(t *testing.T) {
	prof := heldProfile(t)
	if !FirstRunWelcomeDue(prof) {
		t.Fatal("welcome not due")
	}
	// the welcome page opens: Strict is applied, the gate stays closed,
	// and the page is due again at the next start
	if err := FirstRunBegin(prof); err != nil {
		t.Fatal(err)
	}
	if CurrentPosture(prof.Prefs()) != PostureStrict || !FirstRunNetworkHeld(prof) || !FirstRunWelcomeDue(prof) {
		t.Fatalf("after FirstRunBegin: posture %q held %v due %v", CurrentPosture(prof.Prefs()), FirstRunNetworkHeld(prof), FirstRunWelcomeDue(prof))
	}
	// reopened while held: the user's own changes since are kept
	prof.Prefs().Update(func(p *profile.Prefs) { p.HTTPSOnly = false })
	FirstRunBegin(prof)
	if prof.Prefs().Get().HTTPSOnly {
		t.Fatal("reopening the welcome page applied Strict again")
	}
	// the gate is persisted
	dir := prof.Dir()
	prof.Close()
	prof2, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof2.Close()
	if !FirstRunNetworkHeld(prof2) {
		t.Fatal("the gate was not saved")
	}
	if err := FirstRunConsent(prof2); err != nil || FirstRunNetworkHeld(prof2) || FirstRunWelcomeDue(prof2) {
		t.Fatalf("consent: err %v held %v due %v", err, FirstRunNetworkHeld(prof2), FirstRunWelcomeDue(prof2))
	}
	if FirstRunHoldNetwork(prof2); FirstRunNetworkHeld(prof2) {
		t.Fatal("a profile past its first run was held again")
	}

	// profiles that are not held: one already past the welcome page
	// before this rule (Welcome set, no gate), a used one, in-memory and
	// private ones
	old, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	MarkFirstRunWelcome(old)
	FirstRunHoldNetwork(old)
	used, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer used.Close()
	used.History().Add("https://example.com/", "Example", time.Now())
	FirstRunHoldNetwork(used)
	mem := profile.OpenInMemory()
	FirstRunHoldNetwork(mem)
	for name, p := range map[string]*profile.Profile{"existing": old, "used": used, "in-memory": mem} {
		if FirstRunNetworkHeld(p) {
			t.Errorf("%s profile held", name)
		}
	}
	if FirstRunNetworkHeld(nil) || FirstRunConsent(nil) != nil {
		t.Error("nil profile")
	}
}

// The welcome page says what each starting point downloads, from the
// hosts of the lists themselves, and that nothing was downloaded yet.
func TestWelcomeSaysWhatDownloads(t *testing.T) {
	prof := heldProfile(t)
	FirstRunBegin(prof)
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:welcome")
	dl := map[string]string{}
	var wait string
	tp.do(func(d *Doc) {
		for _, id := range []string{PostureStrict, PostureBalanced, PostureChromeLike} {
			if n := d.Document().GetElementByID("p-" + id + "-dl"); n != nil {
				dl[id] = n.TextContent()
			}
		}
		if n := d.Document().GetElementByID("net-wait"); n != nil {
			wait = n.TextContent()
		}
	})
	if !strings.Contains(wait, "Nothing has been downloaded yet") {
		t.Errorf("no not-yet note: %q", wait)
	}
	// the publishers as the page names them: shared hosting by its name
	pub := func(raw string) string {
		u, _ := url.Parse(raw)
		switch h := u.Hostname(); {
		case strings.HasSuffix(h, ".github.io"):
			return "GitHub"
		case strings.HasSuffix(h, ".gitlab.io"):
			return "GitLab"
		default:
			return h
		}
	}
	var adHosts []string
	for _, id := range append(contentblock.DefaultLists(), contentblock.StartingPointLists()...) {
		l, _ := contentblock.LookupList(id)
		if h := pub(l.URL); h != "GitHub" && h != "GitLab" { // (shared with the threat lists)
			adHosts = append(adHosts, h)
		}
	}
	if len(adHosts) == 0 {
		t.Fatal("no default lists")
	}
	for _, h := range adHosts {
		if !strings.Contains(dl[PostureStrict], h) || !strings.Contains(dl[PostureBalanced], h) {
			t.Errorf("Strict/Balanced do not name %s: %q / %q", h, dl[PostureStrict], dl[PostureBalanced])
		}
		if strings.Contains(dl[PostureChromeLike], h) {
			t.Errorf("Chrome-like (blocker off) names the ad list host %s: %q", h, dl[PostureChromeLike])
		}
	}
	for _, id := range contentblock.RecommendedThreatLists() {
		l, ok := contentblock.LookupList(id)
		if !ok {
			t.Fatalf("threat list %s unknown", id)
		}
		name := pub(l.URL)
		for _, p := range []string{PostureStrict, PostureBalanced, PostureChromeLike} {
			if !strings.Contains(dl[p], name) {
				t.Errorf("%s does not name %s (%s): %q", p, name, l.URL, dl[p])
			}
		}
	}
	if !strings.Contains(dl[PostureStrict], "secure DNS through Cloudflare") || strings.Contains(dl[PostureBalanced], "DNS") || strings.Contains(dl[PostureChromeLike], "DNS") {
		t.Errorf("secure DNS line: strict %q balanced %q chrome-like %q", dl[PostureStrict], dl[PostureBalanced], dl[PostureChromeLike])
	}
	// a page load opens nothing
	if !FirstRunNetworkHeld(prof) {
		t.Error("loading the welcome page opened the gate")
	}
}

// Each consent path opens the gate: a confirmed starting point, "Start
// browsing" (which then opens the new tab page), and opening a site.
// Internal pages and a press without a user gesture do not.
func TestFirstRunConsentPaths(t *testing.T) {
	t.Run("posture", func(t *testing.T) {
		prof := heldProfile(t)
		tp := newTestPage(t, false, withProfile(prof))
		tp.load("about:welcome")
		// without a gesture: nothing
		tp.do(func(d *Doc) {
			form := findForm(d, formWith("op", "posture"))
			var btn *dom.Node
			for _, el := range form.FormElements() {
				if isSubmitButton(el) && el.GetAttr("value") == PostureBalanced {
					btn = el
				}
			}
			pastInputDelay(d)
			d.ds.submitForm(form, btn, false)
		})
		tp.idle()
		if !FirstRunNetworkHeld(prof) {
			t.Fatal("a press without a gesture opened the gate")
		}
		ipAct(tp, formWith("op", "posture"), nil, "posture=balanced")
		if FirstRunNetworkHeld(prof) || CurrentPosture(prof.Prefs()) != PostureBalanced {
			t.Fatalf("after Balanced: held %v posture %q", FirstRunNetworkHeld(prof), CurrentPosture(prof.Prefs()))
		}
		var wait bool
		tp.do(func(d *Doc) { wait = d.Document().GetElementByID("net-wait") != nil })
		if wait {
			t.Error("the not-yet note stays after the choice")
		}
	})
	t.Run("start browsing", func(t *testing.T) {
		prof := heldProfile(t)
		FirstRunBegin(prof)
		tp := newTestPage(t, false, withProfile(prof))
		tp.load("about:welcome")
		ipAct(tp, formWith("op", "start"), nil, "")
		if FirstRunNetworkHeld(prof) {
			t.Fatal("Start browsing did not open the gate")
		}
		if CurrentPosture(prof.Prefs()) != PostureStrict {
			t.Errorf("skipping changed the posture: %q", CurrentPosture(prof.Prefs()))
		}
		tp.waitFor("new tab page", func(d *Doc) bool { return d.URL() == "about:newtab" })
	})
	t.Run("navigate", func(t *testing.T) {
		var mu sync.Mutex
		hits := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<title>site</title>"))
		}))
		defer srv.Close()
		prof := heldProfile(t)
		tp := newTestPage(t, false, withProfile(prof))
		for _, u := range []string{"about:welcome", "about:newtab", "about:blank"} {
			tp.load(u)
			if !FirstRunNetworkHeld(prof) {
				t.Fatalf("%s opened the gate", u)
			}
		}
		tp.load(srv.URL + "/")
		waitGateOpen(t, prof, "opening a site")
		mu.Lock()
		defer mu.Unlock()
		if hits == 0 {
			t.Error("the site was not loaded")
		}
	})
	t.Run("private window", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<title>site</title>")) }))
		defer srv.Close()
		prof := heldProfile(t)
		// a site opened in another window of the run (a private or
		// in-memory profile) is consent too
		tp := newTestPage(t, false, withProfile(profile.OpenInMemory()))
		tp.load(srv.URL + "/")
		waitGateOpen(t, prof, "a site opened in a private window")
	})
	t.Run("not this run's gate", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<title>site</title>")) }))
		defer srv.Close()
		prof := heldProfile(t)
		// a run that holds no gate (MCP, -no-first-run) opens none
		FirstRunRelease(prof)
		tp := newTestPage(t, false, withProfile(prof))
		tp.load(srv.URL + "/")
		time.Sleep(100 * time.Millisecond)
		if !FirstRunNetworkHeld(prof) {
			t.Error("a run without the welcome page opened the gate")
		}
	})
}

// noterSpell is a fakeSpell that counts SpellFieldFocused calls.
type noterSpell struct {
	*fakeSpell
	mu    sync.Mutex
	focus int
}

func (n *noterSpell) SpellFieldFocused() { n.mu.Lock(); n.focus++; n.mu.Unlock() }
func (n *noterSpell) focused() int       { n.mu.Lock(); defer n.mu.Unlock(); return n.focus }

// The checker hears about a checked field getting focus (the browser
// then fetches missing dictionaries), once per focus, and never for
// fields that are not checked.
func TestSpellFieldFocusNoted(t *testing.T) {
	ns := &noterSpell{fakeSpell: newFakeSpell()}
	s := newServer(t, map[string]string{"/p": `<!doctype html><body style="margin:0;font:16px/20px sans-serif">
<input id=off spellcheck=false><input id=mail type=email><input id=pw type=password>
<textarea id=ta></textarea><div id=ce contenteditable style="min-height:20px">x</div><button id=btn>b</button></body>`})
	tp := newTestPage(t, false, func(c *Config) { c.Spell = ns })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	for _, id := range []string{"off", "mail", "pw", "btn"} {
		tp.click(id)
		tp.idle()
	}
	if n := ns.focused(); n != 0 {
		t.Fatalf("%d notes for fields that are not checked", n)
	}
	tp.click("ta")
	tp.waitFor0("textarea noted", func() bool { return ns.focused() == 1 })
	tp.typeText("abc")
	tp.idle()
	if n := ns.focused(); n != 1 {
		t.Fatalf("typing noted again: %d", n)
	}
	tp.click("ce")
	tp.waitFor0("contenteditable noted", func() bool { return ns.focused() == 2 })
	tp.click("btn")
	tp.idle()
	tp.click("ta")
	tp.waitFor0("refocus noted", func() bool { return ns.focused() == 3 })
}
