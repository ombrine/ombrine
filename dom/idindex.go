package dom

// idIndex maps IDs to elements of a document tree for getElementById and
// the querySelector ID fast path. It is built by one walk and then kept up
// to date from the mutation records the document queues (queueChildList,
// queueAttr: every tree and attribute change of a document tree has one),
// so lookups after a mutation cost O(1) instead of a rebuild. Changes that
// no record describes (UnrecordedVersion moves) drop the index; it is
// rebuilt at the next lookup.
//
// Invariant, for every id that is not in dirty: first[id] is the first
// element in tree order of the document tree whose id is id (absent if
// none), and dup[id] is true if another element carries it too (dup may
// stay true after the duplicates are gone; it only disables the
// querySelector fast path). A dirty id is recomputed by a walk when it is
// looked up.
type idIndex struct {
	valid bool
	unrec uint64 // Document.unrecorded when the index was last in sync
	first map[string]*Node
	dup   map[string]bool
	dirty map[string]bool
	// queryMiss is Version+1 of the last ID query that found the index
	// invalid (query.go: a rebuild costs more than one walk, so the
	// first query after an invalidation walks instead).
	queryMiss uint64
}

// maxDirtyIDs bounds the dirty set; past it the index is rebuilt.
const maxDirtyIDs = 1024

// usable reports whether the index can answer without a rebuild.
func (x *idIndex) usable(d *Document) bool { return x.valid && x.unrec == d.unrecorded }

func (x *idIndex) sync(d *Document) {
	if x.usable(d) {
		return
	}
	first := make(map[string]*Node, len(x.first))
	var dup map[string]bool
	d.Descendants(func(n *Node) bool {
		if n.Type == ElementNode {
			if v, ok := n.getAttrNoNS("id"); ok && v != "" {
				if _, seen := first[v]; !seen {
					first[v] = n
				} else {
					if dup == nil {
						dup = make(map[string]bool)
					}
					dup[v] = true
				}
			}
		}
		return true
	})
	x.first, x.dup, x.dirty = first, dup, nil
	x.valid, x.unrec = true, d.unrecorded
}

// resolve recomputes a dirty id with a walk.
func (x *idIndex) resolve(d *Document, id string) {
	delete(x.dirty, id)
	delete(x.first, id)
	delete(x.dup, id)
	var f *Node
	d.Descendants(func(n *Node) bool {
		if n.Type == ElementNode {
			if v, ok := n.getAttrNoNS("id"); ok && v == id {
				if f != nil {
					x.setDup(id)
					return false
				}
				f = n
			}
		}
		return true
	})
	if f != nil {
		x.first[id] = f
	}
}

func (x *idIndex) setDup(id string) {
	if x.dup == nil {
		x.dup = make(map[string]bool)
	}
	x.dup[id] = true
}

func (x *idIndex) markDirty(id string) {
	if x.dirty == nil {
		x.dirty = make(map[string]bool)
	}
	x.dirty[id] = true
	if len(x.dirty) > maxDirtyIDs {
		x.valid = false
	}
}

// lookup returns the first element whose id is id (id != "").
func (x *idIndex) lookup(d *Document, id string) *Node {
	x.sync(d)
	if x.dirty[id] {
		x.resolve(d, id)
	}
	return x.first[id]
}

// unique returns the only element whose id is id; ok is false when
// several elements carry it.
func (x *idIndex) unique(d *Document, id string) (n *Node, ok bool) {
	n = x.lookup(d, id)
	if x.dup[id] {
		return nil, false
	}
	return n, true
}

// inDocTree reports whether n is in d's document tree (not in a shadow
// tree, template contents or a detached subtree).
func inDocTree(d *Document, n *Node) bool {
	return n != nil && n.Root() == &d.Node
}

// removed accounts for element e, which carried id and has left the
// document tree (or changed its id away from id).
func (x *idIndex) removed(id string, e *Node) {
	if id == "" || x.dirty[id] {
		return
	}
	f, ok := x.first[id]
	switch {
	case !ok:
		x.markDirty(id) // unknown to the index: recompute to be safe
	case f == e:
		if x.dup[id] {
			x.markDirty(id)
		} else {
			delete(x.first, id)
		}
	}
	// a removed later duplicate leaves dup set (conservative)
}

// added accounts for element e, which carries id and is now in the
// document tree.
func (x *idIndex) added(id string, e *Node) {
	if id == "" || x.dirty[id] {
		return
	}
	f, ok := x.first[id]
	switch {
	case !ok:
		x.first[id] = e
	case f == e:
	default:
		x.setDup(id)
		if e.Precedes(f) {
			x.first[id] = e
		}
	}
}

// eachID calls fn for every element with a non-empty id in the subtree
// rooted at n (inclusive; not entering shadow trees or template contents).
func eachID(n *Node, fn func(id string, e *Node)) {
	visit := func(e *Node) {
		if e.Type == ElementNode {
			if v, ok := e.getAttrNoNS("id"); ok && v != "" {
				fn(v, e)
			}
		}
	}
	visit(n)
	n.Descendants(func(e *Node) bool {
		visit(e)
		return true
	})
}

// noteChildList updates the index for a childList record of d.
func (x *idIndex) noteChildList(d *Document, target *Node, added, removed []*Node) {
	if !x.usable(d) || !inDocTree(d, target) {
		return
	}
	for _, r := range removed {
		if r.Parent == nil || !inDocTree(d, r) {
			eachID(r, x.removed)
		}
	}
	// The added nodes are consecutive siblings in tree order and eachID
	// visits each subtree in tree order, so a later occurrence of an id
	// within this record follows the earlier one: only the first
	// occurrence needs a tree-order comparison with first[id]. (Comparing
	// every occurrence made one innerHTML of N same-id elements quadratic.)
	var one string // the only id seen so far (avoids a map for one id)
	var seen map[string]bool
	place := func(id string, e *Node) {
		if id == "" {
			return
		}
		if id == one || seen[id] {
			if !x.dirty[id] && x.first[id] != e {
				x.setDup(id)
			}
			return
		}
		x.added(id, e)
		switch {
		case one == "":
			one = id
		default:
			if seen == nil {
				seen = make(map[string]bool)
			}
			seen[id] = true
		}
	}
	for _, a := range added {
		if inDocTree(d, a) {
			eachID(a, place)
		}
	}
}

func (x *idIndex) noteChildAdded(d *Document, target, added *Node) {
	if !x.usable(d) || !inDocTree(d, target) || !inDocTree(d, added) {
		return
	}
	var one string
	var seen map[string]bool
	eachID(added, func(id string, e *Node) {
		if id == "" {
			return
		}
		if id == one || seen[id] {
			if !x.dirty[id] && x.first[id] != e {
				x.setDup(id)
			}
			return
		}
		x.added(id, e)
		if one == "" {
			one = id
		} else {
			if seen == nil {
				seen = make(map[string]bool)
			}
			seen[id] = true
		}
	})
}

func (x *idIndex) noteChildRemoved(d *Document, target, removed *Node) {
	if !x.usable(d) || !inDocTree(d, target) {
		return
	}
	if removed.Parent == nil || !inDocTree(d, removed) {
		eachID(removed, x.removed)
	}
}

// noteAttr updates the index for an attribute record of d.
func (x *idIndex) noteAttr(d *Document, target *Node, local, ns, old string, hadOld bool) {
	if local != "id" || ns != "" || target == nil || target.Type != ElementNode || !x.usable(d) || !inDocTree(d, target) {
		return
	}
	cur, _ := target.getAttrNoNS("id")
	if hadOld && old == cur {
		return
	}
	if hadOld {
		x.removed(old, target)
	}
	x.added(cur, target)
}
