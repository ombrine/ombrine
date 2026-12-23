package xml

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/fuzzcheck"
)

// CDATA sections in XHTML <style>/<script> are character data of the
// element (its child text content), as the CSS2 reftest references need.
func TestCDATAInStyleAndScript(t *testing.T) {
	src := `<html xmlns="http://www.w3.org/1999/xhtml"><head>` +
		`<style type="text/css"><![CDATA[ td {border: green solid 10px;} p > a {} ]]></style>` +
		`<script>//<![CDATA[
if (1 < 2 && 3 > 2) {}
//]]></script></head><body/></html>`
	doc, err := ParseString(src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var style, script *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		switch n.LocalName {
		case "style":
			style = n
		case "script":
			script = n
		}
		return true
	})
	if style == nil || script == nil {
		t.Fatal("missing elements")
	}
	if got := style.ChildTextContent(); got != " td {border: green solid 10px;} p > a {} " {
		t.Errorf("style text %q", got)
	}
	if got := script.ChildTextContent(); !strings.Contains(got, "if (1 < 2 && 3 > 2) {}") || strings.Contains(got, "CDATA[\n") && !strings.HasPrefix(got, "//") {
		t.Errorf("script text %q", got)
	}
	if style.FirstChild.Type != dom.CDATASectionNode {
		t.Errorf("style child type %v", style.FirstChild.Type)
	}
}

// OnScript runs when a script's end tag is parsed, with the element
// connected, complete and marked parser-inserted, before later content
// exists.
func TestOnScript(t *testing.T) {
	src := `<html xmlns="http://www.w3.org/1999/xhtml"><head><script>a</script></head>` +
		`<body><p id="x"/><script src="s.js"/><svg xmlns="http://www.w3.org/2000/svg"><script>b</script></svg><p id="y"/></body></html>`
	doc := dom.NewDocument()
	var seen []string
	_, err := ParseString(src, Options{
		Document: doc,
		OnScript: func(el *dom.Node) {
			if !el.IsConnected() || !el.ParserInserted() {
				t.Errorf("script not connected/parser-inserted")
			}
			_, hasY := findID(doc, "y")
			seen = append(seen, el.Namespace[len(el.Namespace)-5:]+":"+el.ChildTextContent()+":"+boolStr(hasY))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IsHTML {
		t.Error("document still HTML")
	}
	want := "xhtml:a:false,xhtml::false,0/svg:b:false"
	if got := strings.Join(seen, ","); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestAbort(t *testing.T) {
	src := `<r xmlns="http://www.w3.org/1999/xhtml"><script>1</script><script>2</script></r>`
	n := 0
	_, err := ParseString(src, Options{OnScript: func(*dom.Node) { n++ }, Abort: func() bool { return true }})
	if err != ErrAborted || n != 1 {
		t.Errorf("err %v n %d", err, n)
	}
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func findID(doc *dom.Document, id string) (*dom.Node, bool) {
	var found *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if v, ok := n.GetAttribute("id"); ok && v == id {
			found = n
		}
		return found == nil
	})
	return found, found != nil
}

// Documents with an XHTML public identifier know the HTML named
// character references; others drop (external subset) or reject them.
func TestXHTMLEntities(t *testing.T) {
	const strict = `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-strict.dtd">`
	doc, err := ParseString(strict+`<p title="a&nbsp;b&lt;">x&nbsp;&eacute;&lt;&amp;lt;</p>`, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p := doc.DocumentElement()
	if v, _ := p.GetAttribute("title"); v != "a\u00a0b<" {
		t.Errorf("attr %q", v)
	}
	if got := p.TextContent(); got != "x\u00a0\u00e9<&lt;" {
		t.Errorf("text %q", got)
	}
	// An HTML reference whose replacement is markup stays character data.
	doc, err = ParseString(strict+`<p>&LT;b&GT;</p>`, Options{})
	if err != nil || doc.DocumentElement().FirstChild == nil || doc.DocumentElement().TextContent() != "<b>" {
		t.Errorf("LT: %v", err)
	}
	// Unknown public ID: dropped (non-validating, external subset unread).
	doc, err = ParseString(`<!DOCTYPE p SYSTEM "x.dtd"><p>a&nbsp;b</p>`, Options{})
	if err != nil || doc.DocumentElement().TextContent() != "ab" {
		t.Errorf("system: %v", err)
	}
	// No DOCTYPE: error.
	if _, err := ParseString(`<p>a&nbsp;b</p>`, Options{}); err == nil {
		t.Error("undeclared entity accepted")
	}
	// Internal subset declarations win.
	doc, err = ParseString(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.1//EN" "x" [<!ENTITY nbsp "N">]><p>&nbsp;</p>`, Options{})
	if err != nil || doc.DocumentElement().TextContent() != "N" {
		t.Errorf("internal: %v", err)
	}
}

func TestTransportCharset(t *testing.T) {
	body := []byte("<?xml version=\"1.0\" encoding=\"windows-1252\"?><p>\xe6</p>")
	doc, err := ParseBytes(body, Options{Charset: "windows-1251"})
	if err != nil {
		t.Fatal(err)
	}
	if doc.CharacterSet != "windows-1251" || doc.DocumentElement().TextContent() != "ж" {
		t.Errorf("transport: %s %q", doc.CharacterSet, doc.DocumentElement().TextContent())
	}
	doc, _ = ParseBytes(body, Options{})
	if doc.CharacterSet != "windows-1252" || doc.DocumentElement().TextContent() != "æ" {
		t.Errorf("decl: %s", doc.CharacterSet)
	}
	doc, _ = ParseBytes([]byte("<?xml version=\"1.0\" encoding=\"iso-8859-2\"?><p/>"), Options{Charset: "\vbogus"})
	if doc.CharacterSet != "ISO-8859-2" {
		t.Errorf("bad transport label: %s", doc.CharacterSet)
	}
	doc, _ = ParseBytes(append([]byte{0xEF, 0xBB, 0xBF}, body...), Options{Charset: "windows-1251"})
	if doc.CharacterSet != "UTF-8" {
		t.Errorf("BOM: %s", doc.CharacterSet)
	}
	doc, _ = ParseBytes([]byte("<?xml version=\"1.0\" encoding=\"shift_jis\"?><p/>"), Options{})
	if doc.CharacterSet != "Shift_JIS" {
		t.Errorf("canonical: %s", doc.CharacterSet)
	}
}

// FuzzParseXHTML parses with HTML entities, a transport charset and an
// OnScript callback that mutates the document (as page scripts may).
func FuzzParseXHTML(f *testing.F) {
	const strict = `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "x">`
	f.Add([]byte(strict+`<html xmlns="http://www.w3.org/1999/xhtml"><head><style><![CDATA[p{}]]></style><script>a</script></head><body>&nbsp;&LT;<p title="&eacute;"/><script/></body></html>`), "")
	f.Add([]byte(`<?xml version="1.0" encoding="windows-1251"?><r xmlns:s="http://www.w3.org/2000/svg"><s:script>x</s:script>&#xe9;</r>`), "koi8-r")
	f.Add([]byte(`<?xml-stylesheet href="a.css"?><a><![CDATA[]]]]><![CDATA[>]]></a>`), "utf-16le")
	f.Fuzz(func(t *testing.T, b []byte, charset string) {
		fuzzcheck.Run(t, func() {
			n := 0
			doc, _ := ParseBytes(b, Options{
				Charset: charset,
				Limits:  Limits{MaxNodes: 10000, MaxEntityExpansions: 1000, MaxEntityBytes: 1 << 16, MaxDepth: 256, MaxAttrs: 64},
				OnScript: func(el *dom.Node) {
					n++
					switch n % 3 {
					case 0:
						if p := el.Parent; p != nil {
							_ = p.RemoveChild(el)
						}
					case 1:
						if r := el.OwnerDocument.DocumentElement(); r != nil {
							_ = r.AppendChild(el.OwnerDocument.CreateTextNode("x"))
						}
					}
				},
				Abort: func() bool { return n > 50 },
			})
			if doc == nil {
				t.Fatal("nil document")
			}
		}, b, charset)
	})
}

func TestTemplateContents(t *testing.T) {
	doc, err := ParseString(`<html xmlns="http://www.w3.org/1999/xhtml"><body><template id="t"><p>a</p><template><b/></template></template></body></html>`, Options{})
	if err != nil {
		t.Fatal(err)
	}
	tpl, _ := findID(doc, "t")
	if tpl == nil || tpl.FirstChild != nil || tpl.TemplateContent == nil {
		t.Fatal("template children not in its contents")
	}
	c := tpl.TemplateContent
	if c.FirstChild == nil || c.FirstChild.LocalName != "p" || c.FirstChild.OwnerDocument == doc {
		t.Errorf("contents: %v", c.FirstChild)
	}
	inner := c.LastChild
	if inner.FirstChild != nil || inner.TemplateContent == nil || inner.TemplateContent.FirstChild.LocalName != "b" {
		t.Error("nested template")
	}
}
