package css

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCalcSumManyTermsLinear: a sum of many unresolved terms followed by
// many values of one unit merges each value in O(units), not by scanning
// every term collected so far (2x32000 terms took 2.6 s per element,
// redone for every element the declaration applies to; 2x64000 about
// 4 s).
func TestCalcSumManyTermsLinear(t *testing.T) {
	const n = 64000
	val := "calc(" + strings.TrimSuffix(strings.Repeat("min(1px, 1%) + ", n), " + ") + " + " +
		strings.TrimSuffix(strings.Repeat("1px + ", n), " + ") + ")"
	eng := NewEngine(nil)
	eng.SetMedia(MediaEnv{Width: 800, Height: 600})
	root := E("html", "", E("body", "", E("div", "id=a")))
	pcs := eng.Compute(root, nil, nil, PseudoNone)
	d := ParseDeclarations("width: " + val)
	t0 := time.Now()
	cs := eng.Compute(root.find("a"), d, pcs, PseudoNone)
	if dt := time.Since(t0); dt > time.Second {
		t.Errorf("computing a sum of 2x%d terms took %v", n, dt)
	}
	// the values were merged into one term after the unresolved ones
	if cs.Width.Calc == nil {
		t.Fatalf("width: no calc value")
	}
	if got := cs.GetPropertyValue("width"); !strings.Contains(got, strconv.Itoa(n)+"px") {
		t.Errorf("width does not hold the merged %dpx: %.80s...", n, got)
	}
}

// TestRegisteredPropertiesPerElementCost: with many @property rules,
// an element that sets one custom property costs O(its own properties),
// not O(number of registered properties) (4000 rules x 4000 elements
// took 4.3 s; 8000 x 2000 here about 2 s), and the values stay right: typed own values computed,
// non-inherited ones reset to their initial value in children, inherited
// ones inherited.
func TestRegisteredPropertiesPerElementCost(t *testing.T) {
	const r, n = 8000, 2000
	var sb strings.Builder
	for i := 0; i < r; i++ {
		inh := "false"
		if i%2 == 1 {
			inh = "true"
		}
		sb.WriteString("@property --r" + strconv.Itoa(i) + "{syntax:'<length>';inherits:" + inh + ";initial-value:" + strconv.Itoa(i) + "px}\n")
	}
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet(sb.String(), "http://example.com/", OriginAuthor)})
	body := E("body", "")
	root := E("html", "", body)
	rcs := eng.Compute(root, nil, nil, PseudoNone)
	bcs := eng.Compute(body, nil, rcs, PseudoNone)
	els := make([]*tElem, n)
	decls := make([][]Declaration, n)
	for i := range els {
		els[i] = E("p", "")
		els[i].parent = body
		body.kids = append(body.kids, els[i])
		// --r(2i) is non-inherited, --r(2i+1) inherited; 1em = 16px
		decls[i] = ParseDeclarations("--r" + strconv.Itoa(2*(i%(r/2))) + ": 2em; --r" + strconv.Itoa(2*(i%(r/2))+1) + ": 3em")
	}
	t0 := time.Now()
	styles := make([]*ComputedStyle, n)
	for i, el := range els {
		styles[i] = eng.Compute(el, decls[i], bcs, PseudoNone)
	}
	if dt := time.Since(t0); dt > 500*time.Millisecond {
		t.Errorf("%d elements with %d registered properties took %v", n, r, dt)
	}
	for _, i := range []int{0, 1, n / 2, n - 1} {
		k := 2 * (i % (r / 2))
		o := (k + 2) % r // a pair of others, at their initial values
		cs := styles[i]
		want := map[string]string{
			"--r" + strconv.Itoa(k):   "32px",
			"--r" + strconv.Itoa(k+1): "48px",
			"--r" + strconv.Itoa(o):   strconv.Itoa(o) + "px",
			"--r" + strconv.Itoa(o+1): strconv.Itoa(o+1) + "px",
		}
		for name, w := range want {
			if got := cs.GetPropertyValue(name); got != w {
				t.Errorf("element %d: %s = %q, want %q", i, name, got, w)
			}
		}
		// a child: the non-inherited one is reset, the inherited one kept
		child := E("span", "")
		child.parent = els[i]
		ccs := eng.Compute(child, nil, cs, PseudoNone)
		if got, w := ccs.GetPropertyValue("--r"+strconv.Itoa(k)), strconv.Itoa(k)+"px"; got != w {
			t.Errorf("child of %d: --r%d = %q, want %q", i, k, got, w)
		}
		if got := ccs.GetPropertyValue("--r" + strconv.Itoa(k+1)); got != "48px" {
			t.Errorf("child of %d: --r%d = %q, want 48px", i, k+1, got)
		}
	}
}
