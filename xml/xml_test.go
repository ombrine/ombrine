package xml

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"browser/dom"
	"browser/internal/fuzzcheck"
)

// dump renders a document as one line per node for comparison.
func dump(doc *dom.Document) string {
	var sb strings.Builder
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			sb.WriteString(strings.Repeat("  ", depth))
			switch c.Type {
			case dom.ElementNode:
				sb.WriteString("<{" + c.Namespace + "}")
				if c.Prefix != "" {
					sb.WriteString(c.Prefix + ":")
				}
				sb.WriteString(c.LocalName)
				for _, a := range c.Attrs {
					sb.WriteString(" {" + a.Namespace + "}")
					if a.Prefix != "" {
						sb.WriteString(a.Prefix + ":")
					}
					sb.WriteString(a.Name + "=" + strconv.Quote(a.Value))
				}
				sb.WriteString(">")
			case dom.TextNode:
				sb.WriteString("#text " + strconv.Quote(c.Data))
			case dom.CDATASectionNode:
				sb.WriteString("#cdata " + strconv.Quote(c.Data))
			case dom.CommentNode:
				sb.WriteString("#comment " + strconv.Quote(c.Data))
			case dom.ProcessingInstructionNode:
				sb.WriteString("#pi " + c.Target + " " + strconv.Quote(c.Data))
			case dom.DocumentTypeNode:
				sb.WriteString("#doctype " + c.Name + " " + strconv.Quote(c.PublicID) + " " + strconv.Quote(c.SystemID))
			}
			sb.WriteString("\n")
			walk(c, depth+1)
		}
	}
	walk(&doc.Node, 0)
	return sb.String()
}

func trimLines(s string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		out = append(out, strings.TrimRight(strings.TrimPrefix(l, "\t\t"), " "))
	}
	return strings.Join(out, "\n") + "\n"
}

const svgNS = "{http://www.w3.org/2000/svg}"

var wellFormed = []struct {
	name, in, want string
}{
	{"minimal", `<a/>`, `<{}a>`},
	{"decl", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><a>x</a>`, "<{}a>\n  #text \"x\""},
	{"decl single quotes", `<?xml version='1.1'?>` + "\n<a/>\n", `<{}a>`},
	{"svg namespaces", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><linearGradient id="g"/><use xlink:href="#g"/></svg>`, `
		<{http://www.w3.org/2000/svg}svg {http://www.w3.org/2000/xmlns/}xmlns="http://www.w3.org/2000/svg" {http://www.w3.org/2000/xmlns/}xmlns:xlink="http://www.w3.org/1999/xlink" {}viewBox="0 0 10 10">
		  <{http://www.w3.org/2000/svg}linearGradient {}id="g">
		  <{http://www.w3.org/2000/svg}use {http://www.w3.org/1999/xlink}xlink:href="#g">`},
	{"prefixed element and scoping", `<p:a xmlns:p="urn:p"><p:b xmlns:p="urn:q"/><p:c/><d xmlns="urn:d"><e/></d><f/></p:a>`, `
		<{urn:p}p:a {http://www.w3.org/2000/xmlns/}xmlns:p="urn:p">
		  <{urn:q}p:b {http://www.w3.org/2000/xmlns/}xmlns:p="urn:q">
		  <{urn:p}p:c>
		  <{urn:d}d {http://www.w3.org/2000/xmlns/}xmlns="urn:d">
		    <{urn:d}e>
		  <{}f>`},
	{"default ns undeclare", `<a xmlns="urn:a"><b xmlns=""><c/></b></a>`, `
		<{urn:a}a {http://www.w3.org/2000/xmlns/}xmlns="urn:a">
		  <{}b {http://www.w3.org/2000/xmlns/}xmlns="">
		    <{}c>`},
	{"xml prefix", `<a xml:lang="en" xml:space="preserve"/>`, `<{}a {http://www.w3.org/XML/1998/namespace}xml:lang="en" {http://www.w3.org/XML/1998/namespace}xml:space="preserve">`},
	{"cdata comment pi", `<?pi-before data?><!-- c1 --><a><![CDATA[<x> & ]]]><!--c2--><?t  d ?></a><!--after-->`, `
		#pi pi-before "data"
		#comment " c1 "
		<{}a>
		  #cdata "<x> & ]"
		  #comment "c2"
		  #pi t "d "
		#comment "after"`},
	{"text merge refs", `<a>x &lt;&gt;&amp;&apos;&quot; &#65;&#x42;&#x1F600; y</a>`, "<{}a>\n  #text \"x <>&'\\\" AB\U0001F600 y\""},
	{"attr normalization", "<a b=\"x\ty\nz\" c='&#9;&#10;' d=\"&lt;&amp;\"/>", `<{}a {}b="x y z" {}c="\t\n" {}d="<&">`},
	{"crlf", "<a>\r\nx\ry\r\n</a>", "<{}a>\n  #text \"\\nx\\ny\\n\""},
	{"doctype public", `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg/>`, `
		#doctype svg "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"
		<{}svg>`},
	{"doctype tricky subset", `<!DOCTYPE r SYSTEM "r.dtd" [
		<!ELEMENT r (#PCDATA|x)*>
		<!ATTLIST r a CDATA "]>" b CDATA '>]'>
		<!-- comment ] > -->
		<?pi ]> ?>
		<!NOTATION n PUBLIC "pub">
		<!ENTITY % pe "x">
		<!ENTITY e "v">
		%pe;
		<!ENTITY late "ignored">
	]>
	<r>&e;&late;</r>`, `
		#doctype r "" "r.dtd"
		<{}r>
		  #text "v"`},
	{"illustrator entities", `<?xml version="1.0" encoding="utf-8"?>
<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd" [
	<!ENTITY ns_extend "http://ns.adobe.com/Extensibility/1.0/">
	<!ENTITY ns_svg "http://www.w3.org/2000/svg">
	<!ENTITY ns_xlink "http://www.w3.org/1999/xlink">
]>
<svg version="1.1" xmlns:x="&ns_extend;" xmlns="&ns_svg;" xmlns:xlink="&ns_xlink;"><rect x:a="1"/></svg>`, `
		#doctype svg "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"
		<{http://www.w3.org/2000/svg}svg {}version="1.1" {http://www.w3.org/2000/xmlns/}xmlns:x="http://ns.adobe.com/Extensibility/1.0/" {http://www.w3.org/2000/xmlns/}xmlns="http://www.w3.org/2000/svg" {http://www.w3.org/2000/xmlns/}xmlns:xlink="http://www.w3.org/1999/xlink">
		  <{http://www.w3.org/2000/svg}rect {http://ns.adobe.com/Extensibility/1.0/}x:a="1">`},
	{"entity with markup", `<!DOCTYPE a [<!ENTITY m "<b c='1'>t&amp;&n;</b>"><!ENTITY n "N">]><a>x&m;y</a>`, `
		#doctype a "" ""
		<{}a>
		  #text "x"
		  <{}b {}c="1">
		    #text "t&N"
		  #text "y"`},
	{"entity char refs at declaration", `<!DOCTYPE a [<!ENTITY lt2 "&#38;#60;"><!ENTITY amp2 "&#38;#38;">]><a v="&lt2;">&amp2;</a>`, `
		#doctype a "" ""
		<{}a {}v="<">
		  #text "&"`},
	{"entity whitespace normalized in attr", `<!DOCTYPE a [<!ENTITY s "x&#10;y">]><a v="&s;">&s;</a>`, `
		#doctype a "" ""
		<{}a {}v="x y">
		  #text "x\ny"`},
	{"first entity declaration wins", `<!DOCTYPE a [<!ENTITY e "1"><!ENTITY e "2">]><a>&e;</a>`, "#doctype a \"\" \"\"\n<{}a>\n  #text \"1\""},
	{"external entity dropped", `<!DOCTYPE a [<!ENTITY ext SYSTEM "file:///etc/passwd">]><a>x&ext;y</a>`, "#doctype a \"\" \"\"\n<{}a>\n  #text \"xy\""},
	{"undeclared entity with external subset", `<!DOCTYPE a SYSTEM "a.dtd"><a>x&nbsp;y</a>`, "#doctype a \"\" \"a.dtd\"\n<{}a>\n  #text \"xy\""},
	{"utf8 bom and non-ascii names", "\xEF\xBB\xBF<été ñ='ü'>ö</été>", "<{}été {}ñ=\"ü\">\n  #text \"ö\""},
	{"whitespace outside root dropped", "  \n<!--c-->\n<a> </a>\n\n", "#comment \"c\"\n<{}a>\n  #text \" \""},
	{"xml-stylesheet pi", `<?xml-stylesheet href="a.css"?><a/>`, "#pi xml-stylesheet \"href=\\\"a.css\\\"\"\n<{}a>"},
	{"gt and close bracket in text", `<a>a > b ]] c</a>`, "<{}a>\n  #text \"a > b ]] c\""},
	{"end tag with space", `<a></a  >`, `<{}a>`},
	{"many attrs map path", `<a ` + manyAttrs(40) + `/>`, "<{}a" + manyAttrsWant(40) + ">"},
}

func manyAttrs(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString(" a" + strconv.Itoa(i) + "=\"" + strconv.Itoa(i) + "\"")
	}
	return sb.String()
}

func manyAttrsWant(n int) string {
	var sb strings.Builder
	for i := 0; i < n; i++ {
		sb.WriteString(" {}a" + strconv.Itoa(i) + "=\"" + strconv.Itoa(i) + "\"")
	}
	return sb.String()
}

func TestWellFormed(t *testing.T) {
	for _, tc := range wellFormed {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseString(tc.in, Options{})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got, want := dump(doc), trimLines(tc.want); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
			if doc.IsHTML || doc.ContentType != "application/xml" {
				t.Errorf("IsHTML=%v ContentType=%q", doc.IsHTML, doc.ContentType)
			}
		})
	}
}

func utf16Bytes(s string, be, bom bool) []byte {
	var out []byte
	put := func(u uint16) {
		if be {
			out = append(out, byte(u>>8), byte(u))
		} else {
			out = append(out, byte(u), byte(u>>8))
		}
	}
	if bom {
		put(0xFEFF)
	}
	for _, u := range utf16.Encode([]rune(s)) {
		put(u)
	}
	return out
}

func TestEncodings(t *testing.T) {
	src := `<?xml version="1.0" encoding="UTF-16"?><a b="é">x😀</a>`
	want := "<{}a {}b=\"é\">\n  #text \"x😀\"\n"
	for _, tc := range []struct {
		name    string
		in      []byte
		charset string
	}{
		{"utf16le bom", utf16Bytes(src, false, true), "UTF-16LE"},
		{"utf16be bom", utf16Bytes(src, true, true), "UTF-16BE"},
		{"utf16le sniff", utf16Bytes(src, false, false), "UTF-16LE"},
		{"utf16be sniff", utf16Bytes(src, true, false), "UTF-16BE"},
	} {
		doc, err := ParseBytes(tc.in, Options{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := dump(doc); got != want {
			t.Errorf("%s: got %q", tc.name, got)
		}
		if doc.CharacterSet != tc.charset {
			t.Errorf("%s: charset %q", tc.name, doc.CharacterSet)
		}
	}
	// Latin-1 declared.
	latin := []byte("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><a b=\"\xe9\">\xfc\x80</a>")
	doc, err := ParseBytes(latin, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := dump(doc); got != "<{}a {}b=\"é\">\n  #text \"ü€\"\n" { // windows-1252 per WHATWG
		t.Errorf("latin1: got %q", got)
	}
	// Unknown encoding.
	if _, err := ParseBytes([]byte(`<?xml version="1.0" encoding="x-bogus"?><a/>`), Options{}); err == nil {
		t.Error("unknown encoding accepted")
	}
	// Already-decoded text ignores the declaration (DOMParser).
	doc, err = ParseString("<?xml version=\"1.0\" encoding=\"windows-1251\"?><a>é</a>", Options{})
	if err != nil || doc.CharacterSet != "UTF-8" || doc.DocumentElement().TextContent() != "é" {
		t.Errorf("ParseString: %v %s", err, doc.CharacterSet)
	}
}

var malformed = []struct {
	name, in  string
	line, col int
	msg       string // substring of the message
}{
	{"mismatched tags", "<a>\n  <b></c></a>", 2, 6, "mismatched end tag"},
	{"unbound element prefix", "<a>\n<p:b/></a>", 2, 2, "unbound namespace prefix \"p\""},
	{"unbound attr prefix", `<a p:x="1"/>`, 1, 4, "unbound namespace prefix"},
	{"duplicate attribute", `<a x="1" y="2" x="3"/>`, 1, 16, "duplicate attribute"},
	{"duplicate expanded attribute", `<a xmlns:p="u" xmlns:q="u" p:x="1" q:x="2"/>`, 1, 36, "duplicate attribute {u}x"},
	{"lt in attribute", `<a x="1<2"/>`, 1, 8, "'<' not allowed"},
	{"bad char ref", "<a>\n&#0;</a>", 2, 1, "illegal character"},
	{"bad char ref surrogate", "<a>&#xD800;</a>", 1, 4, "illegal character"},
	{"malformed char ref", "<a>&#x;</a>", 1, 4, "malformed"},
	{"bare ampersand", "<a>a & b</a>", 1, 6, "'&' must start"},
	{"undefined entity", "<a>&nbsp;</a>", 1, 4, "undefined entity"},
	{"text after root", "<a/>\n  junk", 2, 3, "content after the root element"},
	{"text before root", "junk<a/>", 1, 1, "content before the root element"},
	{"second root", "<a/><b/>", 1, 5, "more than one root"},
	{"missing root", "<!-- only -->\n", 2, 1, "missing root element"},
	{"empty input", "", 1, 1, "missing root element"},
	{"double dash in comment", "<a><!-- a -- b --></a>", 1, 11, "'--' not allowed in comment"},
	{"comment ending --->", "<a><!-- a ---></a>", 1, 11, "'--' not allowed"},
	{"unterminated comment", "<a><!-- abc", 1, 12, "unexpected end of input in comment"},
	{"unterminated element", "<a>\n<b>", 2, 4, "not closed"},
	{"unterminated start tag", "<a x='1'", 1, 9, "unexpected end of input"},
	{"unterminated attr", "<a x='1", 1, 8, "unexpected end of input"},
	{"unterminated cdata", "<a><![CDATA[x", 1, 14, "CDATA"},
	{"unterminated pi", "<a><?pi x", 1, 10, "processing instruction"},
	{"invalid name start", "<a><1b/></a>", 1, 5, "invalid character '1' at start of element name"},
	{"invalid name char", "<a><b$/></a>", 1, 6, "unexpected character '$'"},
	{"invalid utf8", "<a>\nab\xff</a>", 2, 3, "invalid UTF-8"},
	{"control char", "<a>\x01</a>", 1, 4, "illegal character U+0001"},
	{"xml decl not at start", " <?xml version=\"1.0\"?><a/>", 1, 2, "XML declaration allowed only at the start"},
	{"reserved pi target", "<a><?XmL x?></a>", 1, 6, "reserved processing instruction target"},
	{"cdata end in text", "<a>x]]>y</a>", 1, 5, "']]>' not allowed"},
	{"unquoted attr", "<a x=1/>", 1, 6, "must be quoted"},
	{"no space between attrs", `<a x="1"y="2"/>`, 1, 9, "whitespace required"},
	{"xmlns empty prefix binding", `<a xmlns:p=""/>`, 1, 4, "empty string"},
	{"declare xmlns prefix", `<a xmlns:xmlns="urn:x"/>`, 1, 4, "xmlns prefix must not be declared"},
	{"rebind xml", `<a xmlns:xml="urn:x"/>`, 1, 4, "xml prefix cannot be bound"},
	{"bind to xml ns", `<a xmlns:p="http://www.w3.org/XML/1998/namespace"/>`, 1, 4, "reserved namespace"},
	{"bind to xmlns ns", `<a xmlns:p="http://www.w3.org/2000/xmlns/"/>`, 1, 4, "reserved namespace"},
	{"default to xml ns", `<a xmlns="http://www.w3.org/XML/1998/namespace"/>`, 1, 4, "default namespace cannot"},
	{"two colons", `<a:b:c xmlns:a="u"/>`, 1, 2, "invalid qualified name"},
	{"empty local", `<a: xmlns:a="u"/>`, 1, 2, "invalid qualified name"},
	{"empty prefix", `<:a/>`, 1, 2, "invalid qualified name"},
	{"xmlns element prefix", `<xmlns:a/>`, 1, 2, "xmlns prefix"},
	{"bad version", `<?xml version="2.0"?><a/>`, 1, 16, "unsupported XML version"},
	{"decl without version", `<?xml encoding="UTF-8"?><a/>`, 1, 7, "\"version\""},
	{"bad standalone", `<?xml version="1.0" standalone="maybe"?><a/>`, 1, 33, "standalone"},
	{"doctype after root", `<a/><!DOCTYPE a>`, 1, 5, "DOCTYPE not allowed"},
	{"two doctypes", `<!DOCTYPE a><!DOCTYPE a><a/>`, 1, 13, "more than one DOCTYPE"},
	{"unterminated doctype subset", `<!DOCTYPE a [<!ELEMENT a ANY>`, 1, 30, "unexpected end of input"},
	{"pe ref in entity value", `<!DOCTYPE a [<!ENTITY e "%x;">]><a/>`, 1, 26, "parameter entity"},
	{"bad pubid", `<!DOCTYPE a PUBLIC "a{b" "x"><a/>`, 1, 22, "public identifier"},
	{"recursive entity", "<!DOCTYPE a [<!ENTITY a \"&b;\"><!ENTITY b \"&a;\">]>\n<r>&a;</r>", 2, 4, "recursive"},
	{"recursive entity in attr", "<!DOCTYPE a [<!ENTITY a \"&b;\"><!ENTITY b \"&a;\">]>\n<r x='&a;'/>", 2, 7, "recursive"},
	{"unbalanced entity", "<!DOCTYPE a [<!ENTITY e \"<b>\">]>\n<a>&e;</b></a>", 2, 4, "not closed"},
	{"entity closes outer element", "<!DOCTYPE a [<!ENTITY e \"</a>\">]>\n<a>&e;", 2, 4, "outside this entity"},
	{"lt via entity in attr", "<!DOCTYPE a [<!ENTITY e \"<\">]>\n<a x='&e;'/>", 2, 7, "'<' not allowed"},
	{"external entity in attr", "<!DOCTYPE a [<!ENTITY e SYSTEM \"x\">]>\n<a x='&e;'/>", 2, 7, "external entity"},
	{"bare amp from entity", "<!DOCTYPE a [<!ENTITY e \"&#38;\">]>\n<a>&e;</a>", 2, 4, "'&' must start"},
	{"end tag outside", "</a>", 1, 1, "unexpected end tag"},
	{"reference in prolog", "&#65;<a/>", 1, 1, "content before the root element"},
	{"cdata outside root", "<![CDATA[x]]><a/>", 1, 1, "CDATA section outside"},
	{"col counts runes", "<a>éé&bogus;</a>", 1, 6, "undefined entity"},
}

func TestMalformed(t *testing.T) {
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := ParseString(tc.in, Options{})
			if doc == nil {
				t.Fatal("nil document")
			}
			var se *SyntaxError
			if !errors.As(err, &se) {
				t.Fatalf("want *SyntaxError, got %v", err)
			}
			if se.Line != tc.line || se.Col != tc.col || !strings.Contains(se.Msg, tc.msg) {
				t.Errorf("got %d:%d %q, want %d:%d containing %q", se.Line, se.Col, se.Msg, tc.line, tc.col, tc.msg)
			}
			if !strings.HasPrefix(err.Error(), "xml: line ") {
				t.Errorf("Error() = %q", err.Error())
			}
		})
	}
}

func TestPartialDocument(t *testing.T) {
	doc, err := ParseString(`<svg xmlns="http://www.w3.org/2000/svg"><rect/><g>text<circle></g></svg>`, Options{})
	if err == nil {
		t.Fatal("expected error")
	}
	want := svgNS + "svg {http://www.w3.org/2000/xmlns/}xmlns=\"http://www.w3.org/2000/svg\">\n  <" + svgNS + "rect>\n  <" + svgNS + "g>\n    #text \"text\"\n    <" + svgNS + "circle>\n"
	if got := dump(doc); got != "<"+want {
		t.Errorf("partial doc:\n%s", got)
	}
}

func TestOptions(t *testing.T) {
	doc, err := ParseString("<a/>", Options{URL: "http://x/a.svg", ContentType: "image/svg+xml"})
	if err != nil {
		t.Fatal(err)
	}
	if doc.URL != "http://x/a.svg" || doc.ContentType != "image/svg+xml" {
		t.Errorf("URL=%q ContentType=%q", doc.URL, doc.ContentType)
	}
	doc, err = Parse(strings.NewReader("<a>x</a>"), Options{})
	if err != nil || doc.DocumentElement() == nil || doc.DocumentElement().TextContent() != "x" {
		t.Errorf("Parse: %v", err)
	}
}

func expectLimitErr(t *testing.T, name, in string, opts Options, msg string) {
	t.Helper()
	start := time.Now()
	doc, err := ParseString(in, opts)
	if d := time.Since(start); d > time.Second {
		t.Errorf("%s: took %v", name, d)
	}
	if doc == nil {
		t.Fatalf("%s: nil doc", name)
	}
	var se *SyntaxError
	if !errors.As(err, &se) || !strings.Contains(se.Msg, msg) {
		t.Errorf("%s: got %v, want error containing %q", name, err, msg)
	}
}

func TestEntityBombs(t *testing.T) {
	laughs := `<?xml version="1.0"?>
<!DOCTYPE lolz [
 <!ENTITY lol "lol">
 <!ENTITY lol1 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">
 <!ENTITY lol2 "&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;">
 <!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">
 <!ENTITY lol4 "&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;">
 <!ENTITY lol5 "&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;&lol4;">
 <!ENTITY lol6 "&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;&lol5;">
 <!ENTITY lol7 "&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;&lol6;">
 <!ENTITY lol8 "&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;&lol7;">
 <!ENTITY lol9 "&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;&lol8;">
]>
`
	expectLimitErr(t, "billion laughs content", laughs+"<lolz>&lol9;</lolz>", Options{}, "entity")
	expectLimitErr(t, "billion laughs attr", laughs+"<lolz a='&lol9;'/>", Options{}, "limit exceeded")
	expectLimitErr(t, "billion laughs depth 100", laughs+"<lolz>&lol9;</lolz>", Options{Limits: Limits{MaxEntityDepth: 100}}, "more than 10000 entity expansions")

	big := strings.Repeat("x", 50000)
	quad := `<!DOCTYPE q [<!ENTITY a "` + big + `">]><q>` + strings.Repeat("&a;", 20000) + `</q>`
	expectLimitErr(t, "quadratic blowup", quad, Options{}, "more than 1048576 bytes")
	quadAttr := `<!DOCTYPE q [<!ENTITY a "` + big + `">]><q a="` + strings.Repeat("&a;", 20000) + `"/>`
	expectLimitErr(t, "quadratic blowup attr", quadAttr, Options{}, "limit exceeded")

	self := `<!DOCTYPE a [<!ENTITY e "x&e;">]><a>&e;</a>`
	expectLimitErr(t, "self recursion", self, Options{}, "recursive")
}

func TestExternalEntityNeverExpanded(t *testing.T) {
	in := `<!DOCTYPE a [
<!ENTITY % ext SYSTEM "http://127.0.0.1:1/evil.dtd">
%ext;
<!ENTITY xxe SYSTEM "file:///etc/passwd">
<!ENTITY pub PUBLIC "-//X//Y" "file:///etc/hostname">
]><a>[&xxe;&pub;&undeclared;]</a>`
	doc, err := ParseString(in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.DocumentElement().TextContent(); got != "[]" {
		t.Errorf("text = %q", got)
	}
	// Declared before the PE reference: still dropped, never read.
	doc, err = ParseString(`<!DOCTYPE a [<!ENTITY xxe SYSTEM "/etc/passwd">]><a>[&xxe;]</a>`, Options{})
	if err != nil || doc.DocumentElement().TextContent() != "[]" {
		t.Errorf("got %v %q", err, doc.DocumentElement().TextContent())
	}
}

func TestLimits(t *testing.T) {
	deep := strings.Repeat("<a>", 600) + strings.Repeat("</a>", 600)
	expectLimitErr(t, "depth", deep, Options{}, "nesting deeper than 512")
	if _, err := ParseString(strings.Repeat("<a>", 100)+strings.Repeat("</a>", 100), Options{}); err != nil {
		t.Errorf("depth 100: %v", err)
	}
	expectLimitErr(t, "attrs", "<a"+manyAttrs(30)+"/>", Options{Limits: Limits{MaxAttrs: 20}}, "more than 20 attributes")
	expectLimitErr(t, "nodes", "<a>"+strings.Repeat("<b/>", 200)+"</a>", Options{Limits: Limits{MaxNodes: 100}}, "more than 100 nodes")
	expectLimitErr(t, "name", "<"+strings.Repeat("n", 2000)+"/>", Options{}, "longer than 1024")
	expectLimitErr(t, "attr value", `<a b="`+strings.Repeat("v", 200)+`"/>`, Options{Limits: Limits{MaxAttrValueLen: 100}}, "attribute value longer")
	expectLimitErr(t, "comment", `<a><!--`+strings.Repeat("c", 200)+`--></a>`, Options{Limits: Limits{MaxCommentLen: 100}}, "comment longer")
	expectLimitErr(t, "input", `<a>`+strings.Repeat("c", 200)+`</a>`, Options{Limits: Limits{MaxInputSize: 100}}, "input exceeds")
	expectLimitErr(t, "entity depth", `<!DOCTYPE a [<!ENTITY a "&b;"><!ENTITY b "&c;"><!ENTITY c "x">]><a>&a;</a>`, Options{Limits: Limits{MaxEntityDepth: 2}}, "nested deeper than 2")
	if _, err := Parse(strings.NewReader(`<a>`+strings.Repeat("c", 200)+`</a>`), Options{Limits: Limits{MaxInputSize: 100}}); err == nil {
		t.Error("Parse: input limit not enforced")
	}
}

func TestLargeInputPerformance(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">`)
	for sb.Len() < 4<<20 {
		sb.WriteString(`<g id="g1" transform="translate(1,2)"><path d="M0 0 L10 10 C 1 2 3 4 5 6 Z" fill="#ff0000" stroke="none"/><text x="1" y="2">Hello &amp; world</text><use xlink:href="#g1"/></g>` + "\n")
	}
	sb.WriteString(`<text>` + strings.Repeat("long text ", 100000) + `</text><!--` + strings.Repeat("c", 1<<20) + `--></svg>`)
	start := time.Now()
	_, err := ParseString(sb.String(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("parsing %d bytes took %v", sb.Len(), d)
	}
}

func FuzzParse(f *testing.F) {
	for _, tc := range wellFormed {
		f.Add([]byte(tc.in))
	}
	for _, tc := range malformed {
		f.Add([]byte(tc.in))
	}
	f.Add(utf16Bytes(`<a b="c">d</a>`, false, true))
	f.Add([]byte(`<!DOCTYPE a [<!ENTITY a "&b;&b;"><!ENTITY b "<x>&c;</x>"><!ENTITY c "t">]><a x="&c;">&a;</a>`))
	for _, pat := range []string{"../svg/testdata/*.svg", "../layout/testdata/*.svg"} {
		files, _ := filepath.Glob(pat)
		for _, fn := range files {
			if d, err := os.ReadFile(fn); err == nil && len(d) <= 64<<10 {
				f.Add(d)
			}
		}
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			opts := Options{Limits: Limits{MaxNodes: 10000, MaxEntityExpansions: 1000, MaxEntityBytes: 1 << 16, MaxDepth: 256, MaxAttrs: 64}}
			doc, err := ParseBytes(b, opts)
			if doc == nil {
				t.Fatal("nil document")
			}
			checkLimits(t, doc, opts.Limits)
			if err != nil {
				var se *SyntaxError
				if !errors.As(err, &se) {
					t.Fatalf("non-SyntaxError: %v", err)
				}
				if se.Line < 1 || se.Col < 1 || se.Offset < 0 {
					t.Fatalf("bad position: %+v", se)
				}
				return
			}
			if doc.DocumentElement() == nil {
				t.Fatal("no root element on success")
			}
		}, b)
	})
}

// checkLimits verifies that a (possibly partial) document respects the node,
// depth and attribute limits it was parsed with.
func checkLimits(t *testing.T, doc *dom.Document, l Limits) {
	type item struct {
		n     *dom.Node
		depth int
	}
	nodes := 0
	stack := []item{{&doc.Node, 0}}
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if it.n.Type == dom.ElementNode {
			if it.depth > l.MaxDepth {
				t.Fatalf("element depth %d exceeds MaxDepth %d", it.depth, l.MaxDepth)
			}
			if len(it.n.Attrs) > l.MaxAttrs {
				t.Fatalf("%d attributes exceed MaxAttrs %d", len(it.n.Attrs), l.MaxAttrs)
			}
		}
		for c := it.n.FirstChild; c != nil; c = c.NextSibling {
			if nodes++; nodes > l.MaxNodes+1 {
				t.Fatalf("more than MaxNodes %d nodes", l.MaxNodes)
			}
			stack = append(stack, item{c, it.depth + 1})
		}
	}
}
