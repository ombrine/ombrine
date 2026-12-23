package agent

import (
	"flag"
	"regexp"
	"strings"
	"testing"
)

// go test ./agent/ -run Live -mcp.live -v drives real sites (network
// access needed) and logs the transcript.
var live = flag.Bool("mcp.live", false, "run the live-site MCP tests (network access needed)")

func liveHarness(t *testing.T) *harness {
	if !*live {
		t.Skip("live test: pass -mcp.live")
	}
	return newHarness(t, DefaultIsolatedScopes(), ControllerConfig{})
}

func TestLiveWikipediaSearch(t *testing.T) {
	h := liveHarness(t)
	// at 800 px Wikipedia replaces its search box by a link
	h.call("browser_emulate", map[string]any{"width": 1280, "height": 800}, false)
	h.call("browser_navigate", map[string]any{"url": "https://en.wikipedia.org/wiki/Main_Page"}, false)
	snap, _ := h.call("browser_snapshot", map[string]any{"viewport_only": true}, false)
	box := ref(t, snap, "searchbox", "Search")
	out, _ := h.call("browser_type", map[string]any{"ref": box, "text": "Hypertext", "submit": true}, false)
	if !strings.Contains(out, "navigated") {
		t.Fatalf("search did not navigate: %s", out)
	}
	q, _ := h.call("browser_query", map[string]any{"selector": "h1", "max": 1}, false)
	if !strings.Contains(q, "Hypertext") {
		t.Fatalf("heading: %s", q)
	}
}

func TestLiveHackerNews(t *testing.T) {
	h := liveHarness(t)
	h.call("browser_navigate", map[string]any{"url": "https://news.ycombinator.com/"}, false)
	q, _ := h.call("browser_query", map[string]any{"selector": "span.titleline > a", "max": 5}, false)
	if strings.Count(q, "<a ") < 5 {
		t.Fatalf("stories: %s", q)
	}
	q, _ = h.call("browser_query", map[string]any{"selector": "a.morelink", "max": 1}, false)
	m := regexp.MustCompile(`(e\d+) <a`).FindStringSubmatch(q)
	if m == nil {
		t.Fatalf("more link: %s", q)
	}
	out, _ := h.call("browser_click", map[string]any{"ref": m[1]}, false)
	if !strings.Contains(out, "p=2") {
		t.Fatalf("more: %s", out)
	}
}

func TestLiveForm(t *testing.T) {
	h := liveHarness(t)
	h.call("browser_navigate", map[string]any{"url": "https://httpbin.org/forms/post"}, false)
	snap, _ := h.call("browser_snapshot", nil, false)
	h.call("browser_fill_form", map[string]any{"fields": []map[string]any{
		{"ref": ref(t, snap, "textbox", "Customer name"), "value": "Ada Lovelace"},
		{"ref": ref(t, snap, "radio", "Medium"), "value": "true"},
		{"ref": ref(t, snap, "checkbox", "Bacon"), "value": "true"},
	}}, false)
	h.call("browser_click", map[string]any{"ref": ref(t, snap, "button", "Submit order")}, false)
	txt, _ := h.call("browser_text", nil, false)
	if !strings.Contains(txt, `"custname": "Ada Lovelace"`) || !strings.Contains(txt, `"size": "medium"`) {
		t.Fatalf("submitted form: %s", txt)
	}
}
