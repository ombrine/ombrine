package css_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/style"
)

// Regression tests for the independent review (Neon) of css/ that need a
// real DOM (see TODO.md).

var red = css.Color{R: 255, A: 255}

func neonStyleAll(doc *dom.Document, r *style.Resolver) {
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			r.Style(n)
		}
		return true
	})
}

func neonWithin(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

func heapMiB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

// H1: a value that is a single var() shares the referenced tokens, and
// fresh substituted custom-property tokens kept by cached styles are
// bounded per engine (a 2^16-token doubling chain copied by 10 properties
// on every element used to keep ~65 MiB per element).
func TestNeonH1VarRetention(t *testing.T) {
	var b strings.Builder
	b.WriteString(":root{--v0:a a;")
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&b, "--v%d:var(--v%d) var(--v%d);", i, i-1, i-1)
	}
	b.WriteString("--small:var(--v0) b;}div{--alias:var(--v14);--alias2:var( --v14 , x );")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "--y%d:var(--v13) a;", i)
	}
	b.WriteString("}")
	const nDivs = 12
	src := `<!DOCTYPE html><style>` + b.String() + `</style><body>` + strings.Repeat("<div></div>", nDivs) + `</body>`

	base := heapMiB()
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	neonStyleAll(doc, r)
	retained := heapMiB() - base

	root := r.Style(doc.DocumentElement())
	v14, ok := root.Custom.Get("--v14")
	if !ok || len(v14) != 1<<16-1 {
		t.Fatalf("--v14: ok=%v len=%d", ok, len(v14))
	}
	div := doc.Body().FirstChild
	ds := r.Style(div)
	for _, name := range []string{"--alias", "--alias2"} {
		a, ok := ds.Custom.Get(name)
		if !ok || len(a) != len(v14) || &a[0] != &v14[0] {
			t.Errorf("%s does not share --v14's tokens (ok=%v len=%d)", name, ok, len(a))
		}
	}
	if v, ok := ds.Custom.Get("--small"); !ok || len(v) != 5 {
		t.Errorf("--small: ok=%v len=%d", ok, len(v))
	}
	if _, ok := ds.Custom.Get("--y1"); !ok {
		t.Errorf("first large copy should fit the budget")
	}
	// the elements share one computed set (customcache.go): the copies
	// are made once, so the budget is never exhausted
	last := r.Style(doc.Body().LastChild)
	if y1, ok := ds.Custom.Get("--y10"); !ok {
		t.Errorf("--y10 missing on the first div")
	} else if y2, ok := last.Custom.Get("--y10"); !ok || &y1[0] != &y2[0] {
		t.Errorf("the last element does not share the first one's --y10 (ok=%v)", ok)
	}
	t.Logf("retained %.1f MiB for %d elements", retained, nDivs)
	if retained > 300 {
		t.Errorf("retained %.1f MiB for %d elements; want the per-engine bound (~110 MiB)", retained, nDivs)
	}

	// dropped styles release their budget (after collection)
	r.InvalidateStyles()
	for i := 0; i < 100; i++ {
		heapMiB()
		time.Sleep(10 * time.Millisecond)
		r.InvalidateStyles()
		if _, ok := r.Style(doc.Body().FirstChild).Custom.Get("--y1"); ok {
			runtime.KeepAlive(r)
			return
		}
	}
	t.Errorf("budget not released after the styles were dropped")
}

// H2: :host(), ::slotted() and ::part() matching shares the element's
// interrupt.
func TestNeonH2HostInterrupt(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><div id=host>`)
	for i := 0; i < 4000; i++ {
		sb.WriteString(`<span></span>`)
	}
	sb.WriteString(`</div>`)
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	host := doc.GetElementByID("host")
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	st := doc.CreateElement("style")
	st.SetTextContent(`:host(:has(b)){color:red}`)
	sr.AppendChild(st)
	r := style.NewResolver(doc)
	r.Style(doc.DocumentElement())
	polls := 0
	r.Engine.Interrupt = func() bool { polls++; return true }
	r.Engine.Compute(style.Element(host), nil, nil, css.PseudoNone)
	if polls == 0 {
		t.Errorf(":host(:has(b)) over 4000 children never polled Interrupt")
	}
}

// H4: @scope matching walks the ancestors once per element (it was
// O(depth^2) per element) and polls the interrupt.
func TestNeonH4ScopeLinear(t *testing.T) {
	const depth = 1500
	doc := html.ParseString(`<!DOCTYPE html><style>@scope (.r) to (.lim) { div.r.never { color: red; } div.r.hit { color: red } }</style><body></body>`, html.ParseOptions{})
	cur := doc.Body()
	for i := 0; i <= depth; i++ {
		d := doc.CreateElement("div")
		d.SetAttribute("class", "r")
		cur.AppendChild(d)
		cur = d
	}
	cur.SetAttribute("class", "r hit")
	cur.SetAttribute("id", "h")
	r := style.NewResolver(doc)
	neonWithin(t, 10*time.Second, "deep @scope", func() { neonStyleAll(doc, r) })
	if c := r.Style(doc.GetElementByID("h")).Color; c != red {
		t.Errorf("#h color %v", c)
	}

	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>@scope (:has(b)) to (.lim) { div { color: red; } }</style><body><div id=d>`)
	for i := 0; i < 4000; i++ {
		sb.WriteString(`<span></span>`)
	}
	sb.WriteString(`</div></body>`)
	doc = html.ParseString(sb.String(), html.ParseOptions{})
	r = style.NewResolver(doc)
	r.Style(doc.DocumentElement())
	polls := 0
	r.Engine.Interrupt = func() bool { polls++; return true }
	r.Engine.Compute(style.Element(doc.GetElementByID("d")), nil, nil, css.PseudoNone)
	if polls == 0 {
		t.Errorf("@scope root :has() never polled Interrupt")
	}
}

// H4/M7: @scope semantics (limits, :scope in limits, nested @scope, the
// nth-child "of S" cache across candidate roots). Expectations checked
// against Chromium 156 except where noted.
func TestNeonScopeSemantics(t *testing.T) {
	cases := []struct {
		css, body string
		want      map[string]bool // id -> red
	}{
		{`@scope (.r) to (.lim) { p { color: red } }`,
			`<div class=r><p id=a></p><div class=lim><p id=b></p></div><p id=c class=lim></p></div><p id=d></p>`,
			map[string]bool{"a": true, "b": false, "c": false, "d": false}},
		{`@scope (.r) { :scope { color: red } }`,
			`<div class=r id=a><div class=r id=b></div></div><div id=c></div>`,
			map[string]bool{"a": true, "b": true, "c": false}},
		{`@scope (.r) to (:scope > .lim) { p { color: red } }`,
			`<div class=r><div class=lim><p id=a></p></div><div><div class=lim><p id=b></p></div></div></div>`,
			map[string]bool{"a": false, "b": true}},
		// a limit between the roots: the outer root does not reach past it
		{`@scope (.r) to (.lim) { p { color: red } }`,
			`<div class=r><div class=lim><div><p id=a></p></div></div></div>`,
			map[string]bool{"a": false}},
		{`@scope (.outer) { @scope (.inner) { p { color: red } } }`,
			`<div class=inner><p id=a></p></div><div class=outer><div class=inner><p id=b></p></div></div><div class="outer inner"><p id=c></p></div>`,
			map[string]bool{"a": false, "b": true, "c": false}},
		{`@scope (.outer) to (.stop) { @scope (.inner) { p { color: red } } }`,
			`<div class=outer><div class=stop><div class=inner><p id=a></p></div></div><div class=inner><p id=b></p></div></div>`,
			map[string]bool{"a": false, "b": true}},
		{`@scope (.outer) { @scope (:scope > .inner) { p { color: red } } }`,
			`<div class=outer><div class=inner><p id=a></p></div><div><div class=inner><p id=b></p></div></div></div>`,
			map[string]bool{"a": true, "b": false}},
		{`@scope (.outer) to (.stop) { @scope (.inner) { p { color: red } } }`,
			`<div class=outer><div class=inner><div class=stop><p id=a></p></div></div></div>`,
			map[string]bool{"a": false}},
		{`@scope (.outer) { @scope (.inner) to (.lim) { p { color: red } } }`,
			`<div class=outer><div class=inner><p id=a></p><div class=lim><p id=b></p></div></div></div>`,
			map[string]bool{"a": true, "b": false}},
		// per spec each candidate root is tried on its own; Chromium 156
		// answers false here (its nth-index cache ignores the scope root),
		// every other case agrees with it
		{`@scope (.r) { :scope.a .y:nth-child(1 of :scope > .x, .y) { color: red; } }`,
			`<div class="r a"><div class="r"><span class="x">1</span><span class="y" id=t>2</span></div></div>`,
			map[string]bool{"t": true}},
		{`@scope (.r) { div { color: red } }`,
			`<div class=r id=a><div id=b></div></div>`,
			map[string]bool{"a": false, "b": true}},
	}
	for _, c := range cases {
		doc := html.ParseString(`<!DOCTYPE html><style>`+c.css+`</style><body>`+c.body+`</body>`, html.ParseOptions{})
		r := style.NewResolver(doc)
		for id, want := range c.want {
			if got := r.Style(doc.GetElementByID(id)).Color == red; got != want {
				t.Errorf("%s\n%s: #%s red=%v, want %v", c.css, c.body, id, got, want)
			}
		}
	}
}

// L1: class lists split on ASCII whitespace only, in the rule index and
// the ancestor filter too.
func TestNeonL1NBSPClass(t *testing.T) {
	doc := html.ParseString("<!DOCTYPE html><style>.a\\a0 b .c\\a0 d { color: rgb(255,0,0); } .e { font-weight: 700 }</style><div class=\"a\u00a0b\"><span id=s class=\"c\u00a0d\">hi</span><i id=i class=\"e\u00a0f\"></i></div>", html.ParseOptions{})
	r := style.NewResolver(doc)
	if c := r.Style(doc.GetElementByID("s")).Color; c != red {
		t.Errorf("NBSP class selector did not match through the engine: %v", c)
	}
	if w := r.Style(doc.GetElementByID("i")).FontWeight; w == 700 {
		t.Errorf(".e matched class \"e\\u00a0f\"")
	}
	l, _ := css.ParseSelector(`[class~="c\a0 d"]`)
	if !l.Matches(style.Element(doc.GetElementByID("s"))) {
		t.Errorf("~= split on NBSP")
	}
}
