# media/codec/video/hw — TODO (HWCODEC, seat 10)

## Test results (2026-12-23)
- Windows 11 24H2 VM (AMD GPU-PV without video): Microsoft H.264 decoder MFT (software; the
  adapter exposes no H.264 DXVA profile, so no hardware path) and H.264 encoder MFT. PCM exact, MP4 B-pyramid
  order, encode/decode round trip (0 frame latency, forced IDR, slice size control: max NAL 1088 for a
  1200 limit, Constrained Baseline SPS 42c0). JVT AVCv1 116/135 bit-exact (17 unsupported, CVFC1 differs:
  the MS decoder leaves the 26 columns/rows past width-left_crop black when frame_crop_left/top are set),
  FRExt 43/69 (25 unsupported, alphaconformanceG: auxiliary alpha pictures). No HEVC/VP9/AV1 MFTs on that
  image (Store extensions not installed).
- Wine 10 (pc lab, winegstreamer/libav): AVCv1 115/135, FRExt 43/69; MR4/MR5_TANDBERG_C differ after an
  MMCO5 (the MS decoder is exact on them). Re-run after the h264syntax switch: same numbers (Wine returns
  CVFC1 already cropped on the left/top; the MF adapter now keeps the SPS offsets only when they fit the
  returned frame).
- macOS 26.7 Intel VM (macOS VM, paravirtual GPU): VideoToolbox reports hardware H.264/HEVC decode and a
  hardware H.264 encoder (only >= 640x360; every frame an IDR, bitrate not honoured: paravirtual
  encoder). PCM exact (hardware and software), MP4 order, HEVC Main decode, software encoder round trip.
  JVT AVCv1 with the Apple software decoder: 115/135 bit-exact (interlaced included: field pictures are
  paired into one sample), 17 unsupported; MR9_BT_B differs (36/58 frames), CVFC1 differs (VideoToolbox
  returns the top-left width x height region, ignoring left/top cropping). The VM's "hardware" decoder:
  59/135 (refuses interlaced; MR4/MR5 wrong after MMCO5). Re-run after the h264syntax switch: identical
  (AVCv1 115/135 software, 59/135 hardware; FRExt 41/69 software, 19/69 hardware; unit tests and the
  640x480 hardware round trip pass).

## Verify / open
- DXVA hardware decode on a Windows machine with a real GPU (D3D11 video device with the H.264 VLD
  profile); the code path (D3D11 device manager, D3D11-aware MFT) is untested.
- MS encoder: CODECAPI_AVEncCommonRateControlMode LowDelayVBR (4) is refused (E_INVALIDARG), CBR is used.
  Temporal layer count untested (MaxTemporalLayers stays 1).
- Async hardware encoder MFTs (NVENC/AMF/QSV MFTs) are listed by mf.HardwareEncoders() but not used:
  they need the METransformNeedInput/HaveOutput event loop.
- macOS: full-range streams (session outputs '420v'), interlaced H.264 on real Apple hardware
  decoders, MaxH264SliceBytes, Constrained Baseline profile on a real Mac; Apple Silicon (arm64 build
  vets but is untested).

## Features
- PARTIAL (2026-12-25, stale): VP9/AV1 pre-validators (`vp9.go`, `av1.go`) and VA-API/MF wiring are done;
  only VideoToolbox VP9/AV1 remains (needs macOS hardware).
- HEVC Main10 / H.264 High 10: P010 readback into 16-bit frames.
- Zero-copy GPU surfaces (D3D11 textures, IOSurface) instead of CPU readback.

## Requests from VP8-ENC (media/codec/video/vp8enc): done 2026-12-23 (by VP8-ENC, coordinator's authorisation)
- `AccelGo` added: never filtered by Policy/BROWSER_HWCODEC, ranked after hardware and OS software; vp8enc uses it.
- Encoder size rule per backend: `Capability.AnySize` and `encodeFits` (default even, 16..4096 or the capability's
  Min/Max); Configure re-chooses the backend when the current one cannot take a new size.
- `RecoveryRequester` / `SpeedSetter` (SpeedAuto, SpeedFastest) implemented by the wrapper and forwarded.
- vp8enc is blank-imported by media/all (not hw/all, which waits on the dynamic-linking decision).

## Media helper changes (2026-12-24, mediahelper agent, owner decision: codecs out of process)
Made in this package for the media helper (`media/codec/video/hw/remote`, `platform/mediahelper`);
HWCODEC owners please keep them when refactoring:
- isolate.go: `Replace` (proxies take a real backend's name), `ProbeResults`, `NewEncoderFor`,
  `DecoderOptions.Backend/Accel` (one backend, no Go fallback: the helper runs this wrapper over the real
  backends), `FrameAllocator`/`SetFrameAllocator` (helper decodes straight into the shared frame arena;
  used by NewFrame/NewFrame16), `Charge`, `ProbeWaiter` (opens wait up to ProbeWait for a proxy's first
  probe; backend.go candidates passes `openProbeWait` when a codec is named).
- all/all.go: helper processes never call hw.Install from init (`helperRole`); all_linux.go imports
  platform/mediahelper and calls `mediahelper.Dispatch()` from init (the helper role runs there, after
  every backend registered).
- DONE (2026-12-25, stale): Windows (`all_windows.go`) and macOS (`all_darwin.go`) helpers are wired through `platform/mediahelper`.

## remote: server read a reused receive buffer (fixed 2026-12-24 by vcgate, coordinator's approval)
- remote/server.go serve() reads every message into one buffer, and dispatch() queued a reader over it
  to the session goroutine. Under load the next message (often the browser's batched OpRelease) overwrote
  a request before the session parsed it: decodes failed with StatusProtocol "decode" (rtc then waited
  for a key frame: ~1 s receive freezes), and opens or configures could fail the same way. Now
  `ownReader` copies the payload before queueing (both session branches). The client already copied
  replies (readLoop) and has no such bug. Test: remote TestServerCopiesQueuedRequest (fails without the
  fix, deterministic, no -race needed).
- Open, for the owner: StatusProtocol/StatusInternal map to video.ErrUnsupported, and proxy.NewDecoder
  and the encoder's Configure log only non-ErrUnsupported failures, so a protocol error at open time is
  silent. The hw decoder then marks the backend failed for the stream (`d.failed`), and with no Go
  fallback (H.264, HEVC) the stream never decodes; that is how rtcinterop row 3 got 0 frames. Suggest
  logging protocol/internal failures, and retrying an open that failed for a transient reason
  (ErrBackoff, "media helper busy", protocol) instead of marking the backend failed.

## mf: COM from combase.dll, no panics on missing DLLs (2026-12-24, mh-windows, coordinator's approval)
- mf/com_windows.go loads CoInitializeEx, CoUninitialize, CoCreateInstance and CoTaskMemFree from
  combase.dll (Windows 8+, supported targets are Windows 10 and later) instead of ole32.dll, which only
  forwards them. ole32 pulls in user32 and gdi32, which cannot initialise in the sandboxed media helper
  (no window station access: ERROR_DLL_INIT_FAILED), and the helper then panicked in newWorker.
- newWorker calls Find on its procs first and returns an error instead of panicking in Call. Every
  other proc was already checked: startup() Finds the COM and mfplat procs before any Call (so Windows N
  without the Media Feature Pack gets an error), and d3d_windows.go Finds its two.
- Verified on the Windows 11 VM: in-process (BROWSER_MEDIA_HELPER=0) and through the helper, JVT 116/135
  bit-exact (unchanged), PCM exact, encode/decode round trip, mf.test.exe.
- all/all_windows.go imports platform/mediahelper and calls `mediahelper.Dispatch()` from init, as on
  Linux (MF does not call back into Go from its own threads, so init dispatch is safe).
- DXVA through the helper is ON by default (owner decision 2026-12-24; BROWSER_MEDIA_HELPER_DXVA=0 turns
  it off; BROWSER_MF_NO_DXVA in the browser's environment does too, since the helper's environment is
  clean). Untested on real GPU hardware (the VM has no video decode engine).
- Test hook (mh-windows, 2026-12-24): BROWSER_MF_TEST_FAIL_D3D (set inside the helper by the media
  helper's test-only "faild3d" argument) makes probe() advertise the DXVA profiles and newD3DDevice fail,
  so a test can check that the hardware open fails and the software MFT takes over
  (platform/mediahelper TestDXVAFallback: 120/120 frames in software through the same helper).

## Media helper: session-stable capability answers (2026-12-24, mediahelper, coordinator's request)
- The canPlayType start-up race: proxies registered their codecs whenever the helper's probe finished,
  so a page asking first got "" and a later one "probably". Now `FreezeCaps(snapshot, wait)` (isolate.go)
  fixes, once per process, what ProbeWaiter backends contribute to the answer paths: the registries
  (registerReady) and `Capabilities()` use `candidatesFor(..., answers=true)` (backend.go), which reads the
  frozen capabilities; opens keep `candidates` (live probe). A probe already finished at freeze time wins
  over the snapshot. Install calls `autoFreeze` (no snapshot, once every helper probe finished), so tools
  that never call FreezeCaps see at most one change. `capscache.go`: MarshalCaps/ParseCaps (bounded,
  validated, keyed, fuzzed). cmd/browser calls platform/mediahelper.UseCapsCache with the profile's
  `hwvideo-caps.json`. Tests: freeze_test.go.
- Transient open failures (decoder.go, HWCODEC's file): an open error wrapping `ErrTransient` no longer
  marks the backend failed for the stream; it is retried at the next key frame, `maxTransient` (3) times.
  remote wraps ErrBackoff, ErrLost, the busy error and StatusProtocol/StatusInternal replies (the latter
  also logged). This answers vcgate's note above. Tests: transient_test.go, remote TestErrorClasses.
  DONE (2026-12-25): `encoder.go` `open()` now retries `ErrTransient` up to `maxTransient` times too (`transient_test.go`).
