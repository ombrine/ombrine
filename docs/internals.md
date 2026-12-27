# Reading the Ombrine code: a guide for developers

This guide helps you find your way around the source. It tells you where to
start reading for each part of the browser, how to follow a page load
through the code, which tools help you debug, and how the tests run on an
ordinary machine.

Read these next to it:

- [ARCHITECTURE.md](../ARCHITECTURE.md): the package map, the contracts
  between packages and the threading model. It is the reference; this
  guide is the tour.
- [testing.md](testing.md): how to run the test suites, the oracle and
  the fuzzers.
- [building.md](building.md): toolchain, build tags and cross-builds.
- [engine/SECURITY.md](../engine/SECURITY.md): the security policy for
  each web feature.

Every package has a package comment. `go doc browser/<package>` prints it,
and it names the main entry points, so it is a good first step before
opening any file.

## Start here: one directory per subsystem

| You want to understand | Start with | Then read |
|---|---|---|
| Start-up and flags | `cmd/browser/main.go` | `cmd/browser/text.go` (text mode), `cmd/browser/mcp.go` (agents) |
| The window chrome | `ui/doc.go`, `ui/browser.go` | `ui/toolbar_layout.go`, `ui/tabstrip.go`, `ui/windows.go` |
| A page and its event loop | `engine/page.go` (`Page`, `Config`, `loop`) | `engine/nav.go`, `engine/render.go` |
| Networking | `netload/netload.go` (`Loader`, `Request`) | `netload/pools.go`, `netload/cache.go`, `doh/`, `contentblock/` |
| HTML parsing | `html/parser.go` (`NewParser`, `ParseOptions`) | `engine/streamparse.go` (how the engine feeds it) |
| The DOM | `dom/node.go`, `dom/document.go` | `dom/mutation.go`, `dom/events.go`, `dom/shadow.go` |
| CSS and style | `css/` (parser, `Engine`, `ComputedStyle`) | `style/style.go` (`Resolver`), `style/invalidate.go` |
| Layout | `layout/layout.go` | `layout/fc` and `layout/{flex,grid,table}`, `layout/incremental.go` |
| Painting and compositing | `engine/render.go` | `engine/tiles.go`, `engine/compositor.go`, `gfx/canvas.go` |
| Fonts and text | `gfx/text/fontdb.go`, `gfx/text/shape.go` | `gfx/text/ot`, `gfx/text/segment` |
| JavaScript | `js/doc.go`, `js/runtime.go` | `js/syntax`, `js/compiler.go`, `js/bytecode.go` |
| Web APIs | `webapi/host.go` (`Host`), `webapi/window.go` | the file named after the API (`webapi/fetch*.go`, `webapi/webaudio.go`, ...) |
| Platform backends | `platform/platform.go` | `platform/x11`, `platform/wayland`, `platform/windows`, `platform/darwin` |
| Profile and settings | `profile/profile.go`, `profile/prefs.go` | `engine/settings*.go` (about:settings) |
| Media | `media/README.md` | `media/pipeline`, `engine/media.go`, `webapi/media.go` |
| WebRTC | `rtc/pc` | `webapi/rtc*.go`, `engine/rtc.go`, `internal/rtctest` |
| PDF viewer and printing | `engine/pdfview.go`, `engine/print.go` | `pdfread`, `pdfrender`, `layout/paged.go`, `gfx/pdf` |

## Follow a page load through the code

The overview in [ARCHITECTURE.md](../ARCHITECTURE.md#overview-how-a-page-gets-to-the-screen)
has the diagram. Here is the same path as a reading list, in the order the
code runs:

1. `cmd/browser/main.go`: flags, profile, then `ui.Run` inside
   `platform.RunMain` (macOS needs the main thread).
2. `ui/browser.go`: the window opens and the first tab creates an
   `engine.Page` with `engine.NewPage(cfg)` (`engine/page.go`). The `Config`
   carries the loader, fonts and callbacks such as `OnFrame` and `OnTitle`.
3. `engine/page.go`: `Page.Navigate` posts a task; `Page.loop` is the
   goroutine that runs every task of the page.
4. `engine/nav.go`: `navigate` checks the URL, fetches it through
   `netload` (`Loader.FetchStream`) and `commit` creates the new document.
5. `engine/streamparse.go`: the body is decoded and fed to `html.NewParser`
   as it arrives. `engine/scripts.go` runs scripts when the parser reaches
   them, through `webapi.Window`.
6. `engine/fetch.go`, `engine/images.go`, `engine/styles.go`: subresources
   (CSS, images, fonts, scripts) load in parallel and come back as tasks.
7. `engine/render.go` (`renderStep`): style is settled (`style.Resolver`),
   layout runs (`layout.Layout`, or `layout.Relayout` when only part of the
   page changed), and the visible bands are painted.
8. `engine/tiles.go` and `engine/compositor.go`: bands are rasterized in
   parallel, composited at the scroll offset, and handed to
   `Config.OnFrame`. The ui copies the changed rectangle and the platform
   window presents it.

To watch it happen, run a page headless and look at what comes out:

```sh
go run ./cmd/browser -headless -o page.png https://example.com/
go run ./cmd/browser -headless -dump-dom https://example.com/ > dom.html
```

For timings per phase, `cmd/perfbench` records engine spans through
`engine.Config.Tracer` and CPU profiles (see `internal/perfbench/doc.go`).

## Performance work and package TODOs

Open performance and memory work lives in each package's `TODO.md` alongside
its profiling notes and invariants — start with `js/TODO.md`,
`js/regexp/TODO.md`, `css/TODO.md` (which also covers `style/`),
`layout/TODO.md`, `gfx/TODO.md`, `engine/TODO.md`, `imagecodec/TODO.md`,
`dom/TODO.md`, `netload/TODO.md`, and `webapi/TODO.md`. Each has an
"Ideas from other engines" section merging pure-Go, no-JIT techniques
studied from independent browsers and JS engines.

Because Ombrine runs on Go's precise garbage collector with no JIT and no
C libraries in the browser process, the highest-leverage levers differ from
C++/Rust engines: cutting Go GC pointer-scan density and allocations
(compact values and structs, `noscan` numeric and glyph slices, weak shape
transitions, deferred viewport image decoding), improving interpreter
inline caches and watchpoints, caching style/layout/clip/shadow work, and
coarse-grained goroutine parallelism. Techniques that do not fit our rules
or runtime — JIT compilers, assembly interpreters, hiding Go pointers in
8-byte NaN-boxed integers, custom moving GCs, in-process GPU rendering
drivers, and TrueType bytecode hinting — are intentionally left out.

## Debugging

### In the browser

- **about:inspect**: press F12 or Ctrl+Shift+I (⌘⌥I on macOS), or choose
  "Inspect" in a page's context menu. It shows the element tree, element
  details and a console where you can evaluate JavaScript in the page. It
  works over the same recorder as the MCP server (`agent/inspect.go`,
  `engine/inspectpage.go`).
- **about:version**: the exact build (version, commit, Go version, build
  tags), useful in bug reports.
- **about:blocked**: the current tab's request log, with the rule and
  filter list that decided each request.

### Command-line output modes

The `browser` binary can render a page without a window and print what it
sees. These modes are the quickest way to check a parser, layout or text
change. Run `browser -help` for the full list.

| Command | What you get |
|---|---|
| `browser -headless -o out.png URL` | A screenshot (`-w`, `-h`, `-dpr`, `-full` for the whole page, `-wait` for extra time) |
| `browser -headless -dump-dom URL` | The serialized DOM after load |
| `browser -dump URL` | The page as text with a numbered link list, like `lynx -dump` (`-cols`, `-nonumbers`, `-dump-wait`) |
| `browser -dump -format json URL` | Text, links and form controls as JSON; `-format html`, `mhtml` or `pdf` print those formats instead |
| `browser -dump -reader [-markdown] URL` | The article as reader view extracts it |
| `browser -headless -print-to-pdf out.pdf URL` | The print output (`-pdf-background`, `-no-pdf-header-footer`) |
| `browser -headless -save-page out.mhtml URL` | "Save page as": `.mhtml`, `.html` (with a `_files` folder) or `.txt` |
| `browser -text URL` | The terminal browser; `-console-log FILE` keeps the pages' console errors |
| `browser -mcp` | The MCP server for agents on stdin/stdout ([docs/mcp.md](mcp.md)) |

Useful with all of them: `-js=false` (no scripts), `-block=false` (no
content blocker in `-dump` and `-text`), `-q` (no console messages),
`-private` (nothing written to disk) and `-profile DIR` (a scratch
profile).

### Environment variables

The browser reads a few `BROWSER_*` variables at run time. They are meant
for debugging and test setups, not for everyday use.

**Windows and input**

| Variable | Effect |
|---|---|
| `BROWSER_PLATFORM` | `x11` or `wayland`: force a backend on Linux and BSD (default: Wayland when `$WAYLAND_DISPLAY` works, else X11) |
| `BROWSER_SCALE` | A number: overrides the monitor's scale factor (X11 and Windows) |
| `BROWSER_USE_XINPUT2` | `1`: smooth scrolling through XInput2 on X11 (needs XInput 2.1; default: wheel clicks only) |
| `BROWSER_X11_NOSHM` | Any value: never use MIT-SHM (pixels go through the X11 socket) |
| `BROWSER_X11_QUIET`, `BROWSER_WAYLAND_QUIET` | Any value: silence the backend's protocol error log |
| `BROWSER_WAYLAND_DEBUG` | Any value: log every Wayland event |
| `BROWSER_X11_CAPTURE_DEBUG` | Any value: log the X11 screen capture connection's errors |
| `BROWSER_XCURSOR` | `0`: use the core X11 cursor glyphs instead of themed cursors |
| `BROWSER_WIN_KEEP_CONSOLE` | `1`: on Windows, keep the console window the browser was started from |
| `BROWSER_DARWIN_DEBUG_IME` | Any value: trace the macOS input method calls on stderr |

**Appearance and accessibility**

| Variable | Effect |
|---|---|
| `BROWSER_COLOR_SCHEME` | `light` or `dark`: override the system color scheme |
| `BROWSER_CONTRAST` | `more`, `less`, `custom` or `no-preference`: override the contrast preference |
| `BROWSER_REDUCED_MOTION`, `BROWSER_REDUCED_TRANSPARENCY`, `BROWSER_FORCED_COLORS` | `1`/`0` (also `true`/`false`, `on`/`off`): override these system preferences |
| `BROWSER_NO_A11Y` | Any value: do not start the accessibility bridge |
| `BROWSER_A11Y_DEBUG` | Any value: print why the accessibility bridge did not start |
| `BROWSER_DARWIN_AX_WEBAREA` | `0`: on macOS, do not expose the page as an AXWebArea |

**System services and video**

| Variable | Effect |
|---|---|
| `BROWSER_KEYRING` | `none`: do not use the OS keyring for the password vault |
| `BROWSER_NOTIFY` | `none`: never use desktop notifications (the browser's own toast is shown) |
| `BROWSER_HWCODEC` | `off`, `hardware` or `software`: limit video codecs to none of the OS codecs, hardware only, or OS software only; when set, the per-site hardware video policy (engine/hwvpolicy.go) steps aside |
| `BROWSER_GPU` | `0` or `1`: never use the GPU for WebGL, or allow it on every site, overriding the per-site GPU policy |
| `BROWSER_MEDIA_HELPER` | `0`: unsafe developer switch to run hardware/OS video codecs in the browser process instead of the media helper |
| `BROWSER_PREFER_HW_CODECS` | `0`: stop preferring codecs the hardware can decode when a site offers a choice |
| `BROWSER_VAAPI` | `0`: do not use VA-API on Linux |
| `BROWSER_VAAPI_DEVICE` | A path such as `/dev/dri/renderD129`: the VA-API render node to use |
| `BROWSER_MF_DEBUG` | Any value: log Media Foundation format negotiation on Windows |
| `BROWSER_MF_NO_DXVA` | Any value: Media Foundation decoders without GPU acceleration |
| `BROWSER_MEDIA_HELPER_DXVA` | `0`: no GPU (DXVA) decoding in the Windows media helper; it then runs only the software decoders, without desktop access and with every mitigation (see docs/security-model.md) |

**Go runtime.** `GOGC`, `GOMEMLIMIT` and `GOMAXPROCS` work as usual and
replace the browser's own garbage collector policy (`internal/gctune`).

**Developer tools.** `BROWSER_WPT` is the default web-platform-tests
checkout of `cmd/wpt`, `BROWSER_WEBGL_CTS` the WebGL conformance checkout
of `cmd/webglcts`. `BROWSER_ORACLE_FIREFOX` is set by the oracle on the
Firefox processes it starts, to find them again; you never set it.

**Test-only variables (`BROWSERGO_*`).** The browser itself reads none of
them. Tests use them to opt in to checks that need something outside the
repository: the internet, real devices, large corpora or another browser.
Without them, those tests skip.

| Variable | Used by |
|---|---|
| `BROWSERGO_CHROMIUM` | `rtc/ice`: path of a Chromium binary for the ICE interop test |
| `BROWSERGO_DOH_LIVE` | `doh`: `1` runs the tests against real DNS-over-HTTPS providers |
| `BROWSERGO_ASSISTANT_LIVE` | `assistant`: tests against real model APIs |
| `BROWSERGO_EXTRA_CA_URL`, `BROWSERGO_EXTRA_CA_FILE` | `netload`: fetch a server signed by a private CA, trusting that CA |
| `BROWSERGO_FLOOD` | `webapi`: `1` runs the full 512 MiB network budget test |
| `BROWSERGO_VIDEO_PERF` | `engine`: `1` reports video playback frame rates |
| `BROWSERGO_RESTORE_COST` | `ui`: measures what a session restore costs |
| `BROWSERGO_MEDIA_DIR`, `BROWSERGO_MEDIA_STREAM` | `media/pipeline`: play every file of a folder, optionally streamed in chunks |
| `BROWSERGO_AUDIO_VECTORS` | `media/codec/audio/opus`: folder of Opus test vectors |
| `BROWSERGO_JVT_DIR`, `BROWSERGO_JVT_ONLY`, `BROWSERGO_JVT_MATCH`, `BROWSERGO_JVT_PAIR_FIELDS` | `platform/vaapi`, `media/codec/video/hw/hwtest`: H.264 conformance streams |
| `BROWSERGO_HW_ENC_SIZE` | `media/codec/video/hw/hwtest`: frame size of the encode round trip |
| `BROWSERGO_PULSE_REAL`, `BROWSERGO_PULSE_REAL_RESTART`, `BROWSERGO_PULSE_REAL_TONE`, `BROWSERGO_PULSE_RECORD_SOURCE`, `BROWSERGO_PULSE_RECORD_SOURCE2` | `platform/pulse`: tests against a running PulseAudio or PipeWire server |
| `BROWSERGO_CAPTURE_GUI`, `BROWSERGO_CAPTURE_LONG`, `BROWSERGO_CAPTURE_CONSENT`, `BROWSERGO_CAPTURE_NOCAMERA`, `BROWSERGO_CAPTURE_ENABLE`, `BROWSERGO_CAPTURE_DISABLE` | `platform/windows`: capture tests on a real Windows desktop, some driven by an operator |
| `BROWSERGO_AGENT_SHOTS`, `BROWSERGO_PAGES_SHOT`, `BROWSERGO_FIND_PNG` | `ui`, `engine`: save screenshots to a folder for review |
| `BROWSERGO_H264_TRACE`, `BROWSERGO_H264_TRACE_FROM` | `media/codec/video/h264syntax`: print how a file's H.264 syntax is read |
| `BROWSERGO_H264_REWRITE_IN`, `BROWSERGO_H264_REWRITE_OUT`, `BROWSERGO_H264_PCM_OUT` | `media/codec/video/h264`: write what a decoder backend would receive |
| `BROWSERGO_H264SYNTAX_UPDATE` | `media/codec/video/h264syntax`: rewrite the expected test output |
| `BROWSERGO_CONF_DUMP`, `BROWSERGO_MF_DUMP`, `BROWSERGO_MF_MAXNAL`, `BROWSERGO_VAAPI_DUMP`, `BROWSERGO_VAAPI_DUMP_TL0` | hardware codec tests: dump decoded frames or encoder output |

Many other tests read their own variables (corpus folders, seeds, debug
dumps). `grep -rn 'os.Getenv' --include=*_test.go` lists them, and each
one is described where it is read.

## Tests without any special setup

`go test ./...` runs on a plain Linux, Windows or macOS machine with only
the Go toolchain. Nothing in the default run needs a display, a sound
card, a camera, the internet or another browser:

- **Windows** come from `platform/headless`, an in-memory window. The ui
  tests drive whole browser windows through it.
- **Network** tests start servers on loopback (`net/http/httptest`) or use
  in-memory transports. WebRTC runs over a virtual network with simulated
  delay, loss and NATs (`internal/rtctest/vnet`) and an in-process
  STUN/TURN server (`internal/rtctest/turnd`).
- **Devices** are fakes: synthetic camera, microphone and screen
  (`internal/rtctest/fake`, `media/mstream`), silent or recording audio
  streams, a fake hardware codec (`media/codec/video/hw/hwtest`), a fake
  IPP printer (`internal/ipp/ipptest`) and an in-process D-Bus
  (`platform/internal/dbus/dbustest`).
- **Web APIs** are tested against `webapi/webapitest`, a real DOM, style
  resolver and layout with a virtual clock and a task queue the test
  drains.
- **Fonts**: the Go fonts embedded in `gfx/text` are always there, so
  text renders even on a machine with no fonts installed.

Tests that need more skip with a message saying what is missing: a
Chromium for the oracle (`cmd/oracle`) and the interop tests, a checkout of
test262, web-platform-tests or the WebGL conformance suite, codec vectors,
real devices, or one of the `BROWSERGO_*` variables above. `go test
-short ./...` also skips the slow tests. [testing.md](testing.md) covers
the larger suites and how to run them.
