# Videoconferencing: known limitations and later work

Scope decided by the user on 2026-12-23: WebRTC videoconferencing for Jitsi Meet, Whereby, Google Meet,
Microsoft Teams and Webex (design milestones M1-M4), then stop. Everything below is deliberately left out or
known to be limited, and could be picked up later. Design and evidence:
the videoconferencing DESIGN.md (sections a.1, c "M5", e.2), kept by the coordinator outside the repo.

## Services not targeted

| Service | Why | What it would take |
|---|---|---|
| Zoom (web client) | Out of scope by user decision | Not researched |
| Discord voice/video | Its end-to-end encryption (DAVE) ships only as a WebAssembly module, mandatory since March 2026 | A WebAssembly engine (a user decision); encoded transforms and AudioWorklet are already in M4 |
| Other services (Slack huddles, Skype, BigBlueButton, ...) | Not surveyed | A boot survey like the one in M0, then per-service quirks |

## Video codecs

Video encoding and decoding go through hardware or OS codecs only (user decision): VA-API via libva on Linux,
Media Foundation on Windows, VideoToolbox on macOS. Our own pure-Go VP8, VP9 and AV1 decoders remain as decode
fallbacks. The one software encoder is a small real-time VP8 encoder (user decision, 2026-12-23), because Jitsi,
Whereby and Meet send VP8 and most GPUs cannot encode it; hardware VP8 is preferred when present.

- **No H.264 on Linux machines without a VA-API (or V4L2 codec) path**: no software fallback by design, so
  Teams and Webex video, which negotiate only H.264, do not work there (audio still does).
- **VP8 software encoder is real-time only**: tuned for camera/screen calls (CBR, temporal layers); quality per
  bit is below libvpx, and high resolutions (1080p screen share) may need reduced frame rates on slow CPUs.
- **No SVC encoding** (VP9/AV1 scalability modes); simulcast relies on several encoder instances where the
  hardware encoder has no temporal layers.
- **H.264 patents**: US patents run until 2031; we only call platform codecs, which carry their own licences.
- Encoder speed, battery and GC tuning beyond what M4 needs are not planned.

## Protocols

- DTLS 1.2 only (the hello parser tolerates DTLS 1.3 offers, as Chromium offers 1.3 first). DTLS 1.3
  (RFC 9147) is not implemented.
- Congestion control uses transport-cc (with REMB fallback). RFC 8888 / CCFB feedback is parsed but not used
  by the estimator.
- No WebTransport, no RTCIceTransport/RTCQuicTransport extensions beyond what the targets use.

## Capture

- **macOS**: capture needs a signed app bundle with camera and microphone usage strings; without it macOS
  kills the process on first capture or attributes the prompt to the terminal. Microphone capture uses Apple's
  VoiceProcessingIO echo canceller when echo cancellation is on (user decision); our own canceller runs on
  Windows and Linux, and on macOS as fallback.
- **Linux**: no camera portal for sandboxed installs (Flatpak/Snap); cameras are opened directly through V4L2.
  Wayland screen sharing goes through the PipeWire ScreenCast portal (M4); its protocol is not declared stable
  upstream, so new PipeWire versions may need follow-up.
- **Windows**: no Windows.Graphics.Capture, so single-window capture falls back to screen/region capture.

## Audio processing and effects

- Echo cancellation, noise suppression and gain control are our own Go implementations; quality on laptop
  speakers is the main risk (a libwebrtc AEC3 port, BSD-3-Clause, is the documented fallback if needed).
- No ML noise suppression, background blur or virtual backgrounds: the services implement those with
  WebAssembly and WebGL, both out of scope.

## Web platform around calls

- No WebCodecs, MediaStreamTrackProcessor/Generator or SharedArrayBuffer/cross-origin isolation (not needed to
  join on the targets; used by effects and diagnostics only).
- Picture-in-Picture for video calls, captureStream on canvas/video and RTCDTMFSender are not planned beyond
  what the targets require.
- Google Meet is a stretch target: it gates browsers server-side and runs a bot check; it may refuse us even
  when the media stack works.

## Security posture

- WebRTC is behind a pref, off by default, until the M2 gate and a security review pass; RTCPeerConnection is
  limited to secure contexts and direct UDP is disabled when a proxy is configured (both prefs).
- Hardware and OS video decoders are native code parsing untrusted bitstreams; we validate stream headers in
  Go before handing data over, but the decoders themselves are outside our control.
