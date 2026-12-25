# Getting started

This chapter shows you how to install Ombrine, choose your privacy settings
on the first start, and find your way around the toolbar.

## Install Ombrine

Ombrine is a single program with no installer. Download the archive for your
system from [GitHub Releases](https://github.com/ombrine/ombrine/releases),
unpack it and run the program. Each archive also holds `LICENSE`,
`README.md` and `THIRD_PARTY_NOTICES.md` (plus a `share/` folder with the
desktop entry and icons on Linux).

The desktop builds aren't code-signed, so Windows and macOS warn you the
first time you open them: Windows SmartScreen says the publisher is
unknown, and macOS Gatekeeper blocks the app as coming from an
unidentified developer. The steps below show how to get past the warning.
Before you do, you can check that the file you downloaded is the one the
release published, with the `SHA256SUMS` file next to it: see
[Verify the download](updates.md#verify-the-download). The Android APK is
signed with the project's release key, and the release notes give that
key's certificate fingerprint.

To build Ombrine from source instead, see [Building](building.md).

### Linux

1. Download `ombrine-VERSION-linux-amd64.tar.gz` (or
   `ombrine-VERSION-linux-arm64.tar.gz`).
2. Unpack it and run the program:

   ```sh
   tar xf ombrine-*-linux-amd64.tar.gz
   ./ombrine
   ```

3. Optional: move `ombrine` to a folder on your `PATH`, such as `~/bin`.

Ombrine works on X11 and on Wayland. It picks Wayland when
`WAYLAND_DISPLAY` is set. On GNOME and other Wayland desktops without
server-side title bars, Ombrine draws its own minimize, maximize and close
buttons and supports moving from the tab strip and resizing from the window
edges.

This build uses the system's VA-API library (libva), when there is one, to
decode video in hardware, so it needs a glibc-based distribution. The
`linux-amd64-static` and `linux-arm64-static` archives run anywhere,
including on musl-based systems such as Alpine, but they use no hardware
video (so no H.264 video) and no GPU for WebGL (WebGL is drawn in
software).

To add Ombrine to your applications menu, copy `ombrine` to a folder on
your `PATH` (such as `~/.local/bin`) and copy the archive's `share/` folder
into `~/.local/share/`:

```sh
cp -r share/* ~/.local/share/
```

If you built Ombrine from source, see [Releasing](releasing.md#icons)
(`cmd/mkicons -xdg`).

### Windows

1. Download `ombrine-VERSION-windows-amd64.zip` (or
   `ombrine-VERSION-windows-arm64.zip`).
2. Right-click the file, choose **Extract All**, and open the folder.
3. Double-click `ombrine.exe`. If Windows SmartScreen says it protected your
   PC (the publisher is unknown because the program isn't code-signed),
   click **More info**, then **Run anyway**.

You need Windows 10 or later.

### macOS

1. Download `ombrine-VERSION-macos.zip` (one app for Apple silicon and
   Intel Macs).
2. Double-click it to unzip it, and drag **Ombrine** to your
   Applications folder.
3. Open Ombrine from Applications. The app isn't signed or notarized with
   Apple, so Gatekeeper blocks the first launch: macOS 15 and later say
   Apple could not verify that Ombrine is free of malware, earlier versions
   that it comes from an unidentified developer.
   - In that dialog, click **Done** (**Cancel** on older versions), not
     **Move to Trash**.
   - Then open **System Settings › Privacy & Security** (on macOS 12:
     System Preferences › Security & Privacy › General), find the message
     about Ombrine, click **Open Anyway** and confirm. This works on every
     version, and is the only way on macOS 15 and later.
   - On macOS 14 and earlier you can instead right-click (or
     Control-click) **Ombrine** in Applications, choose **Open**, then
     click **Open** in the dialog.

   After that, Ombrine opens like any other app.

You need macOS 12 or later. The first time a site asks for the camera,
microphone or screen, macOS asks you to allow Ombrine too.

### Android

Ombrine for Android is an early preview. It is not on the Play Store; you
install the APK yourself.

You need Android 10 or later on a 64-bit phone or tablet (arm64), a
Chromebook, or an x86_64 emulator.

**Install with adb**, from a computer:

1. On the phone, turn on **Developer options**: in **Settings › About
   phone**, tap **Build number** seven times. Then turn on **Settings ›
   System › Developer options › USB debugging**.
2. On the computer, install `adb` (Android's
   [platform tools](https://developer.android.com/tools/releases/platform-tools)),
   and connect the phone with a USB cable. Accept the "Allow USB
   debugging?" prompt on the phone.
3. Download `ombrine-VERSION-android.apk` and install it:

   ```sh
   adb devices                      # the phone should be listed as "device"
   adb install ombrine-VERSION-android.apk
   ```

   To update, use `adb install -r` with the new APK. Your bookmarks,
   history and settings are kept. Android accepts the update only if the
   new APK is signed with the same key as the installed one (see
   [Updating Ombrine](updates.md#replace-the-program)).

**Install without a computer:** open the APK on the phone (for example
from your downloads), and allow your file manager or browser to
**install unknown apps** when Android asks.

To make Ombrine your default browser, go to **Settings › Apps › Default
apps › Browser app**.

To remove it, press and hold its icon and choose **Uninstall**, or run
`adb uninstall org.ombrine.browser`.

What works in this preview:

- browsing, typing (with the system keyboard), tabs, bookmarks and history;
- tap, long press (the context menu), scrolling and fling;
- rotation, and dark mode following the system;
- downloads: each finished download also goes to your Downloads folder,
  where the Files app and other apps find it;
- uploading files from your phone or from other apps (the system file
  picker);
- a phone layout: one toolbar row, a tab switcher (the tab-count button)
  and the menu as a sheet from the bottom;
- mobile pages: sites get the mobile version, and pages without one are
  shown fitted to the screen; zoom with two fingers or a double tap.
  **Desktop site** in the menu shows the desktop version.
- video on the phone's hardware decoders; on sites allowed to use them
  (YouTube is), a playing video is shown on its own hardware layer behind
  the page, for smooth playback at low battery use. Videos inside frames,
  and videos a page draws into a canvas, are shown the ordinary way;
- private tabs (from the ☰ menu or the tab switcher): kept in memory only,
  dropped when the last private tab closes, with screenshots blocked while
  a private tab is on screen;
- video calls with the phone's camera and microphone: Android asks for
  camera or microphone permission only when a page uses them, and releases
  the hardware when the call ends or Ombrine goes to the background.

See [android/README.md](../android/README.md) for the status.

## Choose your privacy settings on the first start

The first time you start Ombrine with a new profile, it opens the welcome
page. Until you act on it, Ombrine connects nowhere: it downloads no list and
no dictionary and looks up no address.

![The welcome page, with the three starting points](images/welcome.png)

Under **Choose a starting point**, pick one of three sets of privacy
settings:

| Starting point | What it does |
|---|---|
| **Strict** (Recommended, the default) | Blocks ads and trackers and third-party cookies, sends Global Privacy Control, and turns on HTTPS-Only mode and secure DNS. A few sites may need an exception, such as cross-site sign-ins or plain HTTP pages. |
| **Balanced** | Blocks ads and trackers, keeps third-party cookies separate per site, and sends Global Privacy Control. Nearly every site works. |
| **Chrome-like** | Like a default Chrome: ads, trackers and third-party cookies are allowed and no Global Privacy Control signal is sent. The least private. |

Each card also says what that starting point downloads, and from where:
Strict and Balanced download the ad, tracker, phishing and malware lists
from `easylist.to`, GitHub (uBlock Origin) and GitLab, and refresh them
when the lists ask; Chrome-like downloads only the phishing and malware
lists; Strict also uses secure DNS through Cloudflare.

All three warn about phishing and malware sites, using lists kept on your
computer; you can turn that off in Settings. A new profile starts in Strict
even if you don't click anything. You can
change any of these settings later in Settings. To see the welcome page
again, open the ☰ menu and choose **Welcome and tour**.

None of the starting points changes JavaScript: it runs unless you limit it,
per site with the JavaScript button or for every site in Settings. See
[JavaScript](javascript.md).

The welcome page makes no network request, and Ombrine sends no telemetry.
For the details of each setting, see
[Privacy and security](privacy-security.md).

When you're ready, click **Start browsing**: that keeps the settings shown
and starts the downloads. Choosing a starting point, or opening a site
yourself (typing an address, a bookmark, a link), also starts them. If you
close Ombrine without doing any of these, nothing was downloaded and the
welcome page opens again next time. See [Privacy statement](privacy.md).

## Bring your bookmarks and passwords

Ombrine doesn't import anything on its own: it never reads other browsers'
data. To bring your data over, export it from your old browser first:

- **Bookmarks:** export them to an HTML file from Chrome, Firefox, Safari or
  Edge. In Ombrine, press Ctrl+Shift+O to open the Bookmarks page, and under
  **Import and export**, type the file's full path and click **Import**.
- **Passwords:** export them to a CSV file, then import it on the
  Passwords page. See
  [Import passwords from a CSV file](passwords.md#import-passwords-from-a-csv-file).

## Take the toolbar tour

![The toolbar: tabs, back, forward, reload, address bar, star, shield,
JavaScript button, pin, theme, AI assistant and menu](images/toolbar.png)

From left to right:

- **Tabs** sit at the top. Click **+** to open a new tab. The **˅** button
  at the right end searches your open tabs (Ctrl+Shift+A). To show tabs in
  a list on the left instead, see
  [Use vertical tabs](browsing.md#use-vertical-tabs).
- **Back**, **Forward** and **Reload**.
- **The address bar** takes addresses and searches. The icon at its left
  shows whether the connection is secure; click it to see the site's
  information and permissions. The page icon at its right opens
  [reader view](browsing.md#read-in-reader-view) when the page has an
  article.
- **The star** bookmarks the page (Ctrl+D).
- **The shield** counts the ads and trackers blocked on the page. Click it
  to see what was blocked or to turn blocking off for the site. See
  [Content blocker](content-blocker.md).
- **The JavaScript button** shows the site's JavaScript level and the
  number of scripts that didn't run. Click it, or press Ctrl+Shift+S, to
  choose Blocked, First-party only or Allowed for the site in this tab.
  **The pin** next to it remembers that choice for the site.
- **The theme button** switches between light, dark and the system's
  setting, and can force dark colors on pages.
- **The AI assistant** button opens the assistant panel (Ctrl+Shift+Y). It
  does nothing until you add a model provider. See
  [AI assistant](assistant.md).
- **Downloads** appears once a download starts, with its progress.
- **The ☰ menu** has new tabs and windows, history, bookmarks, downloads,
  zoom, save, print, find, **Welcome and tour**, **Settings** and **Exit**.

![The ☰ menu](images/menu.png)

To hide buttons you don't use, right-click the toolbar and turn them off
under **Show in toolbar**. The same choices are in Settings › Appearance ›
Toolbar.

In a private window, a **Private** label appears in the toolbar. In a
container tab, the label shows the container's name.

## Change the language

Ombrine's menus, settings, messages and error pages are available in
English, French (Français), Spanish (Español), German (Deutsch), Italian
(Italiano), Brazilian Portuguese (Português), Russian (Русский),
Japanese (日本語), Korean (한국어) and Simplified Chinese (简体中文). The
languages after Spanish are machine translated: some wording may be odd,
and newer text may still show in English. By default the interface follows your system's language: the display language in Windows, the preferred
languages in macOS, the system language on Android, and `LANGUAGE`,
`LC_ALL`, `LC_MESSAGES` or `LANG` on Linux. If your system uses another
language, Ombrine uses English.

To choose a language yourself, open Settings › Appearance › **Language of
Ombrine** and pick **Automatic** or a language, listed by its own name. The settings page and the toolbar switch right away; restart
Ombrine to switch the remaining menus and dialogs. The choice is saved in
your profile.

This only changes Ombrine itself. Web pages keep their own language. The
languages Ombrine asks sites for (Accept-Language) still follow the
system, or the `-lang` option: see [Command line](command-line.md). To
try another interface language for one run, start Ombrine with
`-ui-lang fr` (or `en`, `es`, `de`, `it`, `pt-BR`, `ru`, `ja`, `ko`,
`zh-CN`).

## Next steps

- [Browse the web](browsing.md): tabs, bookmarks, history, zoom and reader
  view.
- [Keyboard shortcuts](shortcuts.md).
- [Troubleshooting](troubleshooting.md) if a page doesn't work.
