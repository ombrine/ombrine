// Package xpath implements XPath 1.0 over the dom tree: the expression
// lexer and parser, the evaluator with every axis, node test, predicate
// and operator, and the core function library. It follows Chromium's
// behaviour where browsers differ: name tests match HTML elements and
// their attributes ASCII case-insensitively in HTML documents and never
// match non-HTML elements without a prefix there, node-sets keep the
// order in which the steps produced them (reverse axes give reverse
// document order) until a caller asks for document order, numbers are
// printed with six significant digits, the namespace axis is empty, and
// string functions count UTF-16 code units.
//
// Untrusted expressions are bounded: their length, nesting depth, the
// evaluation work, node-set sizes and string lengths are capped, and the
// evaluation polls the document's interrupt hook. The package has no
// JavaScript knowledge; webapi/xpath.go binds it to document.evaluate.
package xpath

import (
	"browser/dom"
)

// Limits on untrusted expressions.
const (
	// MaxExprLen is the longest expression accepted, in bytes.
	MaxExprLen = 256 << 10
	// MaxDepth is the deepest nesting of parentheses, predicates,
	// function arguments and filter paths.
	MaxDepth = 1000
	// MaxWork is the evaluation budget: node visits, predicate and
	// function evaluations and string bytes produced, in units.
	MaxWork = 1 << 25
	// MaxNodeSet is the largest node-set an evaluation may build.
	MaxNodeSet = 1 << 21
	// MaxString is the longest string an evaluation may build, in bytes.
	MaxString = 1 << 24
)

// Node is an XPath node: a tree node, or an attribute.
type Node struct {
	// N is the tree node, or the owner element of attribute A (nil for
	// a detached attribute).
	N *dom.Node
	// A is non-nil for an attribute node: it points into N.Attrs, or at
	// a detached attribute when N is nil. Attribute pointers are valid
	// until the owner element's attributes change: callers convert
	// result nodes before running other code.
	A *dom.Attr
}

// TreeNode returns the Node for tree node n.
func TreeNode(n *dom.Node) Node { return Node{N: n} }

// AttrNode returns the Node for attribute i of element el.
func AttrNode(el *dom.Node, i int) Node { return Node{N: el, A: &el.Attrs[i]} }

// IsAttr reports whether x is an attribute node.
func (x Node) IsAttr() bool { return x.A != nil }

// AttrIndex returns the index of attribute node x in its owner's Attrs
// (-1 if x is not an attribute of a live element).
func (x Node) AttrIndex() int {
	if x.A == nil || x.N == nil {
		return -1
	}
	for i := range x.N.Attrs {
		if &x.N.Attrs[i] == x.A {
			return i
		}
	}
	return -1
}

// Kind is the type of an XPath value.
type Kind uint8

const (
	NodeSetKind Kind = iota
	NumberKind
	StringKind
	BooleanKind
)

// Value is the result of an XPath expression.
type Value struct {
	Kind  Kind
	Num   float64
	Str   string
	Bool  bool
	Nodes []Node // node-set in production order (see SortDocumentOrder)
}

// ErrorKind classifies errors.
type ErrorKind uint8

const (
	// ErrSyntax: the expression is not valid XPath (DOMException
	// SyntaxError in browsers).
	ErrSyntax ErrorKind = iota
	// ErrNamespace: a prefix could not be resolved (NamespaceError).
	ErrNamespace
	// ErrType: an operand that must be a node-set was not one (Chromium
	// throws a SyntaxError "Type conversion failed...").
	ErrType
	// ErrLimit: the evaluation exceeded a resource limit.
	ErrLimit
	// ErrInterrupted: the document's interrupt hook stopped the work.
	ErrInterrupted
)

// Error is the error type returned by Compile and Evaluate.
type Error struct {
	Kind ErrorKind
	Msg  string
}

func (e *Error) Error() string { return "xpath: " + e.Msg }

// Resolver maps a namespace prefix to a namespace URI; ok false means
// the prefix is unknown (a NamespaceError).
type Resolver func(prefix string) (uri string, ok bool)

// Expr is a compiled expression. It holds no evaluation state and may be
// evaluated many times.
type Expr struct {
	root expr
	src  string
}

// String returns the source of the expression.
func (e *Expr) String() string { return e.src }

// Compile parses an expression. resolve may be nil (any prefix is then
// a namespace error).
func Compile(src string, resolve Resolver) (*Expr, error) {
	if len(src) > MaxExprLen {
		return nil, &Error{ErrSyntax, "expression too long"}
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, resolve: resolve}
	root, err := p.parse()
	if err != nil {
		return nil, err
	}
	return &Expr{root: root, src: src}, nil
}

// Options controls an evaluation.
type Options struct {
	// Doc is the context node's owner document when ctx is a detached
	// attribute (ctx.N == nil), used by id().
	Doc *dom.Document
	// Poller, if set, is ticked during the evaluation; once it reports
	// true the evaluation stops with ErrInterrupted.
	Poller *dom.Poller
	// MaxWork overrides the package MaxWork when positive (tests).
	MaxWork int
	// Convert converts the result to kind As (NumberKind, StringKind or
	// BooleanKind) within the evaluation's limits.
	Convert bool
	As      Kind
	// Sort puts a node-set result in document order; FirstOnly reduces
	// it to its first node in document order (at most one node).
	Sort, FirstOnly bool
}

// Evaluate evaluates e with context node ctx.
func (e *Expr) Evaluate(ctx Node, opt *Options) (v Value, err error) {
	ev := &evaluator{maxWork: MaxWork}
	if opt != nil {
		ev.doc = opt.Doc
		ev.poll = opt.Poller
		if opt.MaxWork > 0 {
			ev.maxWork = opt.MaxWork
		}
	}
	defer func() {
		if r := recover(); r != nil {
			a, ok := r.(abort)
			if !ok {
				panic(r)
			}
			v, err = Value{}, a.err
		}
	}()
	v = e.root.eval(ev, &evalCtx{node: ctx, pos: 1, size: 1})
	if opt != nil {
		if opt.Convert {
			v = ev.convert(v, opt.As)
		}
		if v.Kind == NodeSetKind && len(v.Nodes) > 1 {
			switch {
			case opt.FirstOnly:
				v.Nodes = []Node{ev.orderer().first(v.Nodes)}
			case opt.Sort:
				ev.orderer().sort(v.Nodes)
			}
		}
	}
	return v, nil
}

// SortDocumentOrder sorts nodes into document order in place. Nodes of
// different trees are ordered consistently but arbitrarily.
func SortDocumentOrder(nodes []Node) {
	if len(nodes) < 2 {
		return
	}
	o := newOrderer(nil)
	o.sort(nodes)
}

// FirstInDocumentOrder returns the node of nodes that comes first in
// document order (ok false for an empty set).
func FirstInDocumentOrder(nodes []Node) (Node, bool) {
	if len(nodes) == 0 {
		return Node{}, false
	}
	return newOrderer(nil).first(nodes), true
}
