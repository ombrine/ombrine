# Native iOS app

Status: proposed, for
[issue 4](https://github.com/ombrine/ombrine/issues/4).

The iOS app is a small Swift shell with the Go browser linked in. It reuses
the [Android protocol](../../android/PROTOCOL.md) and phone interface.

## The cgo exception

iOS needs cgo. With `CGO_ENABLED=0`, Go stops with "ios/arm64 requires
external (cgo) linking", and an app can't start a separate Go program.

Only `cmd/browser/ios.go` may import `"C"`. It builds only for iOS and exports
`OmbrineStart`. A test rejects `import "C"` anywhere else. Other platforms keep
`CGO_ENABLED=0`.

## Shell and browser

- `ios/shell/` holds the Swift code for screen, touch, keyboard, clipboard, and
  Keychain. It mirrors the focused field's text for autocorrect.
- `platform/android` gets an iOS transport. The shell passes one end of a
  socket pair to `OmbrineStart`; the messages stay the same.
- `BUFFERS` carries the address of frames in Go's memory instead of a file
  descriptor. After a resize, Go frees old frames once the shell acknowledges
  a new one.
- iOS restores tabs at launch, like Android.

## Security

iOS builds never start helper processes, so the GPU and system video codecs
stay off. WebGL runs in software; H.264 and HEVC don't play.

A crash closes the app. A code-execution bug exposes every tab and the
profile, but the iOS sandbox protects other apps.

## First version

It covers browsing, tabs, bookmarks, and saved passwords, but not sound,
camera, microphone, notifications, or downloads to Files.

## Order of work

1. Separate the transport, with no change on Android.
2. Add `OmbrineStart`, the shell, a simulator test, and `ios/build.sh` (needs
   Xcode).
3. Add the clipboard, memory limits, and a mobile user agent.

## Tests

In the iOS 27.0 Simulator, a prototype:

- loaded five HTTPS sites and refused three bad certificates
- handled touch, typing, and autocorrect
- survived 30 rotations and 10 suspensions
- kept its profile and a Keychain value after a relaunch
- settled at 950 MB with five tabs, after a 1.4 GB peak

The simulator doesn't enforce iPhone memory limits. The changed packages pass
their Go tests on Linux. Not run: the Android app and a real iPhone.
