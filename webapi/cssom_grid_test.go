package webapi_test

import "testing"

func TestComputedStyleGridItemPercentageEdges(t *testing.T) {
	// Grid item percentage padding and margins resolve against the grid area
	// width (100px), not the grid container width (400px), and vertical
	// BoxEdges (including opposite-block-flow vertical-lr inside vertical-rl)
	// un-rotate back to physical sides.
	e := newEnv(t, `<style>
body{margin:0}
#g{display:grid; width:400px; grid-template-columns:100px 300px}
#a{padding-left:10%; margin-top:20%; width:50px; height:30px}
#vg{display:grid; writing-mode:vertical-rl; width:200px; height:100px; grid-template-columns:100px}
#va{padding-top:10px; padding-right:20px; padding-bottom:30px; padding-left:40px; width:20px; height:20px}
#vb{writing-mode:vertical-lr; padding-top:10%; padding-right:20%; padding-bottom:30%; padding-left:40%; width:20px; height:20px}
</style>
<div id=g><div id=a></div></div>
<div id=vg><div id=va></div><div id=vb></div></div>`)
	check(t, e,
		`var a = getComputedStyle(document.getElementById('a')); [a.paddingLeft, a.marginTop, a.width].join()`, "10px,20px,50px",
		`var v = getComputedStyle(document.getElementById('va')); [v.paddingTop, v.paddingRight, v.paddingBottom, v.paddingLeft].join()`, "10px,20px,30px,40px",
		`var vb = getComputedStyle(document.getElementById('vb')); [vb.paddingTop, vb.paddingRight, vb.paddingBottom, vb.paddingLeft].join()`, "10px,20px,30px,40px",
	)
}
