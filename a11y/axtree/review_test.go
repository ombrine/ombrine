package axtree

// Regression tests from an external accessibility review: an included
// block element that becomes hidden/inert/role=none during an incremental
// update, table cell column indexes, <br> in names, <li value>, and
// aria-disabled focusability.

import (
	"strings"
	"testing"

	"browser/a11y"
	"browser/dom"
)

// An included block element made hidden, inert or role=none leaves the tree
// (with its subtree, or with its children promoted) on an incremental update.
func TestReviewMutationHideBlockElement(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(d *dom.Node)
		wantNo string // substring that must disappear
	}{
		{"aria-hidden=true", func(d *dom.Node) { d.SetAttribute("aria-hidden", "true") }, "Secret"},
		{"style=display:none", func(d *dom.Node) { d.SetAttribute("style", "display:none") }, "Secret"},
		{"inert", func(d *dom.Node) { d.SetAttribute("inert", "") }, "Secret"},
		{"role=none", func(d *dom.Node) { d.SetAttribute("role", "none") }, `none ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Use <article> (included block without id so dirtyReferrers doesn't mask the bug with full rebuild).
			p := load(t, `<!DOCTYPE html><body><article><button>Secret</button></article></body>`)
			tr := New(Options{})
			p.doc.AddObserver(func(r dom.MutationRecord) { tr.NoteMutation(r); p.res.NoteMutation(r) })
			p.doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) { tr.NoteState(n, c) })
			tr.Update(p.env())

			d := p.doc.Body().FirstChild
			tc.mutate(d)
			p.res.Settle()
			p.relayout()
			tr.Update(p.env())

			inc := dump(tr)
			fresh := New(Options{})
			fresh.Update(p.env())
			exp := dump(fresh)

			if inc != exp {
				t.Errorf("incremental tree diverges from fresh tree after %s:\n--- incremental ---\n%s--- expected (fresh) ---\n%s",
					tc.name, inc, exp)
			}
			if strings.Contains(inc, tc.wantNo) {
				t.Errorf("%q still present in incremental tree after %s", tc.wantNo, tc.name)
			}
		})
	}
}

// Table cells report their column (cellPos passed no table to cellPosition).
func TestReviewTableCellColIndexAlwaysNegOne(t *testing.T) {
	tr, p, _ := build(t, `<!DOCTYPE html><body>
<table>
  <tr><th id="h0">A</th><th id="h1">B</th></tr>
  <tr><td id="c0">1</td><td id="c1">2</td></tr>
</table></body>`)
	for _, tc := range []struct {
		id       string
		row, col int32
	}{
		{"h0", 0, 0}, {"h1", 0, 1}, {"c0", 1, 0}, {"c1", 1, 1},
	} {
		nd, ok := tr.Node(tr.ID(p.doc.GetElementByID(tc.id)))
		if !ok {
			t.Fatalf("missing %s", tc.id)
		}
		if nd.RowIndex != tc.row || nd.ColIndex != tc.col {
			t.Errorf("#%s has RowIndex=%d ColIndex=%d, want (%d, %d)",
				tc.id, nd.RowIndex, nd.ColIndex, tc.row, tc.col)
		}
	}
}


// <br> separates words in a name computed from content.
func TestReviewAccnameBRConcatenates(t *testing.T) {
	tr, p, _ := build(t, `<!DOCTYPE html><body><button id="b">Hello<br>world</button></body>`)
	nd, _ := tr.Node(tr.ID(p.doc.GetElementByID("b")))
	if nd.Name == "Helloworld" {
		t.Errorf("<button>Hello<br>world</button> Name=%q (missing space from dead br check)", nd.Name)
	}
}

// An item's own value attribute numbers it.
func TestReviewListOrdinalValueBug(t *testing.T) {
	tr, _, _ := build(t, `<!DOCTYPE html><body><ol><li value="10">Ten</li><li value="20">Twenty</li></ol></body>`)
	got := dump(tr)
	if !strings.Contains(got, `ListMarker "20. "`) {
		t.Errorf("second <li value=20> marker wrong:\n%s", got)
	}
}

// aria-disabled elements stay focusable (Chromium); natively disabled
// controls do not.
func TestReviewAriaDisabledFocusable(t *testing.T) {
	tr, p, _ := build(t, `<!DOCTYPE html><body><button id="a" aria-disabled="true">A</button><button id="d" disabled>D</button></body>`)
	if n, ok := tr.Node(tr.ID(p.doc.GetElementByID("a"))); !ok || !n.States.Has(a11y.StateFocusable) || !n.States.Has(a11y.StateDisabled) {
		t.Errorf("aria-disabled button: states %v, want focusable+disabled", n.States)
	}
	if n, ok := tr.Node(tr.ID(p.doc.GetElementByID("d"))); !ok || n.States.Has(a11y.StateFocusable) {
		t.Errorf("disabled button: states %v, want not focusable", n.States)
	}
}
