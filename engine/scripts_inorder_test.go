package engine

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Script-inserted scripts with async = false run in insertion order, not
// completion order (HTML "list of scripts that will execute in order as
// soon as possible"; Google Translate's loader depends on it). Scripts
// left async run as soon as they are in.
func TestDynamicAsyncFalseScriptsRunInOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><script>
var order = [];
function add(src, async) {
  var s = document.createElement('script');
  s.src = src;
  if (!async) s.async = false;
  document.head.appendChild(s);
}
add('/slow.js?a', false);
add('/fast.js?b', false);
add('/fast.js?c', true);
setTimeout(function () { console.log('order=' + order.join(',')) }, 900);
</script>`))
		case "/slow.js":
			time.Sleep(300 * time.Millisecond)
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`order.push('a')`))
		case "/fast.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Write([]byte(`order.push('` + r.URL.RawQuery + `')`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tp := newWebPage(t)
	tp.load(srv.URL + "/p")
	tp.waitFor("order log", func(d *Doc) bool { return len(tp.logs.get("log order=")) > 0 })
	if !tp.logs.has("log order=c,a,b") {
		t.Fatalf("logs %v, want order=c,a,b", tp.logs.get("log order="))
	}
}
