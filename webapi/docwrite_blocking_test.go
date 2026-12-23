package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// document.open() then document.write of parser-blocking scripts: each is
// fetched while the event loop waits inside document.write. The wait now
// ends at the script time limit (and at Stop), as a synchronous XHR's
// does; it used to run every fetch to completion (6 slow scripts of 1.5 s
// under a 1 s limit: 9 s).
func TestDocumentWriteBlockingScriptTimeLimit(t *testing.T) {
	const delay = 1500 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, "window.ran = (window.ran || 0) + 1;")
	}))
	defer srv.Close()
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: srv.URL + "/page", Window: webapi.Options{TimeLimit: 500 * time.Millisecond}})
	e.Host.T = nil
	start := time.Now()
	err := e.EvalErr(`document.open(); var s = ''; for (var i = 0; i < 4; i++) s += '<script src="/slow' + i + '.js"><\/script>'; document.write(s); 'returned'`)
	took := time.Since(start)
	if err == nil || took > 1200*time.Millisecond {
		t.Errorf("document.write of 4 slow scripts under a 500 ms limit: %v, err %v", took, err)
	}
	e.W.Close()
}
