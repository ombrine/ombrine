package webapi_test

import "testing"

// Setting selectorText of a nested style rule, and insertRule into a
// style rule, resolve & against the parent rule (last.fm went blank:
// "&:only-child" matched <html>).
func TestCSSOMNestedSelectorText(t *testing.T) {
	e := newEnv(t, `<style id=st>.b { display: inline-block; &:only-child { display: none !important } }</style>
	<div><span class=b id=b></span></div>`)
	check(t, e,
		`var pr = document.getElementById('st').sheet.cssRules[0]; var nr = pr.cssRules[0]; nr.selectorText = nr.selectorText + ',' + nr.selectorText; nr.selectorText`, "&:only-child, &:only-child",
		`getComputedStyle(document.documentElement).display + ',' + getComputedStyle(document.getElementById('b')).display`, "block,none",
		`pr.insertRule('&.x { color: rgb(0, 128, 0) }', 0); document.getElementById('b').className = 'b x'; getComputedStyle(document.getElementById('b')).color`, "rgb(0, 128, 0)",
		`getComputedStyle(document.body).color`, "rgb(0, 0, 0)",
	)
}

// Setting an inline style property to its current value queues no
// attribute mutation (Blink), so an observer that rewrites the styles it
// observes settles instead of looping in microtasks.
func TestStyleUnchangedNoMutationRecord(t *testing.T) {
	e := newEnv(t, `<div id=d style="color: red">x</div>`)
	check(t, e,
		`var n = 0, d = document.getElementById('d'); new MutationObserver(function () { n++; if (n < 50) d.style.color = 'red'; }).observe(d, {attributes: true}); d.style.color = 'blue'; 'ok'`, "ok",
		`n`, "2",
		`d.style.color = 'red'; 'ok'`, "ok",
		`n`, "2",
		`d.setAttribute('style', 'color: red;'); 'ok'`, "ok",
		`n`, "3",
	)
}

// insertRule for @namespace and @import must update sheet.Namespaces and
// sheet.Imports once accepted, while rejected @import into a constructed
// stylesheet must not mutate sheet.Imports.
func TestCSSOMInsertRuleNamespaceAndImport(t *testing.T) {
	e := newEnv(t, `<style id=st></style><svg><rect id=r width=10 height=10/></svg>`)
	check(t, e,
		`var s = document.getElementById('st').sheet; s.insertRule('@namespace svg "http://www.w3.org/2000/svg";', 0); s.insertRule('svg|rect { fill: rgb(255, 0, 0); }', 1); s.cssRules.length`, "2",
		`getComputedStyle(document.getElementById('r')).fill`, "rgb(255, 0, 0)",
		`var s = document.getElementById('st').sheet; s.insertRule('@import url("other.css");', 0); s.cssRules[0].href`, "other.css",
		`var cs = new CSSStyleSheet(); var err = ''; try { cs.insertRule('@import url("bad.css");', 0); } catch (ex) { err = ex.name; } err`, "SyntaxError",
	)
	foundImport := false
	for _, sh := range e.Res.Sheets() {
		for _, imp := range sh.Imports {
			if imp.Href == "other.css" {
				foundImport = true
			}
		}
	}
	if !foundImport {
		t.Fatal("insertRule('@import ...') did not register ImportRule in sheet.Imports")
	}
}
