# Troubleshooting

This chapter helps when something doesn't work. Start with the section that
matches what you see.

## A page doesn't work

Ombrine's privacy settings sometimes get in a site's way. Try these steps
in order, and reload the page after each one:

1. **Check the JavaScript button.** If it's struck through or half filled,
   some of the page's scripts didn't run. Click it, or press Ctrl+Shift+S,
   and choose **Allowed**. Click the pin next to it to remember the choice
   for the site. See [JavaScript](javascript.md).
2. **Check the shield.** The content blocker may have blocked something the
   page needs. Click the shield and turn blocking off for the site. See
   [Fix a site that breaks](content-blocker.md#fix-a-site-that-breaks).
3. **Check your privacy settings.** With the Strict starting point,
   third-party cookies are blocked, which can break sign-ins that go through
   another site, and HTTPS-Only mode warns before plain `http:` pages. See
   [Fix a cross-site sign-in](privacy-security.md#fix-a-cross-site-sign-in)
   and [Use HTTPS-Only mode](privacy-security.md#use-https-only-mode).
4. **Try a private window** (Ctrl+Shift+N). It starts with no cookies or
   site data. If the page works there, clear the site's data: see
   [Delete one site's data](privacy-security.md#delete-one-sites-data).
5. **Just want to read it?** Try [reader view](browsing.md#read-in-reader-view)
   (F9). It shows the article without the rest of the page.
6. **If a site says your browser isn't supported**, or works only in one
   browser, try another browser identity. Click the site information
   button (left of the address), choose **Browser identity for this
   site**, and pick a browser (Chrome, Edge, Firefox, Safari) and a system.
   The page reloads with the new identity; **Use the default** undoes it.
   The default for all sites is in **Settings › Site settings › Site
   compatibility**. This only changes how Ombrine identifies itself to
   the site: pages are still shown by Ombrine's own engine, so a feature
   it lacks stays missing. A rare identity can make you easier to
   recognize. The **curl** and **wget** identities ask the site for the
   page a command-line tool gets: some sites then send plain text (for
   example a weather forecast), others refuse or send something very
   different.

Ombrine has its own engines, so a few sites that work in other browsers
still break. If none of the steps helps, please
[report it](#report-a-bug).

## "This page is not responding"

When a page runs one script for a long time, a bubble says: "This page is
not responding. Press Esc or the stop button to stop the script." Press Esc,
or click the stop button where Reload usually is, to stop the script. The
page stays open and you can go on using it, though parts of it may no longer
work until you reload it.

The rest of the browser keeps working while a page is stuck: you can switch
tabs, or close the tab.

## Ombrine uses a lot of memory

- Keep **Memory Saver** on, in Settings › Advanced › Performance. It frees
  tabs you haven't used for a while (one hour by default) and reloads them
  when you go back. Choose a shorter time if you keep many tabs open.
- In the same place, set **Back/forward cache** to Smaller or Off. Fewer
  of the pages you left are then kept in memory for the Back button, or
  none: going back loads the page again.
- Close tabs you don't need, especially pages that play video or keep
  updating.
- Restart Ombrine. With Settings › You and your data › On startup ›
  **Continue where you left off**, your tabs come back, and only the one
  you were looking at loads.

## A font or emoji is missing

Ombrine uses the fonts installed on your computer, plus the web fonts that
sites provide. If text shows as empty boxes, the system has no font for
those characters.

- **Emoji:** install a color emoji font. On Linux, that's usually the
  Noto Color Emoji package (`fonts-noto-color-emoji` on Debian and Ubuntu,
  `google-noto-emoji-color-fonts` on Fedora). Windows and macOS have one
  already.
- **Other scripts** (Chinese, Japanese, Korean, Arabic and so on): install
  a font for them, such as the Noto fonts for that script.
- On Linux, Ombrine reads fonts from `/usr/share/fonts`,
  `/usr/local/share/fonts`, `~/.fonts` and `~/.local/share/fonts`.

Restart Ombrine after you install fonts.

## The camera or microphone isn't found

1. **Check that calls (WebRTC) aren't turned off in Settings** › Site
   settings › Camera, microphone and WebRTC. See [Calls](calls.md).
2. **Check the site's permission.** Click the icon at the left of the
   address bar and see whether the camera or microphone is blocked for the
   site.
3. **Check your system's permission:**
   - macOS: System Settings › Privacy & Security › Camera (and Microphone):
     allow Ombrine.
   - Windows: Settings › Privacy & security › Camera (and Microphone):
     allow desktop apps.
   - Linux: Ombrine uses cameras through V4L2 (`/dev/video*`) and
     microphones through PulseAudio or PipeWire (with pipewire-pulse). Check
     that your user may open the camera device (on many systems, by being
     in the `video` group) and that the sound server is running.
   - Android: Settings › Apps › Ombrine › Permissions: allow Camera and
     Microphone.
4. **Close other programs** that use the camera. Some cameras work with one
   program at a time.

## A certificate error ("Secure connection failed")

Ombrine shows "Secure connection failed" when it can't check a site's
certificate. There's no button to go on anyway: that protects you from a
fake site.

- Check that your computer's date and time are correct.
- On public Wi-Fi, the network may be trying to show a sign-in page. See
  [Sign in to hotel or airport Wi-Fi](privacy-security.md#sign-in-to-hotel-or-airport-wi-fi).
- For a device or server on your own network that uses your own
  certificate authority, add it in Settings › Advanced › Trusted
  certificates, or for one run, start Ombrine with `-extra-ca FILE`. See
  [Understand certificate errors](privacy-security.md#understand-certificate-errors).

## See the page's errors in the console

Press F12 or Ctrl+Shift+I (⌥⌘I on macOS), or right-click the page and
choose **Inspect**. The console, about:inspect, opens in a tab next to the
page. It shows:

- the page's console messages and errors, with their stack traces;
- the network requests, including the ones the content blocker refused
  and the rule that refused them;
- the element you right-clicked, with its attributes, box and styles;
- a box to run JavaScript in the page (not on pages where JavaScript is
  blocked).

Press F12 again to switch between the page and its console.

If you start Ombrine from a terminal, the pages' console messages are
printed there too (unless you add `-q`).

## Where your profile lives

Your profile holds your settings, bookmarks, history, cookies, saved
passwords and site data. The disk cache is kept in a separate folder.

| System | Profile | Disk cache |
|---|---|---|
| Linux | `~/.local/share/ombrine/profile` | `~/.cache/ombrine/cache` |
| macOS | `~/Library/Application Support/Ombrine/profile` | `~/Library/Caches/Ombrine/cache` |
| Windows | `%LOCALAPPDATA%\Ombrine\User Data` | `%LOCALAPPDATA%\Ombrine\Cache` |

On Linux, `$XDG_DATA_HOME` and `$XDG_CACHE_HOME` replace `~/.local/share`
and `~/.cache` when they're set. `ombrine -help` prints the folders on your
computer, under `-profile`.

Only one running Ombrine can use a profile. Starting it again opens your
link in the window that's already running. If that window doesn't answer
(it's closing, or hung), a bar says your profile is in use and offers
**Try again** or a temporary private session that saves nothing. To run
two at once, give the second one its own folder with
`-profile DIR`. See [Profiles, containers and private
windows](profiles-containers.md).

## Reset Ombrine

Choose the smallest step that fixes your problem:

- **Settings only:** Settings › Advanced › Reset settings › **Reset
  settings** puts the settings back to their defaults. Site settings,
  bookmarks, history and cookies are kept.
- **Some of your data:** press Ctrl+Shift+Delete to clear history, cookies,
  cache and more, for a time range you choose.
- **Start from scratch:** quit Ombrine, then rename (or delete) the profile
  folder and the cache folder from the table above. The next start creates
  a new profile and shows the welcome page. To keep a copy of your data
  first, use Settings › You and your data › Back up and restore.

## Report a bug

1. Open about:version and note the version and the system.
2. Write down the steps that show the problem, the address of the page if
   it's public, and what you expected to happen.
3. Add what helps: a screenshot, the errors from about:inspect, or the
   output of `ombrine -dump URL` for a page that renders wrong.
4. Open an issue on
   [GitHub Issues](https://github.com/ombrine/ombrine/issues). Search first:
   someone may have reported it already. [CONTRIBUTING.md](../CONTRIBUTING.md)
   has more on what makes a good report.

Leave out personal data: passwords, cookies, and the contents of your
profile folder.

If you found a security problem, don't open a public issue. Follow the
[security policy](../.github/SECURITY.md) instead.
