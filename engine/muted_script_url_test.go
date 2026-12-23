package engine

import (
	"strings"
	"testing"
)

// A cross-origin no-cors classic script reached through a redirect is
// known to the page by its request URL: neither Error.stack,
// Error.captureStackTrace nor a relative import() from it reveals the
// post-redirect URL. Also for document.write-inserted scripts, which take
// another fetch path.
func TestMutedScriptNamedByRequestURL(t *testing.T) {
	lib := "function innerSecretFn(){ return cb(1) }\ninnerSecretFn();\n" +
		"import('./mod.js').then(function(){ console.log('IMPORT:ok') }, function(e){ console.log('IMPORT:' + e) });"
	s := newSecSites(t, map[string]secRoute{
		"B/redir":                      {status: 302, hdr: map[string]string{"Location": "{B}/user-SECRETTOKEN123/lib.js"}},
		"B/redir2":                     {status: 302, hdr: map[string]string{"Location": "{B}/user-SECRETTOKEN123/lib.js"}},
		"B/user-SECRETTOKEN123/lib.js": {ct: "text/javascript", body: lib},
		"B/user-SECRETTOKEN123/mod.js": {ct: "text/javascript", hdr: map[string]string{"Access-Control-Allow-Origin": "*"}, body: "export var x = 1"},
		"A/": {body: `<script>
var n = 0;
function cb(){ n++; var st = new Error('x').stack; console.log('STACK:' + st.replace(/\n/g, ' | ')); var o = {}; Error.captureStackTrace(o); console.log('CST:' + String(o.stack).replace(/\n/g, ' | ')); }
</script>
<script src="{B}/redir"></script>
<script>document.write('<script src="{B}/redir2"><\/script>')</script>
<script>setTimeout(function(){ console.log('DONE:' + n) }, 300)</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	if !waitLog(tp, "DONE") {
		t.Fatalf("page did not finish: %v", tp.logs.get(""))
	}
	stacks := 0
	for _, l := range tp.logs.get("") {
		if strings.Contains(l, "SECRETTOKEN123") {
			t.Errorf("post-redirect URL of a cross-origin no-cors script visible to the page: %s", l)
		}
		if strings.Contains(l, "STACK:") && strings.Contains(l, "/redir") {
			stacks++
		}
	}
	if stacks != 2 {
		t.Errorf("want 2 stacks naming the request URL, got %d: %v", stacks, tp.logs.get(""))
	}
}
