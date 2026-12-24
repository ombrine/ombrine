package gctune

import (
	"sync/atomic"
	"time"
)

// Transparent huge pages while the process is quiet.
//
// On Linux systems that use transparent huge pages for all memory
// ("always": the default of several distributions), the kernel's
// khugepaged keeps rebuilding huge pages over the heap ranges the Go
// runtime has returned to the system, filling the holes with zero pages:
// after tabs are closed, the resident size of an idle browser creeps
// back up (measured: +0.76 GB in 12 minutes, about 1.1 MB/s, with the Go
// heap flat). Turning huge pages off for the whole run stops that, but
// costs 3-4% of CPU while pages load and run.
//
// So the process's "THP disable" flag (prctl PR_SET_THP_DISABLE) is set
// in two states only:
//
//   - quiet: after thpQuietAfter without allocation to speak of, a
//     navigation (Boost) or input (Active), until the next of those. A
//     quiet process faults in next to nothing, so this costs nothing.
//     The delay matters: with the flag set at the quiet release (4 s),
//     the first frames after every short pause paid for it, because the
//     memory just returned came back in 4 KB pages (measured: the worst
//     frame of a typing step after a page load 34 -> 60 ms). The creep
//     is slow, so the wait costs under 50 MB;
//   - shrunk: while the memory the heap has returned is more than
//     thpShrunkMin and more than twice the heap itself (most tabs were
//     closed or discarded), except during a page load and for the
//     seconds after input in which Active holds (the same cost as
//     above, on the frames the user is waiting for). The creep goes on
//     while the remaining tab runs, and what khugepaged has filled is
//     not given back again (the runtime believes it returned those
//     pages), so here a page that works in the background pays the 4 KB
//     faults until the heap has grown back into most of that space.
//
// Huge pages that exist are kept; only khugepaged and new faults see the
// flag (checked on a host with the flag set in mid-run: the creep stops
// within seconds). Nothing happens when the system does not use huge
// pages for all memory, on other systems, or with Config.KeepTHP.

// thpShrunkMin is the least returned heap memory for the shrunk state.
const thpShrunkMin = 512 << 20

// thpQuietAfter is how long the process must have been without activity
// for the quiet state.
const thpQuietAfter = 30 * time.Second

var (
	thpManaged atomic.Bool  // the policy is active (Start)
	thpOff     atomic.Bool  // the flag is set now
	thpToggles atomic.Int64 // successful changes of the flag
	thpIsQuiet atomic.Bool  // no activity for thpQuietAfter
	thpShrunk  atomic.Bool  // the heap is far smaller than what it returned
	thpBusyAt  atomic.Int64 // unix nanoseconds of the last activity (thpBusy)
	thpHold    atomic.Int64 // unix nanoseconds until which a load or input keeps huge pages on (thpBusyFor)

	// thpSet sets or clears the process's flag (a variable for tests).
	thpSet = prctlTHPDisable
)

// thpInit starts the policy when the system collapses all memory into
// huge pages. The flag is cleared first: a helper process started while
// its parent was quiet inherits the flag set.
func thpInit(manage bool) {
	if !manage || !thpAlways() {
		return
	}
	thpSet(false)
	thpBusyAt.Store(time.Now().UnixNano())
	thpManaged.Store(true)
}

// thpBusy records activity (allocation, a navigation, input): the quiet
// state ends at once.
func thpBusy() {
	thpBusyAt.Store(time.Now().UnixNano())
	thpQuiet(false)
}

// thpBusyFor is thpBusy for a page load or the user's input: huge pages
// also stay on in the shrunk state until d from now.
func thpBusyFor(d time.Duration) {
	if until := time.Now().Add(d).UnixNano(); until > thpHold.Load() {
		thpHold.Store(until)
	}
	thpBusy()
}

// thpIdle is called at every tick of the quiet detector that saw no
// allocation to speak of: the quiet state starts thpQuietAfter after
// the last activity. (Activity at the same instant can lose against it;
// the next activity ends the state.)
func thpIdle(now time.Time) {
	thpQuiet(thpIsQuiet.Load() || now.UnixNano()-thpBusyAt.Load() >= int64(thpQuietAfter))
}

// thpQuiet sets the quiet state and moves the flag when needed.
func thpQuiet(quiet bool) {
	if thpIsQuiet.Load() != quiet {
		thpIsQuiet.Store(quiet)
	}
	thpApply()
}

// thpHeap records the heap's size and the heap memory returned to the
// system (the quiet detector calls it at every tick), with hysteresis:
// shrunk from released > max(thpShrunkMin, 2*heap) until released <
// max(3/4 thpShrunkMin, 1.5*heap).
func thpHeap(heap, released uint64) {
	if thpShrunk.Load() {
		if released < thpShrunkMin*3/4 || 2*released < 3*heap {
			thpShrunk.Store(false)
		}
	} else if released > thpShrunkMin && released > 2*heap {
		thpShrunk.Store(true)
	}
	thpApply()
}

// thpApply moves the flag to what the two states ask for. Callers on
// different goroutines can leave it one change behind; the next tick of
// the quiet detector calls it again (which is also what sets the flag
// when a hold runs out).
func thpApply() {
	if !thpManaged.Load() {
		return
	}
	want := thpIsQuiet.Load() || thpShrunk.Load() && time.Now().UnixNano() >= thpHold.Load()
	if thpOff.Load() == want {
		return
	}
	if thpOff.CompareAndSwap(!want, want) {
		if thpSet(want) {
			thpToggles.Add(1)
		} else {
			thpManaged.Store(false) // (not permitted here: leave it alone)
			thpOff.Store(false)
		}
	}
}

// THPState reports whether gctune manages the process's transparent huge
// page flag, whether huge pages are off right now (the process is quiet
// or its heap has shrunk a lot), and how often the flag has changed.
func THPState() (managed, off bool, toggles int64) {
	return thpManaged.Load(), thpOff.Load(), thpToggles.Load()
}
