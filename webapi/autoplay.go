package webapi

import "browser/dom"

// Per-site autoplay setting (engine/autoplay.go owns the setting; this
// file applies it to media elements and AudioContext).
//
//   - Standard: Chromium's policy (media.go autoplayAllowed: muted video
//     may autoplay, sound needs sticky activation).
//   - Allow: the host reports sticky activation for every document whose
//     frames have the "autoplay" feature, so the Standard code allows it.
//   - BlockAudio: muted video may autoplay; sound needs a direct gesture:
//     transient activation of the frame at play() / resume() time, or the
//     controls (userPlay). The autoplay attribute never starts sound.
//   - BlockAll: the autoplay attribute is ignored (preload falls back to
//     the preload attribute, metadata by default) and play() needs a
//     direct gesture, muted or not.
//
// In both block modes MediaStream playback is exempt while the page
// captures or its top-level origin may use the camera or microphone
// (CapturePermitted), as Firefox does for calls; AudioContext too.

// AutoplayPolicy is a page's autoplay setting.
type AutoplayPolicy uint8

const (
	AutoplayPolicyStandard AutoplayPolicy = iota
	AutoplayPolicyBlockAudio
	AutoplayPolicyBlockAll
	AutoplayPolicyAllow
)

// AutoplayPolicyHost is an optional Host extension giving the page's
// autoplay setting (without it: Standard).
type AutoplayPolicyHost interface {
	AutoplayPolicy() AutoplayPolicy
	// CapturePermitted reports whether the top-level origin may use the
	// camera or the microphone (saved or allowed this time).
	CapturePermitted() bool
	// AutoplayBlocked tells the host the setting refused the autoplay
	// attribute of n (the engine then shows the default controls); it
	// may come more than once for an element.
	AutoplayBlocked(n *dom.Node)
}

// autoplayPolicy is the window's setting (Standard under the testing
// hook, which allows everything).
func (w *Window) autoplayPolicy() AutoplayPolicy {
	if w.mediaSt().autoplayOK {
		return AutoplayPolicyStandard
	}
	if h, ok := w.host.(AutoplayPolicyHost); ok {
		return h.AutoplayPolicy()
	}
	return AutoplayPolicyStandard
}

func blocksAutoplay(p AutoplayPolicy) bool {
	return p == AutoplayPolicyBlockAudio || p == AutoplayPolicyBlockAll
}

// captureExempt: the call exemption of the block modes.
func (w *Window) captureExempt() bool {
	if w.capturingMedia() {
		return true
	}
	h, ok := w.host.(AutoplayPolicyHost)
	return ok && h.CapturePermitted()
}

// directGesture: the frame has transient activation (play() or resume()
// from a user gesture), or the testing hook.
func (w *Window) directGesture() bool {
	return w.mediaSt().autoplayOK || w.hasTransientActivation()
}

// streamExempt reports whether m plays a MediaStream that the policy
// lets play without a gesture.
func (m *mediaEl) streamExempt(p AutoplayPolicy) bool {
	if !m.srcIsMediaStream() {
		return false
	}
	return !blocksAutoplay(p) || m.w.captureExempt()
}

// autoplayAttr reports whether the autoplay attribute counts (ignored
// under BlockAll, except for exempt MediaStream playback, and reported
// to the host: the element may never reach HAVE_ENOUGH_DATA).
func (m *mediaEl) autoplayAttr() bool {
	if !m.n.HasAttribute("autoplay") {
		return false
	}
	p := m.w.autoplayPolicy()
	if p != AutoplayPolicyBlockAll || m.streamExempt(p) {
		return true
	}
	if m.paused {
		m.reportBlocked()
	}
	return false
}

func (m *mediaEl) reportBlocked() {
	if h, ok := m.w.host.(AutoplayPolicyHost); ok {
		h.AutoplayBlocked(m.n)
	}
}

// attrAutoplayAllowed decides the autoplay attribute's playback: no
// gesture counts under the block modes (a click elsewhere a moment ago
// does not start sound). A refusal by the setting is reported to the
// host.
func (m *mediaEl) attrAutoplayAllowed() bool {
	p := m.w.autoplayPolicy()
	if !blocksAutoplay(p) {
		return m.autoplayAllowed()
	}
	if m.streamExempt(p) || p == AutoplayPolicyBlockAudio && m.muted && m.video {
		return true
	}
	m.reportBlocked()
	return false
}
