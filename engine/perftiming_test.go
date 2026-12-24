package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Navigation and Resource Timing through the engine: the document fetch
// feeds PerformanceNavigationTiming (webapi.NavigationTimingHost) and
// subresource fetches feed PerformanceResourceTiming entries, with the
// Timing-Allow-Origin check for cross-origin resources.
func TestPerfTimingEngine(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		if r.URL.Path == "/tao.js" {
			w.Header().Set("Timing-Allow-Origin", "*")
		}
		io.WriteString(w, "window.loaded = (window.loaded || 0) + 1;")
	}))
	defer other.Close()
	page := `<!doctype html><html><head><link rel=stylesheet href="/s.css"><script src="/a.js"></script>
<script src="` + other.URL + `/x.js"></script><script src="` + other.URL + `/tao.js"></script></head><body><img src="/img.png">
<script>
addEventListener('load', () => setTimeout(() => {
  const n = performance.getEntriesByType('navigation')[0];
  console.log('nav:' + [n.type, performance.navigation.type, n.name == location.href, n.fetchStart >= 0 /* clamped to 100 µs: may be 0 */, n.requestStart >= n.fetchStart, n.responseStart >= n.requestStart,
    n.responseEnd >= n.responseStart, n.domInteractive >= n.responseEnd, n.domContentLoadedEventStart >= n.domInteractive, n.loadEventEnd >= n.loadEventStart, n.loadEventStart > 0,
    n.nextHopProtocol, n.decodedBodySize > 0, n.transferSize > 0, n.responseStatus, n.duration == n.loadEventEnd].join());
  const res = performance.getEntriesByType('resource').map(r => r.name.split('/').pop() + ':' + [r.initiatorType, r.requestStart > 0, r.transferSize > 0, r.responseStatus, r.responseEnd >= r.startTime].join());
  console.log('res:' + res.sort().join(' '));
  console.log('timing:' + (performance.timing.loadEventEnd >= performance.timing.navigationStart && performance.timing.fetchStart >= performance.timing.navigationStart));
}, 30));
</script></body></html>`
	s := newServer(t, map[string]string{
		"/p":     page,
		"/s.css": "body{margin:0}",
		"/a.js":  "window.a = 1",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("timing log", func(d *Doc) bool { return tp.logs.has("log timing:true") })
	wantNav := "log nav:navigate,0,true,true,true,true,true,true,true,true,true,http/1.1,true,true,200,true"
	if !tp.logs.has(wantNav) {
		t.Errorf("navigation entry: want %q in %v", wantNav, tp.logs.get("log nav:"))
	}
	wantRes := "log res:a.js:script,true,true,200,true img.png:img,true,true,200,true s.css:link,true,true,200,true tao.js:script,true,true,0,true x.js:script,false,false,0,true"
	if !tp.logs.has(wantRes) {
		t.Errorf("resource entries: want %q in %v", wantRes, tp.logs.get("log res:"))
	}

	// a reload is reported as such
	tp.Reload()
	tp.waitFor("reload log", func(d *Doc) bool {
		for _, l := range tp.logs.get("log nav:") {
			if strings.HasPrefix(l, "reload,1,") {
				return true
			}
		}
		return false
	})
}

// The time origin of a navigation is taken when the navigation starts,
// before the old document's beforeunload handlers run, and fetchStart
// when the document fetch begins (HTML navigate, Navigation Timing; as in
// Chromium): the time spent in beforeunload lies between the two, so
// fetchStart is not the time origin.
func TestPerfTimingFetchStartAfterBeforeUnload(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<!doctype html><script>addEventListener('beforeunload', () => {
  const t0 = Date.now(); while (Date.now() - t0 < 25) {}
}); console.log('a:ready')</script>`,
		"/b": `<!doctype html><script>addEventListener('load', () => {
  const n = performance.getEntriesByType('navigation')[0], t = performance.timing;
  console.log('fs:' + [n.fetchStart >= 20, n.fetchStart < n.responseEnd + 1, t.fetchStart - t.navigationStart >= 20,
    Math.abs(t.navigationStart - performance.timeOrigin) < 1].join());
})</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.waitFor("a loaded", func(d *Doc) bool { return tp.logs.has("log a:ready") })
	tp.load(s.URL + "/b")
	tp.waitFor("b timing", func(d *Doc) bool { return len(tp.logs.get("log fs:")) > 0 })
	if want := "log fs:true,true,true,true"; !tp.logs.has(want) {
		t.Errorf("want %q, got %v", want, tp.logs.get("log fs:"))
	}
}
