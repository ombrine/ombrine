package engine

// paintDocGone drops what the page's paint state keeps of ds, a document
// that is being destroyed (docState.destroy; loop goroutine).
//
// The page describes the frame it last painted so that the next one can
// reuse it: the viewport cache and the direct paint cache name their
// document, the viewport layer capture its layout tree (which leads to
// the document through its resource provider), and the compositor the
// document it last presented. Each is replaced by the next paint of its
// kind, which may never come: a page that is hidden, closed, or shows a
// document that is painted another way kept the previous document, with
// its DOM, styles and script heap, for as long as the tab lived (the
// document left for a light page; the last document of a closed page
// that something still referenced).
func (p *Page) paintDocGone(ds *docState) {
	if p.vpc.ds == ds {
		p.vpc.invalidate()
		p.vpc.ds = nil
	}
	if p.direct.ds == ds {
		p.direct = directCache{}
	}
	// (the capture has no document of its own: it stays only for the
	// tree the current document shows)
	if t := p.vlLast.tree; t != nil && (p.cur == nil || p.cur == ds || p.cur.tree != t) {
		p.vlLast = vlCache{}
	}
	if p.vv.ds == ds { // the mobile viewport's document (identity only)
		p.vv.ds = nil
	}
	cp := &p.comp
	cp.mu.Lock()
	if cp.lat.shownD == ds {
		cp.lat.shownD = nil
	}
	if cp.lastSY.ds == ds {
		cp.lastSY.ds = nil
	}
	if cp.compDS == ds {
		cp.compShown, cp.compDS = false, nil
	}
	cp.mu.Unlock()
}
