package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/webapi/webapitest"
)

// slowEnv is an env whose alert() advances the virtual clock by the
// number of milliseconds in its message (a "busy" script).
func slowEnv(t *testing.T, body string) *webapitest.Env {
	e := newEnv(t, body)
	e.DialogFunc = func(kind, msg, def string) (string, bool) {
		if d, err := time.ParseDuration(msg + "ms"); err == nil {
			e.Clock = e.Clock.Add(d)
		}
		return "", true
	}
	return e
}

func TestPerfSupportedEntryTypes(t *testing.T) {
	e := newEnv(t, `<p>x</p>`)
	check(t, e,
		`PerformanceObserver.supportedEntryTypes.join()`, "event,first-input,largest-contentful-paint,layout-shift,longtask,mark,measure,navigation,paint,resource",
		`Object.isFrozen(PerformanceObserver.supportedEntryTypes)`, "true",
		`[typeof PerformancePaintTiming, typeof LargestContentfulPaint, typeof LayoutShift, typeof LayoutShiftAttribution, typeof PerformanceLongTaskTiming, typeof TaskAttributionTiming, typeof PerformanceEventTiming].join()`,
		"function,function,function,function,function,function,function",
		`'interactionId' in PerformanceEventTiming.prototype`, "true",
	)
}

func TestPerfPaintLCPLayoutShift(t *testing.T) {
	e := newEnv(t, `<style>body{margin:0;font:16px sans-serif} #big{font-size:40px}</style><p id=small>small</p><h1 id=big>The largest text block</h1><div id=after style="height:50px">after</div>`)
	e.Run(`var seen = []; new PerformanceObserver(function(l){ l.getEntries().forEach(function(x){ seen.push(x.entryType + ':' + (x.name || (x.element && x.element.id))) }) }).observe({type: 'largest-contentful-paint', buffered: true});
		new PerformanceObserver(function(l){ l.getEntries().forEach(function(x){ seen.push(x.entryType + ':' + x.name) }) }).observe({type: 'paint', buffered: true})`)
	e.Frame()
	e.RunTasks()
	check(t, e,
		`performance.getEntriesByType('paint').map(function(x){ return x.name }).join()`, "first-paint,first-contentful-paint",
		`seen.sort().join()`, "largest-contentful-paint:big,paint:first-contentful-paint,paint:first-paint",
	)
	e.Run(`var lcp = []; new PerformanceObserver(function(l){ lcp = lcp.concat(l.getEntries()) }).observe({type: 'largest-contentful-paint', buffered: true})`)
	e.RunTasks()
	check(t, e,
		`lcp.length + ',' + (lcp[0] instanceof LargestContentfulPaint) + ',' + lcp[0].id + ',' + (lcp[0].size > 0) + ',' + (lcp[0].renderTime === lcp[0].startTime) + ',' + lcp[0].toJSON().id`, "1,true,big,true,true,big",
	)
	// a banner inserted above the content shifts it down
	e.Run(`var shifts = []; new PerformanceObserver(function(l){ shifts = shifts.concat(l.getEntries()) }).observe({type: 'layout-shift', buffered: true});
		var b = document.createElement('div'); b.style.height = '200px'; document.body.insertBefore(b, document.body.firstChild)`)
	e.Advance(60 * time.Millisecond) // walks are at least 50 ms apart after FCP
	e.Frame()
	e.RunTasks()
	check(t, e,
		`shifts.length`, "1",
		`var s = shifts[0]; (s instanceof LayoutShift) + ',' + (s.value > 0 && s.value < 1) + ',' + s.hadRecentInput + ',' + (s.sources.length > 0) + ',' + (s.sources[0] instanceof LayoutShiftAttribution) + ',' + Math.round(s.sources[0].currentRect.y - s.sources[0].previousRect.y)`,
		"true,true,false,true,true,200",
	)
	// no change, no new shift; a transform is not a layout shift
	e.Run(`document.getElementById('big').style.transform = 'translateY(100px)'`)
	e.Advance(60 * time.Millisecond)
	e.Frame()
	e.RunTasks()
	check(t, e, `shifts.length`, "1")
	noErrors(t, e)
}

func TestPerfEventTimingAndLongTask(t *testing.T) {
	e := slowEnv(t, `<button id=b>b</button>`)
	e.Run(`var lt = [], ev = [], fi = [];
		new PerformanceObserver(function(l){ lt = lt.concat(l.getEntries()) }).observe({type: 'longtask'});
		new PerformanceObserver(function(l){ ev = ev.concat(l.getEntries()) }).observe({type: 'event', durationThreshold: 16});
		new PerformanceObserver(function(l){ fi = fi.concat(l.getEntries()) }).observe({type: 'first-input', buffered: true});
		document.getElementById('b').addEventListener('pointerdown', function(){ alert('120') })`)
	e.Run(`alert('80')`) // a long task
	e.RunTasks()
	b := e.Doc.GetElementByID("b")
	ev := dom.NewEvent("pointerdown", true, true)
	ev.Interface = "PointerEvent"
	e.W.DispatchEvent(b, ev)
	e.RunTasks()
	check(t, e,
		`lt.length >= 2 && lt[0] instanceof PerformanceLongTaskTiming && lt[0].name === 'self' && lt[0].duration >= 80`, "true",
		`lt[0].attribution.length + ',' + lt[0].attribution[0].containerType`, "1,window",
		`ev.length + ',' + ev[0].name + ',' + (ev[0] instanceof PerformanceEventTiming) + ',' + ev[0].duration + ',' + ev[0].target.id + ',' + (ev[0].interactionId > 0)`, "1,pointerdown,true,120,b,true",
		`fi.length + ',' + fi[0].entryType + ',' + fi[0].name`, "1,first-input,pointerdown",
		`performance.getEntriesByType('first-input').length + ',' + performance.getEntriesByType('event').length`, "1,0",
		`performance.interactionCount`, "1",
	)
	// short events stay under the default threshold
	e.Run(`var ev2 = []; new PerformanceObserver(function(l){ ev2 = ev2.concat(l.getEntries()) }).observe({type: 'event'})`)
	ev = dom.NewEvent("keydown", true, true)
	ev.Interface = "KeyboardEvent"
	e.W.DispatchEvent(b, ev)
	e.RunTasks()
	check(t, e, `ev2.length`, "0")
	if errs := e.Errors(); len(errs) > 0 {
		t.Fatalf("errors: %s", strings.Join(errs, "\n"))
	}
}
