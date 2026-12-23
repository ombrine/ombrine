package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi/webapitest"
)

// TestDynamicImportDoesNotBlockLoop: import() fetches its module graph
// while the event loop runs (archive.org's lazily imported page modules
// blocked the loop, and so rendering and input, for seconds: one module
// fetch after another inside the microtask checkpoint). The graph's
// static imports are fetched concurrently, and errors still reject.
func TestDynamicImportDoesNotBlockLoop(t *testing.T) {
	const delay = 300 * time.Millisecond
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		maxInFlight = max(maxInFlight, inFlight)
		mu.Unlock()
		defer func() { mu.Lock(); inFlight--; mu.Unlock() }()
		w.Header().Set("Content-Type", "text/javascript")
		switch r.URL.Path {
		case "/root.js":
			time.Sleep(delay)
			w.Write([]byte(`import {a} from './a.js'; import {b} from './b.js'; import {c} from './c.js'; export const v = a + b + c;`))
		case "/a.js", "/b.js", "/c.js":
			time.Sleep(delay)
			w.Write([]byte(`export const ` + r.URL.Path[1:2] + ` = '` + r.URL.Path[1:2] + `';`))
		case "/bad.js":
			time.Sleep(delay)
			w.Write([]byte(`import './missing.js';`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{URL: srv.URL + "/", Loader: netload.NewLoader()})
	t0 := time.Now()
	e.Run(`var log = []; import('/root.js').then(function(m){ log.push(m.v) }, function(e){ log.push('rejected ' + e) });
import('/bad.js').then(function(){ log.push('bad resolved') }, function(e){ log.push('bad rejected') });`)
	if d := time.Since(t0); d >= delay {
		t.Fatalf("import() blocked the script's task for %v", d)
	}
	if !e.WaitJS(5*time.Second, `log.length == 2`) {
		t.Fatalf("imports did not settle: %s", e.ConsoleText())
	}
	e.Expect(`log.sort().join()`, "abc,bad rejected")
	mu.Lock()
	defer mu.Unlock()
	if maxInFlight < 3 {
		t.Errorf("static imports of the dynamically imported module were not fetched concurrently (max in flight %d)", maxInFlight)
	}
	// an already loaded module resolves without a fetch
	e.Run(`log = []; import('/a.js').then(function(m){ log.push(m.a) })`)
	if !e.WaitJS(5*time.Second, `log.length == 1`) {
		t.Fatal("re-import did not settle")
	}
	e.Expect(`log.join()`, "a")
}
