package webapi

// CSS Custom Highlight API: Highlight (setlike<AbstractRange>),
// HighlightRegistry (maplike<DOMString, Highlight>) and CSS.highlights.
// Window.Highlights exposes the registry to the engine for painting
// ::highlight() (layout/TODO.md, css/TODO.md).

import (
	"math"
	"sort"

	"browser/dom"
	"browser/js"
)

const (
	maxHighlightRanges = 1 << 18 // ranges per Highlight
	maxHighlightNames  = 10000   // entries of CSS.highlights
)

// highlight is a Highlight object.
type highlight struct {
	ranges   []*js.Object // AbstractRange wrappers, insertion order
	set      map[*js.Object]bool
	priority int32
	typ      string
	obj      *js.Object
}

// highlightRegistry is CSS.highlights.
type highlightRegistry struct {
	names []string
	m     map[string]*highlight
	gen   uint64
	obj   *js.Object
}

// HighlightRange is one range of a custom highlight (live Ranges are read
// at call time).
type HighlightRange struct {
	StartContainer *dom.Node
	StartOffset    int
	EndContainer   *dom.Node
	EndOffset      int
}

// CustomHighlight is one registered custom highlight (CSS.highlights
// entry), for painting ::highlight(Name).
type CustomHighlight struct {
	Name     string
	Priority int
	Type     string // "highlight", "spelling-error" or "grammar-error"
	Ranges   []HighlightRange
}

// hlReg returns the window's registry (nil before installation). It is
// kept in the document's user data (the Window struct has no field for
// it).
func (w *Window) hlReg() *highlightRegistry {
	if w.doc == nil {
		return nil
	}
	r, _ := w.doc.Node.UserData("webapi.highlightRegistry").(*highlightRegistry)
	return r
}

// Highlights returns the registered custom highlights in registration
// order, with the boundary points of their ranges (ranges of other
// documents are included; the caller filters). Must be called on the
// event-loop goroutine.
func (w *Window) Highlights() []CustomHighlight {
	reg := w.hlReg()
	if reg == nil {
		return nil
	}
	out := make([]CustomHighlight, 0, len(reg.names))
	for _, name := range reg.names {
		h := reg.m[name]
		ch := CustomHighlight{Name: name, Priority: int(h.priority), Type: h.typ}
		for _, o := range h.ranges {
			if r, ok := rangeBounds(o); ok {
				ch.Ranges = append(ch.Ranges, r)
			}
		}
		out = append(out, ch)
	}
	return out
}

// HighlightsGeneration changes whenever CSS.highlights or a registered
// Highlight changes (not when the DOM moves a live range).
func (w *Window) HighlightsGeneration() uint64 {
	if r := w.hlReg(); r != nil {
		return r.gen
	}
	return 0
}

func rangeBounds(o *js.Object) (HighlightRange, bool) {
	switch h := o.Host().(type) {
	case *dom.Range:
		return HighlightRange{h.StartContainer(), h.StartOffset(), h.EndContainer(), h.EndOffset()}, true
	case *staticRange:
		return HighlightRange{h.sc, int(h.so), h.ec, int(h.eo)}, true
	}
	return HighlightRange{}, false
}

func isAbstractRange(v js.Value) (*js.Object, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	switch o.Host().(type) {
	case *dom.Range, *staticRange:
		return o, true
	}
	return nil, false
}

// rangeArg converts argument 0 to an AbstractRange (TypeError otherwise).
func rangeArg(c *Call) *js.Object {
	o, ok := isAbstractRange(c.Arg(0))
	if !ok {
		c.TypeError("parameter 1 is not of type 'AbstractRange'.")
	}
	return o
}

// highlightChanged invalidates painting after a change.
func (w *Window) highlightChanged() {
	if r := w.hlReg(); r != nil {
		r.gen++
	}
	w.host.RequestRender()
}

func (w *Window) installHighlights() {
	if w.wk != nil || w.doc == nil {
		return
	}
	mkHlIt, _ := w.rt.Call(w.helper("pairIteratorProto"), js.Undefined, Str("Highlight"))
	mkRegIt, _ := w.rt.Call(w.helper("pairIteratorProto"), js.Undefined, Str("HighlightRegistry"))

	hh := func(c *Call) *highlight { return HostAs[*highlight](c) }
	add := func(c *Call, h *highlight, o *js.Object) {
		if h.set[o] {
			return
		}
		if len(h.ranges) >= maxHighlightRanges {
			c.DOMError("QuotaExceededError", "Too many ranges in this Highlight.")
		}
		h.set[o] = true
		h.ranges = append(h.ranges, o)
		w.highlightChanged()
	}
	hl := w.DefineClass("Highlight", "", func(c *Call) js.Value {
		h := &highlight{set: map[*js.Object]bool{}, typ: "highlight", obj: c.This.Object()}
		for i := range c.Args {
			o, ok := isAbstractRange(c.Args[i])
			if !ok {
				c.TypeError("Failed to construct 'Highlight': Failed to convert value to 'AbstractRange'.")
			}
			add(c, h, o)
		}
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 0)
	hl.Prop("priority", func(c *Call) js.Value { return Int(int(hh(c).priority)) }, func(c *Call, v js.Value) {
		hh(c).priority = toInt32(w.toNum(v))
		w.highlightChanged()
	})
	hl.Prop("type", func(c *Call) js.Value { return Str(hh(c).typ) }, func(c *Call, v js.Value) {
		h := hh(c)
		switch s := w.toStr(v); s {
		case "highlight", "spelling-error", "grammar-error":
			h.typ = s
			w.highlightChanged()
		}
	})
	hl.Getter("size", func(c *Call) js.Value { return Int(len(hh(c).ranges)) })
	hl.Method("add", 1, func(c *Call) js.Value {
		c.Need(1)
		h := hh(c)
		add(c, h, rangeArg(c))
		return c.This
	})
	hl.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		h := hh(c)
		o := rangeArg(c)
		if !h.set[o] {
			return Bool(false)
		}
		delete(h.set, o)
		for i, x := range h.ranges {
			if x == o {
				h.ranges = append(h.ranges[:i:i], h.ranges[i+1:]...)
				break
			}
		}
		w.highlightChanged()
		return Bool(true)
	})
	hl.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		return Bool(hh(c).set[rangeArg(c)])
	})
	hl.Method("clear", 0, func(c *Call) js.Value {
		h := hh(c)
		if len(h.ranges) > 0 {
			h.ranges = nil
			h.set = map[*js.Object]bool{}
			w.highlightChanged()
		}
		return js.Undefined
	})
	hl.Method("forEach", 1, func(c *Call) js.Value {
		h := hh(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		for i := 0; i < len(h.ranges) && i < maxHighlightRanges; i++ {
			r := h.ranges[i].Value()
			c.Call(fn, c.Arg(1), r, r, c.This)
		}
		return js.Undefined
	})
	hlIter := func(kind int) Fn {
		return func(c *Call) js.Value {
			h := hh(c)
			at := w.Func("", 1, func(c *Call) js.Value {
				i := int(c.Arg(0).Float())
				if i < 0 || i >= len(h.ranges) {
					return js.Undefined
				}
				r := h.ranges[i].Value()
				return w.NewArray(r, r)
			})
			return c.Call(mkHlIt, js.Undefined, at.Value(), Int(kind))
		}
	}
	hl.Method("entries", 0, hlIter(2))
	hl.Method("keys", 0, hlIter(1))
	hl.Method("values", 0, hlIter(1))
	hl.Iterable("values") // setlike: [Symbol.iterator] is values (keys is a distinct function)

	// HighlightRegistry
	reg := &highlightRegistry{m: map[string]*highlight{}}
	w.doc.Node.SetUserData("webapi.highlightRegistry", reg)
	rh := func(c *Call) *highlightRegistry { return HostAs[*highlightRegistry](c) }
	hr := w.DefineClass("HighlightRegistry", "", nil, 0)
	hr.Getter("size", func(c *Call) js.Value { return Int(len(rh(c).names)) })
	hr.Method("get", 1, func(c *Call) js.Value {
		c.Need(1)
		if h := rh(c).m[c.Str(0)]; h != nil {
			return h.obj.Value()
		}
		return js.Undefined
	})
	hr.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		return Bool(rh(c).m[c.Str(0)] != nil)
	})
	hr.Method("set", 2, func(c *Call) js.Value {
		c.Need(2)
		r := rh(c)
		name := c.Str(0)
		h, ok := ArgHost[*highlight](c, 1)
		if !ok {
			c.TypeError("parameter 2 is not of type 'Highlight'.")
		}
		if _, exists := r.m[name]; !exists {
			if len(r.names) >= maxHighlightNames {
				c.DOMError("QuotaExceededError", "Too many registered highlights.")
			}
			r.names = append(r.names, name)
		}
		r.m[name] = h
		w.highlightChanged()
		return c.This
	})
	hr.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		r := rh(c)
		name := c.Str(0)
		if r.m[name] == nil {
			return Bool(false)
		}
		delete(r.m, name)
		for i, n := range r.names {
			if n == name {
				r.names = append(r.names[:i:i], r.names[i+1:]...)
				break
			}
		}
		w.highlightChanged()
		return Bool(true)
	})
	hr.Method("clear", 0, func(c *Call) js.Value {
		r := rh(c)
		if len(r.names) > 0 {
			r.names = nil
			r.m = map[string]*highlight{}
			w.highlightChanged()
		}
		return js.Undefined
	})
	hr.Method("forEach", 1, func(c *Call) js.Value {
		r := rh(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		for i := 0; i < len(r.names) && i < maxHighlightNames; i++ {
			name := r.names[i]
			c.Call(fn, c.Arg(1), r.m[name].obj.Value(), Str(name), c.This)
		}
		return js.Undefined
	})
	regIter := func(kind int) Fn {
		return func(c *Call) js.Value {
			r := rh(c)
			at := w.Func("", 1, func(c *Call) js.Value {
				i := int(c.Arg(0).Float())
				if i < 0 || i >= len(r.names) {
					return js.Undefined
				}
				return w.NewArray(Str(r.names[i]), r.m[r.names[i]].obj.Value())
			})
			return c.Call(mkRegIt, js.Undefined, at.Value(), Int(kind))
		}
	}
	hr.Method("entries", 0, regIter(2))
	hr.Method("keys", 0, regIter(0))
	hr.Method("values", 0, regIter(1))
	hr.Iterable("entries")
	rangeRects := w.rangeRectsFunc()
	hr.Method("highlightsFromPoint", 2, func(c *Call) js.Value {
		c.Need(2)
		r := rh(c)
		x, y := c.Num(0), c.Num(1)
		if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
			c.TypeError("The provided double value is non-finite.")
		}
		vw, vh := w.host.Viewport()
		if x < 0 || y < 0 || x >= vw || y >= vh {
			return w.NewArray()
		}
		type hit struct {
			h     *highlight
			order int
			rs    []js.Value
		}
		var hits []hit
		seen := map[*highlight]bool{}
		for i, name := range r.names {
			h := r.m[name]
			if seen[h] {
				continue
			}
			seen[h] = true
			var rs []js.Value
			for _, o := range h.ranges {
				for _, rc := range rangeRects(c, o) {
					if x >= rc.X && x < rc.X+rc.W && y >= rc.Y && y < rc.Y+rc.H {
						rs = append(rs, o.Value())
						break
					}
				}
			}
			if len(rs) > 0 {
				hits = append(hits, hit{h, i, rs})
			}
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].h.priority != hits[j].h.priority {
				return hits[i].h.priority > hits[j].h.priority
			}
			return hits[i].order > hits[j].order
		})
		vals := make([]js.Value, len(hits))
		for i, ht := range hits {
			vals[i] = w.PlainObject("highlight", ht.h.obj, "ranges", w.NewArray(ht.rs...)).Value()
		}
		return w.NewArray(vals...)
	})
	reg.obj = w.rt.NewHostObject(hr.JS, reg)

	// CSS.highlights
	if v, err := w.global.Get(w.rt, "CSS"); err == nil && v.IsObject() {
		get := w.Func("get highlights", 0, func(c *Call) js.Value { return reg.obj.Value() })
		v.Object().DefineAccessor("highlights", get, nil, true, true)
	}
}

type hlRect struct{ X, Y, W, H float64 }

// rangeRectsFunc returns a function computing the client rects of an
// AbstractRange wrapper with the original Range.prototype.getClientRects
// (StaticRanges go through a temporary live Range).
func (w *Window) rangeRectsFunc() func(c *Call, o *js.Object) []hlRect {
	rc := w.classes["Range"]
	if rc == nil {
		return func(*Call, *js.Object) []hlRect { return nil }
	}
	gcr, err := rc.Proto().Get(w.rt, "getClientRects")
	if err != nil || !gcr.IsCallable() {
		return func(*Call, *js.Object) []hlRect { return nil }
	}
	return func(c *Call, o *js.Object) []hlRect {
		target := o.Value()
		if sr, ok := o.Host().(*staticRange); ok {
			doc := w.doc
			if sr.sc != nil && sr.sc.OwnerDocument != nil {
				doc = sr.sc.OwnerDocument
			}
			if doc == nil {
				return nil
			}
			lr := doc.CreateRange()
			if lr.SetStart(sr.sc, int(sr.so)) != nil || lr.SetEnd(sr.ec, int(sr.eo)) != nil {
				return nil
			}
			target = w.wrapRange(lr)
		}
		list, err := c.RT.Call(gcr, target)
		if err != nil || !list.IsObject() {
			return nil
		}
		lo := list.Object()
		lv, _ := lo.Get(c.RT, "length")
		n := int(w.toNum(lv))
		var out []hlRect
		for i := 0; i < n && i < 10000; i++ {
			rv, err := lo.Index(c.RT, i)
			if err != nil || !rv.IsObject() {
				break
			}
			ro := rv.Object()
			get := func(k string) float64 { v, _ := ro.Get(c.RT, k); return w.toNum(v) }
			out = append(out, hlRect{get("x"), get("y"), get("width"), get("height")})
		}
		return out
	}
}
