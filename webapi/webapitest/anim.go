package webapitest

import (
	"strings"
	"time"

	"browser/anim"
	"browser/dom"
	"browser/webapi"
)

// AnimNow is the anim.Timeline clock: virtual time since 2025-01-01 (the
// default start of Clock and so the window's time origin), i.e. the
// performance.now() timebase.
func (h *Host) AnimNow() time.Duration { return h.Clock.Sub(smilEpoch) }

// AnimationTimeline implements webapi.AnimationTimelineHost: the
// document's anim.Timeline, created on first use and installed as the
// resolver's Override hook, as the engine does.
func (h *Host) AnimationTimeline() (*anim.Timeline, time.Duration) {
	if h.Anim == nil {
		tl := anim.New()
		tl.OnEvent = func(ev anim.Event) { h.animEvents = append(h.animEvents, ev) }
		tl.SetResolver(h.Res)
		h.Anim = tl
		h.Res.Override = tl.Apply
		h.Res.InvalidateStyles()
		h.tree = nil
	}
	return h.Anim, h.AnimNow()
}

// InvalidateAnimationStyles implements webapi.AnimationTimelineHost.
func (h *Host) InvalidateAnimationStyles(nodes []*dom.Node) {
	if nodes == nil {
		h.Res.InvalidateStyles()
	} else {
		h.Res.InvalidateElements(nodes)
	}
	h.tree = nil
	h.Renders++
}

// AnimUpdate does the engine's per-frame work for the animation timeline
// (nothing before AnimationTimeline created it): tl.Update at AnimNow,
// style invalidation, then dispatch of the AnimationEvent and
// TransitionEvent events. It reports whether animated values changed.
func (e *Env) AnimUpdate() bool {
	if e.Anim == nil {
		return false
	}
	changed := e.Anim.Update(e.Doc, e.Res, e.AnimNow())
	if changed {
		e.Res.InvalidateStyles()
		e.tree = nil
	}
	evs := e.animEvents
	e.animEvents = nil
	for _, ev := range evs {
		if ev.Target == nil {
			continue
		}
		de := dom.NewEvent(ev.Type, true, false)
		de.Interface = "AnimationEvent"
		de.Detail = &webapi.EventData{AnimationName: ev.Name, ElapsedTime: ev.ElapsedTime, PseudoElement: ev.PseudoElement}
		if strings.HasPrefix(ev.Type, "transition") {
			de.Interface = "TransitionEvent"
			de.Detail = &webapi.EventData{PropertyName: ev.Name, ElapsedTime: ev.ElapsedTime, PseudoElement: ev.PseudoElement}
		}
		e.W.DispatchEvent(ev.Target, de)
	}
	e.W.PerformMicrotaskCheckpoint()
	return changed
}
