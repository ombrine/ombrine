package style

import "browser/dom"

// Change log for incremental consumers (layout's subtree reuse walk).
//
// The resolver records which parts of the flat tree may have changed in a
// way that affects the boxes built from them: an element whose cached
// style or pseudo-element styles were dropped or replaced, and the target
// of every mutation record (children, attributes, character data). Each
// record also tags the element's flat-tree ancestors, so a consumer can
// ask whether anything in a whole subtree changed since a point in time
// (ChangeEpoch) and skip unchanged subtrees without visiting them.
//
// Anything that is not attributed to elements (a full flush of the style
// cache, Invalidate*, unrecorded document changes, a resolver that does
// not receive mutation records) makes every subtree report a change.
//
// The log must not keep detached nodes alive (each entry would pin the
// node's whole subtree): only connected nodes are recorded, the entries
// of removed subtrees are dropped with the removal record (scanInserted),
// and inserted subtrees are recorded on insertion instead (a moved
// subtree changed). Entries older than the epoch before the latest
// ChangeEpoch are pruned (queries for older epochs then report a change).

// maxChangeLog bounds the change log; past it the log is cleared and
// every subtree reports a change.
const maxChangeLog = 1 << 17

type changeLog struct {
	epoch uint64               // current epoch (changes are tagged with it)
	full  uint64               // epoch of the last unattributed change
	sub   map[*dom.Node]uint64 // connected element -> latest epoch it or a flat-tree descendant changed in
	last  uint64               // the epoch ChangeEpoch returned last
	floor uint64               // entries up to this epoch were pruned
}

// minPruneLog is the change log size from which ChangeEpoch prunes it.
const minPruneLog = 1024

// noteChanged records that the boxes built from n (an element, or the
// character data node whose parent's children changed) may differ.
// Detached nodes are not recorded: they have no boxes, and an insertion
// records the inserted subtree (scanInserted).
func (r *Resolver) noteChanged(n *dom.Node) {
	if !n.IsConnected() {
		return
	}
	r.tagChanged(n)
}

// forgetChanged drops the entry of a removed node.
func (r *Resolver) forgetChanged(n *dom.Node) {
	if r.changes.sub != nil {
		delete(r.changes.sub, n)
	}
}

// tagChanged is noteChanged for a node known to be connected.
func (r *Resolver) tagChanged(n *dom.Node) {
	cl := &r.changes
	if cl.epoch == 0 {
		cl.epoch = 1
	}
	if cl.full == cl.epoch {
		return // everything changed in this epoch anyway
	}
	if cl.sub == nil {
		cl.sub = map[*dom.Node]uint64{}
	}
	e := cl.epoch
	for x, d := n, 0; x != nil; x, d = changeParent(x), d+1 {
		if cl.sub[x] == e {
			break // x and its ancestors were tagged in this epoch
		}
		if d > 1<<16 || len(cl.sub) >= maxChangeLog {
			r.noteAllChanged()
			return
		}
		cl.sub[x] = e
	}
}

// changeParent is the node whose subtree contains x's boxes: the flat-tree
// parent (StyleParent), or for a shadow root (the target of its child list
// records) its host: StyleParent of a shadow root is nil, which used to
// leave the host and its ancestors untagged when a shadow root's child was
// removed, so layout reused their stale boxes.
func changeParent(x *dom.Node) *dom.Node {
	if h := x.ShadowHost(); h != nil {
		return h
	}
	return x.StyleParent()
}

// noteAllChanged records a change that is not attributed to elements.
func (r *Resolver) noteAllChanged() {
	cl := &r.changes
	if cl.epoch == 0 {
		cl.epoch = 1
	}
	cl.full = cl.epoch
	cl.sub = nil
}

// ChangeEpoch ends the current epoch and returns it: changes made after
// the call are reported by SubtreeChangedSince(n, epoch). Callers take it
// right before building from the resolver's styles.
func (r *Resolver) ChangeEpoch() uint64 {
	r.sync()
	cl := &r.changes
	if cl.epoch == 0 {
		cl.epoch = 1
	}
	e := cl.epoch
	cl.epoch++
	if len(cl.sub) >= minPruneLog && cl.last != 0 {
		// entries up to the previous epoch only answer queries for
		// older epochs (conservatively true below the floor)
		for k, v := range cl.sub {
			if v <= cl.last {
				delete(cl.sub, k)
			}
		}
		cl.floor = max(cl.floor, cl.last)
	}
	cl.last = e
	return e
}

// SubtreeChangedSince reports whether the style, pseudo-element styles,
// attributes, children or character data of element n or of any element
// in its flat-tree subtree may have changed since ChangeEpoch returned
// epoch (conservatively: true when unknown). It brings the cache up to
// date first, like Style.
func (r *Resolver) SubtreeChangedSince(n *dom.Node, epoch uint64) bool {
	r.sync()
	cl := &r.changes
	if !r.incr || epoch == 0 || cl.full > epoch || cl.epoch <= epoch || epoch < cl.floor {
		return true
	}
	return cl.sub[n] > epoch
}
