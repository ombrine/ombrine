package css

import (
	"fmt"
	"go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unsafe"
)

// Compact declaration storage (lazyDecls.src): author and user sheets keep
// the declarations of a style rule as source text. These tests check that
// the text always parses back to the declarations the sheet parser saw,
// and guard the memory a parsed sheet keeps.

func enableCompactDecls(t testing.TB) { setCompactDecls(t, true) }

func setCompactDecls(t testing.TB, on bool) {
	old := compactRuleDecls.Load()
	compactRuleDecls.Store(on)
	t.Cleanup(func() { compactRuleDecls.Store(old) })
}

func sameDeclTokens(a, b []Declaration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Important != b[i].Important || !reflect.DeepEqual(a[i].Value, b[i].Value) {
			return false
		}
	}
	return true
}

// ruleDeclLists returns the declarations of every style and nested
// declarations rule of rules, in order, and how many of those rules keep
// source text.
// checkDeclNames panics unless each calls its function with the names of
// ds, in order.
func checkDeclNames(ds []Declaration, each func(func(name string))) {
	i := 0
	each(func(name string) {
		if i >= len(ds) || ds[i].Name != name {
			panic(fmt.Sprintf("EachDeclarationName: name %d is %q, declarations %v", i, name, ds))
		}
		i++
	})
	if i != len(ds) {
		panic(fmt.Sprintf("EachDeclarationName: %d names, %d declarations %v", i, len(ds), ds))
	}
}

func ruleDeclLists(rules []Rule, depth int, out *[][]Declaration, compact *int) {
	if depth > 2*maxRuleDepth {
		return
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *StyleRule:
			if r.lazy.src != "" && r.Decls == nil {
				*compact++
			}
			if n := r.NumDeclarations(); n != len(r.Declarations()) {
				panic(fmt.Sprintf("NumDeclarations %d, have %d", n, len(r.Declarations())))
			}
			checkDeclNames(r.Declarations(), r.EachDeclarationName)
			*out = append(*out, r.Declarations())
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *NestedDeclarationsRule:
			if r.lazy.src != "" && r.Decls == nil {
				*compact++
			}
			if n := r.NumDeclarations(); n != len(r.Declarations()) {
				panic(fmt.Sprintf("NumDeclarations %d, have %d", n, len(r.Declarations())))
			}
			checkDeclNames(r.Declarations(), r.EachDeclarationName)
			*out = append(*out, r.Declarations())
		case *MediaRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *SupportsRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *LayerBlockRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *ContainerRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *ScopeRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		case *StartingStyleRule:
			ruleDeclLists(r.Rules, depth+1, out, compact)
		}
	}
}

// checkCompactSheet parses src with and without compact declarations and
// reports any difference; it returns the number of rules that kept text.
func checkCompactSheet(t testing.TB, src string) int {
	old := compactRuleDecls.Load()
	oldCheck := compactCheck
	defer func() {
		compactRuleDecls.Store(old)
		compactCheck = oldCheck
	}()
	compactRuleDecls.Store(false)
	plain := ParseStylesheet(src, "https://example.test/a/b.css", OriginAuthor)
	compactRuleDecls.Store(true)
	compactCheck = func(text string, ds []Declaration) {
		if got := parseDeclRun(text); !sameDeclTokens(got, ds) {
			t.Errorf("declaration text %q parses to %d declarations %q, the sheet had %d: %q\nsheet: %q",
				text, len(got), serializeDecls(got), len(ds), serializeDecls(ds), src)
		}
	}
	compact := ParseStylesheet(src, "https://example.test/a/b.css", OriginAuthor)
	if plain.Errors != compact.Errors {
		t.Errorf("errors: %d without, %d with compact declarations\nsheet: %q", plain.Errors, compact.Errors, src)
	}
	var a, b [][]Declaration
	var na, nb int
	ruleDeclLists(plain.Rules, 0, &a, &na)
	ruleDeclLists(compact.Rules, 0, &b, &nb)
	if na != 0 {
		t.Errorf("%d rules kept text with compact declarations off", na)
	}
	if len(a) != len(b) {
		t.Errorf("%d rules with declarations without, %d with compact declarations\nsheet: %q", len(a), len(b), src)
		return nb
	}
	for i := range a {
		if !sameDeclTokens(a[i], b[i]) {
			t.Errorf("rule %d: declarations %q without, %q with compact declarations\nsheet: %q",
				i, serializeDecls(a[i]), serializeDecls(b[i]), src)
		}
	}
	if x, y := plain.CSSText(), compact.CSSText(); x != y {
		t.Errorf("cssText differs:\n%q\n%q\nsheet: %q", x, y, src)
	}
	return nb
}

var compactSheets = []string{
	"a{color:red}",
	"a { color : red ; top : 0 !important }",
	"a{color:red;;;top:0;}",
	"a{/* c1 */color/* c2 */:/* c3 */red/* c4 */;/* c5 */top:0/* c6 */}/* c7 */b{left:0}",
	"a{/* unterminated in block",
	"a{color:red",
	"a{color:'red",
	"a{color:'red\n;top:0}",
	"a{background:url(x.png",
	"a{background:url( 'x.png' ) ; color: RED}",
	"a{background:url(bad url) ; color: RED}",
	"a{color:red;*zoom:1;_height:1px;top:0}",
	"a{*zoom:1;color:red;top:0;*display:inline}",
	"a{color:red;garbage;top:0}",
	"a{color:red;garbage{x:y}top:0}",
	"a{color:red;:::bad{top:0}left:0}",
	"a{color:red;@media;top:0}",
	"a{color:red;@charset 'x';top:0}",
	"a{color:red;@import 'x';top:0}",
	"a{color:red;@media screen{top:1px}top:0}",
	"a{color:red;@unknown x;top:0}",
	"a{color:red;@unknown{x}top:0}",
	"a{color:red;b{top:0}left:0;right:0}",
	"a{color:red;&:hover{top:0}left:0;right:0;.x &{a:b}bottom:0}",
	"a{b{c{color:red;top:0}left:0}right:0}",
	"a{--x:{a:b};--y: 1 2 3 ;--z:;color:var(--x)}",
	"a{--x:{a:b} c;top:0}",
	"a{color:{a:b};top:0}",
	"a{color:{a:b} !important;top:0}",
	"a{color:{a:b} c;top:0}",
	"a{color:red;top:{a:b} c;left:0}",
	"a{color:red;x:(;top:0}left:0}",
	"a{color:red;x:[;top:0}left:0}",
	"a{color:red;x:f(;top:0}left:0}",
	"a{color:red;x:);top:0}",
	"a{color:red;x:];top:0}",
	"a{color:red;x:};top:0}",
	"a{color:red;x:\\};top:0}b{left:0}",
	"a{color:red;x:\\",
	"a{color:red;x:\\\n}b{left:0}",
	"a{color:red;x:a\\\n;top:0}b{left:0}",
	"a{color:red;x:1e;top:1e3;left:1e+;right:+.5e-2px}",
	"a{color:red;x:-;y:--;z:-->;w:<!--;top:0}",
	"a{color:red;x:@;y:#;z:#1;w:#a;top:0}",
	"a{color:red;x:u+0-7f;y:U+1??;top:0}",
	"a{color:red\r\n;top:0\r;left:0\f;right:0}",
	"a{color:red;x:'\\\r\ny';top:0}",
	"a{color:r\x00ed;top:0}",
	"a{color:\xff\xfe;top:0}",
	"a{content:'é\u00a0\u2028𝒳';font-family:é𝒳;top:0}",
	"a{color:red;top:0}\r\nb{color:blue}",
	"a{color:red !IMPORTANT;top:0 ! important;left:0 !important!;right:0!important}",
	"a{color:red;;top:0;};b{left:0}",
	"@media screen{a{color:red;top:0}b{left:0;*zoom:1}}",
	"@supports (display:grid){@media print{a{color:red;top:0}}}",
	"@layer x{a{color:red}}@container (min-width:1px){a{top:0}}@scope (a){b{top:0}left:0;c{d:e}right:0}",
	"a{color:red;@media screen{top:0;left:0;b{x:y}right:0}bottom:0}",
	"a{@media screen{top:0;left:0}}",
	"a{top:0;@nest;left:0}",
	"a{color:red;x:y{z};top:0}",
	"a{color:red;(x:y);top:0}",
	"a{color:red;x y z;top:0}",
	"a{color:red;x:y;z{top:0;*a:b;left:0}}",
	"a{filter:progid:DXImageTransform.Microsoft.gradient(startColorstr='#80000000', endColorstr='#80000000');top:0}",
	"a{color:red;background:url(data:image/png;base64,AAAA==);top:0}",
	"a{color:red;top:0;" + strings.Repeat("(", 200) + "}b{left:0}",
	"a{color:red;x:" + strings.Repeat("(", 200) + strings.Repeat(")", 200) + ";top:0}b{left:0}",
	"a{color:red;x:" + strings.Repeat("[", 130) + ";top:0}b{left:0}",
	"a{" + strings.Repeat("b{", 40) + "color:red;top:0" + strings.Repeat("}", 40) + "left:0}",
	"a{color:red}/*",
	"a{color:red;top:0/*",
	"a{color:red;top:0;/*x*/",
	"a{color:red;top:0 /*x*/ }",
	"a{\\63olor:red;t\\6f p:0}",
	"a{color:red;-->;top:0}",
	"a{color:red;<!--;top:0}",
	"<!-- a{color:red;top:0} -->",
	"a{color:red;top:0;x:\\",
	"a{color:red;top:0;x",
	"a{color:red;top:0;x:",
	"a{color:red;top:0;x: ",
	"a{color:red;top:0;:",
	"a{color:red;top:0;\\",
	"a{x:\\\n",
	"a{x:\\ ",
	"a{x:y\\\n",
	"a{x:y\\\n }b{top:0}",
	"a{x:y \\\n\t}b{top:0}",
	"a{x:y\\ }b{top:0}",
	"a{x:y \\41 }b{top:0}",
	"a{x:y /* c */ }b{top:0}",
	"a{x:y; /* c */ }b{top:0}",
	"a{x:'y\n }b{top:0}",
	"a{x:url(y }b{top:0}",
	"A{A:0!0!(!0!\x00\x00\xff!0 ",
	"a{x:(y ",
	"a{--x:(y \n",
	"a{x:[y \t",
	"a{x:f(y ",
	"a{x:f(y }b{top:0}",
	"a{x:{y }b{top:0}",
	"a{x:y ",
	"a{--x: y ",
	"a{--x: y }",
	"a{--x: }",
	"a{--x:}",
	"a{--x: ;--y:;--z:  }",
	"a{x: y !important }b{top:0}",
	"a{x:y;z:w ",
}

func TestCompactDeclsRoundTrip(t *testing.T) {
	for _, src := range compactSheets {
		checkCompactSheet(t, src)
	}
	// the common shapes do keep text
	for _, src := range []string{
		"a{color:red}",
		"a{color:red;*zoom:1;top:0}",
		"@media screen{a{color:red;top:0}}",
		"a{color:red;b{top:0}}",
		"a{b{top:0}color:red}",
	} {
		if n := checkCompactSheet(t, src); n == 0 {
			t.Errorf("%q: no rule kept its declarations as text", src)
		}
	}
	// and the ones the text cannot stand for do not
	for _, src := range []string{
		"a{color:red;:::bad{x:y}top:0}",
		"a{color:red;@media;top:0}",
	} {
		if n := checkCompactSheet(t, src); n != 0 {
			t.Errorf("%q: %d rules kept text", src, n)
		}
	}
}

// TestCompactDeclsCorpus runs the round trip over the UA sheet and every
// fuzz corpus entry of the package.
func TestCompactDeclsCorpus(t *testing.T) {
	checkCompactSheet(t, uaCSS)
	files, _ := filepath.Glob("testdata/fuzz/*/*")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		checkCompactSheet(t, string(data))
		for _, line := range strings.Split(string(data), "\n") {
			if rest, ok := strings.CutPrefix(line, "string("); ok && strings.HasSuffix(rest, ")") {
				if s, err := strconv.Unquote(rest[:len(rest)-1]); err == nil {
					checkCompactSheet(t, s)
					checkCompactSheet(t, "a{"+s+"}")
					checkCompactSheet(t, "a{color:red;"+s+";top:0}b{left:0}")
				}
			}
		}
	}
}

func FuzzCompactDecls(f *testing.F) {
	for _, s := range compactSheets {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1<<14 {
			return
		}
		checkCompactSheet(t, src)
		checkCompactSheet(t, "a{color:red;"+src+";top:0}b{left:0}")
	})
}

// TestCompactDeclsCascade checks that rules keeping text cascade, compile
// once and serialize like the others, also after CSSOM-style edits.
func TestCompactDeclsCascade(t *testing.T) {
	enableCompactDecls(t)
	sheet := ParseStylesheet(`
		div { color: rgb(1, 2, 3); *zoom: 1; margin: 1px 2px !important; --x: a b }
		div { b { top: 0 } background: url(i.png) }
		@media all { div { width: calc(1px + 2px) } }`, "https://example.test/dir/s.css", OriginAuthor)
	r0 := sheet.Rules[0].(*StyleRule)
	if r0.Decls != nil || r0.lazy.src == "" || !r0.lazy.pending.Load() {
		t.Fatalf("rule does not keep text: %+v", &r0.lazy)
	}
	if got, want := r0.CSSText(), "div { color: rgb(1, 2, 3); margin: 1px 2px !important; --x: a b; }"; got != want {
		t.Errorf("cssText %q, want %q", got, want)
	}
	if r0.NumDeclarations() != 3 {
		t.Errorf("NumDeclarations %d", r0.NumDeclarations())
	}
	e := NewEngine(DefaultUAStylesheet())
	e.SetSheets([]*Stylesheet{sheet})
	cs := e.Compute(E("div", ""), nil, nil, PseudoNone)
	if r0.lazy.pending.Load() {
		t.Fatal("the rule was not compiled at its first match (Engine.addStyleLazy must take rules without Decls)")
	}
	if cs.Color != (Color{R: 1, G: 2, B: 3, A: 255}) {
		t.Errorf("color %v", cs.Color)
	}
	if cs.MarginTop.Value != 1 || cs.MarginLeft.Value != 2 {
		t.Errorf("margins %v %v", cs.MarginTop, cs.MarginLeft)
	}
	if cs.Width.Value != 3 {
		t.Errorf("width %v", cs.Width)
	}
	if r0.lazy.pending.Load() || len(r0.parsed) == 0 || r0.Decls != nil {
		t.Errorf("matched rule not compiled in place")
	}
	if got := cs.GetPropertyValue("background-image"); got != `url("https://example.test/dir/i.png")` {
		t.Errorf("background-image %q", got)
	}
	// a rule given parsed declarations uses those
	r0.Decls = ParseDeclarations("color: blue")
	if got := r0.CSSText(); got != "div { color: blue; }" {
		t.Errorf("cssText after edit %q", got)
	}
	// rules made by the CSSOM parsers keep text too
	nr, ok := ParseRule("p { color: red; top: 1px }", sheet)
	if !ok || nr.(*StyleRule).lazy.src != "color: red; top: 1px" {
		t.Errorf("ParseRule: %v %+v", ok, nr)
	}
	nn, ok := ParseNestedRule("& > i { color: red }", sheet, r0)
	if !ok || nn.(*StyleRule).lazy.src != "color: red" || nn.CSSText() != "& > i { color: red; }" {
		t.Errorf("ParseNestedRule: %v %+v", ok, nn)
	}
	// without a sheet, and in UA sheets, declarations stay parsed
	if nr, _ := ParseRule("p { color: red }", nil); nr.(*StyleRule).Decls == nil {
		t.Errorf("ParseRule without sheet dropped Decls")
	}
	if ua := ParseStylesheet("p { color: red }", "", OriginUA); ua.Rules[0].(*StyleRule).Decls == nil {
		t.Errorf("UA sheet dropped Decls")
	}
}

// TestCompactDeclsShared: identical declaration blocks of a sheet share
// one text.
func TestCompactDeclsShared(t *testing.T) {
	enableCompactDecls(t)
	sheet := ParseStylesheet(".a{display:none}.b{display:none}.c{display: none}", "", OriginAuthor)
	a, b, c := sheet.Rules[0].(*StyleRule), sheet.Rules[1].(*StyleRule), sheet.Rules[2].(*StyleRule)
	if a.lazy.src != "display:none" || unsafe.StringData(a.lazy.src) != unsafe.StringData(b.lazy.src) {
		t.Errorf("equal blocks do not share their text")
	}
	if c.lazy.src != "display: none" {
		t.Errorf("text %q", c.lazy.src)
	}
}

// TestSelectorOneArray: the simple selectors of a complex selector share
// one array of the exact size, and the rarely used parts of a simple
// selector exist only where needed.
func TestSelectorOneArray(t *testing.T) {
	l, err := ParseSelector("div.a#b > .c:hover ~ SPAN[Data-X=y i]:nth-child(2n+1)::before")
	if err != nil || len(l) != 1 {
		t.Fatal(err)
	}
	sel := l[0]
	if got := sel.String(); got != "div.a#b > .c:hover ~ SPAN[Data-X=\"y\" i]:nth-child(2n+1)::before" {
		t.Errorf("String() = %q", got)
	}
	total := 0
	for i := range sel.compounds {
		c := sel.compounds[i].simples
		if cap(c) != len(c) {
			t.Errorf("compound %d: cap %d, len %d", i, cap(c), len(c))
		}
		if i > 0 {
			prev := sel.compounds[i-1].simples
			if uintptr(unsafe.Pointer(&c[0]))-uintptr(unsafe.Pointer(&prev[0])) != uintptr(len(prev))*unsafe.Sizeof(simple{}) {
				t.Errorf("compound %d does not follow compound %d in one array", i, i-1)
			}
		}
		total += len(c)
	}
	if total != 8 {
		t.Errorf("%d simple selectors", total)
	}
	for i := range sel.compounds {
		for j := range sel.compounds[i].simples {
			s := &sel.compounds[i].simples[j]
			want := s.kind == skAttr || s.kind == skType && s.name == "span" || s.kind == skPseudoClass && s.pc == pcNthChild
			if (s.x != nil) != want {
				t.Errorf("%v: extra part present = %v, want %v", s, s.x != nil, want)
			}
		}
	}
	if l[0].shadow != nil {
		t.Errorf("shadow part allocated")
	}
	for name, st := range simpleStatePseudo {
		if st < 0 || st > 255 {
			t.Errorf(":%s: element state %d does not fit simple.st", name, st)
		}
	}
}

// bigSheet returns a deterministic sheet of n style rules with the mix of
// selectors and declarations of a large site sheet.
func bigSheet(n int) string {
	var b strings.Builder
	props := []string{
		"display:block", "color:#0f1111", "margin:0 0 8px 0", "padding:4px 8px", "font-size:14px",
		"line-height:20px", "background-color:#fff", "border:1px solid #d5d9d9", "border-radius:8px",
		"position:relative", "width:100%", "overflow:hidden", "text-decoration:none", "cursor:pointer",
		"box-shadow:0 2px 5px 0 rgba(213,217,217,.5)", "font-weight:700", "vertical-align:middle",
		"background:linear-gradient(to bottom,#f7f8fa,#e7e9ec)", "transform:translate(-50%,-50%)",
		"color:var(--text-color,#111)", "white-space:nowrap", "float:left", "max-width:1500px",
	}
	for i := 0; i < n; i++ {
		switch i % 7 {
		case 0:
			fmt.Fprintf(&b, ".a-box-%d", i)
		case 1:
			fmt.Fprintf(&b, ".a-section .a-row-%d", i)
		case 2:
			fmt.Fprintf(&b, ".s-result-%d .a-link-normal:hover", i)
		case 3:
			fmt.Fprintf(&b, "#nav-%d .nav-item > a", i)
		case 4:
			fmt.Fprintf(&b, ".a-button-%d.a-button-primary .a-button-inner", i)
		case 5:
			fmt.Fprintf(&b, "div.sg-col-%d,.sg-col-%d-of-12", i, i)
		default:
			fmt.Fprintf(&b, ".a-size-%d[data-x=y] span:not(.a-offscreen)::before", i)
		}
		b.WriteString("{")
		for k := 0; k < 1+i%6; k++ {
			if k > 0 {
				b.WriteString(";")
			}
			b.WriteString(props[(i*7+k*3)%len(props)])
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// retainedBytes returns the heap bytes that the value built by make keeps
// alive.
func retainedBytes(make func() any) int64 {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m0)
	v := make()
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m1)
	runtime.KeepAlive(v)
	return int64(m1.HeapAlloc) - int64(m0.HeapAlloc)
}

// TestParsedSheetRetainedBytes guards the memory a parsed author sheet
// keeps per style rule (before compact declarations: about 1900 bytes per
// rule of this sheet).
func TestParsedSheetRetainedBytes(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates")
	}
	enableCompactDecls(t)
	const n = 20000
	src := bigSheet(n)
	var per int64
	for try := 0; try < 3; try++ {
		got := retainedBytes(func() any { return ParseStylesheet(src, "https://example.test/s.css", OriginAuthor) })
		per = got / n
		if per <= maxRetainedPerRule {
			break
		}
	}
	t.Logf("retained: %d bytes per rule (sheet text: %d bytes per rule)", per, len(src)/n)
	if per > maxRetainedPerRule {
		t.Errorf("a parsed sheet keeps %d bytes per style rule, want at most %d", per, maxRetainedPerRule)
	}
}

// maxRetainedPerRule: see TestParsedSheetRetainedBytes.
const maxRetainedPerRule = 800

func TestRuleStructSizes(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, most uintptr
	}{
		{"StyleRule", unsafe.Sizeof(StyleRule{}), 176},
		{"lazyDecls", unsafe.Sizeof(lazyDecls{}), 56},
		{"Declaration", unsafe.Sizeof(Declaration{}), 80},
		{"ComponentValue", unsafe.Sizeof(ComponentValue{}), 104},
		{"Token", unsafe.Sizeof(Token{}), 80},
		{"simple", unsafe.Sizeof(simple{}), 56},
		{"compound", unsafe.Sizeof(compound{}), 32},
		{"Selector", unsafe.Sizeof(Selector{}), 48},
	} {
		if c.got > c.most {
			t.Errorf("%s is %d bytes, want at most %d", c.name, c.got, c.most)
		}
	}
}

// BenchmarkParseBigSheet parses an author sheet as a page load does
// (declarations kept as text); BenchmarkParseBigSheetEager builds every
// declaration.
func BenchmarkParseBigSheet(b *testing.B) {
	src := bigSheet(20000)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ParseStylesheet(src, "https://example.test/s.css", OriginAuthor)
	}
}

func BenchmarkParseBigSheetEager(b *testing.B) {
	setCompactDecls(b, false)
	src := bigSheet(20000)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ParseStylesheet(src, "https://example.test/s.css", OriginAuthor)
	}
}

// BenchmarkFirstMatchBigSheet resolves elements against a big sheet: the first
// match of a rule compiles its declarations.
func BenchmarkFirstMatchBigSheet(b *testing.B) {
	for _, compact := range []bool{false, true} {
		name := "parsed"
		if compact {
			name = "compact"
		}
		b.Run(name, func(b *testing.B) {
			old := compactRuleDecls.Load()
			compactRuleDecls.Store(compact)
			defer compactRuleDecls.Store(old)
			src := bigSheet(20000)
			ua := DefaultUAStylesheet()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				sheet := ParseStylesheet(src, "https://example.test/s.css", OriginAuthor)
				e := NewEngine(ua)
				e.SetSheets([]*Stylesheet{sheet})
				b.StartTimer()
				for k := 0; k < 20000; k += 7 {
					e.Compute(E("div", "class=a-box-"+strconv.Itoa(k)), nil, nil, PseudoNone)
				}
			}
		})
	}
}

// TestCompactDeclsDefault: author sheets keep declaration text by default,
// and the accessors give the declarations.
func TestCompactDeclsDefault(t *testing.T) {
	if !compactRuleDecls.Load() {
		t.Fatal("compact rule declarations are off")
	}
	sheet := ParseStylesheet("p { color: red; top: 0 } a { b { left: 0 } right: 0 }", "https://example.test/s.css", OriginAuthor)
	r := sheet.Rules[0].(*StyleRule)
	if r.Decls != nil || r.lazy.src == "" {
		t.Errorf("rule keeps Decls %v, text %q", r.Decls, r.lazy.src)
	}
	if ds := r.Declarations(); len(ds) != 2 || ds[0].Name != "color" || ds[1].Name != "top" || r.NumDeclarations() != 2 {
		t.Errorf("Declarations() = %v, NumDeclarations() = %d", ds, r.NumDeclarations())
	}
	nd, ok := sheet.Rules[1].(*StyleRule).Rules[1].(*NestedDeclarationsRule)
	if !ok {
		t.Fatalf("rules %v", sheet.Rules[1].(*StyleRule).Rules)
	}
	if ds := nd.Declarations(); len(ds) != 1 || ds[0].Name != "right" || nd.NumDeclarations() != 1 {
		t.Errorf("nested Declarations() = %v", ds)
	}
}

// TestNoDirectDeclsReaders: outside this package nothing may read the Decls
// field of a *css.StyleRule or *css.NestedDeclarationsRule: it is nil for a
// rule that keeps its declarations as text, so such a reader would see a
// rule without declarations. Declarations and NumDeclarations are the
// readers. The check is on the syntax (a value bound by a type switch case
// or by a type assertion to one of the two types, then ".Decls" in that
// case or in the rest of that block), over every non-test Go file of the
// module that names the types.
func TestNoDirectDeclsReaders(t *testing.T) {
	isRuleType := func(e ast.Expr) bool {
		st, ok := e.(*ast.StarExpr)
		if !ok {
			return false
		}
		se, ok := st.X.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := se.X.(*ast.Ident)
		return ok && pkg.Name == "css" && (se.Sel.Name == "StyleRule" || se.Sel.Name == "NestedDeclarationsRule")
	}
	fset := gotoken.NewFileSet()
	// declsOf reports the uses of name.Decls under n
	declsOf := func(n ast.Node, name string) {
		ast.Inspect(n, func(x ast.Node) bool {
			if se, ok := x.(*ast.SelectorExpr); ok && se.Sel.Name == "Decls" {
				if id, ok := se.X.(*ast.Ident); ok && id.Name == name {
					t.Errorf("%s: %s.Decls of a css style rule: use Declarations() or NumDeclarations()", fset.Position(se.Pos()), name)
				}
			}
			return true
		})
	}
	// assertedRule returns v for the statements v := x.(*css.StyleRule) and
	// v, ok := x.(*css.StyleRule)
	assertedRule := func(st ast.Stmt) string {
		as, ok := st.(*ast.AssignStmt)
		if !ok || len(as.Rhs) != 1 || len(as.Lhs) == 0 {
			return ""
		}
		ta, ok := as.Rhs[0].(*ast.TypeAssertExpr)
		if !ok || ta.Type == nil || !isRuleType(ta.Type) {
			return ""
		}
		if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name != "_" {
			return id.Name
		}
		return ""
	}
	files := 0
	err := filepath.Walk("..", func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if fi.IsDir() {
			if n := fi.Name(); n == "testdata" || n == ".git" || p == filepath.Join("..", "css") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || fi.Size() > 8<<20 {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil || !(strings.Contains(string(src), "css.StyleRule") || strings.Contains(string(src), "css.NestedDeclarationsRule")) {
			return nil
		}
		f, err := goparser.ParseFile(fset, p, src, goparser.SkipObjectResolution)
		if err != nil {
			return nil // not this test's business
		}
		files++
		ast.Inspect(f, func(x ast.Node) bool {
			switch x := x.(type) {
			case *ast.SelectorExpr:
				// v.(*css.StyleRule).Decls
				if ta, ok := x.X.(*ast.TypeAssertExpr); ok && x.Sel.Name == "Decls" && ta.Type != nil && isRuleType(ta.Type) {
					t.Errorf("%s: .Decls of a css style rule: use Declarations() or NumDeclarations()", fset.Position(x.Pos()))
				}
			case *ast.TypeSwitchStmt:
				as, ok := x.Assign.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 {
					return true
				}
				id, ok := as.Lhs[0].(*ast.Ident)
				if !ok {
					return true
				}
				for _, c := range x.Body.List {
					cc := c.(*ast.CaseClause)
					for _, e := range cc.List {
						if isRuleType(e) {
							for _, st := range cc.Body {
								declsOf(st, id.Name)
							}
						}
					}
				}
			case *ast.BlockStmt:
				// v, ok := x.(*css.StyleRule) and v := x.(*css.StyleRule):
				// v.Decls in the rest of the block
				for i, st := range x.List {
					if name := assertedRule(st); name != "" {
						for _, later := range x.List[i+1:] {
							declsOf(later, name)
						}
					}
				}
			case *ast.IfStmt:
				// if v, ok := x.(*css.StyleRule); ok { v.Decls }
				if name := assertedRule(x.Init); name != "" {
					declsOf(x.Body, name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 4 {
		t.Errorf("only %d files name the rule types: the walk does not see the module", files)
	}
}

// TestEachDeclarationName: the names come from what the sheet parser
// recorded, without parsing the kept text, for every form of a rule.
func TestEachDeclarationName(t *testing.T) {
	names := func(each func(func(string))) string {
		var out []string
		each(func(n string) { out = append(out, n) })
		return strings.Join(out, ",")
	}
	sheet := ParseStylesheet(`
		a { COLOR: red; --Mixed-Case: 1; bad bad; top: 0 !important; color: blue }
		b { left: 0; c { right: 0 } bottom: 0; width: 1px }
		d { color: red; @media print { e { top: 0 } } :::bad { x: y } left: 0 }`, "https://example.test/s.css", OriginAuthor)
	a := sheet.Rules[0].(*StyleRule)
	if a.lazy.names == "" || a.Decls != nil {
		t.Fatalf("rule a keeps no names: %+v", &a.lazy)
	}
	if got, want := names(a.EachDeclarationName), "color,--Mixed-Case,top,color"; got != want {
		t.Errorf("a: names %q, want %q", got, want)
	}
	b := sheet.Rules[1].(*StyleRule)
	if got, want := names(b.EachDeclarationName), "left"; got != want {
		t.Errorf("b: names %q, want %q", got, want)
	}
	nd := b.Rules[1].(*NestedDeclarationsRule)
	if got, want := names(nd.EachDeclarationName), "bottom,width"; got != want {
		t.Errorf("b, nested declarations: names %q, want %q", got, want)
	}
	// rules that keep Decls (a block that is not a plain run; the UA
	// sheet), and Decls assigned in place
	for _, r := range sheet.Rules[2:] {
		r := r.(*StyleRule)
		checkDeclNames(r.Declarations(), r.EachDeclarationName)
	}
	ua := ParseStylesheet("p { color: red; top: 0 }", "", OriginUA).Rules[0].(*StyleRule)
	if got, want := names(ua.EachDeclarationName), "color,top"; got != want {
		t.Errorf("ua: names %q, want %q", got, want)
	}
	a.Decls = ParseDeclarations("stroke: black")
	if got, want := names(a.EachDeclarationName), "stroke"; got != want {
		t.Errorf("after an in-place edit: names %q, want %q", got, want)
	}
	// the same names are one string for all the rules of a sheet
	two := ParseStylesheet("x { color: red; top: 0 } y { color: blue; top: 1px }", "https://example.test/s.css", OriginAuthor)
	x, y := two.Rules[0].(*StyleRule), two.Rules[1].(*StyleRule)
	if x.lazy.names != "color\x00top\x00" || unsafe.StringData(x.lazy.names) != unsafe.StringData(y.lazy.names) {
		t.Errorf("names %q and %q are not shared", x.lazy.names, y.lazy.names)
	}
	// reading the names parses nothing
	big := ParseStylesheet(bigSheet(2000), "https://example.test/s.css", OriginAuthor)
	if n := testing.AllocsPerRun(5, func() {
		for _, r := range big.Rules {
			if r, ok := r.(*StyleRule); ok {
				r.EachDeclarationName(func(string) {})
			}
		}
	}); n != 0 {
		t.Errorf("EachDeclarationName allocates: %v allocations for the sheet", n)
	}
}

// BenchmarkRuleReaders: what the readers of the declarations of the rules
// of a big sheet cost (20000 rules): the names alone, the declarations
// (parsed from the kept text on every call) and cssText.
func BenchmarkRuleReaders(b *testing.B) {
	for _, compact := range []bool{false, true} {
		form := "eager"
		if compact {
			form = "compact"
		}
		setCompactDecls(b, compact)
		sheet := ParseStylesheet(bigSheet(20000), "https://example.test/s.css", OriginAuthor)
		each := func(b *testing.B, fn func(r *StyleRule)) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for _, r := range sheet.Rules {
					if r, ok := r.(*StyleRule); ok {
						fn(r)
					}
				}
			}
		}
		b.Run("names/"+form, func(b *testing.B) {
			each(b, func(r *StyleRule) { r.EachDeclarationName(func(string) {}) })
		})
		b.Run("declarations/"+form, func(b *testing.B) {
			each(b, func(r *StyleRule) { _ = r.Declarations() })
		})
		b.Run("cssText/"+form, func(b *testing.B) {
			each(b, func(r *StyleRule) { _ = r.CSSText() })
		})
	}
}
