package webapi

import (
	"errors"

	"browser/dom"
	"browser/dom/xpath"
	"browser/js"
)

// XPath (DOM Standard "Interface XPathEvaluator" and friends): the
// XPathEvaluator mixin on Document, XPathEvaluator, XPathExpression and
// XPathResult over package dom/xpath, with Chromium's errors and result
// orders.

// XPathResult types.
const (
	xpAny uint16 = iota
	xpNumber
	xpString
	xpBoolean
	xpUnorderedIterator
	xpOrderedIterator
	xpUnorderedSnapshot
	xpOrderedSnapshot
	xpAnyUnordered
	xpFirstOrdered
)

var xpathResultConsts = []string{"ANY_TYPE", "NUMBER_TYPE", "STRING_TYPE", "BOOLEAN_TYPE",
	"UNORDERED_NODE_ITERATOR_TYPE", "ORDERED_NODE_ITERATOR_TYPE", "UNORDERED_NODE_SNAPSHOT_TYPE",
	"ORDERED_NODE_SNAPSHOT_TYPE", "ANY_UNORDERED_NODE_TYPE", "FIRST_ORDERED_NODE_TYPE"}

// xpathItem is a result node: a tree node (wrapped on access) or an
// attribute (wrapped when the result is made, attribute pointers being
// short-lived).
type xpathItem struct {
	n *dom.Node
	v js.Value
}

type xpathResultHost struct {
	typ  uint16
	num  float64
	str  string
	b    bool
	set  []xpathItem
	pos  int
	muts *xpathMutations // iterators: mutation count of the context's document
	seen uint64
}

type xpathExprHost struct{ e *xpath.Expr }

type xpathEvaluatorHost struct{}

// xpathMutations counts the mutations of a document, which invalidate
// its iterator results (Chromium: DOM tree version; any child list,
// attribute or character data change).
type xpathMutations struct{ n uint64 }

type xpathMutationsKey struct{}

func xpathMutationCounter(d *dom.Document) *xpathMutations {
	return d.Attached(xpathMutationsKey{}, func() any {
		m := &xpathMutations{}
		d.AddObserver(func(dom.MutationRecord) { m.n++ })
		return m
	}).(*xpathMutations)
}

func (w *Window) installXPath() {
	r := w.DefineClass("XPathResult", "", nil, 0)
	for i, name := range xpathResultConsts {
		r.Const(name, float64(i))
	}
	rh := func(c *Call) *xpathResultHost { return HostAs[*xpathResultHost](c) }
	r.Getter("resultType", func(c *Call) js.Value { return Int(int(rh(c).typ)) })
	r.Getter("numberValue", func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpNumber {
			c.TypeError("The result type is not a number.")
		}
		return Num(h.num)
	})
	r.Getter("stringValue", func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpString {
			c.TypeError("The result type is not a string.")
		}
		return Str(h.str)
	})
	r.Getter("booleanValue", func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpBoolean {
			c.TypeError("The result type is not a boolean.")
		}
		return Bool(h.b)
	})
	r.Getter("singleNodeValue", func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpAnyUnordered && h.typ != xpFirstOrdered {
			c.TypeError("The result type is not a single node.")
		}
		if len(h.set) == 0 {
			return js.Null
		}
		return w.xpathItemValue(h.set[0])
	})
	r.Getter("invalidIteratorState", func(c *Call) js.Value { return Bool(rh(c).invalid()) })
	r.Getter("snapshotLength", func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpUnorderedSnapshot && h.typ != xpOrderedSnapshot {
			c.TypeError("The result type is not a snapshot.")
		}
		return Int(len(h.set))
	})
	r.Method("iterateNext", 0, func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpUnorderedIterator && h.typ != xpOrderedIterator {
			c.TypeError("The result type is not an iterator.")
		}
		if h.invalid() {
			c.DOMError("InvalidStateError", "The document has mutated since the result was returned.")
		}
		if h.pos >= len(h.set) {
			return js.Null
		}
		h.pos++
		return w.xpathItemValue(h.set[h.pos-1])
	})
	r.Method("snapshotItem", 1, func(c *Call) js.Value {
		h := rh(c)
		if h.typ != xpUnorderedSnapshot && h.typ != xpOrderedSnapshot {
			c.TypeError("The result type is not a snapshot.")
		}
		i := c.ULong(0)
		if uint64(i) >= uint64(len(h.set)) {
			return js.Null
		}
		return w.xpathItemValue(h.set[i])
	})

	x := w.DefineClass("XPathExpression", "", nil, 0)
	x.Method("evaluate", 1, func(c *Call) js.Value {
		h := HostAs[*xpathExprHost](c)
		ctx := w.xpathContext(c.Arg(0))
		if ctx == nil {
			c.TypeError("parameter 1 is not of type 'Node'.")
		}
		typ := uint16(c.ULong(1))
		w.xpathCheckResultArg(c, 2)
		return w.xpathRun(c, h.e, ctx, typ)
	})

	ev := w.DefineClass("XPathEvaluator", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&xpathEvaluatorHost{})
		return js.Undefined
	}, 0)
	w.xpathEvaluatorMixin(ev)
	w.xpathEvaluatorMixin(w.classes["Document"])
}

// xpathEvaluatorMixin adds createExpression, createNSResolver and
// evaluate to cl (Document and XPathEvaluator).
func (w *Window) xpathEvaluatorMixin(cl *Class) {
	cl.Method("createExpression", 1, func(c *Call) js.Value {
		src := c.Str(0)
		resolve := w.xpathResolver(c, 1)
		e := w.xpathCompile(c, src, resolve)
		return w.rt.NewHostObject(w.classes["XPathExpression"].JS, &xpathExprHost{e: e}).Value()
	})
	cl.Method("createNSResolver", 1, func(c *Call) js.Value {
		if w.xpathContext(c.Arg(0)) == nil {
			c.TypeError("parameter 1 is not of type 'Node'.")
		}
		return c.Arg(0) // the node itself (its lookupNamespaceURI resolves)
	})
	cl.Method("evaluate", 2, func(c *Call) js.Value {
		src := c.Str(0)
		ctx := w.xpathContext(c.Arg(1))
		if ctx == nil {
			c.TypeError("parameter 2 is not of type 'Node'.")
		}
		resolve := w.xpathResolver(c, 2)
		typ := uint16(c.ULong(3))
		w.xpathCheckResultArg(c, 4)
		e := w.xpathCompile(c, src, resolve)
		return w.xpathRun(c, e, ctx, typ)
	})
}

func (w *Window) xpathCheckResultArg(c *Call, arg int) {
	if r := c.Arg(arg); !r.IsNullish() {
		if _, ok := ArgHost[*xpathResultHost](c, arg); !ok {
			c.TypeError("parameter %d is not of type 'XPathResult'.", arg+1)
		}
	}
}

// xpathResolver converts argument resolverArg (a function, an object
// with lookupNamespaceURI, or null/undefined) into an xpath.Resolver.
func (w *Window) xpathResolver(c *Call, resolverArg int) xpath.Resolver {
	rv := c.Arg(resolverArg)
	if rv.IsNullish() {
		return nil
	}
	if !rv.IsObject() {
		c.TypeError("parameter %d is not of type 'Object'.", resolverArg+1)
	}
	return func(prefix string) (string, bool) {
		fn, this := rv, js.Undefined
		if !rv.IsCallable() {
			m, err := rv.Object().Get(w.rt, "lookupNamespaceURI")
			if err != nil {
				w.reportException(err)
				return "", false
			}
			if !m.IsCallable() {
				w.reportException(w.toJSError(TypeErr("Property 'lookupNamespaceURI' is not callable.")))
				return "", false
			}
			fn, this = m, rv
		}
		// WebIDL callback interface: report exceptions to the global and
		// treat the prefix as unresolvable (NamespaceError).
		v, err := w.rt.Call(fn, this, Str(prefix))
		if err != nil {
			w.reportException(err)
			return "", false
		}
		if v.IsNullish() {
			return "", false
		}
		s, err := w.rt.ToString(v)
		if err != nil {
			w.reportException(err)
			return "", false
		}
		return s, true
	}
}

func (w *Window) xpathCompile(c *Call, src string, resolve xpath.Resolver) *xpath.Expr {
	e, err := xpath.Compile(src, resolve)
	if err != nil {
		var xe *xpath.Error
		if errors.As(err, &xe) && xe.Kind == xpath.ErrNamespace {
			c.DOMError("NamespaceError", "The string '"+src+"' contains unresolvable namespaces.")
		}
		c.DOMError("SyntaxError", "The string '"+src+"' is not a valid XPath expression.")
	}
	return e
}

// xpathContext converts a context node argument (a Node or an Attr); nil
// if v is neither. A detached attribute has no owner element: its
// Node has a nil N and a copy of the attribute.
func (w *Window) xpathContext(v js.Value) *xpathCtx {
	o := v.Object()
	if o == nil {
		return nil
	}
	switch h := o.Host().(type) {
	case *dom.Node:
		return &xpathCtx{node: xpath.TreeNode(h), doc: h.OwnerDocument, js: v}
	case *attrHost:
		h.get()
		doc := h.doc
		if doc == nil {
			doc = w.doc
		}
		if i, ok := h.find(); ok {
			return &xpathCtx{node: xpath.AttrNode(h.el, i), doc: h.el.OwnerDocument, js: v}
		}
		at := &dom.Attr{Namespace: h.ns, Prefix: h.prefix, Name: h.local, Value: h.value}
		return &xpathCtx{node: xpath.Node{A: at}, doc: doc, js: v}
	}
	return nil
}

type xpathCtx struct {
	node xpath.Node
	doc  *dom.Document
	js   js.Value // the context node's wrapper (stands for a detached attribute)
}

// xpathRun evaluates e against ctx and wraps the result as an XPathResult.
func (w *Window) xpathRun(c *Call, e *xpath.Expr, ctx *xpathCtx, typ uint16) js.Value {
	// the argument conversions and the resolver ran script since ctx was
	// checked: take the attribute's current slot
	if ctx.node.A != nil {
		if again := w.xpathContext(ctx.js); again != nil {
			ctx = again
		}
	}
	if n := ctx.node.N; n != nil && ctx.node.A == nil {
		switch n.Type {
		case dom.ElementNode, dom.TextNode, dom.CDATASectionNode, dom.CommentNode,
			dom.ProcessingInstructionNode, dom.DocumentNode:
		default:
			c.DOMError("NotSupportedError", "The node provided is '"+n.NodeName()+"', which is not a valid context node type.")
		}
	}
	opt := &xpath.Options{Doc: ctx.doc}
	if ctx.doc != nil {
		p := dom.NewPoller(ctx.doc)
		opt.Poller = &p
	}
	switch typ {
	case xpNumber:
		opt.Convert, opt.As = true, xpath.NumberKind
	case xpString:
		opt.Convert, opt.As = true, xpath.StringKind
	case xpBoolean:
		opt.Convert, opt.As = true, xpath.BooleanKind
	case xpOrderedIterator, xpOrderedSnapshot:
		opt.Sort = true
	case xpFirstOrdered:
		opt.FirstOnly = true
	}
	v, err := e.Evaluate(ctx.node, opt)
	if err != nil {
		var xe *xpath.Error
		errors.As(err, &xe)
		switch {
		case xe != nil && xe.Kind == xpath.ErrType:
			c.DOMError("SyntaxError", "Type conversion failed while evaluating the expression.")
		default:
			c.DOMError("OperationError", "The XPath expression is too expensive to evaluate.")
		}
	}
	h := &xpathResultHost{}
	switch v.Kind {
	case xpath.NumberKind:
		h.typ, h.num = xpNumber, v.Num
	case xpath.StringKind:
		h.typ, h.str = xpString, v.Str
	case xpath.BooleanKind:
		h.typ, h.b = xpBoolean, v.Bool
	default:
		h.typ = xpUnorderedIterator
		switch typ {
		case xpUnorderedIterator, xpOrderedIterator, xpUnorderedSnapshot, xpOrderedSnapshot, xpAnyUnordered, xpFirstOrdered:
			h.typ = typ
		}
		h.set = make([]xpathItem, len(v.Nodes))
		for i, x := range v.Nodes {
			switch {
			case x.A == nil:
				h.set[i].n = x.N
			case x.N == nil:
				h.set[i].v = ctx.js
			default:
				h.set[i].v = w.attrObject(x.N, *x.A)
			}
		}
		if (h.typ == xpUnorderedIterator || h.typ == xpOrderedIterator) && ctx.doc != nil {
			h.muts = xpathMutationCounter(ctx.doc)
			h.seen = h.muts.n
		}
	}
	if v.Kind != xpath.NodeSetKind {
		switch typ {
		case xpUnorderedIterator, xpOrderedIterator, xpUnorderedSnapshot, xpOrderedSnapshot, xpAnyUnordered, xpFirstOrdered:
			c.TypeError("The result is not a node set, and therefore cannot be converted to the desired type.")
		}
	}
	return w.rt.NewHostObject(w.classes["XPathResult"].JS, h).Value()
}

func (h *xpathResultHost) invalid() bool {
	return h.muts != nil && h.muts.n != h.seen
}

func (w *Window) xpathItemValue(it xpathItem) js.Value {
	if it.n != nil {
		return w.Wrap(it.n)
	}
	return it.v
}
