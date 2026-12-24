// Package all wires the hardware/OS video codec backends of the current
// operating system into the codec registries: it imports them (each
// registers with hw.Register from init), installs the pure-Go VP9 and AV1
// decoders as fallbacks and calls hw.Install. The media pipeline imports it
// once (through media/all); WebRTC uses the same registries.
//
// Owner: HWCODEC-API (seat 10); all_linux.go belongs to the Linux backend
// seat.
package all

import (
	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/av1"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/vp9"
	"browser/platform/helper"
)

// Helper processes (GPU, media: platform/helper) never probe codecs from
// package init: no libva, no driver, no device opened before or outside
// their sandbox. The media helper probes its backends itself when the
// browser asks.
func init() {
	if helper.IsInvocation() {
		return
	}
	hw.SetFallback(media.CodecVP9, func(o video.Options) video.Decoder { return vp9.New(o) })
	hw.SetFallback(media.CodecAV1, func(o video.Options) video.Decoder { return av1.New(o) })
	hw.Install()
}
