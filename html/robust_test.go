package html

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
)

func depth(n *dom.Node) int {
	max := 0
	var walk func(*dom.Node, int)
	walk = func(x *dom.Node, d int) {
		if d > max {
			max = d
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c, d+1)
		}
	}
	walk(n, 0)
	return max
}

func timed(t *testing.T, name string, limit time.Duration, f func()) {
	t.Helper()
	start := time.Now()
	f()
	if d := time.Since(start); d > limit {
		t.Errorf("%s took %v (limit %v)", name, d, limit)
	}
}

func TestPathologicalInputs(t *testing.T) {
	cases := map[string]string{
		"deep divs":       strings.Repeat("<div>", 100000) + "x",
		"deep spans":      strings.Repeat("<span>", 100000),
		"deep svg":        "<svg>" + strings.Repeat("<g>", 100000),
		"deep tables":     strings.Repeat("<table><tr><td>", 20000),
		"formatting":      strings.Repeat("<b><i><u><a>", 50000),
		"afe reconstruct": strings.Repeat("<p><b id=x></p>", 20000) + "text",
		"text splits":     strings.Repeat("a</x>", 200000),
		"foster text":     "<table>" + strings.Repeat("a<!---->", 100000),
		"many attrs":      "<div " + strings.Repeat("a=1 ", 100000) + ">",
		"unique attrs": "<div " + strings.Repeat("a", 1) + func() string {
			var sb strings.Builder
			for i := 0; i < 50000; i++ {
				sb.WriteString(" x")
				sb.WriteString(strings.Repeat("y", i%50))
				sb.WriteString(string(rune('a' + i%26)))
				sb.WriteString(string(rune('a' + (i/26)%26)))
				sb.WriteString(string(rune('a' + (i/676)%26)))
			}
			return sb.String()
		}() + ">",
		"long tag":        "<" + strings.Repeat("a", 1<<20) + ">text",
		"long comment":    "<!--" + strings.Repeat("x", 4<<20),
		"entities":        strings.Repeat("&amp;&notit;&#x110000;&#0;&", 50000),
		"nested template": strings.Repeat("<template>", 10000),
		"nested select":   strings.Repeat("<select><option>", 50000),
		"nobr":            strings.Repeat("<nobr>", 50000),
		"frameset":        strings.Repeat("<frameset>", 50000),
		"math":            strings.Repeat("<math><mi>", 50000),
		"a tags":          strings.Repeat("<a>x", 50000),
		"table soup":      strings.Repeat("<table><caption><colgroup><tbody><tr><th></table>", 20000),
	}
	for name, in := range cases {
		in := in
		start := time.Now()
		timed(t, name, 5*time.Second, func() {
			doc := ParseString(in, ParseOptions{})
			if d := depth(&doc.Node); d > 600 {
				t.Errorf("%s: tree depth %d exceeds limit", name, d)
			}
			_ = Serialize(&doc.Node)
		})
		t.Logf("%-16s %v", name, time.Since(start))
	}
}

func TestDepthLimitKeepsText(t *testing.T) {
	in := strings.Repeat("<div>", 600) + "hello"
	doc := ParseString(in, ParseOptions{})
	if !strings.Contains(doc.Body().TextContent(), "hello") {
		t.Fatal("text lost at depth limit")
	}
	if d := depth(&doc.Node); d > 515 {
		t.Fatalf("depth %d", d)
	}
}

func TestNodeLimit(t *testing.T) {
	in := strings.Repeat("<p>x", 10000)
	doc := ParseString(in, ParseOptions{Limits: Limits{MaxNodes: 100}})
	count := 0
	doc.Walk(func(*dom.Node) bool { count++; return true })
	if count > 110 {
		t.Fatalf("node limit not enforced: %d", count)
	}
}

func TestInputSizeLimit(t *testing.T) {
	doc := ParseString(strings.Repeat("a", 1000), ParseOptions{Limits: Limits{MaxInputSize: 10}})
	if got := doc.Body().TextContent(); got != strings.Repeat("a", 10) {
		t.Fatalf("got %q", got)
	}
}

func TestAttrLimits(t *testing.T) {
	in := "<div " + strings.Repeat("x", 2000) + "=1 ok=1 v=" + strings.Repeat("y", 100) + ">"
	doc := ParseString(in, ParseOptions{Limits: Limits{MaxAttrValueLen: 50}})
	div := doc.Body().FirstChild
	if len(div.Attrs) != 1 || div.Attrs[0].Name != "ok" {
		t.Fatalf("attrs = %+v", div.Attrs)
	}
	doc = ParseString("<p a=1 b=2 c=3 d=4>", ParseOptions{Limits: Limits{MaxAttrs: 2}})
	if n := len(doc.Body().FirstChild.Attrs); n != 2 {
		t.Fatalf("attr count %d", n)
	}
}

func TestControlCharsStripped(t *testing.T) {
	doc := ParseString("a\x01b\x7fc\uFDD0d&#x1;e", ParseOptions{StripControlChars: true})
	if got := doc.Body().TextContent(); got != "abcde" {
		t.Fatalf("got %q", got)
	}
	doc = ParseString("a\x01b", ParseOptions{})
	if got := doc.Body().TextContent(); got != "a\x01b" {
		t.Fatalf("spec mode got %q", got)
	}
}

// TestControlCharsInNames: by default control characters stay in tag and
// attribute names (parse errors only, as in the spec and browsers), so
// "<scr\x01ipt>" is an unknown element, not a script, and an end tag with
// one does not close a raw-text element.
func TestControlCharsInNames(t *testing.T) {
	doc := ParseString("<scr\x01ipt>a()</scr\x01ipt><img src=x one\x01rror=b()><script>c()</scr\x01ipt>d()</script>", ParseOptions{})
	body := doc.Body()
	var scripts, unknown int
	var walk func(n *dom.Node)
	walk = func(n *dom.Node) {
		if n.Type == dom.ElementNode {
			switch n.LocalName {
			case "script":
				scripts++
				if got := n.TextContent(); got != "c()</scr\x01ipt>d()" {
					t.Errorf("script text %q", got)
				}
			case "scr\x01ipt":
				unknown++
			case "img":
				if _, ok := n.GetAttribute("onerror"); ok {
					t.Errorf("img got an onerror attribute")
				}
				if _, ok := n.GetAttribute("one\x01rror"); !ok {
					t.Errorf("img lost its one\\x01rror attribute")
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(body)
	if scripts != 1 || unknown != 1 {
		t.Fatalf("scripts=%d unknown=%d, want 1 and 1", scripts, unknown)
	}
}
