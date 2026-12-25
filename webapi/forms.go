package webapi

// Form controls and the remaining element-specific APIs. This file holds
// the shared state, the form element, form-associated mixins (form,
// labels, constraint validation), live collections, form submission and
// activation behaviour. forms_input.go implements the individual controls
// (input, textarea, select, option, button, output, ...); forms_media.go
// implements img, script, template, iframe, media, dialog, details and
// hyperlink URL decomposition.

import (
	"fmt"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// formsState holds per-window state of the form bindings.
type formsState struct {
	helpers *js.Object
	// structural cache invalidation (see formsKey)
	structVer uint64
	plans     map[*dom.Node]*formsPlan   // planned navigations by form
	toggles   map[*dom.Node]*formsToggle // pending details toggle tasks
}

// formsPlan is a planned form-submission navigation; a later submission
// of the same form in the same task replaces it.
type formsPlan struct{ run func() }

// UserData keys (all prefixed to avoid collisions with other bindings).
const (
	fkCustom       = "webapi.forms.customValidity"
	fkRaw          = "webapi.forms.raw"
	fkSel          = "webapi.forms.sel"
	fkNames        = "webapi.forms.names"
	fkPast         = "webapi.forms.past"
	fkConstructing = "webapi.forms.constructing"
	fkFiring       = "webapi.forms.firing"
	fkResetting    = "webapi.forms.resetting"
	fkOutputDef    = "webapi.forms.outputDefault"
	fkFiles        = "webapi.forms.files"
	fkValidity     = "webapi.forms.validity"
	fkList         = "webapi.forms.list."
)

const formsHelperSrc = `(function(){
"use strict";
const RE = RegExp, test = RE.prototype.test, apply = Function.prototype.apply;
const D = Date, getTime = D.prototype.getTime, defProp = Object.defineProperty, TE = TypeError;
let vflag = true;
try { new RE("a", "v"); } catch (e) { vflag = false; }
return {
  pattern(p, v) {
    let re;
    try { re = new RE("^(?:" + p + ")$", vflag ? "v" : "u"); } catch (e) { return -1; }
    return apply.call(test, re, [v]) ? 1 : 0;
  },
  dateMs(d) { if (!(d instanceof D)) return null; return apply.call(getTime, d, []); },
  named(name, make, proto) {
    const f = function() {
      if (new.target === undefined) throw new TE("Failed to construct '" + name + "': Please use the 'new' operator, this DOM object constructor cannot be called as a function.");
      return apply.call(make, undefined, arguments);
    };
    defProp(f, "name", {value: name, configurable: true});
    defProp(f, "prototype", {value: proto, writable: false, enumerable: false, configurable: false});
    return f;
  },
  entries(fd) { const out = []; for (const e of fd) out[out.length] = e; return out; },
};
})()`

// installForms defines the form-related and remaining element-specific
// APIs (HTMLFormElement, HTMLInputElement, ..., HTMLImageElement,
// HTMLScriptElement, HTMLTemplateElement, HTMLIFrameElement, media).
func (w *Window) installForms() {
	w.fm = &formsState{
		plans:   map[*dom.Node]*formsPlan{},
		toggles: map[*dom.Node]*formsToggle{},
	}
	if v, err := w.rt.RunScript("webapi:forms", formsHelperSrc); err == nil {
		w.fm.helpers = v.Object()
	}
	w.installFormsCollections()
	w.installFormElement()
	w.installFormsControls()
	w.installFormsMedia()
	w.elementHooks = w.formsElementHooks
	w.formActivation = w.FormActivation
	if w.doc != nil {
		w.doc.AddObserver(func(rec dom.MutationRecord) {
			defer func() {
				if r := recover(); r != nil {
					w.consoleOut("error", fmt.Sprintf("internal error in forms mutation hook: %v", r))
				}
			}()
			if !w.closed {
				w.formsOnMutation(rec)
			}
		})
	}
}

// formsHelper calls one of the forms JS helpers.
func (w *Window) formsHelper(name string, args ...js.Value) (js.Value, error) {
	if w.fm == nil || w.fm.helpers == nil {
		return js.Undefined, TypeErr("forms helpers unavailable")
	}
	fn, err := w.fm.helpers.Get(w.rt, name)
	if err != nil {
		return js.Undefined, err
	}
	return w.rt.Call(fn, js.Undefined, args...)
}

// formsNamedConstructor exposes a legacy factory function (Image, Option,
// Audio) whose prototype is the interface prototype object of cl.
func (w *Window) formsNamedConstructor(name string, cl *Class, length int, make Fn) {
	if cl == nil {
		return
	}
	mk := w.Func(name, length, make)
	v, err := w.formsHelper("named", Str(name), mk.Value(), cl.Proto().Value())
	if err != nil || !v.IsObject() {
		return
	}
	w.global.DefineDataProperty(name, v, true, false, true)
}

// formsOnMutation reacts to DOM mutations of the window's document.
// Records are delivered after the change was applied.
func (w *Window) formsOnMutation(rec dom.MutationRecord) {
	w.formsStructChanged(rec)
	if rec.Type != dom.MutationAttributes || rec.AttributeNamespace != "" {
		return
	}
	el := rec.Target
	if el == nil || !el.IsHTML() {
		return
	}
	switch el.LocalName {
	case "details":
		if rec.AttributeName == "open" {
			w.formsDetailsOpenChanging(el, rec.HasOldValue)
		}
	case "img":
		switch rec.AttributeName {
		case "src", "srcset":
			w.formsImageRequested(el)
		}
	}
}

// ---------------------------------------------------------------------------
// Element classification

// formsIsListed reports whether x is a listed form-associated element.
func formsIsListed(x *dom.Node) bool {
	if x.Type != dom.ElementNode || !x.IsHTML() {
		return false
	}
	switch x.LocalName {
	case "button", "fieldset", "input", "object", "output", "select", "textarea":
		return true
	}
	return false
}

// formsIsSubmittable reports whether x is a submittable element.
func formsIsSubmittable(x *dom.Node) bool {
	if x.Type != dom.ElementNode || !x.IsHTML() {
		return false
	}
	switch x.LocalName {
	case "button", "input", "select", "textarea", "object":
		return true
	}
	return false
}

// formsButtonType returns the state of a button element's type attribute.
func formsButtonType(n *dom.Node) string {
	switch strings.ToLower(n.GetAttr("type")) {
	case "reset":
		return "reset"
	case "button":
		return "button"
	}
	return "submit"
}

// formsIsSubmitButton reports whether n is a submit button.
func formsIsSubmitButton(n *dom.Node) bool {
	if n == nil || !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "input":
		t := n.InputType()
		return t == "submit" || t == "image"
	case "button":
		return formsButtonType(n) == "submit"
	}
	return false
}

func formsIsResetButton(n *dom.Node) bool {
	if n == nil || !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "input":
		return n.InputType() == "reset"
	case "button":
		return formsButtonType(n) == "reset"
	}
	return false
}

// formsIsButton reports whether n is a button (excluded from the entry
// list unless it is the submitter).
func formsIsButton(n *dom.Node) bool {
	if n.IsHTMLElement("button") {
		return true
	}
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "submit", "image", "reset", "button":
			return true
		}
	}
	return false
}

// formsControlOf returns the predicate selecting form.elements.
func formsControlOf(form *dom.Node) func(*dom.Node) bool {
	return func(x *dom.Node) bool {
		return formsIsListed(x) && !(x.LocalName == "input" && x.InputType() == "image") && x.FormOwner() == form
	}
}

// formsAncestorForm returns the nearest form ancestor (img form owner).
func formsAncestorForm(n *dom.Node) *dom.Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("form") {
			return p
		}
	}
	return nil
}

func formsHasDatalistAncestor(n *dom.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("datalist") {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Live collections

// formsListEntry caches a live list object on its owner node.
type formsListEntry struct {
	w      *Window
	obj    *js.Object
	l      *nodeList
	filter func(*dom.Node) bool
	root   func() *dom.Node
}

// formsLive returns a per-owner cached live list of class className over
// the descendants of root() selected by filter. The root is re-evaluated
// on every call (a disconnected form may be inserted later). custom may
// adjust the hooks (named properties).
func (w *Window) formsLive(owner *dom.Node, key, className string, root func() *dom.Node,
	filter func(*dom.Node) bool, custom func(l *nodeList, h *ListHooks)) js.Value {
	k := fkList + key
	if e, ok := owner.UserData(k).(*formsListEntry); ok && e.w == w {
		if r := root(); r != e.l.live.Root {
			e.l.live = &dom.Collection{Root: r, Filter: filter}
		}
		return e.obj.Value()
	}
	l := &nodeList{live: &dom.Collection{Root: root(), Filter: filter}}
	h := &ListHooks{
		Length: l.len,
		Item:   func(i int) js.Value { return w.Wrap(l.item(i)) },
	}
	if custom != nil {
		custom(l, h)
	} else if className != "NodeList" && className != "RadioNodeList" {
		h.Named = func(name string) (js.Value, bool) {
			n := l.live.NamedItem(name)
			if n == nil {
				return js.Undefined, false
			}
			return w.Wrap(n), true
		}
		h.Names = func() []string { return l.live.SupportedNames() }
	}
	cl := w.classes[className]
	if cl == nil {
		cl = w.classes["HTMLCollection"]
	}
	obj := w.NewList(cl, l, h)
	owner.SetUserData(k, &formsListEntry{w: w, obj: obj, l: l, filter: filter, root: root})
	return obj.Value()
}

// formsCtlList is the host of HTMLFormControlsCollection objects.
type formsCtlList struct {
	w    *Window
	form *dom.Node
}

func (l *formsCtlList) items() []*dom.Node { return l.w.formsCache(l.form).controls }

// formsElements returns form.elements (HTMLFormControlsCollection).
func (w *Window) formsElements(form *dom.Node) js.Value {
	return w.cachedObject(form, fkList+"elements", func() js.Value {
		l := &formsCtlList{w: w, form: form}
		h := &ListHooks{
			Length: func() int { return len(l.items()) },
			Item: func(i int) js.Value {
				it := l.items()
				if i < 0 || i >= len(it) {
					return js.Undefined
				}
				return w.Wrap(it[i])
			},
			Named: func(name string) (js.Value, bool) {
				v := w.formsControlsNamed(form, name)
				return v, !v.IsNull()
			},
			Names: func() []string { return w.formsCache(form).listedOrder },
		}
		return w.NewList(w.classes["HTMLFormControlsCollection"], l, h).Value()
	})
}

// formsControlsNamed implements HTMLFormControlsCollection.namedItem.
func (w *Window) formsControlsNamed(form *dom.Node, name string) js.Value {
	if name == "" {
		return js.Null
	}
	c := w.formsCache(form).listed[name]
	switch len(c) {
	case 0:
		return js.Null
	case 1:
		return w.Wrap(c[0])
	}
	return w.formsRadioNodeList(form, name, false)
}

// formsRadioNodeList returns the live RadioNodeList of form controls (or
// img elements, imgs=true) named name.
func (w *Window) formsRadioNodeList(form *dom.Node, name string, imgs bool) js.Value {
	key := "rnl:" + name
	ctl := formsControlOf(form)
	filter := func(x *dom.Node) bool {
		return ctl(x) && (x.ID() == name || x.GetAttr("name") == name)
	}
	if imgs {
		key = "rnlimg:" + name
		filter = func(x *dom.Node) bool {
			return x.IsHTMLElement("img") && formsAncestorForm(x) == form && (x.ID() == name || x.GetAttr("name") == name)
		}
	}
	return w.formsLive(form, key, "RadioNodeList", form.Root, filter, nil)
}

// formsFormCache holds a form's controls (form.elements order) and maps
// names to them (and to img elements).
type formsFormCache struct {
	key         uint64
	root        *dom.Node
	controls    []*dom.Node
	listed      map[string][]*dom.Node
	imgs        map[string][]*dom.Node
	listedOrder []string
	order       []string
}

// formsKey returns the structural cache key for caches of n's tree. For
// the window's document it is a counter bumped by the forms mutation
// observer on tree mutations and on id/name/form/type/for attribute
// changes (value and checkedness changes do not invalidate); other
// documents use their Version.
func (w *Window) formsKey(n *dom.Node) (uint64, bool) {
	d := n.OwnerDocument
	if d == nil {
		return 0, false
	}
	if d != w.doc {
		return d.Version | 1<<63, true
	}
	return w.fm.structVer, true
}

// formsStructChanged is called by the mutation observer.
func (w *Window) formsStructChanged(rec dom.MutationRecord) {
	switch rec.Type {
	case dom.MutationChildList:
		w.fm.structVer++
	case dom.MutationAttributes:
		switch rec.AttributeName {
		case "id", "name", "form", "type", "for", "list":
			w.fm.structVer++
		}
	}
}

func (w *Window) formsCache(form *dom.Node) *formsFormCache {
	key, ok := w.formsKey(form)
	root := form.Root()
	if c, cok := form.UserData(fkNames).(*formsFormCache); ok && cok && c.key == key && c.root == root {
		return c
	}
	c := &formsFormCache{key: key, root: root, listed: map[string][]*dom.Node{}, imgs: map[string][]*dom.Node{}}
	seen := map[string]bool{}
	var imgOrder []string
	add := func(m map[string][]*dom.Node, x *dom.Node, order *[]string) {
		for _, k := range []string{x.ID(), x.GetAttr("name")} {
			if k == "" {
				continue
			}
			if l := m[k]; len(l) == 0 || l[len(l)-1] != x {
				m[k] = append(m[k], x)
			}
			if !seen[k] {
				seen[k] = true
				*order = append(*order, k)
			}
		}
	}
	ctl := formsControlOf(form)
	root.Walk(func(x *dom.Node) bool {
		if x.Type != dom.ElementNode || !x.IsHTML() {
			return x.FirstChild != nil
		}
		if ctl(x) {
			c.controls = append(c.controls, x)
			add(c.listed, x, &c.listedOrder)
		} else if x.LocalName == "img" && formsAncestorForm(x) == form {
			add(c.imgs, x, &imgOrder)
		}
		return true
	})
	c.order = append(append([]string{}, c.listedOrder...), imgOrder...)
	if ok {
		form.SetUserData(fkNames, c)
	}
	return c
}

// formsFormNamed implements the named property getter of a form.
func (w *Window) formsFormNamed(form *dom.Node, name string) (js.Value, bool) {
	if name == "" {
		return js.Undefined, false
	}
	nc := w.formsCache(form)
	past, _ := form.UserData(fkPast).(map[string]*dom.Node)
	cands := nc.listed[name]
	imgs := false
	if len(cands) == 0 {
		cands = nc.imgs[name]
		imgs = true
	}
	switch len(cands) {
	case 0:
		if x := past[name]; x != nil {
			if (x.IsHTMLElement("img") && formsAncestorForm(x) == form) || (!x.IsHTMLElement("img") && x.FormOwner() == form) {
				return w.Wrap(x), true
			}
			delete(past, name)
		}
		return js.Undefined, false
	case 1:
		if past == nil {
			past = map[string]*dom.Node{}
			form.SetUserData(fkPast, past)
		}
		if len(past) < 10000 {
			past[name] = cands[0]
		}
		return w.Wrap(cands[0]), true
	}
	return w.formsRadioNodeList(form, name, imgs), true
}

func (w *Window) formsFormNames(form *dom.Node) []string {
	nc := w.formsCache(form)
	out := append([]string{}, nc.order...)
	if past, ok := form.UserData(fkPast).(map[string]*dom.Node); ok {
		for k := range past {
			if len(nc.listed[k]) == 0 && len(nc.imgs[k]) == 0 {
				out = append(out, k)
			}
		}
	}
	return out
}

// formsElementHooks gives form and select wrappers their indexed/named
// properties.
func (w *Window) formsElementHooks(n *dom.Node) js.HostHooks {
	if !n.IsHTML() {
		return nil
	}
	switch n.LocalName {
	case "form":
		cl := w.classes["HTMLFormElement"]
		if cl == nil {
			return nil
		}
		return &ListHooks{
			W:                w,
			proto:            cl.Proto(),
			OverrideBuiltins: true,
			Length:           func() int { return len(w.formsCache(n).controls) },
			Item: func(i int) js.Value {
				l := w.formsCache(n).controls
				if i < 0 || i >= len(l) {
					return js.Undefined
				}
				return w.Wrap(l[i])
			},
			Named: func(name string) (js.Value, bool) { return w.formsFormNamed(n, name) },
			Names: func() []string { return w.formsFormNames(n) },
		}
	case "select":
		cl := w.classes["HTMLSelectElement"]
		if cl == nil {
			return nil
		}
		return &ListHooks{
			W:      w,
			proto:  cl.Proto(),
			Length: func() int { return len(formsOptions(n)) },
			Item: func(i int) js.Value {
				o := formsOptions(n)
				if i < 0 || i >= len(o) {
					return js.Undefined
				}
				return w.Wrap(o[i])
			},
			SetIndex: func(i int, v js.Value) error { return w.formsOptionsSetIndex(n, i, v) },
		}
	}
	return nil
}

func (w *Window) installFormsCollections() {
	hc := w.classes["HTMLCollection"]
	nl := w.classes["NodeList"]
	if hc == nil || nl == nil {
		return
	}
	fcc := w.DefineClass("HTMLFormControlsCollection", "HTMLCollection", nil, 0)
	fcl := func(c *Call) *formsCtlList { return HostAs[*formsCtlList](c) }
	fcc.Getter("length", func(c *Call) js.Value { return Int(len(fcl(c).items())) })
	fcc.Method("item", 1, func(c *Call) js.Value {
		it := fcl(c).items()
		i := int(c.ULong(0))
		if i < len(it) {
			return w.Wrap(it[i])
		}
		return js.Null
	})
	fcc.Method("namedItem", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.formsControlsNamed(fcl(c).form, c.Str(0))
	})
	rnl := w.DefineClass("RadioNodeList", "NodeList", nil, 0)
	rnl.Prop("value", func(c *Call) js.Value {
		l := HostAs[*nodeList](c)
		for i := 0; i < l.len(); i++ {
			x := l.item(i)
			if x.IsHTMLElement("input") && x.InputType() == "radio" && x.Checked() {
				return Str(x.Value())
			}
		}
		return Str("")
	}, func(c *Call, v js.Value) {
		l := HostAs[*nodeList](c)
		s := w.toStr(v)
		for i := 0; i < l.len(); i++ {
			x := l.item(i)
			if x.IsHTMLElement("input") && x.InputType() == "radio" && x.Value() == s {
				x.SetChecked(true)
				return
			}
		}
	})

	vs := w.DefineClass("ValidityState", "", nil, 0)
	vh := func(c *Call) formsValidity { return w.formsValidityOf(HostAs[*formsValidityHost](c).n) }
	for _, m := range []struct {
		name string
		get  func(v formsValidity) bool
	}{
		{"valueMissing", func(v formsValidity) bool { return v.valueMissing }},
		{"typeMismatch", func(v formsValidity) bool { return v.typeMismatch }},
		{"patternMismatch", func(v formsValidity) bool { return v.patternMismatch }},
		{"tooLong", func(v formsValidity) bool { return v.tooLong }},
		{"tooShort", func(v formsValidity) bool { return v.tooShort }},
		{"rangeUnderflow", func(v formsValidity) bool { return v.rangeUnderflow }},
		{"rangeOverflow", func(v formsValidity) bool { return v.rangeOverflow }},
		{"stepMismatch", func(v formsValidity) bool { return v.stepMismatch }},
		{"badInput", func(v formsValidity) bool { return v.badInput }},
		{"customError", func(v formsValidity) bool { return v.customError }},
		{"valid", func(v formsValidity) bool { return v.valid() }},
	} {
		get := m.get
		vs.Getter(m.name, func(c *Call) js.Value { return Bool(get(vh(c))) })
	}

	fl := w.DefineClass("FileList", "", nil, 0)
	fl.Getter("length", func(c *Call) js.Value { return Int(len(HostAs[*formsFileList](c).files)) })
	fl.Method("item", 1, func(c *Call) js.Value {
		f := HostAs[*formsFileList](c)
		i := int(c.ULong(0))
		if i < len(f.files) {
			return f.files[i]
		}
		return js.Null
	})
	w.copyArrayMethods(fl)
}

// formsFileList is the host of FileList objects (files selected by the
// user, forms_files.go).
type formsFileList struct{ files []js.Value }

func (w *Window) formsNewFileList(files []js.Value) js.Value {
	f := &formsFileList{files: files}
	h := &ListHooks{
		Length: func() int { return len(f.files) },
		Item:   func(i int) js.Value { return f.files[i] },
	}
	return w.NewList(w.classes["FileList"], f, h).Value()
}

// ---------------------------------------------------------------------------
// Mixins: form owner, labels, constraint validation

func (w *Window) formsFormMixin(cl *Class) {
	cl.Getter("form", func(c *Call) js.Value { return w.Wrap(c.Node().FormOwner()) })
}

// formsLabels returns the element's labels NodeList.
func (w *Window) formsLabels(n *dom.Node) js.Value {
	return w.formsLive(n, "labels", "NodeList", n.Root, func(x *dom.Node) bool {
		return x.IsHTMLElement("label") && labeledControl(x) == n
	}, nil)
}

func (w *Window) formsLabelsMixin(cl *Class) {
	cl.Getter("labels", func(c *Call) js.Value {
		n := c.Node()
		if n.IsHTMLElement("input") && n.InputType() == "hidden" {
			return js.Null
		}
		return w.formsLabels(n)
	})
}

type formsValidityHost struct{ n *dom.Node }

func (w *Window) formsValidationMixin(cl *Class) {
	cl.Getter("willValidate", func(c *Call) js.Value { return Bool(!formsBarred(c.Node())) })
	cl.Getter("validity", func(c *Call) js.Value {
		n := c.Node()
		return w.cachedObject(n, fkValidity, func() js.Value {
			return w.rt.NewHostObject(w.classes["ValidityState"].JS, &formsValidityHost{n}).Value()
		})
	})
	cl.Getter("validationMessage", func(c *Call) js.Value { return Str(w.formsValidationMessage(c.Node())) })
	cl.Method("checkValidity", 0, func(c *Call) js.Value { return Bool(w.formsCheckValidity(c.Node(), false)) })
	cl.Method("reportValidity", 0, func(c *Call) js.Value { return Bool(w.formsCheckValidity(c.Node(), true)) })
	cl.Method("setCustomValidity", 1, func(c *Call) js.Value {
		c.Need(1)
		s := c.Str(0)
		if s == "" {
			c.Node().SetUserData(fkCustom, nil)
		} else {
			c.Node().SetUserData(fkCustom, s)
		}
		return js.Undefined
	})
}

// formsBarred reports whether n is barred from constraint validation (the
// inverse of willValidate).
func formsBarred(n *dom.Node) bool {
	if !n.IsHTML() {
		return true
	}
	switch n.LocalName {
	case "input":
		switch n.InputType() {
		case "hidden", "reset", "button":
			return true
		}
		if n.HasAttribute("readonly") && formsReadonlyApplies(n.InputType()) {
			return true
		}
	case "button":
		if formsButtonType(n) != "submit" {
			return true
		}
	case "textarea":
		if n.HasAttribute("readonly") {
			return true
		}
	case "select":
	default:
		return true
	}
	if n.IsDisabled() {
		return true
	}
	return formsHasDatalistAncestor(n)
}

func formsReadonlyApplies(t string) bool {
	switch t {
	case "text", "search", "url", "tel", "email", "password", "date", "month", "week", "time", "datetime-local", "number":
		return true
	}
	return false
}

// formsCheckValidity implements checkValidity()/reportValidity().
func (w *Window) formsCheckValidity(n *dom.Node, report bool) bool {
	if formsBarred(n) || w.formsValidityOf(n).valid() {
		return true
	}
	notCanceled := w.FireEvent(n, "invalid", false, true)
	if report && notCanceled && n.IsConnected() {
		w.Focus(n)
	}
	return false
}

// formsValidate statically validates the form's controls (firing invalid
// events); it returns the unhandled invalid controls and whether all
// controls are valid.
func (w *Window) formsValidate(form *dom.Node) ([]*dom.Node, bool) {
	var invalid []*dom.Node
	for _, x := range form.FormElements() {
		if formsIsSubmittable(x) && !formsBarred(x) && !w.formsValidityOf(x).valid() {
			invalid = append(invalid, x)
		}
	}
	var unhandled []*dom.Node
	for _, x := range invalid {
		if w.FireEvent(x, "invalid", false, true) {
			unhandled = append(unhandled, x)
		}
	}
	return unhandled, len(invalid) == 0
}

// ---------------------------------------------------------------------------
// HTMLFormElement

func (w *Window) installFormElement() {
	f := w.classes["HTMLFormElement"]
	if f == nil {
		return
	}
	f.Getter("elements", func(c *Call) js.Value { return w.formsElements(c.Node()) })
	f.Getter("length", func(c *Call) js.Value { return Int(len(w.formsCache(c.Node()).controls)) })
	f.Prop("action", func(c *Call) js.Value {
		n := c.Node()
		v, ok := n.GetAttribute("action")
		if !ok || v == "" {
			return Str(n.OwnerDocument.URL)
		}
		return Str(w.reflectURL(n, "action"))
	}, func(c *Call, v js.Value) { c.Node().SetAttribute("action", w.toStr(v)) })
	f.Method("submit", 0, func(c *Call) js.Value {
		n := c.Node()
		w.formsSubmit(n, n, true)
		return js.Undefined
	})
	f.Method("requestSubmit", 0, func(c *Call) js.Value {
		n := c.Node()
		sub := n
		if !c.Arg(0).IsNullish() {
			s := w.nodeOf(c.Arg(0))
			if s == nil || !formsIsSubmitButton(s) {
				c.TypeError("The specified element is not a submit button.")
			}
			if s.FormOwner() != n {
				c.DOMError("NotFoundError", "The specified element is not owned by this form element.")
			}
			sub = s
		}
		w.formsSubmit(n, sub, false)
		return js.Undefined
	})
	f.Method("reset", 0, func(c *Call) js.Value { w.formsReset(c.Node()); return js.Undefined })
	f.Method("checkValidity", 0, func(c *Call) js.Value {
		_, ok := w.formsValidate(c.Node())
		return Bool(ok)
	})
	f.Method("reportValidity", 0, func(c *Call) js.Value {
		unhandled, ok := w.formsValidate(c.Node())
		if !ok && len(unhandled) > 0 && unhandled[0].IsConnected() {
			w.Focus(unhandled[0])
		}
		return Bool(ok)
	})
}

// formsReset implements the form reset algorithm.
func (w *Window) formsReset(form *dom.Node) {
	if form.UserData(fkResetting) != nil {
		return
	}
	form.SetUserData(fkResetting, true)
	ok := w.FireEvent(form, "reset", true, true)
	form.SetUserData(fkResetting, nil)
	if !ok {
		return
	}
	for _, x := range form.FormElements() {
		w.formsResetControl(x)
	}
}

// formsResetControl runs the reset algorithm of one control.
func (w *Window) formsResetControl(x *dom.Node) {
	switch x.LocalName {
	case "input", "textarea", "select":
		x.ResetFormControl()
		x.SetUserData(fkRaw, nil)
		x.SetUserData(fkSel, nil)
		if x.LocalName == "input" {
			clearInputFiles(x)
		}
	case "output":
		d := formsOutputDefault(x)
		x.SetTextContent(d)
		x.SetUserData(fkOutputDef, nil)
	default:
		w.faceReset(x)
	}
}

// ---------------------------------------------------------------------------
// Form submission

// formsEntryList constructs the entry list of form and fires the
// formdata event (nil, false when the form is already constructing its
// entry list). Control values come from the forms bindings (sanitized
// per type). charset is the submission's encoding name (the value of a
// hidden "_charset_" control).
func (w *Window) formsEntryList(form, submitter *dom.Node, charset string) ([]FormEntry, bool) {
	if form.UserData(fkConstructing) != nil {
		return nil, false
	}
	form.SetUserData(fkConstructing, true)
	defer form.SetUserData(fkConstructing, nil)
	var out []FormEntry
	for _, x := range form.FormElements() {
		if x.IsFormAssociatedCustom() {
			if !formsHasDatalistAncestor(x) && !x.IsDisabled() {
				out = append(out, w.faceEntries(x)...)
			}
			continue
		}
		if !formsIsSubmittable(x) || formsHasDatalistAncestor(x) || x.IsDisabled() {
			continue
		}
		if formsIsButton(x) && x != submitter {
			continue
		}
		if x.LocalName == "object" {
			continue
		}
		if x.LocalName == "input" {
			t := x.InputType()
			if (t == "checkbox" || t == "radio") && !x.Checked() {
				continue
			}
			if t == "image" {
				name := x.GetAttr("name")
				px, py := "x", "y"
				if name != "" {
					px, py = name+".x", name+".y"
				}
				out = append(out, FormEntry{Name: px, Value: "0"}, FormEntry{Name: py, Value: "0"})
				continue
			}
		}
		name, ok := x.GetAttribute("name")
		if !ok || name == "" {
			continue
		}
		switch x.LocalName {
		case "select":
			for _, o := range x.SelectedOptions() {
				if !o.IsDisabled() {
					out = append(out, FormEntry{Name: name, Value: o.Value()})
				}
			}
			continue
		case "input":
			t := x.InputType()
			switch {
			case t == "checkbox" || t == "radio":
				out = append(out, FormEntry{Name: name, Value: x.Value()})
			case t == "file":
				out = appendFileEntries(out, name, x)
			case t == "hidden" && strings.EqualFold(name, "_charset_"):
				out = append(out, FormEntry{Name: name, Value: charset})
			default:
				out = append(out, FormEntry{Name: name, Value: w.formsInputValue(x)})
			}
		default:
			out = append(out, FormEntry{Name: name, Value: x.Value()})
		}
		if dn := x.GetAttr("dirname"); dn != "" && (x.LocalName == "textarea" || x.LocalName == "input") {
			dir := "ltr"
			if strings.EqualFold(x.GetAttr("dir"), "rtl") {
				dir = "rtl"
			}
			out = append(out, FormEntry{Name: dn, Value: dir})
		}
	}
	return w.formsFireFormData(form, out), true
}

// formsFireFormData fires the formdata event with a FormData object
// holding entries and returns the (possibly script-modified) entries.
func (w *Window) formsFireFormData(form *dom.Node, entries []FormEntry) []FormEntry {
	if w.classes["FormData"] == nil {
		w.FireEventData(form, "formdata", "FormDataEvent", true, false, &EventData{})
		return entries
	}
	fd := w.newFormDataFrom(entries)
	w.FireEventData(form, "formdata", "FormDataEvent", true, false, &EventData{Values: map[string]js.Value{"formData": fd}})
	if o := fd.Object(); o != nil {
		if h, ok := o.Host().(*formData); ok {
			return h.entries()
		}
	}
	return entries
}

// formsSubmit implements the form submission algorithm. submitter is the
// form itself when there is no submit button.
func (w *Window) formsSubmit(form, submitter *dom.Node, fromMethod bool) {
	if form == nil || w.closed || !form.IsConnected() {
		return
	}
	if o := w.docWindow(form); o != nil {
		// a same-origin frame's form reached through contentDocument:
		// submitted by its own window (base URL, encoding, navigable)
		o.formsSubmit(form, submitter, fromMethod)
		return
	}
	if form.UserData(fkConstructing) != nil {
		return
	}
	if w.formsBlockedBySandbox(form, fromMethod) { // no allow-forms (forms_sandbox.go)
		return
	}
	if submitter == nil {
		submitter = form
	}
	if !fromMethod {
		if form.UserData(fkFiring) != nil {
			return
		}
		form.SetUserData(fkFiring, true)
		novalidate := form.HasAttribute("novalidate") || (submitter != form && submitter.HasAttribute("formnovalidate"))
		if !novalidate {
			unhandled, ok := w.formsValidate(form)
			if !ok {
				if len(unhandled) > 0 && unhandled[0].IsConnected() {
					w.Focus(unhandled[0])
				}
				form.SetUserData(fkFiring, nil)
				return
			}
		}
		var sub *dom.Node
		if submitter != form {
			sub = submitter
		}
		ok := w.FireEventData(form, "submit", "SubmitEvent", true, true, &EventData{Submitter: sub})
		form.SetUserData(fkFiring, nil)
		if !ok || !form.IsConnected() {
			return
		}
	}
	charset := formsPickEncoding(form)
	entries, ok := w.formsEntryList(form, submitter, charset)
	if !ok || !form.IsConnected() {
		return
	}
	override := func(formAttr, subAttr string) (string, bool) {
		if submitter != form {
			if v, ok := submitter.GetAttribute(subAttr); ok {
				return v, true
			}
		}
		return form.GetAttribute(formAttr)
	}
	action, _ := override("action", "formaction")
	if strings.TrimSpace(action) == "" {
		action = form.OwnerDocument.URL
	}
	u, err := netload.ResolveEncoding(w.baseURL(), action, nodeDocEncoding(form))
	if err != nil {
		return
	}
	mv, _ := override("method", "formmethod")
	method := "get"
	switch strings.ToLower(mv) {
	case "post":
		method = "post"
	case "dialog":
		method = "dialog"
	}
	ev, _ := override("enctype", "formenctype")
	enctype := "application/x-www-form-urlencoded"
	switch strings.ToLower(ev) {
	case "multipart/form-data":
		enctype = "multipart/form-data"
	case "text/plain":
		enctype = "text/plain"
	}
	target, _ := override("target", "formtarget")
	if method == "dialog" {
		var dlg *dom.Node
		for p := form.Parent; p != nil; p = p.Parent {
			if p.IsHTMLElement("dialog") {
				dlg = p
				break
			}
		}
		if dlg == nil {
			return
		}
		var result *string
		if submitter != form && formsIsButton(submitter) {
			if v, ok := submitter.GetAttribute("value"); ok {
				result = &v
			}
		}
		w.formsDialogClose(dlg, result)
		return
	}
	switch strings.ToLower(u.Scheme) {
	case "javascript":
		if !w.formsActionAllowed(u) { // CSP form-action
			return
		}
		w.formsPlan(form, func() { w.navigate(u, false) })
		return
	case "mailto":
		w.consoleOut("info", "mailto: form submission is not supported")
		return
	}
	if method == "get" {
		q := EncodeFormURLEncodedWith(entries, charset)
		nu := *u
		nu.RawQuery = q
		nu.ForceQuery = q == ""
		if !w.formsActionAllowed(&nu) { // CSP form-action
			return
		}
		w.formsPlan(form, func() {
			if fs, ok := w.host.(FormGetSubmitter); ok {
				fs.SubmitFormGet(nu.String(), target)
				return
			}
			w.navigateTarget(&nu, target)
		})
		return
	}
	var body []byte
	ctype := enctype
	switch enctype {
	case "multipart/form-data":
		var merr error
		body, ctype, merr = encodeMultipartChecked(entries, charset)
		if merr != nil {
			w.consoleOut("error", "Form submission aborted: "+merr.Error())
			return
		}
	case "text/plain":
		body = EncodeTextPlainWith(entries, charset)
		ctype = "text/plain;charset=" + charset
	default:
		body = []byte(EncodeFormURLEncodedWith(entries, charset))
	}
	if !w.formsActionAllowed(u) { // CSP form-action
		return
	}
	sub := FormSubmission{Method: "post", Action: u.String(), Enctype: enctype, Body: body, ContentType: ctype, Target: target}
	w.formsPlan(form, func() {
		if fs, ok := w.host.(FormSubmitter); ok {
			fs.SubmitForm(sub)
			return
		}
		w.consoleOut("warn", "Form POST submission to "+sub.Action+" is not supported by this browser host")
	})
}

// formsPickEncoding implements "pick an encoding for the form": the first
// valid label in accept-charset, else the document's encoding, then "get an
// output encoding" (UTF-16 and replacement become UTF-8).
func formsPickEncoding(form *dom.Node) string {
	enc := ""
	if v, ok := form.GetAttribute("accept-charset"); ok {
		for _, label := range strings.FieldsFunc(v, isASCIIWhitespaceRune) {
			if n, ok := netload.EncodingForLabel(label); ok {
				enc = n
				break
			}
		}
	}
	if enc == "" && form.OwnerDocument != nil {
		enc = form.OwnerDocument.CharacterSet
	}
	return netload.OutputEncoding(enc)
}

func isASCIIWhitespaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
}

// formsPlan queues a planned navigation for form; a later plan for the
// same form replaces a pending one.
func (w *Window) formsPlan(form *dom.Node, run func()) {
	p := &formsPlan{run: run}
	w.fm.plans[form] = p
	w.Post("form-submission", func() {
		if w.fm.plans[form] != p {
			return
		}
		delete(w.fm.plans, form)
		p.run()
	})
}

// ---------------------------------------------------------------------------
// Activation behaviour

// FormActivation runs the activation behaviour of submit and reset
// buttons (the default Document.ActivationHook calls it; engines that
// install their own hook may delegate to it).
func (w *Window) FormActivation(target *dom.Node, ev *dom.Event) {
	if target == nil || w.closed || !target.IsHTML() {
		return
	}
	switch {
	case formsIsSubmitButton(target):
		if target.IsDisabled() {
			return
		}
		if form := target.FormOwner(); form != nil {
			w.formsSubmit(form, target, false)
		}
	case formsIsResetButton(target):
		if target.IsDisabled() {
			return
		}
		if form := target.FormOwner(); form != nil {
			w.formsReset(form)
		}
	}
}

// ImplicitSubmission implements implicit submission for a field (the
// user pressed Enter in a text field): the form's default button is
// clicked, or the form is submitted directly when it has no submit
// button and at most one field blocking implicit submission.
func (w *Window) ImplicitSubmission(field *dom.Node) {
	if field == nil || w.closed {
		return
	}
	form := field.FormOwner()
	if form == nil {
		return
	}
	var blocking int
	for _, x := range form.FormElements() {
		if formsIsSubmitButton(x) {
			if !x.IsDisabled() {
				w.Click(x, true)
			}
			return
		}
		if x.IsHTMLElement("input") {
			switch x.InputType() {
			case "text", "search", "url", "tel", "email", "password", "date", "month", "week", "time", "datetime-local", "number":
				blocking++
			}
		}
	}
	if blocking <= 1 {
		w.formsSubmit(form, form, false)
	}
}
