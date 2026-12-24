package axtree

import (
	"strings"
	"testing"
)

// Expected values below were measured in Chromium (Accessibility.getFullAXTree,
// cmd/oracle -a11y-dump).

// TestNameFromContentSkipsLandmarks: in a name-from-content traversal
// (link, button, heading, <label>), landmark and container descendants
// contribute only an author name or native label, not their contents
// (w3.org/WAI teaser links: <a><header><h2>..</h2></header><p>..</p></a>
// are named from the paragraph). aria-labelledby traversals take
// everything.
func TestNameFromContentSkipsLandmarks(t *testing.T) {
	cases := []struct{ src, want string }{
		{`<section aria-labelledby=ct><a href=#><header><h2 id=ct><span>Training Course:</span> <span style="display:block">Digital</span></h2></header><p>Para text.</p><div><span>About</span></div></a></section>`, `link "Para text. About"`},
		{`<a href=#><header>Header text</header><p>Para text.</p></a>`, `link "Para text."`},
		{`<a href=#><h2>Heading</h2><p>Para text.</p></a>`, `link "Heading Para text."`},
		{`<a href=#><nav>Nav text</nav><p>P1</p></a>`, `link "P1"`},
		{`<a href=#><main>Main text</main><p>P2</p></a>`, `link "P2"`},
		{`<a href=#><footer>Footer text</footer><p>P3</p></a>`, `link "Footer text P3"`},
		{`<a href=#><aside>Aside text</aside><p>P4</p></a>`, `link "P4"`},
		{`<a href=#><section><aside>Aside text</aside></section><p>P4b</p></a>`, `link "P4b"`},
		{`<a href=#><section aria-label=x>Region text</section><p>P5</p></a>`, `link "x P5"`},
		{`<a href=#><section>Plain section</section><p>P13</p></a>`, `link "Plain section P13"`},
		{`<a href=#><article>Art text</article><p>P12</p></a>`, `link "P12"`},
		{`<a href=#><div role=contentinfo>RCi</div><p>P15</p></a>`, `link "P15"`},
		{`<a href=#><div role=row>Trow</div> P</a>`, `link "P"`},
		{`<a href=#><div role=list><div role=listitem>Tli</div></div> P</a>`, `link "Tli P"`},
		{`<a href=#><div role=group aria-label=G>Tg</div> P</a>`, `link "G P"`},
		{`<a href=#><main title=MainTitle>Tmt</main> P</a>`, `link "MainTitle P"`},
		{`<a href=#><table><caption>Tcap</caption><tr><th>H</th></tr><tr><td>d</td></tr></table> P</a>`, `link "Tcap P"`},
		{`<a href=#><table><tr><td>Tlt</td></tr></table> P</a>`, `link "Tlt P"`},
		{`<a href=#><figure>Tfig2<figcaption>Tcap2</figcaption></figure> P</a>`, `link "P"`},
		{`<a href=#><fieldset><legend>Tleg</legend>Tfs</fieldset> P</a>`, `link "Tleg P"`},
		{`<a href=#><address>Taddr</address> P</a>`, `link "Taddr P"`},
		{`<a href=#><hgroup>Thg</hgroup> P</a>`, `link "P"`},
		{`<a href=#><div><nav>deepnav</nav></div> P</a>`, `link "P"`},
		{`<a href=#>One<img alt="pic" src="data:,">Two</a>`, `link "One pic Two"`},
		{`<button><header>Hdr10</header> P10</button>`, `button "P10"`},
		{`<h3><nav>H3Nav</nav> h3</h3>`, `heading "h3"`},
		{`<label for=in2><nav>LabNav</nav> lab2</label><input id=in2>`, `textbox "lab2"`},
		{`<div role=link tabindex=0 aria-labelledby=lb3>x</div><div id=lb3><div><nav>LbNav</nav> lbtext</div></div>`, `link "LbNav lbtext"`},
	}
	for _, c := range cases {
		tr, _, _ := build(t, `<!DOCTYPE html><html><body>`+c.src+`</body></html>`)
		got := dump(tr)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s:\nwant %s in\n%s", c.src, c.want, got)
		}
	}
}

// TestNameFromContentPseudoElements: ::before/::after text takes the
// pseudo-element's text-transform, and is separated by a space when the
// pseudo-element is not an inline box (w3.org/WAI "Hide Section –" with
// an inline-block ::after; nasa.gov "NASA+ LIVE" with an uppercased
// inline-block ::after on a child span).
func TestNameFromContentPseudoElements(t *testing.T) {
	css := `<style>
.sh:after{display:inline-block;content:"–";margin-left:.5em}
.shi:after{display:inline;content:"–"}
.shb:after{display:block;content:"–"}
.live span:after{content:'Live';display:inline-block;text-transform:uppercase;margin-inline-start:.5em}
.live2 span:after{content:'Live';text-transform:uppercase}
.bef:before{content:"x";display:inline-block}
.y::after{content:" tail";text-transform:uppercase}
.z::before{content:"pre";display:block}
.w::after{content:"Fl";float:right}
.v::after{content:"Ab";position:absolute}
</style>`
	cases := []struct{ src, want string }{
		{`<button class=sh>Hide Section</button>`, `button "Hide Section –"`},
		{`<button class=shi>Hide Section</button>`, `button "Hide Section–"`},
		{`<button class=shb>Hide Section</button>`, `button "Hide Section –"`},
		{`<a class=live href=#><span>NASA+</span></a>`, `link "NASA+ LIVE"`},
		{`<a class=live2 href=#><span>NASA+</span></a>`, `link "NASA+LIVE"`},
		{`<a class=bef href=#>Hello</a>`, `link "x Hello"`},
		{`<a href=# class=y>Y</a>`, `link "Y TAIL"`},
		{`<a href=# class=z>Z</a>`, `link "pre Z"`},
		{`<a href=# class=w>W</a>`, `link "W Fl"`},
		{`<a href=# class=v>V</a>`, `link "V Ab"`},
	}
	for _, c := range cases {
		tr, _, _ := build(t, `<!DOCTYPE html><html><head>`+css+`</head><body>`+c.src+`</body></html>`)
		got := dump(tr)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s:\nwant %s in\n%s", c.src, c.want, got)
		}
	}
}

// TestCSSTableRoles: display:table is a LayoutTable, but a table-row is a
// LayoutTableRow only inside a table and a table-cell a LayoutTableCell
// only inside a row (nearest included ancestors); otherwise they stay
// generic (gov.uk: lone display:table-cell spans and divs).
func TestCSSTableRoles(t *testing.T) {
	src := `<!DOCTYPE html><html><head><style>
.t{display:table}.r{display:table-row}.c{display:table-cell}.g{display:table-row-group}
</style></head><body>
<div class=t><div class=r><div class=c>A1</div></div></div>
<div class=t><div class=g><div class=r><div class=c>RG cell</div></div></div></div>
<div id=w2><div class=c>lonely cell</div><div class=c><button>Search</button></div></div>
<div><span class=c></span><span class=c><a href=#>Link text</a></span></div>
<div id=t2><div class=r><div class=c>Row no table</div></div></div>
<div class=t><span class=c>sp</span></div>
</body></html>`
	tr, _, _ := build(t, src)
	got := dump(tr)
	for _, w := range []string{
		"LayoutTable \"\"\n    LayoutTableRow \"\"\n      LayoutTableCell \"A1\"",
		"LayoutTableCell \"RG cell\"",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("want %q in\n%s", w, got)
		}
	}
	for _, bad := range []string{
		`LayoutTableCell "lonely cell"`, `LayoutTableCell "Link text"`, `LayoutTableCell ""`,
		`LayoutTableRow "Row no table"`, `LayoutTableCell "Row no table"`, `LayoutTableCell "sp"`,
	} {
		if strings.Contains(got, bad) {
			t.Errorf("unexpected %s in\n%s", bad, got)
		}
	}
	if strings.Count(got, "LayoutTableCell") != 2 || strings.Count(got, "LayoutTableRow") != 2 {
		t.Errorf("want exactly 2 rows and 2 cells:\n%s", got)
	}
}
