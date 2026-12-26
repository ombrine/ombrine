package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/dom"
	"browser/layout"
	"browser/textgrid"
)

func TestTextGrid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><style>body{margin:0;font:30px serif}h1{margin:0}</style>
<h1>Hello world</h1>
<p>Some <a href="/next">next page</a> text.</p><p style="width:12em">and <b>bold</b> words wrap over several lines here</p>
<div style="position:absolute;top:160px;left:0"><img alt="logo" src="missing.png" width=50 height=20></div>`))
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
	t.Logf("\n%s", out)
	if g.Cols != 40 || g.RowText(0) != "Hello world" {
		t.Fatalf("cols %d, first row = %q", g.Cols, g.RowText(0))
	}
	if g.Cells[0].Attr&textgrid.Bold == 0 {
		t.Fatal("h1 not bold")
	}
	if !strings.Contains(out, "Some next page[1] text.") {
		t.Fatalf("link row missing:\n%s", out)
	}
	if !strings.Contains(out, "\nand bold words wrap over\nseveral lines here\n") {
		t.Fatalf("collapsible spaces mishandled:\n%s", out)
	}
	if !strings.Contains(out, "[logo]") {
		t.Fatalf("image alt missing:\n%s", out)
	}
	var links []textgrid.Elem
	for _, e := range g.Elems {
		if e.Kind == textgrid.ElemLink {
			links = append(links, e)
		}
	}
	if len(links) != 1 || links[0].URL != srv.URL+"/next" || links[0].Text != "next page" {
		t.Fatalf("links = %+v", links)
	}
	if !strings.Contains(out, "References\n\n   1. "+srv.URL+"/next\n") {
		t.Fatalf("reference list missing:\n%s", out)
	}
	for r := 0; r < g.Rows; r++ {
		if len([]rune(g.RowText(r))) > 40 {
			t.Fatalf("row wider than 40 cells: %q", g.RowText(r))
		}
	}
}

func TestTextSetValueNonTextInputs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<!doctype html><body>
<input id="d" type="date">
<input id="t" type="time">
<input id="dt" type="datetime-local">
<input id="m" type="month">
<input id="w" type="week">
<input id="c" type="color" value="#000000">
<input id="r" type="range" min="0" max="100" step="5" value="50">
<input id="ro" type="date" readonly value="2025-01-01">
<input id="dis" type="range" disabled value="10">
</body>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) {
		c.Width = int(60 * textgrid.CellW)
		c.Height = 400
		c.Fonts = TextFonts()
		c.TextMode = true
	})
	tp.load(srv.URL)
	var gotIn, gotCh string
	tp.do(func(d *Doc) {
		n, _ := d.Document().QuerySelector("#d")
		if n == nil {
			t.Fatal("missing #d")
		}
		n.AddEventListener("input", &dom.Listener{Callback: func(ev *dom.Event) { gotIn = n.Value() }})
		n.AddEventListener("change", &dom.Listener{Callback: func(ev *dom.Event) { gotCh = n.Value() }})
	})
	cases := []struct {
		id, in, want string
		ok           bool
	}{
		{"d", "2026-12-25", "2026-12-25", true},
		{"t", "14:30", "14:30", true},
		{"dt", "2026-12-25T14:30", "2026-12-25T14:30", true},
		{"m", "2026-12", "2026-12", true},
		{"w", "2026-W52", "2026-W52", true},
		{"c", "#12AB34", "#12ab34", true},
		{"r", "74", "75", true},
		{"ro", "2026-01-01", "2025-01-01", false},
		{"dis", "80", "10", false},
	}
	for _, tc := range cases {
		var ok bool
		var got string
		tp.do(func(d *Doc) {
			n, _ := d.Document().QuerySelector("#" + tc.id)
			if n == nil {
				t.Fatalf("missing #%s", tc.id)
			}
			ok = d.TextSetValue(n, tc.in)
			got = n.Value()
		})
		if ok != tc.ok {
			t.Errorf("#%s TextSetValue(%q) = %v, want %v", tc.id, tc.in, ok, tc.ok)
		}
		if got != tc.want {
			t.Errorf("#%s value = %q, want %q", tc.id, got, tc.want)
		}
	}
	if gotIn != "2026-12-25" || gotCh != "2026-12-25" {
		t.Errorf("date events: input=%q change=%q, want 2026-12-25", gotIn, gotCh)
	}
}
