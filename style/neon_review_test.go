package style

import (
	"strings"
	"testing"
	"time"

	"browser/css"
	"browser/dom"
	"browser/html"
)

// Regression tests for the independent (Neon) review findings M1-M5 and
// the style-side part of H3. Invalidation tests compare the incrementally
// maintained resolver against a fresh one on the same mutated document
// (compareStyles).

// M1: :last-child / :only-child when a whitespace text node trails the
// changed element.
func TestNeonM1LastChildTrailingText(t *testing.T) {
	src := "<!DOCTYPE html><style>li:last-child{color:rgb(255,0,0)} li:only-child{font-weight:700}</style><ul id=u><li id=a>1</li><li id=b>2</li>\n<!--c-->\n</ul>"
	doc := html.ParseString(src, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	doc.GetElementByID("b").Remove()
	compareStyles(t, "remove #b", doc, r)

	styleAll(doc, r)
	u := doc.GetElementByID("u")
	li := doc.CreateElement("li")
	li.SetAttribute("id", "c")
	u.InsertBefore(li, u.LastChild) // before the trailing text
	compareStyles(t, "insert #c before trailing text", doc, r)
}

// M2: :last-of-type / :only-of-type on insertions and removals in the
// middle of the sibling list.
func TestNeonM2LastOfTypeMiddle(t *testing.T) {
	src := `<!DOCTYPE html><style>span:last-of-type{color:rgb(255,0,0)} span:only-of-type{font-weight:700}</style><div id=d><span id=a>1</span><p id=b>2</p></div>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	d, b := doc.GetElementByID("d"), doc.GetElementByID("b")
	sp := doc.CreateElement("span")
	sp.SetAttribute("id", "n")
	d.InsertBefore(sp, b)
	compareStyles(t, "insert span before p", doc, r)

	styleAll(doc, r)
	sp.Remove()
	compareStyles(t, "remove middle span", doc, r)
}

// M3: :empty flipping must restyle following siblings (+, ~) and, with
// :nth-child(... of S), everything.
func TestNeonM3EmptySibling(t *testing.T) {
	const css = `#box:empty + #lbl{color:rgb(255,0,0)} #box:empty ~ #far{font-weight:700} li:nth-child(1 of :empty){font-style:normal}`
	doc := html.ParseString(`<!DOCTYPE html><style>`+css+`</style><div id=box></div><span id=lbl>hi</span><b id=far>x</b>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	box := doc.GetElementByID("box")
	i := doc.CreateElement("i")
	box.AppendChild(i)
	compareStyles(t, "childList fill", doc, r)
	styleAll(doc, r)
	i.Remove()
	compareStyles(t, "childList empty", doc, r)

	doc2 := html.ParseString(`<!DOCTYPE html><style>`+css+`</style><div id=box></div><span id=lbl>hi</span><b id=far>x</b>`, html.ParseOptions{})
	txt := doc2.CreateTextNode("")
	doc2.GetElementByID("box").AppendChild(txt)
	r2 := newTracked(doc2)
	styleAll(doc2, r2)
	txt.SetData("nonempty")
	compareStyles(t, "charData fill", doc2, r2)
	styleAll(doc2, r2)
	txt.SetData("")
	compareStyles(t, "charData empty", doc2, r2)

	// :nth-child(1 of :empty) depends on the preceding siblings' :empty
	doc3 := html.ParseString(`<!DOCTYPE html><style>li:nth-child(1 of :empty){color:rgb(255,0,0)}</style><ul><li id=a></li><li id=b></li></ul>`, html.ParseOptions{})
	r3 := newTracked(doc3)
	styleAll(doc3, r3)
	doc3.GetElementByID("a").AppendChild(doc3.CreateTextNode("t"))
	compareStyles(t, "nth-child of :empty", doc3, r3)
}

// M4: :nth-child(An+B of S) without whitespace after "of".
func TestNeonM4NthChildOfNoSpace(t *testing.T) {
	for _, sel := range []string{"li:nth-child(2n of.x)", "li:nth-child(2n of#b)", "li:nth-child(2n of[class])", "li:nth-child(2n of/*c*/.x)", "li:nth-last-child(2n OF.x)"} {
		doc := html.ParseString(`<!DOCTYPE html><style>`+sel+`{color:rgb(255,0,0)}</style><ul><li id=a class=x>1</li><li id=b class=x>2</li><li id=c class=x>3</li></ul>`, html.ParseOptions{})
		r := newTracked(doc)
		styleAll(doc, r)
		doc.GetElementByID("a").RemoveAttribute("class")
		compareStyles(t, sel, doc, r)
	}
}

// M5: the media attribute of a <style> element is part of its cached sheet.
func TestNeonM5StyleMediaAttr(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style id=s media="print">p{color:rgb(255,0,0)}</style><p id=p>hi</p>`, html.ParseOptions{})
	r := newTracked(doc)
	styleAll(doc, r)
	s := doc.GetElementByID("s")
	s.SetAttribute("media", "all")
	compareStyles(t, "media=all", doc, r)
	styleAll(doc, r)
	s.RemoveAttribute("media")
	compareStyles(t, "media removed", doc, r)
	styleAll(doc, r)
	s.SetAttribute("media", "print")
	compareStyles(t, "media=print", doc, r)
	// untracked resolver with an explicit Invalidate
	doc2 := html.ParseString(`<!DOCTYPE html><style id=s media="print">p{color:rgb(255,0,0)}</style><p id=p>hi</p>`, html.ParseOptions{})
	r2 := NewResolver(doc2)
	styleAll(doc2, r2)
	doc2.GetElementByID("s").SetAttribute("media", "all")
	r2.Invalidate()
	if got := r2.Style(doc2.GetElementByID("p")).GetPropertyValue("color"); got != "rgb(255, 0, 0)" {
		t.Errorf("after media=all + Invalidate: color %q", got)
	}
}

// H3 (style part): the selector feature scan must visit a sheet shared by
// many @import rules (a DAG, or a cycle) once, not once per path.
func TestNeonH3ScanImportDAG(t *testing.T) {
	const depth = 40 // 2^40 paths without a visited set
	leaf := css.ParseStylesheet(`li:last-child{color:red}`, "", css.OriginAuthor)
	cur := leaf
	for i := 0; i < depth; i++ {
		s := css.ParseStylesheet(`@import "a.css"; @import "b.css"; p{color:blue}`, "", css.OriginAuthor)
		for _, rl := range s.Rules {
			if ir, ok := rl.(*css.ImportRule); ok {
				ir.Sheet = cur
			}
		}
		cur = s
	}
	// and a cycle: the leaf imports the top
	cyc := css.ParseStylesheet(`@import "top.css"; li:empty{color:green}`, "", css.OriginAuthor)
	cyc.Rules[0].(*css.ImportRule).Sheet = cyc

	var f selFeatures
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.scanSheet(cur)
		f.scanSheet(cyc)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("feature scan did not finish within 5s")
	}
	if !f.last || !f.empty {
		t.Errorf("features not found through imports: %+v", f)
	}
	if f.full {
		t.Errorf("shared imports made the scan give up (full=true)")
	}
}

// The feature scan of a huge flat sheet stays bounded and conservative.
func TestNeonH3ScanBudget(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString(".a{color:red}")
	}
	s := css.ParseStylesheet(sb.String(), "", css.OriginAuthor)
	var f selFeatures
	f.scanSheet(s)
	if f.full {
		t.Errorf("1000 rules exhausted the scan budget")
	}
	_ = dom.ElementNode
}
