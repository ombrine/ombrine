package ui

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/profile"
)

func TestSiteWarningsLookalike(t *testing.T) {
	b := &Browser{}
	for raw, want := range map[string]string{
		"https://xn--80ak6aa92e.com/":   "Looks like apple.com but is another site",
		"https://www.xn--pypal-4ve.com": "Looks like paypal.com but is another site",
		"https://apple.com/":            "",
		"https://xn--mnchen-3ya.de/":    "",
		"about:settings":                "",
		"file:///tmp/x":                 "",
	} {
		u, _ := url.Parse(raw)
		items := b.siteWarnings(u)
		got := ""
		if len(items) > 0 {
			got = items[0].label
			if items[0].kind != itemSecurity || items[0].icon != siteInsecure {
				t.Errorf("%s: item %+v", raw, items[0])
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

// threatService returns a blocker with the URLhaus list set to list.
func threatService(t *testing.T, list string) *contentblock.Service {
	t.Helper()
	uh, _ := contentblock.LookupList("urlhaus")
	fetch := func(ctx context.Context, u string) ([]byte, error) {
		if u == uh.URL {
			return []byte(list), nil
		}
		return nil, errors.New("404")
	}
	pol := contentblock.Policy{Enabled: true, Lists: []string{contentblock.BuiltinID, "urlhaus"}}
	svc := contentblock.New(contentblock.Options{Fetch: fetch, Policy: &pol})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	svc.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for svc.ThreatIndex().Empty() {
		if time.Now().After(deadline) {
			t.Fatal("threat list not loaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return svc
}

// The malware warning in a window, and the site information popup of a
// listed site and of a lookalike address (screenshots with
// UI_SHOT_DIR).
func TestUIThreatWarning(t *testing.T) {
	srv := browsePagesServer(t)
	svc := threatService(t, "127.0.0.1\n")
	lh := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: lh + "/root", ContentBlock: svc})
	h.waitTitle("Page root")
	h.typeURL(srv.URL + "/evil")
	h.waitTitle("Dangerous site")
	h.browseShot("threat-warning.png")
	var items []popItem
	h.call(func() {
		h.b.openPopup(popupSiteInfo, false)
		items = h.b.siteInfoItems()
	})
	found := false
	for _, it := range items {
		if it.id == "threat" && strings.Contains(it.label, "Malware site: URLhaus malicious hosts") {
			found = true
		}
	}
	if !found {
		t.Errorf("site information of a listed site: %+v", items)
	}
	h.browseShot("siteinfo-threat.png")
	h.call(func() {
		h.b.closePopup()
		if tb := h.b.cur(); tb != nil {
			tb.url = "https://xn--80ak6aa92e.com/"
		}
		h.b.openPopup(popupSiteInfo, false)
		items = h.b.siteInfoItems()
	})
	found = false
	for _, it := range items {
		if it.id == "lookalike" {
			found = true
		}
	}
	if !found {
		t.Errorf("site information of a lookalike: %+v", items)
	}
	h.browseShot("siteinfo-lookalike.png")
	if shotDir() != "" {
		h.call(func() { h.b.closePopup() })
		h.typeURL("about:settings?search=phishing")
		waitUntil(t, "settings", func() bool { _, ti := h.shown(); return strings.Contains(ti, "ettings") })
		time.Sleep(300 * time.Millisecond)
		h.browseShot("threat-settings.png")
	}
}

// The ad blocker's block page and an ordinary site information popup
// (the "before" pictures).
func TestUIThreatBefore(t *testing.T) {
	if shotDir() == "" {
		t.Skip("UI_SHOT_DIR not set")
	}
	srv := browsePagesServer(t)
	pol := contentblock.Policy{Enabled: true, Lists: []string{contentblock.BuiltinID}}
	svc := contentblock.New(contentblock.Options{Rules: "||127.0.0.1^$document\n", Policy: &pol})
	lh := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	h := startBrowse(t, Config{Profile: profile.OpenInMemory(), Home: lh + "/root", ContentBlock: svc})
	h.waitTitle("Page root")
	h.call(func() { h.b.openPopup(popupSiteInfo, false) })
	h.browseShot("before-siteinfo.png")
	h.call(func() { h.b.closePopup() })
	h.typeURL(srv.URL + "/evil")
	h.waitTitle("Page blocked")
	h.browseShot("before-blockpage.png")
}
