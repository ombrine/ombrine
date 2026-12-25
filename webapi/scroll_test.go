package webapi_test

import (
	"testing"

	"browser/dom"
	"browser/webapi"
	"browser/webapi/webapitest"
)

type smoothCall struct {
	kind       string
	node       *dom.Node
	x, y       float64
	hasX, hasY bool
	rel        bool
	behavior   webapi.ScrollBehavior
}

type smoothFakeHost struct {
	*webapitest.Host
	calls []smoothCall
	siv   []webapi.ScrollIntoViewOptions
}

func (h *smoothFakeHost) ScrollViewport(x, y float64, hasX, hasY, rel bool, b webapi.ScrollBehavior) {
	h.calls = append(h.calls, smoothCall{kind: "vp", x: x, y: y, hasX: hasX, hasY: hasY, rel: rel, behavior: b})
}

func (h *smoothFakeHost) ScrollElement(n *dom.Node, x, y float64, hasX, hasY, rel bool, b webapi.ScrollBehavior) {
	h.calls = append(h.calls, smoothCall{kind: "el", node: n, x: x, y: y, hasX: hasX, hasY: hasY, rel: rel, behavior: b})
}

func (h *smoothFakeHost) ScrollIntoView(n *dom.Node, o webapi.ScrollIntoViewOptions) {
	h.siv = append(h.siv, o)
}

func TestScrollBehaviorOptionsAndErrors(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	fh := &smoothFakeHost{Host: e.Host}
	w := webapi.NewWindow(fh, webapi.Options{})
	defer w.Close()

	mustEval := func(src string) string {
		t.Helper()
		v, err := w.Eval(src)
		if err != nil {
			t.Fatalf("eval %q: %v", src, err)
		}
		return w.Runtime().ToGoString(v)
	}

	mustEval(`window.scrollTo({top: 300, behavior: 'smooth'})`)
	mustEval(`window.scrollBy({left: 20, behavior: 'instant'})`)
	mustEval(`window.scroll(10, 40)`)
	mustEval(`d.scrollTo({left: 50, top: 60, behavior: 'smooth'})`)
	mustEval(`d.scrollTop = 70`)
	mustEval(`d.scrollLeft = 80`)
	mustEval(`window.scrollTo(NaN, 100)`)
	mustEval(`window.scrollTo({left: Infinity, top: 50})`)
	mustEval(`d.scrollIntoView({block: 'center', inline: 'end', behavior: 'smooth'})`)

	if len(fh.calls) != 8 {
		t.Fatalf("got %d scroll calls, want 8: %+v", len(fh.calls), fh.calls)
	}
	want := []smoothCall{
		{kind: "vp", x: 0, y: 300, hasX: false, hasY: true, rel: false, behavior: webapi.ScrollBehaviorSmooth},
		{kind: "vp", x: 20, y: 0, hasX: true, hasY: false, rel: true, behavior: webapi.ScrollBehaviorInstant},
		{kind: "vp", x: 10, y: 40, hasX: true, hasY: true, rel: false, behavior: webapi.ScrollBehaviorAuto},
		{kind: "el", x: 50, y: 60, hasX: true, hasY: true, rel: false, behavior: webapi.ScrollBehaviorSmooth},
		{kind: "el", x: 0, y: 70, hasX: false, hasY: true, rel: false, behavior: webapi.ScrollBehaviorAuto},
		{kind: "el", x: 80, y: 0, hasX: true, hasY: false, rel: false, behavior: webapi.ScrollBehaviorAuto},
		{kind: "vp", x: 0, y: 100, hasX: true, hasY: true, rel: false, behavior: webapi.ScrollBehaviorAuto},
		{kind: "vp", x: 0, y: 50, hasX: true, hasY: true, rel: false, behavior: webapi.ScrollBehaviorAuto},
	}
	for i, wc := range want {
		gc := fh.calls[i]
		if gc.kind != wc.kind || gc.x != wc.x || gc.y != wc.y || gc.hasX != wc.hasX || gc.hasY != wc.hasY || gc.rel != wc.rel || gc.behavior != wc.behavior {
			t.Errorf("call[%d] = %+v, want %+v", i, gc, wc)
		}
	}
	if len(fh.siv) != 1 || fh.siv[0].Behavior != webapi.ScrollBehaviorSmooth || fh.siv[0].Block != webapi.ScrollAlignCenter || fh.siv[0].Inline != webapi.ScrollAlignEnd {
		t.Fatalf("scrollIntoView calls = %+v", fh.siv)
	}

	// Dictionary members must be read in lexicographic order: behavior, left, top.
	gotOrder := mustEval(`(function(){
		var order = [];
		window.scrollTo({
			get top(){ order.push('top'); return 1; },
			get left(){ order.push('left'); return 2; },
			get behavior(){ order.push('behavior'); return 'auto'; }
		});
		return order.join(',');
	})()`)
	if gotOrder != "behavior,left,top" {
		t.Errorf("dictionary read order = %q, want %q", gotOrder, "behavior,left,top")
	}

	// Bad ScrollBehavior enum and bad 1-arg type throw TypeError.
	for _, bad := range []string{
		`window.scroll({behavior: 'bogus'})`,
		`window.scrollTo('bad')`,
		`window.scrollTo(1)`,
		`d.scrollTo({behavior: 'bogus'})`,
		`d.scrollTo('bad')`,
	} {
		if _, err := w.Eval(bad); err == nil {
			t.Errorf("%q did not throw TypeError", bad)
		}
	}
}

func TestFallbackScrollEndEvent(t *testing.T) {
	e := newEnv(t, `<div style="height:5000px"></div>`)
	check(t, e, `var R = [];
		document.addEventListener('scroll', function(ev){ R.push('s:' + ev.bubbles + ':' + ev.cancelable); });
		window.addEventListener('scrollend', function(ev){ R.push('e:' + (ev.target === document) + ':' + ev.bubbles + ':' + ev.cancelable); });
		scrollTo(0, 100); R.length`, "0")
	e.RunTasks()
	check(t, e, `R.join(',')`, "s:true:false,e:true:true:false")
	noErrors(t, e)
}
