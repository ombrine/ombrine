package xpath

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/html"
	"browser/xml"
)

const testHTML = `<!doctype html><html><head><title>t</title></head><body>
<div id=a class="x" data-n="3"><p>One</p><p lang="en" data-n="4">Two<b>B</b></p><svg><circle/></svg><!--c--></div>
<div id=t><a id=1><b id=2><c id=3></c><d id=4></d></b><e id=5 x=y></e></a><f id=6></f></div>
</body></html>`

func parseHTML(t *testing.T, src string) *dom.Document {
	t.Helper()
	return html.ParseString(src, html.ParseOptions{})
}

func describe(x Node) string {
	if x.A != nil {
		return "@" + x.A.QualifiedName()
	}
	switch x.N.Type {
	case dom.ElementNode:
		if id := x.N.ID(); id != "" {
			return x.N.LocalName + "#" + id
		}
		return x.N.LocalName
	case dom.TextNode, dom.CDATASectionNode:
		return "'" + x.N.Data + "'"
	case dom.CommentNode:
		return "<!--" + x.N.Data + "-->"
	case dom.DocumentNode:
		return "/"
	case dom.ProcessingInstructionNode:
		return "?" + x.N.Target
	}
	return x.N.NodeName()
}

func format(v Value) string {
	switch v.Kind {
	case NumberKind:
		return numberToString(v.Num)
	case StringKind:
		return "'" + v.Str + "'"
	case BooleanKind:
		if v.Bool {
			return "true"
		}
		return "false"
	}
	parts := make([]string, len(v.Nodes))
	for i, x := range v.Nodes {
		parts[i] = describe(x)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func eval(t *testing.T, ctx Node, src string, resolve Resolver) (string, error) {
	t.Helper()
	e, err := Compile(src, resolve)
	if err != nil {
		return "", err
	}
	v, err := e.Evaluate(ctx, nil)
	if err != nil {
		return "", err
	}
	return format(v), nil
}

func byID(d *dom.Document, id string) *dom.Node { return d.GetElementByID(id) }

func TestEvaluate(t *testing.T) {
	d := parseHTML(t, testHTML)
	doc := TreeNode(&d.Node)
	n4 := TreeNode(byID(d, "4"))
	e5 := byID(d, "5")
	attrX := AttrNode(e5, 1)
	cases := []struct {
		ctx  Node
		expr string
		want string
	}{
		// types and arithmetic
		{doc, "1 + 2 * 3", "7"},
		{doc, "7 mod -2", "1"},
		{doc, "-7 mod 2", "-1"},
		{doc, "6 div 4", "1.5"},
		{doc, "1 div 0", "Infinity"},
		{doc, "-1 div 0", "-Infinity"},
		{doc, "0 div 0", "NaN"},
		{doc, "--1", "1"},
		{doc, "2-1", "1"},
		{doc, "string(1 div 3)", "'0.333333'"},
		{doc, "string(1000000)", "'1.00000e+6'"},
		{doc, "string(999999)", "'999999'"},
		{doc, "string(123456.789)", "'123457'"},
		{doc, "string(0.000001)", "'0.000001'"},
		{doc, "string(0.0000001)", "'1.00000e-7'"},
		{doc, "string(0.1 + 0.2)", "'0.3'"},
		{doc, "string(-0)", "'0'"},
		{doc, "true() and not(false())", "true"},
		{doc, "1 = '1'", "true"},
		{doc, "true() = 'false'", "true"},
		{doc, "'2' < '10'", "true"},
		{doc, "$x", "''"},
		{doc, `concat("it's", '"q"')`, `'it's"q"'`},
		// paths and HTML name matching
		{doc, "//p", "[p p]"},
		{doc, "//P", "[p p]"},
		{doc, "//DIV[@ID='a']/@CLASS", "[@class]"},
		{doc, "//svg", "[]"},
		{doc, "count(//*[local-name()='circle'])", "1"},
		{doc, "name(//*[local-name()='svg'])", "'svg'"},
		{doc, "namespace-uri(//div)", "'http://www.w3.org/1999/xhtml'"},
		{doc, "//p/text()", "['One' 'Two']"},
		{doc, "count(//comment())", "1"},
		{doc, "string(//div)", "'OneTwoB'"},
		{doc, "//p[2]/b", "[b]"},
		{doc, "(//p)[last()]", "[p]"},
		{doc, "//div[@id='a']/p[1]", "[p]"},
		{doc, "count(//p[@lang])", "1"},
		{doc, "sum(//@data-n)", "7"},
		{doc, "//p = 'One'", "true"},
		{doc, "//p != 'One'", "true"},
		{doc, "//@data-n > 3", "true"},
		{doc, "//p = //b", "false"},
		{doc, "id('a t')", "[div#a div#t]"},
		{doc, "id('t a')", "[div#t div#a]"},
		{doc, "//b | //p | //div[@id='a']", "[b b#2 p p div#a]"},
		// axes: production order (reverse axes in reverse document order)
		{n4, "ancestor::*", "[b#2 a#1 div#t body html]"},
		{n4, "ancestor::*[1]", "[b#2]"},
		{n4, "(ancestor::*)[1]", "[html]"},
		{n4, "preceding::*[1]", "[c#3]"},
		{n4, "following::*", "[e#5 f#6]"},
		{n4, "preceding-sibling::*", "[c#3]"},
		{n4, "following-sibling::*", "[]"},
		{n4, "..", "[b#2]"},
		{n4, "count(/)", "1"},
		{n4, "name(/*)", "'html'"},
		{attrX, "following::*", "[f#6]"},
		{attrX, "preceding::*[position() < 4]", "[d#4 c#3 b#2]"},
		{attrX, "ancestor::*[2]", "[a#1]"},
		{attrX, "parent::*", "[e#5]"},
		{attrX, "self::node()", "[@x]"},
		{attrX, "child::node()", "[]"},
		{attrX, "string()", "'y'"},
		{attrX, "name()", "'x'"},
		{doc, "count(//@* | //@*)", "13"},
		{doc, "count(//namespace::*)", "0"},
		// functions
		{doc, "substring('12345', 1.5, 2.6)", "'234'"},
		{doc, "substring('12345', 0, 3)", "'12'"},
		{doc, "substring('12345', -42, 1 div 0)", "'12345'"},
		{doc, "substring('12345', -1 div 0, 1 div 0)", "''"},
		{doc, "substring('12345', 0 div 0, 3)", "''"},
		{doc, "substring('a\U0001F600b', 2, 2)", "'\U0001F600'"},
		{doc, "string-length('\U0001F600')", "2"},
		{doc, "translate('bar', 'abc', 'ABC')", "'BAr'"},
		{doc, "translate('--aaa--', 'abc-', 'ABC')", "'AAA'"},
		{doc, "normalize-space('  a  b \n c ')", "'a b c'"},
		{doc, "normalize-space('y\x0B\x0C\x0E\x0Fz')", "'y\x0b\x0c\x0e\x0fz'"},
		{doc, "normalize-space('\u00A0 \u3000')", "'\u00A0 \u3000'"},
		{doc, "substring-before('1999/04/01', '/')", "'1999'"},
		{doc, "substring-after('1999/04/01', '/')", "'04/01'"},
		{doc, "substring-after('abc', '')", "'abc'"},
		{doc, "starts-with('abc', '')", "true"},
		{doc, "contains('abc', 'bc')", "true"},
		{doc, "number(' 12.5 ')", "12.5"},
		{doc, "number('-.5')", "-0.5"},
		{doc, "number('12.')", "12"},
		{doc, "number('+1')", "NaN"},
		{doc, "number('1e3')", "NaN"},
		{doc, "number('- 1')", "NaN"},
		{doc, "round(2.5)", "3"},
		{doc, "round(-2.5)", "-2"},
		{doc, "1 div round(-0.2)", "-Infinity"},
		{doc, "floor(-1.5)", "-2"},
		{doc, "1 div ceiling(-0.5)", "-Infinity"},
		{doc, "sum(1)", "0"},
		{doc, "local-name(1)", "''"},
		{doc, "lang('en')", "false"},
		{doc, "count(//p[lang('en')])", "0"},
		{doc, "boolean('0')", "true"},
		{doc, "boolean(0 div 0)", "false"},
	}
	for _, c := range cases {
		got, err := eval(t, c.ctx, c.expr, nil)
		if err != nil {
			t.Errorf("%s: error %v", c.expr, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s = %s, want %s", c.expr, got, c.want)
		}
	}
}

func TestErrors(t *testing.T) {
	d := parseHTML(t, testHTML)
	doc := TreeNode(&d.Node)
	cases := []struct {
		expr string
		kind ErrorKind
	}{
		{"", ErrSyntax},
		{"//*[", ErrSyntax},
		{"foo(", ErrSyntax},
		{"foo()", ErrSyntax},
		{"concat('a')", ErrSyntax},
		{"1 2", ErrSyntax},
		{"1.e1", ErrSyntax},
		{"$p:x", ErrSyntax},
		{"'abc", ErrSyntax},
		{"a!b", ErrSyntax},
		{"child::", ErrSyntax},
		{"bogus::p", ErrSyntax},
		{"//x:div", ErrNamespace},
		{"count(//x : p)", ErrNamespace},
		{"1 | 2", ErrType},
		{"(1)/a", ErrType},
		{"(1)[1]", ErrType},
		{"count(1)", ErrType},
	}
	for _, c := range cases {
		_, err := eval(t, doc, c.expr, nil)
		var xe *Error
		if !errors.As(err, &xe) || xe.Kind != c.kind {
			t.Errorf("%q: error %v, want kind %d", c.expr, err, c.kind)
		}
	}
}

func TestResolver(t *testing.T) {
	d := parseHTML(t, testHTML)
	doc := TreeNode(&d.Node)
	res := func(p string) (string, bool) {
		switch p {
		case "h":
			return dom.NamespaceHTML, true
		case "s":
			return dom.NamespaceSVG, true
		}
		return "", false
	}
	for expr, want := range map[string]string{
		"count(//h:div)":    "2",
		"count(//h:DIV)":    "2",
		"count(//s:circle)": "1",
		"count(//s:*)":      "2",
		"count(//s:CIRCLE)": "0",
	} {
		got, err := eval(t, doc, expr, res)
		if err != nil || got != want {
			t.Errorf("%s = %s, %v; want %s", expr, got, err, want)
		}
	}
}

func TestXMLDocument(t *testing.T) {
	d, err := xml.ParseString(`<?xml version="1.0"?><r xmlns:q="urn:q"><A x="1"/><a q:y="2"/><q:b/><![CDATA[cd]]><?pi data?><!--cm--></r>`, xml.Options{})
	if err != nil {
		t.Fatal(err)
	}
	doc := TreeNode(&d.Node)
	res := func(p string) (string, bool) { return "urn:q", p == "q" }
	for expr, want := range map[string]string{
		"count(//a)":                            "1",
		"count(//A)":                            "1",
		"count(//*)":                            "4",
		"string(//text())":                      "'cd'",
		"name(//processing-instruction())":      "'pi'",
		"count(//processing-instruction('pi'))": "1",
		"count(//processing-instruction('x'))":  "0",
		"//@*":                                  "[@x @q:y]",
		"count(//q:b)":                          "1",
		"count(//@q:y)":                         "1",
		"count(/r/node())":                      "6",
		"name(//q:*)":                           "'q:b'",
	} {
		got, err := eval(t, doc, expr, res)
		if err != nil || got != want {
			t.Errorf("%s = %s, %v; want %s", expr, got, err, want)
		}
	}
}

func TestDetached(t *testing.T) {
	d := parseHTML(t, testHTML)
	div := d.CreateElement("div")
	a := d.CreateElement("a")
	b := d.CreateElement("b")
	div.AppendChild(a)
	a.AppendChild(b)
	for expr, want := range map[string]string{
		"/":          "[div]",
		"count(//*)": "2",
		"id('a')":    "[div#a]",
	} {
		got, err := eval(t, TreeNode(b), expr, nil)
		if err != nil || got != want {
			t.Errorf("%s = %s, %v; want %s", expr, got, err, want)
		}
	}
	at := &dom.Attr{Name: "q", Value: "v"}
	got, err := eval(t, Node{A: at}, "concat(string(.), count(..), count(/))", nil)
	if err != nil || got != "'v01'" {
		t.Errorf("detached attribute: %s, %v", got, err)
	}
	// id() with a detached attribute uses Options.Doc.
	e, err := Compile("id('a')", nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Evaluate(Node{A: at}, &Options{Doc: d})
	if err != nil || format(v) != "[div#a]" {
		t.Errorf("detached attribute id(): %s, %v", format(v), err)
	}
	// Shadow DOM: absolute paths stay inside the shadow tree.
	host := byID(d, "a")
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	sp := d.CreateElement("span")
	sp.SetAttribute("id", "in-shadow")
	sp.SetAttribute("foo", "bar")
	sr.AppendChild(sp)
	if got, err := eval(t, TreeNode(sp), "//span", nil); err != nil || got != "[span#in-shadow]" {
		t.Errorf("shadow //span: %s, %v", got, err)
	}
	if got, err := eval(t, TreeNode(sp), "id('in-shadow')", nil); err != nil || got != "[span#in-shadow]" {
		t.Errorf("shadow id(): %s, %v", got, err)
	}
	if got, err := eval(t, AttrNode(sp, 1), "//span[@foo]", nil); err != nil || got != "[span#in-shadow]" {
		t.Errorf("shadow attr //span[@foo]: %s, %v", got, err)
	}
}

func TestSortAndFirst(t *testing.T) {
	d := parseHTML(t, testHTML)
	e, err := Compile("//b | //p | //div", nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Evaluate(TreeNode(&d.Node), &Options{Sort: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := format(v); got != "[div#a p p b div#t b#2]" {
		t.Errorf("sorted = %s", got)
	}
	v, _ = e.Evaluate(TreeNode(&d.Node), &Options{FirstOnly: true})
	if got := format(v); got != "[div#a]" {
		t.Errorf("first = %s", got)
	}
	v, _ = e.Evaluate(TreeNode(&d.Node), &Options{Convert: true, As: StringKind})
	if got := format(v); got != "'OneTwoB'" {
		t.Errorf("string = %s", got)
	}
	e5 := byID(d, "5")
	nodes := []Node{AttrNode(e5, 1), TreeNode(e5), AttrNode(e5, 0), TreeNode(byID(d, "6")), TreeNode(byID(d, "1"))}
	SortDocumentOrder(nodes)
	if got := format(nodeSet(nodes)); got != "[a#1 e#5 @id @x f#6]" {
		t.Errorf("SortDocumentOrder = %s", got)
	}
}

func TestNumberFormat(t *testing.T) {
	for f, want := range map[float64]string{
		1e21: "1.00000e+21", 1e20: "1.00000e+20", 1e-9: "1.00000e-9", -0.5: "-0.5",
		1234567.5: "1.23457e+6", 999999.5: "1.00000e+6", 100: "100", 2.5: "2.5", 12: "12",
		-1234567: "-1.23457e+6", math.Inf(1): "Infinity", math.NaN(): "NaN",
	} {
		if got := numberToString(f); got != want {
			t.Errorf("numberToString(%v) = %s, want %s", f, got, want)
		}
	}
}

// TestLimits checks that hostile expressions fail fast instead of hanging
// or exhausting memory.
func TestLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!doctype html><body>")
	for i := 0; i < 2000; i++ {
		b.WriteString("<div><span>x</span></div>")
	}
	d := parseHTML(t, b.String())
	doc := TreeNode(&d.Node)

	deep := strings.Repeat("(", MaxDepth+5) + "1" + strings.Repeat(")", MaxDepth+5)
	if _, err := Compile(deep, nil); err == nil {
		t.Error("deep nesting accepted")
	}
	ok := strings.Repeat("(", 300) + "1" + strings.Repeat(")", 300)
	if _, err := Compile(ok, nil); err != nil {
		t.Errorf("300 parentheses: %v", err)
	}
	if _, err := Compile(strings.Repeat("-", 5000)+"1", nil); err != nil {
		t.Errorf("unary chain: %v", err)
	}
	long := "1=2" + strings.Repeat(" or 1=2", 20000)
	if got, err := eval(t, doc, long, nil); err != nil || got != "false" {
		t.Errorf("long or chain: %s, %v", got, err)
	}
	if _, err := Compile(strings.Repeat("a", MaxExprLen+1), nil); err == nil {
		t.Error("over-long expression accepted")
	}

	// cubic work: count(//*) per pair of elements
	start := time.Now()
	_, err := eval(t, doc, "count(//*[count(//*[count(//*) > 0]) > 0])", nil)
	var xe *Error
	if !errors.As(err, &xe) || xe.Kind != ErrLimit {
		t.Errorf("cubic expression: %v", err)
	}
	if el := time.Since(start); el > 20*time.Second {
		t.Errorf("cubic expression took %v", el)
	}

	// a small work budget stops a quadratic expression
	e, _ := Compile("count(//*[count(//*) > 0])", nil)
	if _, err := e.Evaluate(doc, &Options{MaxWork: 10000}); !errors.As(err, &xe) || xe.Kind != ErrLimit {
		t.Errorf("work limit: %v", err)
	}

	// long operator chain inside predicate respects work limit
	chainPred, err := Compile("count(//*["+long+"])", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chainPred.Evaluate(doc, &Options{MaxWork: 50000}); !errors.As(err, &xe) || xe.Kind != ErrLimit {
		t.Errorf("chain in predicate work limit: %v", err)
	}

	// interruption
	stop := false
	p := dom.PollerFunc(func() bool { return stop })
	stop = true
	if _, err := e.Evaluate(doc, &Options{Poller: &p}); !errors.As(err, &xe) || xe.Kind != ErrInterrupted {
		t.Errorf("interrupt: %v", err)
	}

	// strings stay bounded
	e, _ = Compile("string-length(concat("+strings.Repeat("string(/),", 50)+"string(/)))", nil)
	if _, err := e.Evaluate(doc, nil); err != nil {
		t.Errorf("concat: %v", err)
	}
}

// TestManyAttributes checks that sorting the attributes of one element
// stays fast (attribute indexes are computed once per element) and that
// translate() handles a long map string.
func TestManyAttributes(t *testing.T) {
	d := parseHTML(t, "<!doctype html><body><div id=m></div>")
	el := byID(d, "m")
	const n = 20000
	for i := 0; i < n; i++ {
		el.SetAttribute("a"+strconv.Itoa(i), "v")
	}
	start := time.Now()
	e, err := Compile("count((//@*)[1]) + count(//@*)", nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.Evaluate(TreeNode(&d.Node), &Options{Sort: true})
	if err != nil || v.Num != float64(n+2) {
		t.Errorf("count = %v, %v; want %d", v.Num, err, n+2)
	}
	e, _ = Compile("//@*", nil)
	if _, err := e.Evaluate(TreeNode(&d.Node), &Options{Sort: true}); err != nil {
		t.Errorf("sort: %v", err)
	}
	if el := time.Since(start); el > 10*time.Second {
		t.Errorf("sorting %d attributes took %v", n, el)
	}

	from, to := strings.Repeat("a", 40000)+"b", strings.Repeat("x", 40000)+"y"
	got, err := eval(t, TreeNode(&d.Node), "translate('ab', '"+from+"', '"+to+"')", nil)
	if err != nil || got != "'xy'" {
		t.Errorf("translate with a long map = %s, %v", got, err)
	}
}

// FuzzXPath checks that arbitrary expressions never panic or hang.
func FuzzXPath(f *testing.F) {
	for _, s := range []string{"//p[1]", "count(//*)", "substring('a',1,2)", "a//b/..|c", "@*[.='x']", "-(1)", "id('a')", "preceding::node()[last()]"} {
		f.Add(s)
	}
	d := html.ParseString(testHTML, html.ParseOptions{})
	f.Fuzz(func(t *testing.T, s string) {
		e, err := Compile(s, func(p string) (string, bool) { return dom.NamespaceHTML, p == "h" })
		if err != nil {
			return
		}
		e.Evaluate(TreeNode(byID(d, "4")), &Options{MaxWork: 100000})
	})
}
