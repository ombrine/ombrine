package svg

import (
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/internal/geom"
	"browser/style"
)

func TestParseClock(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"02:30:03", 9003, true},
		{"50:00:10.25", 180010.25, true},
		{"02:33", 153, true},
		{"00:10.5", 10.5, true},
		{"3.2h", 11520, true},
		{"45min", 2700, true},
		{"30s", 30, true},
		{"5ms", 0.005, true},
		{"12.467", 12.467, true},
		{"0", 0, true},
		{"", 0, false},
		{"1:2", 0, false},
		{"00:60", 0, false},
		{"1.", 0, false},
		{".5s", 0.5, true},
		{"1e3s", 0, false},
		{"-1s", 0, false},
		{"5 s", 0, false},
		{"10days", 0, false},
	}
	for _, c := range cases {
		got, ok := parseClock(c.in)
		if ok != c.ok || (ok && math.Abs(got-c.want) > 1e-9) {
			t.Errorf("parseClock(%q) = %v,%v want %v,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestParseTimeList(t *testing.T) {
	l, ok := parseTimeList(" 1s; a.end+2s ; b.begin - 0.5s; click; btn.mouseover+1s; c.repeat(2); indefinite; accessKey(x)+1s; wallclock(2000-01-01T00:00Z); x\\.y.click; -2.5s")
	if !ok {
		t.Fatal("parse failed")
	}
	want := []timeSpec{
		{kind: tsOffset, off: 1},
		{kind: tsSyncbase, id: "a", end: true, off: 2},
		{kind: tsSyncbase, id: "b", off: -0.5},
		{kind: tsEvent, event: "click"},
		{kind: tsEvent, id: "btn", event: "mouseover", off: 1},
		{kind: tsRepeat, id: "c", repeat: 2},
		{kind: tsIndefinite},
		{kind: tsAccessKey, event: "x", off: 1},
		{kind: tsWallclock},
		{kind: tsEvent, id: "x.y", event: "click"},
		{kind: tsOffset, off: -2.5},
	}
	if len(l) != len(want) {
		t.Fatalf("got %d entries %+v", len(l), l)
	}
	for i := range want {
		if l[i] != want[i] {
			t.Errorf("entry %d = %+v want %+v", i, l[i], want[i])
		}
	}
	for _, bad := range []string{"a.end+", "1s 2s", "a.", ".end", "foo bar", "a.end*2", "accessKey(", "x.repeat(-1)"} {
		if _, ok := parseTimeList(bad); ok {
			t.Errorf("parseTimeList(%q) accepted", bad)
		}
	}
}

// animDoc parses src and returns a started timeline.
func animDoc(t *testing.T, src string) (*dom.Document, *Timeline) {
	t.Helper()
	doc := parseSVG(t, src)
	tl := NewTimeline()
	tl.Update(doc, 0)
	return doc, tl
}

// valAt returns the animated value of attr on element id at time now.
func valAt(t *testing.T, doc *dom.Document, tl *Timeline, now float64, id, attr string) string {
	t.Helper()
	tl.Update(doc, now)
	n := doc.GetElementByID(id)
	if n == nil {
		t.Fatalf("no element %q", id)
	}
	v, ok := tl.AnimatedValue(n, attr, n.GetAttr(attr))
	if !ok {
		return "base:" + n.GetAttr(attr)
	}
	return v
}

func numAt(t *testing.T, doc *dom.Document, tl *Timeline, now float64, id, attr string) float64 {
	t.Helper()
	s := valAt(t, doc, tl, now, id, attr)
	s = strings.TrimPrefix(s, "base:")
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		t.Fatalf("t=%v %s.%s = %q: not a number", now, id, attr, s)
	}
	return v
}

func wantNum(t *testing.T, doc *dom.Document, tl *Timeline, now float64, id, attr string, want float64) {
	t.Helper()
	if got := numAt(t, doc, tl, now, id, attr); math.Abs(got-want) > 1e-3 {
		t.Errorf("t=%v %s.%s = %v want %v", now, id, attr, got, want)
	}
}

const svgOpen = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="100" height="100">`

func TestTimingFreezeRemove(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r1" x="0" width="10" height="10"><animate attributeName="x" from="0" to="100" begin="1s" dur="2s" fill="freeze"/></rect>
		<rect id="r2" x="5" width="10" height="10"><animate attributeName="x" from="0" to="100" begin="1s" dur="2s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 0.5, "r1", "x", 0) // before begin: base
	wantNum(t, doc, tl, 0.5, "r2", "x", 5)
	wantNum(t, doc, tl, 2, "r1", "x", 50)
	wantNum(t, doc, tl, 2, "r2", "x", 50)
	wantNum(t, doc, tl, 3.5, "r1", "x", 100) // frozen
	wantNum(t, doc, tl, 3.5, "r2", "x", 5)   // removed
}

func TestTimingRepeat(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r" x="0"><animate id="a" attributeName="x" from="0" to="10" dur="1s" repeatCount="2.5" fill="freeze"/></rect>
		<rect id="d" x="0"><animate attributeName="x" from="0" to="10" dur="1s" repeatDur="1.5s" fill="freeze"/></rect>
		<rect id="acc" x="0"><animate attributeName="x" from="0" to="10" dur="1s" repeatCount="3" accumulate="sum" fill="freeze"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 0.25, "r", "x", 2.5)
	wantNum(t, doc, tl, 1.25, "r", "x", 2.5)
	wantNum(t, doc, tl, 2.25, "r", "x", 2.5)
	wantNum(t, doc, tl, 5, "r", "x", 5) // frozen mid-iteration
	wantNum(t, doc, tl, 5, "d", "x", 5)
	tl2 := NewTimeline()
	tl2.Update(doc, 0)
	wantNum(t, doc, tl2, 1.5, "acc", "x", 15)
	wantNum(t, doc, tl2, 2.5, "acc", "x", 25)
	wantNum(t, doc, tl2, 4, "acc", "x", 30) // frozen at end of last iteration
	ev := tl.TakeEvents()
	reps := 0
	for _, e := range ev {
		if e.Type == "repeatEvent" && e.Target.GetAttr("id") == "a" {
			reps++
		}
	}
	if reps != 2 {
		t.Errorf("repeatEvents = %d, want 2 (%+v)", reps, ev)
	}
}

func TestTimingSyncbase(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r1" x="0"><animate id="a" attributeName="x" from="0" to="10" begin="1s" dur="2s"/></rect>
		<rect id="r2" x="0"><animate id="b" attributeName="x" from="0" to="10" begin="a.end+1s" dur="1s" fill="freeze"/></rect>
		<rect id="r3" x="0"><animate attributeName="x" from="0" to="10" begin="a.begin-0.5s" dur="1s"/></rect>
		<rect id="r4" x="0"><animate attributeName="x" from="0" to="10" begin="b.end" end="a.end" dur="1s"/></rect>
		<rect id="r5" x="0"><animate attributeName="x" from="0" to="10" begin="a.repeat(1)" dur="1s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 0.75, "r3", "x", 2.5) // began at 0.5
	wantNum(t, doc, tl, 3.5, "r2", "x", 0)    // not yet (begins at 4)
	wantNum(t, doc, tl, 4.5, "r2", "x", 5)
	wantNum(t, doc, tl, 6, "r2", "x", 10)
	wantNum(t, doc, tl, 6, "r4", "x", 0) // end (3s) before begin (5s): no interval
	wantNum(t, doc, tl, 6, "r5", "x", 0) // a has no repeat 1
	if st, ok := tl.StartTime(doc.GetElementByID("b")); !ok || st != 4 {
		t.Errorf("getStartTime(b) = %v,%v want 4", st, ok)
	}
}

func TestTimingRepeatSyncbase(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r1" x="0"><animate id="a" attributeName="x" from="0" to="10" dur="1s" repeatCount="3"/></rect>
		<rect id="r2" x="0"><animate attributeName="x" from="0" to="10" begin="a.repeat(2)+0.5s" dur="1s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 2.4, "r2", "x", 0)
	wantNum(t, doc, tl, 3, "r2", "x", 5)
}

func TestTimingEvents(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="btn" width="10" height="10"/>
		<rect id="r" x="0"><animate id="a" attributeName="x" from="0" to="10" begin="btn.click+1s" dur="2s" fill="freeze"/></rect>
		<g id="grp"><rect id="inner"/></g>
		<rect id="r2" x="0"><animate attributeName="x" from="0" to="10" begin="grp.click" end="grp.mouseover" dur="10s"/></rect>
		<rect id="self" x="0"><animate attributeName="x" from="0" to="10" begin="click" dur="1s"/></rect>
		<rect id="r3" x="0"><animate attributeName="x" from="0" to="10" begin="a.beginEvent" dur="1s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 1, "r", "x", 0)
	tl.Trigger(doc.GetElementByID("btn"), "click", 1)
	wantNum(t, doc, tl, 1.5, "r", "x", 0) // begins at 2
	wantNum(t, doc, tl, 3, "r", "x", 5)
	wantNum(t, doc, tl, 3.5, "r3", "x", 0) // began with a at 2, ended at 3
	// Bubbling: a click on a child reaches the <g> condition.
	tl.Trigger(doc.GetElementByID("inner"), "click", 4)
	wantNum(t, doc, tl, 5, "r2", "x", 1)
	tl.Trigger(doc.GetElementByID("inner"), "mouseover", 6)
	wantNum(t, doc, tl, 6.5, "r2", "x", 0) // ended by event
	// Default event base is the target element.
	tl.Trigger(doc.GetElementByID("self"), "click", 7)
	wantNum(t, doc, tl, 7.5, "self", "x", 5)
	// Non-bubbling events do not propagate.
	tl.Trigger(doc.GetElementByID("inner"), "focus", 8)
}

func TestTimingR3(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="btn"/>
		<rect id="r" x="0"><animate id="a" attributeName="x" from="0" to="10" begin="btn.click" dur="2s"/></rect>
		<rect id="r3" x="0"><animate attributeName="x" from="0" to="10" begin="a.beginEvent" dur="1s" fill="freeze"/></rect>
	</svg>`)
	tl.Trigger(doc.GetElementByID("btn"), "click", 1)
	wantNum(t, doc, tl, 1.5, "r3", "x", 5)
}

func TestTimingBeginElementRestart(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r" x="0"><animate id="a" attributeName="x" from="0" to="10" begin="indefinite" dur="2s"/></rect>
		<rect id="n" x="0"><animate id="b" attributeName="x" from="0" to="10" begin="indefinite" dur="2s" restart="never"/></rect>
		<rect id="w" x="0"><animate id="c" attributeName="x" from="0" to="10" begin="indefinite" dur="2s" restart="whenNotActive"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 1, "r", "x", 0)
	a, b, c := doc.GetElementByID("a"), doc.GetElementByID("b"), doc.GetElementByID("c")
	for _, e := range []*dom.Node{a, b, c} {
		if err := tl.BeginElement(e, 1); err != nil {
			t.Fatal(err)
		}
	}
	wantNum(t, doc, tl, 2, "r", "x", 5)
	for _, e := range []*dom.Node{a, b, c} {
		tl.BeginElement(e, 2)
	}
	wantNum(t, doc, tl, 2.5, "r", "x", 2.5) // restarted at 2
	wantNum(t, doc, tl, 2.5, "w", "x", 7.5) // ignored while active
	wantNum(t, doc, tl, 2.5, "n", "x", 7.5)
	tl.BeginElement(b, 4)
	tl.BeginElement(c, 4)
	wantNum(t, doc, tl, 4.5, "n", "x", 0) // never restarts
	wantNum(t, doc, tl, 4.5, "w", "x", 2.5)
	tl.EndElement(c, 5)
	wantNum(t, doc, tl, 5.1, "w", "x", 0)
	if err := tl.BeginElement(doc.GetElementByID("r"), 5); err == nil {
		t.Error("beginElement on a non-animation element succeeded")
	}
}

func TestTimingEndMinMax(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="e" x="0"><animate attributeName="x" from="0" to="10" dur="4s" end="1s" fill="freeze"/></rect>
		<rect id="mn" x="0"><animate attributeName="x" from="0" to="10" dur="4s" end="1s" min="2s" fill="freeze"/></rect>
		<rect id="mx" x="0"><animate attributeName="x" from="0" to="10" dur="4s" max="3s" fill="freeze"/></rect>
		<rect id="multi" x="0"><animate attributeName="x" from="0" to="10" dur="1s" begin="0s; 2s; 4s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 5, "e", "x", 2.5)
	wantNum(t, doc, tl, 5, "mn", "x", 5)
	wantNum(t, doc, tl, 5, "mx", "x", 7.5)
	tl2 := NewTimeline()
	tl2.Update(doc, 0)
	wantNum(t, doc, tl2, 0.5, "multi", "x", 5)
	wantNum(t, doc, tl2, 1.5, "multi", "x", 0)
	wantNum(t, doc, tl2, 2.5, "multi", "x", 5)
	wantNum(t, doc, tl2, 4.25, "multi", "x", 2.5)
}

func TestTimingSyncbaseCycle(t *testing.T) {
	// A ping-pong loop (legal cycle through .end with positive durations).
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r" x="0">
			<animate id="a" attributeName="x" from="0" to="10" begin="0; b.end" dur="1s"/>
			<animate id="b" attributeName="x" from="100" to="110" begin="a.end" dur="1s"/>
		</rect>
		<rect id="z" x="0">
			<animate id="c" attributeName="x" from="0" to="10" begin="0; d.begin-1s" dur="1s"/>
			<animate id="d" attributeName="x" from="0" to="10" begin="c.begin" dur="1s"/>
		</rect>
	</svg>`)
	if tl.SyncbaseCycles() != 4 {
		t.Errorf("cycles = %d want 4", tl.SyncbaseCycles())
	}
	wantNum(t, doc, tl, 0.5, "r", "x", 5)
	wantNum(t, doc, tl, 1.5, "r", "x", 105)
	wantNum(t, doc, tl, 2.5, "r", "x", 5)
	wantNum(t, doc, tl, 101.5, "r", "x", 105) // long jump stays in phase
	// The regressing cycle (c ← d.begin-1s ← c.begin) must terminate.
	wantNum(t, doc, tl, 0.5, "z", "x", 5)
}

func TestTimingSeekPause(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="r" x="0"><animate attributeName="x" from="0" to="10" dur="10s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 5, "r", "x", 5)
	tl.Pause(5)
	wantNum(t, doc, tl, 8, "r", "x", 5)
	tl.SetCurrentTime(2, 8)
	wantNum(t, doc, tl, 9, "r", "x", 2)
	tl.Unpause(9)
	wantNum(t, doc, tl, 10, "r", "x", 3)
	if ct := tl.CurrentTime(10); math.Abs(ct-3) > 1e-9 {
		t.Errorf("getCurrentTime = %v want 3", ct)
	}
	tl.SetCurrentTime(7, 10)
	wantNum(t, doc, tl, 10, "r", "x", 7)
}

func TestCalcModes(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="d" x="0"><animate attributeName="x" values="0;10;20;30" dur="4s" calcMode="discrete"/></rect>
		<rect id="dk" x="0"><animate attributeName="x" values="0;10;20" keyTimes="0;0.1;0.9" dur="10s" calcMode="discrete"/></rect>
		<rect id="l" x="0"><animate attributeName="x" values="0;10;30" dur="2s"/></rect>
		<rect id="lk" x="0"><animate attributeName="x" values="0;10;30" keyTimes="0;0.8;1" dur="10s"/></rect>
		<rect id="p" x="0"><animate attributeName="x" values="0;10;30" dur="3s" calcMode="paced"/></rect>
		<rect id="s" x="0"><animate attributeName="x" values="0;100" keyTimes="0;1" keySplines="0.42 0 0.58 1" dur="1s" calcMode="spline"/></rect>
		<rect id="bad" x="0"><animate attributeName="x" values="0;100" keyTimes="0;0.5" dur="1s"/></rect>
		<rect id="sbad" x="0"><animate attributeName="x" values="0;100" dur="1s" calcMode="spline"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 0.5, "d", "x", 0)
	wantNum(t, doc, tl, 1.5, "d", "x", 10)
	wantNum(t, doc, tl, 3.9, "d", "x", 30)
	wantNum(t, doc, tl, 3.9, "dk", "x", 10)
	wantNum(t, doc, tl, 3.9, "l", "x", 0)
	tl2 := NewTimeline()
	tl2.Update(doc, 0)
	wantNum(t, doc, tl2, 0.5, "l", "x", 5)
	wantNum(t, doc, tl2, 1.5, "l", "x", 20)
	wantNum(t, doc, tl2, 0.5, "s", "x", 50) // symmetric ease at the midpoint
	if v := numAt(t, doc, tl2, 0.25, "s", "x"); !(v < 25 && v > 5) {
		t.Errorf("spline at 0.25 = %v, want ease-in-out", v)
	}
	wantNum(t, doc, tl2, 1.5, "p", "x", 15) // paced: total 30 over 3s
	wantNum(t, doc, tl2, 4, "lk", "x", 5)
	wantNum(t, doc, tl2, 9, "lk", "x", 20)
	wantNum(t, doc, tl2, 9, "dk", "x", 20)
	if v := valAt(t, doc, tl2, 9.5, "bad", "x"); v != "base:0" {
		t.Errorf("invalid keyTimes should disable the animation, got %q", v)
	}
	if v := valAt(t, doc, tl2, 9.5, "sbad", "x"); v != "base:0" {
		t.Errorf("spline without keySplines should be disabled, got %q", v)
	}
}

func TestAdditiveToBy(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<rect id="add" x="10"><animate attributeName="x" from="0" to="10" dur="1s" additive="sum"/></rect>
		<rect id="to" x="10"><animate attributeName="x" to="20" dur="1s"/></rect>
		<rect id="by" x="10"><animate attributeName="x" by="10" dur="1s"/></rect>
		<rect id="fb" x="10"><animate attributeName="x" from="5" by="10" dur="1s"/></rect>
		<rect id="two" x="0">
			<animate attributeName="x" from="0" to="100" dur="1s"/>
			<animate attributeName="x" from="0" to="10" dur="1s" additive="sum"/>
		</rect>
		<rect id="rep" x="0">
			<animate attributeName="x" from="0" to="100" dur="1s"/>
			<animate attributeName="x" from="0" to="10" dur="1s"/>
		</rect>
		<rect id="c" fill="#000000"><animate attributeName="fill" from="#000000" to="#ff0000" dur="1s"/></rect>
		<rect id="setr" fill="red"><set attributeName="fill" to="blue" begin="0.5s"/></rect>
	</svg>`)
	wantNum(t, doc, tl, 0.5, "add", "x", 15)
	wantNum(t, doc, tl, 0.5, "to", "x", 15)
	wantNum(t, doc, tl, 0.5, "by", "x", 15)
	wantNum(t, doc, tl, 0.5, "fb", "x", 10)
	wantNum(t, doc, tl, 0.5, "two", "x", 55)
	wantNum(t, doc, tl, 0.5, "rep", "x", 5)
	if v := valAt(t, doc, tl, 0.5, "c", "fill"); v != "rgb(128,0,0)" {
		t.Errorf("color = %q", v)
	}
	if v := valAt(t, doc, tl, 0.4, "setr", "fill"); v != "base:red" {
		t.Errorf("set before begin = %q", v)
	}
	if v := valAt(t, doc, tl, 0.6, "setr", "fill"); v != "blue" {
		t.Errorf("set = %q", v)
	}
}

func TestInterpolateTypes(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<path id="p" d="M0 0 L10 10"><animate attributeName="d" from="M0 0 L10 10" to="m10,10 l10,10" dur="1s"/></path>
		<path id="pbad" d="M0 0 L10 10"><animate attributeName="d" from="M0 0 L10 10" to="M0 0 H5 V5" dur="1s"/></path>
		<polygon id="pts" points="0,0 10,0"><animate attributeName="points" from="0,0 10,0" to="10 10 20 10" dur="1s"/></polygon>
		<rect id="len" width="1in"><animate attributeName="width" from="1in" to="48px" dur="1s"/></rect>
		<rect id="vb"><animate attributeName="viewBox" from="0 0 10 10" to="10 10 20 20" dur="1s"/></rect>
		<rect id="str" visibility="visible"><animate attributeName="visibility" values="visible;hidden" dur="1s"/></rect>
		<g id="g"><animateTransform attributeName="transform" type="scale" from="1" to="3" dur="1s"/></g>
		<g id="g2" transform="translate(5)"><animateTransform attributeName="transform" type="rotate" from="0 5 5" to="90 5 5" dur="1s" additive="sum"/></g>
	</svg>`)
	if v := valAt(t, doc, tl, 0.5, "p", "d"); v != "M5 5L15 15" {
		t.Errorf("path = %q", v)
	}
	if v := valAt(t, doc, tl, 0.25, "pbad", "d"); v != "M0 0 L10 10" {
		t.Errorf("incompatible path should be discrete: %q", v)
	}
	if v := valAt(t, doc, tl, 0.5, "pts", "points"); v != "5 5 15 5" {
		t.Errorf("points = %q", v)
	}
	wantNum(t, doc, tl, 0.5, "len", "width", 72)
	if v := valAt(t, doc, tl, 0.5, "vb", "viewBox"); v != "5 5 15 15" {
		t.Errorf("viewBox = %q", v)
	}
	if v := valAt(t, doc, tl, 0.25, "str", "visibility"); v != "visible" {
		t.Errorf("visibility = %q", v)
	}
	if v := valAt(t, doc, tl, 0.75, "str", "visibility"); v != "hidden" {
		t.Errorf("visibility = %q", v)
	}
	if v := valAt(t, doc, tl, 0.5, "g", "transform"); v != "scale(2 2)" {
		t.Errorf("transform = %q", v)
	}
	if v := valAt(t, doc, tl, 0.5, "g2", "transform"); v != "translate(5) rotate(45 5 5)" {
		t.Errorf("additive transform = %q", v)
	}
}

func motionAt(t *testing.T, doc *dom.Document, tl *Timeline, now float64, id string) geom.Matrix {
	t.Helper()
	tl.Update(doc, now)
	s := tl.snapshot()
	n := doc.GetElementByID(id)
	m, ok := motionMatrix(s.attrs[n][motionKey])
	if !ok {
		t.Fatalf("t=%v: %s has no motion", now, id)
	}
	return m
}

func TestAnimateMotion(t *testing.T) {
	doc, tl := animDoc(t, svgOpen+`
		<path id="mp" d="M0,0 L100,0 L100,100"/>
		<rect id="a"><animateMotion path="M0,0 L100,0 L100,100" dur="2s"/></rect>
		<rect id="b"><animateMotion dur="2s" rotate="auto"><mpath href="#mp"/></animateMotion></rect>
		<rect id="c"><animateMotion path="M0,0 L10,0 L100,0" dur="2s" calcMode="linear"/></rect>
		<rect id="d"><animateMotion path="M0,0 L100,0" keyPoints="0;0.5;1" keyTimes="0;0.8;1" calcMode="linear" dur="1s"/></rect>
		<rect id="e"><animateMotion values="0,0; 10,0; 10,10" dur="2s" rotate="auto-reverse"/></rect>
		<rect id="f"><animateMotion from="0,0" to="100,50" dur="1s"/></rect>
		<rect id="g"><animateMotion path="M0,0 L10,0" dur="1s" repeatCount="3" accumulate="sum" fill="freeze"/></rect>
		<rect id="h"><animateMotion path="M0,0 L100,0" rotate="45" dur="1s"/></rect>
	</svg>`)
	pt := func(m geom.Matrix) geom.Point { return m.Apply(geom.Point{}) }
	near := func(name string, got, want geom.Point) {
		t.Helper()
		if math.Abs(got.X-want.X) > 0.1 || math.Abs(got.Y-want.Y) > 0.1 {
			t.Errorf("%s = %v want %v", name, got, want)
		}
	}
	near("a@0.5", pt(motionAt(t, doc, tl, 0.5, "a")), geom.Pt(50, 0))
	near("a@1.5", pt(motionAt(t, doc, tl, 1.5, "a")), geom.Pt(100, 50))
	m := motionAt(t, doc, tl, 1.5, "b")
	near("b@1.5", pt(m), geom.Pt(100, 50))
	if ang := math.Atan2(m.B, m.A); math.Abs(ang-math.Pi/2) > 1e-6 {
		t.Errorf("rotate=auto angle = %v", ang)
	}
	// linear: each segment gets equal time.
	near("c@0.5", pt(motionAt(t, doc, tl, 0.5, "c")), geom.Pt(5, 0))
	near("c@1.5", pt(motionAt(t, doc, tl, 1.5, "c")), geom.Pt(55, 0))
	near("d@0.4", pt(motionAt(t, doc, tl, 0.4, "d")), geom.Pt(25, 0))
	near("d@0.9", pt(motionAt(t, doc, tl, 0.9, "d")), geom.Pt(75, 0))
	m = motionAt(t, doc, tl, 0.5, "e")
	near("e@0.5", pt(m), geom.Pt(5, 0))
	if ang := math.Atan2(m.B, m.A); math.Abs(math.Abs(ang)-math.Pi) > 1e-6 {
		t.Errorf("auto-reverse angle = %v", ang)
	}
	near("f@0.5", pt(motionAt(t, doc, tl, 0.5, "f")), geom.Pt(50, 25))
	near("g@1.5", pt(motionAt(t, doc, tl, 1.5, "g")), geom.Pt(15, 0))
	near("g@5", pt(motionAt(t, doc, tl, 5, "g")), geom.Pt(30, 0))
	_ = pt(motionAt(t, doc, tl, 0.5, "h"))
}

func TestAnimationLimits(t *testing.T) {
	old := MaxAnimations
	MaxAnimations = 3
	defer func() { MaxAnimations = old }()
	var b strings.Builder
	b.WriteString(svgOpen)
	for i := 0; i < 10; i++ {
		b.WriteString(`<rect id="r` + strconv.Itoa(i) + `" x="0"><animate attributeName="x" from="0" to="10" dur="1s"/></rect>`)
	}
	b.WriteString(`</svg>`)
	doc, tl := animDoc(t, b.String())
	wantNum(t, doc, tl, 0.5, "r2", "x", 5)
	wantNum(t, doc, tl, 0.5, "r5", "x", 0)
	if !tl.Overloaded() {
		t.Error("expected overload flag")
	}
}

func TestAnimationHostile(t *testing.T) {
	// Deep syncbase chains, self references, zero-ish durations and huge
	// repeat counts must terminate quickly.
	var b strings.Builder
	b.WriteString(svgOpen + `<rect id="r" x="0">`)
	b.WriteString(`<animate id="a0" attributeName="x" from="0" to="1" begin="0;a0.end" dur="0.001s"/>`)
	for i := 1; i < 200; i++ {
		b.WriteString(`<animate id="a` + strconv.Itoa(i) + `" attributeName="x" from="0" to="1" begin="a` + strconv.Itoa(i-1) + `.begin; a` + strconv.Itoa(i) + `.begin" end="a` + strconv.Itoa(i-1) + `.end" dur="1ms" repeatCount="1e9"/>`)
	}
	b.WriteString(`<animate id="s" attributeName="x" from="0" to="1" begin="s.begin; s.end-1s; 0" dur="1s"/>`)
	b.WriteString(`</rect></svg>`)
	doc, tl := animDoc(t, b.String())
	for _, now := range []float64{0.5, 10, 1e6, 5} {
		tl.Update(doc, now)
	}
	tl.SetCurrentTime(1e12, 5)
	tl.Update(doc, 6)
	_ = RenderDocumentAt(doc, 50, 50, nil, 1e9)
}

func TestRenderFramesAt(t *testing.T) {
	src := `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="40">
		<rect id="r" x="0" y="0" width="20" height="20" fill="red">
			<animate attributeName="x" from="0" to="80" dur="2s" fill="freeze"/>
			<animate attributeName="fill" values="red;blue" dur="2s" calcMode="discrete" fill="freeze"/>
		</rect>
		<circle r="5" cx="0" cy="30" fill="lime"><animateMotion path="M5,0 H95" dur="2s"/></circle>
		<rect x="40" y="20" width="20" height="20" fill="black" opacity="1">
			<set attributeName="opacity" to="0" begin="1s"/>
		</rect>
	</svg>`
	doc := parseSVG(t, src)
	f0 := RenderDocumentAt(doc, 100, 40, nil, 0)
	f1 := RenderDocumentAt(doc, 100, 40, nil, 1)
	f2 := RenderDocumentAt(doc, 100, 40, nil, 2.5)
	wantPx(t, f0, 10, 10, red, 2)
	wantPx(t, f1, 10, 10, color0, 2)
	wantPx(t, f1, 50, 10, blue, 2) // x=40, second half: blue
	wantPx(t, f2, 90, 10, blue, 2) // frozen
	wantPx(t, f0, 5, 30, lime, 2)
	wantPx(t, f1, 50, 30, lime, 2)
	wantPx(t, f2, 2, 30, lime, 2) // motion removed: back at cx=0
	wantPx(t, f0, 50, 35, black, 2)
	wantPx(t, f1, 50, 35, color0, 2)
	// Going back in time works (timeline replay).
	again := RenderDocumentAt(doc, 100, 40, nil, 0)
	if !sameImage(f0, again) {
		t.Error("frame 0 differs after rendering later frames")
	}
	if sameImage(f0, f1) {
		t.Error("frames 0 and 1 are identical")
	}
	// The DOM is not modified.
	if doc.GetElementByID("r").GetAttr("x") != "0" {
		t.Error("animation mutated the DOM")
	}
	// Static rendering ignores animations.
	st := RenderDocument(doc, 100, 40, nil)
	wantPx(t, st, 2, 30, lime, 2)
	wantPx(t, st, 8, 30, color0, 2)
}

var color0 = color.NRGBA{}

func sameImage(a, b *image.RGBA) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	for i := range a.Pix {
		if a.Pix[i] != b.Pix[i] {
			return false
		}
	}
	return true
}

func TestRenderTimelineAttached(t *testing.T) {
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="40">
		<rect width="40" height="40" fill="red"><animate attributeName="fill" to="lime" dur="1s" fill="freeze" begin="indefinite" id="a"/></rect></svg>`)
	rs := style.NewResolver(doc)
	tl := NewTimeline()
	AttachTimeline(rs, tl)
	tl.Update(doc, 10)
	draw := func() *image.RGBA {
		img := image.NewRGBA(image.Rect(0, 0, 40, 40))
		Render(gfx.NewCanvas(img), doc.DocumentElement(), rs, nil, geom.RectXYWH(0, 0, 40, 40))
		return img
	}
	wantPx(t, draw(), 20, 20, red, 2)
	if err := tl.BeginElement(doc.GetElementByID("a"), 10); err != nil {
		t.Fatal(err)
	}
	if !tl.Update(doc, 12) {
		t.Error("Update did not report a change")
	}
	wantPx(t, draw(), 20, 20, lime, 2)
	if tl.Update(doc, 13) {
		t.Error("frozen animation reported a change")
	}
	if HitTest(doc.DocumentElement(), rs, geom.RectXYWH(0, 0, 40, 40), geom.Pt(5, 5)) == nil {
		t.Error("hit test failed")
	}
	AttachTimeline(rs, nil)
	wantPx(t, draw(), 20, 20, red, 2)
}

func TestRenderAnimatedHitTest(t *testing.T) {
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100">
		<rect id="r" x="0" y="0" width="10" height="10"><animate attributeName="x" from="0" to="90" dur="1s" fill="freeze"/></rect></svg>`)
	rs := style.NewResolver(doc)
	tl := NewTimeline()
	AttachTimeline(rs, tl)
	tl.Update(doc, 0)
	tl.Update(doc, 2)
	vp := geom.RectXYWH(0, 0, 100, 100)
	if HitTest(doc.DocumentElement(), rs, vp, geom.Pt(5, 5)) != nil {
		t.Error("hit at the base position")
	}
	if HitTest(doc.DocumentElement(), rs, vp, geom.Pt(95, 5)) == nil {
		t.Error("no hit at the animated position")
	}
}

func TestInlineSVGAnimationInHTML(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(`<!DOCTYPE html><body><svg id="s" width="40" height="20">
		<rect width="20" height="20" style="fill: rgb(255,0,0)"><animate attributeName="fill" to="blue" dur="1s" fill="freeze"/></rect>
		<rect x="20" width="20" height="20" fill="black"><animate attributeName="opacity" from="1" to="0" dur="1s" fill="freeze"/></rect>
	</svg></body>`), html.ParseOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs := style.NewResolver(doc)
	tl := NewTimeline()
	AttachTimeline(rs, tl)
	tl.Update(doc, 100)
	tl.Update(doc, 100.5)
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	Render(gfx.NewCanvas(img), doc.GetElementByID("s"), rs, nil, geom.RectXYWH(0, 0, 40, 20))
	wantPx(t, img, 10, 10, color.NRGBA{128, 0, 128, 255}, 3) // to-animation from the computed base
	if a := px(img, 30, 10).A; a < 120 || a > 136 {
		t.Errorf("opacity half-way alpha %d", a)
	}
}

func TestAnimationExponentialDAG(t *testing.T) {
	// Each layer depends on both nodes of the previous layer with offsets
	// that make every arrival change the interval: without a work budget
	// this is 2^layers propagations.
	var b strings.Builder
	b.WriteString(svgOpen + `<rect id="r" x="0">`)
	b.WriteString(`<animate id="l0a" attributeName="x" from="0" to="1" begin="0" dur="1s"/><animate id="l0b" attributeName="x" from="0" to="1" begin="0" dur="1s"/>`)
	for i := 1; i < 60; i++ {
		p := strconv.Itoa(i - 1)
		for _, s := range []string{"a", "b"} {
			b.WriteString(`<animate id="l` + strconv.Itoa(i) + s + `" attributeName="x" from="0" to="1" begin="l` + p + `a.begin+1s; l` + p + `b.begin+0.5s; l` + p + `a.end-0.25s" dur="1s"/>`)
		}
	}
	b.WriteString(`</rect></svg>`)
	doc := parseSVG(t, b.String())
	start := time.Now()
	tl := NewTimeline()
	tl.Update(doc, 0)
	tl.Update(doc, 30)
	if d := time.Since(start); d > raceSlowdown*5*time.Second {
		t.Fatalf("took %v", d)
	}
}
