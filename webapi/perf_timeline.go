package webapi

// Performance timeline additions: PerformanceNavigationTiming,
// PerformanceResourceTiming (with the resource timing buffer and the
// Timing-Allow-Origin check), PerformanceObserver /
// PerformanceObserverEntryList, and the legacy performance.timing
// (PerformanceTiming) and performance.navigation (PerformanceNavigation).
//
// Network times come from the engine: the NavigationTimingHost extension
// for the document fetch, Window.AddResourceTiming for subresources.
// DOM milestones (domInteractive, DOMContentLoaded, load) are recorded by
// FireLifecycle (perfLifecycle).

import (
	"math"
	"strings"
	"time"

	"browser/internal/origin"
	"browser/js"
	"browser/netload"
)

// NavigationTimingHost is an optional Host extension describing the
// navigation that created the window's document (Navigation Timing). It
// is called once, while NewWindow runs. ok=false means no data (webapi
// then reports a navigation of type "navigate" whose network times all
// equal the time origin).
type NavigationTimingHost interface {
	NavigationTiming() (nt NavigationTiming, ok bool)
}

// NavigationTiming describes a document's navigation. Zero times mean
// "did not happen" and are reported as 0.
type NavigationTiming struct {
	// Type is "navigate" (default), "reload" or "back_forward".
	Type string
	// Start is the navigation start. When it is earlier than the window's
	// creation it becomes performance.timeOrigin, so the fetch times are
	// positive.
	Start time.Time
	// UnloadEventStart/End bracket the previous document's unload event,
	// only when that document was same-origin with this one.
	UnloadEventStart, UnloadEventEnd time.Time
	// RedirectCount is the number of redirects, 0 unless every redirect
	// was same-origin (the engine also zeroes Fetch.RedirectStart/End
	// then).
	RedirectCount int
	// Fetch is the document fetch (Name and InitiatorType are ignored; the
	// Timing-Allow-Origin check does not apply).
	Fetch ResourceTiming
	// NotRestored, for a back_forward navigation that was not restored
	// from the back/forward cache, lists why (notRestoredReasons); nil
	// reports null.
	NotRestored *NotRestoredReasons
}

// NotRestoredReasons are the reasons of the top-level document
// (NotRestoredReasonDetails.reason strings, as in Chromium).
type NotRestoredReasons struct {
	Reasons []string
}

// ResourceTiming is one fetched resource, reported by the engine through
// Window.AddResourceTiming (and built by webapi for fetch() and XHR).
// Times are absolute (on the clock of Host.Now); zero times are reported
// as 0, except FetchStart which defaults to StartTime.
type ResourceTiming struct {
	Name          string // the requested URL (before redirects)
	InitiatorType string // "script", "link", "css", "img", "iframe", "fetch", "xmlhttprequest", "other", ...

	StartTime                          time.Time // fetch start, before redirects
	RedirectStart, RedirectEnd         time.Time
	FetchStart                         time.Time // after redirects (default StartTime)
	DomainLookupStart, DomainLookupEnd time.Time
	ConnectStart, ConnectEnd           time.Time
	SecureConnectionStart              time.Time
	RequestStart                       time.Time
	FirstInterimResponseStart          time.Time // first 1xx response
	ResponseStart                      time.Time // first byte of the final response
	ResponseEnd                        time.Time

	NextHopProtocol                                string // ALPN id: "http/1.1", "h2", ...
	TransferSize, EncodedBodySize, DecodedBodySize int64
	ResponseStatus                                 int
	ContentType, ContentEncoding                   string
	DeliveryType                                   string // "" or "cache"
	RenderBlocking                                 bool

	// URLList is the redirect chain (final URL last); empty means Name.
	URLList []string
	// TimingAllowOrigin holds the Timing-Allow-Origin header values of
	// the final response.
	TimingAllowOrigin []string
	// CORSSameOrigin reports a same-origin response or one that passed a
	// CORS check: only then are responseStatus, contentType and
	// contentEncoding exposed.
	CORSSameOrigin bool
}

// resTiming holds the attributes of a resource or navigation entry, in
// milliseconds relative to the time origin.
type resTiming struct {
	initiator, deliveryType, nextHop, renderBlocking string
	contentType, contentEncoding                     string
	redirectStart, redirectEnd, fetchStart           float64
	dnsStart, dnsEnd, connStart, secureStart         float64
	connEnd, reqStart, respStart, firstInterim       float64
	finalHeaders, respEnd                            float64
	transfer, encoded, decoded                       int64
	status                                           int
}

// navMilestones are the document milestones of the navigation entry.
type navMilestones struct {
	domInteractive, dclStart, dclEnd, domComplete, loadStart, loadEnd float64
	interactiveSet, dclSet, dclEndSet, loadSet, loadEndSet            bool
	unloadStart, unloadEnd                                            float64
	typ                                                               string
	redirectCount                                                     int
}

// timingAttrs are the PerformanceTiming attributes, in IDL order.
var timingAttrs = []string{"navigationStart", "unloadEventStart", "unloadEventEnd", "redirectStart", "redirectEnd",
	"fetchStart", "domainLookupStart", "domainLookupEnd", "connectStart", "connectEnd", "secureConnectionStart",
	"requestStart", "responseStart", "responseEnd", "domLoading", "domInteractive", "domContentLoadedEventStart",
	"domContentLoadedEventEnd", "domComplete", "loadEventStart", "loadEventEnd"}

func timingAttrIndex(name string) int {
	for i, n := range timingAttrs {
		if n == name {
			return i
		}
	}
	return -1
}

// The supported entry types are listed by Window.supportedTypes
// (perf_render.go).

func msSince(t, origin time.Time) float64 {
	return float64(t.Sub(origin)) / float64(time.Millisecond)
}

// buildResTiming converts r to relative times. tao=false applies the
// failed Timing-Allow-Origin rules (detailed times and sizes zeroed).
func (w *Window) buildResTiming(r ResourceTiming, tao bool) (rt *resTiming, start, end float64) {
	rel := func(t time.Time) float64 {
		if t.IsZero() {
			return 0
		}
		v := msSince(t, w.timeOrigin)
		if v < 0 || math.IsNaN(v) {
			v = 0
		}
		return w.clampMS(v) // timeclamp.go
	}
	if r.StartTime.IsZero() {
		r.StartTime = r.FetchStart
	}
	start = rel(r.StartTime)
	fetch := rel(r.FetchStart)
	if r.FetchStart.IsZero() || fetch < start {
		fetch = start
	}
	end = rel(r.ResponseEnd)
	if end < fetch {
		end = fetch
	}
	// clamp a set time into [fetchStart, responseEnd]
	in := func(t time.Time) float64 {
		if t.IsZero() {
			return 0
		}
		return math.Min(math.Max(rel(t), fetch), end)
	}
	// connection times default to fetchStart (reused connection, cache)
	def := func(t time.Time) float64 {
		if t.IsZero() {
			return fetch
		}
		return in(t)
	}
	rt = &resTiming{initiator: r.InitiatorType, renderBlocking: "non-blocking", fetchStart: fetch, respEnd: end}
	if r.RenderBlocking {
		rt.renderBlocking = "blocking"
	}
	if r.CORSSameOrigin {
		rt.status = r.ResponseStatus
		rt.contentType = r.ContentType
		rt.contentEncoding = r.ContentEncoding
	}
	if !tao {
		return rt, start, end
	}
	rt.deliveryType = r.DeliveryType
	rt.nextHop = r.NextHopProtocol
	if !r.RedirectStart.IsZero() {
		rt.redirectStart = math.Max(rel(r.RedirectStart), start)
		rt.redirectEnd = math.Min(math.Max(rel(r.RedirectEnd), rt.redirectStart), fetch)
	}
	rt.dnsStart = def(r.DomainLookupStart)
	rt.dnsEnd = math.Max(def(r.DomainLookupEnd), rt.dnsStart)
	rt.connStart = math.Max(def(r.ConnectStart), rt.dnsEnd)
	rt.connEnd = math.Max(def(r.ConnectEnd), rt.connStart)
	if !r.SecureConnectionStart.IsZero() {
		rt.secureStart = math.Min(math.Max(in(r.SecureConnectionStart), rt.connStart), rt.connEnd)
	}
	rt.reqStart = math.Max(def(r.RequestStart), rt.connEnd)
	rt.respStart = math.Max(def(r.ResponseStart), rt.reqStart)
	if r.ResponseStart.IsZero() {
		rt.respStart = math.Max(end, rt.reqStart)
	}
	rt.finalHeaders = rt.respStart
	if !r.FirstInterimResponseStart.IsZero() {
		rt.firstInterim = math.Min(math.Max(in(r.FirstInterimResponseStart), rt.reqStart), rt.respStart)
	}
	rt.transfer, rt.encoded, rt.decoded = max(r.TransferSize, 0), max(r.EncodedBodySize, 0), max(r.DecodedBodySize, 0)
	return rt, start, end
}

// taoPass implements the timing allow check: same-origin resources (the
// whole redirect chain) pass; cross-origin ones need a
// Timing-Allow-Origin value of "*" or the document's origin.
func (w *Window) taoPass(r ResourceTiming) bool {
	org := w.effOrigin()
	urls := r.URLList
	if len(urls) == 0 {
		urls = []string{r.Name}
	}
	same := true
	for _, s := range urls {
		u, err := netload.ParseURL(s)
		if err != nil {
			same = false
			break
		}
		if strings.EqualFold(u.Scheme, "data") {
			continue
		}
		if !origin.SameOriginURL(org, u) {
			same = false
			break
		}
	}
	if same {
		return true
	}
	ser := ""
	if !org.IsOpaque() {
		ser = org.Serialize()
	}
	for _, h := range r.TimingAllowOrigin {
		for _, v := range strings.Split(h, ",") {
			v = strings.Trim(v, " \t")
			if v == "*" || (ser != "" && v == ser) {
				return true
			}
		}
	}
	return false
}

// AddResourceTiming adds a PerformanceResourceTiming entry for a resource
// fetched by the engine (scripts, style sheets, images, fonts, frames).
// It applies the Timing-Allow-Origin check, notifies PerformanceObservers
// and fills the resource timing buffer (resourcetimingbufferfull). Must
// be called on the event-loop goroutine.
func (w *Window) AddResourceTiming(r ResourceTiming) {
	defer w.guard("AddResourceTiming", w.depth)
	if w.closed || r.Name == "" {
		return
	}
	if r.InitiatorType == "" {
		r.InitiatorType = "other"
	}
	rt, start, end := w.buildResTiming(r, w.taoPass(r))
	e := &perfEntry{name: r.Name, typ: "resource", start: start, duration: end - start, detail: js.Null, res: rt}
	w.queuePerfEntry(e)
	w.addResourceEntry(e)
}

// addResourceEntry implements "add a PerformanceResourceTiming entry".
func (w *Window) addResourceEntry(e *perfEntry) {
	ps := &w.perf
	if len(ps.res) < ps.resLimit && !ps.resFullPending {
		ps.res = append(ps.res, e)
		return
	}
	if !ps.resFullPending {
		ps.resFullPending = true
		w.Post("performance-timeline", w.fireResourceBufferFull)
	}
	if len(ps.resSecondary) < maxResSecondary {
		ps.resSecondary = append(ps.resSecondary, e)
	} else {
		ps.resDropped++
	}
}

// fireResourceBufferFull implements "fire a buffer full event".
func (w *Window) fireResourceBufferFull() {
	ps := &w.perf
	for i := 0; len(ps.resSecondary) > 0 && i < 1000; i++ {
		before := len(ps.resSecondary)
		if len(ps.res) >= ps.resLimit {
			w.FireEvent(ps.target, "resourcetimingbufferfull", false, false)
		}
		n := 0
		for n < len(ps.resSecondary) && len(ps.res) < ps.resLimit {
			ps.res = append(ps.res, ps.resSecondary[n])
			n++
		}
		ps.resSecondary = ps.resSecondary[n:]
		if len(ps.resSecondary) >= before {
			ps.resDropped += len(ps.resSecondary)
			ps.resSecondary = nil
		}
	}
	if len(ps.resSecondary) > 0 {
		ps.resDropped += len(ps.resSecondary)
		ps.resSecondary = nil
	}
	ps.resFullPending = false
}

// perfLifecycle records the document milestones around FireLifecycle;
// the returned function runs after the event was dispatched.
func (w *Window) perfLifecycle(name string) func() {
	m := &w.perf.navT
	switch name {
	case "DOMContentLoaded":
		now := w.nowMS()
		if !m.interactiveSet {
			m.domInteractive, m.interactiveSet = now, true
		}
		if !m.dclSet {
			m.dclStart, m.dclSet = now, true
			return func() { m.dclEnd, m.dclEndSet = w.nowMS(), true }
		}
	case "load":
		now := w.nowMS()
		if !m.interactiveSet {
			m.domInteractive, m.interactiveSet = now, true
		}
		if !m.loadSet {
			m.domComplete, m.loadStart, m.loadSet = now, now, true
			return func() {
				m.loadEnd, m.loadEndSet = w.nowMS(), true
				if w.perf.nav != nil {
					w.queuePerfEntry(w.perf.nav)
				}
			}
		}
	}
	return func() {}
}

// legacyRel returns a PerformanceTiming attribute relative to the time
// origin and whether it is set (unset attributes are 0).
func (w *Window) legacyRel(name string) (float64, bool) {
	ps := &w.perf
	m := &ps.navT
	r := &resTiming{}
	if ps.nav != nil {
		r = ps.nav.res
	}
	switch name {
	case "navigationStart":
		return 0, true
	case "unloadEventStart":
		return m.unloadStart, m.unloadStart > 0
	case "unloadEventEnd":
		return m.unloadEnd, m.unloadStart > 0
	case "redirectStart":
		return r.redirectStart, r.redirectStart > 0
	case "redirectEnd":
		return r.redirectEnd, r.redirectStart > 0
	case "fetchStart":
		return r.fetchStart, true
	case "domainLookupStart":
		return r.dnsStart, true
	case "domainLookupEnd":
		return r.dnsEnd, true
	case "connectStart":
		return r.connStart, true
	case "connectEnd":
		return r.connEnd, true
	case "secureConnectionStart":
		return r.secureStart, r.secureStart > 0
	case "requestStart":
		return r.reqStart, true
	case "responseStart":
		return r.respStart, true
	case "responseEnd", "domLoading":
		return r.respEnd, true
	case "domInteractive":
		return m.domInteractive, m.interactiveSet
	case "domContentLoadedEventStart":
		return m.dclStart, m.dclSet
	case "domContentLoadedEventEnd":
		return m.dclEnd, m.dclEndSet
	case "domComplete":
		return m.domComplete, m.loadSet
	case "loadEventStart":
		return m.loadStart, m.loadSet
	case "loadEventEnd":
		return m.loadEnd, m.loadEndSet
	}
	return 0, false
}

// legacyEpoch is the PerformanceTiming value: integer ms since the epoch,
// 0 when unset.
func (w *Window) legacyEpoch(name string) float64 {
	rel, ok := w.legacyRel(name)
	if !ok {
		return 0
	}
	return math.Floor(w.timeOriginMS() + rel)
}

func navTypeCode(t string) int {
	switch t {
	case "navigate":
		return 0
	case "reload":
		return 1
	case "back_forward":
		return 2
	}
	return 255
}

// resAttr is one PerformanceResourceTiming attribute.
type resAttr struct {
	name string
	get  func(w *Window, r *resTiming) js.Value
}

func numAttr(f func(r *resTiming) float64) func(*Window, *resTiming) js.Value {
	return func(_ *Window, r *resTiming) js.Value { return Num(f(r)) }
}

func strAttr(f func(r *resTiming) string) func(*Window, *resTiming) js.Value {
	return func(_ *Window, r *resTiming) js.Value { return Str(f(r)) }
}

// resAttrs in Chromium's toJSON order.
var resAttrs = []resAttr{
	{"initiatorType", strAttr(func(r *resTiming) string { return r.initiator })},
	{"deliveryType", strAttr(func(r *resTiming) string { return r.deliveryType })},
	{"nextHopProtocol", strAttr(func(r *resTiming) string { return r.nextHop })},
	{"renderBlockingStatus", strAttr(func(r *resTiming) string { return r.renderBlocking })},
	{"contentType", strAttr(func(r *resTiming) string { return r.contentType })},
	{"contentEncoding", strAttr(func(r *resTiming) string { return r.contentEncoding })},
	{"workerStart", numAttr(func(r *resTiming) float64 { return 0 })},
	{"workerRouterEvaluationStart", numAttr(func(r *resTiming) float64 { return 0 })},
	{"workerCacheLookupStart", numAttr(func(r *resTiming) float64 { return 0 })},
	{"workerMatchedSourceType", strAttr(func(r *resTiming) string { return "" })},
	{"workerFinalSourceType", strAttr(func(r *resTiming) string { return "" })},
	{"redirectStart", numAttr(func(r *resTiming) float64 { return r.redirectStart })},
	{"redirectEnd", numAttr(func(r *resTiming) float64 { return r.redirectEnd })},
	{"fetchStart", numAttr(func(r *resTiming) float64 { return r.fetchStart })},
	{"domainLookupStart", numAttr(func(r *resTiming) float64 { return r.dnsStart })},
	{"domainLookupEnd", numAttr(func(r *resTiming) float64 { return r.dnsEnd })},
	{"connectStart", numAttr(func(r *resTiming) float64 { return r.connStart })},
	{"secureConnectionStart", numAttr(func(r *resTiming) float64 { return r.secureStart })},
	{"connectEnd", numAttr(func(r *resTiming) float64 { return r.connEnd })},
	{"requestStart", numAttr(func(r *resTiming) float64 { return r.reqStart })},
	{"responseStart", numAttr(func(r *resTiming) float64 { return r.respStart })},
	{"firstInterimResponseStart", numAttr(func(r *resTiming) float64 { return r.firstInterim })},
	{"finalResponseHeadersStart", numAttr(func(r *resTiming) float64 { return r.finalHeaders })},
	{"responseEnd", numAttr(func(r *resTiming) float64 { return r.respEnd })},
	{"transferSize", numAttr(func(r *resTiming) float64 { return float64(r.transfer) })},
	{"encodedBodySize", numAttr(func(r *resTiming) float64 { return float64(r.encoded) })},
	{"decodedBodySize", numAttr(func(r *resTiming) float64 { return float64(r.decoded) })},
	{"responseStatus", numAttr(func(r *resTiming) float64 { return float64(r.status) })},
	{"serverTiming", func(w *Window, r *resTiming) js.Value { return w.NewArray() }},
}

// navAttrs are the PerformanceNavigationTiming attributes (toJSON order).
var navAttrs = []struct {
	name string
	get  func(w *Window) js.Value
}{
	{"unloadEventStart", func(w *Window) js.Value { return Num(w.perf.navT.unloadStart) }},
	{"unloadEventEnd", func(w *Window) js.Value { return Num(w.perf.navT.unloadEnd) }},
	{"domInteractive", func(w *Window) js.Value { return Num(w.perf.navT.domInteractive) }},
	{"domContentLoadedEventStart", func(w *Window) js.Value { return Num(w.perf.navT.dclStart) }},
	{"domContentLoadedEventEnd", func(w *Window) js.Value { return Num(w.perf.navT.dclEnd) }},
	{"domComplete", func(w *Window) js.Value { return Num(w.perf.navT.domComplete) }},
	{"loadEventStart", func(w *Window) js.Value { return Num(w.perf.navT.loadStart) }},
	{"loadEventEnd", func(w *Window) js.Value { return Num(w.perf.navT.loadEnd) }},
	{"type", func(w *Window) js.Value { return Str(w.perf.navT.typ) }},
	{"redirectCount", func(w *Window) js.Value { return Int(w.perf.navT.redirectCount) }},
	{"activationStart", func(w *Window) js.Value { return Num(0) }},
	{"criticalCHRestart", func(w *Window) js.Value { return Num(0) }},
	{"notRestoredReasons", func(w *Window) js.Value { return w.notRestoredReasons() }},
	{"confidence", func(w *Window) js.Value { return w.timingConfidence() }},
}

// timingConfidence is navigation.confidence (a fixed "high" confidence).
func (w *Window) timingConfidence() js.Value {
	ps := &w.perf
	if ps.confidence == nil {
		ps.confidence = w.PlainObject("randomizedTriggerRate", 0, "value", "high")
		w.callHelper("freeze", ps.confidence.Value())
	}
	return ps.confidence.Value()
}

// resourceJSON adds the resource (and navigation) attributes of e to o.
func (w *Window) resourceJSON(o *js.Object, e *perfEntry) {
	for _, a := range resAttrs {
		o.DefineDataProperty(a.name, a.get(w, e.res), true, true, true)
	}
	if e.typ == "navigation" {
		for _, a := range navAttrs {
			o.DefineDataProperty(a.name, a.get(w), true, true, true)
		}
	}
}

type perfLegacyTiming struct{}
type perfLegacyNav struct{}

// perfObserver is a PerformanceObserver.
type perfObserver struct {
	cb          js.Value
	obj         *js.Object
	mode        int // 0 undefined, 1 single (type), 2 multiple (entryTypes)
	types       map[string]bool
	buf         []*perfEntry
	needDropped bool
	registered  bool
	threshold   float64 // event timing durationThreshold
}

type perfEntryList struct{ entries []*perfEntry }

func (w *Window) installPerfTimeline() {
	ps := &w.perf
	// time origin and navigation entry from the engine
	nt := NavigationTiming{}
	if th, ok := w.host.(NavigationTimingHost); ok {
		if x, ok := th.NavigationTiming(); ok {
			nt = x
			if !nt.Start.IsZero() && nt.Start.Before(w.timeOrigin) && w.timeOrigin.Sub(nt.Start) < time.Hour {
				w.timeOrigin = nt.Start
			}
		}
	}
	ps.navHost = nt
	fr := nt.Fetch
	if fr.StartTime.IsZero() && fr.FetchStart.IsZero() {
		fr.StartTime = w.timeOrigin
	}
	if fr.ResponseEnd.IsZero() {
		fr.ResponseEnd = fr.StartTime
		if fr.ResponseEnd.IsZero() {
			fr.ResponseEnd = fr.FetchStart
		}
	}
	fr.CORSSameOrigin = true
	if fr.ResponseStatus == 0 {
		fr.ResponseStatus = 200
	}
	if fr.ContentType == "" && w.doc != nil {
		fr.ContentType = w.doc.ContentType
	}
	rt, _, _ := w.buildResTiming(fr, true)
	rt.initiator = "navigation"
	name := "about:blank"
	if w.doc != nil && w.doc.URL != "" {
		name = w.doc.URL
	}
	ps.nav = &perfEntry{name: name, typ: "navigation", detail: js.Null, res: rt}
	m := &ps.navT
	m.typ = nt.Type
	if m.typ != "reload" && m.typ != "back_forward" {
		m.typ = "navigate"
	}
	m.redirectCount = max(nt.RedirectCount, 0)
	if !nt.UnloadEventStart.IsZero() {
		m.unloadStart = math.Max(w.clampMS(msSince(nt.UnloadEventStart, w.timeOrigin)), 0)
		m.unloadEnd = math.Max(w.clampMS(msSince(nt.UnloadEventEnd, w.timeOrigin)), m.unloadStart)
	}

	rh := func(c *Call) *perfEntry {
		e := HostAs[*perfEntry](c)
		if e.res == nil {
			c.TypeError("Illegal invocation")
		}
		return e
	}
	p := w.classes["Performance"]
	pnt := w.DefineClass("PerformanceNavigationTiming", "PerformanceResourceTiming", nil, 0)
	for _, a := range navAttrs {
		a := a
		pnt.Getter(a.name, func(c *Call) js.Value { rh(c); return a.get(w) })
	}
	pnt.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(rh(c)).Value() })
	// legacy PerformanceTiming
	ptc := w.DefineClass("PerformanceTiming", "", nil, 0)
	for _, n := range timingAttrs {
		n := n
		ptc.Getter(n, func(c *Call) js.Value { HostAs[*perfLegacyTiming](c); return Num(w.legacyEpoch(n)) })
	}
	ptc.Method("toJSON", 0, func(c *Call) js.Value {
		HostAs[*perfLegacyTiming](c)
		o := w.rt.NewObject()
		for _, n := range timingAttrs {
			o.DefineDataProperty(n, Num(w.legacyEpoch(n)), true, true, true)
		}
		return o.Value()
	})
	pnc := w.DefineClass("PerformanceNavigation", "", nil, 0)
	pnc.Const("TYPE_NAVIGATE", 0).Const("TYPE_RELOAD", 1).Const("TYPE_BACK_FORWARD", 2).Const("TYPE_RESERVED", 255)
	pnc.Getter("type", func(c *Call) js.Value { HostAs[*perfLegacyNav](c); return Int(navTypeCode(m.typ)) })
	pnc.Getter("redirectCount", func(c *Call) js.Value { HostAs[*perfLegacyNav](c); return Int(m.redirectCount) })
	pnc.Method("toJSON", 0, func(c *Call) js.Value {
		HostAs[*perfLegacyNav](c)
		return w.PlainObject("type", navTypeCode(m.typ), "redirectCount", m.redirectCount).Value()
	})
	timingObj := func() *js.Object {
		if ps.timingObj == nil {
			ps.timingObj = w.rt.NewHostObject(ptc.JS, &perfLegacyTiming{})
		}
		return ps.timingObj
	}
	navObj := func() *js.Object {
		if ps.navObj == nil {
			ps.navObj = w.rt.NewHostObject(pnc.JS, &perfLegacyNav{})
		}
		return ps.navObj
	}
	w.installPerfRender() // paint, LCP, layout shift, long task, event timing
	p.Getter("timing", func(c *Call) js.Value { return timingObj().Value() })
	p.Getter("navigation", func(c *Call) js.Value { return navObj().Value() })
	p.Method("toJSON", 0, func(c *Call) js.Value {
		return w.PlainObject("timeOrigin", w.timeOriginMS(), "timing", timingObj(), "navigation", navObj()).Value()
	})
}

// installPerfCommon installs the timeline members shared by windows and
// workers (installPerformance calls it): PerformanceResourceTiming,
// resource buffer methods, PerformanceObserver.
func (w *Window) installPerfCommon() {
	ps := &w.perf
	rh := func(c *Call) *perfEntry {
		e := HostAs[*perfEntry](c)
		if e.res == nil {
			c.TypeError("Illegal invocation")
		}
		return e
	}
	prt := w.DefineClass("PerformanceResourceTiming", "PerformanceEntry", nil, 0)
	for _, a := range resAttrs {
		a := a
		prt.Getter(a.name, func(c *Call) js.Value { return a.get(w, rh(c).res) })
	}
	prt.Method("toJSON", 0, func(c *Call) js.Value { return w.entryJSON(rh(c)).Value() })
	pst := w.DefineClass("PerformanceServerTiming", "", nil, 0)
	type serverTiming struct {
		name, desc string
		dur        float64
	}
	sth := func(c *Call) *serverTiming { return HostAs[*serverTiming](c) }
	pst.Getter("name", func(c *Call) js.Value { return Str(sth(c).name) })
	pst.Getter("duration", func(c *Call) js.Value { return Num(sth(c).dur) })
	pst.Getter("description", func(c *Call) js.Value { return Str(sth(c).desc) })
	pst.Method("toJSON", 0, func(c *Call) js.Value {
		s := sth(c)
		return w.PlainObject("name", s.name, "duration", s.dur, "description", s.desc).Value()
	})

	// Performance members of the timeline specs
	p := w.classes["Performance"]
	p.Method("clearResourceTimings", 0, func(c *Call) js.Value {
		for i := range ps.res {
			ps.res[i] = nil
		}
		ps.res = ps.res[:0]
		return js.Undefined
	})
	p.Method("setResourceTimingBufferSize", 1, func(c *Call) js.Value {
		c.Need(1)
		n := int(c.ULong(0))
		if n > maxResourceLimit {
			n = maxResourceLimit
		}
		ps.resLimit = n
		return js.Undefined
	})
	p.Method("toJSON", 0, func(c *Call) js.Value { return w.PlainObject("timeOrigin", w.timeOriginMS()).Value() })

	w.installPerfObserver()
}

// queuePerfEntry implements "queue a PerformanceEntry" (observer part;
// the caller adds the entry to its buffer).
func (w *Window) queuePerfEntry(e *perfEntry) {
	ps := &w.perf
	queued := false
	for _, o := range ps.observers {
		if !o.types[e.typ] {
			continue
		}
		if e.typ == "event" && e.duration < o.threshold {
			continue
		}
		if len(o.buf) < maxObserverBuffer {
			o.buf = append(o.buf, e)
			queued = true
		}
	}
	if queued {
		w.queuePOTask()
	}
}

// queuePOTask implements "queue the PerformanceObserver task".
func (w *Window) queuePOTask() {
	ps := &w.perf
	if ps.poQueued {
		return
	}
	ps.poQueued = true
	w.Post("performance-timeline", w.deliverPerfObservers)
}

func (w *Window) deliverPerfObservers() {
	ps := &w.perf
	ps.poQueued = false
	list := append([]*perfObserver(nil), ps.observers...)
	for _, o := range list {
		if len(o.buf) == 0 {
			continue
		}
		entries := o.buf
		o.buf = nil
		sortEntries(entries)
		lo := w.rt.NewHostObject(w.classes["PerformanceObserverEntryList"].JS, &perfEntryList{entries})
		opts := w.rt.NewObject()
		if o.needDropped {
			n := 0
			if o.types["resource"] {
				n += ps.resDropped
			}
			if o.types["mark"] || o.types["measure"] {
				n += ps.userDropped
			}
			opts.DefineDataProperty("droppedEntriesCount", Int(n), true, true, true)
			o.needDropped = false
		}
		w.CallFunction(o.cb, o.obj.Value(), lo.Value(), o.obj.Value(), opts.Value())
	}
}

func (w *Window) installPerfObserver() {
	ps := &w.perf
	oh := func(c *Call) *perfObserver { return HostAs[*perfObserver](c) }
	po := w.DefineClass("PerformanceObserver", "", func(c *Call) js.Value {
		c.Need(1)
		if !c.Arg(0).IsCallable() {
			c.TypeError("Failed to construct 'PerformanceObserver': parameter 1 is not of type 'Function'.")
		}
		o := &perfObserver{cb: c.Arg(0), obj: c.This.Object(), types: map[string]bool{}}
		c.This.Object().SetHost(o)
		return js.Undefined
	}, 1)
	register := func(o *perfObserver) bool {
		if o.registered {
			return true
		}
		if len(ps.observers) >= maxPerfObservers {
			w.consoleOut("warn", "PerformanceObserver: too many registered observers; observe() ignored.")
			return false
		}
		o.registered = true
		ps.observers = append(ps.observers, o)
		return true
	}
	po.Method("observe", 0, func(c *Call) js.Value {
		o := oh(c)
		opts := c.optDict(0, "PerformanceObserverInit")
		var buffered bool
		var entryTypes []string
		typ := ""
		hasET, hasType := false, false
		if opts != nil {
			buffered = c.RT.ToBoolean(c.Get(opts, "buffered"))
			o.threshold = eventDefaultThresh
			if v := c.Get(opts, "durationThreshold"); !v.IsUndefined() {
				if f := w.toNum(v); f == f {
					o.threshold = math.Max(f, eventMinThreshold)
				}
			}
			if v := c.Get(opts, "entryTypes"); !v.IsUndefined() {
				hasET = true
				old := c.enterMember("PerformanceObserverInit", "entryTypes")
				c.iterate(v, 1000, func(x js.Value) { entryTypes = append(entryTypes, w.toStr(x)) })
				c.member = old
			}
			if v := c.Get(opts, "type"); !v.IsUndefined() {
				hasType = true
				typ = w.toStr(v)
			}
		}
		if !hasET && !hasType {
			c.TypeError("An observe() call must include either entryTypes or type arguments.")
		}
		if hasET && hasType {
			c.TypeError("An observe() call must not include both entryTypes and type arguments.")
		}
		if o.mode == 0 {
			if hasET {
				o.mode = 2
			} else {
				o.mode = 1
			}
		}
		if o.mode == 2 && hasType {
			c.DOMError("InvalidModificationError", "This observer has performed observe({entryTypes:...}, therefore it cannot perform observe({type:...})")
		}
		if o.mode == 1 && hasET {
			c.DOMError("InvalidModificationError", "This PerformanceObserver has performed observe({type:...}, therefore it cannot perform observe({entryTypes:...})")
		}
		o.needDropped = true
		if o.mode == 2 {
			types := map[string]bool{}
			for _, t := range entryTypes {
				if w.entryTypeSupported(t) {
					types[t] = true
				}
			}
			if len(types) == 0 {
				w.consoleOut("warn", "The entry types list for PerformanceObserver.observe() does not contain any supported entry type.")
				return js.Undefined
			}
			if register(o) {
				o.types = types
			}
			return js.Undefined
		}
		if !w.entryTypeSupported(typ) {
			w.consoleOut("warn", "The entry type '"+typ+"' does not exist or isn't supported.")
			return js.Undefined
		}
		if !register(o) {
			return js.Undefined
		}
		o.types[typ] = true
		if buffered {
			buf := w.renderBuffer(typ)
			if buf == nil {
				buf = w.allEntries(func(e *perfEntry) bool { return e.typ == typ })
			}
			for _, e := range buf {
				if typ == "event" && e.duration < o.threshold {
					continue
				}
				if len(o.buf) < maxObserverBuffer {
					o.buf = append(o.buf, e)
				}
			}
			w.queuePOTask()
		}
		return js.Undefined
	})
	po.Method("disconnect", 0, func(c *Call) js.Value {
		o := oh(c)
		for i, x := range ps.observers {
			if x == o {
				ps.observers = withoutAt(ps.observers, i)
				break
			}
		}
		o.registered = false
		o.buf = nil
		o.types = map[string]bool{}
		return js.Undefined
	})
	po.Method("takeRecords", 0, func(c *Call) js.Value {
		o := oh(c)
		es := o.buf
		o.buf = nil
		return w.entryArray(es)
	})
	getSupported := w.Func("get supportedEntryTypes", 0, func(c *Call) js.Value {
		if ps.supportedTypesValue.IsUndefined() || !ps.supportedTypesValue.IsObject() {
			arr := w.StrArray(w.supportedTypes())
			w.callHelper("freeze", arr)
			ps.supportedTypesValue = arr
		}
		return ps.supportedTypesValue
	})
	po.Ctor().DefineAccessor("supportedEntryTypes", getSupported, nil, true, true)

	pl := w.DefineClass("PerformanceObserverEntryList", "", nil, 0)
	lh := func(c *Call) *perfEntryList { return HostAs[*perfEntryList](c) }
	filter := func(es []*perfEntry, f func(*perfEntry) bool) []*perfEntry {
		var out []*perfEntry
		for _, e := range es {
			if f(e) {
				out = append(out, e)
			}
		}
		return out
	}
	pl.Method("getEntries", 0, func(c *Call) js.Value { return w.entryArray(lh(c).entries) })
	pl.Method("getEntriesByType", 1, func(c *Call) js.Value {
		c.Need(1)
		t := c.Str(0)
		return w.entryArray(filter(lh(c).entries, func(e *perfEntry) bool { return e.typ == t }))
	})
	pl.Method("getEntriesByName", 1, func(c *Call) js.Value {
		c.Need(1)
		n := c.Str(0)
		hasT := c.Has(1)
		t := ""
		if hasT {
			t = c.Str(1)
		}
		return w.entryArray(filter(lh(c).entries, func(e *perfEntry) bool { return e.name == n && (!hasT || e.typ == t) }))
	})
}
