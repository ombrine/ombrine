package css

import (
	"strings"
	"testing"
	"time"
)

func featuresOf(t *testing.T, css string) *RuleFeatureSet {
	t.Helper()
	f := NewRuleFeatureSet()
	f.AddSheet(ParseStylesheet(css, "", OriginAuthor))
	return f
}

func TestRuleFeatureSetPositions(t *testing.T) {
	f := featuresOf(t, `.a .b { color: red } .c > p { color: red } .x + .y { color: red } .s ~ div .t { color: red }
		.self { color: red } .a2 * { color: red } #i .k { color: red } [data-q] .m { color: red } .pe::before { content: "" }`)
	if f.Full() {
		t.Fatal("gave up")
	}
	if s := f.ForClass("self"); s == nil || !s.Self || !s.Desc.Empty() || s.SibMax != 0 {
		t.Errorf(".self: %+v", s)
	}
	if s := f.ForClass("a"); s == nil || s.Self || !s.Desc.HasClass("b") || s.Desc.All() {
		t.Errorf(".a: %+v", s)
	}
	if s := f.ForClass("b"); s == nil || !s.Self {
		t.Errorf(".b: %+v", s)
	}
	if s := f.ForClass("c"); s == nil || !s.Desc.HasTag("p") {
		t.Errorf(".c: %+v", s)
	}
	if s := f.ForClass("x"); s == nil || s.SibMax != 1 || !s.Sib.HasClass("y") {
		t.Errorf(".x: %+v", s)
	}
	if s := f.ForClass("s"); s == nil || s.SibMax != SibAll || !s.Sib.Empty() || !s.SibDesc.HasClass("t") {
		t.Errorf(".s: %+v", s)
	}
	if s := f.ForClass("a2"); s == nil || !s.Desc.All() {
		t.Errorf(".a2 *: %+v", s)
	}
	if s := f.ForID("i"); s == nil || !s.Desc.HasClass("k") {
		t.Errorf("#i: %+v", s)
	}
	if s := f.ForAttr("data-q"); s == nil || !s.Desc.HasClass("m") {
		t.Errorf("[data-q]: %+v", s)
	}
	if s := f.ForClass("pe"); s == nil || !s.Pseudo {
		t.Errorf(".pe::before: %+v", s)
	}
	if f.ForClass("nothere") != nil || f.UsesHas() {
		t.Errorf("unexpected features")
	}
}

func TestRuleFeatureSetStates(t *testing.T) {
	f := featuresOf(t, `a:hover span { color: red } li:hover { color: red } .card:hover .t { color: red } :focus { color: red } #m:active + p { color: red }`)
	st := f.ForState(StateHover)
	if st == nil {
		t.Fatal("no :hover set")
	}
	if s := st.ByTag["a"]; s == nil || !s.Desc.HasTag("span") {
		t.Errorf("a:hover span: %+v", s)
	}
	if s := st.ByTag["li"]; s == nil || !s.Self {
		t.Errorf("li:hover: %+v", s)
	}
	if s := st.ByClass["card"]; s == nil || !s.Desc.HasClass("t") {
		t.Errorf(".card:hover .t: %+v", s)
	}
	if st.Any != nil {
		t.Errorf(":hover has an unconditional set: %+v", st.Any)
	}
	if fs := f.ForState(StateFocus); fs == nil || fs.Any == nil || !fs.Any.Self {
		t.Errorf(":focus: %+v", fs)
	}
	if as := f.ForState(StateActive); as == nil || as.ByID["m"] == nil || as.ByID["m"].SibMax != 1 {
		t.Errorf("#m:active + p: %+v", as)
	}
}

func TestRuleFeatureSetHas(t *testing.T) {
	f := featuresOf(t, `.menu:has(.open) { color: red } .g:has(> img) .x { color: red } .d:has(+ .e) { color: red } .h:has(:hover) { color: red }`)
	if !f.UsesHas() {
		t.Fatal("no :has()")
	}
	hf := f.HasArgFeatures()
	if !hf.HasClass("open") || !hf.HasTag("img") || !hf.HasClass("e") {
		t.Errorf("has args: %+v", hf)
	}
	if !f.HasArgState(StateHover) {
		t.Errorf(":has(:hover) state not recorded")
	}
	if !f.HasSibling() {
		t.Errorf(":has(+ .e) not recorded as sibling-relative")
	}
	if f.HasAnyMutation() {
		t.Errorf("tracked features reported as untracked")
	}
	a := f.HasAnchors()
	if !a.HasClass("menu") || !a.HasClass("g") || a.All() {
		t.Errorf("anchors: %+v", a)
	}
	inv := f.HasInvalidation()
	if !inv.Self || !inv.Desc.HasClass("x") {
		t.Errorf("anchor invalidation: %+v", inv)
	}
	g := featuresOf(t, `.x:has(> *) { color: red } .y:has(p:first-child) { color: red }`)
	if !g.HasAnyChild() || !g.HasAnyMutation() {
		t.Errorf("featureless / structural :has() arguments: anyChild %v anyMut %v", g.HasAnyChild(), g.HasAnyMutation())
	}
}

func TestRuleFeatureSetWidening(t *testing.T) {
	f := featuresOf(t, `:is(.a .b) .c { color: red } .s:not(.t ~ .u) { color: red } .p { & .q { color: red } } ::slotted(.z) { color: red } x-a::part(foo):hover { color: red } :host(.on) p { color: red }`)
	if s := f.ForClass("a"); s == nil || s.Desc.All() || !s.Desc.HasClass("c") {
		// the .c descendants of the .b descendants of an .a element
		// are its .c descendants
		t.Errorf(":is(.a .b) .c: .a %+v", s)
	}
	if s := f.ForClass("b"); s == nil || !s.Desc.HasClass("c") {
		t.Errorf(":is(.a .b) .c: .b %+v", s)
	}
	if s := f.ForClass("t"); s == nil || s.SibMax != SibAll || !s.Sib.HasClass("u") || s.Sib.All() {
		// the following .u siblings (the subject), not the .t element
		t.Errorf(":not(.t ~ .u): .t %+v", s)
	}
	if s := f.ForClass("p"); s == nil || !s.Desc.HasClass("q") {
		t.Errorf("nesting: .p %+v", s)
	}
	if s := f.ForClass("z"); s == nil || !s.Self {
		t.Errorf("::slotted(.z): %+v", s)
	}
	if st := f.ForState(StateHover); st == nil {
		t.Errorf("::part():hover not recorded")
	}
	if s := f.ForClass("on"); s == nil || !s.Self || !s.Desc.All() {
		t.Errorf(":host(.on) p: %+v", s)
	}
}

// Pathological selectors stay bounded: deep nesting DAGs, huge lists.
func TestRuleFeatureSetBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString(".a, .b, & .c {")
	}
	b.WriteString("color: red")
	for i := 0; i < 30; i++ {
		b.WriteString("}")
	}
	for i := 0; i < 2000; i++ {
		b.WriteString(":is(.x" + strings.Repeat(" .y", 20) + "):has(.k .l) .z{color:red}")
	}
	s := ParseStylesheet(b.String(), "", OriginAuthor)
	done := make(chan *RuleFeatureSet)
	go func() {
		f := NewRuleFeatureSet()
		f.AddSheet(s)
		done <- f
	}()
	select {
	case f := <-done:
		if f.ForClass("z") == nil && !f.Full() {
			t.Errorf("features lost")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("feature extraction did not finish")
	}
}

func TestDiffStyles(t *testing.T) {
	root := E("html", "id=html", E("body", "id=body", E("div", "id=d")))
	base := `#d { width: 10px; background-image: linear-gradient(red, blue); list-style-image: linear-gradient(red, blue) }`
	a := styleOf(t, base, root, "d")
	b := styleOf(t, base, root, "d")
	if d := DiffStyles(a, b); d != 0 {
		t.Errorf("equal styles differ: %b", d)
	}
	c := styleOf(t, base+` #d { background-color: red }`, root, "d")
	if d := DiffStyles(a, c); d != StylePaint {
		t.Errorf("background-color: %b, want paint only", d)
	}
	c = styleOf(t, base+` #d { color: red }`, root, "d")
	if d := DiffStyles(a, c); d != StylePaint|StyleInherited {
		t.Errorf("color: %b, want paint + inherited", d)
	}
	c = styleOf(t, base+` #d { width: 11px }`, root, "d")
	if d := DiffStyles(a, c); d != StyleLayout {
		t.Errorf("width: %b, want layout", d)
	}
	c = styleOf(t, base+` #d { display: flex }`, root, "d")
	if d := DiffStyles(a, c); d&StyleInherited == 0 || d&StyleLayout == 0 {
		t.Errorf("display: %b, want layout + inherited", d)
	}
	c = styleOf(t, base+` #d { --v: 1px }`, root, "d")
	if d := DiffStyles(a, c); d&StyleInherited == 0 {
		t.Errorf("custom property: %b, want inherited", d)
	}
	c = styleOf(t, base+` #d { background-image: linear-gradient(red, green) }`, root, "d")
	if d := DiffStyles(a, c); d != StylePaint {
		t.Errorf("gradient: %b, want paint", d)
	}
	e := styleOf(t, `body { border-left: 1px solid } #d { border-left-style: inherit }`, root, "d")
	if !e.InheritsReset() || a.InheritsReset() {
		t.Errorf("InheritsReset: %v %v", e.InheritsReset(), a.InheritsReset())
	}
}
