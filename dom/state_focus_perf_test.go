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
