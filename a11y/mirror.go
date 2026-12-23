package a11y

import (
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"browser/internal/geom"
)

// Limits on what a Mirror accepts (a page controls the size of its tree).
const (
	MaxNodes     = 400000 // nodes per tree; further new nodes are dropped
	MaxChildren  = 100000 // children kept per node
	MaxTextBytes = 1 << 20
)

// DocState is the document-level state of a tree.
type DocState struct {
	Root             NodeID
	Focus            NodeID
	Caret            Position
	SelAnchor        Position
	SelFocus         Position
	ScrollX, ScrollY float64
	Scale            float64
	ViewW, ViewH     float64
	Title, URL       string
	Loading          bool
}

// Mirror is a published copy of one accessibility tree, safe for
// concurrent readers (platform bridges) while its source applies updates.
// Nodes returned by Node are copies whose slices must not be modified.
type Mirror struct {
	id  TreeID
	hub *Hub

	mu      sync.RWMutex
	nodes   map[NodeID]*Node
	doc     DocState
	originX float64 // window device px of the tree's viewport origin
	originY float64
	clip    geom.Rect // window device px the tree is visible in (empty: unknown)
	gen     uint64

	handler atomic.Pointer[handlerBox]
}

type handlerBox struct {
	h Handler
	q TextQuerier
}

// ID returns the tree's id.
func (m *Mirror) ID() TreeID { return m.id }

// SetHandler sets the action handler (and optional text querier) of the
// tree's source.
func (m *Mirror) SetHandler(h Handler, q TextQuerier) {
	m.handler.Store(&handlerBox{h, q})
}

// Do forwards an action to the source; false if there is no handler or
// it refused.
func (m *Mirror) Do(a Action) bool {
	b := m.handler.Load()
	if b == nil || b.h == nil {
		return false
	}
	return b.h.Do(a)
}

// Querier returns the tree's text querier (nil if none).
func (m *Mirror) Querier() TextQuerier {
	b := m.handler.Load()
	if b == nil {
		return nil
	}
	return b.q
}

// SetOrigin sets where the tree's viewport is in the window (device px)
// and the window rectangle it is visible in.
func (m *Mirror) SetOrigin(x, y float64, clip geom.Rect) {
	m.mu.Lock()
	m.originX, m.originY, m.clip = x, y, clip
	m.mu.Unlock()
}

// Generation increases with every applied update.
func (m *Mirror) Generation() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.gen
}

// Apply publishes an update and then delivers its events to the hub's
// subscribers (on the calling goroutine). Malformed updates are applied
// best-effort: unknown children are skipped by readers, oversized data
// is truncated, and nothing panics.
func (m *Mirror) Apply(u *Update) {
	if u == nil {
		return
	}
	var grafts []graft
	m.mu.Lock()
	if u.Reset || m.nodes == nil {
		for _, n := range m.nodes {
			if n.ChildTree != 0 {
				grafts = append(grafts, graft{child: n.ChildTree})
			}
		}
		m.nodes = make(map[NodeID]*Node, len(u.Nodes))
	}
	for _, id := range u.Removed {
		m.removeLocked(id, &grafts, 0)
	}
	for i := range u.Nodes {
		src := &u.Nodes[i]
		if src.ID == 0 {
			continue
		}
		old := m.nodes[src.ID]
		if old == nil && len(m.nodes) >= MaxNodes {
			continue
		}
		n := new(Node)
		*n = *src
		if len(n.Children) > MaxChildren {
			n.Children = n.Children[:MaxChildren]
		}
		if len(n.Name) > MaxTextBytes {
			n.Name = clipUTF8(n.Name, MaxTextBytes)
		}
		if len(n.Value) > MaxTextBytes {
			n.Value = clipUTF8(n.Value, MaxTextBytes)
		}
		if old != nil && old.ChildTree != 0 && old.ChildTree != n.ChildTree {
			grafts = append(grafts, graft{child: old.ChildTree})
		}
		if n.ChildTree != 0 {
			grafts = append(grafts, graft{child: n.ChildTree, host: NodeRef{m.id, n.ID}})
		}
		m.nodes[n.ID] = n
	}
	if u.Root != 0 || u.Reset {
		m.doc.Root = u.Root // (a reset without a root has none)
	}
	m.doc.Focus = u.Focus
	m.doc.Caret = u.Caret
	m.doc.SelAnchor, m.doc.SelFocus = u.SelAnchor, u.SelFocus
	m.doc.ScrollX, m.doc.ScrollY = u.ScrollX, u.ScrollY
	if u.Scale > 0 {
		m.doc.Scale = u.Scale
	}
	m.doc.ViewW, m.doc.ViewH = u.ViewW, u.ViewH
	m.doc.Title, m.doc.URL, m.doc.Loading = u.Title, u.URL, u.Loading
	m.gen++
	m.mu.Unlock()
	if h := m.hub; h != nil {
		// ungrafts first: a child tree moved to another node of this
		// update keeps its new host whatever the order of the nodes
		for _, g := range grafts {
			if g.host.Tree == 0 {
				h.setHost(g.child, g.host, m.id)
			}
		}
		for _, g := range grafts {
			if g.host.Tree != 0 {
				h.setHost(g.child, g.host, m.id)
			}
		}
		if len(u.Events) > 0 {
			h.deliver(m.id, u.Events)
		}
	}
}

// clipUTF8 cuts s to at most n bytes at a rune boundary.
func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type graft struct {
	child TreeID
	host  NodeRef // zero: ungraft
}

func (m *Mirror) removeLocked(id NodeID, grafts *[]graft, depth int) {
	n := m.nodes[id]
	if n == nil {
		return
	}
	delete(m.nodes, id)
	if n.ChildTree != 0 {
		*grafts = append(*grafts, graft{child: n.ChildTree})
	}
	if depth > 4096 {
		return // pathological depth: the rest stays unreachable
	}
	for _, c := range n.Children {
		if cn := m.nodes[c]; cn != nil && cn.Parent == id {
			m.removeLocked(c, grafts, depth+1)
		}
	}
}

// Node returns a copy of the node.
func (m *Mirror) Node(id NodeID) (Node, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := m.nodes[id]
	if n == nil {
		return Node{}, false
	}
	return *n, true
}

// Has reports whether the node exists.
func (m *Mirror) Has(id NodeID) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.nodes[id] != nil
}

// Len returns the number of nodes.
func (m *Mirror) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.nodes)
}

// Doc returns the document state.
func (m *Mirror) Doc() DocState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.doc
}

// Children returns the existing children of id (dangling ids dropped).
func (m *Mirror) Children(id NodeID) []NodeID {
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := m.nodes[id]
	if n == nil {
		return nil
	}
	out := make([]NodeID, 0, len(n.Children))
	for _, c := range n.Children {
		if m.nodes[c] != nil {
			out = append(out, c)
		}
	}
	return out
}

// Read runs fn with a consistent read-only view of the tree.
func (m *Mirror) Read(fn func(v View)) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	fn(View{m})
}

// View is a read-only view of a Mirror inside Read.
type View struct{ m *Mirror }

// Node returns the node (nil if unknown). It must not be modified or
// kept after Read returns.
func (v View) Node(id NodeID) *Node { return v.m.nodes[id] }

// Doc returns the document state.
func (v View) Doc() DocState { return v.m.doc }

// ToWindow maps a rectangle in tree coordinates to window device pixels
// (Mirror.ToWindow inside Read, which must not lock the mirror again).
func (v View) ToWindow(r geom.Rect) geom.Rect { return v.m.toWindowLocked(r) }

// FromWindow maps a window device-pixel point to tree coordinates.
func (v View) FromWindow(x, y float64) (float64, float64) { return v.m.fromWindowLocked(x, y) }

// Clip returns the window rectangle the tree is shown in.
func (v View) Clip() geom.Rect { return v.m.clip }

// Generation returns the tree's update counter.
func (v View) Generation() uint64 { return v.m.gen }

// ToWindow maps a rectangle in tree coordinates to window device pixels.
func (m *Mirror) ToWindow(r geom.Rect) geom.Rect {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.toWindowLocked(r)
}

func (m *Mirror) toWindowLocked(r geom.Rect) geom.Rect {
	s := m.doc.Scale
	if s <= 0 {
		s = 1
	}
	return geom.Rect{
		Min: geom.Pt(m.originX+(r.Min.X-m.doc.ScrollX)*s, m.originY+(r.Min.Y-m.doc.ScrollY)*s),
		Max: geom.Pt(m.originX+(r.Max.X-m.doc.ScrollX)*s, m.originY+(r.Max.Y-m.doc.ScrollY)*s),
	}
}

// FromWindow maps a window device-pixel point to tree coordinates.
func (m *Mirror) FromWindow(x, y float64) (float64, float64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fromWindowLocked(x, y)
}

func (m *Mirror) fromWindowLocked(x, y float64) (float64, float64) {
	s := m.doc.Scale
	if s <= 0 {
		s = 1
	}
	return (x-m.originX)/s + m.doc.ScrollX, (y-m.originY)/s + m.doc.ScrollY
}

// Clip returns the window rectangle the tree is shown in (empty when
// unknown).
func (m *Mirror) Clip() geom.Rect {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.clip
}

// NodeRef names a node in a hub.
type NodeRef struct {
	Tree TreeID
	Node NodeID
}

// Hub is the set of accessibility trees of the application: the browser
// chrome (the root tree) and one tree per tab document, grafted under
// chrome nodes through Node.ChildTree. Platform bridges read it; sources
// build trees only while it is Active (an assistive technology listens).
type Hub struct {
	mu     sync.Mutex
	trees  map[TreeID]*Mirror
	hosts  map[TreeID]NodeRef
	next   TreeID
	root   TreeID
	subs   map[int]func(TreeID, []Event)
	subSeq int
	actSub map[int]func(bool)

	active atomic.Bool
}

// NewHub returns an empty hub.
func NewHub() *Hub {
	return &Hub{trees: map[TreeID]*Mirror{}, hosts: map[TreeID]NodeRef{}, subs: map[int]func(TreeID, []Event){},
		actSub: map[int]func(bool){}}
}

// NewTree registers a new, empty tree.
func (h *Hub) NewTree() *Mirror {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	m := &Mirror{id: h.next, hub: h, nodes: map[NodeID]*Node{}, doc: DocState{Scale: 1}}
	h.trees[m.id] = m
	return m
}

// RemoveTree unregisters a tree.
func (h *Hub) RemoveTree(m *Mirror) {
	if m == nil {
		return
	}
	h.mu.Lock()
	delete(h.trees, m.id)
	delete(h.hosts, m.id)
	if h.root == m.id {
		h.root = 0
	}
	h.mu.Unlock()
}

// Tree returns the tree with the id (nil if none).
func (h *Hub) Tree(id TreeID) *Mirror {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.trees[id]
}

// SetRoot makes m the application's root tree.
func (h *Hub) SetRoot(m *Mirror) {
	h.mu.Lock()
	h.root = m.id
	h.mu.Unlock()
}

// Root returns the root tree (nil if none).
func (h *Hub) Root() *Mirror {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.trees[h.root]
}

// Host returns the node a tree is grafted under (zero NodeRef if none).
func (h *Hub) Host(id TreeID) NodeRef {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hosts[id]
}

func (h *Hub) setHost(child TreeID, host NodeRef, from TreeID) {
	h.mu.Lock()
	if host.Tree == 0 {
		// ungraft only if nothing re-grafted it in the meantime (another
		// tree, or another node of this one)
		if cur, ok := h.hosts[child]; ok && cur.Tree == from {
			delete(h.hosts, child)
		}
	} else {
		h.hosts[child] = host
	}
	h.mu.Unlock()
}

// Subscribe registers fn for the events of every tree. fn runs on the
// goroutine that applied the update (a page loop, the ui): it must not
// block (queue the events). The returned function unsubscribes.
func (h *Hub) Subscribe(fn func(TreeID, []Event)) func() {
	h.mu.Lock()
	h.subSeq++
	k := h.subSeq
	h.subs[k] = fn
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs, k)
		h.mu.Unlock()
	}
}

func (h *Hub) deliver(t TreeID, evs []Event) {
	h.mu.Lock()
	fns := make([]func(TreeID, []Event), 0, len(h.subs))
	for _, f := range h.subs {
		fns = append(fns, f)
	}
	h.mu.Unlock()
	for _, f := range fns {
		f(t, evs)
	}
}

// Active reports whether an assistive technology uses the hub.
func (h *Hub) Active() bool { return h != nil && h.active.Load() }

// SetActive turns tree building on or off and notifies OnActive
// listeners when it changes.
func (h *Hub) SetActive(on bool) {
	if h.active.Swap(on) == on {
		return
	}
	h.mu.Lock()
	fns := make([]func(bool), 0, len(h.actSub))
	for _, f := range h.actSub {
		fns = append(fns, f)
	}
	h.mu.Unlock()
	for _, f := range fns {
		f(on)
	}
}

// OnActive registers fn to be called (on the goroutine calling
// SetActive) when the hub becomes active or inactive.
func (h *Hub) OnActive(fn func(bool)) func() {
	h.mu.Lock()
	h.subSeq++
	k := h.subSeq
	h.actSub[k] = fn
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.actSub, k)
		h.mu.Unlock()
	}
}
