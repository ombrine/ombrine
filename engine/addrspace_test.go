package engine

import (
	"net/url"
	"strings"
	"testing"

	"browser/netload"
)

// A document without a host inherits the address space of the document
// that created it, not the top-level document's (independent review
// Neon HIGH-1): the srcdoc child of a public (here: data:) frame inside
// a loopback page cannot reach loopback servers, while the loopback
// page's own srcdoc and about:blank frames still can.
func TestAddressSpaceInheritedByFrames(t *testing.T) {
	s := newSecSites(t, map[string]secRoute{
		"B/p.png": {png: true},
		"B/q.png": {png: true},
		"B/r.png": {png: true},
		"A/": {body: `<iframe srcdoc="` + strings.ReplaceAll(addrImg("OWNSRCDOC", "{B}/q.png"), `"`, "&quot;") + `"></iframe>
<iframe id=blank></iframe>
<script>
var d = document.getElementById('blank').contentDocument;
var i = d.createElement('img');
i.onload = function(){ console.log('OWNBLANK:load') }; i.onerror = function(){ console.log('OWNBLANK:error') };
i.src = '{B}/r.png';
d.body.appendChild(i);
</script>
<iframe src="data:text/html,` + strings.ReplaceAll(url.PathEscape(`<iframe srcdoc="`+strings.ReplaceAll(addrImg("NESTED", "{B}/p.png"), `"`, "&quot;")+`"></iframe>`), "%7BB%7D", "{B}") + `"></iframe>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	for _, w := range []string{"OWNSRCDOC:load", "OWNBLANK:load", "NESTED:error"} {
		if !waitLog(tp, w) {
			t.Errorf("missing %q in %v", w, tp.logs.get("log "))
		}
	}
	settle(tp)
	if s.requested("B GET /p.png") {
		t.Errorf("a public frame's srcdoc child reached the loopback server: %v", s.reqs)
	}
}

func addrImg(name, src string) string {
	return `<script>var im = new Image(); im.onload = function(){ console.log('` + name + `:load') }; im.onerror = function(){ console.log('` + name + `:error') }; im.src = '` + src + `';</script>`
}

// A document keeps the address space it was loaded from (Neon MEDIUM-1):
// it is fixed at commit and passed with its requests, so later changes
// to the loader's host records cannot widen it.
func TestDocumentAddressSpaceFixed(t *testing.T) {
	s := newSecSites(t, map[string]secRoute{"A/": {body: `<p>x</p>`}})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	ds := tp.Page.cur
	if ds == nil || ds.addrSpace != netload.AddressLoopback {
		t.Fatalf("loopback document space = %v", ds.addrSpace)
	}
	if got := ds.subRequest(mustURL(t, s.A.URL+"/x.png"), netload.DestImage).InitiatorAddressSpace; got != netload.AddressLoopback {
		t.Errorf("subresource request carries %v", got)
	}
	tp.load("data:text/html,<p>x</p>")
	if ds := tp.Page.cur; ds.addrSpace != netload.AddressPublic {
		t.Errorf("data: document space = %v", ds.addrSpace)
	}
}
