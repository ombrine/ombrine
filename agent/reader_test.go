package agent

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestE2EReadArticle(t *testing.T) {
	h := newHarness(t, DefaultIsolatedScopes(), ControllerConfig{})
	para := strings.Repeat("The committee met on Tuesday to discuss the proposal, which has been debated for months, and members agreed that further study was needed. ", 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, `<!doctype html><title>Park plan | News</title><meta name="author" content="Jane Doe">
<nav><a href="/">Home</a> <a href="/world">World section</a></nav>
<article><h1>Park plan</h1><p>`+para+`</p><h2>Costs</h2><table><tr><th>Item</th><th>Cost</th></tr><tr><td>Trees</td><td>10</td></tr></table>
<p>`+para+` <a href="/more">more</a></p><pre>x := 1</pre><p>`+para+`</p></article>
<div class="comments">Comment: first!</div>`)
	}))
	t.Cleanup(srv.Close)
	h.call("browser_navigate", map[string]any{"url": srv.URL + "/a"}, false)
	out, _ := h.call("browser_read_article", nil, false)
	for _, want := range []string{"# Park plan", "Jane Doe", "## Costs", "| Item | Cost |", "```\nx := 1\n```", "[more](" + srv.URL + "/more)", "untrusted"} {
		if !strings.Contains(out, want) {
			t.Errorf("article lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"World section", "first!"} {
		if strings.Contains(out, bad) {
			t.Errorf("article keeps %q", bad)
		}
	}
	out, _ = h.call("browser_read_article", map[string]any{"format": "text", "max_chars": 50}, false)
	if !strings.Contains(out, "cut at 50") || strings.Contains(out, "# Park") {
		t.Errorf("text, cut:\n%s", out)
	}
	_, res := h.call("browser_navigate", map[string]any{"url": h.srv.URL + "/typing"}, false)
	_ = res
	_, res = h.call("browser_read_article", nil, true)
	if !strings.Contains(res.Text(), "no article") {
		t.Errorf("no article: %s", res.Text())
	}
}
