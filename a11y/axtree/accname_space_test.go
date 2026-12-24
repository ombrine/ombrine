package axtree

import (
	"strings"
	"testing"
)

// TestNameFromContentWhiteSpace checks that names computed from content
// keep the white space between inline elements and text the way
// Chromium does.
func TestNameFromContentWhiteSpace(t *testing.T) {
	cases := []struct{ src, want string }{
		{`<table><tr><th>Population <small>(2025)</small><sup>[4]</sup></th><td>x</td></tr></table>`, `rowheader "Population (2025)[4]"`},
		{`<table><tr><th>Lowest&#160;elevation</th><td>349&#160;m (1,145&#160;ft)</td></tr></table>`, `rowheader "Lowest\u00a0elevation"`},
		{`<h2>Switch to DuckDuckGo. It's <b>private</b> and free!</h2>`, `heading "Switch to DuckDuckGo. It's private and free!"`},
		{`<h2>It's private<b> and</b> free!</h2>`, `heading "It's private and free!"`},
		{`<a href=x><b>a</b><i>b</i></a>`, `link "ab"`},
		{`<a href=x><b>a</b> <i>b</i></a>`, `link "a b"`},
		{`<button><span>Search</span><span style="display:flex"><kbd>Ctrl</kbd><kbd>K</kbd></span></button>`, `button "Search Ctrl K"`},
		{`<button><span>Search</span><span style="display:inline-block">Ctrl</span></button>`, `button "Search Ctrl"`},
		{`<button>One<span style="display:inline-flex">Two</span>Three</button>`, `button "One Two Three"`},
		{`<a href=x>x<span><span style="display:inline-block">y</span></span>z</a>`, `link "x y z"`},
		{`<a href=x>A<span style="display:inline-block"></span>B</a>`, `link "AB"`},
		{`<a href=x>A<img alt="" src="data:,">B</a>`, `link "AB"`},
		{`<a href=x>e<img alt="pic" src="data:,">f</a>`, `link "e pic f"`},
		{`<a href=x>g<span aria-label="lab">x</span>h</a>`, `link "g lab h"`},
		{`<a href=x>i<span title="tip">j</span>k</a>`, `link "ijk"`},
		{`<a href=x>A<span style="display:contents"><b>B</b></span>C</a>`, `link "A B C"`},
		{`<a href=x>X<span style="display:contents"></span>Y</a>`, `link "X Y"`},
		{`<h1>It's private<picture style="display:contents"><img alt="" src="data:," style="width:20px"></picture>and free!</h1>`, `heading "It's private and free!"`},
		{`<h2><span>Keep</span><span>Together</span></h2>`, `heading "KeepTogether"`},
		{`<table><tr><th>Area<div style="display:inline">(km<sup>2</sup>)</div></th><td>1</td></tr></table>`, `rowheader "Area(km2)"`},
		{`<label for=z>Pick<select><option>one</option></select>now</label><input id=z>`, `textbox "Pick one now"`},
		{`<table><tr><th>Lowest<span typeof="mw:Entity">&#160;</span>elevation</th><td>28<span>&#160;</span>m</td></tr></table>`, `rowheader "Lowest\u00a0elevation"`},
		{`<h1>It's private<span> </span>and free!</h1>`, `heading "It's private and free!"`},
		{`<a href=x>www<wbr>.paris<wbr>.fr</a>`, `link "www .paris .fr"`},
		{`<h1>It's private<picture style="display:block"><img alt="" src="data:,"></picture>and free!</h1>`, `heading "It's private and free!"`},
		{`<div><template shadowrootmode=open><label>Nickname <input placeholder=nickname></label></template></div>`, `textbox "Nickname"`},
		{`<div><template shadowrootmode=open><label for=n>Nick</label><input id=n placeholder=nickname></template></div>`, `textbox "Nick"`},
	}
	for _, c := range cases {
		tr, _, _ := build(t, `<!DOCTYPE html><html><body>`+c.src+`</body></html>`)
		got := dump(tr)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s:\nwant %s in\n%s", c.src, c.want, got)
		}
	}
}
