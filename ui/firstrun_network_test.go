package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
	"browser/profile"
	"browser/spell"
)

// No network until the user acts (owner decision 2026-12-24). Every
// connection the browser makes on its own for a profile goes through one
// of three hooks, which record it here and fail it (nothing leaves the
// machine): the content blocker's list downloads (testListFetch), the
// spelling dictionary downloads (the spell manager's Fetcher) and name
// lookups, secure DNS included (the profile's resolver). Page loads go
// to a local test server only.

type netRec struct {
	mu                     sync.Mutex
	lists, spells, lookups []string
}

func (r *netRec) add(to *[]string, s string) {
	r.mu.Lock()
	*to = append(*to, s)
	r.mu.Unlock()
}

func (r *netRec) counts() (lists, spells, lookups int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lists), len(r.spells), len(r.lookups)
}

func (r *netRec) listURLs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lists...)
}

var errOfflineTest = errors.New("no network in this test")

// recResolver records lookups and answers none.
type recResolver struct{ rec *netRec }

func (r recResolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	r.rec.add(&r.rec.lookups, host)
	return netload.Resolution{}, errOfflineTest
}

// useNetRec installs the hooks for the test; sysDict adds an en_US
// system dictionary (no download needed).
func useNetRec(t *testing.T, sysDict bool) *netRec {
	t.Helper()
	rec := &netRec{}
	var dirs []string
	if sysDict {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "en_US.aff"), []byte(spellTestAff), 0o644)
		os.WriteFile(filepath.Join(dir, "en_US.dic"), []byte(spellTestDic), 0o644)
		dirs = []string{dir}
	}
	oldFetch, oldNew, oldLangs := testListFetch, newSpellManager, spellOSLanguages
	testListFetch = func(ctx context.Context, raw string) ([]byte, error) {
		rec.add(&rec.lists, raw)
		return nil, errOfflineTest
	}
	newSpellManager = func(prof *profile.Profile, _ bool) *spell.Manager {
		return spell.NewManager(spell.ManagerConfig{ExtraDirs: dirs, FetchOnDemand: true, Fetch: func(ctx context.Context, u string, max int64) ([]byte, error) {
			rec.add(&rec.spells, u)
			return nil, errOfflineTest
		}})
	}
	spellOSLanguages = func() []string { return []string{"en-US"} }
	t.Cleanup(func() { testListFetch, newSpellManager, spellOSLanguages = oldFetch, oldNew, oldLangs })
	return rec
}

// startFirstRun starts a person's window on a fresh on-disk profile (a
// plain start: the welcome page opens) and installs the recording
// resolver once the page shows.
func startFirstRun(t *testing.T, rec *netRec, prep func(*profile.Profile)) (*Browser, *fancyWindow, chan error, *profile.Profile) {
	t.Helper()
	prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prof.Close() })
	if prep != nil {
		prep(prof)
	}
	// lookups before the welcome page shows (Strict then installs its
	// resolver, replaced again below)
	prof.NetworkState().SetResolver(recResolver{rec})
	win := newFancy(1000, 700, 1)
	b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true})
	waitUntil(t, "welcome page", func() bool { return strings.HasPrefix(win.Title(), "Welcome") })
	// the welcome page opened after FirstRunBegin installed Strict's
	// secure DNS resolver: replace it by the recorder
	prof.NetworkState().SetResolver(recResolver{rec})
	return b, win, done, prof
}

// untouched waits with no interaction and checks that nothing connected.
func untouched(t *testing.T, rec *netRec, prof *profile.Profile, d time.Duration) {
	t.Helper()
	time.Sleep(d)
	if l, s, n := rec.counts(); l+s+n != 0 {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		t.Fatalf("connections with no interaction: lists %v, dictionaries %v, lookups %v", rec.lists, rec.spells, rec.lookups)
	}
	if !engine.FirstRunNetworkHeld(prof) {
		t.Fatal("the network gate opened by itself")
	}
}

func waitListDownloads(t *testing.T, rec *netRec, what string) {
	t.Helper()
	waitUntil(t, what+" starts the list downloads", func() bool { l, _, _ := rec.counts(); return l > 0 })
	easy := false
	for _, u := range rec.listURLs() {
		easy = easy || strings.Contains(u, "easylist")
	}
	if !easy {
		t.Errorf("%s: no EasyList download among %v", what, rec.listURLs())
	}
}

func spellTestServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>site</title><body style="margin:0"><textarea id=t style="position:absolute;left:20px;top:20px;width:400px;height:60px"></textarea>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFirstRunNoNetworkUntilConsent(t *testing.T) {
	t.Run("navigate", func(t *testing.T) {
		rec := useNetRec(t, false)
		srv := spellTestServer(t)
		b, win, done, prof := startFirstRun(t, rec, nil)
		defer quitUI(t, win, done)
		untouched(t, rec, prof, 1500*time.Millisecond)
		prof.Prefs().Update(func(p *profile.Prefs) { p.HTTPSOnly = false }) // the test site is plain HTTP
		// a dictionary is not fetched for a field focused before consent
		onUI(t, b, func() { b.spellFieldFocused(b.cur(), b.spell.m) })
		time.Sleep(100 * time.Millisecond)
		if _, s, _ := rec.counts(); s != 0 {
			t.Fatalf("dictionary fetched before consent: %v", rec.spells)
		}
		// typing an address is consent for the page and starts the lists
		onUI(t, b, func() { b.navigateInput(b.cur(), srv.URL+"/") })
		waitUntil(t, "the site", func() bool { return strings.HasPrefix(win.Title(), "site") })
		waitListDownloads(t, rec, "navigating")
		if engine.FirstRunNetworkHeld(prof) {
			t.Error("the gate is still closed")
		}
		if _, s, _ := rec.counts(); s != 0 {
			t.Fatalf("dictionary fetched before any text field was focused: %v", rec.spells)
		}
		// the first focused text field fetches the missing dictionary and
		// names the server in a bar
		var ch int
		onUI(t, b, func() { ch = b.ch })
		click(win, 100, ch+40)
		waitUntil(t, "dictionary download", func() bool { _, s, _ := rec.counts(); return s > 0 })
		var msg string
		waitUntil(t, "download note", func() bool {
			onUI(t, b, func() {
				if r, ok := b.gpuBarCur(); ok && r.kind == barSpellDL {
					msg = barMessages(r)[0]
				}
			})
			return msg != ""
		})
		if !strings.Contains(msg, "raw.githubusercontent.com") || !strings.Contains(msg, "LibreOffice") {
			t.Errorf("note %q", msg)
		}
		var items []string
		onUI(t, b, func() { items = b.gpuBarItems() })
		if len(items) != 1 || items[0] != "gpubarclose" {
			t.Errorf("note bar items %v, want Close only", items)
		}
		onUI(t, b, func() { b.gpuBarAction("close") })
		onUI(t, b, func() {
			if _, ok := b.gpuBarCur(); ok {
				t.Error("the note did not close")
			}
		})
	})
	for _, c := range []struct{ name, what string }{
		{"starting point", "a confirmed starting point"},
		{"start browsing", "Start browsing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := useNetRec(t, false)
			_, win, done, prof := startFirstRun(t, rec, nil)
			defer quitUI(t, win, done)
			untouched(t, rec, prof, 500*time.Millisecond)
			// what the welcome page's actions do on the page's loop
			// (engine TestFirstRunConsentPaths presses the buttons)
			go func() {
				if c.name == "starting point" {
					engine.ApplyPosture(prof.Prefs(), engine.PostureBalanced)
				}
				engine.FirstRunConsent(prof)
			}()
			waitListDownloads(t, rec, c.what)
		})
	}
	t.Run("existing profile", func(t *testing.T) {
		// a profile past its first run before this rule: lists update at
		// start, as before
		rec := useNetRec(t, false)
		prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer prof.Close()
		engine.MarkFirstRunWelcome(prof)
		win := newFancy(800, 600, 1)
		_, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, FirstRun: true})
		defer quitUI(t, win, done)
		waitListDownloads(t, rec, "starting an existing profile")
	})
	t.Run("no first run", func(t *testing.T) {
		// a profile still waiting from an earlier start, opened by a run
		// that shows no welcome page (-no-first-run, an agent's window):
		// it does not wait, and it does not open the gate either
		rec := useNetRec(t, false)
		prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer prof.Close()
		engine.FirstRunHoldNetwork(prof)
		engine.FirstRunRelease(prof) // that start ended
		win := newFancy(800, 600, 1)
		_, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true})
		defer quitUI(t, win, done)
		waitListDownloads(t, rec, "a run without the welcome page")
		if !engine.FirstRunNetworkHeld(prof) {
			t.Error("a run without the welcome page cleared the gate")
		}
	})
	t.Run("dictionary installed", func(t *testing.T) {
		rec := useNetRec(t, true)
		srv := spellTestServer(t)
		prof, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		defer prof.Close()
		win := newFancy(800, 600, 1)
		b, done := startMenuUI(t, Config{Window: win, Profile: prof, Quiet: true, Home: srv.URL + "/"})
		defer quitUI(t, win, done)
		waitUntil(t, "the site", func() bool { return strings.HasPrefix(win.Title(), "site") })
		var sm *spell.Manager
		onUI(t, b, func() { sm = b.spell.m })
		waitUntil(t, "system dictionary ready", func() bool { return sm != nil && sm.Checker() != nil })
		var ch int
		onUI(t, b, func() { ch = b.ch })
		click(win, 100, ch+40)
		time.Sleep(500 * time.Millisecond)
		if _, s, _ := rec.counts(); s != 0 {
			t.Errorf("a dictionary was downloaded with one installed: %v", rec.spells)
		}
		onUI(t, b, func() {
			if r, ok := b.gpuBarCur(); ok && r.kind == barSpellDL {
				t.Error("download note without a download")
			}
		})
	})
}
