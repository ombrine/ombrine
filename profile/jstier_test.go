package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// JavaScript trust tiers (jstier.go): the global tier, site overrides,
// merging, persistence and compatibility with the two-state fields.

func TestJSTierGlobalAndSite(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	ps.SetJavaScriptDefault(false) // the GUI
	u := prefURL(t, "https://www.example.com/")
	if e := ps.For(u); e.JSTier != JSBlocked || e.JavaScript {
		t.Fatalf("GUI default: %+v", e)
	}
	if err := ps.SetJSTier(JSFirstParty); err != nil {
		t.Fatal(err)
	}
	g := ps.Get()
	if g.JSTier() != JSFirstParty || g.JavaScript || !g.JavaScriptFirstParty || !g.JavaScriptSet {
		t.Fatalf("global first-party: %+v", g)
	}
	if e := ps.For(u); e.JSTier != JSFirstParty || !e.JavaScript {
		t.Fatalf("effective first-party: %+v", e)
	}
	// a deliberate choice survives the run's default changing
	ps.SetJavaScriptDefault(true)
	if g := ps.Get(); g.JSTier() != JSFirstParty {
		t.Fatalf("default overwrote the tier: %+v", g)
	}
	// site overrides win, in every direction
	for _, tg := range []Toggle{ToggleBlock, ToggleAllow, ToggleFirstParty} {
		ps.SetSite("example.com", SiteSettings{JavaScript: tg})
		want := tg.JSTier(JSBlocked)
		if e := ps.For(u); e.JSTier != want || e.JavaScript != (want != JSBlocked) {
			t.Errorf("override %q: %+v", tg, e)
		}
	}
	ps.SetJSTier(JSBlocked)
	if err := ps.SetSiteJSTier("example.com", JSFirstParty); err != nil {
		t.Fatal(err)
	}
	if ss, _ := ps.Site("example.com"); ss.JavaScript != ToggleFirstParty {
		t.Fatalf("SetSiteJSTier stored %+v", ss)
	}
	if e := ps.For(u); e.JSTier != JSFirstParty {
		t.Fatalf("site first-party over global blocked: %+v", e)
	}
	// the first-party toggle is a JavaScript value only
	ps.SetSite("other.example", SiteSettings{Images: ToggleFirstParty, Popups: ToggleFirstParty})
	if _, ok := ps.Site("other.example"); ok {
		t.Error("first-party accepted for images/popups")
	}
	// legacy callers of Resolve see "some scripts run"
	if !ToggleFirstParty.Resolve(false) {
		t.Error("Resolve(firstParty) = false")
	}
}

func TestJSTierUpdateMarksSet(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	ps.SetJavaScriptDefault(false)
	ps.Update(func(p *Prefs) { p.JavaScriptFirstParty = true })
	if g := ps.Get(); !g.JavaScriptSet || g.JSTier() != JSFirstParty {
		t.Fatalf("first-party via Update: %+v", g)
	}
	ps.Reset()
	if g := ps.Get(); g.JavaScriptSet || g.JSTier() != JSBlocked {
		t.Fatalf("after reset: %+v", g)
	}
}

func TestJSTierMerge(t *testing.T) {
	cases := []struct{ a, b, want Toggle }{
		{ToggleAllow, ToggleFirstParty, ToggleFirstParty},
		{ToggleFirstParty, ToggleAllow, ToggleFirstParty},
		{ToggleFirstParty, ToggleBlock, ToggleBlock},
		{ToggleDefault, ToggleFirstParty, ToggleFirstParty},
		{ToggleFirstParty, ToggleDefault, ToggleFirstParty},
		{ToggleAllow, ToggleDefault, ToggleAllow},
	}
	for _, c := range cases {
		if got := mergeSiteSettings(SiteSettings{JavaScript: c.a}, SiteSettings{JavaScript: c.b}).JavaScript; got != c.want {
			t.Errorf("merge(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

func TestJSTierPersisted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, prefsFileName)
	ps := openPrefs(path)
	ps.SetJSTier(JSFirstParty)
	ps.SetSiteJSTier("example.com", JSFirstParty)
	ps.SetSiteJSTier("bank.example", JSBlocked)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil || string(m["javaScriptFirstParty"]) != "true" {
		t.Fatalf("file lacks the first-party flag: %s", data)
	}
	ps2 := openPrefs(path)
	ps2.SetJavaScriptDefault(false)
	if g := ps2.Get(); g.JSTier() != JSFirstParty {
		t.Fatalf("reopened global tier %v", g.JSTier())
	}
	if ss, _ := ps2.Site("example.com"); ss.JavaScript != ToggleFirstParty {
		t.Fatalf("reopened site %+v", ss)
	}
	// an unknown JavaScript value from a newer or broken file is no override
	os.WriteFile(path, []byte(`{"version":1,"javaScriptSet":true,"sites":{"x.example":{"javaScript":"sometimes"}}}`), 0o600)
	if _, ok := openPrefs(path).Site("x.example"); ok {
		t.Error("invalid JavaScript toggle kept")
	}
}

func TestJSTierNames(t *testing.T) {
	for _, tr := range []JSTier{JSBlocked, JSFirstParty, JSAllowed} {
		got, ok := ParseJSTier(tr.String())
		if !ok || got != tr {
			t.Errorf("ParseJSTier(%q) = %v, %v", tr.String(), got, ok)
		}
		if tr.Toggle().JSTier(JSAllowed) != tr {
			t.Errorf("Toggle round trip of %v", tr)
		}
		if tr.Label() == "" {
			t.Errorf("no label for %v", tr)
		}
	}
	if _, ok := ParseJSTier("sometimes"); ok {
		t.Error("ParseJSTier accepted junk")
	}
	if JSBlocked.Next() != JSFirstParty || JSFirstParty.Next() != JSAllowed || JSAllowed.Next() != JSBlocked {
		t.Error("Next cycle")
	}
}
