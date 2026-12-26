package webapi_test

import (
	"testing"

	"browser/dom"
	"browser/webapi/webapitest"
)

func TestDOMParserAndInnerXMLBudgetDiscard(t *testing.T) {
	b := dom.NewBudget()
	defer b.Close()
	b.SetLimits(64<<20, 600)
	e := webapitest.New(t, `<!doctype html><html><body></body></html>`, webapitest.Options{
		DOMBudget: b,
	})
	defer e.W.Close()
	_, baseNodes := b.Usage()

	// Malformed XML discards the partially built document from the DOM budget.
	e.Expect(`var d = new DOMParser().parseFromString('<r>' + '<a/>'.repeat(300) + '</bad>', 'text/xml'); d.documentElement.localName`, "parsererror")
	_, afterErrNodes := b.Usage()
	if afterErrNodes-baseNodes > 50 {
		t.Errorf("malformed XML DOMParser leaked budget: before=%d after=%d", baseNodes, afterErrNodes)
	}

	// A huge XML parse exceeding the DOM budget aborts promptly, terminates
	// script, and discards the aborted partial tree from the budget.
	_, err := e.W.Eval(`new DOMParser().parseFromString('<r>' + '<a/>'.repeat(20000) + '</r>', 'text/xml')`)
	if err == nil {
		t.Fatal("expected DOM budget termination on huge XML DOMParser input")
	}
	_, afterAbortNodes := b.Usage()
	if afterAbortNodes-baseNodes > 100 {
		t.Errorf("aborted XML DOMParser leaked budget: before=%d after=%d", baseNodes, afterAbortNodes)
	}
}
