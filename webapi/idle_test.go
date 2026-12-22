package webapi_test

import (
	"testing"
	"time"
)

// requestIdleCallback with a host that runs idle periods.
func TestIdleCallbackPeriodsAndTimeout(t *testing.T) {
	e := newEnv(t, ``)
	e.W.SetIdleDriven()
	e.Run(`var log = [];
	requestIdleCallback(function(d){ log.push('a:' + d.didTimeout + ':' + (d.timeRemaining() > 20)) });
	requestIdleCallback(function(d){ log.push('t:' + d.didTimeout + ':' + d.timeRemaining()) }, {timeout: 100});
	var c = requestIdleCallback(function(){ log.push('cancelled') });
	cancelIdleCallback(c);`)
	// busy: no idle period for 150 ms; the timeout fires
	e.Advance(150 * time.Millisecond)
	e.Expect(`log.join()`, "t:true:0")
	if !e.W.HasIdleCallbacks() {
		t.Fatal("the callback without timeout should still be pending")
	}
	e.W.RunIdleCallbacks(e.Clock.Add(40 * time.Millisecond))
	e.Expect(`log.join()`, "t:true:0,a:false:true")
	if e.W.HasIdleCallbacks() {
		t.Error("no idle callbacks expected")
	}
	// callbacks requested during a period wait for the next one; an
	// expired deadline runs nothing
	e.Run(`log = []; requestIdleCallback(function(){ log.push('x'); requestIdleCallback(function(){ log.push('y') }) })`)
	e.W.RunIdleCallbacks(e.Clock)
	e.Expect(`log.join()`, "")
	e.W.RunIdleCallbacks(e.Clock.Add(10 * time.Millisecond))
	e.Expect(`log.join()`, "x")
	e.W.RunIdleCallbacks(e.Clock.Add(10 * time.Millisecond))
	e.Expect(`log.join()`, "x,y")
	noErrors(t, e)
}
