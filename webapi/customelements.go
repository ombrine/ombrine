package webapi

// Custom elements (HTML Standard §4.13): CustomElementRegistry, element
// upgrades, lifecycle callbacks through the custom element reactions stack
// ([CEReactions] around every binding call, see wrapFn), autonomous and
// customized built-in elements, ElementInternals and CustomStateSet.
//
// dom tells us about connections, disconnections, adoptions, attribute
// changes and clones through dom.CustomElementHooks (ceHooks); the HTML
// parser asks us to create elements for tokens through
// dom.ParserCustomElementHooks.

import (
	"browser/dom"
	"browser/js"
)

type ceDefinition struct {
	w               *Window
	name, localName string
	ctor, proto     *js.Object
	observed        map[string]bool
	connected       js.Value
	disconnected    js.Value
	adopted         js.Value
	attrChanged     js.Value
	connectedMove   js.Value
	formAssociated  bool
	faCallback      js.Value // formAssociatedCallback
	fResetCallback  js.Value
	fDisabledCb     js.Value
	fRestoreCb      js.Value
	disableInternal bool
	disableShadow   bool
	stack           []*dom.Node // construction stack; nil = "already constructed" marker
}

// CEHooks implements dom.CEHooksProvider: reactions keep working for
// elements adopted into documents without a window.
func (d *ceDefinition) CEHooks() dom.CustomElementHooks { return d.w.ceReg().hooks }

func (d *ceDefinition) autonomous() bool { return d.name == d.localName }

type ceReactionKind uint8

const (
	ceUpgrade ceReactionKind = iota
	ceCallback
)

type ceReaction struct {
	kind ceReactionKind
	def  *ceDefinition
	fn   js.Value
	args []js.Value
}

// ceElemData is per-element custom element data (dom.Node CEExtra).
type ceElemData struct {
	reactions []ceReaction
	internals *js.Object
	formValue js.Value
	formState js.Value
	validity  map[string]bool
	valMsg    string
	statesObj *js.Object
}

func ceData(n *dom.Node) *ceElemData {
	if d, ok := n.CEExtra().(*ceElemData); ok {
		return d
	}
	d := &ceElemData{}
	n.SetCEExtra(d)
	return d
}

type ceRegistry struct {
	w            *Window
	defs         map[string]*ceDefinition
	byCtor       map[*js.Object]*ceDefinition
	byProto      map[*js.Object]*ceDefinition
	waiting      map[string][]func(js.Value)
	whenObjs     map[string]*js.Object
	defining     bool
	stack        [][]*dom.Node // custom element reactions stack
	backup       []*dom.Node
	backupQueued bool
	hooks        *ceHooks
}

const maxCEQueue = 1 << 20

func (w *Window) ceReg() *ceRegistry {
	if w.customElements == nil {
		return nil
	}
	r, _ := w.customElements.Host().(*ceRegistry)
	return r
}

// ceActive returns the registry when [CEReactions] bookkeeping is needed.
func (w *Window) ceActive() *ceRegistry {
	r := w.ceReg()
	if r == nil || (len(r.defs) == 0 && len(r.stack) == 0) {
		return nil
	}
	return r
}

func (r *ceRegistry) push() { r.stack = append(r.stack, nil) }

// ceReactions runs fn in its own [CEReactions] element queue, for binding
// entry points that wrapFn does not cover: named-property setters and
// deleters of exotic objects (el.style.color = v, el.dataset.x = v), which
// mutate attributes and must deliver attributeChangedCallback before they
// return, not at the next wrapped call with stale values.
func (w *Window) ceReactions(fn func()) {
	ce := w.ceActive()
	if ce == nil {
		fn()
		return
	}
	ce.push()
	defer ce.popInvoke()
	fn()
}

// popInvoke pops the current element queue and invokes its reactions.
func (r *ceRegistry) popInvoke() {
	if len(r.stack) == 0 {
		return
	}
	q := r.stack[len(r.stack)-1]
	r.stack[len(r.stack)-1] = nil
	r.stack = r.stack[:len(r.stack)-1]
	if len(q) > 0 {
		r.invoke(q)
	}
}

// lookup implements "look up a custom element definition".
func (r *ceRegistry) lookup(ns, local, is string) *ceDefinition {
	if r == nil || ns != dom.NamespaceHTML {
		return nil
	}
	if d := r.defs[local]; d != nil && d.autonomous() {
		return d
	}
	if is != "" {
		if d := r.defs[is]; d != nil && d.localName == local {
			return d
		}
	}
	return nil
}

// enqueueElement implements "enqueue an element on the appropriate element queue".
func (r *ceRegistry) enqueueElement(el *dom.Node) {
	if len(r.stack) > 0 {
		top := &r.stack[len(r.stack)-1]
		if len(*top) < maxCEQueue {
			*top = append(*top, el)
		}
		return
	}
	if len(r.backup) < maxCEQueue {
		r.backup = append(r.backup, el)
	}
	if !r.backupQueued {
		r.backupQueued = true
		r.w.rt.EnqueueJob(func() {
			r.backupQueued = false
			q := r.backup
			r.backup = nil
			r.invoke(q)
		})
	}
}

func (r *ceRegistry) enqueueCallback(el *dom.Node, fn js.Value, args ...js.Value) {
	if !fn.IsCallable() {
		return
	}
	d := ceData(el)
	if len(d.reactions) >= 4096 {
		return
	}
	def, _ := el.CEDefinition().(*ceDefinition)
	d.reactions = append(d.reactions, ceReaction{kind: ceCallback, def: def, fn: fn, args: args})
	r.enqueueElement(el)
}

func (r *ceRegistry) enqueueUpgrade(el *dom.Node, def *ceDefinition) {
	d := ceData(el)
	d.reactions = append(d.reactions, ceReaction{kind: ceUpgrade, def: def})
	r.enqueueElement(el)
}

// invoke implements "invoke custom element reactions" for an element queue.
func (r *ceRegistry) invoke(q []*dom.Node) {
	w := r.w
	for i := 0; i < len(q); i++ {
		el := q[i]
		d, _ := el.CEExtra().(*ceElemData)
		if d == nil {
			continue
		}
		for len(d.reactions) > 0 && !w.closed {
			re := d.reactions[0]
			d.reactions[0] = ceReaction{} // the array outlives the slice head
			d.reactions = d.reactions[1:]
			switch re.kind {
			case ceUpgrade:
				if err := r.upgrade(el, re.def); err != nil {
					w.reportException(err)
				}
			case ceCallback:
				w.CallFunction(re.fn, w.Wrap(el), re.args...)
			}
		}
	}
}

// tryUpgrade implements "try to upgrade an element".
func (r *ceRegistry) tryUpgrade(el *dom.Node) {
	if el.CEState() != dom.CEUndefined {
		return
	}
	if def := r.lookup(el.Namespace, el.LocalName, el.IsValue()); def != nil {
		r.enqueueUpgrade(el, def)
	}
}

// upgrade implements "upgrade an element".
func (r *ceRegistry) upgrade(el *dom.Node, def *ceDefinition) (err error) {
	st := el.CEState()
	if st != dom.CEUndefined && st != dom.CEUncustomized {
		return nil
	}
	w := r.w
	el.SetCEDefinition(def)
	el.SetCEState(dom.CEFailed)
	for _, a := range el.Attrs {
		if def.observed[a.Name] && def.attrChanged.IsCallable() && a.Namespace == "" {
			r.enqueueCallback(el, def.attrChanged, Str(a.Name), js.Null, Str(a.Value), js.Null)
		} else if a.Namespace != "" && def.observed[a.Name] && def.attrChanged.IsCallable() {
			r.enqueueCallback(el, def.attrChanged, Str(a.Name), js.Null, Str(a.Value), Str(a.Namespace))
		}
	}
	if el.IsConnected() {
		r.enqueueCallback(el, def.connected)
	}
	// the HTMLElement constructor (super()) gives the wrapper the
	// definition's prototype
	wrapper := w.Wrap(el).Object()
	el.SetCEState(dom.CEPrecustomized)
	def.stack = append(def.stack, el)
	res, cerr := w.rt.Construct(def.ctor.Value())
	if len(def.stack) > 0 {
		def.stack[len(def.stack)-1] = nil
		def.stack = def.stack[:len(def.stack)-1]
	}
	if cerr == nil && (res.Object() == nil || res.Object() != wrapper) {
		cerr = w.toJSError(TypeErr("custom element constructor did not return the upgraded element"))
	}
	if cerr != nil {
		el.SetCEDefinition(nil)
		el.SetCEState(dom.CEFailed)
		if d, _ := el.CEExtra().(*ceElemData); d != nil {
			d.reactions = nil
		}
		return cerr
	}
	el.SetCEState(dom.CECustom)
	if def.formAssociated {
		el.SetFormAssociatedCustom(true)
		if f := el.FormOwner(); f != nil {
			r.enqueueCallback(el, def.faCallback, w.Wrap(f))
		}
	}
	return nil
}

// createElement implements "create an element" for HTML elements with a
// possible custom element definition (synchronous: run the constructor).
func (w *Window) createElementCE(doc *dom.Document, local, is string, sync bool) (*dom.Node, error) {
	r := w.ceReg()
	var def *ceDefinition
	if doc == w.doc {
		def = r.lookup(dom.NamespaceHTML, local, is)
	}
	if def == nil {
		n := doc.NewElement(dom.NamespaceHTML, local)
		if is != "" {
			n.SetIsValue(is)
		}
		return n, nil
	}
	if !def.autonomous() {
		n := doc.NewElement(dom.NamespaceHTML, local)
		n.SetIsValue(is)
		n.SetCEState(dom.CEUndefined)
		if sync {
			if err := r.upgrade(n, def); err != nil {
				w.reportException(err)
			}
		} else {
			r.enqueueUpgrade(n, def)
		}
		return n, nil
	}
	if !sync {
		n := doc.NewElement(dom.NamespaceHTML, local)
		n.SetCEState(dom.CEUndefined)
		r.enqueueUpgrade(n, def)
		return n, nil
	}
	res, err := w.rt.Construct(def.ctor.Value())
	var n *dom.Node
	if err == nil {
		n = w.nodeOf(res)
		switch {
		case n == nil || n.Type != dom.ElementNode || !n.IsHTML():
			err = w.toJSError(TypeErr("custom element constructor did not return an HTMLElement"))
		case len(n.Attrs) > 0 || n.FirstChild != nil || n.Parent != nil || n.OwnerDocument != doc || n.LocalName != local:
			err = w.toJSError(DOMErr("NotSupportedError", "custom element constructor returned an unsuitable element"))
		}
	}
	if err != nil {
		w.reportException(err)
		n = doc.NewElement(dom.NamespaceHTML, local)
		n.SetCEState(dom.CEFailed)
		return n, nil
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// dom hooks

type ceHooks struct{ r *ceRegistry }

func (h *ceHooks) Connected(el *dom.Node) {
	r := h.r
	if el.IsCustom() {
		if def, ok := el.CEDefinition().(*ceDefinition); ok {
			r.enqueueCallback(el, def.connected)
			if def.formAssociated {
				if f := el.FormOwner(); f != nil {
					r.enqueueCallback(el, def.faCallback, r.w.Wrap(f))
				}
			}
		}
		return
	}
	if el.OwnerDocument == r.w.doc && len(r.defs) > 0 {
		r.tryUpgrade(el)
	}
}

func (h *ceHooks) Disconnected(el *dom.Node) {
	if def, ok := el.CEDefinition().(*ceDefinition); ok {
		h.r.enqueueCallback(el, def.disconnected)
		if def.formAssociated {
			h.r.enqueueCallback(el, def.faCallback, js.Null)
		}
	}
}

func (h *ceHooks) Adopted(el *dom.Node, oldDoc, newDoc *dom.Document) {
	if def, ok := el.CEDefinition().(*ceDefinition); ok && def.adopted.IsCallable() {
		h.r.enqueueCallback(el, def.adopted, h.r.w.Wrap(&oldDoc.Node), h.r.w.Wrap(&newDoc.Node))
	}
}

func (h *ceHooks) AttributeChanged(el *dom.Node, local, ns, old string, hadOld bool, nv string, hasNew bool) {
	def, ok := el.CEDefinition().(*ceDefinition)
	if !ok || !def.observed[local] || !def.attrChanged.IsCallable() {
		return
	}
	ov, nvv, nsv := js.Null, js.Null, js.Null
	if hadOld {
		ov = Str(old)
	}
	if hasNew {
		nvv = Str(nv)
	}
	if ns != "" {
		nsv = Str(ns)
	}
	h.r.enqueueCallback(el, def.attrChanged, Str(local), ov, nvv, nsv)
}

func (h *ceHooks) Cloned(el *dom.Node) {
	r := h.r
	if el.OwnerDocument != r.w.doc {
		return
	}
	if def := r.lookup(el.Namespace, el.LocalName, el.IsValue()); def != nil {
		r.enqueueUpgrade(el, def)
	}
}

func (h *ceHooks) CreateElementForToken(doc *dom.Document, ns, local string, attrs []dom.Attr) *dom.Node {
	r := h.r
	if len(r.defs) == 0 || doc != r.w.doc {
		return nil
	}
	is := ""
	for _, a := range attrs {
		if a.Name == "is" && a.Namespace == "" {
			is = a.Value
		}
	}
	def := r.lookup(ns, local, is)
	if def == nil {
		return nil
	}
	w := r.w
	if w.depth == 0 {
		w.PerformMicrotaskCheckpoint()
	}
	r.push()
	n, _ := w.createElementCE(doc, local, is, true)
	for _, a := range attrs {
		n.AppendAttrUnchecked(a)
	}
	r.popInvoke()
	return n
}

func (h *ceHooks) BeforeParserInsert() bool {
	if len(h.r.defs) == 0 {
		return false
	}
	h.r.push()
	return true
}

func (h *ceHooks) AfterParserInsert(pushed bool) {
	if pushed {
		h.r.popInvoke()
	}
}

// ---------------------------------------------------------------------------
// HTMLElement constructor

// htmlElementCtor is the [HTMLConstructor] of HTMLElement and the HTML*Element
// interfaces: it creates (new X()) or upgrades (construction stack) the
// element of the custom element definition whose constructor is new.target.
func (w *Window) htmlElementCtor(iface string) Fn {
	return func(c *Call) js.Value {
		r := w.ceReg()
		this := c.This.Object()
		if r == nil || this == nil {
			c.TypeError("Illegal constructor")
		}
		def := r.byProto[this.Prototype()]
		if def == nil {
			c.TypeError("Illegal constructor")
		}
		if def.autonomous() && iface != "HTMLElement" {
			c.TypeError("Illegal constructor: autonomous custom elements must extend HTMLElement")
		}
		if !def.autonomous() && w.classForNode(w.doc.NewElement(dom.NamespaceHTML, def.localName)).Name != iface {
			c.TypeError("Illegal constructor: wrong base interface for a customized built-in element")
		}
		if len(def.stack) == 0 {
			n := w.doc.NewElement(dom.NamespaceHTML, def.localName)
			if !def.autonomous() {
				n.SetIsValue(def.name)
			}
			n.SetCEDefinition(def)
			n.SetCEState(dom.CECustom)
			if def.formAssociated {
				n.SetFormAssociatedCustom(true)
			}
			w.setWrapper(n, this)
			return js.Undefined
		}
		el := def.stack[len(def.stack)-1]
		if el == nil {
			c.DOMError("InvalidStateError", "this custom element was already constructed")
		}
		wrapper := w.Wrap(el).Object()
		wrapper.SetPrototype(this.Prototype())
		def.stack[len(def.stack)-1] = nil
		return wrapper.Value()
	}
}

// ---------------------------------------------------------------------------
// CustomElementRegistry

var ceCallbackNames = []string{"connectedCallback", "disconnectedCallback", "adoptedCallback", "attributeChangedCallback", "connectedMoveCallback"}

func (w *Window) installCustomElements(win *Class) {
	ce := w.DefineClass("CustomElementRegistry", "", nil, 0)
	reg := &ceRegistry{w: w, defs: map[string]*ceDefinition{}, byCtor: map[*js.Object]*ceDefinition{},
		byProto: map[*js.Object]*ceDefinition{}, waiting: map[string][]func(js.Value){}, whenObjs: map[string]*js.Object{}}
	reg.hooks = &ceHooks{r: reg}
	if w.doc != nil {
		w.doc.CustomElements = reg.hooks
	}
	ce.Method("define", 2, func(c *Call) js.Value {
		c.Need(2)
		name := c.Str(0)
		ctor := c.Arg(1).Object()
		if ctor == nil || !ctor.IsConstructor() {
			c.TypeError("The provided value is not a constructor.")
		}
		if !dom.IsValidCustomElementName(name) {
			c.DOMError("SyntaxError", "'"+name+"' is not a valid custom element name")
		}
		if reg.defs[name] != nil {
			c.DOMError("NotSupportedError", "the name '"+name+"' has already been used with this registry")
		}
		if reg.byCtor[ctor] != nil {
			c.DOMError("NotSupportedError", "this constructor has already been used with this registry")
		}
		local := name
		if o := c.Arg(2).Object(); o != nil {
			if ext := c.Get(o, "extends"); !ext.IsNullish() {
				e := w.toStr(ext)
				if dom.IsValidCustomElementName(e) {
					c.DOMError("NotSupportedError", "cannot extend a custom element")
				}
				if w.classForNode(w.doc.NewElement(dom.NamespaceHTML, e)).Name == "HTMLUnknownElement" {
					c.DOMError("NotSupportedError", "'"+e+"' is not a valid element to extend")
				}
				local = e
			}
		}
		if reg.defining {
			c.DOMError("NotSupportedError", "a custom element definition is already being processed")
		}
		reg.defining = true
		def := &ceDefinition{w: w, name: name, localName: local, ctor: ctor, observed: map[string]bool{}}
		func() {
			defer func() { reg.defining = false }()
			pv := c.Get(ctor, "prototype")
			if pv.Object() == nil {
				c.TypeError("The prototype of the constructor is not an object.")
			}
			def.proto = pv.Object()
			cbs := map[string]js.Value{}
			for _, cn := range ceCallbackNames {
				v := c.Get(def.proto, cn)
				if !v.IsUndefined() && !v.IsCallable() {
					c.TypeError("'%s' is not a function", cn)
				}
				cbs[cn] = v
			}
			def.connected, def.disconnected, def.adopted = cbs["connectedCallback"], cbs["disconnectedCallback"], cbs["adoptedCallback"]
			def.attrChanged, def.connectedMove = cbs["attributeChangedCallback"], cbs["connectedMoveCallback"]
			if def.attrChanged.IsCallable() {
				oa := c.Get(ctor, "observedAttributes")
				if !oa.IsUndefined() {
					for _, s := range w.ceStringSequence(c, oa) {
						def.observed[s] = true
					}
				}
			}
			if df := c.Get(ctor, "disabledFeatures"); !df.IsUndefined() {
				for _, s := range w.ceStringSequence(c, df) {
					switch s {
					case "internals":
						def.disableInternal = true
					case "shadow":
						def.disableShadow = true
					}
				}
			}
			def.formAssociated = c.RT.ToBoolean(c.Get(ctor, "formAssociated"))
			if def.formAssociated {
				for _, p := range []struct {
					name string
					dst  *js.Value
				}{{"formAssociatedCallback", &def.faCallback}, {"formResetCallback", &def.fResetCallback},
					{"formDisabledCallback", &def.fDisabledCb}, {"formStateRestoreCallback", &def.fRestoreCb}} {
					v := c.Get(def.proto, p.name)
					if !v.IsUndefined() && !v.IsCallable() {
						c.TypeError("'%s' is not a function", p.name)
					}
					*p.dst = v
				}
			}
		}()
		reg.defs[name] = def
		reg.byCtor[ctor] = def
		reg.byProto[def.proto] = def
		// upgrade candidates in shadow-including tree order
		if len(reg.stack) == 0 {
			reg.push()
			defer reg.popInvoke()
		}
		w.doc.WalkShadowIncluding(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.CEState() == dom.CEUndefined && n.Namespace == dom.NamespaceHTML && n.LocalName == local {
				if def.autonomous() || n.IsValue() == name {
					reg.enqueueUpgrade(n, def)
				}
			}
			return n.Type == dom.ElementNode || n.Type == dom.DocumentNode || n.Type == dom.DocumentFragmentNode
		})
		for _, f := range reg.waiting[name] {
			f(ctor.Value())
		}
		delete(reg.waiting, name)
		return js.Undefined
	})
	ce.Method("get", 1, func(c *Call) js.Value {
		if d := reg.defs[c.Str(0)]; d != nil {
			return d.ctor.Value()
		}
		return js.Undefined
	})
	ce.Method("getName", 1, func(c *Call) js.Value {
		if o := c.Arg(0).Object(); o != nil {
			if d := reg.byCtor[o]; d != nil {
				return Str(d.name)
			}
		}
		return js.Null
	})
	ce.PromiseMethod("whenDefined", 1, func(c *Call) js.Value {
		name := c.Str(0)
		if !dom.IsValidCustomElementName(name) {
			return w.RejectedPromise(DOMErr("SyntaxError", "'"+name+"' is not a valid custom element name"))
		}
		if d := reg.defs[name]; d != nil {
			return w.ResolvedPromise(d.ctor.Value())
		}
		if p := reg.whenObjs[name]; p != nil {
			return p.Value()
		}
		p, resolve, _ := w.NewPromise()
		reg.whenObjs[name] = p
		reg.waiting[name] = append(reg.waiting[name], func(v js.Value) {
			delete(reg.whenObjs, name)
			resolve(v)
		})
		return p.Value()
	})
	ce.Method("upgrade", 1, func(c *Call) js.Value {
		c.Need(1)
		root := c.NodeArg(0)
		root.WalkShadowIncluding(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.CEState() == dom.CEUndefined {
				if def := reg.lookup(n.Namespace, n.LocalName, n.IsValue()); def != nil && n.OwnerDocument == w.doc {
					reg.enqueueUpgrade(n, def)
				}
			}
			return true
		})
		return js.Undefined
	})
	w.customElements = w.rt.NewHostObject(ce.JS, reg)
	win.Getter("customElements", func(c *Call) js.Value { return w.customElements.Value() })
	w.installElementInternals()
	w.installShadowDOM()

	// document.createElement with custom element creation (synchronous
	// constructors for defined autonomous elements, {is} for customized
	// built-ins).
	w.classes["Document"].Method("createElement", 1, func(c *Call) js.Value {
		c.Need(1)
		d := c.Node().AsDocument()
		if d == nil {
			c.TypeError("Illegal invocation")
		}
		probe, err := d.CreateElementChecked(c.Str(0))
		c.Check(err)
		is := ""
		if o := c.Arg(1).Object(); o != nil {
			if v := c.Get(o, "is"); !v.IsNullish() {
				is = w.toStr(v)
			}
		} else if c.Arg(1).IsString() {
			is = c.Str(1)
		}
		if !probe.IsHTML() || (is == "" && probe.CEState() != dom.CEUndefined) || d != w.doc {
			if is != "" && probe.IsHTML() {
				probe.SetIsValue(is)
				probe.SetCEState(dom.CEUndefined)
			}
			return w.Wrap(probe)
		}
		n, err := w.createElementCE(d, probe.LocalName, is, true)
		c.Check(err)
		return w.Wrap(n)
	})
}

// ceStringSequence converts an iterable to a sequence<DOMString>.
func (w *Window) ceStringSequence(c *Call, v js.Value) []string {
	from := c.Get(c.Get(w.global, "Array").Object(), "from")
	arr := c.Call(from, js.Undefined, v)
	o := arr.Object()
	if o == nil {
		c.TypeError("not iterable")
	}
	n := int(w.toNum(c.Get(o, "length")))
	if n > 1<<16 {
		n = 1 << 16
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, w.toStr(c.Get(o, itoa(i))))
	}
	return out
}

// ---------------------------------------------------------------------------
// ElementInternals and CustomStateSet

func (w *Window) installElementInternals() {
	ei := w.DefineClass("ElementInternals", "", nil, 0)
	host := func(c *Call) *dom.Node { return HostAs[*internalsHost](c).el }
	ei.Getter("shadowRoot", func(c *Call) js.Value {
		n := host(c)
		if sr := n.ShadowRoot(); sr != nil && sr.Shadow().AvailableToElementInternals {
			return w.Wrap(sr)
		}
		return js.Null
	})
	faceOnly := func(c *Call) *dom.Node {
		n := host(c)
		def, _ := n.CEDefinition().(*ceDefinition)
		if def == nil || !def.formAssociated {
			c.DOMError("NotSupportedError", "The target element is not a form-associated custom element.")
		}
		return n
	}
	ei.Method("setFormValue", 1, func(c *Call) js.Value {
		n := faceOnly(c)
		d := ceData(n)
		d.formValue = c.Arg(0)
		if c.Has(1) {
			d.formState = c.Arg(1)
		} else {
			d.formState = c.Arg(0)
		}
		return js.Undefined
	})
	ei.Getter("form", func(c *Call) js.Value { return w.Wrap(faceOnly(c).FormOwner()) })
	ei.Getter("willValidate", func(c *Call) js.Value {
		n := faceOnly(c)
		return Bool(!n.IsDisabled() && !n.HasAttribute("readonly"))
	})
	validityKeys := []string{"valueMissing", "typeMismatch", "patternMismatch", "tooLong", "tooShort",
		"rangeUnderflow", "rangeOverflow", "stepMismatch", "badInput", "customError"}
	ei.Method("setValidity", 0, func(c *Call) js.Value {
		n := faceOnly(c)
		d := ceData(n)
		d.validity = map[string]bool{}
		if o := c.Arg(0).Object(); o != nil {
			for _, k := range validityKeys {
				if c.RT.ToBoolean(c.Get(o, k)) {
					d.validity[k] = true
				}
			}
		}
		d.valMsg = ""
		if len(d.validity) > 0 {
			d.valMsg = c.StrOr(1, "")
		}
		return js.Undefined
	})
	validObj := func(c *Call, n *dom.Node) js.Value {
		d := ceData(n)
		o := w.rt.NewObject()
		valid := true
		for _, k := range validityKeys {
			o.Set(w.rt, k, Bool(d.validity[k]))
			if d.validity[k] {
				valid = false
			}
		}
		o.Set(w.rt, "valid", Bool(valid))
		return o.Value()
	}
	ei.Getter("validity", func(c *Call) js.Value { return validObj(c, faceOnly(c)) })
	ei.Getter("validationMessage", func(c *Call) js.Value { return Str(ceData(faceOnly(c)).valMsg) })
	check := func(c *Call) js.Value {
		n := faceOnly(c)
		if len(ceData(n).validity) == 0 {
			return Bool(true)
		}
		w.FireEvent(n, "invalid", false, true)
		return Bool(false)
	}
	ei.Method("checkValidity", 0, check)
	ei.Method("reportValidity", 0, check)
	ei.Getter("labels", func(c *Call) js.Value {
		n := faceOnly(c)
		var out []js.Value
		if id := n.ID(); id != "" {
			n.ShadowIncludingRoot().Walk(func(x *dom.Node) bool {
				if x.IsHTMLElement("label") && x.GetAttr("for") == id {
					out = append(out, w.Wrap(x))
				}
				return true
			})
		}
		return w.NewArray(out...)
	})
	ei.Getter("states", func(c *Call) js.Value {
		n := host(c)
		d := ceData(n)
		if d.statesObj == nil {
			d.statesObj = w.rt.NewHostObject(w.classes["CustomStateSet"].JS, &stateSetHost{el: n})
		}
		return d.statesObj.Value()
	})
	// ARIA reflection on ElementInternals is stored as plain values.
	for _, p := range []string{"role", "ariaLabel", "ariaChecked", "ariaDisabled", "ariaExpanded", "ariaHidden",
		"ariaPressed", "ariaSelected", "ariaValueNow", "ariaValueMin", "ariaValueMax", "ariaValueText", "ariaLive",
		"ariaDescription", "ariaRequired", "ariaInvalid", "ariaHasPopup", "ariaLevel", "ariaOrientation"} {
		key := p
		ei.Prop(key, func(c *Call) js.Value {
			h := HostAs[*internalsHost](c)
			if v, ok := h.aria[key]; ok {
				return Str(v)
			}
			return js.Null
		}, func(c *Call, v js.Value) {
			h := HostAs[*internalsHost](c)
			if h.aria == nil {
				h.aria = map[string]string{}
			}
			if v.IsNullish() {
				delete(h.aria, key)
			} else {
				h.aria[key] = w.toStr(v)
			}
		})
	}

	css := w.DefineClass("CustomStateSet", "", nil, 0)
	sh := func(c *Call) *dom.Node { return HostAs[*stateSetHost](c).el }
	css.Method("add", 1, func(c *Call) js.Value {
		c.Need(1)
		sh(c).AddCustomState(c.Str(0))
		return c.This
	})
	css.Method("delete", 1, func(c *Call) js.Value { return Bool(sh(c).DeleteCustomState(c.Str(0))) })
	css.Method("has", 1, func(c *Call) js.Value { return Bool(sh(c).HasCustomState(c.Str(0))) })
	css.Method("clear", 0, func(c *Call) js.Value { sh(c).ClearCustomStates(); return js.Undefined })
	css.Getter("size", func(c *Call) js.Value { return Int(len(sh(c).CustomStates())) })
	vals := func(c *Call) js.Value {
		var out []js.Value
		for _, s := range sh(c).CustomStates() {
			out = append(out, Str(s))
		}
		return w.NewArray(out...)
	}
	iter := func(method string) Fn {
		return func(c *Call) js.Value {
			arr := vals(c)
			if method == "entries" {
				var pairs []js.Value
				for _, s := range sh(c).CustomStates() {
					pairs = append(pairs, w.NewArray(Str(s), Str(s)))
				}
				arr = w.NewArray(pairs...)
				method = "values"
			}
			return c.Call(c.Get(arr.Object(), method), arr)
		}
	}
	css.Method("values", 0, iter("values"))
	css.Method("keys", 0, iter("values"))
	css.Method("entries", 0, func(c *Call) js.Value { return iter("entries")(c) })
	css.Method("forEach", 1, func(c *Call) js.Value {
		fn := c.Func(0)
		for _, s := range sh(c).CustomStates() {
			c.Call(fn.Value(), c.Arg(1), Str(s), Str(s), c.This)
		}
		return js.Undefined
	})
	css.Iterable("values")
}

type internalsHost struct {
	el   *dom.Node
	aria map[string]string
}

type stateSetHost struct{ el *dom.Node }

// attachInternals implements HTMLElement.attachInternals().
func (w *Window) attachInternals(c *Call, n *dom.Node) js.Value {
	if n.IsValue() != "" {
		c.DOMError("NotSupportedError", "attachInternals() is not supported for customized built-in elements")
	}
	r := w.ceReg()
	def := r.lookup(n.Namespace, n.LocalName, "")
	if def == nil {
		c.DOMError("NotSupportedError", "attachInternals() requires an autonomous custom element")
	}
	if def.disableInternal {
		c.DOMError("NotSupportedError", "internals are disabled for this custom element")
	}
	d := ceData(n)
	if d.internals != nil {
		c.DOMError("NotSupportedError", "ElementInternals was already attached")
	}
	if st := n.CEState(); st != dom.CEPrecustomized && st != dom.CECustom {
		c.DOMError("NotSupportedError", "attachInternals() can only be called on a custom element")
	}
	d.internals = w.rt.NewHostObject(w.classes["ElementInternals"].JS, &internalsHost{el: n})
	return d.internals.Value()
}

// faceEntries returns the form entries of a form-associated custom element.
func (w *Window) faceEntries(n *dom.Node) []FormEntry {
	d, _ := n.CEExtra().(*ceElemData)
	if d == nil || d.formValue.IsNullish() {
		return nil
	}
	name := n.GetAttr("name")
	if o := d.formValue.Object(); o != nil {
		if fd, ok := o.Host().(interface{ formEntries() []FormEntry }); ok {
			return fd.formEntries()
		}
	}
	if name == "" {
		return nil
	}
	return []FormEntry{{Name: name, Value: w.toStr(d.formValue)}}
}

// faceReset runs formResetCallback for a form-associated custom element.
func (w *Window) faceReset(n *dom.Node) {
	def, _ := n.CEDefinition().(*ceDefinition)
	if def == nil || !def.formAssociated {
		return
	}
	if r := w.ceReg(); r != nil {
		r.enqueueCallback(n, def.fResetCallback)
	}
}
