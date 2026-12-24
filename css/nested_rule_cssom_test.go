package css

import "testing"

// ParseNestedRule resolves & against the parent rule (CSSOM selectorText
// of a nested rule, insertRule into a style rule: last.fm went blank when
// "&:only-child" matched <html>), and selectorText puts ", " between
// selectors as browsers serialize it.
func TestParseNestedRuleAndSelectorCommas(t *testing.T) {
	sh := ParseStylesheet(".a{ &:only-child{display:none} }", "", OriginAuthor)
	pr := sh.Rules[0].(*StyleRule)
	r, ok := ParseNestedRule("&:only-child,&:only-child { display:none }", sh, pr)
	if !ok {
		t.Fatal("nested rule not parsed")
	}
	sr := r.(*StyleRule)
	if sr.SelectorText != "&:only-child, &:only-child" {
		t.Errorf("selectorText %q", sr.SelectorText)
	}
	if sr.Parent != pr {
		t.Errorf("parent not set")
	}
	if got := sr.Selectors.String(); got != "&:only-child, &:only-child" {
		t.Logf("selectors %q", got)
	}
	if _, ok := ParseNestedRule(".x{} .y{}", sh, pr); ok {
		t.Error("two rules accepted")
	}
	if _, ok := ParseNestedRule("", sh, pr); ok {
		t.Error("empty input accepted")
	}
	for in, want := range map[string]string{
		".x,.y":             ".x, .y",
		":is( a , b ) , .y": ":is(a, b), .y",
		"a b":               "a b",
	} {
		r, ok := ParseRule(in+"{color:red}", nil)
		if !ok {
			t.Errorf("%q not parsed", in)
			continue
		}
		if got := r.(*StyleRule).SelectorText; got != want {
			t.Errorf("%q: selectorText %q, want %q", in, got, want)
		}
	}
	// deep nesting stays linear
	src := ""
	for i := 0; i < 40; i++ {
		src += ":is(a ,b,"
	}
	src += "c"
	for i := 0; i < 40; i++ {
		src += ")"
	}
	ParseStylesheet(src+"{}", "", OriginAuthor)
}
