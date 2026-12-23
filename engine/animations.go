package engine

import (
	"strings"
	"time"

	"browser/anim"
	"browser/dom"
	"browser/webapi"
)

// CSS animations and transitions: each document owns an anim.Timeline that
// overrides computed styles through style.Resolver.Override. Updated once
// per rendering step, after requestAnimationFrame callbacks and before
// layout (see anim/README.md).

// updateAnimations advances the document's timeline. It returns true when
// animated values changed (the caller must relayout and repaint).
func (ds *docState) updateAnimations() bool {
	if ds.unloaded || ds.res == nil {
		return false
	}
	ds.installTimeline()
	if !ds.anim.Update(ds.doc, ds.res, time.Since(ds.start)) {
		return false
	}
	// only the animated elements are restyled, and compared with their
	// previous styles: descendants are recomputed when they inherit a
	// change, and paint-level changes (transform, opacity, colours,
	// background positions: most animations) update the layout tree in
	// place without a relayout (render.go)
	ds.res.RestyleElements(ds.anim.Dirty())
	ds.resGen++
	// styles only: the layout tree is reused (render.go)
	ds.animGen++
	return true
}

// installTimeline creates the document's timeline and installs its style
// change hook. newDocState calls it right after creating the resolver, so
// the first style computed (often by script, before the first rendering
// step) is already a before-change style for transitions.
func (ds *docState) installTimeline() {
	if ds.anim != nil || ds.res == nil {
		return
	}
	tl := anim.New()
	tl.OnEvent = ds.queueAnimationEvent
	tl.SetResolver(ds.res)
	ds.anim = tl
	ds.res.Override = tl.Apply
	// styles computed before the hook existed never reached the
	// timeline: recompute them (and relayout) once
	ds.res.InvalidateStyles()
	ds.resGen++
	ds.animGen++
}

// animationsRunning reports whether the timeline needs further frames.
func (ds *docState) animationsRunning() bool {
	return ds.anim != nil && !ds.unloaded && ds.anim.Running()
}

func (ds *docState) queueAnimationEvent(e anim.Event) {
	if e.Target == nil {
		return
	}
	iface := "AnimationEvent"
	data := &webapi.EventData{AnimationName: e.Name, ElapsedTime: e.ElapsedTime, PseudoElement: e.PseudoElement}
	if strings.HasPrefix(e.Type, "transition") {
		iface = "TransitionEvent"
		data = &webapi.EventData{PropertyName: e.Name, ElapsedTime: e.ElapsedTime, PseudoElement: e.PseudoElement}
	}
	cancelable := false
	ev := dom.NewEvent(e.Type, true, cancelable)
	ev.IsTrusted = true
	ev.Interface = iface
	ev.Detail = data
	target := e.Target
	ds.post("dom-manipulation", func() { ds.win.DispatchEvent(target, ev) })
}
