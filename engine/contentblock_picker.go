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
// hit-tests the top-level document, proposes cosmetic filters for the
// picked element (most specific first), previews one (a user-origin
// hiding sheet, like the filter once created), and zaps: hides the
// element until the page is left (cbHiddenZapped, no DOM change).
// Callbacks run on the page's event loop goroutine.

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
}

// pickState is the picker's state on the page (pageCB.pick).
type pickState struct {
	ds    *docState
	node  *dom.Node   // the picked element
	chain []*dom.Node // node and the elements PickerParent went up from (chain[0]: deepest)
}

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
		p.cb.pick = pickState{}
		if n != nil {
			p.cb.pick = pickState{ds: ds, node: n, chain: []*dom.Node{n}}
		}
		fn(p.pickInfo(ds, n, true))
	})
}

// PickerParent moves the picked element to its parent (delta > 0) or
// back towards the element first picked (delta < 0).
func (p *Page) PickerParent(delta int, fn func(PickInfo)) {
	p.pickPost(fn, func() {
		st := &p.cb.pick
		if st.node == nil || st.ds != p.cur || !st.node.IsConnected() {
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
		if ds == nil || ds.doc == nil {
			if fn != nil {
				fn(PickInfo{})
			}
			return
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
		if sheet != ds.cb.previewSheet {
			ds.cb.previewSheet = sheet
			ds.applyUserSheets()
			ds.cbRestyle()
			p.dirty = true
		}
		if fn != nil {
			fn(info)
		}
	})
}

// PickerCommit keeps filter applied to the current page (the UI adds it
// to the user's filters: "Create") and ends the preview.
func (p *Page) PickerCommit(filter string) {
	p.post("contentblock", func() {
		ds := p.cur
		if ds == nil {
			return
		}
		if _, sel, ok := contentblock.CosmeticSelector(filter); ok && len(ds.cb.pickSheets) < 256 {
			ds.cb.pickSheets = append(ds.cb.pickSheets, css.ParseStylesheet(sel+"{display:none!important}", "", css.OriginUser))
		}
		ds.cb.previewSheet = nil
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
		if n == nil || ds != p.cur || !n.IsConnected() {
			ds, n = p.pickAt(x, y)
		}
		ok := false
		if ds != nil && n != nil {
			ds.cbHide(n, cbHiddenZapped, true)
			ok = ds.cb.hidden[n]&cbHiddenZapped != 0
		}
		if ds != nil && ds.cb.previewSheet != nil {
			ds.cb.previewSheet = nil
			ds.applyUserSheets()
			ds.cbRestyle()
		}
		p.cb.pick = pickState{}
		if fn != nil {
			fn(ok)
		}
	})
}

// PickerEnd leaves the picker: the preview goes, created filters stay.
func (p *Page) PickerEnd() {
	p.post("contentblock", func() {
		p.cb.pick = pickState{}
		if ds := p.cur; ds != nil && ds.cb.previewSheet != nil {
			ds.cb.previewSheet = nil
			ds.applyUserSheets()
			ds.cbRestyle()
			p.dirty = true
		}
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

// pickAt hit-tests the top-level document at a page frame point.
func (p *Page) pickAt(x, y int) (*docState, *dom.Node) {
	ds := p.cur
	if ds == nil || ds.doc == nil || ds.unloaded || ds.ipage != nil || p.dpr <= 0 {
		return nil, nil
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
	t := ds.layoutTree()
	if t == nil {
		return nil, nil
	}
	n, _ := ds.hitNode(t, vx, vy)
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	if n == nil || n == ds.doc.DocumentElement() || n == ds.doc.Body() {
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

// pickHost is the host filters are scoped to (without "www.").
func pickHost(ds *docState) string {
	h := strings.ToLower(strings.TrimSuffix(ds.url.Hostname(), "."))
	return strings.TrimPrefix(h, "www.")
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

// pickClasses are n's classes usable in a selector (at most a few).
func pickClasses(n *dom.Node) []string {
	var out []string
	for _, c := range n.ClassList() {
		if cssIdent(c) && len(out) < maxPickClasses {
			out = append(out, c)
		}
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
	if id := n.ID(); cssIdent(id) {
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
		if cssIdent(e.ID()) {
			break
		}
	}
	add(strings.Join(parts, " > "))
	own := pickCompound(n, false)
	if par := n.Parent; par != nil && par.Type == dom.ElementNode && par.LocalName != "body" && par.LocalName != "html" {
		if pc := pickCompound(par, false); pc != pickTag(par) {
			add(pc + " > " + own)
		}
	}
	tag := pickTag(n)
	if id := n.ID(); cssIdent(id) {
		add(tag + "#" + id)
		add("#" + id)
	}
	cls := pickClasses(n)
	if len(cls) > 0 {
		add(tag + "." + strings.Join(cls, "."))
	}
	if a := pickAttrPrefix(n); a != "" {
		add(tag + a)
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
