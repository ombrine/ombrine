package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Timers set through another same-origin window, and promises that they
// settle across realms.

// frameTimerWait polls the console for a log line starting with prefix.
// It reads only the recorder: a Do on the page loop would run a task, and
// with it microtask checkpoints that could hide a lost one.
func frameTimerWait(tp *testPage, prefix string) bool {
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if len(tp.logs.get("log "+prefix)) > 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// A proxy trap of the parent that read through the frame's realm while
// the parent defined a property on the frame's proxy (a nested entry into
// the frame's runtime) left the frame marked as running script for good:
// every later microtask checkpoint of the frame tree waited for it, so a
// promise resolved by a timer of the frame never settled.
func TestFrameTimerAfterCrossRealmTrap(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><script>
(async function () {
  var ifr = document.createElement('iframe'); document.body.appendChild(ifr);
  var C = ifr.contentWindow, seen = [];
  var p = new C.Proxy({}, {
    defineProperty: function (t, k, d) { seen.push(Object.getPrototypeOf(d) === C.Object.prototype ? 'C' : 'P'); return true; },
    preventExtensions: function (t) { seen.push('x:' + (C.Object.prototype !== Object.prototype)); return false; }
  });
  try { Object.defineProperty(p, 'x', { value: 1, configurable: true }); } catch (e) { console.log('threw ' + e); }
  try { C.Object.defineProperty(p, 'y', { value: 1, configurable: true }); } catch (e) { console.log('threw ' + e); }
  try { Object.preventExtensions(p); } catch (e) { seen.push(e.name); }
  try { Object.freeze(p); } catch (e) { seen.push(e.name); }
  console.log('seen ' + seen.join());
  var log = [];
  for (var i = 0; i < 3; i++) {
    log.push(await new Promise(function (r) { C.setTimeout(function () { r(this === C); }, 10); }));
  }
  log.push(await new Promise(function (r) { setTimeout.call(C, r, 5, 'fwd'); }));
  log.push(await new Promise(function (r) { C.setTimeout.call(window, r, 5, 'fwd2'); }));
  log.push(await new Promise(function (r) { C.queueMicrotask(function () { r('mt'); }); }));
  console.log('done ' + log.join());
})();
</script>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/p")
	if !frameTimerWait(tp, "done ") {
		t.Fatalf("promise settled by a frame timer never resumed; logs %v", tp.logs.get(""))
	}
	if got := strings.Join(tp.logs.get("log done "), ""); got != "true,true,true,fwd,fwd2,mt" {
		t.Errorf("done %q", got)
	}
	if l := tp.logs.get("log threw "); len(l) > 0 {
		t.Errorf("threw: %v", l)
	}
	// (the realm of the descriptor object given to the trap is not checked)
	if got := strings.Join(tp.logs.get("log seen "), ""); len(got) < 4 || got[4:] != "x:true,TypeError,x:true,TypeError" {
		t.Errorf("traps: %s", got)
	}
}

// A timer set with another window's setTimeout belongs to that window's
// document (HTML timer initialization steps): it does not run once that
// document is gone, whether the frame was removed or navigated.
func TestFrameTimerOfGoneDocument(t *testing.T) {
	s := newServer(t, map[string]string{
		"/blank":  `<!doctype html><body>one`,
		"/blank2": `<!doctype html><body>two`,
		"/p": `<!doctype html><body><iframe id=nav src="/blank"></iframe><script>
onload = function () {
  // removed frame
  var f = document.createElement('iframe'); document.body.appendChild(f);
  var R = f.contentWindow;
  R.setTimeout(function () { console.log('ran removed'); }, 30);
  f.remove();
  // navigated frame: a timer of the old document that runs after the new
  // one loaded is wrong (one that runs before the navigation commits, on
  // a slow machine, is not)
  var nav = document.getElementById('nav'), N = nav.contentWindow, loaded = false;
  N.setTimeout(function () { if (loaded) console.log('ran navigated'); }, 400);
  nav.onload = function () {
    loaded = true;
    setTimeout(function () { console.log('waited ' + (nav.contentDocument.body.textContent)); }, 700);
  };
  // the parent's setTimeout called from the frame's realm: the parent's timer
  N.eval('(function (f) { parent.setTimeout(f, 10); })')(function () { console.log('ran parent'); });
  nav.src = '/blank2';
};
</script>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/p")
	if !frameTimerWait(tp, "waited ") {
		t.Fatalf("no navigation; logs %v", tp.logs.get(""))
	}
	if got := strings.Join(tp.logs.get("log waited "), ""); got != "two" {
		t.Errorf("frame document %q", got)
	}
	if !frameTimerWait(tp, "ran parent") {
		t.Errorf("parent timer did not run")
	}
	for _, bad := range []string{"ran removed", "ran navigated"} {
		if l := tp.logs.get("log " + bad); len(l) > 0 {
			t.Errorf("%s: a timer of a gone document ran (logs %v)", bad, tp.logs.get(""))
		}
	}
}

// Many rounds of cross-realm timer promises, with the parent's own timers
// interleaved: none is lost.
func TestFrameTimerRounds(t *testing.T) {
	const rounds = 15
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><body><script>
(async function () {
  var ifr = document.createElement('iframe'); document.body.appendChild(ifr);
  var C = ifr.contentWindow, E = function (s) { return C.eval(s); };
  for (var i = 0; i < ` + fmt.Sprint(rounds) + `; i++) {
    var log = [];
    C.setTimeout(function () { log.push('c'); }, 0);
    setTimeout(function () { log.push('p'); }, 0);
    C.setTimeout(E('(function () { window.tt = (this === window); })'), 0);
    await new Promise(function (r) { C.setTimeout(r, 5); });
    console.log('round ' + i + ' ' + log.sort().join() + ' ' + C.tt);
  }
})();
</script>`,
	})
	tp := newWebPage(t)
	tp.Navigate(s.URL + "/p")
	for i := 0; i < rounds; i++ {
		p := fmt.Sprintf("round %d ", i)
		if !frameTimerWait(tp, p) {
			t.Fatalf("round %d never ended; logs %v", i, tp.logs.get(""))
		}
		if got := strings.Join(tp.logs.get("log "+p), ""); got != "c,p true" {
			t.Errorf("round %d: %q", i, got)
		}
	}
}
