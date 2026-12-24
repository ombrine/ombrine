package engine

import "time"

// Closing a page (tab close, browser quit, -headless/-dump exit) unloads
// its document (Chrome on tab close and quit): the page becomes hidden
// first (visibilitychange, if it was visible), then pagehide and unload
// in every frame, children first, as a navigation away does (which,
// staying in a visible tab, fires no visibilitychange). Sites save
// state there (localStorage, IndexedDB) and send beacons, which outlive
// the document (webapi sendBeacon). The handlers get closeUnloadBudget
// together; past it their script is interrupted. They cannot navigate
// (the page's loop has ended: posted navigations never run), open
// windows (openTabRef) or show dialogs (jsDialog). A hung page
// (Abandon) and a page frozen in the back/forward cache get none.

// closeUnloadBudget bounds the unload handlers of a closing page.
const closeUnloadBudget = time.Second

// closeUnload runs the unload steps of top's tree on the page's loop
// goroutine as the page shuts down.
func (p *Page) closeUnload(top *docState) {
	if top == nil || top.unloaded || top.bf.frozen || p.ab.frozen.Load() {
		return
	}
	budget := closeUnloadBudget
	if dl := p.closeDeadline.Load(); dl != 0 {
		rem := time.Until(time.Unix(0, dl))
		if rem <= 0 {
			// Overall shutdown deadline already expired: skip unload script
			// and let shutdown destroy the document immediately.
			return
		}
		if rem < budget {
			budget = rem
		}
	}
	docs := bfTree(top)
	// Close interrupted the script that was running when it was called:
	// the handlers start with a clean slate, under their own deadline
	for _, d := range docs {
		if rt := d.bfRuntime(); rt != nil && !d.unloaded {
			rt.ClearInterrupt()
		}
	}
	p.unloadExpired.Store(false)
	p.inCloseUnload.Store(true)
	done := make(chan struct{})
	defer func() {
		close(done)
		p.inCloseUnload.Store(false)
		p.unloadExpired.Store(false)
	}()
	// Arm the deadline BEFORE visibilitychange so a slow or infinite
	// visibilitychange handler is bounded together with pagehide and unload.
	// Once expired, keep re-interrupting until closeUnload returns so no
	// nested or subsequent JS entry can escape the budget.
	timer := time.AfterFunc(budget, func() {
		p.unloadExpired.Store(true)
		p.inCloseUnload.Store(false)
		interruptAll := func() {
			for _, d := range docs {
				d.interrupt("pagehide/unload handlers ran too long")
			}
		}
		interruptAll()
		tk := time.NewTicker(5 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				interruptAll()
			}
		}
	})
	defer timer.Stop()
	// the closing tab disappears: hidden before pagehide (Chrome)
	for _, d := range docs {
		if p.unloadExpired.Load() {
			break
		}
		if w, ok := d.win.(interface{ SetHidden(bool) }); ok && !d.unloaded {
			p.safely("visibility", func() { w.SetHidden(true) })
		}
	}
	p.whileLeaving(func() { top.unload() })
}
