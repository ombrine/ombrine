# Releasing Ombrine

This guide is for the project owner. It covers building the release
archives reproducibly, the checksum file, the Android APK and the icons.

Ombrine has **no updater** (owner decision, 2026-12-24). The browser never
contacts a release server, so there is no update manifest to publish and
nothing to keep fresh between releases. A release is:

- the archives, published as a GitHub Release of the repository
  (https://github.com/ombrine/ombrine/releases), the Android APK
  (`ombrine-VERSION-android.apk`) and the unsigned iOS IPA
  (`ombrine-VERSION-ios-unsigned.ipa`) when the release has them;
- `BUILDINFO.txt`, the exact build commands, so anyone can rebuild and
  compare;
- `SHA256SUMS`, the SHA-256 of every file above, in `sha256sum` format.

There is no release signing key and no signature of `SHA256SUMS` (owner
decision, 2026-12-24: the checksum file is enough). Users download the
file for their system, check it against `SHA256SUMS` with `sha256sum`,
`shasum` or PowerShell, and replace the program ([updates.md](updates.md)
is their guide). about:version links to the releases page and, offline,
notes a build more than 180 days old. Nothing tells users about a new
version, so say clearly in the release notes when a release fixes a
security problem.

## What the checksum file protects

`SHA256SUMS` lets users detect a download that was corrupted or changed
by a mirror, a proxy or a cache. It doesn't protect against a compromised
GitHub account or release page, since an attacker there can replace both
the archives and `SHA256SUMS`. Guard the GitHub account accordingly
(two-factor authentication, few people with release rights). You may also
paste the checksums into the release notes, so users can compare them;
this is optional, and the docs don't promise it.

`cmd/release-sign` and its signing formats (`internal/release`: raw
Ed25519 signatures of `SHA256SUMS`, DSSE release manifests and HSTS
preload lists) are kept in the repository on owner request, but releases
don't use them. Nothing below needs them.

## Building a release

`scripts/release.sh` builds every release file: pick the targets, and it
writes the archives, `BUILDINFO.txt` and `SHA256SUMS` into one output
directory. Run it from a clean git checkout of the release tag: it
refuses a tree with uncommitted or untracked files (`-allow-dirty` is for
test builds), because the go command would mark those builds
`modified`. A tarball of the source doesn't work: the script needs the
commit and its date.

```sh
git tag -a v0.2.0 -m "Ombrine 0.2.0"      # or check out the existing tag
scripts/release.sh -o ~/ombrine-release/0.2.0 all
```

The version comes from `git describe` (`v0.2.0` gives `0.2.0`; `-v`
overrides it, and without a tag the script stops). `-h` lists the
options. It needs the Go version of `go.mod` (it sets `GOTOOLCHAIN` to
it and checks), git, GNU tar, gzip and sha256sum, and for the
Android targets zip and the SDK and JDK of
[building.md](building.md#android). It checks them all before building.

| target | file in OUTDIR |
|---|---|
| `linux-amd64`, `linux-arm64` | `ombrine-V-linux-ARCH.tar.gz` (VA-API, needs glibc) and `ombrine-V-linux-ARCH-static.tar.gz` (`-tags "novaapi nogpu"`: static, no H.264, no GPU WebGL) |
| `windows-amd64`, `windows-arm64` | `ombrine-V-windows-ARCH.zip` |
| `macos-universal` | `ombrine-V-macos.zip` (one universal `Ombrine.app`) |
| `macos-arm64`, `macos-amd64` | `ombrine-V-macos-ARCH.zip` (single-architecture app; not part of `all`) |
| `web` | `ombrine-V-web-linux-amd64.tar.gz`, `ombrine-V-web-linux-arm64.tar.gz`, `ombrine-V-web-macos.zip` (universal tools) and `ombrine-V-web-windows-amd64.zip` (`browser.wasm.gz`, `wasmdemo`, `wsproxy`, `README.txt`) |
| `android-unsigned` | `unsigned/ombrine-V-android-unsigned.apk` (to sign with `sign-apk`) |
| `android` | `ombrine-V-android.apk`, signed with `-keystore FILE` on this machine; with `-debug-key`, `debug/ombrine-V-android-debug.apk` |
| `ios` | `ombrine-V-ios-unsigned.ipa` (`ios/arm64`, unsigned; runs only on macOS with Xcode; not part of `all`) |
| `desktop` | the five desktop targets: Linux and Windows on both architectures, universal macOS |
| `all` | `desktop` and `android-unsigned` (`ios` runs separately on macOS with Xcode; `web` is separate) |

- **Upload the top level of OUTDIR**, and nothing else: the archives,
  the signed APK, the unsigned iOS IPA, `BUILDINFO.txt` and `SHA256SUMS`.
  `SHA256SUMS` lists exactly those files (sorted, `sha256sum` format).
  `unsigned/` and `debug/` are never uploaded. A debug APK is signed with
  the development key: users who installed it can't update to the
  release-signed APK without uninstalling, which deletes their data.
- **Archives.** The Linux tar.gz and the Windows zip unpack to the
  program (`ombrine`, `ombrine.exe`), `LICENSE`, `README.md` and
  `THIRD_PARTY_NOTICES.md`. The Linux archive adds the desktop entry
  and hicolor icons in `share/` (from `cmd/mkicons -xdg`, `Exec=ombrine`).
  The Windows exe gets its icon from the `.syso` resources, and the
  script checks it with `cmd/mkicons -check`. The macOS zip holds
  `Ombrine.app`, built by `cmd/mkapp`, with the license files and README
  in `Contents/Resources`.
- **Safe to re-run.** The script never deletes anything. If OUTDIR
  exists and isn't empty, it stops, unless you pass `-f`. Then it
  overwrites files of the same name in place, adds the run to
  `BUILDINFO.txt` (only for a build of the same commit) and rewrites
  `SHA256SUMS` over the whole top level. Intermediate files go to a new
  directory under WORKDIR (`-w`, default `work/` next to OUTDIR). The
  script leaves it there for you to inspect, and you remove it by hand.
- **Two machines.** Build the same tag on a second machine (into another
  OUTDIR) and compare: `cmp` of the two `SHA256SUMS` files must succeed,
  and so must `cmp` of the two `BUILDINFO.txt` files. Compare before
  `sign-apk`, since APK signatures differ on every signing. The unsigned
  APK's hash is in `BUILDINFO.txt`.

### The APK: build unsigned, sign on your own machine

The release keystore ([created once](#creating-the-release-keystore-once))
never goes to a build machine. The build machine makes the unsigned APK
(`all` or `android-unsigned`). Copy OUTDIR to your own machine, which
needs `apksigner` (Android SDK build-tools, in `PATH` or `ANDROID_SDK`),
and sign it there:

```sh
scripts/release.sh sign-apk -keystore ombrine-release.p12 -alias ombrine \
    ~/ombrine-release/0.2.0/unsigned/ombrine-0.2.0-android-unsigned.apk
```

`sign-apk` checks that the APK is the one `BUILDINFO.txt` recorded. It
signs the APK with APK Signature Scheme v2 and v3 into
`ombrine-0.2.0-android.apk` at the top of OUTDIR, prints the
certificate's SHA-256 fingerprint for the release notes, notes it in
`BUILDINFO.txt` and rewrites `SHA256SUMS`. It asks for the keystore
password, or reads it from the first line of `-pass-file FILE`. It
prints no secret. The same key must sign every release (see
[Rules](#rules)). On a machine that has both the SDK and the
keystore, `scripts/release.sh -keystore FILE android` does both steps.

### What the script runs

`BUILDINFO.txt` records the exact commands, the Go version, the commit,
`SOURCE_DATE_EPOCH` and the full `LDFLAGS`, so anyone can rebuild and
compare. In short:

```sh
V=0.2.0
COMMIT=$(git rev-parse HEAD)
DATE=$(TZ=UTC git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ)   # commit time, not "now"
export SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
LDFLAGS="-s -w -buildid= \
  -X browser/internal/buildinfo.Version=$V \
  -X browser/internal/buildinfo.Commit=$COMMIT \
  -X browser/internal/buildinfo.BuildDate=$DATE"
export CGO_ENABLED=0 GOTOOLCHAIN=go1.27.5 GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT= GOFLAGS=
GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o linux-amd64/ombrine ./cmd/browser
GOOS=linux   GOARCH=amd64 go build -trimpath -tags "novaapi nogpu" \
  -ldflags "$LDFLAGS -X browser/internal/buildinfo.Variant=novaapi" -o linux-amd64-static/ombrine ./cmd/browser
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o windows-amd64/ombrine.exe ./cmd/browser
GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o darwin-arm64/ombrine ./cmd/browser
GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o darwin-amd64/ombrine ./cmd/browser
go run ./cmd/mkapp -zip ombrine-$V-macos.zip -version $V -mtime $DATE \
  -resource LICENSE -resource THIRD_PARTY_NOTICES.md -resource README.md \
  darwin-arm64/ombrine darwin-amd64/ombrine
# Linux: tar --sort=name --format=ustar --mtime=@$SOURCE_DATE_EPOCH --owner=0 --group=0 \
#   --numeric-owner | gzip -9n; Windows: cmd/mkapp -pack-zip -mtime $DATE;
#   modes fixed to 755/644 in both.
# Android: android/build.sh with VERSION_NAME=$V, VERSION_CODE=MAJOR*10000+MINOR*100+PATCH
#   (-c overrides it) and the same LDFLAGS.
```

- **macOS** ships as `Ombrine.app` in a zip, never as a bare binary: one
  universal app (arm64 + amd64) with the Info.plist (camera, microphone
  and screen-recording usage strings, macOS 12 or later) and the icon.
  `cmd/mkapp` merges the two binaries itself, with no `lipo`. The zip is
  reproducible (`-mtime`). A DMG would need an HFS+/APFS writer, so
  there is none. The app is not signed with an Apple Developer ID and
  not notarized, by project decision: users allow it once with Open
  Anyway in System Settings → Privacy & Security (see
  docs/getting-started.md).
- **Windows.** The exe is not Authenticode-signed either, so SmartScreen
  warns on first start (More info, then Run anyway).
- **Licenses.** Every release archive and installer must include
  `THIRD_PARTY_NOTICES.md` and `LICENSE` next to the binary: the BSD,
  MIT and Apache licenses of the code we include require their notices
  in binary distributions (the browser also shows them on
  about:credits).
- **Reproducibility.** With these flags, builds of the same commit are
  byte-identical across machines and checkout paths, archives included.
- `-trimpath` removes local paths.
- `-s -w` drops the symbol table and DWARF, which shrinks the binary
  by about a quarter, to about 72 MiB (linux/amd64). Panics still print stack traces.
- `-buildid=` removes the build ID, which can differ between machines.
- `BuildDate` must be the commit time. `$(date)` breaks
  reproducibility.
- With `-trimpath`, the binary's embedded build info (`go version -m
  ombrine`) records the tags, the VCS stamps and the toolchain, but
  **not `-ldflags`**: that is why `BUILDINFO.txt` is published.
- **PGO.** Every `go build ./cmd/browser` above, and the one in
  `android/build.sh`, also applies the committed CPU profile
  `cmd/browser/default.pgo` (Go's default `-pgo=auto`; `GOFLAGS=` keeps
  a `-pgo=off` from the environment out). The binaries record
  `build -pgo=default.pgo`, and `BUILDINFO.txt` the profile's SHA-256.
  The profile is part of the commit, so builds stay byte-identical. See
  [building.md](building.md#profile-guided-optimization).
- The static Linux build needs both tags: `novaapi` leaves out VA-API
  and `nogpu` the GPU helper. Each loads system libraries with purego,
  which links the binary dynamically against glibc's loader. Check it
  with `file ombrine` ("statically linked").
- `Variant` is empty, or `novaapi` for the static Linux build; it names
  the matching archive in about:version.
- Check the result in about:version. It should show the version, the
  commit, the build date and the build tags, and link to the releases
  page.

## The Android APK

Android installs only signed APKs, and it installs an update only over an
app signed with the same key. APKs are signed with `apksigner` (APK
Signature Scheme v2 and v3). `android/build.sh` signs with the keystore
given in `KEYSTORE`, `KS_ALIAS` and `KS_PASS`; without `KEYSTORE` it signs
with a development key that it creates in
`~/.config/ombrine/android-dev.p12` (password `ombrine-dev`), which must
never be published. For a release, the build machines make only the
unsigned APK, and the owner signs it on their own machine with the
release keystore (see [Building a release](#building-a-release)); the
keystore never goes to a build machine. Development and reproducibility
notes are in [building.md](building.md#signing).

### Creating the release keystore (once)

Create it once, before the first APK release, on the owner's machine:

```sh
keytool -genkeypair -storetype PKCS12 -keystore ombrine-release.p12 \
    -alias ombrine -keyalg RSA -keysize 4096 -validity 36500 \
    -dname "CN=Ombrine"
```

`keytool` (from the JDK) asks for the keystore password. Keep two offline
backups of the keystore file and its password, in different places.

### Rules

- Sign every published APK with this same keystore, from the first
  release on. If the key changes, or a release goes out signed with the
  development key, users cannot update: they must uninstall, which
  deletes their Ombrine data on the phone, and install again.
- Losing the keystore, or its password, has the same effect on every
  later release.
- Never upload an APK from a debug or development build.
- Publish the SHA-256 fingerprint of the signing certificate
  (`apksigner verify --print-certs ombrine-VERSION-android.apk`) in the
  release notes and on the website's download page, and list the APK in
  `SHA256SUMS` like the other files.

This APK signing key has nothing to do with `SHA256SUMS`: it is what
Android itself checks, and it is required whatever the checksum file
says.

## The iOS IPA

Ombrine for iPhone and iPad is not submitted to the App Store and is not
signed by the project: each release ships an **unsigned** `arm64` `.ipa`
(`ombrine-VERSION-ios-unsigned.ipa`) listed in `SHA256SUMS`, and users
sign it themselves with AltStore Classic, SideStore, Sideloadly or Xcode
([ios-install.md](ios-install.md)).

Because building the Swift shell and linking the Go `c-archive` require
Xcode, `ios` is not part of `all` (which runs on Linux). Run it on a Mac
with Xcode and the Go version of `go.mod` on the same release tag:

```sh
# Copy OUTDIR from the Linux release machine to the Mac, then add the IPA:
scripts/release.sh -f -o ~/ombrine-release/0.2.0 ios
```

The `ios` target calls `ios/build.sh` with `TARGETS=device`, injects the
release `-ldflags` (`Version`, `Commit`, `BuildDate`), writes
`ombrine-VERSION-ios-unsigned.ipa` at the top of `OUTDIR`, appends the
Xcode version, SHA-256 and exact command to `BUILDINFO.txt`, and refreshes
`SHA256SUMS`.

- **Reproducibility.** `ios/build.sh` sorts the `.ipa` zip entries and
  stamps them with `SOURCE_DATE_EPOCH`, and builds `libombrine.a` with
  `-trimpath -buildvcs=false -ldflags="-s -w -buildid="`. However,
  `xcodebuild` compiles the Swift shell and links the Mach-O binary with
  the installed Xcode toolchain, so byte-for-byte reproduction requires
  the same Xcode version recorded in `BUILDINFO.txt`.
- **No signing secrets.** `ios/build.sh` builds with
  `CODE_SIGNING_ALLOWED=NO` and no team or signing identity. Check with
  `codesign -dv Payload/Ombrine.app` after unzipping: it should report
  "code object is not signed at all".

## Every release

First check for known vulnerabilities in the Go toolchain and modules
the release is built with. govulncheck is a separate developer tool, not
a dependency of the module: install it into a directory outside the
source tree, then run it from the tree for each target system:

```sh
GOBIN=$HOME/go-tools/bin go install golang.org/x/vuln/cmd/govulncheck@latest
$HOME/go-tools/bin/govulncheck ./...      # also with GOOS=windows and GOOS=darwin
```

A vulnerability reported as called blocks the release: update the Go
toolchain (the `go` line in go.mod) or the affected golang.org/x module,
then scan again. Findings in modules or packages that are never called
need no action; mention them in the release notes.

The HSTS preload list is compiled in (`netload/hsts_preload.gz`),
generated from Chromium's HSTS preload list and Ombrine's own additions
(`netload/hsts_preload.txt`) with `go generate ./netload`: refresh it in
the source before the release if needed. Nothing refreshes it at run time.

Refresh the PGO profile `cmd/browser/default.pgo` with
`scripts/pgo-profile.sh`, check with paired benchmarks that the new one
makes nothing slower, and commit it before tagging (see
[building.md](building.md#refreshing-the-profile)).

Then build (twice, on different machines, and compare the results, see
[Building a release](#building-a-release)), sign the APK and check the
checksum file:

```sh
V=0.2.0
# 1. on the build machine: every archive, BUILDINFO.txt, SHA256SUMS and the
#    unsigned APK
scripts/release.sh -o ~/ombrine-release/$V all
# 2. on a Mac with Xcode (same release tag): add the unsigned iOS IPA
scripts/release.sh -f -o ~/ombrine-release/$V ios
# 3. on your own machine, with the release keystore: the signed APK, then
#    SHA256SUMS again
scripts/release.sh sign-apk -keystore ombrine-release.p12 -alias ombrine \
    ~/ombrine-release/$V/unsigned/ombrine-$V-android-unsigned.apk
# 4. check it exactly as users will
(cd ~/ombrine-release/$V && sha256sum -c SHA256SUMS)
```

For a release without an APK, build `desktop` instead of `all` and skip
step 3; without an iOS IPA, skip step 2. Upload only the files at the top
of the directory, never `unsigned/` or `debug/`.

### Publishing

Upload to the GitHub Release: the archives, the APK, the unsigned iOS IPA
and `BUILDINFO.txt`, then `SHA256SUMS`. In the release notes, say plainly whether the release
fixes security problems (users have no other way of hearing about it),
give the APK's certificate fingerprint, and, if you like, paste the
contents of `SHA256SUMS`. Users who want to hear about releases use
GitHub's **Watch › Custom › Releases** or the releases feed
(`https://github.com/ombrine/ombrine/releases.atom`).

After uploading, download the files from the release page and run
`sha256sum -c SHA256SUMS` on them once more.

## Icons

The logo ("Rising tide") lives in `internal/brand/assets/` (SVG sources,
PNG renderings, palette and usage notes in its README) and is embedded in
the binary by `internal/brand`. `cmd/mkicons` writes the platform files
from it; nothing needs other tools.

- **Windows.** `cmd/browser/rsrc_windows_{386,amd64,arm64}.syso` are COFF
  resource objects that the Go linker links into the exe (no cgo): its
  file icon in Explorer, the Start menu and shortcuts (PNG icons 16 to
  256 px). After changing the logo, regenerate them with
  `go run ./cmd/mkicons -syso cmd/browser` (a test in `cmd/mkicons` fails
  while they are stale). Check a release build with
  `go run ./cmd/mkicons -check dist/windows-amd64/ombrine.exe`, which
  lists the icon group. The window's title-bar and taskbar icons (small
  and big, WM_SETICON) are set at run time from the embedded PNGs.
- **macOS.** `cmd/mkapp` writes `Contents/Resources/AppIcon.icns` from the
  logo's macOS tile (PNG entries icp4, icp5, ic07 to ic14; `-icon` overrides
  it). A binary run outside a bundle sets the Dock icon itself.
- **Linux, X11.** The window sets `_NET_WM_ICON` (16 to 128 px) at run
  time.
- **Linux, Wayland.** Where the compositor has xdg-toplevel-icon-v1 (KWin,
  for example), the window sends the logo itself. Other compositors
  (GNOME, most wlroots ones) show the icon of the desktop entry named
  after the app_id, `org.ombrine.Ombrine`, which also matches the X11
  WM_CLASS. Packages and users install it with:

  ```sh
  go run ./cmd/mkicons -xdg ~/.local/share -exec "$HOME/bin/ombrine"          # one user
  go run ./cmd/mkicons -xdg pkgroot/usr/share -exec /usr/bin/ombrine          # package staging root
  ```

  This writes `applications/org.ombrine.Ombrine.desktop` and the hicolor
  icons (`icons/hicolor/{16..512}x{16..512}/apps/` and `scalable/apps/`).
  Some desktops pick them up only after `update-desktop-database` and
  `gtk-update-icon-cache` (package post-install scripts usually run them).
- **Installers and the website.** `go run ./cmd/mkicons -ico Ombrine.ico
  -icns Ombrine.icns` writes stand-alone icon files; `lockup.svg` and
  `lockup-dark.svg` are the signature for light and dark pages.

## What is not covered yet

- Signatures of the desktop releases. `SHA256SUMS` is not signed (owner
  decision, 2026-12-24), so the GitHub account is the root of trust for
  the files a release publishes.
- Platform code signing and installer packages (OPS-03 in
  [security-guidelines.md](security-guidelines.md)). The desktop builds
  aren't code-signed: no Authenticode on Windows, and no Apple Developer
  ID or notarization on macOS (project decision, see above). Users see
  the SmartScreen and Gatekeeper warnings described in
  [getting-started.md](getting-started.md#install-ombrine).
- Signed provenance (SLSA/in-toto attestations). Builds are reproducible
  with the recipe above, and BUILDINFO.txt plus SHA256SUMS let anyone
  check them, but nothing machine-readable attests to how a binary was
  built.
- Code-signed macOS and Windows binaries embed timestamps and so are not
  reproducible. Publish the unsigned hashes as well, so a verifier can
  strip the signature and compare.
- No update notification by design: users must watch the releases
  themselves (see [updates.md](updates.md)).
