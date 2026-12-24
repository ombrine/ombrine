package engine

import (
	"time"

	"browser/dom"
	"browser/webapi"
)

// User activation (HTML "Tracking user activation"), minimal model.
//
// A trusted activation-triggering input event (keydown other than Escape,
// a modifier key or an auto-repeat, mousedown, pointerdown of a mouse,
// pointerup of a non-mouse pointer, touchend) notifies activation on the
// document it is dispatched to and on all its ancestors, before the event
// is dispatched; one platform input event notifies at most once, so the
// pointerdown and mousedown of one press are one gesture (a listener that
// consumes the activation on pointerdown leaves none for mousedown). A
// document has transient activation for transientActivationDuration
// afterwards.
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
		// Escape (leaving fullscreen, closing dialogs), bare modifiers
		// (the start of a browser shortcut such as Ctrl+W) and the
		// auto-repeat of a held key are not new gestures
		if kd, ok := ev.Detail.(*KeyDetail); ok && (kd.Key == "Escape" || isModifierKey(kd.Key) || kd.Repeat) {
			return false
		}
		return true
	case "pointerdown", "pointerup":
		pt := "mouse"
		if md, ok := ev.Detail.(*MouseDetail); ok && md.PointerType != "" {
			pt = md.PointerType
		} else if ed, ok := ev.Detail.(*webapi.EventData); ok && ed.PointerType != "" {
			pt = ed.PointerType // touch pointers (touch.go)
		}
		return (ev.Type == "pointerdown") == (pt == "mouse")
	}
	return false
}

// maybeNotifyActivation notifies activation for a trusted event about to
// be dispatched at ds if it is activation-triggering and the platform
// input event being handled (pagePlat.inputSeq) has not notified yet.
// Trusted events dispatched outside input handling never notify.
func (ds *docState) maybeNotifyActivation(ev *dom.Event) {
	if !activationTriggering(ev) {
		return
	}
	st := &ds.p.plat
	if st.actSeq == st.inputSeq {
		return
	}
	st.actSeq = st.inputSeq
	ds.notifyActivation()
}

// notifyActivation sets the activation timestamp of ds and its ancestors.
func (ds *docState) notifyActivation() {
	now := time.Now()
	for d, i := ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		d.lastActivation = now
		d.stickyActivation = true
	}
	if ds.p.cur != nil && ds.top() == ds.p.cur {
		ds.p.unloadHint.Store(true) // beforeunload.go
	}
}

// carryActivation records Chromium's "had sticky user activation before
// navigation" on ds, the new document of a frame whose previous document
// prev was same-origin and had sticky activation (or had it carried
// over itself): the autoplay policy counts it as activated (media.go
// HasStickyActivation), so a reloaded or same-origin navigated page may
// play with sound, as in Chromium. navigator.userActivation and the other
// activation-gated APIs do not see it.
func (ds *docState) carryActivation(prev *docState) {
	if prev == nil || prev == ds || !(prev.stickyActivation || prev.stickyBeforeNav) {
		return
	}
	if !ds.org.IsOpaque() && prev.org.SameOrigin(ds.org) {
		ds.stickyBeforeNav = true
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
