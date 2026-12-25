package engine

import (
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/internal/brand"
	"browser/internal/buildinfo"
	"browser/netload"
	"browser/profile"
)

func withButton(name, value string) func(*dom.Node) bool {
	return func(form *dom.Node) bool {
		for _, el := range form.FormElements() {
			if el.GetAttr("name") == name && el.GetAttr("value") == value {
				return true
			}
		}
		return false
	}
}

// about:version describes the build and links to the releases page;
// there is no updater: no Updates part, no buttons, no settings section.
func TestAboutVersion(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:version?op=check") // an old action URL does nothing
	txt := docText(tp)
	rev := netload.RevocationListInfo()
	for _, want := range []string{"Version", "Commit", "Built", runtime.Version(), runtime.GOOS + "/" + runtime.GOARCH, "Build tags",
		"Profile", "in memory", "JavaScript", "Content blocking", "HSTS preload", "built-in hosts", "Certificate revocation list", rev.BuildDate, "Get new versions from GitHub Releases"} {
		if !strings.Contains(txt, want) {
			t.Errorf("about:version lacks %q:\n%s", want, txt)
		}
	}
	for _, gone := range []string{"Updates", "Check now", "Automatic checks", "not configured", "signed refresh"} {
		if strings.Contains(txt, gone) {
			t.Errorf("about:version still has %q:\n%s", gone, txt)
		}
	}
	if hasElement(tp, named("button", "op", "check")) || hasElement(tp, named("button", "op", "download")) {
		t.Error("about:version offers updater buttons")
	}
	// the link goes to the releases page, which a click may open
	href := ""
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.LocalName == "a" && n.GetAttr("id") == "releases" {
				href = n.GetAttr("href")
			}
			return href == ""
		})
	})
	if href != brand.ReleasesURL || !strings.HasPrefix(href, "https://github.com/ombrine/") {
		t.Fatalf("releases link %q, want %q", href, brand.ReleasesURL)
	}
	from, _ := url.Parse("about:version")
	to, _ := url.Parse(href)
	if err := navigationAllowed(from, to, true); err != nil {
		t.Fatalf("about:version -> releases page: %v", err)
	}
	if u := tp.url(); u != "about:version?op=check" && u != "about:version" {
		t.Fatalf("URL = %q", u)
	}

	tp.load("about:settings")
	if s := docText(tp); strings.Contains(s, "Check for updates") || strings.Contains(s, "Updates: not configured") || strings.Contains(s, "update server") {
		t.Fatal("about:settings still has an Updates section")
	}
	if hasElement(tp, section("updates")) {
		t.Fatal("about:settings has an updates form")
	}
}

// A build older than buildinfo.StaleAfter gets a quiet note, computed
// from its build date only.
func TestAboutVersionOldBuildNote(t *testing.T) {
	old := versionNow
	versionNow = func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }
	defer func() { versionNow = old }()
	tp := newTestPage(t, false, withProfile(profile.OpenInMemory()))
	tp.load("about:blank")
	const note = "This build is from 2026-05-01; a newer version may be available."
	for _, c := range []struct {
		date string
		want bool
	}{
		{"2026-05-01T08:00:00Z", true},
		{"2026-12-01T08:00:00Z", false},
		{"", false},
		{"garbage", false},
	} {
		html := tp.versionPageFor(buildinfo.Info{Version: "0.1.0", BuildDate: c.date, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH})
		if got := strings.Contains(html, note); got != c.want {
			t.Errorf("build date %q: note shown %v, want %v", c.date, got, c.want)
		}
		if strings.Contains(html, "<dialog") || strings.Contains(html, "<script") {
			t.Errorf("build date %q: the note must be plain text", c.date)
		}
	}
}

// TestAboutVersionCopy: the Copy button puts the build and feature rows
// on the clipboard through the browser (no page script) and says so; a
// page load with op=copy copies nothing.
func TestAboutVersionCopy(t *testing.T) {
	pageClipboard.Lock()
	pageClipboard.text = "before"
	pageClipboard.Unlock()
	tp := newTestPage(t, false, withProfile(profile.OpenInMemory()))
	tp.load("about:version?op=copy")
	pageClipboard.Lock()
	clip := pageClipboard.text
	pageClipboard.Unlock()
	if clip != "before" {
		t.Fatalf("a page load copied: %q", clip)
	}
	ipAct(tp, formWith("op", "copy"), nil, "")
	tp.waitFor("copied", func(d *Doc) bool { return strings.Contains(toastTextIn(d), "Copied") })
	pageClipboard.Lock()
	clip = pageClipboard.text
	pageClipboard.Unlock()
	for _, want := range []string{"Version: ", "Go: " + runtime.Version(), "User agent: ", "JavaScript: ", "Certificate revocation list: "} {
		if !strings.Contains(clip, want) {
			t.Errorf("clipboard lacks %q:\n%s", want, clip)
		}
	}
	if strings.Contains(clip, "<") {
		t.Errorf("clipboard holds markup:\n%s", clip)
	}
}
