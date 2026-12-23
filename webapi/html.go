package webapi

import (
	"strings"

	"browser/dom"
	"browser/internal/geom"
	"browser/js"
	"browser/svg"
)

// installHTML defines the HTML*Element interfaces with their reflected
// attributes. Element-specific behaviour (forms, img, script, canvas, ...)
// is added by installForms/installCanvas/installNetwork on top.
func (w *Window) installHTML() {
	for _, hc := range htmlClasses {
		cl := w.DefineClass(hc.name, hc.parent, w.htmlElementCtor(hc.name), 0)
		if len(hc.attrs) > 0 {
			cl.Reflect(hc.attrs...)
		}
	}
	// HTMLBodyElement and HTMLFrameSetElement include WindowEventHandlers
	// (handlerTarget forwards them to the window).
	w.classes["HTMLBodyElement"].Handlers(windowHandlerNames...)
	w.classes["HTMLFrameSetElement"].Handlers(windowHandlerNames...)
	// Hyperlinks: href reflection (URL decomposition is added by the
	// network bindings).
	w.classes["HTMLAnchorElement"].Reflect("href:url")
	w.classes["HTMLAreaElement"].Reflect("href:url")
	w.classes["HTMLBaseElement"].Prop("href", func(c *Call) js.Value {
		n := c.Node()
		v, ok := n.GetAttribute("href")
		if !ok {
			return Str(n.OwnerDocument.URL)
		}
		if u, err := resolveRef(w.docURL(), v); err == nil {
			return Str(u)
		}
		return Str(v)
	}, func(c *Call, v js.Value) { c.Node().SetAttribute("href", w.toStr(v)) })

	textProp := func(cl string) {
		w.classes[cl].Prop("text", func(c *Call) js.Value { return Str(c.Node().ChildTextContent()) },
			func(c *Call, v js.Value) { c.Node().SetTextContent(w.toStr(v)) })
	}
	textProp("HTMLTitleElement")
	w.classes["HTMLAnchorElement"].Prop("text", func(c *Call) js.Value { return Str(c.Node().TextContent()) },
		func(c *Call, v js.Value) { c.Node().SetTextContent(w.toStr(v)) })

	// Legacy table/list helpers that are pure DOM.
	w.installTableAPI()

	// HTMLUnknownElement etc. need nothing more. SVG/MathML classes are
	// defined in installElement.
}

// installTableAPI implements the HTMLTableElement / section / row API.
func (w *Window) installTableAPI() {
	isSection := func(n *dom.Node) bool {
		return n.IsHTMLElement("tbody") || n.IsHTMLElement("thead") || n.IsHTMLElement("tfoot")
	}
	tableRows := func(t *dom.Node) []*dom.Node {
		var head, body, foot []*dom.Node
		for c := t.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.IsHTMLElement("tr"):
				body = append(body, c)
			case isSection(c):
				for r := c.FirstChild; r != nil; r = r.NextSibling {
					if r.IsHTMLElement("tr") {
						switch c.LocalName {
						case "thead":
							head = append(head, r)
						case "tfoot":
							foot = append(foot, r)
						default:
							body = append(body, r)
						}
					}
				}
			}
		}
		return append(append(head, body...), foot...)
	}
	child := func(t *dom.Node, name string) *dom.Node {
		for c := t.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement(name) {
				return c
			}
		}
		return nil
	}
	tbl := w.classes["HTMLTableElement"]
	tbl.Getter("caption", func(c *Call) js.Value { return w.Wrap(child(c.Node(), "caption")) })
	tbl.Getter("tHead", func(c *Call) js.Value { return w.Wrap(child(c.Node(), "thead")) })
	tbl.Getter("tFoot", func(c *Call) js.Value { return w.Wrap(child(c.Node(), "tfoot")) })
	tbl.Getter("tBodies", func(c *Call) js.Value {
		t := c.Node()
		return w.CachedCollection(t, "tBodies", "HTMLCollection", func() *dom.Collection {
			return &dom.Collection{Root: t, ChildrenOnly: true, Filter: func(n *dom.Node) bool { return n.IsHTMLElement("tbody") }}
		})
	})
	tbl.Getter("rows", func(c *Call) js.Value {
		t := c.Node()
		return w.newNodeList(w.classes["HTMLCollection"], &nodeList{static: tableRows(t)}, false)
	})
	create := func(name string, where func(t *dom.Node) *dom.Node) Fn {
		return func(c *Call) js.Value {
			t := c.Node()
			if x := child(t, name); x != nil {
				return w.Wrap(x)
			}
			x := t.OwnerDocument.CreateElement(name)
			c.Check(t.InsertBefore(x, where(t)))
			return w.Wrap(x)
		}
	}
	tbl.Method("createCaption", 0, create("caption", func(t *dom.Node) *dom.Node { return t.FirstChild }))
	tbl.Method("createTHead", 0, create("thead", func(t *dom.Node) *dom.Node {
		for c := t.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode && !c.IsHTMLElement("caption") && !c.IsHTMLElement("colgroup") {
				return c
			}
		}
		return nil
	}))
	tbl.Method("createTFoot", 0, create("tfoot", func(t *dom.Node) *dom.Node { return nil }))
	tbl.Method("createTBody", 0, func(c *Call) js.Value {
		t := c.Node()
		x := t.OwnerDocument.CreateElement("tbody")
		var last *dom.Node
		for ch := t.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.IsHTMLElement("tbody") {
				last = ch
			}
		}
		var ref *dom.Node
		if last != nil {
			ref = last.NextSibling
		}
		c.Check(t.InsertBefore(x, ref))
		return w.Wrap(x)
	})
	del := func(name string) Fn {
		return func(c *Call) js.Value {
			if x := child(c.Node(), name); x != nil {
				x.Remove()
			}
			return js.Undefined
		}
	}
	tbl.Method("deleteCaption", 0, del("caption"))
	tbl.Method("deleteTHead", 0, del("thead"))
	tbl.Method("deleteTFoot", 0, del("tfoot"))
	tbl.Method("insertRow", 0, func(c *Call) js.Value {
		t := c.Node()
		idx := c.LongOr(0, -1)
		rows := tableRows(t)
		if idx < -1 || idx > len(rows) {
			c.DOMError("IndexSizeError", "The index provided is out of range.")
		}
		tr := t.OwnerDocument.CreateElement("tr")
		switch {
		case len(rows) == 0:
			var body *dom.Node
			for ch := t.FirstChild; ch != nil; ch = ch.NextSibling {
				if ch.IsHTMLElement("tbody") {
					body = ch
				}
			}
			if body == nil {
				body = t.OwnerDocument.CreateElement("tbody")
				c.Check(t.AppendChild(body))
			}
			c.Check(body.AppendChild(tr))
		case idx == -1 || idx == len(rows):
			last := rows[len(rows)-1]
			c.Check(last.Parent.AppendChild(tr))
		default:
			r := rows[idx]
			c.Check(r.Parent.InsertBefore(tr, r))
		}
		return w.Wrap(tr)
	})
	tbl.Method("deleteRow", 1, func(c *Call) js.Value {
		rows := tableRows(c.Node())
		idx := c.Long(0)
		if idx == -1 {
			idx = len(rows) - 1
			if idx < 0 {
				return js.Undefined
			}
		}
		if idx < 0 || idx >= len(rows) {
			c.DOMError("IndexSizeError", "The index provided is out of range.")
		}
		rows[idx].Remove()
		return js.Undefined
	})
	sec := w.classes["HTMLTableSectionElement"]
	secRows := func(s *dom.Node) []*dom.Node {
		var out []*dom.Node
		for r := s.FirstChild; r != nil; r = r.NextSibling {
			if r.IsHTMLElement("tr") {
				out = append(out, r)
			}
		}
		return out
	}
	sec.Getter("rows", func(c *Call) js.Value {
		s := c.Node()
		return w.CachedCollection(s, "rows", "HTMLCollection", func() *dom.Collection {
			return &dom.Collection{Root: s, ChildrenOnly: true, Filter: func(n *dom.Node) bool { return n.IsHTMLElement("tr") }}
		})
	})
	insertIn := func(c *Call, parent *dom.Node, items []*dom.Node, name string) js.Value {
		idx := c.LongOr(0, -1)
		if idx < -1 || idx > len(items) {
			c.DOMError("IndexSizeError", "The index provided is out of range.")
		}
		x := parent.OwnerDocument.CreateElement(name)
		var ref *dom.Node
		if idx >= 0 && idx < len(items) {
			ref = items[idx]
		}
		c.Check(parent.InsertBefore(x, ref))
		return w.Wrap(x)
	}
	deleteIn := func(c *Call, items []*dom.Node) {
		idx := c.Long(0)
		if idx == -1 {
			idx = len(items) - 1
			if idx < 0 {
				return
			}
		}
		if idx < 0 || idx >= len(items) {
			c.DOMError("IndexSizeError", "The index provided is out of range.")
		}
		items[idx].Remove()
	}
	sec.Method("insertRow", 0, func(c *Call) js.Value { s := c.Node(); return insertIn(c, s, secRows(s), "tr") })
	sec.Method("deleteRow", 1, func(c *Call) js.Value { deleteIn(c, secRows(c.Node())); return js.Undefined })
	tr := w.classes["HTMLTableRowElement"]
	cells := func(r *dom.Node) []*dom.Node {
		var out []*dom.Node
		for x := r.FirstChild; x != nil; x = x.NextSibling {
			if x.IsHTMLElement("td") || x.IsHTMLElement("th") {
				out = append(out, x)
			}
		}
		return out
	}
	tr.Getter("cells", func(c *Call) js.Value {
		r := c.Node()
		return w.CachedCollection(r, "cells", "HTMLCollection", func() *dom.Collection {
			return &dom.Collection{Root: r, ChildrenOnly: true, Filter: func(n *dom.Node) bool { return n.IsHTMLElement("td") || n.IsHTMLElement("th") }}
		})
	})
	tr.Getter("rowIndex", func(c *Call) js.Value {
		r := c.Node()
		t := r.Parent
		if t != nil && isSection(t) {
			t = t.Parent
		}
		if t == nil || !t.IsHTMLElement("table") {
			return Int(-1)
		}
		for i, x := range tableRows(t) {
			if x == r {
				return Int(i)
			}
		}
		return Int(-1)
	})
	tr.Getter("sectionRowIndex", func(c *Call) js.Value {
		r := c.Node()
		if r.Parent == nil {
			return Int(-1)
		}
		i := 0
		for x := r.Parent.FirstChild; x != nil; x = x.NextSibling {
			if x == r {
				return Int(i)
			}
			if x.IsHTMLElement("tr") {
				i++
			}
		}
		return Int(-1)
	})
	tr.Method("insertCell", 0, func(c *Call) js.Value { r := c.Node(); return insertIn(c, r, cells(r), "td") })
	tr.Method("deleteCell", 1, func(c *Call) js.Value { deleteIn(c, cells(c.Node())); return js.Undefined })
	w.classes["HTMLTableCellElement"].Getter("cellIndex", func(c *Call) js.Value {
		td := c.Node()
		if td.Parent == nil || !td.Parent.IsHTMLElement("tr") {
			return Int(-1)
		}
		for i, x := range cells(td.Parent) {
			if x == td {
				return Int(i)
			}
		}
		return Int(-1)
	})
}

// parseTransformList parses a CSS/SVG transform list into a matrix.
func parseTransformList(s string) (geom.Matrix, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "none" {
		return geom.Identity, true
	}
	r := strings.NewReplacer("px", "", "deg", "")
	return svg.ParseTransform(r.Replace(s))
}
