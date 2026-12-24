package ui

import (
	"image"
	"sync/atomic"
	"time"

	"browser/engine"
)

// Tab-strip state and tab order.
//
// Order invariants of Browser.tabs (fixTabOrder restores them after every
// change): pinned tabs come first and are never in a group; the tabs of a
// group are contiguous. Every structural change (pin, group, move, close)
// keeps Browser.active pointing at the same tab.

// tabExt is the tab-strip state of a tab (pinned, group, audio, memory
// saver, owning window).
type tabExt struct {
	host    atomic.Pointer[Browser] // window that owns the tab (windows.go)
	pageGen atomic.Uint64           // bumped when the tab's page is replaced (discard.go)
	sandbox engine.Sandbox          // sandbox of the top-level context (kept across a discard)

	pinned bool
	group  *tabGroup

	audible    bool      // the page plays sound (engine OnAudible, tabaudio.go)
	audibleAt  time.Time // last time it was audible
	muted      bool      // muted from the tab strip or the context menu
	muteSent   int8      // mute state last sent to the page (0 unknown, 1 off, 2 on)
	audioShown bool      // speaker icon shown at the last tick
	siteFor    string    // URL site was computed for (tab.siteKey)
	site       string

	// sess is the page's session history (oldest first) and sessIdx its
	// current entry, as last reported by the engine (tabsession.go): the
	// tab's back/forward entries in the saved session
	sess    []engine.SessionEntry
	sessIdx int

	lastActive time.Time     // last time the tab was the active tab (discard.go)
	disc       *discardState // non-nil while discarded
	checking   bool          // a discard check is running for the tab
}

// tabStrip is a window's tab-strip interaction state.
type tabStrip struct {
	scroll float64 // horizontal scroll of the unpinned tabs (chrome px)
	follow bool    // bring the active tab into view at the next layout

	press     pressState
	drag      *tabDrag
	editor    *groupEditor
	search    *tabSearch
	hoverTab  *tab
	hoverAt   time.Time
	cardTab   *tab // tab whose hover card is shown
	toast     string
	toastTill time.Time

	ovPrev  image.Rectangle // overlay area painted last frame (device px)
	ovDirty bool
	ovSize  image.Point // window size the overlays were laid out for

	lastCheck time.Time     // last memory-saver check
	blink     time.Duration // caret blink phase of the tab overlays

	// checkEvery, discardAfter (tests): this window's memory-saver check
	// interval and idle time, when > 0 (per window, so a browser left
	// running by another test does not see them)
	checkEvery, discardAfter time.Duration
}

// pressState is a mouse press on the tab strip that may turn into a drag.
type pressState struct {
	on   bool
	x, y float64 // chrome px
	tab  *tab
	name string // hit name at the press
}

// owner returns the window that owns t.
func (t *tab) owner() *Browser { return t.x.host.Load() }

// post runs fn with t's window on that window's UI goroutine
// (goroutine-safe, may drop like Browser.post). If the tab moved to
// another window before fn runs, fn is forwarded there, so tab state is
// only ever touched by its current owner.
func (t *tab) post(fn func(b *Browser)) { t.postN(fn, 0) }

func (t *tab) postN(fn func(b *Browser), hops int) {
	b := t.owner()
	if b == nil {
		return
	}
	b.post(func() {
		if o := t.owner(); o != b {
			if hops < 4 {
				t.postN(fn, hops+1)
			}
			return
		}
		fn(b)
	})
}

// postUser is post that is never dropped (Browser.postUser).
func (t *tab) postUser(fn func(b *Browser)) { t.postUserN(fn, 0) }

func (t *tab) postUserN(fn func(b *Browser), hops int) {
	b := t.owner()
	if b == nil {
		return
	}
	b.postUser(func() {
		if o := t.owner(); o != b {
			if hops < 4 {
				t.postUserN(fn, hops+1)
			}
			return
		}
		fn(b)
	})
}

// tabIndex returns the index of t in b.tabs, -1 if absent.
func (b *Browser) tabIndex(t *tab) int {
	for i, x := range b.tabs {
		if x == t {
			return i
		}
	}
	return -1
}

// fixTabOrder restores the order invariants (pinned first, groups
// contiguous, stable otherwise) and keeps the active tab.
func (b *Browser) fixTabOrder() {
	cur := b.cur()
	out := make([]*tab, 0, len(b.tabs))
	for _, t := range b.tabs {
		if t.x.pinned {
			t.x.group = nil
			out = append(out, t)
		}
	}
	done := map[*tabGroup]bool{}
	for _, t := range b.tabs {
		if t.x.pinned {
			continue
		}
		g := t.x.group
		if g == nil {
			out = append(out, t)
			continue
		}
		if done[g] {
			continue
		}
		done[g] = true
		for _, u := range b.tabs {
			if !u.x.pinned && u.x.group == g {
				out = append(out, u)
			}
		}
	}
	b.tabs = out
	if i := b.tabIndex(cur); i >= 0 {
		b.active = i
	}
	b.dirtyCh = true
	b.tx.ovDirty = true
}

// moveTab moves the tab at index from to index to (clamped to the tab's
// region: pinned or unpinned) and updates its group from its new
// neighbours, as when dragging in Chromium.
func (b *Browser) moveTab(from, to int) {
	if from < 0 || from >= len(b.tabs) {
		return
	}
	t := b.tabs[from]
	np := b.pinnedCount()
	lo, hi := 0, np-1
	if !t.x.pinned {
		lo, hi = np, len(b.tabs)-1
	}
	to = max(lo, min(to, hi))
	if to == from {
		return
	}
	cur := b.cur()
	rest := append(append([]*tab{}, b.tabs[:from]...), b.tabs[from+1:]...)
	b.tabs = append(append(append([]*tab{}, rest[:to]...), t), rest[to:]...)
	if !t.x.pinned {
		var left, right *tabGroup
		if to > np {
			left = b.tabs[to-1].x.group
		}
		if to+1 < len(b.tabs) {
			right = b.tabs[to+1].x.group
		}
		switch {
		case left == right && (left == nil || !left.collapsed):
			t.x.group = left
		case t.x.group != nil && (t.x.group == left || t.x.group == right):
		default:
			t.x.group = nil
		}
	}
	if i := b.tabIndex(cur); i >= 0 {
		b.active = i
	}
	b.fixTabOrder()
}

func (b *Browser) pinnedCount() int {
	n := 0
	for _, t := range b.tabs {
		if t.x.pinned {
			n++
		}
	}
	return n
}

// setPinned pins or unpins t: pinned tabs move to the end of the pinned
// tabs, unpinned ones to the start of the unpinned tabs (Chromium).
func (b *Browser) setPinned(t *tab, on bool) {
	i := b.tabIndex(t)
	if i < 0 || t.x.pinned == on {
		return
	}
	np := b.pinnedCount()
	t.x.pinned = on
	t.x.group = nil
	target := np // first unpinned slot: end of the pinned tabs
	if !on {
		target = np - 1 // first unpinned slot once t leaves the pinned run
	}
	cur := b.cur()
	rest := append(append([]*tab{}, b.tabs[:i]...), b.tabs[i+1:]...)
	target = max(0, min(target, len(rest)))
	b.tabs = append(append(append([]*tab{}, rest[:target]...), t), rest[target:]...)
	if j := b.tabIndex(cur); j >= 0 {
		b.active = j
	}
	b.fixTabOrder()
	b.tx.follow = true
}

// insertTabAfter moves the (just appended) tab t right after ref, in ref's
// group, as Chromium opens tabs next to their opener.
func (b *Browser) insertTabAfter(t, ref *tab) {
	i, j := b.tabIndex(t), b.tabIndex(ref)
	if i < 0 || j < 0 || i == j {
		return
	}
	cur := b.cur()
	rest := append(append([]*tab{}, b.tabs[:i]...), b.tabs[i+1:]...)
	j = b.indexIn(rest, ref) + 1
	if ref.x.pinned {
		j = b.pinnedCountIn(rest) // after the pinned tabs
	}
	b.tabs = append(append(append([]*tab{}, rest[:j]...), t), rest[j:]...)
	if !ref.x.pinned {
		t.x.group = ref.x.group
	}
	if k := b.tabIndex(cur); k >= 0 {
		b.active = k
	}
	b.fixTabOrder()
}

func (b *Browser) indexIn(ts []*tab, t *tab) int {
	for i, x := range ts {
		if x == t {
			return i
		}
	}
	return -1
}

func (b *Browser) pinnedCountIn(ts []*tab) int {
	n := 0
	for _, t := range ts {
		if t.x.pinned {
			n++
		}
	}
	return n
}

// tabActivated runs when t becomes the active tab (switchTab), before
// its page is shown: a discarded tab gets its page back, a collapsed
// group opens, the strip scrolls to the tab.
func (b *Browser) tabActivated(old, t *tab) {
	now := time.Now()
	if old != nil {
		old.x.lastActive = now
	}
	t.x.lastActive = now
	if t.x.group != nil && t.x.group.collapsed {
		t.x.group.collapsed = false
	}
	if t.x.disc != nil {
		b.restoreDiscarded(t)
	}
	b.tx.follow = true
	b.vt.follow = true // vtabs.go
	b.tx.ovDirty = true
}

// tabRemoved runs after t left b.tabs (closed or moved to another
// window): drop references to it.
func (b *Browser) tabRemoved(t *tab) {
	if b.tx.press.tab == t {
		b.tx.press = pressState{}
	}
	if b.tx.drag != nil && b.tx.drag.t == t {
		b.tx.drag = nil
	}
	if b.tx.hoverTab == t {
		b.tx.hoverTab = nil
	}
	if b.tx.cardTab == t {
		b.tx.cardTab = nil
	}
	if b.vt.press.t == t {
		b.vt.press.t = nil // vtabs.go
	}
	if b.vt.drag != nil && b.vt.drag.t == t {
		b.vt.drag = nil
	}
	b.tx.ovDirty = true
	b.dirtyCh = true
}
