package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

// TestHeadlessPrefersDark verifies that agent.NewHeadless passes
// HeadlessConfig.PrefersDark to its initial tab and newly opened tabs
// (used by -mcp when BROWSER_COLOR_SCHEME=dark or profile theme is dark).
func TestHeadlessPrefersDark(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><script>document.title=String(matchMedia('(prefers-color-scheme: dark)').matches)</script>`)
	}))
	defer srv.Close()

	for _, dark := range []bool{false, true} {
		h := NewHeadless(HeadlessConfig{
			Profile:     profile.OpenInMemory(),
			Width:       320,
			Height:      240,
			Scripting:   true,
			PrefersDark: dark,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)

		checkTab := func(p *engine.Page, label string) {
			t.Helper()
			if err := p.WaitIdle(ctx); err != nil {
				t.Fatalf("%s WaitIdle: %v", label, err)
			}
			var got bool
			if !p.Do(ctx, func(d *engine.Doc) { got = d.PrefersDark() }) {
				t.Fatalf("%s Do failed", label)
			}
			if got != dark {
				t.Errorf("%s PrefersDark() = %v, want %v", label, got, dark)
			}
		}

		tabs := h.Tabs()
		if len(tabs) != 1 {
			h.Close()
			cancel()
			t.Fatalf("expected 1 initial tab, got %d", len(tabs))
		}
		tabs[0].Page.Navigate(srv.URL + "/")
		checkTab(tabs[0].Page, "initial tab")

		tab2, err := h.NewTab(ctx, srv.URL+"/")
		if err != nil {
			h.Close()
			cancel()
			t.Fatalf("NewTab: %v", err)
		}
		checkTab(tab2.Page, "new tab")

		h.Close()
		cancel()
	}
}
