package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"browser/dom"
)

// typedServer serves pages with explicit Content-Type values.
func typedServer(t *testing.T, pages map[string][2]string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", p[0])
		io.WriteString(w, p[1])
	}))
	t.Cleanup(s.Close)
	return s
}

func TestXHTMLDocument(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		"/x.xhtml": {"application/xhtml+xml", `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-strict.dtd">
<html xmlns="http://www.w3.org/1999/xhtml"><head>
<style type="text/css"><![CDATA[ body > p { color: rgb(0, 128, 0) } ]]></style>
<script><![CDATA[
console.log('early:' + document.contentType + ':' + (document.getElementById('after') === null) + ':' + (1 < 2));
]]></script></head>
<body><p id="p">a&nbsp;b</p><p id="after"/>
<script>
var cs = getComputedStyle(document.getElementById('p')).color;
console.log('late:' + cs + ':' + (document.getElementById('p').textContent === 'a\u00a0b') + ':' + document.characterSet);
try { document.write('x') } catch (e) { console.log('write:' + e.name) }
</script></body></html>`},
		"/bad.xhtml": {"application/xhtml+xml", `<html xmlns="http://www.w3.org/1999/xhtml"><body><p>unclosed</body></html>`},
		"/feed.xml":  {"application/rss+xml", `<rss><channel><title>T</title></channel></rss>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/x.xhtml")
	tp.waitFor("scripts", func(d *Doc) bool { return len(tp.logs.get("log late:")) > 0 })
	for _, want := range []string{
		"log early:application/xhtml+xml:true:true",
		"log late:rgb(0, 128, 0):true:UTF-8",
		"log write:InvalidStateError",
	} {
		if !tp.logs.has(want) {
			t.Errorf("missing %q in %v", want, tp.logs.get("log "))
		}
	}
	tp.do(func(d *Doc) {
		if d.Document().IsHTML {
			t.Error("XHTML document is an HTML document")
		}
	})

	tp.load(s.URL + "/bad.xhtml")
	tp.do(func(d *Doc) {
		found := false
		d.Document().Walk(func(n *dom.Node) bool {
			if n.LocalName == "parsererror" {
				found = true
			}
			return !found
		})
		if !found {
			t.Error("no parsererror for a malformed document")
		}
	})

	// a top-level feed without presentation markup shows its source
	tp.load(s.URL + "/feed.xml")
	tp.do(func(d *Doc) {
		if !d.Document().IsHTML || !strings.Contains(d.Document().DocumentElement().TextContent(), "<rss>") {
			t.Error("feed not shown as source")
		}
	})
}

func TestDocumentCharacterSet(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		// "\xe6" is U+0436 in windows-1251, U+03B6 in windows-1253
		"/meta": {"text/html", "<!DOCTYPE html><meta charset=\"windows-1251\"><p id=t>\xe6</p><script>console.log('meta:' + document.characterSet + ':' + (document.getElementById('t').textContent === '\\u0436'))</script>"},
		"/http": {"text/html; charset=iso-8859-5", "<!DOCTYPE html><meta charset=\"windows-1251\"><script>console.log('http:' + document.characterSet)</script>"},
		"/parent": {"text/html", `<!DOCTYPE html><meta charset="windows-1253"><iframe id=f src="/child"></iframe>
<script>document.getElementById('f').onload = function(){ var d = this.contentDocument; console.log('child:' + d.characterSet + ':' + (d.getElementById('t').textContent === '\u03b6')) }</script>`},
		"/child": {"text/html", "<!DOCTYPE html><p id=t>\xe6</p>"},
		"/plainparent": {"text/html", `<!DOCTYPE html><iframe id=f src="/plain"></iframe>
<script>document.getElementById('f').onload = function(){ var d = this.contentDocument; console.log('plain:' + d.characterSet + ':' + (d.body.textContent.indexOf('\u0436') >= 0)) }</script>`},
		"/plain": {"text/plain; charset=cp1251", "\xe6"},
		"/noutf8": {"text/html", "<p>\xc3\xa9</p><script>console.log('noutf8:' + document.characterSet)</script>"},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/meta")
	tp.load(s.URL + "/http")
	tp.load(s.URL + "/parent")
	tp.waitFor("child", func(d *Doc) bool { return len(tp.logs.get("log child:")) > 0 })
	tp.load(s.URL + "/plainparent")
	tp.waitFor("plain", func(d *Doc) bool { return len(tp.logs.get("log plain:")) > 0 })
	tp.load(s.URL + "/noutf8")
	for _, want := range []string{"log meta:windows-1251:true", "log http:ISO-8859-5", "log child:windows-1253:true",
		"log plain:windows-1251:true", "log noutf8:windows-1252"} {
		if !tp.logs.has(want) {
			t.Errorf("missing %q in %v", want, tp.logs.get("log "))
		}
	}
}

// The initial about:blank document of an iframe without src fires its
// load event during insertion.
func TestFrameInitialLoadSync(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		"/p": {"text/html", `<!DOCTYPE html><body><script>
var f = document.createElement('iframe'), n = 0;
f.onload = function(){ n++ };
document.body.appendChild(f);
console.log('sync:' + n + ':' + f.contentDocument.readyState);
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	if !tp.logs.has("log sync:1:complete") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
}

// document.open/write/close in a loaded frame fires the frame's load event
// again (WPT html5lib_write).
func TestFrameLoadAfterDocumentClose(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		"/p": {"text/html", `<!DOCTYPE html><body><script>
var f = document.createElement('iframe');
document.body.appendChild(f);
f.onload = function(){ f.onload = null; console.log('reload:' + f.contentDocument.body.innerHTML); };
var d = f.contentDocument;
d.open(); d.write('<p>x</p>'); d.close();
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.idle()
	if !tp.logs.has("log reload:<p>x</p>") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
}

// A parser-inserted iframe's onload content attribute runs for the initial
// about:blank load fired during its insertion.
func TestParserIframeOnload(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		"/p": {"text/html", `<!DOCTYPE html><script>var loads=[];</script>
<iframe onload="loads.push('a')"></iframe>
<svg><foreignObject width="10" height="10"><iframe onload="loads.push('b')"></iframe></foreignObject></svg>
<script>console.log('loads:' + loads.join())</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	if !tp.logs.has("log loads:a,b") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
}

// form.submit() on a frame's form called from the parent window submits it
// in the frame, with the frame's encoding (WPT action-encoding.html).
func TestSubmitFrameFormFromParent(t *testing.T) {
	s := typedServer(t, map[string][2]string{
		"/p": {"text/html", `<!DOCTYPE html><iframe id=frame src="/f?start"></iframe><script>
frame.onload = function(){ var step = frame.contentWindow.location.search; console.log('step:' + step);
  if (step == "?start") frame.contentDocument.forms[0].submit(); };
</script>`},
		"/f": {"text/html", `<!DOCTYPE html><meta charset="windows-1252"><form method=post></form><script>document.forms[0].action = location.pathname + "?end=\u00DF";</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.idle()
	if !tp.logs.has("log step:?end=%DF") {
		t.Errorf("logs %v", tp.logs.get("log "))
	}
}
