package webapi

import (
	"math"
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/internal/geom"
	"browser/js"
	"browser/svg"
)

func (w *Window) installElement() {
	e := w.DefineClass("Element", "Node", nil, 0)
	el := func(c *Call) *dom.Node {
		n := c.Node()
		if n.Type != dom.ElementNode {
			c.TypeError("Illegal invocation")
		}
		return n
	}
	e.Getter("namespaceURI", func(c *Call) js.Value { n := el(c); return StrOrNull(n.Namespace, n.Namespace != "") })
	e.Getter("prefix", func(c *Call) js.Value { n := el(c); return StrOrNull(n.Prefix, n.Prefix != "") })
	e.Getter("localName", func(c *Call) js.Value { return Str(el(c).LocalName) })
	e.Getter("tagName", func(c *Call) js.Value { return Str(el(c).TagName()) })
	e.Prop("id", func(c *Call) js.Value { return Str(el(c).ID()) }, func(c *Call, v js.Value) { el(c).SetAttribute("id", w.toStr(v)) })
	e.Prop("className", func(c *Call) js.Value { return Str(el(c).GetAttr("class")) },
		func(c *Call, v js.Value) { el(c).SetAttribute("class", w.toStr(v)) })
	e.PutForwards("classList", func(c *Call) js.Value { return w.tokenList(el(c), "class") }, "value")
	e.Unscopable("slot")
	e.Prop("slot", func(c *Call) js.Value { return Str(el(c).GetAttr("slot")) },
		func(c *Call, v js.Value) { el(c).SetAttribute("slot", w.toStr(v)) })
	e.Method("hasAttributes", 0, func(c *Call) js.Value { return Bool(el(c).HasAttributes()) })
	e.Getter("attributes", func(c *Call) js.Value { return w.attributes(el(c)) })
	e.Method("getAttributeNames", 0, func(c *Call) js.Value { return w.StrArray(el(c).GetAttributeNames()) })
	e.Method("getAttribute", 1, func(c *Call) js.Value {
		c.Need(1)
		v, ok := el(c).GetAttribute(c.Str(0))
		return StrOrNull(v, ok)
	})
	e.Method("getAttributeNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		v, ok := el(c).GetAttributeNS(ns, c.Str(1))
		return StrOrNull(v, ok)
	})
	e.Method("setAttribute", 2, func(c *Call) js.Value {
		c.Need(2)
		n, name := el(c), c.Str(0)
		c.Check(n.SetAttributeChecked(name, w.ttSetAttributeValue(c, n, name, c.Arg(1)))) // trustedtypes.go
		return js.Undefined
	})
	e.Method("setAttributeNS", 3, func(c *Call) js.Value {
		c.Need(3)
		ns, _ := c.NullableStr(0)
		qn := c.Str(1)
		local := qn[strings.IndexByte(qn, ':')+1:]
		c.Check(el(c).SetAttributeNS(ns, qn, w.ttAttrValue(c, el(c), local, ns, c.Arg(2), ttExecErr("Element", "setAttributeNS")))) // trustedtypes.go
		return js.Undefined
	})
	e.Method("removeAttribute", 1, func(c *Call) js.Value { c.Need(1); el(c).RemoveAttribute(c.Str(0)); return js.Undefined })
	e.Method("removeAttributeNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		el(c).RemoveAttributeNS(ns, c.Str(1))
		return js.Undefined
	})
	e.Method("toggleAttribute", 1, func(c *Call) js.Value {
		c.Need(1)
		var force *bool
		if c.Has(1) {
			b := c.Bool(1)
			force = &b
		}
		r, err := el(c).ToggleAttribute(c.Str(0), force)
		c.Check(err)
		return Bool(r)
	})
	e.Method("hasAttribute", 1, func(c *Call) js.Value { c.Need(1); return Bool(el(c).HasAttribute(c.Str(0))) })
	e.Method("hasAttributeNS", 2, func(c *Call) js.Value {
		c.Need(2)
		ns, _ := c.NullableStr(0)
		return Bool(el(c).HasAttributeNS(ns, c.Str(1)))
	})
	e.Method("getAttributeNode", 1, func(c *Call) js.Value {
		n := el(c)
		name := lowerIfHTML(n, c.Str(0))
		for _, a := range n.Attrs {
			if a.QualifiedName() == name {
				return w.attrObject(n, a)
			}
		}
		return js.Null
	})
	e.Method("getAttributeNodeNS", 2, func(c *Call) js.Value {
		n := el(c)
		ns, _ := c.NullableStr(0)
		local := c.Str(1)
		for _, a := range n.Attrs {
			if a.Namespace == ns && a.Name == local {
				return w.attrObject(n, a)
			}
		}
		return js.Null
	})
	e.Method("setAttributeNode", 1, func(c *Call) js.Value { return w.setAttrNode(c, el(c)) })
	e.Method("setAttributeNodeNS", 1, func(c *Call) js.Value { return w.setAttrNode(c, el(c)) })
	e.Method("removeAttributeNode", 1, func(c *Call) js.Value {
		n := el(c)
		h, ok := ArgHost[*attrHost](c, 0)
		if !ok {
			c.TypeError("parameter 1 is not of type 'Attr'.")
		}
		h.get()
		if h.el != n {
			c.DOMError("NotFoundError", "The attribute is not owned by this element.")
		}
		n.RemoveAttributeNS(h.ns, h.local)
		h.el = nil
		return c.Arg(0)
	})
	e.Method("closest", 1, func(c *Call) js.Value {
		c.Need(1)
		r, err := el(c).Closest(c.Str(0))
		c.Check(err)
		return w.Wrap(r)
	})
	matches := func(c *Call) js.Value {
		c.Need(1)
		r, err := el(c).Matches(c.Str(0))
		c.Check(err)
		return Bool(r)
	}
	e.Method("matches", 1, matches)
	e.Method("webkitMatchesSelector", 1, matches)
	e.Method("insertAdjacentElement", 2, func(c *Call) js.Value {
		c.Need(2)
		node := c.ElementArg(1)
		ok, err := el(c).InsertAdjacent(c.Str(0), node)
		c.Check(err)
		if !ok {
			return js.Null
		}
		return c.Arg(1)
	})
	e.Method("insertAdjacentText", 2, func(c *Call) js.Value {
		c.Need(2)
		n := el(c)
		t := n.OwnerDocument.CreateTextNode(c.Str(1))
		_, err := n.InsertAdjacent(c.Str(0), t)
		c.Check(err)
		return js.Undefined
	})
	e.Method("insertAdjacentHTML", 2, func(c *Call) js.Value {
		c.Need(2)
		pos := c.Str(0)
		c.Check(html.InsertAdjacentHTML(el(c), pos, w.ttValue(c, c.Arg(1), ttHTML, false, "Element insertAdjacentHTML", ttExecErr("Element", "insertAdjacentHTML"))))
		return js.Undefined
	})
	e.Prop("innerHTML", func(c *Call) js.Value { return Str(w.serializeChildren(el(c))) }, func(c *Call, v js.Value) {
		s := w.ttValue(c, v, ttHTML, true, "Element innerHTML", ttSetErr("Element", "innerHTML")) // trustedtypes.go
		n := el(c)
		if n.OwnerDocument != nil && !n.OwnerDocument.IsHTML {
			c.Check(w.setInnerXML(n, s))
			return
		}
		c.Check(html.SetInnerHTML(n, s))
	})
	e.Prop("outerHTML", func(c *Call) js.Value { return Str(w.serializeNode(el(c))) }, func(c *Call, v js.Value) {
		s := w.ttValue(c, v, ttHTML, true, "Element outerHTML", ttSetErr("Element", "outerHTML")) // trustedtypes.go
		c.Check(html.SetOuterHTML(el(c), s))
	})
	e.Method("getClientRects", 0, func(c *Call) js.Value {
		var vals []js.Value
		for _, r := range w.clientRects(el(c)) {
			vals = append(vals, w.newDOMRect(r, true))
		}
		return w.newRectList(vals)
	})
	e.Method("getBoundingClientRect", 0, func(c *Call) js.Value {
		r, _ := w.clientRect(el(c))
		return w.newDOMRect(r, true)
	})
	e.Method("scrollIntoView", 0, func(c *Call) js.Value {
		// a promise, as in Chromium 156 (resolved once scrolled: scrolling
		// is instant); bad enum values reject it
		o, msg := w.parseScrollIntoViewArg(c.Arg(0))
		if msg != "" {
			return w.RejectedPromise(w.rt.NewError(js.TypeError, "%s", msg))
		}
		w.scrollIntoViewOpts(el(c), o)
		return w.ResolvedPromise(js.Undefined)
	})
	e.Method("scrollIntoViewIfNeeded", 0, func(c *Call) js.Value {
		a := ScrollAlignCenterIfNeeded
		if v := c.Arg(0); !v.IsUndefined() && !w.rt.ToBoolean(v) {
			a = ScrollAlignNearest
		}
		w.scrollIntoViewOpts(el(c), ScrollIntoViewOptions{Block: a, Inline: a})
		return js.Undefined
	})
	scrollTo := func(c *Call, rel bool) {
		n := el(c)
		x, y, hasX, hasY, beh := w.parseScrollArgs(c)
		w.scrollElement(n, x, y, hasX, hasY, rel, beh)
	}
	e.Method("scroll", 0, func(c *Call) js.Value { scrollTo(c, false); return js.Undefined })
	e.Method("scrollTo", 0, func(c *Call) js.Value { scrollTo(c, false); return js.Undefined })
	e.Method("scrollBy", 0, func(c *Call) js.Value { scrollTo(c, true); return js.Undefined })
	e.Prop("scrollTop", func(c *Call) js.Value { _, y := w.elementScroll(el(c)); return Num(y) }, func(c *Call, v js.Value) {
		w.scrollElement(el(c), 0, finiteOr(w.toNum(v), 0), false, true, false, ScrollBehaviorAuto)
	})
	e.Prop("scrollLeft", func(c *Call) js.Value { x, _ := w.elementScroll(el(c)); return Num(x) }, func(c *Call, v js.Value) {
		w.scrollElement(el(c), finiteOr(w.toNum(v), 0), 0, true, false, false, ScrollBehaviorAuto)
	})
	e.Getter("scrollWidth", func(c *Call) js.Value { sw, _, _, _ := w.scrollInfo(el(c)); return Num(math.Round(sw)) })
	e.Getter("scrollHeight", func(c *Call) js.Value { _, sh, _, _ := w.scrollInfo(el(c)); return Num(math.Round(sh)) })
	e.Getter("clientWidth", func(c *Call) js.Value { _, _, cw, _ := w.scrollInfo(el(c)); return Num(math.Round(cw)) })
	e.Getter("clientHeight", func(c *Call) js.Value { _, _, _, ch := w.scrollInfo(el(c)); return Num(math.Round(ch)) })
	e.Getter("clientTop", func(c *Call) js.Value { return Num(w.borderWidth(el(c), "border-top-width")) })
	e.Getter("clientLeft", func(c *Call) js.Value { return Num(w.borderWidth(el(c), "border-left-width")) })
	e.Method("checkVisibility", 0, func(c *Call) js.Value {
		_, ok := w.clientRect(el(c))
		return Bool(ok)
	})
	e.Handlers("fullscreenchange", "fullscreenerror")
	e.PromiseMethod("requestFullscreen", 0, func(c *Call) js.Value {
		n := el(c)
		if fh, ok := w.host.(FullscreenHost); ok && n.OwnerDocument == w.doc {
			if err := fh.RequestFullscreen(n); err != nil {
				return w.RejectedPromise(err)
			}
			return w.ResolvedPromise(js.Undefined)
		}
		return w.RejectedPromise(TypeErr("Fullscreen is not supported."))
	})
	e.Method("setPointerCapture", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Long(0)
		if pc, ok := w.host.(PointerCaptureHost); ok {
			if name := pc.SetPointerCapture(el(c), id); name != "" {
				c.DOMError(name, pointerCaptureMsg(name, id))
			}
		}
		return js.Undefined
	})
	e.Method("releasePointerCapture", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Long(0)
		if pc, ok := w.host.(PointerCaptureHost); ok {
			if name := pc.ReleasePointerCapture(el(c), id); name != "" {
				c.DOMError(name, pointerCaptureMsg(name, id))
			}
		}
		return js.Undefined
	})
	e.Method("hasPointerCapture", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Long(0)
		if pc, ok := w.host.(PointerCaptureHost); ok {
			return Bool(pc.HasPointerCapture(el(c), id))
		}
		return Bool(false)
	})
	e.Method("computedStyleMap", 0, func(c *Call) js.Value { return w.computedStyleMap(c) }) // typedom.go
	w.parentNodeMixin(e)
	w.childNodeMixin(e)
	w.nonDocTypeChildMixin(e)

	w.installHTMLElement()
	w.installSVGElement()
	me := w.DefineClass("MathMLElement", "Element", nil, 0)
	w.inlineStyleMixin(me)
	// MathMLElement includes GlobalEventHandlers and HTMLOrSVGElement
	me.Getter("dataset", func(c *Call) js.Value { return w.dataset(c.Node()) })
	me.Reflect("nonce:nonce", "autofocus:bool")
	w.focusMixin(me)
	me.Handlers(globalHandlerNames...)
}

func finiteOr(f, def float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return def
	}
	return f
}

// ---------------------------------------------------------------------------
// HTMLElement

func (w *Window) installHTMLElement() {
	he := w.DefineClass("HTMLElement", "Element", w.htmlElementCtor("HTMLElement"), 0)
	el := func(c *Call) *dom.Node { return c.Node() }
	he.Reflect("title", "lang", "accessKey=accesskey", "nonce:nonce", "autofocus:bool", "inert:bool",
		"dir:enum:ltr|rtl|auto::", "translate=translate:enum:yes|no:yes:yes",
		"autocapitalize", "enterKeyHint=enterkeyhint:enum:enter|done|go|next|previous|search|send::", "inputMode=inputmode:enum:none|text|tel|url|email|numeric|decimal|search::", "popover:nenum:auto|manual|hint::manual")
	// translate is a boolean IDL attribute backed by an enumerated attribute.
	he.Prop("translate", func(c *Call) js.Value {
		for n := el(c); n != nil; n = n.ParentElement() {
			if v, ok := n.GetAttribute("translate"); ok {
				switch strings.ToLower(v) {
				case "", "yes":
					return Bool(true)
				case "no":
					return Bool(false)
				}
			}
		}
		return Bool(true)
	}, func(c *Call, v js.Value) {
		if c.RT.ToBoolean(v) {
			el(c).SetAttribute("translate", "yes")
		} else {
			el(c).SetAttribute("translate", "no")
		}
	})
	he.Prop("hidden", func(c *Call) js.Value {
		v, ok := el(c).GetAttribute("hidden")
		if !ok {
			return Bool(false)
		}
		if strings.EqualFold(v, "until-found") {
			return Str("until-found")
		}
		return Bool(true)
	}, func(c *Call, v js.Value) {
		if v.IsString() && strings.EqualFold(v.StringValue(), "until-found") {
			el(c).SetAttribute("hidden", "until-found")
			return
		}
		el(c).SetBoolAttr("hidden", c.RT.ToBoolean(v))
	})
	he.Prop("draggable", func(c *Call) js.Value {
		n := el(c)
		v, ok := n.GetAttribute("draggable")
		if ok {
			switch strings.ToLower(v) {
			case "true":
				return Bool(true)
			case "false":
				return Bool(false)
			}
		}
		return Bool(n.LocalName == "img" || (n.LocalName == "a" && n.HasAttribute("href")))
	}, func(c *Call, v js.Value) {
		el(c).SetAttribute("draggable", strconv.FormatBool(c.RT.ToBoolean(v)))
	})
	he.Prop("spellcheck", func(c *Call) js.Value {
		for n := el(c); n != nil; n = n.ParentElement() {
			if v, ok := n.GetAttribute("spellcheck"); ok {
				switch strings.ToLower(v) {
				case "", "true":
					return Bool(true)
				case "false":
					return Bool(false)
				}
			}
		}
		return Bool(true)
	}, func(c *Call, v js.Value) {
		el(c).SetAttribute("spellcheck", strconv.FormatBool(c.RT.ToBoolean(v)))
	})
	he.Getter("accessKeyLabel", func(c *Call) js.Value { return Str("") })
	he.Prop("contentEditable", func(c *Call) js.Value {
		v, ok := el(c).GetAttribute("contenteditable")
		if !ok {
			return Str("inherit")
		}
		switch strings.ToLower(v) {
		case "", "true":
			return Str("true")
		case "false":
			return Str("false")
		case "plaintext-only":
			return Str("plaintext-only")
		}
		return Str("inherit")
	}, func(c *Call, v js.Value) {
		s := strings.ToLower(w.toStr(v))
		switch s {
		case "inherit":
			el(c).RemoveAttribute("contenteditable")
		case "true", "false", "plaintext-only":
			el(c).SetAttribute("contenteditable", s)
		default:
			c.DOMError("SyntaxError", "The value provided ('"+s+"') is not one of 'true', 'false', 'plaintext-only', or 'inherit'.")
		}
	})
	he.Getter("isContentEditable", func(c *Call) js.Value { return Bool(el(c).IsContentEditable()) })
	he.Prop("innerText", func(c *Call) js.Value { return Str(w.innerText(el(c))) }, func(c *Call, v js.Value) {
		s := ""
		if isHTMLScript(el(c)) {
			s = w.ttScriptTextSetter(c, el(c), v, "innerText", true) // trustedtypes.go
		} else if !v.IsNull() {
			s = w.toStr(v)
		}
		w.setInnerText(el(c), s)
	})
	he.Prop("outerText", func(c *Call) js.Value { return Str(w.innerText(el(c))) }, func(c *Call, v js.Value) {
		n := el(c)
		if n.Parent == nil {
			c.DOMError("NoModificationAllowedError", "The element has no parent.")
		}
		t := n.OwnerDocument.CreateTextNode(w.toStr(v))
		c.Check(n.Parent.ReplaceChild(t, n))
	})
	he.Method("click", 0, func(c *Call) js.Value { w.Click(el(c), false); return js.Undefined })
	w.focusMixin(he)
	he.Getter("offsetParent", func(c *Call) js.Value { p, _ := w.offset(el(c)); return w.Wrap(p) })
	he.Getter("offsetTop", func(c *Call) js.Value { _, r := w.offset(el(c)); return Num(math.Round(r.Min.Y)) })
	he.Getter("offsetLeft", func(c *Call) js.Value { _, r := w.offset(el(c)); return Num(math.Round(r.Min.X)) })
	he.Getter("offsetWidth", func(c *Call) js.Value { _, r := w.offset(el(c)); return Num(math.Round(r.W())) })
	he.Getter("offsetHeight", func(c *Call) js.Value { _, r := w.offset(el(c)); return Num(math.Round(r.H())) })
	he.Method("attachInternals", 0, func(c *Call) js.Value {
		c.DOMError("NotSupportedError", "Custom elements are not supported.")
		return js.Undefined
	})
	he.Method("showPopover", 0, func(c *Call) js.Value { return js.Undefined })
	he.Method("hidePopover", 0, func(c *Call) js.Value { return js.Undefined })
	he.Method("togglePopover", 0, func(c *Call) js.Value { return Bool(false) })
	w.inlineStyleMixin(he)
	he.Getter("dataset", func(c *Call) js.Value { return w.dataset(el(c)) })
	he.Handlers(globalHandlerNames...)
}

// focusMixin adds tabIndex/focus/blur (HTMLOrSVGElement).
func (w *Window) focusMixin(cl *Class) {
	cl.Prop("tabIndex", func(c *Call) js.Value { return Int(tabIndexIDL(c.Node())) }, func(c *Call, v js.Value) {
		c.Node().SetAttribute("tabindex", strconv.Itoa(int(toInt32(w.toNum(v)))))
	})
	cl.Method("focus", 0, func(c *Call) js.Value {
		n := c.Node()
		var old *dom.Node
		if d := n.OwnerDocument; d != nil {
			old = d.Focused()
		}
		w.Focus(n)
		if d := n.OwnerDocument; d != nil {
			if f := d.Focused(); f != nil && f != old {
				w.focusScroll(f, c.Arg(0))
			}
		}
		return js.Undefined
	})
	cl.Method("blur", 0, func(c *Call) js.Value { w.Blur(c.Node()); return js.Undefined })
}

// ---------------------------------------------------------------------------
// SVGElement

func (w *Window) installSVGElement() {
	for _, p := range svgClasses {
		w.DefineClass(p[0], p[1], nil, 0)
	}
	se := w.classes["SVGElement"]
	se.Getter("className", func(c *Call) js.Value { return w.animatedString(c.Node(), "class") })
	se.Getter("ownerSVGElement", func(c *Call) js.Value {
		for p := c.Node().ParentElement(); p != nil; p = p.ParentElement() {
			if p.IsSVG() && p.LocalName == "svg" {
				return w.Wrap(p)
			}
		}
		return js.Null
	})
	se.Getter("viewportElement", func(c *Call) js.Value {
		for p := c.Node().ParentElement(); p != nil; p = p.ParentElement() {
			if p.IsSVG() && (p.LocalName == "svg" || p.LocalName == "symbol") {
				return w.Wrap(p)
			}
		}
		return js.Null
	})
	se.Getter("dataset", func(c *Call) js.Value { return w.dataset(c.Node()) })
	se.Reflect("nonce:nonce", "autofocus:bool") // HTMLOrSVGElement
	w.focusMixin(se)
	w.inlineStyleMixin(se)
	se.Handlers(globalHandlerNames...)

	sg := w.classes["SVGGraphicsElement"]
	sg.Method("getBBox", 0, func(c *Call) js.Value {
		r := svg.BBox(c.Node(), w.host.Resolver())
		return w.newDOMRect(r, false)
	})
	matrix := func(m geom.Matrix) js.Value {
		return w.newDOMMatrix(m)
	}
	sg.Method("getCTM", 0, func(c *Call) js.Value { return matrix(svg.CTM(c.Node(), w.host.Resolver())) })
	sg.Method("getScreenCTM", 0, func(c *Call) js.Value {
		n := c.Node()
		if root := outerSVG(n); root != nil {
			if vp, m, ok := w.svgViewport(root); ok {
				return matrix(m.Mul(svg.ScreenCTM(n, w.host.Resolver(), vp)))
			}
		}
		return matrix(svg.ScreenCTM(n, w.host.Resolver(), geom.Rect{}))
	})
	w.installSVGTransform() // svg_transform.go
	sg.Getter("transform", func(c *Call) js.Value { return w.animatedTransformList(c.Node(), "transform") })
	w.classes["SVGGradientElement"].Getter("gradientTransform", func(c *Call) js.Value {
		return w.animatedTransformList(c.Node(), "gradientTransform")
	})
	w.classes["SVGPatternElement"].Getter("patternTransform", func(c *Call) js.Value {
		return w.animatedTransformList(c.Node(), "patternTransform")
	})
	sgeo := w.classes["SVGGeometryElement"]
	sgeo.Method("getTotalLength", 0, func(c *Call) js.Value { return Num(svg.TotalLength(c.Node(), w.host.Resolver())) })
	sgeo.Method("getPointAtLength", 1, func(c *Call) js.Value {
		p, _ := svg.PointAtLength(c.Node(), w.host.Resolver(), c.Num(0))
		return w.newDOMPoint(p.X, p.Y)
	})
	sgeo.Method("isPointInFill", 0, func(c *Call) js.Value { return Bool(false) })
	sgeo.Method("isPointInStroke", 0, func(c *Call) js.Value { return Bool(false) })
	ssvg := w.classes["SVGSVGElement"]
	w.installSVGSVGFactories(ssvg) // svg_transform.go
	ssvg.Method("getElementById", 1, func(c *Call) js.Value { return w.Wrap(c.Node().GetElementByID(c.Str(0))) })
	ssvg.Method("suspendRedraw", 1, func(c *Call) js.Value { return Int(0) })
	ssvg.Method("unsuspendRedraw", 1, func(c *Call) js.Value { return js.Undefined })
	ssvg.Method("forceRedraw", 0, func(c *Call) js.Value { return js.Undefined })
	w.installSVGSVGTimeline(ssvg) // svg_anim.go
	for _, k := range []string{"width", "height", "x", "y"} {
		k := k
		ssvg.Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
		w.classes["SVGRectElement"].Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
		w.classes["SVGImageElement"].Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
		w.classes["SVGUseElement"].Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
	}
	for _, k := range []string{"cx", "cy", "r"} {
		k := k
		w.classes["SVGCircleElement"].Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
	}
	for _, k := range []string{"x1", "y1", "x2", "y2"} {
		k := k
		w.classes["SVGLineElement"].Getter(k, func(c *Call) js.Value { return w.animatedLength(c.Node(), k) })
	}
	for _, cls := range []string{"SVGAElement", "SVGUseElement", "SVGImageElement", "SVGScriptElement", "SVGLinearGradientElement", "SVGRadialGradientElement", "SVGPatternElement", "SVGTextPathElement"} {
		w.classes[cls].Getter("href", func(c *Call) js.Value {
			n := c.Node()
			attr := "href"
			if !n.HasAttribute("href") && n.HasAttributeNS(dom.NamespaceXLink, "href") {
				return w.newSVGAnimString(n, "href", dom.NamespaceXLink)
			}
			return w.animatedString(n, attr)
		})
	}
	w.classes["SVGTextContentElement"].Method("getComputedTextLength", 0, func(c *Call) js.Value {
		return Num(svg.ComputedTextLength(c.Node(), w.host.Resolver(), nil))
	})
	w.classes["SVGTextContentElement"].Method("getNumberOfChars", 0, func(c *Call) js.Value {
		return Int(dom.UTF16Len(c.Node().TextContent()))
	})
	w.installSVGAnimation() // svg_anim.go
	w.installSVGAnimatedString()
}

// outerSVG returns the outermost <svg> of n's SVG fragment: the search
// stops at the first non-SVG or <foreignObject> ancestor, so an <svg>
// inside foreignObject content is the root of its own fragment.
func outerSVG(n *dom.Node) *dom.Node {
	var root *dom.Node
	for p := n; p != nil && p.Type == dom.ElementNode && p.IsSVG() && (p == n || p.LocalName != "foreignObject"); p = p.ParentElement() {
		if p.LocalName == "svg" {
			root = p
		}
	}
	return root
}

// animatedString returns an SVGAnimatedString-like object for attr.
func (w *Window) animatedString(n *dom.Node, attr string) js.Value {
	return w.newSVGAnimString(n, attr, "") // svg_animstring.go
}

func (w *Window) animatedValue(v js.Value) js.Value {
	o := w.rt.NewObject()
	o.DefineDataProperty("baseVal", v, true, true, true)
	o.DefineDataProperty("animVal", v, true, true, true)
	return o.Value()
}

// animatedLength returns an SVGAnimatedLength-like object.
func (w *Window) animatedLength(n *dom.Node, attr string) js.Value {
	mk := func(animated bool) *js.Object {
		l := w.rt.NewObject()
		str := func() string {
			v := n.GetAttr(attr)
			if animated {
				v = w.smilAnimVal(n, attr, v) // svg_anim.go
			}
			return v
		}
		val := func() float64 {
			f, _ := parseHTMLFloat(str())
			return f
		}
		set := func(c *Call, v string) js.Value {
			if animated {
				c.DOMError("NoModificationAllowedError", "The animVal object is read-only.")
			}
			n.SetAttribute(attr, v)
			return js.Undefined
		}
		l.DefineAccessor("value", w.Func("get value", 0, func(c *Call) js.Value { return Num(val()) }),
			w.Func("set value", 1, func(c *Call) js.Value { return set(c, formatJSNumber(c.Num(0))) }), true, true)
		l.DefineAccessor("valueAsString", w.Func("get valueAsString", 0, func(c *Call) js.Value { return Str(str()) }),
			w.Func("set valueAsString", 1, func(c *Call) js.Value { return set(c, c.Str(0)) }), true, true)
		l.DefineAccessor("valueInSpecifiedUnits", w.Func("get", 0, func(c *Call) js.Value { return Num(val()) }), nil, true, true)
		l.DefineDataProperty("unitType", Int(1), false, true, true)
		return l
	}
	o := w.rt.NewObject()
	o.DefineDataProperty("baseVal", mk(false).Value(), false, true, true)
	o.DefineDataProperty("animVal", mk(true).Value(), false, true, true)
	return o.Value()
}

// ---------------------------------------------------------------------------
// Focus and click

// Click implements HTMLElement.click() (synthetic click; trusted=false
// unless called by the engine with trusted=true).
func (w *Window) Click(n *dom.Node, trusted bool) {
	if n.IsHTML() && n.CanBeDisabled() && n.IsDisabled() {
		return
	}
	if n.UserData("webapi.clickInProgress") != nil {
		return
	}
	n.SetUserData("webapi.clickInProgress", true)
	defer n.SetUserData("webapi.clickInProgress", nil)
	ev := dom.NewEvent("click", true, true)
	ev.Composed = true
	ev.Interface = "PointerEvent"
	ev.TimeStamp = w.nowMS()
	ev.Detail = &EventData{PointerID: -1, Width: 1, Height: 1}
	ev.IsTrusted = trusted
	if trusted {
		w.DispatchEvent(n, ev)
		return
	}
	dom.Dispatch(n, ev, w.invoke)
	w.forgetEvent(ev)
}

// Focus implements element.focus(): focusing steps with blur/focusout and
// focus/focusin events.
func (w *Window) Focus(n *dom.Node) {
	if t := n.FocusTarget(); t != nil {
		n = t // delegatesFocus shadow hosts focus their delegate
	}
	if n == nil || n.OwnerDocument == nil || !n.IsConnected() || !n.IsFocusable() || !w.focusRendered(n) {
		return
	}
	d := n.OwnerDocument
	old := d.Focused()
	if old == n {
		return
	}
	defer w.host.RequestRender()
	if old != nil {
		// As in browsers, the old element loses focus before blur fires
		// (activeElement is the body in blur/focusout handlers), and a
		// handler that moves focus cancels this focus change.
		d.SetFocus(nil, false)
		if fh, ok := w.host.(FocusHandler); ok {
			fh.FocusChanged(nil)
		}
		related := n
		w.fireFocus(old, "blur", false, related)
		if d.Focused() != nil {
			related = nil
		}
		w.fireFocus(old, "focusout", true, related)
		if related == nil || d.Focused() != nil || !n.IsConnected() || !n.IsFocusable() {
			return
		}
	}
	d.SetFocus(n, false)
	if fh, ok := w.host.(FocusHandler); ok {
		fh.FocusChanged(n)
	}
	w.fireFocus(n, "focus", false, old)
	if d.Focused() != n {
		return
	}
	w.fireFocus(n, "focusin", true, old)
}

// focusRendered reports whether n is being rendered (no display:none on
// it or an ancestor in the flat tree) and visible (visibility:hidden or
// collapse elements are not focusable in browsers), a condition for
// being focusable.
func (w *Window) focusRendered(n *dom.Node) bool {
	r := w.host.Resolver()
	if r == nil {
		return true
	}
	if cs := r.Style(n); cs != nil && cs.Visibility != css.VisibilityVisible {
		return false
	}
	for x, i := n, 0; x != nil && x.Type == dom.ElementNode && i < 4096; x, i = x.FlatTreeParent(), i+1 {
		if cs := r.Style(x); cs == nil || cs.Display.IsNone() {
			return false
		}
	}
	return true
}

// tabIndexIDL implements the tabIndex getter: the parsed tabindex
// attribute, else 0 for elements that are focusable by default in
// browsers (whatever their current state) and -1 otherwise.
func tabIndexIDL(n *dom.Node) int {
	if v, ok := n.GetAttribute("tabindex"); ok {
		if i, ok := parseHTMLInt(v); ok && i >= -1<<31 && i < 1<<31 {
			return int(i)
		}
	}
	if n.Namespace == dom.NamespaceSVG && n.LocalName == "a" {
		return 0
	}
	if !n.IsHTML() {
		return -1
	}
	switch n.LocalName {
	case "a", "area", "button", "frame", "iframe", "input", "object", "select", "textarea":
		return 0
	case "summary":
		if p := n.Parent; p != nil && p.IsHTMLElement("details") {
			for c := p.FirstChild; c != nil; c = c.NextSibling {
				if c.IsHTMLElement("summary") {
					if c == n {
						return 0
					}
					break
				}
			}
		}
	}
	return -1
}

// Blur implements element.blur().
func (w *Window) Blur(n *dom.Node) {
	d := n.OwnerDocument
	if d == nil || d.Focused() != n {
		return
	}
	d.SetFocus(nil, false)
	if fh, ok := w.host.(FocusHandler); ok {
		fh.FocusChanged(nil)
	}
	w.fireFocus(n, "blur", false, nil)
	w.fireFocus(n, "focusout", true, nil)
	w.host.RequestRender()
}

func (w *Window) fireFocus(n *dom.Node, typ string, bubbles bool, related *dom.Node) {
	ev := dom.NewEvent(typ, bubbles, false)
	ev.Interface = "FocusEvent"
	ev.Composed = true
	if related != nil {
		ev.RelatedTarget = related
	}
	ev.Detail = &EventData{}
	w.DispatchEvent(n, ev)
}

// ---------------------------------------------------------------------------
// Geometry helpers (layout queries)

func (w *Window) layoutTree() layoutTree {
	t := w.host.Layout()
	if t == nil {
		return nil
	}
	return t
}

// FullscreenHost is implemented by hosts that implement element
// fullscreen (the engine) for the window's document. Without it
// requestFullscreen rejects and fullscreenEnabled is false.
type FullscreenHost interface {
	// RequestFullscreen makes el fullscreen; an error rejects the promise.
	RequestFullscreen(el *dom.Node) error
	// ExitFullscreen leaves fullscreen; an error (not in fullscreen)
	// rejects the promise.
	ExitFullscreen() error
	// FullscreenElement is document.fullscreenElement (nil: none).
	FullscreenElement() *dom.Node
	// FullscreenEnabled is document.fullscreenEnabled.
	FullscreenEnabled() bool
}

// PointerCaptureHost is implemented by hosts that dispatch pointer input
// (the engine): Element.setPointerCapture and friends. Set and Release
// return "" or the name of the DOMException to throw (NotFoundError for
// an inactive pointer id, InvalidStateError for a disconnected element).
type PointerCaptureHost interface {
	SetPointerCapture(el *dom.Node, pointerID int) string
	ReleasePointerCapture(el *dom.Node, pointerID int) string
	HasPointerCapture(el *dom.Node, pointerID int) bool
}

func pointerCaptureMsg(name string, id int) string {
	if name == "NotFoundError" {
		return "No active pointer with the given id is found."
	}
	return "The element is not connected (pointer " + strconv.Itoa(id) + ")."
}

// docWindow returns the window of n's document when that is another
// window's document (a same-origin frame's node reached through
// contentDocument is wrapped by the accessing window), so geometry is
// answered from the layout of the document n belongs to; nil otherwise.
func (w *Window) docWindow(n *dom.Node) *Window {
	if n == nil || n.OwnerDocument == nil || n.OwnerDocument == w.doc {
		return nil
	}
	o, ok := n.OwnerDocument.Window.(*Window)
	if !ok || o == w || o.closed || o.doc != n.OwnerDocument {
		return nil
	}
	return o
}

// clientRect returns the border box in viewport coordinates.
func (w *Window) clientRect(n *dom.Node) (geom.Rect, bool) {
	if o := w.docWindow(n); o != nil {
		return o.clientRect(n)
	}
	t := w.layoutTree()
	if t == nil || n == nil {
		return geom.Rect{}, false
	}
	r, ok := t.BorderBox(n)
	if !ok {
		if n.IsSVG() && n.LocalName != "svg" {
			if root := outerSVG(n); root != nil {
				if vp, m, ok := w.svgViewport(root); ok {
					bb := svg.BBox(n, w.host.Resolver())
					return m.Mul(svg.ScreenCTM(n, w.host.Resolver(), vp)).TransformRect(bb), true
				}
			}
		}
		return geom.Rect{}, false
	}
	sx, sy := w.host.Scroll()
	return r.Translate(-sx, -sy), true
}

// svgViewport returns the content box of the inline <svg> root in layout
// coordinates (the viewport svg geometry functions take) and the matrix
// from there to viewport coordinates (the <svg> box's transforms, scroll
// offsets and enclosing foreignObjects applied).
func (w *Window) svgViewport(root *dom.Node) (geom.Rect, geom.Matrix, bool) {
	if o := w.docWindow(root); o != nil {
		return o.svgViewport(root)
	}
	t := w.layoutTree()
	if t == nil {
		return geom.Rect{}, geom.Identity, false
	}
	vp, m, ok := t.SVGViewport(root)
	if !ok {
		return geom.Rect{}, geom.Identity, false
	}
	sx, sy := w.host.Scroll()
	return vp, geom.Translate(-sx, -sy).Mul(m), true
}

func (w *Window) clientRects(n *dom.Node) []geom.Rect {
	if o := w.docWindow(n); o != nil {
		return o.clientRects(n)
	}
	t := w.layoutTree()
	if t == nil {
		return nil
	}
	sx, sy := w.host.Scroll()
	rs := t.ClientRects(n)
	out := make([]geom.Rect, len(rs))
	for i, r := range rs {
		out[i] = r.Translate(-sx, -sy)
	}
	return out
}

// textClientRects is clientRects of the part [s, e) of text node n.
func (w *Window) textClientRects(n *dom.Node, s, e int) []geom.Rect {
	if o := w.docWindow(n); o != nil {
		return o.textClientRects(n, s, e)
	}
	t := w.layoutTree()
	if t == nil {
		return nil
	}
	sx, sy := w.host.Scroll()
	rs := t.TextClientRects(n, s, e)
	for i := range rs {
		rs[i] = rs[i].Translate(-sx, -sy)
	}
	return rs
}

func (w *Window) offset(n *dom.Node) (*dom.Node, geom.Rect) {
	if o := w.docWindow(n); o != nil {
		return o.offset(n)
	}
	t := w.layoutTree()
	if t == nil {
		return nil, geom.Rect{}
	}
	return t.Offset(n)
}

func (w *Window) isViewportScroller(n *dom.Node) bool {
	d := n.OwnerDocument
	if d == nil || d != w.doc {
		return false
	}
	if n == d.DocumentElement() {
		return d.Mode != dom.Quirks
	}
	if n == d.Body() {
		return d.Mode == dom.Quirks
	}
	return false
}

func (w *Window) elementScroll(n *dom.Node) (float64, float64) {
	if dw := w.docWindow(n); dw != nil {
		return dw.elementScroll(n)
	}
	if w.isViewportScroller(n) {
		return w.host.Scroll()
	}
	if es, ok := w.host.(ElementScroller); ok {
		return es.ElementScroll(n)
	}
	t := w.layoutTree()
	if t == nil {
		return 0, 0
	}
	return t.ScrollPosition(n)
}

func (w *Window) scrollElement(n *dom.Node, x, y float64, hasX, hasY, rel bool, b ScrollBehavior) {
	if dw := w.docWindow(n); dw != nil {
		dw.scrollElement(n, x, y, hasX, hasY, rel, b)
		return
	}
	if ss, ok := w.host.(SmoothScroller); ok {
		if w.isViewportScroller(n) {
			ss.ScrollViewport(x, y, hasX, hasY, rel, b)
		} else {
			ss.ScrollElement(n, x, y, hasX, hasY, rel, b)
		}
		return
	}
	cx, cy := w.elementScroll(n)
	nx, ny := cx, cy
	if hasX {
		if rel {
			nx = cx + x
		} else {
			nx = x
		}
	}
	if hasY {
		if rel {
			ny = cy + y
		} else {
			ny = y
		}
	}
	w.setElementScroll(n, nx, ny)
}

func (w *Window) setElementScroll(n *dom.Node, x, y float64) {
	if w.isViewportScroller(n) {
		cx, cy := w.host.Scroll()
		w.host.ScrollTo(x, y)
		if ax, ay := w.host.Scroll(); ax != cx || ay != cy {
			w.queueScrollEvent(nil)
			w.queueScrollEndEvent(nil)
		}
		return
	}
	if es, ok := w.host.(ElementScroller); ok {
		es.SetElementScroll(n, x, y)
		return
	}
	t := w.layoutTree()
	if t == nil {
		return
	}
	ox, oy := t.ScrollPosition(n)
	t.SetScroll(n, x, y)
	nx, ny := t.ScrollPosition(n)
	if nx != ox || ny != oy {
		w.host.RequestRender()
		w.queueScrollEvent(n)
		w.queueScrollEndEvent(n)
	}
}

func (w *Window) scrollInfo(n *dom.Node) (sw, sh, cw, ch float64) {
	t := w.layoutTree()
	if t == nil {
		return
	}
	if w.isViewportScroller(n) {
		// the layout viewport minus the classic scrollbar gutter (785
		// for an 800 px window with a 15 px scrollbar, as in Chrome):
		// scripts compute the scrollbar width as innerWidth - clientWidth
		sw, sh, cw, ch = t.ScrollInfo(nil)
		if cw <= 0 && ch <= 0 {
			cw, ch = w.host.Viewport()
		}
		return math.Max(sw, cw), math.Max(sh, ch), cw, ch
	}
	return t.ScrollInfo(n)
}

func (w *Window) borderWidth(n *dom.Node, prop string) float64 {
	r := w.host.Resolver()
	if r == nil {
		return 0
	}
	if _, ok := w.clientRect(n); !ok {
		return 0
	}
	cs := r.Style(n)
	if cs == nil {
		return 0
	}
	f, _ := parseHTMLFloat(cs.GetPropertyValue(prop))
	return math.Round(f)
}

// scrollIntoView scrolls n into view (fragment navigation and
// scrollIntoView(arg); invalid options fall back to the defaults).
func (w *Window) scrollIntoView(n *dom.Node, opt js.Value) {
	o, _ := w.parseScrollIntoViewArg(opt)
	w.scrollIntoViewOpts(n, o)
}

// ---------------------------------------------------------------------------
// innerText: see innertext.go

func (w *Window) setInnerText(n *dom.Node, s string) {
	doc := n.OwnerDocument
	frag := doc.CreateDocumentFragment()
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if i > 0 {
			frag.AppendChild(doc.CreateElement("br"))
		}
		if l != "" {
			frag.AppendChild(doc.CreateTextNode(l))
		}
	}
	n.ReplaceChildren(frag)
}

var _ = css.Origin(0)
