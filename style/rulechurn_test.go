package style

import (
	"runtime"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
)

func heapAllocMB() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

// TestRuleChurnReleasesRemovedRules: insertRule/deleteRule churn on a
// sheet in effect, noted incrementally, does not keep the removed rules
// alive (each edit used to pin its rules in the sheet's feature set for
// the life of the sheet: ~250 KiB per insert+delete pair here), and the
// features of the rules still in the sheet survive the rebuilds.
func TestRuleChurnReleasesRemovedRules(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><style id=s>.a{color:red}</style><body><div><p class=q>x</p></div></body>`, html.ParseOptions{})
	r := newFullyTracked(doc)
	body := doc.Body()
	p := body.FirstChild.FirstChild
	r.Style(p)
	body.SetAttribute("data-x", "1") // the first record: tracked from here
	r.Style(p)
	var sheet *css.Stylesheet
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.LocalName == "style" {
			sheet = r.styleCache[n].sheet
		}
		return true
	})
	if sheet == nil || !r.tracking() {
		t.Fatalf("setup: sheet %v, tracking %v", sheet != nil, r.tracking())
	}
	// a rule that stays, whose subject depends on an ancestor class
	keep := css.ParseStylesheet(`.z .q { color: rgb(0, 128, 0) }`, "", css.OriginAuthor).Rules[0]
	sheet.Rules = append(sheet.Rules, keep)
	if !r.NoteRulesChanged(sheet, []css.Rule{keep}) {
		t.Fatalf("insertion not taken incrementally")
	}
	big := ".k{" + strings.Repeat("margin-left:1px;padding-top:2px;", 600) + "}"
	const pairs = 600
	h0 := heapAllocMB()
	incr := 0
	for i := 0; i < pairs; i++ {
		rule := css.ParseStylesheet(big, "", css.OriginAuthor).Rules[0]
		sheet.Rules = append([]css.Rule{rule}, sheet.Rules...)
		if r.NoteRulesChanged(sheet, []css.Rule{rule}) {
			incr++
		}
		sheet.Rules = sheet.Rules[1:]
		if r.NoteRulesChanged(sheet, []css.Rule{rule}) {
			incr++
		}
		if i%50 == 0 {
			r.Style(p)
		}
	}
	r.Style(p)
	h1 := heapAllocMB()
	if incr != 2*pairs {
		t.Errorf("%d of %d edits incremental", incr, 2*pairs)
	}
	if h1-h0 > 40 {
		t.Errorf("heap grew by %.1f MiB over %d insert+delete pairs (rules in sheet: %d)", h1-h0, pairs, len(sheet.Rules))
	}
	// the kept rule's ancestor feature still invalidates
	if got := r.Style(p).Color; got == (css.Color{R: 0, G: 128, B: 0, A: 255}) {
		t.Fatalf("setup: .z .q applies before .z is set")
	}
	body.FirstChild.SetAttribute("class", "z")
	if got := r.Style(p).Color; got != (css.Color{R: 0, G: 128, B: 0, A: 255}) {
		t.Errorf("after class z on the parent: color %v, want rgb(0, 128, 0)", got)
	}
	runtime.KeepAlive(doc)
}

// TestRuleChangeRandomRebuild runs the random rule-change differential
// test with the feature set of a sheet rebuilt after nearly every
// incremental edit (noteRuleEdit).
func TestRuleChangeRandomRebuild(t *testing.T) {
	old := ruleEditSlack
	ruleEditSlack = 0
	defer func() { ruleEditSlack = old }()
	TestRuleChangeRandom(t)
}
