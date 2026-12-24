package tui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/layout"
	"browser/textgrid"
)

// TestBorderedButtonLinkMarkers verifies that bordered link buttons in
// text mode keep their [n] link number markers aligned inside their
// borders (no overflow past the right border) without altering unbordered
// links or interactive TUI rendering.
func TestBorderedButtonLinkMarkers(t *testing.T) {
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	t.Cleanup(func() { layout.ScrollbarSize = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><style>
body { margin: 0 }
.btn { display: inline-block; border: 1px solid #333; padding: 8px 12px; text-decoration: none }
</style><body>
<p>Plain <a href="/plain">link</a>.</p>
<p><a class="btn" href="/start">Get Started</a></p>
</body>`)
	}))
	defer srv.Close()

	// Check non-interactive text-mode dump ([n] markers).
	p := engine.NewPage(engine.Config{
		Width: 80 * int(textgrid.CellW), Height: 30 * int(textgrid.CellH), DPR: 1,
		Fonts: engine.TextFonts(), TextMode: true, ScriptingEnabled: true,
	})
	defer p.Close()
	p.Navigate(srv.URL + "/")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	var g *textgrid.Grid
	if !p.Do(ctx, func(d *engine.Doc) { g = d.TextGrid() }) || g == nil {
		t.Fatal("no grid")
	}
	dump := g.Dump(textgrid.DumpOptions{})
	if !strings.Contains(dump, "Plain link[1].") {
		t.Errorf("unbordered link changed:\n%s", dump)
	}
	lines := strings.Split(dump, "\n")
	idx := -1
	for i, l := range lines {
		if strings.Contains(l, "Get Started[2]") {
			idx = i
			break
		}
	}
	if idx <= 0 || idx+1 >= len(lines) {
		t.Fatalf("missing bordered button line with Get Started[2]:\n%s", dump)
	}
	topIdx := idx - 1
	for topIdx > 0 && !strings.ContainsAny(lines[topIdx], "┌╭") {
		topIdx--
	}
	botIdx := idx + 1
	for botIdx+1 < len(lines) && !strings.ContainsAny(lines[botIdx], "└╰") {
		botIdx++
	}
	top, mid, bot := []rune(lines[topIdx]), []rune(lines[idx]), []rune(lines[botIdx])
	for r := topIdx; r <= botIdx; r++ {
		if len([]rune(lines[r])) != len(top) {
			t.Fatalf("bordered button overflowed right border:\n%s", strings.Join(lines[topIdx:botIdx+1], "\n"))
		}
	}
	last := len(mid) - 1
	if top[last] != '┐' || mid[last] != '│' || bot[last] != '┘' {
		t.Errorf("right border not aligned at col %d:\n%s", last, strings.Join(lines[topIdx:botIdx+1], "\n"))
	}

	// Interactive TUI still renders the bordered button compactly without
	// extra padding when no [n] markers are shown.
	r := startTUI(t, srv.URL+"/", 80, 20)
	scr := r.waitText("Get Started")
	if !strings.Contains(scr, "│  Get Started  │") && !strings.Contains(scr, "│ Get Started │") && !strings.Contains(scr, "│Get Started│") {
		t.Errorf("interactive TUI bordered button unexpected:\n%s", scr)
	}
}
