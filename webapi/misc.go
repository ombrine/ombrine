package webapi

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// resolveRef resolves ref against base (whitespace-trimmed per HTML).
func resolveRef(base *url.URL, ref string) (string, error) {
	u, err := netload.Resolve(base, strings.TrimSpace(ref))
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

func (w *Window) installMisc() {
	w.installParsers()
	w.installStorage()
	w.installFonts()
}

// ---------------------------------------------------------------------------
// Web Storage

// StorageQuota is the per-area quota in UTF-16 code units (keys + values).
const StorageQuota = 5 * 1024 * 1024

type storageHost struct {
	w       *Window
	session bool
	area    Storage
}

func (s *storageHost) store() Storage {
	if s.area == nil {
		if o := s.w.effOrigin(); o.IsOpaque() && !o.IsFile() {
			return nil // opaque origins (data:, sandboxed) have no storage
		}
		s.area = s.w.host.Storage(s.session)
	}
	return s.area
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func (s *storageHost) setItem(key, value string) error {
	st := s.store()
	if st == nil {
		return DOMErr("SecurityError", "Storage is disabled for this document.")
	}
	if old, ok := st.Get(key); ok && old == value {
		return nil
	}
	used := 0
	for i := 0; i < st.Len(); i++ {
		k, ok := st.Key(i)
		if !ok || k == key {
			continue
		}
		v, _ := st.Get(k)
		used += utf16Len(k) + utf16Len(v)
	}
	if used+utf16Len(key)+utf16Len(value) > StorageQuota {
		return DOMErr("QuotaExceededError", "Failed to execute 'setItem' on 'Storage': Setting the value of '"+key+"' exceeded the quota.")
	}
	if err := st.Set(key, value); err != nil {
		return DOMErr("QuotaExceededError", err.Error())
	}
	return nil
}

type storageHooks struct {
	s     *storageHost
	proto *js.Object
}

func (h *storageHooks) shadowed(rt *js.Runtime, key js.PropertyKey) bool {
	ok, _ := h.proto.Has(rt, key.String())
	return ok
}

func (h *storageHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() || h.shadowed(rt, key) {
		return js.Undefined, false, nil
	}
	st := h.s.store()
	if st == nil {
		return js.Undefined, false, nil
	}
	if v, ok := st.Get(key.String()); ok {
		return js.String(v), true, nil
	}
	return js.Undefined, false, nil
}

func (h *storageHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if h.shadowed(rt, key) {
		st := h.s.store()
		if st == nil {
			return false, nil
		}
		if _, ok := st.Get(key.String()); !ok {
			return false, nil
		}
	}
	str, err := rt.ToString(v)
	if err != nil {
		return true, err
	}
	if err := h.s.setItem(key.String(), str); err != nil {
		return true, h.s.w.toJSError(err)
	}
	return true, nil
}

func (h *storageHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	st := h.s.store()
	if st == nil {
		return false, nil
	}
	if _, ok := st.Get(key.String()); ok {
		st.Remove(key.String())
		return true, nil
	}
	return false, nil
}

func (h *storageHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	st := h.s.store()
	if st == nil {
		return nil
	}
	n := st.Len()
	keys := make([]js.PropertyKey, 0, n)
	var idx, named []js.PropertyKey
	for i := 0; i < n; i++ {
		k, ok := st.Key(i)
		if !ok {
			continue
		}
		pk := js.StrKey(k)
		if _, isIdx := pk.Index(); isIdx {
			idx = append(idx, pk)
		} else {
			named = append(named, pk)
		}
	}
	keys = append(keys, idx...)
	return append(keys, named...)
}

func (w *Window) installStorage() {
	sc := w.DefineClass("Storage", "", nil, 0)
	sh := func(c *Call) *storageHost { return HostAs[*storageHost](c) }
	need := func(c *Call) Storage {
		st := sh(c).store()
		if st == nil {
			c.DOMError("SecurityError", "Storage is disabled for this document.")
		}
		return st
	}
	sc.Getter("length", func(c *Call) js.Value { return Int(need(c).Len()) })
	sc.Method("key", 1, func(c *Call) js.Value {
		c.Need(1)
		k, ok := need(c).Key(int(c.ULong(0)))
		return StrOrNull(k, ok)
	})
	sc.Method("getItem", 1, func(c *Call) js.Value {
		c.Need(1)
		v, ok := need(c).Get(c.Str(0))
		return StrOrNull(v, ok)
	})
	sc.Method("setItem", 2, func(c *Call) js.Value {
		c.Need(2)
		need(c)
		c.Check(sh(c).setItem(c.Str(0), c.Str(1)))
		return js.Undefined
	})
	sc.Method("removeItem", 1, func(c *Call) js.Value {
		c.Need(1)
		need(c).Remove(c.Str(0))
		return js.Undefined
	})
	sc.Method("clear", 0, func(c *Call) js.Value { need(c).Clear(); return js.Undefined })

	get := func(session bool) Fn {
		return func(c *Call) js.Value {
			slot := &w.localStorageObj
			if session {
				slot = &w.sessionStorageObj
			}
			if *slot == nil {
				// Web Storage is keyed by the effective origin: documents
				// with an opaque origin (sandboxed without
				// allow-same-origin, data:) get a SecurityError, even
				// when their URL has a tuple origin. file: documents
				// (opaque per document) keep storage, as in Chrome.
				if o := w.effOrigin(); o.IsOpaque() && !o.IsFile() {
					c.DOMError("SecurityError", "Failed to read the '"+map[bool]string{false: "localStorage", true: "sessionStorage"}[session]+"' property from 'Window': Access is denied for this document.")
				}
				h := &storageHost{w: w, session: session}
				*slot = w.rt.NewExoticObject(sc.JS, h, &storageHooks{s: h, proto: sc.Proto()})
			}
			return (*slot).Value()
		}
	}
	win := w.classes["Window"]
	win.Getter("localStorage", get(false))
	win.Getter("sessionStorage", get(true))
}

// document.fonts and FontFace: see fontface.go.

// ---------------------------------------------------------------------------
// Activation behaviour (used when the engine did not install its own
// Document.ActivationHook).

func (w *Window) activation(target *dom.Node, ev *dom.Event) {
	if target == nil || w.closed {
		return
	}
	switch {
	case target.IsHTMLElement("a") || target.IsHTMLElement("area") || (target.IsSVG() && target.LocalName == "a"):
		href, ok := target.GetAttribute("href")
		if !ok && target.IsSVG() {
			href, ok = target.GetAttributeNS("http://www.w3.org/1999/xlink", "href")
		}
		if !ok {
			return
		}
		u, err := netload.ResolveEncoding(w.baseURL(), href, nodeDocEncoding(target))
		if err != nil {
			return
		}
		if t := strings.ToLower(strings.TrimSpace(target.GetAttr("target"))); t == "_blank" {
			return
		}
		w.navigate(u, false)
	case target.IsHTMLElement("label"):
		ctl := labeledControl(target)
		if ctl != nil && ctl != target && !isInteractiveDescendant(target, ev) {
			w.Click(ctl, ev.IsTrusted)
			if ctl.IsFocusable() {
				w.Focus(ctl)
			}
		}
	default:
		if w.formActivation != nil {
			w.formActivation(target, ev)
		}
	}
}

// labeledControl returns the labeled control of a label element.
func labeledControl(label *dom.Node) *dom.Node {
	if id, ok := label.GetAttribute("for"); ok {
		root := label.Root()
		var found *dom.Node
		root.Walk(func(n *dom.Node) bool {
			if found == nil && n.Type == dom.ElementNode && n.ID() == id {
				found = n
			}
			return found == nil
		})
		if found != nil && isLabelable(found) {
			return found
		}
		return nil
	}
	var found *dom.Node
	label.Walk(func(n *dom.Node) bool {
		if found == nil && n != label && isLabelable(n) {
			found = n
		}
		return found == nil
	})
	return found
}

func isLabelable(n *dom.Node) bool {
	if !n.IsHTML() || n.Type != dom.ElementNode {
		return false
	}
	switch n.LocalName {
	case "button", "meter", "output", "progress", "select", "textarea":
		return true
	case "input":
		return n.InputType() != "hidden"
	}
	return false
}

// isInteractiveDescendant reports whether the click hit an interactive
// element inside the label (which then handles it itself).
func isInteractiveDescendant(label *dom.Node, ev *dom.Event) bool {
	t, ok := ev.Target.(*dom.Node)
	if !ok || t == label {
		return false
	}
	for n := t; n != nil && n != label; n = n.Parent {
		if n.IsHTML() {
			switch n.LocalName {
			case "a", "button", "input", "select", "textarea", "details", "label":
				return true
			}
		}
	}
	return false
}
