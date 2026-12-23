package profile

import (
	"os"
	"path/filepath"
	"testing"
)

// The global JavaScript setting: unset choices follow the store's default
// (SetJavaScriptDefault), deliberate ones are kept.

func TestJavaScriptDefaultUnset(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	if g := ps.Get(); !g.JavaScript || g.JavaScriptSet {
		t.Fatalf("new store: %+v", g)
	}
	var n int
	ps.Subscribe(func(c PrefsChange) { n++ })
	ps.SetJavaScriptDefault(false) // the GUI
	if g := ps.Get(); g.JavaScript || g.JavaScriptSet || n != 1 {
		t.Fatalf("after GUI default: js=%v set=%v notified=%d", g.JavaScript, g.JavaScriptSet, n)
	}
	if e := ps.For(prefURL(t, "https://example.com/")); e.JavaScript {
		t.Fatal("unset choice in the GUI must block scripts")
	}
	// an unrelated change does not make the choice explicit
	ps.Update(func(p *Prefs) { p.GPC = true })
	if g := ps.Get(); g.JavaScriptSet || g.JavaScript {
		t.Fatalf("unrelated update marked JS: %+v", g)
	}
	// a per-site override wins
	ps.SetSite("example.com", SiteSettings{JavaScript: ToggleAllow})
	if e := ps.For(prefURL(t, "https://www.example.com/")); !e.JavaScript {
		t.Fatal("site allow ignored")
	}
}

func TestJavaScriptExplicitKept(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	ps.SetJavaScriptDefault(false)
	ps.Update(func(p *Prefs) { p.JavaScript = true }) // about:settings "Allowed by default"
	if g := ps.Get(); !g.JavaScript || !g.JavaScriptSet {
		t.Fatalf("explicit allow: %+v", g)
	}
	ps.SetJavaScriptDefault(false)
	if g := ps.Get(); !g.JavaScript {
		t.Fatal("the default overwrote the user's choice")
	}
	// Reset makes the choice unset again: the run's default applies
	ps.Reset()
	if g := ps.Get(); g.JavaScript || g.JavaScriptSet {
		t.Fatalf("after reset: %+v", g)
	}
	// an explicit block equal to the default stays explicit once marked
	ps.Update(func(p *Prefs) { p.JavaScript = false; p.JavaScriptSet = true })
	ps.SetJavaScriptDefault(true)
	if g := ps.Get(); g.JavaScript || !g.JavaScriptSet {
		t.Fatalf("explicit block: %+v", g)
	}
}

func TestJavaScriptMigration(t *testing.T) {
	cases := []struct {
		name, file     string
		wantSet        bool
		wantGUI, wantT bool // effective JavaScript with the GUI default, with the tool default
	}{
		{"old allowed (never changed)", `{"version":1,"javaScript":true}`, false, false, true},
		{"old blocked (chosen)", `{"version":1,"javaScript":false}`, true, false, false},
		{"new unset", `{"version":1,"javaScript":false,"javaScriptSet":false}`, false, false, true},
		{"new explicit allow", `{"version":1,"javaScript":true,"javaScriptSet":true}`, true, true, true},
		{"no javaScript at all", `{"version":1}`, false, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, prefsFileName), []byte(c.file), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, gui := range []bool{true, false} {
				p, err := Open(Options{Dir: dir, CacheBytes: -1})
				if err != nil {
					t.Fatal(err)
				}
				ps := p.Prefs()
				if gui {
					ps.SetJavaScriptDefault(false)
				}
				g := ps.Get()
				want := c.wantT
				if gui {
					want = c.wantGUI
				}
				if g.JavaScriptSet != c.wantSet || g.JavaScript != want {
					t.Errorf("gui=%v: js=%v set=%v, want js=%v set=%v", gui, g.JavaScript, g.JavaScriptSet, want, c.wantSet)
				}
				// a save keeps the marker (the GUI's effective value
				// must not become a choice for later tool runs)
				ps.Update(func(p *Prefs) { p.GPC = !p.GPC })
				p.Close()
			}
			// ReadPrefs (private windows, locked profiles) and the copy
			// a private window makes keep the unset default
			rp, sites := ReadPrefs(dir)
			if rp.JavaScriptSet != c.wantSet {
				t.Errorf("ReadPrefs set=%v", rp.JavaScriptSet)
			}
			priv := OpenPrivate(rp, sites)
			priv.Prefs().SetJavaScriptDefault(false)
			cp := OpenPrivate(priv.Prefs().Get(), priv.Prefs().Sites())
			if got := cp.Prefs().Get().JavaScript; got != c.wantGUI {
				t.Errorf("private copy js=%v want %v", got, c.wantGUI)
			}
			cp.Prefs().Update(func(p *Prefs) { p.GPC = true })
			if got := cp.Prefs().Get().JavaScript; got != c.wantGUI {
				t.Errorf("private copy after update js=%v want %v", got, c.wantGUI)
			}
		})
	}
}
