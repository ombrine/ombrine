package engine

import (
	"bytes"
	"context"
	"fmt"
	htmltemplate "html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"browser/contentblock"
	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/internal/i18n"
)

// about:inspect, the console for people (suggestion #18).
//
// A small, read-mostly companion to the MCP tools, built on the same
// agent recorder: the console log (levels, uncaught errors with their
// stacks), the network log (status, type, size, timing, requests refused
// by the content blocker with the deciding rule, CSP refusals), the
// element chosen with "Inspect" in the page's context menu (path,
// attributes, box model, computed style) and a JavaScript input that
// evaluates in the inspected page.
//
// The page is an internal page of its own tab, bound to the inspected tab
// by the view parameter tab=<id> (ids come from the UI's
// Config.Inspect). It acts only through the internal-page channel
// (internalchannel.go): no script, opaque origin, not reachable from web
// content (policy.go), actions only from trusted input with a user
// gesture. Everything taken from the inspected page is rendered as text
// by html/template after control and bidi characters are removed. The
// inspected page is never touched synchronously: snapshots and
// evaluations run on its own loop and come back as tasks of this page, so
// a hung or hostile page cannot stall the console. Evaluation is the MCP
// tool's (Page.AgentEval): it refuses internal pages and pages whose
// JavaScript is off.

// InspectHost connects about:inspect to the browser's tabs (Config.Inspect,
// set by the UI). Called on the about:inspect page's loop goroutine: it
// must be fast and goroutine-safe and must not call into that page.
type InspectHost interface {
	// InspectTab returns the inspectable tab with this id, nil if there is
	// none (closed, or not one this window may inspect).
	InspectTab(id string) InspectTarget
}

// InspectTarget is an inspected tab: its current page and the recorder
// that observes it (package agent). Methods are goroutine-safe.
type InspectTarget interface {
	// Page is the tab's current engine page (nil while it has none).
	Page() *Page
	// Console returns the newest max console entries with Seq > since,
	// oldest first.
	Console(since int64, max int) []InspectConsoleEntry
	// Network returns the recorded requests, oldest first (no headers).
	Network() []InspectRequest
	// Request returns one request with its headers.
	Request(id int64) (InspectRequest, bool)
	// Clear empties the console and/or network log.
	Clear(console, network bool)
}

// InspectConsoleEntry is one console message (agent.ConsoleEntry).
type InspectConsoleEntry struct {
	Seq   int64
	Time  time.Time
	Level string // log, info, warn, error, debug
	Text  string // uncaught errors: "Uncaught ..." plus stack lines
	Error bool   // an uncaught exception or unhandled rejection
	Nav   int64  // navigation counter when it was logged
}

// InspectRequest is one request (agent.NetEntry).
type InspectRequest struct {
	ID                      int64
	Start                   time.Time
	Duration                time.Duration
	Done                    bool
	Method, URL, Dest       string
	Initiator               string
	Status                  int
	StatusText, MIME, Proto string
	FromCache, Streamed     bool
	Size                    int64
	Err                     string
	Blocked                 bool // refused by the content blocker
	Redirects               []string
	ReqHeaders, RespHeaders http.Header
	Nav                     int64
	// Copy as cURL (inspectcurl.go); filled with the details only.
	Curl *InspectCurl
}

// InspectCurl is what the recorder kept of a request beyond the MCP
// fields, for "Copy as cURL" (nil: no longer kept, older requests).
type InspectCurl struct {
	Body       []byte // the request body; shorter than BodySize when not kept whole
	BodySize   int64  // bytes of the request body sent
	URL        string // the whole URL ("" when the recorder could not keep it)
	URLClipped bool   // InspectRequest.URL was cut
	HdrClipped bool   // ReqHeaders were cut
	Referer    string // the Referer the loader sent (before redirects)
	CookieSite string // site for cookies: the top-level or initiator URL
	TopNav     bool   // a top-level navigation (SameSite=Lax cookies go)
	NoCookies  bool   // credentials "omit", or "same-origin" across origins
}

func init() {
	channelPages["inspect"] = (*Page).inspectPage
	viewKeys["inspect"] = map[string]bool{"tab": true, "view": true, "level": true, "q": true, "type": true,
		"nq": true, "failed": true, "el": true, "req": true, "all": true, "sq": true}
}

// Bounds of about:inspect.
const (
	inspectMaxRows      = 300              // console rows and requests rendered
	inspectMaxEvals     = 100              // evaluations kept
	inspectMaxPending   = 4                // evaluations running at once
	inspectEvalTimeout  = 10 * time.Second // per evaluation (promises awaited)
	inspectEvalMax      = 64 << 10         // result bytes kept
	inspectSrcMax       = 64 << 10         // source bytes accepted
	inspectSnapTimeout  = 2 * time.Second  // a snapshot of the inspected page
	inspectTickEvery    = time.Second      // live refresh period
	inspectQuietAfter   = 2 * time.Second  // no live refresh this soon after input
	inspectMaxChildren  = 100
	inspectMaxAttrs     = 100
	inspectMaxPath      = 64
	inspectMaxStyleRows = 600
	inspectTextMax      = 8 << 10 // bytes of one console message shown
)

// inspectDoc is the state of an about:inspect document (internalDoc.insp;
// loop goroutine only).
type inspectDoc struct {
	evals    []inspectEval
	evalSeq  int64
	pending  int
	snap     inspectSnap
	snapped  bool // snap holds an answer for the current view
	snapBusy bool
	snapWant bool   // another snapshot was asked for while one ran
	snapUser bool   // ... by the user's action
	sig      uint64 // inspectSignature of the last build
}

// inspectEval is one evaluation typed in the console.
type inspectEval struct {
	Seq     int64
	Time    time.Time
	Src     string
	Result  string
	Err     bool
	Pending bool
}

// inspectSnap is what the inspected page reported (on its own loop).
type inspectSnap struct {
	Answered  bool // false: no page, or it did not answer in time
	URL       string
	Title     string
	Internal  bool
	Scripting bool
	Loading   bool
	ElRef     string // the element view asked about
	El        *inspectElem
	ElErr     string
	ElAll     bool
}

type inspectNodeLink struct {
	Ref, Label string
	Cur        bool
}

type inspectAttr struct{ Name, Value string }

type inspectProp struct{ Name, Value string }

type inspectElem struct {
	Ref, Label   string
	Path         []inspectNodeLink
	InFrame      bool
	Children     []inspectNodeLink
	MoreChildren int
	Attrs        []inspectAttr
	MoreAttrs    int
	Rendered     bool
	Box          AgentBox
	Style        []inspectProp
}

// inspectInit sets up a new about:inspect document: its state, the first
// snapshot of the inspected page and the live refresh (ipageInit).
func (ds *docState) inspectInit() {
	if ds.ipage == nil || ds.ipage.name != "inspect" || ds.ipage.insp != nil {
		return
	}
	ds.ipage.insp = &inspectDoc{}
	ds.inspectSnapshot(true)
	var tick func()
	tick = func() {
		ds.post("internal-page", func() {
			if ds.unloaded || ds.ipage == nil || ds.ipage.insp == nil {
				return
			}
			if ds.channelOK() && !ds.p.hidden && time.Since(ds.lastActivation) >= inspectQuietAfter {
				ds.inspectSnapshot(false)
			}
			time.AfterFunc(inspectTickEvery, tick)
		})
	}
	time.AfterFunc(inspectTickEvery, tick)
}

// inspectState returns the state of the current about:inspect document
// of p, nil while there is none (the first build of a page load).
func (p *Page) inspectState() *inspectDoc {
	ds := p.cur
	if ds == nil || ds.ipage == nil || ds.ipage.name != "inspect" || !ds.channelOK() {
		return nil
	}
	return ds.ipage.insp
}

// inspectView returns the view parameters of ds's URL.
func (ds *docState) inspectView() url.Values {
	view := url.Values{}
	for k, v := range aboutQuery(ds.url) {
		if viewKeys["inspect"][k] {
			view[k] = v
		}
	}
	return view
}

// inspectTarget resolves the tab of view q.
func (p *Page) inspectTarget(q url.Values) InspectTarget {
	id := q.Get("tab")
	if p.cfg.Inspect == nil || id == "" || len(id) > 64 {
		return nil
	}
	return p.cfg.Inspect.InspectTab(id)
}

// inspectSnapshot asks the inspected page for its state (and the element
// of the element view) on its own loop; the answer re-renders this page
// when something changed. One snapshot runs at a time. user marks a
// snapshot the user's own action asked for (its answer does not hold
// input as a live refresh that moved rows does).
func (ds *docState) inspectSnapshot(user bool) {
	st := ds.ipage.insp
	if st.snapBusy {
		st.snapWant = true
		st.snapUser = st.snapUser || user
		return
	}
	q := ds.inspectView()
	tgt := ds.p.inspectTarget(q)
	var tp *Page
	if tgt != nil {
		tp = tgt.Page()
	}
	ref := ""
	if inspectViewName(q) == "element" {
		ref = q.Get("el")
	}
	all := q.Get("all") == "1"
	st.snapBusy = true
	go func() {
		var s inspectSnap
		if tp != nil {
			ctx, cancel := context.WithTimeout(context.Background(), inspectSnapTimeout)
			done := tp.Do(ctx, func(d *Doc) {
				defer func() { _ = recover() }()
				s = inspectTake(d, ref, all)
				s.Answered = true
			})
			cancel()
			if !done {
				s = inspectSnap{}
			}
		}
		ds.post("internal-page", func() {
			st.snapBusy = false
			if ds.unloaded || ds.ipage == nil || ds.ipage.insp != st {
				return
			}
			st.snap, st.snapped = s, true
			if st.snapWant {
				again := st.snapUser
				st.snapWant, st.snapUser = false, false
				ds.inspectSnapshot(again)
			}
			if !ds.channelOK() || !ds.parseDone {
				// (an answer that beats the parse of the page's first
				// HTML: a render now morphs an empty document and its
				// signature hides the change; the next tick renders)
				return
			}
			if sig := ds.inspectSignature(); sig != st.sig {
				ds.inspectRender(user)
			}
		})
	}()
}

// inspectSignature summarizes what the page would show (the recorder's
// logs, the snapshot, the evaluations), so that a live refresh rebuilds
// it only when something changed.
func (ds *docState) inspectSignature() uint64 {
	st := ds.ipage.insp
	h := newFNV()
	q := ds.inspectView()
	h.str(q.Encode())
	if tgt := ds.p.inspectTarget(q); tgt != nil {
		h.int(1)
		for _, e := range tgt.Console(0, 1) {
			h.int(e.Seq)
		}
		if inspectViewName(q) == "network" {
			for _, r := range tgt.Network() {
				h.int(r.ID)
				if r.Done {
					h.int(1)
				}
			}
		}
	}
	s := st.snap
	h.str(s.URL)
	h.str(s.Title)
	h.bool(s.Answered, s.Internal, s.Scripting, s.Loading)
	h.str(s.ElErr)
	if e := s.El; e != nil {
		h.str(fmt.Sprint(e.Box, e.Rendered, len(e.Children), e.MoreChildren, len(e.Path)))
		for _, a := range e.Attrs {
			h.str(a.Name)
			h.str(a.Value)
		}
		for _, p := range e.Style {
			h.str(p.Value)
		}
	}
	for _, e := range st.evals {
		h.int(e.Seq)
		h.bool(e.Pending)
	}
	return h.sum
}

// fnvHash is a tiny FNV-1a accumulator.
type fnvHash struct{ sum uint64 }

func newFNV() *fnvHash { return &fnvHash{sum: 14695981039346656037} }

func (h *fnvHash) byte(b byte) { h.sum = (h.sum ^ uint64(b)) * 1099511628211 }

func (h *fnvHash) str(s string) {
	for i := 0; i < len(s); i++ {
		h.byte(s[i])
	}
	h.byte(0xff)
}

func (h *fnvHash) int(v int64) {
	for i := 0; i < 8; i++ {
		h.byte(byte(v >> (8 * i)))
	}
}

func (h *fnvHash) bool(vs ...bool) {
	for _, v := range vs {
		if v {
			h.byte(1)
		} else {
			h.byte(2)
		}
	}
}

// inspectTake runs on the inspected page's loop: its state and, for ref,
// the element.
func inspectTake(d *Doc, ref string, all bool) (s inspectSnap) {
	ds := d.ds
	if ds == nil {
		return s
	}
	p := ds.p
	s.URL = ds.urlString()
	if ds.viewSource {
		s.URL = "view-source:" + s.URL
	}
	s.Title = p.title
	s.Internal = agentInternal(ds)
	s.Scripting = ds.scripting
	s.Loading = p.loading || !ds.loadFired
	s.ElRef, s.ElAll = ref, all
	if ref == "" || s.Internal {
		return s
	}
	n, err := d.AgentResolve(ref)
	if err != nil || n == nil || n.Type != dom.ElementNode {
		s.ElErr = i18n.T("inspectpage.el_gone", "The element is no longer in the page (it was removed, or the page navigated). Right-click an element in the page and choose Inspect.")
		return s
	}
	if eds, err := d.agentElementDoc(n); err != nil || eds == nil {
		s.ElErr = i18n.T("inspectpage.el_cannot", "This element cannot be inspected.")
		return s
	}
	s.El = inspectElement(d, n, all)
	return s
}

// inspectElement describes n for the element view (on its page's loop).
func inspectElement(d *Doc, n *dom.Node, all bool) *inspectElem {
	e := &inspectElem{Ref: d.AgentRef(n), Label: inspectLabel(n)}
	// path: ancestors through shadow roots and frames, root first
	var path []inspectNodeLink
	ds := d.agentDocOf(n)
	x := n
	for i := 0; x != nil && i < 4*inspectMaxPath; i++ {
		switch x.Type {
		case dom.ElementNode:
			path = append(path, inspectNodeLink{Ref: d.AgentRef(x), Label: inspectLabel(x), Cur: x == n})
			x = x.Parent
			continue
		case dom.DocumentFragmentNode:
			if h := x.ShadowHost(); h != nil {
				path = append(path, inspectNodeLink{Label: "#shadow-root"})
				x = h
				continue
			}
		case dom.DocumentNode:
			if ds != nil && ds.parent != nil && ds.frameEl != nil && !agentInternal(ds.parent) {
				e.InFrame = true
				path = append(path, inspectNodeLink{Label: "#document"})
				x, ds = ds.frameEl, ds.parent
				continue
			}
		}
		break
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	if len(path) > inspectMaxPath {
		keep := inspectMaxPath / 2
		cut := append(append(append([]inspectNodeLink{}, path[:keep]...), inspectNodeLink{Label: "…"}), path[len(path)-keep:]...)
		path = cut
	}
	e.Path = path
	// children (and a shadow root's)
	addKids := func(parent *dom.Node, prefix string) {
		for c := parent.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != dom.ElementNode {
				continue
			}
			if len(e.Children) >= inspectMaxChildren {
				e.MoreChildren++
				continue
			}
			e.Children = append(e.Children, inspectNodeLink{Ref: d.AgentRef(c), Label: prefix + inspectLabel(c)})
		}
	}
	addKids(n, "")
	if sr := n.ShadowRoot(); sr != nil {
		addKids(sr, "#shadow-root › ")
	}
	if n.TemplateContent != nil {
		addKids(n.TemplateContent, "#content › ")
	}
	for _, a := range n.Attrs {
		if len(e.Attrs) >= inspectMaxAttrs {
			e.MoreAttrs++
			continue
		}
		e.Attrs = append(e.Attrs, inspectAttr{Name: agentClean(a.QualifiedName(), 128), Value: inspectText(a.Value, 4096)})
	}
	props := agentStyleProps
	if all {
		props = css.AllProperties()
	}
	vals, box := d.AgentStyle(n, props)
	e.Box = box
	e.Rendered = !box.Border.Empty() || box.Border.W() > 0 || box.Border.H() > 0
	names := make([]string, 0, len(vals))
	for k := range vals {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if len(e.Style) >= inspectMaxStyleRows {
			break
		}
		e.Style = append(e.Style, inspectProp{Name: k, Value: vals[k]})
	}
	return e
}

// inspectLabel is a CSS-like label of element n: tag#id.class1.class2.
func inspectLabel(n *dom.Node) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(n.LocalName))
	if id := strings.TrimSpace(n.GetAttr("id")); id != "" {
		b.WriteString("#" + id)
	}
	if cls := strings.Fields(n.GetAttr("class")); len(cls) > 0 {
		for i, c := range cls {
			if i == 3 {
				b.WriteString("…")
				break
			}
			b.WriteString("." + c)
		}
	}
	return agentClean(b.String(), 80)
}

// inspectText makes page-chosen text safe to show as text: control
// characters other than newline and tab and bidi formatting characters
// go, invalid UTF-8 becomes U+FFFD, the length is cut at max bytes.
// (HTML escaping is html/template's.)
func inspectText(s string, max int) string {
	cut := false
	if max > 0 && len(s) > max {
		for max > 0 && s[max]&0xC0 == 0x80 {
			max--
		}
		s, cut = s[:max], true
	}
	clean := utf8.ValidString(s)
	for i := 0; clean && i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\n' && c != '\t' || c == 0x7f || c >= 0x80 {
			clean = false
		}
	}
	if !clean {
		var b strings.Builder
		for _, r := range s {
			switch {
			case r == '\n' || r == '\t':
			case r == '\r':
				continue
			case r < 0x20 || r >= 0x7f && r < 0xa0:
				continue
			case agentBidiControl(r):
				continue
			}
			b.WriteRune(r) // RuneError for invalid bytes
		}
		s = b.String()
	}
	if cut {
		s += "…"
	}
	return s
}

// inspectViewName normalizes the view parameter.
func inspectViewName(q url.Values) string {
	switch v := q.Get("view"); v {
	case "network", "element":
		return v
	}
	return "console"
}

// inspectURL is the about:inspect URL of view q (view parameters only, in
// a fixed order, empty ones left out).
func inspectURL(q url.Values) string {
	var parts []string
	for _, k := range []string{"tab", "view", "level", "q", "type", "nq", "failed", "el", "req", "all", "sq"} {
		v := lastValue(q[k])
		if k == "view" && v == "console" {
			v = ""
		}
		if v == "" {
			continue
		}
		parts = append(parts, k+"="+url.QueryEscape(v))
	}
	if len(parts) == 0 {
		return "about:inspect"
	}
	return "about:inspect?" + strings.Join(parts, "&")
}

// lastValue is the last of vs ("" for none): a checkbox after its hidden
// "off" input wins.
func lastValue(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

// ---------------------------------------------------------------------------
// The page

type inspectRow struct {
	ID, Class, Time, Level, Text string
	Multi                        bool
	Eval                         bool
	Src, Result                  string
	Err, Pending, Sep            bool
}

type inspectReqRow struct {
	ID, Class, Status, Method, Type, Size, Time, URL, Note string
	N                                                      int64
	Copy                                                   bool // "Copy as cURL" offered (inspectcurl.go)
}

type inspectKV struct{ K, V string }

type inspectReqDetail struct {
	N                     int64
	Copy                  bool // "Copy as cURL" offered (inspectcurl.go)
	URL                   string
	General               []inspectKV
	Redirects             []string
	ReqHeaders, RespHdrs  []inspectKV
	Rule, RuleList, Error string
}

type inspectBoxSide struct{ T, R, B, L string }

type inspectBoxView struct {
	M, Bo, P inspectBoxSide
	W, H     string
}

type inspectPageData struct {
	Title     string
	Problem   string
	HasTab    bool
	URL       string
	PageTitle string
	Origin    string
	Busy      bool
	Loading   bool
	View      string
	ErrN      int
	ReqN      int
	JS        bool
	Msg       string

	// console
	Level, Q  string
	Rows      []inspectRow
	RowsNote  string
	EvalsBusy bool

	// network
	Type, NQ string
	Failed   bool
	Reqs     []inspectReqRow
	ReqsNote string
	Detail   *inspectReqDetail

	// element
	El      string
	Elem    *inspectElem
	ElErr   string
	ElWait  bool
	All     bool
	SQ      string
	Style   []inspectProp
	BoxView *inspectBoxView
	Hidden  int
}

// inspectPage builds about:inspect?tab=ID[&view=console|network|element]...
func (p *Page) inspectPage(q url.Values, ic *ipCtx) string {
	st := p.inspectState()
	d := inspectPageData{Title: i18n.T("inspectpage.console", "Console"), View: inspectViewName(q)}
	tgt := p.inspectTarget(q)
	if ic.Action {
		d.Msg = p.inspectAction(st, tgt, q, ic)
		d.View = inspectViewName(q)
	}
	switch {
	case p.cfg.Inspect == nil:
		d.Problem = i18n.T("inspectpage.no_console", "The console is not available in this window.")
	case q.Get("tab") == "":
		d.Problem = i18n.T("inspectpage.no_tab", "Open the console from the tab you want to inspect: press F12 (or Ctrl+Shift+I), or right-click the page and choose Inspect.")
	case tgt == nil:
		d.Problem = i18n.T("inspectpage.tab_closed", "The inspected tab was closed.")
	}
	if d.Problem != "" {
		return renderInspect(d)
	}
	d.HasTab = true
	var snap inspectSnap
	if st != nil {
		snap = st.snap
	}
	if snap.Answered {
		d.URL, d.PageTitle = inspectText(snap.URL, 2048), agentClean(snap.Title, 200)
		d.Loading, d.JS = snap.Loading, snap.Scripting
		if u, err := url.Parse(snap.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			d.Origin = u.Scheme + "://" + agentClean(u.Host, 256)
		} else if err == nil {
			d.Origin = agentClean(u.Scheme+":", 32)
		}
		if snap.Internal {
			d.Problem = i18n.T("inspectpage.internal", "Internal browser pages cannot be inspected.")
		}
		if d.PageTitle != "" {
			d.Title = i18n.T("inspectpage.console_title", "Console: {title}", "title", d.PageTitle)
		}
	} else {
		d.Busy = st != nil && st.snapped
	}
	if d.Problem != "" {
		return renderInspect(d)
	}
	console := tgt.Console(0, maxInspectConsole)
	for _, e := range console {
		if e.Level == "error" {
			d.ErrN++
		}
	}
	reqs := tgt.Network()
	d.ReqN = len(reqs)
	switch d.View {
	case "network":
		p.inspectNetwork(&d, tgt, reqs, q)
	case "element":
		inspectElementView(&d, st, snap, q)
	default:
		inspectConsoleView(&d, st, console, q)
	}
	if st != nil {
		st.sig = p.cur.inspectSignature() // live refreshes rebuild only on changes
	}
	return renderInspect(d)
}

// maxInspectConsole is how many console entries the page reads (the
// recorder keeps at most 1000).
const maxInspectConsole = 1000

// inspectAction applies a channel action; the result is the toast text.
func (p *Page) inspectAction(st *inspectDoc, tgt InspectTarget, q url.Values, ic *ipCtx) string {
	op := lastValue(q["op"])
	defer func() { ic.NewURL = inspectURL(q) }()
	if c := lastValue(q["copy"]); c != "" {
		// "Copy as cURL" buttons (inspectcurl.go), also inside the
		// request table's op=req form
		return p.inspectCopy(st, tgt, c)
	}
	switch op {
	case "view":
		if v := lastValue(q["view"]); v != "" {
			q.Set("view", v)
		}
		if q.Get("view") != "network" {
			q.Del("req")
		}
	case "filter":
		for _, k := range []string{"level", "q", "type", "nq", "failed", "all", "sq"} {
			if vs, ok := q[k]; ok {
				v := strings.TrimSpace(lastValue(vs))
				if len(v) > 256 {
					v = truncateUTF8(v, 256)
				}
				q.Set(k, v)
			}
		}
	case "clear":
		if tgt != nil {
			switch lastValue(q["what"]) {
			case "network":
				tgt.Clear(false, true)
				q.Del("req")
			default:
				tgt.Clear(true, false)
				if st != nil {
					st.evals = nil
				}
			}
		}
	case "reload":
		if tgt != nil {
			if tp := tgt.Page(); tp != nil {
				tp.Reload()
				return i18n.T("inspectpage.reloading", "Reloading the page.")
			}
		}
	case "req":
		if n, err := strconv.ParseInt(lastValue(q["req"]), 10, 64); err == nil && n > 0 {
			q.Set("req", strconv.FormatInt(n, 10))
			q.Set("view", "network")
		} else {
			q.Del("req")
		}
	case "closereq":
		q.Del("req")
	case "sel":
		if ref := lastValue(q["el"]); inspectRefOK(ref) {
			q.Set("el", ref)
			q.Set("view", "element")
		}
	case "eval":
		src := lastValue(q["src"]) // a form value, never a view parameter
		q.Del("src")
		return p.inspectEval(st, tgt, src)
	case "find":
		sel := strings.TrimSpace(lastValue(q["sel"]))
		q.Del("sel")
		q.Set("view", "element")
		return p.inspectFind(st, tgt, sel, q)
	}
	if st != nil {
		if ds := p.cur; ds != nil && ds.ipage != nil && ds.ipage.insp == st {
			// a snapshot for the new view (element, all properties)
			ds.post("internal-page", func() {
				if ds.channelOK() && ds.ipage.insp == st {
					ds.inspectSnapshot(true)
				}
			})
		}
	}
	return ""
}

// inspectRefOK checks the syntax of an element ref (e<digits>).
func inspectRefOK(ref string) bool {
	if len(ref) < 2 || len(ref) > 12 || ref[0] != 'e' {
		return false
	}
	for i := 1; i < len(ref); i++ {
		if ref[i] < '0' || ref[i] > '9' {
			return false
		}
	}
	return true
}

// inspectEval starts the evaluation of src in the inspected page: the
// MCP tool's Page.AgentEval (refuses internal pages and pages whose
// JavaScript is off; script time limit and a 10 s promise wait); the
// result comes back as a task of this page.
func (p *Page) inspectEval(st *inspectDoc, tgt InspectTarget, src string) string {
	if st == nil || tgt == nil {
		return ""
	}
	if strings.TrimSpace(src) == "" {
		return ""
	}
	if len(src) > inspectSrcMax {
		return i18n.T("inspectpage.code_too_long", "The code is too long (at most 64 KiB).")
	}
	if st.pending >= inspectMaxPending {
		return i18n.T("inspectpage.wait_evals", "Wait for the running evaluations to finish.")
	}
	tp := tgt.Page()
	if tp == nil {
		return i18n.T("inspectpage.no_page", "The inspected tab has no page.")
	}
	ds := p.cur
	st.evalSeq++
	ev := inspectEval{Seq: st.evalSeq, Time: time.Now(), Src: inspectText(src, 8192), Pending: true}
	st.evals = append(st.evals, ev)
	if len(st.evals) > inspectMaxEvals {
		st.evals = append([]inspectEval(nil), st.evals[len(st.evals)-inspectMaxEvals:]...)
	}
	st.pending++
	seq := ev.Seq
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), inspectEvalTimeout)
		res, err := tp.AgentEval(ctx, src, nil, inspectEvalMax)
		timedOut := ctx.Err() != nil
		cancel()
		if err != nil {
			res = err.Error()
			if timedOut {
				res = i18n.T("inspectpage.eval_timeout", "The evaluation did not finish within 10 seconds.")
			}
		}
		ds.post("internal-page", func() {
			st.pending--
			for i := range st.evals {
				if st.evals[i].Seq == seq {
					st.evals[i].Pending = false
					st.evals[i].Result = inspectText(res, inspectEvalMax)
					st.evals[i].Err = err != nil
				}
			}
			if ds.channelOK() && ds.ipage.insp == st {
				ds.inspectRender(true)
			}
		})
	}()
	return ""
}

// inspectFind selects the first element matching sel in the inspected
// page (the MCP query's selector rules); the answer comes back as a task.
func (p *Page) inspectFind(st *inspectDoc, tgt InspectTarget, sel string, q url.Values) string {
	if st == nil || tgt == nil || sel == "" {
		return ""
	}
	if len(sel) > 1024 {
		return i18n.T("inspectpage.sel_too_long", "The selector is too long.")
	}
	tp := tgt.Page()
	if tp == nil {
		return ""
	}
	ds := p.cur
	view := cloneValues(q)
	go func() {
		ref, msg := "", ""
		ctx, cancel := context.WithTimeout(context.Background(), inspectSnapTimeout)
		ok := tp.Do(ctx, func(d *Doc) {
			defer func() { _ = recover() }()
			if d.ds == nil || agentInternal(d.ds) {
				msg = i18n.T("inspectpage.internal", "Internal browser pages cannot be inspected.")
				return
			}
			nodes, err := d.AgentQuery(sel, 1)
			switch {
			case err != nil:
				msg = i18n.T("inspectpage.bad_selector", "Invalid selector: {err}", "err", agentClean(err.Error(), 200))
			case len(nodes) == 0:
				msg = i18n.T("inspectpage.no_match", "No element matches {sel}.", "sel", agentClean(sel, 200))
			default:
				ref = d.AgentRef(nodes[0])
			}
		})
		cancel()
		if !ok {
			msg = i18n.T("inspectpage.no_answer", "The page did not answer.")
		}
		ds.post("internal-page", func() {
			if !ds.channelOK() || ds.ipage.insp != st {
				return
			}
			if ref != "" {
				view.Set("el", ref)
				ds.ipageReplaceURL(inspectURL(view))
				ds.inspectSnapshot(true)
				return
			}
			if msg != "" {
				ds.inspectToast(msg)
			}
		})
	}()
	return ""
}

// inspectRender rebuilds the page in place. A live refresh (user false)
// keeps an earlier toast and holds input a moment when rows moved
// (channelInputOK); the answer to the user's own action does neither
// hold input nor drop the action's toast.
func (ds *docState) inspectRender(user bool) {
	if !user {
		ds.ipageRender(&ipCtx{Tick: true}, nil)
		return
	}
	toast := ds.doc.GetElementByID("toast")
	if toast != nil && toast.Parent != nil {
		toast.Parent.RemoveChild(toast)
	}
	ds.ipageRender(&ipCtx{}, nil)
	if toast != nil && ds.doc.GetElementByID("toast") == nil {
		if b := ds.doc.Body(); b != nil {
			b.AppendChild(toast)
		}
	}
}

// inspectToast shows msg in the page's toast (an answer that came back
// after the action).
func (ds *docState) inspectToast(msg string) {
	b := ds.doc.Body()
	if b == nil {
		return
	}
	if old := ds.doc.GetElementByID("toast"); old != nil && old.Parent != nil {
		old.Parent.RemoveChild(old)
	}
	t := ds.doc.CreateElement("div")
	t.SetAttribute("id", "toast")
	t.SetAttribute("class", "toast")
	t.SetAttribute("role", "status")
	t.AppendChild(ds.doc.CreateTextNode(msg))
	b.AppendChild(t)
	ds.ipageToast()
	ds.p.dirty = true
}

// inspectConsoleView fills the console view: messages (newest first)
// with the evaluations interleaved by time.
func inspectConsoleView(d *inspectPageData, st *inspectDoc, console []InspectConsoleEntry, q url.Values) {
	d.Level = q.Get("level")
	switch d.Level {
	case "error", "warn", "info", "debug", "errors":
	default:
		d.Level = ""
	}
	d.Q = agentClean(q.Get("q"), 256)
	ql := strings.ToLower(d.Q)
	keep := func(e InspectConsoleEntry) bool {
		switch d.Level {
		case "errors":
			if !e.Error {
				return false
			}
		case "error", "warn", "info", "debug":
			lv := e.Level
			if lv == "log" {
				lv = "info"
			}
			if lv == "warning" {
				lv = "warn"
			}
			if lv == "trace" {
				lv = "debug"
			}
			if lv != d.Level {
				return false
			}
		}
		return ql == "" || strings.Contains(strings.ToLower(e.Text), ql)
	}
	var evals []inspectEval
	if st != nil {
		evals = st.evals
		d.EvalsBusy = st.pending >= inspectMaxPending
	}
	total, shown := 0, 0
	ci, ei := len(console)-1, len(evals)-1
	lastNav := int64(-1)
	for (ci >= 0 || ei >= 0) && shown < inspectMaxRows {
		if ei >= 0 && (ci < 0 || !evals[ei].Time.Before(console[ci].Time)) {
			e := evals[ei]
			ei--
			if d.Level != "" || ql != "" && !strings.Contains(strings.ToLower(e.Src), ql) {
				continue
			}
			r := inspectRow{ID: "v" + strconv.FormatInt(e.Seq, 10), Class: "ev", Eval: true, Time: e.Time.Format("15:04:05.000"),
				Src: e.Src, Result: e.Result, Err: e.Err, Pending: e.Pending}
			if e.Err {
				r.Class += " l-error"
			}
			d.Rows = append(d.Rows, r)
			shown++
			continue
		}
		e := console[ci]
		ci--
		if !keep(e) {
			continue
		}
		total++
		if lastNav >= 0 && e.Nav != lastNav && d.Level == "" && ql == "" {
			d.Rows = append(d.Rows, inspectRow{ID: "n" + strconv.FormatInt(lastNav, 10), Sep: true})
		}
		lastNav = e.Nav
		lv := e.Level
		switch lv {
		case "warning":
			lv = "warn"
		case "log", "":
			lv = "info"
		}
		text := inspectText(e.Text, inspectTextMax)
		r := inspectRow{ID: "c" + strconv.FormatInt(e.Seq, 10), Class: "l-" + lv, Time: e.Time.Format("15:04:05.000"),
			Level: e.Level, Text: text, Multi: strings.Contains(text, "\n")}
		if e.Error {
			r.Level = "uncaught"
		}
		if inspectIsCSP(e.Text) {
			r.Class += " csp"
			r.Level += " (CSP)"
		}
		d.Rows = append(d.Rows, r)
		shown++
	}
	for ; ci >= 0; ci-- {
		if keep(console[ci]) {
			total++
		}
	}
	if total > shown {
		d.RowsNote = i18n.T("inspectpage.rows_note", "Showing the newest {shown} of {total} messages.", "shown", shown, "total", total)
	}
}

// inspectIsCSP recognizes Content Security Policy refusals (Chromium's
// wording, and the engine's frame-ancestors / X-Frame-Options refusals).
func inspectIsCSP(s string) bool {
	return strings.Contains(s, "Content Security Policy") || strings.Contains(s, "frame-ancestors") ||
		strings.Contains(s, "CSP ")
}

// inspectNetwork fills the network view.
func (p *Page) inspectNetwork(d *inspectPageData, tgt InspectTarget, reqs []InspectRequest, q url.Values) {
	d.Type = q.Get("type")
	switch d.Type {
	case "document", "iframe", "script", "style", "image", "font", "fetch", "other":
	default:
		d.Type = ""
	}
	d.NQ = agentClean(q.Get("nq"), 256)
	d.Failed = q.Get("failed") == "1"
	nql := strings.ToLower(d.NQ)
	rules := p.inspectRules(tgt, reqs)
	var bytesIn int64
	blocked, failed := 0, 0
	var sel []InspectRequest
	for _, r := range reqs {
		bytesIn += r.Size
		bad := r.Err != "" || r.Status >= 400
		if r.Blocked {
			blocked++
		} else if bad {
			failed++
		}
		if d.Type != "" && r.Dest != d.Type || d.Failed && !bad || nql != "" && !strings.Contains(strings.ToLower(r.URL), nql) {
			continue
		}
		sel = append(sel, r)
	}
	total := len(sel)
	if len(sel) > inspectMaxRows {
		sel = sel[len(sel)-inspectMaxRows:]
	}
	note := i18n.T("inspectpage.n_requests", "{n, plural, one {# request} other {# requests}}", "n", len(reqs)) + " · " +
		i18n.T("inspectpage.received", "{size} received", "size", inspectSize(bytesIn))
	if blocked > 0 {
		note += " · " + i18n.T("inspectpage.n_blocked", "{n} blocked", "n", blocked)
	}
	if failed > 0 {
		note += " · " + i18n.T("inspectpage.n_failed", "{n} failed", "n", failed)
	}
	if total > len(sel) {
		note += " · " + i18n.T("inspectpage.reqs_newest", "showing the newest {shown} of {total}", "shown", len(sel), "total", total)
	}
	d.ReqsNote = note
	for _, r := range sel {
		row := inspectReqRow{ID: "r" + strconv.FormatInt(r.ID, 10), N: r.ID, Method: agentClean(r.Method, 16), Type: r.Dest,
			URL: agentClean(r.URL, 2048), Copy: inspectCopyOK(r)}
		switch {
		case r.Blocked:
			row.Status, row.Class = i18n.T("inspectpage.st_blocked", "blocked"), "blocked"
			if ru, ok := rules[r.URL]; ok {
				row.Note = i18n.T("inspectpage.blocked_rule", "Blocked by the content blocker, rule {rule}", "rule", ru[0])
				if ru[1] != "" {
					row.Note += " (" + ru[1] + ")"
				}
			} else {
				row.Note = i18n.T("inspectpage.blocked", "Blocked by the content blocker")
			}
		case r.Err != "":
			row.Status, row.Class = i18n.T("inspectpage.st_failed", "failed"), "failed"
			row.Note = agentClean(r.Err, 300)
			if inspectIsCSP(r.Err) {
				row.Class += " csp"
			}
		case !r.Done:
			row.Status, row.Class = i18n.T("inspectpage.st_pending", "pending"), "pending"
		default:
			row.Status = strconv.Itoa(r.Status)
			if r.Status >= 400 {
				row.Class = "failed"
			}
			if r.FromCache {
				row.Status = i18n.T("inspectpage.st_cache", "{status} (cache)", "status", row.Status)
			}
		}
		if r.Done {
			row.Time = inspectDur(r.Duration)
			if r.Err == "" {
				row.Size = inspectSize(r.Size)
			}
		}
		d.Reqs = append(d.Reqs, row)
	}
	if n, err := strconv.ParseInt(q.Get("req"), 10, 64); err == nil && n > 0 {
		if r, ok := tgt.Request(n); ok {
			d.Detail = inspectDetail(r, rules)
		}
	}
}

// inspectRules maps the URLs the content blocker refused, from the
// inspected page's request log (about:blocked), to [rule, list].
func (p *Page) inspectRules(tgt InspectTarget, reqs []InspectRequest) map[string][2]string {
	any := false
	for _, r := range reqs {
		if r.Blocked {
			any = true
			break
		}
	}
	tp := tgt.Page()
	if !any || tp == nil {
		return nil
	}
	svc := tp.contentBlocker()
	id := tp.ContentBlockLogID()
	if svc == nil || id == 0 {
		return nil
	}
	pg := svc.PageByID(id)
	if pg == nil {
		return nil
	}
	entries, _ := pg.Log()
	out := map[string][2]string{}
	for _, e := range entries {
		if e.Action == contentblock.ActionBlocked || e.Action == contentblock.ActionRedirected {
			out[e.URL] = [2]string{cbSafeText(e.Rule, 512), cbSafeText(ContentListName(e.List), 128)}
		}
	}
	return out
}

// inspectDetail describes one request.
func inspectDetail(r InspectRequest, rules map[string][2]string) *inspectReqDetail {
	dt := &inspectReqDetail{N: r.ID, URL: agentClean(r.URL, 4096), Copy: inspectCopyOK(r)}
	add := func(k, v string) {
		if v != "" {
			dt.General = append(dt.General, inspectKV{k, v})
		}
	}
	add(i18n.T("inspectpage.k_method", "Method"), agentClean(r.Method, 16))
	if r.Done && r.Err == "" {
		add(i18n.T("inspectpage.k_status", "Status"), strings.TrimSpace(strconv.Itoa(r.Status)+" "+agentClean(r.StatusText, 100)))
	}
	add(i18n.T("inspectpage.k_type", "Type"), r.Dest)
	add(i18n.T("inspectpage.k_content_type", "Content type"), agentClean(r.MIME, 200))
	add(i18n.T("inspectpage.k_protocol", "Protocol"), agentClean(r.Proto, 32))
	add(i18n.T("inspectpage.k_initiator", "Initiator"), agentClean(r.Initiator, 1024))
	add(i18n.T("inspectpage.k_started", "Started"), r.Start.Format("15:04:05.000"))
	if r.Done {
		add(i18n.T("inspectpage.k_duration", "Duration"), inspectDur(r.Duration))
		if r.Err == "" {
			add(i18n.T("inspectpage.k_size", "Size"), inspectSize(r.Size))
		}
	}
	if r.FromCache {
		add(i18n.T("inspectpage.k_cache", "Cache"), i18n.T("inspectpage.from_cache", "served from the HTTP cache"))
	}
	for _, u := range r.Redirects {
		dt.Redirects = append(dt.Redirects, agentClean(u, 1024))
	}
	dt.ReqHeaders = inspectHeaders(r.ReqHeaders)
	dt.RespHdrs = inspectHeaders(r.RespHeaders)
	if r.Err != "" {
		dt.Error = agentClean(r.Err, 512)
	}
	if r.Blocked {
		if ru, ok := rules[r.URL]; ok {
			dt.Rule, dt.RuleList = ru[0], ru[1]
		}
	}
	return dt
}

func inspectHeaders(h http.Header) []inspectKV {
	if len(h) == 0 {
		return nil
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []inspectKV
	for _, k := range keys {
		for _, v := range h[k] {
			if len(out) >= 200 {
				return out
			}
			out = append(out, inspectKV{agentClean(k, 256), agentClean(v, 2048)})
		}
	}
	return out
}

// inspectElementView fills the element view from the snapshot.
func inspectElementView(d *inspectPageData, st *inspectDoc, snap inspectSnap, q url.Values) {
	d.El = q.Get("el")
	if !inspectRefOK(d.El) {
		d.El = ""
	}
	d.All = q.Get("all") == "1"
	d.SQ = agentClean(q.Get("sq"), 256)
	if d.El == "" {
		return
	}
	if !snap.Answered || snap.ElRef != d.El {
		d.ElWait = true
		return
	}
	if snap.ElErr != "" {
		d.ElErr = snap.ElErr
		return
	}
	e := snap.El
	if e == nil {
		d.ElWait = true
		return
	}
	d.Elem = e
	sql := strings.ToLower(d.SQ)
	for _, p := range e.Style {
		if sql != "" && !strings.Contains(p.Name, sql) && !strings.Contains(strings.ToLower(p.Value), sql) {
			d.Hidden++
			continue
		}
		d.Style = append(d.Style, p)
	}
	if e.Rendered {
		b := e.Box
		side := func(outer, inner geom.Rect) inspectBoxSide {
			return inspectBoxSide{T: inspectNum(inner.Min.Y - outer.Min.Y), R: inspectNum(outer.Max.X - inner.Max.X),
				B: inspectNum(outer.Max.Y - inner.Max.Y), L: inspectNum(inner.Min.X - outer.Min.X)}
		}
		d.BoxView = &inspectBoxView{M: side(b.Margin, b.Border), Bo: side(b.Border, b.Padding), P: side(b.Padding, b.Content),
			W: inspectNum(b.Content.W()), H: inspectNum(b.Content.H())}
	}
}

func inspectNum(v float64) string {
	v = math.Round(v*100) / 100
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func inspectSize(n int64) string {
	switch {
	case n < 1024:
		return strconv.FormatInt(n, 10) + " B"
	case n < 1<<20:
		return strconv.FormatFloat(float64(n)/1024, 'f', 1, 64) + " kB"
	}
	return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
}

func inspectDur(d time.Duration) string {
	if d < time.Second {
		return strconv.FormatInt(d.Milliseconds(), 10) + " ms"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 2, 64) + " s"
}

func renderInspect(d inspectPageData) string {
	var buf bytes.Buffer
	if err := inspectTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:inspect", err)
	}
	return buf.String()
}

// ---------------------------------------------------------------------------
// "Inspect" in the page's context menu

// ContextInspect calls fn (on the page goroutine) with the element ref
// ("e<N>", as the MCP tools use) of the element under the pointer of
// context menu id, "" if there is none (any more) or it is in an internal
// page. Goroutine-safe; fn must not block.
func (p *Page) ContextInspect(id uint64, fn func(ref string)) {
	if fn == nil {
		return
	}
	ok := p.post("user-interaction", func() {
		for _, ds := range p.allDocs() {
			if ds.ctxMenu.id != id || id == 0 || !ds.current() {
				continue
			}
			n := ds.ctxMenu.target
			for n != nil && n.Type != dom.ElementNode {
				n = n.Parent
			}
			if n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc || agentInternal(ds) {
				break
			}
			fn((&Doc{ds: p.cur}).AgentRef(n))
			return
		}
		fn("")
	})
	if !ok {
		fn("")
	}
}

// ---------------------------------------------------------------------------
// Template

const inspectCSS = `
body{background:#fff}
header.ih{padding:10px 16px;gap:16px;flex-wrap:wrap}
header.ih .tt{flex:1;min-width:0}
header.ih h1{font-size:18px}
header.ih .u{display:block;color:#5f6368;font-size:12px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
form.tabs{display:flex;gap:4px;margin:0}
form.tabs button{font-size:13px;padding:6px 14px;border:1px solid #dadce0;border-radius:16px;background:#fff;color:#202124;cursor:pointer}
form.tabs button.on{background:#d3e3fd;border-color:#d3e3fd;color:#041e49;font-weight:bold}
.badge{display:inline-block;min-width:16px;padding:0 4px;border-radius:8px;background:#d93025;color:#fff;font-size:11px;text-align:center}
main.im{max-width:none;padding:8px 16px 32px}
.bar{display:flex;gap:12px;align-items:center;flex-wrap:wrap;margin:8px 0;font-size:13px}
.bar form{display:flex;gap:8px;align-items:center;margin:0}
.bar input[type=text]{font-size:13px;padding:3px 6px;width:220px}
.bar .note{color:#5f6368}
.evalf{display:flex;gap:8px;align-items:center;margin:8px 0 2px;font-family:monospace}
.evalf .pr{color:#1a73e8;font-weight:bold}
.evalf input[type=text]{flex:1;font-family:monospace;font-size:13px;padding:5px 8px}
.hint{color:#5f6368;font-size:12px;margin:2px 0 8px}
.log{border-top:1px solid #e8eaed;font-family:monospace;font-size:12px}
.e{display:flex;gap:10px;align-items:baseline;padding:3px 6px;border-bottom:1px solid #f1f3f4}
.e .t{color:#80868b;flex:none}
.e .lv{flex:none;width:72px;color:#5f6368}
.e pre{margin:0;white-space:pre-wrap;word-break:break-word;flex:1;min-width:0;font:inherit}
.e.l-warn{background:#fef7e0;color:#5c3c00}
.e.l-error{background:#fce8e6;color:#a50e0e}
.e.l-debug{color:#5f6368}
.e.ev{display:block}
.e.ev .in{color:#1a73e8}
.e.ev .out{color:#202124}
.e.ev.l-error .out{color:#a50e0e}
.e.ev .wait{color:#80868b}
.navsep{padding:3px 6px;color:#80868b;font-size:11px;border-bottom:1px solid #dadce0;background:#f8f9fa}
table.net{border-collapse:collapse;width:100%;font-size:12px}
table.net th{text-align:left;color:#5f6368;font-weight:normal;border-bottom:1px solid #dadce0;padding:4px 6px}
table.net td{border-bottom:1px solid #f1f3f4;padding:3px 6px;vertical-align:top}
table.net .num{text-align:right;white-space:nowrap}
table.net td.url{word-break:break-all}
table.net td.url button.link{font-size:12px;color:#202124}
table.net td.cp{white-space:nowrap;width:1%}
table.net td.cp button.link{font-size:11px}
.vh{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}
.detail form.copy{margin:10px 0 4px}
table.net tr.blocked td,table.net tr.failed td{color:#a50e0e}
table.net tr.pending td{color:#80868b}
table.net .d{font-size:11px;color:#a50e0e}
.detail{border:1px solid #dadce0;border-radius:8px;padding:8px 14px;margin:10px 0;font-size:12px}
.detail h2{font-size:14px;margin:4px 0 8px;display:flex;justify-content:space-between;gap:12px;word-break:break-all}
.detail h3{font-size:12px;margin:10px 0 4px;color:#5f6368}
table.kv{border-collapse:collapse;font-size:12px;width:100%}
table.kv td{padding:2px 6px;vertical-align:top;border-bottom:1px solid #f1f3f4;word-break:break-all}
table.kv td.k{color:#881280;white-space:nowrap;width:1%;font-family:monospace}
table.kv td.v{font-family:monospace}
.find{display:flex;gap:8px;margin:8px 0}
.find input[type=text]{flex:1;max-width:420px;font-family:monospace;font-size:13px;padding:3px 6px}
.path{display:flex;flex-wrap:wrap;gap:2px;align-items:center;font-family:monospace;font-size:12px;margin:8px 0}
.path button,.kids button{font:inherit;font-family:monospace;font-size:12px;border:1px solid transparent;background:none;color:#881280;padding:1px 4px;border-radius:4px;cursor:pointer}
.path button:hover,.kids button:hover{background:#f1f3f4}
.path button.cur{background:#d3e3fd;color:#041e49}
.path .sep{color:#80868b}
.path span.x{color:#80868b;padding:1px 4px}
.kids{display:flex;flex-wrap:wrap;gap:4px}
section.el h2{font-size:13px;margin:16px 0 6px;color:#202124}
.bm{display:inline-block;font-family:monospace;font-size:11px;text-align:center;margin:4px 0}
.bx{padding:2px 8px;border:1px dashed #9aa0a6}
.bx .lbl{display:block;text-align:left;color:#5f6368;font-size:10px}
.bx .mid{display:flex;align-items:center;gap:8px}
.bx .mid>.bx,.bx .mid>.ct{flex:1}
.bx.m{background:#f9cc9d}
.bx.b{background:#fddd9b;border-style:solid;border-color:#202124}
.bx.p{background:#c3d08b}
.ct{background:#8cb6c0;padding:6px 12px;border:1px solid #80868b}
.small{font-size:12px;color:#5f6368}
@media (prefers-color-scheme: dark){
:root body{background:#202124}
:root header.ih .u,:root .bar .note,:root .hint,:root .e .t,:root .e .lv,:root .small,:root .navsep,:root .detail h3{color:#9aa0a6}
:root form.tabs button{background:#292a2d;border-color:#5f6368;color:#e8eaed}
:root form.tabs button.on{background:#394457;border-color:#394457;color:#d3e3fd}
:root .log,:root .e,:root table.net td,:root table.kv td{border-color:#3c4043}
:root table.net th{color:#9aa0a6;border-color:#5f6368}
:root .e.l-warn{background:#3d3120;color:#fdd663}
:root .e.l-error,:root .e.ev.l-error .out{background:#3c1f1e;color:#f28b82}
:root .e.ev .in,:root .evalf .pr{color:#8ab4f8}
:root .e.ev .out,:root table.net td.url button.link{color:#e8eaed}
:root .navsep{background:#292a2d;border-color:#5f6368}
:root table.net tr.blocked td,:root table.net tr.failed td,:root table.net .d{color:#f28b82}
:root .detail{border-color:#5f6368}
:root table.kv td.k,:root .path button,:root .kids button{color:#c58af9}
:root .path button:hover,:root .kids button:hover{background:#3c4043}
:root .path button.cur{background:#394457;color:#d3e3fd}
:root section.el h2{color:#e8eaed}
:root .bx{color:#202124}
}
`

var inspectTemplate = htmltemplate.Must(htmltemplate.New("inspect").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{.Title}}</title><style>` + internalCSS + inspectCSS + `</style></head><body>
<header class="ih"><div class="tt"><h1>{{T "inspectpage.console" "Console"}}</h1>{{if .URL}}<span class="u">{{if .PageTitle}}{{.PageTitle}} · {{end}}{{.URL}}{{if .Loading}} {{T "inspectpage.loading" "(loading)"}}{{end}}</span>{{end}}</div>
{{if and .HasTab (not .Problem)}}<form class="tabs" action="about:inspect" method="post" aria-label="{{T "inspectpage.views" "Views"}}"><input type="hidden" name="op" value="view">
<button type="submit" name="view" value="console"{{if eq .View "console"}} class="on" aria-current="page"{{end}}>{{T "inspectpage.console" "Console"}}{{if .ErrN}} <span class="badge" aria-label="{{T "inspectpage.errors_aria" "errors"}}">{{.ErrN}}</span>{{end}}</button>
<button type="submit" name="view" value="network"{{if eq .View "network"}} class="on" aria-current="page"{{end}}>{{T "inspectpage.network" "Network"}}</button>
<button type="submit" name="view" value="element"{{if eq .View "element"}} class="on" aria-current="page"{{end}}>{{T "inspectpage.element" "Element"}}</button></form>{{end}}
</header>
<main class="im">
{{if .Problem}}<p class="note">{{.Problem}}</p>{{else}}
{{if .Busy}}<p class="warn">{{T "inspectpage.busy" "The page is not answering (busy or hung). The logs below are still recorded."}}</p>{{end}}
{{if eq .View "console"}}<section id="console">
<form class="evalf" action="about:inspect" method="post"><input type="hidden" name="op" value="eval"><span class="pr" aria-hidden="true">›</span><input type="text" id="src" name="src" maxlength="65536" autocomplete="off" spellcheck="false" aria-label="{{T "inspectpage.js_input" "JavaScript to run in the page"}}" placeholder="{{if .JS}}{{T "inspectpage.js_input" "JavaScript to run in the page"}}{{else}}{{T "inspectpage.js_off" "JavaScript is off for this site"}}{{end}}"{{if not .JS}} disabled{{end}}><button type="submit"{{if or (not .JS) .EvalsBusy}} disabled{{end}}>{{T "inspectpage.run" "Run"}}</button></form>
<p class="hint">{{if .JS}}{{T "inspectpage.js_warning" "Code typed here runs in {origin} with the page's access to your data on that site. Do not paste code you do not understand." "origin" .Origin}}{{else}}{{T "inspectpage.js_off_hint" "JavaScript is off for this site. Turn it on with the JavaScript button in the toolbar to run code here."}}{{end}}</p>
<div class="bar"><form action="about:inspect" method="post" data-apply="change"><input type="hidden" name="op" value="filter">
<select name="level" aria-label="{{T "inspectpage.levels" "Message levels"}}"><option value=""{{if eq .Level ""}} selected{{end}}>{{T "inspectpage.all_levels" "All levels"}}</option><option value="errors"{{if eq .Level "errors"}} selected{{end}}>{{T "inspectpage.uncaught" "Uncaught errors"}}</option><option value="error"{{if eq .Level "error"}} selected{{end}}>{{T "inspectpage.lv_errors" "Errors"}}</option><option value="warn"{{if eq .Level "warn"}} selected{{end}}>{{T "inspectpage.lv_warnings" "Warnings"}}</option><option value="info"{{if eq .Level "info"}} selected{{end}}>{{T "inspectpage.lv_info" "Info"}}</option><option value="debug"{{if eq .Level "debug"}} selected{{end}}>{{T "inspectpage.lv_debug" "Debug"}}</option></select>
<input type="text" name="q" value="{{.Q}}" maxlength="256" placeholder="{{T "inspectpage.filter_msgs" "Filter messages"}}" aria-label="{{T "inspectpage.filter_msgs" "Filter messages"}}"></form>
<form class="inl" action="about:inspect" method="post"><input type="hidden" name="op" value="clear"><button type="submit" class="link" name="what" value="console">{{T "inspectpage.clear_console" "Clear console"}}</button></form>
<form class="inl" action="about:inspect" method="post"><input type="hidden" name="op" value="reload"><button type="submit" class="link">{{T "inspectpage.reload" "Reload page"}}</button></form>
<span class="note">{{T "inspectpage.console_note" "Newest first. Messages are recorded from the moment the console was first opened for this tab."}}{{if .RowsNote}} {{.RowsNote}}{{end}}</span></div>
<div class="log" role="log">{{range .Rows}}{{if .Sep}}<div class="navsep" id="{{.ID}}">{{T "inspectpage.navigated" "Page navigated"}}</div>{{else if .Eval}}<div class="e {{.Class}}" id="{{.ID}}"><pre class="in">› {{.Src}}</pre>{{if .Pending}}<pre class="wait">… {{T "inspectpage.running" "running"}}</pre>{{else}}<pre class="out">‹ {{.Result}}</pre>{{end}}</div>{{else}}<div class="e {{.Class}}" id="{{.ID}}"><span class="t">{{.Time}}</span><span class="lv">{{.Level}}</span><pre>{{.Text}}</pre></div>{{end}}
{{else}}<p class="note">{{T "inspectpage.no_messages" "No messages."}}</p>{{end}}</div>
</section>{{end}}
{{if eq .View "network"}}<section id="network">
<div class="bar"><form action="about:inspect" method="post" data-apply="change"><input type="hidden" name="op" value="filter">
<select name="type" aria-label="{{T "inspectpage.req_type" "Request type"}}"><option value=""{{if eq .Type ""}} selected{{end}}>{{T "inspectpage.all_types" "All types"}}</option><option value="document"{{if eq .Type "document"}} selected{{end}}>{{T "inspectpage.t_documents" "Documents"}}</option><option value="iframe"{{if eq .Type "iframe"}} selected{{end}}>{{T "inspectpage.t_frames" "Frames"}}</option><option value="script"{{if eq .Type "script"}} selected{{end}}>{{T "inspectpage.t_scripts" "Scripts"}}</option><option value="style"{{if eq .Type "style"}} selected{{end}}>{{T "inspectpage.t_styles" "Style sheets"}}</option><option value="image"{{if eq .Type "image"}} selected{{end}}>{{T "inspectpage.t_images" "Images"}}</option><option value="font"{{if eq .Type "font"}} selected{{end}}>{{T "inspectpage.t_fonts" "Fonts"}}</option><option value="fetch"{{if eq .Type "fetch"}} selected{{end}}>{{T "inspectpage.t_fetch" "Fetch and XHR"}}</option><option value="other"{{if eq .Type "other"}} selected{{end}}>{{T "inspectpage.t_other" "Other"}}</option></select>
<input type="text" name="nq" value="{{.NQ}}" maxlength="256" placeholder="{{T "inspectpage.filter_urls" "Filter URLs"}}" aria-label="{{T "inspectpage.filter_urls" "Filter URLs"}}">
<label><input type="hidden" name="failed" value=""><input type="checkbox" name="failed" value="1"{{if .Failed}} checked{{end}}> {{T "inspectpage.failed_only" "Failed and blocked only"}}</label></form>
<form class="inl" action="about:inspect" method="post"><input type="hidden" name="op" value="clear"><button type="submit" class="link" name="what" value="network">{{T "inspectpage.clear" "Clear"}}</button></form>
<form class="inl" action="about:inspect" method="post"><input type="hidden" name="op" value="reload"><button type="submit" class="link">{{T "inspectpage.reload" "Reload page"}}</button></form>
<span class="note">{{.ReqsNote}}</span></div>
{{with .Detail}}<section class="detail" id="reqdetail" aria-label="{{T "inspectpage.req_details" "Request details"}}"><h2><span>{{.URL}}</span><form class="inl" action="about:inspect" method="post"><input type="hidden" name="op" value="closereq"><button type="submit" class="link">{{T "common.close" "Close"}}</button></form></h2>
<table class="kv">{{range .General}}<tr><td class="k">{{.K}}</td><td class="v">{{.V}}</td></tr>{{end}}
{{if .Error}}<tr><td class="k">{{T "inspectpage.k_error" "Error"}}</td><td class="v">{{.Error}}</td></tr>{{end}}
{{if .Rule}}<tr><td class="k">{{T "inspectpage.k_rule" "Blocking rule"}}</td><td class="v">{{.Rule}}{{if .RuleList}} ({{.RuleList}}){{end}}</td></tr>{{end}}</table>
{{if .Redirects}}<h3>{{T "inspectpage.redirects" "Redirects"}}</h3><table class="kv">{{range .Redirects}}<tr><td class="v">{{.}}</td></tr>{{end}}</table>{{end}}
{{if .RespHdrs}}<h3>{{T "inspectpage.resp_headers" "Response headers"}}</h3><table class="kv">{{range .RespHdrs}}<tr><td class="k">{{.K}}</td><td class="v">{{.V}}</td></tr>{{end}}</table>{{end}}
{{if .ReqHeaders}}<h3>{{T "inspectpage.req_headers" "Request headers"}}</h3><table class="kv">{{range .ReqHeaders}}<tr><td class="k">{{.K}}</td><td class="v">{{.V}}</td></tr>{{end}}</table>{{end}}
{{if .Copy}}<form class="copy" action="about:inspect" method="post"><input type="hidden" name="op" value="copy"><button type="submit" name="copy" value="curl:{{.N}}">{{T "inspectpage.copy_curl" "Copy as cURL"}}</button> <button type="submit" name="copy" value="curlcmd:{{.N}}">{{T "inspectpage.copy_curl_cmd" "Copy as cURL (Windows cmd)"}}</button> <button type="submit" name="copy" value="fetch:{{.N}}">{{T "inspectpage.copy_fetch" "Copy as fetch"}}</button>
<p class="small">{{T "inspectpage.copy_warn" "The copy includes your cookies and credentials for the site: share it with care."}}</p></form>{{end}}
</section>{{end}}
<form action="about:inspect" method="post"><input type="hidden" name="op" value="req">
<table class="net"><thead><tr><th>{{T "inspectpage.k_status" "Status"}}</th><th>{{T "inspectpage.k_method" "Method"}}</th><th>{{T "inspectpage.k_type" "Type"}}</th><th class="num">{{T "inspectpage.k_size" "Size"}}</th><th class="num">{{T "inspectpage.k_time" "Time"}}</th><th>URL</th><th><span class="vh">{{T "common.copy" "Copy"}}</span></th></tr></thead><tbody>
{{range .Reqs}}<tr id="{{.ID}}"{{if .Class}} class="{{.Class}}"{{end}}><td>{{.Status}}</td><td>{{.Method}}</td><td>{{.Type}}</td><td class="num">{{.Size}}</td><td class="num">{{.Time}}</td><td class="url"><button type="submit" class="link" name="req" value="{{.N}}">{{.URL}}</button>{{if .Note}}<div class="d">{{.Note}}</div>{{end}}</td><td class="cp">{{if .Copy}}<button type="submit" class="link" name="copy" value="curl:{{.N}}" title="{{T "inspectpage.copy_curl_title" "Copy as cURL (includes your cookies and credentials)"}}" aria-label="{{T "inspectpage.copy_curl" "Copy as cURL"}}">cURL</button>{{end}}</td></tr>
{{else}}<tr><td colspan="7" class="note">{{T "inspectpage.no_requests" "No requests. Requests are recorded from the moment the console was first opened for this tab: reload the page to see them all."}}</td></tr>{{end}}
</tbody></table></form>
</section>{{end}}
{{if eq .View "element"}}<section id="element" class="el">
<form class="find" action="about:inspect" method="post"><input type="hidden" name="op" value="find"><input type="text" name="sel" maxlength="1024" autocomplete="off" spellcheck="false" placeholder="{{T "inspectpage.sel_ph" "CSS selector, e.g. main h1"}}" aria-label="{{T "inspectpage.sel_aria" "Find an element by CSS selector"}}"><button type="submit">{{T "inspectpage.find" "Find"}}</button></form>
{{if not .El}}<p class="note">{{T "inspectpage.el_hint" "Right-click an element in the page and choose Inspect, or find one by CSS selector."}}</p>{{end}}
{{if .ElWait}}<p class="note">{{T "inspectpage.el_reading" "Reading the element…"}}</p>{{end}}
{{if .ElErr}}<p class="warn">{{.ElErr}}</p>{{end}}
{{with .Elem}}<form action="about:inspect" method="post"><input type="hidden" name="op" value="sel">
<nav class="path" aria-label="{{T "inspectpage.el_path" "Element path"}}">{{range $i, $p := .Path}}{{if $i}}<span class="sep">›</span>{{end}}{{if $p.Ref}}<button type="submit" name="el" value="{{$p.Ref}}"{{if $p.Cur}} class="cur" aria-current="true"{{end}}>{{$p.Label}}</button>{{else}}<span class="x">{{$p.Label}}</span>{{end}}{{end}}</nav>
<h2>{{T "inspectpage.children" "Children"}}</h2>{{if .Children}}<div class="kids">{{range .Children}}<button type="submit" name="el" value="{{.Ref}}">{{.Label}}</button>{{end}}{{if .MoreChildren}}<span class="small">{{T "inspectpage.and_more" "and {n} more" "n" .MoreChildren}}</span>{{end}}</div>{{else}}<p class="small">{{T "inspectpage.no_children" "No child elements."}}</p>{{end}}
</form>
<h2>{{T "inspectpage.attributes" "Attributes"}}</h2>{{if .Attrs}}<table class="kv">{{range .Attrs}}<tr><td class="k">{{.Name}}</td><td class="v">{{.Value}}</td></tr>{{end}}</table>{{if .MoreAttrs}}<p class="small">{{T "inspectpage.and_more" "and {n} more" "n" .MoreAttrs}}</p>{{end}}{{else}}<p class="small">{{T "inspectpage.no_attributes" "No attributes."}}</p>{{end}}
{{end}}
{{if .Elem}}<h2>{{T "inspectpage.box_model" "Box model"}}</h2>{{with .BoxView}}<div class="bm" aria-label="{{T "inspectpage.box_model_aria" "Box model in CSS pixels"}}"><div class="bx m"><span class="lbl">margin</span>{{.M.T}}<div class="mid"><span>{{.M.L}}</span><div class="bx b"><span class="lbl">border</span>{{.Bo.T}}<div class="mid"><span>{{.Bo.L}}</span><div class="bx p"><span class="lbl">padding</span>{{.P.T}}<div class="mid"><span>{{.P.L}}</span><div class="ct">{{.W}} × {{.H}}</div><span>{{.P.R}}</span></div>{{.P.B}}</div><span>{{.Bo.R}}</span></div>{{.Bo.B}}</div><span>{{.M.R}}</span></div>{{.M.B}}</div></div>{{else}}<p class="small">{{T "inspectpage.no_box" "The element is not rendered (no box)."}}</p>{{end}}
<h2>{{T "inspectpage.computed" "Computed style"}}</h2>
<div class="bar"><form action="about:inspect" method="post" data-apply="change"><input type="hidden" name="op" value="filter"><input type="text" name="sq" value="{{.SQ}}" maxlength="256" placeholder="{{T "inspectpage.filter_props" "Filter properties"}}" aria-label="{{T "inspectpage.filter_props" "Filter properties"}}">
<label><input type="hidden" name="all" value=""><input type="checkbox" name="all" value="1"{{if .All}} checked{{end}}> {{T "inspectpage.all_props" "All properties"}}</label></form>{{if .Hidden}}<span class="note">{{T "inspectpage.filtered_out" "{n} filtered out" "n" .Hidden}}</span>{{end}}</div>
<table class="kv">{{range .Style}}<tr><td class="k">{{.Name}}</td><td class="v">{{.Value}}</td></tr>{{end}}</table>{{end}}
</section>{{end}}
{{end}}
</main>
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>`))
