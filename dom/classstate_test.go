package dom_test

import (
	"fmt"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
)

// HasClass caches the parsed class list (filter + set for long lists) and
// must follow every way the class attribute changes.
func TestHasClassCache(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><div id=d class="a b"></div>`, html.ParseOptions{})
	d := doc.GetElementByID("d")
	check := func(step string, want map[string]bool) {
		t.Helper()
		for c, w := range want {
			if got := d.HasClass(c); got != w {
				t.Errorf("%s: HasClass(%q) = %v, want %v", step, c, got, w)
			}
		}
	}
	check("parsed", map[string]bool{"a": true, "b": true, "c": false, "": false, "A": false})
	d.SetAttribute("class", "c")
	check("set", map[string]bool{"a": false, "c": true})
	d.TokenList("class").Add("x")
	check("classList.add", map[string]bool{"c": true, "x": true})
	d.RemoveAttribute("class")
	check("removed", map[string]bool{"c": false, "x": false})
	// a long list (set path) with names sharing length and both ends
	var names []string
	for i := 0; i < 40; i++ {
		names = append(names, fmt.Sprintf("c%03dz", i))
	}
	d.SetAttribute("class", strings.Join(names, " \t\n"))
	for i, n := range names {
		if !d.HasClass(n) {
			t.Errorf("long list: missing %q (%d)", n, i)
		}
	}
	for _, n := range []string{"c040z", "c00z", "c000", "c000zz", "x"} {
		if d.HasClass(n) {
			t.Errorf("long list: HasClass(%q) = true", n)
		}
	}
	// attributes replaced wholesale keep the cache honest
	d.InitAttrs([]dom.Attr{{Name: "class", Value: "q"}})
	check("InitAttrs", map[string]bool{"q": true, "c000z": false})
	if dom.NewDocument().CreateTextNode("x").HasClass("x") {
		t.Errorf("text node has a class")
	}
}

func TestHasClassQuirks(t *testing.T) {
	doc := html.ParseString(`<div id=d class="Foo bar"></div>`, html.ParseOptions{})
	if doc.Mode != dom.Quirks {
		t.Skip("not quirks")
	}
	d := doc.GetElementByID("d")
	if !d.HasClass("foo") || !d.HasClass("BAR") || d.HasClass("baz") {
		t.Errorf("quirks-mode class matching is not ASCII case-insensitive")
	}
}

// State observers see every stored state flip with the changed flags.
func TestStateObserver(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><div id=a><span id=b></span></div>`, html.ParseOptions{})
	a, b := doc.GetElementByID("a"), doc.GetElementByID("b")
	type ev struct {
		n  *dom.Node
		ch dom.ElementState
		v  uint64
	}
	var got []ev
	remove := doc.AddStateObserver(func(n *dom.Node, ch dom.ElementState) { got = append(got, ev{n, ch, doc.Version}) })
	v0 := doc.Version
	doc.SetHover(b)
	if len(got) != 4 { // b, a, body, html
		t.Fatalf("hover: %d notifications, want 4", len(got))
	}
	if got[0].n != b || got[0].ch != dom.StateHover || got[0].v != v0+1 || got[1].n != a {
		t.Errorf("hover notifications: %+v", got[:2])
	}
	got = nil
	doc.SetHover(b) // no change
	b.SetState(dom.StateHover, true)
	if len(got) != 0 {
		t.Errorf("unchanged state notified: %+v", got)
	}
	doc.SetFocus(b, true)
	foundVisible := false
	for _, e := range got {
		if e.n == b && e.ch&dom.StateFocusVisible != 0 {
			foundVisible = true
		}
	}
	if !foundVisible {
		t.Errorf("focus-visible change not notified: %+v", got)
	}
	remove()
	got = nil
	doc.SetHover(nil)
	if len(got) != 0 {
		t.Errorf("removed observer still notified")
	}
}

// UnrecordedVersion counts exactly the Version bumps observers cannot see.
func TestUnrecordedVersion(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><input id=i type=checkbox><div id=d></div>`, html.ParseOptions{})
	recs := 0
	doc.AddObserver(func(dom.MutationRecord) { recs++ })
	in, d := doc.GetElementByID("i"), doc.GetElementByID("d")
	u := doc.UnrecordedVersion()
	d.SetAttribute("class", "x")
	d.AppendChild(doc.CreateElement("p"))
	d.ReplaceChildren(doc.CreateElement("b"), doc.CreateTextNode("2"))
	d.SetTextContent("t")
	if doc.UnrecordedVersion() != u || recs == 0 {
		t.Fatalf("recorded mutations counted as unrecorded (%d records)", recs)
	}
	in.SetChecked(true)
	if doc.UnrecordedVersion() == u {
		t.Error("checkedness change not counted")
	}
	u = doc.UnrecordedVersion()
	doc.SetHover(d) // no state observer
	if doc.UnrecordedVersion() == u {
		t.Error("state change without a state observer not counted")
	}
	doc.AddStateObserver(func(*dom.Node, dom.ElementState) {})
	u = doc.UnrecordedVersion()
	doc.SetHover(nil)
	if doc.UnrecordedVersion() != u {
		t.Error("observed state change counted")
	}
	doc.BumpVersion()
	if doc.UnrecordedVersion() == u {
		t.Error("BumpVersion not counted")
	}
}
