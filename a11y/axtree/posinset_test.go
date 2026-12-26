package axtree

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/style"
)

func TestPosInSetSemantics(t *testing.T) {
	tr, _, _ := build(t, `<!DOCTYPE html><body>
<ul>
  <li id=l1>one</li>
  <li id=l2 aria-hidden="true">hidden</li>
  <li id=l3>two</li>
  <li id=l4 aria-posinset="9" aria-setsize="12">explicit</li>
</ul>
<div role="tablist">
  <button id=t1 role="tab">A</button>
  <span>sep</span>
  <button id=t2 role="tab">B</button>
</div>
<select size="3">
  <optgroup label="g">
    <option id=o1>O1</option>
    <option id=o2>O2</option>
  </optgroup>
  <option id=o3>O3</option>
</select>
<form>
  <input id=r1 type="radio" name="grp" value="1">
  <input id=r2 type="radio" name="grp" value="2">
  <input id=r3 type="radio" name="grp" value="3">
</form>
</body>`)

	got := map[string][2]int32{}
	tr.Walk(func(n *a11y.Node, dn *dom.Node, _ int) bool {
		if dn != nil && dn.ID() != "" {
			got[dn.ID()] = [2]int32{n.PosInSet, n.SetSize}
		}
		return true
	})

	want := map[string][2]int32{
		"l1": {1, 3},
		"l3": {2, 3},
		"l4": {9, 12},
		"t1": {1, 2},
		"t2": {2, 2},
		"o1": {1, 3},
		"o2": {2, 3},
		"o3": {3, 3},
		"r1": {1, 3},
		"r2": {2, 3},
		"r3": {3, 3},
	}
	for id, w := range want {
		if g := got[id]; g != w {
			t.Errorf("%s: (PosInSet, SetSize) = %v, want %v", id, g, w)
		}
	}
}

// TestPosInSetLinear: building an accessibility tree for a 15,000-item
// list must scale linearly, not quadratically in the sibling count.
func TestPosInSetLinear(t *testing.T) {
	const n = 15000
	var b strings.Builder
	b.Grow(n * 18)
	b.WriteString("<!DOCTYPE html><body><ul>")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "<li id=i%d>%d</li>", i, i)
	}
	b.WriteString("</ul></body>")

	doc, err := html.Parse(strings.NewReader(b.String()), html.ParseOptions{URL: "http://example.test/"})
	if err != nil {
		t.Fatal(err)
	}
	res := style.NewResolver(doc)
	res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
	d := &Doc{Doc: doc, Res: res}
	tr := New(Options{MaxNodes: 100000})

	start := time.Now()
	tr.Update(&Env{Top: d, Scale: 1, ViewW: 800, ViewH: 600, PageFocused: true})
	elapsed := time.Since(start)

	check := map[string][2]int32{
		"i1":     {1, n},
		"i7500":  {7500, n},
		"i15000": {n, n},
	}
	found := map[string][2]int32{}
	tr.Walk(func(nd *a11y.Node, dn *dom.Node, _ int) bool {
		if dn != nil {
			if _, ok := check[dn.ID()]; ok {
				found[dn.ID()] = [2]int32{nd.PosInSet, nd.SetSize}
			}
		}
		return true
	})
	for id, w := range check {
		if g := found[id]; g != w {
			t.Errorf("%s: (PosInSet, SetSize) = %v, want %v", id, g, w)
		}
	}
	if elapsed > 2*time.Second {
		t.Errorf("axtree build for %d list items took %v (quadratic posInSet)", n, elapsed)
	}
}
