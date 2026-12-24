# platform/darwin — TODO

See README.md for status, the unverified list and known gaps.

## Cross-package requests
- ui/cmd: see "Requests from platform/darwin" in ui/TODO.md (cmd/browser
  must call `platform.RunMain`; ⌘ as the accelerator; ModAltGraph for
  Option-typed text; IME rect/preedit).
- platform/internal/ptypes (owner of platform/): a `Phase` field on
  `WheelEvent` (none/began/changed/ended/momentum/momentum-ended) would let
  the darwin backend deliver trackpad gesture phases (already classified by
  `ClassifyWheelPhase`); Wayland (wl_pointer.axis_stop) and Windows
  precision touchpads could fill it too.
- platform: `ErrNoDisplay`'s message names $WAYLAND_DISPLAY/$DISPLAY; on
  macOS `platform.Open` joins it with `darwin.ErrNoGUI`, so the text reads
  oddly. A neutral message ("no display available") would fit all OSes.
- platform/cmd/windemo: calls `platform.Open` from `main` without
  `platform.RunMain`, so on macOS it fails with ErrNoMainLoop; wrap its body
  in `platform.RunMain` (see platform/darwin/cmd/macdemo).
- internal/oracle (cdp.go) uses Linux-only `syscall.SysProcAttr.Pdeathsig`,
  which breaks `GOOS=darwin go build ./...`; it needs a build tag or a
  per-OS file.

## Accessibility (NSAccessibility bridge, a11y_darwin.go)
- NOT VERIFIED ON macOS: builds and vets for darwin/amd64 and darwin/arm64,
  the portable logic is unit-tested on Linux, but no AX client has talked
  to it yet (the a lab host VM host was busy with the Windows VM). To check on
  macOS VM: run cmd/browser, then VoiceOver (Cmd+F5) or Accessibility
  Inspector, or a small purego client calling AXUIElementCreateApplication
  + AXUIElementCopyAttributeValue(AXChildren/AXRole/AXDescription/AXValue).
  Things to watch: that AppKit flattens the ignored content view (our top
  elements must appear as AXWindow children), AXParent of top elements
  (NSAccessibilityUnignoredAncestor(view)), AXFrame in screen coordinates
  (y flipped), and VoiceOver's behaviour with AXWebArea when the
  AXTextMarker parameterized attributes are missing
  (`BROWSER_DARWIN_AX_WEBAREA=0` exposes the document as AXGroup/AXDocument
  instead).
- ui (when wiring platform.StartAccessibility): Hub.SetActive(true) is
  called on the AppKit main thread from the first AX request; OnActive
  listeners must only post work, never block or call back into the window
  synchronously.
- Missing: AXTextMarker APIs (VoiceOver web navigation by character/word
  in documents: only text fields and static text elements have
  NSRange-based text attributes), AXUIElementsForSearchPredicate (web
  rotor), table attributes (AXRows/AXColumns/AXRowIndexRange), AXLinkedUIElements
  for labelled-by/controls, AXSelectedChildren, AXExpanded setter,
  screen-coordinate caching. The hub is never set inactive again (no
  VoiceOver-quit detection).

## Next steps
- Run the darwin tests on real hardware (README "Tests on a Mac").
- Zero-copy presenting through an IOSurface-backed CALayer. Today a
  frame is copied three times after the ui renders it (X11 MIT-SHM does
  one RGBA→XRGB pass): `Present` copies the dirty rectangle into the Go
  RGBA store, `drawRect:` swizzles it into a fresh CFData for a CGImage,
  and on macOS 26 Core Animation copies that CGImage again
  (`CA::Render::create_image_by_copying`, then the Metal texture upload).
  Measured with `sample` on the macOS 26 x86_64 VM while scrolling
  amazon.fr at 1280×648, scale 1: about 2-3 % of the process's busy
  samples (CA copy ~50, swizzle+memmove ~25, Present ~5, out of a few
  thousand); it grows with the pixel count (a 5K Retina window is ~14×).
  Cheaper first step: swizzle to BGRA in `Present` and keep a persistent
  CFData, so `drawRect:` only wraps it (needs care: CGImages are
  immutable once created, so the CFData must not change while CA still
  holds the image).
- Document context for the input method (attributedSubstring,
  replacementRange) once the engine exposes the focused field's text.

## Race/flake findings (lab)

* RESOLVED (TestEventQueueBounded now uses `newIdleQueue` and starts the
  forwarder only before `close`, and checks the length before slicing; the
  reproducer below still demonstrates the old assumption on purpose).
  **TestEventQueueBounded hangs the test binary** (seen once in
  `go test -race -count=10 -cpu 1,2,8 ./platform/darwin` on Linux: no
  failure, the binary sat idle until killed). Goroutine dump: the test
  goroutine panicked with a slice-bounds error at
  `q.items = q.items[:softQueueLimit]` (logic_test.go, "Moves beyond the
  soft limit" part) while holding `q.mu`; the deferred `q.close()` then
  blocks forever in `q.mu.Lock()` (queue.go `close`), and the forwarder
  sits in `run`'s select. Root cause: the test uses `newEventQueue(0)`,
  whose forwarder goroutine may take a batch out of `q.items` at any time
  (it is woken by the first push), so `len(q.items)` can be anything below
  hardQueueLimit, often < softQueueLimit. Suggested fix: build the queue
  with `newIdleQueue(0)` and start `go q.run()` only before the final
  `close`, and never index/slice `q.items` while holding `q.mu` without a
  length check (or unlock with defer) so a failure cannot turn into a
  deadlock. Deterministic reproducer: `platform/darwin/queue_race_test.go`
  (`BROWSER_RACE_REPRO=1 go test -run TestRaceEventQueueBoundedAssumption
  ./platform/darwin`).

## Capture (camera, microphone, screen; videoconferencing seat CAPTURE)

`Capture()` returns the `ptypes.CaptureBackend` that
`platform/capture_darwin.go` hands to package platform. Files (please add
them to the README table when the README is next edited):

| File | Build tag | Contents |
|---|---|---|
| `capture_portable.go` | none | FourCC and CoreVideo pixel-format tables, CMTime / ASBD / AudioObjectPropertyAddress / Block_literal layouts, AudioBufferList parsing, OSStatus / AVError / SCError / TCC mapping, device-id parsing, camera format choice, CVPixelBuffer plane bounds, screen geometry, ObjC type-encoding checks, the bounded audio ring |
| `capture_portable_test.go` | none | unit tests + `FuzzCaptureBufferList`, `FuzzCapturePlaneSpan`, `FuzzCaptureEncoding` |
| `capture_objc_darwin.go` | darwin | framework bindings, Objective-C blocks built in Go (`newBlock`, `awaitCompletion` with timeout), registries, notification observer, `CaptureBackend` (Devices, WatchDevices) |
| `capture_audio_darwin.go` | darwin | CoreAudio devices + listeners, AudioQueue input (`OpenAudioInput`) |
| `capture_avf_darwin.go` | darwin | AVFoundation cameras (`OpenCamera`), `videoSession` (shared VideoCapture life cycle), CVPixelBuffer -> RawFrame |
| `capture_sck_darwin.go` | darwin | ScreenCaptureKit sources, thumbnails, streams |
| `tcc_darwin.go` | darwin | `RequestOSCapturePermission`, TCC preflight, screen-recording permission |
| `capture_darwin_test.go` | darwin | `TestHeadlessCapture*` (see env switches in the file) |
| `capture_vpio_portable.go` | none | VoiceProcessingIO constants and layouts, lock-free SPSC rings (capture and voice output), lock-free callback registry, callback bodies, the voice output stream (`voiceOut`) and its downmix/resampler |
| `capture_vpio_darwin.go` | darwin | the VoiceProcessingIO AudioUnit (`openVPIO`, callbacks, watchdog, `OpenVoiceOutput`) |
| `capture_vpio_test.go` | none | ring/registry concurrency (-race), zero allocations in the real-time paths, AudioStream contract, layouts, constants, `FuzzVPIOConvert`, `FuzzVPIORenderList` |
| `capture_vpio_darwin_test.go` | darwin | `TestHeadlessCaptureVPIO*` (unit, flags, voice output, allocation window, fallback) |

Verified on macOS 26.7 x86_64 (the GUI VM), 2026-12-23:
- framework loading, blocks (copy/dispose helpers, registry cleanup),
  CMTime by value through objc_msgSend and as a C struct return;
- CoreAudio enumeration (virtual input + output, defaults, channels,
  nominal rate, UIDs); AudioQueue input at 48 kHz mono, 44.1 kHz stereo
  and 16 kHz on an explicit "coreaudio:<UID>" (rate conversion by the
  queue; 0.5 s of audio in ~0.5 s; Close unblocks Read; Done closes);
  output-only ids refused with ErrDeviceNotFound;
- TCC: over SSH an unbundled binary gets "denied" without a prompt ->
  ErrCaptureDenied (no hang, no crash); from Terminal.app the system
  prompts appear through `requestAccessForMediaType:completionHandler:`
  (the block path): Don't Allow -> ErrCaptureDenied, Allow -> nil;
  authorized with no camera -> ErrDeviceNotFound; screen recording via
  CGRequestScreenCaptureAccess (prompt) and preflight;
- ScreenCaptureKit (Terminal granted): Sources (display + windows, titles
  "App: title"), SCScreenshotManager thumbnails (orientation and colours
  checked in PNGs), display stream 1280x720 BGRA and window stream
  722x618 BGRA (frames checked), Close/Done; the captured app quitting ->
  `stream:didStopWithError:` -3815 -> ErrDeviceLost;
- the AVFoundation session path (AVCaptureVideoDataOutput, runtime-built
  delegate on its dispatch queue, CVPixelBuffer plane checks, teardown)
  through AVCaptureScreenInput (the VM has no camera): NV12 (biplanar),
  UYVY, YUY2 and BGRA frames validated, PTS-based capture times sane.

Not verified (and why):
- arm64 / Apple Silicon at runtime (only a rented Apple Silicon Mac has one, which
  needs the user's approval): cross-vetted only. Watch the 24-byte CMTime
  return (`sendCMTime`, x8 on arm64) and by-value argument
  (`setActiveVideoMinFrameDuration:`, passed by reference on arm64).
- A real camera (no camera in the VM): `AVCaptureDeviceInput`, the
  discovery session returning devices, format listing, `setActiveFormat:` /
  `setActiveVideoMinFrameDuration:` under `lockForConfiguration:`,
  AVCaptureDeviceWasConnected/Disconnected and SessionRuntimeError
  notifications, busy devices.
- Real microphone audio (the VM's virtual input records silence) and
  device removal while recording (IsRunning listener, device-list check),
  CoreAudio listeners actually firing (no device could be added in the VM).
- macOS 12.3-13 (SCScreenshotManager absent: CGWindowListCreateImage /
  CGDisplayCreateImage fallback), Continuity Camera.
- The `.app`-bundle preflight (`tccPreflight`: refuses when the bundle
  lacks the usage-description keys) was added after the VM session.

What a signed bundle needs (design decision D8): Info.plist
`NSCameraUsageDescription`, `NSMicrophoneUsageDescription` (and
`NSCameraUseContinuityCameraDeviceType` for Continuity Camera); with the
hardened runtime the entitlements `com.apple.security.device.camera` and
`com.apple.security.device.audio-input`. Screen recording needs no key;
a grant applies after the app restarts. Then run the `TestHeadlessCapture*`
tests from inside the bundle (or the browser) on a Mac with a camera.

Known gaps:
- A microphone opened as the default ("") stays on the device that was
  default at open time (it ends with ErrDeviceLost if that device goes);
  it does not follow later default changes.
- No loopback capture (ErrNoCapture; SCStream audio capture is the way).
- Camera hot-plug notifications need the main run loop (`RunMain`);
  CoreAudio's arrive on its own thread.
- SystemPicker is false: SCContentSharingPicker (macOS 14+) is not used.
- Thumbnail and Open fetch SCShareableContent each time (about 0.1 s).
- Camera frame rates listed are each range's maximum only (the backend
  sets the range's exact minFrameDuration so the setter cannot throw).

### VoiceProcessingIO (AudioCaptureConfig.Voice)

`OpenAudioInput` with `Voice` opens the microphone through the
`kAudioUnitSubType_VoiceProcessingIO` unit (Apple's AEC, noise suppressor
and AGC): EnableIO on input element 1 and output element 0,
`kAudioOutputUnitProperty_CurrentDevice` for a named device (element 1;
element 0 gets the default output, as Chromium does), mono float32 at the
requested rate on both buses, MaximumFramesPerSlice 4096, an input
callback that calls AudioUnitRender into a preallocated AudioBufferList in
C memory, a render callback on element 0, least "other audio" ducking
(macOS 14+, best effort). `Processing()` comes from reading back
`kAUVoiceIOProperty_BypassVoiceProcessing` (0 -> EchoCancelled and
NoiseSuppressed) and `kAUVoiceIOProperty_VoiceProcessingEnableAGC`
(GainControlled); rtc/audioproc then skips those stages. Any setup failure
(or a 5 s setup timeout) falls back to the AudioQueue path, logged once per
process (`vpioLastErr` keeps the last reason); the fallback reports no
processing and offers no voice output.

- Echo reference: VPIO cancels only what it renders on element 0. The
  stream implements `ptypes.VoiceOutputter`: `OpenVoiceOutput` returns a
  full `AudioStream` (blocking Write with backpressure, Writable,
  Position, Latency, Pause/Resume/Flush/Drain, Close, Done/Err, Config)
  that queues into its own ring; the render callback sums the rings of
  all open voice outputs (up to `maxVoiceOutputs` = 64 per capture,
  clipped to [-1, 1]; the first renders in place, the others through a
  preallocated scratch), silence on underrun or without any. Any
  rate/channel count is accepted: channels are averaged to mono (LFE left
  out), the rate converted linearly to the capture rate (stereo page
  media plays mono during a call). Past the limit OpenVoiceOutput gets
  ErrNoAudio. Each ends with ErrAudioLost when the capture closes or is
  lost. The queue
  grows to two of the unit's slices when those exceed TargetLatency.
  Playback through the normal AudioQueue output (`audio_darwin.go`) is not
  part of the reference.
- Real time: the callbacks only copy into/out of preallocated SPSC rings
  with atomic indices and update atomics; the stream is found through a
  lock-free registry (generation-tagged keys, teardown waits for callbacks
  to leave before freeing the C buffers). No lock, channel, allocation or
  blocking in our callback code (AllocsPerRun = 0, also on the VM).
- Device loss: a watchdog goroutine (250 ms, plus DeviceIsAlive and
  IsRunning listeners and device-list changes) ends the stream with
  ErrDeviceLost on 50 consecutive render errors, a dead or vanished input
  device, or a unit the system stopped. An interruption or route change
  the unit survives keeps the stream running. A slow reader loses the
  oldest audio (the buffer is drained to half on overflow).

Verified on the VM (macOS 26.7.3 x86_64, Apple Virtual Sound Device; run
over SSH with the TCC bypass, so the input is silence), 2026-12-23: the
unit opens on the default input at 48 kHz mono and 16 kHz stereo and on a
named "coreaudio:<UID>" at 44.1 kHz; Processing() all true (bypass 0, AGC
1); 0.5 s read in ~0.51 s; a voice output (48 kHz stereo, 20 ms) plays
0.5 s in ~0.51 s and Drain returns; a second voice output plays mixed
with it (2026-12-24; was refused before);
Close ends the voice output with ErrAudioLost, Read with ErrCaptureClosed,
Done closes; the forced fallback gives an AudioQueue stream with no flags.
The VM's device runs 4096-frame slices (85 ms: 117 input + 117 render
callbacks in 10 s).

Allocations: our callback bodies allocate nothing, but purego's callback
dispatch (`callbackWrap`: the `[]reflect.Value` argument slice and
`reflect.Value.Call`) costs about 3 allocations (~180 bytes) per callback
(measured with runtime.MemStats over 10 s: ~700 mallocs for 234 callbacks).
That is small garbage, but an allocation on CoreAudio's I/O thread can be
asked for GC assist work while a collection runs. A fix needs an
allocation-free purego callback path (upstream) or our own trampoline.

Echo on the VM (2026-12-24, WebRTC dogfood). On the VM host the guest's output
goes to PipeWire's null sink and its microphone records the sink's
monitor, so what the guest plays comes back on its microphone: a digital
echo path (0.3-0.5 dB loss, 180-430 ms delay, jittery). The TCC bypass
over SSH gives exact zeros, so it was run from Terminal.app with
microphone access granted (that grant stays in the VM).
- One voice output, fresh process: after a 0.5 s leak the echo falls to
  -105..-110 dBFS within about 2 s (about 85 dB below the -21.6 dBFS
  signal); 2 of 3 runs re-diverged for about 2 s mid-run.
- Bypass set at runtime: the raw echo comes back (works). Audio on a
  normal AudioQueue output is not cancelled (as designed).
- An AudioQueue output in the same process, open (even idle) or opened
  and closed earlier, stopped the cancellation completely (4/4), with the
  loopback delay jumping to about 340-430 ms. engine/rtcaudio.go
  therefore moves all of the process's playback onto voice outputs while
  a capture is open (mixed here).
- With that routing and voice-output mixing (engine scratch test: call
  speech mono 48 kHz plus page music stereo 44.1 kHz, no normal output
  ever opened in the process): 0 normal outputs during the call, the
  echo falls to -105..-115 dBFS after 1.5-4.5 s convergence (3 runs).
  A page stream that had played on a normal output before the call was
  moved (0 normal outputs open during the call) but the cancellation
  still did not engage (3/3): the earlier AudioQueue effect above.
- Double talk with the near end from another process (afplay, -14 dBFS
  through VPIO alone): near-end passes during the far end (about -8..-18
  dBFS, no half-duplex suppression seen), but after it the echo stayed
  uncancelled for the rest of the run (another process's output seems to
  have the same effect).
- Reading: VPIO's cancellation and our mixing work; whatever adds an
  output client (in or out of the process) breaks it on the VM, likely
  through the virtual device's latency growing past VPIO's delay window.
  Possibly a VM artefact.

PENDING (real hardware, owner asked 2026-12-24): rerun the echo checks on
a real Mac (Apple silicon and Intel if possible) with speakers and a
built-in or USB microphone: (1) a call through the engine (voice-output
mixing) with page media playing; (2) the same after page audio played on
a normal output before the call, and with another app playing sound
during the call; (3) double talk (a person talking while the far end
plays). The VM scratch tests are in the dogfood4-webrtc scratch
directory (zz_vpio_echo_test.go, zz_engine_echo_test.go); they measure
dBFS per 0.5 s block and keep no audio. If (2) fails on hardware, the
next step is a process-wide output on the VPIO unit at all times
(macOS only), not just during calls.

Not verified: real echo-cancellation quality in a room, device removal while running
(the watchdog and listeners: no device can be unplugged in the VM),
Bluetooth route changes and interruptions, Apple Silicon at runtime, the
TCC-granted path through VPIO (same code as the AudioQueue: TCC is checked
before either).

## VideoToolbox (platform/darwin/vt, HWCODEC seat 10)
- New sub-package `platform/darwin/vt` (purego bindings for VideoToolbox/CoreMedia/CoreVideo, own
  loader; no dependency on the GUI files). Adapter: media/codec/video/hw/vt. Verified on the macOS VM
  (macOS 26.7, Intel): decode/encode tests pass, JVT results in media/codec/video/hw/TODO.md. Apple
  Silicon untested.

## Logo (2026-12-23, logo agent; for the platform/darwin and cmd/mkapp owners)
- dockicon_darwin.go: `setDefaultDockIcon` (called once from
  becomeForegroundApp) sets the logo's macOS tile (brand.MacIcon(512)) as
  the Dock icon when the binary is not inside an .app bundle
  (dockicon.go `isBundledExecutable`); bundles keep their AppIcon.icns.
- cmd/browser/darwin: `PlaceholderIcon` (globe) became `AppIcon`, the
  icns built by internal/iconfile from brand.MacIconPNG (icp4/icp5,
  ic07–ic14); mkapp's -icon still overrides it.
- ui no longer calls SetIcon at all (window/Dock icon is always the
  logo; favicons stay in the tabs). Not verified on a Mac yet: check the Dock icon of a
  bare `go run ./cmd/browser` and of a mkapp bundle.

## Seatbelt (platform/darwin/seatbelt, media helper, 2026-12-24)
- New sub-package `platform/darwin/seatbelt`: purego binding of sandbox_init and
  sandbox_free_error (plus sandbox_check and a bootstrap_look_up probe) from libSystem, used
  only by platform/helper inside helper processes. No dependency on the GUI files.
