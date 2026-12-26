# Ombrine — Architecture & Cross-Package Contracts

Ombrine (https://ombrine.org) is a web browser written in **pure Go**. The
Go module path stays `browser` and the main command `cmd/browser`; the
product's name and identifiers come from `internal/brand`. No cgo, no C libraries, no shelling out
to external programs at runtime. Every byte of untrusted input (HTML, CSS, JS,
images, fonts, network data) is parsed by memory-safe Go code.

This file is the map of the code: the overview below, the rules every
contributor follows, the package map, and the contracts between packages.
For a guided tour aimed at new developers (where to start reading, how to
debug), see [docs/internals.md](docs/internals.md).

<!-- TOC -->
**Contents**

- [Overview: how a page gets to the screen](#overview-how-a-page-gets-to-the-screen)
- [Ground rules (all contributors)](#ground-rules-all-contributors)
- [Package map](#package-map)
- [Contracts](#contracts)
  - [internal/geom](#internalgeom)
  - [js — embedding API (package browser/js)](#js--embedding-api-package-browserjs)
  - [js/regexp](#jsregexp)
  - [wasm (package browser/wasm)](#wasm-package-browserwasm)
  - [dom (package browser/dom)](#dom-package-browserdom)
  - [html (package browser/html)](#html-package-browserhtml)
  - [css (package browser/css)](#css-package-browsercss)
  - [gfx (package browser/gfx)](#gfx-package-browsergfx)
  - [gfx/text](#gfxtext)
  - [gfx/pdf](#gfxpdf)
  - [PDF viewer (pdfread, pdffont, pdfrender, pdfform; engine/pdfview.go, engine/pdfform.go)](#pdf-viewer-pdfread-pdffont-pdfrender-pdfform-enginepdfviewgo-enginepdfformgo)
  - [netload](#netload)
  - [contentblock (package browser/contentblock)](#contentblock-package-browsercontentblock)
  - [spell (package browser/spell)](#spell-package-browserspell)
  - [platform](#platform)
  - [Accessibility (a11y, a11y/axtree, engine/a11y.go, ui/a11y.go, platform bridges)](#accessibility-a11y-a11yaxtree-enginea11ygo-uia11ygo-platform-bridges)
  - [style (done)](#style-done)
  - [Resources provided to layout/svg by the engine](#resources-provided-to-layoutsvg-by-the-engine)
  - [layout (package browser/layout)](#layout-package-browserlayout)
  - [svg (package browser/svg)](#svg-package-browsersvg)
  - [xml (package browser/xml)](#xml-package-browserxml)
  - [canvas (package browser/canvas) — Go side of the Canvas 2D API, JS bindings live in webapi](#canvas-package-browsercanvas--go-side-of-the-canvas-2d-api-js-bindings-live-in-webapi)
  - [webgl (packages browser/webgl/...): software WebGL 1/2, JS bindings in webapi/webgl*.go](#webgl-packages-browserwebgl-software-webgl-12-js-bindings-in-webapiwebglgo)
  - [Threading model (Phase 3)](#threading-model-phase-3)
  - [webapi (package browser/webapi): JS bindings + Web platform APIs](#webapi-package-browserwebapi-js-bindings--web-platform-apis)
  - [Content Security Policy (internal/csp, engine/csp.go, webapi/csp.go)](#content-security-policy-internalcsp-enginecspgo-webapicspgo)
  - [engine (package browser/engine)](#engine-package-browserengine)
  - [Toolbar layout and customisation (ui/toolbar_layout.go, ui/toolbar_custom.go)](#toolbar-layout-and-customisation-uitoolbar_layoutgo-uitoolbar_customgo)
  - [Private windows (ui/windows.go, ui/private.go, ui/alwaysprivate.go)](#private-windows-uiwindowsgo-uiprivatego-uialwaysprivatego)
  - [Vertical tabs (ui/vtabs.go, ui/vtabs_paint.go, ui/vtabs_settings.go)](#vertical-tabs-uivtabsgo-uivtabs_paintgo-uivtabs_settingsgo)
  - [Reader view (reader, engine/reader.go, ui/reader.go)](#reader-view-reader-enginereadergo-uireadergo)
  - [Printing (layout/paged.go, engine/print.go, engine/printjob.go)](#printing-layoutpagedgo-engineprintgo-engineprintjobgo)
  - [Translations (internal/i18n)](#translations-internali18n)
<!-- /TOC -->

## Overview: how a page gets to the screen

```
 platform window: x11 | wayland | windows | darwin | web | headless
      | input events                               ^ Present(frame, dirty)
      v                                            |
 ui: window chrome, tabs, toolbar                  |   (tui: the same pages
      | SendInput, Navigate              OnFrame   |    drawn as text cells)
      v                                            |
 engine.Page, one per tab                          |
 +- event loop goroutine -------------------+  +---+- compositor goroutine -+
 | netload: fetch, cache, cookies, blocker  |  | composites raster bands at |
 |   v                                      |  | the scroll offset, smooth  |
 | html / xml: parse --> dom tree           |  | scrolling, presents frames |
 |                        |  ^              |  +-------------^--------------+
 |                        |  +-- webapi, js |                |
 |                        v                 |                |
 | style + css: cascade, computed styles    |                |
 |   v                                      |                |
 | layout: boxes, lines, display list       |                |
 |   v                                      |                |
 | paint: record bands into gfx canvases ---+--> raster goroutines
 +------------------------------------------+
```

**A page load, step by step.** `cmd/browser` parses flags, opens the
profile (`profile`) and calls `ui.Run` inside `platform.RunMain`; the text
browser calls `tui.Run` instead. The ui creates one `engine.Page` per tab,
with a `Config` that carries the profile's `netload.Loader`, the fonts and
the callbacks (title, URL, frames, dialogs). Then:

1. `Page.Navigate` queues a navigation on the page's loop (engine/nav.go).
   `netload` fetches the document: its own connection pools, HTTP cache,
   cookies, HSTS and HTTPS-Only, the DNS-over-HTTPS resolver (`doh`) and
   the content blocker (`contentblock`, a `netload.Blocker`). The body
   streams in; `netload.DecodeHTML` turns it into UTF-8.
2. The incremental HTML parser (`html.NewParser`, engine/streamparse.go)
   builds the `dom` tree as bytes arrive (`xml` does it for XHTML and SVG).
   Parser-blocking scripts run when `</script>` is reached. Stylesheets,
   images, fonts and scripts are fetched through the engine's fetcher
   (engine/fetch.go: per-document limits and CSP checks, then netload,
   where the blocker runs); images are decoded off the loop
   (engine/images.go, `imagecodec`).
3. `style.Resolver` computes a `css.ComputedStyle` for every element and
   keeps them up to date incrementally from the DOM's mutation and state
   observers. CSS transitions and animations come from `anim`.
4. `layout` builds the box tree and lays it out: block, inline, floats and
   positioning in the core package, flex, grid and table through
   `layout/fc`. Replaced content (images, `svg`, `canvas`, video frames,
   iframes) comes in through `resource.Provider`, which the engine
   implements.
5. The render step (engine/render.go, tiles.go) records the visible part
   of the layout tree as bands of drawing commands on `gfx` canvases, and
   raster goroutines turn them into pixels. The page's compositor
   goroutine (engine/compositor.go) composites the bands and fixed layers
   at the current scroll offset and hands the frame to `Config.OnFrame`;
   the ui copies the dirty rectangle into its window image and the
   platform backend presents it.
6. Input goes the other way: the platform backend delivers `platform`
   events to the ui, which handles the chrome and forwards page events
   with `Page.SendInput`. The engine turns them into DOM events, runs the
   listeners through webapi, then performs the default actions (links,
   focus, text editing, scrolling, form submission).

**Threading.** Each page has one event-loop goroutine that owns its DOM,
JavaScript, style and layout; nothing else touches them. Network fetches,
image decodes, script compilation and rasterization run on other
goroutines and hand results back as tasks on the loop. The compositor
goroutine only reads finished bands, so scrolling stays smooth while the
loop is busy. The ui runs on its own goroutine and talks to pages through
`SendInput`, `Navigate`, `Page.Do` (run a function on the loop and wait)
and the `Config` callbacks. Details: "Threading model" below.

**Where JavaScript fits.** `js` is a self-contained ECMAScript engine with
no browser knowledge. `webapi` builds the `window` global on top of it:
DOM, CSSOM, events, timers, fetch, storage, canvas, media, WebRTC, Wasm
(`wasm`) and WebGL (`webgl`) bindings, using the host-class API of `js`
(`DefineClass`, `NewHostObject`, `HostHooks`). The engine implements
`webapi.Host` and drives the `webapi.Window` from its loop: executing
scripts, dispatching events, running timers, animation frames and
microtask checkpoints. Workers and worklets get their own goroutine and
their own `js.Runtime`.

## Ground rules (all contributors)

* Module path: `browser`. Go toolchain: `go` (1.27, on PATH via ~/.local/bin).
* `CGO_ENABLED=0` always. `go build ./... && go vet ./...` must pass.
* Allowed dependencies: Go standard library and `golang.org/x/{image,text,net}`
  (all pure Go). Nothing else without approval. Never `import "C"`, never
  `unsafe` for parsing, never `os/exec`.
* Exception: `github.com/ebitengine/purego`, only in `platform/darwin` (macOS
  frameworks) and `platform/vaapi` (Linux VA-API for hardware video). Because
  media/all imports the hardware/OS video codecs, the Linux binary is
  dynamically linked against the system loader (glibc); `go build -tags
  novaapi` gives a static binary without VA-API (no H.264 on PCs; V4L2
  memory-to-memory codecs still run in the media helper). Builds without the
  media helper (`-tags nogpu`, other architectures) run no hardware codec.
  Windows and macOS builds are unaffected.
* GPU helper exceptions (owner decision 2026-12-24): purego may also be used in
  `platform/gpu/gles` (Linux, only `libEGL.so.1` and `libGLESv2.so.2`), which
  runs only inside the sandboxed GPU helper process; it is linked only through
  `platform/gpu/helper/glesbackend` (imported by cmd/browser), so the
  browser-side packages (webgl, webapi, engine, platform/gpu/client) never
  import it and GPU drivers never load in the browser process. The browser may
  start its own executable with `os.StartProcess` (never os/exec, never another
  program) for sandboxed helper roles (`platform/helper`: "gpu", "media"),
  with a fixed argv, an empty inherited environment and an explicit
  descriptor list. `-tags nogpu` builds without the helpers.
* Media helper (owner decision 2026-12-24): hardware/OS video codecs run in
  the sandboxed "media" helper, never in the browser process. The browser
  keeps every parser and check (`media/codec/video/hw` validates and frames
  access units) and talks to the helper through proxies registered under
  the real backend names (`media/codec/video/hw/remote`); the helper runs
  the same hw wrapper over the real backends and returns frames in shared
  memory (zero-copy arena). Done on Linux (VA-API/V4L2), macOS
  (VideoToolbox) and Windows (Media Foundation; DXVA hardware decode in the
  helper on by default, `BROWSER_MEDIA_HELPER_DXVA=0` turns it off), `platform/mediahelper`. On Android,
  MediaCodec runs on the Java side in the app's `:media` process
  (`MediaService`, started through the shell: `internal/androidenv`
  `StartMedia`, `platform/android/media.go`), behind the same protocol
  as the backend "mediacodec"; it is a crash boundary, not a sandbox. `BROWSER_MEDIA_HELPER=0` (unsafe) keeps codecs
  in-process.
* Vendored exception: source copied from wazero (Apache-2.0; binary decoder,
  validator, converted spec tests) lives in `wasm/internal/wazero/` (all Wasm code under `wasm/`) with
  its LICENSE/NOTICE kept. It is our code from then on (no go.mod dependency).
* Java exception (Android, owner decision 2026-12-24): the Android app's shell
  lives in `android/shell/` (Java 8 language level, no third-party libraries,
  no AndroidX/Kotlin/Gradle; built by `android/build.sh` with the SDK
  build-tools at build time only). It starts the Go browser as a child process
  from `nativeLibraryDir`; the Go side still never execs anything. Keep the
  Java small: everything that can be Go stays in Go (`platform/android`).
* iOS embedding, Swift shell and cgo exception (owner decision 2026-12-25):
  because `GOOS=ios` cannot link without cgo and iOS apps cannot spawn a
  separate Go executable, `cmd/browser/ios.go` (`//go:build ios`) is the sole
  file in the repository permitted to `import "C"`. It exports only
  `OmbrineStart`, `OmbrineMemoryWarning` and `OmbrineSetMemLimit` for
  `-buildmode=c-archive` (`libombrine.a`), with no untrusted web input
  crossing the cgo boundary. The small Swift UIKit shell lives in `ios/shell/`
  (zero third-party libraries, minimal `ios/Ombrine.xcodeproj`, built by
  `ios/build.sh` with Xcode `CODE_SIGNING_ALLOWED=NO` into an unsigned `.ipa`
  that users self-sign). `GOOS=ios` excludes `platform/darwin`, `purego`,
  VideoToolbox, Seatbelt and all helper processes (`os.StartProcess`),
  reusing `platform/android` over an in-process `socketpair` with anonymous
  `mmap` frame buffers (`android/PROTOCOL.md`). Enforced on every platform by
  `TestNoCgoOutsideIOS` and `TestIOSDepsClean` in `cmd/browser/ios_policy_test.go`.
  All other platforms remain `CGO_ENABLED=0`.
* The project is licensed Apache-2.0 (LICENSE).
* Untrusted input must never panic the process: parsers return errors or
  recover; recursion depth is bounded; allocations sized from input are capped.
* Each package ships unit tests (`go test ./<pkg>/...`). Keep tests fast (<30s).
* Only edit the packages you own. If you need something from another package
  that does not exist yet, write a minimal local adapter/interface and note it
  in your package's `TODO.md`; don't edit others' code.
* Public APIs listed below are contracts. You may add to them; don't rename or
  remove without updating every caller.

## Package map

| Package | Owner phase | Purpose |
|---|---|---|
| `internal/geom` | done | Point, Rect, affine `Matrix` (canvas a..f layout) |
| `js` | 1 | JavaScript engine: lexer, parser, bytecode compiler, stack VM, object model, builtins, embedding API |
| `js/regexp` | 1 | ECMAScript regular expressions (backtracking, unicode, named groups, lookbehind) |
| `js/syntax` | 1 | JavaScript lexer and parser to the AST (scripts, modules, lazy function reparsing), bounded depth, interruptible |
| `js/internal/{wtf8,segment,jsmath}` | 1 | JS engine internals: WTF-8 storage of UTF-16 strings in Go strings, a copy of gfx/text/segment for Intl.Segmenter (js must not import gfx), Math functions bit-exact with Chromium on Linux |
| `wasm` | wasm | WebAssembly engine: decode + validate (vendored wazero decoder/validator in `wasm/internal/wazero`, importable only by `wasm/...`), lazy translation to a register IR, bounds-checked interpreter (no executable memory, no unsafe), Store/Instance/Memory/Table/Global, resource limits and interruption; JS API bindings in `webapi/wasm*.go` (see "wasm" contracts) |
| `dom` | 1 | DOM tree: Node, Document, Element, Text, Comment, attributes, events (Go-side) |
| `dom/xpath` | 1 | XPath 1.0 lexer, parser, evaluator, axes and core function library over `dom`, bounded against hostile expressions; bound to `document.evaluate` in `webapi/xpath.go` |
| `html` | 1 | HTML5 tokenizer + tree builder (WHATWG), fragment parsing, serialization |
| `css` | 1 | CSS syntax, parser, selectors L4, cascade, computed values, media queries |
| `gfx` | 1 | 2D vector rasterizer (paths, AA fill, stroke, gradients, patterns, clip, compositing); DecodeImage wraps imagecodec |
| `imagecodec` | 1 | Our own PNG/APNG, JPEG, GIF, WebP, AVIF, BMP, ICO/CUR decoders + own inflate (no stdlib/x decoders; each in `imagecodec/internal/<format>`, AV1 for AVIF in `internal/avif/av1`); strict limits, fuzzed |
| `gfx/text` | 1 | Font loading (own hardened sfnt parser in gfx/text/sfnt), glyph outlines → gfx paths, shaping, line metrics |
| `gfx/text/{ot,otcolor,otvar,segment,woff}`, `gfx/text/internal/brotli` | 1 | Text stack parts: OpenType layout (GSUB/GPOS, script shapers), colour fonts (COLR v0/v1, CPAL, CBDT, sbix), variable fonts (fvar/avar/gvar/HVAR), Unicode segmentation (UAX #14 line breaks, UAX #29, UAX #9 bidi), WOFF 1/2 to sfnt, Brotli for WOFF2 |
| `gfx/filter` | 1 | SVG / CSS filter primitives and filter() functions on premultiplied images, parallel where large |
| `gfx/pdf` | printing | PDF writer: a page's vector-mode gfx.Canvas (gfx/vector.go) becomes PDF content: paths, clips, transparency groups, shadings, images (JPEG passthrough, Flate + SMask), text with subset embedded fonts (TrueType glyf / CFF → CID-keyed, Type 3 fallback) and ToUnicode CMaps, link annotations, named destinations, document outline (SetOutline: bookmarks from headings); raster fallback for what PDF cannot express |
| `pagesave` | saving | "Save page as" file formats: MHTML writer and bounded, fuzzed parser (RFC 2557 multipart/related, Chromium-compatible: Content-Location/Content-ID lookup), CSS url()/@import rewriter, safe resource file names for "Webpage, complete" (`Namer`, `FolderName`); no DOM or network (engine/savepage*.go takes the snapshot, engine/mhtmlview.go opens archives) |
| `pdfread` | pdfview | PDF parser for hostile files: lexer/objects, xref tables and streams, incremental updates, object streams, broken-file recovery (object scan), bounded reference depth and cycle detection; filters (Flate, LZW, ASCII85/Hex, RunLength, predictors; DCT/JPX handed to the image decoders, CCITT and JBIG2 in subpackages); standard security handler (RC4, AES-128/256, user/owner password); page tree, destinations, outlines, link annotations (no JavaScript, Launch or other actions are ever represented); content stream tokenizer with inline images; `Budget` (ops, decoded bytes, pixels, fonts, deadline, interrupt) |
| `pdfread/ccitt`, `pdfread/jbig2`, `pdfread/jpx` | pdfview | Bounded decoders: CCITT G3/G4 fax, JBIG2 (generic, refinement, text, halftone regions), JPEG 2000 (J2K/JP2 codestreams, the PDF subset); output caps checked before allocation, fuzzed |
| `pdffont` | pdfview | PDF font programs: Type 1 (eexec, charstrings), bare CFF (CID-keyed too) and TrueType glyph outlines as sfnt segments, built-in encodings and the Adobe Glyph List; bounded charstring interpreters |
| `pdfrender` | pdfview | PDF page renderer onto gfx.Canvas: graphics state, paths, clipping, text (simple/CID/Type 3 fonts via pdffont, substitutes via gfx/text, ToUnicode/CMaps), images and inline images, colour spaces (Device*, ICCBased approximated, Lab, Indexed, Separation/DeviceN with bounded PostScript calculator functions), shadings 1–7, tiling/shading patterns, transparency groups, soft masks, blend modes, annotation appearance streams; text extraction with positions; every render charged to a pdfread.Budget |
| `pdfform` | pdfview | Interactive forms (AcroForm): bounded, cycle-safe field tree (text incl. multi-line/comb/max length/password, check boxes, radio groups, combo and list boxes, push buttons), user values, appearance streams generated from /DA and /MK (text measured with the renderer's fonts through pdfrender FormFonts, glyph outlines for text no document font has), XFA detection, save as an incremental update (pdfread WriteUpdate); no JavaScript; fuzzed |
| `reader` | reader | Reader view: article extraction from a parsed DOM in the spirit of Readability (metadata from JSON-LD/Open Graph/meta, paragraph scoring, sibling gathering, conditional cleaning, lazy images), the content rebuilt as a fresh DOM from an element/attribute allowlist (no scripts, handlers, forms, frames; URLs absolute, http(s)/mailto/fragments only, ids renamed); the script-free reader page (themes light/dark/sepia/auto, font size, width, print style), Markdown and text output; bounded copy (nodes, depth, text) and step budget, fuzzed. Engine glue in engine/reader.go, button in ui/reader.go |
| `netload` | 1 | Resource loading: http(s) (own connection pools, HTTP/2, HTTP cache, auth), WebSocket, file, data:, about:; cookies with partitioning, HSTS, HTTPS-Only, client hints; charset sniffing |
| `doh` | netload | DNS over HTTPS (RFC 8484): strict DNS wire parser, SVCB/HTTPS records (ECH configs, alpn, address hints), provider presets and prefs (`secureDNS` prefs section), `Resolver` implementing `netload.Resolver` (fallback/strict modes, local names to the system resolver, captive portal hint); installed per profile by profile/securedns.go |
| `internal/brotli`, `internal/zstd` | netload | Pure-Go Brotli (copy of gfx/text's, plus an incremental Reader) and Zstandard (RFC 8878, whole-buffer and incremental Reader) decoders with output/window caps |
| `internal/whatwgurl` | netload | The single WHATWG URL parser: basic URL parser with state overrides, host parser (IPv4/IPv6/opaque, UTS #46 domain to ASCII), serializer, origins, URL API setters, x-www-form-urlencoded; `NetURL` converts records to `*url.URL`. netload.Resolve, dom base URLs and the URL/Location/hyperlink bindings all use it |
| `internal/origin` | netload | The HTML origin model: tuple origins (scheme, host, port) and opaque origins with a unique identity, same-origin checks, serialization |
| `internal/secfetch` | netload | The security-aware fetch path shared by engine and webapi: request and credentials modes, CORS checks and preflight (with a cache), response and redirect tainting, decided from the initiator's origin, over netload |
| `internal/csp` | csp | Content Security Policy Level 3 parser and decision functions (requests, inline scripts and styles, event handlers, `javascript:` URLs, eval and Wasm, nonces and hashes, sandbox, upgrade-insecure-requests, Trusted Types directives, Subresource Integrity metadata, Chromium console messages); enforced by engine/csp.go and webapi/csp.go (frame-ancestors stays in engine/framepolicy.go) |
| `internal/sharedmem` | coi | Memory shared between agents: SharedArrayBuffer / shared Wasm memory backing stores (allocated once at their maximum, never moved), sequentially consistent atomics, waiter lists shared by Atomics.wait/notify/waitAsync and memory.atomic.wait/notify, agents ([[CanBlock]], interrupt) |
| `internal/coi` | coi | Cross-origin isolation policies: COOP/COEP (+ -Report-Only) and CORP parsers (Chromium structured-field rules), Fetch's cross-origin resource policy check with the COEP require-corp/credentialless rules, COOP matching (same-origin-plus-COEP, browsing context group switches); applied by engine/coi.go and webapi/coi.go |
| `internal/urlpattern` | netload | URLPattern (tokenizer, pattern parser, constructor string parser, canonicalization via whatwgurl, matching with js/regexp under step limits); bound in webapi/urlpattern.go |
| `internal/ipp` | printing | Pure-Go IPP/1.1 client (RFC 8010 encoding, bounded decoder) for the local CUPS server over its unix socket (Linux, macOS /private/var/run/cupsd) or port 631: list printers with their capabilities (media, sides, colour, copies, collate, number-up, quality, media sources), Print-Job, job state; `Device`: driverless IPP Everywhere printers addressed by URI (private/link-local/loopback addresses only, streamed jobs); PWG Raster writer (image/pwg-raster, back-side transforms); `ipptest`: fake IPP Everywhere printer and PWG Raster reader for tests |
| `internal/printraster` | printing | Page bitmaps of a print job's PDF (pdfread + pdfrender) one page at a time at a printer resolution, bounded, landscape pages optionally turned onto portrait media: input of PWG Raster (ui/printnet.go) and Windows GDI (internal/winprint) |
| `internal/dnssd` | printing | DNS-SD browser (RFC 6763) over one-shot legacy-unicast mDNS queries (RFC 6762 6.7: ephemeral port, no 5353 bind or group join, coexists with Avahi/mDNSResponder): PTR/SRV/TXT/A/AAAA with follow-up queries, own bounded name/record parser (instance names may contain dots), only private/loopback/link-local sources and addresses; driverless printer discovery (_ipp._tcp) for the print dialog |
| `internal/winprint` | printing | Windows spooler printers through GDI with no cgo (winspool.drv/gdi32.dll via syscall): queues and capabilities (DeviceCapabilitiesW: papers, duplex, colour, copies, collate, resolutions, bins), job options in the driver DEVMODEW, pages rasterized by internal/printraster and drawn with StretchDIBits in bands; stubs elsewhere; the print dialog's Windows printers (ui/printwin*.go) |
| `internal/gctune` | memory | Process GC policy for `cmd/browser`: heap-goal floor (GOGC raised while the live heap is small: faster start-up), soft memory limit at 70% of RAM, navigation boost (GOGC 400, extra heap goal capped at RAM/16, at most 512 MB), headroom cap while the user is idle (heap goal = live heap + RAM/32, 256-512 MB, in place of twice the live heap; lifted during a page load and for 10 s after input: `gctune.Active`, called by `engine.Page.SendInput`), release of free heap pages when the process goes quiet or idle, on Linux with transparent huge pages set to "always" the process's huge-page flag is turned off while it has been quiet for 30 s or its heap is far smaller than what it returned (thp.go: stops khugepaged refilling returned memory), GOMAXPROCS = physical cores on SMT machines; one process-wide limiter of forced collections (rate.go: at most one every 5 s, shared by the releases above and by the budgets of dom, js, webapi, media/mse and platform/android, whose synchronous checks refuse rather than wait when it is spent); GOGC/GOMEMLIMIT/GOMAXPROCS env override |
| `internal/scratch` | memory | Size-classed free lists for frame- and pass-scoped work buffers (layer pixels, rasterizer accumulators, blur rows, diff tables): survive GC cycles unlike sync.Pool, bounded per pool, trimmed after cycles they sat unused and dropped when the process goes quiet; stdlib only |
| `internal/i18n` | i18n | Translations of the UI only (chrome, internal pages, error pages, menus, text mode): `T(id, src, args...)` with named placeholders, ICU-style plural/select, CLDR plurals and number/byte/percent/date formats for en, fr, es, de, it, pt-BR, ru, ja, ko, zh-CN, the `qps` pseudo-locale, language choice (setting, else the OS); catalogs `locales/<lang>/*.json` embedded, glossary in `locales/GLOSSARY.md`; stdlib only, any package may use it ([Translations](#translations-internali18n)) |
| `internal/brand` | all | The single source of the product's name and identifiers: `Name` ("Ombrine"), `ID` ("ombrine": paths, tokens, non-page user agents), `AppID` ("org.ombrine.Ombrine": Wayland app_id, X11 WM_CLASS, Windows AUMID, macOS bundle id, .desktop name), `Website`, `ReleasesURL` (the GitHub Releases page: about:version links to it, nothing fetches it), `LegacyName` ("browser-go", read for migration only); the logo (icons.go: `IconPNG`/`Icon` 16–1024 px, 16 = the dedicated favicon drawing, `MacIconPNG` macOS tile, `SVG` sources; embedded from `assets/`, palette and usage in assets/README.md); standard-library imports only, any package may use it. Pages see the name only in the UA product token and the client-hints brand (netload/clienthints.go) |
| `internal/iconfile`, `cmd/mkicons` | logo | Icon containers from PNGs: .ico (PNG entries), .icns (icp4/icp5, ic07–ic14 PNG entries), Windows resource COFF objects (`.syso`, RT_GROUP_ICON + RT_ICON, 386/amd64/arm64) and bounded readers for checking them; `cmd/mkicons` writes `cmd/browser/rsrc_windows_*.syso` (exe icon), stand-alone .ico/.icns and the Linux desktop entry + hicolor icons (`-xdg`); window icons are set at run time by the backends from `brand.Icon` (X11 `_NET_WM_ICON`, Wayland xdg-toplevel-icon-v1, Windows WM_SETICON, macOS Dock icon outside a bundle), the bundle's AppIcon.icns by cmd/mkapp (docs/releasing.md "Icons") |
| `internal/appdirs` | profile | Default per-OS directories: profile (XDG data / `~/Library/Application Support` / `%LOCALAPPDATA%`), disk cache (XDG cache / `~/Library/Caches` / `%LOCALAPPDATA%`), the locations of older versions (pre-rename `browser-go` folders, then the older `~/.local/share/browser-go` profile; migrated by `profile.Open`) and the protected roots of netload's file: policy; stdlib only |
| `internal/buildinfo` | release | Build identification: ldflags `Version`/`Commit`/`BuildDate`/`Variant` plus `runtime/debug.ReadBuildInfo` (Go version, build tags, VCS revision and time), semver parsing and comparison (fuzzed), the build's age (`StaleAfter`, 180 days: the offline old-build note on about:version); stdlib only. Used by engine/aboutversion.go and netload/clienthints.go (UA product token). There is no updater (owner decision 2026-12-24): nothing in the browser contacts a release server; users update by hand (docs/updates.md) |
| `internal/release` | release | Kept on owner request but unused by releases (which publish an unsigned SHA256SUMS, owner decision 2026-12-24). The release owner's signing formats, imported only by cmd/release-sign and never linked into the browser (cmd/browser `TestBrowserHasNoUpdater`): DSSE envelopes with Ed25519 signatures, the signed release manifest and HSTS list formats (bounded, fuzzed parsers); stdlib + internal/brand + internal/buildinfo |
| `cmd/release-sign` | release | Kept on owner request but unused by releases (they publish an unsigned SHA256SUMS). Owner tool: Ed25519 key generation (PKCS#8 PEM, optionally PBES2-encrypted, openssl-compatible), SHA256SUMS with a raw Ed25519 signature (openssl-verifiable), DSSE manifest and HSTS list signing, prepare/attach signing for hardware tokens, verification; never linked into the browser |
| `profile` | netload | On-disk user profile: persistent cookies, HSTS, HTTP disk cache, localStorage (storage.go: `Storage` areas per (top-level site, origin) with the 5 Mi code unit quota, a profile-wide cap with LRU eviction of other origins' unused areas, and subscriptions that carry the storage event between the documents of an area; `NewMemoryStorage` for sessionStorage and page memory areas), storage buckets (buckets.go: IndexedDB, Cache API and Service Worker registrations per (top-level site, origin), shared quota, LRU eviction, clearing; cachestore.go, swstore.go: `Bucket.ServiceWorkers`, `Profile.ServiceWorkerKeys`), history, bookmarks, settings and per-site settings (prefs.go: typed Prefs, change subscription; about:settings sections register with engine.RegisterSettingsSection; JavaScript runs by default, in the GUI too since 2026-12-23, unless the user chose a global tier in about:settings (Prefs.JavaScriptSet; PrefStore.SetJavaScriptDefault sets the unset default, now true everywhere), three trust tiers, profile.JSTier: blocked, first-party only, allowed (jstier.go); a tab's tier comes from engine.Config.SiteJSTier, or a site override saved with the pin: ui/jsbutton.go, ui/jstier.go, engine/sitesettings.go), session restore (sessionstate.go: every window with geometry, recently closed tabs and windows, a running mark for crash recovery; ui/sessionrestore.go restores background tabs discarded); in-memory private mode (OpenPrivate; `ShareBookmarks` gives a private window of a regular run the regular profile's bookmarks, shown and saved; `Prefs.AlwaysPrivate`: "Always open private windows", ui/alwaysprivate.go); containers (containers.go: named identities such as Work or Banking, each a container profile with its own cookie jar, HSTS, HTTP cache, DNS/TLS state, site storage and permission store, sharing the root profile's history, bookmarks and settings; `Profile.Namespace` keys process-wide registries such as BroadcastChannel and Web Locks; ui/containers.go opens container tabs) |
| `profile/cachestore` | cachestorage | Cache API backend of one storage bucket (`<bucket>/caches.kv`, memory in private profiles): named caches in creation order, one entry per request URL (fragment removed; Chromium), Vary/ignoreSearch/ignoreMethod/ignoreVary matching, Chromium padding of opaque responses, one package profile/idb/kv transaction per operation (atomic, crash-safe), strict fuzzed record decoders that repair on load, bounded caches/entries/URL/header/body/batch/result sizes, a per-bucket serial operation queue, deleted-but-held caches kept until released; quota and clearing through profile.Bucket; JS bindings in webapi/cachestorage.go (window.caches and self.caches in secure contexts) |
| `profile/swstore` | sw | Service Worker registration store of one storage bucket (`<bucket>/serviceworkers.kv`, memory in private profiles): one registration per scope with its active/waiting versions, each version's script resources (URL, kept response headers, body), version IDs assigned by `Put`, unreferenced versions deleted in the same package profile/idb/kv transaction, metadata indexed in memory (`List` is cheap: navigation lookups), bodies read by `LoadResources`; strict fuzzed record decoders that repair on load, bounded registrations/resources/script/version/URL/header sizes, `Subscribe` for changes and wipes; quota and clearing through profile.Bucket (`ServiceWorkers`, swUsage in bucket.json, `Profile.ServiceWorkerKeys`) |
| `profile/idb`, `profile/idb/kv` | indexeddb | IndexedDB backend of one storage bucket (databases, schemas, records, connection queue and versionchange, transaction scheduling; JS bindings in webapi), on `kv`: a crash-safe ordered key-value store (append-only log replayed into an in-memory B-tree), also used by profile/cachestore |
| `profile/vault` | passwords | Encrypted password and address store in the profile (`passwords.vault`): AES-256-GCM over the whole JSON payload with a random data key, wrapped by the OS keyring (`Protector`), by a PBKDF2-SHA256 primary password, or stored with consent as plaintext; tamper/corruption → Broken (never overwritten until Reset); Chromium origin matching (exact, PSL, http→https upgrade), Chrome-format CSV import/export, `passwordrules` password generation; private profiles never save |
| `webauthn`, `webauthn/cbor` | passkeys | Web Authentication Level 3 protocol for the platform software authenticator: request/result types shared by webapi/credentials.go and engine/passkey.go, RP ID rules (effective domain, PSL registrable suffix, https or http://localhost, no IP hosts), client data JSON, authenticator data, COSE keys (ES256, EdDSA/Ed25519), "none" attestation objects, credential generation, registration and assertion signatures; `webauthn/cbor` is a strict bounded CTAP2-subset CBOR codec (canonical encoder, shortest-form decoder with depth/item/size limits), fuzzed. Passkeys are stored in profile/vault (passkey.go), prompted by ui/passkey.go, managed on about:passkeys |
| `platform/keyring` | passwords | OS keyring as a `vault.Protector`: Secret Service over D-Bus (platform/internal/dbus; dh-ietf1024-sha256-aes128-cbc-pkcs7 or plain sessions), DPAPI (Windows, syscall), Keychain (macOS, platform/darwin via purego); `$BROWSER_KEYRING=none` disables |
| `profile/backup` | profile | Profile export/import as one passphrase-encrypted file (`.bgprofile`): versioned 48-byte header (magic, PBKDF2-HMAC-SHA256 iterations, salt, nonce) authenticated as AES-256-GCM additional data over DEFLATE-compressed JSON holding bookmarks, optional history, the vault's logins/passkeys/never-save sites/addresses, the prefs.json document (settings, site settings, remembered JS choices, feature sections), the content blocker's My filters and site styles, and container definitions with their site assignments (not their data); strict parsing with size and count caps, preview counts, merge or replace per section through each store's own validation (`Bookmarks.ImportBookmarks`, `History.ImportVisits`, `PrefStore.ImportPrefsDocument`, `vault.Import`, `ContainerSet`); UI in about:settings ("Back up and restore", engine/settings_backup.go) |
| `contentblock` | adblock | Ad and tracker blocking: ABP/uBO filter parser and token-indexed matcher (network rules with options, `$document`/`$elemhide` exceptions, cosmetic `##`/`#@#`), compact binary cache, filter list catalog/downloads/updates kept in the profile (`Service`, a `netload.Blocker`), per-page state (`Page`: counts, per-site switch) and per-document cosmetic sheets (`Cosmetic`); opt-in phishing/malware lists in a hashed host/URL index (`ThreatIndex`) and IDN lookalike detection (`Lookalike`); per-site user styles (userstyles.go: `<profile>/contentblock/user-styles.json`, one user-origin sheet per document of the site via engine/userstyles.go, `CheckUserCSS` lists the parts the browser skips; edited in about:settings "Site styles", opened from the site information popup) |
| `download` | downloads | Downloads (Chromium rules): `Manager` (start from a request or take over a navigation's response stream, `.crdownload` temp file opened O_EXCL\|O_NOFOLLOW, finalize by link/rename, Range+If-Range resume and automatic resume, pause/cancel/retry, concurrency cap, disk-space checks, dangerous/insecure download warnings with Keep/Discard, multiple-automatic-downloads limiter, history in the profile, memory only in private mode, never written outside the chosen dir or into the profile), Content-Disposition (RFC 6266/5987) parser, filename suggestion and sanitizing, dedup " (1)", OS Downloads folder |
| `spell` | spellcheck | Hunspell-compatible spell checker: .aff/.dic parser (PFX/SFX with conditions and cross product, flag types, AF/AM aliases, compounding, KEEPCASE/FORBIDDENWORD/NOSUGGEST/NEEDAFFIX/ONLYINCOMPOUND, ICONV/OCONV, REP/MAP/KEY/TRY, BREAK, CHECKSHARPS), ranked suggestions (edits, REP/MAP, keyboard proximity, n-gram), UAX #29 word ranges skipping URLs/emails/acronyms/words with digits, `Checker` over several dictionaries plus personal/ignored words, `Manager` (pinned LibreOffice dictionary catalog with SHA-256, downloads into `<profile>/Dictionaries`, system Hunspell dirs, memory only in private mode, "Custom Dictionary.txt"); engine draws markers (engine/spellcheck.go), ui owns the manager and the context menu (ui/spellcheck.go) |
| `platform/shell` | downloads | OS file integration without os/exec: show in folder / open with the default handler (D-Bus FileManager1 and OpenURI portal on Linux, ShellExecuteW/SHOpenFolderAndSelectItems on Windows, NSWorkspace via platform/darwin), mark of the web (user.xdg.origin.url xattr, Zone.Identifier ADS, com.apple.quarantine); refuses executables |
| `platform/notify` | notifications | Desktop notifications for the Notifications API (engine/notifications.go: permission store, prompt, rate limits; ui/notifications.go: per-tab `engine.Notifier`, browser toast fallback): org.freedesktop.Notifications over platform/internal/dbus, WinRT toasts over raw COM vtables (syscall; AUMID registered under HKCU\Software\Classes\AppUserModelId), UNUserNotificationCenter via platform/darwin (app bundles only); `System()` nil or a failed `Show` means the browser toast |
| `platform` | 1 | OS abstraction used by ui/tui: `Window` and its optional interfaces (clipboard, scale, fullscreen, IME, file dialogs, ...), `Open` (per-OS backend), `RunMain`, audio output and capture, camera/screen capture, accessibility bridges, colour scheme and accessibility preferences, locale; `platform/headless` is the in-memory Window for tests and screenshots |
| `platform/x11`, `platform/wayland` | 1 | Pure-Go X11 wire protocol client (MIT-SHM, core keymaps, XDND, clipboard and PRIMARY, RandR) and pure-Go Wayland client (wl_shm, xdg-shell, xdg-decoration, fractional scale, data device, primary selection, toplevel icon; XKB keymaps via platform/internal/xkb); `$BROWSER_PLATFORM` picks one, else Wayland when available |
| `platform/windows` | win | Win32 backend through syscall (user32/gdi32/imm32): window, input and IME, DPI, clipboard, drag and drop, file dialogs, UI Automation (uia_*.go), WASAPI audio, Media Foundation capture |
| `platform/darwin`, `platform/darwin/vt` | mac | macOS backend over purego: Cocoa window on the main thread (`RunMain`), input and IME, menus, NSAccessibility, AudioQueue, AVFoundation/ScreenCaptureKit capture, Keychain, notifications; `vt` binds VideoToolbox |
| `platform/term` | text | The terminal the process runs in (raw mode, size and resize, byte I/O; termios or the Windows console), used by `tui` |
| `platform/pulse`, `platform/pipewire`, `platform/v4l2` | audio, capture | Linux media I/O in pure Go: PulseAudio native protocol (also pipewire-pulse) for audio out and in, PipeWire video consumer (portal screen capture, sandboxed cameras), Video4Linux2 camera capture |
| `platform/helper` | gpu | Sandboxed helper processes (stdlib only on Linux; macOS Seatbelt via `platform/darwin/seatbelt`, purego; roles "gpu" and "media"): role registry and dispatch (`Register`, `RunIfHelper`; cmd/browser calls it first in main; on Linux media/codec/video/hw/all also dispatches the media role from init through `platform/mediahelper.Dispatch`; on macOS roles run from main only, because framework callbacks wait for package init, and Spawn refuses until main has checked), self re-exec launcher with strict argv + fd checks. Linux: SOCK_SEQPACKET + sealed memfd, user/mount/PID/net/IPC/UTS namespaces with a tmpfs root, Landlock, no_new_privs, no capabilities, seccomp-bpf with TSYNC (per-role `Policy`), stage-2 lockdown. macOS: SOCK_STREAM with length framing + POSIX shm sized once, kqueue parent-death, deny-default Seatbelt profile applied after the frameworks load (per-role Mach-service rules). Windows: restricted token (privileges deleted except bypass traverse, deny-only groups, restricting SIDs Users, Everyone and logon) at low integrity in an AppContainer without capabilities (NtCreateLowBoxToken), started suspended and assigned to a job (kill on close, one process, memory ceiling, UI limits) before it runs; two inherited anonymous pipes with length framing plus a pagefile-backed section; the helper verifies its handles, job and token, DLLs load from System32 only; LockDown adds untrusted integrity and process mitigations (win32k off, no dynamic code, Microsoft-signed only, strict handles), steps marked "?" best effort; desktop access (D3D11/DXVA) per SpawnOptions.Desktop; the media role is dispatched from init as on Linux. Backoff |
| `platform/gpu/...` | gpu | GPU WebGL through the sandboxed "gpu" helper (Linux first; off by default, per-site opt-in): `proto` wire protocol and the `proto.Conn` webgl uses, `client` browser-side spawn/transport/supervisor (deadlines, crash and hang detection, restart with backoff, site blocking, required GLES feature check, idle shutdown), `sandbox` the GPU device/driver policy, `helper` the role, `gles` the helper-only EGL/GLES executor (purego) |
| `webgl/glslgen` | gpu | GLSL ES 3.00 emitter from linked, validated sir programs for the GPU path (generated identifiers only, loop caps, clamped indexing); differential-tested against the sir interpreter |
| `media/codec/video/hw/remote`, `platform/mediahelper` | mediahelper | Hardware/OS video codecs out of process: `remote` is the bounded, fuzzed wire protocol (configure, decode, flush/reset, encode, capabilities), the helper-side server and the browser-side client (proxies registered with `hw.Replace` under the real backend names, per-call deadlines, crash/hang restart with backoff, disable after repeated crashes, idle exit, zero-copy frame arena in shared memory; Android only: Surface-mode decoders for hardware video layers, `OpSetSurface`/`OpPresent` and metadata-only frames, accepted by the client only on a Surface session and refused by the desktop helper server); `mediahelper` is the "media" role of `platform/helper` (Linux: render nodes, non-USB V4L2 codec nodes, libva and drivers read-only; macOS: VideoToolbox, Seatbelt allowing only the two coremedia XPC services; Windows: Media Foundation in an AppContainer with no capabilities, DXVA on by default (desktop access; lock-down by probe: hardware decoder, strict handles at low integrity; none, the full set as best effort), `BROWSER_MEDIA_HELPER_DXVA=0` for software MFTs fully locked down; Android: no role, the shell's `MediaService` (Java, `:media` process, MediaCodec) behind the proxy "mediacodec", started through `internal/androidenv`; `Dispatch` runs from media/codec/video/hw/all on Linux and Windows, from main on macOS). Capability answers (canPlayType, MediaCapabilities, WebCodecs) are fixed for the session at start (`hw.FreezeCaps`) from the previous run's probe, saved as `hwvideo-caps.json` in the profile (`mediahelper.UseCapsCache`, called by cmd/browser); without a usable snapshot the start waits at most 2 s for the probe (Android: keyed to the SDK level, frozen when the shell connection is up) |
| `platform/vaapi`, `platform/v4l2m2m` | video | Linux hardware video codecs: VA-API through the system libva (purego, the only Linux exception; `-tags novaapi` builds without it; H.264 decode/encode, VP9 profile 0/2 and AV1 main decode from headers the Go decoders' parsers produce) and V4L2 memory-to-memory codec devices (ARM boards) |
| `platform/internal/...` | platform | Shared backend helpers: `ptypes` (window-system-neutral types), `dbus` (+`dbustest`), `xdgportal`, `keysym`, `xkb`, `compose`, `xcursor`, `urilist`, `shmfile`, `pixconv`, `audiobuf`, `mjpeg` |
| `platform/android`, `android/` | android | Android (and shared iOS) backend: on Android, the Go browser runs as a child of the Java shell (`android/shell`), and `platform/android` implements `Window` and the optional interfaces (Scaler, ScreenInfoer, ColorSchemer, Fullscreener, Clipboard, TextInput, TextInputStater, TouchEventer, Backgrounder, FileDialoger via SAF fds, VideoLayerer: hardware video layers, VIDEO_LAYERS (117) with at most `platform.MaxVideoLayers` (4) layers, each a SurfaceView behind the page that the shell's `:media` MediaCodec decodes into) over one Unix socket (`android/PROTOCOL.md`: bounded messages, SCM_RIGHTS fds checked with fstat, token + SO_PEERCRED auth), with frames in memfd shared memory; recognises gestures (tap, long press, drag, fling, pinch) until the ui takes raw `TouchEvent`s; provides keyring (Android Keystore), notifications and open/share to platform/keyring, platform/notify and platform/shell through `platform/internal/hostsvc`. `platform.Open` picks it when `$OMBRINE_ANDROID_SOCK` is set. Build: `android/build.sh` (arm64 `GOOS=android` PIE, x86_64 static `GOOS=linux`). On `GOOS=ios`, `OpenFD` attaches to the Swift shell's pre-connected `socketpair` with off-heap anonymous `mmap` frame buffers (`buffers.go`) |
| `internal/androidenv` | android | What the Android shell tells the browser (env at exec, socket updates): `Active()`, DNS servers and Private DNS, memory class and RAM, locales, app dirs; sets `time.Local` from `$TZ` via Android's packed tzdata. Android-specific behaviour elsewhere tests `androidenv.Active()`, not `runtime.GOOS` (the x86_64 build is GOOS=linux) |
| `internal/iosenv`, `ios/` | ios | Native iOS app embedding (`GOOS=ios`, iOS 15+): `internal/iosenv` (stdlib-only) carries the startup configuration (`DataDir`, `CacheDir`, `Locales`, `MemLimitBytes`, `Scale`, one-shot `StartFD`, network-change callbacks) passed into `cmd/browser/ios.go` (sole `import "C"` file, `-buildmode=c-archive`), keeping iOS mobile UI/budgets/UA/fonts decoupled from Android-only hooks; `ios/shell/` is the Swift UIKit shell (zero third-party deps, `CALayer`/`CGImage` zero-copy `mmap` presenter, `UITextInput` mirror, Keychain AES-GCM vault wrapper, `NWPathMonitor`, document picker, share sheet, edge-back swipe), built unsigned by `ios/build.sh` via `ios/Ombrine.xcodeproj` |
| `platform/web` | wasmport | Backend of the browser compiled to WebAssembly (`GOOS=js GOARCH=wasm`, syscall/js): one Window drawn into the hosting page's `<canvas>` (putImageData of the dirty rectangle), input from its DOM events, devicePixelRatio, cursor, paste-event clipboard; `Network` = netload's dial override in a page (in-page `http://demo.test/` sites, the page's own http origin via fetch(), else the WebSocket relay `Proxy` of `cmd/wsproxy`; TLS stays in the module). Demo page and tools: `cmd/wasmdemo` (README.md), `cmd/wsproxy` |
| `a11y` | a11y | Accessibility model shared by producers and platform bridges: Chromium-named roles, states, `Node` snapshots, `Update` batches with events, thread-safe `Mirror` per tree, `Hub` (chrome tree + grafted per-tab trees, Active only while an assistive technology listens), hypertext/text-boundary helpers; depends on internal/geom only |
| `a11y/axtree` | a11y | Builds a page's accessibility tree from dom + style + layout (HTML-AAM, ARIA 1.2, accname 1.2, Chromium inclusion rules), incrementally from mutation/state/style-change logs with bounded work; driven by engine/a11y.go; checked against Chromium by `cmd/oracle -a11y` |
| `platform/atspi` | a11y | Linux/BSD AT-SPI2 bridge: finds the accessibility bus via org.a11y.Bus, embeds in the registry, serves a Hub as AT-SPI objects (Accessible, Application, Component, Action, Text, EditableText, Value, Selection, Hyperlink, Hypertext, Document, Collection) and emits events, over platform/internal/dbus; Windows UIA lives in platform/windows (uia_*.go), macOS NSAccessibility in platform/darwin (a11y_*.go) |
| `platform` audio | audio | `platform.OpenAudio` → `AudioStream` (float32 Write with backpressure, Position clock for A/V sync, cork/flush/drain, loss detection); `platform/pulse` (pure-Go PulseAudio native protocol, also PipeWire), WASAPI (`platform/windows`), AudioQueue (`platform/darwin`), `platform/headless` silent/recording streams; `OpenAudioOrSilent` fallback |
| `media/container/{mp4,webm}`, `media/codec/video/...` | video | MP4/fMP4 and WebM/Matroska demuxers + MSE segment parsers; `video.Decoder` (frames: planar YUV 8/10/12-bit, pooled, `Release`), registry with `Caps` and RFC 6381 codec-string parsing, parallel YUV->RGBA (`ToRGBA`, `ToRGBAScaled`; BT.601/709/2020, limited/full); decoders `vp9` (profiles 0-3, tile/row-pipelined threads; DSP in `vp9/internal/{itx,lf,ipred,mc}`) and `av1` (adapter over `imagecodec/av1video`, the AVIF AV1 decoder extended with inter frames, film grain, tile/post-filter threads). Contracts in media/README.md |
| `media/codec/video/{hw,hw/all,hw/mf,hw/vt}` | video | Hardware and OS video codecs behind one backend-neutral layer: `hw` (registry, capabilities, policy; `$BROWSER_HWCODEC`; validates every unit before a backend sees it: H.264/HEVC syntax gates, VP9 via `vp9.HeaderParser`, AV1 via `av1video.HeaderParser`; a VP9/AV1 backend failure moves the stream to the Go decoder at the next key frame), `hw/all` wires this OS's backends (VA-API and V4L2 M2M on Linux, Media Foundation `mf` on Windows, VideoToolbox `vt` on macOS) and the pure-Go VP9/AV1 fallbacks; `hw/hwtest` is a fake backend for tests |
| `media/codec/video/{h264,h264syntax,hevc}`, `vp8`, `vp8enc` | video | Bitstream gates in front of OS/hardware decoders (H.264 access units and syntax validation, HEVC parameter sets), a pure-Go VP8 decoder (bit-exact with libvpx) and the one software video encoder (real-time VP8 for WebRTC senders) |
| `media/mstream`, `media/mstream/capturesrc` | webrtc | Go-side MediaStream model (tracks, streams, sources: camera, microphone, screen, remote RTP, canvas; sink fan-out of frames and 10 ms audio chunks; getUserMedia constraint resolution) and the sources built on platform capture devices |
| `rtc/...` | webrtc | WebRTC stack in pure Go: `pc` (RTCPeerConnection core: signaling, transceivers, BUNDLE transport), `sdp`, `ice` (+`mdns`, `stun`, `turn`), `dtls`, `srtp`, `rtp`/`rtcp`, `sctp` + `datachannel`, `cc` (congestion control, pacing), `vjb` and `neteq` (video and audio receive buffers), `audioproc` (echo cancellation, noise suppression, AGC) and `audiodevice` (call audio engine); `pc/pctest` for tests; JS bindings in webapi; security policy in engine/SECURITY.md |
| `media/recorder`, `media/container/{webmmux,mp4mux}` | recording | MediaRecorder's Go side: consumes the first video and audio track of an `mstream.Stream` (sinks), encodes off the producer goroutines (Opus or float PCM at 48 kHz; VP8, or VP9/AV1/H.264 from the encoder registry; bounded input/packet/output queues), pause without timeline gap, timeslices; Chromium's mimeType resolution and isTypeSupported (`Parse`, `Resolve`); `webmmux` writes live WebM/Matroska as Chromium (unknown-size Segment/Clusters, SimpleBlocks, finalized with SeekHead/Duration/Cues when delivered in one blob), `mp4mux` fragmented MP4 (H.264 + Opus, only when an H.264 encoder exists); JS bindings in `webapi/mediarecorder.go` |
| `media/webcodecs` | WebCodecs | WebCodecs' Go side: codec strings parsed as Chromium (`ParseVideoCodec`/`ParseAudioCodec`), isConfigSupported answers from the Go decoders and `hw.Capabilities` (VP8/VP9/AV1 decode in Go, H.264/HEVC via `hw`; VP8 encode in Go, H.264 via the hw/OS encoders; Opus encode), `Frame` (a VideoFrame resource wrapping `video.Frame` zero-copy, refcounted; buffer layouts, copyTo rects/layouts/RGB conversion, alpha, orientation), `Audio` (AudioData sample formats with Chromium's conversions), `VideoDecoder`/`VideoEncoder`/`AudioDecoder`/`AudioEncoder` drivers (H.264 Annex B/AVCC, OpusHead description, recover at the codec boundary) and `Worker` (a goroutine only while work is queued). JS bindings in `webapi/webcodecs*.go`: control message queues (bounded, coalesced dequeue events, generation counter for reset/close), frames charged to a per-page budget and freed by GC cleanup with Chromium's warning, transfer via postMessage (clone.go), VideoFrame as a CanvasImageSource (canvas_image.go: drawImage, createImageBitmap, createPattern, texImage2D), ImageDecoder over imagecodec; codecs and ImageDecoder only in secure contexts |
| `media/codec/audio/...` | audio | Pure-Go audio decoders (opus, aac incl. SBR/PS, vorbis, mp3, flac, pcm; for calls also g711, g722 and comfort noise `cn`) behind `audio.Decoder`, and encoders (opus, g711, g722) behind `audio.Encoder` (interleaved float32, WAVE channel order); `resample` (polyphase sinc), `mix` (Chromium channel mixing), `stretch` (WSOLA tempo); audio-only containers `media/container/{ogg,adts,mp3,flac,wav}` |
| `media/webaudio` | audio | Web Audio rendering engine (graph, AudioParam automation, nodes, offline/real-time rendering, decodeAudioData); JS bindings in `webapi/webaudio.go` |
| `media` (core) | media pipeline | Shared media types (`Track`, `Sample`, `Ranges`, `ContainerFormat` registry with demuxers and MSE segment parsers); `media/all` blank-imports every container and codec; `media/support` (canPlayType/isTypeSupported tables, Chromium answers), `media/webvtt` (WebVTT parser and cue text DOM), `media/mse` (MSE coded frame processing, track buffers, eviction, Chromium quotas), `media/pipeline` (per-element player: progressive and MSE sources, off-loop demux/decode workers, audio clock, late-frame dropping, playbackRate, seek preroll, readiness), `media/controls` (Chromium-like default controls: paint + hit test) |
| `webapi` media | media pipeline | HTMLMediaElement state machine (`webapi/media.go`: networkState/readyState, events, autoplay policy, preload, seeking, play promises, page lifecycle), MediaSource/SourceBuffer/ManagedMediaSource (`media_mse.go`), text tracks and VTTCue (`media_tracks.go`), Media Session, MediaCapabilities, EME stub (`media_misc.go`); engine glue in `engine/media.go` (frames to layout via `layout.MediaProvider`, controls input, keyboard shortcuts, fullscreen) and `engine/media_audio.go` (audible callback, tab mute) |
| `style` | done | dom↔css glue: css.Element wrapper, querySelector hook, sheet collection, cached ComputedStyle per node, incremental invalidation |
| `anim` | 2 | CSS transitions and animations (@keyframes) for a document, applied through the style resolver's `Override` hook and advanced once per frame (anim/README.md) |
| `resource` | 2 | The `Provider` interface through which layout and svg get images, SVG documents, canvas bitmaps, fonts and nested frames from the engine without importing it |
| `xml` | 2 | Own XML parser → dom.Document (SVG files, XHTML); internal-subset entities expanded within limits, external and parameter entities never loaded |
| `layout` | 2 | Box tree, block/inline/float/positioned layout, incremental relayout, display list painting, bands and layers for the compositor, pagination for print |
| `layout/fc`, `layout/{flex,grid,table}` | 2 | The formatting-context contract between core layout and the algorithms in their own packages: CSS Flexbox, CSS Grid Level 2, CSS 2.1 tables |
| `svg` | 2 | SVG rendering from DOM subtree onto `gfx` |
| `canvas` | 2 | CanvasRenderingContext2D on `gfx` |
| `webgl` | webgl | WebGL 1/2 in pure software with GLES 3.0 semantics (WebGL 1 a subset): GL state machine, object lifetimes, validation and errors, fixed bucketed limits, extension allowlist, draw pipeline (robust vertex fetch, vertex shading, transform feedback, queries), per-draw budgets, context loss, memory accounting; JS bindings in webapi/webgl*.go (see "webgl" contracts) |
| `webgl/glsl` | webgl | GLSL ES 1.00/3.00 front end: preprocessor, parser, type checker, WebGL validator (ANGLE-like limits), linker and reflection, lowering to webgl/sir; fuzzed |
| `webgl/sir` | webgl | Scalar shader IR (contract between glsl and back ends), optimiser, register allocation and the interpreter: SoA lanes in 2x2 quads, execution masks, deterministic float32, instruction/time budget |
| `webgl/tex`, `webgl/raster` | webgl | Texture/renderbuffer storage in every WebGL format, pixel upload/readback conversion, mipmaps, sampling (`sir.Texture`); tile-binned multithreaded rasteriser with clipping, depth/stencil, blending, MRT, clear and blit |
| `webapi` | 3 | JS bindings and Web platform APIs on top of `js`: the window object, DOM/CSSOM, events, timers, fetch/XHR/WebSocket/EventSource, storage and IndexedDB, workers, canvas, media, Web Audio, WebRTC, WebAssembly, WebGL, permissions; `webapi/webapitest` is a fake Host for tests |
| `engine` | 3 | Page pipeline: navigation, fetch → parse → script → style → layout → paint, compositor, input and default actions, frames, printing, saving, the PDF and reader views, internal about: pages, permissions and security policy (engine/SECURITY.md) |
| `ui` | 3 | The GUI chrome around engine pages in a platform window: tabs (strip or vertical), toolbar and address bar, menus and popups, dialogs, downloads, print preview, private windows and containers, the assistant panel, devtools-style inspector, session restore; drawn with gfx + gfx/text |
| `cmd/browser` | 3 | The `browser` binary: the GUI (Linux X11/Wayland, Windows, macOS), headless screenshots, PDFs and saved pages (`-headless`, `-print-to-pdf`, `-save-page`), `-dump` text output, the terminal browser (`-text`) and the MCP server (`-mcp`); `cmd/browser/darwin` and `cmd/mkapp` build the macOS app bundle (names in `internal/product`) |
| `agent`, `mcp` | agents | Browser control for AI agents over the Model Context Protocol: `mcp` is the stdlib-only MCP server (and a test client), `agent` the tool definitions over engine pages, permission scopes, audit log and the headless browser behind `browser -mcp` ([docs/mcp.md](docs/mcp.md)); the GUI's attached mode and about:inspect use its recorder |
| `assistant` | assistant | The built-in AI assistant (off until configured): provider-agnostic chat/tool schema, adapters for the model APIs and provider presets, page context and tools; the panel lives in ui ([docs/assistant.md](docs/assistant.md)) |
| `textgrid` | text | Renders a layout tree laid out with cell metrics into a grid of character cells (box borders, form controls lynx-style, links with their cells, `Grid.Images` for inline pictures); `Grid.Dump` is `-dump`'s lynx-style text. Used by engine's text mode (`Doc.TextGrid`, `Doc.TextGridWith`) |
| `tui` | text | The terminal browser (`-text`): engine pages in text mode, tabs, link hints, horizontal scrolling, forms, JS dialogs, inline images (kitty, iTerm2, sixel, detected at start); `tui/vt` decodes terminal input and replies, diffs the screen, sanitizes every page character and encodes images; `platform/term` is termios / the Windows console |
| `internal/wpt`, `cmd/wpt` | test | web-platform-tests runner: pure-Go wptserve substitute, testharness/reftest/crashtest harness on headless `engine` pages, expectations in `testdata/wpt/` (see testdata/wpt/README.md); developer tool, linux-only, never linked into the browser |
| `cmd/webglcts` | test | Khronos WebGL conformance runner (checkout on a lab host, never vendored): one headless page per test file, injected `webglTestHarness`, per-file results.jsonl and per-directory summary with the M1 core-directory gate; `-fps URL` measures real-site frame rates; linux-only developer tool |
| `internal/perfbench`, `cmd/perfbench` | perf | speed comparison with Chromium: record/replay of real sites and named scenarios (amazon-search), per-phase CPU (engine.Tracer spans, pprof), public benchmarks; developer tool, linux-only, may use os/exec like internal/oracle, never linked into the browser; data in ~/.cache/perfbench |
| `internal/soak`, `cmd/soak` | perf | long-session harness: drives `ui` (headless windows, `ui.Config.Dev` hooks in ui/devhooks.go) through hours of scripted browsing on perfbench replays and samples memory, GC, caches, governor and input latency to CSV/JSON/HTML charts; developer tool, linux-only, never linked into the browser |
| `internal/memstats` | memory | process-wide registry of cache size gauges (`Register`, `Snapshot`) read by developer tools (cmd/soak); engine registers its caches in engine/livecount.go |
| `internal/membench`, `cmd/membench` | memory | per-tab memory benchmark: loads recorded pages (soak replay server) in `ui` headless windows and in Chromium, samples private memory and the Go heap, attributes the live heap to owners (DOM, style, layout, paint, images, JS, network, ...) from the heap profile, writes report.md with our/Chromium ratios; developer tool, linux-only, never linked into the browser (docs/testing.md "Memory benchmark") |
| `internal/retain` | test | heap-dump retainer finder for tests and developer tools: why is this object still reachable (shortest path from a GC root) |
| `internal/printoracle`, `cmd/printoracle` | printing | print fragmentation oracle: prints testdata/print cases with our engine (Page.PrintToPDF) and Chromium (CDP Page.printToPDF), reads both PDFs back with its own minimal text-position extractor, compares page counts and the first/last line of every page; expectations recorded from Chromium in testdata/print/expect; developer tool, the Chromium/poppler parts linux-only (os/exec like internal/oracle), never linked into the browser |
| `internal/oracle`, `cmd/oracle` | test | Differential test harness: runs the cases of testdata/oracle in our engine (headless engine.Page) and in a headless reference engine (Chromium by default, or Firefox or WebKit) and compares DOM, layout, paint, JS, accessibility and interaction probes; developer tool, may use os/exec, never linked into the browser |
| `cmd/jsrun`, `cmd/test262` | test | Run JavaScript files on the JS engine alone; run the tc39/test262 conformance suite in-process (js/TEST262.md) |
| `cmd/render`, `cmd/svgrender`, `cmd/canvasdemo`, `gfx/cmd/gfxdemo`, `gfx/text/cmd/shapedemo`, `platform/cmd/windemo`, `platform/darwin/cmd/macdemo` | tools | Small manual tools: render an HTML or SVG file to PNG, showcases of canvas, gfx and text shaping, window backend demos |
| `cmd/wasmdemo`, `cmd/wsproxy` | wasmport | Serve the browser compiled to WebAssembly in a demo page, and the WebSocket-to-TCP relay it uses for network access (see `platform/web`) |
| `cmd/rtcinterop`, `internal/rtctest/...` | webrtc | WebRTC test infrastructure: virtual network with impairments and NATs (`vnet`), STUN/TURN test server (`turnd`), signaling server and test pages (`signal`), hostile peer (`evilpeer`), Chromium as reference peer (`chromium`), media detectors (`check`), fakes (`fake`); never linked into the browser |
| `internal/fuzzcheck`, `internal/fuzzpipeline` | test | Fuzzing support: one iteration under a watchdog (catches blowups as well as panics), and whole-document fuzz targets through parse, style, layout and paint |
| `webapi/webapitest`, `media/mediatest`, `media/internal/fakemedia`, `gfx/internal/golden`, `rtc/pc/pctest`, `media/codec/video/hw/hwtest`, `platform/internal/dbus/dbustest`, `internal/ipp/ipptest` | test | Test helpers: fake webapi Host, synthetic media container and codecs, golden-image checks, transport stand-ins for WebRTC, fake hardware codec backend, in-process D-Bus bus, fake IPP printer |

## Contracts

### internal/geom
See source. `Matrix{A,B,C,D,E,F}` maps (x,y) → (A·x + C·y + E, B·x + D·y + F).
`m.Mul(n)` applies n first; `m.Then(n)` applies m first. Also `Point{X,Y}`,
`Rect{Min,Max}` (`RectXYWH`), `Invert`, `Apply`, `TransformRect`. Units are
the caller's (CSS px in layout, user units in SVG and canvas); device scale
is handled by a matrix.

### js — embedding API (package `browser/js`)
Internals (AST, bytecode, VM) are free-form, but the VM must be a real
bytecode interpreter in the SpiderMonkey tradition (compile AST → bytecode,
run on a stack/register VM), not an AST walker. Target: ES2020+ (let/const,
classes, arrow functions, destructuring, spread, template literals, generators,
async/await, Promises, Symbols, Map/Set/WeakMap, Proxy/Reflect, typed arrays,
JSON, RegExp via `js/regexp`, Date, Math, getters/setters, labeled
break/continue, try/catch/finally, strict mode). Must not stack-overflow the Go
process: bounded call depth → RangeError (`rt.SetMaxCallDepth`, at most
100000). Supports interrupting a runaway script (`rt.Interrupt()`), time and
memory limits (`SetTimeLimit`, `SetMemoryLimit`, process-wide
`SetProcessMemoryLimit`).

Minimum public surface (names are binding):

```go
type Runtime struct{ ... }
func New() *Runtime
func (rt *Runtime) RunScript(name, src string) (Value, error)  // classic script; error is *SyntaxError, *Exception or *InterruptedError (IsInterrupted)
func (rt *Runtime) Compile(name, src string) (*Script, error)
func PrecompileScript(name, src string, opts PrecompileOptions) *PrecompiledScript  // compile off the loop (any goroutine), run with RunPrecompiled
func (rt *Runtime) RunModule(url, src string) (*Object, error); ImportModule(specifier, referrer string) (*Object, error); SetModuleHost(ModuleHost)
func (rt *Runtime) Global() *Object
func (rt *Runtime) RunJobs()                                    // drain the microtask (promise) queue; RunJobsErr reports terminations
func (rt *Runtime) EnqueueJob(func())                           // schedule a microtask
func (rt *Runtime) Interrupt(reason any)                        // uncatchable termination ASAP (*InterruptedError); goroutine-safe; ClearInterrupt()
func (rt *Runtime) Call(fn Value, this Value, args ...Value) (Value, error)
func (rt *Runtime) Construct(fn Value, args ...Value) (Value, error)

// Value is a small tagged value (undefined, null, bool, number, string, symbol, bigint, object).
type Value struct{ ... }
var Undefined, Null Value
func Bool(bool) Value; func Number(float64) Value; func String(string) Value  // String accepts Go UTF-8, stored as UTF-16-semantic JS string
func BigInt(*big.Int) Value
func (v Value) IsUndefined()/IsNull()/IsObject()/IsString()/IsNumber()/IsBool()/IsCallable() bool
func (v Value) Object() *Object                // nil if not object
func (rt *Runtime) ToString(v Value) (string, error); ToNumber; ToBoolean(v) bool; ToObject
func (v Value) Export() any                    // nil, bool, float64, string, map[string]any, []any, *big.Int; host value for host objects; *Object for functions, cycles, depth > 64

type NativeFunc func(rt *Runtime, this Value, args []Value) (Value, error)
func (rt *Runtime) NewObject() *Object
func (rt *Runtime) NewArray(vals ...Value) *Object
func (rt *Runtime) NewFunction(name string, length int, fn NativeFunc) *Object
func (rt *Runtime) NewError(kind ErrorKind, format string, args ...any) error   // returns a throwable *Exception (TypeError, RangeError, ...)
func (rt *Runtime) Throw(v Value) error
func (rt *Runtime) NewPromise() (p *Object, resolve, reject func(Value))

// Host classes for DOM bindings: a constructor function + prototype object
// whose instances carry a Go pointer in an internal slot.
type ClassDef struct {
    Name        string
    Parent      *Class             // inheritance (Node -> Element -> HTMLElement)
    Constructor NativeFunc         // nil => "Illegal constructor" TypeError when called via new
    Length      int
}
func (rt *Runtime) DefineClass(def ClassDef) *Class
func (c *Class) Prototype() *Object; func (c *Class) Ctor() *Object
func (c *Class) Method(name string, length int, fn NativeFunc)
func (c *Class) Accessor(name string, get NativeFunc, set NativeFunc)   // set may be nil (readonly)
func (c *Class) StaticMethod(name string, length int, fn NativeFunc)
func (rt *Runtime) NewHostObject(c *Class, host any) *Object           // wrapper with internal Go pointer
func (o *Object) Host() any                                             // retrieve it (nil for normal objects)

// Exotic host behaviour (NodeList[0], element.dataset.foo, style.cssText, window named props):
type HostHooks interface {
    GetOwn(rt *Runtime, key PropertyKey) (v Value, ok bool, err error)
    SetOwn(rt *Runtime, key PropertyKey, v Value) (handled bool, err error)
    Delete(rt *Runtime, key PropertyKey) (handled bool, err error)
    OwnKeys(rt *Runtime) []PropertyKey
}
func (rt *Runtime) NewExoticObject(c *Class, host any, hooks HostHooks) *Object

func (o *Object) Get(rt *Runtime, key string) (Value, error)
func (o *Object) Set(rt *Runtime, key string, v Value) error
func (o *Object) DefineDataProperty(key string, v Value, writable, enumerable, configurable bool)
func (o *Object) DefineAccessor(key string, get, set *Object, enumerable, configurable bool)
func (o *Object) Value() Value

// Lazy members (js/lazyprop.go): same as the two Define calls above, but the
// function objects are made by p on first use (value, getter/setter,
// descriptor); scripts cannot tell. Created at once where laziness is not
// possible (exotic objects, index keys, existing key). webapi's Class.Method,
// Getter, Prop, PromiseMethod use them: a realm creates ~1300 native function
// objects instead of ~14000 (guard: webapi/realm_mem_test.go).
type LazyProperty interface{ ResolveLazy() (fn, set *Object) } // called once
func (o *Object) DefineLazyMethod(key string, p LazyProperty, writable, enumerable, configurable bool)
func (o *Object) DefineLazyAccessor(key string, p LazyProperty, enumerable, configurable bool)
func (rt *Runtime) NativeFunctionCount() int // native function objects created so far (tests)
```
`Exception` implements `error`, has `.Value Value` and a `.Stack string`.
The engine never calls `os.Exit`/prints; `console` is provided by `webapi`.

Shared memory (js/atomics.go, over `internal/sharedmem`):
```go
func (rt *Runtime) NewSharedArrayBuffer(b *sharedmem.Buffer) *Object  // wrap a shared store (postMessage receipt, shared WebAssembly.Memory.buffer); nil for nil
func (o *Object) SharedBuffer() *sharedmem.Buffer                    // nil unless a SharedArrayBuffer
func (rt *Runtime) Agent() *sharedmem.Agent                          // one per Runtime, CanBlock true by default; pass it to wasm.Config.Agent
func (rt *Runtime) SetCanBlock(bool)                                 // false on window event loops: Atomics.wait throws TypeError
func (rt *Runtime) SetTaskPoster(func(fn func()) bool)               // goroutine-safe, non-blocking "queue fn as a task"; settles Atomics.waitAsync
func (rt *Runtime) CancelAsyncWaits()                                // drop pending waitAsync waiters (worker terminated)
```
- Every Runtime viewing a buffer sees its growth (byteLength, length-tracking views, Atomics);
  `Atomics` is complete (ES2025 + `pause`), plain operations on non-shared buffers.
- `Interrupt` also interrupts the agent (a blocked Atomics.wait or Wasm wait wakes and the entry
  ends with `*InterruptedError`); the agent's interrupt is cleared with the flag (outermost exit,
  `ClearInterrupt`). Time blocked in a wait does not count toward `SetTimeLimit`.
- Without a task poster, waitAsync settlements are queued in the Runtime and run by the next
  `RunJobs` (the `SetWeakNotify` callback is called to ask for it).
- Accounting: the creating Runtime charges a SharedArrayBuffer's whole reservation (its max length,
  allocated up front) once; wrappers charge only the object. A dropped Runtime's pending waitAsync
  waiters are cancelled when it is collected.

### js/regexp
```go
type Flags struct{ Global, IgnoreCase, Multiline, DotAll, Unicode, UnicodeSets, Sticky, HasIndices bool }
func Compile(pattern []uint16, flags Flags) (*Regexp, error)   // pattern & input are UTF-16 code units (JS strings); *SyntaxError; pattern <= MaxPatternLength
func ParseFlags(s string) (Flags, error)
func (re *Regexp) Exec(input []uint16, start int) *Match        // nil if no match or a limit was hit (use ExecErr); anchored at start if Sticky, else scans
func (re *Regexp) ExecErr(input []uint16, start int) (*Match, error)   // ErrStepLimit, ErrBacktrackLimit, ErrInterrupted, ErrInputTooLong
func (re *Regexp) ExecContext(ctx context.Context, input []uint16, start int) (*Match, error); ExecInto(dst *Match, input, start) (bool, error)  // no allocation
type Match struct{ Indices [][2]int /* -1,-1 for unmatched groups */; Names map[string]int /* nil after ExecInto: use GroupIndex */ }
func (re *Regexp) GroupCount() int; func (re *Regexp) GroupNames() []string; func (m *Match) GroupIndex(name string) int
func (re *Regexp) SetStepLimit(n int64); SetStackLimit(n int); SetInterrupt(func() bool)  // defaults DefaultStepLimit (2e8), DefaultStackLimit (1<<23)
```
The step budget, stack limit and interrupt hook keep catastrophic
backtracking from hanging the page.

### wasm (package `browser/wasm`)
WebAssembly 2.0 and the proposals Chromium 156 enables by default (`FeaturesDefault =
FeaturesChromium156`): SIMD and relaxed SIMD (scalar Go), threads (shared memories, atomics,
wait/notify; Chromium accepts shared memories without cross-origin isolation, only their postMessage
is gated), exception handling (exnref and legacy try/catch/delegate), tail calls, typed function
references, GC, extended-const, multi-memory and memory64/table64. Pure Go, no `unsafe` in parsing,
no executable memory.
```go
func Compile(bin []byte) (*Module, error)          // decode + validate; *CompileError on bad input; = CompileFeatures(bin, FeaturesDefault)
func Validate(bin []byte) error
func (m *Module) Imports() []ImportDesc; func (m *Module) Exports() []ExportDesc  // ExportDesc.Index: index in its kind's space
func (m *Module) CustomSections(name string) [][]byte
func NewStore(Config) *Store                        // one per agent (window / worker); not goroutine-safe
func (s *Store) Instantiate(m *Module, imports []Extern) (*Instance, error) // *LinkError, traps from start
func (s *Store) NewHostFunc(t *FuncType, fn HostFunc) *Func
func (s *Store) NewMemory(MemoryType) (*Memory, error); NewTable(TableType, init Value) (*Table, error); NewGlobal(GlobalType, Value) (*Global, error)
func NewTag(t *FuncType) *Tag                       // JSTag: the process-wide tag of JS exceptions (externref payload)
func (s *Store) NewException(t *Tag, payload []Value) (*Exception, error) // Exception is an error; Tag(), Payload(), HasTag(t), HostData
func (i *Instance) Export(name string) Extern; Exports() []Export; Memory() *Memory
func (s *Store) SetPoll(func() error); Release(); MemoryUsed() int64
func (f *Func) Call(args ...Value) ([]Value, error) // re-entrant from host funcs (bounded by MaxHostDepth)
func (m *Memory) Grow(delta uint32) (old uint32, ok bool); SetGrowHook(func()) // hook detaches the JS ArrayBuffer (also on Grow(0))
func (m *Memory) SharedBuffer() *sharedmem.Buffer   // backing store of a shared memory (nil if not shared)
func (s *Store) NewSharedMemory(t MemoryType, b *sharedmem.Buffer) (*Memory, error) // this Store's Memory over an existing buffer (postMessage, worker imports)
// Config.Agent *sharedmem.Agent: the JS runtime's agent (waits block through it; interrupts wake them)
```
- Threads: a shared memory is a `*sharedmem.Buffer` reserved at its effective maximum (type max capped
  by `MaxMemoryPages`; smaller if the budget refuses, down to the minimum), so its bytes never move.
  The reservation is charged once, to the creating Store and the process (released when the buffer is
  collected); `NewSharedMemory` charges nothing. Atomics on shared memories go through sharedmem (JS
  `Atomics` and Wasm share one waiter table). Growth by another agent is seen by memory.size, by
  accesses that would otherwise trap and before slow-path instructions. `memory.atomic.wait*` traps
  ("Atomics.wait cannot be called in this context", as V8) on non-shared memories and when
  `Config.Agent` is nil or cannot block (a window); an agent interrupt wakes it and the call aborts
  through Poll's error. For shared memories the grow hook runs only on a grow through this Memory
  with delta > 0 and detaches nothing: the bindings make a new SharedArrayBuffer for memory.buffer
  there and also compare the buffer length when memory.buffer is read (growth by other agents).
- A `*Module` is immutable after Compile and may be shared between Stores (postMessage of a Module to
  a worker shares it); functions are translated lazily under `Module.mu` and cached.
- Errors: `*CompileError`, `*LinkError`, `*Trap` (RuntimeError; `Trap.Code`), `ErrStackOverflow`
  (JS RangeError), `ErrMemoryLimit`; a non-nil error returned by `Config.Poll` aborts the running code
  and is returned unchanged (the JS bindings wire Poll to the VM's interrupt / time-limit check, so
  stop-script and worker termination stop Wasm loops). Instances whose code was on the aborted stack
  are left trapped: later calls fail with `TrapInterrupted` (`Instance.Interrupted`); host functions
  interrupted inside (a JS import hitting the time limit) report it with `Store.MarkInterrupted`.
  Poll and memory grow hooks must not call back into
  the same Store (such calls fail). Internal panics are recovered into `*ErrInternal`.
- Limits (Config, defaults on 64-bit / 32-bit): memory 2 GiB minus one page (the largest ArrayBuffer) /
  512 MiB each, all memories, tables and element segments of a Store 4 GiB / 768 MiB, process-wide 8 GiB / 1 GiB (`SetProcessMemoryLimit`), call depth 20000, value
  stack 8 MiB, host re-entry 200, module 1 GiB and the JS API counts (functions, locals, segments...).
  Non-shared memories are plain Go slices: nothing reserved, every access bounds checked, grow copies; bytes are
  returned to the budgets when memories/tables are collected.
- Funcref values must belong to the same Store (foreign funcref values are a TypeError; imports
  from another Store fail Instantiate with a *LinkError).
- Values (`Value{Type, Bits, Hi, Ref}`): `ValType` is a uint64 (kind byte, bit 8 non-null, bit 9
  concrete, module type index in bits 32-63; `RefType`, `ConcreteRef`, `Heap`, `TypeIndex`). v128 is
  Bits (low) and Hi. References in `Ref`: `*Func`, `*Exception` (exnref), `*Struct` / `*Array` /
  `I31` (GC objects, opaque outside the package), any other Go value as an extern/host value
  (anyref wraps it internally; `any.convert_extern` and back keep identity). `Func.Call`,
  `Global.Set`, `Table.Set` check reference arguments against the declared (possibly concrete,
  non-null) types and fail with a TypeError message.
- Exceptions: an uncaught Wasm exception is returned from `Func.Call` as `*Exception`; a host
  function that returns an `*Exception` throws it into Wasm (catchable by tag; the JS bindings wrap
  other JS throws as `JSTag` exceptions). Traps, `ErrStackOverflow`, `ErrMemoryLimit` and Poll
  errors are never catchable by Wasm.
- Types: rec groups are canonicalized iso-recursively into a process-wide registry of weak
  entries (pointer equality = type equality across modules and Stores; entries go away with
  their last module). GC objects are Go heap values; allocations are charged to the Store budget
  (large objects individually, small ones in groups of 32 objects / 4 KiB) and released when
  Go's collector frees them.
- Interpreter (interp.go, fuse.go, simd_*.go): each function is translated once into a register IR,
  `instr{op uint16; d uint16; a, b, c uint32}` (16 bytes). `fast` runs it: a single switch,
  with no calls inside the loop. In a function this large Go inlines nothing, and any call makes
  pc and the slices spill at every dispatch. SIMD ops start at 0x180, which keeps the op range
  dense enough for a jump table.
  - fast runs the scalar ops and the hot SIMD ops. It also runs calls, call_indirect and returns
    between functions of one instance whose frames hold no references.
  - `simdRun` runs the other SIMD ops, through `fastSIMD`, with no trip through `Store.run`.
  - `Store.run` handles everything else: host calls, refs and GC, exceptions, bulk ops, the
    rare float ops and traps.
  - Budget (interrupt) checks stay on backward branches and calls.
- Superinstructions and specialised forms: the translator fuses the last producer into its
  consumer when no label lies between them (fuse.go lists the forms). Examples:
  base+(index<<k) and add-immediate loads/stores, table lookups ((x>>k)&m)<<s+base, add3/xor3,
  load+op, shift+mask, increment-and-branch, move pairs, xor-rotate, and classified
  i8x16.shuffle forms (32-bit and 64-bit lane permutes, byte align, splat).
  - `Module.plainIR` turns all of this off; it is the reference path. TestFuseDiff/FuzzFuse
    require bit-identical results, memory and traps between the two paths.
  - Every float op makes deterministic NaNs (the first NaN operand quieted, else the canonical
    NaN), so the results don't depend on which path or which Go code site ran.
- Intrinsics (intrinsics*.go): a defined function whose type, local declarations and body hash
  (SHA-256) to a known entry runs as Go code. Today the entries are OpenSSL's AES_encrypt and
  gcm_ghash_4bit as built by Emscripten for libdave.
  - The Go code is a transliteration that reads memory at the body's own addresses.
  - Every range is prechecked; if any check fails, the interpreter runs the body instead.
  - Long inputs charge the Poll budget.
  - `WASM_NO_INTRINSICS=1` turns intrinsics off.
- Vendored code: `wasm/internal/wazero` (Apache-2.0, LICENSE/NOTICE kept, version and local changes in
  its README.md). wazero's runtime is used only by tests outside the module, never linked.

### dom (package `browser/dom`)
Plain Go tree, no JS knowledge. Key types:
```go
type NodeType int  // ElementNode=1, TextNode=3, CommentNode=8, DocumentNode=9, DocumentTypeNode=10, DocumentFragmentNode=11, ...
type Node struct {
    Type NodeType
    Parent, FirstChild, LastChild, PrevSibling, NextSibling *Node
    OwnerDocument *Document
    // element fields
    Namespace string      // dom.NamespaceHTML / NamespaceSVG / NamespaceMathML
    LocalName string      // lowercase for HTML elements
    Attrs []Attr
    // character data
    Data string
    // misc
    Wrapper any           // JS wrapper cache, owned by webapi
    LayoutData any        // owned by layout
    TemplateContent *Node // <template> contents (DocumentFragment)
}
type Attr struct{ Namespace, Prefix, Name, Value string }
type Document struct{ Node /* embedded value; Root() = &d.Node */; URL, ContentType string; IsHTML bool; Mode QuirksMode /* NoQuirks|Quirks|LimitedQuirks */; Version uint64; Window EventTarget; ... }
func (n *Node) AppendChild(c *Node) error; InsertBefore(c, ref *Node) error; RemoveChild(c *Node) error; ReplaceChild
func (n *Node) GetAttribute(name string) (string, bool); SetAttribute(name, value string); RemoveAttribute(name string)
func (n *Node) ID() string; ClassList() []string; HasClass(string) bool
func (n *Node) TextContent() string; SetTextContent(string)
func (d *Document) CreateElement(local string) *Node; CreateElementNS(ns, qname string) (*Node, error); CreateTextNode(s string); CreateComment
func (n *Node) QuerySelector(sel string) (*Node, error); QuerySelectorAll; Matches; Closest   // need package style imported (selector hook)
func (n *Node) AttachShadow(ShadowRootInit) (*Node, error); FlatTreeChildren(n) iter.Seq[*Node]; (n) StyleParent() *Node
func (d *Document) SetHover(el); SetActive(el); SetTarget(el); SetFocus(el, focusVisible bool); (n) SetState(s ElementState, on bool)
func (d *Document) GetElementByID(id string) *Node; DocumentElement(); Head(); Body(); Title()
func (n *Node) Walk(fn func(*Node) bool)   // pre-order, return false to skip children
```
Mutation notification: `Document.AddObserver(func(MutationRecord)) (remove
func())` so layout can invalidate and webapi can implement MutationObserver.
Element state notification (:hover, :focus, :active, ... flags set through
`SetState` and the Document setters): `Document.AddStateObserver(func(n
*Node, changed ElementState)) (remove func())`, called right after the
Version bump.
Version bumps that neither a mutation record nor a state notification
describes (form values and checkedness, shadow attachment and slot
assignment or custom element state while no state observer is registered
(they are delivered as `StateFlatTree` / `StateDefined` otherwise),
`BumpVersion`) are counted by
`Document.UnrecordedVersion()`; incremental consumers fall back to a full
invalidation when it moves. A record may account for several bumps
(innerHTML, replaceChildren). Form control state changes (checkedness,
selectedness, indeterminate, values) stay unrecorded bumps but are also
delivered to state observers with `StateFormControl` (plus the
pseudo-classes that can flip), right after their bump: an observer that
handles them (the style resolver) accounts for that one bump itself.
Events (Go side): `dom.Event` struct (`Type`; `Target, CurrentTarget,
RelatedTarget EventTarget`; `Bubbles, Cancelable, Composed, IsTrusted bool`;
`Phase EventPhase`; `Interface string`; `Detail any`; methods
`PreventDefault`, `DefaultPrevented`, `StopPropagation`,
`StopImmediatePropagation`) and `dom.Dispatch(target *Node, ev *Event,
invoke InvokeFunc) bool` (false when cancelled; `DispatchTo` for any
`EventTarget`) implementing the capture/target/bubble path; listeners
stored per node (`n.AddEventListener(type string, l *Listener)`, Listener
has `Callback any`, `Capture, Once, Passive bool`). The Window
(`Document.Window`, an `EventTarget` set by webapi) ends the path, except
for `load` events.

Aggregate DOM budget (dom/budget.go; RES-01, RES-02): `dom.NewBudget()`
returns a page budget, `(d *Document) SetBudget(b)` attaches it (charging
the nodes d already has) and `Budget()` reads it. Nodes, attribute and
character data bytes are charged to the node document's budget when they
are created; recounts walk the documents and the trees of nodes held by
script (`(n *Node) NoteHeld()`, called by webapi for every node it wraps;
weak pointers) and credit garbage. Over a limit (`SetLimits`, package
defaults `BudgetPageNodes`/`BudgetPageWeight`; process total
`SetProcessBudgetLimit`, foreground headroom `SetForeground`) the budget
is `Exceeded()` until a recount finds it under: hooks registered with
`AddExceedHook` run on every charge (webapi terminates the running
script), the HTML parser stops, clones stop. Charges never fail.
`Discard(root)` stops counting an abandoned tree at once (html calls it
for a fragment parse it gave up). `Abandon()` (any goroutine) makes every
`Poller`, `Interrupted` and `BudgetExceeded` of b's documents report true
until `Restart()` (owner), which also forgets the old trees. Owner goroutine for charges, `Recount`
and `Discard`; `Usage`, `Exceeded`,
`SetForeground` from anywhere; `Close` when the page closes.

### html (package `browser/html`)
```go
func Parse(r io.Reader, opts ParseOptions) (*dom.Document, error)   // full WHATWG tree construction incl. adoption agency, foster parenting, foreign content (svg/math), quirks mode
func ParseFragment(r io.Reader, context *dom.Node) ([]*dom.Node, error)
func Serialize(n *dom.Node) string   // outerHTML; SerializeChildren for innerHTML
type ParseOptions struct{ URL string; ScriptingEnabled bool; OnScript func(script *dom.Node); Limits Limits; StripControlChars bool;
    OnError func(code string, line, col int); IframeSrcdoc bool; Document *dom.Document; NoDeclarativeShadowRoots, AllowDeclarativeShadowRoots bool }
    // OnScript is called when </script> is processed so the engine can execute parser-blocking scripts; they may call Parser.DocumentWrite
func NewParser(opts ParseOptions) *Parser; (p) Write(s string); Close(); Stop(); DocumentWrite(s string) bool; Document()  // incremental (streaming) parsing
func ParseString(s string, opts ParseOptions) *dom.Document; ParseFragmentString(s string, context *dom.Node, opts ParseOptions) []*dom.Node
func ParseChecked(s string, opts ParseOptions) (*dom.Document, error); ParseFragmentChecked(s string, context *dom.Node, opts ParseOptions) ([]*dom.Node, error)
    // ParseOptions.Budget (dom.Budget of a new document) and .Interrupt (polled every 2048 tokenizer steps; else the
    // document's / fragment context's InterruptHook): ErrInterrupted or ErrDOMBudget; a fragment parse then returns no nodes,
    // so SetInnerHTML & co. abort before touching the tree; (p) Aborted() error after Write/DocumentWrite
func GetHTML(n *dom.Node, o SerializeOptions) string; SetInnerHTML / SetOuterHTML / InsertAdjacentHTML / SetHTMLUnsafe / ParseHTMLUnsafe
type Limits struct{...}; func DefaultLimits() Limits  // depth 512, 2M nodes, 64 MiB input, attribute/name/comment caps; zero fields = default
```
Charset decoding happens before `Parse` (netload) — input is UTF-8.

### css (package `browser/css`)
Must not import `dom`. Matching works against an interface:
```go
type Element interface {
    LocalName() string; Namespace() string; ID() string
    HasClass(name string) bool
    Attr(name string) (string, bool)          // case per HTML rules
    Parent() Element                          // nil at root
    PrevElementSibling() Element; NextElementSibling() Element
    FirstElementChild() Element; LastElementChild() Element
    IsRoot() bool; IsEmpty() bool              // :empty (no element or non-empty text children)
    State(s ElementState) bool                 // hover, active, focus, focus-visible, focus-within, checked, disabled, enabled, link, visited, target, placeholder-shown...
    Lang() string
}
func ParseStylesheet(src string, baseURL string, origin Origin) *Stylesheet  // never fails; error-recovering
func ParseDeclarations(src string) []Declaration                             // for style="" attribute
func ParseSelector(src string) (SelectorList, error); func (s SelectorList) Matches(e Element) bool
type Engine struct{...}  // UA (+quirks) + user + author + per-shadow-scope sheets, media environment, rule hash index; hook PresentationalHints
func NewEngine(ua *Stylesheet) *Engine; (*Engine).SetSheets([]*Stylesheet); SetUserSheets; SetQuirks(bool); SetScopeSheets(key any, sheets)
func (e *Engine) SetMedia(MediaEnv{Width, Height, DPR, PrefersDark, Print, ForcedColors, PrefersReducedMotion, ...})
func (e *Engine) UpdateRules(sheet *Stylesheet, rules []Rule) bool   // incremental CSSOM edits
func DiffStyles(a, b *ComputedStyle) StyleChange; NewRuleFeatureSet() *RuleFeatureSet  // restyle/repaint decisions, invalidation sets
func (e *Engine) Compute(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement) *ComputedStyle
func (e *Engine) ComputeReusing(el Element, inline []Declaration, parent, old *ComputedStyle) *ComputedStyle  // returns el's old style itself when its cascade inputs are unchanged (matched-properties cache, css/matchcache.go)
func DefaultUAStylesheet() *Stylesheet   // HTML UA stylesheet (embedded .css), plus SVG presentation defaults
```
`ComputedStyle` has typed fields for every supported property (display,
position, float, clear, box-sizing, width/height/min/max, margin/padding/border
(width/style/color/radius), inset, z-index, overflow-x/y, color, background
(color, image layers incl. gradients, position/size/repeat/clip/origin),
font (family list, size, weight, style, stretch, line-height), text-align,
text-decoration, text-transform, text-indent, white-space, word-break,
overflow-wrap, letter/word-spacing, vertical-align, list-style, opacity,
visibility, transform + transform-origin, box-shadow, text-shadow, cursor,
flex-* , grid-*, gap, align-*/justify-*, order, table props, content (for
::before/::after), counters, outline, SVG props (fill, stroke,
stroke-*, fill-rule, opacity variants, stop-color, marker, paint-order, etc.),
filter and backdrop-filter (every filter function and `url()`),
custom properties (`--x`) with `var()` substitution, `calc()`/min/max/clamp,
`inherit`/`initial`/`unset`/`revert`. Lengths that depend on layout are kept
as `css.Length{Value, Unit, Calc}` / percentages and resolved by `layout`
via `l.ResolvePx(base)` (computed lengths; `l.Resolve(base, fontSize,
rootFontSize, viewport)` for raw ones); font-relative units are resolved
during computation.

### gfx (package `browser/gfx`)
Pure-Go anti-aliased rasterizer over `*image.RGBA` (premultiplied).
```go
type Path struct{...}   // MoveTo, LineTo, QuadTo, CubicTo, ArcTo (canvas semantics), Arc(cx,cy,r,a0,a1,ccw), Ellipse, Rect, RoundRect, Close, Transform(m), Bounds(), Append
type FillRule int       // NonZero, EvenOdd
type Paint interface{}  // Solid (color.NRGBA, straight alpha) or any color.Color (color.RGBA = premultiplied; nil = opaque black), *LinearGradient, *RadialGradient (two-circle canvas semantics), *ConicGradient, *Pattern (image + repeat + matrix). Gradients have stops, spread (pad/repeat/reflect), and a gradient transform.
type StrokeStyle struct{ Width float64; Cap (ButtCap/RoundCap/SquareCap); Join (MiterJoin/RoundJoin/BevelJoin/MiterClipJoin); MiterLimit float64 /* <= 0: 10 */; Dash []float64; DashOffset float64; NonScaling bool }
type Canvas struct{...}
func NewCanvas(img *image.RGBA) *Canvas
func (c *Canvas) Save(); Restore()
func (c *Canvas) SetTransform(m geom.Matrix); Transform() geom.Matrix
func (c *Canvas) ClipPath(p *Path, rule FillRule); ClipRect(r geom.Rect)
func (c *Canvas) SetGlobalAlpha(a float64); SetCompositeOp(op CompositeOp)  // all Porter-Duff + blend modes (multiply, screen, overlay, darken, lighten, ...)
func (c *Canvas) Fill(p *Path, rule FillRule, paint Paint)
func (c *Canvas) Stroke(p *Path, s StrokeStyle, paint Paint)
func (c *Canvas) FillRect(r geom.Rect, paint Paint)        // fast path for axis-aligned
func (c *Canvas) DrawImage(src image.Image, srcRect, dstRect geom.Rect, smooth bool)
func (c *Canvas) SetShadow(Shadow{OffsetX, OffsetY, Blur float64; Color})   // gaussian-ish blur
func (c *Canvas) PushLayer(opacity float64) / PopLayer()   // group opacity / isolation for CSS opacity, SVG groups, masks
func (c *Canvas) PushMask(mask *image.Alpha) / PopMask()
func (c *Canvas) PushLayerWith(LayerOptions{Opacity, Op, Mask}); PushMaskImage(img, luminance bool)   // mix-blend-mode, CSS/SVG masks
func (c *Canvas) SetImageSmoothing(enabled bool, f Filter); DrawImageFilter(src, srcRect, dstRect, f Filter)
func (c *Canvas) BeginParallel(workers int); Flush(); SetInterrupt(func() bool)   // record now, rasterize in parallel stripes (deferred.go)
func StrokeToPath(p *Path, s StrokeStyle, tolerance float64) *Path  // reusable stroker (used by SVG hit testing, canvas isPointInStroke)
func (p *Path) Contains(pt geom.Point, rule FillRule) bool
func DecodeImage(r io.Reader) (image.Image, string, error)  // wraps our own imagecodec (PNG/APNG, JPEG, GIF, WebP, AVIF, BMP, ICO/CUR); DecodeImageBytes([]byte); SVG -> ErrSVGImage
func DecodeImageAll(data []byte) (*Animation, error)       // animated images; limits MaxImagePixels (1<<26), MaxImageDimension (1<<15), MaxImageBytes (256 MiB)
```

### gfx/text
```go
type Face interface{ Metrics() Metrics /*Ascent, Descent, LineGap, XHeight, CapHeight, UnderlinePos/Thickness*/; ... }
type FontDB struct{...}    // embedded Go fonts (x/image/font/gofont data) as guaranteed fallback + system fonts from DefaultFontDirs() (Linux: /usr/share/fonts, /usr/local/share/fonts, ~/.fonts, ~/.local/share/fonts; Windows and macOS font dirs; TTF/OTF/TTC/OTC/dfont parsed by gfx/text/sfnt in pure Go); @font-face web fonts (TTF/OTF/WOFF/WOFF2) added at runtime
func NewFontDB() *FontDB; (db) NewDocumentDB() *FontDB; AddWebFont(family string, data []byte, d WebFontDescriptor) (Face, error); AddPendingWebFont(...) (*WebFace, error)
func (db *FontDB) Match(families []string, weight int, style Style, stretch int) Face   // CSS font matching incl. generic families serif/sans-serif/monospace/system-ui
func Shape(face Face, size float64, s string, opts ShapeOptions) Glyphs  // OpenType GSUB/GPOS shaping (gfx/text/ot), per-run fallback across faces, features, variations, RTL, letter/word spacing
func (g Glyphs) Path(origin geom.Point) *gfx.Path                       // outlines for gfx fill
func DrawText(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint)  // with a glyph cache; StrokeText, DrawTextSource (vector sinks)
func Measure(face Face, size float64, s string, opts ShapeOptions) float64; MetricsAt(face, size) LineMetrics
// gfx/text/segment: BreakOpportunities(s) []int, LineBreaks (UAX #14); GraphemeBoundaries, WordBoundaries (UAX #29); BidiParagraph, ReorderRuns (UAX #9)
```

### gfx/pdf
```go
func New(w io.Writer, opts Options) *Document   // Options{Title, Author, Subject, Creator, Producer, Lang, CreationDate (zero: omitted), NoCompress, JPEGData func(image.Image) []byte, RasterDPI}
func (d *Document) BeginPage(widthPt, heightPt float64) *Page  // ends the open page; at most MaxPages pages, later ones are dropped
func (p *Page) Canvas() *gfx.Canvas            // vector mode; device space = CSS px (1px = 0.75pt), origin top left
func (p *Page) AddLink(r geom.Rect, uri string) // CSS px; http(s)/mailto/ftp/tel/file only
func (p *Page) AddInternalLink(r geom.Rect, name string); func (d *Document) AddDestination(name string, page int, y float64)
func (d *Document) SetOutline(items []OutlineItem)  // OutlineItem{Title, Level, Page, Y}: bookmarks
func (p *Page) End() error; func (d *Document) Close() error  // Close writes fonts, page tree, xref; never closes w
func SubsetTrueType(f *sfnt.Font, used map[uint16]bool) ([]byte, error); func SubsetCFF(cff []byte, used map[uint16]bool) ([]byte, error)
```
Vector mode (`gfx.Canvas.SetVectorSink`, gfx/vector.go) forwards every drawing
operation with its state (CTM, alpha, operator, shadow, clip chain) to a
`gfx.VectorSink`; `text.DrawText`/`DrawTextSource`/`StrokeText` hand glyph
runs to sinks implementing `text.GlyphSink` (gfx/text/vector.go), with the
source text for ToUnicode. `text.FontProgramOf` (gfx/text/pdffont.go) exposes
a face's sfnt program. Output is deterministic (no date unless given).

### PDF viewer (pdfread, pdffont, pdfrender, pdfform; engine/pdfview.go, engine/pdfform.go)
```go
// pdfread
func Open(data []byte, opts Options) (*Document, error)   // Options{Password, MaxObjects}; ErrPassword when a password is needed
func (d *Document) NumPages() int; Page(i int) (*Page, error); Outline() []*OutlineItem; Annotations(p *Page) []Annotation
func (d *Document) ResolveDest(o Object) (Dest, bool); Title() string; PageLabel(i int) string
type Budget struct{ MaxOps, MaxDecoded, MaxPixels, MaxFonts, MaxPaint, MaxGeometry int64; Interrupt func() bool; Deadline time.Time }  // per task; zero field = Default*; ErrBudget, ErrInterrupted
// pdfrender
func New(doc *pdfread.Document, opts Options) *Renderer   // safe for concurrent use; Options{Fonts *text.FontDB, Memory} (Memory: Reserve/Release charged for cached fonts and images)
func (r *Renderer) Geometry(i, extraRotate int) (PageGeometry, error)          // display size in points, user space -> display matrix
func (r *Renderer) RenderPage(i int, o RenderOptions) (*image.RGBA, error)     // RenderOptions{Scale px/pt, Rotate, Budget (nil: a default budget), Print, NoAnnotations, Background, Transparent, Appearance}; at most MaxRenderPixels
func (r *Renderer) RenderPageTo(c *gfx.Canvas, i int, m geom.Matrix, o RenderOptions) error
func (r *Renderer) PageText(i, rotate int, b *pdfread.Budget) ([]TextRun, error)  // display coordinates
func (r *Renderer) FormFonts() *FormFonts   // pdfform.Fonts: Encode(font, s) codes+width in the document's fonts; Outline(s) glyph paths
// pdfread: func (d *Document) WriteUpdate(objs map[Ref]Object) ([]byte, error)  // original bytes + incremental update
// pdfform
func Load(doc *pdfread.Document, fonts Fonts) *Form   // nil without an AcroForm; Form{Fields, XFA, NeedsXFA, Signed}
func (f *Form) Widgets(page int) []*Widget; SetText/SetChecked/SetChoice/Reset; Modified() bool
func (f *Form) Appearance(annot pdfread.Ref) *pdfread.Stream   // for RenderOptions.Appearance (goroutine-safe)
func (f *Form) Save() ([]byte, error)                            // incremental update
```
A navigation response of a PDF MIME type (downloads.go canRender) becomes
an engine-built viewer document (engine/pdfview.go) with no script window:
page `<canvas>` elements whose bitmaps come from `provider.Canvas`
(rendered lazily on worker goroutines at zoom × DPR, LRU-bounded, budget
interrupted on unload), transparent text layers (selection, copy, find in
page) and link layers (`http(s)`/`mailto` only; internal destinations are
`#page=N` fragments), a sidebar (lazily rendered page thumbnails, the outline; labels are generated content so find in page sees page text only) and a toolbar handled on trusted
input only. `<embed>`/`<object>` with a PDF type (or a .pdf URL without a
type) get a nested browsing context (frames.go isFrameElement).
Fillable forms (engine/pdfform.go, pdfform): each page gets a form
layer of HTML controls over the widgets (focus, Tab order from the
page's /Tabs, keyboard and IME input, select popups); the controls are
transparent except while a text control is edited, and the page
bitmaps are rendered with the appearance streams pdfform generates for
the current values (`RenderOptions.Appearance`), so the screen shows
what prints and saves. A change bumps the generation of the pages that
show the field and they re-render. Download, Ctrl+S and Save as
(`Page.SavePDFViewer`) save the filled PDF as an incremental update;
print renders the values. No PDF JavaScript. Forms that need XFA get a
notice bar; hybrid XFA forms are filled through their AcroForm.

### netload
```go
type Loader struct{ Client *http.Client; Jar http.CookieJar; ... }
func (l *Loader) Fetch(ctx context.Context, req Request) (*Response, error)  // http, https, file, data:, about:blank; redirects; size limits; timeouts
func (l *Loader) FetchStream(ctx context.Context, req Request) (*Response, *Stream, error) // returns at headers + first bytes; Stream.Next yields the rest (gzip/deflate/br/zstd/identity; nested codings and cache hits come back whole, stream nil); same limits; caller must Close
func (l *Loader) Multiplexed(u *url.URL) bool  // origin seen speaking HTTP/2 (scheduler hint)
func (l *Loader) Preconnect(ctx, req Request) error / PrefetchDNS(ctx, req Request) error // <link rel=preconnect/dns-prefetch>: warm a connection / DNS entry in the class and network partition of req (preconnect.go)
// Loader.Net *NetworkState: DNS cache + TLS session cache, partitioned by top-level site (+cross-site bit); profile shares one per profile, none of TLS in private profiles; Profile.ClearNetworkState / ClearAllSiteData flush it
// Added roots (trust.go): SetProcessExtraRoots (-extra-ca) + NetworkState.SetExtraRoots (profile "Trusted certificates"), on top of the system pool; VerifiedByAddedRoot(host) for site info (IP literals by address)
// Generation stamps (pools.go): a connection, preconnect or TLS session set up across SetExtraRoots, SetResolver, Clear or CloseConnections is never used: ErrNetworkChanged
// NewTLSConfig() (tlsconfig.go): Ombrine's explicit TLS client profile (TLS 1.2+, 9 AEAD-only forward-secret suites, X25519MLKEM768 + X25519/P-256/P-384/P-521 with hybrid + X25519 key shares, distinct from Go defaults, Chrome and Firefox, plus revocation checks and a non-storing session cache so private windows keep the same ClientHello extensions without resuming); every web-facing TLS connection starts from it (pages, WebSocket, HTTPS proxy, doh, Android DoT, rtc TURN/TLS); replace ClientSessionCache to resume, never set it to nil
// TLS failures (tlserror.go): handshake failures of TLS itself are *TLSError (message unchanged); IsTLSError(err) for callers (engine error pages, site info); classify errors by type, never by message text
// NetworkState.SetResolver(Resolver) (resolver.go): replaces the system resolver for direct connections (doh.Resolver); Resolution carries TTL, the host's ECH config list (used for TLS to port 443, with ECH retry/disable handling) and ALPN; SecureDNSError = strict-mode failure (engine error page); the browser's own clients resolve through it too (browsernet.go: SetDefaultNetworkState for Loaders without a state, DialContext/LookupNetIP/HostLookup/NewTransport for other clients; TestNoResolverBypass guards the rest); a resolver implementing FlushNotifier gets a flush (DNS cache + idle connections) it calls when its earlier answers turn stale (doh sign-in bypass start/end)
// connection pools (pools.go): one transport per (network partition, class, credentialed or not); nothing is reused across top-level sites; LRU of 48, 6/host/pool, 64/host, 256 total per loader
// cookies (cookiepartition.go): Cookie.Partition is the top-level site a cookie was set under ("https://example.com", "" unpartitioned); CookieContext.TopLevelSite is the partition key's URL (the loader takes it from Request.TopLevel); CookieJar.SetThirdPartyPolicy(func(top, site) ThirdPartyCookieMode) picks Allow (unpartitioned + CHIPS), Partition (Total Cookie Protection: a separate jar per top-level site) or Block per third-party context; Partitioned cookies (Secure only) always go to the top-level site's partition; SiteUsage / RemoveSite / ThirdPartyMode for the settings page and the Storage Access API; profile installs its policy (prefs, site exceptions, Storage Access grants)
// Redirect hook: Request.CheckRedirect(*RedirectHop) is called before each redirect is followed (after netload's Location checks, before the next hop's blocker, Mixed Content, HSTS or network); RedirectHop{From, URL, Status, Header, Method, Index, ReferrerPolicy}; an error ends the fetch, returned as is. secfetch.Request.CheckRedirect/UpgradeHTTP do the same for the redirects secfetch follows. Used by CSP (engine cspGate/cspSecfetch/cspFormActionHook, webapi cspSecfetch); CORS/CORP/SRI per hop may chain onto it
// HTTPS-Only (httpsonly.go): Request.UpgradeHTTP(u) is asked per http hop not exempted by HTTPSOnlyExempt (loopback, private IPs, single-label, .local/.internal/.lan/.home.arpa/.test); true upgrades to https, a failed upgraded hop (or one redirecting straight back to http) is an *HTTPSOnlyError (errors.Is ErrHTTPSOnly) for the engine's interstitial
type Response struct{ URL *url.URL; Status int; Header http.Header; Body []byte; ContentType, Charset string }
// Loader.Blocker Blocker (blocker.go): Block(ctx, req, target, kind) is asked before every http(s) fetch and redirect
// hop, WebSocket dial and preconnect/dns-prefetch; true fails with *BlockedError (errors.Is ErrBlockedByClient; never test
// the text) with no DNS, connection or cache lookup. A Blocker that is also a Decider (Decide(ctx, req, target) BlockResult
// {Block, Local, Rewrite}) answers fetch hops locally ($redirect) or rewrites the URL ($removeparam). Implemented by
// contentblock.Service; must be fast and goroutine-safe.
// Other entry points: Request (Dest, Initiator, TopLevel, MaxBodySize, Download, Live, UpgradeHTTP, ...), Loader.DialWebSocket,
// RegisterScheme (process-wide or per Loader), Loader.Observer (fetches seen by developer tooling and agents).
// Live bodies (live.go): Request.Live = FetchStream returns at the headers (no sniff prefix), the fetch timeout stops
// there, only an explicit MaxBodySize caps the streamed body, truncation is io.ErrUnexpectedEOF (fetch() bodies, EventSource).
// Downloads (download.go): Request.Download = no fetch timeout, no HTTP cache, Accept-Encoding: identity, a body that ends
// early fails with io.ErrUnexpectedEOF. A streamed http(s) navigation can turn into a download: Stream.ContinueAsDownload(limit)
// lifts its timeout and size limit and stops caching (false once timed out); Stream.RawBytes is the wire byte count. ErrTimeout.
// HTTP authentication (httpauth*.go): Basic and Digest (MD5, SHA-256, SHA-512-256, -sess, qop=auth or none, userhash; auth-int,
// NTLM, Negotiate unsupported), ParseAuthChallenges (bounded, fuzzed). Loader.Auth *AuthCache = session credentials per origin
// (or proxy) + realm + scheme, memory only, sent preemptively below the challenged path, only in first-party contexts (top-level
// navigations, same-site requests of top-site documents); a page's own Authorization wins. A 401 is answered without asking
// from a stale Digest nonce, the realm's stored entry, navigation URL credentials (https://user:pass@host, used once, stripped
// from Response.URL) or AuthCache.Provide (automation). Otherwise an AuthPrompter (WithAuthPrompter in the request context,
// else Loader.AuthPrompt) is asked, outside the fetch timeout, only for top-level navigations, frames and
// subresources of the top document's origin; cross-origin subresources and frames (same-site too) fail silently with the 401.
// Per Fetch: 3 prompts, 6 automatic retries. Env proxies answering 407: Basic only, prompts for navigations, CONNECT included
// (cancelled: ErrProxyAuth). HTTP cache: 401/407 never stored; responses to credentialed requests served only to requests with the
// same credentials, never persisted, dropped by ClearAuth. engine/httpauth.go routes prompts per page (rate limits, vault fill/save offer, agent observer).
// SetDialOverride(fn DialFunc) (dialhook.go): process-wide replacement of the system network for every connection the loaders
// dial (host name unresolved; DNS and address policy are fn's business; TLS still runs in netload). Used only by the js/wasm build.
// Referrer policy (referrer.go): ReferrerFor(policy, referrer, target), ParseReferrerPolicy, RequestReferrer(req, target) (first-hop
// Referer of req); every redirect hop re-applies the (possibly updated) policy to the previous hop's value; Response.Referrer is
// the Referer the final request carried (= document.referrer of a navigated document). https→http never carries a referrer.
func DecodeHTML(body []byte, contentType string) (string, error)   // BOM / meta charset prescan / Content-Type → UTF-8 via x/text
func DecodeText(body []byte, label string) (string, error)
```

Browser identities (netload/uaidentity.go): `UAIdentity{Browser, OS}`
(`ParseUAIdentity("firefox-linux")`, `Valid(DeviceUAOS())`,
`Resolve(desktopSite) *UAProfile`); `UAProfileOf(ua)` gives any UA string's
header formats (Accept, Accept-Language, Accept-Encoding), client hints,
Fetch Metadata and navigator values, and every header builder and webapi's
navigator use it (the default's output is unchanged). `WithUserAgent(ctx,
ua)` fixes a fetch's UA; `WithUserAgentFunc(ctx, f)` asks f with the
request's top-level URL (each navigation hop). The engine stores a global
and per-site identity (prefs extra section `uaIdentity`, engine/uaidentity.go,
about:settings "Site compatibility", ui/uaidentity.go popup) and applies the
top-level site's to navigations, documents, windows, workers and service
workers (`webapi.SWConfig.UserAgent`); `Config.UserAgent` (`-ua`) wins.

Strict egress (EMBED-02): `netload.SetStrictEgress(true)` (process-wide;
`-strict-egress` in cmd/browser) or `Loader.StrictEgress` holds every
request, browser-initiated ones and their redirects included, to the
public-page address rules (no loopback, private, link-local or metadata
address, checked at connect time) and refuses `file:`.

Android (under the Java shell, `internal/androidenv.Active()`): file:
loads walk with O_PATH handles (filepolicy_linux.go; the app may not
read "/"), `net.DefaultResolver` dials the shell-reported DNS servers
with Android Private DNS strict mapped to DoT (androiddns.go), and TLS
verifies against the Conscrypt APEX store, else /system's
(androidtrust.go). Memory: internal/gctune sets the soft limit and
`gctune.BudgetScale()` from the RAM class (engine/mobilemem.go scales
the tile, image and back/forward budgets), and ui/mempressure.go answers
`platform.MemoryPressureEvent` with `engine.Page.TrimMemory` and tab
discards.

### contentblock (package `browser/contentblock`)
```go
func NewBuilder() *Builder; (*Builder).AddList(id string, text []byte) ListStats; Build() *Engine   // untrusted lists: bounded (MaxLineLen, MaxRules, MaxListBytes, ...)
func (e *Engine) Check(r *Request) Decision         // network rules: important > $document/doc exceptions > block > exception
func (e *Engine) CheckPage(docURL, parentHost string, thirdParty bool) PageFlags // $document / $elemhide / $generichide / $specifichide exceptions
func (e *Engine) Cosmetic(host string, pf PageFlags) *Cosmetic  // per document: NoteElement(class, id), Sheets() (user-origin, !important), AttrMatters, Relational/ElementMatters (sibling and :has() rules: restyle beyond the subtree)
func (c *Cosmetic) Procedurals() []*Procedural; (*Procedural).Select(root, *ProcEnv) []*dom.Node // procedural rules (:has-text, :upward, :matches-css, ...): the engine evaluates them after DOM changes (≤ every 250 ms, ProcBudget per pass) and hides what they select
func (e *Engine) Encode(meta string) []byte; Decode(b []byte) (*Engine, string, error) // validated cache (engine.bin)
func New(opts Options) *Service; NewForProfile(prof, fetch FetchFunc) (*Service, cancel)    // lists in <profile>/contentblock; private: regular profile's copies read-only, else memory
func (s *Service) NewPrivate(prof *profile.Profile) (*Service, func())  // private profile beside s: own policy and pages, s's lists and engine read-only
func (s *Service) Block(ctx, req, target, kind) bool   // netload.Blocker; top-level documents only by $document rules (and threat lists)
func (s *Service) Decide(ctx, req *netload.Request, target *url.URL) netload.BlockResult  // netload.Decider: $redirect stand-ins (LookupResource), $removeparam (Engine.RemoveParams)
func (s *Service) UserRules() / SetUserRules / AddUserRule; CheckRules(text) []RuleIssue   // "My filters"
func (p *Page) LimitScripts(allow func(*url.URL) bool, onBlock func(*url.URL))   // "First-party only" JavaScript tier
func (s *Service) NewPage(top *url.URL, onBlock func()) *Page; WithPage(ctx, pg) / PageFrom(ctx) // the engine carries a Page per top-level document in the document context; frames inherit it
func (p *Page) CosmeticFor(doc, parent *url.URL, inherited PageFlags) (*Cosmetic, PageFlags); Close() // frames: embedders' $elemhide/$generichide flags apply; about:/data:/blob: frames use their nearest web ancestor's URL; Close when the top document goes
func (s *Service) Pause(d time.Duration); Resume(); Paused() (bool, time.Time) // "pause blocking everywhere": session only, d ≤ MaxPause (0: until Resume/restart)
func CookieLists() []string; WithCookieLists(blockLists, on) []string; HidesCookieBanners(blockLists) bool // "Hide cookie banners" switch (opt-in catalog lists)
func AllowRuleFor(reqURL, site string) string; DisableRule(rule string) string; FixRule(rule) bool // about:blocked's "Allow this request on this site" (@@...$domain=) / "Disable this rule" ($badfilter); only such rules are accepted from it
func RuleHost(host string) string // a host as a rule names it ("" for IPv6 literals; "www." dropped unless a public suffix remains)
func (s *Service) Close() // waits for background rebuilds (before Dir goes away)
func (s *Service) Status() Status; UpdateNow(); SetPolicy(Policy); AllowDocument(host) // settings page, toolbar
func (s *Service) ThreatFor(u) (ThreatMatch, bool); ThreatWarning(u); AllowThreat(u); ThreatStatus() // phishing/malware lists (threat*.go): own ThreatIndex, apply whatever the blocking switches say; downloads stay blocked
func WithThreatLists(blockLists, threats []string) []string; RecommendedThreatLists() []string // BlockLists value with exactly these threat lists (Strict posture, settings)
func Lookalike(host string) (popular string, ok bool)  // IDN homograph of a popular domain (site information popup)
```
Policy comes from profile.Prefs (ContentBlocking, BlockLists) and per-site SiteSettings.ContentBlocking. Third-party lists are never bundled: only a tiny built-in starter list; EasyList/EasyPrivacy (default) and others are downloaded over HTTPS with a bounded `! Expires:`.

### spell (package `browser/spell`)
```go
func Load(aff, dic []byte) (*Dict, error); LoadLimits(aff, dic, Limits)    // untrusted files: bounded sizes/entries, never panics
func (d *Dict) Check(word string) bool; Suggest(word string, max int) []string // Check ~µs; Suggest time-boxed (40 ms)
func Words(text string) []Range                         // byte ranges of the checkable words of text
func NewManager(ManagerConfig{Dir, ExtraDirs, ProfileDirs, Fetch}) *Manager; (*Manager).Configure(enabled, langs)
func NormalizeLang(tag string) string                   // page lang -> "ll" / "ll-rr" ("" if not a tag); the cache keys on the selected dictionary set, not the lang string
func NewChecker(dicts []LangDict, personal, ignored *WordSet) *Checker; (*Manager).Checker(); Close()
func Available() []CatalogEntry; DefaultLanguages(preferred []string) []string; CatalogFor(tag) *CatalogEntry
func (m *Manager) Misspelled(text, lang string) [][2]int; Suggest(word, lang, max); Generation() uint64 // = engine.SpellChecker
func (m *Manager) AddWord/RemoveWord/IgnoreWord/Words; Status() []LangStatus; Subscribe(fn) cancel
```
Dictionaries are never bundled: `catalog_data.go` pins files of the LibreOffice dictionaries repository (commit, size, SHA-256, SPDX licence); a download is used only if it matches. Depends on gfx/text/segment and golang.org/x/text only. The engine calls the checker off its event loop (engine.Config.Spell) and asks the UI to show context menus (engine.Config.OnContextMenu, Page.ContextCommand).

### platform
```go
type Window interface {
    Size() (w, h int)
    Present(img *image.RGBA, dirty image.Rectangle) error
    SetTitle(string); SetCursor(Cursor)
    Events() <-chan Event   // KeyEvent (Key/Code/Text), MouseEvent (Move/Down/Up/Enter/Leave), WheelEvent, Resize, Close, Expose,
                            // Focus, Scale, Screen, Drag, Command, Composition (IME); closed after Close or when the connection is lost
    Close() error
}
func Open(title string, w, h int) (Window, error)   // per OS, see below; ErrNoDisplay without a GUI session
func RunMain(fn func())                               // call from main(): runs the Cocoa loop on macOS, plain fn() elsewhere
// optional Window interfaces: Clipboard, PrimarySelection, Scaler, Fullscreener, Iconer, Raiser, ColorSchemer,
// TitleBarThemer, FileDialoger, PortalParenter, TextInput (IME), ScreenInfoer, WindowFramer
```
`Open` picks the backend per OS. Linux/BSD (open_unix.go): `$BROWSER_PLATFORM`
(`x11` or `wayland`) forces one; otherwise Wayland when `$WAYLAND_DISPLAY`
is set and the compositor accepts the connection, else X11 when `$DISPLAY`
is set (on Wayland, w and h are logical pixels). Windows: `platform/windows`
(device pixels). macOS: `platform/darwin` (points; must run inside
`RunMain`). js/wasm: `platform/web` (the page's canvas). Android: `platform/android`
(the Java shell's surface, selected by `$OMBRINE_ANDROID_SOCK`; one window,
so a second `Open` fails). Mobile events (ptypes/mobile.go): `TouchEvent`
(raw touches once the ui calls `TouchEventer.SetTouchEvents(true)`;
until then the backend turns gestures into mouse and wheel events;
the ui's touch.go calls it and does the gesture recognition, ticking
through the optional `Haptics` interface),
`LifecycleEvent` (stopped: save the session now), `MemoryPressureEvent`,
`OpenURLEvent` (links and text from other apps, untrusted), `CommandEvent{CommandBack}`;
`TextInputStater` describes the focused editable to a soft keyboard (kind,
action, surrounding text, selection; `TextInputNone` hides it).
`platform/x11` speaks the X11 wire protocol directly over a unix, abstract
or TCP socket (MIT-MAGIC-COOKIE-1 from `$XAUTHORITY` or ~/.Xauthority,
MIT-SHM shared-memory present on local servers, else PutImage in
chunks/BIG-REQUESTS, keymap → keysym → text, WM_DELETE_WINDOW, CLIPBOARD
and PRIMARY, XDND, themed ARGB cursors from Xcursor themes via RENDER:
platform/internal/xcursor). No xgb, no Xlib. `platform/wayland` is the equivalent
pure-Go Wayland client. `platform/headless` (`headless.New(w, h)`, not
through `Open`) renders into memory for tests and screenshots.
`platform/term` is not a Window backend: it is the terminal under `tui`.
Screen geometry: windows may implement `platform.ScreenInfoer` (monitor,
work area and outer frame in device pixels; Windows GetMonitorInfo, macOS
NSScreen visibleFrame, X11 RandR + `_NET_WORKAREA` + `_NET_FRAME_EXTENTS`,
Wayland wl_output mode) and emit `ScreenEvent` when it may have changed;
ui keeps a snapshot per window (ui/screen.go) that pages read through
`engine.Config.Screen`, and calls `Page.ScreenChanged` when the monitor or
work area changes; engine/screen.go converts to CSS px (÷ the page's
devicePixelRatio) for `webapi.ScreenHost` (screen.*, outerWidth,
screenX) and the device-width media features.
Window placement (platform/placement.go, ptypes/placement.go):
`OpenWith(title, w, h, OpenOptions{X, Y, HasPos, Maximized, Display})`
opens a window at saved normal bounds, maximized or not, fitted by the
backend into the work area of a monitor that exists (`FitRect`); windows
may implement `Placer` (`Placement()`: normal bounds, maximized,
minimized, fullscreen, monitor). Positions are the backend's own screen
coordinates (device px on X11/Windows, top-left points on macOS), saved
and given back as they are; sizes are in the units of Open's w, h. X11:
USPosition + StaticGravity and `_NET_WM_STATE_MAXIMIZED_*` before map;
Wayland: `set_maximized` before the first commit, no position; Windows:
`SetWindowPlacement`; macOS: content frame + zoom. ui/winstate.go saves
it in the session (`profile.WindowGeometry`, `SessionState.LastWindow`)
at session writes, never per resize; private windows write nothing.
`WindowStateEvent{Hidden}` reports a minimized or fully hidden window
(X11 `_NET_WM_STATE_HIDDEN`, Wayland "suspended", Windows SIZE_MINIMIZED,
macOS miniaturized/occluded); the ui hides its current tab
(`Page.SetVisible(false)`: background throttling) until it is shown.

### Accessibility (a11y, a11y/axtree, engine/a11y.go, ui/a11y.go, platform bridges)
- Producers: `ui` creates the `a11y.Hub` and its root tree (the chrome: window, tab strip, toolbar, menus, a WebView node whose `ChildTree` grafts the current tab's tree); each tab gets a `Mirror` and `Page.SetAccessibility(m)` while the hub is Active, `SetAccessibility(nil)` otherwise. Nothing is built while no assistive technology listens.
- engine: after each render (rate-limited, 40 ms; bounds every 250 ms) the page loop runs `axtree.Tree.Update` over the top document and its frames and applies the resulting `a11y.Update` to the mirror. Actions (`Mirror.Do`) are posted to the page loop; `TextQuerier` geometry queries run synchronously through `Page.Do` with a 300 ms bound. Node ids are stable for a DOM node's lifetime.
- Bridges read mirrors under `Mirror.Read` (never calling back into the page while locked), subscribe to events with `Hub.Subscribe` (callback runs on the producer goroutine: queue, never block) and call `Hub.SetActive(true)` at the first request from an assistive technology. The ui calls `platform.StartAccessibility(win, hub, AccessibilityOptions{AppName, Version}) (stop, err)` on every OS: Linux/BSD → platform/atspi (any window backend; `ScreenPositioner` for coordinates); Windows/macOS → the window's `SetAccessibility(hub, appName)` (UI Automation / NSAccessibility).
- Limits: a Mirror keeps at most 400k nodes / 100k children per node / 1 MiB per string; axtree caps nodes (200k), depth (512) and per-update work; bridges clamp every offset and count arriving from the bus and bound replies.

### style (done)
```go
func Element(n *dom.Node) css.Element; func Node(e css.Element) *dom.Node
func InstallSelectorHook()                       // also run from init(): dom.QuerySelector works once style is imported
type Resolver struct{ Doc *dom.Document; Engine *css.Engine; ... }
func NewResolver(doc *dom.Document) *Resolver
func (r *Resolver) Style(n *dom.Node) *css.ComputedStyle            // text nodes -> parent element style
func (r *Resolver) PseudoStyle(n *dom.Node, p css.PseudoElement) *css.ComputedStyle  // nil if no rules
func (r *Resolver) SetMedia(css.MediaEnv); SetLinkedSheet(link *dom.Node, s *css.Stylesheet); SetExtraSheets([]*css.Stylesheet); Invalidate(); Sheets()
func StyleSheetNodes(doc) []*dom.Node; IsStylesheetLink(n) bool
func (r *Resolver) PseudoBox(n *dom.Node, p css.PseudoElement) *css.ComputedStyle  // rendering variant: nil without computing when no rule targets p
func (r *Resolver) SetAdoptedSheets(root *dom.Node, sheets []*css.Stylesheet); NoteRulesChanged(sheet, rules) bool  // shadow scopes; incremental CSSOM rule edits
func (r *Resolver) SetContainerSizes(sizes map[*dom.Node][2]float64) bool         // container queries; true: restyle + relayout needed
// hooks set by owners: Resolver.Override (anim), StyleOpen; ForcedDark, ForcedColors, ForcedPalette
func (r *Resolver) NoteMutation(dom.MutationRecord); NoteState(n *dom.Node, changed dom.ElementState)  // feed from dom observers
func (r *Resolver) Settle() (layoutGen, paintGen uint64); PaintChanges() []*dom.Node
func (r *Resolver) RestyleElements(nodes []*dom.Node)  // recompute + diff at the next sync (animated values: paint-only changes keep layoutGen)
func (r *Resolver) ChangeEpoch() uint64; SubtreeChangedSince(n *dom.Node, epoch uint64) bool  // style change log (layout's clean walk)
```
Incremental invalidation (style/invalidate.go): owners that feed the
document's mutation records (`Document.AddObserver`) and element state
changes (`Document.AddStateObserver`) get targeted restyles through css
invalidation sets (`css.RuleFeatureSet`, cached per sheet); a change
no record describes (`Document.UnrecordedVersion`) drops every cached
style (form control state changes are targeted: style/formstate.go),
and so does `Invalidate` (CSSOM edits the incremental path declines).
`SetMedia` with unchanged inputs keeps the styles. A container
size change (`SetContainerSizes`) drops only the styles below that
container. `Settle` returns generations: a layout tree
built from the resolver stays valid while both are unchanged, and when
only the paint generation moved, `PaintChanges` lists the elements whose
style changed in paint-level properties only (`css.DiffStyles`).
The change log (style/changes.go) tags every element whose computed
style or pseudo-element styles were dropped or replaced, and its style
tree (`dom.StyleParent`) ancestors, with the current epoch: `SubtreeChangedSince(n, e)` is
false only when nothing at or below n changed since `ChangeEpoch()`
returned e (conservatively true after full invalidations, without
incremental invalidation, or when the log overflows).

### Resources provided to layout/svg by the engine
```go
// package resource (shared by layout and svg; implemented by engine). resource.Null{} for tests.
type Provider interface {
    Image(n *dom.Node, url string) (img image.Image, ok bool)  // decoded <img>/CSS background/SVG <image>; ok=false while loading/broken
    SVGImage(url string) (*dom.Document, bool)                 // parsed standalone SVG document for <img src=x.svg> / background-image
    Canvas(n *dom.Node) *image.RGBA                            // current bitmap of a <canvas> element (nil if none)
    Fonts() *text.FontDB
}
```

### layout (package `browser/layout`)
```go
type Viewport struct{ W, H, DPR float64; NoScrollbars, ClassicScrollbars bool }
func Layout(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) *Tree   // full layout
func Relayout(prev *Tree, doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) *Tree  // incremental: reuses prev's clean boxes; nil = interrupted (prev stays usable)
func (t *Tree) NoteMutation(rec dom.MutationRecord); NoteImagesChanged(nodes); NoteFontsChanged(families, gen)  // feed Relayout
func (t *Tree) Paint(c *gfx.Canvas, dirty geom.Rect)       // paints in CSS px, caller sets DPR/scroll transform
func (t *Tree) HitTest(x, y float64) (n *dom.Node, local geom.Point)   // in document coordinates (viewport scroll applied by caller)
func (t *Tree) DocumentSize() (w, h float64)
func (t *Tree) BorderBox(n *dom.Node) (geom.Rect, bool)    // first box, document coords
func (t *Tree) ClientRects(n *dom.Node) []geom.Rect        // getClientRects (one per fragment/line box)
func (t *Tree) Offset(n *dom.Node) (parent *dom.Node, r geom.Rect)  // offsetParent/offsetTop/Left/Width/Height
func (t *Tree) ScrollInfo(n *dom.Node) (scrollW, scrollH, clientW, clientH float64)
func (t *Tree) SetScroll(n *dom.Node, x, y float64)        // element scroll offsets (nil = viewport); clamps
func (t *Tree) ClipChain(n, stop *dom.Node) ([]ClipAncestor, bool) // overflow clips on n's containing block chain (IntersectionObserver)
func (t *Tree) OwnClip(n *dom.Node) (ClipAncestor, bool)    // n's own scrollport/clip rect, if it clips
func (t *Tree) CursorAt(x, y float64) string              // CSS cursor for hover feedback
func (t *Tree) LinkAt(x, y float64) *dom.Node
func (t *Tree) TextPositionAt(x, y float64) (node *dom.Node, offset int, ok bool); CaretRect(node, offset) geom.Rect
func (t *Tree) RangeRects(startNode, startOff, endNode, endOff) []geom.Rect; TextClientRects(n, start, end) []geom.Rect; HitInfo(x, y) HitInfo
```
Optional interfaces layout checks on the `resource.Provider`:
`resource.ImageDensityProvider`, `resource.FrameProvider` (iframes),
`layout.MediaProvider` (video frames), `ElementImageProvider`,
`FrameStateProvider`.
Tiled paint and compositor support (layout/bands.go, layers.go, vpbackdrop.go, isolate.go; used by engine/tiles.go, compositor.go):
```go
func (t *Tree) ScrollLayerSplit() bool; ScrollLayerSplitIn(view geom.Rect) bool; SplitFailure() string  // scrolling layer + viewport layer split
func (t *Tree) PaintScrollLayer(c, dirty); PaintViewportLayer(c, dirty); PaintViewportLayerBar(c, dirty, bar bool) // bar: the viewport scrollbars alone (else the layer without them)
func (t *Tree) BandItemsFor(bandHeight float64, bands []int) ([]uint64, [][]BandItem)
func DiffBandItems(old, cur []BandItem) (rects []geom.Rect, ok bool)  // package func; ok=false: repaint the whole band
func (t *Tree) HoistRange(view geom.Rect, maxUp, maxDown float64) (up, down float64) // offsets where fixed content stays hoistable over the scrolling layer
func (t *Tree) IsolatedRects() []geom.Rect                       // extents of filter groups painted isolated (invalidate whole)
func (t *Tree) ViewportSegments(base geom.Matrix) []ViewportSegment; PaintViewportSegment(c, dirty, s) // viewport layer cut at backdrop-filter groups
func ApplyBackdrop(c *gfx.Canvas, b *Backdrop)                     // applies a viewport backdrop off the tree's goroutine
// layers in paint order: an ordered list of scrolling (banded) and viewport layers valid over a scroll range
func (t *Tree) PaintLayers(view geom.Rect, up, down float64) ([]PaintLayer, bool)  // PaintLayer{Viewport, Index, Scroll, Blend}; Plan() identity; HasBackdrop()
func (t *Tree) PaintLayerTo(c, dirty, l PaintLayer, backdrop bool); LayerBandItemsFor(l, bandHeight, bands); LayerBackdrops(l, base) []*Backdrop
```

### svg (package `browser/svg`)
```go
func Render(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect)  // inline <svg> or standalone root; establishes viewBox/preserveAspectRatio
func IntrinsicSize(root *dom.Node, r *style.Resolver) (w, h float64, ratio float64, ok bool)
func RenderDocument(doc *dom.Document, w, h int, res resource.Provider) *image.RGBA                 // standalone SVG as image
func HitTest(root *dom.Node, r *style.Resolver, viewport geom.Rect, p geom.Point) *dom.Node    // pointer-events aware
func BBox(n *dom.Node, r *style.Resolver) geom.Rect                                          // getBBox
func TotalLength(n, r) float64; PointAtLength(n, r, d) (geom.Point, bool); ComputedTextLength(n, r, res) float64  // SVGGeometryElement, SVGTextContentElement
func RenderDocumentWith(doc, w, h int, res, o RenderOptions) *image.RGBA  // RenderOptions{Background, Scale, Time, HasTime, Timeline}
func NewTimeline() *Timeline; HasAnimations(doc) bool; AttachTimeline(r *style.Resolver, tl *Timeline)  // SMIL animation
```
### xml (package `browser/xml`)
```go
func Parse(r io.Reader, opts Options) (*dom.Document, error)   // namespaces, CDATA, PIs; predefined, numeric and internal-subset general entities (expansion bounded by MaxEntityExpansions/Bytes/Depth); external and parameter entities never loaded
// draconian: on error the document holds what was parsed so far, plus *SyntaxError{Line, Col, Offset, Msg}; ErrAborted
type Options struct{ URL, ContentType string; Limits Limits; Charset string; Document *dom.Document; OnScript func(script *dom.Node); Abort func() bool }
type Limits struct{...}; func DefaultLimits() Limits   // depth 512, 2M nodes, 64 MiB input, 10000 entity expansions, ...
func ParseString(s string, opts Options) (*dom.Document, error); ParseBytes(b []byte, opts Options)   // ParseString: already decoded (DOMParser)
```

### canvas (package `browser/canvas`) — Go side of the Canvas 2D API, JS bindings live in webapi
```go
type Context2D struct{...}
func NewContext2D(w, h int, fonts *text.FontDB, opts Options) *Context2D   // Options{Alpha, ColorSpace, Desynchronized, WillReadFrequently}; use DefaultOptions() (zero Alpha = opaque)
func (c *Context2D) Bitmap() *image.RGBA; Resize(w, h int) (resets state per spec)
// Every CanvasRenderingContext2D attribute/method, spec names in Go case: FillStyle()/SetFillStyleString/SetFillStyleGradient/Pattern,
// LineWidth/SetLineWidth, ..., Font/SetFont (CSS font shorthand via css), TextAlign, TextBaseline, Direction, LetterSpacing, ...
// BeginPath, MoveTo..., Fill(rule)/FillPath(p *Path2D, rule), Stroke()/StrokePath(p), Clip(rule)/ClipPath(p, rule),
// IsPointInPath(x, y, rule)/IsPointInPath2D, IsPointInStroke/IsPointInStroke2D, FillRect/StrokeRect/ClearRect, FillText/StrokeText/MeasureText,
// DrawImage(src image.Image, sx,sy,sw,sh,dx,dy,dw,dh) error / DrawImageAt / DrawImageScaled, CreateImageData/GetImageData/PutImageData (non-premultiplied RGBA), CreateLinearGradient/Radial/Conic,
// CreatePattern, Save/Restore/Reset, transforms, globalAlpha/globalCompositeOperation, shadows, imageSmoothing, filter (CSS filter string), roundRect, ellipse, setLineDash...
type Path2D struct{...}; func NewPath2D(); ClonePath2D(src); ParsePath2D(svgPathData string); AddPath(p, m); GfxPath() *gfx.Path
func (c *Context2D) Encode(mimeType string, quality ...float64) ([]byte, string, error); DataURL(...)  // toBlob/toDataURL (SecurityError when tainted); ToPNG/ToJPEG
func (c *Context2D) SetElementStyle(ElementStyle); Taint(); OriginClean() bool; SetInterrupt(func() bool)
```
Errors are `*canvas.Error{Name, Message}`: ErrIndexSize, ErrInvalidState,
ErrSyntax, ErrNotSupported, ErrSecurity (DOMExceptions), and ErrRange /
ErrType for JS RangeError / TypeError (`IsDOMException`).

OffscreenCanvas placeholders (webapi/offscreen_xfer.go): an
OffscreenCanvas from `transferControlToOffscreen()` is transferable
(postMessage/structuredClone, same agent cluster: windows, dedicated
workers, worker to worker) and commits frames to its placeholder through
a goroutine-safe link after each task, timer pass or rAF that drew (2D,
WebGL `Present`, ImageBitmapRenderingContext). The placeholder's window
gets one task per commit (new size → width/height attributes, then
RequestRender) and `CanvasBitmap` returns the latest frame; frames carry
the origin-clean flag. `(*Window).PlaceholderFeed(n)` (`Grab`,
`SetNotify`) is the hook for a compositor that shows frames without the
loop (not used yet: engine/TODO.md). Canvas memory is budgeted per page:
a window and the dedicated workers it starts share one pixel budget
(`canvasShared`).

### webgl (packages `browser/webgl/...`): software WebGL 1/2, JS bindings in webapi/webgl*.go
Layering (no cycles): `webgl/sir` (IR, interpreter, `sir.Texture` interface) <- `webgl/glsl` (produces `sir.Program`s) and
`webgl/tex` (implements `sir.Texture`) <- `webgl/raster` (draws into `tex` images through a fragment callback) <- `webgl`
(state machine, pipeline glue) <- webapi.
```go
// webgl/glsl
func Compile(stage sir.Stage, src string, o *Options) *Shader        // Options{WebGL2, Extensions, Limits}; Shader{OK, Log, Version}
func Link(vs, fs *Shader, o *LinkOptions) *Linked                    // Linked{OK, Log, VS, FS *sir.Program, Attribs, Uniforms, Blocks, TF, FragOutputs}
// webgl/sir (contract: webgl/sir/ir.go, texture.go)
func Prepare(p *Program, lim *Limits) (*Exec, error)                 // verify, optimise, allocate registers
func (e *Exec) NewMachine() *Machine                                 // one per worker goroutine
func (m *Machine) RunVertex(env *Env, n int) error                   // <= 64 lanes; Env{Uniforms, Blocks, Textures, Budget}
func (m *Machine) RunFragment(env *Env, nq int, cover uint64) (uint64, error) // <= 16 2x2 quads
func NewBudget(laneInsts int64, timeout time.Duration) *Budget       // per draw, shared by workers; Exceeded/Abort
// webgl/tex: formats and (internalformat, format, type) tables, Texture/Renderbuffer/Image storage, Upload/UploadImage/Read
// with pixel-store layouts, GenerateMipmap, completeness, Bind(t, sampler, caps) *Bound (a sir.Texture)
// webgl/raster: New/NewWithWorkers, Draw(*Draw) (post-VS vertices, state, framebuffer, fragment shader factory, abort),
// Clear*, Blit, Release
// webgl
func New(o Options) (*Context, error)   // Options{Version 1|2, Attributes, Width, Height, Page, DrawDeadline, ContextBudget, Workers}
// GL entry points as methods named after the WebGL calls (ArrayBufferView args are *View{Bytes, Type});
// Present() *image.RGBA (premultiplied, top-down, presentation semantics), Snapshot(), Resize(w, h), OnLost, LossDetail;
// NewPage() holds the per-page budget and context list.
```
Rules: draws run synchronously on the page's event loop goroutine, fanning out to at most GOMAXPROCS raster/shader
workers, and never outlive the call (budget: 2 s per draw, then context loss after repeated aborts). Every access the
shader can make is clamped (robust buffer access), arithmetic is deterministic float32, and all storage is charged to
the context and page budgets. The canvas bitmap reaches paint through `Window.CanvasBitmap` like a 2D canvas.
Security policy: engine/SECURITY.md "WebGL". Conformance: cmd/webglcts.
GPU WebGL (sandboxed helper, platform/gpu/*) is off by default: a context may use it only when the host's optional
`webapi.WebGLGPUPolicy` (`WebGLUseGPU() bool`, webapi/webglgpu_policy.go; asked once per context creation) says yes
and the helper is available; otherwise, and at every failure, software. The engine's policy is in engine/gpupolicy.go
(see engine below). In GPU mode webgl.Context still does all validation, errors, shadow state, limits and budgets;
only execution moves: the mirror (webgl/gpu*.go) diffs state at draw time and encodes GLES-level commands into
`Options.GPU` (a `proto.Conn`), shaders are re-emitted by webgl/glslgen (page text never reaches a driver), GPU
memory is charged to the same budgets, and a helper failure loses the context with `LossGPU` (restorable, in
software; counted by the abuse policy). GPU mode exposes the same strings, limits and extensions as software.

### Threading model (Phase 3)
- One event-loop goroutine per page (`Page.loop`, engine/page.go) owns the
  DOM, the window's JavaScript, style and layout, and records paint. Nothing
  else touches them.
- Fetches, image decodes (admitted by a process-wide scheduler,
  engine/decodesched.go) and classic-script precompilation run on other
  goroutines; results come back as loop tasks (`Page.post` inside the
  engine, `Host.PostTask` for webapi).
- Paint fans out: bands recorded on the loop are rasterized by up to
  GOMAXPROCS goroutines (engine/tiles.go, `gfx.Canvas.BeginParallel`); large
  filters run in parallel too (gfx/filter).
- A per-page compositor goroutine (engine/compositor.go) composites the
  rasterized bands and fixed layers at the compositor's scroll offset, runs
  smooth and threaded root scrolling, and presents frames.
- A page's window JS runs only on its loop. Each Worker and AudioWorklet
  realm has its own goroutine and `js.Runtime` (a worklet's `process()` runs
  on the audio render goroutine).
- The ui goroutine calls `SendInput` (input becomes loop tasks; wheel and
  scrollbar scrolls of the root scroller move the compositor offset at once)
  and receives frames through `Config.OnFrame`, called from the loop or the
  compositor goroutine, never overlapping and never calling back into the
  Page; the ui reposts the changed region to itself and paints from the
  engine's copy of the presented frame (`Page.ReadFrame`). A hidden page
  keeps no viewport-sized buffer (engine/framemem.go). `Page.Do` runs a function on the loop
  and waits.

### webapi (package `browser/webapi`): JS bindings + Web platform APIs
```go
type Host interface {                 // implemented by engine
    Document() *dom.Document
    Resolver() *style.Resolver
    Layout() *layout.Tree              // brings style/layout up to date synchronously (for offsetTop, getBoundingClientRect, ...)
    Loader() *netload.Loader
    Fonts() *text.FontDB
    BaseURL() *url.URL
    Navigate(url string, replace bool) // location.href, links, GET forms; POST forms go through the optional FormSubmitter.SubmitForm(FormSubmission)
    HistoryGo(delta int); PushState(state any /* serialized, runtime-independent */, title, url string, replace bool)   // engine owns the session history
    PostTask(source string, fn func()) // goroutine-safe: queue a task on the event loop
    RequestRender()                    // something changed visually; engine schedules a frame
    ImageFor(n *dom.Node) image.Image  // decoded image of an <img> (drawImage/createPattern); nil if not loaded
    Viewport() (w, h float64); Scroll() (x, y float64); ScrollTo(x, y float64)
    Storage(session bool) Storage      // per-origin key/value store
    Dialog(kind, msg, def string) (string, bool)   // alert/confirm/prompt (headless: auto-answer)
    Console(level string, args string) // printed by the engine (stdout or devtools pane)
    Now() time.Time                    // for timers/performance (virtualizable in tests)
}
type Window struct{...}
func NewWindow(h Host, opts Options) *Window       // fresh js.Runtime whose global object is window; Options{TimeLimit (10 s), MemoryLimit (1 GiB), UserAgent, DevicePixelRatio, Language, MaxWorkers, CodeCachePartition, StorageNamespace, ScriptURLAllowed, ...}
func (w *Window) Runtime() *js.Runtime
func (w *Window) ExecuteScript(el *dom.Node, src, url string)   // classic script: currentScript, error -> window.onerror + console
func (w *Window) ExecuteModule(el *dom.Node, src, url string)
func (w *Window) ExecuteClassicScript(el, src, url string, muted bool); ExecutePrecompiled(el, p *js.PrecompiledScript, url string, muted bool)
func (w *Window) Eval(src string) (js.Value, error); Post(source string, fn func()); FireBeforeUnload() bool; SetHidden(bool)
func (w *Window) DispatchEvent(target *dom.Node, ev *dom.Event) bool   // target nil = window; invokes JS listeners & on* handler attributes/properties
func (w *Window) NextTimerDeadline() (time.Time, bool); RunDueTimers(now time.Time)
func (w *Window) HasAnimationFrameCallbacks() bool; RunAnimationFrameCallbacks(ts float64)
func (w *Window) PerformMicrotaskCheckpoint()       // promise jobs + MutationObserver delivery
func (w *Window) CanvasBitmap(n *dom.Node) *image.RGBA                // for resource.Provider.Canvas
func (w *Window) FireLifecycle(name string)         // DOMContentLoaded, load, pageshow, pagehide, beforeunload, unload, visibilitychange (others: fired at window)
func (w *Window) Close()
```
Cross-origin isolation (webapi/coi.go): `Options.CrossOriginIsolated`
(the embedder's decision, engine/coi.go) drives `crossOriginIsolated`
on window and WorkerGlobalScope, 5 µs instead of 100 µs timer
resolution and, through `(*Window).CrossOriginIsolated() bool` (windows
and worker globals), the integration gates (SharedArrayBuffer);
`Options.EmbedderPolicy coi.EmbedderPolicy` is applied to webapi's own
no-cors fetches (CORP check, credentialless). Dedicated workers inherit
the capability (not data: workers) and take their script response's
COEP (refused when the owner requires one and it is missing).
Shared memory (webapi/isolation.go): the SharedArrayBuffer global only
when isolated (Atomics always); windows `rt.SetCanBlock(false)`, every
realm `rt.SetTaskPoster` (waitAsync) and `wasm.Config.Agent =
rt.Agent()`; structured clone shares SharedArrayBuffers and shared
WebAssembly.Memory objects (`sharedmem.Buffer`, never copied) from
isolated realms to the same agent cluster only; shared memories'
`buffer` is a frozen fixed-length SharedArrayBuffer
(`rt.NewFixedSharedArrayBuffer`), replaced after growth. Isolated pages
default to `DefaultMaxWorkersIsolated` (64) workers.
Background timer throttling (webapi/timerthrottle.go, Chromium's
policy): in a hidden document script timers run at 1 s wake-ups, under
a CPU budget from 10 s (1% of the time, 1 s initial, 3 s cap) and, for
chained timers (nesting level > 5), at 1 min wake-ups after a grace of
1 min (5 min if the page was loading when hidden); idle periods end 10 s
after hiding. `NextTimerDeadline`/`RunDueTimers` apply it, so hosts need
nothing else. Embedder inputs: `Options.Hidden`/`HiddenSince` (a
document created in a hidden tab), `Options.TimerThrottleExempt`
(internal pages) and the optional `ThrottleHost.ThrottleActivity()
(lastAudible time.Time, optedOut bool)`: no throttling for 30 s after
sound, only the 1 s level while opted out (engine: live WebRTC via
`(*Window).ThrottleOptOut() bool`, media capture;
engine/timerthrottle.go, also `Page.realtimeActive`). Workers and
internal (Go) timers are not throttled; `(*Window).TimerThrottling()`
reports the stage.

Service Workers (webapi/sw_*.go, engine/serviceworker.go): a
`webapi.SWRegistry` (`NewSWRegistry(SWConfig{Loader, Fonts, Options,
Store, Bucket, Keys, ScriptAllowed, OpenWindow, ShowNotification,
NotificationPermission, Console})`) holds a profile's registrations
(engine: one per profile, per loader without one, refcounted by pages;
`Store` is the bucket's `profile/swstore`, memory in private profiles),
runs the register/update/unregister job queues (byte-for-byte update
checks, 24 h staleness, Service-Worker-Allowed, scripts and imports
recorded at install, never fetched again) and the workers: a worker
global without a creating window on its own goroutine (worker_scope.go
`workerScope.sw`), started on demand, stopped after 30 s idle or an
event over 5 min, each JS entry bounded by the time limit. Windows get
`Options.ServiceWorkers` and `Options.ServiceWorkerClient` (an
`*SWClient` from `SWRegistry.NewClient(SWClientInit{ID, Key, URL,
FrameType, Secure, Controller, ContextID})`, made by the engine with the
document's storage key and the controller the navigation reserved).
Fetch interception: `SWRegistry.MatchNavigation(key, u)` +
`HandleFetch(ctx, v, *SWFetchRequest)` for navigations (engine/nav.go
via `swNavFetch`), `SWClient.Fetch` for a controlled document's
subresources (engine/fetch.go after the CSP gate), doFetch's
`netRequest.sw` for fetch()/XHR; (nil, nil) means the network. The
content blocker is asked before the worker (a blocked request never
reaches it), a navigation the worker does not answer in 10 s goes to
the network, respondWith's Fetch checks (opaque for non-no-cors,
opaqueredirect, redirected responses, cors for same-origin) give
network errors. Opaque responses keep their unfiltered internals
(`netResponse.internal`) only inside service worker realms, handed to
the page's loader (an <img>), never to script.

Optional Host extensions, found by type assertion: `FormSubmitter`,
`OpenerHost`, `PrintHost`, `ScreenHost`, `StorageEventHost` (the storage
event: engine/storageevent.go subscribes a window to its shared
`profile.Storage` area, webapi/webstorage.go queues the events, skipping
frozen windows, at most 1000 per window), `WebGLGPUPolicy` (GPU WebGL
per document, webapi/webglgpu_policy.go; with it,
`(*Window).WebGLSoftwareLive() bool` tells the engine a live software
WebGL context exists, never exposed to pages) and others; a Storage area may
implement `StorageSwapper` (atomic old values, quota enforced by the
area); cross-window proxies are `RemoteWindow` (webapi/winproxy.go).
Referrer policy (webapi/referrer.go, engine/referrer.go):
`ReferrerPolicyHost{DocReferrerPolicy() string}` is the document's policy
("" = default), the default of fetch/XHR/beacon/EventSource/media/font
and worker-script requests; `ReferrerSourceHost{ReferrerSource() (u
*url.URL, none bool)}` gives the referrer source when it is not the
document URL (srcdoc: the container's URL) or none (opaque origin);
`Window.NoteModuleScript(url, el)` records a module script element's
fetch options (referrerpolicy, nonce) before its graph prefetch;
`Referrerer{Referrer() string}` is document.referrer (the engine's
`netload.Response.Referrer` of the navigation).

### Content Security Policy (internal/csp, engine/csp.go, webapi/csp.go)

`internal/csp` parses policies (`ParseHeader(value, disp, self)`,
`ParseMeta(content, self)`; bounded, never panics) into an immutable
`*csp.List` (`NewList`, `With`), shared freely across goroutines, and
decides: `CheckRequest(csp.Request{Directive, URL, Redirected, Nonce,
Integrity, ParserInserted})`, `CheckInline(kind, nonce, text)`,
`CheckEval(sample)`, `CheckWasmEval()`, `SandboxTokens()`,
`UpgradeInsecureRequests()`, `DirectiveForDestination`, and for Trusted
Types (trustedtypes.go) `RequiresTrustedTypes()`,
`EnforcesTrustedTypes()`, `CheckTrustedTypePolicy(name, duplicate)`,
`CheckTrustedTypeSink(message, sink, value)` (`TTMessage*` constants are
Chromium's sink messages). Results carry
`csp.Violation`s (`ConsoleMessage()` in Chromium's wording; report-only
violations never block). Who does what:

- **engine** owns delivery and storage: a list per docState (headers of
  the committed HTML/XML response, `<meta http-equiv>` in `<head>`, copied
  to about:blank/srcdoc/blob:/data: documents from the creator or parent),
  the `sandbox` directive (merged into the sandboxing flags before the
  origin is set), every fetch of the engine's fetcher (`cspGate`; element
  fetches prechecked on the loop with nonce/integrity/parser state),
  inline `<script>`, `javascript:` navigations it runs, form-action and
  base-uri, and violation reporting for documents without a script
  window.
- **webapi** owns what runs inside a window or worker: connect-src
  (fetch, XHR, WebSocket, EventSource, sendBeacon), eval/Function/string
  timers, Wasm compilation, event handler attributes, `javascript:` URLs it
  navigates, worker-src, importScripts and module graphs, media-src.
  Host contract: `CSPHost{CSPList() *csp.List}` (document and worker
  hosts; nil = no policy), optional `CSPStatusHost{DocumentStatusCode()
  uint16}`. `Window.ReportCSP(vs, el, file, line, col)` logs and fires
  `securitypolicyviolation` (element target for inline violations).
  `Window.OnCSSOMStyleWrite func(el, value)` runs before the CSSOM writes a
  style attribute (such writes are allowed, as in Chromium);
  `Window.OnNodeCloned func(src, clone)` runs after `cloneNode()` (a clone
  keeps its source's style attribute decisions).
  `ExecuteScriptPrivileged`/`EvalPrivileged`/`CallPrivileged` run embedder
  code (engine `Page.Eval`, `AgentEval`) whose synchronous string
  compilation is exempt from CSP (CDP Runtime.evaluate); scheduled
  callbacks are not.
- **style** asks through `Resolver.StyleBlocked(n, text)` /
  `StyleAttrBlocked(n, value)` (nil = allowed) for `<style>` and style
  attributes; **dom** through `Document.BaseAllowed(u)` for `<base href>`.
- Form submissions: `FormsSandboxHost{FormsSandboxed() bool}` (sandboxed
  forms flag: submission does nothing) and `FormGetSubmitter{SubmitFormGet(url,
  target)}` (the host navigates GET submissions, marked as form
  navigations for form-action on redirects); both on engine's webHost
  (engine/sandbox_forms.go).

Trusted Types (webapi/trustedtypes.go): `trustedTypes` and the policy
objects, the "default" policy and every DOM / timer / worker sink live in
webapi. Engine contract: `Window.TrustedScriptText(el, text) (string,
bool)` runs before the inline CSP check of a script element the engine
prepares (the source to run; false = do not run, the violation is
reported); `Window.TrustedJavaScriptURL(src) (string, bool)` before a
page-initiated javascript: URL runs (engine/trustedtypes.go).

Subresource Integrity shares the package's hash code:
`csp.ParseIntegrity(attr)` (bounded, fuzzed) and
`csp.CheckIntegrity(attr, body, eligible, url) IntegrityResult{OK,
Checked, Error, Warnings}` (Chromium's console wording; eligible = the
response is not opaque). The engine checks the elements it fetches
(engine/sri.go: scripts, module scripts, `<link rel=stylesheet>`,
`<link rel=preload>`); webapi checks fetch() (`integrity` buffers the
body) and its own script fetches (`scriptFetchCtx.integrity`: script
elements it runs, module graphs), keeps the import map's `integrity`
section and exposes `Window.ModuleIntegrity(url) string` and
`Window.PreloadModuleIntegrity(url, integrity, done)` (modulepreload),
which the engine finds by type assertion.

### engine (package `browser/engine`)
```go
type Page struct{...}
func NewPage(cfg Config) *Page    // Config{Width, Height (device px), DPR, Loader, Profile, Fonts, ScriptingEnabled, OnFrame func(img *image.RGBA, dirty image.Rectangle), OnTitle, OnURL, OnSecurity (PageSecurity{ErrorPage, CertError} of the URL OnURL is about to report: no padlock on error pages, engine/neterror.go), OnCursor, OnStatus, OnLoading, OnHistory, OnNewTab, OnFind, OnVideoLayers (set by the ui only for a `platform.VideoLayerer` window, i.e. Android: eligible top-level <video> elements go on hardware layers and the page punches transparent holes for them; nil elsewhere, and then no layer walk, hole or Surface decoding happens), Tracer, ...}
func (p *Page) Navigate(url string); NavigateFrom(rawURL, initiator string); NavigateNewTab(r NewTabRequest)
func (p *Page) Do(ctx context.Context, fn func(d *Doc)) bool   // run fn on the page loop and wait (false: page closed or ctx done)
func (p *Page) Find(query string, opts FindOptions); StopFind(selectActive bool)
func (p *Page) SessionHistoryNow() ([]SessionEntry, int); RestoreHistory(entries []SessionEntry, current int); SetZoom; SetVisible; WaitIdle(ctx) error
func (p *Page) Back(); Forward(); Reload(); Stop()
func (p *Page) SendInput(ev platform.Event)        // goroutine-safe; mouse/key/wheel/resize -> DOM events + default actions
// touch screens (engine/touch.go; the ui recognises the gestures, ui/touch.go):
func (p *Page) SendTouch(ev platform.TouchEvent, panning bool) <-chan TouchAck // Touch + Pointer Events ("touch"); ack: Prevented, Allow (touch-action)
func (p *Page) Tap(x, y int, mods); LongPress(x, y, mods) <-chan bool; TouchScroll(x, y int, dx, dy float64) // compat mouse events + click; contextmenu; scroll, no wheel events
// phones (engine/touchsel.go, touchforms.go, touchind.go, rangeinput.go; the ui draws, ui/touchsel*.go, touchsheet.go):
func (p *Page) TouchLongPress(x, y int, mods) <-chan TouchPress // contextmenu; link/image/media: context menu; field or text: select the word
func (p *Page) TouchSelectionMove(handle, x, y int, begin bool); TouchSelectionCommand(cmd string); TouchSelectionClear(collapse bool)
// Config.OnTouchSelection(TouchSelection): ends' caret rects (page-viewport device px), after each rendering step
// Config.OverlayScrollbars (layout.Viewport.OverlayScrollbars: no gutters, none painted) + OnScrollIndicator(ScrollIndicator)
// Config.OnSelectSheet(SelectSheet) / Page.SelectSheetDone(id, picked); OnPickerSheet(PickerSheet) / PickerSheetDone(id, value): <select>, date/time/color pickers
// <input type=range>: mouse and touch thumb drags (a touch on a slider does not pan)
func (p *Page) Screenshot(ctx) (*image.RGBA, error) // waits for load + idle (headless mode)
func (p *Page) ReadFrame(fn func(img *image.RGBA, changed image.Rectangle)) // the frame last handed to OnFrame (the engine's copy; nil when hidden) and what changed since the previous call, under the presentation lock (engine/framemem.go); the ui paints from it and keeps no frame of its own
func (p *Page) Close()
func (p *Page) ConfirmClose(done func(ok bool))     // beforeunload + "Leave site?" prompt before the UI closes a tab (beforeunload.go)
```
Default actions handled by the engine: link navigation, focus, text editing
in input/textarea, checkbox/radio toggling, select popups (simple), `<select multiple>`/size>1
list boxes (mouse, keyboard, wheel; engine/listbox.go, drawn by
layout/listbox.go), undo/redo of edits (editundo.go), the beforeunload
prompt (DialogRequest Kind "beforeunload"), button
and form submission (GET; POST as urlencoded, multipart/form-data or
text/plain), wheel/keyboard scrolling, :hover/:active/:focus state, cursor
feedback, find in page (`Page.Find`, `Config.OnFind`; find.go).
Image decode limits for web content: 24 MP per image.

Memory (engine/membudget.go; RES-01, RES-02, GO-04): every Page owns a
`dom.Budget` shared by all its documents (`Page.DOMBudget()`; foreground
follows `SetVisible`, closed with the page; the process DOM limit is a
quarter of physical memory, at least 2 GiB). `Page.MemoryWeight() int64`
(any goroutine, lock-free) sums the DOM estimate, decoded images and
fonts and the last measured JS heaps of its documents (webapi
`Window.MemoryUsageEstimate`, refreshed by the loop every second).
`Page.StopOutOfMemory()` (any goroutine) interrupts the page's script,
abandons host work in progress (`dom.Budget.Abandon`, seen by every
`dom.Poller`, also during a render step) and commits the "This page used too much memory" error page at the same
address (`ErrOutOfMemory`), flushing the back/forward cache. The ui's
memory governor (ui/memgovernor.go) calls it for the heaviest background
tab when the live heap nears the soft memory limit or the DOM total
nears its limit; never for an active tab or internal page. webapi's
network budgets also share a browser-wide ceiling (webapi/netbudget.go),
and netload counts bodies being read whole against
`netload.MaxBufferedBodies` (`ErrInsufficientResources`).

Saving pages (engine/savepage.go, savepage_dom.go, mhtmlview.go; formats in `pagesave`):
`Page.SavePage(ctx, SaveOptions{Format})` → `*SavedPage{Data, Files}` for SaveMHTML (one archive),
SaveComplete (HTML + resource files for the `Folder`), SaveHTMLOnly (original source from the HTTP
cache, else the DOM) and SaveText (innerText). The snapshot is the current DOM of the document and
its frames: form values, canvas pixels (PNG data: URL images), declarative shadow roots,
document/shadow adoptedStyleSheets and CSS-in-JS `<style>` sheets (CSSOM text); scripts, `on*`
attributes, `<base>`, refresh/CSP metas, preload links, srcset, passwords and file inputs are dropped.
Resources come from decoded-image memory or are fetched again through the page's fetcher (netload,
HTTP cache, content blocker), capped (1500 resources, 32 MiB each, 256 MiB total, the caller's
context). Opening: a top-level file: .mhtml/.mht (or multipart/related) navigation parses the
archive, the document gets archive sandboxing (opaque origin, no forms, no script realm) and every
fetch of it and its frames is answered from the archive by fetcher.run (archiveOf(ctx)); nothing
goes to the network. Archives served over http(s) are downloads.

GPU WebGL policy (engine/gpupolicy.go, gpuhint.go, settings_gpu.go;
ui/gpuinfobar.go): `webHost.WebGLUseGPU` is true only when the global
setting (`GPUModeOff`, `GPUModeAsk` (default), `GPUModeAll`; prefs extra
section "gpuWebGL", `SetGPUMode`; `BROWSER_GPU=0`/`1` force Off/All,
`GPUEnvOverride`) and, in Ask mode, the top-level site's "Use GPU for 3D
graphics" permission (`GPUPermission`/`SetGPUPermission` per
`profile.SiteKey` in `PermissionPrefs` extra section "gpuPermissions",
private-local: session-only in private windows) allow it; the permission
covers same-site frames only (cross-site frames stay software); internal
pages never. A change rechecks the pages that made WebGL contexts and
reloads those whose decision flips; Off also calls `GPUHelperShutdown`
(embedder-wired to platform/gpu/client). The slow-3D hint: the engine
samples rendering steps where a same-site document has animation frame
callbacks and `WebGLSoftwareLive`; a median interval over 50 ms across a
covered 4 s window calls `Config.OnGPUHint(GPUHint{Site})` (Ask mode, no
stored decision, `GPUHelperAvailable`, load fired, visible, not
TextMode, once per site per session); the GUI shows a dismissible bar
(Allow / Don't ask again for this site / close) and a site-info switch
(`Page.UsesWebGL`); about:settings "3D graphics (GPU)" holds the setting
and the per-site list.

Hardware video policy (engine/hwvpolicy.go, settings_hwvideo.go;
webapi/hwvideo_policy.go; media/support/scope.go; ui/hwvinfobar.go):
hardware/OS video codecs run only for documents the policy allows: the
global setting (`HWVideoOff`, `HWVideoSites` (default), `HWVideoAll`;
prefs extra "hwVideo" with the removed built-in hosts) plus the built-in
host list (`HWVideoBuiltinSites`, suffix match) and the per-site
"Hardware video" permission (`PermissionPrefs` extra
"hwVideoPermissions", per `profile.SiteKey`, private-local). The site is
the decoding/encoding frame's own (not the top's). `BROWSER_HWCODEC`
set: the policy steps aside. The webapi side asks the optional
`webapi.HWVideoPolicy` (`HardwareVideoAllowed`, `HardwareVideoNeeded`)
when a session starts and for every capability answer; a refused site
gets `video.Options.NoPlatform` / `EncoderConfig.NoPlatform` (the hw
wrapper skips every non-Go backend; H.264/HEVC fail with
`video.ErrPlatformNotAllowed`), hardware-independent answers
(`support.*For`, `webcodecs.VideoDecoderSupportedFor`,
`recorder.ParseFor`, the RTCEnv codec probe without H.264/HEVC and
`pc.Env.NoPlatformVideo`). A media element whose H.264 is refused calls
`Config.OnHWVideoPrompt(HWVideoPrompt{Site, TopSite, Codec})` (Sites
mode, no stored decision, platform decoder present, audible or user
activation, once per site per session); the GUI shows it in the slow-3D
bar (kind `barHWVideo`); a change reloads pages whose refused frame may
now use hardware video. Running sessions keep their decoder.

Mobile viewport (engine/viewport.go, viewportmeta.go; webapi/visualviewport.go;
ui/mobileviewport.go): `Config.MobileViewport` (the ui sets it under
`androidenv.Active()` or for a `platform.TouchEventer` window; off = desktop
behaviour) lays the top-level document out in a layout viewport from
`<meta name="viewport">`: 980 CSS px without one, device-width etc. with
one (Blink's parsing, bounded and fuzzed); internal about: pages are always
device-width. The page scale S (fit to the width initially, clamped to the
meta's limits) multiplies the base DPR (`Config.DPR`/`SetZoom`) into the
render dpr; zoomed in, the frame is `layoutW × dpr` wide (at most 4 window
widths) and the visual viewport is a crop of it at a horizontal offset,
applied between the engine's frames and `Config.OnFrame`. `PinchZoom`/
`PinchEnd` (ui touch handling) show the last frame scaled until the page
re-renders at the new scale; `DoubleTapZoom`, `PageScale`. devicePixelRatio,
resolution and screen use the base DPR. `SetDesktopSite` ignores the meta
and gives the page's fetches and navigator the desktop form of its
browser identity. Under the Android shell `netload.DefaultUserAgent` is Firefox
for Android's UA with the product token (netload/mobileua.go; no client hints,
platform "Linux aarch64").

Script-free page fix-ups (engine/jsoff.go, heuristics in html/jsoff.go:
`html.LazyEdits`, `html.DetectShell`): only for documents whose scripts the
user blocks, lazy-image attributes (data-src, data-srcset, data-lazy-src,
data-original, data-bg, ...) are promoted to src/srcset/background-image
when they resolve to http(s) (then fetched through the normal pipeline,
content blocker included; an image with an adjacent `<noscript>` copy is
left alone), and a top-level document that looks empty without scripts
sets `Page.JavaScriptNeeded` (`Config.OnScriptsBlocked` wakes the UI, whose
chrome-drawn bar in ui/jsinfobar.go offers to allow scripts through the
JavaScript button's tier API; nothing is ever added to the page). Both are
switches in about:settings (extra prefs section "jsOffFixups").

Cross-origin isolation (engine/coi.go, internal/coi): each docState
gets its COEP (and, top level, COOP) at creation (`p.coiNext`, like
`cspNext`), crossOriginIsolated = top-level secure context with COOP
same-origin + COEP require-corp/credentialless AND the
Permissions-Policy feature `cross-origin-isolated` (permpolicy.go); the
fetcher CORP-checks every no-cors response and strips credentials under
credentialless (`coiGateRequest`/`coiGateResponse` in fetcher.run);
commitFrame refuses frames without a compatible COEP or CORP under a
COEP parent; relCommit matches same-origin-plus-COEP;
`bcRef.CrossOriginIsolated()` (optional RemoteWindow extension) reports a
related context's isolation. engine/SECURITY.md "Cross-origin isolation".

window.open (engine/popup.go, webapi/winproxy.go): `Config.OnNewTab`
gets `NewTabRequest.Popup` (the new context) and the UI starts the tab
with `Page.NavigateNewTab(r)` (`NewTabRequest.ReferrerPolicy`: the link's
referrerpolicy / rel=noreferrer or the opener document's policy); the opener and the popup then see each
other only through cross-origin `webapi.RemoteWindow` proxies (postMessage
tasks, goroutine-safe snapshots). `Config.OnScriptClose` /
`OnScriptFocus` ask the UI to close or show a script-opened tab.

Internal pages (about:history, about:bookmarks, about:settings,
about:downloads, about:version, about:blocked, about:credits,
about:inspect, about:passkeys, about:welcome; files add themselves to
`channelPages` from `init`) act through the **internal page channel**
(engine/internalchannel.go), never through URLs: a submission of one of
the page's own forms (POST, or carrying an `op`/`do` entry, action = the
same page) or a trusted `change` in a `data-apply="change"` form runs the
page builder (`channelPages`: `func(p *Page, q url.Values, ic *ipCtx)
string`, `ic.Action` set) with the form values plus the URL's view
parameters (`viewKeys`), then morphs the live DOM to the new markup in
place (elements kept, keyed by id; no navigation, no history entry, no
token). Results are `#toast` elements, confirmations modal `.dlg` dialogs
(`data-cancel`: Escape; `data-guard`: 500 ms input protection).
Submissions need user activation. about:settings sections
(`RegisterSettingsSection`, any package) use `{{.C.Hidden}}` in forms
with `action="about:settings"`; forms with `data-apply="change"` apply
per control and have no Save button. The page is laid out in fixed
sidebar groups (`SettingsGroup*` constants, engine/settings_groups.go;
the section's Order sorts within its group), has a search box that
filters rows live (`?search=`, settings_search.go, settings_filter.go),
rebuilds itself in place when preferences or a section's `Live` value
change elsewhere, and is responsive down to 600 px; the markup
conventions sections follow are in engine/TODO.md "about:settings:
adding a section". about:passwords/about:addresses
still use token POSTs and adopt the channel by registering in
`channelPages` (engine/SECURITY.md). about:passkeys (engine/internalpages_passkeys.go:
list, search, rename, delete, show passkeys a site hid) is a channel page
from the start.

`about:credits` (engine/credits.go) renders the third-party notices:
THIRD_PARTY_NOTICES.md at the repository root is canonical and
`go generate ./engine` copies it to engine/credits_notices.md (go:embed);
tests check the copy and fail when a non-test Go file gains a
"Ported from"/"a port of"/"Copyright"/SPDX header that is not listed in
engine/credits_test.go `knownThirdParty`. Linked from about:version and
about:settings → About.

The console for people, `about:inspect?tab=<id>` (engine/inspectpage.go),
is a channel page over the MCP recorder: `Config.Inspect`
(`InspectHost`, set by ui/inspect.go) resolves the tab id to an
`InspectTarget` (agent/inspect.go: `Recorder.Inspect`); snapshots of the
inspected page, element data and evaluations (`Page.AgentEval`) run on
that page's loop and come back as tasks; a ticker refreshes the page in
place when its signature changes. `Page.ContextInspect` gives the
element ref of a context menu's target. ui/inspect.go owns the per-tab
recorder (shared with agent_ctl.go), F12 / Ctrl+Shift+I and the
"Inspect" menu entry.

First run (engine/welcomepage.go, engine/firstrun.go, ui/firstrun.go):
`about:welcome` is a channel page offering three postures
(`engine.ApplyPosture`, `engine.CurrentPosture`). Strict, the default:
third-party cookies blocked, GPC, HTTPS-Only, "secure DNS only"
(Cloudflare; the doh prefs section). Balanced: the default privacy
settings of profile/privacy.go, blocker on, secure DNS off. Chrome-like
(`PostureChromeLike`, which replaced "Compatible"): like a default
Chrome, blocker off, third-party cookies allowed, no GPC, HTTPS-Only and
secure DNS as Balanced. Every posture turns the recommended threat lists
on (`contentblock.WithThreatLists`); they don't count in detection.
No posture id is stored: `CurrentPosture` reads it from the settings. No posture touches JavaScript (on by default; its
global tier is changed only in about:settings). It also tours the JavaScript
button and pin, the shield, the theme button, the assistant (off until
configured) and bookmark/password import. The GUI opens it once per
on-disk profile when `ui.Config.FirstRun` is set (cmd/browser, unless
`-no-first-run` or `-private`; never MCP, headless, -dump, tools or
tests); `engine.FirstRunBegin` marks it (prefs extra section
`firstRun`) and applies Strict to a new profile (no history, bookmarks
or JavaScript choice) before the page shows. Text mode shows
`engine.FirstRunTextHint` on the status line instead. The menu's
"Welcome and tour" reopens it.

### Toolbar layout and customisation (ui/toolbar_layout.go, ui/toolbar_custom.go)
`toolbarLayout()` is the only place that positions the toolbar: back/forward/reload, the
address bar, then the page actions (star, shield, JS button, pin), an 8 px gap, and the
browser buttons (Private label, theme, assistant, downloads, menu). Every icon button is a
30x30 target in a 32 px slot, edges snapped to device pixels. The per-button rect functions
(`starRect`, `shieldRect`, `jsButtonRect`, `assistButtonRect`, `downloadsButtonRect`,
`menuButtonRect`, `privateLabelRect`, `addressRect`) delegate to it and return an empty rect
for a button that is not in the toolbar; popups that anchor on a button use
`toolbarAnchor(name)` (the menu button while the button is absent). Optional buttons (star,
shield, pin, theme, assistant, downloads) can be hidden: the toolbar's right-click menu
(`popupToolbar`) or about:settings → Appearance → Toolbar, stored in the regular profile's
prefs extra section `toolbar` (`{"hidden":[…]}`), followed live by every window. When the
address bar would be narrower than `tbMinAddrW` (40% of the window, 200..480 px), visible
optional buttons collapse into the top of the ☰ menu in the order theme, assistant, shield,
star, downloads. The JS button, its pin, the Private label and the menu never collapse.
Tooltips with shortcuts for the non-JS buttons appear after 450 ms (`toolbarTipReady`, drawn
by paintJSOverlay).

### Private windows (ui/windows.go, ui/private.go, ui/alwaysprivate.go)
Ctrl+Shift+N (⇧⌘N), ☰ → New private window, "Open link in private window" and `-private` open
private windows: the run's one in-memory profile (`profile.OpenPrivate` with a copy of the regular
settings, its own loader, cookie jar, HSTS, cache, storage, history and download list), the private
theme, the Private label in the toolbar and the private new tab page; the last private window
closing drops all of it. A private window of a regular run is linked to the regular profile
(`Profile.LinkRegular`, profile/privatelink.go), as Firefox's are: it uses the regular bookmarks
and password vault (fill, and saving when the user chooses it), and its settings are the regular
profile's. Its about:settings is the regular profile's page (engine/settings_private.go, with a
note saying so): every global setting changed there (appearance, privacy, search, JavaScript
tier, content blocking, downloads, feature sections) is saved in the regular profile, and the
private profile copies each change of the regular prefs (typed prefs, site settings, extra
sections) so private windows follow it at once. Per-site state created by browsing in a private
window (site information choices, permissions granted there, the permission, storage-access and
muted-site sections: `privateLocalSections`) stays in the private profile, is never copied either
way and is not listed. Chrome controls that change a global setting (theme, Force dark and
Ctrl+Shift+D, bookmarks bar, side tabs, toolbar, spelling, print options, cookie-banner lists,
caret browsing) write the regular profile through `Browser.mainPrefs` from a private window too;
per-site choices (site information, JavaScript pins, per-site zoom, permissions) stay private. "Clear browsing data" from a private window clears the regular profile, as
Firefox's does, and the same kinds of data of the private session; the row and the dialog say so
(the regular download list is lent through `engine.Config.RegularDownloads`, ui `lendDownloads`).
A `-private` run has no regular profile: its settings stay its own, in memory. Containers, the
session file, MCP agents and (unless "Allow in private windows") the assistant never see private
windows.
"Always open private windows" (about:settings → Privacy and security → Private browsing,
`profile.Prefs.AlwaysPrivate`, off by default, always read from and saved to the regular profile,
also from a private window's settings page): the first window of a run is a private window
(`startAlwaysPrivate`; a run started by a link from another application too), Ctrl+N, the menu
and "Open link in new window" open private windows, and ☰ → New regular window opens the regular
profile. Changes apply from the next window or start. cmd/browser: a GUI launch on a profile
held by a running instance hands its URL over through `instance.sock` in the profile dir (AF_UNIX,
0600, one strict bounded JSON line; cmd/browser/instance.go → ui.OpenExternal) and exits; a
holder that does not answer is waited for (`profile.Options.LockWait`, 5 s, 10 s on Android), then the GUI falls back
to a private profile and its first window shows the profile-in-use bar (ui/profilelocked.go: "Try
again" takes the profile through Config.RetryProfile, Run returns ui.ErrReopenProfile and
cmd/browser runs again on it; "Continue in a temporary session") and text mode asks (retry, temporary private session, quit);
the one-shot modes (-headless, -o, -dump-dom, -print-to-pdf, -save-page, -dump) and -mcp use
`-profile DIR` fully (lock, load, save, close; cmd/browser/profilerun.go) and fail on a locked
profile; SIGINT/SIGTERM/SIGHUP close the windows (ui.QuitAll, as Ctrl+Q) then the profile (10 s
bound) before exiting; engine Page.Close fires visibilitychange, pagehide and unload (bounded,
engine/closeunload.go); headed MCP runs
ignore the setting. Profile stores never save over a file they could not load: a corrupt one is
kept aside first (`FILE.corrupt-<time>`, profile keepAside, kv.SetAside), an unreadable one is
not written in that run.

### Vertical tabs (ui/vtabs.go, ui/vtabs_paint.go, ui/vtabs_settings.go)
An optional tab list left of the page replaces the tab strip (tab strip / tab context menu
"Show tabs on the side", about:settings → Appearance → Tabs; prefs extra section
`verticalTabs` `{"on","width","collapsed"}`, followed live by every window). **Page origin
contract:** the page frame no longer always starts at x = 0: `Browser.pageOrigin()` (device
px) is the window position of page coordinate (0, 0) and `pageX()` its x (the sidebar's
reserved width, 0 when off). Every conversion between window and page coordinates (input
sent to the page, page repaints, overlays restoring what is under them with
`paintPageRect(r.Sub(pageOrigin()))`, IME caret, accessibility origin, element picker) goes
through it; `paintPageRect` accepts rectangles reaching into the sidebar and re-blits it.
The sidebar is painted into its own image whenever `dirtyCh` (or its own state) changes and
blitted after the page, like the assistant panel. The collapsed (icons-only) list expands over
the page on hover without resizing it. While on, the top row shows a sidebar button, the
window title and tab search; the tab strip's focus items (`tab%d`, `newtab`, plus
`tabgroup%d` headers) walk the list with Up/Down.

### Reader view (reader, engine/reader.go, ui/reader.go)
```go
func reader.Probe(doc *dom.Document, hidden func(*dom.Node) bool) bool        // cheap "looks like an article"
func reader.Extract(doc *dom.Document, o reader.Options) (*reader.Article, error) // ErrNoArticle, ErrTooComplex; doc is only read
func (a *Article) Page(o PageOptions) string; Markdown(maxBytes int) string; Text(maxBytes int) string
func (p *Page) ReaderState() ReaderState      // {Available, Active}; Config.OnReader reports changes
func (p *Page) ToggleReader(); SetReader(on bool)
func (d *Doc) ReaderArticle() (*reader.Article, error)   // inside Do: the shown article, or one extracted from the live DOM
```
The top document is probed after DOMContentLoaded, load and once more
2.5 s later. Entering the reader view extracts from the live DOM (computed
display: none counts as hidden) and commits a new session history entry
for the same URL whose document is the reader page, with no script window
(like the PDF viewer); its toolbar (`data-rdr` buttons) is handled by the
engine on trusted clicks only, settings live in the prefs extra section
`reader`. Leaving goes back to the previous entry (back/forward cache) or
replaces the entry with a fresh load. A traversal or reload to a reader
entry re-extracts from the response HTML (no scripts) and falls back to
the normal page when there is no article. Printing prints the current
document, so the reader view prints when shown. Reused by `browser -dump
-reader [-markdown]`, text mode (`v`), the MCP tool `browser_read_article`
and the assistant's "Ask about this page" (article Markdown first, page
text otherwise).

### Printing (layout/paged.go, engine/print.go, engine/printjob.go)
```go
// layout: block fragmentation of a fresh print-media layout into pages (moves boxes in place)
func (t *Tree) Paginate(o PageOptions) *Pagination    // PageOptions{PageHeight func(i int) float64, Backgrounds bool}
type Pagination struct{ Pages []Page /* Top, H, Blank */; ... }  // page i = tree range [Top, Top+H)
func (t *Tree) PaintPage(c *gfx.Canvas, pg *Pagination, i int, w float64)  // page area at the origin; fixed boxes and repeated thead/tfoot per page
// engine: print sessions and output (the UI's print preview drives them)
func (p *Page) BeginPrint(); EndPrint()                // beforeprint / afterprint
func (p *Page) PrintPreview(ctx, s PrintSettings, scale float64, maxPages int) ([]*image.RGBA, PrintInfo, error)
func (p *Page) PrintToPDF(ctx, s PrintSettings) ([]byte, PrintInfo, error)   // gfx/pdf vector output, links, named destinations
// a session is bound to its document; s.PreviewJob = PrintInfo.PreviewJob of a preview prints that laid-out job
// (what was previewed), ErrPrintPreviewStale / ErrPrintDocumentChanged otherwise
// Config.OnPrint: window.print() asks the UI to open its dialog (webapi.PrintHost; non-blocking, throttled)
```
Printing switches the document's media to print (`docState.printMedia`:
@media print, @page rules, matchMedia('print') change events), lays out a
fresh tree at the page area's width (Chromium's shrink-to-fit up to 1.5x
for wider content), paginates it, paints the selected pages (headers and
footers as Chromium draws them), then restores screen media and drops the
screen tree. Paginate inserts struts so no line box or monolithic box
straddles a page boundary; forced breaks, break-inside/before/after:
avoid, orphans/widows, left/right breaks (blank pages), repeated table
headers/footers and per-page position: fixed are honored; backgrounds are
omitted unless requested or print-color-adjust: exact.

Destinations (ui/print*.go): Save as PDF asks where to save with the
browser's save dialog (ui/printsave.go). Printers come from
`printerSources` queried concurrently while the preview opens, each list
shown as soon as it answers, duplicates dropped by ID or device UUID:
CUPS queues (ui/printipp.go, Linux and macOS), driverless network
printers found by DNS-SD (ui/printnet.go, internal/dnssd; PDF, else PWG
Raster), and Windows spooler printers (ui/printwin_windows.go,
internal/winprint). A destination's capabilities drive the dialog: its
paper list, copies/collate, two-sided with flip edge, colour, and under
"More settings" pages per sheet, quality and paper source
(ui/printdests.go).

### Translations (internal/i18n)

Only the UI is translated: what Ombrine itself shows (chrome, menus,
about: pages, error and interstitial pages, the text mode, platform menus,
notifications). Page content, Accept-Language and navigator.languages
(netload, `-lang`), docs, logs, the console, developer-facing errors, MCP
and the assistant's system prompt stay as they are. Languages: English
(source); French and Spanish (reviewed; must be complete); German,
Italian, Brazilian Portuguese, Russian, Japanese, Korean and Simplified
Chinese (machine translated, `Lang.MachineTranslated`; a missing entry
shows English and the test only counts them). The settings list each
language by its own name, then its English name ("Français (French)");
and the `qps` pseudo-locale (accented English about 40% longer,
bracketed) for finding untranslated or clipped text.

**Adding a string.** Write `i18n.T("area.key", "English text", "name",
value)` where the text is shown. The ID and the English source are string
literals (the tests find them by scanning the source); the area is the Go
file's base name, or `settings.<section>` for about:settings. Placeholders
have names (`{name}`), so a translation can reorder them; plurals and
selects use the ICU subset `{n, plural, =0 {…} one {# tab} other {#
tabs}}` and `{k, select, a {…} other {…}}`. Pass numbers, `i18n.Bytes`,
`i18n.Percent`, `i18n.Date`/`Time`/`DateTime` as arguments and they are
formatted for the language (`1 234,5`, `1,5 Mo`, `50 %`); `i18n.Raw` keeps
a number as typed. In html/template pages, add `.Funcs(i18n.Funcs())`
before `Parse` and write `{{T "id" "English" "n" .N}}` and `<html
lang="{{Lang}}">`; the result is escaped, so messages are plain text and
markup stays in the template. T translates when called: never call it in
package-level variables or `init` (they run before the language is set);
store an `i18n.M(id, src)` instead and call its `String` method when it
is shown (`SettingsSection.TitleMsg` does this). Then add the ID to
`internal/i18n/locales/fr/<file>.json` and `es/<file>.json`, one entry per
line: `"area.key": {"en": "English text", "fr": "Texte français"}`. The
`"en"` value records which source the translation was made from: when the
Go source changes, the translation is stale and English is shown until the
catalog is updated.

**Tests.** `go test ./internal/i18n` checks that every message in the
source has a current fr and es translation (and reports what each
machine-translated language lacks), with the same placeholders and the
plural branches each language uses (ru one/few/many/other, CJK other
only), that IDs are unique with one source each, and that no
catalog entry is unused. TestUntranslatedLiterals lists English-looking
literals left in ui, tui and engine's page files against
`testdata/untranslated.txt`: a file listed at 0 must stay translated; mark
a literal that is not UI text with `// i18n:ignore`, and regenerate the
list with `-update` after converting a file. engine/i18n_layout_test.go
and ui/i18n_layout_test.go check that about:settings, an error page and
the fixed-width chrome popups fit in French and Spanish at 1280 px and at
phone width (screenshots with `I18N_SHOT_DIR` / `UI_SHOT_DIR`).

**Language choice.** cmd/browser (uilang.go) records the OS's UI languages
(`platform.PreferredLanguages`: macOS preferred languages and the Android
LocaleList; else `netload.OSLanguages`: the Windows UI language, or
LANGUAGE/LC_ALL/LC_MESSAGES/LANG) and applies `-ui-lang`, else the
profile's `uiLanguage` prefs section (about:settings › Appearance ›
Language, engine/settings_language.go), else the first supported OS
language, else English. Headless runs, `-dump` and `-mcp` stay English
unless `-ui-lang` is given. The setting applies at once
(`i18n.SetLanguage`): the chrome repaints and internal pages rebuild;
strings built earlier follow after a restart.

**Adding a language.** Add a `Lang` constant, its `NativeName`, its plural
rule (plural.go, from CLDR) and number symbols, months and weekdays
(number.go), `ParseLang` and `SettingOf`, the option in
engine/settings_language.go, a `locales/<lang>/` directory with every
catalog file (machine-translated catalogs are merged by validating each
entry's English, placeholders and plural branches), a GLOSSARY-<lang>.md,
and android/shell/res/values-<lang>/strings.xml for the Android shell's
own strings (TestAndroidStrings checks them).

