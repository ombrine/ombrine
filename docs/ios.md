<!-- DRAFT for a later release: not linked from the manual. The LAN setup needs pairing and HTTPS
     first (the relay token must not be readable by other devices on the network). -->

# Ombrine on an iPhone or iPad

There is no Ombrine app for iOS or iPadOS. You can still use Ombrine on
an iPhone or iPad: the web version of Ombrine runs inside a Safari tab,
served by a computer on your home network. Nothing is installed on the
iPhone or iPad, and nothing goes through the App Store.

This is a preview. It is slower than Ombrine on a computer, and it keeps
nothing once you close the tab.

## How it works

The web version is the whole browser compiled to WebAssembly. Safari
runs it and Ombrine draws its window, tabs and pages into the Safari tab.

A web page can't open network connections of its own, so a small relay
program on your computer opens them for it. Ombrine still does all its
own work: it builds the HTTPS connection, checks the certificate and
encrypts everything before the data leaves the Safari tab. The relay
only passes encrypted bytes along, and it can't read your pages or your
passwords.

Two programs run on your computer:

- `wasmdemo` serves the web version to Safari;
- `wsproxy` is the relay.

## What you need

- A computer running Linux, macOS or Windows, on the same network as
  your iPhone or iPad (the same Wi-Fi at home).
- The web archive for that computer from the
  [GitHub Releases page](https://github.com/ombrine/ombrine/releases):
  `ombrine-VERSION-web-linux-amd64.tar.gz`,
  `ombrine-VERSION-web-linux-arm64.tar.gz`,
  `ombrine-VERSION-web-macos.zip` or
  `ombrine-VERSION-web-windows-amd64.zip`. Check it against
  `SHA256SUMS` as for any download (see [Updating Ombrine](updates.md)).
- A recent Safari (tested with iPadOS 18).

## Start it

1. Unpack the archive and open a terminal in its folder.
2. Find your computer's address on your network, for example
   `192.168.1.20`. On Linux, `ip -4 addr` shows it; on macOS, System
   Settings > Wi-Fi > Details; on Windows, `ipconfig`.
3. Choose a secret token: any long random word. The relay only serves
   pages that know it.
4. Start the relay and the server, with your address and token in place
   of the examples:

   ```sh
   ./wsproxy -addr 192.168.1.20:8090 -token MY-SECRET-TOKEN \
       -origin http://192.168.1.20:8080 &
   ./wasmdemo -addr 192.168.1.20:8080 -wasm browser.wasm.gz \
       -proxy ws://192.168.1.20:8090/dial -token MY-SECRET-TOKEN
   ```

   On Windows, use `wsproxy.exe` and `wasmdemo.exe`, each in its own
   Command Prompt window, and put each command on one line.
5. On the iPhone or iPad, open Safari and go to
   `http://192.168.1.20:8080/`.

The first start downloads about 35 MB from your computer, which takes a
few seconds on Wi-Fi. Then Ombrine opens with a demo page. Type an
address in Ombrine's own address bar, not in Safari's.

To get a full-screen icon, tap the Share button in Safari, then **Add to
Home Screen**.

If your computer has a firewall, allow incoming connections on ports
8080 and 8090 from your home network.

## Using it

- Tap to click, drag or flick with one finger to scroll, pinch with two
  fingers to zoom, and press and hold for the menu that a right-click
  opens.
- Tap a text field to bring up the keyboard.
- Ombrine's own toolbar, tabs and menus work as on a computer.

## Privacy

- Your profile lives in memory only: history, cookies, bookmarks and
  saved passwords are gone when you close or reload the Safari tab.
- Sites see your computer's internet address, as when you browse on the
  computer itself.
- The relay sees which sites you connect to (their names and
  addresses), but not what you send or receive.
- Keep the token secret, and don't make the relay reachable from the
  internet: anyone with the token could use your computer to browse.
  The relay refuses connections to your home network's own devices.
- `wasmdemo` hands the token only to its own page, never to other
  sites. Don't forward ports 8080 or 8090 on your router.

## Limits

- **Slower:** WebAssembly in a Safari tab runs on one thread, so a heavy
  page can make the tab pause while it loads.
- **No sound, camera or microphone,** and no downloads to the device.
- **Fonts:** Chinese, Japanese, Korean, Arabic and other scripts beyond
  the built-in fonts show as boxes, unless the page brings its own web
  fonts.
- **Nothing is saved** between visits (see Privacy above).
- **Memory:** an iPhone may close the Safari tab if a page uses a lot of
  memory. Close other Safari tabs if that happens.

For developers, `cmd/wasmdemo/README.md` describes every option of the
two programs.
