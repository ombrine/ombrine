# Command line

You can start Ombrine from a terminal with options. That lets you use another
profile, open a private session, take screenshots without a window, turn a
page into text or PDF, or run the browser for an AI agent.

```sh
ombrine [options] [URL or file]
```

The program is called `ombrine` in the release downloads (`ombrine.exe` on
Windows). If you built it yourself with `go build ./cmd/browser`, it's called
`browser` unless you passed `-o ombrine`. Run `ombrine -help` to see every
option.

Options start with one dash (`-private`); two dashes work too. Give a value
with a space or `=`: `-w 1024` or `-w=1024`. Turn a
true/false option off with `=false`, for example `-js=false`.

On Linux, if there's no display (no `DISPLAY` or `WAYLAND_DISPLAY`) and you
run Ombrine from a terminal, it starts in [text mode](text-mode.md).

## Everyday options

| Option | What it does |
|---|---|
| `URL or file` | Open this address or local file instead of the start page. |
| `-profile DIR` | Use the profile in DIR (cookies, history, bookmarks, cache, site storage, settings). The default depends on the OS: see [Where your profile lives](troubleshooting.md#where-your-profile-lives). |
| `-private` | Private browsing: an in-memory profile, nothing is written to disk. Every window of the run is private. |
| `-lang LIST` | Preferred languages for sites (`navigator.languages` and Accept-Language), comma-separated, for example `fr-FR,fr`. `os` means the system's language. By default the window follows the system; headless runs use `en-US`. |
| `-ui-lang LANG` | Language of Ombrine's own menus, settings and messages for this run: `en`, `fr`, `es`, `de`, `it`, `pt-BR`, `ru`, `ja`, `ko`, `zh-CN`, or `auto` for the system's language. It overrides the choice in Settings › Appearance › Language of Ombrine without changing it. `qps` shows the pseudo-locale (accented English, about 40% longer), which translators use to find untranslated or cut-off text. Headless runs use English unless you set it. |
| `-search ENGINE` | Search engine for this run: `internal` (the script-free about:search page built from DuckDuckGo results), `ddg` (DuckDuckGo's plain HTML page), or a search URL prefix. Without it, the engine chosen in Settings is used. |
| `-dark` | Force dark on pages for this run, without saving it (Ctrl+Shift+D in the window switches it and saves the choice, like the theme menu). |
| `-js=false` | Turn JavaScript off for this run (it's on by default). |
| `-w N`, `-h N` | Window or viewport width and height in CSS pixels (default 1280 × 800). In the window, giving a size skips the size saved with the last session. |
| `-dpr N` | Device pixel ratio (zoom factor). In the window it overrides the display's scale. |
| `-q` | Don't print the pages' console messages in the terminal. |
| `-no-first-run` | Don't open the welcome page on a new profile's first start (useful for scripted sessions). |
| `-extra-ca FILE` | Also trust the certificate authorities in this PEM file for this run (home lab, intranet, test servers). They're added to the system's roots. To trust one for good, use Settings › Advanced › Trusted certificates. |
| `-webrtc` | Turn WebRTC on for this run even if the setting is off (secure pages only). WebRTC is on by default: see [Calls](calls.md). |
| `-no-webrtc` | Turn WebRTC off for this run: no calls, and camera and microphone requests are refused. |

Examples:

```sh
ombrine https://example.org/              # open a page
ombrine -private                          # a private session
ombrine -profile ~/ombrine-work           # a second, separate profile
ombrine -lang de-DE,de,en                 # ask sites for German first
```

### How `-profile` works in each mode

| Mode | Without `-profile` | With `-profile DIR` | Profile in use by another instance |
|---|---|---|---|
| Window (default) | Your default profile | That profile | If Ombrine is running with that profile, the URL you gave (or, without one, a new window) opens there and the second launch exits, as in Chrome. If the other instance doesn't answer (it's closing, or crashed), waits up to 5 seconds (10 on Android) for the profile to be released, then opens a **private** session. Nothing is saved. A bar in the window says so, with **Try again** (if the profile is free by then, the window closes and Ombrine starts again on your profile) and **Continue in a temporary session**. |
| `-text` (interactive) | Your default profile | That profile | Waits as above, then asks: retry, temporary private session, or quit. |
| `-private` | In memory, starting with the default profile's settings | In memory, starting with DIR's settings | Not affected: the profile is only read. |
| `-headless`, `-o`, `-dump-dom`, `-print-to-pdf`, `-save-page`, `-dump` | A temporary in-memory profile. Your default profile is never opened or written. | That profile, fully: the page sees its cookies, localStorage, IndexedDB and other site storage, what the page changes is saved, and visits go to its history. | Waits up to 5 seconds, then exits with an error (status 1). It never runs on a temporary profile instead. |
| `-mcp` | A temporary in-memory profile | That profile, fully | Waits as above, then exits with an error (status 1). |

A run that uses a profile holds its lock, as the window does, so two
instances never write the same profile. The running window listens for
later launches on `instance.sock` in the profile folder (readable only
by you); it accepts only a short list of URLs, never commands.

When Ombrine is stopped with Ctrl+C, `kill` (SIGTERM) or a closed
terminal (SIGHUP), it closes its windows as Ctrl+Q does (the session is
saved for restore), then saves the profile and exits (status 128 plus
the signal number). If the windows take more than 6 seconds to close, or
on a second signal, it saves the profile and exits. `kill -9` and crashes
can lose the last second of changes, but never leave a half-written
file: every file is replaced in one step.

Closing a tab or window, quitting, and the end of a `-headless` or
`-dump` run unload the page as Chrome does: the page becomes hidden
(`visibilitychange`), then gets `pagehide` and `unload`, so it can save
its state or send a last `navigator.sendBeacon`. The handlers get one
second in all; they can't navigate, open windows or show dialogs.

If a profile file can't be loaded (damaged, or written by another
version), Ombrine keeps a copy next to it, named `FILE.corrupt-TIME`
(the newest three are kept), before it saves over it, and says so on
standard error. A file it can't read at all is left as it is and isn't
written during that run. Clearing all site data removes these copies.

## Screenshots, PDF and saving without a window

These options load the page without opening a window, write the result and
exit. A page gets up to `-timeout` (30 seconds by default) to load. They
use a temporary profile unless you give `-profile DIR`, which they then
use fully (see [How `-profile` works in each
mode](#how--profile-works-in-each-mode)).

| Option | What it does |
|---|---|
| `-headless` | Render without a window. It needs an output: `-o`, `-dump`, `-dump-dom`, `-save-page`, `-print-to-pdf` or `-mcp`. Alone, it prints a usage error and exits with status 2. |
| `-o FILE` | Write a PNG screenshot of the page to FILE (implies `-headless`). |
| `-full` | Capture the full height of the page, not only the viewport. |
| `-wait TIME` | Wait this much longer after the page has loaded and gone idle, for example `2s`. |
| `-timeout TIME` | Give up waiting for the page after this long (default `30s`). |
| `-dump-dom` | Print the page's HTML after it loaded (the live DOM, with script changes). |
| `-print-to-pdf FILE` | Print the page to a PDF file (Letter paper, default margins). |
| `-no-pdf-header-footer` | With `-print-to-pdf`: leave out the date and title header and the URL and page number footer. |
| `-pdf-background` | With `-print-to-pdf`: print background colors and images. |
| `-save-page FILE` | Save the page. The extension chooses the format: `.mhtml` or `.mht` is a single file, `.html` is the complete web page with a `_files` folder, `.txt` is text. |
| `-format NAME` | With `-save-page`: `mhtml`, `complete`, `html` (the original HTML only) or `text`, whatever the extension. |
| `-ua IDENTITY` | Headless and `-mcp`: browser identity or User-Agent for this run. Takes an identity name (`chrome-windows`, `edge-macos`, `firefox-linux`, `safari-ios`, `auto-android` or `android`, `chrome`, `curl`, `wget`) or a literal User-Agent string. Default: the profile's setting, else Firefox for the host OS. |
| `-mobile` | Headless: emulate the Android app's phone setup (mobile viewport, touch screen, and Firefox for Android's User-Agent unless `-ua` is given); pair with `-w 412 -h 915 -dpr 2.625`. |
| `-strict-egress` | For rendering services and agents: nothing the run loads may reach loopback, private or link-local addresses or cloud metadata, not even the URLs you give (checked when connecting, after DNS, so redirects and DNS rebinding can't get around it). `file:` URLs are refused and WebRTC is off. Through a proxy, the proxy resolves names, so only IP literals and `localhost` can be refused: give the proxy its own egress rules. Works with `-mcp`, `-dump`, `-text` and the browser window too. |

Examples:

```sh
ombrine -o shot.png -w 1280 -h 800 https://example.org/
ombrine -o page.png -full -wait 2s https://example.org/
ombrine -print-to-pdf page.pdf -pdf-background https://example.org/
ombrine -save-page page.mhtml https://example.org/
```

## Text output and text mode

| Option | What it does |
|---|---|
| `-text` | The text-mode browser in the terminal (like links or w3m). If the output isn't a terminal, it prints the page like `-dump`. See [Text mode](text-mode.md). |
| `-dump` | Print the page as text with a numbered list of links (like `lynx -dump`) and exit. |
| `-format NAME` | With `-dump`: `text` (the default), `json` (the text, the links and the form fields), `mhtml`, `pdf`, or `html` (the original source), written to standard output. |
| `-reader` | With `-dump`: print only the page's article, as reader view shows it. |
| `-markdown` | With `-dump -reader`: print the article as Markdown. |
| `-cols N` | Width of `-dump` output in characters (default: the terminal's width, else 80). |
| `-dump-wait TIME` | With `-dump`: wait this much longer after the page loaded. |
| `-nonumbers` | With `-dump`: no `[n]` link markers and no list of links. |
| `-block=false` | With `-dump` and `-text`: don't block ads and trackers (they're blocked by default, with your profile's lists and filters). |
| `-images` | Text mode: load images and show them as pixels where the terminal can, instead of their alt text. |
| `-image-proto NAME` | Text mode: how to draw images: `auto` (the default), `kitty`, `iterm2`, `sixel` or `none`. |
| `-colors NAME` | Text mode colors: `auto` (the default), `truecolor`, `256`, `16` or `mono`. |
| `-page-colors` | Text mode: show the page's own colors (press `c` to switch). |
| `-text-bidi NAME` | Text mode, right-to-left text: `visual` (your terminal doesn't reorder it), `logical` (it does, like Terminal.app or Konsole) or `auto` (the default). |
| `-console-log FILE` | Text mode: append the pages' console errors and warnings to FILE. |

Examples:

```sh
ombrine -dump https://example.org/
ombrine -dump -reader -markdown https://example.org/article > article.md
ombrine -dump -format json https://example.org/ | jq .links
```

## Running Ombrine for an AI agent (MCP)

`-mcp` runs Ombrine as a Model Context Protocol server on standard input and
output. Agent programs can then open pages, read them and act on them, within
the permissions you give. The full guide, with the permission names, is
[MCP server](mcp.md).

| Option | What it does |
|---|---|
| `-mcp` | Run as an MCP server on stdin and stdout. Without a window unless you add `-headed`. |
| `-headed` | With `-mcp`: show a browser window. |
| `-mcp-scopes LIST` | The agent's permissions, comma-separated: `default` (inspect and interact, plus storage on a temporary profile), `all`, or names: `inspect`, `interact`, `eval`, `storage`, `storage.write`, `upload`, `browser_data`, `all_tabs`. Put `-` before a name to remove it. |
| `-mcp-eval` | Let the agent run JavaScript in pages (the `eval` permission). |
| `-mcp-storage-write` | Let the agent change cookies and site storage (the `storage.write` permission). |
| `-mcp-upload-dir DIR` | The only folder the agent may upload files from. Without it, uploads are off. |
| `-mcp-allow-file` | Let the agent open and read `file:` URLs. |
| `-mcp-log FILE` | Also append the log of the agent's actions to FILE. |
| `-mcp-out DIR` | Folder for the PDFs and CPU profiles the agent makes. |
| `-mcp-quiet` | Don't print the log of the agent's actions to the terminal. |

Without `-profile`, an MCP session uses a temporary profile. With
`-profile DIR` it uses that profile fully, and exits with an error if
another instance has it open (see [How `-profile` works in each
mode](#how--profile-works-in-each-mode)).

## Options for testing

These are for automated tests of sites that use the camera, microphone or
sound. Don't use them for normal browsing.

| Option | What it does |
|---|---|
| `-use-fake-ui-for-media-stream` | Accept camera, microphone and screen requests without asking. Only with a temporary profile: `-private`, or `-headless` or `-mcp` without `-profile`. |
| `-use-fake-device-for-media-stream` | Use a synthetic camera (a test pattern), microphone (a tone) and screen instead of the real devices. |
| `-use-file-for-fake-video-capture FILE` | The synthetic camera plays this `.y4m` file (4:2:0). Implies the option above. |
| `-use-file-for-fake-audio-capture FILE` | The synthetic microphone plays this `.wav` file. Implies the option above. |
| `-autoplay-policy no-user-gesture-required` | Let media and Web Audio start without a click. |
| `-autoplay-policy user-gesture-required` | Use Chrome's autoplay rules instead of the Autoplay setting (muted video plays, sound after a click on the page). Headless runs and `-mcp` always do. |

## Environment variables

| Variable | What it does |
|---|---|
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` | Send web requests through a proxy, as most programs do. |
| `BROWSER_PLATFORM` | Linux: `x11` or `wayland` forces the window system. By default Ombrine uses Wayland when `WAYLAND_DISPLAY` is set, else X11. |
| `BROWSER_SCALE` | X11 and Windows: the display scale, for example `1.5`, instead of the one the system reports. |
| `BROWSER_USE_XINPUT2` | X11: `1` turns on smooth scrolling for touchpads and high-resolution wheels (XInput 2.1 or later). Off by default. No effect on Wayland, which has it already. |
| `BROWSER_COLOR_SCHEME` | `light` or `dark` overrides the system's light or dark preference (`prefers-color-scheme`), in the window as well as in headless captures (`-o`, `-print-to-pdf`, `-dump-dom`, `-save-page`), `-dump` and `-mcp` (which otherwise default to `light`, unless a `-profile` sets an explicit theme). |
| `BROWSER_HWCODEC` | Hardware and system video codecs: `off` never uses them (Ombrine's own VP8, VP9 and AV1 decoders only, so no H.264), `hardware` allows only hardware codecs, and `software` only the operating system's software codecs. When it is set, it applies to every site and **Settings › Site settings › Hardware video** is ignored. Unset: the setting applies. |
| `BROWSER_GPU` | A developer and test switch for GPU 3D graphics (WebGL), for example the conformance tests: `0` never uses the GPU and `1` uses it for every site, whatever **Settings › Site settings › 3D graphics (GPU)** says. Unset: the setting applies. |
