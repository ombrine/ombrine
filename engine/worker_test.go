package engine

import (
	"strings"
	"testing"
	"time"

	"browser/webapi"
)

// Dedicated workers through the real webapi window: workers run on their
// own goroutines and die with their document (webapi/worker.go).

func webWin(d *Doc) *webapi.Window {
	if d.ds == nil {
		return nil
	}
	if w, ok := d.ds.win.(*webWindow); ok {
		return w.Window
	}
	return nil
}

func TestWebWorkerMessagingAndNavigation(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><title>p</title><iframe src="/f"></iframe><script>
addEventListener("unload", function() {}); // not kept in the back/forward cache
var w = new Worker("/w.js");
w.onmessage = function(e) { if (e.data === 1) console.log("worker:" + e.data) };
var mc = new MessageChannel();
mc.port1.onmessage = function(e) { console.log("port:" + e.data) };
w.postMessage("go", [mc.port2]);
</script>`,
		"/f":    `<!doctype html><script>new Worker("/w.js").postMessage("go")</script>`,
		"/w.js": `onmessage = function(e) { if (e.ports[0]) e.ports[0].postMessage("via-port"); var n = 0; setInterval(function() { postMessage(++n) }, 5); };`,
		"/q":    `<!doctype html><title>q</title>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/p") // never idle: the workers post every 5 ms
	tp.waitFor("worker messages", func(d *Doc) bool {
		return len(tp.logs.get("log worker:1")) > 0 && len(tp.logs.get("log port:via-port")) > 0
	})
	var old *webapi.Window
	tp.waitFor("two workers", func(d *Doc) bool {
		old = webWin(d)
		return old != nil && old.LiveWorkers() == 2 // the page's and the frame's
	})
	tp.load(s.URL + "/q") // idle again once the old document's workers are gone
	deadline := time.Now().Add(testTimeout)
	for old.LiveWorkers() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("workers survive navigation: %d", old.LiveWorkers())
		}
		time.Sleep(5 * time.Millisecond)
	}
	var cur *webapi.Window
	tp.do(func(d *Doc) { cur = webWin(d) })
	if cur == nil || cur == old || cur.LiveWorkers() != 0 {
		t.Errorf("new document: window %v, workers %d", cur, cur.LiveWorkers())
	}
	for _, l := range tp.logs.get("") {
		if strings.HasPrefix(l, "error") {
			t.Errorf("console: %s", l)
		}
	}
}

func TestWebWorkerDiesWithPage(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":    `<!doctype html><script>for (var i = 0; i < 3; i++) new Worker("/w.js").onmessage = function(e) { console.log("w:" + e.data) };</script>`,
		"/w.js": `postMessage("up"); for (;;) {}`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	var w *webapi.Window
	tp.waitFor("workers up", func(d *Doc) bool {
		w = webWin(d)
		return len(tp.logs.get("log w:up")) == 3
	})
	tp.Close()
	deadline := time.Now().Add(testTimeout)
	for w.LiveWorkers() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("busy workers survive Page.Close: %d", w.LiveWorkers())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
