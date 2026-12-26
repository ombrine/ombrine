# Installing Ombrine on iPhone and iPad

Ombrine for iPhone and iPad (iOS and iPadOS 15.0 or later) is not on the
App Store. With each release, the project publishes an **unsigned `.ipa`
file** for 64-bit iPhone and iPad (`arm64`) on
[GitHub Releases](https://github.com/ombrine/ombrine/releases), next to
the Android APK and listed in `SHA256SUMS`.

Because the `.ipa` is unsigned, iOS will not install it directly. You
sign it yourself with your own Apple ID (called **Apple Account** on
iOS 18 and later) using a sideloading tool or Xcode. This works anywhere,
including in the EU; see [AltStore PAL in the EU](#altstore-pal-in-the-eu)
below for why EU alternative app marketplaces cannot install unsigned
`.ipa` files.

## What works in the first version

The first native iOS version is an early preview:

- **Works:** browsing, tabs, bookmarks, history, saved passwords (wrapped
  with the iOS Keychain), dark mode, portrait and landscape rotation,
  file uploads, share sheet, content blocker, reader view, and left-edge
  swipe to go back.
- **Not yet supported:** sound, camera, microphone, system notifications
  (in-browser toasts are used instead), and saving downloads to the Files
  app.
- **Graphics and video:** WebGL runs in software (no GPU WebGL); H.264
  and HEVC video do not play.

## Download and verify the `.ipa`

On [GitHub Releases](https://github.com/ombrine/ombrine/releases),
download two files from the newest release into the same folder:

- `ombrine-VERSION-ios-unsigned.ipa`
- `SHA256SUMS`

Replace `VERSION` with the release version, for example `0.2.0`.

Before you sign or install the `.ipa`, check its SHA-256 hash against
`SHA256SUMS`. This confirms the file was not corrupted or modified in
transit (for example by a proxy, mirror, or cache). `SHA256SUMS` itself
is not signed; see [Verify the download](updates.md#verify-the-download)
for what it does and does not protect against.

Run the command for your computer in the folder where you saved both
files:

**macOS** (Terminal):

```sh
grep ' ombrine-VERSION-ios-unsigned.ipa$' SHA256SUMS | shasum -a 256 -c
```

**Linux** (terminal):

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

Both commands must print `OK` for `ombrine-VERSION-ios-unsigned.ipa`.

**Windows** (PowerShell):

```powershell
(Get-FileHash .\ombrine-VERSION-ios-unsigned.ipa -Algorithm SHA256).Hash.ToLower()
Select-String 'ombrine-VERSION-ios-unsigned.ipa' .\SHA256SUMS
```

The two hex hashes must match exactly. If they do not, delete the file
and download it again; do not sign or install it.

## Before you install: Apple limits and iOS settings

Every method below is subject to Apple's signing rules and two iOS
security settings.

### Free Apple ID vs. paid Apple Developer account

- **Free Apple ID:** apps you sign expire after **7 days** and stop
  opening until you refresh (re-sign) them. Apple also limits each
  device to **3 active sideloaded apps** at a time and **10 App IDs**
  per rolling 7-day window.
- **Paid Apple Developer Program ($99/year):** apps stay valid for
  **1 year**, and the 3-app limit does not apply.

### Choose a method

| Method | Computer needed | Computer OS | Refreshes without a computer | Free-account slots left for your apps |
|---|---|---|---|---|
| [AltStore Classic](#altstore-classic) | Yes (install and refresh) | macOS, Windows | No (Wi-Fi or USB with AltServer) | 2 (AltStore takes 1 of 3) |
| [SideStore](#sidestore) | Setup only | macOS, Windows, Linux | Yes (Wi-Fi + local VPN) | 2 (SideStore takes 1 of 3) |
| [Sideloadly](#sideloadly) | Yes (install and refresh) | macOS, Windows | No (Wi-Fi daemon or USB) | 3 (no store app on device) |
| [Xcode (from source)](#xcode-build-from-source) | Yes (build and refresh) | macOS | No (rebuild over USB) | 3 (no store app on device) |

### Enable Developer Mode (iOS 16 and later)

iOS 16 and later require **Developer Mode** to run locally signed apps.
The setting is hidden until your iPhone or iPad has been paired with
Xcode or has a sideloaded app installed, so if you don't see it yet,
install the app first and come back to these steps:

1. Open **Settings › Privacy & Security**.
2. Scroll to the bottom and tap **Developer Mode**.
3. Turn on **Developer Mode** and tap **Restart** when prompted.
4. After the device restarts, unlock it, tap **Turn On** (or **Enable**)
   in the confirmation dialog, and enter your passcode.

### Trust the developer profile

The first time you install an app signed with your Apple ID, iOS blocks
it with an "Untrusted Developer" message until you trust your profile.
Your iPhone or iPad needs an internet connection once for this step so
iOS can verify the certificate with Apple.

1. Open **Settings › General › VPN & Device Management**.
2. Under **Developer App**, tap your Apple ID.
3. Tap **Trust** (on iOS 18 and later, tap **Allow & Restart** and
   confirm after the restart).

You only need to do this once per Apple ID on the device.

## AltStore Classic

[AltStore Classic](https://altstore.io) installs an on-device store app
from your computer (using **AltServer**) and refreshes sideloaded apps
over Wi-Fi whenever your computer is awake on the same network.

### AltStore PAL in the EU

If you are in the European Union, you may have seen **AltStore PAL**
(Apple's DMA alternative app marketplace for iOS 17.4 and later). Apple
requires every app distributed through an EU alternative marketplace to
be **notarized by Apple**. Because of that rule, **AltStore PAL does
not accept arbitrary or unsigned `.ipa` files.**

To install Ombrine's unsigned `.ipa` in the EU, use **AltStore Classic**
below, or one of the other methods on this page.

### What you need

- **Computer:** a Mac running **macOS 11 or later**, or a PC running
  **Windows 10 or later**. (AltServer does not support Linux.)
  - On **Windows**, install **iTunes from the Microsoft Store** (iCloud
    is no longer required by current AltServer versions).
  - On **macOS 14 (Sonoma) and later**, AltServer 1.7 and later no
    longer need the Apple Mail plug-in.
- **USB cable** for the initial setup (and optional later refreshes).
- **Apple ID:** free (7-day expiry, 3-app limit) or paid Apple Developer
  account (1-year expiry, no 3-app limit).
- **Same Wi-Fi network** for wireless refreshes.

### Steps

1. Download and install **AltServer** from
   [altstore.io](https://altstore.io) on your Mac or Windows PC, and
   start it (it lives in the macOS menu bar or Windows system tray).
2. Connect your iPhone or iPad to your computer with a USB cable, unlock
   it, and tap **Trust** if asked.
3. Enable Wi-Fi sync so AltStore can refresh wirelessly later:
   - **macOS:** open **Finder**, select your device in the sidebar, and
     turn on **Show this iPhone/iPad when on Wi-Fi**.
   - **Windows:** open **iTunes**, select your device, and turn on
     **Sync with this iPhone/iPad over Wi-Fi**.
4. Click the AltServer icon, choose **Install AltStore**, select your
   device, and sign in with your Apple ID when prompted.
5. On your iPhone or iPad, turn on **Developer Mode** (iOS 16+,
   **Settings › Privacy & Security › Developer Mode**) and trust your
   developer profile (**Settings › General › VPN & Device Management ›
   Developer App**). See [Before you install](#before-you-install-apple-limits-and-ios-settings).
6. Copy the verified `ombrine-VERSION-ios-unsigned.ipa` to your iPhone
   or iPad (for example via AirDrop, Finder/iTunes file sharing, or
   iCloud Drive) so it is in the **Files** app.
7. Open **AltStore** on your iPhone or iPad, go to **My Apps**, tap
   **+**, and select `ombrine-VERSION-ios-unsigned.ipa`. Sign in with
   your Apple ID if prompted.

You can also push an `.ipa` straight from AltServer without installing
the AltStore app (hold **Option** on macOS or **Shift** on Windows while
clicking the AltServer icon, then choose **Sideload .ipa…**), but
direct-sideloaded apps are not refreshed automatically by AltStore.

### 7-day expiry and refresh

- **Free Apple ID:** both AltStore and Ombrine expire after **7 days**.
  AltStore refreshes them automatically in the background when your
  device and your computer (running AltServer) are on the same Wi-Fi
  network. You can also open AltStore › **My Apps** and tap **Refresh
  All** over Wi-Fi or USB. If an app has already expired, refresh it
  over USB (or reinstall AltStore from AltServer if AltStore expired).
- **Paid Apple Developer account:** apps stay valid for **1 year**.

### 3-app limit

With a free Apple ID, **AltStore counts as 1 of your 3 active apps**,
leaving **2 slots** for other apps (Ombrine plus one more). AltStore lets
you **deactivate** an app in **My Apps** to free a slot without deleting
its saved data, then reactivate it later. A paid Apple Developer account
has no 3-app limit.

## SideStore

[SideStore](https://sidestore.io) is a fork of AltStore that refreshes
apps directly on your iPhone or iPad over Wi-Fi, with no computer needed
after the initial setup. It is also the only `.ipa` signing tool here
that supports **Linux** for the initial setup.

### What you need

- **iPhone or iPad:** iOS or iPadOS **15.0 or later** with a device
  passcode set.
- **Computer (initial setup only):** **Windows 8 or later** (64-bit,
  with iTunes installed), **macOS 10.13 (High Sierra) or later**, or
  **Linux**.
- **USB cable** for the initial setup.
- **Apple ID:** free (7-day expiry, 3-app limit) or paid Apple Developer
  account (1-year expiry, no 3-app limit).
- **Wi-Fi connection:** cellular data does not work for SideStore
  installs or refreshes.
- **LocalDevVPN** (or **StosVPN**) from the iOS App Store. SideStore
  uses this local loopback VPN (replacing the older WireGuard setup) so
  it can talk to your device's own signing service without a computer;
  it does not send your browsing traffic to a remote VPN server.

### Steps

1. On your iPhone or iPad, install **LocalDevVPN** from the App Store,
   open it, tap **Connect**, and tap **Allow** when iOS asks to add a
   VPN configuration. (You only need to turn it on when installing,
   updating, or refreshing apps in SideStore.)
2. On your computer, download **iloader** by following the official
   [SideStore getting started guide](https://docs.sidestore.io). On
   Windows, make sure iTunes is installed first so your PC recognizes
   the device.
3. Connect your iPhone or iPad by USB, unlock it, and tap **Trust** if
   asked.
4. Open **iloader**, sign in with your Apple ID, select your device, and
   choose **Install SideStore**. `iloader` installs SideStore and places
   the device's pairing file (`.mobiledevicepairing`) on it. Disconnect
   the cable once it finishes.
5. On your iPhone or iPad, turn on **Developer Mode** (iOS 16+,
   **Settings › Privacy & Security › Developer Mode**) and trust your
   developer profile (**Settings › General › VPN & Device Management ›
   Developer App**). See [Before you install](#before-you-install-apple-limits-and-ios-settings).
6. Connect your iPhone or iPad to **Wi-Fi** and turn on **LocalDevVPN**.
7. Open **SideStore**, sign in with the same Apple ID, and refresh
   SideStore once in **My Apps** if prompted.
8. Save the verified `ombrine-VERSION-ios-unsigned.ipa` in the **Files**
   app on your device. In SideStore, go to **My Apps**, tap **+**, and
   select `ombrine-VERSION-ios-unsigned.ipa`.

### 7-day expiry and refresh

- **Free Apple ID:** both SideStore and Ombrine expire after **7 days**.
  To refresh without a computer, connect to **Wi-Fi**, turn on
  **LocalDevVPN**, open SideStore › **My Apps**, and tap **Refresh All**
  (or the remaining-days button next to each app). Turn LocalDevVPN back
  off afterward if you like.
- **Pairing file:** an iOS update or device restore can invalidate the
  pairing file. If SideStore reports a pairing file error, reconnect
  your device to your computer once and generate a new pairing file with
  `iloader`.
- **Paid Apple Developer account:** apps stay valid for **1 year**.

### 3-app limit

With a free Apple ID, **SideStore counts as 1 of your 3 active apps**,
leaving **2 slots** for other apps (Ombrine plus one more). A paid Apple
Developer account removes the 3-app limit.

## Sideloadly

[Sideloadly](https://sideloadly.io) runs on your Mac or Windows PC and
installs `.ipa` files straight onto your iPhone or iPad without placing
a store app on the device.

### What you need

- **Computer:** **macOS 10.12 or later**, or **Windows 7 or later**
  (32-bit or 64-bit). Sideloadly does not support Linux.
  - On **Windows**, install the **direct web versions of iTunes and
    iCloud** from Apple's website (linked from sideloadly.io). The
    Microsoft Store versions do not work with Sideloadly; uninstall them
    first if present.
- **USB cable** for the initial install (and optional later refreshes).
- **Apple ID:** free (7-day expiry, 3-app limit) or paid Apple Developer
  account (1-year expiry, no 3-app limit).

### Steps

1. Download and install **Sideloadly** from
   [sideloadly.io](https://sideloadly.io).
2. Connect your iPhone or iPad by USB, unlock it, and tap **Trust** if
   asked.
3. Optional, for automatic Wi-Fi refreshes: enable Wi-Fi sync for your
   device in **Finder** (macOS: **Show this iPhone/iPad when on Wi-Fi**)
   or **iTunes** (Windows: **Sync with this iPhone/iPad over Wi-Fi**).
4. Open Sideloadly and verify your device appears under **iDevice**.
5. Drag the verified `ombrine-VERSION-ios-unsigned.ipa` onto the IPA
   icon (or click the icon to browse for it).
6. Enter your Apple ID in the **Apple Account** field. Leave the bundle
   ID unchanged (`org.ombrine.browser`) so future updates keep your
   profile.
7. If you want automatic wireless refreshes, open **Advanced options**
   and make sure **Automatic Refresh** is enabled.
8. Click **Start** and enter your Apple ID password (and two-factor
   code) when prompted. Wait until Sideloadly shows **Done**.
9. On your iPhone or iPad, turn on **Developer Mode** (iOS 16+,
   **Settings › Privacy & Security › Developer Mode**) and trust your
   developer profile (**Settings › General › VPN & Device Management ›
   Developer App**). See [Before you install](#before-you-install-apple-limits-and-ios-settings).

### 7-day expiry and refresh

- **Free Apple ID:** Ombrine expires after **7 days**. With **Automatic
  Refresh** enabled, the **Sideloadly Daemon** (in the macOS menu bar or
  Windows system tray) refreshes enrolled apps over Wi-Fi before they
  expire, as long as your computer is awake and both devices are on the
  same Wi-Fi network. You can also trigger a refresh from the daemon
  menu, or plug the device in by USB and click **Start** again with the
  same Apple ID and bundle ID.
- **Paid Apple Developer account:** apps stay valid for **1 year**.

### 3-app limit

Because Sideloadly does not install a companion app on your iPhone or
iPad, **all 3 active slots** on a free Apple ID remain available for
your apps. A paid Apple Developer account removes the 3-app limit.

## Xcode (build from source)

If you have a Mac and prefer not to enter your Apple ID into any
third-party signing tool, you can build Ombrine from source with
`ios/build.sh` and sign it directly in Xcode.

### What you need

- **Computer:** a Mac running macOS with **Xcode** (free from the Mac
  App Store). Windows and Linux cannot run Xcode.
- **Go toolchain:** the version listed in `go.mod` (see
  [Building Ombrine](building.md#what-you-need)). Unlike desktop builds,
  building for iOS uses cgo (Xcode's iOS SDK provides the C toolchain).
- **USB cable** to connect your iPhone or iPad.
- **Apple ID:** a free Apple ID (Xcode's **Personal Team**: 7-day
  expiry, 3-app limit) or a paid Apple Developer Program account (1-year
  expiry, no 3-app limit).

### Steps

1. Clone the repository and build the Go library and unsigned `.ipa`
   with `ios/build.sh`:

   ```sh
   git clone https://github.com/ombrine/ombrine.git
   cd ombrine
   TARGETS=device ./ios/build.sh
   ```

2. Open `ios/Ombrine.xcodeproj` in **Xcode** (with `OMBRINE_LIB_DIR`
   pointing to `ios/out/lib/iphoneos`, which `ios/build.sh` populates).
3. Add your Apple ID in **Xcode › Settings › Accounts** (click **+** ›
   **Apple Account**).
4. Select the Ombrine app target, open the **Signing & Capabilities**
   tab, check **Automatically manage signing**, and choose your
   **Personal Team** (or your paid developer team) under **Team**.
5. Check the **Bundle Identifier**:
   - The default is `org.ombrine.browser`.
   - Apple requires every App ID to be unique across developer teams. If
     Xcode says `org.ombrine.browser` cannot be registered to your team,
     change it to your own reverse-domain identifier (for example,
     `com.example.ombrine`) and keep using that exact identifier on
     every future rebuild so your Ombrine profile stays intact.
6. Connect your iPhone or iPad by USB, unlock it, and tap **Trust** if
   asked. Select your device as the run destination in Xcode's toolbar.
7. Press **⌘R** (or click the **Run** button) to build, sign, and
   install Ombrine on your device.
8. On your iPhone or iPad, turn on **Developer Mode** (iOS 16+,
   **Settings › Privacy & Security › Developer Mode**) and trust your
   developer profile (**Settings › General › VPN & Device Management ›
   Developer App**). See [Before you install](#before-you-install-apple-limits-and-ios-settings).

### 7-day expiry and refresh

- **Free Apple ID (Personal Team):** the provisioning profile expires
  after **7 days**, after which Ombrine will not open. Xcode does not
  auto-refresh free profiles; reconnect your device to your Mac and run
  the project again (**⌘R**) to re-sign it.
- **Paid Apple Developer account:** development provisioning profiles
  last up to **1 year**.

### 3-app limit

With a free Personal Team, Apple allows up to **3 active sideloaded
apps** on a device (up to 3 registered devices per platform, and 10 App
IDs per 7 days). Because Xcode does not install a store app on your
device, **all 3 slots** remain available. A paid Apple Developer account
removes the 3-app limit.

## Updating Ombrine

Ombrine has **no auto-updater** and never checks for new versions (see
[Updating Ombrine](updates.md) for how to watch GitHub Releases and
check `about:version`).

To update Ombrine on iPhone or iPad:

1. Download the new `ombrine-VERSION-ios-unsigned.ipa` and `SHA256SUMS`
   from [GitHub Releases](https://github.com/ombrine/ombrine/releases)
   and [verify the SHA-256 hash](#download-and-verify-the-ipa). (If you
   build with Xcode, run `git pull` and rebuild with `ios/build.sh`.)
2. **Do not uninstall the old Ombrine app.** Deleting an app on iOS
   permanently removes its data container (bookmarks, history, settings,
   and saved tabs).
3. Install the new `.ipa` **over the existing app** using the **same
   signing tool** and the **same Apple ID**.

Your Ombrine profile carries over as long as the installed app keeps the
same bundle ID (`org.ombrine.browser`, or the custom bundle ID you chose
in Xcode). Note that AltStore and SideStore automatically append your
Apple Team ID to `org.ombrine.browser` when signing; as long as you keep
using the same tool and Apple ID, the bundle ID stays the same and the
update overwrites the old app in place. Switching to a different signing
tool or Apple ID can change the bundle ID and install a separate copy
with an empty profile.

## Privacy and security

- **Your Apple ID is used only by the signing tool.** The tool signs in
  to Apple's developer servers to create a signing certificate and
  provisioning profile for your device. Ombrine itself never sees your
  Apple ID, never contacts Apple, and sends no telemetry.
- **Prefer tools you trust.** You are giving your Apple ID credentials
  to the signing tool you pick:
  - **Xcode** is Apple's own tool, with no third-party code between you
    and Apple.
  - **AltStore Classic** and **SideStore** are open-source. AltServer
    generates Apple's signing headers (Anisette data) locally on your
    computer; SideStore uses a remote Anisette server by default (its
    documentation states no Apple ID credentials are sent to Anisette
    servers, and you can self-host your own).
  - **Sideloadly** is closed-source and uses a remote Anisette server by
    default (with a local Anisette option).
  - If you prefer not to enter your main Apple ID into a third-party
    tool, you can use a separate Apple ID for sideloading.
- **Verify the hash first.** Always download Ombrine from the official
  [GitHub Releases](https://github.com/ombrine/ombrine/releases) page
  and check `SHA256SUMS` before signing the `.ipa`. Once you sign an
  `.ipa` with your own certificate, iOS trusts whatever is inside it.
- **Device sandbox.** Turning on Developer Mode allows locally signed
  apps to run on your device, which slightly relaxes iOS's default
  restrictions. Ombrine still runs inside the iOS app sandbox, isolated
  from other apps.
