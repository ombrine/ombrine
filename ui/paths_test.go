package ui

import (
	"context"
	"runtime"
	"testing"
	"time"
)

// Windows path rules, testable on every OS: the classification is
// checked with goos "windows" and a recording converter; the actual
// URLs are checked on Windows (netload has the GOOS-specific conversion
// tests).
func TestLocalPathInputWindowsRules(t *testing.T) {
	win := map[string]bool{
		`C:\x\a b.html`:      true,
		`c:/x/y.html`:        true,
		`\\srv\share\a.html`: true,
		`.\a.html`:           true,
		`..\a.html`:          true,
		`/tmp/x.html`:        true,
		`./x`:                true,
		`C:`:                 false,
		`c:x`:                false,
		`localhost:8080`:     false,
		`example.com`:        false,
		`\\`:                 false,
	}
	for in, want := range win {
		if got := isLocalPathInput(in, "windows"); got != want {
			t.Errorf("isLocalPathInput(%q, windows) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{`C:\x\a b.html`, `\\srv\share\a.html`, `.\a.html`} {
		if isLocalPathInput(in, "linux") {
			t.Errorf("isLocalPathInput(%q, linux) = true", in)
		}
	}
	old := filePathToURL
	defer func() { filePathToURL = old }()
	var got []string
	filePathToURL = func(p string) string { got = append(got, p); return "file:///converted" }
	// a Windows path with a space is a path, not a search
	c := classifyInput(`C:\Program Files\a b.html`, "windows")
	if c.Kind != InputURL || c.URL != "file:///converted" || len(got) != 1 || got[0] != `C:\Program Files\a b.html` {
		t.Errorf("drive path: %+v, converter got %q", c, got)
	}
	got = nil
	c = classifyInput(`\\srv\share\a.html`, "windows")
	if c.Kind != InputURL || len(got) != 1 || got[0] != `\\srv\share\a.html` {
		t.Errorf("UNC path: %+v, converter got %q", c, got)
	}
	// on other systems the same input is a search
	got = nil
	if c := classifyInput(`C:\Program Files\a b.html`, "linux"); c.Kind != InputSearch || len(got) != 0 {
		t.Errorf("linux: %+v", c)
	}
}

func TestResolveInputPaths(t *testing.T) {
	ctx := context.Background()
	if got := ResolveInput(ctx, "/tmp/a b#c.html", "", nil, time.Second); runtime.GOOS != "windows" && got != "file:///tmp/a%20b%23c.html" {
		t.Errorf("unix path: %q", got)
	}
	if runtime.GOOS != "windows" {
		return
	}
	for in, want := range map[string]string{
		`C:\x\a b.html`:      "file:///C:/x/a%20b.html",
		`\\srv\share\a.html`: "file://srv/share/a.html",
	} {
		if got := ResolveInput(ctx, in, "", nil, time.Second); got != want {
			t.Errorf("ResolveInput(%q) = %q, want %q", in, got, want)
		}
	}
}
