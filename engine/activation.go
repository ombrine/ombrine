package engine

import (
	"time"

	"browser/dom"
)

// User activation (HTML "Tracking user activation"), minimal model.
//
// A trusted activation-triggering input event (keydown other than Escape,
// mousedown, pointerdown of a mouse, pointerup of a non-mouse pointer,
// touchend) notifies activation on the document it is dispatched to and
// on all its ancestors, before the event is dispatched. A document has
// transient activation for transientActivationDuration afterwards.
// Activation-consuming APIs (opening a new tab: target=_blank links and
// forms, window.open) consume it in the whole frame tree, so one gesture
// opens at most one popup. Synthetic events (el.click(), dispatchEvent)
// never notify activation.

// transientActivationDuration is the transient activation duration (as
// Chrome: 5 s).
const transientActivationDuration = 5 * time.Second

// activationTriggering reports whether ev is an activation-triggering
// input event.
func activationTriggering(ev *dom.Event) bool {
	switch ev.Type {
	case "mousedown", "touchend":
		return true
	case "keydown":
		if kd, ok := ev.Detail.(*KeyDetail); ok && kd.Key == "Escape" {
			return false
		}
		return true
	case "pointerdown", "pointerup":
		pt := "mouse"
		if md, ok := ev.Detail.(*MouseDetail); ok && md.PointerType != "" {
			pt = md.PointerType
		}
		return (ev.Type == "pointerdown") == (pt == "mouse")
	}
	return false
}

// notifyActivation sets the activation timestamp of ds and its ancestors.
func (ds *docState) notifyActivation() {
	now := time.Now()
	for d, i := ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		d.lastActivation = now
	}
}

// hasTransientActivation reports whether ds has transient activation.
func (ds *docState) hasTransientActivation() bool {
	if ds == nil || ds.lastActivation.IsZero() {
		return false
	}
	d := time.Since(ds.lastActivation)
	return d >= 0 && d < transientActivationDuration
}

// consumeActivation consumes ds's transient activation: it reports
// whether ds had it and clears it in every document of ds's frame tree.
func (ds *docState) consumeActivation() bool {
	if !ds.hasTransientActivation() {
		return false
	}
	queue := []*docState{ds.top()}
	for i := 0; i < len(queue) && i < 4*maxFramesPerPage; i++ {
		queue[i].lastActivation = time.Time{}
		queue = append(queue, queue[i].childFrames()...)
	}
	return true
}
