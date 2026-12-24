package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// navTimingHost adds the NavigationTimingHost extension to the fake host.
type navTimingHost struct {
	*webapitest.Host
	nt webapi.NavigationTiming
}

func (h navTimingHost) NavigationTiming() (webapi.NavigationTiming, bool) { return h.nt, true }

func TestPerfNavigationEntry(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`performance.getEntriesByType('navigation').length`, "1",
		`performance.getEntries().filter(x => x.entryType == 'navigation').length`, "1",
		`(() => { const n = performance.getEntriesByType('navigation')[0]; return [n.name == location.href, n.startTime, n.entryType, n.initiatorType, n.type, n.redirectCount, n.duration == n.loadEventEnd, n instanceof PerformanceResourceTiming, n instanceof PerformanceNavigationTiming, String(n)].join() })()`,
		"true,0,navigation,navigation,navigate,0,true,true,true,[object PerformanceNavigationTiming]",
		`(() => { const n = performance.getEntriesByType('navigation')[0]; return n.fetchStart <= n.responseEnd && n.responseEnd <= n.domInteractive && n.domInteractive <= n.domContentLoadedEventStart && n.domContentLoadedEventStart <= n.domContentLoadedEventEnd && n.domContentLoadedEventEnd <= n.domComplete && n.domComplete <= n.loadEventStart && n.loadEventStart <= n.loadEventEnd })()`, "true",
		`Object.keys(performance.getEntriesByType('navigation')[0].toJSON()).join()`,
		"name,entryType,startTime,duration,navigationId,initiatorType,deliveryType,nextHopProtocol,renderBlockingStatus,contentType,contentEncoding,workerStart,workerRouterEvaluationStart,workerCacheLookupStart,workerMatchedSourceType,workerFinalSourceType,redirectStart,redirectEnd,fetchStart,domainLookupStart,domainLookupEnd,connectStart,secureConnectionStart,connectEnd,requestStart,responseStart,firstInterimResponseStart,finalResponseHeadersStart,responseEnd,transferSize,encodedBodySize,decodedBodySize,responseStatus,serverTiming,unloadEventStart,unloadEventEnd,domInteractive,domContentLoadedEventStart,domContentLoadedEventEnd,domComplete,loadEventStart,loadEventEnd,type,redirectCount,activationStart,criticalCHRestart,notRestoredReasons,confidence",
		`performance.getEntriesByType('navigation')[0] === performance.getEntries()[0]`, "true",
		`performance.getEntriesByName(location.href, 'navigation').length`, "1",
		`(() => { const n = performance.getEntriesByType('navigation')[0]; return [n.contentType, n.responseStatus, n.renderBlockingStatus, n.notRestoredReasons, n.confidence.value, n.serverTiming.length].join() })()`, "text/html,200,non-blocking,,high,0",
		`try { new PerformanceNavigationTiming() } catch (e) { e.name }`, "TypeError",
		`Object.getOwnPropertyDescriptor(PerformanceResourceTiming.prototype, 'fetchStart').get.call(performance.getEntriesByType('navigation')[0]) >= 0`, "true",
	)
}

func TestPerfNavigationHost(t *testing.T) {
	e := newEnv(t, ``)
	origin := e.Clock.Add(-500 * time.Millisecond)
	ms := func(d int) time.Time { return origin.Add(time.Duration(d) * time.Millisecond) }
	h := navTimingHost{Host: e.Host, nt: webapi.NavigationTiming{
		Type: "reload", Start: origin, RedirectCount: 1,
		UnloadEventStart: ms(5), UnloadEventEnd: ms(6),
		Fetch: webapi.ResourceTiming{StartTime: ms(10), RedirectStart: ms(10), RedirectEnd: ms(20), FetchStart: ms(20),
			DomainLookupStart: ms(21), DomainLookupEnd: ms(22), ConnectStart: ms(22), SecureConnectionStart: ms(23), ConnectEnd: ms(25),
			RequestStart: ms(26), ResponseStart: ms(40), ResponseEnd: ms(50), NextHopProtocol: "h2",
			TransferSize: 1300, EncodedBodySize: 1000, DecodedBodySize: 3000, ResponseStatus: 200, ContentType: "text/html"},
	}}
	w := webapi.NewWindow(h, webapi.Options{})
	ev := func(src string) string {
		v, err := w.Eval(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		s, _ := w.Runtime().ToString(v)
		return s
	}
	want := map[string]string{
		`performance.timeOrigin == ` + fmt.Sprint(float64(origin.UnixNano())/1e6): "true",
		`(() => { const n = performance.getEntriesByType('navigation')[0]; return [n.type, n.redirectCount, n.unloadEventStart, n.unloadEventEnd, n.redirectStart, n.redirectEnd, n.fetchStart, n.domainLookupStart, n.domainLookupEnd, n.connectStart, n.secureConnectionStart, n.connectEnd, n.requestStart, n.responseStart, n.responseEnd, n.nextHopProtocol, n.transferSize, n.encodedBodySize, n.decodedBodySize].join() })()`: "reload,1,5,6,10,20,20,21,22,22,23,25,26,40,50,h2,1300,1000,3000",
		`[performance.navigation.type, performance.navigation.redirectCount, PerformanceNavigation.TYPE_RELOAD, JSON.stringify(performance.navigation)].join()`: `1,1,1,{"type":1,"redirectCount":1}`,
		`performance.timing.fetchStart - performance.timing.navigationStart`:                                                                                    "20",
		`performance.timing.redirectStart - performance.timing.navigationStart`:                                                                                 "10",
		`performance.timing.loadEventEnd`:                                                                                       "0",
		`performance.timing.domInteractive`:                                                                                     "0",
		`performance.measure('m', 'navigationStart', 'responseEnd').duration`:                                                   "50",
		`performance.measure('m2', 'requestStart').startTime`:                                                                   "26",
		`try { performance.measure('m3', 'loadEventEnd') } catch (e) { e.name }`:                                                "InvalidAccessError",
		`(() => { const t = performance.timing; return t.navigationStart <= t.fetchStart && t.fetchStart <= t.responseEnd })()`: "true",
	}
	for src, exp := range want {
		if got := ev(src); got != exp {
			t.Errorf("%s\n got %q\nwant %q", src, got, exp)
		}
	}
	w.FireLifecycle("DOMContentLoaded")
	w.FireLifecycle("load")
	if got := ev(`(() => { const t = performance.timing; return t.loadEventEnd > 0 && t.domInteractive > 0 && t.loadEventEnd >= t.domContentLoadedEventEnd })()`); got != "true" {
		t.Errorf("milestones after load: %s", got)
	}
	w.Close()
}

func TestPerfLegacyTiming(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`performance.timing === performance.timing && performance.navigation === performance.navigation`, "true",
		`performance.timing.navigationStart === Math.floor(performance.timeOrigin)`, "true",
		`[performance.timing.unloadEventStart, performance.timing.redirectStart, performance.timing.secureConnectionStart].join()`, "0,0,0",
		`performance.timing.loadEventEnd >= performance.timing.navigationStart && performance.timing.domLoading > 0`, "true",
		`Object.keys(performance.timing.toJSON()).length`, "21",
		`String(performance.timing) + String(performance.navigation)`, "[object PerformanceTiming][object PerformanceNavigation]",
		`[PerformanceNavigation.TYPE_NAVIGATE, PerformanceNavigation.TYPE_RELOAD, PerformanceNavigation.TYPE_BACK_FORWARD, PerformanceNavigation.TYPE_RESERVED, performance.navigation.TYPE_RELOAD].join()`, "0,1,2,255,1",
		`JSON.stringify(performance.navigation)`, `{"type":0,"redirectCount":0}`,
		`Object.keys(performance.toJSON()).join()`, "timeOrigin,timing,navigation",
		`typeof JSON.parse(JSON.stringify(performance)).timing.fetchStart`, "number",
		`try { new PerformanceTiming() } catch (e) { e.name }`, "TypeError",
	)
}

// TestPerfMarkCSITicks pins what YouTube's CSI code (TGh) gets from
// performance.mark(name, {startTime: tick - performance.timeOrigin}):
// ticks it records with a null time give -timeOrigin, which throws a
// TypeError as in Chromium (it catches it and marks without a
// startTime); ticks taken from the integer legacy timing round down, so
// one in the navigation start's millisecond is a fraction of a
// millisecond before the fractional timeOrigin, also as in Chromium.
func TestPerfMarkCSITicks(t *testing.T) {
	e := newEnv(t, ``)
	origin := e.Clock.Add(-500*time.Millisecond + 400*time.Microsecond)
	ms := func(d int) time.Time { return origin.Add(time.Duration(d) * time.Millisecond) }
	h := navTimingHost{Host: e.Host, nt: webapi.NavigationTiming{Type: "navigate", Start: origin,
		Fetch: webapi.ResourceTiming{StartTime: origin, FetchStart: origin, DomainLookupStart: origin, DomainLookupEnd: ms(2),
			ConnectStart: ms(2), ConnectEnd: ms(20), RequestStart: ms(21), ResponseStart: ms(90), ResponseEnd: ms(95), ResponseStatus: 200}}}
	w := webapi.NewWindow(h, webapi.Options{})
	defer w.Close()
	v, err := w.Eval(`(() => {
		const out = [], d6 = performance;
		const TGh = (N, w) => { const e = {startTime: w - d6.timeOrigin}; try { d6.mark(N, e); out.push(N + ":ok") } catch (h) { out.push(N + ":" + h.name); d6.mark(N) } };
		TGh("mark_js_r", null);
		TGh("mark_ndnss", d6.timing.domainLookupStart);
		TGh("mark_srt", d6.timing.responseStart);
		out.push(d6.getEntriesByName("mark_js_r").length, d6.getEntriesByName("mark_srt")[0].startTime > 89);
		return out.join();
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := w.Runtime().ToString(v)
	if want := "mark_js_r:TypeError,mark_ndnss:TypeError,mark_srt:ok,1,true"; got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// User Timing L3 (WPT user-timing: mark-errors, measure-l3, measure-exceptions).
func TestPerfUserTiming(t *testing.T) {
	e := newEnv(t, ``)
	e.Advance(100 * time.Millisecond)
	T := func(src string) string {
		return `(() => { try { return String(` + src + `) } catch (e) { return 'threw:' + e.name } })()`
	}
	check(t, e,
		T(`performance.measure("a", {detail: 1})`), "threw:TypeError",
		T(`performance.measure("b", {}).startTime`), "0",
		T(`performance.measure("c", {start: 0}, "x")`), "threw:TypeError",
		T(`performance.measure("d", {start: 1, end: 2, duration: 1})`), "threw:TypeError",
		T(`performance.measure("f", "nope")`), "threw:SyntaxError",
		T(`performance.measure("g", {start: -1})`), "threw:TypeError",
		T(`performance.measure("h", "unloadEventStart")`), "threw:InvalidAccessError",
		T(`performance.mark("navigationStart")`), "threw:SyntaxError",
		T(`performance.mark("x", {startTime: -1})`), "threw:TypeError",
		T(`performance.mark("x", {startTime: NaN})`), "threw:TypeError",
		T(`performance.measure("i", {duration: 5, end: 10}).startTime`), "5",
		T(`performance.measure("j", {start: 3, duration: 5}).duration`), "5",
		T(`performance.measure("k", {end: "fetchStart"}).startTime`), "0",
		T(`performance.measure("l", {start: 2, end: 1}).duration`), "-1",
		T(`performance.measure()`), "threw:TypeError",
		T(`new PerformanceMark("n").entryType + performance.getEntriesByName("n").length`), "mark0",
		T(`JSON.stringify(performance.mark("y", {detail: {a: 1}, startTime: 7}).toJSON())`), `{"name":"y","entryType":"mark","startTime":7,"duration":0,"navigationId":1}`,
		T(`performance.getEntriesByName("y")[0].detail.a`), "1",
		T(`(() => { const m = performance.mark("z"); return performance.getEntriesByName("z")[0] === m })()`), "true",
		T(`performance.mark("q", {detail: function(){}})`), "threw:DataCloneError",
		T(`performance.measure("r", undefined, "fetchStart").duration`), "0",
		T(`performance.measure("s", null).startTime`), "0",
		T(`performance.measure("t", "y").startTime`), "7",
		T(`performance.measure("u", {start: "y", end: 17, detail: [1]}).detail[0]`), "1",
		T(`performance.measure("v", "y", "z").duration`), "93",
		T(`new PerformanceMark("w", {startTime: 3}).startTime`), "3",
		T(`performance.getEntriesByType("mark").map(m => m.name).join()`), "y,z",
		T(`(performance.clearMarks("z"), performance.getEntriesByType("mark").length)`), "1",
		T(`(performance.clearMeasures(), performance.getEntriesByType("measure").length)`), "0",
		T(`performance.getEntries().every((e, i, a) => i == 0 || a[i-1].startTime <= e.startTime)`), "true",
	)
	noErrors(t, e)
}

func TestPerfObserver(t *testing.T) {
	e := newEnv(t, ``)
	e.Advance(10 * time.Millisecond)
	e.Run(`
	  var log = [];
	  var po = new PerformanceObserver((list, obs, opts) => {
	    log.push(list.getEntries().map(e => e.entryType + ':' + e.name).join(' ') + '|' + (obs === po) + '|' + JSON.stringify(opts) + '|' + list.getEntriesByType('measure').length + '|' + list.getEntriesByName('b', 'mark').length);
	  });
	  po.observe({entryTypes: ['mark', 'measure', 'bogus']});
	  performance.mark('b', {startTime: 5});
	  performance.mark('a', {startTime: 1});
	  performance.measure('m', 'a', 'b');
	  log.push('sync');
	`)
	e.RunTasks()
	e.Run(`performance.mark('c'); log.push('took:' + po.takeRecords().length + ':' + po.takeRecords().length)`)
	e.RunTasks()
	e.Run(`po.disconnect(); performance.mark('d');`)
	e.RunTasks()
	check(t, e, `log.join('\n')`, "sync\nmark:a measure:m mark:b|true|{\"droppedEntriesCount\":0}|1|1\ntook:1:0")

	// buffered single-type observers; navigation entries are queued after load
	e.Run(`
	  var log2 = [];
	  new PerformanceObserver((l, o, opts) => log2.push(l.getEntries().map(x => x.name).join() + JSON.stringify(opts))).observe({type: 'mark', buffered: true});
	  new PerformanceObserver(l => log2.push('nav:' + l.getEntries().length)).observe({type: 'navigation', buffered: true});
	  new PerformanceObserver(l => log2.push('nobuf')).observe({type: 'measure'});
	`)
	e.RunTasks()
	check(t, e, `log2.join()`, `a,b,c,d{"droppedEntriesCount":0},nav:1`)

	T := func(src string) string {
		return `(() => { try { return String(` + src + `) } catch (e) { return 'threw:' + e.name } })()`
	}
	check(t, e,
		T(`new PerformanceObserver(() => {}).observe({})`), "threw:TypeError",
		T(`new PerformanceObserver(() => {}).observe()`), "threw:TypeError",
		T(`new PerformanceObserver(() => {}).observe({entryTypes: ['mark'], type: 'mark'})`), "threw:TypeError",
		T(`(() => { const o = new PerformanceObserver(() => {}); o.observe({entryTypes: ['mark']}); o.observe({type: 'mark'}) })()`), "threw:InvalidModificationError",
		T(`(() => { const o = new PerformanceObserver(() => {}); o.observe({type: 'mark'}); o.observe({entryTypes: ['mark']}) })()`), "threw:InvalidModificationError",
		T(`new PerformanceObserver(1)`), "threw:TypeError",
		T(`PerformanceObserver(() => {})`), "threw:TypeError",
		T(`new PerformanceObserver(() => {}).observe({type: 'bogus'})`), "undefined",
		T(`PerformanceObserver.supportedEntryTypes.join()`), "event,first-input,largest-contentful-paint,layout-shift,longtask,mark,measure,navigation,paint,resource",
		T(`PerformanceObserver.supportedEntryTypes === PerformanceObserver.supportedEntryTypes && Object.isFrozen(PerformanceObserver.supportedEntryTypes)`), "true",
	)
}

func TestPerfResourceTimingBuffer(t *testing.T) {
	e := newEnv(t, ``)
	e.Advance(time.Second)
	add := func(name string) {
		now := e.Clock
		e.W.AddResourceTiming(webapi.ResourceTiming{Name: "http://example.test/" + name, InitiatorType: "img",
			StartTime: now.Add(-30 * time.Millisecond), RequestStart: now.Add(-20 * time.Millisecond),
			ResponseStart: now.Add(-10 * time.Millisecond), ResponseEnd: now, ResponseStatus: 200, ContentType: "image/png",
			TransferSize: 400, EncodedBodySize: 100, DecodedBodySize: 100, NextHopProtocol: "http/1.1", CORSSameOrigin: true})
	}
	e.Run(`
	  var log = [];
	  new PerformanceObserver(l => log.push('obs:' + l.getEntries().map(x => x.name.slice(20)).join())).observe({type: 'resource'});
	  performance.onresourcetimingbufferfull = (ev) => {
	    log.push('full:' + ev.type + ':' + performance.getEntriesByType('resource').length);
	    performance.setResourceTimingBufferSize(3);
	  };
	  performance.setResourceTimingBufferSize(2);
	`)
	add("a")
	add("b")
	add("c")
	add("d")
	e.RunTasks()
	check(t, e,
		`log.join()`, "obs:a,b,c,d,full:resourcetimingbufferfull:2,full:resourcetimingbufferfull:3",
		`performance.getEntriesByType('resource').map(x => x.name.slice(20)).join()`, "a,b,c",
		`(() => { const r = performance.getEntriesByType('resource')[0]; return [r.initiatorType, r.duration, r.requestStart - r.startTime, r.responseStatus, r.contentType, r.transferSize, r.nextHopProtocol, r.fetchStart == r.startTime, r.workerStart, String(r)].join() })()`,
		"img,30,10,200,image/png,400,http/1.1,true,0,[object PerformanceResourceTiming]",
		`(performance.clearResourceTimings(), performance.getEntriesByType('resource').length)`, "0",
	)
	add("e")
	check(t, e, `performance.getEntriesByType('resource').length`, "1")
}

// Resource Timing TAO: cross-origin resources without a passing
// Timing-Allow-Origin check expose zeroed detailed timings and sizes.
func TestPerfResourceTimingTAO(t *testing.T) {
	e := newEnv(t, ``)
	e.Advance(time.Second)
	add := func(name string, tao []string, cors bool) {
		now := e.Clock
		e.W.AddResourceTiming(webapi.ResourceTiming{Name: name, InitiatorType: "script",
			StartTime: now.Add(-30 * time.Millisecond), DomainLookupStart: now.Add(-28 * time.Millisecond), DomainLookupEnd: now.Add(-27 * time.Millisecond),
			ConnectStart: now.Add(-27 * time.Millisecond), ConnectEnd: now.Add(-25 * time.Millisecond), RequestStart: now.Add(-20 * time.Millisecond),
			ResponseStart: now.Add(-10 * time.Millisecond), ResponseEnd: now, ResponseStatus: 200, ContentType: "text/javascript",
			TransferSize: 400, EncodedBodySize: 100, DecodedBodySize: 200, NextHopProtocol: "h2", TimingAllowOrigin: tao, CORSSameOrigin: cors})
	}
	add("http://example.test/same.js", nil, true)
	add("http://other.test/none.js", nil, false)
	add("http://other.test/star.js", []string{"*"}, false)
	add("http://other.test/mine.js", []string{"http://a.test, http://example.test"}, true)
	add("http://other.test/wrong.js", []string{"http://example.test:8080"}, true)
	e.Run(`var R = {}; for (const r of performance.getEntriesByType('resource')) R[r.name.split('/').pop()] = [r.requestStart > 0, r.domainLookupStart > 0, r.connectEnd > 0, r.responseStart > 0, r.transferSize, r.encodedBodySize, r.decodedBodySize, r.nextHopProtocol, r.responseStatus, r.contentType, r.fetchStart == r.startTime, r.responseEnd > 0, r.redirectStart].join()`)
	check(t, e,
		`R['same.js']`, "true,true,true,true,400,100,200,h2,200,text/javascript,true,true,0",
		`R['none.js']`, "false,false,false,false,0,0,0,,0,,true,true,0",
		`R['star.js']`, "true,true,true,true,400,100,200,h2,0,,true,true,0",
		`R['mine.js']`, "true,true,true,true,400,100,200,h2,200,text/javascript,true,true,0",
		`R['wrong.js']`, "false,false,false,false,0,0,0,,200,text/javascript,true,true,0",
	)
}

// fetch() and XMLHttpRequest add resource entries (initiatorType fetch /
// xmlhttprequest); a cross-origin server's TAO header decides the details.
func TestPerfResourceTimingFetch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/tao", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Timing-Allow-Origin", "*")
		w.Write([]byte(strings.Repeat("x", 100)))
	})
	mux.HandleFunc("/notao", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Write([]byte(strings.Repeat("y", 50)))
	})
	other := httptest.NewServer(mux)
	defer other.Close()
	page := httptest.NewServer(mux)
	defer page.Close()
	e := netEnv(t, page.URL+"/", "")
	e.Advance(time.Second)
	e.Run(fmt.Sprintf(`var O = %q;`, other.URL))
	e.Run(`
	  var done = false, log = [];
	  (async () => {
	    await (await fetch(O + '/tao')).text();
	    await (await fetch(O + '/notao')).text();
	    await (await fetch('/notao')).text();
	    await new Promise(r => { const x = new XMLHttpRequest(); x.open('GET', '/tao'); x.onload = r; x.send(); });
	    for (const r of performance.getEntriesByType('resource'))
	      log.push([r.name.replace(O, 'O').replace(location.origin, ''), r.initiatorType, r.requestStart > 0, r.transferSize > 0, r.decodedBodySize, r.nextHopProtocol, r.responseStatus].join());
	    done = true;
	  })();
	`)
	waitDone(t, e)
	check(t, e, `log.sort().join('\n')`, "/notao,fetch,true,true,50,http/1.1,200\n/tao,xmlhttprequest,true,true,100,http/1.1,200\nO/notao,fetch,false,false,0,,200\nO/tao,fetch,true,true,100,http/1.1,200")
}

func TestPerfNetTimer(t *testing.T) {
	nt := webapi.NewNetTimer()
	ran := 0
	nt.OnFinish(func() { ran++ })
	nt.Finish(nil)
	nt.Finish(nil)
	nt.OnFinish(func() { ran++ })
	if ran != 2 {
		t.Fatalf("OnFinish ran %d times", ran)
	}
	r := nt.Timing()
	if r.StartTime.IsZero() || r.ResponseEnd.Before(r.StartTime) {
		t.Fatalf("bad timing %+v", r)
	}
	var nilT *webapi.NetTimer
	nilT.Finish(nil)
	nilT.Restart()
	_ = nilT.Timing()
}

// Restart moves startTime/fetchStart to the time the fetch begins, until
// the fetch finished.
func TestPerfNetTimerRestart(t *testing.T) {
	nt := webapi.NewNetTimer()
	t0 := nt.Timing().StartTime
	time.Sleep(2 * time.Millisecond)
	nt.Restart()
	r := nt.Timing()
	if r.StartTime.Sub(t0) < 2*time.Millisecond || !r.FetchStart.Equal(r.StartTime) {
		t.Fatalf("Restart did not move the start: %v -> %+v", t0, r)
	}
	nt.Finish(nil)
	t1 := nt.Timing().StartTime
	time.Sleep(time.Millisecond)
	nt.Restart()
	if got := nt.Timing().StartTime; !got.Equal(t1) {
		t.Fatalf("Restart after Finish moved the start: %v -> %v", t1, got)
	}
}
