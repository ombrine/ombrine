package engine

import (
	"strings"
	"testing"

	"browser/profile"
)

// External classic scripts are compiled on the fetch goroutine
// (precompileAfter) and run in document order; errors are reported as for
// scripts compiled on the loop, muted for cross-origin no-cors scripts.
func TestPrecompiledScripts(t *testing.T) {
	other := newServer(t, map[string]string{
		"/x.js": "throw new Error('secret')",
	})
	pad := strings.Repeat("// padding so that the script is cached by the code cache\n", 50)
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><html><head>
<script>window.onerror = function(msg) { console.log("onerror:" + msg) }</script>
<script src="/a.js"></script>
<script async src="/async.js"></script>
<script defer src="/d.js"></script>
<script src="/bad.js"></script>
<script src="` + other.URL + `/x.js"></script>
<script>console.log("inline:" + window.a + ":" + (document.currentScript !== null))</script>
</head><body></body></html>`,
		"/a.js":     "delay:80ms\n" + pad + "window.a = 'A'; console.log('a:' + document.currentScript.src.endsWith('/a.js'))",
		"/d.js":     pad + "console.log('defer:' + window.a)",
		"/async.js": "console.log('async')",
		"/bad.js":   "var = 1;",
	})
	for round := 0; round < 2; round++ { // the second load hits the code cache
		tp := newWebPage(t)
		tp.load(s.URL + "/p")
		tp.waitFor("deferred script", func(d *Doc) bool { return tp.logs.has("log defer:A") })
		var got []string
		for _, l := range tp.logs.get("log ") {
			if l != "async" {
				got = append(got, l)
			}
		}
		want := "a:true,onerror:Uncaught SyntaxError: Unexpected token '='," +
			"onerror:Script error.,inline:A:true,defer:A"
		if j := strings.Join(got, ","); j != want {
			t.Errorf("round %d: order\n got %v\nwant %v", round, j, want)
		}
		if !tp.logs.has("log async") {
			t.Errorf("round %d: async did not run", round)
		}
	}
}

// The code cache is partitioned by top-level site; private browsing (an
// in-memory profile) and opaque top-level origins get no partition.
func TestCodeCachePartitionKey(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<body><iframe srcdoc="<p>x</p>"></iframe></body>`,
	})
	part := func(tp *testPage) (top, frame string) {
		tp.do(func(d *Doc) {
			ds := tp.Page.cur
			top = ds.ccPart
			for _, c := range ds.frames {
				frame = c.ccPart
			}
		})
		return
	}
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("frame", func(d *Doc) bool { return len(tp.Page.cur.frames) > 0 })
	want := profile.SiteOf(s.URL)
	if top, frame := part(tp); top == "" || top != want || frame != want {
		t.Errorf("partition = %q (frame %q), want %q", top, frame, want)
	}
	priv := newWebPage(t, withProfile(profile.OpenInMemory()))
	priv.load(s.URL + "/p")
	if top, _ := part(priv); top != "" {
		t.Errorf("private browsing partition = %q, want none", top)
	}
}
