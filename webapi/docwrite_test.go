package webapi_test

import (
	"strings"
	"testing"

	"browser/webapi/webapitest"
)

const asyncWriteWarning = "Failed to execute 'write' on 'Document': It isn't possible to write into a document from an asynchronously-loaded external script unless it is explicitly opened."

// TestDocumentWriteFromAsyncExternalScriptIgnored: document.write from an
// external script with no insertion point (script-inserted, async or
// deferred; ad tags on theguardian.com) is ignored with Chrome's warning
// (ignore-destructive-writes counter) instead of wiping the document.
func TestDocumentWriteFromAsyncExternalScriptIgnored(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><title>T</title><body><h1 id=h>Headline</h1></body>`, webapitest.Options{Scripts: true})
	s := e.Doc.CreateElement("script")
	s.SetAttribute("src", "https://ads.example/w.js")
	e.Doc.Head().AppendChild(s)
	s.SetScriptAlreadyStarted(true)
	e.W.ExecuteScript(s, `document.write('<img src="pixel.gif">'); document.writeln('x'); window.wrote = true`, "https://ads.example/w.js")
	check(t, e,
		`window.wrote`, "true",
		`!!document.getElementById('h')`, "true",
		`document.title`, "T",
		`document.images.length`, "0",
	)
	if n := strings.Count(e.ConsoleText(), asyncWriteWarning); n != 2 {
		t.Errorf("want 2 warnings, console:\n%s", e.ConsoleText())
	}
	// a module script is covered by the counter too
	e.W.ExecuteModule(nil, `document.write('<p>m</p>'); window.mod = true`, "http://example.test/m.js")
	check(t, e, `window.mod`, "true", `!!document.getElementById('h')`, "true")

	// an inline script (no src) after load still implicitly opens the
	// document, as in browsers
	e.Run(`document.write('<p id=n>new</p>'); document.close();`)
	check(t, e, `!!document.getElementById('n')`, "true", `document.getElementById('h')`, "null")
}

// TestDocumentWriteFromParserBlockingExternalScript: a parser-blocking
// external script has an insertion point, so its writes are inserted.
func TestDocumentWriteFromParserBlockingExternalScript(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><script src="data:text/javascript,document.write('%3Cp id=w%3Ew%3C/p%3E')"></script><p id=after>a</p></body>`, webapitest.Options{Scripts: true})
	check(t, e,
		`document.getElementById('w').textContent`, "w",
		`document.getElementById('w').nextElementSibling.id`, "after",
	)
	if strings.Contains(e.ConsoleText(), asyncWriteWarning) {
		t.Errorf("unexpected warning:\n%s", e.ConsoleText())
	}
}

// TestDocumentWriteAfterExplicitOpen: an explicitly opened document
// accepts writes from external scripts.
func TestDocumentWriteAfterExplicitOpen(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><h1 id=h>x</h1></body>`, webapitest.Options{Scripts: true})
	e.Run(`document.write('<p id=a>a</p>')`) // implicit open (inline script)
	s := e.Doc.CreateElement("script")
	s.SetAttribute("src", "https://ads.example/w.js")
	e.W.ExecuteScript(s, `document.write('<p id=b>b</p>')`, "https://ads.example/w.js")
	e.Run(`document.close()`)
	check(t, e, `!!document.getElementById('a') + ',' + !!document.getElementById('b')`, "true,true")
}
