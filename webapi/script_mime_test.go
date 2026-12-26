package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi/webapitest"
)

func TestClassicScriptMIMEBlocking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/img.js":
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, `window.ran.push("img");`)
		case "/aud.js":
			w.Header().Set("Content-Type", "audio/mpeg")
			fmt.Fprint(w, `window.ran.push("aud");`)
		case "/vid.js":
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, `window.ran.push("vid");`)
		case "/csv.js":
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, `window.ran.push("csv");`)
		case "/nosniff.js":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			fmt.Fprint(w, `window.ran.push("nosniff");`)
		case "/plain.js":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, `window.ran.push("plain");`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{
		URL:    srv.URL + "/page",
		Loader: netload.NewLoader(),
	})
	t.Cleanup(e.W.Close)

	e.Run(`
window.ran = [];
window.done = [];
function load(src, tag) {
  var s = document.createElement("script");
  s.src = src;
  s.onload = function() { window.done.push(tag + ":load"); };
  s.onerror = function() { window.done.push(tag + ":error"); };
  document.body.appendChild(s);
}
load("/img.js", "img");
load("/aud.js", "aud");
load("/vid.js", "vid");
load("/csv.js", "csv");
load("/nosniff.js", "nosniff");
load("/plain.js", "plain");
var blobImg = URL.createObjectURL(new Blob(['window.ran.push("blobimg");'], {type: "image/png"}));
load(blobImg, "blobimg");
`)
	if !e.WaitJS(5*time.Second, "window.done.length >= 7") {
		t.Fatalf("timeout: done=%s ran=%s", e.String("window.done.join(',')"), e.String("window.ran.join(',')"))
	}
	if got := e.String("window.ran.join(',')"); got != "plain" {
		t.Fatalf("ran = %q, want %q (done=%s)", got, "plain", e.String("window.done.join(',')"))
	}
}

func TestWorkerNonHTTPClassicMIMEBlocking(t *testing.T) {
	s := newWorkerServer(t, map[string]string{
		"/import-bad.js": js + "\n" + `
var out = [];
for (var u of [
  "data:image/png,self.BAD=1;",
  "data:audio/mpeg,self.BAD=1;",
  "data:video/mp4,self.BAD=1;",
  "data:text/csv,self.BAD=1;",
  URL.createObjectURL(new Blob(["self.BAD=1;"], {type: "image/png"})),
  URL.createObjectURL(new Blob(["self.BAD=1;"], {type: "text/csv"})),
]) {
  try {
    importScripts(u);
    out.push("ok");
  } catch (e) {
    out.push(e.name);
  }
}
importScripts("data:text/plain,self.PLAIN=1;");
postMessage(out.join(",") + "|bad=" + Boolean(self.BAD) + "|plain=" + Boolean(self.PLAIN));
`,
	})
	e := workerEnv(t, s)
	e.Run(`
var log = [];
function tryWorker(u, tag) {
  var w = new Worker(u);
  w.onmessage = function(ev) { log.push(tag + ":msg:" + ev.data); };
  w.onerror = function() { log.push(tag + ":err"); };
}
tryWorker("data:image/png,postMessage('bad')", "data-img");
tryWorker("data:text/csv,postMessage('bad')", "data-csv");
tryWorker(URL.createObjectURL(new Blob(["postMessage('bad')"], {type: "image/png"})), "blob-img");
tryWorker("data:text/plain,postMessage('ok')", "data-plain");
tryWorker("/import-bad.js", "imp");
`)
	if !e.WaitJS(5*time.Second, "log.length >= 5") {
		t.Fatalf("timeout: log=%s console=%s", e.String("log.join(';')"), e.ConsoleText())
	}
	got := e.String("log.slice().sort().join(';')")
	want := "blob-img:err;data-csv:err;data-img:err;data-plain:msg:ok;imp:msg:NetworkError,NetworkError,NetworkError,NetworkError,NetworkError,NetworkError|bad=false|plain=true"
	if got != want {
		t.Fatalf("got:\n  %s\nwant:\n  %s", got, want)
	}
}
