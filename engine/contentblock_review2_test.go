package engine

import (
	"net/url"
	"testing"

	"browser/contentblock"
	htmlp "browser/html"
)

// about:blocked fixes: only for the ad engine's rules, scoped to the
// requesting frame.
func TestContentBlockLogFixScope(t *testing.T) {
	e := contentblock.LogEntry{URL: "https://ads.test/a.js", Rule: "||ads.test^", Frame: "frame.example"}
	if a, d := cbLogFixes(e, "top.example"); a != "@@||ads.test/a.js$domain=frame.example" || d != "||ads.test^$badfilter" {
		t.Errorf("frame entry: %q %q", a, d)
	}
	e.Frame = ""
	if a, _ := cbLogFixes(e, "www.top.example"); a != "@@||ads.test/a.js$domain=top.example" {
		t.Errorf("top entry: %q", a)
	}
	for _, rule := range []string{"(deceptive site)", "(malware site)", "JavaScript: first-party scripts only", ""} {
		e.Rule = rule
		if a, d := cbLogFixes(e, "top.example"); a != "" || d != "" {
			t.Errorf("%q offers fixes: %q %q", rule, a, d)
		}
	}
}

func TestContentBlockPickerHostEdges(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.com/":          "www.com",
		"https://www.news.example/": "news.example",
		"http://[::1]:8080/":        "",
		"http://10.0.0.1/":          "10.0.0.1",
	} {
		u, _ := url.Parse(raw)
		if got := pickHost(&docState{url: u}); got != want {
			t.Errorf("pickHost(%s) = %q, want %q", raw, got, want)
		}
	}
	doc := htmlp.ParseString(`<!doctype html><body><div class="ad-box">x</div></body>`, htmlp.ParseOptions{})
	var div = doc.Body().FirstElementChild()
	if f := pickFilters("", div); len(f) != 0 {
		t.Errorf("no host: %q (would hide on every site)", f)
	}
	if f := pickFilters("news.example", div); len(f) == 0 {
		t.Error("no filters")
	}
}
