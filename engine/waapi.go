package engine

import (
	"time"

	"browser/anim"
	"browser/dom"
)

// Web Animations glue: webHost implements webapi.AnimationTimelineHost
// (script animations render through the document's anim.Timeline, the
// same one that runs CSS animations, see animations.go), and each
// rendering step runs the window's "update animations and send events"
// before the requestAnimationFrame callbacks and its pending animation
// tasks after them.

// AnimationTimeline returns the document's animation timeline (created on
// demand) and the current value of its clock.
func (h webHost) AnimationTimeline() (*anim.Timeline, time.Duration) {
	ds := h.ds
	if ds.unloaded || ds.res == nil {
		return nil, 0
	}
	if ds.anim == nil {
		ds.updateAnimations() // creates the timeline and installs the hook
	}
	return ds.anim, time.Since(ds.start)
}

// InvalidateAnimationStyles drops the cached styles of nodes (nil: all)
// after animated values changed; the next rendering step relayouts and
// repaints.
func (h webHost) InvalidateAnimationStyles(nodes []*dom.Node) {
	ds := h.ds
	if ds.unloaded || ds.res == nil {
		return
	}
	if nodes == nil {
		ds.res.InvalidateStyles()
	} else {
		ds.res.InvalidateElements(nodes)
	}
	ds.resGen++
	ds.animGen++ // styles only (render.go)
}

// webAnimator is implemented by script windows with the Web Animations
// API (*webapi.Window).
type webAnimator interface {
	UpdateAnimations(nowMS float64)
	CommitAnimations()
	NowMS() float64
}

// updateWebAnimations runs "update animations and send events" for the
// document (timeline time in the performance.now() timebase).
func (ds *docState) updateWebAnimations() {
	if ds.unloaded {
		return
	}
	if u, ok := ds.win.(webAnimator); ok {
		u.UpdateAnimations(u.NowMS())
		ds.checkpoint()
	}
}

// commitWebAnimations runs the pending play and pause tasks of the
// document's animations (after the animation frame callbacks).
func (ds *docState) commitWebAnimations() {
	if ds.unloaded {
		return
	}
	if u, ok := ds.win.(webAnimator); ok {
		u.CommitAnimations()
		ds.checkpoint()
	}
}
