package dom_test

import (
	"strings"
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

func TestWalkShadowIncludingOrderAndZeroAllocs(t *testing.T) {
	doc := dom.NewDocument()
	host := doc.CreateElement("div")
	host.SetID("host")
	sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	s1 := doc.CreateElement("span")
	s1.SetID("s1")
	sr.AppendChild(s1)
	c1 := doc.CreateElement("p")
	c1.SetID("c1")
	c2 := doc.CreateElement("b")
	c2.SetID("c2")
	host.AppendChild(c1)
	host.AppendChild(c2)

	var order []string
	host.WalkShadowIncluding(func(x *dom.Node) bool {
		if x.IsShadowRoot() {
			order = append(order, "#shadow")
		} else {
			order = append(order, x.ID())
		}
		return true
	})
	if got := strings.Join(order, ","); got != "host,#shadow,s1,c1,c2" {
		t.Fatalf("WalkShadowIncluding order = %q, want host,#shadow,s1,c1,c2", got)
	}

	// Early stop skips shadow root and children of the skipped node.
	var stopped []string
	host.WalkShadowIncluding(func(x *dom.Node) bool {
		stopped = append(stopped, x.ID())
		return false
	})
	if got := strings.Join(stopped, ","); got != "host" {
		t.Fatalf("early stop = %q, want host", got)
	}

	leafAllocs := testing.AllocsPerRun(100, func() {
		c1.WalkShadowIncluding(func(*dom.Node) bool { return true })
	})
	if leafAllocs != 0 {
		t.Errorf("leaf WalkShadowIncluding allocs = %.1f, want 0", leafAllocs)
	}
	subAllocs := testing.AllocsPerRun(100, func() {
		host.WalkShadowIncluding(func(*dom.Node) bool { return true })
	})
	if subAllocs != 0 {
		t.Errorf("small-subtree WalkShadowIncluding allocs = %.1f, want 0", subAllocs)
	}
}

func TestSingleInsertRemoveZeroAllocsUnobserved(t *testing.T) {
	doc := dom.NewDocument()
	root := doc.CreateElement("div")
	doc.AppendChild(root)
	child := doc.CreateElement("span")

	allocs := testing.AllocsPerRun(100, func() {
		_ = root.AppendChild(child)
		_ = root.RemoveChild(child)
	})
	if allocs != 0 {
		t.Errorf("unobserved single AppendChild+RemoveChild allocs = %.1f, want 0", allocs)
	}

	// Verify ID index and mutation observers still work for single insert/remove.
	child.SetID("k")
	var added, removed int
	doc.AddObserver(func(r dom.MutationRecord) {
		if r.Type == dom.MutationChildList {
			added += len(r.AddedNodes)
			removed += len(r.RemovedNodes)
		}
	})
	_ = root.AppendChild(child)
	if doc.GetElementByID("k") != child {
		t.Fatal("GetElementByID missed inserted child")
	}
	_ = root.RemoveChild(child)
	if doc.GetElementByID("k") != nil {
		t.Fatal("GetElementByID retained removed child")
	}
	if added != 1 || removed != 1 {
		t.Errorf("observer counts added=%d removed=%d, want 1/1", added, removed)
	}
}

func BenchmarkWalkShadowIncludingLeaf(b *testing.B) {
	doc := dom.NewDocument()
	leaf := doc.CreateElement("span")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		leaf.WalkShadowIncluding(func(*dom.Node) bool { return true })
	}
}
