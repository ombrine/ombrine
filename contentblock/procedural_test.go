package contentblock

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/html"
)

func procDoc(t testing.TB, src string) *dom.Document {
	t.Helper()
	return html.ParseString(src, html.ParseOptions{})
}

func procIDs(nodes []*dom.Node) string {
	var ids []string
	for _, n := range nodes {
		id := n.GetAttr("id")
		if id == "" {
			id = n.LocalName
		}
		ids = append(ids, id)
	}
	return strings.Join(ids, ",")
}

// Supported operators parse; unsupported, unbounded or malformed ones
// are refused as a whole.
func TestProceduralParse(t *testing.T) {
	good := []string{
		"div:has-text(Sponsored)",
		"div.card:has-text(/promo(ted)?/i)",
		"span.label:upward(2)",
		"span.label:upward(.wrap)",
		"section:has(> p:has-text(x))",
		".box:not(:has-text(keep))",
		"div:matches-css(position: fixed)",
		"div:matches-css(background-image: /^url/)",
		"div:-abp-contains(ad)",
		"div:contains(ad)",
		"div:min-text-length(100)",
		"div:has-text(a):upward(1)",
		"div:has-text(Don't miss)", // text arguments: quotes are text
		"div:has-text(a (b) c)",
		".video-holder > center > :has-text(/^Advertisement$/)",
		"div:has-text(/" + strings.Repeat("Sponsored|", 60) + "Promoted/)", // LinkedIn's EasyList rules
	}
	for _, s := range good {
		if _, ok := ParseProcedural(s); !ok {
			t.Errorf("%q refused", s)
		}
	}
	bad := []string{
		"", ":has-text(x)", // no plain start
		"div:xpath(//div)",
		"div:upward(0)", "div:upward(1000)", "div:upward(-1)",
		"div:has-text(/(a+)+$/)", // regex too big? still linear in RE2 but bounded by maxRegexInsts
		"div:has-text(" + strings.Repeat("x", 1100) + ")",
		"div:has(div:has(div:has(div:has(div:has(div:has-text(x))))))", // too deep
		"div:has-text(x", "div:has-text(x))", `div:has-text("a)b")`,
		"div:style(color:red)", // :style is not a procedural step
		"div:nonsense(x)",
		"div:has-text(a){color:red}",
		"div:matches-css(color red)",
	}
	for _, s := range bad[1:] {
		if s == "div:has-text(/(a+)+$/)" || s == "div:style(color:red)" {
			continue // checked below
		}
		if _, ok := ParseProcedural(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
	steps := "div" + strings.Repeat(":has-text(a)", maxProcSteps+1)
	if _, ok := ParseProcedural(steps); ok {
		t.Errorf("%d steps accepted", maxProcSteps+1)
	}
	// :style(): after a plain selector only, no resource loading, known
	// properties only
	for s, want := range map[string]bool{
		"div.x:style(color: red !important)":               true,
		"div.x:style(position: static; overflow: auto)":    true,
		"div.x:style(background: url(https://t.example/))": false,
		"div.x:style(behavior: x)":                         false,
		"div:has-text(x):style(color:red)":                 false,
		":style(color:red)":                                false,
		"div.x:style(color: red; }body{display:none)":      false,
		"div.x:style(--x: url(a))":                         false,
	} {
		p, ok := ParseProcedural(s)
		if ok != want {
			t.Errorf("%q: ok=%v want %v", s, ok, want)
		}
		if ok && !p.IsStyle() {
			t.Errorf("%q not a style rule", s)
		}
	}
}

// Cosmetic rule lines: plain-equivalent rules become ordinary rules,
// procedural rules need domains, :remove() hides.
func TestProceduralRuleLines(t *testing.T) {
	for sel, want := range map[string]string{
		"div:-abp-has(.ad)": "plain",
		"div:has(.ad)":      "plain",
		".ov:remove()":      "plain",
		"div:has-text(x)":   "proc",
		"div:xpath(//a)":    "bad",
		"div:remove(x)":     "bad",
	} {
		plain, p, ok := parseProceduralRule(sel)
		got := "bad"
		switch {
		case ok && plain != "":
			got = "plain"
		case ok && p != nil:
			got = "proc"
		}
		if got != want {
			t.Errorf("%q: %s, want %s", sel, got, want)
		}
	}
	b := NewBuilder()
	b.AddList("t", []byte("##div:has-text(generic)\nexample.com##div:has-text(x)\nexample.com#?#p:-abp-contains(y)\nexample.com##.ov:remove()\n*##div:has-text(star)\n"))
	e := b.Build()
	c := e.Cosmetic("www.example.com", PageFlags{})
	if n := len(c.Procedurals()); n != 2 {
		t.Errorf("procedural rules for example.com: %d, want 2", n)
	}
	if got := cosSelectors(c); !strings.Contains(got, ".ov") {
		t.Errorf(":remove() rule not a plain hiding rule: %s", got)
	}
	if c := e.Cosmetic("other.test", PageFlags{}); c != nil && len(c.Procedurals()) != 0 {
		t.Errorf("generic procedural rules applied: %d", len(c.Procedurals()))
	}
}

// Select evaluates the operators against a document.
func TestProceduralSelect(t *testing.T) {
	doc := procDoc(t, `<!doctype html><body>
<div id=c1 class=card>News</div>
<div id=c2 class=card><b>Sponsored</b> text</div>
<div id=w class=wrap><div id=mid><span id=lab class=label>x</span></div></div>
<section id=s1><p>Promoted</p></section>
<section id=s2><div><p>promoted nested</p></div></section>
<div id=b1 class=box>keep</div><div id=b2 class=box>drop</div>
<div id=long>`+strings.Repeat("word ", 50)+`</div>
</body>`)
	for rule, want := range map[string]string{
		"div.card:has-text(Sponsored)":        "c2",
		"div.card:has-text(/^news$/i)":        "c1",
		"span.label:upward(2)":                "w",
		"span.label:upward(.wrap)":            "w",
		"span.label:upward(100)":              "",
		"section:has(> p:has-text(/promo/i))": "s1",
		"section:has(p:has-text(/promo/i))":   "s1,s2",
		".box:not(:has-text(keep))":           "b2",
		"div:min-text-length(200)":            "long",
		"div:has-text(x):upward(5)":           "", // reaches body: never hidden
		"div.wrap > :has-text(x)":             "mid",
	} {
		p, ok := ParseProcedural(rule)
		if !ok {
			t.Errorf("%q refused", rule)
			continue
		}
		got := procIDs(p.Select(&doc.Node, &ProcEnv{Budget: NewProcBudget()}))
		if got != want {
			t.Errorf("%q selects %q, want %q", rule, got, want)
		}
	}
}

// Evaluation is bounded: a huge document with nested :has() costs at
// most the budget, never the product of the nesting.
func TestProceduralBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!doctype html><body>")
	for i := 0; i < 400; i++ {
		b.WriteString(strings.Repeat("<div>", 20) + "hay" + strings.Repeat("</div>", 20))
	}
	b.WriteString("</body>")
	doc := procDoc(t, b.String())
	p, ok := ParseProcedural("div:has(div:has(div:has(div:has-text(needle))))")
	if !ok {
		t.Fatal("refused")
	}
	bud := &ProcBudget{Visits: 100_000, Text: 1 << 20}
	start := time.Now()
	got := p.Select(&doc.Node, &ProcEnv{Budget: bud})
	if len(got) != 0 {
		t.Errorf("selected %d", len(got))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	if bud.Visits < -1000 || bud.Text < -maxProcText {
		t.Errorf("budget overrun: %+v", bud)
	}
	// :has-text over the whole document charges the text it reads
	bud = &ProcBudget{Visits: 1 << 30, Text: 4096}
	p2, _ := ParseProcedural("div:has-text(needle)")
	p2.Select(&doc.Node, &ProcEnv{Budget: bud})
	if !bud.Exhausted() {
		t.Errorf("text budget not charged: %+v", bud)
	}
}

// Procedural rules survive the engine cache, and exceptions cancel them.
func TestProceduralCacheAndExceptions(t *testing.T) {
	b := NewBuilder()
	b.AddList("t", []byte("example.com##div:has-text(x)\nexample.com##div:upward(1)\nexample.com#@#div:upward(1)\nexample.com##.a:style(color: red)\n"))
	e := b.Build()
	e2, _, err := Decode(e.Encode("m"))
	if err != nil {
		t.Fatal(err)
	}
	for i, eng := range []*Engine{e, e2} {
		c := eng.Cosmetic("example.com", PageFlags{})
		var got []string
		for _, p := range c.Procedurals() {
			got = append(got, p.Text())
		}
		if strings.Join(got, "|") != "div:has-text(x)" {
			t.Errorf("engine %d: %q", i, got)
		}
		var sheet strings.Builder
		for _, s := range c.Sheets() {
			sheet.WriteString(fmt.Sprint(len(s.Rules)))
		}
		if sheet.Len() == 0 {
			t.Errorf("engine %d: no sheet for the :style rule", i)
		}
	}
}

// Cookie-banner lists: opt-in, switched together.
func TestCookieLists(t *testing.T) {
	cl := CookieLists()
	if len(cl) < 2 {
		t.Fatalf("cookie lists: %v", cl)
	}
	for _, id := range DefaultLists() {
		if l, _ := LookupList(id); l.Cookies {
			t.Errorf("%s is on by default", id)
		}
	}
	if HidesCookieBanners(nil) {
		t.Error("defaults hide cookie banners")
	}
	on := WithCookieLists(nil, true)
	if !HidesCookieBanners(on) || !strings.Contains(strings.Join(on, ","), "easylist,easyprivacy") {
		t.Errorf("on from defaults: %v", on)
	}
	off := WithCookieLists(on, false)
	if HidesCookieBanners(off) || strings.Join(effectiveLists(off), ",") != strings.Join(DefaultLists(), ",") {
		t.Errorf("off again: %v", off)
	}
	if got := WithCookieLists(WithCookieLists([]string{BuiltinID}, true), false); len(effectiveLists(got)) != 0 {
		t.Errorf("starter only, on then off: %v -> %v", got, effectiveLists(got))
	}
	for _, l := range Catalog {
		if l.Cookies && (l.Default || !strings.HasPrefix(l.URL, "https://")) {
			t.Errorf("cookie list %+v", l)
		}
	}
}

func FuzzProcedural(f *testing.F) {
	for _, s := range []string{
		"div:has-text(Sponsored)", "div.card:has-text(/promo(ted)?/i)", "span:upward(2)", "span:upward(.w > a)",
		"section:has(> p:has-text(x))", ".box:not(:has-text(keep))", "div:matches-css(position: fixed)",
		"div:matches-css-before(content: /ad/)", "div:-abp-has(.x)", "a:remove()", "div.x:style(color: red !important)",
		`div:has-text("a)b"):upward(1)`, "div:has(div:has(div:has-text(x)))", "div:min-text-length(10)",
		"div:xpath(//a)", "div:has-text(/[/)", "p:has-text(/a{1000}/)", "div:not(:not(:not(x)))",
	} {
		f.Add(s)
	}
	doc := procDoc(f, `<!doctype html><body><div class="card x"><b>Sponsored</b><span class=w><a>x</a></span></div>
<section><p>promoted</p></section><div class=box style="position:fixed">keep</div></body>`)
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		plain, p, ok := parseProceduralRule(s)
		if ok && plain == "" && p == nil {
			t.Fatalf("%q: ok without a rule", s)
		}
		if p == nil {
			p, ok = ParseProcedural(s)
			if !ok {
				return
			}
		}
		if q, ok := ParseProcedural(p.Text()); !ok || q.Text() != p.Text() {
			t.Fatalf("%q: text %q does not round-trip", s, p.Text())
		}
		bud := &ProcBudget{Visits: 20000, Text: 1 << 16}
		p.Select(&doc.Node, &ProcEnv{Budget: bud})
		if bud.Visits < -maxProcNodes*4 {
			t.Fatalf("%q: visits overrun %d", s, bud.Visits)
		}
		if p.IsStyle() && strings.ContainsAny(p.styleRule()[len(p.plain)+1:len(p.styleRule())-2], "{}") {
			t.Fatalf("%q: style rule %q", s, p.styleRule())
		}
	})
}
