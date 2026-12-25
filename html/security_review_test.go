package html

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// TestSecPushAFESameAttrsFast verifies that pushAFE does not exhibit
// cubic uninterruptible CPU blowup on repeated formatting elements with
// many attributes (PARSE-01).
func TestSecPushAFESameAttrsFast(t *testing.T) {
	var baseAttrs strings.Builder
	for i := 0; i < 1023; i++ {
		fmt.Fprintf(&baseAttrs, " a%d=\"\"", i)
	}
	base := baseAttrs.String()
	var sb strings.Builder
	sb.WriteString("<!doctype html>")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "<b%s k=\"%d\">", base, i)
	}
	in := sb.String()
	start := time.Now()
	doc := ParseString(in, ParseOptions{})
	elapsed := time.Since(start)
	if doc == nil {
		t.Fatal("nil doc")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("pushAFE with 200x1024 attrs took %v (expected < 5s)", elapsed)
	}
}

// TestSecAFEMarkerLeakAndScan verifies that <caption> at MaxDepth and
// <template> unwinding do not leak unbounded entries into p.afe and that
// afeIndex does not scan past markers (PARSE-01).
func TestSecAFEMarkerLeakAndScan(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<!doctype html>")
	for i := 0; i < 509; i++ {
		sb.WriteString("<div>")
	}
	sb.WriteString("<table>")
	for i := 0; i < 5000; i++ {
		sb.WriteString("<caption>")
	}
	p := NewParser(ParseOptions{})
	p.Write(sb.String())
	if len(p.afe) > 1024 {
		t.Fatalf("p.afe leaked %d entries at MaxDepth (expected <= 1024)", len(p.afe))
	}
	p.Close()

	// Also test <template> unwinding past an inner <object> marker.
	var tsb strings.Builder
	tsb.WriteString("<!doctype html>")
	for i := 0; i < 200; i++ {
		tsb.WriteString("<template><b id=a><b id=b><object></template>")
	}
	p2 := NewParser(ParseOptions{})
	p2.Write(tsb.String())
	if len(p2.afe) > 64 {
		t.Fatalf("p.afe leaked %d entries across </template> (expected <= 64)", len(p2.afe))
	}
	p2.Close()
}

// TestSecMergeAttrsRespectsMaxAttrs verifies that repeated <html>/<body>
// start tags enforce Limits.MaxAttrs (PARSE-01).
func TestSecMergeAttrsRespectsMaxAttrs(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<!doctype html><html><body>")
	for tag := 0; tag < 20; tag++ {
		sb.WriteString("<body")
		for a := 0; a < 50; a++ {
			fmt.Fprintf(&sb, " a%d_%d=\"1\"", tag, a)
		}
		sb.WriteString(">")
	}
	doc := ParseString(sb.String(), ParseOptions{Limits: Limits{MaxAttrs: 100}})
	if got := len(doc.Body().Attrs); got > 100 {
		t.Fatalf("body has %d attributes, exceeds MaxAttrs=100", got)
	}
}

type countingReader struct {
	remaining int
	readBytes int
}

func (r *countingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := len(p)
	if n > r.remaining {
		n = r.remaining
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	r.remaining -= n
	r.readBytes += n
	return n, nil
}

// TestSecMaxInputSizeStreamingAndReader verifies that Limits.MaxInputSize
// holds across streaming Write chunks, pre-truncation allocation, and
// io.Reader entry points Parse/ParseFragment (PARSE-01).
func TestSecMaxInputSizeStreamingAndReader(t *testing.T) {
	// 1. Streaming Write across >64 KiB chunks must respect cumulative MaxInputSize.
	p := NewParser(ParseOptions{Limits: Limits{MaxInputSize: 150_000}})
	chunk := strings.Repeat("x", 80_000)
	for i := 0; i < 6; i++ {
		p.Write(chunk)
	}
	p.Close()
	if got := len(p.Document().Body().TextContent()); got > 150_000 {
		t.Fatalf("streaming Write parsed %d bytes, exceeding MaxInputSize=150000", got)
	}

	// 2. Parse(r) must not read unboundedly past MaxInputSize.
	cr := &countingReader{remaining: 1 << 20}
	if _, err := Parse(cr, ParseOptions{Limits: Limits{MaxInputSize: 1024}}); err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	if cr.readBytes > 64<<10 {
		t.Fatalf("Parse read %d bytes from io.Reader for MaxInputSize=1024", cr.readBytes)
	}

	// 3. appendInput must not allocate a huge rune buffer before truncating.
	p2 := NewParser(ParseOptions{Limits: Limits{MaxInputSize: 1024}})
	p2.Write(strings.Repeat("a", 256<<10))
	if cap(p2.tok.buf) > 16<<10 {
		t.Fatalf("tokenizer buf cap=%d for MaxInputSize=1024", cap(p2.tok.buf))
	}
	p2.Close()
}

type reentrantCEHooks struct {
	p       *Parser
	fired   bool
	wroteOK bool
}

func (h *reentrantCEHooks) CreateElementForToken(doc *dom.Document, ns, local string, attrs []dom.Attr) *dom.Node {
	if !h.fired && local == "b" {
		for _, a := range attrs {
			if a.Name == "is" && a.Value == "x-b" {
				h.fired = true
				h.wroteOK = h.p.DocumentWrite("</b></b></b>")
			}
		}
	}
	return nil
}
func (h *reentrantCEHooks) BeforeParserInsert() bool                                               { return false }
func (h *reentrantCEHooks) AfterParserInsert(bool)                                                 {}
func (h *reentrantCEHooks) Connected(*dom.Node)                                                    {}
func (h *reentrantCEHooks) Disconnected(*dom.Node)                                                 {}
func (h *reentrantCEHooks) Adopted(*dom.Node, *dom.Document, *dom.Document)                        {}
func (h *reentrantCEHooks) AttributeChanged(*dom.Node, string, string, string, bool, string, bool) {}
func (h *reentrantCEHooks) Cloned(*dom.Node)                                                       {}

var _ dom.ParserCustomElementHooks = (*reentrantCEHooks)(nil)

// TestSecDocumentWriteReentrancyAndLimits verifies that reentrant
// DocumentWrite from custom element hooks is refused without panicking,
// and nested DocumentWrite preserves outer limits and flushes pending text.
func TestSecDocumentWriteReentrancyAndLimits(t *testing.T) {
	// 1. Reentrant DocumentWrite during adoptionAgency must not panic or succeed.
	savedRecover := recoverPanics
	recoverPanics = false
	defer func() { recoverPanics = savedRecover }()

	doc := dom.NewDocument()
	hooks := &reentrantCEHooks{}
	doc.CustomElements = hooks
	var p *Parser
	p = NewParser(ParseOptions{
		Document:         doc,
		ScriptingEnabled: true,
		OnScript: func(script *dom.Node) {
			p.DocumentWrite(`<b is="x-b"><div><b is="x-b"></b></div>`)
		},
	})
	hooks.p = p
	p.Write(`<!doctype html><script></script>`)
	p.Close()
	if !hooks.fired {
		t.Fatal("reentrant custom element hook never fired")
	}
	if hooks.wroteOK {
		t.Fatal("DocumentWrite succeeded reentrantly from custom element constructor")
	}

	// 2. Nested DocumentWrite must not truncate outer DocumentWrite tail
	// synchronously and must flush pending text before returning.
	var p2 *Parser
	var seenText string
	var tailAfterOuterWrite bool
	depth := 0
	p2 = NewParser(ParseOptions{
		ScriptingEnabled: true,
		OnScript: func(script *dom.Node) {
			depth++
			switch depth {
			case 1:
				p2.DocumentWrite(`<p id="t">A</p><script></script><span id="tail">Z</span>`)
				tailAfterOuterWrite = p2.Document().GetElementByID("tail") != nil
			case 2:
				p2.DocumentWrite(`<b>middle text longer than tail</b>`)
			}
		},
	})
	p2.Write(`<!doctype html><script></script>`)
	p2.Close()
	if !tailAfterOuterWrite {
		t.Fatal("outer DocumentWrite tail was truncated synchronously after nested DocumentWrite")
	}

	// 3. Pending text coalesced during DocumentWrite must be visible immediately after DocumentWrite returns.
	var p3 *Parser
	p3 = NewParser(ParseOptions{
		ScriptingEnabled: true,
		OnScript: func(script *dom.Node) {
			p3.DocumentWrite(`hello`)
			p3.DocumentWrite(` world`)
			seenText = p3.Document().Body().TextContent()
		},
	})
	p3.Write(`<!doctype html><body><script></script>`)
	p3.Close()
	if !strings.Contains(seenText, "hello world") {
		t.Fatalf("pending text not flushed after DocumentWrite: got %q", seenText)
	}
}

// TestSecAdoptionAgencyPreservesAttrHash verifies that adoptionAgency copies
// attrHash when reinserting a cloned formatting element into p.afe so the
// HTML5 Noah's Ark limit (at most 3 identical entries) still holds.
func TestSecAdoptionAgencyPreservesAttrHash(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("<!doctype html>")
	// 8 nested <div>s hit the outer-loop limit of adoptionAgency so the
	// reinserted formatting element stays in p.afe across iterations.
	block := `<b class="x">` + strings.Repeat("<div>", 8) + `</b>` + strings.Repeat("</div>", 8)
	for i := 0; i < 20; i++ {
		sb.WriteString(block)
	}
	p := NewParser(ParseOptions{})
	p.Write(sb.String())
	if len(p.afe) > 3 {
		t.Fatalf("p.afe grew to %d entries after repeated adoptionAgency (expected <= 3 per Noah's Ark)", len(p.afe))
	}
	p.Close()
}

type panickingCEHooks struct {
	panicked bool
}

func (h *panickingCEHooks) CreateElementForToken(doc *dom.Document, ns, local string, attrs []dom.Attr) *dom.Node {
	if !h.panicked && local == "x-boom" {
		h.panicked = true
		panic("custom element constructor panic")
	}
	return nil
}
func (h *panickingCEHooks) BeforeParserInsert() bool                                               { return false }
func (h *panickingCEHooks) AfterParserInsert(bool)                                                 {}
func (h *panickingCEHooks) Connected(*dom.Node)                                                    {}
func (h *panickingCEHooks) Disconnected(*dom.Node)                                                 {}
func (h *panickingCEHooks) Adopted(*dom.Node, *dom.Document, *dom.Document)                        {}
func (h *panickingCEHooks) AttributeChanged(*dom.Node, string, string, string, bool, string, bool) {}
func (h *panickingCEHooks) Cloned(*dom.Node)                                                       {}

var _ dom.ParserCustomElementHooks = (*panickingCEHooks)(nil)

// TestSecDocumentWriteAfterCustomElementPanic verifies that a panic inside
// CreateElementForToken recovered by runScript does not leave inCustomHook > 0
// and permanently disable subsequent DocumentWrite calls.
func TestSecDocumentWriteAfterCustomElementPanic(t *testing.T) {
	doc := dom.NewDocument()
	doc.CustomElements = &panickingCEHooks{}
	var p *Parser
	step := 0
	secondOK := false
	p = NewParser(ParseOptions{
		Document:         doc,
		ScriptingEnabled: true,
		OnScript: func(script *dom.Node) {
			step++
			if step == 1 {
				p.DocumentWrite(`<x-boom></x-boom>`)
			} else if step == 2 {
				secondOK = p.DocumentWrite(`<p id="after">ok</p>`)
			}
		},
	})
	p.Write(`<!doctype html><script></script><script></script>`)
	p.Close()
	if !secondOK || p.Document().GetElementByID("after") == nil {
		t.Fatalf("DocumentWrite after recovered custom element panic failed (ok=%v)", secondOK)
	}
}

// TestSecFragmentDeclarativeShadowRootAndTextOwner verifies that an aborted
// fragment parse with declarative shadow roots does not leave a shadow root
// attached to the live context element, and that <template> text nodes have
// the template content's OwnerDocument (PARSE-02).
func TestSecFragmentDeclarativeShadowRootAndTextOwner(t *testing.T) {
	// 1. <template> text node OwnerDocument must match template content's OwnerDocument.
	doc := ParseString("<!doctype html><template>hello</template>", ParseOptions{})
	var tmpl *dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.LocalName == "template" {
			tmpl = n
			return false
		}
		return true
	})
	if tmpl == nil || tmpl.TemplateContent == nil || tmpl.TemplateContent.FirstChild == nil {
		t.Fatal("missing template content text node")
	}
	if tmpl.TemplateContent.FirstChild.OwnerDocument != tmpl.TemplateContent.OwnerDocument {
		t.Fatalf("template text OwnerDocument = %p, want template inert doc %p",
			tmpl.TemplateContent.FirstChild.OwnerDocument, tmpl.TemplateContent.OwnerDocument)
	}

	// 2. Aborted fragment parse must not leave a shadow root on live context.
	host := doc.CreateElement("div")
	doc.Body().AppendChild(host)
	calls := 0
	markup := `<template shadowrootmode="open"><p>partial</p></template>` + strings.Repeat("<span>x</span>", 4000)
	_, err := ParseFragmentChecked(markup, host, ParseOptions{
		AllowDeclarativeShadowRoots: true,
		Interrupt: func() bool {
			calls++
			return calls >= 2
		},
	})
	if err != ErrInterrupted {
		t.Fatalf("expected ErrInterrupted, got %v", err)
	}
	if host.IsShadowHost() {
		t.Fatal("aborted fragment parse left a declarative shadow root attached to live context")
	}
}

// TestSecSVGScriptFragmentAlreadyStarted verifies that SVG <script> elements
// parsed in fragments are marked already-started (PARSE-02).
func TestSecSVGScriptFragmentAlreadyStarted(t *testing.T) {
	doc := dom.NewDocument()
	div := doc.CreateElement("div")
	nodes := ParseFragmentString("<svg><script>alert(1)</script></svg>", div, ParseOptions{})
	if len(nodes) == 0 {
		t.Fatal("no fragment nodes")
	}
	var script *dom.Node
	nodes[0].Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.LocalName == "script" && n.Namespace == dom.NamespaceSVG {
			script = n
			return false
		}
		return true
	})
	if script == nil {
		t.Fatal("missing SVG script")
	}
	if !script.ScriptAlreadyStarted() {
		t.Fatal("fragment-parsed SVG <script> must have ScriptAlreadyStarted() == true")
	}
}

// TestSecTableModesAtMaxDepth verifies that table insertion modes do not
// corrupt the open-elements stack or wedge in modeInColumnGroup at MaxDepth.
func TestSecTableModesAtMaxDepth(t *testing.T) {
	// Case 1: <tbody> fails at MaxDepth; <tr> must not pop back to <html>.
	in1 := "<!doctype html><div><div><div><div><div><table><tbody><tr><td>x</td></tr></table>"
	doc1 := ParseString(in1, ParseOptions{Limits: Limits{MaxDepth: 8}})
	for c := doc1.DocumentElement().FirstChild; c != nil; c = c.NextSibling {
		if c.LocalName == "tr" {
			t.Fatal("<tr> was inserted directly under <html> due to unguarded modeInTableBody at MaxDepth")
		}
	}

	// Case 2: <colgroup> fails at MaxDepth; parser must not wedge and drop trailing content.
	in2 := "<!doctype html><div><div><div><div><div><table><colgroup></table><p id=after>ok</p>"
	doc2 := ParseString(in2, ParseOptions{Limits: Limits{MaxDepth: 8}})
	if doc2.GetElementByID("after") == nil {
		t.Fatal("parser wedged in modeInColumnGroup at MaxDepth and dropped <p id=after>")
	}
}

// TestSecTokenizerTmpBounded verifies that tokenizer.tmp does not grow
// unboundedly on huge rawtext/script end-tag names or double-escape tags.
func TestSecTokenizerTmpBounded(t *testing.T) {
	p := NewParser(ParseOptions{})
	p.Write("<script></" + strings.Repeat("a", 200_000) + ">")
	if cap(p.tok.tmp) > 65536 {
		t.Fatalf("tokenizer tmp cap=%d after rawtext end tag (expected <= 65536)", cap(p.tok.tmp))
	}
	p.Close()

	p2 := NewParser(ParseOptions{})
	p2.Write("<script><!--<" + strings.Repeat("a", 200_000) + " ")
	if cap(p2.tok.tmp) > 65536 {
		t.Fatalf("tokenizer tmp cap=%d after script double-escape start (expected <= 65536)", cap(p2.tok.tmp))
	}
	p2.Close()
}
