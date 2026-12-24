package engine

import (
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/webapi"
)

// Find in page.
//
// Page.Find searches the rendered text of the top-level document
// (layout.TextFinder: per inline formatting context, across inline
// element boundaries, case- and accent-insensitive by default) and
// highlights every match (layout.Tree.Highlights, painted below the text
// like the selection: yellow, the active match orange). Results go to
// Config.OnFind.
//
//   - A new search (new query, or FindNext false) makes active the first
//     match at or after the previous active match's start (typing more
//     letters keeps the place), else the start of a non-collapsed
//     document selection (the match StopFind(true) selected: reopening
//     the bar keeps the place, as in Chrome), else the first match not
//     above the top of the viewport; Backward takes the last one before it.
//     FindNext moves through the matches and wraps around. The active
//     match is scrolled into view (centred when not fully visible), its
//     scroll container ancestors included.
//   - The search runs in steps of findStepBudget on the event loop;
//     intermediate results report Final false. At most findMaxMatches
//     matches are found (Capped: the UI shows "1000+").
//   - Highlight damage: selectionRects (tiles.go) includes the highlight
//     rectangles (layout.Tree.HighlightDamage), computed once per highlight
//     generation and maps again only when the display list or a scroll
//     offset changed; tiles, damage-tracked and stationary frames
//     repaint what changed (rectsChanged). Every change sets p.dirty, so
//     a new frame (and compositor commit) follows.
//   - A new layout tree after DOM changes: matches whose nodes left the
//     document are dropped at once, and the search runs again
//     findRerunDelay later (in the background; the matches swap when it
//     completes, keeping the active match's place). A navigation ends
//     find (OnFind reports Total 0, Final true); the UI may search again.
//   - Matches in revealable hidden content (layout: hidden=until-found,
//     closed <details>) count like the others; when one becomes the
//     active match, the HTML ancestor revealing algorithm runs first
//     (beforematch events, hidden attributes removed, details opened),
//     then the page is laid out again and the match scrolled into view.
//   - Only the top-level document is searched (no iframes yet).

// FindOptions configures Page.Find.
type FindOptions struct {
	Backward      bool // search towards the start of the document
	FindNext      bool // same query as before: move the active match (else: new search)
	CaseSensitive bool // default false: case-insensitive (and, like Chrome, accent-insensitive)
}

// FindResult is reported to Config.OnFind.
type FindResult struct {
	Query  string
	Active int  // 1-based index of the active match (0: none)
	Total  int  // number of matches found so far
	Final  bool // the search over the whole document is complete
	Capped bool // stopped at the match cap (UI shows "1000+")
}

const (
	findMaxMatches = 1000
	findRerunDelay = 150 * time.Millisecond
	// findMaxRestarts bounds how often a search restarts because the
	// layout tree changed under it; past it the search finishes on the
	// boxes it started with (memory-safe, results revalidated later)
	findMaxRestarts = 2
)

// findStepBudget is the time a search step may take before yielding the
// event loop (a variable for tests).
var findStepBudget = 8 * time.Millisecond

// findState is the page's find-in-page state (loop goroutine only).
type findState struct {
	on    bool
	ds    *docState
	query string
	cs    bool

	// the search in progress (or done) that produced matches
	tree     *layout.Tree
	finder   *layout.TextFinder
	restarts int
	matches  []layout.TextMatch
	final    bool
	capped   bool
	docVer   uint64 // document version the matches were found at

	active   int  // index into matches (-1: none / not determined yet)
	backward bool // choose the active match backward
	scanFrom int  // forward choice: matches already rejected
	// reference for choosing the active match: a DOM position (refNode)
	// or the top of the viewport (refY)
	refNode *dom.Node
	refOff  int
	refY    float64
	pending int  // FindNext moves received before the active match was known
	scroll  bool // scroll the active match into view once known

	hl  []layout.Highlight
	gen uint64 // layout.Tree.HighlightGen of hl

	// background re-search after DOM changes
	rerunAt    bool // a rerun is scheduled or running
	rr         *layout.TextFinder
	rrTree     *layout.Tree
	rrRestarts int
	rrVer      uint64
	epoch      uint64 // queued steps of older searches drop
	last       FindResult
	reported   bool
}

// Find searches the current document for query; an empty query clears the
// find state. Goroutine-safe (posts to the page loop). Results go to
// Config.OnFind.
//
// Find and StopFind are queued with input (the find bar drives them from
// keys and clicks): input tasks run ahead of other page tasks, so a key
// typed right after Escape must find the focus that StopFind moved to the
// active match, and Find and StopFind keep their order among themselves.
// Later search steps are page tasks that drop once their search is over.
func (p *Page) Find(query string, opts FindOptions) {
	p.post("user-interaction", func() { p.find(query, opts) })
}

// StopFind ends find-in-page: highlights are removed; if selectActive, the
// active match becomes the document selection (Chrome keeps it selected
// when the find bar is closed with Escape).
func (p *Page) StopFind(selectActive bool) {
	p.post("user-interaction", func() { p.stopFind(selectActive) })
}

func (p *Page) find(query string, o FindOptions) {
	f := &p.findSt
	query = truncateRunes(query, layout.MaxFindQuery)
	ds := p.cur
	if query == "" || ds == nil || ds.unloaded || ds.doc == nil {
		p.clearFind()
		p.reportFind(FindResult{Query: query, Final: true}, true)
		return
	}
	if f.on && f.ds == ds && f.query == query && f.cs == o.CaseSensitive && o.FindNext {
		p.findMove(o.Backward)
		return
	}
	// a new search, starting from the active match or the viewport top
	var refNode *dom.Node
	refOff := 0
	if f.on && f.ds == ds && f.active >= 0 && f.active < len(f.matches) {
		m := f.matches[f.active]
		refNode, refOff = m.StartNode, m.StartOffset
	} else if sel := ds.doc.Selection(); sel != nil && !sel.IsCollapsed() {
		if r := sel.Range(); r != nil && r.StartContainer() != nil && r.StartContainer().OwnerDocument == ds.doc {
			refNode, refOff = r.StartContainer(), r.StartOffset()
		}
	}
	epoch := f.epoch + 1
	*f = findState{on: true, ds: ds, query: query, cs: o.CaseSensitive, active: -1, backward: o.Backward,
		refNode: refNode, refOff: refOff, refY: ds.scrollY, scroll: true, gen: f.gen, epoch: epoch}
	t := ds.layoutTree()
	if t == nil {
		f.final = true
		p.findUpdate(nil, true)
		return
	}
	f.tree, f.docVer = t, ds.doc.Version
	f.finder = t.NewTextFinder(query, layout.FindTextOptions{CaseSensitive: f.cs, MaxMatches: findMaxMatches})
	p.findStep()
}

// findStep runs one step of the current search.
func (p *Page) findStep() {
	f := &p.findSt
	if !f.on || f.final || f.finder == nil {
		return
	}
	ds := f.ds
	if ds != p.cur || ds.unloaded {
		p.findNavigated()
		return
	}
	t := ds.layoutTree()
	if t != nil && t != f.tree && f.restarts < findMaxRestarts {
		f.restarts++
		f.tree, f.docVer = t, ds.doc.Version
		f.finder = t.NewTextFinder(f.query, layout.FindTextOptions{CaseSensitive: f.cs, MaxMatches: findMaxMatches})
		f.matches, f.scanFrom = nil, 0
		if f.active >= 0 {
			f.active = -1
		}
	}
	done := f.finder.Step(time.Now().Add(findStepBudget))
	f.matches = f.finder.Matches()
	f.final, f.capped = done, f.finder.Capped()
	if done {
		f.finder = nil
	}
	p.findUpdate(t, true)
	if !done {
		epoch := f.epoch
		p.post("find", func() {
			if p.findSt.epoch == epoch {
				p.findStep()
			}
		})
	}
}

// findUpdate publishes matches: highlights, the active match (chosen
// when still undetermined), scrolling and the OnFind report.
func (p *Page) findUpdate(t *layout.Tree, force bool) {
	f := &p.findSt
	n := len(f.matches)
	if f.active >= n {
		f.active = n - 1
	}
	p.setFindHighlights(t)
	if f.active < 0 && n > 0 {
		p.chooseActive(t)
		if f.active >= 0 {
			p.setFindHighlights(t)
		}
	}
	if f.active >= 0 && f.pending != 0 {
		for f.pending > 0 && f.active < n-1 {
			f.active++
			f.pending--
		}
		for f.pending < 0 && f.active > 0 {
			f.active--
			f.pending++
		}
		if f.final && f.pending != 0 {
			if f.pending > 0 {
				f.active = 0
			} else {
				f.active = n - 1
			}
			f.pending = 0
		}
		p.setFindHighlights(t)
	}
	if f.scroll && f.active >= 0 && t != nil {
		f.scroll = false
		if p.revealMatch(f.ds, f.active) {
			// (page script ran: beforematch handlers)
			if !f.on || f.ds != p.cur || f.ds.unloaded || f.active < 0 || f.active >= len(f.matches) {
				return
			}
			if t = f.ds.layoutTree(); t == nil {
				return
			}
			p.setFindHighlights(t)
		}
		p.scrollToMatch(f.ds, t, f.active)
	}
	p.reportFind(p.findResult(), force)
}

func (p *Page) findResult() FindResult {
	f := &p.findSt
	return FindResult{Query: f.query, Active: f.active + 1, Total: len(f.matches), Final: f.final, Capped: f.capped}
}

func (p *Page) reportFind(r FindResult, force bool) {
	f := &p.findSt
	if !force && f.reported && f.last == r {
		return
	}
	f.last, f.reported = r, true
	if p.cfg.OnFind != nil {
		p.cfg.OnFind(r)
	}
}

// setFindHighlights rebuilds the highlights from the matches and hands
// them to t (the paint paths do it too: syncFind).
func (p *Page) setFindHighlights(t *layout.Tree) {
	f := &p.findSt
	hl := make([]layout.Highlight, len(f.matches))
	for i, m := range f.matches {
		hl[i] = layout.Highlight{StartNode: m.StartNode, StartOffset: m.StartOffset, EndNode: m.EndNode, EndOffset: m.EndOffset,
			Active: i == f.active}
	}
	f.hl = hl
	f.gen++
	p.dirty = true
	if t != nil {
		t.Highlights, t.HighlightGen = f.hl, f.gen
	}
}

// matchRects returns, per match, the union of its highlight rectangles
// (ok false when it has none).
func matchRects(t *layout.Tree, n int) ([]geom.Rect, []bool) {
	rs := make([]geom.Rect, n)
	ok := make([]bool, n)
	if t == nil {
		return rs, ok
	}
	for _, hr := range t.HighlightRects() {
		if hr.Index < 0 || hr.Index >= n {
			continue
		}
		if !ok[hr.Index] {
			rs[hr.Index], ok[hr.Index] = hr.Rect, true
		} else {
			rs[hr.Index] = rs[hr.Index].Union(hr.Rect)
		}
	}
	return rs, ok
}

// chooseActive picks the active match of a new search (see the overview);
// it stays undetermined (-1) while a forward search has not found a match
// past the reference yet, or a backward search is not complete.
func (p *Page) chooseActive(t *layout.Tree) {
	f := &p.findSt
	n := len(f.matches)
	useDOM := f.refNode != nil && f.refNode.IsConnected()
	var rects []geom.Rect
	var has []bool
	if !useDOM {
		rects, has = matchRects(t, n)
	}
	after := func(i int) bool {
		m := f.matches[i]
		if useDOM {
			c, ok := comparePos(m.StartNode, m.StartOffset, f.refNode, f.refOff)
			return ok && c >= 0
		}
		return has[i] && rects[i].Max.Y > f.refY
	}
	if f.backward {
		if !f.final {
			return
		}
		f.active = n - 1
		for i := n - 1; i >= 0; i-- {
			if !after(i) {
				f.active = i
				break
			}
		}
		return
	}
	for i := f.scanFrom; i < n; i++ {
		if after(i) {
			f.active = i
			return
		}
	}
	f.scanFrom = n
	if f.final {
		f.active = 0
	}
}

// comparePos compares two DOM boundary points (ok false when they are in
// different trees).
func comparePos(an *dom.Node, ao int, bn *dom.Node, bo int) (int, bool) {
	if an == bn {
		switch {
		case ao < bo:
			return -1, true
		case ao > bo:
			return 1, true
		}
		return 0, true
	}
	c := an.CompareDocumentPosition(bn)
	if c&dom.DocumentPositionDisconnected != 0 {
		return 0, false
	}
	if c&dom.DocumentPositionFollowing != 0 {
		return -1, true
	}
	return 1, true
}

// findMove moves the active match (FindNext).
func (p *Page) findMove(backward bool) {
	f := &p.findSt
	n := len(f.matches)
	f.scroll = true
	switch {
	case n == 0:
	case f.active < 0:
		if backward {
			f.pending--
		} else {
			f.pending++
		}
	case backward && f.active > 0:
		f.active--
	case backward:
		f.active = n - 1 // (the last found so far while incomplete)
	case f.active < n-1:
		f.active++
	case f.final:
		f.active = 0
	default:
		f.pending++ // past the matches found so far: wait for more
	}
	var t *layout.Tree
	if f.ds == p.cur && !f.ds.unloaded {
		t = f.ds.layoutTree()
	}
	p.findUpdate(t, true)
}

// revealMatch runs the HTML ancestor revealing algorithm for match i when
// it is in revealable hidden content: from the match up the flat tree, a
// closed <details> whose summary does not contain it is opened, and a
// hidden=until-found element gets a beforematch event (bubbling), then
// loses its hidden attribute. It reports whether anything was revealed.
func (p *Page) revealMatch(ds *docState, i int) bool {
	f := &p.findSt
	if i < 0 || i >= len(f.matches) || !f.matches[i].Hidden {
		return false
	}
	m := f.matches[i]
	var todo []*dom.Node
	prev := m.StartNode
	for n, k := m.StartNode.FlatTreeParent(), 0; n != nil && k < 4096; n, k = n.FlatTreeParent(), k+1 {
		if n.IsHTMLElement("details") && !n.HasAttribute("open") {
			var summary *dom.Node
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.IsHTMLElement("summary") {
					summary = c
					break
				}
			}
			if prev != summary {
				todo = append(todo, n)
			}
		} else if layout.IsUntilFound(n) {
			todo = append(todo, n)
		}
		prev = n
	}
	if len(todo) == 0 {
		return false
	}
	if !f.final {
		// a restart of the search (new layout) picks this match again
		f.refNode, f.refOff, f.backward = m.StartNode, m.StartOffset, false
	}
	for _, n := range todo {
		if ds.unloaded {
			break
		}
		if n.IsHTMLElement("details") {
			n.SetBoolAttr("open", true)
			continue
		}
		if !layout.IsUntilFound(n) {
			continue // a beforematch handler revealed it already
		}
		ds.dispatch(n, dom.NewEvent("beforematch", true, false))
		if layout.IsUntilFound(n) {
			n.RemoveAttribute("hidden")
		}
	}
	p.dirty = true
	return true
}

// scrollToMatch scrolls match i into view (centred if needed), in its
// scroll containers and the viewport.
func (p *Page) scrollToMatch(ds *docState, t *layout.Tree, i int) {
	f := &p.findSt
	if i < 0 || i >= len(f.matches) {
		return
	}
	rects, has := matchRects(t, len(f.matches))
	if !has[i] {
		return
	}
	r := rects[i]
	o := webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignCenterIfNeeded, Inline: webapi.ScrollAlignCenterIfNeeded}
	el := f.matches[i].StartNode.FlatTreeParent()
	for el != nil && el.Type != dom.ElementNode {
		el = el.FlatTreeParent()
	}
	if el == nil {
		return
	}
	// scrollRectIntoView skips its starting element (an element target
	// does not scroll itself), but the text's parent may be the scroller
	if cs := ds.res.Style(el); cs != nil && el != ds.doc.DocumentElement() && el != ds.doc.Body() && scrollsInto(cs, containAny) {
		ds.alignIn(t, el, cs, &r, o)
	}
	ds.scrollRectIntoView(el, r, o, 0)
}

// stopFind ends find-in-page (StopFind). With selectActive, the end state
// is Chromium's (TextFinder::SetFindEndstateFocusAndSelection): the
// nearest focusable flat-tree ancestor of the active match gets the focus
// (without scrolling; none: the focus is cleared), so that Enter follows
// a link the match is in, and the match becomes the selection.
func (p *Page) stopFind(selectActive bool) {
	f := &p.findSt
	if f.on && selectActive && f.ds == p.cur && !f.ds.unloaded && f.active >= 0 && f.active < len(f.matches) {
		m := f.matches[f.active]
		ds := f.ds
		if m.StartNode.IsConnected() && m.EndNode.IsConnected() && m.StartNode.OwnerDocument == ds.doc {
			if el := focusableAncestor(m.StartNode); el != ds.doc.Focused() {
				ds.focus(el, false) // (page script may run: focus/blur events)
			}
			if p.findSt.ds == ds && ds == p.cur && !ds.unloaded && m.StartNode.IsConnected() && m.EndNode.IsConnected() {
				_ = ds.doc.Selection().SetBaseAndExtent(m.StartNode, m.StartOffset, m.EndNode, m.EndOffset)
			}
		}
	}
	p.clearFind()
}

// clearFind drops the find state; the next frame removes the highlights.
func (p *Page) clearFind() {
	f := &p.findSt
	if f.on || len(f.hl) > 0 {
		p.dirty = true
	}
	*f = findState{gen: f.gen + 1, epoch: f.epoch + 1}
}

// findNavigated ends find after a navigation (another document is
// current) and tells the UI.
func (p *Page) findNavigated() {
	f := &p.findSt
	q := f.query
	p.clearFind()
	p.reportFind(FindResult{Query: q, Final: true}, true)
}

// syncFind hands the find highlights to t before painting (called by
// syncSelection on every paint path), revalidates them on a new tree and
// schedules a background search after DOM changes.
func (ds *docState) syncFind(t *layout.Tree) {
	p := ds.p
	f := &p.findSt
	if !f.on || f.ds != ds {
		if t.Highlights != nil {
			t.Highlights, t.HighlightGen = nil, 0
		}
		if f.on && ds == p.cur && f.ds != ds {
			p.findNavigated()
		}
		return
	}
	if f.final && t != f.tree {
		f.tree = t
		if ds.doc.Version != f.docVer {
			p.revalidateFind(t)
			p.scheduleFindRerun()
		}
	}
	if t.HighlightGen != f.gen || len(t.Highlights) != len(f.hl) {
		t.Highlights, t.HighlightGen = f.hl, f.gen
	}
}

// revalidateFind drops the matches whose boundary nodes left the document
// (or whose offsets passed the end of their text).
func (p *Page) revalidateFind(t *layout.Tree) {
	f := &p.findSt
	valid := func(n *dom.Node, off int) bool {
		return n != nil && n.Type == dom.TextNode && n.OwnerDocument == f.ds.doc && n.IsConnected() && off >= 0 && off <= len(n.Data)
	}
	var keep []layout.TextMatch
	active := -1
	for i, m := range f.matches {
		if valid(m.StartNode, m.StartOffset) && valid(m.EndNode, m.EndOffset) {
			if i == f.active {
				active = len(keep)
			}
			keep = append(keep, m)
		}
	}
	if len(keep) == len(f.matches) {
		return
	}
	f.matches, f.active = keep, active
	if f.active < 0 && len(keep) > 0 {
		f.active = 0
	}
	p.setFindHighlights(t)
	p.reportFind(p.findResult(), false)
}

// scheduleFindRerun searches again findRerunDelay from now (once at a
// time), in the background.
func (p *Page) scheduleFindRerun() {
	f := &p.findSt
	if f.rerunAt {
		return
	}
	f.rerunAt = true
	epoch := f.epoch
	time.AfterFunc(findRerunDelay, func() {
		p.post("find", func() {
			if p.findSt.epoch == epoch {
				p.findRerunStep(true)
			}
		})
	})
}

// findRerunStep runs a step of the background search; on completion its
// matches replace the current ones, keeping the active match's place.
func (p *Page) findRerunStep(start bool) {
	f := &p.findSt
	ds := f.ds
	if !f.on || !f.final {
		f.rerunAt = false
		return
	}
	if ds != p.cur || ds.unloaded {
		p.findNavigated()
		return
	}
	t := ds.layoutTree()
	if t == nil {
		f.rerunAt = false
		return
	}
	if start || t != f.rrTree && f.rrRestarts < findMaxRestarts {
		if !start {
			f.rrRestarts++
		}
		f.rrTree, f.rrVer = t, ds.doc.Version
		f.rr = t.NewTextFinder(f.query, layout.FindTextOptions{CaseSensitive: f.cs, MaxMatches: findMaxMatches})
	}
	if !f.rr.Step(time.Now().Add(findStepBudget)) {
		epoch := f.epoch
		p.post("find", func() {
			if p.findSt.epoch == epoch {
				p.findRerunStep(false)
			}
		})
		return
	}
	// swap, keeping the place of the active match
	var refNode *dom.Node
	refOff := 0
	if f.active >= 0 && f.active < len(f.matches) {
		refNode, refOff = f.matches[f.active].StartNode, f.matches[f.active].StartOffset
	}
	f.matches, f.capped = f.rr.Matches(), f.rr.Capped()
	f.tree, f.docVer = f.rrTree, f.rrVer
	f.rr, f.rrTree, f.rrRestarts, f.rerunAt = nil, nil, 0, false
	f.active, f.scanFrom, f.backward, f.pending, f.scroll = -1, 0, false, 0, false
	f.refNode, f.refOff, f.refY = refNode, refOff, ds.scrollY
	p.findUpdate(t, false)
	if ds.doc.Version != f.docVer {
		p.scheduleFindRerun() // changed again meanwhile
	}
}

// rectsChanged returns the document rectangles to repaint when the
// highlight rectangles (selection and find) change from old to cur: none
// when equal, both lists when short, else the rectangles that are in only
// one of them (a pixel covered by the same highlights before and after
// paints the same).
func rectsChanged(old, cur []geom.Rect) []geom.Rect {
	if len(old) == len(cur) && (len(old) == 0 || &old[0] == &cur[0]) || rectsEqual(old, cur) {
		return nil
	}
	if len(old)+len(cur) <= 64 {
		return append(append([]geom.Rect(nil), old...), cur...)
	}
	count := make(map[geom.Rect]int, len(cur))
	for _, r := range cur {
		count[r]++
	}
	var out []geom.Rect
	for _, r := range old {
		if count[r] > 0 {
			count[r]--
		} else {
			out = append(out, r)
		}
	}
	for _, r := range cur {
		if count[r] > 0 {
			count[r]--
			out = append(out, r)
		}
	}
	return out
}

// truncateRunes cuts s after n runes.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	k := 0
	for i := range s {
		if k == n {
			return s[:i]
		}
		k++
	}
	return s
}
