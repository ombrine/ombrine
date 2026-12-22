package webapi_test

import "testing"

func TestComputedStyleResolvedValues(t *testing.T) {
	e := newEnv(t, `<style>body{margin:0}#p{width:400px}#a{margin-left:10%;padding:5%}
#cb{position:relative;width:200px;height:100px}#abs{position:absolute;right:10px;top:10%;width:20px;height:20px}
#g{display:grid;width:300px;grid-template-columns:[x] repeat(2,50px) 1fr}
#r{position:relative;right:5px;color:rgb(1,2,3)}</style>
<div id=p><div id=a></div></div><div id=cb><div id=abs></div></div><div id=g></div><span id=r>r</span>`)
	check(t, e,
		`var cs = getComputedStyle(document.getElementById('a')); [cs.marginLeft, cs.paddingTop, cs.width, cs.height].join()`, "40px,20px,320px,0px",
		`cs.margin + '|' + cs.padding`, "0px 0px 0px 40px|20px",
		`var ab = getComputedStyle(document.getElementById('abs')); [ab.left, ab.top, ab.right, ab.bottom].join()`, "170px,10px,10px,70px",
		`getComputedStyle(document.getElementById('g')).gridTemplateColumns`, "[x] 50px 50px 200px",
		`var r = document.getElementById('r'); [getComputedStyle(r).left, getComputedStyle(r, null).color, getComputedStyle(r, undefined).color, getComputedStyle(r, '').color, getComputedStyle(r, '::bogus').color].join('|')`, "-5px|rgb(1, 2, 3)|rgb(1, 2, 3)|rgb(1, 2, 3)|",
	)
}

func TestInnerTextRendering(t *testing.T) {
	e := newEnv(t, `<style>.u{text-transform:uppercase}.ib{display:inline-block}</style>
<div id=d>  a  <b> b </b> <span class=ib> c </span> d<p>p</p><span class=u>up</span><br>x<div style="display:none">no</div><table><tr><td>1</td><td>2</td></tr><tr><td>3</td></tr></table></div>`)
	check(t, e,
		`JSON.stringify(document.getElementById('d').innerText)`, `"a b c d\n\np\n\nUP\nx\n1\t2\n3"`,
	)
}
