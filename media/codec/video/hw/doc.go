// Package hw is the backend-neutral layer for hardware and OS video codecs.
// The browser does not implement H.264 or HEVC itself (user decision
// 2026-12-23): decoding and encoding go through a platform backend
// (Media Foundation on Windows, VideoToolbox on macOS, VA-API and V4L2
// codec devices on Linux). The pure-Go VP9 and AV1 decoders stay as the
// fallback for those formats.
//
// Owner: HWCODEC-API (videoconferencing design, seat 10). Backends live in
// sub-packages (hw/mf, hw/vt, hw/vaapi, hw/v4l2) or, where purego is needed,
// as bindings in platform/darwin and platform/vaapi with a thin adapter
// here. Each backend registers itself with Register from init; package
// hw/all imports every backend for the current OS and calls Install.
//
// What a backend implements: Backend (capability probing, decoder and
// encoder construction), Decoder (validated access units in, video.Frame
// out) and video.Encoder. What this package does around them:
//
//   - Validation before any byte reaches OS code (OS decoders are C code
//     parsing untrusted input): H.264 access units go through
//     media/codec/video/h264.Validator, an access-unit gate over the
//     h264syntax parser (sizes, parameter sets, slice headers, one picture
//     per unit, dropped NAL types); every frame size is checked against
//     video.Options limits before a backend is opened.
//   - Backend choice and fallback: hardware first, then the OS software
//     codec, then the Go fallback decoder (VP9, AV1). A backend that fails
//     to open or rejects the first key frame is skipped for that stream.
//   - Framing: the backend says what it wants (Annex B with parameter sets
//     in band, or AVCC with parameter sets out of band) and gets exactly
//     that.
//   - Output: frames are 8-bit I420 video.Frames in CPU memory (readback
//     path); NewFrame / FrameFromNV12 allocate them from a pool and charge
//     the decoded-surface budget (SetAccountant). Frames are reordered to
//     presentation order (by PTS) when a backend outputs decode order.
//   - Registration: Install registers decoders with video.Register /
//     video.RegisterCaps (media pipeline: MP4/MSE avc1, hev1/hvc1) and
//     encoders with video.RegisterEncoder (WebRTC senders).
//   - Encoders: frames are checked with video.CheckI420; H.264 output is
//     validated by our own parser, normalised to Annex B with SPS/PPS before
//     every IDR, and EncodedFrame metadata (Key, Droppable, TemporalID) is
//     derived from the bitstream. Size limits come from each backend's
//     Capability (encodeFits: even, 16..4096 unless it says AnySize or
//     gives its own bounds). Pure-Go encoders (AccelGo, vp8enc) rank last
//     and are never removed by Policy/BROWSER_HWCODEC. The wrapper also
//     implements RecoveryRequester and SpeedSetter, forwarding them to
//     backends that have them (RequestRecovery otherwise forces a key
//     frame).
//
// Contract for backends:
//
//   - Probe is fast (target under 50 ms; Install waits at most
//     ProbeTimeout per backend before continuing in the background) and
//     never loads codecs it does not need.
//   - Decoder and Encoder methods are called by one goroutine. They may
//     block for one frame's worth of work, never indefinitely: OS calls
//     that can hang need a deadline.
//   - Returned frames are immutable; a backend never writes to a frame it
//     returned. Frames must come from NewFrame / FrameFromNV12 /
//     FrameFromI420 so they are charged to the budget.
//   - Errors wrap video.ErrCorrupt, video.ErrUnsupported or
//     video.ErrTooLarge. ErrUnsupported from the first Decode or from
//     NewDecoder makes the wrapper try the next backend.
//   - No panics escape: the wrapper recovers at its boundary (video.Guard)
//     as defence in depth, then drops the backend instance.
package hw
