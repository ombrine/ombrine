package dom_test

import (
	"testing"

	"browser/dom"
	"browser/html"
)

func TestFullscreenState(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><div id=d></div>`, html.ParseOptions{})
	d := doc.GetElementByID("d")

	if st, ok := dom.StateByName("fullscreen"); !ok || st != dom.StateFullscreen {
		t.Fatalf("StateByName(fullscreen) = (%v, %v), want (%v, true)", st, ok, dom.StateFullscreen)
	}

	var notified []dom.ElementState
	doc.AddStateObserver(func(_ *dom.Node, ch dom.ElementState) {
		notified = append(notified, ch)
	})
	u0 := doc.UnrecordedVersion()

	d.SetState(dom.StateFullscreen, true)
	if !d.HasState(dom.StateFullscreen) || !d.Adapter().StateByName("fullscreen") {
		t.Fatal("StateFullscreen not set")
	}
	if doc.UnrecordedVersion() != u0 {
		t.Errorf("observed SetState(StateFullscreen) bumped UnrecordedVersion")
	}
	if len(notified) != 1 || notified[0] != dom.StateFullscreen {
		t.Errorf("fullscreen notifications = %v, want [StateFullscreen]", notified)
	}
	d.SetState(dom.StateFullscreen, false)
	if d.HasState(dom.StateFullscreen) {
		t.Fatal("StateFullscreen not cleared")
	}
}

func TestAutofillState(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><div id=d><input id=i value="a"><textarea id=ta>b</textarea><select id=s><option value="1">1</option><option value="2">2</option></select></div>`, html.ParseOptions{})
	inp := doc.GetElementByID("i")
	ta := doc.GetElementByID("ta")
	sel := doc.GetElementByID("s")

	if st, ok := dom.StateByName("autofill"); !ok || st != dom.StateAutofill {
		t.Fatalf("StateByName(autofill) = (%v, %v), want (%v, true)", st, ok, dom.StateAutofill)
	}

	var notified []dom.ElementState
	doc.AddStateObserver(func(_ *dom.Node, ch dom.ElementState) {
		notified = append(notified, ch)
	})
	u0 := doc.UnrecordedVersion()

	inp.SetState(dom.StateAutofill, true)
	if !inp.HasState(dom.StateAutofill) || !inp.Adapter().StateByName("autofill") {
		t.Fatal("StateAutofill not set")
	}
	if doc.UnrecordedVersion() != u0 {
		t.Errorf("observed SetState(StateAutofill) bumped UnrecordedVersion")
	}
	if len(notified) != 1 || notified[0] != dom.StateAutofill {
		t.Errorf("autofill notifications = %v, want [StateAutofill]", notified)
	}
	// Editing or resetting a form control clears autofill state.
	_ = inp.SetValue("typed")
	if inp.HasState(dom.StateAutofill) {
		t.Error("SetValue on input did not clear StateAutofill")
	}
	ta.SetState(dom.StateAutofill, true)
	_ = ta.SetValue("edited")
	if ta.HasState(dom.StateAutofill) {
		t.Error("SetValue on textarea did not clear StateAutofill")
	}
	sel.SetState(dom.StateAutofill, true)
	_ = sel.SetValue("2")
	if sel.HasState(dom.StateAutofill) {
		t.Error("SetValue on select did not clear StateAutofill")
	}
	inp.SetState(dom.StateAutofill, true)
	inp.ResetFormControl()
	if inp.HasState(dom.StateAutofill) {
		t.Error("ResetFormControl did not clear StateAutofill")
	}
}

func TestMediaControlsFocusableByDefault(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html>
		<video id=vc controls></video>
		<video id=v></video>
		<audio id=ac controls></audio>
		<audio id=a></audio>
		<video id=vi controls inert></video>
		<video id=vt controls tabindex="-1"></video>`, html.ParseOptions{})

	for _, id := range []string{"vc", "ac"} {
		el := doc.GetElementByID(id)
		if !el.IsFocusableByDefault() || !el.IsFocusable() || el.TabIndex() != 0 {
			t.Errorf("%s: focusableByDefault=%v focusable=%v tabIndex=%d, want true/true/0",
				id, el.IsFocusableByDefault(), el.IsFocusable(), el.TabIndex())
		}
	}
	for _, id := range []string{"v", "a"} {
		el := doc.GetElementByID(id)
		if el.IsFocusableByDefault() || el.IsFocusable() || el.TabIndex() != -1 {
			t.Errorf("%s: focusableByDefault=%v focusable=%v tabIndex=%d, want false/false/-1",
				id, el.IsFocusableByDefault(), el.IsFocusable(), el.TabIndex())
		}
	}
	vi := doc.GetElementByID("vi")
	if vi.IsFocusable() {
		t.Error("inert <video controls> should not be focusable")
	}
	vt := doc.GetElementByID("vt")
	if !vt.IsFocusable() || vt.TabIndex() != -1 {
		t.Errorf("<video controls tabindex=-1>: focusable=%v tabIndex=%d, want true/-1", vt.IsFocusable(), vt.TabIndex())
	}
}
