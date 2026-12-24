package html

import (
	"testing"

	"browser/dom"
)

// A page the browser is replacing (dom.Budget.Abandon: the memory
// governor stopped it) stops its parses as interrupted, not with the
// "DOM size limit" error: nothing is over the limit, and script must not
// read it as a quota it could retry around.
func TestParseStopsAsInterruptedWhenAbandoned(t *testing.T) {
	d, body := newHTMLDoc()
	b := dom.NewBudget()
	defer b.Close()
	d.SetBudget(b)
	b.Abandon()
	if err := SetInnerHTML(body, "<p>a</p><p>b</p>"); err != ErrInterrupted {
		t.Fatalf("innerHTML on an abandoned page: err = %v, want ErrInterrupted", err)
	}
	if body.FirstChild != nil {
		t.Error("abandoned parse inserted nodes")
	}
	b.Restart()
	if err := SetInnerHTML(body, "<p>a</p>"); err != nil || body.FirstChild == nil {
		t.Fatalf("after Restart: err = %v", err)
	}
}
