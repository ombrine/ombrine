package fuzzpipeline

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"browser/gfx"
	"browser/gfx/text"
	"browser/html"
	"browser/internal/fuzzcheck"
	"browser/internal/geom"
	"browser/layout"
	"browser/resource"
	"browser/style"
)

const maxDoc = 64 << 10

var handSeeds = []string{
	`<!doctype html><style>div{display:flex;flex-wrap:wrap}p{flex:1 1 30%}</style><div><p>a<p>b<p>c</div>`,
	`<table border=1><caption>c</caption><tr><td rowspan=3 colspan=2>x<td>y<tr><td>z</table>`,
	`<div style="columns:3;column-gap:1em">lorem ipsum dolor sit amet consectetur</div>`,
	`<div style="display:grid;grid-template-columns:repeat(auto-fill,minmax(10px,1fr));grid-auto-rows:minmax(5px,auto)"><b>1</b><i>2</i></div>`,
	`<p style="float:left;width:50%">f</p><p style="clear:both;position:relative;top:5px">g</p><span style="position:absolute;inset:0">abs</span>`,
	`<svg width=100 height=100 viewBox="0 0 10 10"><path d="M0 0L10 10Z" stroke=red /><text x=1 y=5>t</text></svg>`,
	`<div style="writing-mode:vertical-rl;transform:rotate(45deg) scale(2);filter:blur(2px);opacity:.5">v</div>`,
	`<ol><li style="list-style:upper-roman inside">x</li></ol><details open><summary>s</summary>d</details>`,
	`<style>@counter-style x{system:cyclic;symbols:a b}li::marker{content:counter(list-item)}p::first-letter{font-size:3em}</style><ul><li>a</ul><p>first`,
	`<div style="overflow:scroll;height:50px;resize:both"><div style="height:500px;background:linear-gradient(red,blue)">s</div></div>`,
	`<input type=range><select><option>a</select><textarea>t</textarea><button>b</button><progress value=.5></progress><meter value=.3></meter>`,
}

func addSeeds(f *testing.F) {
	for _, s := range handSeeds {
		f.Add(s)
	}
	var files []string
	for _, pat := range []string{"../../testdata/oracle/*/*.html", "../../layout/testdata/*.html"} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil || len(b) > maxDoc {
			continue
		}
		f.Add(string(b))
	}
}

var res = func() resource.Null {
	db := text.NewFontDB()
	db.SetSystemFontDirs(nil) // embedded fonts only: deterministic across hosts
	return resource.Null{DB: db}
}()

// treeErr returns the panic message layout recovered from (Tree.err is
// unexported; layout never re-panics, which would hide bugs from the fuzzer).
func treeErr(tr *layout.Tree) string {
	if tr == nil {
		return ""
	}
	v := reflect.ValueOf(tr).Elem().FieldByName("err")
	if !v.IsValid() || v.IsNil() {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func render(t *testing.T, src string, w, h, dpr float64) {
	doc := html.ParseString(src, html.ParseOptions{URL: "https://example.test/dir/page.html"})
	r := style.NewResolver(doc)
	tr := layout.Layout(doc, r, res, layout.Viewport{W: w, H: h, DPR: dpr})
	if e := treeErr(tr); e != "" {
		t.Fatalf("layout recovered a panic: %s", e)
	}
	img := image.NewRGBA(image.Rect(0, 0, int(w*dpr), int(h*dpr)))
	c := gfx.NewCanvas(img)
	c.SetTransform(geom.Matrix{A: dpr, D: dpr})
	tr.Paint(c, geom.RectXYWH(0, 0, w, h))
	if e := treeErr(tr); e != "" {
		t.Fatalf("paint recovered a panic: %s", e)
	}
	dw, dh := tr.DocumentSize()
	tr.HitTest(w/2, h/2)
	tr.HitTest(dw-1, dh-1)
	tr.CursorAt(10, 10)
	if body := doc.Body(); body != nil {
		tr.ClientRects(body)
		if fc := body.FirstChild; fc != nil {
			tr.BorderBox(fc)
		}
	}
}

// FuzzPipeline parses, styles, lays out and paints a whole HTML+CSS
// document at a small viewport. Layout/paint panics that layout recovers
// internally are reported as failures; fuzzcheck flags slow (>1s) or
// allocation-heavy (>256 MiB) iterations and crashes on hangs.
func FuzzPipeline(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > maxDoc {
			return
		}
		fuzzcheck.Run(t, func() { render(t, src, 320, 240, 1) }, src)
	})
}

// FuzzPipelineViewport is FuzzPipeline with a fuzzed viewport (tiny, huge
// DPR, narrow) to reach different line-breaking and percentage paths.
func FuzzPipelineViewport(f *testing.F) {
	for _, s := range handSeeds {
		f.Add(s, uint16(320), uint16(240), uint8(1))
		f.Add(s, uint16(1), uint16(1), uint8(3))
	}
	f.Fuzz(func(t *testing.T, src string, w, h uint16, dpr uint8) {
		if len(src) > maxDoc {
			return
		}
		W := float64(w%1024) + 1
		H := float64(h%768) + 1
		D := float64(dpr%4) + 1
		if W*H*D*D > 1<<20 {
			H = float64(int(1<<20/(W*D*D)) + 1)
		}
		fuzzcheck.Run(t, func() { render(t, src, W, H, D) }, src, w, h, dpr)
	})
}

func TestSeedsRender(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	for _, s := range handSeeds {
		render(t, s, 320, 240, 1)
		if strings.Contains(s, "svg") {
			render(t, s, 50, 50, 2)
		}
	}
}
