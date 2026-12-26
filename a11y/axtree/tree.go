// Package axtree computes the accessibility tree of a document from its
// DOM, computed style and layout, following HTML-AAM, ARIA 1.2, core-AAM
// and accname 1.2, with Chromium's tree as the reference for which nodes
// are exposed (see cmd/oracle -a11y).
//
// A Tree lives on the page's event loop. Update returns the changes since
// the previous call as an a11y.Update: the first call (and any call after
// Invalidate) sends the whole tree, later calls rebuild only the subtrees
// that DOM mutations, element state changes and style changes touched,
// within a per-call work budget (Pending reports leftovers). All input is
// untrusted: tree size, recursion, name computation and relation lists
// are bounded.
package axtree

import (
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"

	"browser/a11y"
	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/layout"
	"browser/style"
)

// Options bound a Tree.
type Options struct {
	MaxNodes int // nodes in the tree (default 200000)
	Budget   int // DOM nodes visited per Update when incremental (default 60000)
	MaxDepth int // DOM depth followed (default 512)
}

// Doc is one document of the page and its rendering state.
type Doc struct {
	Doc    *dom.Document
	Res    *style.Resolver
	Layout *layout.Tree
	// LayoutGen changes whenever boxes may have moved (the engine bumps
	// it on relayout, element scrolling, viewport changes).
	LayoutGen uint64
	// Offset maps this document's coordinates to the top-level
	// document's (frames: the iframe's content box origin minus the
	// frame's scroll offset).
	Offset geom.Point
	// Frame returns the document shown in a frame element (nil: none,
	// not loaded, or not ready).
	Frame func(el *dom.Node) *Doc
}

// Env is the page state an Update is computed from.
type Env struct {
	Top     *Doc
	Focus   *dom.Node // focused element (deepest, across frames); nil none
	Caret   *dom.Node // caret position (text node or text control), nil none
	CaretOf int       // UTF-16 offset in Caret's data, or rune offset in a text control's value
	// SelAnchor/SelFocus: document text selection (nil none).
	SelAnchor, SelFocus     *dom.Node
	SelAnchorOf, SelFocusOf int
	// Text control selection (rune offsets) of the focused control.
	FieldSelStart, FieldSelEnd int

	ScrollX, ScrollY float64
	Scale            float64
	ViewW, ViewH     float64
	URL, Title       string
	Loading          bool
	PageFocused      bool // the page (not the browser chrome) has focus
}

type kind uint8

const (
	kElem kind = iota
	kText
	kMarker // list marker (synthetic)
	kPopup  // <select> menu list popup (synthetic)
	kDoc    // a document (RootWebArea)
)

type synthKey struct {
	n *dom.Node
	k kind
}

// entry is one node of the tree.
type entry struct {
	id       a11y.NodeID
	n        *dom.Node
	k        kind
	doc      *Doc
	parent   *entry
	children []*entry
	data     a11y.Node // being built / last published
	pub      a11y.Node // last published copy (zero if never)
	sent     bool
	pass     uint64
	block    bool // establishes its own inline formatting context (rebuild root)

	collapsible bool // text leaf: its trailing space may be trimmed

	// relation targets (resolved to ids at publish)
	labelledBy, describedBy, controls, flowTo, details, errMsg, owns []*dom.Node
	labelFor                                                         *dom.Node
	liveRoot                                                         *entry
	liveAtomic                                                       bool
	sig                                                              uint64 // style signature
}

// Tree is the accessibility tree of a page.
type Tree struct {
	opts Options

	nextID  a11y.NodeID
	root    *entry
	byNode  map[*dom.Node]*entry
	synth   map[synthKey]*entry
	byID    map[a11y.NodeID]*entry
	sigs    map[*dom.Node]uint64 // style signatures of visited elements
	count   int
	full    bool // rebuild everything at the next Update
	reset   bool // the next Update starts a new tree (Reset)
	pass    uint64
	dirty   map[*dom.Node]bool // DOM nodes whose included ancestor must be rebuilt
	stateDy map[*dom.Node]bool // elements whose states/value may have changed
	valDirt bool               // re-read every form control's value (unrecorded version bump)
	docs    map[*dom.Document]*docTrack

	lastFocus   a11y.NodeID
	lastCaret   a11y.Position
	lastSelA    a11y.Position
	lastSelF    a11y.Position
	lastLoading bool
	lastURL     string
	truncated   bool

	controls map[*entry]bool // form controls (values re-read on valDirt)

	pending []*entry // removed entries awaiting publish
}

type docTrack struct {
	epoch     uint64
	layoutGen uint64
	unrec     uint64
	boundsAll bool
}

// New returns an empty tree; the first Update builds it.
func New(opts Options) *Tree {
	if opts.MaxNodes <= 0 {
		opts.MaxNodes = 200000
	}
	if opts.Budget <= 0 {
		opts.Budget = 60000
	}
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 512
	}
	t := &Tree{opts: opts, full: true, reset: true}
	t.clear()
	return t
}

func (t *Tree) clear() {
	t.byNode = map[*dom.Node]*entry{}
	t.synth = map[synthKey]*entry{}
	t.byID = map[a11y.NodeID]*entry{}
	t.sigs = map[*dom.Node]uint64{}
	t.dirty = map[*dom.Node]bool{}
	t.stateDy = map[*dom.Node]bool{}
	t.docs = map[*dom.Document]*docTrack{}
	t.controls = map[*entry]bool{}
	t.root = nil
	t.count = 0
}

// Invalidate makes the next Update rebuild the whole tree (keeping node
// ids for nodes that stay).
func (t *Tree) Invalidate() { t.full = true }

// Reset makes the next Update start a new tree (a new document).
func (t *Tree) Reset() {
	t.full, t.reset = true, true
}

// Pending reports whether an Update left work for the next one.
func (t *Tree) Pending() bool { return t.full || len(t.dirty) > 0 || len(t.stateDy) > 0 || t.valDirt }

// NoteMutation records a DOM mutation (from Document.AddObserver).
func (t *Tree) NoteMutation(rec dom.MutationRecord) {
	if t.full || rec.Target == nil {
		return
	}
	if len(t.dirty) > 50000 {
		t.full = true
		t.dirty = map[*dom.Node]bool{}
		return
	}
	switch rec.Type {
	case dom.MutationAttributes:
		name := rec.AttributeName
		switch {
		case name == "id" || name == "aria-owns" || name == "aria-activedescendant" || name == "for":
			// relations elsewhere may change
			t.full = true
		case name == "style" || name == "class" || name == "hidden":
			// style changes are found through the resolver's change log
			// (hidden: display), but be safe for nodes without style
			t.dirty[rec.Target] = true
		default:
			t.dirty[rec.Target] = true
			if strings.HasPrefix(name, "aria-") || name == "alt" || name == "title" || name == "value" ||
				name == "label" || name == "placeholder" {
				// names of ancestors computed from contents, and of
				// elements this one labels
				t.dirtyNameAncestors(rec.Target)
				t.dirtyReferrers(rec.Target)
			}
		}
	case dom.MutationCharacterData:
		t.dirty[rec.Target] = true
		t.dirtyNameAncestors(rec.Target)
		t.dirtyReferrers(rec.Target)
	default: // childList
		t.dirty[rec.Target] = true
		t.dirtyNameAncestors(rec.Target)
		t.dirtyReferrers(rec.Target)
	}
}

// dirtyNameAncestors marks the included ancestors whose name comes from
// their contents.
func (t *Tree) dirtyNameAncestors(n *dom.Node) {
	for p, i := n, 0; p != nil && i < 64; p, i = p.Parent, i+1 {
		if e := t.byNode[p]; e != nil {
			if !nameFromContents(e.data.Role) && e.data.Role != a11y.RoleStaticText {
				if e.k == kElem && e.data.Role != a11y.RoleLabelText && e.data.Role != a11y.RoleLegend &&
					e.data.Role != a11y.RoleCaption && e.data.Role != a11y.RoleFigcaption {
					return
				}
			}
			t.stateDy[p] = true
		}
	}
}

// dirtyReferrers marks elements whose name/description may come from n
// (aria-labelledby, aria-describedby, <label>) — approximated by the
// referrers recorded at the last build.
func (t *Tree) dirtyReferrers(n *dom.Node) {
	for p, i := n, 0; p != nil && i < 64; p, i = p.Parent, i+1 {
		if p.IsElement() && (p.IsHTMLElement("label") || p.ID() != "") {
			t.full = t.full || len(t.byNode) < 2000
			if !t.full {
				// large trees: re-name every node that has relations
				for e := range t.withRelations() {
					t.stateDy[e.n] = true
				}
			}
			return
		}
	}
}

func (t *Tree) withRelations() map[*entry]bool {
	out := map[*entry]bool{}
	for _, e := range t.byNode {
		if e.k == kElem && (len(e.labelledBy) > 0 || len(e.describedBy) > 0 || e.data.NameFrom == a11y.NameFromRelatedElement) {
			out[e] = true
			if len(out) > 4096 {
				break
			}
		}
	}
	return out
}

// NoteState records an element state change (from AddStateObserver).
func (t *Tree) NoteState(n *dom.Node, changed dom.ElementState) {
	if t.full || n == nil {
		return
	}
	const interesting = dom.StateFocus | dom.StateChecked | dom.StateDisabled | dom.StateVisited | dom.StateOpen |
		dom.StateIndeterminate | dom.StateFlatTree
	if changed&dom.StateModal != 0 {
		t.full = true // the rest of the document became or stopped being inert
		return
	}
	if changed&interesting == 0 {
		return
	}
	if changed&dom.StateFlatTree != 0 {
		t.dirty[n] = true
		return
	}
	if len(t.stateDy) > 50000 {
		t.full = true
		return
	}
	t.stateDy[n] = true
}

// NoteValues makes the next Update re-read form control values and
// checkedness (an unrecorded document version change).
func (t *Tree) NoteValues() { t.valDirt = true }

// ID returns the node id of a DOM node (0 if not in the tree).
func (t *Tree) ID(n *dom.Node) a11y.NodeID {
	if e := t.byNode[n]; e != nil {
		return e.id
	}
	return 0
}

// DOMNode returns the DOM node of an id (nil for synthetic and unknown
// nodes; the document node for document roots).
func (t *Tree) DOMNode(id a11y.NodeID) *dom.Node {
	if e := t.byID[id]; e != nil && (e.k == kElem || e.k == kText || e.k == kDoc) {
		return e.n
	}
	return nil
}

// Node returns the current data of a node (as last built).
func (t *Tree) Node(id a11y.NodeID) (a11y.Node, bool) {
	e := t.byID[id]
	if e == nil {
		return a11y.Node{}, false
	}
	return e.data, true
}

// Root returns the root node id (0 before the first Update).
func (t *Tree) Root() a11y.NodeID {
	if t.root == nil {
		return 0
	}
	return t.root.id
}

// Walk visits the tree in order (depth first); fn returns false to skip
// children.
func (t *Tree) Walk(fn func(n *a11y.Node, dn *dom.Node, depth int) bool) {
	var rec func(e *entry, d int)
	rec = func(e *entry, d int) {
		if d > 4096 {
			return
		}
		var dn *dom.Node
		if e.k == kElem || e.k == kText || e.k == kDoc {
			dn = e.n
		}
		if !fn(&e.data, dn, d) {
			return
		}
		for _, c := range e.children {
			rec(c, d+1)
		}
	}
	if t.root != nil {
		rec(t.root, 0)
	}
}

// Len returns the number of nodes.
func (t *Tree) Len() int { return len(t.byID) }

// ---------------------------------------------------------------------------
// Update

// Update computes the changes since the last call.
func (t *Tree) Update(env *Env) *a11y.Update {
	u := &a11y.Update{}
	if env == nil || env.Top == nil || env.Top.Doc == nil {
		return u
	}
	t.pass++
	b := &builder{t: t, env: env, pass: t.pass, dataTable: map[*dom.Node]bool{}, hiddenCache: map[*dom.Node]bool{},
		labels: nil, budget: t.opts.Budget}
	if t.reset {
		u.Reset = true
		t.clear()
		t.lastFocus, t.lastCaret, t.lastSelA, t.lastSelF = 0, a11y.Position{}, a11y.Position{}, a11y.Position{}
	}
	var rebuilt []*entry
	if t.full || t.root == nil || t.root.n != &env.Top.Doc.Node {
		t.full = false
		t.dirty = map[*dom.Node]bool{}
		t.stateDy = map[*dom.Node]bool{}
		t.valDirt = false
		b.budget = t.opts.MaxNodes * 4
		old := t.root
		t.root = b.docEntry(env.Top, nil)
		if old != nil && old != t.root {
			b.markOld(old)
		}
		b.rebuild(t.root)
		rebuilt = append(rebuilt, t.root)
		for _, d := range b.docsSeen {
			t.track(d)
		}
	} else {
		b.collectStyleChanges()
		rebuilt = b.rebuildDirty()
		b.refreshStates()
	}
	// removed entries first: refreshBounds would mark them as visited
	// in this pass and so keep them alive
	t.collectRemoved(b)
	b.refreshBounds(u)
	t.publish(b, u, rebuilt)
	t.docState(env, u)
	t.reset = false
	return u
}

func (t *Tree) track(d *Doc) {
	tr := t.docs[d.Doc]
	if tr == nil {
		tr = &docTrack{}
		t.docs[d.Doc] = tr
	}
	if d.Res != nil {
		tr.epoch = d.Res.ChangeEpoch()
	}
	tr.unrec = d.Doc.UnrecordedVersion()
}

// docState fills the document-level fields and focus/caret events.
func (t *Tree) docState(env *Env, u *a11y.Update) {
	if t.root != nil {
		u.Root = t.root.id
	}
	u.ScrollX, u.ScrollY, u.Scale, u.ViewW, u.ViewH = env.ScrollX, env.ScrollY, env.Scale, env.ViewW, env.ViewH
	u.Title, u.URL, u.Loading = env.Title, env.URL, env.Loading
	// focus: the focused element, its active descendant, or the document
	var focus a11y.NodeID
	if env.Focus != nil {
		f := env.Focus
		if ad := idrefs(f, "aria-activedescendant"); len(ad) > 0 {
			if e := t.byNode[ad[0]]; e != nil {
				focus = e.id
			}
		}
		if focus == 0 {
			for p, i := f, 0; p != nil && i < 256; p, i = p.Parent, i+1 {
				if e := t.byNode[p]; e != nil {
					focus = e.id
					break
				}
			}
		}
	}
	if focus == 0 && t.root != nil {
		focus = t.root.id
	}
	u.Focus = focus
	if focus != t.lastFocus && env.PageFocused {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventFocus, Node: focus})
		if ad := t.byID[focus]; ad != nil && env.Focus != nil && ad.n != env.Focus {
			if fe := t.byNode[env.Focus]; fe != nil {
				u.Events = append(u.Events, a11y.Event{Kind: a11y.EventActiveDescendantChanged, Node: fe.id, Child: focus})
			}
		}
	}
	if env.PageFocused || focus != t.lastFocus {
		t.lastFocus = focus
	}
	// caret
	u.Caret = t.position(env.Caret, env.CaretOf)
	if u.Caret != t.lastCaret {
		if u.Caret.Node != 0 {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventCaretMoved, Node: u.Caret.Node, Offset: u.Caret.Offset})
		}
		t.lastCaret = u.Caret
	}
	u.SelAnchor = t.position(env.SelAnchor, env.SelAnchorOf)
	u.SelFocus = t.position(env.SelFocus, env.SelFocusOf)
	if u.SelAnchor != t.lastSelA || u.SelFocus != t.lastSelF {
		n := u.SelFocus.Node
		if n == 0 {
			n = u.Caret.Node
		}
		if n != 0 {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventTextSelectionChanged, Node: n})
		}
		t.lastSelA, t.lastSelF = u.SelAnchor, u.SelFocus
	}
	if t.lastLoading && !env.Loading {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventLoadComplete, Node: u.Root})
	}
	if u.Reset {
		u.Events = append([]a11y.Event{{Kind: a11y.EventDocumentChanged, Node: u.Root}}, u.Events...)
		if env.Loading {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventLoadStart, Node: u.Root})
		}
	}
	t.lastLoading = env.Loading
}

// position maps a DOM text position to a tree position (rune offsets).
func (t *Tree) position(n *dom.Node, off int) a11y.Position {
	if n == nil {
		return a11y.Position{}
	}
	e := t.byNode[n]
	if e == nil {
		return a11y.Position{}
	}
	if e.k == kText {
		// UTF-16 offset in the raw data -> rune offset in the rendered
		// text (approximate when whitespace collapsed)
		raw := n.Data
		r := 0
		u16 := 0
		for _, c := range raw {
			if u16 >= off {
				break
			}
			if c >= 0x10000 {
				u16 += 2
			} else {
				u16++
			}
			r++
		}
		if l := len([]rune(e.data.Name)); r > l {
			r = l
		}
		return a11y.Position{Node: e.id, Offset: r}
	}
	return a11y.Position{Node: e.id, Offset: off}
}

// ---------------------------------------------------------------------------
// builder

type builder struct {
	t           *Tree
	env         *Env
	pass        uint64
	budget      int
	dataTable   map[*dom.Node]bool
	hiddenCache map[*dom.Node]bool
	labels      map[*dom.Node][]*dom.Node // control -> labels (per document, lazily built)
	labelDocs   map[*dom.Document]bool
	owned       map[*dom.Node]*dom.Node // owned element -> owner (aria-owns)
	ownedDocs   map[*dom.Document]bool
	docsSeen    []*Doc
	touched     []*entry // entries whose data was recomputed
	oldSubtree  map[*entry]bool
	rowIdx      map[*dom.Node]int32
	colIdx      map[*dom.Node]int32 // cell -> column (colIndex)
	posCache    map[posKey][2]int32 // (node, role) -> (pos, size)
	posOverflow map[*dom.Node]bool  // parents exceeding sibling scan limit
}

type posKey struct {
	n    *dom.Node
	role a11y.Role
}

func (b *builder) style(d *Doc, n *dom.Node) *css.ComputedStyle {
	if d == nil || d.Res == nil || n == nil || !n.IsElement() {
		return nil
	}
	return d.Res.Style(n)
}

// entryFor returns the entry of a DOM node, creating it.
func (b *builder) entryFor(n *dom.Node, k kind, d *Doc) *entry {
	t := b.t
	var e *entry
	if k == kElem || k == kText || k == kDoc {
		e = t.byNode[n]
	} else {
		e = t.synth[synthKey{n, k}]
	}
	if e != nil && e.k == k {
		e.doc = d
		return e
	}
	t.nextID++
	e = &entry{id: t.nextID, n: n, k: k, doc: d}
	if k == kElem || k == kText || k == kDoc {
		t.byNode[n] = e
	} else {
		t.synth[synthKey{n, k}] = e
	}
	t.byID[e.id] = e
	t.count++
	return e
}

func (b *builder) docEntry(d *Doc, parent *entry) *entry {
	e := b.entryFor(&d.Doc.Node, kDoc, d)
	e.parent = parent
	e.block = true
	b.docsSeen = append(b.docsSeen, d)
	return e
}

// markOld records the subtree of e as candidates for removal.
func (b *builder) markOld(e *entry) {
	if b.oldSubtree == nil {
		b.oldSubtree = map[*entry]bool{}
	}
	var rec func(x *entry, d int)
	rec = func(x *entry, d int) {
		if d > 8192 {
			return
		}
		b.oldSubtree[x] = true
		for _, c := range x.children {
			rec(c, d+1)
		}
	}
	rec(e, 0)
}

// ctx is the inherited state while walking the DOM.
type ctx struct {
	doc       *Doc
	parentCS  *css.ComputedStyle
	ifc       *ifcState
	noText    bool // inside a label naming a checkbox/radio: text is not exposed
	live      *entry
	liveMode  string
	relevant  string
	atomic    bool
	busy      bool
	depth     int
	disabled  bool // aria-disabled on an ancestor
	inPopup   bool // inside a <select>
	editable  bool // inside contenteditable
	tableData bool
	fromOwns  bool      // collecting an element named by its owner's aria-owns
	inModal   bool      // inside the document's topmost modal dialog
	axParent  a11y.Role // role of the nearest included ancestor (CSS table parts)
}

// rebuild recomputes e and its subtree.
func (b *builder) rebuild(e *entry) {
	if b.oldSubtree == nil {
		b.oldSubtree = map[*entry]bool{}
	}
	c := b.ctxFor(e)
	if e.k == kElem && e.parent != nil {
		if _, mode := b.classify(e.n, b.style(e.doc, e.n), c); mode != 1 {
			// no longer exposed itself (hidden, inert, role=none...): the
			// parent's children change, so rebuild from the nearest
			// ancestor that starts its own inline formatting context
			p := e.parent
			for i := 0; p.parent != nil && p.k != kDoc && !(p.k == kElem && p.block) && i < 4096; i++ {
				p = p.parent
			}
			b.rebuild(p)
			return
		}
	}
	for _, c := range e.children {
		b.markOld(c)
	}
	e.pass = b.pass
	switch e.k {
	case kDoc:
		e.data = a11y.Node{ID: e.id, Role: a11y.RoleRootWebArea, RowIndex: -1, ColIndex: -1}
		d := e.doc
		e.data.Name, e.data.NameFrom = b.accName(d, nil, a11y.RoleRootWebArea)
		e.data.URL = d.Doc.URL
		e.data.States |= a11y.StateFocusable
		e.data.Actions = a11y.ActFocus | a11y.ActScrollIntoView
		if d.Doc.ReadyState != "complete" {
			e.data.States |= a11y.StateBusy
		}
		e.data.Lang = docLang(d.Doc)
		b.touched = append(b.touched, e)
		var kids []*entry
		c.ifc = newIFC()
		c.axParent = a11y.RoleRootWebArea
		if de := d.Doc.DocumentElement(); de != nil {
			b.collect(de, c, &kids, e)
		}
		c.ifc.lineEnd(b)
		e.children = kids
	case kElem:
		cs := b.style(e.doc, e.n)
		role, _ := b.classify(e.n, cs, c)
		b.fill(e, role, cs, c)
		b.touched = append(b.touched, e)
		b.children(e, role, cs, c)
	default:
		// text and synthetic nodes are rebuilt with their parent
		if e.parent != nil {
			b.rebuild(e.parent)
		}
	}
}

// ctxFor reconstructs the inherited context of an entry being rebuilt.
func (b *builder) ctxFor(e *entry) ctx {
	c := ctx{doc: e.doc}
	if e.k == kDoc {
		return c
	}
	if e.parent != nil {
		c.axParent = e.parent.data.Role
	}
	if e.n != nil && e.n.Parent != nil {
		c.parentCS = b.style(e.doc, e.n.Parent)
	}
	for p, i := e.parent, 0; p != nil && i < 4096; p, i = p.parent, i+1 {
		c.depth++
		if p.liveRoot == p && c.live == nil {
			c.live = p
		}
	}
	if e.liveRoot != nil && c.live == nil {
		c.live = e.liveRoot
	}
	if c.live != nil {
		c.liveMode = c.live.data.Live
		c.relevant = c.live.data.LiveRelevant
		c.atomic = c.live.liveAtomic
		c.busy = c.live.data.States.Has(a11y.StateBusy)
	}
	for p, i := e.n.Parent, 0; p != nil && p.IsElement() && i < 512; p, i = p.Parent, i+1 {
		if strings.EqualFold(p.GetAttr("aria-disabled"), "true") {
			c.disabled = true
		}
		if p.IsHTMLElement("select") {
			c.inPopup = true
		}
		if p.IsContentEditable() {
			c.editable = true
		}
	}
	if m := e.doc.Doc.TopModalDialog(); m != nil && flatInclusiveAncestor(m, e.n) {
		c.inModal = true
	}
	c.ifc = newIFC()
	return c
}

// flatInclusiveAncestor reports whether a is n or a flat tree ancestor of
// n (shadow roots crossed to their hosts).
func flatInclusiveAncestor(a, n *dom.Node) bool {
	for x, i := n, 0; x != nil && i < 1<<16; i++ {
		if x == a {
			return true
		}
		if p := x.FlatTreeParent(); p != nil {
			x = p
		} else {
			x = x.ShadowIncludingParent()
		}
	}
	return false
}

// classify decides how an element is exposed. mode: 0 excluded (with its
// subtree), 1 included, 2 ignored (children promoted).
func (b *builder) classify(n *dom.Node, cs *css.ComputedStyle, c ctx) (a11y.Role, int) {
	if cs == nil {
		return a11y.RoleNone, 0
	}
	if cs.Display.Outer == css.DisplayOuterNone {
		return a11y.RoleNone, 0
	}
	if strings.EqualFold(strings.TrimSpace(n.GetAttr("aria-hidden")), "true") {
		return a11y.RoleNone, 0
	}
	if n.HasAttribute("inert") {
		return a11y.RoleNone, 0
	}
	implicit := b.implicitRole(n, cs)
	role := implicit
	explicit := false
	if r, ok := explicitRole(n); ok {
		role, explicit = r, true
		// presentational role conflict resolution: focusable elements
		// and elements with global ARIA attributes keep their implicit
		// role (generic for a plain element)
		if r == a11y.RoleNone && (isFocusable(n) || hasGlobalARIA(n)) {
			role, explicit = implicit, false
			if role == a11y.RoleNone {
				role = a11y.RoleGeneric
			}
		}
		// landmark roles that need a name
		if (r == a11y.RoleRegion || r == a11y.RoleForm) && !hasAuthorName(n) {
			role = a11y.RoleGeneric
		}
	}
	// required-owner: table parts of a presentational table
	if !explicit && (n.IsHTMLElement("tr") || n.IsHTMLElement("td") || n.IsHTMLElement("th") || n.IsHTMLElement("thead") ||
		n.IsHTMLElement("tbody") || n.IsHTMLElement("tfoot")) {
		if tb := b.tableOf(n); tb != nil {
			if tr, ok := explicitRole(tb); ok && tr == a11y.RoleNone && !isFocusable(tb) {
				if n.IsHTMLElement("td") || n.IsHTMLElement("th") {
					role = a11y.RoleGeneric
				} else {
					role = a11y.RoleNone
				}
			}
		}
	}
	if (n.IsHTMLElement("li")) && !explicit {
		if p := n.Parent; p != nil {
			if pr, ok := explicitRole(p); ok && pr == a11y.RoleNone {
				role = a11y.RoleGeneric
			}
		}
	}
	if cs.Visibility != css.VisibilityVisible {
		return role, 2 // hidden itself, children may be visible
	}
	if cs.ContentVisibility == css.ContentVisibilityHidden {
		return role, 3 // ignored, contents skipped
	}
	if role == a11y.RoleGeneric && !explicit && n.Namespace == dom.NamespaceHTML {
		// CSS tables are layout tables; a row only inside a table and a
		// cell only inside a row (nearest included ancestors), else they
		// stay generic (Chromium: a lone display:table-cell is generic)
		switch {
		case cs.Display.IsTable():
			role = a11y.RoleLayoutTable
		case cs.Display.Outer == css.DisplayOuterInternal && cs.Display.Inner == css.DisplayTableRow:
			switch c.axParent {
			case a11y.RoleLayoutTable, a11y.RoleTable, a11y.RoleGrid, a11y.RoleTreeGrid:
				role = a11y.RoleLayoutTableRow
			}
		case cs.Display.Outer == css.DisplayOuterInternal && cs.Display.Inner == css.DisplayTableCell:
			switch c.axParent {
			case a11y.RoleLayoutTableRow, a11y.RoleRow:
				role = a11y.RoleLayoutTableCell
			}
		}
	}
	switch role {
	case a11y.RoleNone:
		return role, 2
	case a11y.RoleGeneric:
		if n.IsHTMLElement("a") && n.HasAttribute("href") {
			return role, 1
		}
		if keepsGeneric(n, cs, c.parentCS, func(x *dom.Node) *css.ComputedStyle { return b.style(c.doc, x) }) || isFocusable(n) {
			return role, 1
		}
		return role, 2
	case a11y.RoleLabelText:
		if b.labelIsRedundant(n) {
			return role, 4 // ignored, text hidden
		}
	case a11y.RoleSvgRoot:
		// an <svg> without accessible content is a single image
		if !svgHasContent(n) {
			return a11y.RoleImage, 1
		}
	case a11y.RoleParagraph:
		if n.FirstChild == nil && !explicit && !hasAuthorName(n) && !isFocusable(n) && c.doc != nil && c.doc.Layout != nil {
			// empty paragraphs without a size are not exposed (Chromium)
			if bb, ok := c.doc.Layout.BorderBox(n); !ok || bb.W() <= 0 || bb.H() <= 0 {
				return role, 2
			}
		}
	case a11y.RoleRuby, a11y.RoleRubyAnnotation:
		return role, 2
	}
	return role, 1
}

// textInput reports input types whose value is edited as text.
func textInput(t string) bool {
	switch t {
	case "", "text", "search", "url", "tel", "email", "password", "number", "date", "month", "week", "time",
		"datetime-local":
		return true
	}
	return false
}

// svgHasContent reports whether an <svg> root has descendants exposed on
// their own (links, text, foreign content, named or focusable or
// role-bearing elements); bounded.
func svgHasContent(svg *dom.Node) bool {
	found := false
	cnt := 0
	svg.Walk(func(d *dom.Node) bool {
		cnt++
		if found || cnt > 2000 {
			return false
		}
		if d == svg || d.Type != dom.ElementNode {
			return true
		}
		if d.Namespace == dom.NamespaceSVG {
			switch d.LocalName {
			case "title", "desc", "defs", "style", "script", "metadata", "symbol", "clipPath", "mask",
				"linearGradient", "radialGradient", "pattern", "filter", "marker":
				return false
			case "a", "foreignObject":
				found = true
				return false
			case "text":
				if strings.TrimSpace(d.TextContent()) != "" {
					found = true
				}
				return false
			}
		}
		if _, ok := explicitRole(d); ok || hasAuthorName(d) || svgTitle(d) != "" || isFocusable(d) {
			found = true
			return false
		}
		return true
	})
	return found
}

// labelIsRedundant: a label for a checkbox or radio is not exposed (its
// text names the control), as in Chromium.
func (b *builder) labelIsRedundant(l *dom.Node) bool {
	ctl := labelControl(l)
	if ctl == nil || !ctl.IsHTMLElement("input") {
		return false
	}
	t := ctl.InputType()
	return t == "checkbox" || t == "radio"
}

// labelControl returns the labeled control of a <label>.
func labelControl(l *dom.Node) *dom.Node {
	if f, ok := l.GetAttribute("for"); ok {
		if l.OwnerDocument == nil {
			return nil
		}
		scope := l.ContainingShadowRoot()
		var t *dom.Node
		if scope != nil {
			t = scope.GetElementByID(f)
		} else {
			t = l.OwnerDocument.GetElementByID(f)
		}
		if t != nil && isLabelable(t) {
			return t
		}
		return nil
	}
	var found *dom.Node
	cnt := 0
	l.Walk(func(d *dom.Node) bool {
		cnt++
		if found != nil || cnt > 5000 {
			return false
		}
		if d != l && isLabelable(d) {
			found = d
			return false
		}
		return true
	})
	return found
}

func isLabelable(n *dom.Node) bool {
	if !n.IsElement() || n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "button", "meter", "output", "progress", "select", "textarea":
		return true
	case "input":
		return n.InputType() != "hidden"
	}
	return false
}

// labelsOf returns the <label> elements of a control.
func (b *builder) labelsOf(ctl *dom.Node) []*dom.Node {
	if b.labels == nil {
		b.labels = map[*dom.Node][]*dom.Node{}
		b.labelDocs = map[*dom.Document]bool{}
	}
	d := ctl.OwnerDocument
	if d != nil && !b.labelDocs[d] {
		b.labelDocs[d] = true
		cnt := 0
		// shadow trees too: a <label> in a shadow root labels its control there
		d.Node.WalkShadowIncluding(func(n *dom.Node) bool {
			cnt++
			if cnt > 500000 {
				return false
			}
			if n.IsHTMLElement("label") {
				if c := labelControl(n); c != nil && len(b.labels[c]) < 16 {
					b.labels[c] = append(b.labels[c], n)
				}
			}
			return true
		})
	}
	return b.labels[ctl]
}

// ownedBy returns the owner of an element moved by aria-owns.
func (b *builder) ownedBy(n *dom.Node) *dom.Node {
	if b.owned == nil {
		b.owned = map[*dom.Node]*dom.Node{}
		b.ownedDocs = map[*dom.Document]bool{}
	}
	d := n.OwnerDocument
	if d != nil && !b.ownedDocs[d] {
		b.ownedDocs[d] = true
		cnt := 0
		d.Node.Walk(func(o *dom.Node) bool {
			cnt++
			if cnt > 500000 {
				return false
			}
			if o.IsElement() && o.HasAttribute("aria-owns") {
				for _, t := range idrefs(o, "aria-owns") {
					if _, taken := b.owned[t]; taken || t == o || isAncestor(t, o) {
						continue
					}
					b.owned[t] = o
				}
			}
			return true
		})
	}
	return b.owned[n]
}

func isAncestor(a, n *dom.Node) bool {
	for p, i := n.Parent, 0; p != nil && i < 4096; p, i = p.Parent, i+1 {
		if p == a {
			return true
		}
	}
	return false
}

// isBlockLevel reports whether an element breaks the inline formatting
// context of its parent.
func isBlockLevel(n *dom.Node, cs *css.ComputedStyle) bool {
	if cs == nil {
		return false
	}
	switch cs.Display.Outer {
	case css.DisplayOuterBlock, css.DisplayOuterInternal, css.DisplayOuterRunIn:
		return true
	}
	return false
}

// isAtomicInline reports whether an element is an atomic inline (its
// content forms its own context, the outer text keeps its spaces).
func isAtomicInline(n *dom.Node, cs *css.ComputedStyle) bool {
	if cs != nil && cs.Display.Outer == css.DisplayOuterInline && cs.Display.Inner != css.DisplayInnerFlow {
		return true
	}
	if n.Namespace == dom.NamespaceHTML {
		switch n.LocalName {
		case "img", "input", "button", "select", "textarea", "iframe", "video", "audio", "canvas", "object", "embed",
			"meter", "progress":
			return true
		}
	}
	return n.Namespace == dom.NamespaceSVG && n.LocalName == "svg"
}

// collect walks n (a DOM node) and appends the included entries it
// contributes to out (under parent).
func (b *builder) collect(n *dom.Node, c ctx, out *[]*entry, parent *entry) {
	if c.depth > b.t.opts.MaxDepth || b.t.count >= b.t.opts.MaxNodes {
		b.t.truncated = true
		return
	}
	b.budget--
	if m := c.doc.Doc.TopModalDialog(); m != nil && !c.inModal {
		// blocked by a modal dialog: everything but the dialog's subtree
		// is inert and hidden (Chromium); its ancestors are ignored
		switch {
		case n == m:
			c.inModal = true
		case n.Type == dom.ElementNode && flatInclusiveAncestor(n, m):
			cc := c
			cc.depth++
			b.collectChildren(n, cc, out, parent, a11y.RoleNone)
			return
		default:
			return
		}
	}
	switch n.Type {
	case dom.TextNode:
		b.collectText(n, c, out, parent)
		return
	case dom.ElementNode:
	default:
		return
	}
	fromOwns := c.fromOwns
	c.fromOwns = false
	if owner := b.ownedBy(n); owner != nil && parent != nil && (!fromOwns || parent.n != owner) {
		return // collected under its owner, by its aria-owns loop only
	}
	cs := b.style(c.doc, n)
	if cs != nil && b.t.sigs != nil {
		b.t.sigs[n] = styleSig(cs)
	}
	role, mode := b.classify(n, cs, c)
	if mode == 0 {
		return
	}
	block := isBlockLevel(n, cs)
	atomic := !block && isAtomicInline(n, cs)
	if block {
		c.ifc.lineEnd(b)
	}
	if n.IsHTMLElement("br") {
		if mode == 1 && !c.noText {
			e := b.entryFor(n, kElem, c.doc)
			e.parent = parent
			e.pass = b.pass
			b.fill(e, role, cs, c)
			e.data.Name = "\n"
			e.children = nil
			b.touched = append(b.touched, e)
			*out = append(*out, e)
		}
		c.ifc.lineEnd(b)
		return
	}
	if mode != 1 {
		switch mode {
		case 3: // contents skipped
			return
		case 4:
			c.noText = true
		}
		cc := c
		cc.parentCS = cs
		cc.depth++
		if block || atomic {
			cc.ifc = newIFC()
		}
		b.collectChildren(n, cc, out, parent, role)
		if block {
			if cc.ifc != c.ifc {
				cc.ifc.lineEnd(b)
			}
			c.ifc.lineEnd(b)
		} else if atomic {
			c.ifc.atomic()
		}
		return
	}
	e := b.entryFor(n, kElem, c.doc)
	if e.parent != nil && e.parent != parent && e.pass != b.pass {
		// moved: the old parent's child list is republished
		b.touched = append(b.touched, e.parent)
	}
	e.parent = parent
	e.pass = b.pass
	e.block = block || atomic
	b.fill(e, role, cs, c)
	b.touched = append(b.touched, e)
	*out = append(*out, e)
	cc := c
	if block || atomic {
		cc.ifc = newIFC()
	}
	b.children(e, role, cs, cc)
	if block {
		c.ifc.lineEnd(b)
	} else if atomic {
		c.ifc.atomic()
	}
}

// children builds the children of an included element entry.
func (b *builder) children(e *entry, role a11y.Role, cs *css.ComputedStyle, c ctx) {
	n := e.n
	cc := c
	cc.parentCS = cs
	cc.depth++
	cc.axParent = role
	if e.liveRoot == e {
		cc.live = e
		cc.liveMode, cc.relevant, cc.atomic = e.data.Live, e.data.LiveRelevant, e.liveAtomic
		cc.busy = e.data.States.Has(a11y.StateBusy)
	}
	if strings.EqualFold(n.GetAttr("aria-disabled"), "true") {
		cc.disabled = true
	}
	if n.IsContentEditable() {
		cc.editable = true
	}
	var kids []*entry
	switch {
	case childrenPresentational(role):
		// leaf
	case n.IsHTMLElement("input"), n.IsHTMLElement("textarea"), role == a11y.RoleOption && n.IsHTMLElement("option"):
		// value / text exposed on the node itself
	case n.IsHTMLElement("select") && role == a11y.RoleComboBox:
		pop := b.entryFor(n, kPopup, c.doc)
		pop.parent = e
		pop.pass = b.pass
		pop.data = a11y.Node{ID: pop.id, Role: a11y.RoleMenuListPopup, RowIndex: -1, ColIndex: -1}
		if !e.data.States.Has(a11y.StateExpanded) {
			pop.data.States |= a11y.StateInvisible
		}
		cc.inPopup = true
		var opts []*entry
		b.collectOptions(n, cc, &opts, pop, false)
		pop.children = opts
		b.touched = append(b.touched, pop)
		kids = append(kids, pop)
	case n.IsHTMLElement("select"):
		cc.inPopup = true
		b.collectOptions(n, cc, &kids, e, true)
	case n.IsHTMLElement("iframe") || n.IsHTMLElement("frame"):
		if c.doc.Frame != nil {
			if fd := c.doc.Frame(n); fd != nil && fd.Doc != nil {
				de := b.docEntry(fd, e)
				de.pass = b.pass
				b.rebuild(de)
				kids = append(kids, de)
			}
		}
	case n.IsHTMLElement("details") && !n.HasAttribute("open"):
		if s := firstSummary(n); s != nil {
			b.collect(s, cc, &kids, e)
		}
	default:
		if role == a11y.RoleListItem || cs != nil && cs.Display.ListItem && n.IsHTMLElement("li") {
			if cs != nil && cs.Display.ListItem {
				if mt := markerText(n, cs); mt != "" {
					m := b.entryFor(n, kMarker, c.doc)
					m.parent = e
					m.pass = b.pass
					m.data = a11y.Node{ID: m.id, Role: a11y.RoleListMarker, Name: mt, NameFrom: a11y.NameFromContents,
						RowIndex: -1, ColIndex: -1, Bounds: e.data.Bounds}
					b.touched = append(b.touched, m)
					kids = append(kids, m)
					cc.ifc.atomic()
				}
			}
		}
		b.collectChildren(n, cc, &kids, e, role)
	}
	// aria-owns: owned elements come last
	if n.HasAttribute("aria-owns") {
		var done []*dom.Node // aria-owns="b b" names b once
		for _, o := range idrefs(n, "aria-owns") {
			if b.ownedBy(o) == n && !slices.Contains(done, o) {
				done = append(done, o)
				oc := cc
				oc.ifc = newIFC()
				oc.fromOwns = true
				b.collect(o, oc, &kids, e)
			}
		}
	}
	e.children = kids
}

func (b *builder) collectChildren(n *dom.Node, c ctx, out *[]*entry, parent *entry, role a11y.Role) {
	i := 0
	for ch := range dom.FlatTreeChildren(n) {
		if i++; i > 200000 {
			break
		}
		if n.IsHTMLElement("details") && !n.HasAttribute("open") && ch != firstSummary(n) {
			continue
		}
		b.collect(ch, c, out, parent)
	}
}

// collectOptions builds the options (and option groups) of a select.
func (b *builder) collectOptions(sel *dom.Node, c ctx, out *[]*entry, parent *entry, groups bool) {
	i := 0
	for ch := sel.FirstChild; ch != nil; ch = ch.NextSibling {
		if i++; i > 100000 || b.t.count >= b.t.opts.MaxNodes {
			break
		}
		switch {
		case ch.IsHTMLElement("option"):
			b.collectOption(ch, c, out, parent)
		case ch.IsHTMLElement("optgroup"):
			if groups {
				b.collect(ch, c, out, parent)
			} else {
				for o := ch.FirstChild; o != nil; o = o.NextSibling {
					if o.IsHTMLElement("option") {
						b.collectOption(o, c, out, parent)
					}
				}
			}
		case ch.IsHTMLElement("hr"):
			if groups {
				b.collect(ch, c, out, parent)
			}
		}
	}
}

// collectOption adds an option of a select (options have no boxes of
// their own while the select is closed).
func (b *builder) collectOption(o *dom.Node, c ctx, out *[]*entry, parent *entry) {
	if o.HasAttribute("hidden") || strings.EqualFold(strings.TrimSpace(o.GetAttr("aria-hidden")), "true") {
		return
	}
	if cs := b.style(c.doc, o); cs != nil && cs.Display.Outer == css.DisplayOuterNone && !c.inPopup {
		return
	}
	cs := b.style(c.doc, o)
	e := b.entryFor(o, kElem, c.doc)
	e.parent = parent
	e.pass = b.pass
	b.fill(e, a11y.RoleOption, cs, c)
	e.children = nil
	b.touched = append(b.touched, e)
	*out = append(*out, e)
}

// collectText adds a text leaf for a rendered text node.
func (b *builder) collectText(n *dom.Node, c ctx, out *[]*entry, parent *entry) {
	cs := c.parentCS
	if cs == nil && n.Parent != nil {
		cs = b.style(c.doc, n.Parent)
	}
	if cs == nil {
		return
	}
	if parent != nil && (parent.data.Role == a11y.RoleTextField || parent.data.Role == a11y.RoleOption) {
		return
	}
	txt, collapsible := c.ifc.renderText(n.Data, cs)
	if cs.Visibility != css.VisibilityVisible || c.noText || onlySpaces(txt) {
		return
	}
	e := b.entryFor(n, kText, c.doc)
	if e.parent != nil && e.parent != parent && e.pass != b.pass {
		b.touched = append(b.touched, e.parent)
	}
	e.parent = parent
	e.pass = b.pass
	e.collapsible = collapsible
	e.children = nil
	e.data = a11y.Node{ID: e.id, Role: a11y.RoleStaticText, Name: txt, NameFrom: a11y.NameFromContents,
		RowIndex: -1, ColIndex: -1, Bounds: e.data.Bounds}
	if c.editable {
		e.data.States |= a11y.StateEditable
	}
	if c.live != nil {
		e.data.Live = c.liveMode
		e.liveRoot = c.live
	} else {
		e.liveRoot = nil
	}
	e.data.Lang = ""
	b.touched = append(b.touched, e)
	if c.ifc != nil {
		c.ifc.last = e
	}
	*out = append(*out, e)
}

// ---------------------------------------------------------------------------
// node data

// fill computes the data of an included element.
func (b *builder) fill(e *entry, role a11y.Role, cs *css.ComputedStyle, c ctx) {
	n := e.n
	d := c.doc
	old := e.data
	e.data = a11y.Node{ID: e.id, Role: role, Tag: n.LocalName, RowIndex: -1, ColIndex: -1, SelStart: -1, SelEnd: -1,
		Bounds: old.Bounds}
	nd := &e.data
	nd.Name, nd.NameFrom = b.accName(d, n, role)
	nd.Description = b.accDescription(d, n, role, nd.NameFrom)
	if nd.Name == "" {
		nd.Placeholder = placeholder(n)
	} else if nd.NameFrom != a11y.NameFromPlaceholder {
		nd.Placeholder = placeholder(n)
	}
	nd.RoleDescription = collapseAll(n.GetAttr("aria-roledescription"))
	nd.KeyShortcuts = collapseAll(n.GetAttr("aria-keyshortcuts"))
	nd.AccessKey = collapseAll(n.GetAttr("accesskey"))
	if l, ok := n.GetAttribute("lang"); ok {
		nd.Lang = strings.TrimSpace(l)
	}
	if n.IsHTMLElement("input") {
		nd.InputType = n.InputType()
	}
	b.states(e, role, cs, c)
	b.values(e, role)
	b.relations(e)
	b.live(e, role, c)
	if cur := strings.ToLower(strings.TrimSpace(n.GetAttr("aria-current"))); cur != "" && cur != "false" {
		nd.Current = cur
	}
	if hp := strings.ToLower(strings.TrimSpace(n.GetAttr("aria-haspopup"))); hp != "" && hp != "false" {
		if hp == "true" {
			hp = "menu"
		}
		nd.HasPopup = hp
		nd.States |= a11y.StateHasPopup
	} else if role == a11y.RoleComboBox {
		nd.HasPopup = "listbox"
		nd.States |= a11y.StateHasPopup
	}
	if ac := strings.ToLower(strings.TrimSpace(n.GetAttr("aria-autocomplete"))); ac != "" && ac != "none" {
		nd.AutoComplete = ac
		nd.States |= a11y.StateAutocomplete
	}
	if n.IsHTMLElement("input") && n.HasAttribute("list") {
		nd.States |= a11y.StateSupportsAutocompletion
	}
	if role.IsControl() || role == a11y.RoleTextField || role == a11y.RoleComboBox || role == a11y.RoleSlider {
		b.t.controls[e] = true
	}
	b.actions(e, role)
}

func docLang(d *dom.Document) string {
	if de := d.DocumentElement(); de != nil {
		return strings.TrimSpace(de.GetAttr("lang"))
	}
	return ""
}

// isFocusable approximates the HTML focusable area rules.
func isFocusable(n *dom.Node) bool {
	if !n.IsElement() {
		return false
	}
	if v, ok := n.GetAttribute("tabindex"); ok {
		if _, ok := atoi32(v); ok {
			return !n.IsDisabled()
		}
	}
	if n.Namespace == dom.NamespaceHTML {
		switch n.LocalName {
		case "a", "area":
			return n.HasAttribute("href")
		case "button", "select", "textarea":
			return !n.IsDisabled()
		case "input":
			return n.InputType() != "hidden" && !n.IsDisabled()
		case "iframe", "frame":
			return true
		case "summary":
			return n.Parent != nil && n.Parent.IsHTMLElement("details") && firstSummary(n.Parent) == n
		case "audio", "video":
			return n.HasAttribute("controls")
		}
	}
	if n.IsContentEditable() && (n.Parent == nil || !n.Parent.IsContentEditable()) {
		return true
	}
	return false
}

func ariaBool(n *dom.Node, attr string) (val string, ok bool) {
	v, has := n.GetAttribute(attr)
	if !has {
		return "", false
	}
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || v == "undefined" {
		return "", false
	}
	return v, true
}

func (b *builder) states(e *entry, role a11y.Role, cs *css.ComputedStyle, c ctx) {
	n := e.n
	nd := &e.data
	s := a11y.State(0)
	if isFocusable(n) {
		s |= a11y.StateFocusable
	}
	if f := b.env.Focus; f != nil && f == n {
		s |= a11y.StateFocused
		if n.HasState(dom.StateFocusVisible) {
			s |= a11y.StateFocusVisible
		}
	}
	if n.HasState(dom.StateHover) {
		s |= a11y.StateHovered
	}
	disabled := c.disabled
	if n.CanBeDisabled() && n.IsDisabled() {
		disabled = true
		s &^= a11y.StateFocusable // (aria-disabled elements stay focusable, as in Chromium)
	}
	if v, ok := ariaBool(n, "aria-disabled"); ok && v == "true" {
		disabled = true
	}
	if disabled {
		s |= a11y.StateDisabled
	}
	if v, ok := ariaBool(n, "aria-readonly"); ok && v == "true" {
		s |= a11y.StateReadOnly
	}
	if (n.IsHTMLElement("input") && textInput(n.InputType()) || n.IsHTMLElement("textarea")) && n.IsReadOnly() {
		s |= a11y.StateReadOnly // (:read-only also matches checkboxes and buttons)
	}
	if (n.IsHTMLElement("input") || n.IsHTMLElement("select") || n.IsHTMLElement("textarea")) && n.HasAttribute("required") {
		s |= a11y.StateRequired
	}
	if v, ok := ariaBool(n, "aria-required"); ok && v == "true" {
		s |= a11y.StateRequired
	}
	if v, ok := ariaBool(n, "aria-invalid"); ok && v != "false" {
		s |= a11y.StateInvalid
	}
	// checked
	switch role {
	case a11y.RoleCheckBox, a11y.RoleRadio, a11y.RoleSwitch, a11y.RoleMenuItemCheckBox, a11y.RoleMenuItemRadio:
		s |= a11y.StateCheckable
		if n.IsHTMLElement("input") && (n.InputType() == "checkbox" || n.InputType() == "radio") {
			if n.Checked() {
				s |= a11y.StateChecked
			}
			if n.InputType() == "checkbox" && n.Indeterminate() {
				s |= a11y.StateMixed
				s &^= a11y.StateChecked
			}
		} else if v, ok := ariaBool(n, "aria-checked"); ok {
			switch v {
			case "true":
				s |= a11y.StateChecked
			case "mixed":
				if role == a11y.RoleCheckBox || role == a11y.RoleMenuItemCheckBox {
					s |= a11y.StateMixed
				}
			}
		}
	case a11y.RoleOption, a11y.RoleTreeItem:
		if v, ok := ariaBool(n, "aria-checked"); ok {
			s |= a11y.StateCheckable
			if v == "true" {
				s |= a11y.StateChecked
			}
		}
	}
	// pressed
	if role == a11y.RoleButton || role == a11y.RoleToggleButton {
		if v, ok := ariaBool(n, "aria-pressed"); ok {
			s |= a11y.StatePressable
			switch v {
			case "true":
				s |= a11y.StatePressed
			case "mixed":
				s |= a11y.StateMixed
			}
		}
	}
	// expanded
	if v, ok := ariaBool(n, "aria-expanded"); ok {
		if v == "true" {
			s |= a11y.StateExpanded
		} else if v == "false" {
			s |= a11y.StateCollapsed
		}
	} else if role == a11y.RoleDisclosureTriangle {
		if p := n.Parent; p != nil && p.HasAttribute("open") {
			s |= a11y.StateExpanded
		} else {
			s |= a11y.StateCollapsed
		}
	} else if role == a11y.RoleComboBox && n.IsHTMLElement("select") {
		s |= a11y.StateCollapsed
	} else if role == a11y.RoleGroup && n.IsHTMLElement("details") {
		if n.HasAttribute("open") {
			s |= a11y.StateExpanded
		} else {
			s |= a11y.StateCollapsed
		}
	}
	// selected
	switch role {
	case a11y.RoleOption, a11y.RoleTab, a11y.RoleRow, a11y.RoleGridCell, a11y.RoleTreeItem, a11y.RoleColumnHeader,
		a11y.RoleRowHeader:
		if role == a11y.RoleOption || role == a11y.RoleTab || role == a11y.RoleTreeItem {
			s |= a11y.StateSelectable
		}
		if n.IsHTMLElement("option") {
			s |= a11y.StateSelectable
			if n.Selected() {
				s |= a11y.StateSelected
			}
			if p := n.OwnerSelect(); p != nil && p.IsDisabled() {
				s |= a11y.StateDisabled
			}
			if n.IsDisabled() {
				s |= a11y.StateDisabled
			}
		} else if v, ok := ariaBool(n, "aria-selected"); ok {
			s |= a11y.StateSelectable
			if v == "true" {
				s |= a11y.StateSelected
			}
		}
	}
	if role == a11y.RoleListBox || role == a11y.RoleGrid || role == a11y.RoleTree || role == a11y.RoleTreeGrid ||
		role == a11y.RoleTabList {
		if n.IsHTMLElement("select") && n.IsMultipleSelect() {
			s |= a11y.StateMultiselectable
		} else if v, ok := ariaBool(n, "aria-multiselectable"); ok && v == "true" {
			s |= a11y.StateMultiselectable
		}
	}
	// text editing
	switch {
	case n.IsHTMLElement("textarea"):
		s |= a11y.StateMultiline
		if !disabled && s&a11y.StateReadOnly == 0 {
			s |= a11y.StateEditable
		}
	case n.IsHTMLElement("input") && (role == a11y.RoleTextField || role == a11y.RoleSearchBox ||
		role == a11y.RoleComboBox || role == a11y.RoleSpinButton):
		s |= a11y.StateSingleLine
		if !disabled && s&a11y.StateReadOnly == 0 {
			s |= a11y.StateEditable
		}
		if n.InputType() == "password" {
			s |= a11y.StateProtected
		}
	case n.IsContentEditable():
		s |= a11y.StateEditable | a11y.StateRichEditable | a11y.StateMultiline
	}
	if v, ok := ariaBool(n, "aria-multiline"); ok && v == "true" {
		s |= a11y.StateMultiline
		s &^= a11y.StateSingleLine
	}
	if role == a11y.RoleLink {
		s |= a11y.StateLinked
		if n.HasState(dom.StateVisited) {
			s |= a11y.StateVisited
		}
	}
	if v, ok := ariaBool(n, "aria-busy"); ok && v == "true" {
		s |= a11y.StateBusy
	}
	if v, ok := ariaBool(n, "aria-modal"); ok && v == "true" && (role == a11y.RoleDialog || role == a11y.RoleAlertDialog) {
		s |= a11y.StateModal
	} else if (role == a11y.RoleDialog || role == a11y.RoleAlertDialog) && n.IsModal() {
		s |= a11y.StateModal // opened with showModal (Chromium: modal=true)
	}
	if n.HasAttribute("aria-details") {
		s |= a11y.StateHasDetails
	}
	// orientation
	switch strings.ToLower(strings.TrimSpace(n.GetAttr("aria-orientation"))) {
	case "horizontal":
		s |= a11y.StateHorizontal
	case "vertical":
		s |= a11y.StateVertical
	default:
		switch role {
		case a11y.RoleSlider, a11y.RoleSeparator, a11y.RoleTabList, a11y.RoleMenuBar, a11y.RoleToolbar:
			s |= a11y.StateHorizontal
		case a11y.RoleScrollBar, a11y.RoleListBox, a11y.RoleMenu, a11y.RoleTree, a11y.RoleRadioGroup:
			s |= a11y.StateVertical
		}
	}
	if role == a11y.RoleProgressBar && !n.HasAttribute("value") && !n.HasAttribute("aria-valuenow") {
		s |= a11y.StateIndeterminate
	}
	if n.IsHTMLElement("button") || n.IsHTMLElement("input") && (n.InputType() == "submit" || n.InputType() == "image") {
		if n.HasState(dom.StateDefault) { // the default button (:default also matches checked boxes)
			s |= a11y.StateDefault
		}
	}
	nd.States = s
}

func (b *builder) values(e *entry, role a11y.Role) {
	n := e.n
	nd := &e.data
	switch {
	case n.IsHTMLElement("input"):
		switch n.InputType() {
		case "checkbox", "radio", "button", "submit", "reset", "image", "file", "hidden":
		case "password":
			nd.Value = passwordMask(n.Value())
		case "range", "number":
			nd.Value = n.Value()
			nd.HasRange = true
			if v, ok := parseNum(n.Value()); ok {
				nd.ValueNow = v
			}
			if v, ok := parseNum(n.GetAttr("min")); ok {
				nd.ValueMin = v
			} else if n.InputType() == "range" {
				nd.ValueMin = 0
			}
			if v, ok := parseNum(n.GetAttr("max")); ok {
				nd.ValueMax = v
			} else if n.InputType() == "range" {
				nd.ValueMax = 100
			}
			if v, ok := parseNum(n.GetAttr("step")); ok && v > 0 {
				nd.ValueStep = v
			} else {
				nd.ValueStep = 1
			}
		default:
			nd.Value = n.Value()
		}
		if f := b.env.Focus; f == n && (role.IsTextField() || role == a11y.RoleComboBox || role == a11y.RoleSpinButton) {
			nd.SelStart, nd.SelEnd = int32(b.env.FieldSelStart), int32(b.env.FieldSelEnd)
		}
	case n.IsHTMLElement("textarea"):
		nd.Value = n.Value()
		if b.env.Focus == n {
			nd.SelStart, nd.SelEnd = int32(b.env.FieldSelStart), int32(b.env.FieldSelEnd)
		}
	case n.IsHTMLElement("select"):
		var parts []string
		for _, o := range n.SelectedOptions() {
			parts = append(parts, collapseAll(o.OptionText()))
			if len(parts) > 64 {
				break
			}
		}
		nd.Value = strings.Join(parts, ", ")
	case n.IsHTMLElement("progress"):
		nd.HasRange = true
		nd.ValueMax = 1
		if v, ok := parseNum(n.GetAttr("max")); ok && v > 0 {
			nd.ValueMax = v
		}
		if v, ok := parseNum(n.GetAttr("value")); ok {
			nd.ValueNow = min(max(v, 0), nd.ValueMax)
		}
	case n.IsHTMLElement("meter"):
		nd.HasRange = true
		nd.ValueMin, nd.ValueMax = 0, 1
		if v, ok := parseNum(n.GetAttr("min")); ok {
			nd.ValueMin = v
		}
		if v, ok := parseNum(n.GetAttr("max")); ok {
			nd.ValueMax = v
		}
		if v, ok := parseNum(n.GetAttr("value")); ok {
			nd.ValueNow = v
		}
	case n.IsHTMLElement("a") || n.IsHTMLElement("area"):
		if h, ok := n.GetAttribute("href"); ok {
			nd.URL = resolveURL(n, h)
		}
	case n.IsHTMLElement("img"):
		if s, ok := n.GetAttribute("src"); ok {
			nd.URL = resolveURL(n, s)
		}
	}
	switch role {
	case a11y.RoleSlider, a11y.RoleSpinButton, a11y.RoleProgressBar, a11y.RoleScrollBar, a11y.RoleMeter,
		a11y.RoleSeparator:
		if v, ok := parseNum(n.GetAttr("aria-valuenow")); ok {
			nd.HasRange, nd.ValueNow = true, v
		}
		if v, ok := parseNum(n.GetAttr("aria-valuemin")); ok {
			nd.HasRange, nd.ValueMin = true, v
		} else if nd.HasRange && !n.IsHTMLElement("input") && !n.IsHTMLElement("meter") && !n.IsHTMLElement("progress") {
			nd.ValueMin = 0
		}
		if v, ok := parseNum(n.GetAttr("aria-valuemax")); ok {
			nd.HasRange, nd.ValueMax = true, v
		} else if nd.HasRange && !n.IsHTMLElement("input") && !n.IsHTMLElement("meter") && !n.IsHTMLElement("progress") {
			nd.ValueMax = 100
		}
		if vt := collapseAll(n.GetAttr("aria-valuetext")); vt != "" {
			nd.Value = vt
		}
	case a11y.RoleTextField, a11y.RoleSearchBox, a11y.RoleComboBox:
		if !n.IsHTMLElement("input") && !n.IsHTMLElement("textarea") && !n.IsHTMLElement("select") {
			if n.IsContentEditable() {
				nd.Value = ""
			} else {
				nd.Value = collapseAll(n.TextContent())
			}
		}
	case a11y.RoleHeading:
		if v, ok := atoi32(n.GetAttr("aria-level")); ok && v >= 1 && v <= 1000 {
			nd.Level = v
		} else if n.Namespace == dom.NamespaceHTML && len(n.LocalName) == 2 && n.LocalName[0] == 'h' &&
			n.LocalName[1] >= '1' && n.LocalName[1] <= '6' {
			nd.Level = int32(n.LocalName[1] - '0')
		} else {
			nd.Level = 2
		}
	case a11y.RoleTreeItem, a11y.RoleRow, a11y.RoleListItem:
		if v, ok := atoi32(n.GetAttr("aria-level")); ok && v >= 1 && v <= 1000 {
			nd.Level = v
		}
	case a11y.RoleTable, a11y.RoleGrid, a11y.RoleTreeGrid, a11y.RoleLayoutTable:
		if n.IsHTMLElement("table") {
			nd.RowCount, nd.ColCount = tableSize(n)
		}
	case a11y.RoleCell, a11y.RoleGridCell, a11y.RoleColumnHeader, a11y.RoleRowHeader, a11y.RoleLayoutTableCell:
		if n.IsHTMLElement("td") || n.IsHTMLElement("th") {
			nd.RowIndex, nd.ColIndex, nd.RowSpan, nd.ColSpan = b.cellPos(n)
		}
	}
	if role == a11y.RoleRow && n.IsHTMLElement("tr") {
		if t := b.tableOf(n); t != nil {
			nd.RowIndex = b.rowIndex(t, n)
		}
	}
	// position in set
	if v, ok := atoi32(n.GetAttr("aria-posinset")); ok && v > 0 {
		nd.PosInSet = v
	}
	if v, ok := atoi32(n.GetAttr("aria-setsize")); ok && (v > 0 || v == -1) {
		nd.SetSize = v
	}
	if nd.PosInSet == 0 {
		switch role {
		case a11y.RoleListItem, a11y.RoleOption, a11y.RoleTab, a11y.RoleTreeItem, a11y.RoleRadio, a11y.RoleMenuItem,
			a11y.RoleMenuItemCheckBox, a11y.RoleMenuItemRadio:
			nd.PosInSet, nd.SetSize = b.posInSet(n, role)
		}
	}
}

func (b *builder) cellPos(cell *dom.Node) (row, col, rs, cs int32) {
	t := b.tableOf(cell)
	row, col, rs, cs = cellPosition(cell, nil)
	if t != nil && cell.Parent != nil {
		row = b.rowIndex(t, cell.Parent)
		col = b.colIndex(cell.Parent, cell)
	}
	return
}

// colIndex is the column of cell in its row tr (colspans of the cells
// before it counted), cached per row like rowIndex.
func (b *builder) colIndex(tr, cell *dom.Node) int32 {
	if b.colIdx == nil {
		b.colIdx = map[*dom.Node]int32{}
	}
	if v, ok := b.colIdx[cell]; ok {
		return v
	}
	c := int32(0)
	for _, x := range rowCells(tr) {
		b.colIdx[x] = c
		s := int32(1)
		if v, ok := atoi32(x.GetAttr("colspan")); ok && v > 1 && v < 1000 {
			s = v
		}
		c += s
	}
	if v, ok := b.colIdx[cell]; ok {
		return v
	}
	return -1
}

func (b *builder) rowIndex(t, tr *dom.Node) int32 {
	if b.rowIdx == nil {
		b.rowIdx = map[*dom.Node]int32{}
	}
	if v, ok := b.rowIdx[tr]; ok {
		return v
	}
	for i, r := range tableRows(t, 65535) {
		b.rowIdx[r] = int32(i)
	}
	if v, ok := b.rowIdx[tr]; ok {
		return v
	}
	return -1
}

// posInSet counts same-role siblings (Chromium computes posinset/setsize
// for list items, options, tabs, radios of a group, ...), cached per
// builder pass so large lists and groups scale linearly instead of
// quadratically.
func (b *builder) posInSet(n *dom.Node, role a11y.Role) (pos, size int32) {
	p := n.Parent
	if p == nil {
		return 0, 0
	}
	if b.posCache == nil {
		b.posCache = map[posKey][2]int32{}
	}
	if v, ok := b.posCache[posKey{n, role}]; ok {
		return v[0], v[1]
	}
	if role == a11y.RoleRadio && n.IsHTMLElement("input") {
		grp := n.RadioGroup()
		if len(grp) > 10000 {
			for _, r := range grp {
				b.posCache[posKey{r, role}] = [2]int32{}
			}
			return 0, 0
		}
		sz := int32(len(grp))
		for i, r := range grp {
			b.posCache[posKey{r, role}] = [2]int32{int32(i + 1), sz}
		}
		v := b.posCache[posKey{n, role}]
		return v[0], v[1]
	}
	if role == a11y.RoleOption && n.IsHTMLElement("option") {
		if s := n.OwnerSelect(); s != nil {
			opts := s.Options()
			limit := len(opts)
			if limit > 100001 {
				limit = 100001
			}
			sz := int32(limit)
			for i := 0; i < limit; i++ {
				b.posCache[posKey{opts[i], role}] = [2]int32{int32(i + 1), sz}
			}
			for i := limit; i < len(opts); i++ {
				b.posCache[posKey{opts[i], role}] = [2]int32{0, sz}
			}
			v := b.posCache[posKey{n, role}]
			return v[0], v[1]
		}
	}
	if b.posOverflow[p] {
		return 0, 0
	}
	var matched []*dom.Node
	fallbackUsed := false
	cnt := 0
	for c := p.FirstChild; c != nil; c = c.NextSibling {
		if cnt++; cnt > 100000 {
			if b.posOverflow == nil {
				b.posOverflow = map[*dom.Node]bool{}
			}
			b.posOverflow[p] = true
			return 0, 0
		}
		if !c.IsElement() {
			continue
		}
		if b.roleForName(nil, c) != role {
			if !(c.LocalName == n.LocalName && c.Namespace == n.Namespace && !c.HasAttribute("role")) {
				continue
			}
			fallbackUsed = true
		}
		if strings.EqualFold(c.GetAttr("aria-hidden"), "true") {
			continue
		}
		matched = append(matched, c)
	}
	size = int32(len(matched))
	for i, c := range matched {
		// Cache every sibling whose query produces the same sibling set:
		// either no tag-fallback matched, or c shares n's tag and namespace.
		if !fallbackUsed || (c.LocalName == n.LocalName && c.Namespace == n.Namespace) {
			b.posCache[posKey{c, role}] = [2]int32{int32(i + 1), size}
		}
		if c == n {
			pos = int32(i + 1)
		}
	}
	return pos, size
}

func resolveURL(n *dom.Node, ref string) string {
	ref = strings.TrimSpace(ref)
	if len(ref) > 8192 {
		return ""
	}
	if n.OwnerDocument == nil {
		return ref
	}
	base := n.OwnerDocument.BaseURL()
	if base == nil {
		return ref
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(u).String()
}

func (b *builder) relations(e *entry) {
	n := e.n
	e.labelledBy = idrefs(n, "aria-labelledby")
	e.describedBy = idrefs(n, "aria-describedby")
	e.controls = idrefs(n, "aria-controls")
	e.flowTo = idrefs(n, "aria-flowto")
	e.details = idrefs(n, "aria-details")
	e.errMsg = idrefs(n, "aria-errormessage")
	e.owns = idrefs(n, "aria-owns")
	e.labelFor = nil
	if n.IsHTMLElement("label") {
		e.labelFor = labelControl(n)
	}
	if len(e.labelledBy) == 0 && isLabelable(n) {
		e.labelledBy = append([]*dom.Node(nil), b.labelsOf(n)...)
	}
	if len(e.labelledBy) == 0 && n.IsHTMLElement("fieldset") {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("legend") {
				e.labelledBy = []*dom.Node{c}
				break
			}
		}
	}
}

// live computes the live region state.
func (b *builder) live(e *entry, role a11y.Role, c ctx) {
	n := e.n
	nd := &e.data
	mode := ""
	switch role {
	case a11y.RoleAlert:
		mode = "assertive"
	case a11y.RoleStatus, a11y.RoleLog:
		mode = "polite"
	case a11y.RoleMarquee, a11y.RoleTimer:
		mode = "off"
	}
	if v, ok := n.GetAttribute("aria-live"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "polite", "assertive", "off":
			mode = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if mode != "" && mode != "off" {
		e.liveRoot = e
		nd.Live = mode
		nd.LiveRelevant = strings.ToLower(collapseAll(n.GetAttr("aria-relevant")))
		if nd.LiveRelevant == "" {
			nd.LiveRelevant = "additions text"
		}
		v, ok := ariaBool(n, "aria-atomic")
		e.liveAtomic = ok && v == "true" || !ok && (role == a11y.RoleAlert || role == a11y.RoleStatus)
		if e.liveAtomic {
			nd.States |= a11y.StateAtomic
		}
		return
	}
	if mode == "off" {
		e.liveRoot = nil
		return
	}
	if c.live != nil {
		e.liveRoot = c.live
		nd.Live = c.liveMode
		nd.LiveRelevant = c.relevant
	} else {
		e.liveRoot = nil
	}
}

func (b *builder) actions(e *entry, role a11y.Role) {
	n := e.n
	nd := &e.data
	a := a11y.ActScrollIntoView
	if nd.States.Has(a11y.StateFocusable) {
		a |= a11y.ActFocus
	}
	if nd.States.Has(a11y.StateDisabled) {
		nd.Actions = a
		return
	}
	switch {
	case role.IsControl() || role == a11y.RoleLink || role == a11y.RoleDisclosureTriangle:
		a |= a11y.ActDefault
	case nd.States.Has(a11y.StateFocusable) || n.HasAttribute("onclick"):
		a |= a11y.ActDefault
	}
	if nd.States.Has(a11y.StateEditable) && (role.IsTextField() || role == a11y.RoleComboBox || role == a11y.RoleSpinButton) {
		a |= a11y.ActSetValue
	}
	if nd.HasRange && (role == a11y.RoleSlider || role == a11y.RoleSpinButton || role == a11y.RoleScrollBar) {
		a |= a11y.ActIncrement | a11y.ActSetValue
	}
	if nd.States.Has(a11y.StateExpanded) || nd.States.Has(a11y.StateCollapsed) {
		a |= a11y.ActExpand
	}
	if nd.States.Has(a11y.StateSelectable) {
		a |= a11y.ActSelect
	}
	nd.Actions = a
}

// styleSig hashes the style properties that decide exposure.
func styleSig(cs *css.ComputedStyle) uint64 {
	return uint64(cs.Display.Outer) | uint64(cs.Display.Inner)<<8 | boolBit(cs.Display.ListItem)<<16 |
		uint64(cs.Visibility)<<20 | uint64(cs.ContentVisibility)<<24 | uint64(cs.WhiteSpaceCollapse)<<28 |
		uint64(cs.TextTransform)<<32
}

func boolBit(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// incremental

// collectStyleChanges finds elements whose exposure-relevant style
// changed since the last Update (style.Resolver change log).
func (b *builder) collectStyleChanges() {
	t := b.t
	for _, d := range t.knownDocs() {
		tr := t.docs[d.Doc]
		if tr == nil || d.Res == nil {
			continue
		}
		if d.Doc.UnrecordedVersion() != tr.unrec {
			t.valDirt = true
			tr.unrec = d.Doc.UnrecordedVersion()
		}
		ep := d.Res.ChangeEpoch()
		if ep == tr.epoch {
			continue
		}
		since := tr.epoch
		tr.epoch = ep
		visits := 0
		var walk func(n *dom.Node, depth int)
		walk = func(n *dom.Node, depth int) {
			if depth > b.t.opts.MaxDepth || visits > 200000 {
				t.full = true
				return
			}
			visits++
			if n.IsElement() {
				if !d.Res.SubtreeChangedSince(n, since) {
					return
				}
				cs := d.Res.Style(n)
				var sig uint64
				if cs != nil {
					sig = styleSig(cs)
				}
				if old, ok := t.sigs[n]; !ok || old != sig {
					if ok || cs == nil || cs.Display.Outer != css.DisplayOuterNone {
						t.dirty[n] = true
					}
					if !ok {
						return // a newly rendered subtree: rebuilt as a whole
					}
				}
			}
			for ch := range dom.FlatTreeChildren(n) {
				if ch.IsElement() {
					walk(ch, depth+1)
				}
			}
		}
		if de := d.Doc.DocumentElement(); de != nil {
			walk(de, 0)
		}
	}
}

func (t *Tree) knownDocs() []*Doc {
	var out []*Doc
	seen := map[*Doc]bool{}
	for _, e := range t.byNode {
		if e.k == kDoc && !seen[e.doc] {
			seen[e.doc] = true
			out = append(out, e.doc)
		}
	}
	return out
}

// rebuildDirty rebuilds the subtrees around dirty DOM nodes.
func (b *builder) rebuildDirty() []*entry {
	t := b.t
	if len(t.dirty) == 0 {
		return nil
	}
	roots := map[*entry]bool{}
	for n := range t.dirty {
		if !n.IsConnected() {
			// removed: its old parent was dirtied by the childList record
			delete(t.dirty, n)
			continue
		}
		r := t.rebuildRootFor(n)
		if r != nil {
			roots[r] = true
		}
		delete(t.dirty, n)
	}
	// drop roots inside other roots
	var list []*entry
	for r := range roots {
		inner := false
		for p, i := r.parent, 0; p != nil && i < 4096; p, i = p.parent, i+1 {
			if roots[p] {
				inner = true
				break
			}
		}
		if !inner {
			list = append(list, r)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	var done []*entry
	for i, r := range list {
		if b.budget <= 0 {
			// leftovers for the next Update
			for _, x := range list[i:] {
				if x.n != nil {
					t.dirty[x.n] = true
				}
			}
			break
		}
		if r.k == kDoc && r == t.root {
			b.rebuild(r)
		} else {
			b.rebuild(r)
		}
		done = append(done, r)
	}
	return done
}

// rebuildRootFor returns the entry to rebuild for a change at n: the
// nearest included ancestor-or-self that starts its own inline
// formatting context.
func (t *Tree) rebuildRootFor(n *dom.Node) *entry {
	for p, i := n, 0; p != nil && i < 4096; i++ {
		if e := t.byNode[p]; e != nil && (e.k == kElem || e.k == kDoc) && (e.block || e.k == kDoc) {
			return e
		}
		if p.Parent == nil {
			// shadow root or document
			if p.Type == dom.DocumentNode {
				if e := t.byNode[p]; e != nil {
					return e
				}
				return nil
			}
			if host := p.FlatTreeParent(); host != nil {
				p = host
				continue
			}
			return nil
		}
		if fp := p.FlatTreeParent(); fp != nil {
			p = fp
		} else {
			p = p.Parent
		}
	}
	return t.root
}

// refreshStates recomputes the data (not the children) of elements whose
// state or value may have changed.
func (b *builder) refreshStates() {
	t := b.t
	if t.valDirt {
		t.valDirt = false
		for e := range t.controls {
			if e.n != nil && e.n.IsConnected() {
				t.stateDy[e.n] = true
			} else {
				delete(t.controls, e)
			}
		}
	}
	for n := range t.stateDy {
		delete(t.stateDy, n)
		e := t.byNode[n]
		if e == nil || e.k != kElem || e.pass == b.pass || !n.IsConnected() {
			continue
		}
		c := b.ctxFor(e)
		cs := b.style(e.doc, n)
		role, mode := b.classify(n, cs, c)
		if mode != 1 || role != e.data.Role {
			if r := t.rebuildRootFor(n); r != nil {
				b.rebuild(r)
			}
			continue
		}
		kids := e.children
		b.fill(e, role, cs, c)
		e.children = kids
		e.pass = b.pass
		b.touched = append(b.touched, e)
		// a <select>'s options follow its value
		if n.IsHTMLElement("select") {
			for _, k := range kids {
				if k.k == kPopup {
					for _, o := range k.children {
						t.stateDy[o.n] = true
					}
				} else if k.n != nil {
					t.stateDy[k.n] = true
				}
			}
			b.refreshOptions(e)
		}
	}
}

func (b *builder) refreshOptions(sel *entry) {
	var rec func(e *entry, d int)
	rec = func(e *entry, d int) {
		if d > 4 {
			return
		}
		for _, k := range e.children {
			if k.k == kElem && k.n.IsHTMLElement("option") && k.pass != b.pass {
				c := b.ctxFor(k)
				cs := b.style(k.doc, k.n)
				b.fill(k, a11y.RoleOption, cs, c)
				k.pass = b.pass
				b.touched = append(b.touched, k)
			}
			rec(k, d+1)
		}
	}
	rec(sel, 0)
	delete(b.t.stateDy, sel.n)
}

// refreshBounds updates the bounds of nodes whose document was laid out
// again.
func (b *builder) refreshBounds(u *a11y.Update) {
	t := b.t
	for _, d := range t.knownDocs() {
		tr := t.docs[d.Doc]
		if tr == nil {
			tr = &docTrack{}
			t.docs[d.Doc] = tr
		}
		all := tr.layoutGen != d.LayoutGen || tr.boundsAll
		tr.layoutGen = d.LayoutGen
		tr.boundsAll = false
		if d.Layout == nil {
			continue
		}
		for _, e := range t.byID {
			if e.doc != d {
				continue
			}
			if !all && e.pass != b.pass {
				continue
			}
			r := b.boundsOf(e)
			if r != e.data.Bounds {
				e.data.Bounds = r
				if e.pass != b.pass {
					e.pass = b.pass
					b.touched = append(b.touched, e)
				}
			}
		}
	}
}

func (b *builder) boundsOf(e *entry) geom.Rect {
	d := e.doc
	if d == nil || d.Layout == nil {
		return geom.Rect{}
	}
	var n *dom.Node
	switch e.k {
	case kElem, kText:
		n = e.n
	case kMarker, kPopup:
		n = e.n
	case kDoc:
		w, h := d.Layout.DocumentSize()
		return geom.Rect{Min: d.Offset, Max: geom.Pt(d.Offset.X+w, d.Offset.Y+h)}
	}
	r, ok := d.Layout.BorderBox(n)
	if !ok {
		// display:contents and other boxless elements: union of children
		var u geom.Rect
		for _, c := range e.children {
			if c.data.Bounds.Empty() {
				continue
			}
			if u.Empty() {
				u = c.data.Bounds
			} else {
				u = u.Union(c.data.Bounds)
			}
		}
		return u
	}
	return r.Translate(d.Offset.X, d.Offset.Y)
}

// collectRemoved finds entries that left the tree in this pass.
func (t *Tree) collectRemoved(b *builder) {
	for e := range b.oldSubtree {
		if e.pass == b.pass {
			continue
		}
		t.pending = append(t.pending, e)
	}
}

// publish turns touched entries into the update.
func (t *Tree) publish(b *builder, u *a11y.Update, rebuilt []*entry) {
	// removals
	for _, e := range t.pending {
		if t.byID[e.id] != e {
			continue
		}
		if e.sent {
			u.Removed = append(u.Removed, e.id)
			if e.parent != nil && e.parent.pass == b.pass {
				// children-changed is reported from the parent's diff
			}
		}
		delete(t.byID, e.id)
		if e.k == kElem || e.k == kText || e.k == kDoc {
			if t.byNode[e.n] == e {
				delete(t.byNode, e.n)
			}
			delete(t.sigs, e.n)
		} else {
			delete(t.synth, synthKey{e.n, e.k})
		}
		delete(t.controls, e)
		t.count--
	}
	t.pending = t.pending[:0]
	seen := map[*entry]bool{}
	var live []*entry
	for _, e := range b.touched {
		if seen[e] || t.byID[e.id] != e {
			continue
		}
		seen[e] = true
		nd := e.data
		if e.parent != nil {
			nd.Parent = e.parent.id
		} else {
			nd.Parent = 0
		}
		nd.Children = make([]a11y.NodeID, 0, len(e.children))
		for _, c := range e.children {
			if c.parent == e && t.byID[c.id] == c {
				nd.Children = append(nd.Children, c.id)
			}
		}
		nd.LabelledBy = t.ids(e.labelledBy)
		nd.DescribedBy = t.ids(e.describedBy)
		nd.Controls = t.ids(e.controls)
		nd.FlowTo = t.ids(e.flowTo)
		nd.Details = t.ids(e.details)
		nd.ErrorMessage = t.ids(e.errMsg)
		nd.Owns = t.ids(e.owns)
		if e.labelFor != nil {
			nd.LabelFor = t.ids([]*dom.Node{e.labelFor})
		}
		// a rebuild refilled e.data without the tree links
		e.data.Parent, e.data.Children = nd.Parent, nd.Children
		if e.sent && reflect.DeepEqual(nd, e.pub) {
			continue
		}
		if !u.Reset {
			t.events(e, &nd, u)
			if e.liveRoot != nil && e.liveRoot != e || e.liveRoot == e && e.sent {
				live = append(live, e)
			}
			if !e.sent && (nd.Role == a11y.RoleAlert || nd.Role == a11y.RoleAlertDialog) {
				u.Events = append(u.Events, a11y.Event{Kind: a11y.EventAlert, Node: e.id})
			}
		}
		e.pub = nd
		e.sent = true
		u.Nodes = append(u.Nodes, nd)
	}
	t.liveEvents(live, u)
}

func (t *Tree) ids(ns []*dom.Node) []a11y.NodeID {
	if len(ns) == 0 {
		return nil
	}
	var out []a11y.NodeID
	for _, n := range ns {
		if e := t.byNode[n]; e != nil {
			out = append(out, e.id)
		}
	}
	return out
}

// interesting state bits reported as state-changed events
const eventStates = a11y.StateChecked | a11y.StateMixed | a11y.StatePressed | a11y.StateExpanded |
	a11y.StateCollapsed | a11y.StateSelected | a11y.StateDisabled | a11y.StateReadOnly | a11y.StateRequired |
	a11y.StateInvalid | a11y.StateBusy | a11y.StateVisited | a11y.StateModal | a11y.StateEditable |
	a11y.StateFocusable | a11y.StateIndeterminate | a11y.StateHasPopup

// events derives events from the difference between the last published
// data and nd.
func (t *Tree) events(e *entry, nd *a11y.Node, u *a11y.Update) {
	if !e.sent {
		return // new node: reported by its parent's children-changed
	}
	old := &e.pub
	if old.Role != nd.Role {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventRoleChanged, Node: e.id})
	}
	if nd.Role == a11y.RoleStaticText {
		if old.Name != nd.Name {
			textDiff(e.id, old.Name, nd.Name, u)
		}
	} else if old.Name != nd.Name {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventNameChanged, Node: e.id})
	}
	if old.Description != nd.Description {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventDescriptionChanged, Node: e.id})
	}
	if old.Value != nd.Value || old.ValueNow != nd.ValueNow {
		if nd.Role.IsTextField() || nd.Role == a11y.RoleSpinButton || nd.Role == a11y.RoleComboBox &&
			nd.States.Has(a11y.StateEditable) {
			textDiff(e.id, old.Value, nd.Value, u)
		}
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventValueChanged, Node: e.id})
	}
	if old.SelStart != nd.SelStart || old.SelEnd != nd.SelEnd {
		if nd.SelStart >= 0 && (nd.SelStart != nd.SelEnd || old.SelStart != old.SelEnd) {
			u.Events = append(u.Events, a11y.Event{Kind: a11y.EventTextSelectionChanged, Node: e.id})
		}
	}
	if x := (old.States ^ nd.States) & eventStates; x != 0 {
		for bit := a11y.State(1); bit != 0 && bit <= x; bit <<= 1 {
			if x&bit != 0 {
				u.Events = append(u.Events, a11y.Event{Kind: a11y.EventStateChanged, Node: e.id, State: bit,
					On: nd.States&bit != 0})
				if bit == a11y.StateSelected && e.parent != nil {
					u.Events = append(u.Events, a11y.Event{Kind: a11y.EventSelectedChildrenChanged, Node: e.parent.id})
				}
			}
		}
	}
	// children
	if !reflect.DeepEqual(old.Children, nd.Children) {
		oldSet := make(map[a11y.NodeID]int, len(old.Children))
		for i, c := range old.Children {
			oldSet[c] = i
		}
		newSet := make(map[a11y.NodeID]bool, len(nd.Children))
		for _, c := range nd.Children {
			newSet[c] = true
		}
		for i, c := range old.Children {
			if !newSet[c] {
				u.Events = append(u.Events, a11y.Event{Kind: a11y.EventChildrenChanged, Node: e.id, Child: c, Index: i})
			}
		}
		for i, c := range nd.Children {
			if _, ok := oldSet[c]; !ok {
				u.Events = append(u.Events, a11y.Event{Kind: a11y.EventChildrenChanged, Node: e.id, Child: c, Index: i, On: true})
			}
		}
	}
}

// textDiff emits removal/insertion events for a text change (common
// prefix and suffix kept).
func textDiff(id a11y.NodeID, a, b string, u *a11y.Update) {
	ra, rb := []rune(a), []rune(b)
	p := 0
	for p < len(ra) && p < len(rb) && ra[p] == rb[p] {
		p++
	}
	s := 0
	for s < len(ra)-p && s < len(rb)-p && ra[len(ra)-1-s] == rb[len(rb)-1-s] {
		s++
	}
	if del := ra[p : len(ra)-s]; len(del) > 0 {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventTextRemoved, Node: id, Offset: p, Text: string(del)})
	}
	if ins := rb[p : len(rb)-s]; len(ins) > 0 {
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventTextInserted, Node: id, Offset: p, Text: string(ins)})
	}
}

// liveEvents reports live region changes: text added inside a live
// region (or its whole text when atomic).
func (t *Tree) liveEvents(changed []*entry, u *a11y.Update) {
	if len(changed) == 0 {
		return
	}
	type acc struct {
		parts []string
	}
	regions := map[*entry]*acc{}
	var order []*entry
	set := make(map[*entry]bool, len(changed))
	for _, e := range changed {
		set[e] = true
	}
	for _, e := range changed {
		r := e.liveRoot
		if r == nil || t.byID[r.id] != r || r.data.Live == "" || r.data.Live == "off" ||
			r.data.States.Has(a11y.StateBusy) {
			continue
		}
		a := regions[r]
		if a == nil {
			a = &acc{}
			regions[r] = a
			order = append(order, r)
		}
		if r.liveAtomic || e == r {
			continue
		}
		covered := false
		for p, i := e.parent, 0; p != nil && p != r && i < 256; p, i = p.parent, i+1 {
			if set[p] {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		if e.k == kText && !strings.Contains(r.data.LiveRelevant, "text") && !strings.Contains(r.data.LiveRelevant, "all") &&
			e.sent && e.pub.Name != "" {
			continue
		}
		if s := subtreeText(e, 0); s != "" && len(a.parts) < 64 {
			a.parts = append(a.parts, s)
		}
	}
	for _, r := range order {
		a := regions[r]
		txt := strings.Join(a.parts, " ")
		if r.liveAtomic {
			txt = subtreeText(r, 0)
		}
		txt = collapseAll(txt)
		if txt == "" {
			continue
		}
		u.Events = append(u.Events, a11y.Event{Kind: a11y.EventLiveRegionChanged, Node: r.id, Text: clampName(txt),
			Str: r.data.Live})
	}
}

func subtreeText(e *entry, d int) string {
	if d > 64 {
		return ""
	}
	switch e.data.Role {
	case a11y.RoleStaticText:
		return e.data.Name
	case a11y.RoleLineBreak:
		return " "
	}
	if len(e.children) == 0 {
		return e.data.Name
	}
	var sb strings.Builder
	for _, c := range e.children {
		sb.WriteString(subtreeText(c, d+1))
		if sb.Len() > nameMaxBytes {
			break
		}
	}
	return sb.String()
}
