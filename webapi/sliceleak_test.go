package webapi_test

import (
	"runtime"
	"testing"
	"time"
	"weak"

	jsrt "browser/js"
	"browser/webapi/webapitest"
)

// sliceLeakCase is a registration that script can undo on a long-lived
// holder (the body, the window, a process-wide registry). Its prelude
// defines, in the page:
//
//	mk()       registers a new entry and returns the object to watch
//	rm(o)      undoes the registration of o
//	addFill()  registers a filler entry that stays registered
//	clearFill() undoes the fillers
type sliceLeakCase struct {
	name    string
	env     func(t *testing.T) *webapitest.Env
	prelude string
}

// sliceLeakCommon gives every prelude a callback factory whose functions
// close over nothing but the global scope, and the filler list F.
const sliceLeakCommon = `
function cbf() { return function() {} }
var F = [], tgt = null;
`

// TestUnregisteredCollectable: whatever script unregisters (first,
// middle, last or only entry) becomes garbage while the holder lives on.
// Removing an element with append(s[:i:i], s[i+1:]...), or by reslicing,
// left the removed pointer in the backing array: a disconnected observer,
// a removed listener, a released lock or a terminated worker stayed
// reachable for as long as the window (or, for process-wide registries,
// the process) lived, and with it everything its callback closed over.
func TestUnregisteredCollectable(t *testing.T) {
	plain := func(url string) func(t *testing.T) *webapitest.Env {
		return func(t *testing.T) *webapitest.Env {
			e := webapitest.New(t, "<!doctype html><body><div id=d></div></body>", webapitest.Options{URL: url})
			t.Cleanup(e.W.Close)
			return e
		}
	}
	observer := func(ctor, observe, rm string) string {
		return `
function mk() { var o = new ` + ctor + `(cbf()); o.observe(` + observe + `); return o }
function rm(o) { o.` + rm + ` }
function addFill() { F.push(mk()) }
function clearFill() { F.forEach(o => o.disconnect()); F = [] }`
	}
	cases := []sliceLeakCase{
		{"EventListener/body", plain("http://a.test/"), `
function mk() { var f = cbf(); document.body.addEventListener('x', f); return f }
function rm(f) { document.body.removeEventListener('x', f) }
function addFill() { F.push(mk()) }
function clearFill() { F.forEach(rm); F = [] }`},
		{"EventListener/window-once", plain("http://a.test/"), `
function mk() { var f = cbf(); addEventListener('x', f, {once: true}); return f }
function rm(f) { dispatchEvent(new Event('x')) }
function addFill() { var f = cbf(); addEventListener('x', f); F.push(f) }
function clearFill() { F.forEach(f => removeEventListener('x', f)); F = [] }`},
		{"MutationObserver/disconnect", plain("http://a.test/"),
			observer("MutationObserver", "document.body, {attributes: true}", "disconnect()")},
		{"ResizeObserver/disconnect", plain("http://a.test/"),
			observer("ResizeObserver", "document.body", "disconnect()")},
		{"ResizeObserver/unobserve", plain("http://a.test/"),
			observer("ResizeObserver", "document.body", "unobserve(document.body)")},
		{"IntersectionObserver/disconnect", plain("http://a.test/"),
			observer("IntersectionObserver", "document.body", "disconnect()")},
		{"IntersectionObserver/unobserve", plain("http://a.test/"),
			observer("IntersectionObserver", "document.body", "unobserve(document.body)")},
		{"PerformanceObserver/disconnect", plain("http://a.test/"),
			observer("PerformanceObserver", "{type: 'mark'}", "disconnect()")},
		{"MessagePort/close", plain("http://a.test/"), `
var peers = [];
function mk() { var m = new MessageChannel(); m.port1.onmessage = cbf(); peers.push(m.port2); return m.port1 }
function rm(p) { p.close() }
function addFill() { F.push(mk()) }
function clearFill() { F.forEach(rm); F = []; peers = [] }`},
		{"BroadcastChannel/close", plain("http://a.test/"), `
function mk() { var c = new BroadcastChannel('sliceleak'); c.onmessage = cbf(); return c }
function rm(c) { c.close() }
function addFill() { F.push(mk()) }
function clearFill() { F.forEach(rm); F = [] }`},
		{"WebLocks/release", plain("https://sliceleak-locks.test/"), `
var R = [], n = 0;
function mk() { var f = cbf(); navigator.locks.request('t' + n++, f); return f }
function rm(f) {} // released when its callback returns
function addFill() { navigator.locks.request('f' + n++, () => new Promise(r => R.push(r))) }
function clearFill() { R.forEach(r => r()); R = [] }`},
		{"Worker/terminate", func(t *testing.T) *webapitest.Env {
			s := newWorkerServer(t, map[string]string{"/w.js": js + "\nonmessage = function() {}"})
			return workerEnv(t, s)
		}, `
function mk() { return new Worker('/w.js') }
function rm(w) { w.terminate() }
function addFill() { F.push(mk()) }
function clearFill() { F.forEach(rm); F = [] }`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := c.env(t)
			e.Run(sliceLeakCommon + c.prelude)
			for _, pos := range []string{"only", "first", "middle", "last"} {
				t.Run(pos, func(t *testing.T) {
					switch pos {
					case "first":
						e.Run(`tgt = mk(); addFill(); addFill()`)
					case "middle":
						e.Run(`addFill(); tgt = mk(); addFill()`)
					case "last":
						e.Run(`addFill(); addFill(); tgt = mk()`)
					default:
						e.Run(`tgt = mk()`)
					}
					e.RunTasks()
					wp := weakJS(t, e, "tgt")
					e.Run(`rm(tgt); tgt = null`)
					e.RunTasks()
					if !collectedJS(e, wp) {
						t.Errorf("%s: unregistered entry still reachable", pos)
					}
					e.Run(`clearFill()`)
					e.RunTasks()
				})
			}
		})
	}
}

func weakJS(t *testing.T, e *webapitest.Env, expr string) weak.Pointer[jsrt.Object] {
	t.Helper()
	o := e.Eval(expr).Object()
	if o == nil {
		t.Fatalf("%s is not an object", expr)
	}
	return weak.Make(o)
}

// collectedJS runs the collector (and the page's tasks: a worker's
// teardown completes on its own goroutine) until wp is cleared.
func collectedJS(e *webapitest.Env, wp weak.Pointer[jsrt.Object]) bool {
	for i := 0; i < 100; i++ {
		runtime.GC()
		if wp.Value() == nil {
			return true
		}
		e.RunTasks()
		time.Sleep(time.Duration(min(i, 10)) * time.Millisecond)
	}
	return false
}

// Observers leave the notify list when they observe nothing any more;
// observing again gives them their old place (creation order), so the
// callback order does not depend on how often they were disconnected.
func TestMutationObserverOrderAfterDisconnect(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{})
	t.Cleanup(e.W.Close)
	e.Run(`var log = [];
var a = new MutationObserver(() => log.push('a')), b = new MutationObserver(() => log.push('b'));
b.observe(document.body, {attributes: true});
a.observe(document.body, {attributes: true});
a.disconnect();
document.body.setAttribute('x', '1');`)
	e.RunTasks()
	e.Run(`a.observe(document.body, {attributes: true}); b.disconnect(); b.observe(document.body, {attributes: true});
document.body.setAttribute('x', '2');`)
	e.RunTasks()
	e.Expect(`log.join()`, "b,a,b")
}
