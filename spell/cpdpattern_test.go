package spell

import "testing"

func TestCheckCompoundPatternReplacement(t *testing.T) {
	// Simplified compound form via optional 3rd field:
	// "o" + "e" -> "ö" is allowed, while un-simplified "o" + "e" is forbidden.
	aff := `SET UTF-8
COMPOUNDFLAG C
COMPOUNDMIN 2
CHECKCOMPOUNDPATTERN 1
CHECKCOMPOUNDPATTERN o e ö
`
	dic := `3
auto/C
essen/C
boot/C
`
	d, err := Load([]byte(aff), []byte(dic))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Check("autössen") {
		t.Error("Check(autössen) = false, want true (simplified compound)")
	}
	if d.Check("autoessen") {
		t.Error("Check(autoessen) = true, want false (un-simplified form forbidden)")
	}
	if !d.Check("autoboot") {
		t.Error("Check(autoboot) = false, want true (unrelated compound)")
	}

	// Flag-qualified replacement: only parts bearing the flags may simplify.
	aff2 := `SET UTF-8
COMPOUNDFLAG C
COMPOUNDMIN 2
CHECKCOMPOUNDPATTERN 1
CHECKCOMPOUNDPATTERN ff/A f/B ff
`
	dic2 := `4
schiff/CA
fahrt/CB
stoff/C
faden/C
`
	d2, err := Load([]byte(aff2), []byte(dic2))
	if err != nil {
		t.Fatal(err)
	}
	if !d2.Check("schiffahrt") {
		t.Error("Check(schiffahrt) = false, want true (flag-qualified simplified compound)")
	}
	if d2.Check("schifffahrt") {
		t.Error("Check(schifffahrt) = true, want false (flag-qualified un-simplified forbidden)")
	}
	if d2.Check("stoffaden") {
		t.Error("Check(stoffaden) = true, want false (lacks A/B flags)")
	}
	if !d2.Check("stofffaden") {
		t.Error("Check(stofffaden) = false, want true (unrelated compound without A/B flags)")
	}
}
