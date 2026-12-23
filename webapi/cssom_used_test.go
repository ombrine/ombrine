package webapi_test

import (
	"strings"
	"testing"
)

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

// TestComputedStyleNoLayoutForIndependentValues: px paddings and margins,
// offsets of static boxes and anything of a display:none element are the
// computed values; reading them after each DOM write must not force a
// layout per read (github polls such values in loops).
func TestComputedStyleNoLayoutForIndependentValues(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<style>#a{padding:3px 4px;margin:5px;position:static;top:10%}#n{display:none;width:10%}#pc{padding-top:10%;width:200px}</style><div style="width:300px"><div id=pc></div></div><div id=a></div><div id=n></div>`)
	for i := 0; i < 300; i++ {
		b.WriteString(`<div class=x><span>row</span> <b>text</b></div>`)
	}
	e := newEnv(t, b.String())
	check(t, e,
		`var a = getComputedStyle(document.getElementById('a')); [a.paddingTop, a.paddingLeft, a.marginTop, a.top, a.left].join()`, "3px,4px,5px,10%,auto",
		`getComputedStyle(document.getElementById('n')).width`, "10%",
		`getComputedStyle(document.getElementById('pc')).paddingTop`, "30px", // still resolved
	)
	layouts := e.Layouts
	e.Run(`
	var el = document.getElementById('a'), cs = getComputedStyle(el), s = '';
	for (var i = 0; i < 400; i++) {
		el.setAttribute('data-i', i);
		s = cs.paddingTop + cs.marginLeft + cs.top + getComputedStyle(document.getElementById('n')).height;
	}`)
	if n := e.Layouts - layouts; n > 2 {
		t.Errorf("400 reads after writes ran %d layouts", n)
	}
}
