package webapi

import "time"

// The windows of one frame tree run on one event loop (HTML "similar-origin
// window agent"), but each has its own js.Runtime and job queue. A
// microtask checkpoint must only run when the JavaScript execution context
// stack is empty, i.e. when no script of any of these windows is running:
// a parent script that calls a frame's element.click() must not see the
// frame's promise jobs run inside click(). agentState tracks the windows
// of the tree; a window whose outermost entry returns while another one is
// still running defers its checkpoint, and the next checkpoint with an
// empty stack drains it. Timer tasks of the shared event loop run in
// deadline and scheduling order across the windows: a window's timer pass
// yields to an earlier due timer of another member (timers.go).

type agentState struct {
	windows      []*Window // members (closed idle windows are pruned)
	deferred     []*Window // checkpoints waiting for the stack to empty
	inCheckpoint bool      // a member is performing a microtask checkpoint
	timerSeq     uint64    // scheduling order of the members' timers (timer.gseq)
}

// maxAgentWindows bounds the member list (a page that keeps creating
// frames); further windows still share the deferred checkpoints but are
// not seen as busy.
const maxAgentWindows = 1024

// joinAgent puts child w in the agent of its parent p.
func (p *Window) joinAgent(w *Window) {
	a := p.agent
	if a == nil {
		a = &agentState{windows: []*Window{p}}
		p.agent = a
	}
	if w.agent == a {
		return
	}
	add := []*Window{w}
	if old := w.agent; old != nil {
		// w already had frames of its own: they join too
		add = old.windows
		for _, x := range old.deferred {
			a.deferCheckpoint(x)
		}
	}
	a.prune()
	for _, x := range add {
		x.agent = a
		if len(a.windows) < maxAgentWindows {
			a.windows = append(a.windows, x)
		}
	}
	if w.agent != a { // w was not in its old agent's list
		w.agent = a
	}
}

// forget drops closed window w from the WindowProxy caches of the other
// members (frames.go forgetWindow).
func (a *agentState) forget(w *Window) {
	for _, x := range a.windows {
		if x != w && x.fr != nil {
			x.fr.forgetWindow(w)
		}
	}
}

// prune drops closed windows that run no script.
func (a *agentState) prune() {
	keep := a.windows[:0]
	for _, x := range a.windows {
		if !x.closed || x.depth > 0 {
			keep = append(keep, x)
		}
	}
	for i := len(keep); i < len(a.windows); i++ {
		a.windows[i] = nil
	}
	a.windows = keep
}

// busyFor reports whether script of a member other than w is on the stack
// (or a checkpoint is running), so that w must not perform a checkpoint.
func (a *agentState) busyFor(w *Window) bool {
	if a.inCheckpoint {
		return true
	}
	for _, x := range a.windows {
		if x != w && x.depth > 0 {
			return true
		}
	}
	return false
}

func (a *agentState) deferCheckpoint(w *Window) {
	if w.cpDeferred {
		return
	}
	w.cpDeferred = true
	a.deferred = append(a.deferred, w)
}

// drainDeferred performs the deferred checkpoints (a.inCheckpoint is set);
// jobs that call into other windows defer those again, hence the rounds.
func (a *agentState) drainDeferred() {
	for round := 0; round < 64 && len(a.deferred) > 0; round++ {
		ds := a.deferred
		a.deferred = nil
		for _, x := range ds {
			x.cpDeferred = false
			x.checkpointOwn()
			x.drainClosedJobs()
		}
	}
}

// earlierTimer returns a due timer (deadline <= now) of another live member
// that comes before t in the event loop's timer order (deadline, then
// scheduling order), or nil.
func (a *agentState) earlierTimer(w *Window, t *timer, now time.Time) *timer {
	var best *timer
	for _, x := range a.windows {
		if x == w || x.halted() || len(x.timers.heap) == 0 {
			continue
		}
		h := x.timers.heap[0]
		if h.when.After(now) || !timerBefore(h, t) {
			continue
		}
		if m := x.throttleModeAt(now); m.on && x.timerWake(h, m).After(now) {
			continue // held back by throttling (timerthrottle.go)
		}
		if best == nil || timerBefore(h, best) {
			best = h
		}
	}
	return best
}

func timerBefore(a, b *timer) bool {
	if !a.when.Equal(b.when) {
		return a.when.Before(b.when)
	}
	return a.gseq < b.gseq
}

// inRealm runs f as an entry into w's realm made by script of another
// window (the membrane, operations forwarded to another window): enter,
// f, exit. A panic that w's runtime did not contain (it unwinds to the
// calling window's runtime, which turns it into an exception) skips the
// exit, so the entry depth is restored on the way out: a depth left above
// zero would mark w busy for good and defer every microtask checkpoint of
// the frame tree (busyFor), so that no promise of any of its windows
// would settle again. The checkpoint the exit would have performed is
// deferred to the next one of the frame tree (the caller is running).
func (w *Window) inRealm(f func()) {
	depth := w.depth
	done := false
	defer func() {
		if !done {
			w.depth = depth
			if a := w.agent; a != nil && depth == 0 {
				a.deferCheckpoint(w)
			}
		}
	}()
	w.enter()
	f()
	done = true
	w.exit()
}
