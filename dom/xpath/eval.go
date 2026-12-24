package xpath

import (
	"math"
	"slices"
	"strings"

	"browser/dom"
)

type abort struct{ err error }

type evaluator struct {
	work, maxWork int
	doc           *dom.Document
	poll          *dom.Poller
	ord           *orderer
}

type evalCtx struct {
	node      Node
	pos, size int
}

var (
	errLimit       = &Error{ErrLimit, "evaluation exceeds the resource limits"}
	errInterrupted = &Error{ErrInterrupted, "evaluation interrupted"}
	errType        = &Error{ErrType, "type conversion failed"}
)

// tick charges n units of work.
func (ev *evaluator) tick(n int) {
	if ev == nil {
		return
	}
	ev.work += n
	if ev.work > ev.maxWork {
		panic(abort{errLimit})
	}
	if ev.poll != nil && ev.poll.TickN(n) {
		panic(abort{errInterrupted})
	}
}

// chargeBytes charges the work of building n bytes of a new string. At
// one unit per bytesPerUnit bytes, the work budget also caps the string
// memory an evaluation can allocate (MaxWork*bytesPerUnit bytes in all).
func (ev *evaluator) chargeBytes(n int) { ev.tick(n / bytesPerUnit) }

const bytesPerUnit = 4

func (ev *evaluator) checkSize(n int) {
	if ev != nil && n > MaxNodeSet {
		panic(abort{errLimit})
	}
}

func (ev *evaluator) checkString(n int) {
	if ev != nil && n > MaxString {
		panic(abort{errLimit})
	}
}

func typeError() { panic(abort{errType}) }

func (ev *evaluator) orderer() *orderer {
	if ev.ord == nil {
		ev.ord = newOrderer(ev)
	}
	return ev.ord
}

// ---------------------------------------------------------------------------
// Expressions

type flags uint8

const (
	flagPos  flags = 1 << iota // uses position() outside nested paths
	flagSize                   // uses last() outside nested paths
)

type expr interface {
	eval(ev *evaluator, c *evalCtx) Value
}

func flagsOf(e expr) flags {
	switch x := e.(type) {
	case *negExpr:
		return x.flags
	case *logicExpr:
		return x.flags
	case *chainExpr:
		return x.flags
	case *unionExpr:
		return x.flags
	case *filterExpr:
		return x.flags
	case *filterPath:
		return x.flags
	case *callExpr:
		return x.flags
	}
	return 0
}

func typeOf(e expr) resultType {
	switch x := e.(type) {
	case *literal:
		switch x.v.Kind {
		case NumberKind:
			return rtNumber
		case BooleanKind:
			return rtBoolean
		}
		return rtString
	case *negExpr:
		return rtNumber
	case *logicExpr:
		return rtBoolean
	case *chainExpr:
		if x.ops[0] <= opGe {
			return rtBoolean
		}
		return rtNumber
	case *callExpr:
		return x.fn.rt
	}
	return rtNodeSet
}

type literal struct{ v Value }

func (l *literal) eval(*evaluator, *evalCtx) Value { return l.v }

type negExpr struct {
	x     expr
	odd   bool
	flags flags
}

func (n *negExpr) eval(ev *evaluator, c *evalCtx) Value {
	f := ev.toNumber(n.x.eval(ev, c))
	if n.odd {
		f = -f
	}
	return num(f)
}

type logicExpr struct {
	or    bool
	terms []expr
	flags flags
}

func newLogic(or bool, terms []expr) *logicExpr {
	l := &logicExpr{or: or, terms: terms}
	for _, t := range terms {
		l.flags |= flagsOf(t)
	}
	return l
}

func (l *logicExpr) eval(ev *evaluator, c *evalCtx) Value {
	for _, t := range l.terms {
		ev.tick(1)
		if ev.toBool(t.eval(ev, c)) == l.or {
			return boolean(l.or)
		}
	}
	return boolean(!l.or)
}

type op uint8

const (
	opEq op = iota
	opNe
	opLt
	opLe
	opGt
	opGe
	opAdd
	opSub
	opMul
	opDiv
	opMod
)

func opOf(s string) op {
	switch s {
	case "=":
		return opEq
	case "!=":
		return opNe
	case "<":
		return opLt
	case "<=":
		return opLe
	case ">":
		return opGt
	case ">=":
		return opGe
	case "+":
		return opAdd
	case "-":
		return opSub
	case "*":
		return opMul
	case "div":
		return opDiv
	}
	return opMod
}

// chainExpr is a left-associative chain of operators of one precedence
// level: first op[0] rest[0] op[1] rest[1] ...
type chainExpr struct {
	first expr
	ops   []op
	rest  []expr
	flags flags
}

func (c *chainExpr) finish() {
	c.flags = flagsOf(c.first)
	for _, r := range c.rest {
		c.flags |= flagsOf(r)
	}
}

func (ch *chainExpr) eval(ev *evaluator, c *evalCtx) Value {
	v := ch.first.eval(ev, c)
	for i, o := range ch.ops {
		ev.tick(1)
		r := ch.rest[i].eval(ev, c)
		if o <= opGe {
			v = boolean(ev.compare(o, v, r))
			continue
		}
		a, b := ev.toNumber(v), ev.toNumber(r)
		switch o {
		case opAdd:
			v = num(a + b)
		case opSub:
			v = num(a - b)
		case opMul:
			v = num(a * b)
		case opDiv:
			v = num(a / b)
		default:
			v = num(math.Mod(a, b))
		}
	}
	return v
}

type unionExpr struct {
	terms []expr
	flags flags
}

func (u *unionExpr) eval(ev *evaluator, c *evalCtx) Value {
	res := u.terms[0].eval(ev, c)
	if res.Kind != NodeSetKind {
		typeError()
	}
	var seen map[Node]struct{}
	for _, t := range u.terms[1:] {
		ev.tick(1)
		r := t.eval(ev, c)
		if r.Kind != NodeSetKind {
			typeError()
		}
		if len(r.Nodes) == 0 {
			continue
		}
		if seen == nil {
			seen = make(map[Node]struct{}, len(res.Nodes)+len(r.Nodes))
			for _, n := range res.Nodes {
				seen[n] = struct{}{}
			}
		}
		ev.tick(len(r.Nodes))
		for _, n := range r.Nodes {
			if _, dup := seen[n]; !dup {
				seen[n] = struct{}{}
				res.Nodes = append(res.Nodes, n)
			}
		}
		ev.checkSize(len(res.Nodes))
	}
	return res
}

type locationPath struct {
	absolute bool
	steps    []*step
}

func (lp *locationPath) eval(ev *evaluator, c *evalCtx) Value {
	start := c.node
	if lp.absolute {
		start = rootOf(start)
	}
	return nodeSet(ev.evalSteps(lp.steps, []Node{start}))
}

// rootOf returns the root for an absolute path: the root of the node's
// tree (the Document for light-DOM nodes, the ShadowRoot for shadow-tree
// nodes, the tree root for disconnected nodes, or the detached attribute
// itself as in Chromium).
func rootOf(x Node) Node {
	if x.N == nil {
		return x // detached attribute
	}
	return Node{N: x.N.Root()}
}

type filterExpr struct {
	primary expr
	preds   []pred
	flags   flags
}

func (f *filterExpr) eval(ev *evaluator, c *evalCtx) Value {
	v := f.primary.eval(ev, c)
	if v.Kind != NodeSetKind {
		typeError()
	}
	nodes := v.Nodes
	ev.orderer().sort(nodes)
	for _, p := range f.preds {
		nodes = ev.filterPred(p, nodes)
	}
	return nodeSet(nodes)
}

type filterPath struct {
	filter expr
	path   *locationPath
	flags  flags
}

func (fp *filterPath) eval(ev *evaluator, c *evalCtx) Value {
	v := fp.filter.eval(ev, c)
	if v.Kind != NodeSetKind {
		typeError()
	}
	return nodeSet(ev.evalSteps(fp.path.steps, v.Nodes))
}

func num(f float64) Value        { return Value{Kind: NumberKind, Num: f} }
func str(s string) Value         { return Value{Kind: StringKind, Str: s} }
func boolean(b bool) Value       { return Value{Kind: BooleanKind, Bool: b} }
func nodeSet(nodes []Node) Value { return Value{Kind: NodeSetKind, Nodes: nodes} }

// ---------------------------------------------------------------------------
// Steps

// filterPred keeps the nodes for which p is true, with proximity
// positions in the order of nodes. It filters in place.
func (ev *evaluator) filterPred(p pred, nodes []Node) []Node {
	size := len(nodes)
	kept := nodes[:0]
	c := evalCtx{size: size}
	for j, x := range nodes {
		ev.tick(1)
		c.node, c.pos = x, j+1
		v := p.e.eval(ev, &c)
		var ok bool
		if v.Kind == NumberKind {
			ok = v.Num == float64(j+1)
		} else {
			ok = ev.toBool(v)
		}
		if ok {
			kept = append(kept, x)
		}
	}
	return kept
}

// evalSteps applies steps to the context nodes like Chromium's
// LocationPath::Evaluate: results keep their production order, the
// first occurrence of a node wins.
func (ev *evaluator) evalSteps(steps []*step, nodes []Node) []Node {
	for _, s := range steps {
		// child, attribute and self steps of distinct nodes never
		// produce a node twice
		dedup := len(nodes) > 1 && s.axis != axisChild && s.axis != axisAttribute && s.axis != axisSelf
		var seen map[Node]struct{}
		if dedup {
			seen = make(map[Node]struct{})
		}
		var out []Node
		var scratch []Node
		for _, n := range nodes {
			start := len(out)
			if len(s.preds) == 0 {
				out = ev.axisNodes(s.axis, n, &s.test, out)
			} else {
				scratch = ev.axisNodes(s.axis, n, &s.test, scratch[:0])
				for _, p := range s.preds {
					scratch = ev.filterPred(p, scratch)
				}
				out = append(out, scratch...)
			}
			if dedup {
				kept := out[:start]
				for _, x := range out[start:] {
					if _, dup := seen[x]; !dup {
						seen[x] = struct{}{}
						kept = append(kept, x)
					}
				}
				out = kept
			}
			ev.checkSize(len(out))
		}
		nodes = out
		if len(nodes) == 0 {
			break
		}
	}
	return nodes
}

// match reports whether x passes test t on an axis whose principal node
// type is attribute (attr) or element.
func match(t *nodeTest, x Node, attr bool) bool {
	switch t.kind {
	case testAny:
		return true
	case testText:
		return x.A == nil && (x.N.Type == dom.TextNode || x.N.Type == dom.CDATASectionNode)
	case testComment:
		return x.A == nil && x.N.Type == dom.CommentNode
	case testPI:
		return x.A == nil && x.N.Type == dom.ProcessingInstructionNode && (t.local == "" || x.N.Target == t.local)
	}
	if attr {
		a := x.A
		if a == nil || a.Namespace == dom.NamespaceXMLNS {
			return false
		}
		if t.local == "*" {
			return t.ns == "" || a.Namespace == t.ns
		}
		if el := x.N; el != nil && !t.hasNS && a.Namespace == "" && el.Namespace == dom.NamespaceHTML &&
			el.OwnerDocument != nil && el.OwnerDocument.IsHTML {
			return equalFoldASCII(a.Name, t.local)
		}
		return a.Name == t.local && a.Namespace == t.ns
	}
	el := x.N
	if x.A != nil || el.Type != dom.ElementNode {
		return false
	}
	if t.local == "*" {
		return t.ns == "" || t.ns == el.Namespace
	}
	if el.OwnerDocument != nil && el.OwnerDocument.IsHTML {
		if el.Namespace == dom.NamespaceHTML {
			// unprefixed names match HTML elements case-insensitively
			return equalFoldASCII(el.LocalName, t.local) && (!t.hasNS || t.ns == dom.NamespaceHTML)
		}
		// an unprefixed name never matches a non-HTML element here
		return t.hasNS && el.LocalName == t.local && t.ns == el.Namespace
	}
	return el.LocalName == t.local && t.ns == el.Namespace
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// axisNodes appends the nodes of axis a from ctx that pass test t, in
// axis order (reverse document order for reverse axes), to out.
func (ev *evaluator) axisNodes(a axis, ctx Node, t *nodeTest, out []Node) []Node {
	attrAxis := a == axisAttribute
	add := func(x Node) {
		if match(t, x, attrAxis) {
			out = append(out, x)
			if len(out) > MaxNodeSet {
				panic(abort{errLimit})
			}
		}
	}
	addTree := func(n *dom.Node) {
		ev.tick(1)
		if match(t, Node{N: n}, false) {
			out = append(out, Node{N: n})
			if len(out) > MaxNodeSet {
				panic(abort{errLimit})
			}
		}
	}
	// descendants appends n's descendants in document order.
	descendants := func(n *dom.Node) {
		for c := n.FirstChild; c != nil; {
			addTree(c)
			if c.FirstChild != nil {
				c = c.FirstChild
				continue
			}
			for c != n && c.NextSibling == nil {
				c = c.Parent
			}
			if c == n {
				break
			}
			c = c.NextSibling
		}
	}
	n := ctx.N
	switch a {
	case axisChild:
		if ctx.A != nil {
			return out
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			addTree(c)
		}
	case axisDescendant:
		if ctx.A != nil {
			return out
		}
		descendants(n)
	case axisDescendantOrSelf:
		ev.tick(1)
		add(ctx)
		if ctx.A != nil {
			return out
		}
		descendants(n)
	case axisParent:
		if ctx.A != nil {
			if n != nil {
				addTree(n)
			}
		} else if n.Parent != nil {
			addTree(n.Parent)
		}
	case axisAncestor, axisAncestorOrSelf:
		if a == axisAncestorOrSelf {
			ev.tick(1)
			add(ctx)
		}
		p := n
		if ctx.A == nil {
			p = n.Parent
		}
		for ; p != nil; p = p.Parent {
			addTree(p)
		}
	case axisFollowingSibling:
		if ctx.A != nil {
			return out
		}
		for c := n.NextSibling; c != nil; c = c.NextSibling {
			addTree(c)
		}
	case axisPrecedingSibling:
		if ctx.A != nil {
			return out
		}
		for c := n.PrevSibling; c != nil; c = c.PrevSibling {
			addTree(c)
		}
	case axisFollowing:
		if n == nil {
			return out
		}
		if ctx.A != nil {
			// everything after the owner element, its descendants included
			descendants(n)
		}
		for p := n; p != nil && p.Parent != nil; p = p.Parent {
			for s := p.NextSibling; s != nil; s = s.NextSibling {
				addTree(s)
				descendants(s)
			}
		}
	case axisPreceding:
		if n == nil {
			return out
		}
		// reverse document order, ancestors excluded
		for x := n; x.Parent != nil; x = x.Parent {
			for s := x.PrevSibling; s != nil; s = s.PrevSibling {
				// s's subtree in reverse document order: last descendant first
				d := s
				for d.LastChild != nil {
					d = d.LastChild
				}
				for {
					addTree(d)
					if d == s {
						break
					}
					if d.PrevSibling != nil {
						d = d.PrevSibling
						for d.LastChild != nil {
							d = d.LastChild
						}
					} else {
						d = d.Parent
					}
				}
			}
		}
	case axisAttribute:
		if ctx.A != nil || n.Type != dom.ElementNode {
			return out
		}
		ev.tick(len(n.Attrs))
		for i := range n.Attrs {
			add(Node{N: n, A: &n.Attrs[i]})
		}
	case axisNamespace:
		// not supported (Chromium): always empty
	case axisSelf:
		ev.tick(1)
		add(ctx)
	}
	return out
}

// ---------------------------------------------------------------------------
// Conversions

func (ev *evaluator) toBool(v Value) bool {
	switch v.Kind {
	case NodeSetKind:
		return len(v.Nodes) > 0
	case NumberKind:
		return v.Num != 0 && !math.IsNaN(v.Num)
	case StringKind:
		return v.Str != ""
	}
	return v.Bool
}

func (ev *evaluator) toNumber(v Value) float64 {
	switch v.Kind {
	case NumberKind:
		return v.Num
	case BooleanKind:
		if v.Bool {
			return 1
		}
		return 0
	}
	return stringToNumber(ev.toString(v))
}

func (ev *evaluator) toString(v Value) string {
	switch v.Kind {
	case StringKind:
		return v.Str
	case NumberKind:
		return numberToString(v.Num)
	case BooleanKind:
		if v.Bool {
			return "true"
		}
		return "false"
	}
	if len(v.Nodes) == 0 {
		return ""
	}
	var first Node
	if ev != nil {
		first = ev.orderer().first(v.Nodes)
	} else {
		first = newOrderer(nil).first(v.Nodes)
	}
	return ev.stringValue(first)
}

// stringValue is the XPath string-value of a node.
func (ev *evaluator) stringValue(x Node) string {
	if x.A != nil {
		return x.A.Value
	}
	n := x.N
	switch n.Type {
	case dom.TextNode, dom.CDATASectionNode, dom.CommentNode, dom.ProcessingInstructionNode:
		return n.Data
	case dom.ElementNode, dom.DocumentNode, dom.DocumentFragmentNode:
	default:
		return ""
	}
	var b strings.Builder
	var only string // the common single-text-node case allocates nothing
	count := 0
	for c := n.FirstChild; c != nil; {
		ev.tick(1)
		if c.Type == dom.TextNode || c.Type == dom.CDATASectionNode {
			switch count {
			case 0:
				only = c.Data
			case 1:
				b.WriteString(only)
				fallthrough
			default:
				ev.checkString(b.Len() + len(c.Data))
				ev.chargeBytes(len(c.Data))
				b.WriteString(c.Data)
			}
			count++
		}
		if c.FirstChild != nil {
			c = c.FirstChild
			continue
		}
		for c != n && c.NextSibling == nil {
			c = c.Parent
		}
		if c == n {
			break
		}
		c = c.NextSibling
	}
	if count <= 1 {
		return only
	}
	return b.String()
}

// String returns v converted to a string (XPath string()). Unlike
// evaluation it is not bounded: use Options.Convert for untrusted input.
func (v Value) String() string { return (*evaluator)(nil).toString(v) }

// Number returns v converted to a number (XPath number()).
func (v Value) Number() float64 { return (*evaluator)(nil).toNumber(v) }

// Boolean returns v converted to a boolean (XPath boolean()).
func (v Value) Boolean() bool { return (*evaluator)(nil).toBool(v) }

// convert converts v to kind k.
func (ev *evaluator) convert(v Value, k Kind) Value {
	switch k {
	case NumberKind:
		return num(ev.toNumber(v))
	case StringKind:
		return str(ev.toString(v))
	case BooleanKind:
		return boolean(ev.toBool(v))
	}
	return v
}

// ---------------------------------------------------------------------------
// Comparisons (XPath 1.0 section 3.4)

func cmpNum(o op, a, b float64) bool {
	switch o {
	case opEq:
		return a == b
	case opNe:
		return a != b
	case opLt:
		return a < b
	case opLe:
		return a <= b
	case opGt:
		return a > b
	}
	return a >= b
}

// compareAtoms compares two values none of which is a node-set.
func (ev *evaluator) compareAtoms(o op, l, r Value) bool {
	if o == opEq || o == opNe {
		var eq bool
		switch {
		case l.Kind == BooleanKind || r.Kind == BooleanKind:
			eq = ev.toBool(l) == ev.toBool(r)
		case l.Kind == NumberKind || r.Kind == NumberKind:
			eq = ev.toNumber(l) == ev.toNumber(r)
		default:
			eq = ev.toString(l) == ev.toString(r)
		}
		return eq == (o == opEq)
	}
	return cmpNum(o, ev.toNumber(l), ev.toNumber(r))
}

// swap returns the operator for swapped operands.
func swap(o op) op {
	switch o {
	case opLt:
		return opGt
	case opLe:
		return opGe
	case opGt:
		return opLt
	case opGe:
		return opLe
	}
	return o
}

func (ev *evaluator) compare(o op, l, r Value) bool {
	if l.Kind != NodeSetKind && r.Kind != NodeSetKind {
		return ev.compareAtoms(o, l, r)
	}
	if l.Kind != NodeSetKind {
		l, r, o = r, l, swap(o)
	}
	// l is a node-set
	switch r.Kind {
	case NodeSetKind:
		return ev.compareSets(o, l.Nodes, r.Nodes)
	case BooleanKind:
		return ev.compareAtoms(o, boolean(len(l.Nodes) > 0), r)
	case NumberKind:
		for _, x := range l.Nodes {
			ev.tick(1)
			if cmpNum(o, stringToNumber(ev.stringValue(x)), r.Num) {
				return true
			}
		}
		return false
	}
	// string
	for _, x := range l.Nodes {
		ev.tick(1)
		if ev.compareAtoms(o, str(ev.stringValue(x)), r) {
			return true
		}
	}
	return false
}

// compareSets compares two node-sets in linear time: a set lookup for
// = and !=, extremes for the relational operators.
func (ev *evaluator) compareSets(o op, a, b []Node) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	ev.tick(len(a) + len(b))
	switch o {
	case opEq:
		set := make(map[string]struct{}, len(b))
		for _, y := range b {
			set[ev.stringValue(y)] = struct{}{}
		}
		for _, x := range a {
			if _, ok := set[ev.stringValue(x)]; ok {
				return true
			}
		}
		return false
	case opNe:
		// true unless every string of both sets is the same one
		first := ev.stringValue(a[0])
		for _, x := range a[1:] {
			if ev.stringValue(x) != first {
				return true
			}
		}
		for _, y := range b {
			if ev.stringValue(y) != first {
				return true
			}
		}
		return false
	}
	// exists x in a, y in b with x o y  <=>  extreme(a) o extreme(b)
	minMax := func(s []Node) (lo, hi float64, ok bool) {
		lo, hi = math.Inf(1), math.Inf(-1)
		for _, x := range s {
			f := stringToNumber(ev.stringValue(x))
			if math.IsNaN(f) {
				continue
			}
			ok = true
			lo, hi = math.Min(lo, f), math.Max(hi, f)
		}
		return
	}
	aLo, aHi, okA := minMax(a)
	bLo, bHi, okB := minMax(b)
	if !okA || !okB {
		return false
	}
	switch o {
	case opLt:
		return aLo < bHi
	case opLe:
		return aLo <= bHi
	case opGt:
		return aHi > bLo
	}
	return aHi >= bLo
}

// ---------------------------------------------------------------------------
// Document order

type orderer struct {
	ev     *evaluator
	idx    map[*dom.Node]int32    // child index, for children of indexed parents
	done   map[*dom.Node]struct{} // indexed parents
	roots  map[*dom.Node]int      // rank of tree roots seen
	attrs  map[*dom.Attr]int32    // attribute index, for elements in attrEl
	attrEl map[*dom.Node]struct{} // elements whose attributes are indexed
	ca, cb []*dom.Node
}

func newOrderer(ev *evaluator) *orderer {
	return &orderer{ev: ev}
}

func (o *orderer) chain(n *dom.Node, buf []*dom.Node) []*dom.Node {
	buf = buf[:0]
	for x := n; x != nil; x = x.Parent {
		buf = append(buf, x)
	}
	o.ev.tick(len(buf))
	return buf
}

func (o *orderer) childIndex(x *dom.Node) int32 {
	p := x.Parent
	if o.done == nil {
		o.done = map[*dom.Node]struct{}{}
		o.idx = map[*dom.Node]int32{}
	}
	if _, ok := o.done[p]; !ok {
		o.done[p] = struct{}{}
		var i int32
		for c := p.FirstChild; c != nil; c = c.NextSibling {
			o.idx[c] = i
			i++
		}
		o.ev.tick(int(i))
	}
	return o.idx[x]
}

// attrIndex returns the index of attribute node x in its owner's Attrs,
// indexing all of them once so that sorting many attributes of one
// element stays linear per comparison.
func (o *orderer) attrIndex(x Node) int32 {
	el := x.N
	if o.attrEl == nil {
		o.attrEl = map[*dom.Node]struct{}{}
		o.attrs = map[*dom.Attr]int32{}
	}
	if _, ok := o.attrEl[el]; !ok {
		o.attrEl[el] = struct{}{}
		for i := range el.Attrs {
			o.attrs[&el.Attrs[i]] = int32(i)
		}
		o.ev.tick(len(el.Attrs))
	}
	if i, ok := o.attrs[x.A]; ok {
		return i
	}
	return -1
}

func (o *orderer) rootRank(r *dom.Node) int {
	if o.roots == nil {
		o.roots = map[*dom.Node]int{}
	}
	k, ok := o.roots[r]
	if !ok {
		k = len(o.roots)
		o.roots[r] = k
	}
	return k
}

// cmp orders a and b in document order (-1, 0, 1).
func (o *orderer) cmp(a, b Node) int {
	if a == b {
		return 0
	}
	na, nb := a.N, b.N
	if na == nil || nb == nil { // a detached attribute comes first
		switch {
		case na == nil && nb == nil:
			return 0
		case na == nil:
			return -1
		}
		return 1
	}
	if na == nb {
		// an element precedes its attributes, which keep their order
		switch {
		case a.A == nil:
			return -1
		case b.A == nil:
			return 1
		}
		return cmpInt(int(o.attrIndex(a)), int(o.attrIndex(b)))
	}
	o.ca = o.chain(na, o.ca)
	o.cb = o.chain(nb, o.cb)
	ca, cb := o.ca, o.cb
	i, j := len(ca)-1, len(cb)-1
	if ca[i] != cb[j] {
		return cmpInt(o.rootRank(ca[i]), o.rootRank(cb[j]))
	}
	for i >= 0 && j >= 0 && ca[i] == cb[j] {
		i--
		j--
	}
	switch {
	case i < 0: // na is an ancestor of nb (its attributes precede nb too)
		return -1
	case j < 0:
		return 1
	}
	return cmpInt(int(o.childIndex(ca[i])), int(o.childIndex(cb[j])))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (o *orderer) sort(nodes []Node) {
	if len(nodes) < 2 {
		return
	}
	// production order is often document order already
	sorted := true
	for i := 1; i < len(nodes); i++ {
		if o.cmp(nodes[i-1], nodes[i]) > 0 {
			sorted = false
			break
		}
	}
	if !sorted {
		slices.SortFunc(nodes, o.cmp)
	}
}

func (o *orderer) first(nodes []Node) Node {
	best := nodes[0]
	for _, x := range nodes[1:] {
		if o.cmp(x, best) < 0 {
			best = x
		}
	}
	return best
}
