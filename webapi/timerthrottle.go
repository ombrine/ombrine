package webapi

import (
	"time"
)

// Background timer throttling, as in Chromium (Blink's main-thread
// scheduler: page_scheduler_impl, frame_scheduler_impl, dom_timer,
// CPUTimeBudgetPool, WakeUpBudgetPool; "Heavy throttling of chained JS
// timers", Chrome 88, and the later "quick intensive throttling of loaded
// pages"). Script timers of a hidden page (document.visibilityState
// "hidden") do not run when they are due but at throttled wake-ups:
//
//   - Basic: setTimeout/setInterval callbacks run at wake-ups aligned to
//     whole seconds (kDefaultThrottledWakeUpInterval, 1 s), from the
//     moment the page is hidden.
//   - CPU budget ("aggressive", kThrottlingDelayAfterBackgrounding): 10 s
//     after hiding, the page's timer callbacks share a budget that starts
//     at 1 s, regains 1% of the elapsed time and holds at most 3 s; while
//     it is negative, timers wait until it is back to zero.
//   - Intensive: chained timers (nesting level above 5, Blink's
//     kJavascriptTimerDelayedHighNesting: the 6th timer of a setTimeout
//     chain, the 6th run of a setInterval) wake at most once a minute,
//     aligned to whole minutes, after a grace period of 5 minutes
//     (kIntensiveWakeUpThrottling_GracePeriodSeconds) or 1 minute when the
//     page had finished loading when it was hidden
//     (..._GracePeriodSecondsLoaded). With no such wake-up in the last
//     minute, one may happen at the next whole second
//     (AllowLowerAlignmentIfNoRecentWakeUp).
//
// Not throttled: zero-delay timers of nesting level 5 or less (Blink's
// kJavascriptTimerImmediate queue), internal timers (media, XHR timeout,
// AbortSignal.timeout...), workers (Chromium's dedicated worker throttling
// is not enabled; service workers never were), visible pages, the
// embedder's own pages (Options.TimerThrottleExempt) and pages that made
// sound in the last 30 s (kRecentAudioDelay; ThrottleHost). Pages that
// opted out of aggressive throttling (Chromium: an open RTCDataChannel,
// an ICE transport, WebTransport; here also live RTCPeerConnections and
// media capture, ThrottleHost) keep the basic level only: no CPU budget,
// no intensive throttling. Idle periods (requestIdleCallback) end 10 s
// after hiding (kEndIdleWhenHiddenDelay): idle callbacks then run only
// through their timeout or when the page is shown again.
//
// The state is evaluated lazily from the hide time, so NextTimerDeadline
// and RunDueTimers agree for any clock and the host needs no timers of
// its own. Due timers run in deadline order within a throttling class;
// as in Chromium, a chained timer held back by intensive throttling does
// not hold back the others.

const (
	throttleWakeUp        = time.Second      // basic wake-up alignment
	throttleIntensiveWake = time.Minute      // intensive wake-up interval
	throttleGraceLoading  = 5 * time.Minute  // intensive grace, page loading when hidden
	throttleGraceLoaded   = time.Minute      // intensive grace, page loaded when hidden
	throttleBudgetDelay   = 10 * time.Second // CPU budget starts after
	throttleBudgetMax     = 3 * time.Second  // budget ceiling
	throttleBudgetInitial = time.Second      // budget at page creation
	throttleRecentAudio   = 30 * time.Second // no throttling this long after sound
	throttleIdleEnd       = 10 * time.Second // idle periods end this long after hiding
	throttleHighNesting   = 5                // nesting level above which a timer is "chained"
)

// throttleBudgetRate is the fraction of elapsed time the CPU budget
// regains (kDefaultBackgroundBudgetAsCPUFraction).
const throttleBudgetRate = 0.01

// ThrottleHost is implemented by hosts that know the page-wide activity
// that exempts a hidden page from timer throttling (frames included).
type ThrottleHost interface {
	// ThrottleActivity reports when the page last produced sound (zero:
	// never; about now while it plays) and whether it opted out of
	// aggressive throttling (live WebRTC connection, media capture).
	ThrottleActivity() (lastAudible time.Time, optedOut bool)
}

// throttleState is a window's timer throttling state; the page-level
// parts (CPU budget, last intensive wake-up) live on the top window.
type throttleState struct {
	hiddenAt      time.Time // when the window was hidden (zero: visible)
	loadingAtHide bool      // its document was still loading then
	exempt        bool      // never throttled (Options.TimerThrottleExempt)

	// page level (top window)
	lastIntensive time.Time     // last wake-up that ran intensively throttled timers
	budget        time.Duration // CPU budget
	budgetAt      time.Time     // budget checkpoint (zero: not started)

	// test hooks: activity overrides the host's ThrottleActivity; costNow
	// is the clock that measures timer callbacks (nil: time.Now)
	activity func() (time.Time, bool)
	costNow  func() time.Time
}

// throttleMode is the throttling in force at one instant.
type throttleMode struct {
	on        bool // basic: 1 s wake-ups
	intensive bool // chained timers: 1 min wake-ups
	budget    bool // the CPU budget applies
	top       *Window
}

// initThrottle applies the embedder's initial visibility (a document
// created in a hidden tab is hidden from the start, without a
// visibilitychange event) and exemption.
func (w *Window) initThrottle(opts Options) {
	ts := &w.timers.thr
	ts.exempt = opts.TimerThrottleExempt
	ts.budget = throttleBudgetInitial
	if opts.Hidden && w.doc != nil && w.wk == nil {
		w.hidden = true
		ts.hiddenAt = opts.HiddenSince
		if ts.hiddenAt.IsZero() || ts.hiddenAt.After(w.host.Now()) {
			ts.hiddenAt = w.host.Now()
		}
		ts.loadingAtHide = true // a new document is loading
		if w.swClient != nil {
			w.swClient.SetHidden(true)
		}
	}
}

// noteHidden records a visibility change of the window.
func (w *Window) noteHidden(hidden bool) {
	ts := &w.timers.thr
	if !hidden {
		ts.hiddenAt = time.Time{}
		return
	}
	ts.hiddenAt = w.host.Now()
	ts.loadingAtHide = w.doc != nil && w.doc.ReadyState != "complete"
}

// throttleTop is the top window of w's frame tree (the page).
func (w *Window) throttleTop() *Window {
	t := w
	for i := 0; i < 64 && t.fr != nil && t.fr.parent != nil; i++ {
		t = t.fr.parent
	}
	return t
}

// throttleModeAt computes the throttling of w's timers at now.
func (w *Window) throttleModeAt(now time.Time) throttleMode {
	ts := &w.timers.thr
	if w.wk != nil || ts.exempt || ts.hiddenAt.IsZero() || w.closed {
		return throttleMode{}
	}
	top := w.throttleTop()
	if top.timers.thr.exempt {
		return throttleMode{}
	}
	var audible time.Time
	optedOut := false
	if ts.activity != nil {
		audible, optedOut = ts.activity()
	} else if th, ok := w.host.(ThrottleHost); ok {
		audible, optedOut = th.ThrottleActivity()
	} else {
		optedOut = w.ThrottleOptOut() || top != w && top.ThrottleOptOut()
	}
	if !audible.IsZero() && now.Sub(audible) < throttleRecentAudio {
		return throttleMode{} // "minimal throttling"
	}
	m := throttleMode{on: true, top: top}
	if optedOut {
		return m
	}
	hid := ts.hiddenAt
	if th := top.timers.thr.hiddenAt; !th.IsZero() && th.Before(hid) {
		hid = th // the page's hide time (a frame created later)
	}
	grace := throttleGraceLoaded
	if top.timers.thr.loadingAtHide {
		grace = throttleGraceLoading
	}
	m.intensive = !now.Before(hid.Add(grace))
	begin := hid.Add(throttleBudgetDelay)
	if !audible.IsZero() {
		if a := audible.Add(throttleRecentAudio); a.After(begin) {
			begin = a
		}
	}
	m.budget = !now.Before(begin)
	if m.budget {
		top.timers.thr.advanceBudget(now, begin)
	}
	return m
}

// advanceBudget regains budget for the throttled time since the last
// checkpoint (from begin, when the budget started to apply).
func (ts *throttleState) advanceBudget(now, begin time.Time) {
	from := ts.budgetAt
	if from.IsZero() || from.Before(begin) {
		from = begin
	}
	if now.After(from) {
		ts.budget += time.Duration(float64(now.Sub(from)) * throttleBudgetRate)
		if ts.budget > throttleBudgetMax {
			ts.budget = throttleBudgetMax
		}
	}
	if now.After(ts.budgetAt) {
		ts.budgetAt = now
	}
}

// chargeBudget subtracts the run time of a throttled timer callback.
func (ts *throttleState) chargeBudget(d time.Duration) {
	if d <= 0 {
		return
	}
	ts.budget -= d
	if min := -24 * time.Hour; ts.budget < min {
		ts.budget = min
	}
}

// throttleable reports whether t is subject to throttling: a script
// timer that is not a zero-delay timer of nesting level 5 or less.
func (t *timer) throttleable() bool {
	return t.goFn == nil && !(t.zero && t.nesting <= throttleHighNesting)
}

// alignUp rounds t up to a multiple of iv (wall clock: the wake-ups of
// all hidden pages coincide).
func alignUp(t time.Time, iv time.Duration) time.Time {
	a := t.Truncate(iv)
	if a.Equal(t) {
		return t
	}
	return a.Add(iv)
}

// timerWake is when timer t may run under m.
func (w *Window) timerWake(t *timer, m throttleMode) time.Time {
	if !m.on || !t.throttleable() {
		return t.when
	}
	d := t.when
	pg := &m.top.timers.thr
	if m.budget && pg.budget < 0 {
		ready := pg.budgetAt.Add(time.Duration(float64(-pg.budget) / throttleBudgetRate))
		if ready.After(d) {
			d = ready
		}
	}
	a1 := alignUp(d, throttleWakeUp)
	if !m.intensive || t.nesting <= throttleHighNesting {
		return a1
	}
	last := pg.lastIntensive
	if last.IsZero() || !a1.Before(last.Add(throttleIntensiveWake)) || !a1.After(last) {
		return a1 // no recent intensive wake-up, or part of the last one
	}
	return alignUp(d, throttleIntensiveWake)
}

// throttledNextDeadline is NextTimerDeadline under throttling mode m:
// the earliest wake-up of the pending timers.
func (w *Window) throttledNextDeadline(m throttleMode) time.Time {
	var best time.Time
	for _, t := range w.timers.heap {
		if !best.IsZero() && !t.when.Before(best) {
			continue // a wake-up is never before the deadline
		}
		if wk := w.timerWake(t, m); best.IsZero() || wk.Before(best) {
			best = wk
		}
	}
	return best
}

// throttledRearm re-arms repeating timer t after a throttled run: the
// next tick of its interval grid after cur (drift free, as Blink's
// TimerBase), so a run at a wake-up does not repeat within it.
func throttledRearm(t *timer, iv time.Duration, cur time.Time) {
	t.when = t.when.Add(iv)
	if !t.when.After(cur) {
		if iv <= 0 {
			t.when = cur
			return
		}
		n := cur.Sub(t.when)/iv + 1
		t.when = t.when.Add(n * iv)
	}
}

// idleSuspended reports whether idle periods are over for the hidden
// page (kEndIdleWhenHiddenDelay).
func (w *Window) idleSuspended() bool {
	ts := &w.timers.thr
	if w.wk != nil || ts.exempt || ts.hiddenAt.IsZero() {
		return false
	}
	return w.host.Now().Sub(ts.hiddenAt) >= throttleIdleEnd
}

// TimerThrottling describes the window's current timer throttling, for
// tests and diagnostics: "" (none), "basic", "budget" or "intensive".
func (w *Window) TimerThrottling() string {
	m := w.throttleModeAt(w.host.Now())
	switch {
	case !m.on:
		return ""
	case m.intensive:
		return "intensive"
	case m.budget:
		return "budget"
	}
	return "basic"
}

// ThrottleOptOut reports whether this window holds a live WebRTC
// connection (Chromium's kWebRTC scheduler feature, which disables
// aggressive throttling: an open RTCDataChannel or an ICE transport;
// here any RTCPeerConnection that is not closed and has connected,
// is connecting or has a channel open). The host aggregates it over the
// page's documents for ThrottleHost.
func (w *Window) ThrottleOptOut() bool {
	st := w.rtcState()
	if st == nil {
		return false
	}
	for p := range st.peers {
		if p.closed {
			continue
		}
		switch p.connState {
		case "connected", "connecting", "disconnected":
			return true
		}
		for _, d := range p.channels {
			if d.readyState == "open" {
				return true
			}
		}
	}
	return false
}
