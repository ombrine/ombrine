package dom_test

import (
	"testing"

	"browser/html"
)

// Re-assigning the same checkedness or selectedness (frameworks do it on
// every render) is not a change: it must not bump the unrecorded version,
// which makes incremental consumers start over. Real changes still do.
func TestSameValueFormStateNoUnrecordedBump(t *testing.T) {
	doc := html.ParseString(`<input type=checkbox id=c checked><input type=radio name=g id=r1 checked><input type=radio name=g id=r2>
<select id=s><option id=a>a<option id=b>b</select>`, html.ParseOptions{})
	c, r1, r2 := doc.GetElementByID("c"), doc.GetElementByID("r1"), doc.GetElementByID("r2")
	a, b := doc.GetElementByID("a"), doc.GetElementByID("b")
	same := func(what string, f func()) {
		t.Helper()
		v := doc.UnrecordedVersion()
		f()
		if doc.UnrecordedVersion() != v {
			t.Errorf("%s: same-value assignment bumped the unrecorded version", what)
		}
	}
	changes := func(what string, f func()) {
		t.Helper()
		v := doc.UnrecordedVersion()
		f()
		if doc.UnrecordedVersion() == v {
			t.Errorf("%s: change did not bump the unrecorded version", what)
		}
	}
	same("checked true", func() { c.SetChecked(true) })
	same("radio checked", func() { r1.SetChecked(true) })
	same("indeterminate", func() { c.SetIndeterminate(false) })
	same("first option selected", func() { a.SetSelected(true) })
	same("option unselected", func() { b.SetSelected(false) })
	changes("unchecked", func() { c.SetChecked(false) })
	changes("radio switch", func() { r2.SetChecked(true) })
	if r1.Checked() || !r2.Checked() {
		t.Fatal("radio group")
	}
	changes("indeterminate on", func() { c.SetIndeterminate(true) })
	changes("select other", func() { b.SetSelected(true) })
	if a.Selected() || !b.Selected() {
		t.Fatal("selectedness")
	}
}
