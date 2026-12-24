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
	docs := bfTree(top)
	// Close interrupted the script that was running when it was called:
	// the handlers start with a clean slate, under their own deadline
	for _, d := range docs {
		if rt := d.bfRuntime(); rt != nil && !d.unloaded {
			rt.ClearInterrupt()
		}
	}
	// the closing tab disappears: hidden before pagehide (Chrome)
	for _, d := range docs {
		if w, ok := d.win.(interface{ SetHidden(bool) }); ok && !d.unloaded {
			p.safely("visibility", func() { w.SetHidden(true) })
		}
	}
	timer := time.AfterFunc(closeUnloadBudget, func() {
		for _, d := range docs {
			d.interrupt("pagehide/unload handlers ran too long")
		}
	})
	defer timer.Stop()
	p.whileLeaving(func() { top.unload() })
}
