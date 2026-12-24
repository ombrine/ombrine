package webapi_test

import (
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/dom"
	jsrt "browser/js"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// RES-03 residual: every script entry point that parses HTML stops soon
// after an interrupt (Stop, the time limit), and an interrupted fragment
// parse leaves the tree as it was.
func TestParseEntryPointsInterruptible(t *testing.T) {
	if testing.Short() {
		t.Skip("large inputs")
	}
	setup := `var M='<p class=a>text <b>bold</b></p>'.repeat(600000);var old=document.createElement('div');old.id='old';document.body.appendChild(old);`
	cases := []struct{ name, op string }{
		{"innerHTML", `document.body.innerHTML=M`},
		{"outerHTML", `old.outerHTML=M`},
		{"insertAdjacentHTML", `old.insertAdjacentHTML('beforeend',M)`},
		{"setHTMLUnsafe", `old.setHTMLUnsafe(M)`},
		{"createContextualFragment", `var r=document.createRange();r.selectNode(old);r.createContextualFragment(M)`},
		{"DOMParser", `new DOMParser().parseFromString(M,'text/html')`},
		{"parseHTMLUnsafe", `Document.parseHTMLUnsafe(M)`},
		{"document.write", `document.open();document.write(M)`},
	}
	for _, c := range cases {
		e := hostEnv(t, setup)
		var flip atomic.Int64
		timer := time.AfterFunc(150*time.Millisecond, func() {
			flip.Store(time.Now().UnixNano())
			e.W.Interrupt("test interrupt")
		})
		_, err := e.W.Eval(c.op)
		end := time.Now()
		timer.Stop()
		if flip.Load() == 0 {
			t.Logf("%s finished before the interrupt (%v)", c.name, err)
			e.W.Close()
			continue
		}
		if !jsrt.IsInterrupted(err) {
			t.Errorf("%s: err = %v, want termination", c.name, err)
		}
		if lat := end.Sub(time.Unix(0, flip.Load())); lat > 300*time.Millisecond {
			// past the fast bound (a loaded machine, the race detector):
			// the parse must still have stopped long before it would
			// have finished (hostinterrupt_test.go)
			const refCap = 6 * time.Second
			if full := uninterruptedCost(t, setup, c.op, refCap); lat > full/2 {
				t.Errorf("%s: stopped %v after the interrupt; uninterrupted it runs %v (capped at %v)", c.name, lat, full, refCap)
			}
		}
		if c.name != "document.write" {
			// the old tree is untouched (abort before inserting)
			if got := e.String(`String(!!document.getElementById('old')&&old.parentNode===document.body&&old.childNodes.length===0&&document.body.childNodes.length)`); got != "1" {
				t.Errorf("%s: tree after the interrupted parse: %s", c.name, got)
			}
		}
		e.W.Close()
	}
}

// domBudgetEnv is a window whose document has a small DOM budget.
func domBudgetEnv(t *testing.T, nodes, weight int64) (*webapitest.Env, *dom.Budget) {
	t.Helper()
	b := dom.NewBudget()
	b.SetLimits(weight, nodes)
	t.Cleanup(b.Close)
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{DOMBudget: b, Window: webapi.Options{TimeLimit: 30 * time.Second}})
	t.Cleanup(e.W.Close)
	return e, b
}

// RES-01: script that grows the DOM past the page budget is terminated
// (uncatchable, like the JS heap limit), and the page keeps working.
func TestDOMBudgetTerminatesScript(t *testing.T) {
	cases := []struct{ name, op string }{
		{"createElement loop", `try{for(;;)document.body.appendChild(document.createElement('div'))}catch(e){'caught'}`},
		{"innerHTML", `document.body.innerHTML='<i></i>'.repeat(500000)`},
		{"detached trees kept", `var keep=[];for(;;){let d=document.createElement('div');d.innerHTML='<i></i>'.repeat(1000);keep.push(d)}`},
		{"cloneNode", `var s=document.createElement('div');s.innerHTML='<i></i>'.repeat(20000);var k=[];for(;;)k.push(s.cloneNode(true))`},
		{"text bytes", `var big='x'.repeat(1<<20);for(let i=0;;i++)document.body.appendChild(document.createTextNode(big+i))`}, // (distinct strings: a shared one is counted once)
		{"attribute bytes", `var big='x'.repeat(1<<20);for(let i=0;;i++){let d=document.createElement('div');d.setAttribute('data-x',big+i);document.body.appendChild(d)}`},
	}
	for _, c := range cases {
		e, b := domBudgetEnv(t, 100000, 64<<20)
		start := time.Now()
		_, err := e.W.Eval(c.op)
		if !jsrt.IsInterrupted(err) || !strings.Contains(err.Error(), "DOM size limit") {
			t.Errorf("%s: err = %v, want the DOM budget termination", c.name, err)
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%s: took %v", c.name, d)
		}
		w, n := b.Usage()
		t.Logf("%s: stopped after %v at weight %d MB, %d nodes", c.name, time.Since(start).Round(time.Millisecond), w>>20, n)
		if n > 300000 || w > 256<<20 {
			t.Errorf("%s: budget overshoot: weight %d nodes %d", c.name, w, n)
		}
		// the page still runs script afterwards
		if got := e.String(`String(1+1)`); got != "2" {
			t.Errorf("%s: page unusable afterwards: %s", c.name, got)
		}
		// once script lets go of the nodes, the budget recovers
		e.Eval(`keep=null;k=null;s=null;0`) // (no DOM call: any charge would terminate it)
		body := e.Doc.Body()
		for body.FirstChild != nil {
			body.RemoveChild(body.FirstChild)
		}
		runtime.GC() // Recount(true) is rate-limited process-wide; collect dropped nodes for this test
		b.Recount(false)
		if got := e.String(`document.body.appendChild(document.createElement('p'));'ok'`); got != "ok" || b.Exceeded() {
			w, n := b.Usage()
			t.Errorf("%s: budget not recovered: %s, weight %d nodes %d", c.name, got, w, n)
		}
	}
}
