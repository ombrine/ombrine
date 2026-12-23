package css

import (
	"strconv"
	"strings"
	"testing"
)

// sibElem is a test element with O(1) sibling links that counts the
// sibling hops taken through it.
type sibElem struct {
	*tElem
	prev, next *sibElem
	hops       *int
}

func (e *sibElem) PrevElementSibling() Element {
	*e.hops++
	if e.prev == nil {
		return nil
	}
	return e.prev
}

func (e *sibElem) NextElementSibling() Element {
	*e.hops++
	if e.next == nil {
		return nil
	}
	return e.next
}

// TestSiblingIndexLinear: sibling-index() and sibling-count() are
// answered from a per-tree-state memo, so styling N siblings that use
// them K times each walks O(N) siblings in total, not K*N^2/2 (a 34 KB
// page took tens of seconds of uninterruptible style computation), in
// document order, in reverse order and after ResetAncestorCache.
func TestSiblingIndexLinear(t *testing.T) {
	const n, k = 3000, 20
	terms := strings.TrimSuffix(strings.Repeat("sibling-index() + sibling-count() + ", k), " + ")
	eng := NewEngine(DefaultUAStylesheet())
	eng.SetSheets([]*Stylesheet{ParseStylesheet("p{width:calc(1px * ("+terms+"))}", "http://example.com/", OriginAuthor)})
	hops := 0
	parent := E("div", "")
	els := make([]*sibElem, n)
	for i := range els {
		els[i] = &sibElem{tElem: E("p", ""), hops: &hops}
		els[i].parent = parent
		if i > 0 {
			els[i].prev, els[i-1].next = els[i-1], els[i]
		}
	}
	ps := eng.Compute(parent, nil, nil, PseudoNone)
	check := func(order string, idx []int) {
		t.Helper()
		hops = 0
		for _, i := range idx {
			cs := eng.Compute(els[i], nil, ps, PseudoNone)
			want := strconv.Itoa(k*(i+1+n)) + "px"
			if got := cs.GetPropertyValue("width"); got != want {
				t.Fatalf("%s: element %d: width %s, want %s", order, i, got, want)
			}
		}
		if hops > 8*n {
			t.Errorf("%s: %d sibling hops for %d siblings using sibling-index()/sibling-count() %d times each", order, hops, n, k)
		}
	}
	fwd, rev := make([]int, n), make([]int, n)
	for i := range fwd {
		fwd[i], rev[i] = i, n-1-i
	}
	check("forward", fwd)
	eng.ResetAncestorCache()
	check("reverse", rev)
	eng.ResetAncestorCache()
	// a middle element first, then the rest
	check("middle", append([]int{n / 2}, fwd...))

	// the memo is per tree state: after a removal and a reset the
	// answers follow the new tree
	els[1].prev, els[0].next = nil, nil
	els[2].prev, els[1].next = els[0], nil
	els[0].next = els[2]
	eng.ResetAncestorCache()
	cs := eng.Compute(els[2], nil, ps, PseudoNone)
	if got, want := cs.GetPropertyValue("width"), strconv.Itoa(k*(2+n-1))+"px"; got != want {
		t.Errorf("after removal: width %s, want %s", got, want)
	}
}

// TestNthIndexLinear: :nth-child() / :nth-last-child() / :nth-of-type()
// / :nth-last-of-type() indexes are cached per tree state (like Blink's
// NthIndexCache), so styling N siblings walks O(N) siblings in total
// (40000 <p> with p:nth-child(2n+1) took ~20 s), also when the siblings
// have distinct tag names, in any order, with the answers of a plain
// walk.
func TestNthIndexLinear(t *testing.T) {
	const n = 4000
	for _, distinct := range []bool{false, true} {
		eng := NewEngine(DefaultUAStylesheet())
		eng.SetSheets([]*Stylesheet{ParseStylesheet(`
			:nth-child(2n+1) { width: 1px }
			:nth-last-child(3n) { height: 2px }
			:nth-of-type(odd) { min-width: 3px }
			:nth-last-of-type(4n+1) { min-height: 4px }`, "http://example.com/", OriginAuthor)})
		hops := 0
		parent := E("div", "")
		els := make([]*sibElem, n)
		for i := range els {
			tag := []string{"p", "span", "p", "b"}[i%4]
			if distinct && i%2 == 1 {
				tag = "x-" + strconv.Itoa(i)
			}
			els[i] = &sibElem{tElem: E(tag, ""), hops: &hops}
			els[i].parent = parent
			if i > 0 {
				els[i].prev, els[i-1].next = els[i-1], els[i]
			}
		}
		// plain-walk answers
		typeIdx, typeLast := make([]int, n), make([]int, n)
		cnt := map[string]int{}
		for i, e := range els {
			cnt[e.tag]++
			typeIdx[i] = cnt[e.tag]
		}
		cnt = map[string]int{}
		for i := n - 1; i >= 0; i-- {
			cnt[els[i].tag]++
			typeLast[i] = cnt[els[i].tag]
		}
		ps := eng.Compute(parent, nil, nil, PseudoNone)
		check := func(order string, idx []int) {
			t.Helper()
			hops = 0
			for _, i := range idx {
				cs := eng.Compute(els[i], nil, ps, PseudoNone)
				want := func(prop string, ok bool, v string) {
					t.Helper()
					got := cs.GetPropertyValue(prop)
					if ok != (got == v) {
						t.Fatalf("distinct=%v %s: element %d: %s %s (match %v)", distinct, order, i, prop, got, ok)
					}
				}
				want("width", (i+1)%2 == 1, "1px")
				want("height", (n-i)%3 == 0, "2px")
				want("min-width", typeIdx[i]%2 == 1, "3px")
				want("min-height", typeLast[i]%4 == 1, "4px")
			}
			if hops > 40*n {
				t.Errorf("distinct=%v %s: %d sibling hops for %d siblings", distinct, order, hops, n)
			}
		}
		fwd, rev := make([]int, n), make([]int, n)
		for i := range fwd {
			fwd[i], rev[i] = i, n-1-i
		}
		check("forward", fwd)
		eng.ResetAncestorCache()
		check("reverse", rev)
		eng.ResetAncestorCache()
		check("middle", append([]int{n / 2, n / 3}, fwd...))
	}
}

// TestNthIndexContextLinear: without a style pass (querySelectorAll-like
// matching with one context), plain indexes are cached per context.
func TestNthIndexContextLinear(t *testing.T) {
	const n = 20000
	hops := 0
	parent := E("div", "")
	els := make([]*sibElem, n)
	for i := range els {
		els[i] = &sibElem{tElem: E("p", ""), hops: &hops}
		els[i].parent = parent
		if i > 0 {
			els[i].prev, els[i-1].next = els[i-1], els[i]
		}
	}
	sel, err := ParseSelector("p:nth-child(2n+1):nth-last-of-type(odd)")
	if err != nil {
		t.Fatal(err)
	}
	var ctx MatchContext
	for i, e := range els {
		if got, want := sel.MatchesContext(e, &ctx), i%2 == 0 && (n-i)%2 == 1; got != want {
			t.Fatalf("element %d: match %v, want %v", i, got, want)
		}
	}
	if hops > 8*n {
		t.Errorf("%d sibling hops for %d siblings", hops, n)
	}
}
