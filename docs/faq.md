# Frequently asked questions

## About Ombrine

### What is Ombrine?

A web browser written from scratch in Go. It has its own engines for HTML,
CSS, JavaScript, SVG, fonts, images, PDF, media and WebAssembly, and it reads
everything that comes from the web with memory-safe Go code, not with C
libraries. It blocks ads and trackers from the start and sends no
telemetry.

### Is it based on Chromium, Firefox, Safari or Ladybird?

No. Ombrine does not run on Blink (the engine of Chromium, Chrome, Edge,
Brave and Opera), WebKit (Safari), Gecko (Firefox) or Ladybird: its engines
were written for it, in Go. A few small pieces were adapted from those
projects, such as Chromium's HSTS preload list, some Web Audio tables and
V8's date parsing rules; each is credited in
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md). Ombrine follows the same web
standards and often copies Chromium's behavior where the standards leave a
choice, so that sites work as they expect.

### Is it free?

Yes. Ombrine is open source under the Apache License 2.0. See
[LICENSE](../LICENSE) and, for the code it includes from others,
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).

### Which systems does it run on?

Linux (X11 and Wayland), Windows 10 and later, and macOS 12 and later.
Android 10 and later has an early preview, an APK you install yourself
(see [Getting started](getting-started.md#android)). There's no iOS
version. A way to run Ombrine in Safari on an iPhone or iPad, served
from your own computer, is planned.

## Privacy

### Does Ombrine collect data about me?

No. There's no telemetry, no crash upload and no account. The requests that
Ombrine makes on its own, such as downloading filter lists or secure DNS
lookups, are listed in [Privacy](privacy.md).

### Why does Ombrine say it's Firefox?

Many sites check the browser's User-Agent and turn away browsers they don't
know. Ombrine sends a Firefox-compatible User-Agent with an `Ombrine/x.y`
token at the end, so sites work and can still tell it apart.

### Can I sync my bookmarks and passwords between computers?

Not yet: there's no sync. You can move your data with Settings › You and
your data › Back up and restore, or export bookmarks to an HTML file and
passwords to a CSV file.

### Can I import my data from another browser?

Yes, by hand. Export bookmarks to an HTML file and passwords to a CSV file
from your old browser, then import them in Ombrine. See
[Getting started](getting-started.md#bring-your-bookmarks-and-passwords).
Ombrine never reads other browsers' files by itself.

## Security

### Is Ombrine safe for banking and shopping?

Ombrine parses every page, image, font and media file with memory-safe Go
code, which rules out the memory bugs behind most browser attacks. But be
aware of its limits:

- It runs as one process, with no operating-system sandbox around pages. A
  serious bug could reach your files with your user's rights.
- It's young, and has had far less testing and review than the big
  browsers.

Read [Security model](security-model.md) before you rely on it for
sensitive accounts.

### How do I report a security problem?

Privately, as the [security policy](../.github/SECURITY.md) explains.
Please don't open a public issue.

### Why can't I click through a certificate error?

A certificate error can mean that someone is pretending to be the site, so
Ombrine doesn't offer a way past it. For your own servers, add your
certificate authority instead. See
[Understand certificate errors](privacy-security.md#understand-certificate-errors).

## Features

### Does it support extensions?

No, by design. There's no extension store and no way to load extensions.
The content blocker, password manager, reader view and the AI assistant
are built in. See
[No updater and no extensions, by design](#no-updater-and-no-extensions-by-design).

### No updater and no extensions, by design

Ombrine has no automatic updates and no extensions, and won't get them.
Both are deliberate choices, not missing features:

- **No updater.** Nothing in the browser contacts a release server or
  installs new code by itself. You're responsible for keeping track of
  new releases, security fixes included, and installing them. See
  [Updating Ombrine](updates.md) for how to watch for releases.
- **No extensions.** Extensions run third-party code inside the browser
  with access to the pages you visit. Ombrine keeps the commonly wanted
  features built in instead.
- **You have the source.** Ombrine is open source (Apache-2.0). If you
  want a feature it doesn't have, or want to customize it, change the
  source and build your own copy. See [Building Ombrine](building.md).

### Why is JavaScript on by default?

Most sites need it to work. You can block it per site with the JavaScript
button, or for every site in Settings. See [JavaScript](javascript.md).

### Can it play video?

Yes. VP8, VP9, AV1, Opus, Vorbis, AAC, MP3 and FLAC are decoded by
Ombrine's own Go code. H.264 and HEVC use your system's or graphics card's
decoders (on Linux, VA-API; the static Linux build has no H.264). On
Linux, VP9 and AV1 also use the graphics card when it decodes them, which
saves CPU and battery.

Videos don't start by themselves: Ombrine blocks autoplay by default, so
click a video to play it. To let a site autoplay, click the icon left of
the address and change **Autoplay** (see [Autoplay](privacy-security.md#autoplay)).

### Why can't I watch Netflix, Disney+, Prime Video or Spotify?

These services protect their streams with DRM, and in desktop browsers that
means Widevine. Widevine is a closed component that Google licenses only to
browsers it approves. Ombrine doesn't have it, and its rule of handling web
content only with its own open Go code rules out a closed module anyway.
Encrypted media from these services doesn't play.

Ombrine plays unencrypted audio and video, which covers most sites: video
players, news sites, and most streaming of public content. Use the
service's own app, or another browser, for DRM-protected streams.

### Does it support WebGL and WebAssembly?

Yes, both. WebGL 1 and 2 run on Ombrine's own software renderer by
default: it works everywhere, but heavy 3D pages are slow. On Linux, you
can let a site use your graphics card instead (**Settings › Site
settings › 3D graphics (GPU)**, or the site information popup); the GPU
then runs in a separate, sandboxed helper process. On Windows, macOS and
Android, 3D graphics stay in software. See
[3D graphics and the GPU](privacy-security.md#3d-graphics-and-the-gpu).
WebAssembly runs in Ombrine's own interpreter.

### Why doesn't a video use my graphics card?

To keep graphics drivers and system codecs away from video sent by
websites, Ombrine uses hardware video decoding only on a built-in list of
big video and call sites (YouTube, Instagram, Facebook, TikTok, Twitch,
Zoom, Teams and others). Other sites use Ombrine's own VP8, VP9 and AV1
decoders. If a site's video needs H.264, Ombrine asks once whether to allow
hardware decoding for that site. You can allow every site in **Settings ›
Site settings › Hardware video**, or change the list with **Manage sites**
there. See [Hardware
video](privacy-security.md#hardware-video).

### Why are some web apps slower than in other browsers?

Ombrine's JavaScript and WebAssembly engines are interpreters, without the
just-in-time compilers of the big browsers. Most pages feel fine, but
pages that run a lot of script (large web apps, games) can be slower.

This is a security choice. A JIT compiler turns code from the web into
machine code while the page runs, and JIT bugs are a common way attackers
break out of browsers. Ombrine won't add one unless it comes with a
complete, verified security proof, which no browser's JIT has today. The
interpreters keep getting faster instead.

### Can I make calls (video conferencing)?

Yes, with WebRTC, which is on by default. Sites ask before they use your
camera or microphone. See [Calls](calls.md).

### Can I use it in a terminal?

Yes: `ombrine -text` is a full text-mode browser, and `ombrine -dump URL`
prints a page as text. See [Text mode](text-mode.md).

### Can an AI agent use it?

Yes. `ombrine -mcp` lets AI agents open and use pages through the Model
Context Protocol, within the permissions you give. See
[MCP server](mcp.md). The built-in [AI assistant](assistant.md) is off until
you set up a model provider.

## Updates and data

### How do I update Ombrine?

By hand: Ombrine doesn't update itself or check for updates. Download the
new release from [GitHub Releases](https://github.com/ombrine/ombrine/releases),
check it against `SHA256SUMS`, and replace the program.
Your profile carries over. To hear about new versions, use GitHub's
**Watch › Custom › Releases** on the repository. See
[Updating Ombrine](updates.md).

### Where are my bookmarks, history and passwords stored?

In your profile folder, on your computer only. See
[Where your profile lives](troubleshooting.md#where-your-profile-lives).

### How do I start over with a clean profile?

See [Reset Ombrine](troubleshooting.md#reset-ombrine).
