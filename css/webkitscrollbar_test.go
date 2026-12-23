package css

import "testing"

func TestWebkitScrollbarHiddenMeansScrollbarWidthNone(t *testing.T) {
	if d := scrollbarNoneDecls(); len(d) != 1 || d[0].id == 0 {
		t.Fatalf("scrollbar-width: none did not compile: %+v", d)
	}
	cases := []struct {
		css  string
		want bool
	}{
		{`.nav::-webkit-scrollbar { display: none }`, true},
		{`.nav::-webkit-scrollbar { width: 0; height: 0 }`, true},
		{`.nav::-webkit-scrollbar { width: 0 }`, false},
		{`.nav::-webkit-scrollbar { width: 8px; background: red }`, false},
		{`.nav::-webkit-scrollbar-thumb { display: none }`, false},
		{`.nav { display: none }`, false},
	}
	for _, c := range cases {
		sh := ParseStylesheet(c.css, "", OriginAuthor)
		r, ok := sh.Rules[0].(*StyleRule)
		if !ok {
			t.Fatalf("%s: no style rule", c.css)
		}
		sels := webkitScrollbarHiders(r)
		if (sels != nil) != c.want {
			t.Errorf("%s: hiders %v, want %v", c.css, sels != nil, c.want)
		}
		for _, s := range sels {
			if s.PseudoElement != PseudoNone {
				t.Errorf("%s: rewritten selector keeps pseudo-element", c.css)
			}
		}
		if r.Selectors[0].PseudoElement != PseudoUnsupported && c.want {
			t.Errorf("%s: original selector changed", c.css)
		}
	}
}
