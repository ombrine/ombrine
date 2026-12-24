package webapi_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// Background timer throttling (timerthrottle.go) on the virtual clock.
// The clock starts on a whole second (2025-01-01 00:00:00 UTC), so
// Date.now() - 1735689600000 is the milliseconds since the start.

// throttleEnv returns an environment whose timer callbacks cost nothing
// for the CPU budget, advanced to 0.3 s.
func throttleEnv(t *testing.T, opts ...webapitest.Options) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<body>", opts...)
	e.W.SetThrottleCostClockForTest(func() time.Time { return e.Clock })
	e.Advance(300 * time.Millisecond)
	e.Run(`var runs = []; function rec(tag){ runs.push((tag ? tag + "@" : "") + (Date.now() - 1735689600000)) }`)
	return e
}

func runsOf(e *webapitest.Env) []string {
	s := e.String(`runs.join()`)
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func msList(r []string) []int {
	out := make([]int, 0, len(r))
	for _, s := range r {
		if i := strings.LastIndexByte(s, '@'); i >= 0 {
			s = s[i+1:]
		}
		n, _ := strconv.Atoi(s)
		out = append(out, n)
	}
	return out
}

func TestTimerThrottleVisibleUnchanged(t *testing.T) {
	e := throttleEnv(t)
	e.Run(`setInterval(function(){ rec() }, 100); setTimeout(function(){ rec("t") }, 250)`)
	e.Advance(time.Second)
	if got, want := strings.Join(runsOf(e), ","), "400,500,t@550,600,700,800,900,1000,1100,1200,1300"; got != want {
		t.Errorf("visible runs %s, want %s", got, want)
	}
	if m := e.W.TimerThrottling(); m != "" {
		t.Errorf("visible page throttled: %q", m)
	}
	// a setTimeout(0) chain: 4 ms clamp from nesting level 5, as before
	e.Run(`runs = []; var n = 0; function g(){ rec(); if (++n < 8) setTimeout(g, 0) } setTimeout(g, 0)`)
	e.Advance(30 * time.Millisecond)
	if got, want := strings.Join(runsOf(e), ","), "1300,1300,1300,1300,1300,1304,1308,1312"; got != want {
		t.Errorf("setTimeout(0) chain %s, want %s", got, want)
	}
}

func TestTimerThrottleBasicAlignment(t *testing.T) {
	e := throttleEnv(t)
	e.W.SetHidden(true)
	if m := e.W.TimerThrottling(); m != "basic" {
		t.Fatalf("hidden page throttling %q, want basic", m)
	}
	e.Run(`setInterval(function(){ rec() }, 100)`)
	e.Advance(5 * time.Second)
	if got, want := strings.Join(runsOf(e), ","), "1000,2000,3000,4000,5000"; got != want {
		t.Errorf("hidden setInterval(100) ran at %s, want %s", got, want)
	}
}

func TestTimerThrottleOrderAndImmediate(t *testing.T) {
	e := throttleEnv(t)
	e.W.SetHidden(true)
	e.Run(`setTimeout(function(){ rec("a") }, 300); setTimeout(function(){ rec("b") }, 200);
setTimeout(function(){ rec("c") }, 650); setTimeout(function(){ rec("d") }, 0)`)
	e.Advance(time.Millisecond)
	if got := strings.Join(runsOf(e), ","); got != "d@300" {
		t.Errorf("zero-delay timer in a hidden page: %q, want d@300 (not throttled)", got)
	}
	e.Advance(time.Second)
	if got, want := strings.Join(runsOf(e), ","), "d@300,b@1000,a@1000,c@1000"; got != want {
		t.Errorf("order %s, want %s", got, want)
	}
	// a setTimeout(0) chain: five immediate timers, then the clamped
	// (nesting level 6) ones wait for wake-ups
	e.Run(`runs = []; var n = 0; function g(){ rec(); if (++n < 8) setTimeout(g, 0) } setTimeout(g, 0)`)
	e.Advance(10 * time.Millisecond)
	if got, want := strings.Join(runsOf(e), ","), "1301,1301,1301,1301,1301"; got != want {
		t.Errorf("hidden setTimeout(0) chain %s, want %s", got, want)
	}
	e.Advance(3 * time.Second)
	if got, want := strings.Join(runsOf(e), ","), "1301,1301,1301,1301,1301,2000,3000,4000"; got != want {
		t.Errorf("hidden setTimeout(0) chain %s, want %s", got, want)
	}
}

// After the grace period (1 min for a page loaded when hidden), chained
// timers wake once a minute; a visible page runs due timers at once.
func TestTimerThrottleIntensiveAndFlush(t *testing.T) {
	e := throttleEnv(t)
	e.W.SetHidden(true)
	e.Run(`function f(){ rec(); setTimeout(f, 1000) } setTimeout(f, 1000)`)
	e.Advance(10 * time.Minute) // to 600.3 s
	ms := msList(runsOf(e))
	n := 0
	var late []int
	for _, v := range ms {
		if v <= 60000 {
			n++
		} else {
			late = append(late, v)
		}
	}
	if n != 59 { // 2 s .. 60 s (the first timer, due at 1.3 s, waits for 2 s)
		t.Errorf("%d runs in the first minute, want 59 (one a second)", n)
	}
	want := []int{61000, 120000, 180000, 240000, 300000, 360000, 420000, 480000, 540000, 600000}
	if !intsEqual(late, want) {
		t.Errorf("runs after the grace period %v, want %v", late, want)
	}
	if m := e.W.TimerThrottling(); m != "intensive" {
		t.Errorf("throttling %q, want intensive", m)
	}
	// unchained timers keep the 1 s wake-ups
	e.Run(`runs = []; setTimeout(function(){ rec("u") }, 100)`)
	e.Advance(time.Second)
	if got := strings.Join(runsOf(e), ","); got != "u@601000" {
		t.Errorf("unchained timer in intensive mode: %q, want u@601000", got)
	}
	// the chain is held until 660 s; showing the page runs it at once
	e.Advance(29 * time.Second) // 630.3 s
	e.Run(`runs = []`)
	e.W.SetHidden(false)
	e.Advance(time.Millisecond)
	if got := strings.Join(runsOf(e), ","); got != "630300" {
		t.Errorf("due timer after showing the page: %q, want 630300", got)
	}
	e.Advance(2 * time.Second)
	if got := len(runsOf(e)); got != 3 {
		t.Errorf("%d runs in 2 s after showing, want 3 (%v)", got, runsOf(e))
	}
}

func intsEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A document created hidden (a background tab) is hidden without an
// event, and gets the 5 minute grace of a page still loading.
func TestTimerThrottleInitiallyHidden(t *testing.T) {
	e := throttleEnv(t, webapitest.Options{Window: webapi.Options{Hidden: true}})
	e.Expect(`document.visibilityState`, "hidden")
	e.Expect(`document.hidden`, "true")
	e.Run(`function f(){ rec(); setTimeout(f, 1000) } setTimeout(f, 1000)`)
	e.Advance(4*time.Minute + 30*time.Second)
	if m := e.W.TimerThrottling(); m != "budget" {
		t.Errorf("throttling at 4.5 min %q, want budget (no intensive yet)", m)
	}
	e.Advance(2 * time.Minute)
	if m := e.W.TimerThrottling(); m != "intensive" {
		t.Errorf("throttling at 6.5 min %q, want intensive", m)
	}
	var late []int
	for _, v := range msList(runsOf(e)) {
		if v >= 300000 {
			late = append(late, v)
		}
	}
	// hidden at 0 s: intensive from 300 s, the first wake-up then on a
	// whole second, the next on the minute
	if want := []int{300000, 360000}; !intsEqual(late, want) {
		t.Errorf("runs from 5 min %v, want %v", late, want)
	}
}

// The CPU budget: from 10 s after hiding, timer callbacks cost their
// run time; the budget regains 1% of the elapsed time.
func TestTimerThrottleCPUBudget(t *testing.T) {
	e := throttleEnv(t)
	cost := e.Clock
	e.W.SetThrottleCostClockForTest(func() time.Time {
		cost = cost.Add(25 * time.Millisecond) // each callback: 25 ms
		return cost
	})
	e.W.SetHidden(true)
	e.Run(`var count = 0; function u(){ count++; rec() }`)
	at := map[int]int{}
	for s := 0; s < 200; s++ {
		e.Run(`setTimeout(u, 100)`) // unchained: no intensive throttling
		e.Advance(time.Second)
		at[s] = atoiJS(e, `count`)
	}
	if at[9] != 10 {
		t.Errorf("%d runs in the first 10 s, want 10 (no budget yet)", at[9])
	}
	// 1 s initial budget, -15 ms net a second (a 25 ms run a second,
	// the budget regains 10 ms) until about 78 s, then one 25 ms run per
	// 2.5 s
	if n := at[199] - at[100]; n < 35 || n > 45 {
		t.Errorf("%d runs between 100 s and 200 s, want about 40", n)
	}
	if b := e.W.ThrottleBudgetForTest(); b < -50*time.Millisecond {
		t.Errorf("budget %v", b)
	}
	if m := e.W.TimerThrottling(); m != "intensive" {
		t.Errorf("throttling %q", m)
	}
	// visible: everything due runs
	e.W.SetHidden(false)
	e.Advance(time.Millisecond)
	if n := atoiJS(e, `count`); n != 200 {
		t.Errorf("%d runs after showing the page, want 200", n)
	}
}

// Sound within the last 30 s: no throttling at all.
func TestTimerThrottleAudible(t *testing.T) {
	e := throttleEnv(t)
	var audible time.Time
	e.W.SetThrottleActivityForTest(func() (time.Time, bool) { return audible, false })
	audible = e.Clock
	e.W.SetHidden(true)
	e.Run(`setInterval(function(){ rec() }, 100)`)
	for i := 0; i < 10; i++ {
		audible = e.Clock // playing
		e.Advance(100 * time.Millisecond)
	}
	if n := len(runsOf(e)); n != 10 {
		t.Errorf("%d runs in 1 s while audible, want 10: %v", n, runsOf(e))
	}
	if m := e.W.TimerThrottling(); m != "" {
		t.Errorf("audible page throttled: %q", m)
	}
	e.Advance(29 * time.Second)
	if m := e.W.TimerThrottling(); m != "" {
		t.Errorf("throttled 29 s after sound: %q", m)
	}
	// throttled again 30 s after the sound: hidden for more than 10 s,
	// the CPU budget applies at once; intensive throttling from the
	// grace period after hiding
	e.Advance(2 * time.Second)
	if m := e.W.TimerThrottling(); m != "budget" {
		t.Errorf("31 s after sound: %q, want budget", m)
	}
	e.Advance(30 * time.Second)
	if m := e.W.TimerThrottling(); m != "intensive" {
		t.Errorf("62 s after hiding: %q, want intensive", m)
	}
}

// A page that opted out (WebRTC, capture) keeps the basic level.
func TestTimerThrottleOptedOut(t *testing.T) {
	e := throttleEnv(t)
	e.W.SetThrottleActivityForTest(func() (time.Time, bool) { return time.Time{}, true })
	e.W.SetHidden(true)
	e.Run(`function f(){ rec(); setTimeout(f, 1000) } setTimeout(f, 1000)`)
	e.Advance(10 * time.Minute)
	if m := e.W.TimerThrottling(); m != "basic" {
		t.Errorf("opted-out page: %q, want basic", m)
	}
	if n := len(runsOf(e)); n < 595 || n > 601 {
		t.Errorf("%d chained runs in 10 min, want one a second", n)
	}
}

func TestTimerThrottleExempt(t *testing.T) {
	e := throttleEnv(t, webapitest.Options{Window: webapi.Options{TimerThrottleExempt: true}})
	e.W.SetHidden(true)
	e.Run(`setInterval(function(){ rec() }, 100)`)
	e.Advance(time.Second)
	if n := len(runsOf(e)); n != 10 {
		t.Errorf("%d runs in 1 s in an exempt page, want 10", n)
	}
	if m := e.W.TimerThrottling(); m != "" {
		t.Errorf("exempt page throttled: %q", m)
	}
}

// Idle periods end 10 s after hiding.
func TestTimerThrottleIdleCallbacks(t *testing.T) {
	e := throttleEnv(t)
	e.W.SetIdleDriven()
	e.W.SetHidden(true)
	e.Run(`requestIdleCallback(function(){ rec("idle") })`)
	if !e.W.HasIdleCallbacks() {
		t.Fatal("no idle callbacks right after hiding")
	}
	e.Advance(11 * time.Second)
	if e.W.HasIdleCallbacks() {
		t.Error("idle periods 11 s after hiding")
	}
	e.W.SetHidden(false)
	if !e.W.HasIdleCallbacks() {
		t.Error("idle callbacks lost after showing the page")
	}
}

// A live RTCPeerConnection opts the page out of aggressive throttling.
func TestTimerThrottleRTCPeerConnection(t *testing.T) {
	hub := newFakeHub()
	e := newRTCEnv(t, hub)
	got := runAsync(t, e, `
const a = new RTCPeerConnection(), b = new RTCPeerConnection();
window.pcs = [a, b];
a.onicecandidate = ev => { if (ev.candidate) b.addIceCandidate(ev.candidate); };
b.onicecandidate = ev => { if (ev.candidate) a.addIceCandidate(ev.candidate); };
const negotiated = new Promise(r => a.onnegotiationneeded = r);
const dc = a.createDataChannel('chat');
await negotiated;
await a.setLocalDescription(await a.createOffer());
await b.setRemoteDescription(a.localDescription);
await b.setLocalDescription();
await a.setRemoteDescription(b.localDescription);
await new Promise(r => dc.onopen = r);
return dc.readyState;`)
	if got != "open" {
		t.Fatalf("data channel %q", got)
	}
	if !e.W.ThrottleOptOut() {
		t.Fatal("live peer connection does not opt out")
	}
	e.W.SetThrottleCostClockForTest(func() time.Time { return e.Clock })
	e.W.SetHidden(true)
	e.Run(`var runs = []; function f(){ runs.push(Date.now()); setTimeout(f, 1000) } setTimeout(f, 1000)`)
	e.Advance(3 * time.Minute)
	if m := e.W.TimerThrottling(); m != "basic" {
		t.Errorf("hidden page with a live RTCPeerConnection: %q, want basic", m)
	}
	if n := atoiJS(e, `runs.length`); n < 178 {
		t.Errorf("%d chained runs in 3 min, want one a second", n)
	}
	e.Run(`pcs.forEach(p => p.close())`)
	if e.W.ThrottleOptOut() {
		t.Error("closed peer connections still opt out")
	}
	if m := e.W.TimerThrottling(); m != "intensive" {
		t.Errorf("after close: %q, want intensive", m)
	}
}

func atoiJS(e *webapitest.Env, expr string) int {
	n, _ := strconv.Atoi(e.String(`String(` + expr + `)`))
	return n
}
