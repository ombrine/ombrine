package webapi

// Rendering and responsiveness entries of the performance timeline
// (windows only): paint (first-paint, first-contentful-paint; Paint
// Timing), largest-contentful-paint, layout-shift, longtask, event and
// first-input (Event Timing).
//
// Paint, LCP and layout shifts are observed from the rendering step: the
// engine calls UpdateRenderingObservers after layout and right before it
// paints, so a "render walk" there sees exactly what the frame shows.
// Walks are bounded (boxes per walk, walks per document, throttled while
// nothing changes) so a long-lived or huge page pays a fixed cost:
//
//   - first-paint / first-contentful-paint: the first walk that finds
//     contentful content in the viewport (non-blank text, a decoded image,
//     svg, canvas, video); first-paint is reported at the same time
//     (backgrounds alone are not detected).
//   - largest-contentful-paint: a new candidate each time a larger text
//     block (union of an element's text runs) or decoded image becomes
//     visible; candidates stop after the first discrete input or scroll.
//   - layout-shift: elements with content whose layout position (offset
//     chain: transforms and scrolling excluded, as in Chromium) moves by 3px
//     or more between walks; score = impact fraction (union of old and new
//     rects in the viewport) x distance fraction.
//   - longtask: a JS entry (script, callback, task) from the event loop
//     that ran 50 ms or more, including its microtask checkpoint.
//   - event / first-input: trusted input events; duration is the time from
//     the event's timestamp to the end of its dispatch, rounded to 8 ms
//     (the next paint is not awaited).

import (
	"math"
	"sort"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/internal/geom"
	"browser/js"
	"browser/layout"
)

const (
	renderWalkBoxes      = 20000 // boxes visited per render walk
	renderWalkMax        = 300   // render walks per document
	renderWalkIdle       = 250 * time.Millisecond
	renderWalkMinGap     = 50 * time.Millisecond
	renderIdleWindow     = 30 * time.Second // time-throttled walks only this long
	renderTrackedNodes   = 3000             // layout-shift position tracking
	renderTextNodes      = 1000             // text runs measured per walk (LCP)
	perfRenderBufferSize = 150              // LCP, layout-shift, event buffers
	longTaskBufferSize   = 200
	longTaskThreshold    = 50 * time.Millisecond
	eventMinThreshold    = 16
	eventDefaultThresh   = 104
)

// renderEntryTypes are the entry types of this file, available in
// windows only.
var renderEntryTypes = []string{"event", "first-input", "largest-contentful-paint", "layout-shift", "longtask", "paint"}

// perfRender is the per-window state of this file.
type perfRender struct {
	on bool // a window (workers have no rendering)

	paint     []*perfEntry
	fcp       bool
	lcp       []*perfEntry
	lcpSize   float64
	lcpDone   bool
	shifts    []*perfEntry
	pos       map[*dom.Node]geom.Rect // layout rects at the previous walk
	walks     int
	lastVer   uint64
	lastWalk  time.Time
	lastInput float64 // ms; 0 = none
	events    []*perfEntry
	first     *perfEntry
	longtasks []*perfEntry
	interID   int

	entryStart time.Time // start of the current outermost JS entry
}

// lcpInfo, shiftInfo, longTaskInfo and eventInfo are perfEntry.x values.
type lcpInfo struct {
	renderTime, loadTime, size float64
	id, url                    string
	el                         *dom.Node
}

type shiftSource struct {
	node      *dom.Node
	prev, cur geom.Rect
}

type shiftInfo struct {
	value         float64
	recentInput   bool
	lastInputTime float64
	sources       []shiftSource
}

type longTaskInfo struct{}

type eventInfo struct {
	procStart, procEnd float64
	cancelable         bool
	target             *dom.Node
	interactionID      int
}

// supportedTypes is PerformanceObserver.supportedEntryTypes of this
// global, sorted (as Chromium).
func (w *Window) supportedTypes() []string {
	out := []string{"mark", "measure", "resource"}
	if w.perf.rend.on {
		out = append(out, "navigation")
		out = append(out, renderEntryTypes...)
	}
	sort.Strings(out)
	return out
}

func (w *Window) entryTypeSupported(t string) bool {
	for _, s := range w.supportedTypes() {
		if s == t {
			return true
		}
	}
	return false
}

// renderBuffer returns the buffered entries of a type of this file that
// are not available from performance.getEntries (observe({buffered})).
func (w *Window) renderBuffer(typ string) []*perfEntry {
	r := &w.perf.rend
	switch typ {
	case "largest-contentful-paint":
		return r.lcp
	case "layout-shift":
		return r.shifts
	case "longtask":
		return r.longtasks
	case "event":
		return r.events
	}
	return nil
}

// timelineEntries are the entries of this file in performance.getEntries.
func (w *Window) timelineRenderEntries() []*perfEntry {
	r := &w.perf.rend
	out := r.paint
	if r.first != nil {
		out = append(out[:len(out):len(out)], r.first)
	}
	return out
}

func appendBounded(list []*perfEntry, e *perfEntry, max int) []*perfEntry {
	if len(list) >= max {
		return list
	}
	return append(list, e)
}

// installPerfRender defines the entry interfaces (windows only).
func (w *Window) installPerfRender() {
	w.perf.rend.on = true
	eh := func(c *Call) *perfEntry { return HostAs[*perfEntry](c) }
	w.DefineClass("PerformancePaintTiming", "PerformanceEntry", nil, 0)

	lcp := w.DefineClass("LargestContentfulPaint", "PerformanceEntry", nil, 0)
	lh := func(c *Call) *lcpInfo {
		if x, ok := eh(c).x.(*lcpInfo); ok {
			return x
		}
		c.TypeError("Illegal invocation")
		return nil
	}
	lcp.Getter("renderTime", func(c *Call) js.Value { return Num(lh(c).renderTime) })
	lcp.Getter("loadTime", func(c *Call) js.Value { return Num(lh(c).loadTime) })
	lcp.Getter("size", func(c *Call) js.Value { return Num(lh(c).size) })
	lcp.Getter("id", func(c *Call) js.Value { return Str(lh(c).id) })
	lcp.Getter("url", func(c *Call) js.Value { return Str(lh(c).url) })
	lcp.Getter("element", func(c *Call) js.Value { return w.connectedNode(lh(c).el) })
	lcp.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(eh(c)).Value() })

	attr := w.DefineClass("LayoutShiftAttribution", "", nil, 0)
	ah := func(c *Call) *shiftSource { return HostAs[*shiftSource](c) }
	attr.Getter("node", func(c *Call) js.Value { return w.connectedNode(ah(c).node) })
	attr.Getter("previousRect", func(c *Call) js.Value { return w.readOnlyRect(ah(c).prev) })
	attr.Getter("currentRect", func(c *Call) js.Value { return w.readOnlyRect(ah(c).cur) })
	attr.Method("toJSON", 0, func(c *Call) js.Value {
		s := ah(c)
		return w.PlainObject("node", w.connectedNode(s.node), "previousRect", w.readOnlyRect(s.prev),
			"currentRect", w.readOnlyRect(s.cur)).Value()
	})
	ls := w.DefineClass("LayoutShift", "PerformanceEntry", nil, 0)
	sh := func(c *Call) *shiftInfo {
		if x, ok := eh(c).x.(*shiftInfo); ok {
			return x
		}
		c.TypeError("Illegal invocation")
		return nil
	}
	ls.Getter("value", func(c *Call) js.Value { return Num(sh(c).value) })
	ls.Getter("hadRecentInput", func(c *Call) js.Value { return Bool(sh(c).recentInput) })
	ls.Getter("lastInputTime", func(c *Call) js.Value { return Num(sh(c).lastInputTime) })
	ls.Getter("sources", func(c *Call) js.Value { return w.shiftSources(sh(c)) })
	ls.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(eh(c)).Value() })

	ta := w.DefineClass("TaskAttributionTiming", "PerformanceEntry", nil, 0)
	for _, k := range []string{"containerType", "containerSrc", "containerId", "containerName"} {
		k := k
		ta.Getter(k, func(c *Call) js.Value {
			if k == "containerType" {
				return Str("window")
			}
			return Str("")
		})
	}
	ta.Method("toJSON", 0, func(c *Call) js.Value {
		return w.PlainObject("name", "unknown", "entryType", "taskattribution", "startTime", 0, "duration", 0,
			"containerType", "window", "containerSrc", "", "containerId", "", "containerName", "").Value()
	})
	lt := w.DefineClass("PerformanceLongTaskTiming", "PerformanceEntry", nil, 0)
	lt.Getter("attribution", func(c *Call) js.Value {
		e := eh(c)
		if _, ok := e.x.(*longTaskInfo); !ok {
			c.TypeError("Illegal invocation")
		}
		a := w.rt.NewHostObject(ta.JS, &perfEntry{name: "unknown", typ: "taskattribution", detail: js.Null})
		arr := w.NewArray(a.Value())
		w.callHelper("freeze", arr)
		return arr
	})
	lt.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(eh(c)).Value() })

	et := w.DefineClass("PerformanceEventTiming", "PerformanceEntry", nil, 0)
	evh := func(c *Call) *eventInfo {
		if x, ok := eh(c).x.(*eventInfo); ok {
			return x
		}
		c.TypeError("Illegal invocation")
		return nil
	}
	et.Getter("processingStart", func(c *Call) js.Value { return Num(evh(c).procStart) })
	et.Getter("processingEnd", func(c *Call) js.Value { return Num(evh(c).procEnd) })
	et.Getter("cancelable", func(c *Call) js.Value { return Bool(evh(c).cancelable) })
	et.Getter("target", func(c *Call) js.Value { return w.connectedNode(evh(c).target) })
	et.Getter("interactionId", func(c *Call) js.Value { return Int(evh(c).interactionID) })
	et.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(eh(c)).Value() })
	if p := w.classes["Performance"]; p != nil {
		p.Getter("interactionCount", func(c *Call) js.Value { return Int(w.perf.rend.interID) })
	}
}

// renderEntryClass returns the interface of an entry of this file.
func (w *Window) renderEntryClass(typ string) *Class {
	switch typ {
	case "paint":
		return w.classes["PerformancePaintTiming"]
	case "largest-contentful-paint":
		return w.classes["LargestContentfulPaint"]
	case "layout-shift":
		return w.classes["LayoutShift"]
	case "longtask":
		return w.classes["PerformanceLongTaskTiming"]
	case "event", "first-input":
		return w.classes["PerformanceEventTiming"]
	}
	return nil
}

// renderEntryJSON adds the type-specific members to an entry's toJSON.
func (w *Window) renderEntryJSON(o *js.Object, e *perfEntry) {
	set := func(k string, v any) { o.DefineDataProperty(k, w.ToJS(v), true, true, true) }
	switch x := e.x.(type) {
	case *lcpInfo:
		set("size", x.size)
		set("renderTime", x.renderTime)
		set("loadTime", x.loadTime)
		set("id", x.id)
		set("url", x.url)
		o.DefineDataProperty("element", w.connectedNode(x.el), true, true, true)
	case *shiftInfo:
		set("value", x.value)
		set("hadRecentInput", x.recentInput)
		set("lastInputTime", x.lastInputTime)
		o.DefineDataProperty("sources", w.shiftSources(x), true, true, true)
	case *eventInfo:
		set("processingStart", x.procStart)
		set("processingEnd", x.procEnd)
		set("cancelable", x.cancelable)
		set("interactionId", x.interactionID)
	}
}

func (w *Window) connectedNode(n *dom.Node) js.Value {
	if n == nil || w.doc == nil || n.Root() != &w.doc.Node {
		return js.Null
	}
	return w.Wrap(n)
}

func (w *Window) readOnlyRect(r geom.Rect) js.Value {
	cl := w.classes["DOMRectReadOnly"]
	if cl == nil {
		return js.Null
	}
	return w.rt.NewHostObject(cl.JS, &rectHost{r.Min.X, r.Min.Y, r.W(), r.H()}).Value()
}

func (w *Window) shiftSources(x *shiftInfo) js.Value {
	cl := w.classes["LayoutShiftAttribution"]
	vals := make([]js.Value, 0, len(x.sources))
	for i := range x.sources {
		vals = append(vals, w.rt.NewHostObject(cl.JS, &x.sources[i]).Value())
	}
	arr := w.NewArray(vals...)
	w.callHelper("freeze", arr)
	return arr
}

// addRenderEntry buffers and queues an entry of this file.
func (w *Window) addRenderEntry(e *perfEntry) {
	r := &w.perf.rend
	switch e.typ {
	case "paint":
		r.paint = appendBounded(r.paint, e, 2)
	case "largest-contentful-paint":
		r.lcp = appendBounded(r.lcp, e, perfRenderBufferSize)
	case "layout-shift":
		r.shifts = appendBounded(r.shifts, e, perfRenderBufferSize)
	case "longtask":
		r.longtasks = appendBounded(r.longtasks, e, longTaskBufferSize)
	case "event":
		if e.duration >= eventDefaultThresh {
			r.events = appendBounded(r.events, e, perfRenderBufferSize)
		}
	}
	w.queuePerfEntry(e)
}

// ---------------------------------------------------------------------------
// long tasks (enter/exit of the outermost JS entry)

// noteEntryStart is called when the JS entry depth goes from 0 to 1.
func (w *Window) noteEntryStart() {
	if w.perf.rend.on {
		w.perf.rend.entryStart = w.host.Now()
	}
}

// noteEntryEnd is called when the outermost JS entry (with its microtask
// checkpoint) has finished.
func (w *Window) noteEntryEnd() {
	r := &w.perf.rend
	if !r.on || r.entryStart.IsZero() {
		return
	}
	start := r.entryStart
	r.entryStart = time.Time{}
	end := w.host.Now()
	if end.Sub(start) < longTaskThreshold || w.closed {
		return
	}
	s := w.clampMS(msSince(start, w.timeOrigin)) // timeclamp.go
	w.addRenderEntry(&perfEntry{name: "self", typ: "longtask", start: s, duration: math.Round(w.clampMS(msSince(end, w.timeOrigin)) - s),
		detail: js.Null, x: &longTaskInfo{}})
}

// ---------------------------------------------------------------------------
// event timing

// eventTimingTypes are the event types Event Timing reports.
var eventTimingTypes = map[string]bool{
	"auxclick": true, "click": true, "contextmenu": true, "dblclick": true, "mousedown": true, "mouseenter": true,
	"mouseleave": true, "mouseout": true, "mouseover": true, "mouseup": true, "pointerover": true, "pointerenter": true,
	"pointerdown": true, "pointerup": true, "pointercancel": true, "pointerout": true, "pointerleave": true,
	"gotpointercapture": true, "lostpointercapture": true, "touchstart": true, "touchend": true, "touchcancel": true,
	"keydown": true, "keypress": true, "keyup": true, "beforeinput": true, "input": true, "compositionstart": true,
	"compositionupdate": true, "compositionend": true, "dragstart": true, "dragend": true, "dragenter": true,
	"dragleave": true, "dragover": true, "drop": true,
}

// eventTimingStart returns the processing start of a trusted event
// dispatch, or -1 when the event is not timed.
func (w *Window) eventTimingStart(ev *dom.Event) float64 {
	if !w.perf.rend.on {
		return -1
	}
	if ev.Type == "wheel" {
		w.perf.rend.lcpDone = true // LCP candidates stop at the first scroll
	}
	if !eventTimingTypes[ev.Type] {
		return -1
	}
	return w.nowMS()
}

// eventTimingEnd records the event timing entries of a dispatch.
func (w *Window) eventTimingEnd(ev *dom.Event, target *dom.Node, procStart float64) {
	if procStart < 0 || w.closed {
		return
	}
	r := &w.perf.rend
	end := w.nowMS()
	start := ev.TimeStamp
	if start <= 0 || start > procStart {
		start = procStart
	}
	dur := math.Round((end-start)/8) * 8
	discrete := false
	switch ev.Type {
	case "pointerdown", "mousedown", "keydown", "click", "pointerup", "mouseup", "keyup", "keypress":
		discrete = true
	}
	if discrete || ev.Type == "wheel" {
		r.lastInput = procStart
		r.lcpDone = true // LCP candidates stop at the first input
	}
	id := 0
	switch ev.Type {
	case "pointerdown", "keydown":
		r.interID++
		id = r.interID
	case "pointerup", "click", "keyup", "keypress", "mouseup", "mousedown":
		id = r.interID
	}
	mk := func(typ string) *perfEntry {
		return &perfEntry{name: ev.Type, typ: typ, start: start, duration: dur, detail: js.Null,
			x: &eventInfo{procStart: procStart, procEnd: end, cancelable: ev.Cancelable, target: target, interactionID: id}}
	}
	if r.first == nil && (ev.Type == "pointerdown" || ev.Type == "mousedown" || ev.Type == "keydown" || ev.Type == "click") {
		r.first = mk("first-input")
		w.queuePerfEntry(r.first)
	}
	w.addRenderEntry(mk("event"))
}

// ---------------------------------------------------------------------------
// render walks: paint timing, LCP, layout shifts

// updateRenderTiming runs before each paint (UpdateRenderingObservers).
func (w *Window) updateRenderTiming() {
	r := &w.perf.rend
	if !r.on || w.doc == nil || r.walks >= renderWalkMax {
		return
	}
	now := w.host.Now()
	ver := w.doc.Version
	if r.fcp && now.Sub(r.lastWalk) < renderWalkMinGap {
		return // after first contentful paint at most one walk per 50 ms
	}
	if r.walks > 0 && ver == r.lastVer {
		// nothing in the DOM changed: images may still load and move
		// content, so look again from time to time early on
		if now.Sub(r.lastWalk) < renderWalkIdle || now.Sub(w.timeOrigin) > renderIdleWindow {
			return
		}
	}
	t := w.host.Layout()
	if t == nil || t.Root == nil {
		return
	}
	r.walks++
	r.lastVer, r.lastWalk = ver, now
	w.renderWalk(t)
	if r.walks >= renderWalkMax {
		r.pos = nil // walks are over: drop the tracked nodes
	}
}

type lcpCand struct {
	el   *dom.Node
	size float64
	url  string
}

// textBlock is an element box (not an inline box) holding text runs.
type textBlock struct {
	el    *dom.Node
	texts []*dom.Node
	vis   float64 // visible border-box area: an upper bound of the text area
}

func (w *Window) renderWalk(t *layout.Tree) {
	r := &w.perf.rend
	vw, vh := w.host.Viewport()
	sx, sy := w.host.Scroll()
	view := geom.RectXYWH(sx, sy, vw, vh)
	if vw <= 0 || vh <= 0 {
		return
	}
	needLCP := !r.lcpDone
	contentful := false
	var best lcpCand
	var blocks []*textBlock
	blockOf := map[*dom.Node]*textBlock{}
	tracked := make([]*dom.Node, 0, 64)
	seenTrack := map[*dom.Node]bool{}
	track := func(n *dom.Node) {
		if n != nil && !seenTrack[n] && len(tracked) < renderTrackedNodes {
			seenTrack[n] = true
			tracked = append(tracked, n)
		}
	}
	visited := 0
	var walk func(b *layout.Box, container *dom.Node, depth int)
	walk = func(b *layout.Box, container *dom.Node, depth int) {
		if visited >= renderWalkBoxes || depth > 512 {
			return
		}
		visited++
		if b.Style != nil && b.Style.Opacity == 0 {
			return
		}
		visible := b.Style == nil || b.Style.Visibility == css.VisibilityVisible
		if n := b.Node; n != nil {
			switch {
			case n.Type == dom.TextNode:
				if visible && container != nil && strings.TrimSpace(n.Data) != "" {
					tb := blockOf[container]
					if tb == nil {
						tb = &textBlock{el: container, vis: -1}
						blockOf[container] = tb
						blocks = append(blocks, tb)
						track(container)
					}
					if len(tb.texts) < 200 {
						tb.texts = append(tb.texts, n)
					}
				}
			case n.Type == dom.ElementNode:
				if b.Style != nil && !b.Style.Display.IsInlineFlow() {
					container = n
				}
				if visible && w.contentfulElement(n) {
					track(n)
					if bb, ok := t.BorderBox(n); ok {
						vis := bb.Intersect(view)
						if !vis.Empty() {
							contentful = true
							if a := vis.W() * vis.H(); needLCP && a > best.size && n.IsHTMLElement("img") {
								best = lcpCand{el: n, size: a, url: n.ResolveURLAttr("src")}
							}
						}
					}
				}
			}
		}
		for _, k := range b.Kids {
			walk(k, container, depth+1)
		}
	}
	walk(t.Root, nil, 0)
	for _, tb := range blocks {
		tb.vis = 0
		if bb, ok := t.BorderBox(tb.el); ok {
			if v := bb.Intersect(view); !v.Empty() {
				tb.vis = v.W() * v.H()
				contentful = true
			}
		}
	}
	if !contentful {
		return
	}
	nowMS := w.nowMS()
	if !r.fcp {
		r.fcp = true
		w.addRenderEntry(&perfEntry{name: "first-paint", typ: "paint", start: nowMS, detail: js.Null})
		w.addRenderEntry(&perfEntry{name: "first-contentful-paint", typ: "paint", start: nowMS, detail: js.Null})
	}
	if needLCP {
		// exact text areas (union of the visible text runs) only for the
		// blocks that could beat the best candidate, largest first
		sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].vis > blocks[j].vis })
		budget := renderTextNodes
		for _, tb := range blocks {
			if tb.vis <= best.size || budget <= 0 {
				break
			}
			var u geom.Rect
			for _, tn := range tb.texts {
				if budget--; budget < 0 {
					break
				}
				for _, rc := range t.ClientRects(tn) {
					if v := rc.Intersect(view); !v.Empty() {
						if u.Empty() {
							u = v
						} else {
							u = u.Union(v)
						}
					}
				}
			}
			if a := u.W() * u.H(); !u.Empty() && a > best.size {
				best = lcpCand{el: tb.el, size: a}
			}
		}
		if best.el != nil && best.size > r.lcpSize {
			r.lcpSize = best.size
			info := &lcpInfo{renderTime: nowMS, size: math.Round(best.size), id: best.el.GetAttr("id"), url: best.url, el: best.el}
			if best.url != "" {
				info.loadTime = nowMS
			}
			if best.el.IsHTMLElement("img") && !w.imageClean(best.el) {
				// Largest Contentful Paint: cross-origin non-TAO images must
				// not expose renderTime (coarse loadTime only).
				info.renderTime = 0
			}
			w.addRenderEntry(&perfEntry{typ: "largest-contentful-paint", start: nowMS, detail: js.Null, x: info})
		}
	}
	w.detectShifts(t, tracked, view, nowMS)
}

// contentfulElement reports whether an element paints content by itself
// (a decoded image, svg, canvas, video).
func (w *Window) contentfulElement(n *dom.Node) bool {
	switch {
	case n.IsHTMLElement("img"):
		return w.host.ImageFor(n) != nil
	case n.IsHTMLElement("canvas"), n.IsHTMLElement("video"):
		return true
	case n.Is(dom.NamespaceSVG, "svg"):
		return n.Parent == nil || n.Parent.Type != dom.ElementNode || n.Parent.Namespace != dom.NamespaceSVG
	}
	return false
}

// layoutRect returns n's border box at its layout position: the offset
// chain (offsetParent/offsetLeft/offsetTop), which ignores transforms and
// scroll offsets, so animations and scrolling are not layout shifts.
func (w *Window) layoutRect(t *layout.Tree, n *dom.Node, memo map[*dom.Node]geom.Point, depth int) (geom.Rect, bool) {
	parent, r := t.Offset(n)
	if r.Empty() && r.Min == (geom.Point{}) {
		if _, ok := t.BorderBox(n); !ok {
			return geom.Rect{}, false
		}
	}
	o := w.layoutOrigin(t, parent, memo, depth)
	return r.Translate(o.X, o.Y), true
}

// layoutOrigin is the document position of the padding box origin of an
// offsetParent (zero for none, or a static body).
func (w *Window) layoutOrigin(t *layout.Tree, p *dom.Node, memo map[*dom.Node]geom.Point, depth int) geom.Point {
	if p == nil || depth > 64 {
		return geom.Point{}
	}
	if v, ok := memo[p]; ok {
		return v
	}
	var o geom.Point
	body := w.doc.Body()
	static := false
	if p == body {
		if res := w.host.Resolver(); res != nil {
			if cs := res.Style(p); cs == nil || cs.Position == css.PositionStatic {
				static = true
			}
		}
	}
	if !static {
		if pr, ok := w.layoutRect(t, p, memo, depth+1); ok {
			_, border, _, _ := t.BoxEdges(p)
			o = geom.Pt(pr.Min.X+border[3], pr.Min.Y+border[0])
		}
	}
	memo[p] = o
	return o
}

func (w *Window) detectShifts(t *layout.Tree, tracked []*dom.Node, view geom.Rect, nowMS float64) {
	r := &w.perf.rend
	memo := map[*dom.Node]geom.Point{}
	cur := make(map[*dom.Node]geom.Rect, len(tracked))
	var srcs []shiftSource
	maxMove := 0.0
	for _, n := range tracked {
		rc, ok := w.layoutRect(t, n, memo, 0)
		if !ok {
			continue
		}
		cur[n] = rc
		prev, had := r.pos[n]
		if !had || rc.Empty() || prev.Empty() {
			continue
		}
		dx, dy := rc.Min.X-prev.Min.X, rc.Min.Y-prev.Min.Y
		if math.Abs(dx) < 3 && math.Abs(dy) < 3 {
			continue
		}
		// viewport coordinates (layout positions are scroll independent)
		pv := prev.Translate(-view.Min.X, -view.Min.Y).Intersect(geom.RectXYWH(0, 0, view.W(), view.H()))
		cv := rc.Translate(-view.Min.X, -view.Min.Y).Intersect(geom.RectXYWH(0, 0, view.W(), view.H()))
		if pv.Empty() && cv.Empty() {
			continue
		}
		maxMove = math.Max(maxMove, math.Max(math.Abs(dx), math.Abs(dy)))
		srcs = append(srcs, shiftSource{node: n, prev: pv, cur: cv})
	}
	r.pos = cur
	if len(srcs) == 0 {
		return
	}
	// impact region: union of the old and new visible rects
	rects := make([]geom.Rect, 0, 2*len(srcs))
	for _, s := range srcs {
		rects = append(rects, s.prev, s.cur)
	}
	area := view.W() * view.H()
	impact := math.Min(unionArea(rects)/area, 1)
	dist := math.Min(maxMove/math.Max(view.W(), view.H()), 1)
	score := impact * dist
	if score <= 0 {
		return
	}
	// sources: the five largest (Chromium reports at most five)
	sort.SliceStable(srcs, func(i, j int) bool {
		return srcs[i].cur.W()*srcs[i].cur.H()+srcs[i].prev.W()*srcs[i].prev.H() >
			srcs[j].cur.W()*srcs[j].cur.H()+srcs[j].prev.W()*srcs[j].prev.H()
	})
	if len(srcs) > 5 {
		srcs = srcs[:5]
	}
	recent := r.lastInput > 0 && nowMS-r.lastInput < 500
	w.addRenderEntry(&perfEntry{typ: "layout-shift", start: nowMS, detail: js.Null,
		x: &shiftInfo{value: score, recentInput: recent, lastInputTime: r.lastInput, sources: srcs}})
}

// unionArea is the area of a union of rectangles (coordinate compression
// over at most 128 rects, the largest kept).
func unionArea(rs []geom.Rect) float64 {
	var in []geom.Rect
	for _, r := range rs {
		if !r.Empty() {
			in = append(in, r)
		}
	}
	if len(in) > 128 {
		sort.Slice(in, func(i, j int) bool { return in[i].W()*in[i].H() > in[j].W()*in[j].H() })
		in = in[:128]
	}
	if len(in) == 0 {
		return 0
	}
	xs := make([]float64, 0, 2*len(in))
	ys := make([]float64, 0, 2*len(in))
	for _, r := range in {
		xs = append(xs, r.Min.X, r.Max.X)
		ys = append(ys, r.Min.Y, r.Max.Y)
	}
	sort.Float64s(xs)
	sort.Float64s(ys)
	total := 0.0
	for i := 0; i+1 < len(xs); i++ {
		if xs[i+1] == xs[i] {
			continue
		}
		cx := (xs[i] + xs[i+1]) / 2
		for j := 0; j+1 < len(ys); j++ {
			if ys[j+1] == ys[j] {
				continue
			}
			cy := (ys[j] + ys[j+1]) / 2
			for _, r := range in {
				if cx >= r.Min.X && cx < r.Max.X && cy >= r.Min.Y && cy < r.Max.Y {
					total += (xs[i+1] - xs[i]) * (ys[j+1] - ys[j])
					break
				}
			}
		}
	}
	return total
}
