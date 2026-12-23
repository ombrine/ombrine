package css

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// The shared custom-property caches (customcache.go) must not change any
// computed value: compare against the engine with the caches off.

const customCacheCSS = `
@property --reg-len { syntax: "<length>"; inherits: true; initial-value: 2px }
@property --reg-ni { syntax: "<length>"; inherits: false; initial-value: 3px }
:root { --tok-a: 10px; --tok-b: 2; --tok-c: red; --fam: Georgia, serif; --m: 1px 2px }
:root, :where(:root *) {
	--t1: var(--tok-a) var(--tok-b);
	--t2: calc(var(--tok-a) * var(--tok-b));
	--t3: var(--tok-c);
	--t4: initial;
	--font: 700 var(--tok-a)/1.5 var(--fam);
	--fb: var(--missing, var(--tok-a, 1px));
	--cyc1: var(--cyc2); --cyc2: var(--cyc1);
	--self: var(--self);
	--reg-ni: 1em;
}
.dark { --tok-a: 20px; --tok-c: blue; --fam: monospace }
.inh { --t3: inherit; --t1: unset }
.rev { --t2: revert; --tok-b: revert-layer }
.em { --reg-len: 2em; font-size: 20px }
.chain { --c0: 1px; --c1: var(--c0) var(--c0); --c2: var(--c1) var(--c1); --c3: var(--c2) var(--c2) }
.f { font: var(--font) }
.mg { margin: var(--m); padding-inline: var(--tok-a) }
.col { color: var(--t3); width: var(--t2); border: var(--tok-b, 1px) solid var(--t3) }
.bad { width: var(--cyc1); height: var(--nope) }
.x .y { --tok-b: 3 }
`

var customCacheProps = []string{"color", "width", "height", "font-size", "font-family", "font-weight", "line-height",
	"margin-left", "margin-top", "padding-left", "padding-right", "border-left-width", "border-top-color"}

func customCacheTree(rng *rand.Rand, depth int) *tElem {
	classes := []string{"", "dark", "inh", "rev", "em", "chain", "f", "mg", "col", "bad", "x", "y"}
	var mk func(d int) *tElem
	mk = func(d int) *tElem {
		var attrs []string
		var cls []string
		for i := 0; i < 2; i++ {
			if c := classes[rng.Intn(len(classes))]; c != "" {
				cls = append(cls, c)
			}
		}
		if len(cls) > 0 {
			attrs = append(attrs, "class="+strings.Join(cls, "."))
		}
		if rng.Intn(6) == 0 {
			attrs = append(attrs, "style=--tok-a:_7px;--own:_var(--tok-c)")
		}
		e := E("div", strings.Join(attrs, " "))
		if d < depth {
			for i, n := 0, 1+rng.Intn(3); i < n; i++ {
				k := mk(d + 1)
				k.parent = e
				e.kids = append(e.kids, k)
			}
		}
		return e
	}
	return mk(0)
}

func computeCustomCacheTree(eng *Engine, root *tElem, out map[*tElem]*ComputedStyle) {
	var walk func(e *tElem, parent *ComputedStyle)
	walk = func(e *tElem, parent *ComputedStyle) {
		var inline []Declaration
		if s, ok := e.attrs["style"]; ok {
			inline = ParseDeclarations(strings.ReplaceAll(s, "_", " "))
		}
		cs := eng.Compute(e, inline, parent, PseudoNone)
		out[e] = cs
		for _, k := range e.kids {
			walk(k, cs)
		}
	}
	walk(root, nil)
}

func describeStyle(cs *ComputedStyle) string {
	var b strings.Builder
	for _, n := range cs.Custom.Names() {
		v, _ := cs.Custom.Get(n)
		fmt.Fprintf(&b, "%s=%s;", n, SerializeValue(v))
	}
	for _, p := range customCacheProps {
		fmt.Fprintf(&b, "%s:%s;", p, cs.GetPropertyValue(p))
	}
	return b.String()
}

func TestCustomCacheMatchesUncached(t *testing.T) {
	sheet := ParseStylesheet(customCacheCSS, "http://example.com/", OriginAuthor)
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		root := customCacheTree(rng, 5)
		cached := NewEngine(DefaultUAStylesheet())
		cached.SetSheets([]*Stylesheet{sheet})
		got := map[*tElem]*ComputedStyle{}
		computeCustomCacheTree(cached, root, got)
		computeCustomCacheTree(cached, root, got) // second pass: everything from the caches

		customCacheOff = true
		plain := NewEngine(DefaultUAStylesheet())
		plain.SetSheets([]*Stylesheet{sheet})
		want := map[*tElem]*ComputedStyle{}
		computeCustomCacheTree(plain, root, want)
		customCacheOff = false

		bad := 0
		for e, w := range want {
			if a, b := describeStyle(got[e]), describeStyle(w); a != b && bad < 3 {
				bad++
				t.Errorf("seed %d <div %v>:\n got %s\nwant %s", seed, e.attrs, a, b)
			}
		}
	}
}

// A child re-declaring its parent's block under the same tokens shares
// the parent's set (no per-element copy).
func TestCustomCacheSharesSets(t *testing.T) {
	root := E("html", "", E("body", "", E("div", "id=a", E("p", "id=b")), E("div", "id=c class=dark", E("p", "id=d"))))
	eng := NewEngine(DefaultUAStylesheet())
	// without the registered non-inherited typed property (computed per element)
	css := strings.Replace(customCacheCSS, "--reg-ni: 1em;", "", 1)
	eng.SetSheets([]*Stylesheet{ParseStylesheet(css, "", OriginAuthor)})
	st := map[*tElem]*ComputedStyle{}
	computeCustomCacheTree(eng, root, st)
	body := root.kids[0]
	if a, b := st[body].Custom, st[root.find("b")].Custom; a != b {
		t.Errorf("unchanged descendant does not share its ancestor's custom set")
	}
	if a, b := st[root.find("c")].Custom, st[root.find("d")].Custom; a != b {
		t.Errorf("descendant of a themed element does not share its set")
	}
	if v := st[root.find("d")].GetPropertyValue("--t1"); v != "20px 2" {
		t.Errorf("themed --t1 = %q", v)
	}
	if v := st[root.find("b")].GetPropertyValue("--t1"); v != "10px 2" {
		t.Errorf("--t1 = %q", v)
	}
}
