# Ombrine for iOS

The iOS app embeds the Go browser as a static `c-archive` library
(`libombrine.a`) linked into a small Swift UIKit shell (`ios/shell/`).
It reuses the shell/browser protocol from [android/PROTOCOL.md](../android/PROTOCOL.md)
over an in-process Unix `socketpair`, with mmap-backed frame buffers
passed by address instead of file descriptors.

For installing and self-signing the unsigned `.ipa` on an iPhone or iPad
(AltStore, SideStore, Sideloadly, or Xcode), see [docs/ios-install.md](../docs/ios-install.md).

## Platform target and distribution

- **Bundle identifier:** `org.ombrine.browser`
- **Devices:** iPhone and iPad (`TARGETED_DEVICE_FAMILY = 1,2`)
- **Minimum iOS version:** **iOS 15.0** — the lowest deployment target
  recommended by Xcode without bundling Swift compatibility stub dylibs,
  covering every `arm64` device from iPhone 6s / iPad Air 2 onward while
  providing `os_proc_available_memory()` (iOS 13), `UISceneDelegate` (iOS 13),
  `CryptoKit` (iOS 13), `UIKeyboardHIDUsage` (iOS 13.4), and `UTType` (iOS 14).
- **Distribution:** each release publishes an **unsigned** `arm64` `.ipa`
  (`CODE_SIGNING_ALLOWED=NO`, no signing identities or secrets in the repo).

## Architecture

```
 ┌────────── Swift UIKit shell (ios/shell/) ──────────┐   socketpair   ┌──── Go browser (libombrine.a) ────┐
 │ AppDelegate / SceneDelegate (lifecycle, memory)    │◄──────────────►│ cmd/browser/ios.go (OmbrineStart) │
 │ BrowserViewController (safe areas, IME, pickers)   │  PROTOCOL.md   │ platform/android (iOS transport), │
 │ BrowserView (CALayer, touch, edge-back, UITextInput│                │ ui, engine, netload...            │
 │ Presenter (CGImage/CALayer) ◄── mmap RGBA frames ──┼────────────────┤ Present() (MAP_PRIVATE|MAP_ANON)  │
 └────────────────────────────────────────────────────┘                └───────────────────────────────────┘
```

- **Zero-copy presentation (`Presenter.swift`):** Go allocates frame buffers
  outside the Go heap (`mmap`) and sends their addresses in `BUFFERS`. On
  steady-state frames (`nbuf >= 2`), `Presenter` wraps the buffer directly in
  a `CGDataProvider`/`CGImage` assigned to `CALayer.contents` and ACKs the
  previously displayed buffer after `CATransaction.flush()`. On the first frame
  after launch/resize (or backgrounding), it snapshots the image and ACKs
  immediately so Go can unmap old generations promptly.
- **Input (`BrowserView.swift`, `TextState.swift`, `KeyMap.swift`):**
  multi-touch mapped to `TOUCH`, left-edge screen swipe mapped to `BACK`,
  hardware keyboard HID usages mapped to `KEY`, and soft keyboard via
  `UITextInput`/`UIKeyInput`/`UITextInputTraits` with a local UTF-16 mirror
  for autocorrect, IME composition, and emoji.
- **Platform services (`Shell.swift`, `KeychainVault.swift`):** clipboard
  (`UIPasteboard`), password-vault key wrapping (AES-256-GCM under a random
  256-bit key stored in the iOS Keychain), `NWPathMonitor` network change
  hints, locale updates, `UIDocumentPickerViewController` file upload,
  `UIActivityViewController` share sheet, and privacy curtain on `SECURE`.
- **Memory & lifecycle:** passes `os_proc_available_memory()` minus headroom
  (or a capped mobile fallback in the Simulator) via `OmbrineStart` and
  `OmbrineSetMemLimit`; forwards `applicationDidReceiveMemoryWarning` to
  `OmbrineMemoryWarning()`; wraps background suspension in
  `beginBackgroundTask` so Go can flush the profile.

## Building

Requires macOS with Xcode (and Go 1.27+ for the full Go browser).

```sh
# Build both the unsigned device .ipa (ios/arm64) and the simulator .app
ios/build.sh

# Build only the unsigned device .ipa
TARGETS=device ios/build.sh

# Build only the simulator .app
TARGETS=sim ios/build.sh

# Build the Swift shell against the C protocol stub (ios/stub/ombrine_stub.c)
STUB=1 ios/build.sh
```

Outputs are written under `ios/out/` (git-ignored):

- `ios/out/Ombrine-unsigned.ipa` — unsigned `arm64` `.ipa` (`Payload/Ombrine.app`)
- `ios/out/build/iphonesimulator/Ombrine.app` — iOS Simulator app bundle

Key environment variables: `TARGETS` (`"device sim"`), `STUB` (`0` or `1`),
`MIN_IOS` (`15.0`), `SIM_ARCH` (defaults to `uname -m`), `CONFIGURATION`
(`Release` or `Debug`), `OUT`, `VERSION_NAME`, `VERSION_CODE`, `GO`,
`SOURCE_DATE_EPOCH`.

## Testing

### Swift unit tests (macOS host)

```sh
swiftc -parse-as-library -o ios/out/shell_tests \
  ios/shell/Sources/Wire.swift \
  ios/shell/Sources/TextState.swift \
  ios/shell/Sources/KeychainVault.swift \
  ios/shell/Sources/KeyMap.swift \
  ios/shell/Sources/Presenter.swift \
  ios/shell/Tests/ShellTests.swift
./ios/out/shell_tests
```

### iOS Simulator end-to-end test

```sh
TARGETS=sim ios/build.sh
ios/test_sim.sh
```

For stub builds, pass `EXPECT_STUB=1 ios/test_sim.sh` to also verify the RGBA
color-channel calibration swatches and stub status counters.
