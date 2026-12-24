package engine

import (
	"strings"
	"testing"
	"time"

	"browser/download"
	"browser/profile"
)

// about:settings in a private window linked to its regular profile
// (Firefox-style): the page says so, lists the regular profile's data,
// saves global settings in the regular profile (the private profile
// follows), keeps the private session's per-site state apart, and
// "Clear browsing data" clears the regular profile and the private
// session, borrowing the regular download list.
func TestSettingsPrivateWindowEditsRegular(t *testing.T) {
	reg, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	base := time.Now().Add(-time.Hour)
	reg.History().Add("https://regular.example/", "R", base)
	priv := profile.OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	priv.LinkRegular(reg)
	defer priv.Close()
	priv.History().Add("https://private-one.example/", "P1", base)
	priv.History().Add("https://private-two.example/", "P2", base.Add(time.Minute))
	// per-site state made in the private window stays there
	_ = priv.Prefs().SetSite("https://site-info.example/", profile.SiteSettings{Images: profile.ToggleBlock})

	regDL := download.NewManager(download.Config{Store: reg.DownloadHistory()})
	defer regDL.Close()
	lent, released := 0, 0
	tp := newTestPage(t, false, withProfile(priv), func(c *Config) {
		c.RegularDownloads = func() (*download.Manager, func()) {
			lent++
			return regDL, func() { released++ }
		}
	})
	tp.load("about:settings")
	txt := docText(tp)
	if !strings.Contains(txt, "You're in a private window. These are your regular settings") {
		t.Errorf("no private-window note: %q", txt)
	}
	if !strings.Contains(txt, "1 entry in your history") {
		t.Errorf("the clear row does not count the regular history: %q", txt)
	}
	if strings.Contains(txt, "site-info.example") {
		t.Error("the private session's site settings are listed")
	}
	if !strings.Contains(txt, "clears your regular profile and this private session") {
		t.Errorf("the clear row does not say what it clears: %q", txt)
	}
	if lent == 0 || lent != released {
		t.Errorf("regular download list lent %d times, released %d", lent, released)
	}

	// a global setting: saved in the regular profile, followed privately
	ipChange(tp, section("appearance"), "zoom", "125")
	if z := reg.Prefs().Get().DefaultZoom; z != 1.25 {
		t.Fatalf("regular zoom %v", z)
	}
	if z := priv.Prefs().Get().DefaultZoom; z != 1.25 {
		t.Errorf("the private profile did not follow: zoom %v", z)
	}
	if _, ok := reg.Prefs().Site("site-info.example"); ok {
		t.Error("a private site setting reached the regular profile")
	}

	// clear browsing data, all time: both histories go
	ipAct(tp, section("clear-data"), nil, "step=dialog")
	if !strings.Contains(docText(tp), "Clears the data of your regular profile, and the same data of this private session.") {
		t.Errorf("dialog note missing: %q", docText(tp))
	}
	ipAct(tp, formWith("dlg", "1"), map[string]string{"range": "all"}, "step=clear")
	if reg.History().Len() != 0 || priv.History().Len() != 0 {
		t.Errorf("after clearing: regular %d, private %d visits", reg.History().Len(), priv.History().Len())
	}
}

// A -private run's profile has no regular profile: its settings page is
// its own, in memory, without the note.
func TestSettingsUnlinkedPrivate(t *testing.T) {
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	tp := newTestPage(t, false, withProfile(priv))
	tp.load("about:settings")
	if strings.Contains(docText(tp), "These are your regular settings") {
		t.Error("note shown without a regular profile")
	}
	ipChange(tp, section("appearance"), "zoom", "125")
	if z := priv.Prefs().Get().DefaultZoom; z != 1.25 {
		t.Errorf("zoom %v", z)
	}
}
