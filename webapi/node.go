package webapi

import (
	"strings"

	"browser/dom"
	"browser/js"
)

func (w *Window) installDOM() {
	w.installNode()
	w.installCollections()
	w.installCharacterData()
	w.installElement()
	w.installDocument()
	w.installGeometry()
	w.installTraversal()
	w.installXPath()
}

// nodeArgs converts (Node or DOMString)... arguments.
func (c *Call) nodeArgs() []any {
	out := make([]any, 0, len(c.Args))
	for _, a := range c.Args {
		if n := c.W.nodeOf(a); n != nil {
			out = append(out, n)
		} else {
			out = append(out, c.W.toStr(a))
		}
	}
	return out
}

func (w *Window) installNode() {
	n := w.DefineClass("Node", "EventTarget", nil, 0)
	for i, name := range []string{"ELEMENT_NODE", "ATTRIBUTE_NODE", "TEXT_NODE", "CDATA_SECTION_NODE",
		"ENTITY_REFERENCE_NODE", "ENTITY_NODE", "PROCESSING_INSTRUCTION_NODE", "COMMENT_NODE", "DOCUMENT_NODE",
		"DOCUMENT_TYPE_NODE", "DOCUMENT_FRAGMENT_NODE", "NOTATION_NODE"} {
		n.Const(name, float64(i+1))
	}
	n.Const("DOCUMENT_POSITION_DISCONNECTED", 1).Const("DOCUMENT_POSITION_PRECEDING", 2).
		Const("DOCUMENT_POSITION_FOLLOWING", 4).Const("DOCUMENT_POSITION_CONTAINS", 8).
		Const("DOCUMENT_POSITION_CONTAINED_BY", 16).Const("DOCUMENT_POSITION_IMPLEMENTATION_SPECIFIC", 32)

	n.Getter("nodeType", func(c *Call) js.Value { return Int(int(c.Node().Type)) })
	n.Getter("nodeName", func(c *Call) js.Value { return Str(c.Node().NodeName()) })
	n.Getter("baseURI", func(c *Call) js.Value {
		x := c.Node()
		if x.OwnerDocument == w.doc {
			return Str(w.baseURL().String())
		}
		return Str(w.nodeBaseURL(x))
	})
	n.Getter("isConnected", func(c *Call) js.Value { return Bool(c.Node().IsConnected()) })
	n.Getter("ownerDocument", func(c *Call) js.Value {
		x := c.Node()
		if x.Type == dom.DocumentNode {
			return js.Null
		}
		return w.Wrap(&x.OwnerDocument.Node)
	})
	n.Getter("parentNode", func(c *Call) js.Value { return w.Wrap(c.Node().Parent) })
	n.Getter("parentElement", func(c *Call) js.Value { return w.Wrap(c.Node().ParentElement()) })
	n.Method("hasChildNodes", 0, func(c *Call) js.Value { return Bool(c.Node().HasChildNodes()) })
	n.Getter("childNodes", func(c *Call) js.Value { return w.childNodes(c.Node()) })
	n.Getter("firstChild", func(c *Call) js.Value { return w.Wrap(c.Node().FirstChild) })
	n.Getter("lastChild", func(c *Call) js.Value { return w.Wrap(c.Node().LastChild) })
	n.Getter("previousSibling", func(c *Call) js.Value { return w.Wrap(c.Node().PrevSibling) })
	n.Getter("nextSibling", func(c *Call) js.Value { return w.Wrap(c.Node().NextSibling) })
	n.Prop("nodeValue", func(c *Call) js.Value {
		v, ok := c.Node().NodeValue()
		return StrOrNull(v, ok)
	}, func(c *Call, v js.Value) {
		s := ""
		if !v.IsNull() {
			s = w.toStr(v)
		}
		c.Node().SetNodeValue(s)
	})
	n.Prop("textContent", func(c *Call) js.Value {
		x := c.Node()
		switch x.Type {
		case dom.DocumentNode, dom.DocumentTypeNode:
			return js.Null
		}
		return Str(x.TextContent())
	}, func(c *Call, v js.Value) {
		s := ""
		if x := c.Node(); isHTMLScript(x) {
			s = w.ttScriptTextSetter(c, x, v, "textContent", true) // trustedtypes.go
		} else if !v.IsNull() {
			s = w.toStr(v)
		}
		c.Node().SetTextContent(s)
	})
	n.Method("normalize", 0, func(c *Call) js.Value { c.Node().Normalize(); return js.Undefined })
	n.Method("cloneNode", 0, func(c *Call) js.Value {
		x := c.Node()
		cl, err := x.CloneNode(c.Bool(0))
		c.Check(err)
		if f := w.OnNodeCloned; f != nil && cl != nil {
			f(x, cl)
		}
		return w.Wrap(cl)
	})
	n.Method("isEqualNode", 1, func(c *Call) js.Value {
		c.Need(1)
		o := c.NullableNode(0)
		return Bool(o != nil && c.Node().IsEqualNode(o))
	})
	n.Method("isSameNode", 1, func(c *Call) js.Value {
		c.Need(1)
		return Bool(c.NullableNode(0) == c.Node())
	})
	n.Method("compareDocumentPosition", 1, func(c *Call) js.Value {
		c.Need(1)
		return Int(c.Node().CompareDocumentPosition(c.NodeArg(0)))
	})
	n.Method("contains", 1, func(c *Call) js.Value {
		c.Need(1)
		o := c.NullableNode(0)
		return Bool(o != nil && c.Node().Contains(o))
	})
	n.Method("lookupPrefix", 1, func(c *Call) js.Value {
		ns, ok := c.NullableStr(0)
		if !ok {
			return js.Null
		}
		p, ok := c.Node().LookupPrefix(ns)
		return StrOrNull(p, ok && p != "")
	})
	n.Method("lookupNamespaceURI", 1, func(c *Call) js.Value {
		p, _ := c.NullableStr(0)
		if ah, ok := c.Host().(*attrHost); ok {
			ah.get()
			if ah.el == nil {
				return js.Null
			}
			ns, ok := ah.el.LookupNamespaceURI(p)
			return StrOrNull(ns, ok && ns != "")
		}
		ns, ok := c.Node().LookupNamespaceURI(p)
		return StrOrNull(ns, ok && ns != "")
	})
	n.Method("isDefaultNamespace", 1, func(c *Call) js.Value {
		ns, _ := c.NullableStr(0)
		return Bool(c.Node().IsDefaultNamespace(ns))
	})
	n.Method("insertBefore", 2, func(c *Call) js.Value {
		c.Need(2)
		node := c.NodeArg(0)
		c.Check(c.Node().InsertBefore(node, c.NullableNode(1)))
		return c.Arg(0)
	})
	n.Method("appendChild", 1, func(c *Call) js.Value {
		c.Need(1)
		c.Check(c.Node().AppendChild(c.NodeArg(0)))
		return c.Arg(0)
	})
	n.Method("replaceChild", 2, func(c *Call) js.Value {
		c.Need(2)
		c.Check(c.Node().ReplaceChild(c.NodeArg(0), c.NodeArg(1)))
		return c.Arg(1)
	})
	n.Method("removeChild", 1, func(c *Call) js.Value {
		c.Need(1)
		c.Check(c.Node().RemoveChild(c.NodeArg(0)))
		return c.Arg(0)
	})

	// DocumentType
	dt := w.DefineClass("DocumentType", "Node", nil, 0)
	dt.Getter("name", func(c *Call) js.Value { return Str(c.Node().Name) })
	dt.Getter("publicId", func(c *Call) js.Value { return Str(c.Node().PublicID) })
	dt.Getter("systemId", func(c *Call) js.Value { return Str(c.Node().SystemID) })
	w.childNodeMixin(dt)

	// DocumentFragment
	df := w.DefineClass("DocumentFragment", "Node", func(c *Call) js.Value {
		f := w.doc.CreateDocumentFragment()
		w.setWrapper(f, c.This.Object())
		return js.Undefined
	}, 0)
	w.parentNodeMixin(df)
	df.Method("getElementById", 1, func(c *Call) js.Value { return w.Wrap(c.Node().GetElementByID(c.Str(0))) })
	w.DefineClass("ShadowRoot", "DocumentFragment", nil, 0)
}

// parentNodeMixin adds the ParentNode mixin members.
func (w *Window) parentNodeMixin(cl *Class) {
	cl.Unscopable("prepend", "append", "replaceChildren")
	cl.Getter("children", func(c *Call) js.Value { return w.children(c.Node()) })
	cl.Getter("firstElementChild", func(c *Call) js.Value { return w.Wrap(c.Node().FirstElementChild()) })
	cl.Getter("lastElementChild", func(c *Call) js.Value { return w.Wrap(c.Node().LastElementChild()) })
	cl.Getter("childElementCount", func(c *Call) js.Value { return Int(c.Node().ChildElementCount()) })
	cl.Method("prepend", 0, func(c *Call) js.Value { c.Check(c.Node().Prepend(c.nodeArgs()...)); return js.Undefined })
	cl.Method("append", 0, func(c *Call) js.Value { c.Check(c.Node().Append(c.nodeArgs()...)); return js.Undefined })
	cl.Method("replaceChildren", 0, func(c *Call) js.Value {
		c.Check(c.Node().ReplaceChildren(c.nodeArgs()...))
		return js.Undefined
	})
	cl.Method("querySelector", 1, func(c *Call) js.Value {
		c.Need(1)
		r, err := c.Node().QuerySelector(c.Str(0))
		c.Check(err)
		return w.Wrap(r)
	})
	cl.Method("querySelectorAll", 1, func(c *Call) js.Value {
		c.Need(1)
		r, err := c.Node().QuerySelectorAll(c.Str(0))
		c.Check(err)
		return w.staticNodeList(r)
	})
	cl.Method("getElementsByTagName", 1, func(c *Call) js.Value {
		c.Need(1)
		x := c.Node()
		name := c.Str(0)
		return w.cachedLiveCollection(x, "t:"+name, func() js.Value {
			return w.liveCollection(x, dom.TagNameFilter(x.OwnerDocument, name))
		})
	})
	cl.Method("getElementsByTagNameNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		local := c.Str(1)
		return w.liveCollection(c.Node(), func(e *dom.Node) bool {
			return (ns == "*" || e.Namespace == ns) && (local == "*" || e.LocalName == local)
		})
	})
	cl.Method("getElementsByClassName", 1, func(c *Call) js.Value {
		c.Need(1)
		x := c.Node()
		names := c.Str(0)
		return w.cachedLiveCollection(x, "c:"+names, func() js.Value {
			return w.liveCollection(x, dom.ClassNameFilter(x.OwnerDocument, names))
		})
	})
}

// childNodeMixin adds the ChildNode mixin members.
func (w *Window) childNodeMixin(cl *Class) {
	cl.Unscopable("before", "after", "replaceWith", "remove")
	cl.Method("before", 0, func(c *Call) js.Value { c.Check(c.Node().Before(c.nodeArgs()...)); return js.Undefined })
	cl.Method("after", 0, func(c *Call) js.Value { c.Check(c.Node().After(c.nodeArgs()...)); return js.Undefined })
	cl.Method("replaceWith", 0, func(c *Call) js.Value {
		c.Check(c.Node().ReplaceWith(c.nodeArgs()...))
		return js.Undefined
	})
	cl.Method("remove", 0, func(c *Call) js.Value { c.Node().Remove(); return js.Undefined })
}

// nonDocTypeChildMixin adds previous/nextElementSibling.
func (w *Window) nonDocTypeChildMixin(cl *Class) {
	cl.Getter("previousElementSibling", func(c *Call) js.Value { return w.Wrap(c.Node().PreviousElementSibling()) })
	cl.Getter("nextElementSibling", func(c *Call) js.Value { return w.Wrap(c.Node().NextElementSibling()) })
}

func (w *Window) installCharacterData() {
	cd := w.DefineClass("CharacterData", "Node", nil, 0)
	cd.Prop("data", func(c *Call) js.Value { return Str(c.Node().Data) }, func(c *Call, v js.Value) {
		s := ""
		if !v.IsNull() {
			s = w.toStr(v)
		}
		c.Node().SetData(s)
	})
	cd.Getter("length", func(c *Call) js.Value { return Int(c.Node().Length()) })
	cd.Method("substringData", 2, func(c *Call) js.Value {
		c.Need(2)
		s, err := c.Node().SubstringData(int(c.ULong(0)), int(c.ULong(1)))
		c.Check(err)
		return Str(s)
	})
	cd.Method("appendData", 1, func(c *Call) js.Value { c.Need(1); c.Node().AppendData(c.Str(0)); return js.Undefined })
	cd.Method("insertData", 2, func(c *Call) js.Value {
		c.Need(2)
		c.Check(c.Node().InsertData(int(c.ULong(0)), c.Str(1)))
		return js.Undefined
	})
	cd.Method("deleteData", 2, func(c *Call) js.Value {
		c.Need(2)
		c.Check(c.Node().DeleteData(int(c.ULong(0)), int(c.ULong(1))))
		return js.Undefined
	})
	cd.Method("replaceData", 3, func(c *Call) js.Value {
		c.Need(3)
		c.Check(c.Node().ReplaceData(int(c.ULong(0)), int(c.ULong(1)), c.Str(2)))
		return js.Undefined
	})
	w.childNodeMixin(cd)
	w.nonDocTypeChildMixin(cd)

	t := w.DefineClass("Text", "CharacterData", func(c *Call) js.Value {
		w.setWrapper(w.doc.CreateTextNode(c.StrOr(0, "")), c.This.Object())
		return js.Undefined
	}, 0)
	t.Method("splitText", 1, func(c *Call) js.Value {
		c.Need(1)
		r, err := c.Node().SplitText(int(c.ULong(0)))
		c.Check(err)
		return w.Wrap(r)
	})
	t.Getter("wholeText", func(c *Call) js.Value { return Str(c.Node().WholeText()) })
	w.DefineClass("CDATASection", "Text", nil, 0)
	w.DefineClass("Comment", "CharacterData", func(c *Call) js.Value {
		w.setWrapper(w.doc.CreateComment(c.StrOr(0, "")), c.This.Object())
		return js.Undefined
	}, 0)
	pi := w.DefineClass("ProcessingInstruction", "CharacterData", nil, 0)
	pi.Getter("target", func(c *Call) js.Value { return Str(c.Node().Target) })
}

// ---------------------------------------------------------------------------
// Attr

// attrHost is the host of a JS Attr object.
type attrHost struct {
	el                *dom.Node // owner element (nil when detached)
	doc               *dom.Document
	ns, prefix, local string
	value             string
}

func (a *attrHost) qname() string {
	if a.prefix != "" {
		return a.prefix + ":" + a.local
	}
	return a.local
}

func (a *attrHost) find() (int, bool) {
	if a.el == nil {
		return -1, false
	}
	for i, x := range a.el.Attrs {
		if x.Namespace == a.ns && x.Name == a.local {
			return i, true
		}
	}
	return -1, false
}

func (a *attrHost) get() string {
	if i, ok := a.find(); ok {
		a.value = a.el.Attrs[i].Value
		return a.value
	}
	if a.el != nil {
		a.el = nil
	}
	return a.value
}

func (a *attrHost) set(v string) {
	a.value = v
	if _, ok := a.find(); ok {
		a.el.SetAttributeNSUnchecked(a.ns, a.prefix, a.local, v)
	}
}

const attrCacheKey = "webapi.attrs"

// attrObject returns the cached Attr wrapper for an attribute of el.
func (w *Window) attrObject(el *dom.Node, at dom.Attr) js.Value {
	m, _ := el.UserData(attrCacheKey).(map[string]*js.Object)
	if m == nil {
		m = map[string]*js.Object{}
		el.SetUserData(attrCacheKey, m)
	}
	key := at.Namespace + "\x00" + at.Name
	if o := m[key]; o != nil {
		h := o.Host().(*attrHost)
		h.el = el
		h.prefix = at.Prefix
		h.value = at.Value
		return o.Value()
	}
	h := &attrHost{el: el, doc: el.OwnerDocument, ns: at.Namespace, prefix: at.Prefix, local: at.Name, value: at.Value}
	o := w.rt.NewHostObject(w.classes["Attr"].JS, h)
	m[key] = o
	return o.Value()
}

func (w *Window) installAttr() {
	a := w.DefineClass("Attr", "Node", nil, 0)
	ah := func(c *Call) *attrHost { return HostAs[*attrHost](c) }
	a.Getter("namespaceURI", func(c *Call) js.Value { h := ah(c); return StrOrNull(h.ns, h.ns != "") })
	a.Getter("prefix", func(c *Call) js.Value { h := ah(c); return StrOrNull(h.prefix, h.prefix != "") })
	a.Getter("localName", func(c *Call) js.Value { return Str(ah(c).local) })
	a.Getter("name", func(c *Call) js.Value { return Str(ah(c).qname()) })
	a.Getter("nodeName", func(c *Call) js.Value { return Str(ah(c).qname()) })
	a.Getter("nodeType", func(c *Call) js.Value { return Int(2) })
	val := func(c *Call) js.Value { return Str(ah(c).get()) }
	setVal := func(prop string) SetFn {
		return func(c *Call, v js.Value) {
			h := ah(c)
			s := ""
			if !v.IsNull() {
				s = w.toStr(v)
			}
			if _, ok := h.find(); ok && w.ttRequired() {
				s = w.ttAttrString(c, h.el, h.local, h.ns, s, ttSetErr("Attr", prop)) // trustedtypes.go
			}
			h.set(s)
		}
	}
	a.Prop("value", val, setVal("value"))
	a.Prop("nodeValue", val, setVal("nodeValue"))
	a.Prop("textContent", val, setVal("textContent"))
	a.Getter("ownerElement", func(c *Call) js.Value {
		h := ah(c)
		h.get()
		return w.Wrap(h.el)
	})
	a.Getter("ownerDocument", func(c *Call) js.Value {
		h := ah(c)
		if h.doc == nil {
			return w.Wrap(&w.doc.Node)
		}
		return w.Wrap(&h.doc.Node)
	})
	a.Getter("specified", func(c *Call) js.Value { return Bool(true) })
	a.Getter("parentNode", func(c *Call) js.Value { return js.Null })
	a.Getter("isConnected", func(c *Call) js.Value {
		h := ah(c)
		h.get()
		return Bool(h.el != nil && h.el.IsConnected())
	})
	for _, k := range []string{"firstChild", "lastChild", "previousSibling", "nextSibling", "parentElement"} {
		a.Getter(k, func(c *Call) js.Value { return js.Null })
	}
	a.Getter("childNodes", func(c *Call) js.Value { return w.staticNodeList(nil) })
	a.Method("hasChildNodes", 0, func(c *Call) js.Value { return Bool(false) })
	a.Method("cloneNode", 0, func(c *Call) js.Value {
		h := ah(c)
		nh := &attrHost{doc: h.doc, ns: h.ns, prefix: h.prefix, local: h.local, value: h.get()}
		return w.rt.NewHostObject(w.classes["Attr"].JS, nh).Value()
	})
}

// newDetachedAttr creates an Attr not attached to any element.
func (w *Window) newDetachedAttr(doc *dom.Document, ns, prefix, local string) js.Value {
	h := &attrHost{doc: doc, ns: ns, prefix: prefix, local: local}
	return w.rt.NewHostObject(w.classes["Attr"].JS, h).Value()
}

// setAttrNode implements setAttributeNode(NS).
func (w *Window) setAttrNode(c *Call, el *dom.Node) js.Value {
	h, ok := ArgHost[*attrHost](c, 0)
	if !ok {
		c.TypeError("parameter 1 is not of type 'Attr'.")
	}
	h.get()
	if iface, op, ok := strings.Cut(c.Name, "."); ok && h.el != el {
		// Trusted Types before the in-use check (the default policy may
		// attach the attribute elsewhere); trustedtypes.go
		v := w.ttAttrString(c, el, h.local, h.ns, h.value, ttExecErr(iface, op))
		h.get()
		h.value = v
	}
	if h.el != nil && h.el != el {
		c.DOMError("InUseAttributeError", "The attribute is in use by another element.")
	}
	var old js.Value = js.Null
	for _, at := range el.Attrs {
		if at.Namespace == h.ns && at.Name == h.local {
			if h.el == el {
				return c.Arg(0)
			}
			old = w.attrObject(el, at)
			oh := old.Object().Host().(*attrHost)
			oh.el = nil
			oh.value = at.Value
		}
	}
	el.SetAttributeNSUnchecked(h.ns, h.prefix, h.local, h.value)
	// replace the cached wrapper with this one
	m, _ := el.UserData(attrCacheKey).(map[string]*js.Object)
	if m == nil {
		m = map[string]*js.Object{}
		el.SetUserData(attrCacheKey, m)
	}
	m[h.ns+"\x00"+h.local] = c.Arg(0).Object()
	h.el = el
	return old
}

// lowerASCIIIfHTML lowercases attribute names on HTML elements in HTML documents.
func lowerIfHTML(el *dom.Node, name string) string {
	if el.IsHTML() && el.OwnerDocument != nil && el.OwnerDocument.IsHTML {
		return strings.ToLower(name)
	}
	return name
}
