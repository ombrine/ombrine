package engine

import (
	"os"
	"testing"
)

// Reproducer for the TestWebDynamicInsertion flake filed in TODO.md
// ("Race/flake findings (lab)"): a <link rel=stylesheet> load event can
// observe the layout from before the sheet was applied. applySheet
// (styles.go) calls res.SetLinkedSheet and then fires "load" right away;
// the cached layout tree is only dropped afterwards, in sheetsChanged.
// layoutTree's cache key (doc.Version, resGen, viewport) does not change
// with SetLinkedSheet, so if a layout was computed after the last DOM
// mutation (a render step while the sheet was in flight), onload's
// getComputedStyle/offsetWidth read the stale tree. In the flaky test the
// sheet usually arrives before the next render step; delaying it makes
// that deterministic. Run with BROWSER_RACE_REPRO=1.
func TestRaceStylesheetLoadSeesStaleLayout(t *testing.T) {
	if os.Getenv("BROWSER_RACE_REPRO") == "" {
		t.Skip("set BROWSER_RACE_REPRO=1 (lab reproducer)")
	}
	s := newServer(t, map[string]string{
		"/p": `<body><div id=box>box</div><script>
var l = document.createElement('link'); l.rel = 'stylesheet'; l.href = '/s.css';
l.onload = function(){ console.log('css:' + getComputedStyle(document.getElementById('box')).width) };
document.head.appendChild(l);
console.log('h:' + document.getElementById('box').offsetHeight);
</script></body>`,
		"/s.css": "delay:300ms\n#box { width: 123px; display:block }",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("stylesheet load", func(d *Doc) bool { return len(tp.logs.get("log css:")) > 0 })
	if !tp.logs.has("log css:123px") {
		t.Errorf("link onload saw stale styles: %v", tp.logs.get("log "))
	}
}
