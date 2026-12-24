package webapi

// Performance core: the Performance interface, PerformanceEntry,
// PerformanceMark and PerformanceMeasure (User Timing Level 3). Navigation
// and resource timing, PerformanceObserver and the legacy
// performance.timing / performance.navigation objects live in
// perf_timeline.go; the network timing collector in perf_net.go.

import (
	"math"
	"sort"

	"browser/js"
)

// perfEntry is one PerformanceEntry.
type perfEntry struct {
	name, typ       string
	start, duration float64
	detail          js.Value
	res             *resTiming // resource and navigation entries
	obj             *js.Object // cached wrapper (entries keep their identity)
	x               any        // type-specific data (perf_render.go)
}

// perfState is the per-window performance timeline.
type perfState struct {
	marks, measures []*perfEntry // user timing buffers
	userDropped     int

	res            []*perfEntry // resource timing buffer
	resLimit       int
	resSecondary   []*perfEntry
	resFullPending bool
	resDropped     int

	nav     *perfEntry // the navigation timing entry
	navT    navMilestones
	navHost NavigationTiming // engine data (NavigationTimingHost)

	observers []*perfObserver
	poQueued  bool

	target              *Target
	timingObj, navObj   *js.Object
	supportedTypesValue js.Value
	confidence          *js.Object

	rend    perfRender      // paint, LCP, layout shift, long task, event timing (perf_render.go)
	memInfo memoryInfoCache // per-window performance.memory cache (memoryinfo.go)
}

const (
	maxUserTimingEntries = 50000 // per buffer (marks, measures)
	defaultResourceLimit = 250
	maxResourceLimit     = 100000
	maxResSecondary      = 1000
	maxObserverBuffer    = 10000
	maxPerfObservers     = 1000
)

// perfClassFor maps an entry type to its interface.
func (w *Window) perfEntryObject(e *perfEntry) js.Value {
	if e.obj != nil {
		return e.obj.Value()
	}
	cl := w.classes["PerformanceEntry"]
	switch e.typ {
	case "mark":
		cl = w.classes["PerformanceMark"]
	case "measure":
		cl = w.classes["PerformanceMeasure"]
	case "resource":
		cl = w.classes["PerformanceResourceTiming"]
	case "navigation":
		cl = w.classes["PerformanceNavigationTiming"]
	default:
		if rc := w.renderEntryClass(e.typ); rc != nil {
			cl = rc
		}
	}
	e.obj = w.rt.NewHostObject(cl.JS, e)
	return e.obj.Value()
}

// entryDuration is the entry's duration (live for the navigation entry).
func (w *Window) entryDuration(e *perfEntry) float64 {
	if e.typ == "navigation" {
		if w.perf.navT.loadEndSet {
			return w.perf.navT.loadEnd
		}
		return 0
	}
	return e.duration
}

// sortEntries sorts by startTime, keeping the buffer order for ties.
func sortEntries(es []*perfEntry) {
	sort.SliceStable(es, func(i, j int) bool { return es[i].start < es[j].start })
}

// allEntries implements "filter buffer map by name and type" over every
// buffer (resource, navigation, marks, measures), in chronological order.
func (w *Window) allEntries(match func(e *perfEntry) bool) []*perfEntry {
	ps := &w.perf
	var out []*perfEntry
	add := func(list []*perfEntry) {
		for _, e := range list {
			if match == nil || match(e) {
				out = append(out, e)
			}
		}
	}
	add(ps.res)
	if ps.nav != nil {
		add([]*perfEntry{ps.nav})
	}
	add(ps.marks)
	add(ps.measures)
	add(w.timelineRenderEntries())
	sortEntries(out)
	return out
}

func (w *Window) entryArray(es []*perfEntry) js.Value {
	vals := make([]js.Value, len(es))
	for i, e := range es {
		vals[i] = w.perfEntryObject(e)
	}
	return w.NewArray(vals...)
}

func (w *Window) installPerformance(win *Class) {
	ps := &w.perf
	ps.resLimit = defaultResourceLimit

	pe := w.DefineClass("PerformanceEntry", "", nil, 0)
	eh := func(c *Call) *perfEntry { return HostAs[*perfEntry](c) }
	pe.Getter("name", func(c *Call) js.Value { return Str(eh(c).name) })
	pe.Getter("entryType", func(c *Call) js.Value { return Str(eh(c).typ) })
	pe.Getter("startTime", func(c *Call) js.Value { return Num(eh(c).start) })
	pe.Getter("duration", func(c *Call) js.Value { return Num(w.entryDuration(eh(c))) })
	pe.Getter("navigationId", func(c *Call) js.Value { eh(c); return Int(1) })
	pe.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(eh(c)).Value() })

	pm := w.DefineClass("PerformanceMark", "PerformanceEntry", func(c *Call) js.Value {
		c.Need(1)
		e := w.makeMark(c)
		c.This.Object().SetHost(e)
		e.obj = c.This.Object()
		return js.Undefined
	}, 1)
	pm.Getter("detail", func(c *Call) js.Value { return eh(c).detail })
	pms := w.DefineClass("PerformanceMeasure", "PerformanceEntry", nil, 0)
	pms.Getter("detail", func(c *Call) js.Value { return eh(c).detail })

	p := w.DefineClass("Performance", "EventTarget", nil, 0)
	p.Method("now", 0, func(c *Call) js.Value { return Num(w.nowMS()) })
	p.Getter("timeOrigin", func(c *Call) js.Value { return Num(w.timeOriginMS()) })
	if w.wk == nil {
		w.installMemoryInfo(p)
	}
	p.Method("mark", 1, func(c *Call) js.Value {
		c.Need(1)
		e := w.makeMark(c)
		w.queuePerfEntry(e)
		if len(ps.marks) < maxUserTimingEntries {
			ps.marks = append(ps.marks, e)
		} else {
			ps.userDropped++
		}
		return w.perfEntryObject(e)
	})
	p.Method("measure", 1, func(c *Call) js.Value {
		c.Need(1)
		e := w.makeMeasure(c)
		w.queuePerfEntry(e)
		if len(ps.measures) < maxUserTimingEntries {
			ps.measures = append(ps.measures, e)
		} else {
			ps.userDropped++
		}
		return w.perfEntryObject(e)
	})
	p.Method("getEntries", 0, func(c *Call) js.Value { return w.entryArray(w.allEntries(nil)) })
	p.Method("getEntriesByType", 1, func(c *Call) js.Value {
		c.Need(1)
		t := c.Str(0)
		return w.entryArray(w.allEntries(func(e *perfEntry) bool { return e.typ == t }))
	})
	p.Method("getEntriesByName", 1, func(c *Call) js.Value {
		c.Need(1)
		n := c.Str(0)
		hasT := c.Has(1)
		t := ""
		if hasT {
			t = c.Str(1)
		}
		return w.entryArray(w.allEntries(func(e *perfEntry) bool { return e.name == n && (!hasT || e.typ == t) }))
	})
	clear := func(list *[]*perfEntry) Fn {
		return func(c *Call) js.Value {
			hasName := c.Has(0)
			name := ""
			if hasName {
				name = c.Str(0)
			}
			out := (*list)[:0]
			for _, e := range *list {
				if !hasName || e.name == name {
					continue
				}
				out = append(out, e)
			}
			for i := len(out); i < len(*list); i++ {
				(*list)[i] = nil
			}
			*list = out
			return js.Undefined
		}
	}
	p.Method("clearMarks", 0, clear(&ps.marks))
	p.Method("clearMeasures", 0, clear(&ps.measures))
	p.Handlers("resourcetimingbufferfull")
	t := &Target{}
	w.performanceObj = w.rt.NewHostObject(p.JS, t)
	t.obj = w.performanceObj
	ps.target = t
	win.Replaceable("performance", func(c *Call) js.Value { return w.performanceObj.Value() })
	w.installPerfCommon() // resource timing, PerformanceObserver (perf_timeline.go)
	// windows only: navigation timing, timing, navigation (installPerfTimeline)
}

// timeOriginMS is performance.timeOrigin (ms since the Unix epoch).
func (w *Window) timeOriginMS() float64 {
	return floorResolutionMSRes(float64(w.timeOrigin.UnixNano())/1e6, w.timeResolution()) // timeclamp.go
}

// entryJSON is the [Default] toJSON of an entry (including the resource
// and navigation timing attributes).
func (w *Window) entryJSON(e *perfEntry) *js.Object {
	o := w.PlainObject("name", e.name, "entryType", e.typ, "startTime", e.start,
		"duration", w.entryDuration(e), "navigationId", 1)
	if e.res != nil {
		w.resourceJSON(o, e)
	}
	if e.x != nil {
		w.renderEntryJSON(o, e)
	}
	return o
}

// optDict converts a WebIDL dictionary argument: nil for undefined/null,
// TypeError for other non-objects.
func (c *Call) optDict(i int, what string) *js.Object {
	v := c.Arg(i)
	if v.IsNullish() {
		return nil
	}
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value is not of type '%s'.", what)
	}
	return o
}

// highResTime converts a DOMHighResTimeStamp (restricted double).
func (c *Call) highResTime(v js.Value, member, dict string) float64 {
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to read the '%s' property from '%s': The provided double value is non-finite.", member, dict)
	}
	return f
}

// makeMark implements the PerformanceMark constructor steps (shared by
// performance.mark).
func (w *Window) makeMark(c *Call) *perfEntry {
	name := c.Str(0)
	if timingAttrIndex(name) >= 0 {
		c.DOMError("SyntaxError", "'"+name+"' is part of the PerformanceTiming interface, and cannot be used as a mark name.")
	}
	e := &perfEntry{name: name, typ: "mark", start: w.nowMS(), detail: js.Null}
	o := c.optDict(1, "PerformanceMarkOptions")
	if o == nil {
		return e
	}
	detail := c.Get(o, "detail")
	if v := c.Get(o, "startTime"); !v.IsUndefined() {
		e.start = c.highResTime(v, "startTime", "PerformanceMarkOptions")
		if e.start < 0 {
			c.TypeError("'%s' cannot have a negative start time.", name)
		}
	}
	if !detail.IsUndefined() {
		s, err := w.serialize(detail)
		c.Check(err)
		e.detail = w.deserialize(s)
	}
	return e
}

// markRef is a (DOMString or DOMHighResTimeStamp) value.
type markRef struct {
	set   bool
	isNum bool
	num   float64
	str   string
}

func (c *Call) markRefOf(v js.Value, member string) markRef {
	if v.IsUndefined() {
		return markRef{}
	}
	if v.IsNumber() {
		return markRef{set: true, isNum: true, num: c.highResTime(v, member, "PerformanceMeasureOptions")}
	}
	return markRef{set: true, str: c.W.toStr(v)}
}

// makeMeasure implements performance.measure (User Timing L3).
func (w *Window) makeMeasure(c *Call) *perfEntry {
	name := c.Str(0)
	arg := c.Arg(1)
	isOpts := arg.IsNull() || arg.IsObject()
	var start, end markRef
	var duration float64
	hasDuration := false
	detail := js.Undefined
	if o := arg.Object(); isOpts && o != nil {
		detail = c.Get(o, "detail")
		if v := c.Get(o, "duration"); !v.IsUndefined() {
			duration = c.highResTime(v, "duration", "PerformanceMeasureOptions")
			hasDuration = true
		}
		end = c.markRefOf(c.Get(o, "end"), "end")
		start = c.markRefOf(c.Get(o, "start"), "start")
	}
	endMark := ""
	hasEndMark := c.Has(2)
	if hasEndMark {
		endMark = c.Str(2)
	}
	nonEmpty := isOpts && (start.set || end.set || hasDuration || !detail.IsUndefined())
	if nonEmpty {
		if hasEndMark {
			c.TypeError("If a non-empty PerformanceMeasureOptions object was passed, |end_mark| must not be passed.")
		}
		if !start.set && !end.set {
			c.TypeError("If a non-empty PerformanceMeasureOptions object was passed, at least one of its 'start' or 'end' properties must be present.")
		}
		if start.set && end.set && hasDuration {
			c.TypeError("If a non-empty PerformanceMeasureOptions object was passed, it must not have all of its 'start', 'duration', and 'end' properties defined")
		}
	}
	var endTime, startTime float64
	switch {
	case hasEndMark:
		endTime = w.markTime(c, name, markRef{set: true, str: endMark})
	case end.set:
		endTime = w.markTime(c, name, end)
	case start.set && hasDuration:
		endTime = w.markTime(c, name, start) + duration
	default:
		endTime = w.nowMS()
	}
	switch {
	case start.set:
		startTime = w.markTime(c, name, start)
	case hasDuration && end.set:
		startTime = endTime - duration
	case !isOpts && !arg.IsUndefined():
		startTime = w.markTime(c, name, markRef{set: true, str: w.toStr(arg)})
	}
	e := &perfEntry{name: name, typ: "measure", start: startTime, duration: endTime - startTime, detail: js.Null}
	if nonEmpty && !detail.IsUndefined() {
		s, err := w.serialize(detail)
		c.Check(err)
		e.detail = w.deserialize(s)
	}
	return e
}

// markTime implements "convert a mark to a timestamp".
func (w *Window) markTime(c *Call, measure string, m markRef) float64 {
	if m.isNum {
		if m.num < 0 {
			c.TypeError("'%s' cannot have a negative time stamp.", measure)
		}
		return m.num
	}
	if timingAttrIndex(m.str) >= 0 {
		return w.nameTime(c, m.str)
	}
	ps := &w.perf
	for i := len(ps.marks) - 1; i >= 0; i-- {
		if ps.marks[i].name == m.str {
			return ps.marks[i].start
		}
	}
	c.DOMError("SyntaxError", "The mark '"+m.str+"' does not exist.")
	return 0
}

// nameTime implements "convert a name to a timestamp" for PerformanceTiming
// attribute names (integer milliseconds, as the legacy interface).
func (w *Window) nameTime(c *Call, name string) float64 {
	if name == "navigationStart" {
		return 0
	}
	v := w.legacyEpoch(name)
	if v == 0 {
		c.DOMError("InvalidAccessError", "'"+name+"' is empty: either the event hasn't happened yet, or it would provide cross-origin timing information.")
	}
	return v - w.legacyEpoch("navigationStart")
}
