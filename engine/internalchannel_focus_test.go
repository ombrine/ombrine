package engine

import (
	"strconv"
	"testing"

	"browser/dom"
	"browser/profile"
)

// TestInternalChannelFocusAfterRowRemoval verifies that deleting a row via
// its focused Remove/Delete button on an internal channel page moves focus
// to the next row (or previous row when the last row was removed) instead
// of dropping focus to nil.
func TestInternalChannelFocusAfterRowRemoval(t *testing.T) {
	prof := profile.OpenInMemory()
	t.Cleanup(func() { _ = prof.Close() })
	bm := prof.Bookmarks()
	b1, err := bm.AddIn(profile.BarFolderID, -1, "https://first.example/", "First")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := bm.AddIn(profile.BarFolderID, -1, "https://second.example/", "Second")
	if err != nil {
		t.Fatal(err)
	}
	b3, err := bm.AddIn(profile.BarFolderID, -1, "https://third.example/", "Third")
	if err != nil {
		t.Fatal(err)
	}
	id1 := strconv.FormatInt(b1.ID, 10)
	id2 := strconv.FormatInt(b2.ID, 10)
	id3 := strconv.FormatInt(b3.ID, 10)

	tp := newTestPage(t, false, func(c *Config) { c.Profile = prof })
	tp.load("about:bookmarks")
	tp.idle()

	focusDelete := func(rowID string) {
		t.Helper()
		ok := false
		tp.do(func(d *Doc) {
			row := d.Document().GetElementByID(rowID)
			if row == nil {
				return
			}
			row.Walk(func(n *dom.Node) bool {
				if !ok && isSubmitButton(n) && n.GetAttr("name") == "op" && n.GetAttr("value") == "delete" {
					d.ds.focus(n, true)
					ok = true
				}
				return !ok
			})
		})
		if !ok {
			t.Fatalf("no delete button in %s", rowID)
		}
	}

	focusedRow := func() (rowID, btnVal string, visible bool) {
		tp.do(func(d *Doc) {
			f := d.Document().Focused()
			if f == nil {
				return
			}
			btnVal = f.GetAttr("value")
			visible = f.HasState(dom.StateFocusVisible)
			for a := f; a != nil; a = a.Parent {
				if id := a.ID(); id != "" {
					rowID = id
					break
				}
			}
		})
		return
	}

	// Delete the middle row (b2): focus moves to the next row (b3).
	focusDelete("b" + id2)
	ipAct(tp, formWith("id", id2), nil, "op=delete")
	rowID, btnVal, vis := focusedRow()
	if rowID != "b"+id3 || btnVal != "delete" || !vis {
		t.Errorf("after removing middle row b%s: focused row=%q btn=%q focusVisible=%v, want row=b%s btn=delete focusVisible=true",
			id2, rowID, btnVal, vis, id3)
	}

	// Delete the last row (b3): focus moves to the previous row (b1).
	ipAct(tp, formWith("id", id3), nil, "op=delete")
	rowID, btnVal, vis = focusedRow()
	if rowID != "b"+id1 || btnVal != "delete" || !vis {
		t.Errorf("after removing last row b%s: focused row=%q btn=%q focusVisible=%v, want row=b%s btn=delete focusVisible=true",
			id3, rowID, btnVal, vis, id1)
	}
}
