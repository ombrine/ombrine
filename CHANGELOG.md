# Changelog

All notable changes to Ombrine are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and the project uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - Unreleased

The first release: a desktop web browser written entirely in Go, with its
own engine. It runs on Linux (X11 and Wayland), Windows and macOS.

### Added

#### Engine

- HTML parser following the WHATWG specification (99.95% of the html5lib
  tree-construction tests, 100% of the tokenizer tests), with streamed and
  incremental parsing, `document.write`, a speculative preload scanner, and
  an XML parser for SVG and XHTML documents.
- DOM with events, ranges, selection, mutation observers, Shadow DOM,
  custom elements and contenteditable editing.
- CSS: Selectors Level 4 (including `:has()`), cascade layers, nesting,
  `@scope`, custom properties and `@property`, container queries, colour
  spaces, math functions, CSS animations and transitions, the Web
  Animations API, and the CSSOM. Style invalidation is incremental.
- Layout: block, inline, floats, positioning, flexbox, grid with subgrid,
  tables, multi-column, vertical writing modes, bidirectional text, anchor
  positioning, sticky positioning, `line-clamp`, masks, `clip-path`,
  filters, `backdrop-filter`, and paged layout for printing. Layout is
  incremental, and painting reuses unchanged parts of the frame.
- JavaScript engine for modern ECMAScript: bytecode compiler and
  interpreter with inline caches, lazy compilation, a code cache, modules,
  import maps, `Intl`, and its own regular expression engine. It passes
  99.39% of test262. Every script runs under time and memory limits.
- WebAssembly 2.0 (without SIMD), run by a bounds-checked interpreter with
  no executable memory, with the JavaScript API and streaming compilation.
- Software WebGL 1 and WebGL 2, with a GLSL ES compiler and a multi-threaded
  rasteriser.
- Canvas 2D, SVG (including SMIL animation and `foreignObject`), web fonts
  (WOFF, WOFF2, variable and colour fonts) and OpenType shaping for complex
  scripts (Arabic, Hebrew, Indic, Thai, Khmer, Myanmar, Hangul and others).
- Image decoders written for Ombrine: PNG/APNG, JPEG, GIF, WebP, AVIF, BMP
  and ICO.
- Web platform APIs: fetch, XMLHttpRequest, WebSocket, EventSource, Streams,
  compression streams, Web Crypto (including SHA-3, ML-KEM and ML-DSA),
  workers, MessageChannel and BroadcastChannel, IndexedDB, the Cache API,
  localStorage, `navigator.storage` with quotas, the Storage Access API,
  Web Locks, the Clipboard API, notifications, Intersection, Resize and
  Performance observers, the Fullscreen API, and Web Authentication
  (passkeys).
- Media: audio decoders (Opus, AAC and HE-AAC, Vorbis, MP3, FLAC, PCM);
  video decoders (VP8, VP9 and AV1, plus H.264 through the system's
  hardware or OS codecs); MP4, WebM, Ogg and other containers; Media Source
  Extensions; text tracks; media controls; Web Audio with AudioWorklet;
  and MediaRecorder.
- WebRTC for video calls: SDP negotiation, ICE, STUN, TURN and mDNS,
  DTLS-SRTP, data channels, congestion control, jitter buffers, echo
  cancellation and noise suppression, a ported Opus encoder, a real-time
  VP8 encoder, camera, microphone and screen capture on every platform,
  and hardware H.264 (VA-API and V4L2 on Linux, Media Foundation on
  Windows, VideoToolbox on macOS). It is off by default; turn it on in
  about:settings, or for one run with `-webrtc`.
- Back/forward cache with Chromium's eligibility rules.
- Content Security Policy.

#### Browser

- Tabs with pinning, muting, search, a memory saver, and vertical tabs;
  several windows; session restore after a restart or a crash.
- Address bar suggestions from history, bookmarks and open tabs; a
  choice of search engine.
- Bookmarks with folders, a bookmarks bar, an editor, and HTML import and
  export; history pages; find in page.
- Downloads manager with pause, resume and dangerous-file warnings.
- Settings page (about:settings) with per-site settings, and a customisable
  toolbar.
- Light and dark themes for the browser and its internal pages, and a
  forced dark mode for pages.
- Private windows (Ctrl+Shift+N), and an option to always open private
  windows (off by default).
- Containers: separate identities (such as Work or Banking), each with its
  own cookies, cache and site data.
- JavaScript controls: on by default, with "Blocked by default" and "First
  party only" choices in settings, a per-site toolbar button, and an
  infobar when scripts are blocked.
- Content blocker compatible with Adblock Plus and uBlock Origin filter
  lists, with an element picker and zapper, your own filters, a request
  log (about:blocked), and per-site styles.
- Password manager and autofill, with an encrypted vault protected by the
  OS keyring or a primary password, Chrome-format CSV import and export,
  and passkeys.
- Profile backup and restore to one passphrase-encrypted file.
- Reader view; text mode in the terminal (`-text`) and text dumps
  (`-dump`).
- Built-in PDF viewer with form filling; printing with print preview, Save
  as PDF, and printing to CUPS, network (IPP Everywhere) and Windows
  printers; save page as a single file (MHTML) or as a complete web page.
- Spell checking with Hunspell-compatible dictionaries.
- Accessibility: an accessibility tree exposed through AT-SPI2 on Linux,
  UI Automation on Windows and NSAccessibility on macOS; caret browsing
  and forced colours.
- AI assistant side panel (off until you configure a provider), working
  with Anthropic, OpenAI, Gemini, Mistral, xAI, OpenRouter and local
  servers, with confirmation before sensitive actions.
- Built-in MCP server (`-mcp`) so that AI agents can drive the browser.
- about:inspect, a page console, and "Copy as cURL" / "Copy as fetch" for
  requests.
- HTTP authentication (Basic and Digest), and trusted certificates for
  your own servers (in settings, or for one run with `-extra-ca`).
- about:version with build details. There is no built-in updater: the
  browser never contacts a release server, and new versions come from
  [GitHub Releases](https://github.com/ombrine/ombrine/releases) (see
  [docs/updates.md](docs/updates.md)).
- Headless mode for screenshots (`-headless -o out.png URL`).

#### Platforms

- Linux: X11 (with MIT-SHM presentation) and Wayland backends, both written
  from scratch in Go; PulseAudio and PipeWire audio; desktop
  notifications, the Secret Service keyring and file portals over D-Bus.
- Windows: a Win32 backend using only system calls (per-monitor DPI, IME,
  WASAPI audio, toast notifications, DPAPI).
- macOS: a Cocoa backend through purego (IME, AudioQueue, the Keychain,
  notifications), and `cmd/mkapp` to build a universal app bundle.
- The browser also builds for WebAssembly and runs inside another browser
  (`cmd/wasmdemo`); this is a demonstration.
- Product name, logo and icons for every platform (`cmd/mkicons`).

#### Privacy

- New profiles start in the Strict setup: DNS over HTTPS in secure-only
  mode, phishing and malware lists, HTTPS-Only mode and blocked
  third-party cookies. Balanced and Chrome-like setups are offered on the
  welcome page (Chrome-like: no content blocker, third-party cookies
  allowed, no Global Privacy Control). Every setup turns on the phishing
  and malware lists.
- Third-party cookies are partitioned by top-level site in every setup,
  and so are the HTTP cache, connection pools and storage.
- Global Privacy Control is sent by default.
- Lookalike domain warnings, and an option to clear browsing data on exit.
- The user agent string is Chrome-compatible, with an ` Ombrine/x.y`
  token added.

#### Developer tools and tests

- A differential test harness that compares layout, style, script results
  and pixels with Chromium (`cmd/oracle`, over 1,300 cases), with Firefox
  and WebKitGTK as second opinions.
- Runners for web-platform-tests (`cmd/wpt`), test262 (`cmd/test262`) and
  the WebGL conformance tests (`cmd/webglcts`); a print layout comparison
  with Chromium (`cmd/printoracle`); speed comparisons with Chromium on
  recorded sites and scenarios (`cmd/perfbench`); and WebRTC
  interoperability tests (`cmd/rtcinterop`).
- Fuzz targets for every parser of untrusted input, with time and memory
  budgets checked on each input (`internal/fuzzcheck`).
- Reproducible builds, and `cmd/release-sign` to sign release checksum
  files (see [docs/releasing.md](docs/releasing.md)).

### Security

- Every input from the web is parsed by memory-safe Go code. There is no
  cgo; system libraries are called only for macOS frameworks and Linux
  VA-API (hardware video), through purego.
- Origin isolation for frames and storage, CORS, mixed-content blocking,
  HSTS with a preload list, sandboxed iframes, `frame-ancestors` and
  `X-Frame-Options`, Permissions-Policy, private network access checks at
  connection time, and blocked access to cloud metadata addresses.
- `file:` pages get opaque per-file origins, and the profile and system
  folders are protected from them.
- Network, script, layout, image and media work is bounded per page, so a
  hostile page can't exhaust memory or freeze the browser.
- Fixes for the findings of several external security reviews, each with
  a regression test (see [docs/security-status.md](docs/security-status.md)).

### Known limitations

- Ombrine runs as a single process. Pages are isolated by the engine, not
  by an operating-system sandbox.
- There are no extensions and no sync.
- WebGL renders in software; there is no GPU acceleration yet.
- WebAssembly has no SIMD, threads or exception handling.
- On Linux without VA-API (or a V4L2 codec) there is no H.264, so some
  video calls (Teams, Webex) have no video. See
  [docs/calls.md](docs/calls.md) and `rtc/LIMITATIONS.md`.
- The `novaapi` Linux build is static but has no hardware video.
- Release binaries are not code-signed or notarized yet.
- Android is not supported.

[0.1.0]: https://github.com/ombrine/ombrine/releases
