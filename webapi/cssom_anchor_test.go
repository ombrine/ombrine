package webapi_test

import "testing"

// TestComputedStyleAnchoredCurrent: getComputedStyle of an anchor-
// positioned box takes the placement values (anchor functions, position
// option) from layout and everything else from the current style: a
// custom property changed on an ancestor (rebased in place by the
// resolver, no relayout) and a later paint-level change are seen.
func TestComputedStyleAnchoredCurrent(t *testing.T) {
	e := newEnv(t, `<style>body{margin:0}#a{anchor-name:--a;height:30px}
#tip{position:absolute;position-anchor:--a;top:anchor(bottom);color:rgb(1,2,3)}</style>
<div id=p style="--x:1"><div id=a></div><div id=tip></div></div>`)
	check(t, e,
		`var tip = document.getElementById('tip'), p = document.getElementById('p'); var cs = getComputedStyle(tip); [cs.getPropertyValue('--x'), cs.top, cs.color].join('|')`, "1|30px|rgb(1, 2, 3)",
		`p.style.setProperty('--x', '2'); [cs.getPropertyValue('--x'), cs.top].join('|')`, "2|30px",
		`tip.style.color = 'rgb(4, 5, 6)'; [cs.color, cs.getPropertyValue('--x'), cs.top].join('|')`, "rgb(4, 5, 6)|2|30px",
	)
}
