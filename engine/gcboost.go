package engine

import (
	"time"

	"browser/internal/gctune"
	"browser/platform"
)

// Garbage collector boost around page loads (internal/gctune.Boost): a
// load allocates hundreds of MB per second of short-lived parser, style
// and layout data, and with the normal heap goal the collector spends a
// large share of the CPU marking a live heap that is mostly kept. The
// boost is bounded in time (a page that keeps working, or sits idle,
// returns to the normal policy) and in memory (gctune caps the extra heap
// goal and keeps the soft memory limit). It does nothing unless the
// process installed the gctune policy (cmd/browser).
var (
	gcBoostNav  = 15 * time.Second // from the start of a navigation
	gcBoostLoad = 5 * time.Second  // after its load event
)

// gcActiveFor is how long after an input event the collector's headroom
// cap stays lifted (gctune.Active): collections that the cap adds must
// not land on the frames that answer the user, and the collection that
// brings the heap down when the cap returns should find the user
// reading, not between two scroll gestures.
const gcActiveFor = 10 * time.Second

// gcActive tells the collector policy about user input (SendInput).
func gcActive(ev platform.Event) {
	switch ev.(type) {
	case platform.MouseEvent, platform.WheelEvent, platform.KeyEvent, platform.TouchEvent, platform.CompositionEvent:
		gctune.Active(gcActiveFor)
	}
}

func gcBoost(loading bool) {
	if loading {
		gctune.Boost(gcBoostNav)
	} else {
		gctune.Boost(gcBoostLoad)
	}
}
