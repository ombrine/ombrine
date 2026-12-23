package engine

import (
	"strings"
	"testing"
)

// TestCSSOMRuleEditsIncremental: insertRule/deleteRule, rule edits,
// constructed and adopted sheets, <style> insertion/removal and
// sheet.disabled are applied through rule-level invalidation
// (style.Resolver.NoteRulesChanged and the sheet diff): getComputedStyle
// and layout see every change, and no step falls back to a full style
// flush (an element no rule involved reaches keeps its style object).
func TestCSSOMRuleEditsIncremental(t *testing.T) {
	tp := newWebPage(t)
	tp.load("data:text/html," + strings.ReplaceAll(`<!DOCTYPE html><html><head>
<style>.a { width: 100px; color: rgb(0, 128, 0) } p { margin: 0 } .an { animation: k 100s linear -50s paused }</style></head>
<body><div id=a class=a>x</div><p>y</p><span id=q>z</span><div id=an class=an>w</div></body></html>`, "#", "%23"))
	var q0 any
	tp.do(func(d *Doc) { q0 = d.ds.res.Style(d.Document().GetElementByID("q")) })
	tp.Eval(`(function(){
var s = document.styleSheets[0], out = [];
function st(i) { var a = document.getElementById('a'); out.push(i + ' ' + getComputedStyle(a).color + ' ' + a.offsetWidth); }
st(0);
s.insertRule('.a { color: rgb(1, 2, 3); width: 150px }', s.cssRules.length); st(1);
s.insertRule('.zz { color: red }', 0); st(2);
s.deleteRule(s.cssRules.length - 1); st(3);
s.cssRules[0].selectorText = '#a'; st(4);
s.cssRules[0].style.width = '120px'; st(5);
var m = new CSSStyleSheet(); m.replaceSync('#a.a { color: rgb(0, 0, 9) }');
document.adoptedStyleSheets = [m]; st(6);
m.insertRule('#a.a { width: 77px }'); st(7);
document.adoptedStyleSheets = []; st(8);
var e = document.createElement('style'); e.textContent = '#a.a { width: 33px }';
document.head.appendChild(e); st(9);
e.remove(); st(10);
s.disabled = true; st(11);
s.disabled = false; st(12);
s.insertRule('@keyframes k { from { margin-left: 0px } to { margin-left: 100px } }', 0);
out.push('13 ' + getComputedStyle(document.getElementById('an')).marginLeft);
console.log(out.join('|'));
})()`)
	tp.idle()
	want := strings.Join([]string{
		"0 rgb(0, 128, 0) 100", "1 rgb(1, 2, 3) 150", "2 rgb(1, 2, 3) 150", "3 rgb(0, 128, 0) 100",
		"4 rgb(255, 0, 0) 100", "5 rgb(255, 0, 0) 120", "6 rgb(0, 0, 9) 120", "7 rgb(0, 0, 9) 77",
		"8 rgb(255, 0, 0) 120", "9 rgb(255, 0, 0) 33", "10 rgb(255, 0, 0) 120", "11 rgb(0, 0, 0) 784",
		"12 rgb(255, 0, 0) 120", "13 50px"}, "|")
	tp.waitFor("result", func(d *Doc) bool { return len(tp.logs.get("log ")) > 0 })
	if got := tp.logs.get("log "); len(got) != 1 || got[0] != want {
		t.Fatalf("got  %v\nwant %s", got, want)
	}
	tp.do(func(d *Doc) {
		if q := d.ds.res.Style(d.Document().GetElementByID("q")); q != q0 {
			t.Error("an unrelated element was restyled: a step took the full style flush")
		}
	})
}
