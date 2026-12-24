package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"browser/contentblock"
	"browser/doh"
	"browser/dom"
	"browser/profile"
)

// The About section's "No telemetry" row names what the browser contacts
// on its own with the current settings.
func TestAboutSelfContacts(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	_ = ps.Update(func(p *profile.Prefs) {
		p.ContentBlocking = false
		p.BlockLists = []string{contentblock.BuiltinID}
	})
	if txt := selfContactsText(ps); !strings.Contains(txt, "connects only to the sites you open") || strings.Contains(txt, "itself contacts") {
		t.Fatalf("nothing enabled: %q", txt)
	}
	raw, _ := json.Marshal(doh.Prefs{Mode: doh.ModeFallback, Provider: "quad9"})
	if err := ps.SetExtra(doh.PrefsKey, raw); err != nil {
		t.Fatal(err)
	}
	_ = ps.Update(func(p *profile.Prefs) {
		p.ContentBlocking = true
		p.BlockLists = contentblock.WithThreatLists(nil, contentblock.RecommendedThreatLists())
	})
	txt := selfContactsText(ps)
	if strings.Contains(txt, "update") || strings.Contains(txt, "release") {
		t.Errorf("there is no updater, yet the row names one: %q", txt)
	}
	for _, want := range []string{"secure DNS provider (Quad9)", "content blocker filter lists", "phishing and malware lists", "No telemetry"} {
		if !strings.Contains(txt, want) {
			t.Errorf("text lacks %q: %q", want, txt)
		}
	}
	// and the settings page shows it
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if got := docText(tp); !strings.Contains(got, "secure DNS provider (Quad9)") {
		t.Error("About section lacks the secure DNS provider")
	}
}

// Remembered clipboard-read decisions are listed in about:settings and
// can be changed or reset.
func TestClipboardSettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	ps := prof.Prefs()
	SetClipboardReadDecision(ps, "https://paste.example", profile.ToggleAllow)
	SetClipboardReadDecision(ps, "https://nosy.example", profile.ToggleBlock)
	if s := ClipboardReadSites(ps); len(s) != 2 || s[0].Origin != "https://nosy.example" || s[1].Read != profile.ToggleAllow {
		t.Fatalf("sites %+v", s)
	}
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	txt := docText(tp)
	if !strings.Contains(txt, "https://paste.example") || !strings.Contains(txt, "https://nosy.example") {
		t.Fatalf("clipboard decisions not listed")
	}
	byID := func(id string) func(*dom.Node) bool {
		return func(n *dom.Node) bool { return n.GetAttr("id") == id }
	}
	// clip-0 is nosy.example (sorted): allow it, then reset paste.example
	ipAct(tp, byID("clip-0"), map[string]string{"read": "allow"}, "")
	if got := ClipboardReadDecision(ps, "https://nosy.example"); got != profile.ToggleAllow {
		t.Fatalf("after change: %q", got)
	}
	tp.load("about:settings")
	ipAct(tp, byID("clip-1"), nil, "do2=reset")
	if got := ClipboardReadDecision(ps, "https://paste.example"); got != profile.ToggleDefault {
		t.Fatalf("after reset: %q", got)
	}
	if len(ClipboardReadSites(ps)) != 1 {
		t.Fatalf("reset site still listed: %+v", ClipboardReadSites(ps))
	}
}
