package webapi

// Shadow DOM bindings: ShadowRoot, Element.attachShadow/shadowRoot,
// slots (assignedNodes/assignedElements/assign, assignedSlot, slotchange),
// getRootNode({composed}), getHTML/setHTMLUnsafe/parseHTMLUnsafe and
// ElementInternals attachment.

import (
	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/js"
)

// shadowState is per-shadow-root binding state (adoptedStyleSheets).
type shadowState struct {
	adopted js.Value
}

func (w *Window) installShadowDOM() {
	if w.doc != nil {
		w.attachShadowHooks(w.doc)
	}
	node := w.classes["Node"]
	node.Method("getRootNode", 0, func(c *Call) js.Value {
		composed := false
		if o := c.Arg(0).Object(); o != nil {
			composed = c.RT.ToBoolean(c.Get(o, "composed"))
		}
		return w.Wrap(c.Node().GetRootNode(composed))
	})

	e := w.classes["Element"]
	el := func(c *Call) *dom.Node {
		n := c.Node()
		if n.Type != dom.ElementNode {
			c.TypeError("Illegal invocation")
		}
		return n
	}
	e.Method("attachShadow", 1, func(c *Call) js.Value {
		c.Need(1)
		n := el(c)
		o := c.Arg(0).Object()
		if o == nil {
			c.TypeError("Failed to execute 'attachShadow' on 'Element': parameter 1 is not of type 'ShadowRootInit'.")
		}
		var init dom.ShadowRootInit
		switch m := c.Get(o, "mode"); {
		case m.IsUndefined():
			c.TypeError("Failed to execute 'attachShadow' on 'Element': required member mode is undefined.")
		default:
			switch w.toStr(m) {
			case "open":
				init.Mode = dom.ShadowOpen
			case "closed":
				init.Mode = dom.ShadowClosed
			default:
				c.TypeError("Failed to execute 'attachShadow' on 'Element': The provided value '%s' is not a valid enum value of type ShadowRootMode.", w.toStr(m))
			}
		}
		init.DelegatesFocus = c.RT.ToBoolean(c.Get(o, "delegatesFocus"))
		init.Clonable = c.RT.ToBoolean(c.Get(o, "clonable"))
		init.Serializable = c.RT.ToBoolean(c.Get(o, "serializable"))
		if sa := c.Get(o, "slotAssignment"); !sa.IsUndefined() {
			switch w.toStr(sa) {
			case "named":
			case "manual":
				init.SlotAssignment = dom.SlotManual
			default:
				c.TypeError("Failed to execute 'attachShadow' on 'Element': The provided value '%s' is not a valid enum value of type SlotAssignmentMode.", w.toStr(sa))
			}
		}
		if n.IsHTML() && (dom.IsValidCustomElementName(n.LocalName) || n.IsValue() != "") {
			if def := w.ceReg().lookup(n.Namespace, n.LocalName, n.IsValue()); def != nil && def.disableShadow {
				c.DOMError("NotSupportedError", "attachShadow() is disabled for this custom element")
			}
		}
		sr, err := n.AttachShadow(init)
		c.Check(err)
		if st := n.CEState(); st == dom.CEPrecustomized || st == dom.CECustom {
			sr.Shadow().AvailableToElementInternals = true
		}
		w.host.RequestRender()
		return w.Wrap(sr)
	})
	e.Getter("shadowRoot", func(c *Call) js.Value {
		if sr := el(c).ShadowRoot(); sr != nil && sr.Shadow().Mode == dom.ShadowOpen {
			return w.Wrap(sr)
		}
		return js.Null
	})
	e.Getter("assignedSlot", func(c *Call) js.Value { return w.Wrap(el(c).AssignedSlotOpen()) })
	w.classes["Text"].Getter("assignedSlot", func(c *Call) js.Value { return w.Wrap(c.Node().AssignedSlotOpen()) })

	getHTML := func(c *Call) js.Value {
		n := c.Node()
		var opts html.SerializeOptions
		if o := c.Arg(0).Object(); o != nil {
			opts.SerializableShadowRoots = c.RT.ToBoolean(c.Get(o, "serializableShadowRoots"))
			if sv := c.Get(o, "shadowRoots"); !sv.IsNullish() {
				for _, x := range c.Sequence(sv) {
					sr := w.nodeOf(x)
					if sr == nil || !sr.IsShadowRoot() {
						c.TypeError("Failed to execute 'getHTML': shadowRoots must contain ShadowRoot objects.")
					}
					opts.ShadowRoots = append(opts.ShadowRoots, sr)
				}
			}
		}
		return Str(html.GetHTML(n, opts))
	}
	setHTMLUnsafe := func(c *Call) js.Value {
		c.Need(1)
		n := c.Node()
		iface := "Element"
		if n.IsShadowRoot() {
			iface = "ShadowRoot"
		}
		c.Check(html.SetHTMLUnsafe(n, w.ttValue(c, c.Arg(0), ttHTML, false, iface+" setHTMLUnsafe", ttExecErr(iface, "setHTMLUnsafe")))) // trustedtypes.go
		return js.Undefined
	}
	e.Method("getHTML", 0, getHTML)
	e.Method("setHTMLUnsafe", 1, setHTMLUnsafe)

	sr := w.classes["ShadowRoot"]
	shadow := func(c *Call) (*dom.Node, *dom.ShadowRoot) {
		n := c.Node()
		s := n.Shadow()
		if s == nil {
			c.TypeError("Illegal invocation")
		}
		return n, s
	}
	sr.Method("getHTML", 0, getHTML)
	sr.Method("setHTMLUnsafe", 1, setHTMLUnsafe)
	sr.Getter("mode", func(c *Call) js.Value {
		if _, s := shadow(c); s.Mode == dom.ShadowClosed {
			return Str("closed")
		}
		return Str("open")
	})
	sr.Getter("host", func(c *Call) js.Value { n, _ := shadow(c); return w.Wrap(n.ShadowHost()) })
	sr.Getter("delegatesFocus", func(c *Call) js.Value { _, s := shadow(c); return Bool(s.DelegatesFocus) })
	sr.Getter("clonable", func(c *Call) js.Value { _, s := shadow(c); return Bool(s.Clonable) })
	sr.Getter("serializable", func(c *Call) js.Value { _, s := shadow(c); return Bool(s.Serializable) })
	sr.Getter("slotAssignment", func(c *Call) js.Value {
		if _, s := shadow(c); s.SlotAssignment == dom.SlotManual {
			return Str("manual")
		}
		return Str("named")
	})
	sr.Prop("innerHTML", func(c *Call) js.Value { n, _ := shadow(c); return Str(html.SerializeChildren(n)) },
		func(c *Call, v js.Value) {
			n, _ := shadow(c)
			s := w.ttValue(c, v, ttHTML, true, "ShadowRoot innerHTML", ttSetErr("ShadowRoot", "innerHTML")) // trustedtypes.go
			c.Check(html.SetInnerHTML(n, s))
		})
	sr.Getter("activeElement", func(c *Call) js.Value {
		n, _ := shadow(c)
		d := n.OwnerDocument
		if d == nil || d.Focused() == nil {
			return js.Null
		}
		t := dom.Retarget(d.Focused(), n)
		if t == nil || t.Type != dom.ElementNode || t.Root() != n {
			return js.Null
		}
		return w.Wrap(t)
	})
	sr.Getter("styleSheets", func(c *Call) js.Value {
		n, _ := shadow(c)
		var out []js.Value
		for _, sn := range shadowSheetNodes(n) {
			if o := w.Wrap(sn).Object(); o != nil {
				if v := c.Get(o, "sheet"); !v.IsNullish() {
					out = append(out, v)
				}
			}
		}
		return w.NewArray(out...)
	})
	sr.Prop("adoptedStyleSheets", func(c *Call) js.Value {
		n, _ := shadow(c)
		st := w.shadowStateOf(n)
		if st.adopted.Object() == nil {
			st.adopted = w.NewArray()
		}
		return st.adopted
	}, func(c *Call, v js.Value) {
		n, _ := shadow(c)
		var sheets []*css.Stylesheet
		vals := c.Sequence(v)
		for _, x := range vals {
			var h *sheetHost
			if o := x.Object(); o != nil {
				h, _ = o.Host().(*sheetHost)
			}
			if h == nil || !h.constructed {
				c.DOMError("NotAllowedError", "Can't adopt non-constructed stylesheets.")
			}
			sheets = append(sheets, h.sheet)
		}
		w.shadowStateOf(n).adopted = w.NewArray(vals...)
		if r := w.host.Resolver(); r != nil {
			r.SetAdoptedSheets(n, sheets) // re-collected and diffed at the next sync
			w.host.RequestRender()
		} else {
			w.cssomChanged()
		}
	})
	sr.Method("getSelection", 0, func(c *Call) js.Value { return w.getSelection() })
	sr.Method("elementFromPoint", 2, func(c *Call) js.Value {
		doc := w.Wrap(&w.doc.Node).Object()
		r := c.Call(c.Get(doc, "elementFromPoint"), doc.Value(), c.Arg(0), c.Arg(1))
		n, _ := shadow(c)
		if t := w.nodeOf(r); t != nil {
			return w.Wrap(dom.Retarget(t, n))
		}
		return r
	})

	// Document.parseHTMLUnsafe
	w.classes["Document"].Static("parseHTMLUnsafe", 1, func(c *Call) js.Value {
		c.Need(1)
		// Trusted Types (trustedtypes.go)
		markup := w.ttValue(c, c.Arg(0), ttHTML, false, "Document parseHTMLUnsafe", ttExecErr("Document", "parseHTMLUnsafe"))
		d, _ := html.ParseChecked(markup, w.scriptParseOptions("about:blank")) // = html.ParseHTMLUnsafe, interruptible
		return w.Wrap(&d.Node)
	})

	// HTMLSlotElement
	slot := w.classes["HTMLSlotElement"]
	flatten := func(c *Call) bool {
		if o := c.Arg(0).Object(); o != nil {
			return c.RT.ToBoolean(c.Get(o, "flatten"))
		}
		return false
	}
	assigned := func(c *Call) []*dom.Node {
		n := c.Node()
		if flatten(c) {
			return n.FlattenedAssignedNodes()
		}
		return n.AssignedNodes()
	}
	slot.Method("assignedNodes", 0, func(c *Call) js.Value {
		var out []js.Value
		for _, x := range assigned(c) {
			out = append(out, w.Wrap(x))
		}
		return w.NewArray(out...)
	})
	slot.Method("assignedElements", 0, func(c *Call) js.Value {
		var out []js.Value
		for _, x := range assigned(c) {
			if x.Type == dom.ElementNode {
				out = append(out, w.Wrap(x))
			}
		}
		return w.NewArray(out...)
	})
	slot.Method("assign", 0, func(c *Call) js.Value {
		var nodes []*dom.Node
		for i := range c.Args {
			x := w.nodeOf(c.Args[i])
			if x == nil || (x.Type != dom.ElementNode && x.Type != dom.TextNode) {
				c.TypeError("Failed to execute 'assign' on 'HTMLSlotElement': The provided value is not of type '(Element or Text)'.")
			}
			nodes = append(nodes, x)
		}
		c.Node().AssignSlot(nodes)
		w.host.RequestRender()
		return js.Undefined
	})

	// HTMLElement.attachInternals
	w.classes["HTMLElement"].Method("attachInternals", 0, func(c *Call) js.Value {
		return w.attachInternals(c, c.Node())
	})
}

// shadowSheetNodes lists the <style>/<link> elements of a shadow tree.
func shadowSheetNodes(root *dom.Node) []*dom.Node {
	var out []*dom.Node
	root.Walk(func(x *dom.Node) bool {
		if x.IsHTMLElement("style") || (x.IsHTMLElement("link") && x.HasAttribute("rel")) {
			out = append(out, x)
		}
		return len(out) < 4096
	})
	return out
}

const shadowStateKey = "webapi.shadow"

func (w *Window) shadowStateOf(n *dom.Node) *shadowState {
	if st, ok := n.UserData(shadowStateKey).(*shadowState); ok {
		return st
	}
	st := &shadowState{adopted: js.Undefined}
	n.SetUserData(shadowStateKey, st)
	return st
}

// attachShadowHooks connects a document's slotchange signals and custom
// element reactions to this window.
func (w *Window) attachShadowHooks(d *dom.Document) {
	prev := d.OnSlotChange
	d.OnSlotChange = func() {
		if prev != nil {
			prev()
		}
		w.rt.EnqueueJob(func() { w.fireSlotChange(d) })
	}
}

// fireSlotChange fires slotchange at the signal slots (a microtask, after
// mutation observers in the same checkpoint).
func (w *Window) fireSlotChange(d *dom.Document) {
	for _, s := range d.TakeSignalSlots() {
		w.FireEvent(s, "slotchange", true, false)
	}
	w.host.RequestRender()
}
