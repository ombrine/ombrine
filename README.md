<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="internal/brand/assets/lockup-dark.svg">
    <img src="internal/brand/assets/lockup.svg" alt="Ombrine" width="320">
  </picture>
</p>

<p align="center"><b>A web browser written from scratch in Go.</b></p>

Ombrine is a desktop web browser with its own engines: HTML, CSS,
JavaScript, SVG, fonts, image decoders, PDF, media, WebRTC and WebAssembly,
all written in Go. Everything that comes from the web is parsed by
memory-safe Go code, never by C libraries, and the network stack uses Go's
own TLS. Ombrine blocks ads and trackers from the start, uses secure DNS and
HTTPS-Only mode in new profiles, and sends no telemetry.

![Ombrine showing an article, with tabs and the bookmarks bar](docs/images/browsing.png)

## Features

- **Privacy by default:** a built-in content blocker, third-party cookies
  blocked or kept per site, DNS over HTTPS, HTTPS-Only mode, Global Privacy
  Control, phishing and malware lists checked on your computer, and no
  telemetry. Choose Strict, Balanced or Chrome-like on the welcome page.
- **JavaScript under your control:** one button sets each site to Blocked,
  First-party only or Allowed.
- **Tabs your way:** pinned tabs, tab groups, vertical tabs, tab search,
  session restore and Memory Saver.
- **Private windows and containers** to keep sites apart.
- **Password manager with passkeys,** plus address autofill.
- **Reader view, find in page, zoom, dark mode** and forced dark pages.
- **PDF:** a built-in viewer that fills in forms, printing to your printers,
  and PDF export with real text and links.
- **Save pages** as a complete web page, a single MHTML file, HTML or text.
- **Calls:** WebRTC with camera, microphone and screen sharing (off by
  default).
- **Media:** VP8, VP9 and AV1 video and the common audio formats decoded in
  Go; H.264 and HEVC through the system's hardware decoders.
- **Text mode:** a full browser in your terminal, plus `-dump` to print
  pages as text, JSON or Markdown.
- **AI, on your terms:** an optional assistant panel (off until you add a
  model provider) and an MCP server that lets AI agents drive the browser
  with the permissions you grant.
- **Developer tools:** a console (about:inspect) with logs, network
  requests and element inspection; headless screenshots, PDF and saving.
- **Accessibility:** screen reader support on Linux, Windows and macOS,
  keyboard access to the toolbar, tabs and menus, and caret browsing.

<p align="center">
  <img src="docs/images/welcome.png" alt="The welcome page: choose Strict, Balanced or Chrome-like" width="49%">
  <img src="docs/images/pdf.png" alt="The PDF viewer filling in a form" width="49%">
</p>

## Supported platforms

| System | Versions | Notes |
|---|---|---|
| Linux | X11 or Wayland, amd64 | The standard build uses VA-API (libva) for hardware video and needs glibc. A static build runs anywhere but has no H.264. |
| Windows | 10 and later, amd64 | |
| macOS | 12 and later, Apple silicon and Intel | One universal `Ombrine.app`, not notarized (allow it once with Open Anyway). |

From source, Ombrine also builds for other architectures, such as arm64.
Android is a research project only.

## Install

Download the archive for your system from
[GitHub Releases](https://github.com/ombrine/ombrine/releases), unpack it and
run `ombrine` (`ombrine.exe` on Windows, `Ombrine.app` on macOS). There's no
installer. The builds aren't code-signed yet, so Windows and macOS ask you to
confirm the first time: [Getting started](docs/getting-started.md) shows how.

### Build from source

You need Go 1.27.5 or later and nothing else: no C compiler, no system
libraries:

```sh
git clone https://github.com/ombrine/ombrine
cd ombrine
go build -o ombrine ./cmd/browser
./ombrine
```

See [Building](docs/building.md) for cross-compiling, the static Linux build
and the macOS app bundle.

## Quick start

```sh
ombrine                                  # open a window
ombrine https://example.org/             # open a page
ombrine -private                         # a private session, nothing saved
ombrine -text https://example.org/       # browse in the terminal
ombrine -o shot.png https://example.org/ # screenshot without a window
ombrine -dump -reader -markdown URL      # an article as Markdown
```

The first start opens the welcome page, where you choose your privacy
settings. Press Ctrl+T for a new tab, Ctrl+L for the address bar and F9 for
reader view. All options are in [Command line](docs/command-line.md) and all
keys in [Keyboard shortcuts](docs/shortcuts.md).

## Status and limitations

Ombrine is young: it's nearing its first public release, and many everyday
sites work well. Please know its limits before you rely on it:

- **No operating-system sandbox.** Ombrine runs as a single process. Its
  safety comes from memory-safe parsing and strict limits, not from
  isolating pages in separate processes. See the
  [security model](docs/security-model.md).
- **Slower on heavy web apps.** JavaScript and WebAssembly run in
  interpreters, without a JIT compiler.
- **WebGL runs in software.** GPU acceleration isn't done yet, so 3D-heavy
  pages are slow.
- **No extensions, by design**, and no sync or DRM (so no Netflix,
  Disney+, Prime Video or Spotify in the browser; see the
  [FAQ](docs/faq.md)). You have the source: to add a feature or customize
  the browser, change it and [build your own](docs/building.md).
- **Some sites break.** The engines are new; if a page doesn't work, see
  [Troubleshooting](docs/troubleshooting.md) and please report it.
- **Unsigned builds** for now, and **no automatic updates, by design**:
  Ombrine never checks for new versions. You're responsible for keeping
  track of releases: download them from GitHub Releases and check them
  yourself ([Updating Ombrine](docs/updates.md)).

## Documentation

- [User manual](docs/README.md): installing, browsing, privacy, passwords,
  files and printing, text mode, the assistant, troubleshooting and FAQ.
- [Building](docs/building.md) and [Contributing](CONTRIBUTING.md).
- [Architecture](ARCHITECTURE.md): how the packages fit together.
- [Privacy](docs/privacy.md): what Ombrine sends, and when.
- [Security policy](.github/SECURITY.md): how to report a vulnerability.
- [Third-party notices](THIRD_PARTY_NOTICES.md): the code we include from
  others, and its licences.

## Licence

Ombrine is licensed under the [Apache License 2.0](LICENSE). The logo was
made for the project and is under the same licence.
