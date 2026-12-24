package webapi

import "testing"

func TestOpenFeaturesNoopener(t *testing.T) {
	for _, c := range []struct {
		in                   string
		noopener, noreferrer bool
	}{
		{"", false, false}, {"noopener", true, false}, {"NOOPENER", true, false}, {"noopener=0", false, false},
		{"noopener=yes", true, false}, {"noopener=1", true, false}, {"noopener=no", false, false},
		{"width=10,noreferrer", true, true}, {" , noopener = 2", true, false}, {"noopenerx", false, false},
		{"width=noopener", false, false}, {"noopener=-3", true, false}, {"popup,noopener=  0", false, false},
	} {
		no, nr := openFeatures(c.in)
		if no != c.noopener || nr != c.noreferrer {
			t.Errorf("features %q: noopener %v noreferrer %v, want %v %v", c.in, no, nr, c.noopener, c.noreferrer)
		}
	}
}

func FuzzOpenFeatures(f *testing.F) {
	f.Add("width=100,height=200,noopener")
	f.Add("  =,=noreferrer= yes")
	f.Fuzz(func(t *testing.T, s string) {
		no, nr := openFeatures(s)
		if nr && !no {
			t.Fatal("noreferrer without noopener")
		}
	})
}
