package css

import (
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// TestAncestorFilterSiblingCombinators: "A ~ B C" and "A + B > C" used to
// never match from stylesheets because the sibling compound A was required
// as an ancestor by the bloom pre-filter.
func TestAncestorFilterSiblingCombinators(t *testing.T) {
	tree := func() *tElem {
		return E("html", "", E("body", "",
			E("input", "id=t class=toggle"),
			E("nav", "id=n class=menu", E("ul", "", E("li", "id=li class=item", E("a", "id=a class=link")))),
		))
	}
	tests := []struct{ css, id string }{
		{".toggle ~ .menu .link { color: red }", "a"},
		{".toggle ~ nav li > a { color: red }", "a"},
		{".toggle + .menu > ul > .item { color: red }", "li"},
		{"input + nav ul a { color: red }", "a"},
		{"body > .toggle ~ .menu a { color: red }", "a"},
		{"html .toggle ~ .menu .item .link { color: red }", "a"},
		{"#t ~ #n #a { color: red }", "a"},
		{":is(.toggle) ~ .menu .link { color: red }", "a"},
		{".toggle:not(.x) ~ .menu :is(.link) { color: red }", "a"},
		{".menu { & .link { color: red } }", "a"},
		{".toggle { & ~ .menu .link { color: red } }", "a"},
		{"body:has(.toggle ~ .menu) .link { color: red }", "a"},
	}
	for _, tt := range tests {
		if got := gp(t, tt.css, tree(), tt.id, "color"); got != "rgb(255, 0, 0)" {
			t.Errorf("%s: #%s color = %s", tt.css, tt.id, got)
		}
	}
	// negative: the sibling compound is not an ancestor
	if got := gp(t, ".menu ~ .toggle .link { color: red }", tree(), "a", "color"); got == "rgb(255, 0, 0)" {
		t.Errorf("wrong match")
	}
}

// TestAncestorFilterDifferential compares stylesheet matching (rule index +
// ancestor bloom filter) with direct selector matching on random selectors
// over every combinator.
func TestAncestorFilterDifferential(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	tags := []string{"div", "p", "span", "section"}
	classes := []string{"a", "b", "c"}
	var all []*tElem
	var build func(depth int) *tElem
	id := 0
	build = func(depth int) *tElem {
		id++
		cls := classes[rng.Intn(len(classes))]
		if rng.Intn(3) == 0 {
			cls += "." + classes[rng.Intn(len(classes))]
		}
		el := E(tags[rng.Intn(len(tags))], "id=e"+itoa(id)+" class="+cls)
		all = append(all, el)
		if depth < 5 {
			for n := rng.Intn(4); n > 0; n-- {
				k := build(depth + 1)
				k.parent = el
				el.kids = append(el.kids, k)
			}
		}
		return el
	}
	body := E("body", "")
	for i := 0; i < 4; i++ {
		k := build(1)
		k.parent = body
		body.kids = append(body.kids, k)
	}
	root := E("html", "", body)
	compound := func() string {
		switch rng.Intn(6) {
		case 0:
			return tags[rng.Intn(len(tags))]
		case 1:
			return tags[rng.Intn(len(tags))] + "." + classes[rng.Intn(len(classes))]
		case 2:
			return ":is(." + classes[rng.Intn(len(classes))] + " ." + classes[rng.Intn(len(classes))] + ")"
		case 3:
			return ":not(." + classes[rng.Intn(len(classes))] + ")"
		default:
			return "." + classes[rng.Intn(len(classes))]
		}
	}
	combs := []string{" ", " > ", " + ", " ~ "}
	var sels []string
	for i := 0; i < 400; i++ {
		var b strings.Builder
		b.WriteString(compound())
		for n := rng.Intn(4) + 1; n > 0; n-- {
			b.WriteString(combs[rng.Intn(len(combs))])
			b.WriteString(compound())
		}
		sels = append(sels, b.String())
	}
	var css strings.Builder
	for _, s := range sels {
		css.WriteString(s + "{color:red}\n")
	}
	eng := NewEngine(nil)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css.String(), "", OriginAuthor)})
	parsed := make([]SelectorList, len(sels))
	for i, s := range sels {
		l, err := ParseSelector(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		parsed[i] = l
	}
	fails := 0
	for _, el := range append(all, body, root) {
		got := eng.MatchedSelectors(el, PseudoNone)
		sort.Strings(got)
		var want []string
		for i, l := range parsed {
			if l.Matches(el) {
				want = append(want, l.String())
				_ = i
			}
		}
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			fails++
			if fails < 5 {
				t.Errorf("#%s: index matched %q\n direct matched %q", el.ID(), got, want)
			}
		}
	}
}
