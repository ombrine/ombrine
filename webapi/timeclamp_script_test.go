package webapi_test

import (
	"strconv"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// Script-visible high-resolution timestamps are coarsened to 100 µs:
// performance.now, event.timeStamp, marks and measures, the
// requestAnimationFrame argument and performance.timeOrigin.
func TestHighResTimeCoarsened(t *testing.T) {
	e := webapitest.New(t, "<body>")
	e.Run(`var seen = [], bad = []; function rec(v, what, tol){ if (Math.abs(v*10 - Math.round(v*10)) > (tol || 1e-5)) bad.push(what + ":" + v); if (what == "now") seen.push(v) }`)
	for i := 0; i < 400; i++ {
		e.Advance(7 * time.Microsecond)
		e.Run(`rec(performance.now(), "now")`)
	}
	e.Expect(`bad.join()`, "")
	// monotonic, in steps of 100 µs (400 reads 7 µs apart over 2.8 ms:
	// at most 30 distinct values). A 7 µs step moves by one interval, or
	// by two when the jitter thresholds of consecutive intervals leave the
	// middle value less than 7 µs wide (a random secret makes that happen
	// in about 2% of runs): never more.
	e.Expect(`seen.every(function(v, i){ return i == 0 || v >= seen[i-1] })`, "true")
	e.Expect(`new Set(seen).size <= 30`, "true")
	e.Expect(`seen.every(function(v, i){ if (i == 0) return true; var d = (v - seen[i-1]) * 10; return Math.abs(d - Math.round(d)) < 1e-5 && Math.round(d) <= 2 })`, "true")
	// events, marks, measures, timeOrigin
	e.Run(`var ev = new Event("x"); rec(ev.timeStamp, "timeStamp");
document.addEventListener("x", function(e){ rec(e.timeStamp, "dispatched") }); document.dispatchEvent(new Event("x"));
rec(performance.timeOrigin, "timeOrigin", 0.01);
requestAnimationFrame(function(ts){ rec(ts, "raf") })`)
	e.Advance(33 * time.Microsecond)
	e.Frame()
	e.Expect(`bad.join()`, "")
	// jitter never reorders marks: each measure between consecutive marks
	// is >= 0, and so is the measure from a mark to now
	e.Run(`var neg = [];
for (var i = 0; i < 300; i++) { performance.mark("m" + i) }`)
	for i := 0; i < 50; i++ {
		e.Advance(13 * time.Microsecond)
		e.Run(`performance.mark("n` + strconv.Itoa(i) + `")`)
	}
	e.Run(`var ms = performance.getEntriesByType("mark");
for (var i = 1; i < ms.length; i++) { var m = performance.measure("d" + i, ms[i-1].name, ms[i].name); if (m.duration < 0) neg.push(i); rec(m.startTime, "measure"); rec(m.duration, "duration") }
if (performance.measure("tonow", ms[0].name).duration < 0) neg.push("now")`)
	e.Expect(`neg.join()`, "")
	e.Expect(`bad.join()`, "")
	e.Expect(`typeof SharedArrayBuffer`, "undefined")
	e.Expect(`crossOriginIsolated`, "false")
}
