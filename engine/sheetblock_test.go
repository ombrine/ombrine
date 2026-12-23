package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Only style sheets created by the document's parser whose media matches
// block parser scripts and rendering (HTML "contributes a script-blocking
// style sheet", "implicitly potentially render-blocking"): a media=print
// sheet (the media=print onload async-CSS idiom) and a script-inserted
// sheet do not hold back the inline scripts after them, nor the first
// paint; a matching parser-inserted sheet still does.
func TestSheetBlockingScriptsAndRender(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/print", "/dyn":
			w.Header().Set("Content-Type", "text/html")
			link := `<link rel=stylesheet href="/slow.css?print" media=print>`
			if r.URL.Path == "/dyn" {
				link = `<script>var l=document.createElement('link');l.rel='stylesheet';l.href='/slow.css?dyn';document.head.appendChild(l)</script>`
			}
			w.Write([]byte(`<!doctype html><head>` + link + `</head><body><p id=p>x</p>
<script>console.log('ran ' + getComputedStyle(document.getElementById('p')).color)</script></body>`))
		case "/match":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><head><link rel=stylesheet href="/fast.css"></head><body><p id=p>x</p>
<script>console.log('ran ' + getComputedStyle(document.getElementById('p')).color)</script></body>`))
		case "/slow.css":
			select {
			case <-release:
			case <-time.After(20 * time.Second):
			}
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("p { color: rgb(1, 2, 3) }"))
		case "/fast.css":
			time.Sleep(300 * time.Millisecond)
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte("p { color: rgb(4, 5, 6) }"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	for _, path := range []string{"/print", "/dyn"} {
		tp := newWebPage(t)
		tp.Navigate(srv.URL + path)
		// the inline script runs while the sheet is still on the network
		tp.waitFor(path+": inline script", func(*Doc) bool { return len(tp.logs.get("log ran")) > 0 })
		if got := tp.logs.get("log ran ")[0]; got != "rgb(0, 0, 0)" {
			t.Errorf("%s: %q", path, got)
		}
		tp.waitFor(path+": not render-blocked", func(d *Doc) bool { return d.ds.parseDone && !d.ds.renderBlocked() })
		tp.Close()
	}
	// a matching parser-inserted sheet still blocks the script
	tp := newWebPage(t)
	tp.load(srv.URL + "/match")
	if got := strings.Join(tp.logs.get("log ran "), "|"); got != "rgb(4, 5, 6)" {
		t.Errorf("/match: %q", got)
	}
}
