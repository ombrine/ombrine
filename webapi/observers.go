package webapi

import (
	"math"
	"slices"

	"browser/dom"
	"browser/internal/geom"
	"browser/js"
)

// ---------------------------------------------------------------------------
// MutationObserver

type mutationOptions struct {
	childList, attributes, characterData, subtree bool
	attributeOldValue, characterDataOldValue      bool
	attributeFilter                               map[string]bool
}

type mutationReg struct {
	obs       *mutationObserver
	node      *dom.Node
	opts      mutationOptions
	transient *mutationReg // source registration for transient ones
}

type mutationObserver struct {
	w        *Window
	callback js.Value
	obj      *js.Object
	records  []*mutationRecord
	regs     []*mutationReg // registrations (including transient)
	seq      uint64         // creation order (the notify order)
}

type mutationRecord struct {
	rec      dom.MutationRecord
	oldValue string
	hasOld   bool
	added    js.Value
	removed  js.Value
}

type observerState struct {
	observers []*mutationObserver // observers with registrations, creation order
	created   uint64              // observers constructed so far (mutationObserver.seq)
	regs      map[*dom.Node][]*mutationReg
	pending   bool
}

const maxMutationRecords = 1 << 20

func (os *observerState) addReg(r *mutationReg) {
	os.regs[r.node] = append(os.regs[r.node], r)
	r.obs.regs = append(r.obs.regs, r)
}

func (os *observerState) removeReg(r *mutationReg) {
	list := os.regs[r.node]
	for i, x := range list {
		if x == r {
			list = withoutAt(list, i)
			break
		}
	}
	if len(list) == 0 {
		delete(os.regs, r.node)
	} else {
		os.regs[r.node] = list
	}
	ol := r.obs.regs
	for i, x := range ol {
		if x == r {
			r.obs.regs = withoutAt(ol, i)
			break
		}
	}
}

func (os *observerState) ensureListed(o *mutationObserver) {
	at := len(os.observers)
	for i, x := range os.observers {
		if x == o {
			return
		}
		if x.seq > o.seq && at == len(os.observers) {
			at = i
		}
	}
	os.observers = slices.Insert(os.observers, at, o)
}

// unlist drops o, which has no registrations or records left, from the
// notify list, which would otherwise keep it (and its callback) alive
// until the next notification. ensureListed puts it back in creation
// order. Callers do not iterate os.observers across script.
func (os *observerState) unlist(o *mutationObserver) {
	if i := slices.Index(os.observers, o); i >= 0 {
		os.observers = slices.Delete(os.observers, i, i+1)
	}
}

// queue implements "queue a mutation record" for rec.
func (os *observerState) queue(w *Window, rec dom.MutationRecord) {
	if len(os.regs) == 0 {
		return
	}
	type hit struct {
		oldValue string
		hasOld   bool
	}
	var interested map[*mutationObserver]*hit
	var order []*mutationObserver
	for n := rec.Target; n != nil; n = n.Parent {
		for _, r := range os.regs[n] {
			o := r.opts
			if n != rec.Target && !o.subtree {
				continue
			}
			switch rec.Type {
			case dom.MutationAttributes:
				if !o.attributes {
					continue
				}
				if o.attributeFilter != nil && (rec.AttributeNamespace != "" || !o.attributeFilter[rec.AttributeName]) {
					continue
				}
			case dom.MutationCharacterData:
				if !o.characterData {
					continue
				}
			case dom.MutationChildList:
				if !o.childList {
					continue
				}
			}
			h := interested[r.obs]
			if h == nil {
				if interested == nil {
					interested = map[*mutationObserver]*hit{}
				}
				h = &hit{}
				interested[r.obs] = h
				order = append(order, r.obs)
			}
			if (rec.Type == dom.MutationAttributes && o.attributeOldValue) ||
				(rec.Type == dom.MutationCharacterData && o.characterDataOldValue) {
				h.oldValue, h.hasOld = rec.OldValue, rec.HasOldValue || rec.Type == dom.MutationCharacterData
			}
		}
	}
	// transient registrations for removed nodes of observed subtrees
	if rec.Type == dom.MutationChildList && len(rec.RemovedNodes) > 0 {
		for n := rec.Target; n != nil; n = n.Parent {
			for _, r := range os.regs[n] {
				if !r.opts.subtree {
					continue
				}
				for _, rm := range rec.RemovedNodes {
					os.addReg(&mutationReg{obs: r.obs, node: rm, opts: r.opts, transient: r})
				}
			}
		}
	}
	for _, o := range order {
		if len(o.records) >= maxMutationRecords {
			continue
		}
		h := interested[o]
		o.records = append(o.records, &mutationRecord{rec: rec, oldValue: h.oldValue, hasOld: h.hasOld})
		os.ensureListed(o)
	}
	if len(order) > 0 && !os.pending {
		os.pending = true
		w.rt.EnqueueJob(func() { w.notifyMutationObservers() })
	}
}

// notifyMutationObservers delivers queued records (a microtask).
func (w *Window) notifyMutationObservers() {
	os := w.observers
	os.pending = false
	// notifySet: the observers with queued records now. Records queued
	// for other observers during the callbacks get a new microtask.
	var list []*mutationObserver
	for _, o := range os.observers {
		if len(o.records) > 0 {
			list = append(list, o)
		}
	}
	for _, o := range list {
		recs := o.records
		o.records = nil
		for _, r := range append([]*mutationReg(nil), o.regs...) {
			if r.transient != nil {
				os.removeReg(r)
			}
		}
		if len(recs) == 0 {
			continue
		}
		vals := make([]js.Value, len(recs))
		for i, r := range recs {
			vals[i] = w.rt.NewHostObject(w.classes["MutationRecord"].JS, r).Value()
		}
		if _, err := w.rt.Call(o.callback, o.obj.Value(), w.NewArray(vals...), o.obj.Value()); err != nil {
			w.reportException(err)
		}
	}
	// drop observers without registrations or records
	old := os.observers
	out := old[:0]
	for _, o := range old {
		if len(o.regs) > 0 || len(o.records) > 0 {
			out = append(out, o)
		}
	}
	clear(old[len(out):]) // the dropped observers must not stay reachable
	os.observers = out
}

func (w *Window) installObservers() {
	w.observers = &observerState{regs: map[*dom.Node][]*mutationReg{}}
	os := w.observers
	mo := w.DefineClass("MutationObserver", "", func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("Failed to construct 'MutationObserver': parameter 1 is not of type 'Function'.")
		}
		os.created++
		o := &mutationObserver{w: w, callback: fn, obj: c.This.Object(), seq: os.created}
		c.This.Object().SetHost(o)
		return js.Undefined
	}, 1)
	moh := func(c *Call) *mutationObserver { return HostAs[*mutationObserver](c) }
	mo.Method("observe", 1, func(c *Call) js.Value {
		c.Need(1)
		o := moh(c)
		target := c.NodeArg(0)
		var opts mutationOptions
		has := func(obj *js.Object, k string) (js.Value, bool) {
			if obj == nil {
				return js.Undefined, false
			}
			v := c.Get(obj, k)
			return v, !v.IsUndefined()
		}
		oo := c.Obj(1)
		attrSet, charSet := false, false
		if v, ok := has(oo, "childList"); ok {
			opts.childList = w.toBool(v)
		}
		if v, ok := has(oo, "attributes"); ok {
			opts.attributes, attrSet = w.toBool(v), true
		}
		if v, ok := has(oo, "characterData"); ok {
			opts.characterData, charSet = w.toBool(v), true
		}
		if v, ok := has(oo, "subtree"); ok {
			opts.subtree = w.toBool(v)
		}
		aov, hasAOV := has(oo, "attributeOldValue")
		if hasAOV {
			opts.attributeOldValue = w.toBool(aov)
		}
		cov, hasCOV := has(oo, "characterDataOldValue")
		if hasCOV {
			opts.characterDataOldValue = w.toBool(cov)
		}
		af, hasAF := has(oo, "attributeFilter")
		if hasAF {
			opts.attributeFilter = map[string]bool{}
			old := c.enterMember("MutationObserverInit", "attributeFilter")
			for _, s := range c.Sequence(af) {
				opts.attributeFilter[w.toStr(s)] = true
			}
			c.member = old
		}
		if (hasAOV || hasAF) && !attrSet {
			opts.attributes = true
		}
		if hasCOV && !charSet {
			opts.characterData = true
		}
		const pre = "Failed to execute 'observe' on 'MutationObserver': "
		if opts.attributeOldValue && !opts.attributes {
			c.TypeError(pre + "The options object may only set 'attributeOldValue' to true when 'attributes' is true or not present.")
		}
		if hasAF && !opts.attributes {
			c.TypeError(pre + "The options object may only set 'attributeFilter' when 'attributes' is true or not present.")
		}
		if !opts.childList && !opts.attributes && !opts.characterData {
			c.TypeError(pre + "The options object must set at least one of 'attributes', 'characterData', or 'childList' to true.")
		}
		if opts.characterDataOldValue && !opts.characterData {
			c.TypeError(pre + "The options object may only set 'characterDataOldValue' to true when 'characterData' is true or not present.")
		}
		for _, r := range os.regs[target] {
			if r.obs == o && r.transient == nil {
				for _, t := range append([]*mutationReg(nil), o.regs...) {
					if t.transient == r {
						os.removeReg(t)
					}
				}
				r.opts = opts
				return js.Undefined
			}
		}
		os.addReg(&mutationReg{obs: o, node: target, opts: opts})
		os.ensureListed(o)
		return js.Undefined
	})
	mo.Method("disconnect", 0, func(c *Call) js.Value {
		o := moh(c)
		for _, r := range append([]*mutationReg(nil), o.regs...) {
			os.removeReg(r)
		}
		o.records = nil
		os.unlist(o)
		return js.Undefined
	})
	mo.Method("takeRecords", 0, func(c *Call) js.Value {
		o := moh(c)
		recs := o.records
		o.records = nil
		vals := make([]js.Value, len(recs))
		for i, r := range recs {
			vals[i] = w.rt.NewHostObject(w.classes["MutationRecord"].JS, r).Value()
		}
		return w.NewArray(vals...)
	})

	mr := w.DefineClass("MutationRecord", "", nil, 0)
	mrh := func(c *Call) *mutationRecord { return HostAs[*mutationRecord](c) }
	mr.Getter("type", func(c *Call) js.Value {
		switch mrh(c).rec.Type {
		case dom.MutationAttributes:
			return Str("attributes")
		case dom.MutationCharacterData:
			return Str("characterData")
		}
		return Str("childList")
	})
	mr.Getter("target", func(c *Call) js.Value { return w.Wrap(mrh(c).rec.Target) })
	mr.Getter("addedNodes", func(c *Call) js.Value {
		r := mrh(c)
		if r.added.IsUndefined() {
			r.added = w.staticNodeList(r.rec.AddedNodes)
		}
		return r.added
	})
	mr.Getter("removedNodes", func(c *Call) js.Value {
		r := mrh(c)
		if r.removed.IsUndefined() {
			r.removed = w.staticNodeList(r.rec.RemovedNodes)
		}
		return r.removed
	})
	mr.Getter("previousSibling", func(c *Call) js.Value { return w.Wrap(mrh(c).rec.PreviousSibling) })
	mr.Getter("nextSibling", func(c *Call) js.Value { return w.Wrap(mrh(c).rec.NextSibling) })
	mr.Getter("attributeName", func(c *Call) js.Value {
		r := mrh(c)
		if r.rec.Type != dom.MutationAttributes {
			return js.Null
		}
		return Str(r.rec.AttributeName)
	})
	mr.Getter("attributeNamespace", func(c *Call) js.Value {
		r := mrh(c)
		if r.rec.Type != dom.MutationAttributes || r.rec.AttributeNamespace == "" {
			return js.Null
		}
		return Str(r.rec.AttributeNamespace)
	})
	mr.Getter("oldValue", func(c *Call) js.Value {
		r := mrh(c)
		return StrOrNull(r.oldValue, r.hasOld)
	})

	w.installResizeObserver()
	w.installIntersectionObserver()
}

// ---------------------------------------------------------------------------
// ResizeObserver / IntersectionObserver (driven by UpdateRenderingObservers)

// renderingObservers lists the observers with targets, in the order
// of their first observe() (listed numbers them).
type renderingObservers struct {
	resize       []*resizeObserver
	intersection []*intersectionObserver
	listed       uint64
}

type resizeTarget struct {
	el     *dom.Node
	box    string
	lastW  float64
	lastH  float64
	inited bool
}

type resizeObserver struct {
	callback js.Value
	obj      *js.Object
	targets  []*resizeTarget
	order    uint64 // position in renderingObservers (0: never listed)
}

type intersectionTarget struct {
	el        *dom.Node
	lastRatio float64
	lastInter bool
	inited    bool
}

type intersectionObserver struct {
	callback   js.Value
	obj        *js.Object
	root       *dom.Node
	rootMargin [4]float64
	marginText string
	// scrollMargin expands the scrollports of the scroll containers
	// between the targets and the root (and a scroll container root)
	scrollMargin [4]float64
	scrollText   string
	thresholds   []float64
	targets      []*intersectionTarget
	queued       []js.Value
	order        uint64 // position in renderingObservers (0: never listed)
}

// boxSizes returns the border box and content box of el (document coords).
func (w *Window) boxSizes(el *dom.Node) (border, content geom.Rect, ok bool) {
	t := w.layoutTree()
	if t == nil {
		return
	}
	border, ok = t.BorderBox(el)
	if !ok {
		return
	}
	content = border
	if r := w.host.Resolver(); r != nil {
		if cs := r.Style(el); cs != nil {
			px := func(p string) float64 { f, _ := parseHTMLFloat(cs.GetPropertyValue(p)); return f }
			content.Min.X += px("padding-left") + px("border-left-width")
			content.Min.Y += px("padding-top") + px("border-top-width")
			content.Max.X -= px("padding-right") + px("border-right-width")
			content.Max.Y -= px("padding-bottom") + px("border-bottom-width")
			if content.Max.X < content.Min.X {
				content.Max.X = content.Min.X
			}
			if content.Max.Y < content.Min.Y {
				content.Max.Y = content.Min.Y
			}
		}
	}
	return
}

func (w *Window) installResizeObserver() {
	ro := w.DefineClass("ResizeObserver", "", func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("Failed to construct 'ResizeObserver': parameter 1 is not of type 'Function'.")
		}
		c.This.Object().SetHost(&resizeObserver{callback: fn, obj: c.This.Object()})
		return js.Undefined
	}, 1)
	roh := func(c *Call) *resizeObserver { return HostAs[*resizeObserver](c) }
	ro.Method("observe", 1, func(c *Call) js.Value {
		c.Need(1)
		o := roh(c)
		el := c.ElementArg(0)
		box := "content-box"
		if oo := c.Obj(1); oo != nil {
			if v := c.Get(oo, "box"); !v.IsUndefined() {
				box = w.toStr(v)
				if box != "content-box" && box != "border-box" && box != "device-pixel-content-box" {
					c.enterMember("ResizeObserverOptions", "box")
					c.TypeError("The provided value '%s' is not a valid enum value of type ResizeObserverBoxOptions.", box)
				}
			}
		}
		for _, t := range o.targets {
			if t.el == el {
				t.box = box
				return js.Undefined
			}
		}
		o.targets = append(o.targets, &resizeTarget{el: el, box: box})
		w.addResizeObserver(o)
		w.host.RequestRender()
		return js.Undefined
	})
	ro.Method("unobserve", 1, func(c *Call) js.Value {
		c.Need(1)
		o := roh(c)
		el := c.ElementArg(0)
		for i, t := range o.targets {
			if t.el == el {
				o.targets = slices.Delete(o.targets, i, i+1)
				break
			}
		}
		if len(o.targets) == 0 {
			w.removeResizeObserver(o)
		}
		return js.Undefined
	})
	ro.Method("disconnect", 0, func(c *Call) js.Value {
		o := roh(c)
		o.targets = nil
		w.removeResizeObserver(o)
		return js.Undefined
	})
	re := w.DefineClass("ResizeObserverEntry", "", nil, 0)
	reh := func(c *Call) *resizeEntry { return HostAs[*resizeEntry](c) }
	re.Getter("target", func(c *Call) js.Value { return w.Wrap(reh(c).el) })
	re.Getter("contentRect", func(c *Call) js.Value { return reh(c).contentRect })
	re.Getter("borderBoxSize", func(c *Call) js.Value { return reh(c).borderBoxSize })
	re.Getter("contentBoxSize", func(c *Call) js.Value { return reh(c).contentBoxSize })
	re.Getter("devicePixelContentBoxSize", func(c *Call) js.Value { return reh(c).devicePixelSize })
	rs := w.DefineClass("ResizeObserverSize", "", nil, 0)
	rsh := func(c *Call) *[2]float64 { return HostAs[*[2]float64](c) }
	rs.Getter("inlineSize", func(c *Call) js.Value { return Num(rsh(c)[0]) })
	rs.Getter("blockSize", func(c *Call) js.Value { return Num(rsh(c)[1]) })
}

type resizeEntry struct {
	el                                                          *dom.Node
	contentRect, borderBoxSize, contentBoxSize, devicePixelSize js.Value
}

func (w *Window) addResizeObserver(o *resizeObserver) {
	w.rendering.resize = listObserver(&w.rendering, w.rendering.resize, o,
		func(x *resizeObserver) *uint64 { return &x.order })
}

func (w *Window) addIntersectionObserver(o *intersectionObserver) {
	w.rendering.intersection = listObserver(&w.rendering, w.rendering.intersection, o,
		func(x *intersectionObserver) *uint64 { return &x.order })
}

// listObserver inserts o, unless listed already, into list (ordered by
// order): an observer that observed nothing for a while, and so left the
// list, gets its old place back.
func listObserver[T comparable](r *renderingObservers, list []T, o T, order func(T) *uint64) []T {
	if slices.Contains(list, o) {
		return list
	}
	if p := order(o); *p == 0 {
		r.listed++
		*p = r.listed
	}
	k := *order(o)
	at := slices.IndexFunc(list, func(x T) bool { return *order(x) > k })
	if at < 0 {
		at = len(list)
	}
	return slices.Insert(list, at, o)
}

// removeResizeObserver drops o, which observes nothing any more, from
// the window's list so that the list does not keep it (its callback and
// everything that closes over) alive. observe adds it back. The
// delivery loops iterate over a copy, so the list is edited in place.
func (w *Window) removeResizeObserver(o *resizeObserver) {
	if i := slices.Index(w.rendering.resize, o); i >= 0 {
		w.rendering.resize = slices.Delete(w.rendering.resize, i, i+1)
	}
}

// removeIntersectionObserver is removeResizeObserver for an
// IntersectionObserver.
func (w *Window) removeIntersectionObserver(o *intersectionObserver) {
	if i := slices.Index(w.rendering.intersection, o); i >= 0 {
		w.rendering.intersection = slices.Delete(w.rendering.intersection, i, i+1)
	}
}

func (w *Window) resizeSize(iw, bh float64) js.Value {
	s := &[2]float64{iw, bh}
	o := w.rt.NewHostObject(w.classes["ResizeObserverSize"].JS, s).Value()
	arr := w.NewArray(o)
	return arr
}

func (w *Window) installIntersectionObserver() {
	io := w.DefineClass("IntersectionObserver", "", func(c *Call) js.Value {
		c.Need(1)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("Failed to construct 'IntersectionObserver': parameter 1 is not of type 'Function'.")
		}
		o := &intersectionObserver{callback: fn, obj: c.This.Object(), thresholds: []float64{0}, marginText: "0px 0px 0px 0px", scrollText: "0px 0px 0px 0px"}
		if oo := c.Obj(1); oo != nil {
			if v := c.Get(oo, "root"); !v.IsNullish() {
				n := w.nodeOf(v)
				if n == nil || (n.Type != dom.ElementNode && n.Type != dom.DocumentNode) {
					c.enterMember("IntersectionObserverInit", "root")
					c.TypeError("The provided value is not of type '(Document or Element)'.")
				}
				if n.Type == dom.ElementNode {
					o.root = n
				}
			}
			if v := c.Get(oo, "rootMargin"); !v.IsUndefined() {
				m, text, ok := parseRootMargin(w.toStr(v))
				if !ok {
					c.DOMError("SyntaxError", "Failed to construct 'IntersectionObserver': rootMargin must be specified in absolute length units or percent.")
				}
				o.rootMargin, o.marginText = m, text
			}
			if v := c.Get(oo, "scrollMargin"); !v.IsUndefined() {
				m, text, ok := parseRootMargin(w.toStr(v))
				if !ok {
					c.DOMError("SyntaxError", "Failed to construct 'IntersectionObserver': scrollMargin must be specified in absolute length units or percent.")
				}
				o.scrollMargin, o.scrollText = m, text
			}
			if v := c.Get(oo, "threshold"); !v.IsUndefined() {
				var ts []float64
				old := c.enterMember("IntersectionObserverInit", "threshold")
				if v.IsObject() {
					for _, x := range c.Sequence(v) {
						ts = append(ts, w.toNum(x))
					}
				} else {
					ts = []float64{w.toNum(v)}
				}
				for _, t := range ts {
					if math.IsNaN(t) || math.IsInf(t, 0) {
						c.TypeError("The provided double value is non-finite.")
					}
				}
				c.member = old
				for _, t := range ts {
					if !(t >= 0 && t <= 1) {
						c.RangeError("Failed to construct 'IntersectionObserver': Threshold values must be numbers between 0 and 1")
					}
				}
				if len(ts) == 0 {
					ts = []float64{0}
				}
				sortFloats(ts)
				o.thresholds = ts
			}
		}
		c.This.Object().SetHost(o)
		return js.Undefined
	}, 1)
	ioh := func(c *Call) *intersectionObserver { return HostAs[*intersectionObserver](c) }
	io.Getter("root", func(c *Call) js.Value {
		if r := ioh(c).root; r != nil {
			return w.Wrap(r)
		}
		return js.Null
	})
	io.Getter("rootMargin", func(c *Call) js.Value { return Str(ioh(c).marginText) })
	io.Getter("scrollMargin", func(c *Call) js.Value { return Str(ioh(c).scrollText) })
	io.Getter("thresholds", func(c *Call) js.Value {
		var vals []js.Value
		for _, t := range ioh(c).thresholds {
			vals = append(vals, Num(t))
		}
		a := w.NewArray(vals...)
		c.Call(w.helper("freeze"), js.Undefined, a)
		return a
	})
	io.Method("observe", 1, func(c *Call) js.Value {
		c.Need(1)
		o := ioh(c)
		el := c.ElementArg(0)
		for _, t := range o.targets {
			if t.el == el {
				return js.Undefined
			}
		}
		o.targets = append(o.targets, &intersectionTarget{el: el, lastRatio: -1})
		w.addIntersectionObserver(o)
		w.host.RequestRender()
		return js.Undefined
	})
	io.Method("unobserve", 1, func(c *Call) js.Value {
		c.Need(1)
		o := ioh(c)
		el := c.ElementArg(0)
		for i, t := range o.targets {
			if t.el == el {
				o.targets = slices.Delete(o.targets, i, i+1)
				break
			}
		}
		if len(o.targets) == 0 {
			w.removeIntersectionObserver(o)
		}
		return js.Undefined
	})
	io.Method("disconnect", 0, func(c *Call) js.Value {
		o := ioh(c)
		o.targets = nil
		w.removeIntersectionObserver(o)
		return js.Undefined
	})
	io.Method("takeRecords", 0, func(c *Call) js.Value {
		o := ioh(c)
		q := o.queued
		o.queued = nil
		return w.NewArray(q...)
	})
	ie := w.DefineClass("IntersectionObserverEntry", "", nil, 0)
	ieh := func(c *Call) *intersectionEntry { return HostAs[*intersectionEntry](c) }
	ie.Getter("target", func(c *Call) js.Value { return w.Wrap(ieh(c).el) })
	ie.Getter("time", func(c *Call) js.Value { return Num(ieh(c).time) })
	ie.Getter("rootBounds", func(c *Call) js.Value { return ieh(c).rootBounds })
	ie.Getter("boundingClientRect", func(c *Call) js.Value { return ieh(c).bounding })
	ie.Getter("intersectionRect", func(c *Call) js.Value { return ieh(c).inter })
	ie.Getter("isIntersecting", func(c *Call) js.Value { return Bool(ieh(c).isIntersecting) })
	ie.Getter("isVisible", func(c *Call) js.Value { return Bool(false) })
	ie.Getter("intersectionRatio", func(c *Call) js.Value { return Num(ieh(c).ratio) })
}

type intersectionEntry struct {
	el                          *dom.Node
	time                        float64
	rootBounds, bounding, inter js.Value
	isIntersecting              bool
	ratio                       float64
}

// ioRootRect returns the root intersection rectangle of o (client
// coordinates): the viewport for the implicit root, else the root's
// scrollport when it clips its overflow (expanded by scrollMargin when it
// is a scroll container, as Chromium does), or its border box; then
// expanded by rootMargin.
func (w *Window) ioRootRect(o *intersectionObserver) (geom.Rect, bool) {
	var r geom.Rect
	if o.root == nil {
		vw, vh := w.host.Viewport()
		r = geom.RectXYWH(0, 0, vw, vh)
	} else {
		rr, ok := w.clientRect(o.root)
		if !ok {
			return geom.Rect{}, false
		}
		r = rr
		if w.docWindow(o.root) == nil {
			if c, ok := w.layoutTree().OwnClip(o.root); ok {
				sx, sy := w.host.Scroll()
				r = c.Rect.Translate(-sx, -sy)
				if c.Scroll {
					r = expandMargin(r, o.scrollMargin)
				}
			}
		}
	}
	return expandMargin(r, o.rootMargin), true
}

// ioClip clips target (client coordinates) by the overflow clips on el's
// containing block chain below o's root, each scroll container's
// scrollport expanded by o's scrollMargin (step 3 of "compute the
// intersection"). ok is false when nothing of target is left.
func (w *Window) ioClip(o *intersectionObserver, el *dom.Node, target geom.Rect) (geom.Rect, bool) {
	if w.docWindow(el) != nil {
		return target, true
	}
	clips, _ := w.layoutTree().ClipChain(el, o.root)
	if len(clips) == 0 {
		return target, true
	}
	sx, sy := w.host.Scroll()
	r := target
	for _, c := range clips {
		cr := c.Rect.Translate(-sx, -sy)
		if c.Scroll {
			cr = expandMargin(cr, o.scrollMargin)
		}
		var ok bool
		if r, ok = intersectEdgeInclusive(r, cr, c.ClipX, c.ClipY); !ok {
			return geom.Rect{}, false
		}
	}
	return r, true
}

// expandMargin grows r by margins m (top right bottom left, px or
// percentages of r's size, see parseRootMargin).
func expandMargin(r geom.Rect, m [4]float64) geom.Rect {
	w, h := r.W(), r.H()
	r.Min.Y -= resolveMargin(m[0], h)
	r.Max.X += resolveMargin(m[1], w)
	r.Max.Y += resolveMargin(m[2], h)
	r.Min.X -= resolveMargin(m[3], w)
	return r
}

// intersectEdgeInclusive intersects a with b on the given axes; ok is
// false when they do not even touch (edge-adjacent rects intersect).
func intersectEdgeInclusive(a, b geom.Rect, x, y bool) (geom.Rect, bool) {
	if x {
		a.Min.X, a.Max.X = math.Max(a.Min.X, b.Min.X), math.Min(a.Max.X, b.Max.X)
	}
	if y {
		a.Min.Y, a.Max.Y = math.Max(a.Min.Y, b.Min.Y), math.Min(a.Max.Y, b.Max.Y)
	}
	return a, a.Max.X >= a.Min.X && a.Max.Y >= a.Min.Y
}

func sortFloats(a []float64) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// parseRootMargin parses 1-4 px/% lengths (top right bottom left).
// Percentages are encoded as values <= -1e12 (see resolveMargin).
func parseRootMargin(s string) ([4]float64, string, bool) {
	var vals []float64
	var texts []string
	for _, f := range splitFields(s) {
		switch {
		case len(f) > 2 && f[len(f)-2:] == "px":
			v, ok := parseHTMLFloat(f[:len(f)-2])
			if !ok {
				return [4]float64{}, "", false
			}
			vals = append(vals, v)
			texts = append(texts, formatJSNumber(v)+"px")
		case len(f) > 1 && f[len(f)-1] == '%':
			v, ok := parseHTMLFloat(f[:len(f)-1])
			if !ok {
				return [4]float64{}, "", false
			}
			vals = append(vals, -1e12-v) // percentage marker, see resolveMargin
			texts = append(texts, formatJSNumber(v)+"%")
		case f == "0":
			vals = append(vals, 0)
			texts = append(texts, "0px")
		default:
			return [4]float64{}, "", false
		}
	}
	if len(vals) == 0 {
		vals, texts = []float64{0}, []string{"0px"}
	}
	if len(vals) > 4 {
		return [4]float64{}, "", false
	}
	for len(vals) < 4 {
		switch len(vals) {
		case 1:
			vals, texts = append(vals, vals[0]), append(texts, texts[0])
		case 2:
			vals, texts = append(vals, vals[0]), append(texts, texts[0])
		case 3:
			vals, texts = append(vals, vals[1]), append(texts, texts[1])
		}
	}
	return [4]float64{vals[0], vals[1], vals[2], vals[3]}, texts[0] + " " + texts[1] + " " + texts[2] + " " + texts[3], true
}

func splitFields(s string) []string {
	var out []string
	start := -1
	for i := 0; i <= len(s); i++ {
		if i == len(s) || isHTMLSpace(s[i]) {
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	return out
}

func resolveMargin(v, size float64) float64 {
	if v <= -1e12 {
		return (-1e12 - v) / 100 * size
	}
	return v
}

// UpdateRenderingObservers runs the ResizeObserver and IntersectionObserver
// steps of "update the rendering". The engine calls it after layout and
// before painting each frame (it may call Host.Layout()).
func (w *Window) UpdateRenderingObservers() {
	defer w.guard("UpdateRenderingObservers", w.depth)
	if w.closed {
		return
	}
	w.EvaluateMediaQueries()
	w.runResizeObservers()
	w.runIntersectionObservers()
	w.PerformMicrotaskCheckpoint()
	w.updateRenderTiming() // paint timing, LCP, layout shifts (perf_render.go)
}

// HasRenderingObservers reports whether observers need frames.
func (w *Window) HasRenderingObservers() bool {
	for _, o := range w.rendering.resize {
		if len(o.targets) > 0 {
			return true
		}
	}
	for _, o := range w.rendering.intersection {
		if len(o.targets) > 0 {
			return true
		}
	}
	return false
}

func (w *Window) runResizeObservers() {
	for depth := 0; depth < 16; depth++ {
		delivered := false
		for _, o := range append([]*resizeObserver(nil), w.rendering.resize...) {
			var entries []js.Value
			for _, t := range o.targets {
				border, content, ok := w.boxSizes(t.el)
				if !ok {
					border, content = geom.Rect{}, geom.Rect{}
				}
				var cw, ch float64
				switch t.box {
				case "border-box":
					cw, ch = border.W(), border.H()
				case "device-pixel-content-box":
					cw, ch = math.Round(content.W()*w.dpr()), math.Round(content.H()*w.dpr())
				default:
					cw, ch = content.W(), content.H()
				}
				if t.inited && cw == t.lastW && ch == t.lastH {
					continue
				}
				t.inited, t.lastW, t.lastH = true, cw, ch
				cr := geom.RectXYWH(content.Min.X-border.Min.X, content.Min.Y-border.Min.Y, content.W(), content.H())
				e := &resizeEntry{
					el:              t.el,
					contentRect:     w.newDOMRect(cr, true),
					borderBoxSize:   w.resizeSize(border.W(), border.H()),
					contentBoxSize:  w.resizeSize(content.W(), content.H()),
					devicePixelSize: w.resizeSize(math.Round(content.W()*w.dpr()), math.Round(content.H()*w.dpr())),
				}
				entries = append(entries, w.rt.NewHostObject(w.classes["ResizeObserverEntry"].JS, e).Value())
			}
			if len(entries) == 0 {
				continue
			}
			delivered = true
			w.CallFunction(o.callback, o.obj.Value(), w.NewArray(entries...), o.obj.Value())
		}
		if !delivered {
			return
		}
	}
	// loop limit exceeded
	w.reportException(w.rt.NewError(js.GenericError, "ResizeObserver loop completed with undelivered notifications."))
}

func (w *Window) runIntersectionObservers() {
	now := w.nowMS()
	for _, o := range append([]*intersectionObserver(nil), w.rendering.intersection...) {
		var entries []js.Value
		for _, t := range o.targets {
			rootRect, ok := w.ioRootRect(o)
			if !ok {
				continue
			}
			target, ok := w.clientRect(t.el)
			inRoot := true
			if o.root != nil && !o.root.Contains(t.el) {
				inRoot = false
			}
			var inter geom.Rect
			isect := false
			if ok && inRoot && t.el.IsConnected() {
				inter, isect = w.ioClip(o, t.el, target)
				if isect {
					inter, isect = intersectEdgeInclusive(inter, rootRect, true, true)
				}
				if !isect {
					inter = geom.Rect{}
				}
			}
			ratio := 0.0
			if isect {
				ta := target.W() * target.H()
				if ta > 0 {
					ratio = inter.W() * inter.H() / ta
				} else {
					ratio = 1
				}
			}
			idx := -1
			for i, th := range o.thresholds {
				if ratio >= th && (th > 0 || isect) {
					idx = i
				}
			}
			prevIdx := -1
			if t.inited {
				for i, th := range o.thresholds {
					if t.lastRatio >= th && (th > 0 || t.lastInter) {
						prevIdx = i
					}
				}
			}
			if t.inited && idx == prevIdx && isect == t.lastInter {
				continue
			}
			t.inited, t.lastRatio, t.lastInter = true, ratio, isect
			e := &intersectionEntry{
				el: t.el, time: now, rootBounds: w.newDOMRect(rootRect, true),
				bounding: w.newDOMRect(target, true), inter: w.newDOMRect(inter, true),
				isIntersecting: isect, ratio: ratio,
			}
			entries = append(entries, w.rt.NewHostObject(w.classes["IntersectionObserverEntry"].JS, e).Value())
		}
		o.queued = append(o.queued, entries...)
		if len(o.queued) == 0 {
			continue
		}
		q := o.queued
		o.queued = nil
		w.CallFunction(o.callback, o.obj.Value(), w.NewArray(q...), o.obj.Value())
	}
}
