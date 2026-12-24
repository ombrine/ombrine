package contentblock

import (
	"slices"
	"testing"

	"browser/profile"
)

// The Strict and Balanced starting points add uBlock filters and Quick
// fixes to the ad lists: defaults made explicit, other choices and
// threat lists kept, the starter list alone replaced, no duplicates.
func TestWithStartingPointLists(t *testing.T) {
	threat := RecommendedThreatLists()
	cases := []struct {
		in, want []string
	}{
		{nil, append(DefaultLists(), UBlockFiltersID, QuickFixesID)},
		{[]string{"peterlowe"}, []string{"peterlowe", UBlockFiltersID, QuickFixesID}},
		{[]string{BuiltinID}, []string{UBlockFiltersID, QuickFixesID}},
		{[]string{QuickFixesID, UBlockFiltersID}, []string{QuickFixesID, UBlockFiltersID}},
		{append([]string{"easylist"}, threat...), append([]string{"easylist", UBlockFiltersID, QuickFixesID}, threat...)},
	}
	for _, c := range cases {
		if got := WithStartingPointLists(c.in); !slices.Equal(got, c.want) {
			t.Errorf("WithStartingPointLists(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if l, ok := LookupList(QuickFixesID); !ok || !l.Trusted || l.Default || !isTrustedList(QuickFixesID) {
		t.Fatalf("quick fixes catalog entry: %+v %v", l, ok)
	}
}

// A profile that chose uBlock filters gets Quick fixes once; a person
// who then turns it off keeps it off; other choices are not touched.
func TestAddQuickFixes(t *testing.T) {
	ps := profile.OpenInMemory().Prefs()
	ps.Update(func(p *profile.Prefs) { p.BlockLists = []string{"easylist"} })
	addQuickFixes(ps)
	if got := ps.Get().BlockLists; !slices.Equal(got, []string{"easylist"}) || len(ps.Extra(quickFixesKey)) != 0 {
		t.Fatalf("choice without uBlock filters changed: %q", got)
	}
	ps.Update(func(p *profile.Prefs) { p.BlockLists = []string{"easylist", UBlockFiltersID} })
	addQuickFixes(ps)
	if got := ps.Get().BlockLists; !slices.Equal(got, []string{"easylist", UBlockFiltersID, QuickFixesID}) {
		t.Fatalf("quick fixes not added: %q", got)
	}
	ps.Update(func(p *profile.Prefs) { p.BlockLists = []string{"easylist", UBlockFiltersID} })
	addQuickFixes(ps)
	if got := ps.Get().BlockLists; slices.Contains(got, QuickFixesID) {
		t.Fatalf("quick fixes added again after being turned off: %q", got)
	}
}
