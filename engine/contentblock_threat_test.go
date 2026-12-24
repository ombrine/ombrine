package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/dom"
	"browser/netload"
	"browser/profile"
)

// threatTestPage returns a page whose blocker has the URLhaus threat
// list enabled with the given text (served by a fake fetch).
func threatTestPage(t *testing.T, list string) (*testPage, *contentblock.Service) {
	t.Helper()
	urlhaus, _ := contentblock.LookupList("urlhaus")
	fetch := func(ctx context.Context, u string) ([]byte, error) {
		if u == urlhaus.URL {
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
	l := netload.NewLoader()
	l.Blocker = svc
	return newWebPage(t, func(c *Config) { c.Loader = l }), svc
}

// markClass gives the first element with class cls the id id.
func markClass(tp *testPage, cls, id string) bool {
	found := false
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if c, _ := e.GetAttribute("class"); !found && e.Type == dom.ElementNode && c == cls {
				e.SetAttribute("id", id)
				found = true
			}
			return !found
		})
	})
	return found
}

// A navigation to a host on a threat list shows the malware warning
// naming the list, without requesting the page; "Go back" returns, and
// "Continue anyway" (behind Details, user activation only) lets the
// host through for the session.
func TestThreatWarningPage(t *testing.T) {
	tp, svc := threatTestPage(t, "# Title: test\n127.0.0.1\n")
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>real</title><p id=real>real page</p>`,
		"/start": `<!doctype html><title>start</title><p id=start>start</p>`})
	lh := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	tp.load(lh + "/start")
	tp.waitFor("start page", func(d *Doc) bool { return hasBox(d, "start") })
	nreq := func() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.reqs) }
	n := nreq()
	tp.load(s.URL + "/p")
	txt := ""
	tp.waitFor("warning", func(d *Doc) bool { txt = cbDocText(d.Document()); return strings.Contains(txt, "contains malware") })
	if !strings.Contains(txt, "URLhaus malicious hosts") || !strings.Contains(txt, "127.0.0.1") || strings.Contains(txt, "Page blocked") {
		t.Errorf("warning page: %s", txt)
	}
	if nreq() != n {
		t.Fatal("listed page was requested")
	}
	// "Go back"
	if !markClass(tp, "btn", "back") {
		t.Fatal("no Go back button")
	}
	tp.click("back")
	tp.waitFor("back at the start page", func(d *Doc) bool { return hasBox(d, "start") })
	// again, then continue anyway: script cannot, the user can
	tp.load(s.URL + "/p")
	tp.waitFor("warning again", func(d *Doc) bool { return strings.Contains(cbDocText(d.Document()), "contains malware") })
	tp.Eval(`document.querySelector("a.unsafe").click()`)
	tp.idle()
	if nreq() != n {
		t.Fatal("script went past the warning")
	}
	if !markClass(tp, "unsafe", "unsafe") {
		t.Fatal("no continue link")
	}
	tp.do(func(d *Doc) {
		d.Document().Root().Walk(func(e *dom.Node) bool {
			if e.IsHTMLElement("details") {
				e.SetAttribute("open", "")
			}
			return true
		})
	})
	waitInputDelay(t, tp)
	tp.click("unsafe")
	tp.waitFor("real page", func(d *Doc) bool { return hasBox(d, "real") })
	if _, ok := svc.ThreatFor(cbURL(s.URL + "/p")); !ok {
		t.Error("ThreatFor after continue")
	}
	// a navigation that becomes a download from the host is refused
	if !tp.threatDownloadRefused(cbURL(s.URL + "/f.exe")) {
		t.Error("download from a listed host not refused")
	}
	if tp.threatDownloadRefused(cbURL(lh + "/f.exe")) {
		t.Error("download from another host refused")
	}
}

// The warning escapes the URL and names only catalog text.
func TestThreatPageHTML(t *testing.T) {
	u := cbURL(`https://evil.example/<script>x</script>?a="b"`)
	h := threatPageHTML(u, u, contentblock.ThreatMatch{Category: contentblock.ThreatDeceptive, List: "phishing-filter"}, "tok")
	if strings.Contains(h, "<script>x") || !strings.Contains(h, "Deceptive site ahead") || !strings.Contains(h, "Phishing URL Blocklist") {
		t.Errorf("page: %s", h)
	}
	if !strings.Contains(h, "<details>") || !strings.Contains(h, "about:cbproceed?token=tok") || !strings.Contains(h, "action=back&amp;token=tok") {
		t.Error("controls missing")
	}
}

// The "Phishing and malware protection" section lists the threat lists
// (off by default) and saves them next to the ad lists; the content
// blocking section neither shows nor drops them.
func TestThreatSettings(t *testing.T) {
	prof := profile.OpenInMemory()
	svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n"})
	l := netload.NewLoader()
	l.Blocker = svc
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Loader = l })
	tp.load("about:settings")
	txt := docText(tp)
	for _, want := range []string{"Phishing and malware protection", "URLhaus malicious hosts", "Phishing URL Blocklist",
		"Turn on the recommended lists", "never sent to anyone"} {
		if !strings.Contains(txt, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	thr := allOf(section("threat-protection"), formWith("op", "lists"))
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, thr).FormElements() {
			if el.GetAttr("name") == "list" {
				el.SetChecked(el.GetAttr("value") == "urlhaus")
			}
		}
	})
	ipChange(tp, thr, "op", "lists")
	want := strings.Join(append(contentblock.DefaultLists(), "urlhaus"), ",")
	if got := strings.Join(prof.Prefs().Get().BlockLists, ","); got != want {
		t.Fatalf("BlockLists = %s, want %s", got, want)
	}
	// saving the ad lists keeps the threat list
	cb := allOf(section("content-blocking"), formWith("on", ""))
	tp.load("about:settings")
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, cb).FormElements() {
			if el.GetAttr("name") == "list" {
				if el.GetAttr("value") == "urlhaus" {
					t.Error("threat list shown among the ad lists")
				}
				el.SetChecked(el.GetAttr("value") == "easylist")
			}
		}
	})
	ipChange(tp, cb, "on", "on")
	if got := strings.Join(prof.Prefs().Get().BlockLists, ","); got != "easylist,urlhaus" {
		t.Errorf("after saving the ad lists: %s", got)
	}
}
