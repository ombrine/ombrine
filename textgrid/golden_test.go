package textgrid_test

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/layout"
	"browser/textgrid"
)

var update = flag.Bool("update", false, "rewrite the golden .txt files")

// render loads url in a text-mode page cols cells wide and returns the
// grid.
func render(t *testing.T, url string, cols int) *textgrid.Grid {
	t.Helper()
	p := engine.NewPage(engine.Config{Width: cols * int(textgrid.CellW), Height: 30 * int(textgrid.CellH), DPR: 1,
		Fonts: engine.TextFonts(), TextMode: true, ScriptingEnabled: true})
	defer p.Close()
	p.Navigate(url)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	var g *textgrid.Grid
	if !p.Do(ctx, func(d *engine.Doc) { g = d.TextGrid() }) || g == nil {
		t.Fatal("no grid")
	}
	return g
}

// TestGolden renders testdata/*.html at 60 columns and compares the dump
// with testdata/*.txt (go test -update rewrites them).
func TestGolden(t *testing.T) {
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	defer func() { layout.ScrollbarSize = old }()
	srv := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	defer srv.Close()
	files, _ := filepath.Glob("testdata/*.html")
	if len(files) == 0 {
		t.Fatal("no golden pages")
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".html")
		t.Run(name, func(t *testing.T) {
			g := render(t, srv.URL+"/"+name+".html", 60)
			got := strings.ReplaceAll(g.Dump(textgrid.DumpOptions{}), srv.URL, "http://test")
			want := strings.TrimSuffix(f, ".html") + ".txt"
			if *update {
				if err := os.WriteFile(want, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			b, err := os.ReadFile(want)
			if err != nil {
				t.Fatalf("%v (run go test -update)", err)
			}
			if string(b) != got {
				t.Errorf("%s differs from %s:\n--- got ---\n%s\n--- want ---\n%s", name, want, got, b)
			}
			for r := 0; r < g.Rows; r++ {
				if w := len([]rune(g.RowText(r))); w > 60 {
					t.Errorf("row %d is %d cells wide", r, w)
				}
			}
		})
	}
}

// Control characters in a field value (set by script, or a character
// reference in the markup) never reach the grid's cells or Dump.
func TestControlValueNotInCells(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body><input type="text" value="foo&#x1b;[31mred&#x9b;x&#x7f;y">` +
			`<input placeholder="p&#x1b;]52;c;eA==&#7;q"></body>`))
	}))
	defer srv.Close()
	g := render(t, srv.URL+"/", 80)
	dump := g.Dump(textgrid.DumpOptions{NoNumbers: true})
	if strings.ContainsAny(dump, "\x1b\x07\x7f\u009b") {
		t.Errorf("control characters in the dump: %q", dump)
	}
	if !strings.Contains(dump, "foo") || !strings.Contains(dump, "red") {
		t.Errorf("field value lost: %q", dump)
	}
}
