package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"weak"

	"browser/a11y"
	"browser/a11y/axtree"
	"browser/css"
	"browser/dom"
	htmlp "browser/html"
	"browser/internal/geom"
	"browser/webapi"
)

// Automation API for AI agents (the built-in MCP server, package agent):
// page events through AgentObserver, and page-side operations as Doc
// methods (they run on the page loop, inside Page.Do) plus the
// goroutine-safe Page.AgentEval. Files: agentapi.go (observer, refs,
// geometry, forms, storage), agentapi_snapshot.go (accessibility
// outline), agentapi_eval.go (JavaScript evaluation), agentapi_text.go
// (rendered text). Every Doc method recovers from panics: an odd
// document never takes the page down, and errors are agent-facing text.
//
// Coordinates are CSS px relative to the top-level viewport (scroll
// applied) unless said otherwise; device px = CSS px * AgentInfo.Zoom.

// AgentObserver receives page events for automation tooling (MCP).
// Calls come from the loop or network goroutines; implementations must
// be fast, goroutine-safe and must not call into the Page.
type AgentObserver interface {
	// AgentConsole gets every console message after the engine caps;
	// uncaught errors arrive as level "error", "Uncaught ..." plus stack
	// lines.
	AgentConsole(level, msg string)
	// AgentNavigated reports a committed top-level document
	// (sameDocument false) or a same-document URL change (fragment,
	// pushState/replaceState, same-document traversal).
	AgentNavigated(url string, sameDocument bool)
	// AgentDialog is asked first for alert/confirm/prompt of the
	// top-level document (and its same-origin frames; the engine's abuse
	// checks run before). handled=false falls back to the normal UI
	// (Config.OnJSDialog / OnDialog). The loop is blocked while it runs:
	// return when r.Closed closes.
	AgentDialog(r DialogRequest) (res DialogResult, handled bool)
}

// agentPage is the automation state of a Page (Page.agent).
type agentPage struct {
	obs atomic.Pointer[agentObsBox]

	// loop-goroutine state
	refs    agentRefs
	lastURL string // URL last reported to AgentNavigated
	tree    agentTreeCache

	guards agentGuards // side-effect guards (agentapi_guard.go)
	gen    atomic.Uint64
}

type agentObsBox struct{ o AgentObserver }

// SetAgentObserver attaches o (nil detaches). Goroutine-safe; a page
// without an observer pays one atomic load per console line, dialog and
// commit.
func (p *Page) SetAgentObserver(o AgentObserver) {
	if o == nil {
		p.agent.obs.Store(nil)
		return
	}
	p.agent.obs.Store(&agentObsBox{o: o})
}

func (p *Page) agentObserver() AgentObserver {
	if b := p.agent.obs.Load(); b != nil {
		return b.o
	}
	return nil
}

// agentConsole is the Page.console hook (host.go).
func (p *Page) agentConsole(level, msg string) {
	if o := p.agentObserver(); o != nil {
		o.AgentConsole(level, msg)
	}
}

// agentDialog is the jsDialog hook (navui.go), consulted before
// Config.OnJSDialog/OnDialog. With an observer that does not handle the
// dialog and no UI handler, the headless answer applies (alert OK,
// confirm false, prompt null).
func (p *Page) agentDialog(req DialogRequest) (DialogResult, bool) {
	o := p.agentObserver()
	if o == nil {
		return DialogResult{}, false
	}
	if r, ok := o.AgentDialog(req); ok {
		return r, true
	}
	if p.cfg.OnJSDialog == nil && p.cfg.OnDialog == nil {
		p.console("info", "["+req.Kind+"] "+req.Message)
		return DialogResult{OK: req.Kind == "alert"}, true
	}
	return DialogResult{}, false
}

// agentDialogsWanted reports whether jsDialog must ask for an answer
// even without a UI handler (an observer may answer).
func (p *Page) agentDialogsWanted() bool { return p.agentObserver() != nil }

// agentCommitted is the install hook (nav.go): a new top-level document.
// Refs of the previous document stop resolving.
func (p *Page) agentCommitted(ds *docState) {
	p.agent.gen.Add(1)
	p.agent.refs.reset()
	p.agent.tree = agentTreeCache{}
	u := ds.urlString()
	if ds.viewSource {
		u = "view-source:" + u
	}
	p.agent.lastURL = u
	if o := p.agentObserver(); o != nil {
		o.AgentNavigated(u, false)
	}
}

// AgentGeneration counts the top-level documents the page committed:
// a ref read under one generation names nothing in the next (a
// confirmation binds to it). Goroutine-safe.
func (p *Page) AgentGeneration() uint64 { return p.agent.gen.Load() }

// agentURLChanged is the Page.setURL hook (nav.go): the current
// top-level document's URL changed without a new document.
func (p *Page) agentURLChanged(s string) {
	ds := p.cur
	if ds == nil || ds.doc == nil || ds.doc.URL != s || s == p.agent.lastURL {
		return
	}
	p.agent.lastURL = s
	if o := p.agentObserver(); o != nil {
		o.AgentNavigated(s, true)
	}
}

// agentCtxKey tags document and navigation contexts with their page.
type agentCtxKey struct{}

// agentContext is the root context of the page's top-level documents
// and navigations (doc.go newDocIn, nav.go navigate): fetches derive
// from it, so PageFromContext can attribute them.
func agentContext(p *Page) context.Context {
	// (the page is a weak reference: see withCSPDoc)
	ctx := context.WithValue(context.Background(), agentCtxKey{}, weak.Make(p))
	ctx = p.authContext(ctx) // httpauth.go
	return p.uaContext(ctx)  // uaidentity.go: browser identity, desktop site
}

// PageFromContext returns the page whose document (or navigation)
// started the fetch carrying ctx (engine fetches derive from the
// document context), else nil.
func PageFromContext(ctx context.Context) *Page {
	if ctx == nil {
		return nil
	}
	wp, _ := ctx.Value(agentCtxKey{}).(weak.Pointer[Page])
	return wp.Value()
}

// ---------------------------------------------------------------------------
// Errors and guards

// errAgentInternal is returned by operations on internal browser pages.
var errAgentInternal = errors.New("internal browser pages are not accessible to agents")

// agentRecover turns a panic into an error (deferred at the API
// boundary).
func agentRecover(err *error) {
	if r := recover(); r != nil {
		if err != nil {
			*err = fmt.Errorf("internal error: %v", r)
		}
	}
}

// agentQuiet swallows a panic (API methods without an error result).
func agentQuiet() { _ = recover() }

// agentDocOf returns the live document of the page owning n (nil if
// none: removed frame, other page, unloaded document).
func (d *Doc) agentDocOf(n *dom.Node) *docState {
	if d.ds == nil || n == nil {
		return nil
	}
	p := d.ds.p
	for _, x := range p.allDocs() {
		if x.unloaded || x.doc == nil {
			continue
		}
		if n.OwnerDocument == x.doc || &x.doc.Node == n {
			return x
		}
	}
	return nil
}

// agentInternal reports a document agents must not touch: internal
// pages (about:* other than blank/srcdoc), view-source and documents
// nested in them.
func agentInternal(ds *docState) bool {
	for d, i := ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.viewSource || d.ipage != nil || isInternalPage(d.url) {
			return true
		}
	}
	return false
}

// agentElementDoc checks that n is a connected element of a live,
// non-internal document of the page and returns that document.
func (d *Doc) agentElementDoc(n *dom.Node) (*docState, error) {
	if n == nil {
		return nil, errors.New("no element")
	}
	ds := d.agentDocOf(n)
	if ds == nil || !n.IsConnected() {
		return nil, errors.New("the element was removed from the page")
	}
	if n.Type != dom.ElementNode {
		return nil, errors.New("not an element")
	}
	if agentInternal(ds) {
		return nil, errAgentInternal
	}
	return ds, nil
}

// ---------------------------------------------------------------------------
// Refs

// agentMaxRefs bounds the ref table (oldest refs are dropped first).
const agentMaxRefs = 100000

// agentRefs maps DOM nodes to "e<N>" refs and back. Numbers are never
// reused within a page (not even across documents), so a ref from an
// earlier document can never resolve to an unrelated node of a later
// one: it reports "unknown ref" instead.
type agentRefs struct {
	byNode map[*dom.Node]int
	nodes  []*dom.Node // nodes[i] has id base+i (nil: dropped)
	base   int
	next   int
}

func (r *agentRefs) reset() {
	if r.next == 0 {
		r.next = 1
	}
	r.byNode = nil
	r.nodes = nil
	r.base = r.next
}

func (r *agentRefs) id(n *dom.Node) int {
	if r.next == 0 {
		r.next, r.base = 1, 1
	}
	if id, ok := r.byNode[n]; ok {
		return id
	}
	if r.byNode == nil {
		r.byNode = map[*dom.Node]int{}
	}
	id := r.next
	r.next++
	if len(r.nodes) == 0 {
		r.base = id
	}
	r.nodes = append(r.nodes, n)
	r.byNode[n] = id
	for len(r.byNode) > agentMaxRefs && len(r.nodes) > 0 {
		if old := r.nodes[0]; old != nil {
			delete(r.byNode, old)
		}
		r.nodes[0] = nil
		r.nodes = r.nodes[1:]
		r.base++
	}
	if cap(r.nodes) > 4*agentMaxRefs && len(r.nodes) < cap(r.nodes)/4 {
		r.nodes = append([]*dom.Node(nil), r.nodes...) // release the dropped head
	}
	return id
}

func (r *agentRefs) node(id int) *dom.Node {
	i := id - r.base
	if i < 0 || i >= len(r.nodes) {
		return nil
	}
	return r.nodes[i]
}

// AgentRef returns the ref of n ("e<N>"), assigning one if needed. Refs
// are stable for a DOM node's lifetime within the current top-level
// document (frames included) and stop resolving when a new top-level
// document commits.
func (d *Doc) AgentRef(n *dom.Node) string {
	if d.ds == nil || n == nil {
		return ""
	}
	return "e" + strconv.Itoa(d.ds.p.agent.refs.id(n))
}

// AgentResolve returns the node of ref. Errors are agent-facing: an
// unknown or malformed ref, or a node that was removed from the page.
func (d *Doc) AgentResolve(ref string) (n *dom.Node, err error) {
	defer agentRecover(&err)
	ref = strings.TrimSpace(ref)
	shown := agentClean(ref, 32)
	if len(ref) < 2 || len(ref) > 12 || ref[0] != 'e' {
		return nil, fmt.Errorf("invalid ref %q: refs look like e12 (take a snapshot to get refs)", shown)
	}
	id, perr := strconv.Atoi(ref[1:])
	if perr != nil || id <= 0 {
		return nil, fmt.Errorf("invalid ref %q: refs look like e12 (take a snapshot to get refs)", shown)
	}
	if d.ds == nil {
		return nil, errors.New("no document")
	}
	refs := &d.ds.p.agent.refs
	n = refs.node(id)
	if n == nil {
		switch {
		case id >= refs.next || refs.next == 0:
			return nil, fmt.Errorf("unknown ref %s: no snapshot or query of this tab returned it (refs are per tab); take a snapshot to get refs", shown)
		case id < refs.base:
			return nil, fmt.Errorf("ref %s is stale: it belongs to an earlier page (the tab navigated since); take a new snapshot", shown)
		}
		return nil, fmt.Errorf("unknown ref %s: take a new snapshot", shown)
	}
	ds := d.agentDocOf(n)
	if !n.IsConnected() || ds == nil {
		return nil, fmt.Errorf("element %s was removed from the page: take a new snapshot", shown)
	}
	if agentInternal(ds) {
		return nil, errAgentInternal
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// Page info

// AgentInfo describes the current top-level document.
type AgentInfo struct {
	URL, Title       string
	Loading          bool
	Zoom             float64 // device px per CSS px
	ViewW, ViewH     float64 // viewport CSS px
	ScrollX, ScrollY float64
	DocW, DocH       float64
	Internal         bool // internal page (about:* except blank/srcdoc), view-source:
	Scripting        bool
	// PendingURL is the URL of a navigation in flight (its response has
	// not arrived yet, so URL and Title are still the previous page's).
	PendingURL string
	// Status is the HTTP status of the document's response (0: none,
	// e.g. about:blank, data:, or an error page); ErrorPage marks a
	// browser error page (network, TLS, DNS failure).
	Status    int
	ErrorPage bool
}

// AgentInfo returns the state of the top-level document.
func (d *Doc) AgentInfo() (info AgentInfo) {
	defer agentQuiet()
	ds := d.ds
	if ds == nil {
		return AgentInfo{}
	}
	p := ds.p
	info.URL = ds.urlString()
	if ds.viewSource {
		info.URL = "view-source:" + info.URL
	}
	info.Title = p.title
	info.Loading = p.loading || !ds.loadFired
	info.Zoom = p.dpr
	vp := ds.viewport()
	info.ViewW, info.ViewH = vp.W, vp.H
	info.ScrollX, info.ScrollY = ds.scrollX, ds.scrollY
	if t := ds.layoutTree(); t != nil {
		info.DocW, info.DocH = t.DocumentSize()
	}
	info.Internal = agentInternal(ds)
	info.Scripting = ds.scripting
	p.mu.Lock()
	if nav := p.nav; nav != nil && nav.u != nil {
		info.PendingURL = nav.u.String()
		if nav.req.viewSource {
			info.PendingURL = "view-source:" + info.PendingURL
		}
	}
	p.mu.Unlock()
	info.Status, info.ErrorPage = ds.bf.status, ds.bf.errorPage
	return info
}

// ---------------------------------------------------------------------------
// Geometry

// agentToViewport maps a rect in ds's document coordinates to the
// top-level viewport (frame offsets and scroll offsets applied).
func agentToViewport(ds *docState, r geom.Rect) geom.Rect {
	for d, i := ds, 0; d != nil && i < 64; i++ {
		r = r.Translate(-d.scrollX, -d.scrollY)
		if d.parent == nil || d.frameEl == nil {
			break
		}
		fr, ok := d.parent.frameContentRect(d.frameEl)
		if !ok {
			return geom.Rect{}
		}
		r = r.Translate(fr.Min.X, fr.Min.Y)
		d = d.parent
	}
	return r
}

// agentTopViewport is the top-level viewport rect (origin 0,0).
func (d *Doc) agentTopViewport() geom.Rect {
	vp := d.ds.viewport()
	return geom.RectXYWH(0, 0, vp.W, vp.H)
}

// AgentElement describes an element for automation.
type AgentElement struct {
	Ref, Role, Name, Tag string
	Rect                 geom.Rect // border box, top-level viewport CSS px (frames mapped); zero if not rendered
	InViewport           bool
	Visible              bool // rendered, visibility visible, opacity > 0, non-empty box
	Enabled              bool
	Editable             bool   // text input, textarea, contenteditable
	Checked              string // "true","false","mixed","" n/a
	Value                string
	InputType            string
}

// AgentElement returns the state and geometry of n (layout brought up to
// date). Role and Name come from the accessibility tree (role "generic"
// for nodes it ignores).
func (d *Doc) AgentElement(n *dom.Node) (e AgentElement) {
	defer agentQuiet()
	if d.ds == nil || n == nil {
		return AgentElement{}
	}
	e.Ref = d.AgentRef(n)
	ds := d.agentDocOf(n)
	if ds == nil || !n.IsConnected() || agentInternal(ds) {
		return e
	}
	e.Tag = n.LocalName
	if n.Type == dom.DocumentNode {
		e.Tag = "#document"
	}
	if t := ds.layoutTree(); t != nil {
		if bb, ok := t.BorderBox(n); ok {
			e.Rect = agentToViewport(ds, bb)
		}
	}
	e.InViewport = !e.Rect.Empty() && !e.Rect.Intersect(d.agentTopViewport()).Empty()
	e.Visible = agentVisible(ds, n, e.Rect)
	e.Enabled = n.Type != dom.ElementNode || !n.IsDisabled() && !strings.EqualFold(n.GetAttr("aria-disabled"), "true")
	e.Editable = n.Type == dom.ElementNode && (isTextControl(n) && !n.IsReadOnly() && !n.IsDisabled() || editingHost(n) != nil)
	if n.IsHTMLElement("input") {
		e.InputType = n.InputType()
		switch e.InputType {
		case "checkbox", "radio":
			e.Checked = strconv.FormatBool(n.Checked())
			if e.InputType == "checkbox" && n.Indeterminate() {
				e.Checked = "mixed"
			}
		case "password":
			e.Value = strings.Repeat("•", min(utf8.RuneCountInString(n.Value()), 64))
		case "file":
		default:
			e.Value = n.Value()
		}
	} else if n.IsHTMLElement("textarea") || n.IsHTMLElement("select") || n.IsHTMLElement("option") ||
		n.IsHTMLElement("button") || n.IsHTMLElement("output") {
		e.Value = n.Value()
	}
	if e.Checked == "" && n.Type == dom.ElementNode {
		if v, ok := n.GetAttribute("aria-checked"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true":
				e.Checked = "true"
			case "mixed":
				e.Checked = "mixed"
			case "false":
				e.Checked = "false"
			}
		}
	}
	e.Value = agentClean(e.Value, 4096)
	if an, ok := d.agentA11yNode(n); ok {
		e.Role = agentRoleName(an.Role)
		e.Name = agentClean(an.Name, 1024)
	} else {
		e.Role = "generic"
	}
	return e
}

// agentVisible: rendered, visibility visible, no opacity 0 on the
// element or an ancestor, non-empty box.
func agentVisible(ds *docState, n *dom.Node, r geom.Rect) bool {
	if r.Empty() || n.Type != dom.ElementNode {
		return false
	}
	cs := ds.res.Style(n)
	if cs == nil || cs.Display.IsNone() || cs.Visibility != css.VisibilityVisible {
		return false
	}
	for x, i := n, 0; x != nil && x.Type == dom.ElementNode && i < 512; x, i = x.FlatTreeParent(), i+1 {
		if xs := ds.res.Style(x); xs != nil && xs.Opacity <= 0 {
			return false
		}
	}
	return true
}

// agentTreeCache keeps the last accessibility tree built for the agent,
// reused while no document of the page changed.
type agentTreeCache struct {
	t   *axtree.Tree
	key string
}

// agentTreeKey identifies the state of every document of the page.
func (p *Page) agentTreeKey() string {
	var b strings.Builder
	for _, x := range p.allDocs() {
		if x.unloaded || x.doc == nil {
			continue
		}
		b.WriteString(strconv.FormatUint(x.gen, 36))
		b.WriteByte(':')
		b.WriteString(strconv.FormatUint(x.doc.Version, 36))
		b.WriteByte(':')
		b.WriteString(strconv.FormatUint(x.doc.UnrecordedVersion(), 36))
		b.WriteByte(':')
		b.WriteString(strconv.FormatFloat(x.scrollX, 'f', 1, 64) + "," + strconv.FormatFloat(x.scrollY, 'f', 1, 64))
		b.WriteByte(';')
	}
	return b.String()
}

// agentTree returns a fresh (or cached, still valid) accessibility tree
// of the page.
func (d *Doc) agentTree() *axtree.Tree { return d.agentTreeFresh(false) }

// agentTreeFresh is agentTree; fresh rebuilds the tree even when the
// cache key matches (element scroll offsets, which move bounds, are not
// part of the key).
func (d *Doc) agentTreeFresh(fresh bool) *axtree.Tree {
	p := d.ds.p
	for _, x := range p.allDocs() {
		if !x.unloaded {
			x.layoutTree() // style and layout up to date first (they bump versions)
		}
	}
	key := p.agentTreeKey()
	if c := &p.agent.tree; !fresh && c.t != nil && c.key == key {
		return c.t
	}
	t := d.BuildA11yTree()
	p.agent.tree = agentTreeCache{t: t, key: key}
	return t
}

func (d *Doc) agentA11yNode(n *dom.Node) (a11y.Node, bool) {
	t := d.agentTree()
	if t == nil {
		return a11y.Node{}, false
	}
	id := t.ID(n)
	if id == 0 {
		return a11y.Node{}, false
	}
	return t.Node(id)
}

// AgentScrollIntoView scrolls n into view if needed (every scroll
// container and frame, cross-origin frames included, block "center"
// when it must scroll) synchronously and returns AgentElement afterwards.
func (d *Doc) AgentScrollIntoView(n *dom.Node) AgentElement {
	func() {
		defer agentQuiet()
		ds := d.agentDocOf(n)
		if ds == nil || !n.IsConnected() || agentInternal(ds) {
			return
		}
		o := webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignCenterIfNeeded, Inline: webapi.ScrollAlignCenterIfNeeded}
		ds.syncFrameSize(0)
		target := n
		for i := 0; ds != nil && i < 32; i++ {
			t := ds.layoutTree()
			if t == nil {
				return
			}
			r, ok := t.BorderBox(target)
			if !ok {
				return
			}
			// frameDepth 16: this loop scrolls the embedding documents
			// itself (also cross-origin ones: the agent is the user)
			ds.scrollRectIntoView(target, r, o, 16)
			if ds.parent == nil || ds.frameEl == nil || !ds.frameEl.IsConnected() {
				break
			}
			target = ds.frameEl
			ds = ds.parent
		}
	}()
	return d.AgentElement(n)
}

// AgentHitTest returns the element at top-level viewport point (x, y),
// descending into frames; nil if none.
func (d *Doc) AgentHitTest(x, y float64) (n *dom.Node) {
	defer agentQuiet()
	ds := d.ds
	if ds == nil || math.IsNaN(x) || math.IsNaN(y) || agentInternal(ds) {
		return nil
	}
	vp := ds.viewport()
	if x < 0 || y < 0 || x >= vp.W || y >= vp.H {
		return nil
	}
	for i := 0; i < 32; i++ {
		child, r := ds.frameAt(x, y)
		if child == nil {
			break
		}
		x, y = x-r.Min.X, y-r.Min.Y
		ds = child
	}
	if agentInternal(ds) {
		return nil
	}
	t := ds.layoutTree()
	if t == nil {
		return nil
	}
	n, _ = ds.hitNode(t, x, y)
	for n != nil && n.Type != dom.ElementNode {
		n = n.Parent
	}
	return n
}

// ---------------------------------------------------------------------------
// Query, HTML

// AgentQuery returns the elements matching selector in the top-level
// document and the page's frame documents, in document order (a frame's
// matches at its frame element), at most max (default 100, at most
// 10000). Selector syntax errors are returned.
func (d *Doc) AgentQuery(selector string, max int) (out []*dom.Node, err error) {
	defer agentRecover(&err)
	if d.ds == nil || d.ds.doc == nil {
		return nil, errors.New("no document")
	}
	if agentInternal(d.ds) {
		return nil, errAgentInternal
	}
	if max <= 0 {
		max = 100
	}
	max = min(max, 10000)
	if len(selector) > 4096 {
		return nil, errors.New("selector too long")
	}
	if _, err := d.ds.doc.Node.QuerySelector(selector); err != nil {
		return nil, fmt.Errorf("invalid selector: %v", err)
	}
	if agentSelectorTestsValue(selector) && agentPasswordValueDoc(d.ds, 0) {
		// the outputs mask password values, but match counts would not
		// (input[type=password][value^="a"]): selectors testing value
		// attributes are refused while a password field carries one
		return nil, errors.New("selectors that test the value attribute are not allowed on a page whose password field has a value attribute (they would reveal the password)")
	}
	out = agentQueryDoc(d.ds, selector, max, 0)
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

// agentSelectorTestsValue reports a selector that tests a value
// attribute anywhere ([value], [*|value=...], inside :has(), :not(),
// :is(), escaped names included: the parsed form is checked). An
// unparsable selector counts if it mentions value or an escape.
func agentSelectorTestsValue(sel string) bool {
	l, err := css.ParseSelector(sel)
	if err != nil {
		low := strings.ToLower(sel)
		return strings.Contains(low, "value") || strings.Contains(low, `\`)
	}
	s := l.String() // attribute names decoded, values quoted
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\':
			i++ // escaped char in identifier/selector must not toggle quote state
		case c == '"' || c == '\'':
			quote = c
		case c == '[':
			r := strings.TrimLeft(s[i+1:], " \t\r\n\f")
			// Strip optional CSS attribute namespace prefix (|attr, *|attr, ns|attr),
			// without confusing it with the |= dash-match operator.
			if bar := strings.IndexByte(r, '|'); bar >= 0 && (bar+1 >= len(r) || r[bar+1] != '=') {
				if !strings.ContainsAny(r[:bar], "]=~^$ \t\r\n\f") {
					r = r[bar+1:]
				}
			}
			if len(r) >= 5 && strings.EqualFold(r[:5], "value") && (len(r) == 5 || strings.IndexByte("=~|^$*] \t\r\n\f", r[5]) >= 0) {
				return true
			}
		}
	}
	return false
}

// agentPasswordValueDoc reports a password field with a non-empty value
// content attribute in ds or its frames (as agentQueryDoc sees them).
func agentPasswordValueDoc(ds *docState, depth int) bool {
	if ds == nil || ds.unloaded || ds.doc == nil || depth > 16 || agentInternal(ds) {
		return false
	}
	found := false
	ds.doc.Node.QuerySelectorAllFunc(func(n *dom.Node) bool {
		if !found && n.IsHTMLElement("input") && n.InputType() == "password" {
			if v, ok := n.GetAttribute("value"); ok && v != "" {
				found = true
			}
		}
		return false
	})
	if found {
		return true
	}
	for _, c := range ds.childFrames() {
		if agentPasswordValueDoc(c, depth+1) {
			return true
		}
	}
	return false
}

func agentQueryDoc(ds *docState, sel string, max, depth int) []*dom.Node {
	if ds == nil || ds.unloaded || ds.doc == nil || depth > 16 || agentInternal(ds) {
		return nil
	}
	base, err := ds.doc.Node.QuerySelectorAll(sel)
	if err != nil {
		return nil
	}
	if len(base) > max {
		base = base[:max]
	}
	kids := ds.childFrames()
	if len(kids) == 0 {
		return base
	}
	out := base
	for _, c := range kids {
		el := c.frameEl
		if el == nil || !el.IsConnected() || el.OwnerDocument != ds.doc {
			continue
		}
		sub := agentQueryDoc(c, sel, max, depth+1)
		if len(sub) == 0 {
			continue
		}
		// insertion point: after every match preceding (or containing)
		// the frame element
		i, j := 0, len(out)
		for i < j {
			h := (i + j) / 2
			if out[h] == el || out[h].CompareDocumentPosition(el)&dom.DocumentPositionFollowing != 0 {
				i = h + 1
			} else {
				j = h
			}
		}
		merged := make([]*dom.Node, 0, len(out)+len(sub))
		merged = append(merged, out[:i]...)
		merged = append(merged, sub...)
		merged = append(merged, out[i:]...)
		out = merged
		if len(out) > 4*max {
			out = out[:4*max]
		}
	}
	return out
}

// AgentOuterHTML serializes n (cut at maxBytes, default 256 KiB, with
// "…" marking the cut).
func (d *Doc) AgentOuterHTML(n *dom.Node, maxBytes int) (s string) {
	defer agentQuiet()
	if n == nil {
		return ""
	}
	if ds := d.agentDocOf(n); ds == nil || agentInternal(ds) {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	found, complete := agentWalk(n, agentIsPassword)
	if !complete {
		return "" // too large to check for password fields: fail closed
	}
	if found {
		// password values are masked in a copy before serializing (and
		// so before the cut): never a prefix, wherever the cut falls. The
		// copy lives in a scratch document: no custom element reactions
		// or observers of the page see it.
		scratch := dom.NewDocument()
		if od := n.OwnerDocument; od != nil {
			scratch.IsHTML = od.IsHTML
		}
		c, err := scratch.ImportNode(n, true)
		if err != nil {
			return ""
		}
		_, _ = agentWalk(c, func(x *dom.Node) bool {
			if agentIsPassword(x) {
				for i := range x.Attrs {
					if x.Attrs[i].Namespace == "" && x.Attrs[i].Name == "value" && x.Attrs[i].Value != "" {
						x.Attrs[i].Value = "••••••"
					}
				}
			}
			return false
		})
		n = c
	}
	s = htmlp.Serialize(n)
	return agentCutBytes(s, maxBytes)
}

func agentIsPassword(x *dom.Node) bool {
	return x.Type == dom.ElementNode && x.IsHTMLElement("input") && x.InputType() == "password"
}

// agentWalk visits n's subtree (template contents included) until fn
// returns true (found) or 1<<20 nodes were seen (complete false).
func agentWalk(n *dom.Node, fn func(*dom.Node) bool) (found, complete bool) {
	stack := []*dom.Node{n}
	for seen := 0; len(stack) > 0; seen++ {
		if seen >= 1<<20 {
			return false, false
		}
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if fn(x) {
			return true, true
		}
		if x.TemplateContent != nil {
			stack = append(stack, x.TemplateContent)
		}
		for c := x.LastChild; c != nil; c = c.PrevSibling {
			stack = append(stack, c)
		}
	}
	return false, true
}

// agentCutBytes cuts s to at most max bytes (UTF-8 safe), ending with
// "…" when cut.
func agentCutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// ---------------------------------------------------------------------------
// Style

// AgentBox is the CSS box model of an element in top-level viewport CSS
// px.
type AgentBox struct{ Content, Padding, Border, Margin geom.Rect }

// agentStyleProps is the curated property set of AgentStyle.
var agentStyleProps = []string{
	"display", "position", "visibility", "opacity", "color", "background-color",
	"font-family", "font-size", "font-weight", "font-style", "line-height",
	"width", "height", "box-sizing", "margin", "padding", "border",
	"top", "right", "bottom", "left", "z-index", "overflow",
	"flex-direction", "flex-wrap", "justify-content", "align-items", "gap",
	"grid-template-columns", "grid-template-rows",
	"cursor", "pointer-events", "transform",
}

// AgentStyle returns computed values of props (nil: a curated set) as
// CSS text (width and height as resolved px for rendered boxes, as
// getComputedStyle does) and the box model rects.
func (d *Doc) AgentStyle(n *dom.Node, props []string) (vals map[string]string, box AgentBox) {
	defer agentQuiet()
	vals = map[string]string{}
	ds := d.agentDocOf(n)
	if ds == nil || n == nil || n.Type != dom.ElementNode || !n.IsConnected() || agentInternal(ds) {
		return vals, box
	}
	t := ds.layoutTree()
	cs := ds.res.Style(n)
	if cs == nil {
		return vals, box
	}
	if props == nil {
		props = agentStyleProps
	}
	if len(props) > 500 {
		props = props[:500]
	}
	var bb geom.Rect
	var margin, border, padding [4]float64
	rendered := false
	if t != nil {
		var ok1, ok2 bool
		bb, ok1 = t.BorderBox(n)
		margin, border, padding, ok2 = t.BoxEdges(n)
		rendered = ok1 && ok2
	}
	for _, name := range props {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || len(name) > 128 {
			continue
		}
		v := cs.GetPropertyValue(name)
		if rendered && (name == "width" || name == "height") && !cs.Display.IsContents() {
			// resolved value: the used size (border box for
			// box-sizing: border-box)
			w, h := bb.W(), bb.H()
			if cs.BoxSizing != css.BoxSizingBorderBox {
				w -= border[1] + border[3] + padding[1] + padding[3]
				h -= border[0] + border[2] + padding[0] + padding[2]
			}
			if name == "width" {
				v = agentPx(math.Max(w, 0))
			} else {
				v = agentPx(math.Max(h, 0))
			}
		}
		vals[name] = agentClean(v, 2048)
	}
	if rendered {
		b := agentToViewport(ds, bb)
		box.Border = b
		box.Padding = b.Inset(border[0], border[1], border[2], border[3])
		box.Content = box.Padding.Inset(padding[0], padding[1], padding[2], padding[3])
		box.Margin = b.Inset(-margin[0], -margin[1], -margin[2], -margin[3])
	}
	return vals, box
}

func agentPx(v float64) string {
	return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64) + "px"
}

// ---------------------------------------------------------------------------
// Focus and form controls

// agentFocusIn focuses n in ds as a user would, routing keyboard input
// to ds when it is a frame (the frame elements of its ancestors get
// focus in their documents).
func agentFocusIn(ds *docState, n *dom.Node) {
	p := ds.p
	var chain []*docState
	for x, i := ds, 0; x.parent != nil && x.frameEl != nil && i < 32; x, i = x.parent, i+1 {
		chain = append(chain, x)
	}
	for i := len(chain) - 1; i >= 0; i-- {
		x := chain[i]
		if x.parent.doc.Focused() != x.frameEl {
			x.parent.focus(x.frameEl, false)
		}
	}
	if ds.parent != nil {
		p.focusDoc = ds
	} else {
		p.focusDoc = nil
	}
	if ds.doc.Focused() != n {
		ds.focus(n, true)
	}
}

// AgentFocus focuses n (keyboard input then goes to it, also inside a
// frame). It reports whether n has focus afterwards.
func (d *Doc) AgentFocus(n *dom.Node) (ok bool) {
	defer agentQuiet()
	ds, err := d.agentElementDoc(n)
	if err != nil || !n.IsFocusable() {
		return false
	}
	agentFocusIn(ds, n)
	return ds.current() && ds.doc.Focused() == n
}

// agentDateLike are input types whose value is set directly (no text
// editing): the engine has no typing model for them.
func agentDirectValue(t string) bool {
	switch t {
	case "date", "time", "month", "week", "datetime-local", "color", "range":
		return true
	}
	return false
}

// AgentSetValue replaces the value of an input/textarea/contenteditable
// as user typing would (focus, value, trusted beforeinput/input, then
// change, like TextSetValue followed by committing the field). Error for
// non-editable, disabled or read-only elements.
func (d *Doc) AgentSetValue(n *dom.Node, v string) (err error) {
	defer agentRecover(&err)
	ds, err := d.agentElementDoc(n)
	if err != nil {
		return err
	}
	if len(v) > 1<<20 {
		return errors.New("value too long (at most 1 MiB)")
	}
	switch {
	case isTextControl(n) || n.IsHTMLElement("input") && agentDirectValue(n.InputType()):
		if n.IsDisabled() {
			return errors.New("the element is disabled")
		}
		if n.IsReadOnly() {
			return errors.New("the element is read-only")
		}
		agentFocusIn(ds, n)
		if !ds.current() || ds.doc.Focused() != n {
			return errors.New("the element could not be focused")
		}
		ds.notifyActivation()
		if isTextControl(n) {
			r := ds.syncEdit(n)
			ds.edit(n, r, v, "insertReplacementText", 0, len(r))
		} else {
			if n.Value() == v {
				return nil
			}
			_ = n.SetValue(v)
			in := dom.NewEvent("input", true, false)
			in.Composed = true
			ds.dispatch(n, in)
		}
		if !ds.current() || !n.IsConnected() {
			return nil
		}
		if n.Value() != ds.in.focusValue || !isTextControl(n) {
			ds.in.focusValue = n.Value()
			ds.dispatch(n, dom.NewEvent("change", true, false))
		}
		ds.p.dirty = true
		return nil
	case editingHost(n) != nil:
		host := editingHost(n)
		agentFocusIn(ds, host)
		if !ds.current() {
			return nil
		}
		ds.notifyActivation()
		sel := ds.doc.Selection()
		_ = sel.SelectAllChildren(host)
		if v == "" {
			if ds.ceValid(host) {
				ds.ceDelete(host, false, false, "deleteContentBackward")
			}
		} else if ds.ceValid(host) {
			ds.ceInsertText(host, v, "insertReplacementText")
		}
		ds.p.dirty = true
		return nil
	case n.IsHTMLElement("select"):
		return errors.New("the element is a <select>: use select_option")
	case n.IsHTMLElement("input") && (n.InputType() == "checkbox" || n.InputType() == "radio"):
		return errors.New("the element is a " + n.InputType() + ": set its checked state instead")
	case n.IsHTMLElement("input") && n.InputType() == "file":
		return errors.New("the element is a file input: use file upload")
	}
	return fmt.Errorf("the element <%s> is not editable", agentClean(n.LocalName, 64))
}

// AgentSelectOptions selects options of a <select> by value or label
// (several only for <select multiple>; the others are deselected), with
// trusted input and change events. It returns the selected values.
func (d *Doc) AgentSelectOptions(sel *dom.Node, values []string) (out []string, err error) {
	defer agentRecover(&err)
	ds, err := d.agentElementDoc(sel)
	if err != nil {
		return nil, err
	}
	if !sel.IsHTMLElement("select") {
		return nil, errors.New("the element is not a <select>")
	}
	if sel.IsDisabled() {
		return nil, errors.New("the element is disabled")
	}
	multiple := sel.IsMultipleSelect()
	if len(values) == 0 && !multiple {
		return nil, errors.New("no value given")
	}
	if len(values) > 1 && !multiple {
		return nil, errors.New("the <select> does not allow multiple selection")
	}
	if len(values) > 10000 {
		return nil, errors.New("too many values")
	}
	opts := sel.Options()
	pick := make([]bool, len(opts))
	for _, want := range values {
		found := -1
		for i, o := range opts {
			if o.Value() == want {
				found = i
				break
			}
		}
		if found < 0 {
			w := agentCollapse(want)
			for i, o := range opts {
				if agentCollapse(agentOptionLabel(o)) == w {
					found = i
					break
				}
			}
		}
		if found < 0 {
			return nil, fmt.Errorf("no option with value or label %q", agentClean(want, 200))
		}
		if opts[found].IsDisabled() {
			return nil, fmt.Errorf("option %q is disabled", agentClean(want, 200))
		}
		pick[found] = true
	}
	agentFocusIn(ds, sel)
	if !ds.current() || !sel.IsConnected() {
		return nil, errors.New("the element was removed from the page")
	}
	ds.notifyActivation()
	if multiple {
		changed := false
		for i, o := range opts {
			if o.Selected() != pick[i] {
				o.SetSelected(pick[i])
				changed = true
			}
		}
		if changed {
			in := dom.NewEvent("input", true, false)
			in.Composed = true
			ds.dispatch(sel, in)
			ds.dispatch(sel, dom.NewEvent("change", true, false))
		}
	} else {
		for i := range opts {
			if pick[i] {
				ds.setSelectIndex(sel, i)
				break
			}
		}
	}
	ds.p.dirty = true
	for _, o := range sel.SelectedOptions() {
		out = append(out, o.Value())
	}
	return out, nil
}

func agentOptionLabel(o *dom.Node) string {
	if l, ok := o.GetAttribute("label"); ok && l != "" {
		return l
	}
	return o.OptionText()
}

// agentCollapse trims and collapses white space.
func agentCollapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// AgentSetChecked sets a checkbox or radio button (or an ARIA
// checkbox/switch/radio) to on through a trusted click when its state
// differs.
func (d *Doc) AgentSetChecked(n *dom.Node, on bool) (err error) {
	defer agentRecover(&err)
	ds, err := d.agentElementDoc(n)
	if err != nil {
		return err
	}
	var cur bool
	switch {
	case n.IsHTMLElement("input") && (n.InputType() == "checkbox" || n.InputType() == "radio"):
		if n.IsDisabled() {
			return errors.New("the element is disabled")
		}
		cur = n.Checked()
		if n.InputType() == "radio" && cur && !on {
			return errors.New("a checked radio button cannot be unchecked: check another one of its group")
		}
	default:
		v, ok := n.GetAttribute("aria-checked")
		if !ok {
			return errors.New("the element is not a checkbox or radio button")
		}
		if strings.EqualFold(n.GetAttr("aria-disabled"), "true") {
			return errors.New("the element is disabled")
		}
		cur = strings.EqualFold(strings.TrimSpace(v), "true")
	}
	if cur == on {
		return nil
	}
	if n.IsFocusable() {
		agentFocusIn(ds, n)
	}
	if !ds.current() || !n.IsConnected() {
		return errors.New("the element was removed from the page")
	}
	ds.notifyActivation()
	ds.click(n, &MouseDetail{Detail: 1})
	ds.p.dirty = true
	return nil
}

// AgentFile is a file for AgentSetFiles.
type AgentFile struct {
	Name, Type string
	Data       []byte
}

// agentMaxFileBytes bounds the files of one AgentSetFiles call.
const agentMaxFileBytes = 64 << 20

// AgentSetFiles sets the files of an <input type=file> and fires trusted
// input and change events.
//
// The selection is stored with webapi.SetInputFiles: page script sees a
// FileList of File objects in input.files and C:\fakepath\name in value,
// and new FormData(form) and form submission (multipart/form-data: file
// name, type and bytes) include the files. It does not need scripting:
// the engine's own form submission (JavaScript off) sends them too.
func (d *Doc) AgentSetFiles(n *dom.Node, files []AgentFile) (err error) {
	defer agentRecover(&err)
	ds, err := d.agentElementDoc(n)
	if err != nil {
		return err
	}
	if !n.IsHTMLElement("input") || n.InputType() != "file" {
		return errors.New("the element is not a file input")
	}
	if n.IsDisabled() {
		return errors.New("the element is disabled")
	}
	if len(files) > 1 && !n.HasAttribute("multiple") {
		return errors.New("the file input accepts a single file")
	}
	total := 0
	for _, f := range files {
		total += len(f.Data)
	}
	if total > agentMaxFileBytes || len(files) > 1000 {
		return errors.New("files too large")
	}
	sel := make([]webapi.FormFile, 0, len(files))
	for _, f := range files {
		name := f.Name
		if i := strings.LastIndexAny(name, `/\`); i >= 0 {
			name = name[i+1:]
		}
		sel = append(sel, webapi.FormFile{Name: agentClean(name, 255), Type: agentClean(f.Type, 255), Data: f.Data})
	}
	ds.notifyActivation()
	if serr := ds.setFiles(n, sel); serr != nil { // filechooser.go
		return fmt.Errorf("could not set files: %v", serr)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Storage, timing

// agentMaxStorageItems bounds AgentStorage.
const agentMaxStorageItems = 10000

// agentStorageArea returns the Web Storage area of the top document.
func (d *Doc) agentStorageArea(session bool) (storageArea, error) {
	ds := d.ds
	if ds == nil || ds.unloaded {
		return nil, errors.New("no document")
	}
	if agentInternal(ds) {
		return nil, errAgentInternal
	}
	area := (&host{ds: ds}).Storage(session)
	if area == nil {
		return nil, errors.New("this page has no web storage (opaque origin: data:, sandboxed or error page)")
	}
	return area, nil
}

// AgentStorage returns the items of the Web Storage area of the top
// document's origin (session=true: sessionStorage), keyed as the engine
// keys storage (partitioned by top-level site; storagekey.go). At most
// 10000 items.
func (d *Doc) AgentStorage(session bool) (items [][2]string, err error) {
	defer agentRecover(&err)
	area, err := d.agentStorageArea(session)
	if err != nil {
		return nil, err
	}
	n := min(area.Len(), agentMaxStorageItems)
	for i := 0; i < n; i++ {
		k, ok := area.Key(i)
		if !ok {
			break
		}
		v, _ := area.Get(k)
		items = append(items, [2]string{k, v})
	}
	return items, nil
}

// AgentSetStorage writes the top document's storage area: value nil
// removes key; key "" with value nil clears the area.
func (d *Doc) AgentSetStorage(session bool, key string, value *string) (err error) {
	defer agentRecover(&err)
	area, err := d.agentStorageArea(session)
	if err != nil {
		return err
	}
	switch {
	case value == nil && key == "":
		area.Clear()
	case value == nil:
		area.Remove(key)
	default:
		return area.Set(key, *value)
	}
	return nil
}

// AgentNavTiming returns the navigation timing of the top document in ms
// from navigation start (dns, connect, ttfb, responseEnd,
// domContentLoaded, load when known), its transfer size (transferSize,
// encodedBodySize, decodedBodySize bytes) and redirectCount. Empty for
// documents without a navigation fetch (about:blank).
func (d *Doc) AgentNavTiming() (m map[string]float64) {
	defer agentQuiet()
	m = map[string]float64{}
	ds := d.ds
	if ds == nil || ds.perf == nil {
		return m
	}
	nt := ds.perf
	start := nt.Start
	if start.IsZero() {
		return m
	}
	f := nt.Fetch
	since := func(name string, t time.Time) {
		if !t.IsZero() {
			m[name] = float64(t.Sub(start)) / 1e6
		}
	}
	span := func(name string, a, b time.Time) {
		if !a.IsZero() && !b.IsZero() {
			m[name] = float64(b.Sub(a)) / 1e6
		}
	}
	span("dns", f.DomainLookupStart, f.DomainLookupEnd)
	span("connect", f.ConnectStart, f.ConnectEnd)
	since("requestStart", f.RequestStart)
	since("ttfb", f.ResponseStart)
	since("responseEnd", f.ResponseEnd)
	m["transferSize"] = float64(f.TransferSize)
	m["encodedBodySize"] = float64(f.EncodedBodySize)
	m["decodedBodySize"] = float64(f.DecodedBodySize)
	m["redirectCount"] = float64(nt.RedirectCount)
	if f.ResponseStatus != 0 {
		m["status"] = float64(f.ResponseStatus)
	}
	// DOMContentLoaded and load: the realm's navigation timing entry
	// (the engine keeps no timestamps of its own)
	if w, ok := ds.win.(*webWindow); ok && !w.Closed() && ds.scripting {
		if v, err := w.Eval(`(function(){try{var e=performance.timing;return [e.navigationStart,e.domContentLoadedEventStart,e.loadEventStart]}catch(x){return null}})()`); err == nil {
			if o := v.Object(); o != nil && o.IsArray() && o.Len() == 3 {
				rt := w.Runtime()
				var t [3]float64
				for i := range t {
					x, _ := o.Index(rt, i)
					if x.IsNumber() {
						t[i] = x.Float()
					}
				}
				if t[0] > 0 && t[1] > 0 {
					m["domContentLoaded"] = t[1] - t[0]
				}
				if t[0] > 0 && t[2] > 0 {
					m["load"] = t[2] - t[0]
				}
			}
		}
	}
	return m
}

// ---------------------------------------------------------------------------
// Strings

// agentClean strips control characters (newlines and tabs become
// spaces) and bidi controls from s and cuts it at max runes ("…" when
// cut; max <= 0: no cut).
func agentClean(s string, max int) string {
	clean := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c >= 0x80 {
			clean = false
			break
		}
	}
	if clean && (max <= 0 || len(s) <= max) {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			r = ' '
		case r < 0x20 || r >= 0x7f && r < 0xa0:
			continue
		case agentBidiControl(r):
			continue
		case r == utf8.RuneError:
			r = '\uFFFD'
		}
		if max > 0 && n >= max {
			b.WriteString("…")
			return b.String()
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// agentBidiControl reports bidi formatting characters (which can make
// text read differently from its logical order) and other invisible
// format characters.
func agentBidiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0xFEFF:
		return true
	}
	return false
}

// AgentPDFText starts extracting the text layers of the built-in PDF
// viewer (normally started by painting, which a headless agent tab may
// never do) and reports whether some pages' text is still pending. It
// returns false at once for documents that are not PDF viewers.
func (d *Doc) AgentPDFText() (pending bool) {
	defer agentQuiet()
	if d.ds == nil {
		return false
	}
	v := d.ds.pdf
	if v == nil || v.doc == nil || v.closed.Load() || !v.bind() {
		return v != nil && v.doc != nil && !v.closed.Load() && !d.ds.parseDone
	}
	if v.textQ == nil {
		return false // not opened (password prompt)
	}
	v.queueText(v.currentPage())
	for _, built := range v.textBuilt {
		if !built {
			return true
		}
	}
	return false
}
