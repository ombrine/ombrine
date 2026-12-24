# Videoconferencing: known limitations and later work

Scope decided by the user on 2026-12-23: WebRTC videoconferencing for Jitsi Meet, Whereby, BigBlueButton,
Google Meet, Microsoft Teams and Webex (design milestones M1-M4), then stop. Zoom (web client) and Discord voice/video
were added on 2026-12-24, once WebAssembly had landed. Everything below is deliberately left out or
known to be limited, and could be picked up later. Design and evidence:
the videoconferencing DESIGN.md (sections a.1, c "M5", e.2), kept by the coordinator outside the repo.

## Zoom and Discord (added 2026-12-24)

| Service | State | Limits and what would help |
|---|---|---|
| Zoom (web client) | Expected to work in WebRTC mode on machines with hardware H.264; not tested in a real meeting (the owner does not use Zoom). Join pages match Chromium, no browser gate. Without SharedArrayBuffer (app.zoom.us is isolated only by Document-Isolation-Policy, not supported) Zoom prefers its WebRTC mode, chosen only when RTCRtpReceiver.getCapabilities lists video/H264 with packetization-mode=1 and the sender lists video/H264 (test: webapi TestRTCZoomH264Capability); otherwise it runs its own Wasm codecs over WebSocket or data channels. WebTransport is optional (feature-detected, falls back). | Without hardware H.264, Zoom's WebAssembly mode is too slow: capture audio processing 33x slower than V8 (13-17 ms per 10 ms frame), 67-87x with Zoom's noise suppression, software video 45-49x. Interpreter fixes (wasm/TODO.md) give perhaps 1.5-2.5x, not enough; real time would need a faster execution tier. H.264 follows the per-site hardware video policy (zoom.us is allowed by default). |
| Discord voice/video | DAVE end-to-end encryption works offline against Discord's own Wasm module and libdave: MLS on the page, frame encryption in a worker through RTCRtpScriptTransform, audio and video decode in a loopback call. A real voice join is not verified yet. | DAVE frame crypto (table AES-GCM in Wasm) runs ~25-30x slower than in Chromium: ~3.5 ms per 10 KB video frame, about 10 % of a core per 720p30 stream and direction, so about 8 video streams fill Discord's single encryption worker; audio is cheap. MLS setup takes ~2 s (0.2 s in Chromium) per join or roster change. Fixes: wasm/TODO.md "Request from callsx". |

## Services not targeted

| Service | Why | What it would take |
|---|---|---|
| Other services (Slack huddles, Skype, ...) | Not surveyed | A boot survey like the one in M0, then per-service quirks |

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
- No ML noise suppression, background blur or virtual backgrounds of our own. The services implement them
  with WebAssembly and WebGL, which now exist, but our Wasm interpreter runs such code 30-90x slower than
  V8 (Zoom's noise suppression: 67-87x), too slow for real time.

## Web platform around calls

- No MediaStreamTrackProcessor/Generator (Zoom and Meet feature-detect them and fall back). WebCodecs,
  SharedArrayBuffer in cross-origin-isolated pages and encoded transforms (RTCRtpScriptTransform, in workers)
  exist. Like Chromium 156 there is no createEncodedStreams; encoded frames cannot be posted between realms,
  and streams are not transferable.
- Document-Isolation-Policy is not supported (owner decision, 2026-12-24): app.zoom.us/wc, isolated only by it, runs
  Zoom's non-threaded Wasm fallback, without SharedArrayBuffer.
- MediaRecorder exists (media/recorder, webapi/mediarecorder.go): WebM with VP8 and Opus, and MP4 with H.264
  where a hardware encoder is present. No other containers or codecs.
- navigator.mediaDevices exists in every secure context, as in Chromium, even without a capture backend
  (then no devices, and every request is denied).
- Picture-in-Picture for video calls, captureStream on canvas/video and RTCDTMFSender are not planned beyond
  what the targets require.
- Google Meet is a stretch target: it gates browsers server-side and runs a bot check; it may refuse us even
  when the media stack works.

## Security posture

- WebRTC is on by default (owner decision, 2026-12-24) and can be turned off in about:settings or with
  -no-webrtc. Without camera or microphone permission, host candidates carry mDNS names and only the
  default-route interfaces are used, as in Chromium. RTCPeerConnection is limited to secure contexts (stricter
  than Chromium) and direct UDP is disabled when a proxy is configured (both prefs).
- Hardware and OS video decoders are native code parsing untrusted bitstreams; we validate stream headers in
  Go before handing data over, but the decoders themselves are outside our control.
