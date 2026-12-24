package textgrid_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"browser/layout"
	"browser/textgrid"
)

// ptRender renders an HTML document cols cells wide.
func ptRender(t *testing.T, html string, cols int) *textgrid.Grid {
	t.Helper()
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	defer func() { layout.ScrollbarSize = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(html))
	}))
	defer srv.Close()
	return render(t, srv.URL+"/", cols)
}

func ptText(g *textgrid.Grid) string {
	var b strings.Builder
	for r := 0; r < g.Rows; r++ {
		b.WriteString(g.RowText(r))
		b.WriteByte('\n')
	}
	return b.String()
}

// TestPtProbe renders $PT_PROBE (a file) and prints its rows and cells
// (a debugging aid; skipped unless set).
func TestPtProbe(t *testing.T) {
	f := os.Getenv("PT_PROBE")
	if f == "" {
		t.Skip("PT_PROBE not set")
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	g := ptRender(t, string(b), 60)
	fmt.Print(ptText(g))
	if os.Getenv("PT_CELLS") != "" {
		for r := 0; r < g.Rows; r++ {
			for c := 0; c < g.Cols; c++ {
				cell := g.At(c, r)
				if cell.Line != 0 || cell.BG.Valid() {
					fmt.Printf("(%d,%d) R=%q line=%x attr=%x bg=%08x lfg=%08x\n", c, r, cell.R, cell.Line, cell.Attr, uint32(cell.BG), uint32(cell.LineFG))
				}
			}
		}
	}
}

// isBox reports a box-drawing character.
func isBox(r rune) bool { return r >= 0x2500 && r <= 0x257f }

// rowsWith returns the rows of g whose text contains s.
func rowsWith(g *textgrid.Grid, s string) []int {
	var out []int
	for r := 0; r < g.Rows; r++ {
		if strings.Contains(g.RowText(r), s) {
			out = append(out, r)
		}
	}
	return out
}

// Borders of boxes in a shadow tree are drawn.
func TestPtShadowBorders(t *testing.T) {
	g := ptRender(t, `<!doctype html><div id=h></div><script>
var r = document.getElementById('h').attachShadow({mode: 'open'});
r.innerHTML = '<div style="border:1px solid #333;width:200px">In the shadow</div>';
</script>`, 40)
	rows := rowsWith(g, "In the shadow")
	if len(rows) != 1 {
		t.Fatalf("text rows %v:\n%s", rows, ptText(g))
	}
	r := rows[0]
	if !strings.ContainsRune(g.RowText(r-1), '─') || !strings.HasPrefix(strings.TrimSpace(g.RowText(r)), "│") {
		t.Errorf("no border around the shadow box:\n%s", ptText(g))
	}
}

// An opaque box painted over bordered boxes hides their lines; its own
// border stays; borders under opacity: 0 are not drawn.
func TestPtOverlayHidesBorders(t *testing.T) {
	g := ptRender(t, `<!doctype html><style>body{margin:0}
.c{border:1px solid #555;height:96px;margin:0 8px}
.m{position:absolute;top:32px;left:40px;width:160px;height:48px;background:#fff;border:1px solid #000}
.z{opacity:0;border:1px solid #000;position:absolute;top:160px;left:0;width:200px}</style>
<div class=c>Card</div><div class=m>Dialog</div><div class=z>Ghost</div>`, 40)
	text := ptText(g)
	rows := rowsWith(g, "Dialog")
	if len(rows) != 1 {
		t.Fatalf("dialog rows %v:\n%s", rows, text)
	}
	r := rows[0]
	line := []rune(g.RowText(r))
	// inside the dialog (columns 5..25) nothing but its text
	for c := 6; c < 25 && c < len(line); c++ {
		if isBox(line[c]) {
			t.Errorf("row %d col %d: line %q of the page shows through the dialog:\n%s", r, c, line[c], text)
		}
	}
	if !strings.ContainsRune(g.RowText(r-1), '┌') || !strings.ContainsRune(g.RowText(r+3), '└') {
		t.Errorf("the dialog lost its own border:\n%s", text)
	}
	if strings.Contains(text, "Ghost") || strings.Count(text, "┌") != 2 {
		t.Errorf("the opacity: 0 box shows:\n%s", text)
	}
}

// Private Use Area characters (icon fonts) never reach the cells.
func TestPtNoPrivateUse(t *testing.T) {
	g := ptRender(t, `<!doctype html><p>&#xE721; Search &#xF8FF;&#xF0001;&#x10FFFD; end</p>`, 40)
	for i, c := range g.Cells {
		if c.R >= 0xe000 && c.R <= 0xf8ff || c.R >= 0xf0000 {
			t.Errorf("cell %d holds %U", i, c.R)
		}
	}
	if len(rowsWith(g, "Search")) != 1 || len(rowsWith(g, "end")) != 1 {
		t.Errorf("text lost:\n%s", ptText(g))
	}
}

// Every character of vertical text lands in a cell.
func TestPtVerticalKeepsCharacters(t *testing.T) {
	for _, mode := range []string{"vertical-rl", "vertical-lr", "sideways-lr"} {
		g := ptRender(t, `<!doctype html><div style="writing-mode:`+mode+`;height:96px">縦書き2026年ABC実験。Hello 12345</div>`, 40)
		have := map[rune]int{}
		for _, c := range g.Cells {
			if c.R != 0 {
				have[c.R]++
			}
		}
		want := map[rune]int{}
		for _, r := range "縦書き2026年ABC実験。Hello12345" {
			want[r]++
		}
		for r, n := range want {
			if have[r] < n {
				t.Errorf("%s: %q: %d of %d drawn:\n%s", mode, r, have[r], n, ptText(g))
			}
		}
	}
}

// Small turned shapes (chevrons) are no bullets; list markers are.
func TestPtSmallShapes(t *testing.T) {
	g := ptRender(t, `<!doctype html><ul><li>disc<li style="list-style:square">square<li style="list-style:circle">circle</ul>
<p>Products <span style="display:inline-block;width:6px;height:6px;border-right:2px solid;border-bottom:2px solid;transform:rotate(45deg)"></span> Features</p>`, 40)
	text := ptText(g)
	for _, s := range []string{"• disc", "▪ square", "◦ circle"} {
		if !strings.Contains(text, s) {
			t.Errorf("no %q:\n%s", s, text)
		}
	}
	rows := rowsWith(g, "Products")
	if len(rows) != 1 || strings.ContainsAny(g.RowText(rows[0]), "•▪◦") || strings.IndexFunc(g.RowText(rows[0]), isBox) >= 0 {
		t.Errorf("stray marks for a chevron:\n%s", text)
	}
}

// Many bordered boxes under many overlays render in bounded time.
func TestPtManyBordersBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!doctype html><style>.c{border:1px solid #888;background:#eee}.o{position:absolute;background:#fff;border:1px solid #000;width:200px;height:64px}</style>")
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&b, "<div class=c><span style='border:1px solid red'>%d</span></div>", i)
	}
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&b, "<div class=o style='top:%dpx;left:%dpx'>o</div>", i*40, i%50)
	}
	start := time.Now()
	g := ptRender(t, b.String(), 80)
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("render took %v", d)
	}
	if g.Rows < 100 {
		t.Errorf("only %d rows", g.Rows)
	}
}
