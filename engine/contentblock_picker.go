package engine

import (
	"image"
	"math"
	"net/url"
	"strconv"
	"strings"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/style"
)

// The element picker and zapper (uBlock Origin's "Block element…").
//
// The picker is browser chrome: the UI draws the highlight and the panel
// over the page and sends the pointer here instead of to the page, so no
// DOM event is dispatched and nothing in the document changes while
// picking (the page cannot observe or spoof it). The engine only
// hit-tests the page (descending into frames, same-origin or not: each
// is a document of this page), proposes cosmetic filters for the picked
// element scoped to its document's host (most specific first), previews
// one (a user-origin hiding sheet, like the filter once created), and
// zaps: hides the element until the page is left (cbHiddenZapped, no DOM
// change; PickerUnzap takes the latest zap back). Callbacks run on the
// page's event loop goroutine.

// PickInfo describes the element under the picker.
type PickInfo struct {
	OK    bool
	Rect  image.Rectangle // border box in page frame device px (the highlight)
	Label string          // "div#main.ad-box"
	// Filters are candidate cosmetic filters for the picked element,
	// most specific first ("example.com##div.ad > img"); only from
	// PickerSelect and PickerParent.
	Filters []string
	// Up/Down: PickerParent can move to the parent / back to a child.
	Up, Down bool
	// Matches (PickerPreview): the elements the filter hides, at most
	// maxPickRects, and their number.
	Matches []image.Rectangle
	Count   int
	// Modal: the picked element is (inside) a fixed box covering more
	// than half of the viewport, such as a consent wall, which usually
	// comes with a scroll lock on html/body. Unlock are the filters that
	// undo it on the page's site (`host##html:style(overflow: auto
	// !important)`, same for body); zapping a modal undoes it at once,
	// PickerUnlockScroll on request.
	Modal  bool
	Unlock []string
}

// scrollUnlockCSS undoes html/body scroll locks (user origin, so it
// beats the page's !important).
const scrollUnlockCSS = "html,body{overflow:auto!important}"

// pickModal reports whether n is (inside) a position: fixed box and
// covers more than half of the top-level viewport.
func (ds *docState) pickModal(n *dom.Node) bool {
	t := ds.layoutTree()
	if t == nil || ds.res == nil {
		return false
	}
	bb, ok := t.BorderBox(n)
	if !ok {
		return false
	}
	r := agentToViewport(ds, bb)
	top := ds
	for top.parent != nil {
		top = top.parent
	}
	vp := top.viewport()
	r = r.Intersect(geom.RectXYWH(0, 0, vp.W, vp.H))
	if vp.W <= 0 || vp.H <= 0 || r.Empty() || r.W()*r.H() < 0.5*vp.W*vp.H {
		return false
	}
	for d, e, i := ds, n, 0; e != nil && i < 32; i++ {
		if e.Type == dom.ElementNode {
			if cs := d.res.Style(e); cs != nil && cs.GetPropertyValue("position") == "fixed" {
				return true
			}
		}
		if e.Parent == nil || e.Parent.Type != dom.ElementNode {
			// a frame's document: continue with the frame element
			if d.parent == nil || d.frameEl == nil || d.parent.res == nil {
				break
			}
			d, e = d.parent, d.frameEl
			continue
		}
		e = e.Parent
	}
	return false
}

// pickUnlock undoes the scroll lock of the top-level document.
func (p *Page) pickUnlock() {
	ds := p.cur
	if ds == nil || ds.cb.scrollUnlocked || len(ds.cb.pickSheets) >= 256 {
		return
	}
	ds.cb.scrollUnlocked = true
	ds.cb.pickSheets = append(ds.cb.pickSheets, css.ParseStylesheet(scrollUnlockCSS, "", css.OriginUser))
	ds.applyUserSheets()
	ds.cbRestyle()
	p.dirty = true
}

// PickerUnlockScroll undoes html/body scroll locks on the page now (with
// PickInfo.Unlock saved as filters, for later visits too).
func (p *Page) PickerUnlockScroll() {
	p.post("contentblock", p.pickUnlock)
}

// pickState is the picker's state on the page (pageCB.pick).
type pickState struct {
	ds    *docState
	node  *dom.Node   // the picked element
	chain []*dom.Node // node and the elements PickerParent went up from (chain[0]: deepest)
	// zaps are the elements zapped since the picker started, latest
	// last (PickerUnzap)
	zaps []pickZap
	// preview is the document showing the preview sheet
	preview *docState
}

type pickZap struct {
	ds *docState
	n  *dom.Node
}

// maxPickZaps bounds the zaps PickerUnzap can take back.
const maxPickZaps = 256

const (
	maxPickRects   = 200
	maxPickWalk    = 200_000
	maxPickClasses = 3
)

// PickerHover reports the element at (x, y) (page frame device px) for
// the highlight. fn runs on the page goroutine.
func (p *Page) PickerHover(x, y int, fn func(PickInfo)) {
	p.pickPost(fn, func() {
		ds, n := p.pickAt(x, y)
		fn(p.pickInfo(ds, n, false))
	})
}

// PickerSelect picks the element at (x, y) and proposes filters for it.
func (p *Page) PickerSelect(x, y int, fn func(PickInfo)) {
	p.pickPost(fn, func() {
		ds, n := p.pickAt(x, y)
		old := p.cb.pick
		p.cb.pick = pickState{zaps: old.zaps, preview: old.preview}
		if n != nil {
			p.cb.pick.ds, p.cb.pick.node, p.cb.pick.chain = ds, n, []*dom.Node{n}
		}
		fn(p.pickInfo(ds, n, true))
	})
}

// PickerParent moves the picked element to its parent (delta > 0) or
// back towards the element first picked (delta < 0).
func (p *Page) PickerParent(delta int, fn func(PickInfo)) {
	p.pickPost(fn, func() {
		st := &p.cb.pick
		if st.node == nil || st.ds == nil || !st.ds.current() || !st.node.IsConnected() {
			fn(PickInfo{})
			return
		}
		switch {
		case delta > 0:
			if par := pickParent(st.ds, st.node); par != nil && len(st.chain) < 64 {
				st.node = par
				st.chain = append(st.chain, par)
			}
		case delta < 0 && len(st.chain) > 1:
			st.chain = st.chain[:len(st.chain)-1]
			st.node = st.chain[len(st.chain)-1]
		}
		fn(p.pickInfo(st.ds, st.node, true))
	})
}

// PickerPreview reports the elements filter (a cosmetic rule) matches in
// the page and, with hide, hides them as the filter would; "" ends the
// preview.
func (p *Page) PickerPreview(filter string, hide bool, fn func(PickInfo)) {
	p.pickPost(fn, func() {
		ds := p.cur
		if st := &p.cb.pick; st.ds != nil && st.ds.current() {
			ds = st.ds // the picked element's document (a frame's)
		}
		if ds == nil || ds.doc == nil {
			if fn != nil {
				fn(PickInfo{})
			}
			return
		}
		if prev := p.cb.pick.preview; prev != nil && prev != ds {
			prev.pickSetPreview(nil)
		}
		var info PickInfo
		sheet := (*css.Stylesheet)(nil)
		if _, sel, ok := contentblock.CosmeticSelector(filter); ok {
			info.OK = true
			if sl, err := css.ParseSelector(sel); err == nil {
				info.Matches, info.Count = ds.pickMatches(sl)
			}
			if hide {
				sheet = css.ParseStylesheet(sel+"{display:none!important}", "", css.OriginUser)
			}
		}
		ds.pickSetPreview(sheet)
		p.cb.pick.preview = nil
		if sheet != nil {
			p.cb.pick.preview = ds
		}
		if fn != nil {
			fn(info)
		}
	})
}

// pickSetPreview installs (or with nil removes) the picker's preview
// sheet in ds.
func (ds *docState) pickSetPreview(sheet *css.Stylesheet) {
	if ds == nil || ds.unloaded || sheet == ds.cb.previewSheet {
		return
	}
	ds.cb.previewSheet = sheet
	ds.applyUserSheets()
	ds.cbRestyle()
	ds.p.dirty = true
}

// pickEndPreview removes the preview wherever it is.
func (p *Page) pickEndPreview() {
	if prev := p.cb.pick.preview; prev != nil {
		prev.pickSetPreview(nil)
	}
	if ds := p.cur; ds != nil {
		ds.pickSetPreview(nil)
	}
	p.cb.pick.preview = nil
}

// PickerCommit keeps filter applied to the current page (the UI adds it
// to the user's filters: "Create") and ends the preview.
func (p *Page) PickerCommit(filter string) {
	p.post("contentblock", func() {
		ds := p.cur
		if st := &p.cb.pick; st.ds != nil && st.ds.current() {
			ds = st.ds
		}
		if ds == nil {
			return
		}
		p.pickEndPreview()
		if _, sel, ok := contentblock.CosmeticSelector(filter); ok && len(ds.cb.pickSheets) < 256 {
			ds.cb.pickSheets = append(ds.cb.pickSheets, css.ParseStylesheet(sel+"{display:none!important}", "", css.OriginUser))
		}
		p.cb.pick = pickState{}
		ds.applyUserSheets()
		ds.cbRestyle()
		p.dirty = true
	})
}

// PickerZap hides the picked element (or the element at x, y when none
// is picked) until the page is left.
func (p *Page) PickerZap(x, y int, fn func(bool)) {
	p.post("contentblock", func() {
		st := &p.cb.pick
		ds, n := st.ds, st.node
		if n == nil || ds == nil || !ds.current() || !n.IsConnected() {
			ds, n = p.pickAt(x, y)
		}
		ok := false
		if ds != nil && n != nil {
			modal := ds.pickModal(n)
			ds.cbHide(n, cbHiddenZapped, true)
			ok = ds.cb.hidden[n]&cbHiddenZapped != 0
			if ok && modal {
				p.pickUnlock() // a consent wall's scroll lock goes with it
			}
		}
		p.pickEndPreview()
		zaps := st.zaps
		if ok {
			if len(zaps) >= maxPickZaps {
				zaps = append(zaps[:0], zaps[1:]...)
			}
			zaps = append(zaps, pickZap{ds, n})
		}
		p.cb.pick = pickState{zaps: zaps}
		if fn != nil {
			fn(ok)
		}
	})
}

// PickerUnzap shows the latest zapped element again (zap mode's undo);
// fn (optional) gets whether there was one.
func (p *Page) PickerUnzap(fn func(bool)) {
	if !p.post("contentblock", func() {
		st := &p.cb.pick
		ok := false
		for len(st.zaps) > 0 && !ok {
			z := st.zaps[len(st.zaps)-1]
			st.zaps = st.zaps[:len(st.zaps)-1]
			if z.ds != nil && z.ds.current() && z.ds.cb.hidden[z.n]&cbHiddenZapped != 0 {
				z.ds.cbHide(z.n, cbHiddenZapped, false)
				ok = true
			}
		}
		if fn != nil {
			fn(ok)
		}
	}) && fn != nil {
		fn(false)
	}
}

// PickerEnd leaves the picker: the preview goes, created filters and
// zapped elements stay.
func (p *Page) PickerEnd() {
	p.post("contentblock", func() {
		p.pickEndPreview()
		p.cb.pick = pickState{}
	})
}

// pickPost runs task on the page goroutine; if the page's queue refuses
// it (closed, or flooded by the page) fn still gets an empty answer, so
// the picker UI never waits forever.
func (p *Page) pickPost(fn func(PickInfo), task func()) {
	if !p.post("contentblock", task) && fn != nil {
		fn(PickInfo{})
	}
}

// maxPickFrameDepth bounds the frames pickAt descends into.
const maxPickFrameDepth = 16

// pickAt hit-tests the page at a page frame point: the top-level
// document, or the frame (at any depth, same-origin or cross-origin)
// under the point. A point on a frame document's root or body picks
// the frame element in its parent.
func (p *Page) pickAt(x, y int) (*docState, *dom.Node) {
	ds := p.cur
	if ds == nil || ds.doc == nil || ds.unloaded || ds.ipage != nil || p.dpr <= 0 || p.cb.blockShown.Load() == ds {
		return nil, nil // (the block page shows the blocked URL: still ours)
	}
	switch strings.ToLower(ds.url.Scheme) {
	case "http", "https":
	default:
		return nil, nil // internal pages, files, error pages
	}
	vx, vy := float64(x)/p.dpr, float64(y)/p.dpr
	vp := ds.viewport()
	if vx < 0 || vy < 0 || vx >= vp.W || vy >= vp.H || math.IsNaN(vx) {
		return nil, nil
	}
	for i := 0; i < maxPickFrameDepth; i++ {
		child, r := ds.frameAt(vx, vy)
		if child == nil || child.doc == nil || child.unloaded || child.url == nil {
			break
		}
		switch strings.ToLower(child.url.Scheme) {
		case "http", "https", "about", "data", "blob":
		default:
			i = maxPickFrameDepth // a frame we do not filter: pick its element
			continue
		}
		vx, vy, ds = vx-r.Min.X, vy-r.Min.Y, child
	}
	t := ds.layoutTree()
	if t == nil {
		return nil, nil
	}
	n, _ := ds.hitNode(t, vx, vy)
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	if n == nil || n == ds.doc.DocumentElement() || n == ds.doc.Body() {
		if ds.parent != nil && ds.frameEl != nil && ds.parent.current() {
			return ds.parent, ds.frameEl // the frame as a whole
		}
		return ds, nil
	}
	return ds, n
}

// pickParent is the element above n worth picking (not html or body).
func pickParent(ds *docState, n *dom.Node) *dom.Node {
	par := n.Parent
	if par == nil || par.Type != dom.ElementNode || par == ds.doc.DocumentElement() || par == ds.doc.Body() {
		return nil
	}
	return par
}

func (p *Page) pickInfo(ds *docState, n *dom.Node, filters bool) PickInfo {
	if ds == nil || n == nil {
		return PickInfo{}
	}
	info := PickInfo{OK: true, Label: pickLabel(n)}
	if t := ds.layoutTree(); t != nil {
		if bb, ok := t.BorderBox(n); ok {
			info.Rect = p.toDevice(agentToViewport(ds, bb))
		}
	}
	if filters {
		info.Filters = pickFilters(pickHost(ds), n)
		st := &p.cb.pick
		info.Up = pickParent(ds, n) != nil
		info.Down = len(st.chain) > 1 && st.node == n
		if ds.pickModal(n) && p.cur != nil && p.cur.url != nil {
			if h := pickHost(p.cur); h != "" {
				info.Modal = true
				info.Unlock = []string{h + "##html:style(overflow: auto !important)", h + "##body:style(overflow: auto !important)"}
			}
		}
	}
	return info
}

// toDevice converts a viewport rectangle (CSS px) to page frame device px.
func (p *Page) toDevice(r geom.Rect) image.Rectangle {
	d := p.dpr
	return image.Rect(int(math.Floor(r.Min.X*d)), int(math.Floor(r.Min.Y*d)), int(math.Ceil(r.Max.X*d)), int(math.Ceil(r.Max.Y*d)))
}

// pickMatches returns the rectangles of the elements sl matches in the
// top-level document (bounded) and their number.
func (ds *docState) pickMatches(sl css.SelectorList) ([]image.Rectangle, int) {
	t := ds.layoutTree()
	var rects []image.Rectangle
	count, walked := 0, 0
	ds.doc.Node.Walk(func(n *dom.Node) bool {
		walked++
		if walked > maxPickWalk {
			return false
		}
		if n.Type != dom.ElementNode {
			return true
		}
		if sl.Matches(style.Element(n)) {
			count++
			if t != nil && len(rects) < maxPickRects {
				if bb, ok := t.BorderBox(n); ok {
					rects = append(rects, ds.p.toDevice(agentToViewport(ds, bb)))
				}
			}
			return false // descendants are hidden with it
		}
		return true
	})
	return rects, count
}

// pickHost is the host filters are scoped to (without "www."): the
// document's, or for about:blank, srcdoc, data: and blob: frames their
// nearest ancestor's with a web URL (whose rules apply to them).
func pickHost(ds *docState) string {
	u := ds.url
	for a := ds.parent; cbOpaqueScheme(u) && a != nil; a = a.parent {
		u = a.url
	}
	if u == nil {
		return ""
	}
	// "www.com" stays (a rule for "com" would apply to every .com site);
	// IPv6 literals cannot be named in a rule: no filters
	return contentblock.RuleHost(u.Hostname())
}

// cssIdent reports whether s can be written as a CSS identifier as is
// (ASCII only, no escapes needed).
func cssIdent(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	letter := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' }
	i := 0
	if s[0] == '-' {
		i = 1
	}
	if i >= len(s) || !letter(s[i]) {
		return false
	}
	for ; i < len(s); i++ {
		if c := s[i]; !letter(c) && !(c >= '0' && c <= '9') && c != '-' {
			return false
		}
	}
	return true
}

// pickTag is n's tag as written in a selector ("" for odd names).
func pickTag(n *dom.Node) string {
	if n.Namespace != dom.NamespaceHTML && n.Namespace != "" || !cssIdent(n.LocalName) {
		return ""
	}
	return n.LocalName
}

// pickFragile reports names that look generated and change between
// page loads or deployments (`sp_message_iframe_1533641`, `css-1x2y3z`
// with a run of 3+ digits).
func pickFragile(s string) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			if run++; run >= 3 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// pickID is n's id if it is usable and stable ("" otherwise).
func pickID(n *dom.Node) string {
	if id := n.ID(); cssIdent(id) && !pickFragile(id) {
		return id
	}
	return ""
}

// pickClasses are n's classes usable in a selector (at most a few),
// stable ones only unless all look generated.
func pickClasses(n *dom.Node) []string {
	var out, fragile []string
	for _, c := range n.ClassList() {
		if !cssIdent(c) {
			continue
		}
		if pickFragile(c) {
			fragile = append(fragile, c)
		} else if len(out) < maxPickClasses {
			out = append(out, c)
		}
	}
	if len(out) == 0 && len(fragile) > 0 {
		out = fragile[:min(len(fragile), maxPickClasses)]
	}
	return out
}

func pickLabel(n *dom.Node) string {
	s := pickTag(n)
	if s == "" {
		s = "*"
	}
	if id := n.ID(); cssIdent(id) {
		s += "#" + id
	}
	for _, c := range pickClasses(n) {
		s += "." + c
	}
	return s
}

// pickCompound is a compound selector for n: tag, id or classes, and
// with nth its position among siblings of the same tag.
func pickCompound(n *dom.Node, nth bool) string {
	s := pickTag(n)
	if id := pickID(n); id != "" {
		return s + "#" + id
	}
	for _, c := range pickClasses(n) {
		s += "." + c
	}
	if s == "" {
		s = "*"
	}
	if nth && n.Parent != nil {
		k, same := 0, 0
		for c := n.Parent.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode && c.LocalName == n.LocalName {
				same++
				if c == n {
					k = same
				}
			}
		}
		if same > 1 {
			s += ":nth-of-type(" + strconv.Itoa(k) + ")"
		}
	}
	return s
}

// pickAttrPrefix is a [src^=…] / [href^=…] condition for an element
// loading or linking an http(s) URL: the URL up to its last '/'.
func pickAttrPrefix(n *dom.Node) string {
	attr := ""
	switch {
	case n.IsHTMLElement("img"), n.IsHTMLElement("iframe"), n.IsHTMLElement("embed"), n.IsHTMLElement("video"),
		n.IsHTMLElement("audio"), n.IsHTMLElement("source"):
		attr = "src"
	case n.IsHTMLElement("a"):
		attr = "href"
	default:
		return ""
	}
	v := n.GetAttr(attr)
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	pre := u.Scheme + "://" + u.Host + "/"
	if i := strings.LastIndexByte(u.EscapedPath(), '/'); i > 0 {
		pre = u.Scheme + "://" + u.Host + u.EscapedPath()[:i+1]
	}
	if len(pre) > 200 || strings.ContainsAny(pre, "\"\\\n") {
		return ""
	}
	if !strings.HasPrefix(v, pre) {
		return "" // the attribute is spelled otherwise (relative, escaped)
	}
	return "[" + attr + "^=\"" + pre + "\"]"
}

// pickFilters proposes cosmetic filters for n on host, most specific
// first: the full path, the element with its parent, its id or classes,
// what it loads, its most telling class.
func pickFilters(host string, n *dom.Node) []string {
	if host == "" {
		return nil // a host no rule can name (IPv6): never a rule for every site
	}
	var sels []string
	add := func(s string) {
		if s == "" || s == "*" {
			return
		}
		for _, x := range sels {
			if x == s {
				return
			}
		}
		if contentblock.ValidSelector(s) {
			sels = append(sels, s)
		}
	}
	// the path up to an ancestor with an id (or 6 levels)
	var parts []string
	for e, i := n, 0; e != nil && e.Type == dom.ElementNode && i < 6; e, i = e.Parent, i+1 {
		if e.LocalName == "html" || e.LocalName == "body" && e.Parent != nil && e.Parent.LocalName == "html" {
			parts = append([]string{e.LocalName}, parts...)
			break
		}
		parts = append([]string{pickCompound(e, true)}, parts...)
		if pickID(e) != "" {
			break
		}
	}
	// what it loads first: stable where ids and classes are generated
	// (`iframe[src^="https://cmp.example/"]`)
	tag := pickTag(n)
	attr := pickAttrPrefix(n)
	if attr != "" {
		add(tag + attr)
	}
	add(strings.Join(parts, " > "))
	own := pickCompound(n, false)
	if par := n.Parent; par != nil && par.Type == dom.ElementNode && par.LocalName != "body" && par.LocalName != "html" {
		if pc := pickCompound(par, false); pc != pickTag(par) {
			add(pc + " > " + own)
		}
	}
	if id := pickID(n); id != "" {
		add(tag + "#" + id)
		add("#" + id)
	}
	cls := pickClasses(n)
	if len(cls) > 0 {
		add(tag + "." + strings.Join(cls, "."))
	}
	if len(cls) > 1 {
		add("." + strings.Join(cls, "."))
	}
	if len(cls) > 0 {
		add("." + cls[0])
	}
	if len(sels) == 0 {
		add(own)
	}
	out := make([]string, 0, len(sels))
	for _, s := range sels {
		out = append(out, host+"##"+s)
	}
	return out
}
