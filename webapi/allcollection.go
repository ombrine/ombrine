package webapi

// document.all (HTMLAllCollection): a live collection of every element of
// the document in tree order, with the [[IsHTMLDDA]] internal slot
// (js.Object.MarkHTMLDDA): typeof document.all is "undefined",
// !document.all is true and document.all == null, yet indexing, named
// access, item(), namedItem() and the legacy caller (document.all(0),
// document.all("id")) all work. Pages use the `x !== document.all` and
// `if (document.all)` idioms to detect old IE, so both the falsiness and
// the identity matter.

import (
	"strconv"

	"browser/dom"
	"browser/js"
)

type allCollection struct {
	doc *dom.Document
	col *dom.Collection
}

// allNamedElement reports whether el is "all-named": an element whose
// name attribute names it in document.all (besides any element's id).
func allNamedElement(n *dom.Node) bool {
	if !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "a", "button", "embed", "form", "frame", "frameset", "iframe", "img", "input", "map", "meta",
		"object", "select", "textarea":
		return true
	}
	return false
}

// named returns the elements of the collection named name, in tree order.
func (a *allCollection) named(name string) []*dom.Node {
	if name == "" {
		return nil
	}
	var out []*dom.Node
	for i, n := 0, a.col.Len(); i < n; i++ {
		el := a.col.Item(i)
		if el.GetAttr("id") == name || (allNamedElement(el) && el.GetAttr("name") == name) {
			out = append(out, el)
		}
	}
	return out
}

// namedItem implements "get the all-named element(s)": null, the element,
// or an HTMLCollection when several match.
func (w *Window) allNamedItem(a *allCollection, name string) js.Value {
	ns := a.named(name)
	switch len(ns) {
	case 0:
		return js.Null
	case 1:
		return w.Wrap(ns[0])
	}
	return w.liveCollection(&a.doc.Node, func(n *dom.Node) bool {
		return n.Type == dom.ElementNode && (n.GetAttr("id") == name || (allNamedElement(n) && n.GetAttr("name") == name))
	})
}

// allItem implements item(nameOrIndex) and the legacy caller.
func (w *Window) allItem(a *allCollection, c *Call) js.Value {
	if !c.Has(0) {
		return js.Null
	}
	s := c.Str(0)
	if i, err := strconv.ParseUint(s, 10, 32); err == nil && strconv.FormatUint(i, 10) == s && i < 1<<32-1 {
		if el := a.col.Item(int(i)); el != nil {
			return w.Wrap(el)
		}
		return js.Null
	}
	return w.allNamedItem(a, s)
}

// allCollectionValue returns document.all of doc (one object per
// document).
func (w *Window) allCollectionValue(doc *dom.Document) js.Value {
	if doc == nil {
		return js.Undefined
	}
	return w.cachedObject(&doc.Node, "webapi.all", func() js.Value {
		a := &allCollection{doc: doc, col: dom.NewCollection(&doc.Node, func(n *dom.Node) bool { return n.Type == dom.ElementNode })}
		h := &ListHooks{
			Length: a.col.Len,
			Item:   func(i int) js.Value { return w.Wrap(a.col.Item(i)) },
			Named: func(name string) (js.Value, bool) {
				v := w.allNamedItem(a, name)
				return v, !v.IsNull()
			},
			Names: func() []string {
				var out []string
				seen := map[string]bool{}
				add := func(s string) {
					if s != "" && !seen[s] {
						seen[s] = true
						out = append(out, s)
					}
				}
				for i, n := 0, a.col.Len(); i < n && len(out) < 100000; i++ {
					el := a.col.Item(i)
					add(el.GetAttr("id"))
					if allNamedElement(el) {
						add(el.GetAttr("name"))
					}
				}
				return out
			},
		}
		o := w.NewList(w.classes["HTMLAllCollection"], a, h)
		o.MarkHTMLDDA(w.rt, w.wrapFn("HTMLAllCollection", func(c *Call) js.Value { return w.allItem(a, c) }))
		return o.Value()
	})
}

func (w *Window) installAllCollection() {
	ac := w.DefineClass("HTMLAllCollection", "", nil, 0)
	ah := func(c *Call) *allCollection { return HostAs[*allCollection](c) }
	ac.Getter("length", func(c *Call) js.Value { return Int(ah(c).col.Len()) })
	ac.Method("item", 0, func(c *Call) js.Value { return w.allItem(ah(c), c) })
	ac.Method("namedItem", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.allNamedItem(ah(c), c.Str(0))
	})
	w.copyArrayMethods(ac)
}
