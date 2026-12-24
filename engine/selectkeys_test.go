package engine

import (
	"strings"
	"testing"

	"browser/platform"
)

const selectKeysPage = `<select id=s style="position:absolute;left:10px;top:10px;width:150px">` +
	`<option>apple<option>Banana<option>blueberry<option disabled>cherry<option>coconut<option>date<option>dragonfruit` +
	`<option>elderberry<option>fig<option>grape<option>guava<option>honeydew<option>kiwi<option>lemon<option>lime` +
	`<option>mango<option>nectarine<option>orange<option>papaya<option>peach<option>pear<option>plum<option>quince` +
	`<option>raspberry<option disabled>zucchini</select>
<script>var s=document.getElementById("s");s.addEventListener("change",function(){L.push(s.selectedIndex)})</script>`

func (tp *testPage) popupState() (open bool, hi, first int) {
	tp.do(func(d *Doc) {
		if pp := d.ds.in.popup; pp != nil {
			open, hi, first = true, pp.hi, pp.first
		}
	})
	return
}

// endTypeahead ends the type-ahead prefix (as a pause of a second does).
func (tp *testPage) endTypeahead() { tp.do(func(d *Doc) { d.ds.in.ta.buf = nil }) }

func TestSelectPopupKeysWheelTypeahead(t *testing.T) {
	tp := loadPage(t, selectKeysPage)
	tp.click("s")
	tp.idle()
	if open, hi, _ := tp.popupState(); !open || hi != 0 {
		t.Fatalf("popup open=%v hi=%d", open, hi)
	}
	steps := []struct {
		key       string
		hi, first int
	}{
		{"End", 23, 10}, {"Home", 0, 0}, {"PageDown", 13, 0}, {"PageDown", 23, 10}, {"PageUp", 10, 10},
	}
	for _, st := range steps {
		tp.key(st.key, 0)
		tp.idle()
		if open, hi, first := tp.popupState(); !open || hi != st.hi || first != st.first {
			t.Fatalf("%s: open=%v hi=%d first=%d, want %d %d", st.key, open, hi, first, st.hi, st.first)
		}
	}
	tp.key("Home", 0)
	tp.typeText("bbb") // cycles Banana, blueberry, Banana
	tp.idle()
	if _, hi, _ := tp.popupState(); hi != 1 {
		t.Fatalf("bbb: hi=%d, want 1", hi)
	}
	tp.endTypeahead()
	tp.typeText("c") // cherry is disabled
	tp.idle()
	if _, hi, _ := tp.popupState(); hi != 4 {
		t.Fatalf("c: hi=%d, want 4", hi)
	}
	tp.endTypeahead()
	tp.typeText("li")
	tp.idle()
	if _, hi, _ := tp.popupState(); hi != 14 {
		t.Fatalf("li: hi=%d, want 14 (lime)", hi)
	}
	wantJS(t, tp, "L.length", `0`) // highlighting does not change the select

	// the wheel over the popup scrolls it and keeps it open
	tp.key("Home", 0)
	tp.idle()
	var px, py int
	tp.do(func(d *Doc) {
		r := d.ds.in.popup.rect
		px, py = int((r.Min.X+20)*d.ds.p.dpr), int((r.Min.Y+30)*d.ds.p.dpr)
	})
	tp.SendInput(platform.WheelEvent{X: px, Y: py, DY: 3, DeltaMode: platform.DeltaLine})
	tp.idle()
	if open, _, first := tp.popupState(); !open || first != 3 {
		t.Fatalf("wheel: open=%v first=%d, want 3", open, first)
	}
	tp.SendInput(platform.WheelEvent{X: px, Y: py, DY: 100 * 20, DeltaMode: platform.DeltaPixel})
	tp.idle()
	if open, _, first := tp.popupState(); !open || first != 25-14 {
		t.Fatalf("wheel to end: open=%v first=%d, want 11", open, first)
	}
	tp.key("End", 0)
	tp.key("Enter", 0)
	tp.idle()
	if open, _, _ := tp.popupState(); open {
		t.Fatal("Enter did not close the popup")
	}
	wantJS(t, tp, "s.selectedIndex+','+L.join()", `"23,23"`)
	// the wheel outside the popup closes it
	tp.click("s")
	tp.idle()
	tp.SendInput(platform.WheelEvent{X: 700, Y: 500, DY: 3, DeltaMode: platform.DeltaLine})
	tp.idle()
	if open, _, _ := tp.popupState(); open {
		t.Fatal("wheel outside kept the popup open")
	}
}

func TestSelectClosedKeysTypeahead(t *testing.T) {
	tp := loadPage(t, selectKeysPage)
	evalJS(tp, "s.focus()")
	for _, k := range []string{"End", "Home", "PageDown", "PageUp"} {
		tp.key(k, 0)
	}
	tp.typeText("bbb")
	tp.idle()
	tp.endTypeahead()
	tp.typeText("c")
	tp.idle()
	tp.endTypeahead()
	tp.typeText("li")
	tp.idle()
	got := evalJS(tp, "L.join()")
	if want := `"23,0,4,1,2,1,2,4,13,14"`; got != want {
		t.Errorf("L = %s, want %s", got, want)
	}
	if open, _, _ := tp.popupState(); open {
		t.Error("typing opened the popup")
	}
	if !strings.Contains(evalJS(tp, "document.activeElement.id"), "s") {
		t.Error("focus moved")
	}
}
