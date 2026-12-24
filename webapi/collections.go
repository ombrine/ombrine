package webapi

import (
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
)

// ListHooks implements js.HostHooks for array-like objects with an
// indexed getter and optional named properties. Named properties never
// shadow prototype members (no [LegacyOverrideBuiltIns]) unless
// OverrideBuiltins is set.
type ListHooks struct {
	W      *Window
	Length func() int
	Item   func(i int) js.Value
	// Named returns the value of a named property (optional).
	Named func(name string) (js.Value, bool)
	// Names lists supported property names (optional).
	Names func() []string
	// SetIndex handles assignment to an index (optional; ignored if nil).
	SetIndex func(i int, v js.Value) error
	// SetNamed/DeleteNamed handle named setters/deleters (optional).
	SetNamed         func(name string, v js.Value) (bool, error)
	DeleteNamed      func(name string) bool
	OverrideBuiltins bool
	proto            *js.Object
}

func (h *ListHooks) protoHas(rt *js.Runtime, key js.PropertyKey) bool {
	if h.proto == nil {
		return false
	}
	ok, _ := h.proto.Has(rt, key.String())
	return ok
}

// GetOwn implements js.HostHooks.
func (h *ListHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	if i, ok := key.Index(); ok {
		if int(i) < h.Length() {
			return h.Item(int(i)), true, nil
		}
		return js.Undefined, false, nil
	}
	if h.Named == nil {
		return js.Undefined, false, nil
	}
	if !h.OverrideBuiltins && h.protoHas(rt, key) {
		return js.Undefined, false, nil
	}
	v, ok := h.Named(key.String())
	return v, ok, nil
}

// SetOwn implements js.HostHooks.
func (h *ListHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if i, ok := key.Index(); ok {
		if h.SetIndex != nil {
			return true, h.SetIndex(int(i), v)
		}
		return true, nil
	}
	if h.SetNamed != nil {
		if !h.OverrideBuiltins && h.protoHas(rt, key) {
			return false, nil
		}
		return h.SetNamed(key.String(), v)
	}
	return false, nil
}

// Delete implements js.HostHooks.
func (h *ListHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if h.DeleteNamed != nil {
		if _, isIdx := key.Index(); !isIdx {
			return h.DeleteNamed(key.String()), nil
		}
	}
	return false, nil
}

// OwnKeys implements js.HostHooks.
func (h *ListHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	n := h.Length()
	keys := make([]js.PropertyKey, 0, n)
	for i := 0; i < n; i++ {
		keys = append(keys, js.StrKey(strconv.Itoa(i)))
	}
	if h.Names != nil {
		for _, s := range h.Names() {
			keys = append(keys, js.StrKey(s))
		}
	}
	return keys
}

// NewList creates an exotic array-like object of class cl.
func (w *Window) NewList(cl *Class, host any, h *ListHooks) *js.Object {
	h.W = w
	h.proto = cl.Proto()
	if h.Length == nil {
		h.Length = func() int { return 0 }
	}
	return w.rt.NewExoticObject(cl.JS, host, h)
}

// nodeList is the host of NodeList / HTMLCollection objects.
type nodeList struct {
	live   *dom.Collection
	static []*dom.Node
}

func (l *nodeList) len() int {
	if l.live != nil {
		return l.live.Len()
	}
	return len(l.static)
}

func (l *nodeList) item(i int) *dom.Node {
	if l.live != nil {
		return l.live.Item(i)
	}
	if i < 0 || i >= len(l.static) {
		return nil
	}
	return l.static[i]
}

func (w *Window) newNodeList(cl *Class, l *nodeList, named bool) js.Value {
	h := &ListHooks{
		Length: l.len,
		Item:   func(i int) js.Value { return w.Wrap(l.item(i)) },
	}
	if named && l.live != nil {
		h.Named = func(name string) (js.Value, bool) {
			n := l.live.NamedItem(name)
			if n == nil {
				return js.Undefined, false
			}
			return w.Wrap(n), true
		}
		h.Names = l.live.SupportedNames
	}
	return w.NewList(cl, l, h).Value()
}

func (w *Window) staticNodeList(ns []*dom.Node) js.Value {
	return w.newNodeList(w.classes["NodeList"], &nodeList{static: ns}, false)
}

// LiveCollection returns an HTMLCollection over descendants of root.
func (w *Window) liveCollection(root *dom.Node, filter func(*dom.Node) bool) js.Value {
	return w.newNodeList(w.classes["HTMLCollection"], &nodeList{live: dom.NewCollection(root, filter)}, true)
}

// liveColCache holds a node's recently returned getElementsByTagName /
// getElementsByClassName collections, so that repeated calls return the
// same object (as in browsers) instead of building a new collection and
// wrapper each time. Bounded: the oldest entry is replaced.
type liveColCache struct {
	w    *Window
	ents [8]liveColEntry
	next int
}

type liveColEntry struct {
	key string
	doc *dom.Document // the node document the filter was made for
	obj *js.Object
}

const maxLiveColKey = 256

func (w *Window) cachedLiveCollection(n *dom.Node, key string, mk func() js.Value) js.Value {
	if len(key) > maxLiveColKey {
		return mk()
	}
	cc, _ := n.UserData("webapi.livecols").(*liveColCache)
	if cc == nil || cc.w != w {
		cc = &liveColCache{w: w}
		n.SetUserData("webapi.livecols", cc)
	}
	for i := range cc.ents {
		if e := &cc.ents[i]; e.obj != nil && e.key == key && e.doc == n.OwnerDocument {
			return e.obj.Value()
		}
	}
	v := mk()
	if o := v.Object(); o != nil {
		cc.ents[cc.next] = liveColEntry{key: key, doc: n.OwnerDocument, obj: o}
		cc.next = (cc.next + 1) % len(cc.ents)
	}
	return v
}

// HTMLCollection wraps a dom.Collection as a JS HTMLCollection (cl may
// name a subclass such as HTMLOptionsCollection).
func (w *Window) HTMLCollection(className string, col *dom.Collection) js.Value {
	cl := w.classes[className]
	if cl == nil {
		cl = w.classes["HTMLCollection"]
	}
	return w.newNodeList(cl, &nodeList{live: col}, true)
}

func (w *Window) cachedObject(n *dom.Node, key string, mk func() js.Value) js.Value {
	if wr, ok := n.UserData(key).(*nodeWrapper); ok && wr.w == w {
		return wr.obj.Value()
	}
	v := mk()
	n.SetUserData(key, &nodeWrapper{w: w, obj: v.Object()})
	return v
}

func (w *Window) childNodes(n *dom.Node) js.Value {
	return w.cachedObject(n, "webapi.childNodes", func() js.Value {
		return w.newNodeList(w.classes["NodeList"], &nodeList{live: n.ChildNodesCollection()}, false)
	})
}

func (w *Window) children(n *dom.Node) js.Value {
	return w.cachedObject(n, "webapi.children", func() js.Value {
		return w.newNodeList(w.classes["HTMLCollection"], &nodeList{live: n.ChildrenCollection()}, true)
	})
}

// CachedCollection returns a per-node cached HTMLCollection.
func (w *Window) CachedCollection(n *dom.Node, key, className string, mk func() *dom.Collection) js.Value {
	return w.cachedObject(n, "webapi.col."+key, func() js.Value { return w.HTMLCollection(className, mk()) })
}

// copyArrayMethods installs Array.prototype methods (WebIDL iterable
// declarations over indexed getters).
func (w *Window) copyArrayMethods(cl *Class, names ...string) {
	arr, err := w.global.Get(w.rt, "Array")
	if err != nil {
		return
	}
	ap, _ := arr.Object().Get(w.rt, "prototype")
	for _, n := range names {
		v, err := ap.Object().Get(w.rt, n)
		if err == nil {
			cl.Proto().DefineDataProperty(n, v, true, true, true)
		}
	}
	vals, _ := ap.Object().Get(w.rt, "values")
	cl.Proto().DefineDataPropertyKey(js.SymKey(js.SymIterator), vals, true, false, true)
}

func (w *Window) installCollections() {
	nl := w.DefineClass("NodeList", "", nil, 0)
	nlh := func(c *Call) *nodeList { return HostAs[*nodeList](c) }
	nl.Getter("length", func(c *Call) js.Value { return Int(nlh(c).len()) })
	nl.Method("item", 1, func(c *Call) js.Value { return w.Wrap(nlh(c).item(int(c.ULong(0)))) })
	w.copyArrayMethods(nl, "forEach", "entries", "keys", "values")

	hc := w.DefineClass("HTMLCollection", "", nil, 0)
	hc.Getter("length", func(c *Call) js.Value { return Int(nlh(c).len()) })
	hc.Method("item", 1, func(c *Call) js.Value { return w.Wrap(nlh(c).item(int(c.ULong(0)))) })
	hc.Method("namedItem", 1, func(c *Call) js.Value {
		c.Need(1)
		l := nlh(c)
		if l.live == nil {
			return js.Null
		}
		return w.Wrap(l.live.NamedItem(c.Str(0)))
	})
	w.copyArrayMethods(hc)
	w.installAllCollection() // allcollection.go: document.all

	w.installAttr()
	w.installNamedNodeMap()
	w.installTokenList()
	w.installDataset()
}

// ---------------------------------------------------------------------------
// NamedNodeMap

type attrMap struct{ el *dom.Node }

func (w *Window) attributes(el *dom.Node) js.Value {
	return w.cachedObject(el, "webapi.attributes", func() js.Value {
		m := &attrMap{el: el}
		h := &ListHooks{
			Length: func() int { return len(el.Attrs) },
			Item: func(i int) js.Value {
				if i >= len(el.Attrs) {
					return js.Undefined
				}
				return w.attrObject(el, el.Attrs[i])
			},
			Named: func(name string) (js.Value, bool) {
				name = lowerIfHTML(el, name)
				for _, a := range el.Attrs {
					if a.QualifiedName() == name {
						return w.attrObject(el, a), true
					}
				}
				return js.Undefined, false
			},
			Names: func() []string {
				var out []string
				for _, a := range el.Attrs {
					out = append(out, a.QualifiedName())
				}
				return out
			},
		}
		return w.NewList(w.classes["NamedNodeMap"], m, h).Value()
	})
}

func (w *Window) installNamedNodeMap() {
	nm := w.DefineClass("NamedNodeMap", "", nil, 0)
	el := func(c *Call) *dom.Node { return HostAs[*attrMap](c).el }
	nm.Getter("length", func(c *Call) js.Value { return Int(len(el(c).Attrs)) })
	nm.Method("item", 1, func(c *Call) js.Value {
		e := el(c)
		i := int(c.ULong(0))
		if i >= len(e.Attrs) {
			return js.Null
		}
		return w.attrObject(e, e.Attrs[i])
	})
	nm.Method("getNamedItem", 1, func(c *Call) js.Value {
		e := el(c)
		name := lowerIfHTML(e, c.Str(0))
		for _, a := range e.Attrs {
			if a.QualifiedName() == name {
				return w.attrObject(e, a)
			}
		}
		return js.Null
	})
	nm.Method("getNamedItemNS", 2, func(c *Call) js.Value {
		e := el(c)
		ns, _ := c.NullableStr(0)
		local := c.Str(1)
		for _, a := range e.Attrs {
			if a.Namespace == ns && a.Name == local {
				return w.attrObject(e, a)
			}
		}
		return js.Null
	})
	nm.Method("setNamedItem", 1, func(c *Call) js.Value { return w.setAttrNode(c, el(c)) })
	nm.Method("setNamedItemNS", 1, func(c *Call) js.Value { return w.setAttrNode(c, el(c)) })
	remove := func(c *Call, match func(a dom.Attr) bool) js.Value {
		e := el(c)
		for _, a := range e.Attrs {
			if match(a) {
				o := w.attrObject(e, a)
				h := o.Object().Host().(*attrHost)
				e.RemoveAttributeNS(a.Namespace, a.Name)
				h.el = nil
				h.value = a.Value
				return o
			}
		}
		c.DOMError("NotFoundError", "The attribute was not found.")
		return js.Null
	}
	nm.Method("removeNamedItem", 1, func(c *Call) js.Value {
		name := lowerIfHTML(el(c), c.Str(0))
		return remove(c, func(a dom.Attr) bool { return a.QualifiedName() == name })
	})
	nm.Method("removeNamedItemNS", 2, func(c *Call) js.Value {
		ns, _ := c.NullableStr(0)
		local := c.Str(1)
		return remove(c, func(a dom.Attr) bool { return a.Namespace == ns && a.Name == local })
	})
	w.copyArrayMethods(nm)
}

// ---------------------------------------------------------------------------
// DOMTokenList

type tokenListHost struct {
	tl   dom.TokenList
	el   *dom.Node
	attr string
}

// supportedTokens returns the supported tokens of a DOMTokenList (nil:
// the attribute defines none, so supports() throws a TypeError).
func supportedTokens(el *dom.Node, attr string) []string {
	if el == nil || !el.IsHTML() {
		return nil
	}
	switch {
	case attr == "rel" && el.LocalName == "link":
		return []string{"alternate", "dns-prefetch", "icon", "manifest", "modulepreload", "next",
			"preconnect", "prefetch", "preload", "search", "stylesheet"}
	case attr == "rel" && (el.LocalName == "a" || el.LocalName == "area" || el.LocalName == "form"):
		return []string{"noreferrer", "noopener", "opener"}
	case attr == "sandbox" && el.LocalName == "iframe":
		return []string{"allow-downloads", "allow-forms", "allow-modals", "allow-orientation-lock",
			"allow-pointer-lock", "allow-popups", "allow-popups-to-escape-sandbox", "allow-presentation",
			"allow-same-origin", "allow-scripts", "allow-top-navigation",
			"allow-top-navigation-by-user-activation", "allow-top-navigation-to-custom-protocols"}
	}
	return nil
}

func (w *Window) tokenList(el *dom.Node, attr string) js.Value {
	return w.cachedObject(el, "webapi.tokens."+attr, func() js.Value {
		h := &tokenListHost{tl: el.TokenList(attr), el: el, attr: attr}
		lh := &ListHooks{
			Length: func() int { return h.tl.Len() },
			Item: func(i int) js.Value {
				s, _ := h.tl.Item(i)
				return Str(s)
			},
		}
		return w.NewList(w.classes["DOMTokenList"], h, lh).Value()
	})
}

func (w *Window) installTokenList() {
	tl := w.DefineClass("DOMTokenList", "", nil, 0)
	t := func(c *Call) dom.TokenList { return HostAs[*tokenListHost](c).tl }
	strs := func(c *Call) []string {
		out := make([]string, len(c.Args))
		for i := range c.Args {
			out[i] = c.Str(i)
		}
		return out
	}
	tl.Getter("length", func(c *Call) js.Value { return Int(t(c).Len()) })
	tl.Method("item", 1, func(c *Call) js.Value {
		s, ok := t(c).Item(int(c.ULong(0)))
		return StrOrNull(s, ok)
	})
	tl.Method("contains", 1, func(c *Call) js.Value { c.Need(1); return Bool(t(c).Contains(c.Str(0))) })
	tl.Method("add", 0, func(c *Call) js.Value { c.Check(t(c).Add(strs(c)...)); return js.Undefined })
	tl.Method("remove", 0, func(c *Call) js.Value { c.Check(t(c).Remove(strs(c)...)); return js.Undefined })
	tl.Method("toggle", 1, func(c *Call) js.Value {
		c.Need(1)
		var force *bool
		if c.Has(1) {
			b := c.Bool(1)
			force = &b
		}
		r, err := t(c).Toggle(c.Str(0), force)
		c.Check(err)
		return Bool(r)
	})
	tl.Method("replace", 2, func(c *Call) js.Value {
		c.Need(2)
		r, err := t(c).Replace(c.Str(0), c.Str(1))
		c.Check(err)
		return Bool(r)
	})
	tl.Method("supports", 1, func(c *Call) js.Value {
		c.Need(1)
		h := HostAs[*tokenListHost](c)
		sup := supportedTokens(h.el, h.attr)
		if sup == nil {
			c.TypeError("DOMTokenList has no supported tokens.")
		}
		tok := dom.ASCIILower(c.Str(0))
		for _, s := range sup {
			if s == tok {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	tl.Prop("value", func(c *Call) js.Value { return Str(t(c).Value()) }, func(c *Call, v js.Value) { t(c).SetValue(w.toStr(v)) })
	tl.Method("toString", 0, func(c *Call) js.Value { return Str(t(c).Value()) })
	w.copyArrayMethods(tl, "forEach", "entries", "keys", "values")
}

// ---------------------------------------------------------------------------
// DOMStringMap (dataset)

type datasetHost struct{ el *dom.Node }

func (w *Window) dataset(el *dom.Node) js.Value {
	return w.cachedObject(el, "webapi.dataset", func() js.Value {
		h := &ListHooks{
			OverrideBuiltins: true,
			Named: func(name string) (js.Value, bool) {
				v, ok := datasetGet(el, name)
				return Str(v), ok
			},
			Names: func() []string { return datasetNames(el) },
			SetNamed: func(name string, v js.Value) (bool, error) {
				s, err := w.rt.ToString(v)
				if err != nil {
					return true, err
				}
				// [CEReactions] named setter/deleter (ceReactions)
				w.ceReactions(func() { err = el.DatasetSet(name, s) })
				if de, ok := err.(*dom.DOMException); ok && de != nil {
					// Blink's context of a named property setter
					err = &dom.DOMException{Name: de.Name, Message: "Failed to set a named property '" + name + "' on 'DOMStringMap': '" + name + "' is not a valid property name."}
				}
				return true, w.toJSError(err)
			},
			DeleteNamed: func(name string) bool {
				if _, ok := datasetGet(el, name); !ok {
					return false
				}
				w.ceReactions(func() { el.DatasetDelete(name) })
				return true
			},
		}
		return w.NewList(w.classes["DOMStringMap"], &datasetHost{el}, h).Value()
	})
}

// datasetName returns the DOMStringMap name of an attribute with
// qualified name q ("data-" prefix, no ASCII upper alphas), or ok=false.
func datasetName(q string) (string, bool) {
	if !strings.HasPrefix(q, "data-") {
		return "", false
	}
	rest := q[5:]
	for i := 0; i < len(rest); i++ {
		if 'A' <= rest[i] && rest[i] <= 'Z' {
			return "", false
		}
	}
	var sb strings.Builder
	for i := 0; i < len(rest); i++ {
		if rest[i] == '-' && i+1 < len(rest) && 'a' <= rest[i+1] && rest[i+1] <= 'z' {
			sb.WriteByte(rest[i+1] - 32)
			i++
			continue
		}
		sb.WriteByte(rest[i])
	}
	return sb.String(), true
}

// datasetNames lists the supported property names of el.dataset in
// attribute order (attributes in any namespace count, as specified).
func datasetNames(el *dom.Node) []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range el.Attrs {
		if n, ok := datasetName(a.QualifiedName()); ok && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// datasetGet returns the value of the first attribute whose dataset name
// is name.
func datasetGet(el *dom.Node, name string) (string, bool) {
	for _, a := range el.Attrs {
		if n, ok := datasetName(a.QualifiedName()); ok && n == name {
			return a.Value, true
		}
	}
	return "", false
}

func (w *Window) installDataset() {
	w.DefineClass("DOMStringMap", "", nil, 0)
}
