package css

import "testing"

// text-align: match-parent computes to the parent's value, with start/end
// resolved against the parent's direction (css-text-3; Chromium).
func TestTextAlignMatchParentComputed(t *testing.T) {
	const sheet = `.ltr{direction:ltr}.rtl{direction:rtl}.s{text-align:start}.e{text-align:end}.c{text-align:center}.m{text-align:-webkit-match-parent}`
	for _, tc := range []struct {
		parent, child string
		want          TextAlign
	}{
		{"ltr.s", "rtl.m", TextAlignLeft},
		{"ltr.e", "rtl.m", TextAlignRight},
		{"rtl.s", "ltr.m", TextAlignRight},
		{"rtl.e", "ltr.m", TextAlignLeft},
		{"rtl.c", "ltr.m", TextAlignCenter},
		{"rtl", "ltr.m", TextAlignRight},
	} {
		root := E("html", "", E("body", "", E("div", "id=p class="+tc.parent, E("div", "id=c class="+tc.child))))
		if got := styleOf(t, sheet, root, "c").TextAlign; got != tc.want {
			t.Errorf("parent %s child %s: text-align %v, want %v", tc.parent, tc.child, got, tc.want)
		}
	}
}
