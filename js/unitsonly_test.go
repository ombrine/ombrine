package js

import (
	"strings"
	"testing"
)

// Non-ASCII strings made from UTF-16 units (substrings, fromCharCode)
// keep only the units until their WTF-8 form is needed.
func TestUnitsOnlyStrings(t *testing.T) {
	big := newStringFromGo(strings.Repeat("é", 100) + "x😀y" + strings.Repeat("ü", 100))
	sub := big.Substring(90, 115)
	if !sub.unitsOnly() || sub.s != "" {
		t.Fatalf("non-ASCII substring converted eagerly")
	}
	if sub.nb != len(strings.Repeat("é", 10)+"x😀y"+strings.Repeat("ü", 11)) {
		t.Fatalf("nb %d", sub.nb)
	}
	if got := sub.GoString(); got != strings.Repeat("é", 10)+"x😀y"+strings.Repeat("ü", 11) || sub.unitsOnly() {
		t.Fatalf("flat: %q", got)
	}
	// ASCII pieces of non-ASCII strings are plain WTF-8 strings
	if a := big.Substring(100, 101); a.unitsOnly() || !a.ascii || a.flat() != "x" {
		t.Fatalf("ASCII piece: %+v", a)
	}
	// a lone surrogate piece, then joined again by concatenation
	hi, lo := big.Substring(101, 102), big.Substring(102, 103)
	if !hi.unitsOnly() || hi.nb != 3 {
		t.Fatalf("lone surrogate: %+v", hi)
	}
	if j := concatStrings(hi, lo); j.GoString() != "😀" || j.Len() != 2 {
		t.Fatalf("join: %q", j.GoString())
	}
	// comparisons without conversion
	x, y := big.Substring(0, 50), newStringFromGo(strings.Repeat("é", 50))
	if !x.Equals(y) || x.Compare(y) != 0 || x.Compare(newStringFromGo("ê")) >= 0 || x.Compare(newStringFromGo("e")) <= 0 {
		t.Fatal("compare")
	}
	if z := big.Substring(0, 50); z.Compare(big.Substring(1, 51)) != 0 || !z.unitsOnly() {
		t.Fatal("compare of units-only strings converted them")
	}
	// builder seam: a lone high surrogate followed by a units-only low one
	b := newStringBuilder()
	b.appendStr(newFlatString("a"))
	b.appendStr(big.Substring(101, 102))
	b.appendStr(big.Substring(102, 104))
	if s := b.String(); s.GoString() != "a😀y" || s.Len() != 4 || s.ascii {
		t.Fatalf("builder: %q", s.GoString())
	}
	// ropes and memory accounting
	r := concatStrings(newFlatString(strings.Repeat("z", 100)), big.Substring(0, 80))
	if r.Len() != 180 || r.GoString() != strings.Repeat("z", 100)+strings.Repeat("é", 80) {
		t.Fatal("rope")
	}
	rt := New()
	v, err := rt.RunScript("u.js", `
var s = "ÉCOLE élève façade — naïve ".repeat(20), out = [];
var parts = [];
for (var i = 0; i < s.length; i += 7) parts.push(s.slice(i, i + 7));
out.push(parts.join("") === s, parts[1].length, parts[1] < parts[2], parts.indexOf(s.slice(7, 14)));
var m = {}; m[s.slice(0, 5)] = 1; out.push(Object.keys(m)[0], "ÉCOLE" in m);
switch (s.slice(6, 11)) { case "élève": out.push("sw"); break; default: out.push("nosw"); }
out.push(s.slice(0, 5).toLowerCase(), JSON.stringify(s.slice(21, 25)), s.slice(0, 26).split(" ").length);
out.push(String.fromCharCode(0xe9, 0x20ac) + "!", s.slice(19, 20) === "—", encodeURIComponent(s.slice(0, 2)));
out.join("|")`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rt.ToGoString(v), `true|7|true|1|ÉCOLE|true|sw|école|"naïv"|5|é€!|true|%C3%89C`; got != want {
		t.Fatalf("script: got %s\nwant %s", got, want)
	}
	_ = rt.MemoryUsage
}
