package engine

import (
	"encoding/binary"
	"hash/fnv"
	"net/url"
	"strings"
	"time"

	"browser/dom"
	"browser/download"
	htmlp "browser/html"
	"browser/netload"
)

// The internal-page action channel.
//
// about:history, about:bookmarks, about:settings and about:downloads
// (channelPages) never act through URLs. Their action forms are handled
// inside the engine, in the document itself, like a WebUI message to the
// browser:
//
//   - A form submission in the top-level document of one of these pages
//     whose action is the same page and which is POST or carries an "op"
//     or "do" entry (submitForm → ipageSubmit) is not a navigation. The
//     engine runs the page's action with the submitted entries and the
//     view parameters of the document's URL, builds the page again from
//     its template and updates the live DOM to it in place (ipageMorph:
//     elements are kept and patched, keyed by id, so scroll position,
//     focus and the user's other control states survive). Nothing is
//     fetched, no history entry is made, the URL does not change (pages
//     may replace it with another view URL), and no token exists.
//   - A trusted "change" event on a control of a form marked
//     data-apply="change" submits that form the same way (settings apply
//     per control, as in Chromium; there are no Save buttons).
//   - Results appear in a toast (fixed, bottom left: nothing shifts) and
//     confirmations in modal dialogs; Escape presses the dialog's
//     data-cancel button.
//
// Security: these documents run no script, have an opaque origin and
// cannot be framed or opened by web content (policy.go), so the only
// events in them are the engine's trusted input events. The channel exists
// only for ds.ipage documents (top-level, not failed, not view-source)
// and is entered only from the engine's own form submission and event
// dispatch; nothing reaches it from a URL, a navigation, another
// document or another origin. A submission needs transient user
// activation (a real press or key, activation.go). Every action and
// applied change ignores input made less than interstitialInputDelay
// after the page was shown or after a live refresh moved its rows
// (channelInputOK: a page's history.back() on mousedown, rows pushed
// under the pointer by another tab's download). A button marked
// data-guard (destructive confirmations) additionally ignores activations
// made less than interstitialInputDelay after the in-place update that
// inserted the button (no double-click clickjacking), and consumes the
// activation.
//
// about:passwords and about:addresses still use POST navigations with
// single-use tokens (internalpages_passwords.go); they adopt the channel
// by adding an entry to channelPages that calls their builder with the
// submitted form and an always-true token check when ic.Action is set,
// and by dropping the token inputs. See engine/SECURITY.md.

// ipCtx is passed to the page builders of channelPages.
type ipCtx struct {
	// Action is set for a verified channel action: the builder may change
	// the profile according to the submitted values. A page load (the
	// address bar, a link, reload, history) never has it.
	Action bool
	// Auto marks an action submitted by a control change
	// (data-apply="change"); success messages are not shown for it.
	Auto bool
	// Tick marks a periodic live refresh (about:downloads) without action.
	Tick bool
	// View holds the query of the document's URL (the view parameters).
	View url.Values
	// Frag is the fragment of the URL being shown.
	Frag string
	// NewURL, set by the builder, replaces the document's URL (and its
	// history entry) after the update: the view changed (another
	// bookmark folder) or a dialog that had a URL closed.
	NewURL string
	// GoTo, set by the builder of an action, navigates the tab to another
	// internal page after the update (about:welcome's "Start browsing"
	// goes to about:newtab); only about: URLs are followed.
	GoTo string
}

// channelPages are the internal pages whose actions go through the
// channel. Each builds its page for q (the view parameters merged with
// the submitted form values for an action).
var channelPages = map[string]func(p *Page, q url.Values, ic *ipCtx) string{
	"history":   (*Page).historyPage,
	"bookmarks": (*Page).bookmarksPage,
	"settings":  (*Page).settingsPage,
	"downloads": (*Page).downloadsPage, // downloadspage.go
}

// viewKeys are the URL query parameters of each page's view.
var viewKeys = map[string]map[string]bool{
	"history":   {"q": true, "host": true, "before": true},
	"bookmarks": {"q": true, "folder": true, "start": true},
	"settings":  {"site": true, "search": true},
	"downloads": {"q": true},
}

// internalDoc is the channel state of an internal page document.
type internalDoc struct {
	name     string
	guardAt  time.Time // last in-place update that inserted a data-guard control
	shiftAt  time.Time // last live refresh that inserted, moved or removed elements
	toastSeq int
	ticking  bool   // live refresh armed (about:downloads, about:settings)
	filterAt bool   // a live filter update is queued (settings_filter.go)
	liveSig  uint64 // settingsLiveSignature at the last refresh
	dlSig    uint64 // downloadsSignature at the last refresh
	// about:inspect state (inspectpage.go)
	insp *inspectDoc
}

// newInternalDoc returns the channel state for a top-level document at u,
// nil if u is not a channel page.
func newInternalDoc(u *url.URL) *internalDoc {
	name := aboutName(u)
	if channelPages[name] == nil {
		return nil
	}
	return &internalDoc{name: name}
}

// channelOK reports whether ds may use the channel now.
func (ds *docState) channelOK() bool {
	return ds.ipage != nil && ds.parent == nil && !ds.viewSource && !ds.unloaded && ds.current() &&
		strings.EqualFold(ds.url.Scheme, "about") && aboutName(ds.url) == ds.ipage.name
}

// maxChannelEntries bounds the form entries of one action.
const maxChannelEntries = 4096

// ipageSubmit handles a form submission in an internal page document. It
// reports false when the submission is an ordinary navigation (a search
// or view form, or another target); true when the channel took it, done
// or refused.
func (ds *docState) ipageSubmit(form, submitter *dom.Node) bool {
	if !ds.channelOK() {
		return false
	}
	attr := func(formAttr, attr string) string {
		if submitter != nil {
			if v, ok := submitter.GetAttribute(formAttr); ok {
				return v
			}
		}
		return form.GetAttr(attr)
	}
	if t := strings.TrimSpace(attr("formtarget", "target")); t != "" && !strings.EqualFold(t, "_self") {
		return false
	}
	target := ds.url
	if a := strings.TrimSpace(attr("formaction", "action")); a != "" {
		u, err := netload.Resolve(ds.baseURL(), a)
		if err != nil {
			return false
		}
		target = u
	}
	if !strings.EqualFold(target.Scheme, "about") || aboutName(target) != ds.ipage.name {
		return false
	}
	post := strings.EqualFold(strings.TrimSpace(attr("formmethod", "method")), "post")
	vals, isAction := channelValues(formData(form, submitter))
	if !post && !isAction {
		return false // a view form (search): navigates
	}
	if !ds.hasTransientActivation() {
		ds.p.console("warn", "about:"+ds.ipage.name+": action ignored without a user gesture")
		return true
	}
	if !ds.channelInputOK(ds.lastActivation) {
		// too soon after the page was shown (a page's history.back() on
		// mousedown aims the second click of a double click here) or
		// after a live refresh moved the rows: ignored (fable-sec3
		// IC-1, IC-2)
		ds.p.console("warn", "about:"+ds.ipage.name+": action ignored: input came too soon after the page appeared or changed")
		return true
	}
	if submitter != nil && submitter.HasAttribute("data-guard") {
		if !ds.guardOK() {
			return true // too soon after the button appeared: ignored, as Chromium's input protection
		}
		ds.consumeActivation()
	}
	ds.post("internal-page", func() {
		if ds.channelOK() {
			ds.ipageRun(vals, false, form)
		}
	})
	return true
}

// channelValues converts form entries to values (bounded) and reports
// whether they carry an action marker ("op" or "do").
func channelValues(entries []formEntry) (url.Values, bool) {
	vals := url.Values{}
	isAction := false
	for i, e := range entries {
		if i >= maxChannelEntries {
			break
		}
		vals.Add(e.name, e.value)
		if e.name == "op" || e.name == "do" {
			isAction = true
		}
	}
	return vals, isAction
}

// channelInputOK is the input protection of every channel action, like
// Chromium's InputEventActivationProtector on its prompts and bubbles:
// the input (at) must come at least interstitialInputDelay after the
// page was first shown and after the last live refresh that moved its
// rows. Without it a web page that shares the tab's history calls
// history.back() on mousedown and the second click of a double click
// lands on whatever control is at that point of the internal page, and
// a download started by another tab pushes the rows of about:downloads
// under the user's pointer.
func (ds *docState) channelInputOK(at time.Time) bool {
	since := ds.shownAt
	if ds.ipage.shiftAt.After(since) {
		since = ds.ipage.shiftAt
	}
	return !since.IsZero() && at.Sub(since) >= interstitialInputDelay
}

// guardOK reports whether the current activation came at least
// interstitialInputDelay after the page was shown and after the last
// update that inserted a guarded control.
func (ds *docState) guardOK() bool {
	since := ds.shownAt
	if ds.ipage.guardAt.After(since) {
		since = ds.ipage.guardAt
	}
	return !since.IsZero() && ds.hasTransientActivation() && ds.lastActivation.Sub(since) >= interstitialInputDelay
}

// ipageInit sets up the channel of a new internal page document: a
// capturing change listener on the document (an engine Go listener:
// nullWindow calls only those) and the live refresh of about:downloads.
func (ds *docState) ipageInit() {
	ds.doc.Node.AddEventListener("change", &dom.Listener{Type: "change", Capture: true, Callback: func(ev *dom.Event) {
		if ev.IsTrusted {
			ds.ipageChange(ev)
		}
	}})
	ds.doc.Node.AddEventListener("input", &dom.Listener{Type: "input", Capture: true, Callback: func(ev *dom.Event) {
		if ev.IsTrusted {
			ds.ipageFilterInput(ev) // settings_filter.go
		}
	}})
	ds.ipageStartTicker()
	// about:inspect: snapshots and live refresh (inspectpage.go)
	ds.inspectInit()
	ds.ipageStartSettingsTicker() // settings_filter.go
}

// ipageChange applies a trusted change of a control in a
// data-apply="change" form. Change events are dispatched by the engine's
// input handling (checkbox and radio activation, select popups, text
// fields losing focus); there is no script in these documents.
func (ds *docState) ipageChange(ev *dom.Event) {
	t, ok := ev.Target.(*dom.Node)
	if !ok || t == nil || !ds.channelOK() {
		return
	}
	form := t.FormOwner()
	if form == nil || form.GetAttr("data-apply") != "change" {
		return
	}
	at := time.Now()
	if ds.hasTransientActivation() {
		at = ds.lastActivation
	}
	if !ds.channelInputOK(at) {
		// too soon (channelInputOK): not applied; the control is put back
		// to the profile's value
		ds.p.console("warn", "about:"+ds.ipage.name+": change ignored: input came too soon after the page appeared or changed")
		ds.post("internal-page", func() {
			if ds.channelOK() && form.IsConnected() && form.OwnerDocument == ds.doc {
				ds.ipageRender(&ipCtx{Auto: true}, nil, form)
			}
		})
		return
	}
	// dispatched in the middle of input handling (a click's activation
	// behaviour): update the DOM afterwards
	ds.post("internal-page", func() {
		if !ds.channelOK() || !form.IsConnected() || form.OwnerDocument != ds.doc {
			return
		}
		vals, _ := channelValues(formData(form, nil))
		ds.ipageRun(vals, true, form)
	})
}

// ipageEvent runs after every trusted event dispatched by the engine in
// an internal page document: Escape cancels an open dialog.
func (ds *docState) ipageEvent(target *dom.Node, ev *dom.Event, key string) {
	if target == nil || !ds.channelOK() {
		return
	}
	switch ev.Type {
	case "keydown":
		if key != "Escape" || ev.DefaultPrevented() {
			return
		}
		var cancel *dom.Node
		ds.doc.Node.Walk(func(n *dom.Node) bool {
			if cancel == nil && n.Type == dom.ElementNode && n.HasAttribute("data-cancel") && isSubmitButton(n) {
				cancel = n
			}
			return cancel == nil
		})
		if cancel == nil {
			return
		}
		form := cancel.FormOwner()
		if form == nil {
			return
		}
		vals, _ := channelValues(formData(form, cancel))
		ds.post("internal-page", func() {
			if ds.channelOK() && form.IsConnected() {
				ds.ipageRun(vals, false, form)
			}
		})
	}
}

// ipageFragment runs after a same-document fragment navigation of an
// internal page (about:settings#clear-data opens its dialog).
func (ds *docState) ipageFragment() {
	if !ds.channelOK() || ds.ipage.name != "settings" {
		return
	}
	if ds.url.Fragment == "clear-data" {
		ds.ipageRender(&ipCtx{Frag: ds.url.Fragment}, nil)
	}
}

// ipageRun runs a verified action with vals and updates the document.
// scope is the submitted form: its controls are reset to the new markup
// even where their attributes did not change.
func (ds *docState) ipageRun(vals url.Values, auto bool, scope *dom.Node) {
	ds.ipageRender(&ipCtx{Action: true, Auto: auto}, vals, scope)
}

// ipageRender builds the page again (with vals for an action) and morphs
// the document to it.
func (ds *docState) ipageRender(ic *ipCtx, vals url.Values, scope ...*dom.Node) {
	build := channelPages[ds.ipage.name]
	if build == nil {
		return
	}
	view := url.Values{}
	for k, v := range aboutQuery(ds.url) {
		if viewKeys[ds.ipage.name][k] {
			view[k] = v // only view parameters: whatever else the URL holds never joins an action
		}
	}
	ic.View = cloneValues(view)
	if ic.Frag == "" {
		ic.Frag = ds.url.Fragment
	}
	q := view
	for k, v := range vals {
		q[k] = v
	}
	var src string
	ds.p.safely("internal page action", func() { src = build(ds.p, q, ic) })
	if src == "" || !ds.channelOK() {
		return
	}
	var sc *dom.Node
	if len(scope) > 0 {
		sc = scope[0]
	}
	var toast *dom.Node
	if ic.Tick {
		// a live refresh keeps the toast of an earlier action
		if toast = ds.doc.GetElementByID("toast"); toast != nil && toast.Parent != nil {
			toast.Parent.RemoveChild(toast)
		}
	}
	ds.ipageMorph(src, sc, ic.Auto, !ic.Tick)
	if toast != nil && ds.doc.GetElementByID("toast") == nil {
		if b := ds.doc.Body(); b != nil {
			b.AppendChild(toast)
		}
	}
	if ic.NewURL != "" {
		ds.ipageReplaceURL(ic.NewURL)
	}
	if ic.GoTo != "" && ic.Action {
		if u, err := url.Parse(ic.GoTo); err == nil && strings.EqualFold(u.Scheme, "about") {
			p, raw := ds.p, u.String()
			p.post("navigation", func() { p.navigate(navRequest{url: raw, userTyped: true}) })
		}
	}
}

// ipageReplaceURL replaces the document's URL and its history entry with
// raw, another view of the same internal page.
func (ds *docState) ipageReplaceURL(raw string) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "about") || aboutName(u) != ds.ipage.name || raw == ds.urlString() {
		return
	}
	p := ds.p
	if p.histIdx >= 0 && p.histIdx < len(p.hist) && p.hist[p.histIdx].docGen == ds.gen {
		e := *p.hist[p.histIdx]
		e.url, e.emptyFrag = u, false
		p.setHist(p.histIdx, &e)
	}
	ds.setURLFrag(u, false)
	p.notifyHistory()
	p.notifyURL(false)
}

// ---- in-place update ----

// maxMorphOps bounds the work of one update; past it the document
// element is replaced wholesale.
const maxMorphOps = 1 << 20

type morpher struct {
	ds        *docState
	scope     *dom.Node
	auto      bool
	ops       int
	autofocus *dom.Node
	guarded   bool
	shifted   bool // elements were inserted, moved or removed
}

// ipageMorph updates the document to the markup src in place. Controls of
// scope (the submitted form) are reset to the new markup; check boxes
// and radio buttons only for an auto-applied form (row selections
// survive a row action). toast arms the removal of a toast it shows.
func (ds *docState) ipageMorph(src string, scope *dom.Node, auto, toast bool) {
	tmp := htmlp.ParseString(src, htmlp.ParseOptions{URL: ds.url.String()})
	nr, or := tmp.DocumentElement(), ds.doc.DocumentElement()
	if nr == nil || or == nil {
		return
	}
	m := &morpher{ds: ds, scope: scope, auto: auto}
	prevFocus := ds.doc.Focused()
	fb := captureFocusFallback(prevFocus)
	if or.LocalName != nr.LocalName {
		m.replace(or, nr)
	} else {
		m.node(or, nr)
		if m.ops > maxMorphOps {
			if cur := ds.doc.DocumentElement(); cur != nil {
				m.replace(cur, nr)
			}
		}
	}
	if m.guarded {
		ds.ipage.guardAt = time.Now()
	}
	if m.shifted && !toast {
		// a live refresh (no toast: not the user's own action) moved
		// content: hold input for a moment (channelInputOK)
		ds.ipage.shiftAt = time.Now()
	}
	// focus and editing state: if the focused control was removed (dom's
	// RemoveChild clears Document.Focused when an ancestor leaves), move
	// focus to the matching control of the next (or previous) surviving
	// sibling row as Chromium does.
	if f := ds.doc.Focused(); f != nil && !f.IsConnected() {
		ds.doc.SetFocus(nil, false)
	}
	if prevFocus != nil && !prevFocus.IsConnected() && ds.doc.Focused() == nil && m.autofocus == nil && fb != nil {
		if target := fb.resolve(); target != nil {
			ds.focus(target, fb.visible)
		}
	}
	if n := ds.in.editNode; n != nil {
		if !n.IsConnected() || ds.doc.Focused() != n {
			ds.in.editNode = nil
		} else {
			ds.syncEdit(n)
			ds.in.focusValue = n.Value()
		}
	}
	if m.autofocus != nil && m.autofocus.IsConnected() {
		ds.focus(m.autofocus, true)
	}
	if toast {
		ds.ipageToast()
	}
	ds.p.dirty = true
}

type focusLevel struct {
	next []*dom.Node
	prev []*dom.Node
}

type focusFallback struct {
	tag, name, val string
	visible        bool
	levels         []focusLevel
}

// captureFocusFallback records the sibling elements around f's ancestors
// before an in-place morph so focus can move to the next (or previous)
// surviving row if f is removed.
func captureFocusFallback(f *dom.Node) *focusFallback {
	if f == nil || !f.IsConnected() {
		return nil
	}
	fb := &focusFallback{
		tag:     f.LocalName,
		name:    f.GetAttr("name"),
		val:     f.GetAttr("value"),
		visible: f.HasState(dom.StateFocusVisible),
	}
	for anc, depth := f, 0; anc != nil && depth < 16; anc, depth = anc.Parent, depth+1 {
		if anc.Parent == nil || anc.Parent.Type != dom.ElementNode || anc.LocalName == "body" {
			break
		}
		var lvl focusLevel
		for c := anc.NextSibling; c != nil && len(lvl.next) < 8; c = c.NextSibling {
			if c.Type == dom.ElementNode {
				lvl.next = append(lvl.next, c)
			}
		}
		for c := anc.PrevSibling; c != nil && len(lvl.prev) < 8; c = c.PrevSibling {
			if c.Type == dom.ElementNode {
				lvl.prev = append(lvl.prev, c)
			}
		}
		if len(lvl.next) > 0 || len(lvl.prev) > 0 {
			fb.levels = append(fb.levels, lvl)
		}
	}
	return fb
}

// resolve finds the best focusable control in the nearest surviving
// next (else previous) sibling row recorded before morphing.
func (fb *focusFallback) resolve() *dom.Node {
	for _, lvl := range fb.levels {
		for _, sibs := range [][]*dom.Node{lvl.next, lvl.prev} {
			for _, sib := range sibs {
				if !sib.IsConnected() {
					continue
				}
				if t := fb.pickControl(sib); t != nil {
					return t
				}
			}
		}
	}
	return nil
}

func (fb *focusFallback) pickControl(root *dom.Node) *dom.Node {
	var exact, sameKind, first *dom.Node
	steps := 0
	root.Walk(func(n *dom.Node) bool {
		steps++
		if exact != nil || steps > 512 {
			return false
		}
		if n.Type != dom.ElementNode || n.IsDisabled() || !n.IsFocusable() {
			return true
		}
		if first == nil {
			first = n
		}
		if n.LocalName == fb.tag {
			if fb.name != "" || fb.val != "" {
				if n.GetAttr("name") == fb.name && n.GetAttr("value") == fb.val {
					exact = n
					return false
				}
			}
			if sameKind == nil && (fb.name == "" || n.GetAttr("name") == fb.name) {
				sameKind = n
			}
		}
		return true
	})
	if exact != nil {
		return exact
	}
	if sameKind != nil {
		return sameKind
	}
	return first
}

// replace swaps old for the (foreign) node nw.
func (m *morpher) replace(old, nw *dom.Node) {
	a := m.adopt(nw)
	if a == nil || old.Parent == nil {
		return
	}
	old.Parent.InsertBefore(a, old)
	old.Parent.RemoveChild(old)
}

// adopt moves nw (from the parsed document) into the live document and
// notes autofocus and guarded controls in it.
func (m *morpher) adopt(nw *dom.Node) *dom.Node {
	a, err := m.ds.doc.AdoptNode(nw)
	if err != nil {
		return nil
	}
	a.Walk(func(n *dom.Node) bool {
		m.ops++
		if n.Type == dom.ElementNode {
			if m.autofocus == nil && n.HasAttribute("autofocus") {
				m.autofocus = n
			}
			if n.HasAttribute("data-guard") {
				m.guarded = true
			}
		}
		return m.ops <= maxMorphOps
	})
	return a
}

func elemID(n *dom.Node) string {
	if n.Type != dom.ElementNode {
		return ""
	}
	return n.GetAttr("id")
}

// compatible reports whether old can be patched into nw.
func compatible(old, nw *dom.Node) bool {
	if old.Type != nw.Type {
		return false
	}
	switch old.Type {
	case dom.ElementNode:
		if old.LocalName != nw.LocalName || old.Namespace != nw.Namespace || elemID(old) != elemID(nw) {
			return false
		}
		if old.LocalName == "input" && (old.GetAttr("type") != nw.GetAttr("type") || old.GetAttr("name") != nw.GetAttr("name")) {
			return false
		}
		return true
	case dom.TextNode, dom.CommentNode:
		return true
	}
	return false
}

// node patches old (live) to match nw (compatible).
func (m *morpher) node(old, nw *dom.Node) {
	m.ops++
	if m.ops > maxMorphOps {
		return
	}
	if old.Type != dom.ElementNode {
		if old.Data != nw.Data {
			old.SetData(nw.Data)
		}
		return
	}
	changed := m.attrs(old, nw)
	m.children(old, nw)
	if old.IsHTMLElement("input") || old.IsHTMLElement("select") || old.IsHTMLElement("textarea") {
		check := old.IsHTMLElement("input") && (old.InputType() == "checkbox" || old.InputType() == "radio")
		if (changed || m.scope != nil && (m.auto || !check) && m.scope.IsInclusiveAncestorOf(old)) && !old.HasAttribute("data-filter") {
			// (a live filter field keeps what is being typed)
			old.ResetFormControl()
		}
	}
}

// attrs makes old's attributes those of nw; it reports a change.
func (m *morpher) attrs(old, nw *dom.Node) bool {
	changed := false
	var drop []string
	for _, a := range old.Attrs {
		if _, ok := nw.GetAttribute(a.QualifiedName()); !ok {
			drop = append(drop, a.QualifiedName())
		}
	}
	for _, name := range drop {
		old.RemoveAttribute(name)
		changed = true
	}
	for _, a := range nw.Attrs {
		if v, ok := old.GetAttribute(a.QualifiedName()); !ok || v != a.Value {
			old.SetAttribute(a.QualifiedName(), a.Value)
			changed = true
			if a.Name == "data-guard" && !ok {
				m.guarded = true
			}
		}
	}
	return changed
}

// children morphs the child list of old to that of nw: compatible nodes
// in order are patched, nodes with an id are matched by id (rows that
// were removed or added), others are replaced.
func (m *morpher) children(old, nw *dom.Node) {
	newIDs := map[string]bool{}
	for c := nw.FirstChild; c != nil; c = c.NextSibling {
		if id := elemID(c); id != "" {
			newIDs[id] = true
		}
	}
	oldIDs := map[string]*dom.Node{}
	for c := old.FirstChild; c != nil; c = c.NextSibling {
		if id := elemID(c); id != "" {
			oldIDs[id] = c
		}
	}
	used := map[*dom.Node]bool{}
	oc := old.FirstChild
	for nc := nw.FirstChild; nc != nil && m.ops <= maxMorphOps; {
		next := nc.NextSibling
		// old rows whose id is gone
		for oc != nil {
			id := elemID(oc)
			if id == "" || newIDs[id] {
				break
			}
			x := oc.NextSibling
			old.RemoveChild(oc)
			m.shifted = true
			delete(oldIDs, id)
			oc = x
		}
		nid := elemID(nc)
		switch {
		case oc != nil && compatible(oc, nc):
			used[oc] = true
			m.node(oc, nc)
			oc = oc.NextSibling
		case nid != "" && oldIDs[nid] != nil && oldIDs[nid] != oc && !used[oldIDs[nid]] && compatible(oldIDs[nid], nc):
			// the row is further down: move it here
			on := oldIDs[nid]
			used[on] = true
			m.shifted = true
			old.InsertBefore(on, oc)
			m.node(on, nc)
		case oc != nil && elemID(oc) != "" && newIDs[elemID(oc)]:
			// oc comes later: insert the new node before it
			if a := m.adopt(nc); a != nil {
				m.shifted = true
				old.InsertBefore(a, oc)
			}
		case oc != nil:
			x := oc.NextSibling
			if id := elemID(oc); id != "" {
				delete(oldIDs, id)
			}
			if oc.Type == dom.ElementNode || nc.Type == dom.ElementNode {
				m.shifted = true
			}
			m.replace(oc, nc)
			oc = x
		default:
			if a := m.adopt(nc); a != nil {
				if a.Type == dom.ElementNode {
					m.shifted = true
				}
				old.AppendChild(a)
			}
		}
		nc = next
	}
	for oc != nil {
		x := oc.NextSibling
		if oc.Type == dom.ElementNode {
			m.shifted = true
		}
		old.RemoveChild(oc)
		oc = x
	}
}

// ---- toast and live refresh ----

// toastDuration is how long a result toast stays (Chromium's cr-toast
// in settings and history: a few seconds).
const toastDuration = 6 * time.Second

// ipageToast schedules the removal of the page's toast (#toast).
func (ds *docState) ipageToast() {
	t := ds.doc.GetElementByID("toast")
	if t == nil || strings.TrimSpace(t.TextContent()) == "" {
		return
	}
	ds.ipage.toastSeq++
	seq := ds.ipage.toastSeq
	time.AfterFunc(toastDuration, func() {
		ds.post("internal-page", func() {
			if ds.ipage == nil || ds.ipage.toastSeq != seq || !ds.channelOK() {
				return
			}
			if t := ds.doc.GetElementByID("toast"); t != nil && t.Parent != nil {
				t.Parent.RemoveChild(t)
				ds.p.dirty = true
			}
		})
	})
}

// downloadsSignature summarizes the download list (ids, states,
// progress), so that the page is rebuilt only when something changed.
func downloadsSignature(dm *download.Manager) uint64 {
	h := fnv.New64a()
	h.Write([]byte{1})
	if dm == nil {
		return h.Sum64()
	}
	var b [8]byte
	put := func(v int64) {
		binary.LittleEndian.PutUint64(b[:], uint64(v))
		h.Write(b[:])
	}
	for _, it := range dm.List() {
		put(it.ID)
		put(int64(it.State))
		put(it.Received)
		put(it.Total)
		if it.Missing {
			put(1)
		}
		h.Write([]byte(it.Waiting))
	}
	return h.Sum64()
}

// downloadsRefreshEvery is the period at which about:downloads checks the
// download list and updates itself when it changed.
const downloadsRefreshEvery = time.Second

// ipageStartTicker arms the live refresh of about:downloads (in place,
// no navigation: the page keeps its scroll position and focus).
func (ds *docState) ipageStartTicker() {
	if ds.ipage == nil || ds.ipage.name != "downloads" || ds.ipage.ticking || ds.p.cfg.Downloads == nil {
		return
	}
	ds.ipage.ticking = true
	ds.ipage.dlSig = downloadsSignature(ds.p.cfg.Downloads) // the page was just built
	var tick func()
	tick = func() {
		ds.post("internal-page", func() {
			if ds.unloaded {
				return
			}
			if ds.channelOK() {
				if sig := downloadsSignature(ds.p.cfg.Downloads); sig != ds.ipage.dlSig {
					ds.ipage.dlSig = sig
					ds.ipageRender(&ipCtx{Tick: true}, nil)
				}
			}
			time.AfterFunc(downloadsRefreshEvery, tick)
		})
	}
	time.AfterFunc(downloadsRefreshEvery, tick)
}

// channelCSS styles the toast, modal dialogs and link-like buttons of the
// internal pages (part of internalCSS), light and dark (Chromium's
// cr-toast and cr-dialog).
const channelCSS = `
.toast{position:fixed;left:24px;bottom:24px;max-width:min(560px,calc(100% - 48px));box-sizing:border-box;background:#323232;color:#fff;padding:12px 20px;border-radius:6px;box-shadow:0 2px 8px rgba(0,0,0,.3);font-size:14px;z-index:20;word-break:break-word;pointer-events:none}
.modal{position:fixed;left:0;top:0;right:0;bottom:0;background:rgba(0,0,0,.45);display:flex;align-items:center;justify-content:center;z-index:30}
.dlg{background:#fff;color:#202124;border-radius:8px;box-shadow:0 4px 24px rgba(0,0,0,.35);padding:20px 24px 16px;width:540px;max-width:calc(100% - 48px);max-height:calc(100% - 48px);overflow:auto;box-sizing:border-box;font-size:14px}
.dlg h2{font-size:18px;font-weight:normal;margin:0 0 16px}
.dlg p{margin:0 0 10px;line-height:1.45}
.dlg label{display:flex;align-items:flex-start;gap:12px;margin:0;padding:8px 0}
.dlg label input[type=checkbox]{margin-top:2px}
.dlg label .t{display:block}
.dlg label .d{display:block;color:#5f6368;font-size:12px;margin-top:2px}
.dlg .row2{display:flex;align-items:center;gap:12px;margin:0 0 8px}
.dlg .f{display:flex;flex-direction:column;gap:4px;margin:0 0 12px}
.dlg .f input[type=text],.dlg .f select{font-size:14px;padding:5px 8px}
.dlg .acts2{display:flex;justify-content:flex-end;gap:8px;margin-top:20px}
.dlg button{font-size:14px;padding:7px 16px;border-radius:4px;border:1px solid #dadce0;background:#fff;color:#1a73e8;cursor:pointer}
.dlg button.primary{background:#1a73e8;border-color:#1a73e8;color:#fff}
.dlg button.primary:disabled{background:#dadce0;border-color:#dadce0;color:#80868b;cursor:default}
button.link{background:none;border:0;padding:0;margin:0;font:inherit;color:#1a73e8;cursor:pointer;text-align:left}
button.link:hover{text-decoration:underline}
button.link.danger{color:#c5221f}
form.inl{display:inline;margin:0}
@media (prefers-color-scheme: dark){
:root .toast{background:#e8eaed;color:#202124}
:root .modal{background:rgba(0,0,0,.6)}
:root .dlg{background:#292a2d;color:#e8eaed;box-shadow:0 4px 24px rgba(0,0,0,.7)}
:root .dlg label .d{color:#9aa0a6}
:root .dlg button{background:#292a2d;border-color:#5f6368;color:#8ab4f8}
:root .dlg button.primary{background:#8ab4f8;border-color:#8ab4f8;color:#202124}
:root .dlg button.primary:disabled{background:#3c4043;border-color:#3c4043;color:#80868b}
:root button.link{color:#8ab4f8}
:root button.link.danger{color:#f28b82}
}
`
