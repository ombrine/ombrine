// Package pipewire is a small pure-Go PipeWire client (no libpipewire)
// used to receive video streams: screen capture on Wayland and cameras
// in sandboxed installs.
//
// It owns the native protocol framing and the SPA POD codec (Encode,
// Decode, bounded and fuzzed), the client-node state machine of a video
// consumer with its shared-memory activation records, and frame delivery
// as ptypes.VideoCapture. Entry points: ListVideoSources lists the video
// nodes on a PipeWire remote; Consume and ConsumeWith stream one node;
// PortalScreenCapturer runs the XDG ScreenCast portal (its own picker)
// and consumes the stream it returns. The portal and camera D-Bus calls
// live in platform/internal/xdgportal.
package pipewire
