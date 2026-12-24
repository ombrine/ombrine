package engine

import "testing"

// Trusted Types end-to-end (trustedtypes.go, webapi/trustedtypes.go):
// parser scripts run, script text changed through the DOM goes through
// the default policy at "prepare the script element", javascript: URLs
// started by the page are refused without a default policy.

func TestTrustedTypesScriptText(t *testing.T) {
	s := newCSPServer(t, map[string]cspPage{
		"/": {hdr: cspHdr("require-trusted-types-for 'script'"), body: `<!doctype html><body>
<script>console.log('parser-ran')</script>
<script>
document.addEventListener('securitypolicyviolation', function(e) { console.log('spv ' + e.blockedURI + ' ' + e.sample) });
var s = document.createElement('script');
s.appendChild(document.createTextNode("console.log('child-ran')"));
document.body.appendChild(s);
var p = trustedTypes.createPolicy('p', {createScript: function(x) { return x }});
var t = document.createElement('script');
t.text = p.createScript("console.log('trusted-ran')");
document.body.appendChild(t);
</script>
<a id=a href="javascript:console.log('jsurl-ran')">x</a>
<script>document.getElementById('a').click()</script>
</body>`},
		"/default": {hdr: cspHdr("require-trusted-types-for 'script'"), body: `<!doctype html><body>
<script>
trustedTypes.createPolicy('default', {createScript: function(x, type, sink) { console.log('default ' + type + ' ' + sink); return x.replace('child', 'rewritten') }});
var s = document.createElement('script');
s.appendChild(document.createTextNode("console.log('child-ran')"));
document.body.appendChild(s);
</script>
</body>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.settle()
	for _, want := range []string{"log parser-ran", "log trusted-ran", "log spv trusted-types-sink HTMLScriptElement text|console.log('child-ran')"} {
		if !tp.logs.has(want) {
			t.Errorf("missing %q; logs %v", want, tp.logs.get(""))
		}
	}
	for _, bad := range []string{"log child-ran", "log jsurl-ran"} {
		if tp.logs.has(bad) {
			t.Errorf("%s: ran under Trusted Types", bad)
		}
	}
	if !tp.hasLog("An HTMLScriptElement was directly modified and will not be executed.") {
		t.Errorf("console: %v", tp.logs.get(""))
	}

	tp = newWebPage(t)
	tp.load(s.URL + "/default")
	tp.settle()
	for _, want := range []string{"log default TrustedScript HTMLScriptElement text", "log rewritten-ran"} {
		if !tp.logs.has(want) {
			t.Errorf("missing %q; logs %v", want, tp.logs.get(""))
		}
	}
}
