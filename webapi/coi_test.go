package webapi_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/internal/coi"
	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestCrossOriginIsolatedGetter(t *testing.T) {
	e := webapitest.New(t, "<body>", webapitest.Options{URL: "https://example.test/"})
	e.Expect(`crossOriginIsolated`, "false")
	if e.W.CrossOriginIsolated() {
		t.Error("default window is isolated")
	}
	e = webapitest.New(t, "<body>", webapitest.Options{URL: "https://example.test/", Window: webapi.Options{CrossOriginIsolated: true}})
	e.Expect(`crossOriginIsolated`, "true")
	if !e.W.CrossOriginIsolated() {
		t.Error("CrossOriginIsolated() false")
	}
}

// Isolated contexts coarsen high-resolution time to 5 µs (Chromium),
// others to 100 µs.
func TestTimerResolutionIsolated(t *testing.T) {
	for _, iso := range []bool{false, true} {
		e := webapitest.New(t, "<body>", webapitest.Options{URL: "https://example.test/", Window: webapi.Options{CrossOriginIsolated: iso}})
		e.Run(`var seen = [], bad = []; var step = ` + map[bool]string{false: "100", true: "5"}[iso] + `;
function rec(v) { var us = Math.round(v * 1000); if (Math.abs(v * 1000 - us) > 1e-3 || us % step) bad.push(v); seen.push(v) }`)
		for i := 0; i < 400; i++ {
			e.Advance(7 * time.Microsecond)
			e.Run(`rec(performance.now())`)
		}
		e.Expect(`bad.join()`, "")
		e.Expect(`seen.every(function(v, i){ return i == 0 || v >= seen[i-1] })`, "true")
		if iso {
			// 400 reads 7 µs apart over 2.8 ms: hundreds of 5 µs values
			e.Expect(`new Set(seen).size > 100`, "true")
		} else {
			e.Expect(`new Set(seen).size <= 30`, "true")
		}
	}
}

// coiServer serves worker scripts with and without COEP, and an image
// with and without CORP.
func coiServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	js := func(coep string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/javascript")
			if coep != "" {
				w.Header().Set("Cross-Origin-Embedder-Policy", coep)
			}
			w.Write([]byte(`postMessage("iso " + crossOriginIsolated);`))
		}
	}
	mux.HandleFunc("/w-coep.js", js("require-corp"))
	mux.HandleFunc("/w-plain.js", js(""))
	mux.HandleFunc("/imp.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
		w.Write([]byte(`try { importScripts(self.location.origin.replace("127.0.0.1", "localhost") + "/lib.js"); postMessage("imported") } catch (e) { postMessage("import " + e.name) }`))
	})
	mux.HandleFunc("/lib.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		if r.URL.Query().Get("corp") != "" {
			w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		}
		w.Write([]byte(`var lib = 1;`))
	})
	mux.HandleFunc("/so", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Write([]byte(`x`))
	})
	mux.HandleFunc("/none", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`x`)) })
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func coiEnv(t *testing.T, s *httptest.Server, o webapi.Options) *webapitest.Env {
	ld := netload.NewLoader()
	ld.AllowPrivateNetwork = true
	o.MaxWorkers = 4
	e := webapitest.New(t, "<body>", webapitest.Options{URL: s.URL + "/page", Loader: ld, Window: o})
	e.Run(`var log = []`)
	return e
}

func coiWait(t *testing.T, e *webapitest.Env, n int) string {
	t.Helper()
	if !e.WaitJS(5*time.Second, "log.length >= "+strconv.Itoa(n)) {
		t.Fatalf("timeout: log=%s\nconsole=%s", e.String("log.join('\\n')"), e.ConsoleText())
	}
	return e.String("log.join('\\n')")
}

// Dedicated workers inherit the owner's capability (data: workers never
// have it); an owner with COEP refuses a worker without one.
func TestWorkerCrossOriginIsolated(t *testing.T) {
	s := coiServer(t)
	iso := webapi.Options{CrossOriginIsolated: true, EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}}
	e := coiEnv(t, s, iso)
	e.Run(`var w = new Worker("/w-coep.js"); w.onmessage = function(e) { log.push(e.data) }; w.onerror = function() { log.push("error") }`)
	if got := coiWait(t, e, 1); got != "iso true" {
		t.Errorf("isolated owner, COEP worker: %q", got)
	}
	e = coiEnv(t, s, iso)
	e.Run(`var w = new Worker("data:text/javascript,postMessage('iso ' + crossOriginIsolated)"); w.onmessage = function(e) { log.push(e.data) }; w.onerror = function() { log.push("error") }`)
	if got := coiWait(t, e, 1); got != "iso false" {
		t.Errorf("data: worker: %q", got)
	}
	e = coiEnv(t, s, iso)
	e.Run(`var w = new Worker("/w-plain.js"); w.onmessage = function(e) { log.push(e.data) }; w.onerror = function() { log.push("error") }`)
	if got := coiWait(t, e, 1); got != "error" {
		t.Errorf("worker without COEP under require-corp: %q", got)
	}
	e = coiEnv(t, s, webapi.Options{})
	e.Run(`var w = new Worker("/w-plain.js"); w.onmessage = function(e) { log.push(e.data) }; w.onerror = function() { log.push("error") }`)
	if got := coiWait(t, e, 1); got != "iso false" {
		t.Errorf("plain owner: %q", got)
	}
	// importScripts from another origin under the worker's require-corp
	// needs CORP
	e = coiEnv(t, s, iso)
	e.Run(`var w = new Worker("/imp.js"); w.onmessage = function(e) { log.push(e.data) }; w.onerror = function() { log.push("error") }`)
	if got := coiWait(t, e, 1); got != "import NetworkError" {
		t.Errorf("importScripts without CORP: %q", got)
	}
}

// fetch() with mode no-cors: CORP always applies; COEP require-corp
// needs CORP on cross-origin responses.
func TestFetchNoCORSCORP(t *testing.T) {
	s := coiServer(t)
	other := strings.Replace(s.URL, "127.0.0.1", "localhost", 1)
	e := coiEnv(t, s, webapi.Options{})
	e.Run(`function f(u, tag) { fetch(u, {mode: "no-cors"}).then(function(r) { log.push(tag + " " + r.type) }, function(e) { log.push(tag + " " + e.name) }) }
f("` + other + `/so", "so-cross"); f("/so", "so-same"); f("` + other + `/none", "none-cross")`)
	got := coiWait(t, e, 3)
	wantLines(t, got, "so-cross TypeError", "so-same basic", "none-cross opaque")
	e = coiEnv(t, s, webapi.Options{EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderRequireCORP}})
	e.Run(`function f(u, tag) { fetch(u, {mode: "no-cors"}).then(function(r) { log.push(tag + " " + r.type) }, function(e) { log.push(tag + " " + e.name) }) }
f("` + other + `/none", "rc-none"); f("` + other + `/lib.js?corp=1", "rc-corp")`)
	got = coiWait(t, e, 2)
	wantLines(t, got, "rc-none TypeError", "rc-corp opaque")
	e = coiEnv(t, s, webapi.Options{EmbedderPolicy: coi.EmbedderPolicy{Value: coi.EmbedderCredentialless}})
	e.Run(`function f(u, tag) { fetch(u, {mode: "no-cors"}).then(function(r) { log.push(tag + " " + r.type) }, function(e) { log.push(tag + " " + e.name) }) }
f("` + other + `/none", "cl-none")`)
	got = coiWait(t, e, 1)
	wantLines(t, got, "cl-none opaque")
}
