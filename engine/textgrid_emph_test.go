package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/layout"
	"browser/textgrid"
)

// Text mode turns text-emphasis off: no marks and no extra line spacing
// (the marks would move lines off the cell grid).
func TestTextGridNoEmphasis(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><style>body{margin:0}p{margin:0;text-emphasis:filled circle red}</style>
<p>first<br>second<br>third</p><p style="text-emphasis-position:under">fourth<br>fifth</p>`))
	}))
	defer srv.Close()
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	defer func() { layout.ScrollbarSize = old }()
	tp := newTestPage(t, false, func(c *Config) {
		c.Width = int(40 * textgrid.CellW)
		c.Height = 400
		c.Fonts = TextFonts()
		c.TextMode = true
	})
	tp.load(srv.URL)
	var g *textgrid.Grid
	tp.do(func(d *Doc) { g = d.TextGrid() })
	out := g.Dump(textgrid.DumpOptions{})
	if !strings.HasPrefix(out, "first\nsecond\nthird\nfourth\nfifth\n") || strings.ContainsAny(out, "\u25CF\u2022") {
		t.Fatalf("emphasized text not on consecutive rows:\n%s", out)
	}
}
