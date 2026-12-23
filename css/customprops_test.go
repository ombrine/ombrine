package css

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func cv(s string) []ComponentValue { return ParseComponentValues(s) }

func TestCustomPropsOverlay(t *testing.T) {
	root := map[string][]ComponentValue{}
	for i := 0; i < 100; i++ {
		root["--v"+itoa(i)] = cv(itoa(i))
	}
	base := NewCustomProps(root)
	if base.Len() != 100 {
		t.Fatalf("len %d", base.Len())
	}
	// unchanged edit returns the source itself
	ed := customEdit{src: base}
	v5, _ := base.Get("--v5")
	ed.set("--v5", v5)
	if ed.result() != base {
		t.Errorf("identity edit copied the set")
	}
	// overlay: set, add, delete
	ed = customEdit{src: base}
	ed.set("--v1", cv("x"))
	ed.set("--new", cv("n"))
	ed.del("--v2")
	ed.del("--absent")
	c := ed.result()
	if c.base != base || len(c.own) != 3 {
		t.Errorf("expected a 3-entry overlay over base, got base=%v own=%d", c.base == base, len(c.own))
	}
	if c.Len() != 100 {
		t.Errorf("len %d want 100", c.Len())
	}
	if v, _ := c.Get("--v1"); SerializeValue(v) != "x" {
		t.Errorf("--v1 = %q", SerializeValue(v))
	}
	if _, ok := c.Get("--v2"); ok {
		t.Errorf("--v2 not deleted")
	}
	if v, _ := c.Get("--v3"); SerializeValue(v) != "3" {
		t.Errorf("--v3 = %q", SerializeValue(v))
	}
	if len(c.Names()) != 100 || len(c.Map()) != 100 {
		t.Errorf("names %d map %d", len(c.Names()), len(c.Map()))
	}
	// base is not mutated
	if v, _ := base.Get("--v1"); SerializeValue(v) != "1" {
		t.Errorf("base mutated")
	}
	if _, ok := base.Get("--v2"); !ok {
		t.Errorf("base mutated (delete)")
	}
	// a grandchild edit keeps two levels (carries the overlay, same base)
	ed = customEdit{src: c}
	ed.set("--v4", cv("y"))
	ed.set("--new", cv("m"))
	ed.set("--v2", cv("back"))
	g := ed.result()
	if g.base != base {
		t.Errorf("grandchild not on the flat base")
	}
	if v, _ := g.Get("--v1"); SerializeValue(v) != "x" {
		t.Errorf("--v1 lost")
	}
	if v, _ := g.Get("--v2"); SerializeValue(v) != "back" || g.Len() != 101 {
		t.Errorf("--v2 = %q len %d", SerializeValue(v), g.Len())
	}
	if v, _ := c.Get("--new"); SerializeValue(v) != "n" {
		t.Errorf("parent overlay mutated")
	}
	// a large overlay flattens
	ed = customEdit{src: g}
	for i := 0; i < 60; i++ {
		ed.set("--w"+itoa(i), cv("w"))
	}
	f := ed.result()
	if f.base != nil || f.Len() != 161 {
		t.Errorf("not flattened: base=%v len=%d", f.base != nil, f.Len())
	}
	if _, ok := f.Get("--v2"); !ok {
		t.Errorf("flatten lost --v2")
	}
	// delete everything
	ed = customEdit{src: NewCustomProps(map[string][]ComponentValue{"--a": cv("1")})}
	ed.del("--a")
	if ed.result() != nil {
		t.Errorf("empty set should be nil")
	}
	var nilp *CustomProps
	if _, ok := nilp.Get("--a"); ok || nilp.Len() != 0 || len(nilp.Names()) != 0 {
		t.Errorf("nil set")
	}
}

func customPropsSheet(withProperty bool) *Stylesheet {
	var b strings.Builder
	if withProperty {
		for i := 0; i < 5; i++ {
			b.WriteString("@property --p" + itoa(i) + " { syntax: '<length>'; inherits: false; initial-value: 0px; }\n")
		}
	}
	b.WriteString(":root{")
	for i := 0; i < 3000; i++ {
		b.WriteString("--v" + itoa(i) + ": #" + itoa(100+i%900) + ";")
	}
	b.WriteString("}\n.c{color:var(--v7);padding:var(--p1)} .c span{--local:1px;margin:var(--local)}\n")
	return ParseStylesheet(b.String(), "", OriginAuthor)
}

// computeTree styles every element of a body with n div.c > (span, a).
func computeCustomTree(eng *Engine, n int) *ComputedStyle {
	body := E("body", "")
	root := E("html", "", body)
	for i := 0; i < n; i++ {
		d := E("div", "class=c", E("span", ""), E("a", "href=x"))
		d.parent = body
		body.kids = append(body.kids, d)
	}
	hcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, hcs, PseudoNone)
	var last *ComputedStyle
	for _, d := range body.kids {
		dcs := eng.Compute(d, nil, bcs, PseudoNone)
		for _, k := range d.kids {
			last = eng.Compute(k, nil, dcs, PseudoNone)
		}
	}
	return last
}

// TestRegisteredNonInheritedNoCopy: with @property {inherits:false} the
// per-element cost must not grow with the number of :root variables
// (github.com: 18 s / 1 GB before).
func TestRegisteredNonInheritedNoCopy(t *testing.T) {
	run := func(withProperty bool) (time.Duration, *ComputedStyle) {
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{customPropsSheet(withProperty)})
		start := time.Now()
		cs := computeCustomTree(eng, 3000)
		return time.Since(start), cs
	}
	ctl, _ := run(false)
	reg, last := run(true)
	t.Logf("9000 elements, 3000 :root vars: control %v, 5x @property inherits:false %v", ctl, reg)
	if v := last.GetPropertyValue("--p3"); v != "0px" {
		t.Errorf("--p3 = %q", v)
	}
	if v := last.GetPropertyValue("--v2999"); v != "#399" {
		t.Errorf("--v2999 = %q", v)
	}
	if v := last.GetPropertyValue("--local"); v != "" {
		t.Errorf("--local leaked to sibling: %q", v)
	}
	if reg > 4*ctl+time.Second {
		t.Errorf("registered non-inherited properties too slow: %v vs control %v", reg, ctl)
	}
}

func BenchmarkCustomPropsRegistered(b *testing.B) {
	for _, withProperty := range []bool{false, true} {
		name := "control"
		if withProperty {
			name = "property"
		}
		b.Run(name, func(b *testing.B) {
			sheet := customPropsSheet(withProperty)
			for i := 0; i < b.N; i++ {
				eng := NewEngine(DefaultUAStylesheet())
				eng.SetSheets([]*Stylesheet{sheet})
				computeCustomTree(eng, 3000)
			}
		})
	}
}

// TestRegisteredTypedMemo: context-free typed values are memoized across
// elements (shared result), font-relative ones are not.
func TestRegisteredTypedMemo(t *testing.T) {
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(`
@property --l { syntax: "<length>"; inherits: false; initial-value: 0px }
@property --c { syntax: "<color>"; inherits: false; initial-value: red }
@property --n { syntax: "<integer>"; inherits: false; initial-value: 0 }
.a { --l: 1in; --c: #00ff00; --n: 2.0 }
.e { --l: 2em }
.big { font-size: 20px }
.bad { --n: 1.5 }
`, "", OriginAuthor)})
	root := E("div", "")
	x := E("div", "class=a")
	y := E("div", "class=a.big")
	e1 := E("div", "class=e")
	e2 := E("div", "class=e.big")
	bad := E("div", "class=bad")
	rcs := eng.Compute(root, nil, nil, PseudoNone)
	get := func(el *tElem, name string) string {
		return eng.Compute(el, nil, rcs, PseudoNone).GetPropertyValue(name)
	}
	for i := 0; i < 2; i++ { // second round: memo hits
		for _, el := range []*tElem{x, y} {
			if v := get(el, "--l"); v != "96px" {
				t.Errorf("--l = %q", v)
			}
			if v := get(el, "--c"); v != "rgb(0, 255, 0)" {
				t.Errorf("--c = %q", v)
			}
		}
		if v := get(e1, "--l"); v != "32px" {
			t.Errorf("--l: 2em at 16px = %q", v)
		}
		if v := get(e2, "--l"); v != "40px" {
			t.Errorf("--l: 2em at 20px = %q", v)
		}
		if v := get(bad, "--n"); v != "0" {
			t.Errorf("invalid --n = %q, want the initial value", v)
		}
	}
	if len(eng.typedMemo) == 0 {
		t.Error("typed values were not memoized")
	}
}

// customDecls: merged name sets are duplicate-free, and changed()
// reports only declared names whose values differ.
func TestCustomDecls(t *testing.T) {
	a := customDeclsOf(slices.Values([]string{"--a", "--c"}), 2)
	b := customDeclsOf(slices.Values([]string{"--b", "--c", "--d"}), 3)
	m := mergeCustomDecls(a, b)
	got := slices.Clone(m.names)
	slices.Sort(got)
	if strings.Join(got, ",") != "--a,--b,--c,--d" || !slices.IsSorted(m.bits) {
		t.Errorf("merged %v %v", m.names, m.bits)
	}
	if mergeCustomDecls(nil, b) != b || mergeCustomDecls(a, nil) != a || mergeCustomDecls(a, a) != a {
		t.Errorf("merge with nil or itself allocated")
	}
	old := NewCustomProps(map[string][]ComponentValue{"--a": cv("1px"), "--c": cv("2px"), "--x": cv("3px")})
	cur := NewCustomProps(map[string][]ComponentValue{"--a": cv("1px"), "--c": cv("2px"), "--x": cv("4px")})
	var names NameBloom
	names.Add("--x")
	for _, n := range m.names {
		names.Add(n) // every declared name is a bloom candidate
	}
	if m.changed(&names, old, cur) {
		t.Errorf("unchanged declared values reported as changed")
	}
	cur2 := NewCustomProps(map[string][]ComponentValue{"--a": cv("1px"), "--c": cv("5px"), "--x": cv("3px")})
	if !m.changed(&names, old, cur2) {
		t.Errorf("changed --c not reported")
	}
	var none NameBloom
	if m.changed(&none, old, cur2) || (*customDecls)(nil).changed(&names, old, cur2) {
		t.Errorf("changed without candidates")
	}
}
