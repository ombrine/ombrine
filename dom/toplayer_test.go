package dom_test

import (
	"testing"

	"browser/dom"
	"browser/html"
)

// Modal dialogs: :modal, top layer order, inertness of the rest of the
// document, and the ways a dialog stops being modal.
func TestModalDialogInert(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><body><button id=behind>b</button>text
<dialog id=d><button id=in>in</button></dialog><dialog id=d2><input id=in2></dialog>
<div id=host></div></body>`, html.ParseOptions{})
	d, d2 := doc.GetElementByID("d"), doc.GetElementByID("d2")
	behind, in, in2 := doc.GetElementByID("behind"), doc.GetElementByID("in"), doc.GetElementByID("in2")
	var notes []*dom.Node
	doc.AddStateObserver(func(n *dom.Node, changed dom.ElementState) {
		if changed&dom.StateModal != 0 {
			notes = append(notes, n)
		}
	})
	if s, ok := dom.StateByName("modal"); !ok || s != dom.StateModal {
		t.Fatalf("StateByName(modal) = %v, %v", s, ok)
	}
	if doc.MayHaveInert() || behind.Inert() || !behind.IsFocusable() {
		t.Fatal("inert before any modal dialog")
	}
	d.SetAttribute("open", "")
	if !d.SetModal(true) {
		t.Fatal("SetModal failed")
	}
	if !d.IsModal() || !d.HasState(dom.StateModal) || d2.HasState(dom.StateModal) || doc.TopModalDialog() != d {
		t.Fatal(":modal does not match the modal dialog")
	}
	if len(notes) != 1 || notes[0] != d {
		t.Fatalf("state notifications %v", notes)
	}
	if !behind.Inert() || !behind.FirstChild.Inert() || !doc.Body().Inert() || behind.IsFocusable() {
		t.Error("content behind the modal dialog is not inert")
	}
	if d.Inert() || in.Inert() || in.FirstChild.Inert() || !in.IsFocusable() {
		t.Error("the modal dialog's content is inert")
	}
	if in2.Inert() != true {
		t.Error("another (closed) dialog's content is not inert")
	}
	// detached nodes are not blocked
	if x := doc.CreateElement("button"); x.Inert() {
		t.Error("detached node inert")
	}
	// a second modal dialog on top blocks the first
	d2.SetAttribute("open", "")
	d2.SetModal(true)
	if doc.TopModalDialog() != d2 || !in.Inert() || in2.Inert() || len(doc.ModalDialogs()) != 2 {
		t.Error("stacked modal dialogs")
	}
	// removing the open attribute closes it as a modal dialog
	d2.RemoveAttribute("open")
	if d2.IsModal() || doc.TopModalDialog() != d || in.Inert() || !in2.Inert() {
		t.Error("open attribute removal")
	}
	// removal from the document
	d.Remove()
	if d.IsModal() || doc.MayHaveInert() || behind.Inert() || len(doc.ModalDialogs()) != 0 {
		t.Error("removed dialog still modal")
	}
	if len(notes) != 4 {
		t.Errorf("%d state notifications, want 4", len(notes))
	}
	// only connected dialogs can be modal
	if d.SetModal(true) || doc.Body().SetModal(true) {
		t.Error("SetModal accepted a detached dialog or a non-dialog")
	}
}

// The inert attribute makes its flat tree subtree inert (shadow trees and
// clones included).
func TestInertAttribute(t *testing.T) {
	doc := html.ParseString(`<!DOCTYPE html><div id=a inert><p id=p>x</p></div><div id=h></div><template id=t><div inert><b>y</b></div></template>`, html.ParseOptions{})
	p := doc.GetElementByID("p")
	if !p.Inert() || !p.FirstChild.Inert() || doc.GetElementByID("h").Inert() {
		t.Fatal("inert attribute")
	}
	h := doc.GetElementByID("h")
	sr, err := h.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	inner := doc.CreateElement("span")
	sr.AppendChild(inner)
	if inner.Inert() {
		t.Error("shadow content inert")
	}
	h.SetAttribute("inert", "")
	if !inner.Inert() {
		t.Error("shadow content of an inert host not inert")
	}
	// a clone of template contents (another document) keeps it inert
	doc2 := html.ParseString(`<!DOCTYPE html><body>`, html.ParseOptions{})
	c, err := doc2.ImportNode(doc.GetElementByID("t").TemplateContent, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc2.Body().AppendChild(c); err != nil {
		t.Fatal(err)
	}
	b := doc2.Body().FirstChild.FirstChild
	if b == nil || !b.Inert() {
		t.Error("imported inert subtree not inert")
	}
}
