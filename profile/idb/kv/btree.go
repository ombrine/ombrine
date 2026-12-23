package kv

import (
	"bytes"
	"sort"
)

// entry is one live key in the index. For memory stores and for values
// written by not yet committed transactions the value is held inline
// (inline == true, val holds it and off holds the put's sequence number);
// otherwise the value lives in the log file at off, n bytes long.
type entry struct {
	key    []byte
	val    []byte
	off    int64
	n      uint32
	inline bool
}

// B-tree parameters: every node except the root holds between minItems
// and maxItems items.
const (
	btDegree = 32
	maxItems = 2*btDegree - 1
	minItems = btDegree - 1
)

type node struct {
	items    []entry
	children []*node // nil for leaves, else len(items)+1
	size     int     // number of items in this subtree
}

// tree is an ordered map from []byte keys (bytes.Compare order) to entries
// with O(log n) insert, delete, lookup, seek and rank.
type tree struct {
	root *node
}

func (t *tree) len() int {
	if t.root == nil {
		return 0
	}
	return t.root.size
}

// search returns the index of the first item >= key and whether it is equal.
func (n *node) search(key []byte) (int, bool) {
	lo, hi := 0, len(n.items)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		switch c := bytes.Compare(n.items[m].key, key); {
		case c < 0:
			lo = m + 1
		case c > 0:
			hi = m
		default:
			return m, true
		}
	}
	return lo, false
}

func (t *tree) get(key []byte) *entry {
	n := t.root
	for n != nil {
		i, found := n.search(key)
		if found {
			return &n.items[i]
		}
		if n.children == nil {
			return nil
		}
		n = n.children[i]
	}
	return nil
}

// set inserts or replaces e, returning the replaced entry.
func (t *tree) set(e entry) (old entry, replaced bool) {
	if t.root == nil {
		t.root = &node{items: []entry{e}, size: 1}
		return entry{}, false
	}
	if len(t.root.items) >= maxItems {
		item, second := t.root.split(maxItems / 2)
		old := t.root
		t.root = &node{
			items:    []entry{item},
			children: []*node{old, second},
			size:     old.size + second.size + 1,
		}
	}
	return t.root.insert(e)
}

func (n *node) recount() {
	s := len(n.items)
	for _, c := range n.children {
		s += c.size
	}
	n.size = s
}

// split splits n at item i, returning that item and the new right node.
func (n *node) split(i int) (entry, *node) {
	item := n.items[i]
	next := &node{items: make([]entry, len(n.items)-i-1, maxItems)}
	copy(next.items, n.items[i+1:])
	clear(n.items[i:])
	n.items = n.items[:i]
	if n.children != nil {
		next.children = make([]*node, len(n.children)-i-1, maxItems+1)
		copy(next.children, n.children[i+1:])
		clear(n.children[i+1:])
		n.children = n.children[:i+1]
	}
	n.recount()
	next.recount()
	return item, next
}

func insertAt[T any](s []T, i int, v T) []T {
	var zero T
	s = append(s, zero)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

func removeAt[T any](s []T, i int) ([]T, T) {
	v := s[i]
	copy(s[i:], s[i+1:])
	var zero T
	s[len(s)-1] = zero
	return s[:len(s)-1], v
}

func (n *node) maybeSplitChild(i int) bool {
	if len(n.children[i].items) < maxItems {
		return false
	}
	item, second := n.children[i].split(maxItems / 2)
	n.items = insertAt(n.items, i, item)
	n.children = insertAt(n.children, i+1, second)
	return true
}

func (n *node) insert(e entry) (entry, bool) {
	i, found := n.search(e.key)
	if found {
		old := n.items[i]
		n.items[i] = e
		return old, true
	}
	if n.children == nil {
		n.items = insertAt(n.items, i, e)
		n.size++
		return entry{}, false
	}
	if n.maybeSplitChild(i) {
		switch c := bytes.Compare(e.key, n.items[i].key); {
		case c > 0:
			i++
		case c == 0:
			old := n.items[i]
			n.items[i] = e
			return old, true
		}
	}
	old, replaced := n.children[i].insert(e)
	if !replaced {
		n.size++
	}
	return old, replaced
}

type removeKind int

const (
	removeItem removeKind = iota
	removeMax
)

// delete removes key, returning the removed entry.
func (t *tree) delete(key []byte) (entry, bool) {
	if t.root == nil {
		return entry{}, false
	}
	old, ok := t.root.remove(key, removeItem)
	if len(t.root.items) == 0 {
		if t.root.children != nil {
			t.root = t.root.children[0]
		} else {
			t.root = nil
		}
	}
	return old, ok
}

func (n *node) remove(key []byte, kind removeKind) (entry, bool) {
	var i int
	var found bool
	switch kind {
	case removeMax:
		if n.children == nil {
			var e entry
			n.items, e = removeAt(n.items, len(n.items)-1)
			n.size--
			return e, true
		}
		i = len(n.items)
	default:
		i, found = n.search(key)
		if n.children == nil {
			if !found {
				return entry{}, false
			}
			var e entry
			n.items, e = removeAt(n.items, i)
			n.size--
			return e, true
		}
	}
	if len(n.children[i].items) <= minItems {
		n.growChild(i)
		return n.remove(key, kind)
	}
	child := n.children[i]
	if found {
		out := n.items[i]
		n.items[i], _ = child.remove(nil, removeMax)
		n.size--
		return out, true
	}
	out, ok := child.remove(key, kind)
	if ok {
		n.size--
	}
	return out, ok
}

// growChild makes child i hold more than minItems items by stealing from
// a sibling or merging with one. n's subtree size is unchanged.
func (n *node) growChild(i int) {
	if i > 0 && len(n.children[i-1].items) > minItems {
		child, from := n.children[i], n.children[i-1]
		var stolen entry
		from.items, stolen = removeAt(from.items, len(from.items)-1)
		child.items = insertAt(child.items, 0, n.items[i-1])
		n.items[i-1] = stolen
		moved := 1
		if from.children != nil {
			var c *node
			from.children, c = removeAt(from.children, len(from.children)-1)
			child.children = insertAt(child.children, 0, c)
			moved += c.size
		}
		from.size -= moved
		child.size += moved
		return
	}
	if i < len(n.items) && len(n.children[i+1].items) > minItems {
		child, from := n.children[i], n.children[i+1]
		var stolen entry
		from.items, stolen = removeAt(from.items, 0)
		child.items = append(child.items, n.items[i])
		n.items[i] = stolen
		moved := 1
		if from.children != nil {
			var c *node
			from.children, c = removeAt(from.children, 0)
			child.children = append(child.children, c)
			moved += c.size
		}
		from.size -= moved
		child.size += moved
		return
	}
	if i >= len(n.items) {
		i--
	}
	child := n.children[i]
	var mergeItem entry
	var merge *node
	n.items, mergeItem = removeAt(n.items, i)
	n.children, merge = removeAt(n.children, i+1)
	child.items = append(child.items, mergeItem)
	child.items = append(child.items, merge.items...)
	if child.children != nil {
		child.children = append(child.children, merge.children...)
	}
	child.size += 1 + merge.size
}

// ascend calls fn for entries with key >= from (> from if !incl) in
// ascending order; from == nil starts at the first key. It stops when fn
// returns false and reports whether it ran to the end.
func (t *tree) ascend(from []byte, incl bool, fn func(*entry) bool) {
	if t.root != nil {
		t.root.ascend(from, incl, fn)
	}
}

func (n *node) ascend(from []byte, incl bool, fn func(*entry) bool) bool {
	i := 0
	if from != nil {
		i, _ = n.search(from)
	}
	for ; i <= len(n.items); i++ {
		if n.children != nil && !n.children[i].ascend(from, incl, fn) {
			return false
		}
		if i == len(n.items) {
			break
		}
		it := &n.items[i]
		if from == nil || incl || !bytes.Equal(it.key, from) {
			if !fn(it) {
				return false
			}
		}
		from = nil
	}
	return true
}

// descend calls fn for entries with key <= from (< from if !incl) in
// descending order; from == nil starts at the last key.
func (t *tree) descend(from []byte, incl bool, fn func(*entry) bool) {
	if t.root != nil {
		t.root.descend(from, incl, fn)
	}
}

func (n *node) descend(from []byte, incl bool, fn func(*entry) bool) bool {
	i := len(n.items)
	if from != nil {
		i = sort.Search(len(n.items), func(i int) bool { return bytes.Compare(n.items[i].key, from) > 0 })
	}
	for ; i >= 0; i-- {
		if n.children != nil && !n.children[i].descend(from, incl, fn) {
			return false
		}
		if i == 0 {
			break
		}
		it := &n.items[i-1]
		if from == nil || incl || !bytes.Equal(it.key, from) {
			if !fn(it) {
				return false
			}
		}
		from = nil
	}
	return true
}

// rank returns the number of keys < key.
func (t *tree) rank(key []byte) int {
	r := 0
	n := t.root
	for n != nil {
		i, found := n.search(key)
		r += i
		if n.children == nil {
			return r
		}
		for j := 0; j < i; j++ {
			r += n.children[j].size
		}
		if found {
			return r + n.children[i].size
		}
		n = n.children[i]
	}
	return r
}
