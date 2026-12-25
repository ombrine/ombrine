package dom

import (
	"strings"
	"weak"
)

// Range is a live DOM Range. Its boundary points are updated by tree and
// character data mutations in the document that created it.
type Range struct {
	doc                    *Document
	startNode, endNode     *Node
	startOffset, endOffset int
}

// Range.compareBoundaryPoints "how" values.
const (
	StartToStart = 0
	StartToEnd   = 1
	EndToEnd     = 2
	EndToStart   = 3
)

// CreateRange implements document.createRange.
func (d *Document) CreateRange() *Range {
	r := &Range{doc: d, startNode: &d.Node, endNode: &d.Node}
	d.registerRange(r)
	return r
}

func (d *Document) registerRange(r *Range) {
	// prune collected ranges (and ranges that moved to another document);
	// never register r twice, or mutations would update it twice
	live := d.ranges[:0]
	for _, w := range d.ranges {
		if v := w.Value(); v != nil && v != r && v.doc == d {
			live = append(live, w)
		}
	}
	for i := len(live); i < len(d.ranges); i++ {
		d.ranges[i] = weak.Pointer[Range]{}
	}
	d.ranges = append(live, weak.Make(r))
}

func (d *Document) eachRange(fn func(r *Range)) {
	for _, w := range d.ranges {
		// r.doc != d: the range moved to another document's tree (stale
		// registration, pruned on the next registerRange)
		if r := w.Value(); r != nil && r.doc == d {
			fn(r)
		}
	}
}

// StartContainer returns the start node.
func (r *Range) StartContainer() *Node { return r.startNode }

// StartOffset returns the start offset.
func (r *Range) StartOffset() int { return r.startOffset }

// EndContainer returns the end node.
func (r *Range) EndContainer() *Node { return r.endNode }

// EndOffset returns the end offset.
func (r *Range) EndOffset() int { return r.endOffset }

// Collapsed reports whether start equals end.
func (r *Range) Collapsed() bool { return r.startNode == r.endNode && r.startOffset == r.endOffset }

func (r *Range) root() *Node { return r.startNode.Root() }

// CommonAncestorContainer returns the deepest common inclusive ancestor.
func (r *Range) CommonAncestorContainer() *Node {
	c := r.startNode
	for c != nil && !c.IsInclusiveAncestorOf(r.endNode) {
		c = c.Parent
	}
	if c == nil {
		// boundaries in different trees: a broken invariant, but never
		// crash on it
		return r.startNode.Root()
	}
	return c
}

// compareBP returns -1 if (a,ao) is before (b,bo), 0 if equal, 1 if after.
func compareBP(a *Node, ao int, b *Node, bo int) int {
	if a == b {
		switch {
		case ao == bo:
			return 0
		case ao < bo:
			return -1
		}
		return 1
	}
	if b.CompareDocumentPosition(a)&DocumentPositionFollowing != 0 {
		return -compareBP(b, bo, a, ao)
	}
	if a.IsInclusiveAncestorOf(b) {
		child := b
		for child.Parent != a {
			child = child.Parent
		}
		if child.Index() < ao {
			return 1
		}
	}
	return -1
}

func (r *Range) setDoc(n *Node) {
	if d := n.OwnerDocument; d != nil && d != r.doc {
		r.doc = d
		d.registerRange(r)
	}
}

func checkBP(n *Node, off int) error {
	if n.Type == DocumentTypeNode {
		return newErr("InvalidNodeTypeError", "boundary point cannot be a doctype")
	}
	if off < 0 || off > n.Length() {
		return newErr("IndexSizeError", "offset out of range")
	}
	return nil
}

// SetStart implements Range.setStart.
func (r *Range) SetStart(n *Node, off int) error {
	if err := checkBP(n, off); err != nil {
		return err
	}
	if r.root() != n.Root() || compareBP(n, off, r.endNode, r.endOffset) > 0 {
		r.endNode, r.endOffset = n, off
	}
	r.startNode, r.startOffset = n, off
	r.setDoc(n)
	return nil
}

// SetEnd implements Range.setEnd.
func (r *Range) SetEnd(n *Node, off int) error {
	if err := checkBP(n, off); err != nil {
		return err
	}
	if r.root() != n.Root() || compareBP(n, off, r.startNode, r.startOffset) < 0 {
		r.startNode, r.startOffset = n, off
	}
	r.endNode, r.endOffset = n, off
	r.setDoc(n)
	return nil
}

func parentOrErr(n *Node) (*Node, error) {
	if n.Parent == nil {
		return nil, newErr("InvalidNodeTypeError", "node has no parent")
	}
	return n.Parent, nil
}

// SetStartBefore implements Range.setStartBefore.
func (r *Range) SetStartBefore(n *Node) error {
	p, err := parentOrErr(n)
	if err != nil {
		return err
	}
	return r.SetStart(p, n.Index())
}

// SetStartAfter implements Range.setStartAfter.
func (r *Range) SetStartAfter(n *Node) error {
	p, err := parentOrErr(n)
	if err != nil {
		return err
	}
	return r.SetStart(p, n.Index()+1)
}

// SetEndBefore implements Range.setEndBefore.
func (r *Range) SetEndBefore(n *Node) error {
	p, err := parentOrErr(n)
	if err != nil {
		return err
	}
	return r.SetEnd(p, n.Index())
}

// SetEndAfter implements Range.setEndAfter.
func (r *Range) SetEndAfter(n *Node) error {
	p, err := parentOrErr(n)
	if err != nil {
		return err
	}
	return r.SetEnd(p, n.Index()+1)
}

// Collapse implements Range.collapse.
func (r *Range) Collapse(toStart bool) {
	if toStart {
		r.endNode, r.endOffset = r.startNode, r.startOffset
	} else {
		r.startNode, r.startOffset = r.endNode, r.endOffset
	}
}

// SelectNode implements Range.selectNode.
func (r *Range) SelectNode(n *Node) error {
	p, err := parentOrErr(n)
	if err != nil {
		return err
	}
	i := n.Index()
	r.startNode, r.startOffset = p, i
	r.endNode, r.endOffset = p, i+1
	r.setDoc(p)
	return nil
}

// SelectNodeContents implements Range.selectNodeContents.
func (r *Range) SelectNodeContents(n *Node) error {
	if n.Type == DocumentTypeNode {
		return newErr("InvalidNodeTypeError", "cannot select a doctype")
	}
	r.startNode, r.startOffset = n, 0
	r.endNode, r.endOffset = n, n.Length()
	r.setDoc(n)
	return nil
}

// CompareBoundaryPoints implements Range.compareBoundaryPoints.
func (r *Range) CompareBoundaryPoints(how int, src *Range) (int, error) {
	if how < 0 || how > 3 {
		return 0, newErr("NotSupportedError", "invalid how")
	}
	if r.root() != src.root() {
		return 0, newErr("WrongDocumentError", "ranges are in different trees")
	}
	switch how {
	case StartToStart:
		return compareBP(r.startNode, r.startOffset, src.startNode, src.startOffset), nil
	case StartToEnd:
		return compareBP(r.endNode, r.endOffset, src.startNode, src.startOffset), nil
	case EndToEnd:
		return compareBP(r.endNode, r.endOffset, src.endNode, src.endOffset), nil
	}
	return compareBP(r.startNode, r.startOffset, src.endNode, src.endOffset), nil
}

// IsPointInRange implements Range.isPointInRange.
func (r *Range) IsPointInRange(n *Node, off int) (bool, error) {
	if n.Root() != r.root() {
		return false, nil
	}
	if err := checkBP(n, off); err != nil {
		return false, err
	}
	if compareBP(n, off, r.startNode, r.startOffset) < 0 || compareBP(n, off, r.endNode, r.endOffset) > 0 {
		return false, nil
	}
	return true, nil
}

// ComparePoint implements Range.comparePoint.
func (r *Range) ComparePoint(n *Node, off int) (int, error) {
	if n.Root() != r.root() {
		return 0, newErr("WrongDocumentError", "node is in a different tree")
	}
	if err := checkBP(n, off); err != nil {
		return 0, err
	}
	if compareBP(n, off, r.startNode, r.startOffset) < 0 {
		return -1, nil
	}
	if compareBP(n, off, r.endNode, r.endOffset) > 0 {
		return 1, nil
	}
	return 0, nil
}

// IntersectsNode implements Range.intersectsNode.
func (r *Range) IntersectsNode(n *Node) bool {
	if n.Root() != r.root() {
		return false
	}
	p := n.Parent
	if p == nil {
		return true
	}
	i := n.Index()
	return compareBP(p, i, r.endNode, r.endOffset) < 0 && compareBP(p, i+1, r.startNode, r.startOffset) > 0
}

func (r *Range) contains(n *Node) bool {
	return n.Root() == r.root() &&
		compareBP(n, 0, r.startNode, r.startOffset) > 0 &&
		compareBP(n, n.Length(), r.endNode, r.endOffset) < 0
}

func (r *Range) partiallyContains(n *Node) bool {
	a := n.IsInclusiveAncestorOf(r.startNode)
	b := n.IsInclusiveAncestorOf(r.endNode)
	return a != b
}

// String implements Range.toString (stringifier).
func (r *Range) String() string {
	if r.startNode == r.endNode && r.startNode.IsText() {
		return UTF16Substring(r.startNode.Data, r.startOffset, r.endOffset-r.startOffset)
	}
	var sb strings.Builder
	if r.startNode.IsText() {
		sb.WriteString(UTF16Substring(r.startNode.Data, r.startOffset, r.startNode.Length()-r.startOffset))
	}
	if common, pathS, pathE, ok := r.sides(); ok {
		poll := NewPoller(r.startNode.OwnerDocument)
		r.eachContained(common, pathS, pathE, &poll, func(x *Node) {
			// every Text node in the subtree of a contained node is contained
			if x.IsText() {
				sb.WriteString(x.Data)
				return
			}
			x.Descendants(func(y *Node) bool {
				if poll.Tick() {
					return false
				}
				if y.IsText() {
					sb.WriteString(y.Data)
				}
				return true
			})
		})
		if poll.Stopped() {
			return sb.String() // interrupted: partial
		}
	}
	if r.endNode.IsText() {
		sb.WriteString(UTF16Substring(r.endNode.Data, 0, r.endOffset))
	}
	return sb.String()
}

// sides returns the deepest common inclusive ancestor of the boundary
// nodes and the two ancestor paths below it, top first: pathS ends with
// the start node and is empty when the start node is common, pathE
// likewise. ok is false when the boundaries are in different trees (a
// broken invariant). The contained and partially contained nodes all hang
// off these paths, so the range algorithms below cost O(depth + range
// size) instead of testing every node of the tree with contains(), whose
// boundary comparisons are themselves linear (Range.toString,
// cloneContents and extractContents took minutes on large trees).
func (r *Range) sides() (common *Node, pathS, pathE []*Node, ok bool) {
	sn, en := r.startNode, r.endNode
	ds, de := 0, 0
	for x := sn; x.Parent != nil; x = x.Parent {
		ds++
	}
	for x := en; x.Parent != nil; x = x.Parent {
		de++
	}
	a, b := sn, en
	for ; ds > de; ds-- {
		a = a.Parent
	}
	for ; de > ds; de-- {
		b = b.Parent
	}
	for a != b {
		a, b = a.Parent, b.Parent
	}
	if a == nil {
		return nil, nil, nil, false
	}
	common = a
	for x := sn; x != common; x = x.Parent {
		pathS = append(pathS, x)
	}
	for x := en; x != common; x = x.Parent {
		pathE = append(pathE, x)
	}
	reverseNodes(pathS)
	reverseNodes(pathE)
	return common, pathS, pathE, true
}

func reverseNodes(s []*Node) {
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
}

// eachSibling calls fn for from and its following siblings up to (not
// including) until; nil until means to the last child. The next sibling is
// read before fn runs, so fn may move the node. It reports false when the
// poller stopped the walk.
func eachSibling(from, until *Node, poll *Poller, fn func(*Node)) bool {
	for c := from; c != nil && c != until; {
		next := c.NextSibling
		if poll.Tick() {
			return false
		}
		fn(c)
		c = next
	}
	return true
}

// eachContained calls fn for every contained node of r whose parent is not
// contained, in tree order (see sides). fn must not mutate the tree.
func (r *Range) eachContained(common *Node, pathS, pathE []*Node, poll *Poller, fn func(*Node)) {
	sn, so, en, eo := r.startNode, r.startOffset, r.endNode, r.endOffset
	if len(pathS) > 0 {
		if !isCharData(sn) && !eachSibling(sn.ChildAt(so), nil, poll, fn) {
			return
		}
		for j := len(pathS) - 2; j >= 0; j-- {
			if !eachSibling(pathS[j+1].NextSibling, nil, poll, fn) {
				return
			}
		}
	}
	from, until := commonRun(common, pathS, pathE, so, eo)
	if !eachSibling(from, until, poll, fn) {
		return
	}
	if len(pathE) > 0 {
		for j := 0; j < len(pathE)-1; j++ {
			if !eachSibling(pathE[j].FirstChild, pathE[j+1], poll, fn) {
				return
			}
		}
		if !isCharData(en) {
			eachSibling(en.FirstChild, en.ChildAt(eo), poll, fn)
		}
	}
}

// commonRun returns the run [from, until) of common's children that are
// contained in the range.
func commonRun(common *Node, pathS, pathE []*Node, so, eo int) (from, until *Node) {
	if len(pathS) == 0 {
		from = common.ChildAt(so)
	} else {
		from = pathS[0].NextSibling
	}
	if len(pathE) == 0 {
		until = common.ChildAt(eo)
	} else {
		until = pathE[0]
	}
	return from, until
}

// CloneRange implements Range.cloneRange.
func (r *Range) CloneRange() *Range {
	c := &Range{doc: r.doc, startNode: r.startNode, startOffset: r.startOffset,
		endNode: r.endNode, endOffset: r.endOffset}
	r.doc.registerRange(c)
	return c
}

// Detach is a no-op (legacy).
func (r *Range) Detach() {}

func isCharData(n *Node) bool {
	return n.Type == TextNode || n.Type == CDATASectionNode || n.Type == CommentNode ||
		n.Type == ProcessingInstructionNode
}

// DeleteContents implements Range.deleteContents.
func (r *Range) DeleteContents() error {
	if r.Collapsed() {
		return nil
	}
	sn, so, en, eo := r.startNode, r.startOffset, r.endNode, r.endOffset
	if sn == en && isCharData(sn) {
		return sn.ReplaceData(so, eo-so, "")
	}
	var toRemove []*Node
	common, pathS, pathE, ok := r.sides()
	if !ok {
		return nil
	}
	poll := NewPoller(sn.OwnerDocument)
	r.eachContained(common, pathS, pathE, &poll, func(x *Node) {
		toRemove = append(toRemove, x)
	})
	if poll.Stopped() {
		return nil // interrupted before any change
	}
	newNode, newOffset := sn, so
	if len(pathS) > 0 { // start node is not an inclusive ancestor of end node
		newNode, newOffset = common, pathS[0].Index()+1
	}
	if isCharData(sn) {
		sn.ReplaceData(so, sn.Length()-so, "")
	}
	for _, x := range toRemove {
		if poll.Tick() {
			return nil // interrupted: some nodes are left in place
		}
		x.Remove()
	}
	if isCharData(en) {
		en.ReplaceData(0, eo, "")
	}
	r.startNode, r.startOffset = newNode, newOffset
	r.endNode, r.endOffset = newNode, newOffset
	return nil
}

// ExtractContents implements Range.extractContents.
func (r *Range) ExtractContents() (*Node, error) { return r.extractOrClone(true) }

// CloneContents implements Range.cloneContents.
func (r *Range) CloneContents() (*Node, error) { return r.extractOrClone(false) }

// extractOrClone implements "extract" and "clone the contents" of a range
// without recursion (any tree depth) and in O(depth + range size): the
// spec's recursion over the first and last partially contained children
// walks down pathS and pathE (see sides). Observable mutations keep the
// spec's order: the start side deepest level first, then the contained
// children of the common ancestor, then the end side from the top. If the
// document's interrupt hook fires, it stops between two node operations
// and returns the partial fragment.
func (r *Range) extractOrClone(extract bool) (*Node, error) {
	doc := r.startNode.OwnerDocument
	frag := doc.CreateDocumentFragment()
	if r.Collapsed() {
		return frag, nil
	}
	sn, so, en, eo := r.startNode, r.startOffset, r.endNode, r.endOffset
	if sn == en && isCharData(sn) {
		c := sn.Clone(false)
		c.Data = UTF16Substring(sn.Data, so, eo-so)
		frag.AppendChild(c)
		if extract {
			sn.ReplaceData(so, eo-so, "")
		}
		return frag, nil
	}
	common, pathS, pathE, ok := r.sides()
	if !ok {
		return frag, nil
	}
	from, until := commonRun(common, pathS, pathE, so, eo)
	for c := from; c != nil && c != until; c = c.NextSibling {
		if c.Type == DocumentTypeNode {
			return nil, newErr("HierarchyRequestError", "range contains a doctype")
		}
	}
	var newNode *Node
	var newOffset int
	if extract {
		if len(pathS) == 0 { // start node is an inclusive ancestor of end node
			newNode, newOffset = sn, so
		} else {
			newNode, newOffset = common, pathS[0].Index()+1
		}
	}
	poll := NewPoller(doc)
	take := func(dst *Node) func(*Node) {
		return func(c *Node) {
			if extract {
				dst.AppendChild(c)
			} else {
				dst.AppendChild(c.Clone(true))
			}
		}
	}
	// Fresh clones are linked to each other directly (no observer can see
	// them; cloneChildrenInto does the same), and each clone is filled
	// while it is still the root of its own subtree, so that inserting into
	// it does not walk up a deep chain of clones (the insertion steps look
	// for the root): either would make deep ranges quadratic.
	defer doc.bump()
	substr := func(n *Node, from, count int) *Node {
		c := n.Clone(false)
		c.Data = UTF16Substring(n.Data, from, count)
		if extract {
			n.ReplaceData(from, count, "")
		}
		return c
	}
	// start side, deepest level first
	if len(pathS) > 0 {
		last := len(pathS) - 1
		if isCharData(pathS[0]) {
			frag.AppendChild(substr(sn, so, sn.Length()-so))
		} else {
			var below *Node // the filled clone of the level below
			for j := last; j >= 0; j-- {
				if poll.Tick() {
					return frag, nil
				}
				if j == last && isCharData(sn) {
					continue // done by level last-1
				}
				dst := pathS[j].Clone(false)
				if j == last {
					if !eachSibling(sn.ChildAt(so), nil, &poll, take(dst)) {
						return frag, nil
					}
					below = dst
					continue
				}
				if j+1 == last && isCharData(sn) {
					dst.link(substr(sn, so, sn.Length()-so), nil)
				} else {
					dst.link(below, nil)
				}
				if !eachSibling(pathS[j+1].NextSibling, nil, &poll, take(dst)) {
					return frag, nil
				}
				below = dst
			}
			frag.link(below, nil)
		}
	}
	// contained children of the common ancestor (until is not contained,
	// so moving the run does not disturb it)
	if !eachSibling(from, until, &poll, take(frag)) {
		return frag, nil
	}
	// end side, top-down; the clones are linked at the end, bottom-up
	if len(pathE) > 0 {
		last := len(pathE) - 1
		if isCharData(pathE[0]) {
			frag.AppendChild(substr(en, 0, eo))
		} else {
			clones := make([]*Node, 0, len(pathE))
			for j := 0; j <= last; j++ {
				if poll.Tick() {
					break
				}
				if j == last && isCharData(en) {
					clones[j-1].link(substr(en, 0, eo), nil)
					break
				}
				dst := pathE[j].Clone(false)
				clones = append(clones, dst)
				var stop *Node
				if j < last {
					stop = pathE[j+1]
				} else {
					stop = en.ChildAt(eo)
				}
				if !eachSibling(pathE[j].FirstChild, stop, &poll, take(dst)) {
					break
				}
			}
			if len(clones) > 0 {
				for k := len(clones) - 1; k > 0; k-- {
					clones[k-1].link(clones[k], nil)
				}
				frag.link(clones[0], nil)
			}
			if poll.Stopped() {
				return frag, nil
			}
		}
	}
	if extract {
		r.startNode, r.startOffset = newNode, newOffset
		r.endNode, r.endOffset = newNode, newOffset
	}
	return frag, nil
}

// InsertNode implements Range.insertNode.
func (r *Range) InsertNode(node *Node) error {
	sn := r.startNode
	if sn.Type == ProcessingInstructionNode || sn.Type == CommentNode ||
		(sn.IsText() && sn.Parent == nil) || sn == node {
		return newErr("HierarchyRequestError", "cannot insert here")
	}
	var ref *Node
	if sn.IsText() {
		ref = sn
	} else {
		ref = sn.ChildAt(r.startOffset)
	}
	parent := sn
	if ref != nil {
		parent = ref.Parent
	}
	if err := EnsurePreInsertValidity(node, parent, ref); err != nil {
		return err
	}
	if sn.IsText() {
		var err error
		ref, err = sn.SplitText(r.startOffset)
		if err != nil {
			return err
		}
	}
	if node == ref {
		ref = ref.NextSibling
	}
	if node.Parent != nil {
		node.Remove()
	}
	newOffset := parent.Length()
	if ref != nil {
		newOffset = ref.Index()
	}
	if node.Type == DocumentFragmentNode {
		newOffset += node.Length()
	} else {
		newOffset++
	}
	if err := parent.preInsert(node, ref); err != nil {
		return err
	}
	if r.Collapsed() {
		r.endNode, r.endOffset = parent, newOffset
	}
	return nil
}

// SurroundContents implements Range.surroundContents.
func (r *Range) SurroundContents(newParent *Node) error {
	// Partially contained nodes are exactly the inclusive ancestors of one
	// endpoint strictly below their common ancestor (pathS and pathE).
	_, pathS, pathE, ok := r.sides()
	if !ok {
		return newErr("InvalidStateError", "range endpoints are not in the same tree")
	}
	for _, x := range pathS {
		if !x.IsText() {
			return newErr("InvalidStateError", "range partially contains a non-Text node")
		}
	}
	for _, x := range pathE {
		if !x.IsText() {
			return newErr("InvalidStateError", "range partially contains a non-Text node")
		}
	}
	switch newParent.Type {
	case DocumentNode, DocumentTypeNode, DocumentFragmentNode:
		return newErr("InvalidNodeTypeError", "invalid new parent")
	}
	frag, err := r.ExtractContents()
	if err != nil {
		return err
	}
	if newParent.FirstChild != nil {
		newParent.replaceAll(nil)
	}
	if err := r.InsertNode(newParent); err != nil {
		return err
	}
	if err := newParent.AppendChild(frag); err != nil {
		return err
	}
	return r.SelectNode(newParent)
}

// ---------------------------------------------------------------------------
// Live range update hooks (called from mutation algorithms)

func (d *Document) rangesInsert(parent *Node, index, count int) {
	d.eachRange(func(r *Range) {
		if r.startNode == parent && r.startOffset > index {
			r.startOffset += count
		}
		if r.endNode == parent && r.endOffset > index {
			r.endOffset += count
		}
	})
}

func (d *Document) rangesRemove(node, parent *Node, index int) {
	d.eachRange(func(r *Range) {
		if node.IsInclusiveAncestorOf(r.startNode) {
			r.startNode, r.startOffset = parent, index
		}
		if node.IsInclusiveAncestorOf(r.endNode) {
			r.endNode, r.endOffset = parent, index
		}
		if r.startNode == parent && r.startOffset > index {
			r.startOffset--
		}
		if r.endNode == parent && r.endOffset > index {
			r.endOffset--
		}
	})
}

func (d *Document) rangesReplaceData(node *Node, offset, count, dataLen int) {
	d.eachRange(func(r *Range) {
		if r.startNode == node {
			if r.startOffset > offset && r.startOffset <= offset+count {
				r.startOffset = offset
			} else if r.startOffset > offset+count {
				r.startOffset += dataLen - count
			}
		}
		if r.endNode == node {
			if r.endOffset > offset && r.endOffset <= offset+count {
				r.endOffset = offset
			} else if r.endOffset > offset+count {
				r.endOffset += dataLen - count
			}
		}
	})
}

func (d *Document) rangesSplit(node, newNode *Node, offset int, parent *Node, index int) {
	d.eachRange(func(r *Range) {
		if r.startNode == node && r.startOffset > offset {
			r.startNode, r.startOffset = newNode, r.startOffset-offset
		}
		if r.endNode == node && r.endOffset > offset {
			r.endNode, r.endOffset = newNode, r.endOffset-offset
		}
		if r.startNode == parent && r.startOffset == index+1 {
			r.startOffset++
		}
		if r.endNode == parent && r.endOffset == index+1 {
			r.endOffset++
		}
	})
}

func (d *Document) rangesMerge(node, cur *Node, length int) {
	idx := cur.Index()
	parent := cur.Parent
	d.eachRange(func(r *Range) {
		if r.startNode == cur {
			r.startNode, r.startOffset = node, r.startOffset+length
		}
		if r.endNode == cur {
			r.endNode, r.endOffset = node, r.endOffset+length
		}
		if r.startNode == parent && r.startOffset == idx {
			r.startNode, r.startOffset = node, length
		}
		if r.endNode == parent && r.endOffset == idx {
			r.endNode, r.endOffset = node, length
		}
	})
}
