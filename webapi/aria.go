package webapi

// ARIA reflection (ARIAMixin) on Element and ElementInternals: role and
// the aria* nullable DOMString attributes, the reflected element
// references (ariaActiveDescendantElement, ariaControlsElements, ...),
// and ariaNotify (a no-op: no accessibility tree is exposed).

import (
	"strings"

	"browser/dom"
	"browser/js"
)

// ariaStringProps are the nullable DOMString ARIAMixin attributes (the
// content attribute is aria-<lowercase name>, or role).
var ariaStringProps = []string{"role", "ariaAtomic", "ariaAutoComplete", "ariaBrailleLabel",
	"ariaBrailleRoleDescription", "ariaBusy", "ariaChecked", "ariaColCount", "ariaColIndex", "ariaColIndexText",
	"ariaColSpan", "ariaCurrent", "ariaDescription", "ariaDisabled", "ariaExpanded", "ariaHasPopup", "ariaHidden",
	"ariaInvalid", "ariaKeyShortcuts", "ariaLabel", "ariaLevel", "ariaLive", "ariaModal", "ariaMultiLine",
	"ariaMultiSelectable", "ariaOrientation", "ariaPlaceholder", "ariaPosInSet", "ariaPressed", "ariaReadOnly",
	"ariaRelevant", "ariaRequired", "ariaRoleDescription", "ariaRowCount", "ariaRowIndex", "ariaRowIndexText",
	"ariaRowSpan", "ariaSelected", "ariaSetSize", "ariaSort", "ariaValueMax", "ariaValueMin", "ariaValueNow",
	"ariaValueText"}

// ariaElementProps are the reflected element references: single
// (Element?) or list (FrozenArray<Element>?).
var ariaElementProps = []struct {
	name string
	list bool
}{
	{"ariaActiveDescendantElement", false},
	{"ariaActionsElements", true},
	{"ariaControlsElements", true},
	{"ariaDescribedByElements", true},
	{"ariaDetailsElements", true},
	{"ariaErrorMessageElements", true},
	{"ariaFlowToElements", true},
	{"ariaLabelledByElements", true},
	// no ariaOwnsElements: Chromium does not expose it
}

const maxARIARefs = 10000 // elements per reference list

// ariaAttrName maps an IDL name to its content attribute.
func ariaAttrName(idl string) string {
	if idl == "role" {
		return "role"
	}
	n := strings.TrimPrefix(idl, "aria")
	n = strings.TrimSuffix(strings.TrimSuffix(n, "Elements"), "Element")
	return "aria-" + strings.ToLower(n)
}

// ariaRefs stores an element's explicitly set attr-elements (per content
// attribute) and the cached frozen arrays of the list getters.
type ariaRefs struct {
	single  map[string]*dom.Node
	lists   map[string][]*dom.Node
	cached  map[string]*js.Object
	cachedE map[string][]*dom.Node
	setting bool // inside a setter: our own attribute change
}

func (r *ariaRefs) init() {
	if r.single == nil {
		r.single = map[string]*dom.Node{}
		r.lists = map[string][]*dom.Node{}
		r.cached = map[string]*js.Object{}
		r.cachedE = map[string][]*dom.Node{}
	}
}

const (
	ariaRefsKey          = "webapi.ariaRefs"
	ariaInternalsRefsKey = "webapi.ariaInternalsRefs"
	ariaObserverKey      = "webapi.ariaObserver"
)

func refsOf(n *dom.Node, key string, create bool) *ariaRefs {
	r, _ := n.UserData(key).(*ariaRefs)
	if r == nil && create {
		r = &ariaRefs{}
		n.SetUserData(key, r)
	}
	if r != nil {
		r.init()
	}
	return r
}

// watchARIA makes sure attribute changes on elements of n's document
// clear explicitly set attr-elements ("attribute change steps").
func (w *Window) watchARIA(n *dom.Node) {
	d := n.OwnerDocument
	if d == nil {
		return
	}
	if ow, _ := d.Node.UserData(ariaObserverKey).(*Window); ow == w {
		return
	}
	d.Node.SetUserData(ariaObserverKey, w)
	d.AddObserver(func(rec dom.MutationRecord) {
		if rec.Type != dom.MutationAttributes || rec.AttributeNamespace != "" || rec.Target == nil {
			return
		}
		r := refsOf(rec.Target, ariaRefsKey, false)
		if r == nil || r.setting {
			return
		}
		delete(r.single, rec.AttributeName)
		delete(r.lists, rec.AttributeName)
	})
}

// ariaValid reports whether target is a descendant of one of el's
// shadow-including ancestors (explicitly set attr-elements are only
// exposed then).
func ariaValid(el, target *dom.Node) bool {
	if target == nil {
		return false
	}
	tr := target.Root()
	if tr == target {
		return false
	}
	n := el
	for i := 0; i < 256 && n != nil; i++ {
		r := n.Root()
		if r != n && r == tr {
			return true
		}
		n = r.ShadowHost()
	}
	return false
}

// ariaByID returns the first element with the given ID in el's tree.
func ariaByID(el *dom.Node, id string) *dom.Node {
	if id == "" {
		return nil
	}
	root := el.Root()
	if root.Type == dom.ElementNode && root.ID() == id {
		return root
	}
	return root.GetElementByID(id)
}

// ariaElementsEqual compares element lists.
func ariaElementsEqual(a, b []*dom.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (w *Window) installARIA() {
	if w.wk != nil {
		return
	}
	el := w.classes["Element"]
	if el == nil {
		return
	}
	elem := func(c *Call) *dom.Node {
		n := c.Node()
		if n.Type != dom.ElementNode {
			c.TypeError("Illegal invocation")
		}
		return n
	}
	for _, p := range ariaStringProps {
		attr := ariaAttrName(p)
		el.Prop(p, func(c *Call) js.Value {
			v, ok := elem(c).GetAttribute(attr)
			return StrOrNull(v, ok)
		}, func(c *Call, v js.Value) {
			n := elem(c)
			if v.IsNullish() {
				n.RemoveAttribute(attr)
				return
			}
			c.Check(n.SetAttributeChecked(attr, w.toStr(v)))
		})
	}
	for _, p := range ariaElementProps {
		p := p
		attr := ariaAttrName(p.name)
		if p.list {
			el.Prop(p.name, func(c *Call) js.Value {
				return w.ariaListGet(elem(c), attr, ariaRefsKey, true)
			}, func(c *Call, v js.Value) {
				w.ariaListSet(c, elem(c), attr, ariaRefsKey, true, v)
			})
		} else {
			el.Prop(p.name, func(c *Call) js.Value {
				return w.ariaSingleGet(elem(c), attr, ariaRefsKey, true)
			}, func(c *Call, v js.Value) {
				w.ariaSingleSet(c, elem(c), attr, ariaRefsKey, true, v)
			})
		}
	}
	notify := func(c *Call) js.Value { c.Need(1); c.Str(0); return js.Undefined }
	el.Method("ariaNotify", 1, notify)
	if d := w.classes["Document"]; d != nil {
		d.Method("ariaNotify", 1, notify)
	}

	// ElementInternals: values are stored on the internals, not in
	// attributes (customelements.go defines some of them already)
	ei := w.classes["ElementInternals"]
	if ei == nil {
		return
	}
	has := func(name string) bool {
		ok, err := ei.Proto().Has(w.rt, name)
		return err == nil && ok
	}
	ih := func(c *Call) *internalsHost { return HostAs[*internalsHost](c) }
	for _, p := range ariaStringProps {
		key := p
		if has(key) {
			continue
		}
		ei.Prop(key, func(c *Call) js.Value {
			h := ih(c)
			if v, ok := h.aria[key]; ok {
				return Str(v)
			}
			return js.Null
		}, func(c *Call, v js.Value) {
			h := ih(c)
			if v.IsNullish() {
				delete(h.aria, key)
				return
			}
			if h.aria == nil {
				h.aria = map[string]string{}
			}
			h.aria[key] = w.toStr(v)
		})
	}
	for _, p := range ariaElementProps {
		p := p
		if has(p.name) {
			continue
		}
		attr := ariaAttrName(p.name)
		if p.list {
			ei.Prop(p.name, func(c *Call) js.Value {
				return w.ariaListGet(ih(c).el, attr, ariaInternalsRefsKey, false)
			}, func(c *Call, v js.Value) {
				w.ariaListSet(c, ih(c).el, attr, ariaInternalsRefsKey, false, v)
			})
		} else {
			ei.Prop(p.name, func(c *Call) js.Value {
				return w.ariaSingleGet(ih(c).el, attr, ariaInternalsRefsKey, false)
			}, func(c *Call, v js.Value) {
				w.ariaSingleSet(c, ih(c).el, attr, ariaInternalsRefsKey, false, v)
			})
		}
	}
}

// ariaSingleGet implements "get the attr-associated element".
func (w *Window) ariaSingleGet(n *dom.Node, attr, key string, useAttr bool) js.Value {
	if n == nil {
		return js.Null
	}
	if r := refsOf(n, key, false); r != nil {
		if t, ok := r.single[attr]; ok {
			if ariaValid(n, t) {
				return w.Wrap(t)
			}
			return js.Null
		}
	}
	if !useAttr {
		return js.Null
	}
	v, ok := n.GetAttribute(attr)
	if !ok {
		return js.Null
	}
	if t := ariaByID(n, v); t != nil {
		return w.Wrap(t)
	}
	return js.Null
}

// ariaSingleSet implements the Element? reflection setter.
func (w *Window) ariaSingleSet(c *Call, n *dom.Node, attr, key string, useAttr bool, v js.Value) {
	if n == nil {
		return
	}
	var t *dom.Node
	if !v.IsNullish() {
		t = w.nodeOf(v)
		if t == nil || t.Type != dom.ElementNode {
			c.TypeError("Failed to convert value to 'Element'.")
		}
	}
	r := refsOf(n, key, true)
	if useAttr {
		w.watchARIA(n)
		r.setting = true
		if t == nil {
			n.RemoveAttribute(attr)
		} else {
			n.SetAttribute(attr, "")
		}
		r.setting = false
	}
	if t == nil {
		delete(r.single, attr)
		return
	}
	r.single[attr] = t
}

// ariaListGet implements "get the attr-associated elements" with the
// cached frozen array.
func (w *Window) ariaListGet(n *dom.Node, attr, key string, useAttr bool) js.Value {
	if n == nil {
		return js.Null
	}
	r := refsOf(n, key, true)
	var els []*dom.Node
	if list, ok := r.lists[attr]; ok {
		for _, t := range list {
			if ariaValid(n, t) {
				els = append(els, t)
			}
		}
	} else {
		if !useAttr {
			delete(r.cached, attr)
			return js.Null
		}
		v, ok := n.GetAttribute(attr)
		if !ok {
			delete(r.cached, attr)
			delete(r.cachedE, attr)
			return js.Null
		}
		for _, id := range strings.FieldsFunc(v, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
		}) {
			if len(els) >= maxARIARefs {
				break
			}
			if t := ariaByID(n, id); t != nil {
				els = append(els, t)
			}
		}
	}
	if o := r.cached[attr]; o != nil && ariaElementsEqual(r.cachedE[attr], els) {
		return o.Value()
	}
	arr := w.NodeArray(els)
	w.callHelper("freeze", arr)
	r.cached[attr] = arr.Object()
	r.cachedE[attr] = els
	return arr
}

// ariaListSet implements the FrozenArray<Element>? reflection setter.
func (w *Window) ariaListSet(c *Call, n *dom.Node, attr, key string, useAttr bool, v js.Value) {
	if n == nil {
		return
	}
	var els []*dom.Node
	isNull := v.IsNullish()
	if !isNull {
		c.iterate(v, maxARIARefs, func(x js.Value) {
			t := w.nodeOf(x)
			if t == nil || t.Type != dom.ElementNode {
				c.TypeError("Failed to convert value to 'Element'.")
			}
			for _, e := range els {
				if e == t {
					return // duplicates are dropped (as Chromium)
				}
			}
			els = append(els, t)
		})
	}
	r := refsOf(n, key, true)
	if useAttr {
		w.watchARIA(n)
		r.setting = true
		if isNull {
			n.RemoveAttribute(attr)
		} else {
			n.SetAttribute(attr, "")
		}
		r.setting = false
	}
	if isNull {
		delete(r.lists, attr)
		return
	}
	r.lists[attr] = els
}
