package webapi

// Web platform APIs that Chromium exposes for hardware, models or
// permissions this browser does not have: WebGPU without an adapter
// (gpu.go), the Keyboard Map API (keyboard.go), the built-in AI APIs
// without a model (builtinai.go), speech synthesis without voices
// (speech.go), WebHID, WebUSB and Web Serial without devices
// (devices.go), plus the CSS Typed OM read side (typedom.go). Each one
// behaves as Chromium does on a desktop where the feature is unavailable
// or denied: the interfaces, their members and gating are Chromium's,
// the answers are those of a machine without the hardware or model, and
// no prompt or OS access ever happens.
//
// Interfaces whose objects can never be obtained here (GPUDevice when no
// adapter exists, USBDevice when no device is ever granted) are exposed
// with their members, as in Chromium, from the ifaceShell tables
// (chromeshells.go): every member's brand check fails, since no instance
// exists.

import (
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
)

// installChromiumAPIs installs these APIs in a window.
func (w *Window) installChromiumAPIs() {
	w.installTypedOM()     // typedom.go
	w.installGPU()         // gpu.go
	w.installKeyboardMap() // keyboard.go
	w.installBuiltinAI()   // builtinai.go
	w.installSpeech()      // speech.go
	w.installDevices()     // devices.go
}

// installChromiumWorkerAPIs installs the ones Chromium exposes in
// workers: the CSS Typed OM values and WebGPU in every worker, WebHID,
// WebUSB and Web Serial in dedicated workers.
func (w *Window) installChromiumWorkerAPIs() {
	w.safeInstall("typed om", w.installTypedOM)
	w.safeInstall("webgpu", w.installGPU)
	if w.wk != nil && w.wk.sw == nil {
		w.safeInstall("devices", w.installDevices)
	}
}

// policyFeatureHost is the part of a host enforcing Permissions Policy
// that these APIs use: the features it implements and whether one is
// enabled for the document (frame nil, origin "": the document's own).
type policyFeatureHost interface {
	PolicyFeatures() []string
	PolicyAllows(frame *dom.Node, feature, origin string) bool
}

// featureEnabled reports whether the policy-controlled feature (its
// registered name, default allowlist 'self') is enabled in this document.
// A host that implements the feature decides; otherwise the default
// allowlist applies: enabled in a top-level document and in frames that
// are same origin with every ancestor, disabled in cross-origin frames
// (which would need allow= on their frame element, which only such a
// host evaluates). Workers use their owner's answer, decided when the
// worker's own checks run in the owner, so they report enabled.
func (w *Window) featureEnabled(feature string) bool {
	if w.wk != nil {
		return true
	}
	if h, ok := w.host.(policyFeatureHost); ok {
		for _, f := range h.PolicyFeatures() {
			if f == feature {
				return h.PolicyAllows(nil, feature, "")
			}
		}
	}
	// default allowlist 'self', delegated by each frame element's allow
	// attribute: enabled in a frame when it is same-origin with its
	// parent or the parent's iframe lists the feature for it, and the
	// parent has the feature
	x := w
	for i := 0; i < 64; i++ {
		p := x.parentWindow()
		if p == nil {
			return true
		}
		same := x.effOrigin().SameOrigin(p.effOrigin())
		var el *dom.Node
		if x.fr != nil {
			el = x.fr.el
		}
		if allowed, listed := frameAllowAttr(el, feature, x.effOrigin().Serialize(), same); listed {
			if !allowed {
				return false
			}
		} else if !same {
			return false
		}
		x = p
	}
	return false
}

// frameAllowAttr evaluates the iframe element's allow attribute for
// feature in a document of origin (same: same-origin with the parent):
// listed reports whether a directive names the feature. A directive with
// no allowlist means 'src', which the frame's document is at.
func frameAllowAttr(el *dom.Node, feature, origin string, same bool) (allowed, listed bool) {
	if el == nil {
		return false, false
	}
	attr, ok := el.GetAttribute("allow")
	if !ok || len(attr) > 8192 {
		return false, false
	}
	for _, d := range strings.Split(attr, ";") {
		f := strings.Fields(d)
		if len(f) == 0 || f[0] != feature {
			continue
		}
		if len(f) == 1 {
			return true, true
		}
		for _, t := range f[1:] {
			switch t {
			case "*", "'src'":
				return true, true
			case "'self'":
				if same {
					return true, true
				}
			case "'none'":
			default:
				if t == origin {
					return true, true
				}
			}
		}
		return false, true
	}
	return false, false
}

// topLevel reports whether this is a window of a top-level browsing
// context.
func (w *Window) topLevel() bool { return w.wk == nil && w.parentWindow() == nil }

// ifaceShell describes an interface whose instances never exist here.
// members lists the prototype members in Chromium's order, as
// "name:kind" separated by spaces; kinds: g read-only attribute, G
// promise attribute, a read-write attribute, h event handler, m<N>
// operation of length N, p<N> promise operation, c<V> constant,
// i<member> @@iterator aliasing member. For a namespace (ns) members are
// "NAME=value" constants.
type ifaceShell struct {
	name, parent string
	ns           bool
	members      string
}

// defineShells defines the interfaces of a shell table (skipping those
// already defined).
func (w *Window) defineShells(shells []ifaceShell) {
	for _, s := range shells {
		if w.classes[s.name] != nil {
			continue
		}
		if has, _ := w.global.Has(w.rt, s.name); has {
			continue
		}
		if s.ns {
			w.defineConstNamespace(s.name, s.members)
			continue
		}
		if s.parent != "" && w.classes[s.parent] == nil {
			continue
		}
		w.defineShellMembers(w.DefineClass(s.name, s.parent, nil, 0), s.members)
	}
}

// defineShellMembers defines members (an ifaceShell member list) on cl,
// with bodies that are never reached: no instance of cl exists, so every
// brand check fails.
func (w *Window) defineShellMembers(cl *Class, members string) {
	var iter string
	none := func(c *Call) js.Value { return js.Undefined }
	for _, m := range strings.Fields(members) {
		name, kind, _ := strings.Cut(m, ":")
		if kind == "" {
			continue
		}
		n, _ := strconv.Atoi(kind[1:])
		switch kind[0] {
		case 'g':
			cl.Getter(name, none)
		case 'G':
			cl.PromiseGetter(name, none)
		case 'a':
			cl.Prop(name, none, func(c *Call, v js.Value) {})
		case 'h':
			cl.Handlers(strings.TrimPrefix(name, "on"))
		case 'm':
			cl.Method(name, n, none)
		case 'p':
			cl.PromiseMethod(name, n, none)
		case 'c':
			cl.Const(name, float64(n))
		case 'i':
			iter = kind[1:]
		}
	}
	if iter != "" {
		cl.Iterable(iter)
	}
}

// defineConstNamespace defines a namespace object of constants (WebGPU's
// GPUBufferUsage and the like): a plain object whose constants are
// enumerable, read-only and non-configurable, with @@toStringTag.
func (w *Window) defineConstNamespace(name, members string) {
	o := w.rt.NewObject()
	for _, m := range strings.Fields(members) {
		k, v, _ := strings.Cut(m, "=")
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			continue
		}
		o.DefineDataProperty(k, Num(n), false, true, false)
	}
	w.rt.Call(w.helper("setTag"), js.Undefined, o.Value(), Str(name))
	w.global.DefineDataProperty(name, o.Value(), true, false, true)
}

// listLike defines the iteration members of a read-only maplike/setlike
// (or pair-iterable) interface: entries, forEach, keys and values over
// the snapshot entries(c) returns for `this` (it must check the brand),
// sharing one "<Interface> Iterator" prototype. forEach passes (value,
// key, object). The caller defines the other members (size, get, has) in
// between, in Chromium's order, then calls iterable.
type listLike struct {
	w       *Window
	cl      *Class
	entries func(c *Call) [][2]js.Value
	mkIt    js.Value
}

func (w *Window) newListLike(cl *Class, entries func(c *Call) [][2]js.Value) *listLike {
	mkIt, _ := w.rt.Call(w.helper("pairIteratorProto"), js.Undefined, Str(cl.Name))
	return &listLike{w: w, cl: cl, entries: entries, mkIt: mkIt}
}

func (l *listLike) iter(kind int) Fn {
	w := l.w
	return func(c *Call) js.Value {
		es := l.entries(c)
		at := w.Func("", 1, func(c *Call) js.Value {
			i := int(c.Arg(0).Float())
			if i < 0 || i >= len(es) {
				return js.Undefined
			}
			return w.NewArray(es[i][0], es[i][1])
		})
		return c.Call(l.mkIt, js.Undefined, at.Value(), Int(kind))
	}
}

// define defines the named members ("entries", "forEach", "keys",
// "values") in the given order.
func (l *listLike) define(names ...string) {
	cl := l.cl
	for _, m := range names {
		switch m {
		case "entries":
			cl.Method("entries", 0, l.iter(2))
		case "keys":
			cl.Method("keys", 0, l.iter(0))
		case "values":
			cl.Method("values", 0, l.iter(1))
		case "forEach":
			cl.Method("forEach", 1, func(c *Call) js.Value {
				es := l.entries(c)
				fn := c.Arg(0)
				if !fn.IsCallable() {
					c.TypeError("Failed to execute 'forEach' on '%s': The callback provided as parameter 1 is not a function.", cl.Name)
				}
				for _, e := range es {
					c.Call(fn, c.Arg(1), e[1], e[0], c.This)
				}
				return js.Undefined
			})
		}
	}
}

// iterable makes @@iterator alias member ("entries" for maplike and pair
// iterators, "values" for setlike).
func (l *listLike) iterable(member string) { l.cl.Iterable(member) }
