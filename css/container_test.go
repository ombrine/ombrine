package css

import (
	"testing"
)

// fakeContainers implements ContainerHost over tElem trees: styles are
// recorded as they are computed, sizes are given per element id.
type fakeContainers struct {
	styles map[*tElem]*ComputedStyle
	sizes  map[string][2]float64
}

func (f *fakeContainers) ContainerParent(el Element) Element { return parentOf(el) }
func (f *fakeContainers) ContainerStyle(el Element) *ComputedStyle {
	return f.styles[el.(*tElem)]
}
func (f *fakeContainers) ContainerSize(el Element) (float64, float64, bool) {
	s, ok := f.sizes[el.(*tElem).ID()]
	return s[0], s[1], ok
}

// cqStyle computes el (and its ancestors) with container sizes.
func cqStyle(t *testing.T, css string, root *tElem, id string, sizes map[string][2]float64) *ComputedStyle {
	t.Helper()
	eng := NewEngine(DefaultUAStylesheet())
	fc := &fakeContainers{styles: map[*tElem]*ComputedStyle{}, sizes: sizes}
	eng.Containers = fc
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
	el := root.find(id)
	var chain []*tElem
	for x := el; x != nil; x = x.parent {
		chain = append([]*tElem{x}, chain...)
	}
	var cs *ComputedStyle
	for _, x := range chain {
		cs = eng.Compute(x, nil, cs, PseudoNone)
		fc.styles[x] = cs
	}
	return cs
}

func TestContainerQueries(t *testing.T) {
	tree := func() *tElem {
		return E("html", "", E("body", "id=body",
			E("div", "id=outer class=outer", E("div", "id=inner class=inner", E("p", "id=p", E("span", "id=s")))),
			E("div", "id=plain", E("p", "id=q")),
		))
	}
	base := ".outer { container: outer / inline-size } .inner { container-type: size; container-name: inner card } "
	sizes := map[string][2]float64{"outer": {800, 300}, "inner": {400, 200}}
	tests := []struct {
		css, id, prop, want string
	}{
		{"@container (min-width: 300px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (min-width: 500px) { #p { width: 1px } }", "p", "width", "auto"},
		{"@container outer (min-width: 500px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container outer (width > 500px) and (width < 900px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container card (400px <= width <= 400px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (orientation: landscape) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (aspect-ratio > 1.5) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (aspect-ratio > 3) { #p { width: 1px } }", "p", "width", "auto"},
		{"@container (height = 200px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (block-size > 100px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container not (width < 100px) { #p { width: 1px } }", "p", "width", "1px"},
		{"@container (width < 100px) or (inline-size > 300px) { #p { width: 1px } }", "p", "width", "1px"},
		// a height query skips the inline-size container: no match for outer
		{"@container outer (height > 1px) { #p { width: 1px } }", "p", "width", "auto"},
		// the element itself is not its own container
		{"@container (width = 400px) { #inner { width: 1px } }", "inner", "width", "auto"},
		{"@container (width = 800px) { #inner { width: 1px } }", "inner", "width", "1px"},
		// no container
		{"@container (width > 0px) { #q { width: 1px } }", "q", "width", "auto"},
		{"@container nosuch (width > 0px) { #p { width: 1px } }", "p", "width", "auto"},
		// nested @container and @media
		{"@container outer (width > 1px) { @container inner (width < 500px) { #s { width: 2px } } }", "s", "width", "2px"},
		{"@media (min-width: 1px) { @container (width > 1px) { #s { width: 2px } } }", "s", "width", "2px"},
		// cq units: nearest container with the axis
		{"#p { width: 10cqw; height: 10cqh }", "p", "width", "40px"},
		{"#p { width: 10cqw; height: 10cqh }", "p", "height", "20px"},
		{"#inner { width: 10cqw; height: 10cqh }", "inner", "width", "80px"},
		{"#inner { width: 10cqw; height: 10cqh }", "inner", "height", "76.8px"}, // outer has no block containment: viewport (768)
		{"#p { width: 10cqi; height: 10cqb }", "p", "width", "40px"},
		{"#p { width: 10cqmin; height: 10cqmax }", "p", "width", "20px"},
		{"#p { width: 10cqmin; height: 10cqmax }", "p", "height", "40px"},
		{"#q { width: 10cqw }", "q", "width", "102.4px"}, // no container: viewport 1024
		{"#p { width: calc(100% - 10cqw) }", "p", "width", "calc(100% - 40px)"},
		{"#p { font-size: 5cqi; width: 1em }", "p", "width", "20px"},
		{"", "inner", "container-name", "inner card"},
		{"", "inner", "container", "inner card / size"},
		{"", "outer", "container-type", "inline-size"},
		// style() queries
		{".outer { --theme: dark } @container style(--theme: dark) { #p { width: 3px } }", "p", "width", "3px"},
		{".outer { --theme: dark } @container style(--theme: light) { #p { width: 3px } }", "p", "width", "auto"},
		{".outer { --theme: dark } @container outer style(--theme) { #p { width: 3px } }", "p", "width", "3px"},
		{".outer { --a: 1 } @container style((--a: 1) and (not (--b: 2))) { #p { width: 3px } }", "p", "width", "3px"},
		{".outer { --a: 1 } @container style(--a: 1) and (width > 100px) { #p { width: 3px } }", "p", "width", "3px"},
		{"#p { --a: 1 } @container style(--a: 1) { #p { width: 3px } }", "p", "width", "auto"},
	}
	for _, tt := range tests {
		cs := cqStyle(t, base+tt.css, tree(), tt.id, sizes)
		if got := cs.GetPropertyValue(tt.prop); got != tt.want {
			t.Errorf("%s\n  #%s %s = %q want %q", tt.css, tt.id, tt.prop, got, tt.want)
		}
	}
	// not laid out yet: size queries are false, cq units use the viewport,
	// and the engine reports the pending container
	eng := NewEngine(nil)
	fc := &fakeContainers{styles: map[*tElem]*ComputedStyle{}}
	eng.Containers = fc
	eng.SetSheets([]*Stylesheet{ParseStylesheet(base+"@container (width > 0px) { #p { height: 1px } } #p { width: 10cqw }", "", OriginAuthor)})
	root := tree()
	var cs *ComputedStyle
	for _, id := range []string{"body", "outer", "inner", "p"} {
		el := root.find(id)
		cs = eng.Compute(el, nil, fc.styles[el.parent], PseudoNone)
		fc.styles[el] = cs
	}
	used, pending := eng.UsesContainerQueries()
	if !used || !pending || cs.Height.IsAuto() == false || cs.Width != Px(102.4) {
		t.Errorf("unsized: used=%v pending=%v height=%v width=%v", used, pending, cs.Height, cs.Width)
	}
	eng.ResetContainerState()
	if u, p := eng.UsesContainerQueries(); u || p {
		t.Errorf("reset")
	}
}

func TestContainerPrelude(t *testing.T) {
	for _, tt := range []struct {
		src  string
		ok   bool
		name string
	}{
		{"@container (width > 1px) {}", true, ""},
		{"@container card (width > 1px) {}", true, "card"},
		{"@container card {}", true, "card"},
		{"@container not (width > 1px) {}", true, ""},
		{"@container style(--x: 1) {}", true, ""},
		{"@container none (width > 1px) {}", false, ""},
		{"@container and (width > 1px) {}", false, ""},
		{"@container card (width > 1px) junk {}", false, ""},
		{"@container {}", false, ""},
	} {
		s := ParseStylesheet(tt.src, "", OriginAuthor)
		var cr *ContainerRule
		if len(s.Rules) == 1 {
			cr, _ = s.Rules[0].(*ContainerRule)
		}
		if (cr != nil) != tt.ok || (cr != nil && cr.Name != tt.name) {
			t.Errorf("%s: got %v", tt.src, cr)
		}
	}
}

// ::before can query its originating element.
func TestContainerPseudo(t *testing.T) {
	root := E("html", "", E("body", "", E("div", "id=c class=c")))
	eng := NewEngine(nil)
	fc := &fakeContainers{styles: map[*tElem]*ComputedStyle{}, sizes: map[string][2]float64{"c": {300, 100}}}
	eng.Containers = fc
	eng.SetSheets([]*Stylesheet{ParseStylesheet(".c { container-type: inline-size } @container (width = 300px) { .c::before { content: 'x'; width: 10cqw } }", "", OriginAuthor)})
	var cs *ComputedStyle
	for _, el := range []*tElem{root, root.kids[0], root.kids[0].kids[0]} {
		cs = eng.Compute(el, nil, cs, PseudoNone)
		fc.styles[el] = cs
	}
	if len(eng.MatchedSelectors(root.find("c"), PseudoBefore)) != 1 {
		t.Errorf("::before rule not matched")
	}
	b := eng.Compute(root.find("c"), nil, cs, PseudoBefore)
	if b.Width != Px(30) {
		t.Errorf("::before width %v", b.Width)
	}
}

// Children of a display:contents element inside a grid/flex container are
// grid/flex items and are blockified (survey: MDN ad banner).
func TestDisplayContentsBlockification(t *testing.T) {
	tree := func() *tElem {
		return E("html", "", E("body", "",
			E("div", "id=g class=g", E("div", "id=k class=k", E("span", "id=s"), E("div", "id=k2 class=k", E("a", "id=a")))),
			E("div", "id=b", E("div", "class=k", E("span", "id=n"))),
			E("div", "class=g", E("div", "class=k", E("div", "class=none", E("span", "id=deep")))),
		))
	}
	css := ".g{display:grid} .k{display:contents} .none{display:inline}"
	for _, tt := range []struct{ id, want string }{
		{"s", "block"}, {"a", "block"}, {"k", "contents"}, {"k2", "contents"}, {"n", "inline"}, {"deep", "inline"},
	} {
		if got := gp(t, css, tree(), tt.id, "display"); got != tt.want {
			t.Errorf("#%s display = %s want %s", tt.id, got, tt.want)
		}
	}
	if got := gp(t, ".f{display:inline-flex} .k{display:contents}", E("div", "class=f", E("div", "class=k", E("i", "id=i"))), "i", "display"); got != "block" {
		t.Errorf("inline-flex item through contents: %s", got)
	}
}
