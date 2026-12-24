# platform/android — status and open items

Backend of the Android app (see android/README.md, android/PROTOCOL.md).
Owner: the Android port (android-lead).

## Done
- Wire protocol v1 (wire.go, messages.go), fuzzed (FuzzFramer, FuzzParse);
  fake-shell integration test (conn_test.go).
- Window: memfd double buffer with per-buffer damage, Scaler (dpi/160),
  ScreenInfoer, ColorSchemer, Fullscreener, Clipboard, TextInput +
  TextInputStater, TouchEventer, Backgrounder, FileDialoger (open: SAF fds
  copied to cache/uploads; save: not offered, ErrNoFileDialog).
- Gesture fallback (gesture.go): tap, long press, drag, fling, pinch.
- hostsvc services: Android Keystore protector, notifications, open file /
  URI, share.
- oom_score_adj mirrored from the shell (OOM_ADJ).
- Downloads: each completed download is published to MediaStore Downloads
  (REQ_DOWNLOAD with the finished file's fd; ui/mobile.go
  publishDownloads). Verified on the device: visible in the system Files
  app and the SAF picker.
- Soft keyboard: opens only for focus within 800 ms of a tap; closes on the
  Go/Search/Send/Done actions; the address bar is described as a URL field
  with the Go key and its text and selection (ui/mobile.go
  addrTextInputState).
- Page text fields described to the IME (engine/textinput.go,
  ui/textinput_page.go): kind, action key, text window, selection,
  composition; SELECT/REGION/DELETE and Next/Previous as TextEditEvents;
  focus during a user gesture opens the keyboard (TextInputGesture).
- contenteditable described with its text (engine/textinput_ce.go):
  Gboard suggestions, autocorrect and recomposition without duplicates.
  Long press in a field opens the keyboard (ui/touchsel.go). The file
  dialog's path field takes the keyboard (ui/phone_savefield.go); the
  find bar and bookmark editor take SELECT/REGION/DELETE (Gboard's
  Backspace and cursor drag) like the address bar (ui/phone_chrome.go).
  Verified on the device.
- File upload: `<input type=file>` → ACTION_OPEN_DOCUMENT → copied into
  cache/uploads. Verified on the device.
- Media service (2026-12-24, mediahelper): REQUEST 9/10 start and stop
  MediaService (MediaCodec) in the app's `:media` process; media.go checks
  the socket and the region (type and size) and hands them to
  platform/mediahelper through internal/androidenv (SetMediaStarter in
  openAt, which also fixes the video capabilities before any page loads).
  Hang/crash/panic injection (debuggable builds) verified on the emulator.
- Audio output (2026-12-24): platform.OpenAudio goes to the shell
  (hostsvc.Host.Audio; PulseAudio is never tried under the shell): one
  AudioTrack per stream over its own socket (REQUEST 11, audio.go,
  Audio.java), audio focus, becoming-noisy, background policy with a
  mediaPlayback foreground service (PlaybackService). Checked on the
  Pixel: YouTube with sound (focus held, track active, timestamp
  latency about 290 ms), a Web Audio tone kept playing in the background
  under the service, which stopped once the app was visible again.

## Open
- Audio: Web Audio and media elements open streams alike (no latency
  hint), so Web Audio gets the 100 ms default buffer, not a low-latency
  track. Cross-package need (engine, webapi): pass a TargetLatency of
  about 20-40 ms for real-time AudioContexts (latencyHint
  "interactive"), which selects PERFORMANCE_MODE_LOW_LATENCY here. Also:
  a pause the system imposes (focus lost for good, headphones unplugged)
  is not reported to the page, which keeps showing "playing" until the
  user pauses and plays again (needs an event the media pipeline turns
  into the element's pause). Microphone capture still tries PulseAudio
  under the shell (capture_unix.go); an AudioRecord path is not written.
  The two new shell strings (channel_playback, playback_title) are in
  English only.
- Downloads keep the browser's own copy in filesDir/Downloads besides the
  published one, which doubles the storage they use. Options: drop the
  private copy after publishing and have the downloads list open the
  content URI (needs a download.Manager hook to rewrite an item's path or
  URI), or let download/ write straight into a MediaStore fd. Also: the
  Save as dialog (REQ_CREATE is ready in the shell, but SaveFileDialog
  returns ErrNoFileDialog because download/ renames "<name>.crdownload",
  which an fd cannot do).
- Vsync: frames are paced by buffer ACKs only. A Choreographer tick would
  let rAF and animations follow the display and stop when idle.
- Shell copy: a full 1080x2190 frame costs ~6 ms in Presenter.draw (the
  buffer wait is 0.2-0.5 ms), measured on a Pixel 10a. For small damage
  (caret, typing, animations), copy only the damaged rows: keep
  per-buffer damage keyed by HardwareBuffer.getId() (API 31+; full copy
  below), as the Go side does for its two buffers.
- Zero-copy present: let ui draw straight into the shared buffer (an optional
  back-buffer provider interface), which saves one full-frame copy.
- Mouse on Chromebooks: hover is passed through; the right button, the
  wheel (ACTION_SCROLL) and pointer icons are not yet.
- Accessibility (TalkBack) over the a11y Hub: after M1.
- Media service open items (mediahelper): no MediaCodec encoder yet (no
  H.264 encode on Android); 8-bit 4:2:0 only;
  frames are copied out of MediaCodec's Image into packed I420 (no
  Surface/HardwareBuffer path); on the emulator the goldfish c2 decoders
  fail (SELinux denies the vendor codec domain the app's memfd buffer
  pool) and the system software decoder takes over.
- (profile safety, 2026-12-24; dogfood RE5572 Critical 2) Relaunch
  after an ANR/kill: the new process now waits up to 10 s for the old
  one's profile lock (cmd/browser profileLockWait) and, if it is still
  held, opens a private session with a warning instead of a silent
  temporary profile. The shell (android/shell Shell.java) should also
  wait for the previous libombrine.so child to exit before starting a
  new one, and show its error UI (Retry / temporary session) when the
  browser reports the profile in use (log line "in use by another
  browser instance", or a status the protocol can carry).
