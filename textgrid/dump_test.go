package textgrid_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/layout"
	"browser/textgrid"
)

// TestDumpBorderedButtonMarkers verifies that [n] link number markers
// inside bordered link buttons fit within the button's borders without
// overflowing or misaligning the right border, while leaving unbordered
// links unchanged.
func TestDumpBorderedButtonMarkers(t *testing.T) {
	old := layout.ScrollbarSize
	layout.ScrollbarSize = 0
	t.Cleanup(func() { layout.ScrollbarSize = old })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><style>
body { margin: 0 }
.btn { display: inline-block; border: 1px solid #333; border-radius: 6px; padding: 8px 12px; text-decoration: none }
.tight { display: inline-block; border: 1px solid #333; padding: 0; text-decoration: none }
.row { display: flex; gap: 16px }
.wrap { display: inline-block; border: 1px solid #333; padding: 8px 12px }
</style><body>
<p>See <a href="/a">alpha</a> and <a href="/b">beta</a>.</p>
<div class="row">
  <a class="btn" href="/download">Download</a>
  <a class="btn" href="/docs">Documentation</a>
</div>
<p><a class="tight" href="/go">Go</a></p>
<div class="wrap"><a href="/wrap">Wrapped</a></div>
<p><a href="/7">7</a> <a href="/8">8</a> <a href="/9">9</a></p>
<p><a class="btn" href="/ten">Double digit</a></p>
</body>`)
	}))
	defer srv.Close()

	g := render(t, srv.URL+"/", 80)
	dump := g.Dump(textgrid.DumpOptions{})
	lines := strings.Split(dump, "\n")

	// Unbordered links must remain completely unchanged.
	if !strings.Contains(dump, "See alpha[1] and beta[2].") {
		t.Errorf("unbordered links changed:\n%s", dump)
	}

	// Helper: for any line containing target text (with its [n] marker),
	// walk up to the top border row (┌/╭) and down to the bottom border
	// row (└/╰) and verify every row in the span has identical width and
	// vertically aligned left/right corners and sides.
	checkBox := func(label string) {
		t.Helper()
		idx := -1
		for i, l := range lines {
			if strings.Contains(l, label) {
				idx = i
				break
			}
		}
		if idx <= 0 || idx+1 >= len(lines) {
			t.Fatalf("did not find bordered line containing %q in:\n%s", label, dump)
		}
		topIdx := idx - 1
		for topIdx > 0 && !strings.ContainsAny(lines[topIdx], "┌╭") {
			topIdx--
		}
		botIdx := idx + 1
		for botIdx+1 < len(lines) && !strings.ContainsAny(lines[botIdx], "└╰") {
			botIdx++
		}
		top := []rune(lines[topIdx])
		bot := []rune(lines[botIdx])
		for r := topIdx; r <= botIdx; r++ {
			cur := []rune(lines[r])
			if len(cur) != len(top) {
				t.Errorf("box around %q row %d misaligned:\n%s",
					label, r-topIdx, strings.Join(lines[topIdx:botIdx+1], "\n"))
				return
			}
		}
		for c, ch := range top {
			if ch == '┐' || ch == '╮' {
				if bot[c] != '┘' && bot[c] != '╯' {
					t.Errorf("bottom-right corner at col %d misaligned for %q:\n%s",
						c, label, strings.Join(lines[topIdx:botIdx+1], "\n"))
				}
				for r := topIdx + 1; r < botIdx; r++ {
					if []rune(lines[r])[c] != '│' {
						t.Errorf("right border at col %d row %d misaligned for %q:\n%s",
							c, r-topIdx, label, strings.Join(lines[topIdx:botIdx+1], "\n"))
					}
				}
			}
			if ch == '┌' || ch == '╭' {
				if bot[c] != '└' && bot[c] != '╰' {
					t.Errorf("bottom-left corner at col %d misaligned for %q:\n%s",
						c, label, strings.Join(lines[topIdx:botIdx+1], "\n"))
				}
				for r := topIdx + 1; r < botIdx; r++ {
					if []rune(lines[r])[c] != '│' {
						t.Errorf("left border at col %d row %d misaligned for %q:\n%s",
							c, r-topIdx, label, strings.Join(lines[topIdx:botIdx+1], "\n"))
					}
				}
			}
		}
	}

	checkBox("Download[3]")
	checkBox("Documentation[4]")
	checkBox("Go[5]")
	checkBox("Wrapped[6]")
	checkBox("Double digit[10]")
}
