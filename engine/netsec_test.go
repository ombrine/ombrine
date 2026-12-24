package engine

import (
	"net/url"
	"testing"

	"browser/netload"
)

// Bad ports and local network protection reach every engine load path
// (netload/localnet.go; docs/security-status.md top 7).
func TestBadPortsAndLocalNetwork(t *testing.T) {
	s := newSecSites(t, map[string]secRoute{
		"B/p.png": {png: true},
		"B/f":     {body: `<p>frame</p>`},
		"A/": {body: `<script>
function img(name, src) {
  var im = new Image();
  im.onload = function(){ console.log(name + ':load') };
  im.onerror = function(){ console.log(name + ':error') };
  im.src = src;
}
img('BADPORTIMG', 'http://127.0.0.1:25/p.png');
img('LOOPIMG', '{B}/p.png');
fetch('http://127.0.0.1:6667/').then(function(){ console.log('BADPORTFETCH:ok') }, function(e){ console.log('BADPORTFETCH:' + e.name) });
fetch('http://169.254.169.254/latest/meta-data/').then(function(){ console.log('METADATA:ok') }, function(e){ console.log('METADATA:' + e.name) });
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	for _, w := range []string{"BADPORTIMG:error", "LOOPIMG:load", "BADPORTFETCH:TypeError", "METADATA:TypeError"} {
		if !waitLog(tp, w) {
			t.Errorf("missing %q in %v", w, tp.logs.get("log "))
		}
	}

	// A document without a host of its own and no hosted top-level
	// document (a typed data: URL) counts as public: it cannot reach the
	// loopback servers, by image, fetch or frame.
	page := `<script>
var im = new Image(); im.onload = function(){ console.log('PUBIMG:load') }; im.onerror = function(){ console.log('PUBIMG:error') }; im.src = '` + s.B.URL + `/p.png';
fetch('` + s.B.URL + `/f', {mode: 'no-cors'}).then(function(){ console.log('PUBFETCH:ok') }, function(e){ console.log('PUBFETCH:' + e.name) });
</script><iframe src="` + s.B.URL + `/f"></iframe>`
	tp2 := newWebPage(t)
	tp2.load("data:text/html," + url.PathEscape(page))
	for _, w := range []string{"PUBIMG:error", "PUBFETCH:TypeError"} {
		if !waitLog(tp2, w) {
			t.Errorf("missing %q in %v", w, tp2.logs.get("log "))
		}
	}
	settle(tp2)
	if s.requested("B GET /f") {
		t.Errorf("public document reached the loopback server: %v", s.reqs)
	}

	// The harness option (Loader.AllowPrivateNetwork) lets it through.
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	tp3 := newWebPage(t, func(c *Config) { c.Loader = ld })
	tp3.load("data:text/html," + url.PathEscape(page))
	if !waitLog(tp3, "PUBIMG:load") {
		t.Errorf("AllowPrivateNetwork: %v", tp3.logs.get("log "))
	}
}
