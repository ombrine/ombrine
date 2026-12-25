# Ombrine for Android

The Android app runs the same pure-Go browser as the desktop builds. It
needs no cgo, no NDK and no JNI. One APK (`org.ombrine.browser`, minSdk
29, ABIs arm64-v8a and x86_64) holds two pieces:

```
 ┌────────── app process (Java) ──────────┐      ┌─────── child process (Go) ───────┐
 │ android/shell: MainActivity, GoView,    │ Unix │ cmd/browser = libombrine.so       │
 │ Presenter (ImageWriter), Shell          │◄────►│ platform/android (Window, IME,    │
 │ (supervisor, Keystore, SAF, clipboard,  │socket│ services), ui, engine, netload…   │
 │ notifications, intents, network)        │      │                                   │
 │         ▲ memcpy ◄── memfd shared frames ◄──────┤ Present()                         │
 └─────────┼───────────────────────────────┘      └───────────────────────────────────┘
       SurfaceFlinger
```

- The **shell** (`android/shell/`, about 2,000 lines of Java 8, no
  libraries) is the Activity. It starts the browser with `ProcessBuilder`
  from `nativeLibraryDir`, the only place an app may execute a file
  from, and restarts it after a crash. It passes the browser's frames
  to the screen with one copy into an `ImageWriter` image, and forwards
  touch, keys, soft-keyboard input, lifecycle, Back and incoming links.
  It also serves the Android APIs that only Java can reach: clipboard,
  Storage Access Framework, MediaStore, Keystore, notifications, sharing,
  and the network's DNS servers.
- The **browser** is `cmd/browser`, unchanged. `platform.Open` picks the
  `platform/android` backend when `$OMBRINE_ANDROID_SOCK` is set. Android
  differences elsewhere in the tree go through
  `internal/androidenv` (DNS, memory class, locales, time zone), not
  through `runtime.GOOS`, because the x86_64 build is a `GOOS=linux`
  binary.
- The Go browser never executes anything itself; the rule against
  `os/exec` holds.

The protocol between them is specified in [PROTOCOL.md](PROTOCOL.md).
How to build and sign is in [docs/building.md](../docs/building.md#android).
How to install is in [docs/getting-started.md](../docs/getting-started.md#android).

## Files

| path | what |
|---|---|
| `build.sh` | builds the APK with the SDK's command-line tools (no Gradle) |
| `PROTOCOL.md` | the shell ↔ browser protocol, version 1 |
| `shell/AndroidManifest.xml` | package, permissions (INTERNET, ACCESS_NETWORK_STATE, POST_NOTIFICATIONS, CAMERA and RECORD_AUDIO requested at runtime only on use after Ombrine's own prompt, FOREGROUND_SERVICE and FOREGROUND_SERVICE_MEDIA_PLAYBACK for background media playback), intent filters (launcher, http/https VIEW for the default-browser role, SEND text, WEB_SEARCH) |
| `shell/src/org/ombrine/browser/Wire.java` | framing and payload codec (mirror of `platform/android/wire.go`) |
| `.../Shell.java` | process-wide part: browser process supervision, socket, requests (clipboard, Keystore, SAF, MediaStore, notifications, share, open), network and locale changes |
| `.../MainActivity.java` | the Activity: insets, theme, configuration, lifecycle, intents, pickers, fullscreen, error screen |
| `.../GoView.java` | the SurfaceView: touch, keys, InputConnection |
| `.../Presenter.java` | maps the shared frame buffers and copies frames to the Surface |
| `.../TextState.java` | the focused editable (keyboard type, action, text around the caret) |
| `.../FilesProvider.java` | read-only content provider for files handed to other apps |
| `.../Shares.java` | one fresh directory and URI per file handed to other apps; expiry and revocation (host test: `android/shell/test`, run with `javac` and `java` as its comment says) |
| `.../NotifyReceiver.java` | notification dismissals |
| `.../Audio.java` | audio output: one AudioTrack per browser stream, audio focus, headphones unplugged, background policy |
| `.../Capture.java`, `.../CaptureProto.java` | microphone (`AudioRecord`) and camera (`Camera2`) capture for `getUserMedia`, runtime permission prompts on use, released immediately on stop or background (host test: `CaptureProtoTest`) |
| `.../PlaybackService.java` | mediaPlayback foreground service while a page plays sound in the background |
| `.../VideoLayers.java`, `.../VideoLayerSpec.java` | hardware video layers: VIDEO_LAYERS (117) parsed and bounded (at most 4 layers, clamped rectangles), one SurfaceView per layer behind GoView, its Surface handed to `:media` (MediaLink, MediaService) so MediaCodec decodes into it; `dumpsys activity org.ombrine.browser ombrine-video` shows them (host test: `VideoLayerProtoTest`) |

## Status (milestone M1: browse, type, tabs, bookmarks, downloads)

Done and checked on a Pixel 10a (Android 17, arm64) and on API 29 and
API 37 x86_64 emulators:

- the protocol, `platform/android`, its fuzzed decoder, and a fake-shell
  integration test;
- the production shell:
  - presentation and input;
  - IME commit and compose;
  - insets (bars, cutout, keyboard), rotation and dark mode;
  - lifecycle, with the session saved on stop;
  - Back (closes popups, leaves fullscreen and the address bar, goes back
    in history, else sends the app to the background);
  - VIEW and SEND intents;
  - crash restart with a crash report in `filesDir/crash/last.txt`;
  - `oom_score_adj` mirroring;
  - downloads published to the shared Downloads folder (MediaStore), and
    file upload through the system picker;
  - the soft keyboard: opens on a tap, closes after Go, and uses a URL
    layout with the Go key for the address bar;
- the Gradle-free build with a reproducible unsigned APK;
- Android support in the Go tree:
  - DNS from the shell (Private DNS strict over DNS-over-TLS) and the
    Conscrypt CA store;
  - fonts from `fonts.xml`, and `file://` under the app sandbox;
  - memory budgets by RAM class, and tab discarding on `onTrimMemory`;
  - the session always restored, since the system kills apps routinely;
- touch: Touch and Pointer Events in pages, touch-action, tap, long press
  (context menu and a haptic tick), fling, and pinch and double-tap zoom;
- the mobile viewport: `<meta name="viewport">`, the 980 px default
  layout, `visualViewport`, Chrome for Android's user agent and client
  hints, and a Desktop site toggle;
- the phone UI: a 56 dp toolbar, tab switcher, bottom-sheet menus, and
  history, bookmarks and downloads at phone width.

Milestone M2 (fixes from dogfooding on emulators), also done:

- page fields described to the keyboard (layout from type and inputmode,
  action key from enterkeyhint or Chrome's rules, surrounding text,
  selection, Next/Previous between fields), and the focused field
  scrolled above the keyboard;
- touch text selection: long press selects a word, with handles and a
  Copy / Select all / Share / Web search toolbar (Cut / Paste in fields);
- touch form controls: bottom sheets for `<select>` and the date, time
  and color inputs, draggable range sliders, overlay scroll indicators;
- phone chrome: find bar, Back closes the topmost sheet or dialog first,
  host-only address bar, Close all tabs, a Wait / Stop bar for hung pages,
  a full-width Assistant sheet;
- keyboard: contenteditable gives the keyboard its text, long press in
  a field opens the keyboard, the file dialog's path field takes it;
- "no app can open this file" when opening a download, restart after the
  app was killed without sharing the profile, and start-up downloads that
  survive the first network report;
- sound: an AudioTrack per page stream, with audio focus (calls pause,
  other apps duck it), pause when headphones are unplugged, and
  background playback under a media notification.
- hardware video layers: YouTube at 30 fps with no dropped frames; the
  layers go away on Home, in the tab switcher (whose card shows the video
  area black) and when the tab closes. Videos in iframes stay in
  software, and a fast fling can move the video one frame behind the page.
- private tabs inside the single window: shared in-memory private profile
  dropped when the last private tab closes, nothing written to disk,
  `FLAG_SECURE` while private content is on screen, no switcher thumbnails;
- microphone (`AudioRecord`) and camera (`Camera2`) capture for
  `getUserMedia`: runtime permissions requested only on use after Ombrine's
  own prompt, hardware released immediately on track stop, tab close or
  background.

Open (`platform/android/TODO.md`, `ui/TODO.md`, `engine/TODO.md`):

- pull to refresh; text-selection insertion handle and edge auto-scroll;
- frame-production speed and memory per tab;
- pinch zoom checked on a device (adb cannot send multi-touch).

Real-device numbers (Pixel 10a, Android 17):

- start-up:
  - Activity displayed in about 90 ms;
  - browser socket 45 ms after exec;
  - first frame about 100 ms after exec;
- drag scroll on a Wikipedia article: 41-46 fps, 25 ms from input to
  frame;
- `oom_score_adj` 0/0 in the foreground and 700/700 in the background;
- APK size about 30 MB per ABI; the release APK carries arm64-v8a and x86_64 (for Chromebooks and the emulator), about 61 MB.

Debugging: `adb shell dumpsys activity org.ombrine.browser/.MainActivity
ombrine-mem` prints the browser's memory counters, and `ombrine-heap` a
pprof heap profile in base64. Only adb and the system can run these. The
log is `adb logcat -s ombrine ombrine-go`.

## Known limits and risks

- **Phantom processes.** Android 12+ tracks the browser as a "phantom
  process" of the app: `dumpsys activity processes` lists it as a
  `PhantomProcessRecord`. Too many phantoms system-wide (32), or heavy CPU
  use in the background, can get it killed. The shell then restarts it and
  the session is restored.
- **One sandbox.** Both processes run in the same app sandbox, as in any
  single-process browser. There is no per-site renderer isolation on
  Android yet.
- **Storage.** With `extractNativeLibs`, the browser is stored twice: once
  compressed in the APK (about 30 MB for the device's ABI) and once unpacked (about 60 MB).
- **arm64 testing.** arm64 builds can only be tested on real devices.
