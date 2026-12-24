package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/profile"
)

// External requests (external.go): URLs handed over by a second launch
// open in new tabs; QuitAll ends the run as Ctrl+Q does.
func TestExternalOpenAndQuit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<title>"+r.URL.Path[1:]+"</title>x")
	}))
	defer srv.Close()
	h := startTabs(t, Config{Home: srv.URL + "/home", Profile: profile.OpenInMemory()}, false)
	h.waitFor("home", func() bool { return len(h.b.tabs) == 1 })
	if !OpenExternal([]string{srv.URL + "/handed", "javascript:alert(1)"}) {
		t.Fatal("OpenExternal: no browser running")
	}
	h.waitFor("handed-over tabs", func() bool {
		return len(h.b.tabs) == 3 && h.b.tabs[1].url != "" && h.b.tabs[2].url != ""
	})
	var urls []string
	h.on(func() {
		for _, tb := range h.b.tabs {
			urls = append(urls, tb.url)
		}
	})
	if urls[1] != srv.URL+"/handed" {
		t.Errorf("tab URLs %q", urls)
	}
	for _, u := range urls {
		if len(u) >= 11 && u[:11] == "javascript:" {
			t.Errorf("a javascript: URL was opened: %q", urls)
		}
	}
	if !QuitAll() {
		t.Fatal("QuitAll: no browser running")
	}
	select {
	case err := <-h.done:
		h.done <- err // for the harness's own stop
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("QuitAll did not end the run")
	}
}
