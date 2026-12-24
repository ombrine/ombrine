package engine

import (
	"testing"
	"time"

	"browser/profile"
)

// Text mode gives a new profile the Strict posture once; a used profile,
// or one the GUI already started, keeps its settings. A standalone
// private profile starts in Strict.
func TestFirstRunTextPosture(t *testing.T) {
	open := func() *profile.Profile {
		p, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}
	p := open()
	if err := FirstRunTextBegin(p); err != nil {
		t.Fatal(err)
	}
	if CurrentPosture(p.Prefs()) != PostureStrict || !p.Prefs().Get().HTTPSOnly {
		t.Fatalf("new profile in text mode: posture %q", CurrentPosture(p.Prefs()))
	}
	// the hint was shown: a later choice is never overwritten
	_ = MarkFirstRunTextHint(p)
	_ = ApplyPosture(p.Prefs(), PostureBalanced)
	_ = FirstRunTextBegin(p)
	if CurrentPosture(p.Prefs()) != PostureBalanced {
		t.Fatal("second text-mode start re-applied Strict")
	}
	// a used profile keeps its settings
	u := open()
	u.History().Add("https://a.example/", "A", time.Now())
	_ = FirstRunTextBegin(u)
	if u.Prefs().Get().HTTPSOnly {
		t.Fatal("used profile got Strict")
	}
	// the GUI's welcome page already ran: nothing to do
	g := open()
	_ = MarkFirstRunWelcome(g)
	_ = FirstRunTextBegin(g)
	if g.Prefs().Get().HTTPSOnly {
		t.Fatal("profile started by the GUI got Strict from text mode")
	}
	// standalone private
	pp := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	defer pp.Close()
	if err := StandalonePrivatePosture(pp); err != nil {
		t.Fatal(err)
	}
	if CurrentPosture(pp.Prefs()) != PostureStrict {
		t.Fatalf("standalone private: %q", CurrentPosture(pp.Prefs()))
	}
	// in-memory automation profiles are untouched
	m := profile.OpenInMemory()
	_ = StandalonePrivatePosture(m)
	_ = FirstRunTextBegin(m)
	if m.Prefs().Get().HTTPSOnly {
		t.Fatal("in-memory profile got Strict")
	}
}
