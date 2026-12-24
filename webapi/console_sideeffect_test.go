package webapi_test

import (
	"strings"
	"testing"
)

// Printing a console argument never runs page code: no getters, no
// toString, no Proxy traps (as in browsers with DevTools closed). Pages
// detect an open console by logging objects whose getters record the
// access, and treat a positive as suspicious.
func TestConsoleRunsNoPageCode(t *testing.T) {
	e := newEnv(t, `<a id=a></a>`)
	e.Run(`
	var hits = [];
	function trap(o, k) { Object.defineProperty(o, k, { get: function () { hits.push(k); return ''; }, configurable: true }); return o; }
	console.debug(trap(new Error('e1'), 'stack'));
	console.debug('%c%o', 'font-size:0', trap(new Error('e2'), 'stack'));
	console.log(trap(new Error(), 'message'));
	console.log(trap(document.getElementById('a'), 'id'));
	console.log(trap({}, 'x'));
	console.log(new Proxy({}, { get: function (t, k) { hits.push('proxy:' + String(k)); }, ownKeys: function () { hits.push('ownKeys'); return []; } }));
	var tagged = {}; Object.defineProperty(tagged, Symbol.toStringTag, { get: function () { hits.push('tag'); return 'T'; } });
	console.log(tagged);
	console.assert(false, trap(new Error(), 'stack'));
	console.group(trap(new Error(), 'stack')); console.groupEnd();
	console.trace(trap(new Error(), 'stack'));
	console.dir(trap({}, 'y'));
	window.hitList = hits.join(',');
	`)
	e.Expect(`hitList`, "")
	if out := e.ConsoleText(); !strings.Contains(out, "debug: Error: e1") {
		t.Errorf("error not printed from its captured stack:\n%s", out)
	}
}

// The Formatter converts %s with %String%, %d/%i with %parseInt% and %f
// with %parseFloat% (Console Standard), so objects go through their
// toString like in browsers; Symbols give NaN for the numeric ones.
func TestConsoleFormatterConversions(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`
	var calls = [];
	var o = { toString: function () { calls.push('toString'); return ' 42.5px'; }, valueOf: function () { calls.push('valueOf'); return 7; } };
	console.log('s=%s d=%d i=%i f=%f', o, o, o, o);
	console.log('%d %i %f', '0x10', ' -3.9e1 ', '  .5e-1x');
	console.log('%d|%f|%s', Symbol('q'), Symbol('q'), Symbol('q'));
	console.log('%f %f %d', '-Infinity', '1e999', '99999999999999999999999');
	console.log('%s', 12n);
	window.callList = calls.join(',');
	`)
	e.Expect(`callList`, "toString,toString,toString,toString")
	out := e.ConsoleText()
	for _, want := range []string{
		"log: s= 42.5px d=42 i=42 f=42.5\n",
		"log: 0 -3 0.05\n",
		"log: NaN|NaN|Symbol(q)\n",
		"log: -Infinity Infinity 1e+23\n",
		"log: 12\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("console output missing %q:\n%s", want, out)
		}
	}
}
