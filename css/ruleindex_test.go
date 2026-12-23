package css

import (
	"fmt"
	"strings"
	"testing"
)

// atomicSheet is airbnb's atomic CSS shape: thousands of rules keyed by a
// class every element has (".dir") plus a unique atomic class.
func atomicSheet(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, ".dir.atm_%d{margin-left:%dpx}\n", i, i%7)
	}
	b.WriteString(".dir.dir-ltr{direction:ltr}\n.dir.atm_3.extra{color:rgb(1,2,3)}\n")
	return b.String()
}

// TestRarestClassBucket: a compound with several classes goes into the
// bucket of its least used class, so an element with a ubiquitous class
// does not try every rule naming it; matching is unchanged.
func TestRarestClassBucket(t *testing.T) {
	e := NewEngine(DefaultUAStylesheet())
	e.SetSheets([]*Stylesheet{ParseStylesheet(atomicSheet(3000), "", OriginAuthor)})
	el := E("div", "class=dir.dir-ltr.atm_3.extra")
	got := fmt.Sprint(e.MatchedSelectors(el, PseudoNone))
	for _, want := range []string{".dir.atm_3", ".dir.dir-ltr", ".dir.atm_3.extra"} {
		if !strings.Contains(got, want) {
			t.Errorf("matched %s, missing %s", got, want)
		}
	}
	if strings.Contains(got, ".dir.atm_30") {
		t.Errorf("matched %s", got)
	}
	e.ensureIndex()
	if n := len(e.index[PseudoNone].byClass["dir"]); n > 2 {
		t.Errorf(".dir bucket holds %d entries", n)
	}
}

func BenchmarkAtomicClassMatch(b *testing.B) {
	e := NewEngine(DefaultUAStylesheet())
	e.SetSheets([]*Stylesheet{ParseStylesheet(atomicSheet(8000), "", OriginAuthor)})
	el := E("div", "class=dir.dir-ltr.atm_3.atm_77.atm_5000")
	e.MatchedSelectors(el, PseudoNone)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Compute(el, nil, nil, PseudoNone)
	}
}
