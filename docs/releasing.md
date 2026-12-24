# Releasing Ombrine

This guide is for the project owner. It covers the release key, building
the release archives reproducibly, the signed checksum file and the icons.
The owner's tool is `cmd/release-sign` (its signing formats are in
`internal/release`).

Ombrine has **no updater** (owner decision, 2026-12-24). The browser never
contacts a release server, so there is no update manifest to publish and
nothing to keep fresh between releases. A release is:

- the archives, published as a GitHub Release of the repository
  (https://github.com/ombrine/ombrine/releases);
- `BUILDINFO.txt`, the exact build commands, so anyone can rebuild and
  compare;
- `SHA256SUMS`, the SHA-256 of every file above, and `SHA256SUMS.sig`, a
  raw Ed25519 signature of it made with the release key;
- `release-key.pub.pem`, the release public key.

Users download the archive for their system, check it by hand with
OpenSSL 3 and `sha256sum` (or the project's tool), and replace the program
([updates.md](updates.md) is their guide). about:version links to the
releases page and, offline, notes a build more than 180 days old. Nothing
tells users about a new version, so say clearly in the release notes when
a release fixes a security problem.

## The signature

`release-sign sums` writes `SHA256SUMS` in `sha256sum` format (sorted by
file name) and `SHA256SUMS.sig`, a raw 64-byte Ed25519 signature of the
file's bytes. Stock OpenSSL 3 checks it:

```sh
openssl pkeyutl -verify -pubin -inkey release-key.pub.pem -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
sha256sum -c --ignore-missing SHA256SUMS
```

The same check without OpenSSL: `release-sign verify -pub ed25519:... -in
SHA256SUMS -sig SHA256SUMS.sig`.

`release-sign` can also build and sign DSSE envelopes (the in-toto/Sigstore
"Dead Simple Signing Envelope"): release manifests (`manifest`) and HSTS
preload lists (`hsts`), with `verify`, `pae` and `attach` for them. The
browser reads neither, and releases don't publish them; the formats are
documented in `internal/release` in case a future distribution channel
needs a machine-readable signed index.

## One-time setup

1. **Generate two release keys** on an offline machine (a live USB with
   networking off). Use **A** for signing and keep **B** as a cold backup,
   so a new key can be announced with the old one's authority if A is
   lost.

   ```sh
   release-sign keygen -encrypt -pass-file <(pass show ombrine/A) -out A.key
   release-sign keygen -encrypt -pass-file <(pass show ombrine/B) -out B.key
   ```

   Build the tool once with `go build -o release-sign ./cmd/release-sign`.
   Each command prints the key ID and the public key (`ed25519:...`).

   - `-encrypt` writes a passphrase-encrypted PKCS#8 file (PBES2:
     PBKDF2-HMAC-SHA256 with 600,000 iterations, then AES-256-CBC).
     `-pass-file` takes a file whose first line is the passphrase. A pipe
     works too (`<(...)`, `/dev/fd/3`), so the passphrase never touches the
     disk.
   - Every command that takes `-key` also accepts `-pass-file`.
   - OpenSSL keys work as well: release-sign reads files from
     `openssl genpkey -algorithm ed25519`, and encrypted ones from
     `openssl pkcs8 -topk8 -v2 aes-256-cbc -v2prf hmacWithSHA256 -iter 600000`.
   - You can also decrypt elsewhere and pipe the plain key in:
     `-key <(openssl pkey -in A.enc.key)` or `-key /dev/stdin`.
   - Store copies of the encrypted files on two USB sticks in two places.
   - Keep a paper copy of each 32-byte seed in a safe:
     `openssl pkey -in plain.key -outform DER | tail -c 32 | xxd -p -c64`.
     The seed is enough to rebuild the key.
   - Never commit a key, and never copy one to lab machines or CI. Anyone
     who holds it can sign archives that pass the users' checks.

2. **Publish the public key in two places**: `release-key.pub.pem` (from
   `release-sign pubkey -pem`) and its `ed25519:...` form on the website
   (https://ombrine.org), and with every release. Users compare the copy
   that comes with a release against the website once, then keep theirs.

3. **Build releases reproducibly.** Run this from a clean git checkout of
   the release tag. Untracked files mark the build `modified`. Building
   from a tarball loses the VCS stamps.

   ```sh
   V=0.2.0
   COMMIT=$(git rev-parse HEAD)
   DATE=$(TZ=UTC git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ)   # commit time, not "now"
   LDFLAGS="-s -w -buildid= \
     -X browser/internal/buildinfo.Version=$V \
     -X browser/internal/buildinfo.Commit=$COMMIT \
     -X browser/internal/buildinfo.BuildDate=$DATE"
   export CGO_ENABLED=0 GOTOOLCHAIN=go1.27.5 GOAMD64=v1 GOARM64=v8.0 GOEXPERIMENT= GOFLAGS=
   GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/linux-amd64/ombrine ./cmd/browser
   GOOS=linux   GOARCH=amd64 go build -trimpath -tags novaapi -ldflags "$LDFLAGS" -o dist/linux-amd64-static/ombrine ./cmd/browser
   GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/windows-amd64/ombrine.exe ./cmd/browser
   GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o dist/darwin-arm64/ombrine ./cmd/browser
   GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o dist/darwin-amd64/ombrine ./cmd/browser
   go run ./cmd/mkapp -zip dist/ombrine-$V-macos.zip -version $V -mtime $DATE \
     -resource LICENSE -resource THIRD_PARTY_NOTICES.md dist/darwin-arm64/ombrine dist/darwin-amd64/ombrine
   ```

   - **macOS** ships as `Ombrine.app` in a zip, never as a bare binary: one
     universal app (arm64 + amd64) with the Info.plist (camera, microphone
     and screen-recording usage strings, macOS 12 or later) and the icon.
     The zip is reproducible (`-mtime`). A DMG would need an HFS+/APFS
     writer, so there is none. The app is not signed with an Apple
     Developer ID and not notarized, by project decision: users allow it
     once with Open Anyway in System Settings → Privacy & Security (see
     docs/getting-started.md).

   - **Licences.** Every release archive and installer must include
     `THIRD_PARTY_NOTICES.md` and `LICENSE` next to the binary: the BSD,
     MIT and Apache licences of the code we include require their notices
     in binary distributions (the browser also shows them on
     about:credits).
   - **Reproducibility.** With these flags, builds of the same commit are
     byte-identical across machines and checkout paths. This was verified
     on two machines: 15 binaries, plus the archives and signatures.
   - `-trimpath` removes local paths.
   - `-s -w` drops the symbol table and DWARF, which shrinks the binary
     from 86 to 62 MB (linux/amd64). Panics still print stack traces.
   - `-buildid=` removes the build ID, which can differ between machines.
   - `BuildDate` must be the commit time. `$(date)` breaks
     reproducibility. Leaving it out also works, because the toolchain
     already records `vcs.time`.
   - **Publish the flags.** With `-trimpath`, the binary's embedded build
     info (`go version -m browser`) records the tags, the VCS stamps and
     the toolchain, but **not `-ldflags`**. Publish a `BUILDINFO.txt` next
     to each release so anyone can rebuild and compare. It should hold the
     exact `go build` lines, the Go version, the env variables above, the
     commit and the full `LDFLAGS`.
   - The optional setting is `Variant` (default empty, or `novaapi` for a
     `-tags novaapi` build).
   - Check the result in about:version. It should show the version, the
     commit, the build date and the build tags, and link to the releases
     page.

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

The HSTS preload list is compiled in (`netload/hsts_preload.txt`): refresh
that file in the source before the release if needed. Nothing refreshes
it at run time.

The signing machine needs no release files, only `SHA256SUMS`. Build on
an online machine (twice, on different machines, and compare), write the
checksum file there, carry it to the offline machine, and bring the
signature back.

```sh
K="-key A.key -pass-file <(pass show ombrine/A)"
KEYS=ed25519:AAAA...                  # the published release public key
# 1. package the builds; every archive must include THIRD_PARTY_NOTICES.md
#    and LICENSE, and write dist/BUILDINFO.txt
# 2. checksums and their signature
release-sign sums $K -out dist/SHA256SUMS dist/*.tar.gz dist/*.zip dist/BUILDINFO.txt
release-sign pubkey -pem -key A.key -pass-file <(pass show ombrine/A) > dist/release-key.pub.pem
# 3. verify exactly as users will
release-sign verify -pub "$KEYS" -in dist/SHA256SUMS -sig dist/SHA256SUMS.sig
(cd dist && openssl pkeyutl -verify -pubin -inkey release-key.pub.pem -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig \
    && sha256sum -c SHA256SUMS)
```

(`$K` holds a process substitution, so use bash and write the flags out
in full if your shell does not expand them.)

`sums` signs exactly the bytes of `SHA256SUMS`. On the offline machine,
`release-sign sums` needs the files; with only the checksum file there,
sign it directly: `openssl pkeyutl -sign -rawin -inkey A.key -in
SHA256SUMS -out SHA256SUMS.sig` (decrypt the key first, as above), then
check it with `release-sign verify -sig` as in step 3.

### Hardware tokens

If the release key lives in a hardware token that does Ed25519 (for
example a YubiKey 5.7+ through PIV), the key never leaves the token: write
`SHA256SUMS` with `sha256sum` (sorted by name, as `sums` does) and sign it
with the token as raw Ed25519, for example through OpenSSL's PKCS#11
provider:

```sh
(cd dist && sha256sum $(ls *.tar.gz *.zip BUILDINFO.txt | sort) > SHA256SUMS)
openssl pkeyutl -sign -rawin -inkey "pkcs11:..." -in dist/SHA256SUMS -out dist/SHA256SUMS.sig
release-sign verify -pub "$KEYS" -in dist/SHA256SUMS -sig dist/SHA256SUMS.sig
```

### Publishing

Upload to the GitHub Release: the archives and `BUILDINFO.txt`, then
`SHA256SUMS`, `SHA256SUMS.sig` and `release-key.pub.pem`. In the release
notes, give the public key in its `ed25519:...` form, the key ID, and say
plainly whether the release fixes security problems (users have no other
way of hearing about it). Users who want to hear about releases use
GitHub's **Watch › Custom › Releases** or the releases feed
(`https://github.com/ombrine/ombrine/releases.atom`).

Test before you publish: `go test ./cmd/release-sign` runs the whole
signing sequence, and step 3 above checks the real files.

## Key rotation and compromise

- Users trust the public key they checked against the website. To rotate,
  publish the new key on the website and in the release notes of a release
  still signed with the old key (also sign a short statement naming the
  new key with the old one, as a raw signature next to it), then sign
  later releases with the new key.
- If a key leaks, stop using it, announce it on the website and in the
  repository at once, and publish the new key (signed with the cold backup
  key B, whose public key was published from the start). A leaked key
  cannot make the browser do anything: there is no updater. It can make a
  tampered archive pass the users' manual check, so tell users which
  releases to check again.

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

- Platform code signing (Authenticode, Apple notarization) and installer
  packages: separate from the checksum signature (OPS-03 in
  [security-guidelines.md](security-guidelines.md)).
- Signed provenance (SLSA/in-toto attestations). Builds are reproducible
  with the recipe above, and BUILDINFO.txt plus SHA256SUMS let anyone
  check them, but nothing machine-readable attests to how a binary was
  built.
- Code-signed macOS and Windows binaries embed timestamps and so are not
  reproducible. Publish the unsigned hashes as well, so a verifier can
  strip the signature and compare.
- No update notification by design: users must watch the releases
  themselves (see [updates.md](updates.md)).
