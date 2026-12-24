package engine

import (
	"sync/atomic"
	"time"
	"weak"

	"browser/layout"
)

// Background tabs: the layout of a hidden page.
//
// After the pixels (framemem.go) and the decoded images (hiddentrim.go),
// the largest things a hidden page holds only to be shown again are its
// layout trees and the display lists built from them: 25 MB a tab on
// average over ten ordinary sites, 80 MB for a long article. A hidden
// page can give them back (dropHiddenLayout), for every document it
// shows (frames included): the layout tree with its display list,
// hit-test index and text maps, and what the engine derived from it
// (wheel regions, the last hit test, the direct paint description, the
// layout the accessibility tree was built from). The DOM, the computed
// styles, script state, scroll offsets (docState.scrollX/Y and
// elemScroll), form values, focus and selection are not layout: they
// stay.
//
// When. Under memory pressure: TrimMemory on a hidden page, which the
// ui calls for every background tab before it discards any. A page that
// loses its layout and keeps everything else is a better deal than a
// page that is reloaded. There is also a timer (hiddenLayoutAfter since
// the page was hidden), which is off: showing a tab without layout
// costs a full layout before its first frame (measured, tab switch to
// first frame: 45 -> 511 ms for a long Wikipedia article, 51 -> 409 ms
// for an MDN page, 27 -> 192 ms for a Wikipedia portal, 80 -> 210 ms
// for a news front page), which a person coming back to a tab would
// pay every time, for memory nobody was short of. If it is ever turned
// on, the next step is to lay out ahead, when the pointer goes down on
// the tab (a Page.PrepareShow calling layoutTree for every document).
//
// "docState.tree == nil" is a state the engine has always had (a
// document before its first layout, after a viewport or screen change):
// layoutTree builds the tree from scratch when asked. What is new is
// that the rendering steps of the hidden page do not ask (layoutHeld).
// A hidden document has no rendering opportunity, so nothing is lost by
// that: resize and intersection observers, lazy images, autofocus and
// font loads that wait for layout are handled by the first rendering
// step after the page is shown, as Chromium does for a background tab,
// whose lifecycle stops with its frames. Styles are still brought up to
// date at every step (settleHeld), so that the resolver's bookkeeping
// stays bounded (it ages the styles it dropped at its syncs) and CSS
// transitions and animations of styled elements start, run and fire
// their events as before.
//
// Demand. Everything else that needs the layout gets it as before,
// through layoutTree: a script query (offsetWidth,
// getBoundingClientRect, elementFromPoint, scrollIntoView, element
// scroll offsets, ...), a snapshot, print, an accessibility or
// automation query. The first such demand rebuilds the tree of the
// document asked about, from scratch, and ends the held state: the page
// is a hidden page with a layout again (hiddentrim.go: at most one
// rendering step a second, and the next one lays out its other
// documents). Pages do ask: of ten sites left in the background, one
// measured itself a hundred times a second for ever, one at every
// wake-up of its throttled timers (once a minute), one after six
// minutes, seven never.
//
// Back-off. A page must not be made to lay out from scratch in a loop
// because its scripts measure it: after a demand the timer does not
// drop its layout again until it has been shown and hidden again
// (hidLayout.backoff), and memory pressure drops the layout of a page
// at most once per hiddenLayoutPressureGap, however often it is
// reported. So a measuring page pays at most one full layout per
// pressure report and per half minute, and otherwise what it paid
// before.
//
// Showing. The first rendering step after SetVisible(true) lays out,
// as after a viewport change. Until that frame is presented
// LayoutPending is true, for the ui to keep what it showed instead of
// a blank page.
//
// Not dropped: computed styles. The CSS timeline keeps the before-change
// style of every element (anim.Timeline.prev): transitions start from
// it, so it cannot be recomputed later without a change made meanwhile
// passing for no change at all; and while it is kept, emptying the
// resolver's cache frees little (the resolver also parks what it drops
// until two syncs later, to hand layout the same pointers again). The
// parsed sheets stay too. Nor the layout of the documents in the page's
// back/forward cache: they leave the cache by themselves after
// bfTimeout, memory pressure empties it, and until then Back stays as
// fast as it is.
//
// State: Page.hl (loop goroutine, but for its atomics).

var (
	// hiddenLayoutAfter is how long a page stays hidden before it gives
	// its layout back without memory pressure; 0 or less: never, which
	// is what the browser does (see above; a variable for tests and
	// SetHiddenLayoutDelay).
	hiddenLayoutAfter time.Duration
	// hiddenLayoutTries bounds how often the timed drop is put off
	// because the page is still loading (each time by a quarter of the
	// delay).
	hiddenLayoutTries = 4
	// hiddenLayoutPressureGap is the least time between two drops of a
	// page's layout by memory pressure (a variable for tests).
	hiddenLayoutPressureGap = 30 * time.Second
)

// SetHiddenLayoutDelay makes hidden pages give their layout back after
// d without waiting for memory pressure (0 or less: never, the
// default), for benchmarks and tests. Call it before creating pages.
func SetHiddenLayoutDelay(d time.Duration) { hiddenLayoutAfter = d }

// Process-wide counters of dropHiddenLayout and layoutDemand
// (HiddenLayoutStats).
var hiddenLayoutDrops, hiddenLayoutRebuilds atomic.Int64

// HiddenLayoutStats reports how many times a hidden page of this process
// gave its layout back, and how many of those pages had to lay out again
// before they were shown (benchmarks). Safe from any goroutine.
func HiddenLayoutStats() (drops, rebuilds int64) {
	return hiddenLayoutDrops.Load(), hiddenLayoutRebuilds.Load()
}

// hidLayout is the layout state of a hidden page (Page.hl).
type hidLayout struct {
	// held: the page gave its layout back in this hidden period and
	// nothing has asked for it since; rendering steps do not lay out
	// (written on the loop; SetVisible reads it)
	held atomic.Bool
	// pending: LayoutPending
	pending atomic.Bool
	// backoff: something asked (layoutDemand): the timer drops nothing
	// more in this hidden period
	backoff bool
	// lastDrop is when the layout was last dropped (memory pressure
	// waits hiddenLayoutPressureGap)
	lastDrop time.Time
	// drops, rebuilds count both over the page's life (tests)
	drops, rebuilds int
}

// LayoutPending reports whether the page was shown while it held no
// layout (memory pressure took it while the page was hidden) and has
// not painted a frame since. That frame takes a layout of the whole
// document, several hundred milliseconds for a large one, where a tab
// that kept its layout presents within tens: the ui keeps what it
// showed meanwhile instead of a blank page. It is true from the moment
// SetVisible(true) is called (before the page's loop hears of it) until
// the page's next frame is painted and handed on to Config.OnFrame, or
// the page is hidden again; always false for a page without
// Config.OnFrame. A caller that waits on it bounds its wait: a page
// that cannot lay out (closed, or without a document) paints no frame.
// Safe from any goroutine.
func (p *Page) LayoutPending() bool { return p.hl.pending.Load() }

// layoutShowing is called by SetVisible on its caller's goroutine.
func (p *Page) layoutShowing(visible bool) {
	if visible && p.hl.held.Load() && p.cfg.OnFrame != nil {
		p.hl.pending.Store(true)
	}
}

// layoutVisibility is noteVisibility's part for the layout: a new hidden
// period, or the end of one (the next rendering step lays out).
func (p *Page) layoutVisibility() {
	hl := &p.hl
	held := hl.held.Swap(false)
	hl.backoff = false
	if p.hidden {
		hl.pending.Store(false)
		p.armHiddenLayout(hiddenLayoutAfter, 0)
	} else if held && p.cfg.OnFrame != nil {
		// (also here: the layout may have been dropped after SetVisible
		// looked)
		hl.pending.Store(true)
	}
}

// layoutHeld reports whether the rendering steps of the page must not lay
// out: it is hidden, gave its layout back and nothing has asked for it.
func (p *Page) layoutHeld() bool { return p.hidden && p.hl.held.Load() }

// stepTree is layoutTree for the rendering step and the chores that
// follow it (accessibility updates): no tree, and no layout, while the
// page's layout is held.
func (ds *docState) stepTree() *layout.Tree {
	if ds.p.layoutHeld() {
		return nil
	}
	return ds.layoutTree()
}

// layoutDemand is called by layoutTree when the layout of a page that
// holds none is asked for: the held state ends, for this hidden period.
// The next rendering step lays out every document again (the frame
// sizes, observers and lazy images of a hidden page with a layout).
func (p *Page) layoutDemand() {
	hl := &p.hl
	hl.held.Store(false)
	hl.backoff = true
	hl.rebuilds++
	hiddenLayoutRebuilds.Add(1)
	p.dirty = true
}

// settleHeld is what a rendering step of a page whose layout is held
// still does of layoutTree: the styles of every document are brought up
// to date (the resolver ages the styles it dropped at its syncs, and
// elements restyled start their transitions), nothing is laid out, and
// no document keeps a tree.
func (p *Page) settleHeld() {
	for _, d := range p.allDocs() {
		if d.unloaded || d.layoutBusy || d.res == nil {
			continue
		}
		d.cbFlush() // contentblock.go: as layoutTree
		p.safely("style", func() { d.res.Settle() })
		// a document that joined the page with a layout (restored from
		// the back/forward cache by a script's history.back()) gives it
		// back too; what the next layout would have been told about
		// images and fonts is of no use to a layout from scratch
		d.dropLayout()
	}
}

// armHiddenLayout schedules the layout drop of a page that was just
// hidden (noteVisibility), after delay; try counts the attempts put off
// since, which come every delay/4.
func (p *Page) armHiddenLayout(delay time.Duration, try int) {
	if delay <= 0 {
		return
	}
	after := delay
	if try > 0 {
		after = max(delay/4, time.Millisecond)
	}
	gen := p.hideGen
	// (weak: a pending timer must not keep a closed page alive)
	wp := weak.Make(p)
	time.AfterFunc(after, func() {
		p := wp.Value()
		if p == nil {
			return
		}
		p.post("rendering", func() {
			if !p.hidden || p.hideGen != gen {
				return
			}
			if p.loadingHidden() && try < hiddenLayoutTries {
				// the scripts of a loading page measure it: later
				p.armHiddenLayout(delay, try+1)
				return
			}
			p.dropHiddenLayout(false)
		})
	})
}

// loadingHidden reports whether the page is still loading its document
// or committing another one.
func (p *Page) loadingHidden() bool {
	p.mu.Lock()
	nav := p.nav
	p.mu.Unlock()
	ds := p.cur
	return nav != nil || ds != nil && !ds.loadFired && !ds.aborted
}

// dropHiddenLayout makes a hidden page give its layout back (see the
// top of this file) and reports whether it did. Not while it holds
// none; not after a demand in this hidden period, or under memory
// pressure (pressure) not within hiddenLayoutPressureGap of the last
// drop; not during a print session (the session's laid-out job is
// painted later); not while the find bar is open (the matches are
// positions in the tree). Loop goroutine.
func (p *Page) dropHiddenLayout(pressure bool) bool {
	hl := &p.hl
	if !p.hidden || hl.held.Load() || p.cur == nil || p.printDoc != nil || p.findSt.on {
		return false
	}
	if pressure {
		if !hl.lastDrop.IsZero() && time.Since(hl.lastDrop) < hiddenLayoutPressureGap {
			return false
		}
	} else if hl.backoff {
		return false
	}
	docs := p.allDocs()
	for _, d := range docs {
		if d.layoutBusy || d.printSession > 0 || d.printMedia != nil {
			return false
		}
	}
	hl.held.Store(true)
	hl.lastDrop = time.Now()
	hl.drops++
	hiddenLayoutDrops.Add(1)
	for _, d := range docs {
		d.dropLayout()
	}
	// the page's paint state: a hidden page has no frame, bands or
	// compositor commit (dropFrameBuffers), but the description of the
	// last direct paint, the accessibility documents and the automation
	// snapshot still name the trees
	p.dropFrameBuffers()
	p.direct = directCache{}
	p.agent.tree = agentTreeCache{}
	for _, ad := range p.ax.docs {
		ad.lastTree = nil
		if ad.d != nil {
			ad.d.Layout = nil
		}
	}
	return true
}

// dropLayout drops the layout tree of ds and what the document keeps
// that was derived from it. The next layoutTree lays out from scratch,
// as after viewportChanged.
func (ds *docState) dropLayout() {
	ds.tree = nil
	ds.wheel = wheelState{}
	ds.in.hitMemo = hitMemo{}
	clear(ds.imgDirty)
	ds.imgDirty, ds.imgDirtyAll = ds.imgDirty[:0], false
	ds.fontFams, ds.fontFamsAll = ds.fontFams[:0], false
}
