package engine

import (
	"strings"
	"testing"
	"time"
)

// A textarea holding one unbroken 10,000-character line (no spaces) must
// load, take focus, accept keystrokes and move its caret quickly
// (Android dogfood: such a field kept the event loop busy for over 10 s;
// the caret geometry re-measured the whole line prefix for every
// character, and the soft wrap measured it per break candidate).
func TestTextareaLongUnbrokenLine(t *testing.T) {
	long := strings.Repeat("a", 10000)
	t0 := time.Now()
	tp := loadPage(t, `<textarea id=ta style="width:300px;height:120px">`+long+`</textarea>`)
	tp.idle()
	load := time.Since(t0)
	t1 := time.Now()
	tp.click("ta")
	tp.key("End", mCtrl)
	tp.typeText("b")
	tp.idle()
	tp.idle()
	typ := time.Since(t1)
	wantJS(t, tp, "ta.value.length", "10001")
	t2 := time.Now()
	for range 5 {
		tp.typeText("c")
		tp.key("ArrowLeft", 0)
	}
	tp.key("Home", mCtrl)
	tp.typeText("d")
	tp.idle()
	tp.idle()
	more := time.Since(t2)
	wantJS(t, tp, "ta.value.length", "10007")
	// the caret follows the painted soft wrap: the long word is broken
	// into lines of the field's width (overflow-wrap: break-word)
	tp.do(func(d *Doc) {
		n := d.ds.doc.GetElementByID("ta")
		g, ok := d.ds.fieldGeometry(n)
		if !ok {
			t.Fatal("no field geometry")
		}
		r := []rune(n.Value())
		lines := wrapLines(&g, r)
		if len(lines) < 100 || lines[len(lines)-1][1] != len(r) {
			t.Fatalf("%d lines, last %v of %d", len(lines), lines[len(lines)-1], len(r))
		}
		end := d.ds.caretRect(n, g, r, len(r))
		if end.Min.X > g.content.Max.X+1 || end.Min.Y < g.content.Min.Y+float64(len(lines)-2)*g.lineH {
			t.Errorf("caret at the end %v, content %v, %d lines of %v", end, g.content, len(lines), g.lineH)
		}
	})
	t.Logf("10k-char textarea line: load+render %v, click+type %v, 12 more keys %v", load, typ, more)
	if load > 4*time.Second || typ > 2*time.Second || more > 2*time.Second {
		t.Errorf("too slow: load %v, click+type %v, more keys %v", load, typ, more)
	}
}

// A 100,000-character unbroken word in a block (one overflowing line
// with overflow-wrap normal; broken anywhere with overflow-wrap:anywhere
// or word-break:break-all) lays out and paints in bounded time.
func TestDivLongUnbrokenWord(t *testing.T) {
	long := strings.Repeat("x", 100000)
	for _, st := range []string{"", "overflow-wrap:anywhere", "overflow-wrap:break-word", "word-break:break-all"} {
		t0 := time.Now()
		tp := loadPage(t, `<div id=d style="width:300px;`+st+`">`+long+`</div>`)
		tp.idle()
		el := time.Since(t0)
		t.Logf("100k-char word %q: load+render %v", st, el)
		if el > 6*time.Second {
			t.Errorf("%q: too slow: %v", st, el)
		}
	}
}
