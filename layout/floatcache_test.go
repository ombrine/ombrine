package layout

import (
	"fmt"
	"strings"
	"testing"

	"browser/dom"
	"browser/resource"
)

// Layout reuse next to floats and in stretched items (dogfood: every
// click on a long Wikipedia article relaid the whole document). A box
// that does not establish a BFC used to be cached only when its BFC had
// no float at all, so a floated sidebar (or one floated thumbnail) made
// the whole article below it uncacheable; and the body of a stretched
// grid item was laid out twice per relayout (measured with an indefinite
// containing block height, then at the stretched height).

func floatSidebarPage(n int, grid bool) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>body{margin:0;font:14px sans-serif}
nav{float:left;width:200px}.active{font-weight:bold}main{min-width:0}
.thumb{float:right;width:120px;height:90px;margin:0 0 8px 8px;background:#ccc}`)
	if grid {
		sb.WriteString(`.page{display:grid;grid-template-columns:200px 1fr}nav{float:none}`)
	}
	sb.WriteString(`</style><div class="page"><nav><ul>`)
	for i := 0; i < 20; i++ {
		fmt.Fprintf(&sb, `<li id="t%d"><a href="#s%d">Section %d</a></li>`, i, i, i)
	}
	sb.WriteString(`</ul></nav><main>`)
	for i := 0; i < n; i++ {
		if i%40 == 5 {
			fmt.Fprintf(&sb, `<div class="thumb" id="f%d"></div>`, i)
		}
		fmt.Fprintf(&sb, `<p id="p%d">Paragraph %d lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor incididunt ut labore et dolore magna aliqua <sup><a href="#n%d">[%d]</a></sup></p>`, i, i, i, i)
	}
	sb.WriteString(`</main></div>`)
	return sb.String()
}

func TestFloatAndStretchLayoutReuse(t *testing.T) {
	vp := Viewport{W: 1000, H: 800, DPR: 1}
	for _, grid := range []bool{false, true} {
		t.Run(fmt.Sprintf("grid=%v", grid), func(t *testing.T) {
			const n = 300
			doc, r := incrDoc(floatSidebarPage(n, grid))
			tr := Layout(doc, r, resource.Null{}, vp)
			doc.AddObserver(func(rec dom.MutationRecord) { tr.NoteMutation(rec) })
			for step := 0; step < 4; step++ {
				// what a TOC click does: a class on one sidebar item, the
				// target paragraph's style
				doc.GetElementByID(fmt.Sprintf("t%d", step)).SetAttribute("class", "active")
				doc.GetElementByID(fmt.Sprintf("p%d", 100+step)).SetAttribute("style", "background:#eef;padding-top:1px")
				tr = Relayout(tr, doc, r, resource.Null{}, vp)
				if tr.err != nil {
					t.Fatal(tr.err)
				}
				_, _, hits := tr.ReuseStats()
				t.Logf("step %d: %d hits, %d box layouts", step, hits, tr.lc.work)
				// the paragraphs below the sidebar and beside no
				// thumbnail are reused (not those around the changed
				// one's thumbnails, nor the ones next to the sidebar)
				if hits < n*3/4 || tr.lc.work > n/4 {
					t.Errorf("step %d: %d layout cache hits and %d box layouts for %d paragraphs", step, hits, tr.lc.work, n)
				}
				fresh := layoutWith(doc, r, resource.Null{}, vp, nil, tr.guess(), true)
				if d := treeDiff(tr, fresh); d != "" {
					t.Fatalf("step %d: incremental layout differs from a fresh one: %s", step, d)
				}
			}
		})
	}
}
