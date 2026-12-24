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
  - Linux: `ombrine-VERSION-linux-amd64.tar.gz` or
    `ombrine-VERSION-linux-arm64.tar.gz`, or the static build
    `ombrine-VERSION-linux-amd64-static.tar.gz` or
    `ombrine-VERSION-linux-arm64-static.tar.gz`;
  - Windows: `ombrine-VERSION-windows-amd64.zip` or
    `ombrine-VERSION-windows-arm64.zip`;
  - macOS: `ombrine-VERSION-macos.zip` (one app for Apple silicon and
    Intel Macs);
  - Android: `ombrine-VERSION-android.apk`;
- `SHA256SUMS` (the SHA-256 checksum of every file of the release).

Read the release notes too: they say when a release fixes a security
problem.

## Verify the download

`SHA256SUMS` lists the SHA-256 checksum of every file of the release.
Checking your download against it shows that the file wasn't corrupted or
changed on the way, for example by a broken mirror, a proxy or a cache.
It doesn't protect against a compromised GitHub account or release page,
because whoever can replace the archive there can replace `SHA256SUMS`
too. `SHA256SUMS` itself is not signed: there is no release key to
check.

Run the commands in the folder you downloaded to.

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

The two hashes must be the same. Anything else means the file is not the
one that was published: don't use it, and download it again.

Replace `VERSION` with the release's version number, for example `0.2.0`.

As an optional extra check: if the release notes on GitHub also show the
checksum of your file, compare it with the one you computed. It's the
same release page, so this mostly catches a mix-up of files, not a
compromised account.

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
- **Android.** Install the new APK over the old one, with
  `adb install -r ombrine-VERSION-android.apk` or by opening it on the
  phone (see [Getting started](getting-started.md#android)). Android
  installs an update only if it is signed with the same key as the app
  you have. If it refuses (adb says `INSTALL_FAILED_UPDATE_INCOMPATIBLE`),
  the new APK was signed with another key, for example a development
  build: find out where it comes from before you do anything else.
  Uninstalling the old app would let it install, but it also deletes
  Ombrine's data on the phone (bookmarks, history, settings).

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
