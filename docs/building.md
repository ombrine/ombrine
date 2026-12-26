# Building Ombrine

Ombrine is a single Go program. You need the Go toolchain and nothing
else: no C compiler, no system libraries and no other build tools. You
can build for every supported system from any one of them.

For the rules a change must follow, see
[CONTRIBUTING.md](../CONTRIBUTING.md). To run the tests, see
[testing.md](testing.md). For release builds and the checksum file, see
[releasing.md](releasing.md).

## What you need

- **Go 1.27.5 or later.** `go.mod` asks for `go 1.27.5`. With an older Go
  (1.21 or later), the `go` command downloads the right toolchain by
  itself unless you set `GOTOOLCHAIN=local`.
- **Internet access once,** to download four modules: `golang.org/x/image`,
  `golang.org/x/net`, `golang.org/x/text` and `github.com/ebitengine/purego`.
  After `go mod download`, builds work offline.
- **`CGO_ENABLED=0`.** Desktop, Android and WebAssembly builds never use
  cgo (the sole cgo exception in the repository is `cmd/browser/ios.go`
  for the iOS app, below). Set it once for your shell or your Go
  environment:

  ```sh
  export CGO_ENABLED=0          # this shell
  go env -w CGO_ENABLED=0       # or: every go command, for your user
  ```

  The commands below assume it is set. (On Linux with a C compiler
  installed, Go enables cgo by default. The build still works, but it is
  not the configuration we test or ship.)

Nothing else is needed at build time, on any system.

## Get the source

```sh
git clone https://github.com/ombrine/ombrine.git
cd ombrine
```

The Go module is called `browser` (so imports read `browser/netload`), and
the main package is `cmd/browser`. If you only want to run Ombrine,
download a ready-made build from
[GitHub Releases](https://github.com/ombrine/ombrine/releases) instead.

## Build for your own system

From the repository root:

```sh
go build -o ombrine ./cmd/browser          # Linux, macOS
go build -o ombrine.exe ./cmd/browser      # Windows
./ombrine
```

The main package is `cmd/browser`, so a plain `go build ./cmd/browser`
writes a file called `browser`. Use `-o` to give it the product name, as
the release archives do.

To check that everything compiles, as the project requires before every
change:

```sh
go build ./... && go vet ./...
```

## Linux: static or dynamic

The default Linux build for **amd64 and arm64** supports hardware video
through VA-API: H.264 decoding and encoding, and VP9 (profiles 0 and 2)
and AV1 (main profile) decoding where the GPU has them, with the built-in
software decoders taking over if the GPU fails. It loads the system's libva
at run time with purego, which makes the binary **dynamically linked**
against glibc:

```console
$ go build -o ombrine ./cmd/browser && file ombrine
ombrine: ELF 64-bit LSB executable, x86-64, ..., dynamically linked, interpreter /lib64/ld-linux-x86-64.so.2, ...
```

- At run time it needs only glibc (`libc.so.6`, `libdl`, `libpthread`).
  libva (`libva.so.2`, `libva-drm.so.2`) is optional: without it, or
  without a GPU that supports VA-API, Ombrine falls back to its built-in
  software decoders. Those cover VP8, VP9 and AV1, but not H.264.
- You don't need libva or its headers to build.

The GPU helper (GPU WebGL) also loads system libraries (libEGL and
libGLESv2) with purego, so it keeps the binary dynamically linked too.
For a **fully static** binary, which also runs on musl systems such as
Alpine, add both the `novaapi` and `nogpu` build tags:

```console
$ go build -tags "novaapi nogpu" -o ombrine ./cmd/browser && file ombrine
ombrine: ELF 64-bit LSB executable, x86-64, ..., statically linked, ...
```

`-tags novaapi` alone is not enough: the result is still dynamically
linked. The static build has no VA-API and, because `nogpu` also leaves
out the sandboxed helpers, no media helper and no GPU helper. So it uses
no hardware or OS video codec at all (on PCs it can't play or send
H.264, which some video calls need; V4L2 codecs on ARM boards are not
used either), and WebGL always uses the software renderer. Linux
architectures other than amd64 and arm64 have no media helper either.
Its about:version page shows the build tags `nogpu novaapi` and reports
the variant `novaapi`, which names the matching release archive.

Other Linux architectures (386, arm, riscv64, ...) have no VA-API backend
and are always static.

There are no other build-time dependencies on Linux. The X11, Wayland,
PulseAudio/PipeWire, D-Bus and AT-SPI clients are all written in Go and
talk to their servers over sockets.

## Cross-compiling

Set `GOOS` and `GOARCH`. No cross toolchain is needed:

```sh
GOOS=windows GOARCH=amd64 go build -o ombrine.exe ./cmd/browser
GOOS=windows GOARCH=arm64 go build -o ombrine-arm64.exe ./cmd/browser
GOOS=darwin  GOARCH=arm64 go build -o ombrine-darwin-arm64 ./cmd/browser
GOOS=darwin  GOARCH=amd64 go build -o ombrine-darwin-amd64 ./cmd/browser
GOOS=linux   GOARCH=arm64 go build -o ombrine-linux-arm64 ./cmd/browser
```

All of these build on any host. On macOS, run the browser as an app
bundle so the system shows its name, icon and permission prompts; see
[macOS](#macos) below.

To check that the whole tree compiles for another system:

```sh
GOOS=windows go build ./...
GOOS=darwin go build ./...
```

Supported desktop targets are Linux (X11 and Wayland), Windows 10 and
later, and macOS 12 and later. The tree also compiles for `linux/386`,
`linux/arm`, `linux/riscv64`, `windows/386`, `freebsd/amd64` and
`openbsd/amd64`, but those builds are not tested.

### Windows

- The executable's icon comes from the resource files
  `cmd/browser/rsrc_windows_{386,amd64,arm64}.syso`, which the Go linker
  picks up by itself. You don't need a resource compiler.
- Go builds console programs by default. When you start Ombrine from
  Explorer or the Start menu, it closes the console window that Windows
  opens for it. When you start it from a terminal, it keeps the console,
  so `-text`, `-dump` and log output work. (`BROWSER_WIN_KEEP_CONSOLE=1`
  always keeps it.) You can link a GUI-subsystem binary with
  `-ldflags=-H=windowsgui`, but then a terminal gets no output from it.
- To list the icons in a built executable:

  ```sh
  go run ./cmd/mkicons -check ombrine.exe
  ```

### macOS

The macOS backend calls the system frameworks (AppKit, CoreGraphics,
VideoToolbox, ...) through purego, without cgo, so you can build on a Mac
or cross-compile from Linux or Windows.

A bare binary runs, but run Ombrine as an app bundle: only then does
macOS show its name and icon, ask for camera, microphone and screen
recording permission, and deliver notifications. `cmd/mkapp` builds the
bundle on any system. Given one binary per architecture, it makes a
universal binary:

```sh
GOOS=darwin GOARCH=arm64 go build -trimpath -o ombrine-arm64 ./cmd/browser
GOOS=darwin GOARCH=amd64 go build -trimpath -o ombrine-amd64 ./cmd/browser
go run ./cmd/mkapp -o Ombrine.app -version 0.1.0 ombrine-arm64 ombrine-amd64
```

The bundle gets `Contents/Info.plist`, the universal binary in
`Contents/MacOS/Ombrine` and `Contents/Resources/AppIcon.icns`, made from
the logo (`-icon file.icns` overrides it). The output must not exist yet.

- `-build` sets the build number (CFBundleVersion); it defaults to the
  version.
- `-resource FILE` adds a file to `Contents/Resources` (repeat it for
  several files, such as `LICENSE` and `THIRD_PARTY_NOTICES.md`).
- `-zip ombrine-0.1.0-macos.zip` writes the bundle as a zip archive
  instead of a folder, which is how releases ship it. `-mtime` sets the
  time stored in the zip (RFC 3339; default `$SOURCE_DATE_EPOCH`, else
  1980-01-01), so the archive is reproducible.

The bundle is not signed. On a Mac, give it an ad-hoc signature:

```sh
codesign --force --deep -s - Ombrine.app
```

Release builds aren't signed with an Apple Developer ID or notarized, by
project decision (see [releasing.md](releasing.md#what-is-not-covered-yet)).

## Icons and the Linux desktop entry

The logo lives in `internal/brand/assets/` and is embedded in the binary.
Window icons are set at run time, so a normal build needs no icon step.
`cmd/mkicons` writes the files that live outside the binary:

```sh
go run ./cmd/mkicons -syso cmd/browser                         # regenerate the Windows .syso files after a logo change
go run ./cmd/mkicons -xdg ~/.local/share -exec "$HOME/bin/ombrine"   # Linux desktop entry and icons, one user
go run ./cmd/mkicons -xdg pkgroot/usr/share -exec /usr/bin/ombrine   # the same, into a package staging root
go run ./cmd/mkicons -ico Ombrine.ico -icns Ombrine.icns       # stand-alone icon files for installers
```

`-xdg` writes `applications/org.ombrine.Ombrine.desktop` and the hicolor
icons from 16 to 512 px plus `scalable`. GNOME and most wlroots
compositors use this entry to find the window icon on Wayland. Details
are in [releasing.md](releasing.md#icons).

## Android

The Android app is two pieces in one APK:

- the Go browser (`cmd/browser`), built once per ABI and shipped as
  `lib/<abi>/libombrine.so`;
- a small Java shell (`android/shell/`, about 2,000 lines of Java 8, with
  no libraries) that shows its frames and passes input and system services
  to it.

How the two talk is described in
[android/README.md](../android/README.md) and
[android/PROTOCOL.md](../android/PROTOCOL.md). There is no Gradle, Maven,
AndroidX or Kotlin. `android/build.sh` drives the SDK's command-line tools
directly.

You need:

- Go (the version in `go.mod`), `zip`, and a JDK 17 or later (only `javac`
  and `keytool` are used);
- an Android SDK with exactly these packages, which the script checks for:
  - `build-tools;37.0.0` (`aapt2`, `d8`, `zipalign`, `apksigner`);
  - `platforms;android-37.0` (`android.jar`, used for compiling only).

  Install them with the SDK's `sdkmanager`:

  ```sh
  sdkmanager "build-tools;37.0.0" "platforms;android-37.0"
  ```

  These tools run at build time only. Nothing of them ships in the APK
  except the dex of our own Java code.

Build:

```sh
ANDROID_SDK=$HOME/Android/Sdk android/build.sh
adb install -r android/out/ombrine.apk
```

The script does this:

1. Builds the browser for `arm64-v8a` (`GOOS=android GOARCH=arm64`, the
   default PIE mode; `-buildmode=exe` hits a Go linker bug on
   android/arm64) and for `x86_64`, with `CGO_ENABLED=0 -trimpath`. The
   x86_64 build is a static `GOOS=linux GOARCH=amd64` binary, for
   emulators and Chromebooks: android/amd64 needs cgo, while a static Linux
   binary runs fine in the app sandbox. It is built with `-tags "novaapi
   nogpu"`, which leave out the purego backends (VA-API and the GPU
   helper): they would need the glibc dynamic loader, which Android lacks.
   The android/arm64 build needs no tags, since those backends exclude
   `android`.
2. Compiles the shell with `javac -source 8 -target 8` against
   `android.jar`, and dexes it with `d8 --min-api 29`.
3. Links the manifest and the launcher icon (from `internal/brand/assets`)
   with `aapt2`.
4. Adds `classes.dex` and `lib/`, sorted and with fixed timestamps, then
   runs `zipalign -p 4`. The manifest sets `extractNativeLibs="true"`:
   Android must unpack the browser into `nativeLibraryDir`, the only place
   an app may execute a file from.
5. Signs with `apksigner` (APK Signature Scheme v2 and v3; there is no v1,
   since minSdk is 29).

Variables: `ABIS` (default `"arm64-v8a x86_64"`; set one ABI for faster
test builds), `OUT` (default `android/out`, which git ignores; each run
overwrites the same staging directories there and packages only the files
it wrote),
`VERSION_NAME`, `VERSION_CODE`, `BUILD_TOOLS`, `PLATFORM`, and the
signing variables below.

### Signing

Ombrine is not on the Play Store: users sideload the APK (see
[getting started](getting-started.md#android)). Android only accepts an
update signed with the same key as the installed app, so that key must
never change once releases are published.

- **Development builds.** Without `KEYSTORE`, the script creates a
  development key in `~/.config/ombrine/android-dev.p12` (EC P-256,
  password `ombrine-dev`) and signs with it. Never publish an APK signed
  with it.
- **Releases.** Sign with the project's release keystore, the same one
  for every published APK. The script never creates it: the owner makes
  it once ([releasing.md](releasing.md#creating-the-release-keystore-once)
  shows how, and how releases sign on the owner's machine only). To sign
  directly with this script:

  ```sh
  ANDROID_SDK=... KEYSTORE=/secure/ombrine-release.p12 KS_ALIAS=ombrine \
    KS_PASS=env:OMBRINE_KS_PASS VERSION_NAME=1.2.0 VERSION_CODE=120 \
    android/build.sh
  ```

  `KS_PASS` takes any `apksigner` password spec (`env:VAR`,
  `file:PATH`, `stdin`). Publish the SHA-256 fingerprint of the signing
  certificate (`apksigner verify --print-certs`) next to the download, so
  users can check it. This key is separate from the release's
  `SHA256SUMS`, which is not signed (see [releasing.md](releasing.md)).

### Reproducibility

Go builds with `-trimpath -buildvcs=false -buildid=` and a pinned
toolchain are reproducible, and `d8` and `aapt2` are deterministic. The
zip entries are sorted and stamped with `SOURCE_DATE_EPOCH` (by default,
the last commit's time). So the unsigned, aligned APK
(`android/out/ombrine-unsigned.apk`, whose SHA-256 the script prints)
comes out the same from the same sources and tools. The signature itself
is not reproducible, because ECDSA signatures are randomized. Copying the
signature onto an independent build (as F-Droid's `apksigcopier` does)
gives a byte-identical signed APK.

### Testing

- Emulators: use x86_64 system images (API 29 and the current API), and
  install the two-ABI APK. The x86_64 build is the one that runs there.
- Phones: arm64 builds cannot run on x86 emulators, because the
  emulator's ARM translation crashes Go binaries in
  `runtime.vdsoFindVersion`. Test them on a device.
- Logs: `adb logcat -s ombrine ombrine-go` shows the shell's log and the
  browser's stderr. The shell logs the frame rate and input-to-frame
  latency every 5 s while frames are drawn, and the time to the first
  frame at start.

## iOS

The iOS app embeds the Go browser as a static C archive (`libombrine.a`)
linked into a small Swift UIKit shell (`ios/shell/`, zero third-party
dependencies). The two talk over an in-process Unix `socketpair` using
the protocol of [android/PROTOCOL.md](../android/PROTOCOL.md), with
off-heap `mmap` frame buffers passed by address instead of file
descriptors.

Unlike desktop and Android builds, `GOOS=ios` requires cgo: Go cannot
link for iOS without external linking, and iOS apps cannot spawn a
separate Go executable. `cmd/browser/ios.go` (`//go:build ios`) is the
sole file in the repository that imports `"C"`, exporting only
`OmbrineStart`, `OmbrineMemoryWarning` and `OmbrineSetMemLimit`. All
other platforms remain `CGO_ENABLED=0`.

You need:

- a Mac running macOS with **Xcode** (no signing identity or paid
  developer account is needed to build the unsigned `.ipa` or run in the
  Simulator; minimum deployment target is iOS 15.0);
- Go (the version in `go.mod`) and `python3` (for deterministic `.ipa`
  zip packaging).

Build:

```sh
ios/build.sh                    # unsigned device .ipa (arm64) + simulator .app
TARGETS=device ios/build.sh     # unsigned device .ipa only
TARGETS=sim ios/build.sh        # simulator .app only
```

`ios/build.sh` compiles `libombrine.a` + `libombrine.h` with
`CGO_ENABLED=1 GOOS=ios go build -buildmode=c-archive` (using Xcode's
`clang` wrapper for the target SDK), builds `Ombrine.app` from
`ios/Ombrine.xcodeproj` with `xcodebuild` and `CODE_SIGNING_ALLOWED=NO`,
and packs `Payload/Ombrine.app` with sorted entries and
`SOURCE_DATE_EPOCH` timestamps into `ios/out/Ombrine-unsigned.ipa` (plus
`ios/out/build/iphonesimulator/Ombrine.app` for the Simulator).

Variables: `TARGETS` (`"device sim"`), `STUB` (`1` to link the C
protocol stub `ios/stub/ombrine_stub.c` instead of Go), `MIN_IOS`
(`15.0`), `SIM_ARCH` (default `uname -m`), `CONFIGURATION` (`Release` or
`Debug`), `OUT` (default `ios/out`, git-ignored), `VERSION_NAME`,
`VERSION_CODE`, `GO`, and `SOURCE_DATE_EPOCH`.

To run the Swift unit tests and the Simulator end-to-end test:

```sh
swiftc -parse-as-library -o ios/out/shell_tests \
  ios/shell/Sources/Wire.swift ios/shell/Sources/TextState.swift \
  ios/shell/Sources/KeychainVault.swift ios/shell/Sources/KeyMap.swift \
  ios/shell/Sources/Presenter.swift ios/shell/Tests/ShellTests.swift
./ios/out/shell_tests

TARGETS=sim ios/build.sh && ios/test_sim.sh
```

See [ios/README.md](../ios/README.md) for shell details,
[ios-install.md](ios-install.md) to sign and install the `.ipa` on an
iPhone or iPad, and [releasing.md](releasing.md#the-ios-ipa) for the
release `ios` target.

## Ombrine in a web page (WebAssembly)

`cmd/browser` also builds for `GOOS=js GOARCH=wasm`. The whole browser
then runs inside another browser and draws into a `<canvas>`. This is a
demo, not a product: it is single-threaded and has no system fonts, file
system or audio.

```sh
cmd/wasmdemo/build.sh /tmp/wasmdemo-out
/tmp/wasmdemo-out/wasmdemo -wasm /tmp/wasmdemo-out/browser.wasm
# open http://127.0.0.1:8080/
```

`build.sh` writes `browser.wasm` (114 MB) and a gzipped copy (28 MB), plus
the native `wasmdemo` (a small static file server) and `wsproxy` (a
WebSocket-to-TCP relay, so the page can reach real sites).
`cmd/wasmdemo/wasm_exec.js` must match your Go toolchain; the script
stops and tells you if it does not, and you then copy
`$(go env GOROOT)/lib/wasm/wasm_exec.js` over it.

To browse real sites through the relay:

```sh
/tmp/wasmdemo-out/wsproxy -token SECRET -origin http://127.0.0.1:8080 &
/tmp/wasmdemo-out/wasmdemo -wasm /tmp/wasmdemo-out/browser.wasm \
    -proxy ws://127.0.0.1:8090/dial -token SECRET
# open http://127.0.0.1:8080/?url=https://en.wikipedia.org/wiki/WebAssembly
```

See [cmd/wasmdemo/README.md](../cmd/wasmdemo/README.md) for the relay's
rules and the page's query parameters.

## Build tags

| Tag | Effect |
|---|---|
| `novaapi` | Leaves out the VA-API backend (`platform/vaapi`). On Linux, the binary stays dynamically linked unless `nogpu` is set too (V4L2 memory-to-memory codecs still run in the media helper without `nogpu`). No effect on other systems. |
| `nogpu` | Leaves out the sandboxed helpers: the GPU helper (`platform/gpu`, purego EGL; WebGL uses the software renderer) and the media helper (no hardware or OS video codecs). With `novaapi`, gives a static Linux binary; `android/build.sh` uses both for its x86_64 build. |
| `interop` | Test-only: enables the WebRTC interoperability tests against OpenSSL and Chromium (see [testing.md](testing.md#webrtc-interoperability)). |

Everything else is selected by `GOOS`/`GOARCH` constraints. The race
detector (`-race`) changes some time limits in tests; see
[testing.md](testing.md#race-detector).

## Experimental SIMD build

Optional and unsupported. Default and release builds stay plain Go
(`GOEXPERIMENT` empty, `GOAMD64=v1`, see [releasing.md](releasing.md));
the SIMD variant is not part of the release steps or CI defaults. It
needs Go's experimental `simd/archsimd` package, which exists only with
`GOEXPERIMENT=simd` (tested with Go 1.27.5, amd64 only), and uses it for AVX2
versions of the hot software video kernels: VP9 motion compensation
(8-tap sub-pixel filters), loop filter and inverse transforms, and the
YUV to RGBA conversion used to show video frames:

```sh
GOEXPERIMENT=simd GOAMD64=v3 go build -o ombrine-simd ./cmd/browser
```

- `GOAMD64=v3` lets the compiler use AVX2/BMI/FMA everywhere else too;
  such a binary needs a 2015-or-later x86-64 CPU (Haswell, Zen) and exits
  at startup on older ones. With `GOEXPERIMENT=simd` alone (GOAMD64=v1)
  the vector paths are chosen at run time and skipped on CPUs without
  AVX2.
- The vector code lives in files tagged
  `//go:build goexperiment.simd && amd64` (`simd_amd64.go` next to the
  scalar code, with a `simd_stub.go` that compiles to nothing otherwise),
  so the default build does not change. Its output is bit-identical to
  the scalar code: tests and fuzz targets in `simd_amd64_test.go` compare
  both paths, and the libvpx VP9 conformance vectors pass in both builds.
- about:version shows the variant: "Go experiments: simd", the GOAMD64
  level next to the architecture, and "Software video decode: AVX2 vector
  paths".
- The experiment is not covered by the Go 1 compatibility promise; the
  API may change with the next Go release. Run the tests both ways
  (`go vet`/`go test` with and without `GOEXPERIMENT=simd`) when touching
  these packages.

## Version and other -ldflags

A plain build is a development build: about:version shows "development
build", the Go version, the VCS revision and time recorded by the
toolchain, and the build tags. Release builds set these variables in
`browser/internal/buildinfo` with `-X`:

| Variable | Meaning |
|---|---|
| `Version` | Release version, semantic versioning (`0.1.0`). It also sets the `Ombrine/x.y` User-Agent token. |
| `Commit` | Source revision. |
| `BuildDate` | Build time, RFC 3339. Use the commit time, not the current time, or the build is not reproducible. about:version notes a build more than 180 days old from this date. |
| `Variant` | Release archive variant. Default empty, or `novaapi` for the static `-tags "novaapi nogpu"` build. |

For example:

```sh
go build -trimpath -ldflags "-s -w -buildid= \
  -X browser/internal/buildinfo.Version=0.1.0 \
  -X browser/internal/buildinfo.Commit=$(git rev-parse HEAD)" \
  -o ombrine ./cmd/browser
```

To check the result, print the about:version page as text:

```sh
./ombrine -dump about:version
```

It lists the version, commit, build date, Go version, build tags and
variant. There is no updater, so there are no update settings: key
handling, checksum signing and the complete release recipe are in
[releasing.md](releasing.md).

## Reproducible builds

Builds of the same source with the same toolchain and flags are
byte-identical, wherever and by whomever they are made. Use:

```sh
export CGO_ENABLED=0 GOFLAGS= GOAMD64=v1
go build -trimpath -ldflags "-s -w -buildid=" -o ombrine ./cmd/browser
```

- `-trimpath` removes your local directory names from the binary.
- `cmd/browser/default.pgo` is part of the source: keep it, and keep
  `GOFLAGS` free of `-pgo=off`, to get the release binaries (see
  [Profile-guided optimization](#profile-guided-optimization)).
- `-buildid=` removes the linker's build ID, which can differ between
  machines.
- `-s -w` removes the symbol table and DWARF debug data. Panics still
  print readable stack traces.
- Pin the toolchain version (`GOTOOLCHAIN=go1.27.5`) and leave
  `GOEXPERIMENT` empty.
- Build from a clean git checkout. The toolchain stamps the revision and
  a "modified" flag from git into the binary, so untracked files or a
  tarball without `.git` change the result.

`go version -m ombrine` prints what was recorded: the toolchain,
the module versions, the build tags and settings, and the VCS stamps.
It does not record `-ldflags`, so release builds publish those
separately (see [releasing.md](releasing.md)).

## Profile-guided optimization

`cmd/browser/default.pgo` is a CPU profile of the browser at work. `go
build` applies it to `./cmd/browser` by itself: the default `-pgo=auto`
uses the `default.pgo` file in the main package's directory. So every
build of `cmd/browser` gets it: plain `go build`, the release archives
for every system, the Android APK (`android/build.sh`) and the
WebAssembly demo. The compiler then inlines more along the hot call paths
of the profile, turns hot interface calls into direct calls and aligns
hot loops. `go version -m ombrine` shows `build -pgo=default.pgo`.

What it changes (0.1.0 profile, Go 1.27.5, linux/amd64):

- Speed: on a quiet machine, the `js` package's benchmarks ran 2.7%
  faster (geometric mean; 30 of 33 faster, two about 5% slower), and the
  `amazon-search` perfbench scenario used 1.5 to 3% less main-thread CPU
  (paired runs).
- A cold build of `cmd/browser` takes 7 to 17% longer, depending on the
  target. Binaries are about 2% larger (1.2 to 2.4 MB).
- `go build ./...` builds the packages that `cmd/browser` uses twice, with
  and without the profile, since the other commands don't use it: a cold
  `go build ./...` took 74 s instead of 58 s.

For a faster edit-compile cycle, build without it:

```sh
go build -pgo=off -o ombrine ./cmd/browser
```

To leave it out everywhere, set `GOFLAGS=-pgo=off` in your environment
(`go env -w GOFLAGS=-pgo=off` makes it stick). For release archives
without it, run `PGO=off scripts/release.sh ...`: BUILDINFO.txt then
says `PGO profile none (PGO=off)`.

The other commands (perfbench, the oracle, the tests) are built without
the profile. To measure the release code with one of them, pass the
profile: `go build -pgo=$PWD/cmd/browser/default.pgo ./cmd/perfbench`.

The profile is a source file like any other, so builds stay
reproducible: the same commit gives the same binary. It holds function
names, line numbers and sample counts, the base names of the profiled
programs and the system libraries they loaded, their build IDs, and the
names of event-loop tasks (such as `render` or `timers`). It holds no
page content, URLs or local paths.

### Refreshing the profile

Regenerate it before each release, after the code has changed, on
Linux:

```sh
scripts/pgo-profile.sh -root ~/.cache/perfbench [JS-HEAVY.pprof...]
```

The script builds `cmd/perfbench` without PGO and runs it once on
recorded pages (by default the `amazon-search` scenario, `wikipedia-fr`,
`lemonde`, `bbc-news`, `guardian`, `stripe`, `apple` and `bsky`; record
them first with `go run ./cmd/perfbench record`). It takes the CPU
profile of every step and merges them, with `go tool pprof -proto`, with
the JavaScript-heavy profiles given as arguments, or else with a profile
of the `js` package's benchmarks. It replaces the profiled programs'
paths by their base names, refuses an output that still contains the
home directory or the repository path, and writes
`cmd/browser/default.pgo`. It leaves its work directory behind.

The 0.1.0 profile merges those eight recorded pages (210 s of samples)
with 30 s of a JavaScript-heavy page: a recorded bot-check challenge,
replayed offline, profiled with the `cpu_profile` action of the MCP
`browser_performance` tool ([mcp.md](mcp.md)) and passed to the script
as an argument. It is 800 KB.

Before committing a new profile, compare a build with it against one
with `-pgo=off` (paired perfbench runs on one quiet machine, and the
`js` benchmarks), and keep it only if nothing got slower.

## Binary size

Measured for linux/amd64 with Go 1.27.5:

| Build | Size |
|---|---:|
| `go build` (default) | 86 MB |
| `go build -tags novaapi` | 86 MB |
| `-trimpath -ldflags "-s -w -buildid="` | 62 MB |
| the same with `-tags novaapi` | 61 MB |

Stripped builds for the other targets range from 55 MB (linux/riscv64)
to 62 MB (darwin/amd64). The universal macOS bundle is about 120 MB, and
`browser.wasm` is 114 MB (28 MB gzipped).

The binary is large because everything is inside: the JavaScript and
WebAssembly engines, every image, font, audio and video decoder, the PDF
reader, the WebRTC stack, fonts, Unicode and ICU-style locale data, and
the HSTS preload list.

## A from-scratch build

We checked that a fresh machine with only Go installed can build
Ombrine. The build ran in a sandbox with no network, an empty home
directory, an empty build cache, and a module cache filled only from a
local copy of the four modules (a `GOPROXY=file://...` proxy), using the
stock Go 1.27.5 linux/amd64 distribution:

```sh
export CGO_ENABLED=0
go mod download                                  # 1 s from the local proxy
go build -p 4 -trimpath -ldflags="-s -w -buildid=" -o ombrine ./cmd/browser
```

- The cold build of `cmd/browser` took **50 seconds** with `-p 4` on a
  2 GHz Xeon (before the PGO profile, which adds 7 to 17%, see
  [Profile-guided optimization](#profile-guided-optimization)). The
  `novaapi` variant then took 24 seconds more, reusing the standard
  library.
- The result was **61,747,427 bytes** (59 MiB), and **byte-identical**
  to the same build made in a different directory with a different
  environment and a warm cache.
- The build cache grew to 525 MB, and the module cache to 85 MB.
- On the same machine with a warm cache, `go build ./...` (the whole
  tree, tools and tests' packages included) took 42 seconds, and
  `go vet ./...` 32 seconds.

## Generated files

Some tables are generated (`go generate` in `engine`, `gfx/text/segment`,
`internal/whatwgurl`, `netload` and several video DSP packages), and the output is
committed. A normal build never runs `go generate`. Run it in a package
only when you change its generator or its input data. After you edit
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md), run
`go generate ./engine`, which refreshes the copy shown on about:credits.
