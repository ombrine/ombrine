package html

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// RES-03 residual: script-driven HTML parsing polls the interrupt state
// (dom.Document.InterruptHook, ParseOptions.Interrupt) and the DOM budget,
// so Stop and the script time limit cut a huge parse, and an interrupted
// fragment parse changes nothing.

// hugeMarkup is ~20 MB of markup: seconds to parse fully.
var hugeMarkup = strings.Repeat("<p class=a>text <b>bold</b></p>", 600000)

// mediumMarkup stays under the parser's node limit (the rest of a
// document.write is parsed after the script).
var mediumMarkup = strings.Repeat("<p class=a>text <b>bold</b></p>", 300000)

// interruptAfter returns a hook that reports true from d on.
func interruptAfter(d time.Duration) func() bool {
	at := time.Now().Add(d)
	return func() bool { return time.Now().After(at) }
}

func newHTMLDoc() (*dom.Document, *dom.Node) {
	d := dom.NewDocument()
	html := d.CreateElement("html")
	d.AppendChild(html)
	body := d.CreateElement("body")
	html.AppendChild(body)
	return d, body
}

func checkQuick(t *testing.T, name string, start time.Time) {
	t.Helper()
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("%s: took %v after an interrupt at 30 ms", name, el)
	}
}

func TestFragmentEntryPointsInterruptible(t *testing.T) {
	entries := []struct {
		name string
		run  func(n *dom.Node) error
	}{
		{"innerHTML", func(n *dom.Node) error { return SetInnerHTML(n, hugeMarkup) }},
		{"setHTMLUnsafe", func(n *dom.Node) error { return SetHTMLUnsafe(n, hugeMarkup) }},
		{"outerHTML", func(n *dom.Node) error { return SetOuterHTML(n.FirstChild, hugeMarkup) }},
		{"insertAdjacentHTML", func(n *dom.Node) error { return InsertAdjacentHTML(n, "beforeend", hugeMarkup) }},
		{"createContextualFragment", func(n *dom.Node) error {
			_, err := ParseFragmentChecked(hugeMarkup, n, ParseOptions{})
			return err
		}},
	}
	for _, e := range entries {
		d, body := newHTMLDoc()
		old := d.CreateElement("div")
		body.AppendChild(old)
		d.InterruptHook = interruptAfter(30 * time.Millisecond)
		start := time.Now()
		err := e.run(body)
		checkQuick(t, e.name, start)
		if err != ErrInterrupted {
			t.Errorf("%s: err = %v, want ErrInterrupted", e.name, err)
		}
		// abort before inserting: the tree is as it was
		if body.FirstChild != old || old.NextSibling != nil || old.FirstChild != nil {
			t.Errorf("%s: tree changed by an interrupted parse", e.name)
		}
	}
}

func TestDocumentParseInterruptible(t *testing.T) {
	// DOMParser, parseHTMLUnsafe, XHR responseXML: a new document
	start := time.Now()
	d, err := ParseChecked(hugeMarkup, ParseOptions{Interrupt: interruptAfter(30 * time.Millisecond)})
	checkQuick(t, "ParseChecked", start)
	if err != ErrInterrupted || d == nil {
		t.Fatalf("ParseChecked: err = %v", err)
	}
	if d.ReadyState != "interactive" {
		t.Errorf("an interrupted document is not finished: readyState %q", d.ReadyState)
	}
	// uninterrupted, the same call parses everything
	small := strings.Repeat("<p>x</p>", 100)
	d, err = ParseChecked(small, ParseOptions{Interrupt: func() bool { return false }})
	if err != nil || len(d.GetElementsByTagName("p")) != 100 {
		t.Errorf("uninterrupted parse: err %v", err)
	}
}

func TestDocumentWriteInterruptible(t *testing.T) {
	// document.write into the document's own parser, from a script
	d := dom.NewDocument()
	p := NewParser(ParseOptions{Document: d, ScriptingEnabled: true})
	var start time.Time
	wrote := false
	p.opts.OnScript = func(el *dom.Node) {
		if wrote {
			return
		}
		wrote = true
		d.InterruptHook = interruptAfter(30 * time.Millisecond)
		start = time.Now()
		p.DocumentWrite(mediumMarkup)
		checkQuick(t, "document.write", start)
		d.InterruptHook = nil // the script ended
	}
	p.Write("<!doctype html><body><script>x</script><div id=after></div>")
	p.Close()
	if !wrote {
		t.Fatal("script not run")
	}
	// the parser stays usable: the rest of the page was parsed
	if d.GetElementByID("after") == nil {
		t.Error("parser unusable after an interrupted document.write")
	}

	// document.open()ed document: writes go to a fresh parser
	d2, _ := newHTMLDoc()
	for d2.FirstChild != nil {
		d2.RemoveChild(d2.FirstChild)
	}
	d2.InterruptHook = interruptAfter(30 * time.Millisecond)
	op := NewParser(ParseOptions{Document: d2})
	start = time.Now()
	op.Write(hugeMarkup)
	checkQuick(t, "document.open write", start)
	if op.Aborted() != ErrInterrupted {
		t.Errorf("open parser: Aborted() = %v", op.Aborted())
	}
}

func TestFragmentParseStopsAtDOMBudget(t *testing.T) {
	d, body := newHTMLDoc()
	b := dom.NewBudget()
	defer b.Close()
	b.SetLimits(0, 20000)
	d.SetBudget(b)
	old := d.CreateElement("div")
	body.AppendChild(old)
	start := time.Now()
	err := SetInnerHTML(body, hugeMarkup)
	if err != ErrDOMBudget {
		t.Fatalf("innerHTML over the DOM budget: err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("stopping at the budget took %v", time.Since(start))
	}
	if body.FirstChild != old {
		t.Error("tree changed by a parse stopped at the DOM budget")
	}
	// the abandoned fragment no longer counts
	if _, n := b.Usage(); b.Exceeded() || n > 100 {
		t.Errorf("after the abandoned parse: exceeded %v, %d nodes", b.Exceeded(), n)
	}
	// a document parse keeps what it built and stops
	b2 := dom.NewBudget()
	defer b2.Close()
	b2.SetLimits(0, 20000)
	d2, err := ParseChecked(hugeMarkup, ParseOptions{Budget: b2})
	if err != ErrDOMBudget {
		t.Fatalf("document parse over the budget: err = %v", err)
	}
	if n := len(d2.GetElementsByTagName("p")); n == 0 || n >= 600000 {
		t.Errorf("document parse over the budget kept %d paragraphs", n)
	}
}
