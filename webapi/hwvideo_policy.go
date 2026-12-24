package webapi

import (
	"strings"

	"browser/dom"
	"browser/media/support"
)

// HWVideoPolicy is an optional Host interface: the per-site hardware
// video policy (owner decision 2026-12-24; engine/hwvpolicy.go).
// Hardware and OS video codecs (GPU drivers and OS codecs parsing
// untrusted video) are allowed by default only on some sites; the
// others get the pure-Go decoders (VP8, VP9, AV1) and the Go VP8
// encoder. A host without it allows them (tools, tests).
//
//   - HardwareVideoAllowed reports whether the window's document may use
//     them now. Asked when a media session starts (a player, a
//     MediaSource, a WebCodecs configure, an RTCPeerConnection codec
//     probe) and for every capability answer (canPlayType,
//     isTypeSupported, MediaCapabilities, isConfigSupported,
//     getCapabilities), so the answers stay consistent per site
//     (media/support/scope.go). A session keeps its decoder until it
//     ends; a change applies to new sessions.
//   - HardwareVideoNeeded tells the host that a media element's video
//     could not play because its codec (canonical name) has no Go
//     decoder and the site may not use hardware or OS ones; audible:
//     the element was not muted. The host may offer to allow hardware
//     video for the site.
type HWVideoPolicy interface {
	HardwareVideoAllowed() bool
	HardwareVideoNeeded(codec string, audible bool)
}

// noPlatformVideo reports whether the window's site may not use hardware
// or OS video codecs (HWVideoPolicy; false without one).
func (w *Window) noPlatformVideo() bool {
	p, ok := w.host.(HWVideoPolicy)
	return ok && !p.HardwareVideoAllowed()
}

// hwVideoNeeded forwards a playback that needs hardware video to the host
// (window goroutine).
func (w *Window) hwVideoNeeded(codec string, audible bool) {
	if p, ok := w.host.(HWVideoPolicy); ok {
		p.HardwareVideoNeeded(codec, audible)
	}
}

// HardwareVideoAllowed implements HWVideoPolicy for dedicated workers:
// the creating document's decision, captured at construction (service
// workers and worklets: not allowed).
func (h *workerHost) HardwareVideoAllowed() bool {
	return h.wk != nil && h.wk.h != nil && !h.wk.h.cfg.noPlatformVideo
}

// HardwareVideoNeeded implements HWVideoPolicy for workers (no media
// elements there: nothing to offer).
func (h *workerHost) HardwareVideoNeeded(string, bool) {}

// canPlayTypeHere is canPlayType for the window's site.
func (w *Window) canPlayTypeHere(t string) string {
	return support.CanPlayTypeFor(t, w.noPlatformVideo())
}

// laterSourceWithoutPlatform reports whether a <source> from c on has a
// type the site can play without hardware/OS video codecs.
func (m *mediaEl) laterSourceWithoutPlatform(c *dom.Node) bool {
	for n := 0; c != nil && n < 64; c = c.NextSibling {
		if !c.IsHTMLElement("source") {
			continue
		}
		n++
		if t, ok := c.GetAttribute("type"); ok && strings.TrimSpace(t) != "" && !support.NeedsPlatform(t) &&
			support.CanPlayTypeFor(t, true) != "" {
			if raw, ok := c.GetAttribute("src"); ok && strings.TrimSpace(raw) != "" {
				return true
			}
		}
	}
	return false
}
