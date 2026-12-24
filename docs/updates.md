# Updating Ombrine

Ombrine doesn't update itself and never checks for updates: nothing in the
browser contacts a release server. You update it by hand, by downloading
the new release from
[GitHub Releases](https://github.com/ombrine/ombrine/releases) and
replacing the program. This page shows how, step by step.

This is by design, as is the absence of extensions: you're responsible for
keeping track of releases, and you have the source if you want to add
features or customize the browser (see
[the FAQ](faq.md#no-updater-and-no-extensions-by-design) and
[Building Ombrine](building.md)).

Because nothing tells you about new versions, it's up to you to watch for
them, security fixes included. The easiest way is GitHub's
**Watch › Custom › Releases** button on the
[repository page](https://github.com/ombrine/ombrine) (with a GitHub
account). You can also follow the releases feed in a feed reader:
`https://github.com/ombrine/ombrine/releases.atom`.

## See which version you have

Type `about:version` in the address bar. It shows the version, the commit
it was built from, the build date, the Go version, the build tags, the
system and architecture, the User-Agent and the profile folder. Under
**Features** it lists the state of JavaScript, content blocking,
third-party cookies, Global Privacy Control, WebRTC, hardware video and the
HSTS preload list.

The **New versions** part links to the releases page. When your build is
more than 180 days old, it also says "This build is from <date>; a newer
version may be available". Ombrine works that out from the build date
alone, without going online, and it never shows a popup or a bar about it.

## Download the new release

On the [releases page](https://github.com/ombrine/ombrine/releases), open
the newest release and download, into one folder:

- the archive for your system (the same one you installed from, see
  [Getting started](getting-started.md#install-ombrine)):
  - `ombrine-VERSION-linux-amd64.tar.gz`, or
    `ombrine-VERSION-linux-amd64-static.tar.gz` for the static build;
  - `ombrine-VERSION-windows-amd64.zip`;
  - `ombrine-VERSION-macos.zip`;
- `SHA256SUMS` (the SHA-256 checksum of every file of the release);
- `SHA256SUMS.sig` (the release key's signature of `SHA256SUMS`);
- `release-key.pub.pem` (the release public key).

Read the release notes too: they say when a release fixes a security
problem.

## Verify the download

Checking takes two steps: the signature proves that `SHA256SUMS` comes from
the project's release key, and the checksum proves that your archive is the
one listed there. Run the commands in the folder you downloaded to.

**1. Check the signature.** You need OpenSSL 3 (on Linux, the `openssl`
package; on Windows, the one that comes with Git for Windows; on macOS,
OpenSSL 3 from a package manager such as Homebrew, because the system's
`openssl` can't check Ed25519 signatures):

```sh
openssl pkeyutl -verify -pubin -inkey release-key.pub.pem -rawin \
    -in SHA256SUMS -sigfile SHA256SUMS.sig
```

It must print `Signature Verified Successfully`. Anything else means the
file was changed or doesn't come from the release key: don't use the
download.

A key file downloaded next to the release only proves that both came from
the same place. Compare `release-key.pub.pem` once with the copy published
on the project's website (https://ombrine.org), and keep your checked copy
for the next updates: if a later release comes with a different key, stop
and look for an announcement of a key change.

**2. Check the archive.**

On Linux:

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

On macOS:

```sh
grep ' ombrine-VERSION-macos.zip$' SHA256SUMS | shasum -a 256 -c
```

Both must print `OK` for your archive. On Windows, in PowerShell:

```powershell
(Get-FileHash .\ombrine-VERSION-windows-amd64.zip -Algorithm SHA256).Hash.ToLower()
Select-String 'ombrine-VERSION-windows-amd64.zip' .\SHA256SUMS
```

The two hashes must be the same.

Replace `VERSION` with the release's version number, for example `0.2.0`.

If you have the source and a Go toolchain, the project's own tool checks
the signature without OpenSSL. It takes the public key in its
`ed25519:<base64>` form, which the release notes give:

```sh
go run ./cmd/release-sign verify -pub ed25519:... -in SHA256SUMS -sig SHA256SUMS.sig
```

## Replace the program

Close Ombrine first (all its windows). Then:

- **Linux.** Unpack the archive and put the new `ombrine` where the old one
  was, for example:

  ```sh
  tar xf ombrine-VERSION-linux-amd64.tar.gz
  install -m 755 ombrine ~/bin/ombrine
  ```

- **Windows.** Extract the zip (right-click, **Extract All**) and copy the
  new `ombrine.exe` over the old one. SmartScreen may warn you again the
  first time: click **More info**, then **Run anyway**.
- **macOS.** Unzip the archive and drag the new **Ombrine** to your
  Applications folder; choose **Replace**. As with the first install, macOS
  may ask you to allow the app once in **System Settings › Privacy &
  Security**.

Start Ombrine and open `about:version` to see the new version.

## Your profile carries over

Your bookmarks, history, passwords, cookies, settings and open tabs are
kept in your profile folder, which is separate from the program (see
[Profiles](profiles-containers.md#find-your-profile-folder)). Replacing the
program doesn't touch it: the new version opens the same profile and picks
up where you left off.

Going back to an older version isn't guaranteed to work with a profile that
a newer one has used. Before a big update you can make a backup in
**Settings › You and your data › Back up and restore**
([how](profiles-containers.md#back-up-and-restore-a-profile)).

## Your own build

If you build Ombrine from source ([Building](building.md)), update the
source and build again:

```sh
git pull
go build -o ombrine ./cmd/browser
```

`about:version` shows the commit you built from. Without a release version
set at build time it says "development build", and its build date is the
time of the last commit, so the old-build note appears 180 days after that
commit. There is no `SHA256SUMS` to check for your own build: you trust the
source you built from. To check a release build against the source instead,
the release's `BUILDINFO.txt` has the exact build commands
([Releasing](releasing.md)).

## The HSTS preload list

Ombrine has a built-in list of sites that must always be opened over HTTPS
(the HSTS preload list). It is part of the program and is updated with each
release, so updating Ombrine also updates the list. `about:version` shows
how many hosts it has. Older versions could refresh the list from a release
server; that is gone, and a `HSTS Preload Update.json` file they left in
the profile is no longer read (you can delete it).
