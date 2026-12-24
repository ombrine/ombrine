package webapi_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jsrt "browser/js"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// Regression tests for docs/security-status.md top 9: native work started by one
// host call must either finish quickly or stop soon after the script is
// interrupted (Stop, time limit, close).

const deepSetup = `var root=document.createElement('div');document.body.appendChild(root);var leaf=root;var S500='<div>'.repeat(500);for(let k=0;k<DEPTH/500;k++){leaf.innerHTML=S500;while(leaf.firstElementChild)leaf=leaf.firstElementChild;}`

func hostEnv(t *testing.T, setup string) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{Window: webapi.Options{TimeLimit: 60 * time.Second}})
	if err := e.EvalErr(setup); err != nil {
		t.Fatalf("setup: %v", err)
	}
	return e
}

// Host calls that used to take seconds to minutes on hostile input and
// are now linear: they must finish quickly.
func TestHostCallsFast(t *testing.T) {
	if testing.Short() {
		t.Skip("large inputs")
	}
	cases := []struct{ name, setup, op string }{
		// 12 s before (ancestor filter and tree scope walks per element)
		{"getComputedStyle deep", "var DEPTH=20000;" + deepSetup, `getComputedStyle(leaf).color`},
		// minutes before (contains() per node, recursion per level)
		{"range clone deep", "var DEPTH=50000;" + deepSetup, `var rg=document.createRange();rg.setStart(document.body,0);rg.setEnd(leaf,0);rg.cloneContents().childNodes.length`},
		{"range extract deep", "var DEPTH=50000;" + deepSetup, `var rg=document.createRange();rg.setStart(document.body,0);rg.setEnd(leaf,0);rg.extractContents().childNodes.length`},
		{"range wide", `for(let i=0;i<100000;i++){let d=document.createElement('div');d.textContent='x';document.body.appendChild(d)}`,
			`var rg=document.createRange();rg.selectNodeContents(document.body);rg.toString().length+rg.cloneContents().childNodes.length`},
		// 25 s before (string concatenation per merged node)
		{"normalize", `var d=document.createElement('div');for(let i=0;i<200000;i++)d.appendChild(document.createTextNode('ab'));document.body.appendChild(d);`,
			`document.body.normalize();d.childNodes.length`},
	}
	for _, c := range cases {
		e := hostEnv(t, c.setup)
		start := time.Now()
		if err := e.EvalErr(c.op); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s took %v", c.name, d)
		}
		e.W.Close()
	}
}

// Host calls whose cost is inherently large stop within ~200 ms of an
// interrupt and terminate the script.
func TestHostCallsInterruptible(t *testing.T) {
	if testing.Short() {
		t.Skip("large inputs")
	}
	canvas := `var cv=document.createElement('canvas');cv.width=2000;cv.height=2000;var ctx=cv.getContext('2d');ctx.beginPath();for(let i=0;i<1000000;i++)ctx.lineTo((i*7919)%2000,(i*104729)%2000);`
	wide := `for(let i=0;i<60000;i++){let d=document.createElement('div');d.className='c'+(i%50);document.body.appendChild(d)}`
	cases := []struct{ name, setup, op string }{
		{"querySelectorAll :has", wide, `document.querySelectorAll('body:has(div ~ div ~ div) div:has(~ div ~ div)').length`},
		{"querySelectorAll nth-of", wide, `document.querySelectorAll(':nth-last-child(n of div:not(:nth-child(2n of div)))').length`},
		{"getComputedStyle :has rules", wide + `var st=document.createElement('style');var css='';for(let i=0;i<500;i++)css+='div:has(~ .zz'+i+'){color:red}';st.textContent=css;document.head.appendChild(st);`,
			`getComputedStyle(document.body.firstChild).color`},
		{"canvas fill", canvas, `ctx.fill();'ok'`},
		{"canvas stroke", canvas, `ctx.lineWidth=5;ctx.stroke();'ok'`},
	}
	for _, c := range cases {
		e := hostEnv(t, c.setup)
		var flip atomic.Int64
		timer := time.AfterFunc(150*time.Millisecond, func() {
			flip.Store(time.Now().UnixNano())
			e.W.Interrupt("test interrupt")
		})
		_, err := e.W.Eval(c.op)
		end := time.Now()
		timer.Stop()
		at := time.Unix(0, flip.Load())
		if flip.Load() == 0 {
			t.Logf("%s finished before the interrupt (%v)", c.name, err)
			e.W.Close()
			continue
		}
		if !jsrt.IsInterrupted(err) {
			t.Errorf("%s: err = %v, want termination", c.name, err)
		}
		if lat := end.Sub(at); lat > 300*time.Millisecond {
			t.Errorf("%s: stopped %v after the interrupt", c.name, lat)
		}
		if err != nil && !strings.Contains(err.Error(), "test interrupt") {
			t.Errorf("%s: %v", c.name, err)
		}
		e.W.Close()
	}
}
