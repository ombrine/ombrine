# engine — security policy

This file documents the security rules the engine enforces. Each topic
has its own `##` section; add new topics as new sections at the end.

## URL scheme policy (navigations and subresources)

Implemented in `engine/policy.go` (`navigationAllowed`,
`subresourceAllowed`, `openTab`); tests in `engine/policy_test.go`.
`netload` adds its own `file:` check (`Loader.FilePolicy`, default: only
browser-initiated or `file:`-initiated requests) as a second layer.

**Browser-initiated** loads have no initiator document: address bar
(`Page.Navigate`), command line, history traversal and reload. They may
load any supported scheme, including `file:`, `data:`, `view-source:` and
internal pages.

**Page-initiated** loads carry the initiating document's URL: links,
form submissions, `location` / `host.Navigate`, meta refresh, frame `src`
and frame navigations, `target=_blank` / middle-click new tabs, and every
subresource (scripts, module scripts, style sheets, `@import`, images,
fonts, preload-scanner fetches). For `about:blank` / `about:srcdoc` frames
the policy uses the creator document's URL (`docState.policyURL`) for
subresources.

### Navigations started by a page

| Target | Top-level | Frame |
|---|---|---|
| `http:`, `https:` | allowed | allowed |
| `blob:` | allowed | allowed |
| `javascript:` | runs in the target document (as before) | runs in the frame |
| `about:blank` | allowed | allowed |
| `about:srcdoc` | blocked | allowed (`srcdoc` attribute) |
| `about:search`, `about:history`, `about:bookmarks`, `about:settings` | blocked, except from an internal page (result paging, links between internal pages) | blocked |
| other `about:*` (internal pages) | blocked | blocked |
| `data:` | **blocked** (as Chrome: no renderer-initiated top-level data: navigation) | allowed |
| `file:` | only from a `file:` document or an internal page (history/bookmark entries) | only from a `file:` document |
| `view-source:` | blocked | blocked |
| anything else (`chrome:`, `ftp:`, ...) | blocked | blocked |

A blocked navigation is dropped (no error page, no history entry) and a
console error `not allowed ...: <url>` is logged, as in Chrome.

New-tab navigations (`target=_blank`, middle click, `target=_blank` form
GET) are resolved to an absolute URL and checked as top-level navigations
*before* `Config.OnOpenTab` is called: the UI treats the URL like typed
input, so it must never receive a URL the page could not navigate to.

### Subresources loaded by a page

| Scheme | Allowed |
|---|---|
| `http:`, `https:` | yes; mixed content from https contexts is blocked (active) or upgraded (images) by netload |
| `data:` | yes, **including scripts** (Chrome allows `<script src="data:...">`) |
| `blob:` | yes |
| `about:blank` | yes (empty response) |
| `file:` | only from `file:` documents |
| other `about:*`, `view-source:`, `javascript:`, others | no |

`fetch()` / XHR go through `netload` directly; `netload` rejects `file:`
for non-`file:` initiators and every `about:` URL except `about:blank`.
Redirects are only followed to `http(s):` (`netload/http.go`).

### Internal pages

`about:*` other than `about:blank` / `about:srcdoc` are internal pages
(`isInternalPage`): currently `about:search`, `about:history`,
`about:bookmarks`, `about:settings` and `about:error`. They are
created with scripting disabled and an opaque origin (`"null"`), whatever
`Config.ScriptingEnabled` says.

`about:search?q=...` (`engine/search.go`) fetches DuckDuckGo's HTML
endpoint as a browser-initiated request, parses it with our own HTML
parser, and extracts only result titles, snippets, display URLs and
links. Links are resolved, DuckDuckGo `/l/?uddg=` redirects are
unwrapped, and only `http(s):` targets without userinfo are kept. The page
is rendered from a fixed `html/template` template, so every extracted
string is escaped and no fetched markup, attribute, script, style or image
reaches the page.

## Origins, navigation authority and resource provenance

Added for the 2026-12-22 audit fixes (`AUDIT.md`, "Fix status"). It
supersedes the `javascript:` row of the navigation table above:
`javascript:` URLs no longer run in whichever document is current.

### Effective origin

`internal/origin.Origin` is a tuple (scheme, host, port) or an opaque
origin with a unique identity. Serialization (`"null"` for opaque) is
separate from comparison: two opaque origins are same-origin only if they
are the same identity. The zero `Origin` matches nothing (fail closed).
`file:` URLs share one tuple origin that serializes as `"null"` (file
documents may script each other, never web or opaque documents).

Every document gets its effective origin once, at creation
(`Page.newDocIn`, engine/doc.go), and keeps it:

| Document | Effective origin |
|---|---|
| `about:blank`, `about:srcdoc` | the creator's (initiator of the navigation, else the parent), same identity, also when opaque |
| initial `about:blank` of a frame | the parent's |
| browser-initiated top-level `about:blank` | fresh opaque |
| `data:` URL | fresh opaque |
| sandboxed (own or inherited flags) without `allow-same-origin` | fresh opaque (this includes `about:blank` children) |
| failed load (error page), internal pages | fresh opaque |
| everything else | the URL's origin (`blob:` → creator's) |

Sandboxing flags are inherited: a frame inside a sandboxed document is at
least as restricted (`inheritSandbox`), whatever its own attribute says.

The engine passes the origin to webapi (`Window.SetEffectiveOrigin`,
`OriginHost`). webapi uses it, never the document URL, for: WindowProxy /
membrane same-origin checks (keys from `Origin.Key`), `postMessage`
(`"/"` = the caller's origin, an opaque origin matches only itself, a
URL's opaque origin matches nothing), `fetch`/XHR/`sendBeacon` (request
origin; opaque → `Origin: null`, no same-origin shortcut, no credentials in
`same-origin` mode, cross-site for SameSite), Web Storage (opaque →
`SecurityError`; engine storage areas are keyed by `Origin.Key`),
`document.cookie` (opaque → `SecurityError`; cookie-averse documents read
`""`; the site for cookies is cross-site in cross-site frames), blob URL
store (creator origin key), `history.pushState` (HTML "can have its URL
rewritten"; opaque documents may only change the fragment),
`document.domain` (getter `""` for opaque, setter throws: unsupported).

### Navigation authority (engine/navsec.go)

Every page-initiated navigation carries its initiating document
(`navRequest.source`) and goes to the browsing context it targets: a
frame's own `location`, links, forms, meta refresh, `location.reload()`
and `pushState` act on the frame, never on the top-level page. Entry
points: `host.Navigate`/`NavigatePost`/`Reload` (own context),
`webHost.NavigateFrom` (cross-window `location` assignment, carries the
source window), `navigateNamed` (link/form `target`: `_self`, `_parent`,
`_top`, `_blank`, frame names), frame `src`/`srcdoc` (parent as source),
meta refresh.

- `allowedToNavigate(source, target)`: a document may navigate itself and
  its descendants; its top-level page unless it is sandboxed without
  `allow-top-navigation`; other frames only if not sandboxed and an
  ancestor-or-self of the target is same-origin with it ("familiar with",
  also used to resolve frame names).
- `jsURLAllowed`: a `javascript:` URL runs only if the source is same
  origin-domain with the target's active document **when it would run**;
  otherwise it is ignored with a console error. Browser-initiated
  `javascript:` (address bar) still runs. webapi refuses cross-origin
  `javascript:` assignments up front as well (`Window.navigateFrom`).

### Resource provenance (engine/resfetch.go, internal/secfetch)

`internal/secfetch.Fetch` is the policy fetch path: request mode
(no-cors / cors / same-origin), credentials mode (omit / same-origin /
include, decided per redirect hop), response tainting (basic / cors /
opaque), CORS check (`*` is refused with credentials, which also need
`Access-Control-Allow-Credentials: true`), CORS preflight for non-simple
methods/headers with a bounded preflight cache (`Access-Control-Max-Age`,
default 5 s, cap 2 h), redirects followed hop by hop with origin tainting
(a cross-origin redirect from a URL that is cross-origin to the request
origin makes later hops send `Origin: null`), `no-cors` requires redirect
mode `follow`. fetch()/XHR, module scripts and crossorigin elements use it.

- Images: the `crossorigin` state when the load starts selects the mode;
  CORS loads use their own cache entry and fail (error event) when the
  CORS check fails. The entry records `clean` (no-cors: every URL of the
  redirect chain same-origin with the document; CORS: check passed).
  Canvas `drawImage`/`createPattern`/`createImageBitmap` taint from that
  record only (`ImageProvenancer`); a `crossorigin` change starts a new
  load and the old image stays current until it completes (pending
  request), so no attribute change can bless existing bytes.
- Style sheets: `<link crossorigin>` is fetched in CORS mode; CSSOM
  `cssRules` uses the recorded provenance (`SheetProvenancer`).
- Scripts: module scripts (initial external module, static and dynamic
  imports, import-map targets) use CORS mode (credentials same-origin
  unless `crossorigin=use-credentials`) and require a JavaScript MIME type
  in `Content-Type`; failures are errors. Classic scripts are no-cors
  unless `crossorigin` is set; a cross-origin classic script without CORS
  is muted: `window.onerror` gets `"Script error."` with no location or
  error object (also for later errors thrown by its functions). The
  preload scanner skips module and crossorigin scripts/sheets so a no-cors
  preload is never reused for a CORS fetch.
- `createImageBitmap(blob)` decodes only with `imagecodec` (same limits as
  `<img>`: 24 MP, 32768 px per side, 64 MiB input, first frame); blob
  bitmaps are origin-clean (the bytes are script-readable anyway).

Known gaps: module imports always use credentials `same-origin` (the root
script's `use-credentials` is not propagated); module loading is
synchronous on the event loop; blob URLs of opaque origins cannot be used
as `<img>`/`<script>` sources (netload's scheme handler only sees the
initiator URL; fetch/XHR/modules serve them directly); the CSP `sandbox`
directive, `allow-popups`/`allow-forms` sandbox tokens and
`window.open` are not implemented; `Timing-Allow-Origin` is not needed
(no resource timing details are exposed).

## Fix status for the 2026-12-22 external audit (F1–F5)

Fixed in commit ef1fb59.

Status on 2026-12-22: all five findings are fixed in the working tree, committed in ef1fb59. The six audit probes, copied unchanged except for formatting into `engine/security_audit_test.go`, pass. The originals in `audit/2026-12-22/` are untouched and also pass with the audit overlay command. The design is documented in `engine/SECURITY.md`, section "Origins, navigation authority and resource provenance".

Shared foundation:

- `internal/origin` (new) holds a typed origin: either a tuple, or an opaque origin with a unique identity. Serialization is separate from comparison, and the package provides `SameOrigin`, `SameOriginDomain` and `Key`.
- `engine/doc.go` `Page.newDocIn` assigns each document's effective origin once, at creation:
  - inherited (same identity) for `about:blank` and `about:srcdoc`;
  - fresh opaque for `data:`, for sandboxed documents without `allow-same-origin` (sandbox flags are now inherited by nested frames), for failed loads and for internal pages;
  - the URL's origin otherwise.
- The engine passes the origin to webapi through `Window.SetEffectiveOrigin` (`engine/webapi_glue.go`). webapi's checks use it instead of the document URL.
- `internal/secfetch` (new) is the single policy fetch path. It handles:
  - request modes, per-hop credentials modes and response tainting;
  - CORS checks on every hop, and redirect origin tainting;
  - preflight with a bounded cache;
  - strict JavaScript MIME checks.

| Finding | Fix | Commit | Covering tests |
|---|---|---|---|
| F1: cross-origin `javascript:` navigation | Every page-initiated navigation carries its source document and is routed to its target browsing context (`engine/navsec.go`: `navigateNamed`, `navigateFrom`, `allowedToNavigate`, `jsURLAllowed`; `engine/host.go`, `engine/forms.go`, `engine/frames.go`, `engine/nav.go`). A `javascript:` URL runs only if the source is same-origin-domain with the target's active document; webapi also refuses cross-origin `javascript:` up front (`webapi/frames.go` `Window.navigateFrom`). A frame's own location/link/form/meta-refresh/reload/pushState navigates the frame, not the top-level page. | uncommitted | `TestAuditCrossOriginJavascriptNavigation`; `engine/security_test.go`: `TestJavascriptNavigationEntryPoints` (assign, replace, location setter, top.location.href, link `_top`/`_parent`/named frame, form `_top`, sibling frame location), `TestJavascriptNavigationSameOrigin`, `TestFrameNavigationRouting`, `TestSandboxTopNavigation`, `TestPushStateOrigin` |
| F2: opaque documents equal as `"null"` | Opaque origins compare by identity, never by serialization: WindowProxy and membrane keys use `Origin.Key`, and so do `postMessage` matching, storage keys and the blob URL store (`webapi/frames.go`, `engine/frames.go`, `engine/host.go`, `webapi/network_blob.go`) | uncommitted | `TestAuditOpaqueDataFrames`; `internal/origin` tests; `TestInheritedAndOpaqueOrigins`, `TestPostMessageOpaqueTargets`, `TestBlobURLOrigin` |
| F3: sandboxed documents keep URL-origin authority | The effective origin drives the following (`webapi/network_fetch.go`, `network_xhr.go`, `document.go`, `misc.go`, `engine/host.go`):<br>• fetch/XHR/sendBeacon: an opaque origin sends `Origin: null`, gets no same-origin shortcut and no same-origin credentials, and counts as a cross-site null site for SameSite;<br>• `document.cookie`: `SecurityError`, and the site for cookies is cross-site in cross-site frames;<br>• Web Storage: `SecurityError`;<br>• blob URLs. | uncommitted | `TestAuditSandboxFetchOrigin`, `TestAuditSandboxStorageAndCookies`; `internal/secfetch` `TestOpaqueOriginIsCrossOriginWithItsURL`; `TestInheritedAndOpaqueOrigins`, `TestDocumentCookieCrossSiteFrame`, `TestFetchCredentialsAndInheritedOrigin` |
| F4: mutable `crossorigin` launders canvas pixels | When an image load starts, its `crossorigin` state selects the request mode. CORS loads have their own cache entry and fail when the CORS check fails. Each entry records provenance (`clean`). Canvas taint reads only that record (`engine/images.go`, `engine/resfetch.go`, `ImageProvenancer` in `webapi/canvas_image.go`). Changing the attribute starts a new load, and the old image stays current until the new one completes. This covers `drawImage`, `createPattern`, `createImageBitmap` and canvas-to-canvas. Style sheets get the same treatment for `cssRules` (`SheetProvenancer`). | uncommitted | `TestAuditCanvasCrossOriginAttribute`; `TestCanvasImageProvenance` (redirect taint, CORS pass and fail, use-credentials with `*`, pattern, bitmap, canvas-to-canvas), `TestCanvasCrossOriginAttributeToggle`, `TestStyleSheetProvenance`; `webapi` `TestCanvasImageElement` |
| F5: module graph bypasses CORS | All module fetches go through `secfetch` in CORS mode with a strict JS MIME check: the initial external module (`engine/scripts.go`), static imports, dynamic `import()` and import-map targets (`webapi/security.go` `loadModuleSource`, `fetchScript`). Classic scripts stay no-cors unless `crossorigin` is set. Errors from cross-origin classic scripts loaded without CORS are muted to `"Script error."`. The preload scanner no longer feeds no-cors preloads to module or crossorigin elements. | uncommitted | `TestAuditModuleCORS`; `TestModuleScriptCORS` (external module, static import with ACAO, dynamic import, import map, MIME), `TestMutedScriptErrors`; `internal/secfetch` `TestScriptMIME` |

Sibling issues fixed in the same change:

- Navigation:
  - frame navigations (location, links, forms, meta refresh, reload) navigated the top-level page;
  - `javascript:` links inside a frame ran in the top document;
  - named frame targets were not supported;
  - sandboxed frames could navigate the top-level page without `allow-top-navigation`;
  - sandbox flags were not inherited by nested frames.
- `history.pushState`:
  - in a frame, it changed the top-level URL and history;
  - opaque and `data:` documents could rewrite their URL to any path (now governed by HTML "can have its URL rewritten").
- Origin keys:
  - an inherited opaque `about:blank`/srcdoc got a different key from its creator;
  - `localStorage` was keyed by the URL origin;
  - `document.domain` returned a host for opaque documents (it remains unsupported: the setter throws).
- Cookies: `document.cookie` used the document URL as the site for cookies, which leaked SameSite cookies into cross-site frames.
- Blob URLs: revoke and fetch compared serialized `"null"` across opaque documents.
- `postMessage` with `"/"` from opaque documents matched other origins.
- Fetch and redirects:
  - no-cors fetch silently changed the redirect mode;
  - redirects had no per-hop CORS check and no origin tainting;
  - credentials were not decided per hop;
  - preflights were not cached and used the wrong site;
  - `sendBeacon` bypassed CORS.
- `cssRules` origin-cleanliness trusted the `crossorigin` attribute.
- XFO and CSP `'self'` compared origins as strings.
- `createImageBitmap(blob)` decoded with the stdlib/x/image decoders. It now uses `imagecodec` with the same limits as `<img>`, covered by `webapi` `TestCreateImageBitmapHostileBlob`.

Still open:

- `window.open` and `allow-popups` are not implemented, and `allow-forms` is not enforced.
- Dedicated workers (webapi/worker.go) take their origin from the creator for same-origin and `blob:` scripts and an opaque origin for `data:` scripts; cross-origin script URLs throw SecurityError, and the fetch is same-origin mode with a JavaScript MIME check. BroadcastChannel is keyed by origin plus top-level site. Worker fetches still use destination "script" (netload has no "worker" destination), and worker WebSockets get no HSTS/mixed-content hooks. There is no SharedWorker or service worker.
- Module imports always use `same-origin` credentials instead of inheriting the root's `use-credentials`.
- Module loading is synchronous.
- Opaque-origin blob URLs cannot be used as `<img>`/`<script>` sources.
- `file:` documents share one origin.
- No-cors subresource redirects are still followed inside `netload`; provenance comes from the response URL list.
- A `javascript:` form action with a target runs in the submitting document after the same-origin check.

## Profile pages and profile state

`about:history`, `about:bookmarks` and `about:settings`
(`engine/internalpages.go`) are internal pages built from fixed
`html/template` templates: titles and URLs from the profile are escaped,
and link targets are only `http(s):`/`file:` URLs without credentials
(`safeLink`). Like every internal page they run without scripts in an
opaque origin and are unreachable from web content (navigation table
above).

Actions that change the profile — removing a history entry or a
bookmark, clearing browsing data — need both

* an internal page as the navigation's initiator (top-level), and
* a single-use 128-bit random token embedded in the page that offered the
  action (`newActionToken`/`consumeActionToken`, at most 64 outstanding).

A typed, pasted, bookmarked, reloaded or history-traversed action URL
therefore does nothing ("link expired"). Clearing browsing data is a
two-step form (choose → confirm). Clearing covers history, cookies, the
HTTP cache (memory + disk) and learned HSTS entries (the preload list
stays); localStorage cannot be cleared yet (no profile API).

localStorage comes from the profile for tuple origins (keyed by the
serialized effective origin); opaque origins have no storage and `file:`
documents (tuple origin serialized as `"null"`) keep a per-page memory
area. History records successful top-level http/https/file navigations
(not reloads, history traversals, view-source or internal pages).

Mixed content: every engine subresource and frame request carries
`TopLevel` (the top-level document URL), so `about:blank`/`about:srcdoc`
frames of https pages are covered; blocked requests log a console
warning. `internal/secfetch` applies netload's in-Fetch upgrades (mixed
content autoupgrade, HSTS) before deciding tainting, so CORS/tainting and
`Location` resolution use the URL actually fetched. WebSocket URLs are
checked by the host extension `WebSocketURL` (engine/profilewire.go;
webapi must call it, see webapi/TODO.md). Headless and text modes never
open the on-disk profile.

## Re-audit findings N1–N9 (2026-12-22)

Fixes for the independent re-audit. The probes are in
`engine/security_reaudit_test.go`: all 26 `TestReaudit*` tests pass. They
also pass with the auditor's overlay (`audit/2026-12-22/fix-verification/overlay.json`;
the verification report calls N1 V1, N2+N4 V2, N3 V3 and N7 V4). The
extra items are covered by `engine/security_reaudit_fix_test.go`.

| Finding | Fix | Tests |
|---|---|---|
| N1 (P1): SVG-as-image launders cross-origin pixels | An SVG document used as an image is rendered with `svgImageProvider` (`engine/images.go`). It serves only `data:` subresources: `<image>`, `feImage`, patterns, nested SVG images and foreignObject backgrounds that reference any other URL render nothing and are never requested. It has no canvases and no frames, and it never passes nodes of the image document to the page provider. This covers every SVG-as-image path: canvas `drawImage`/`createPattern`/`createImageBitmap` (`imageFor`, `animatedSVGRaster` in `smil.go`); `<img>`, CSS `background-image`/`mask-image`/`list-style-image` (the `layout.RenderSVGDocument` hook, `svgwire.go`); and SVG images nested in other SVG renders, inline `<svg>` included (the new `svg.ImageProvider` hook, `svg/image.go`). Elements of loaded SVG image documents (`ds.svgImageDocs`) get the same restriction if they reach the page provider directly. The cached canvas raster is redrawn when a `data:` subresource finishes loading. | `TestReauditCanvasSVGExternalImage`, `TestSVGImageLoadsNoExternalResources` |
| N2 (P1): `@import`-ed sheets always origin-clean (and the F3 sandbox variant) | When a response arrives, `applySheet` records its provenance on the `sheetLoad`, for `<link>` and `@import` loads alike (`recordSheetProv`, `engine/styles.go`). The record holds the final URL and `clean`: CORS result, or every redirect hop same-origin with the document's effective origin, so an opaque document is never clean. It is bound to the parsed `*css.Stylesheet` (`ds.sheetProv`, bounded at 4096 entries). webapi asks for it through the new `StyleSheetProvenancer` host extension. A sheet that came from a fetch (`<link>`, `@import` at any depth, any non-`<style>` owner) is clean only if the host has a record that says so: unknown means not clean. | `TestReauditStyleSheetCrossOriginRules`, `TestReauditSandboxNetworkAPIs` (css_import) |
| N3 (P1): sandboxed frames escape via `target=_blank` | Sandbox popup rules apply in `openTab` (`engine/policy.go`) and `navigateNamed` (`engine/navsec.go`):<br>• without `allow-popups`, no new browsing context is created (links, unknown target names, forms, `window.open`), and there is no fallback to self-navigation;<br>• with `allow-popups` but without `allow-popups-to-escape-sandbox`, the URL goes to the new `Config.OnOpenSandboxedTab(url, Sandbox)` with the inherited flags, never to `OnOpenTab`. The UI creates that tab with `Config.Sandbox` (`ui/browser.go` `newTabWith`), and every top-level document of such a page is sandboxed (`newDocIn`).<br>Popup blocking: new tabs need transient user activation and consume it (`engine/activation.go`). Activation is notified before dispatch of trusted keydown (not Escape), mousedown, mouse pointerdown, non-mouse pointerup and touchend, on the document and its ancestors. It lasts 5 s and is consumed in the whole frame tree. `el.click()`, `form.submit()` and timers have no activation. `window.open` is now implemented through the `WindowOpener` host extension (`webapi/globals.go`, `engine/webapi_glue.go` `OpenWindow`): it acts as a link with that target, always returns `null` (noopener), and `_blank`/unknown names go through `openTab`. `allow-top-navigation-by-user-activation` now requires transient activation (it used to be treated as `allow-top-navigation`). | `TestReauditSandboxPopupEscape`, `TestPopupBlockingUserActivation`, `TestSandboxedPopups`, `TestSandboxTopNavigationByUserActivation`, `TestLinkTargetBlankAndMiddleClick` |
| N4 (P2): retained `CSSStyleSheet` blessed by a later href change | Provenance is keyed by the sheet object (see N2). The webapi `sheetHost` decides once, at creation, whether the sheet came from a fetch (`fetched`), and caches the record (`provDone`/`provClean`). It never consults the owner's current `href`/`crossorigin`. | `TestReauditStyleSheetCrossOriginRules` (churn cases) |
| N5 (P2): framing policy fails open | New file `engine/framepolicy.go`:<br>• every enforced `Content-Security-Policy` header and every comma-separated policy in it is evaluated; any `frame-ancestors` that does not match every ancestor blocks;<br>• full CSP3 source matching: `'none'`, `'self'` (with http→https upgrade), `*`, scheme sources, host sources with `*.` wildcards, scheme/port defaults and upgrades, `:*`, paths (an ancestor URL has path `/`); opaque ancestors match nothing;<br>• X-Frame-Options applies only if no `frame-ancestors` directive is present: the values of all fields are split on commas into a set, and several values including deny/sameorigin/allowall block, as HTML specifies;<br>• Report-Only is not enforced. | `TestReauditFrameAncestors` |
| N6 (P2): WebSocket handshakes ignore SameSite | The handshake uses a `netload.CookieContext` whose site for cookies is the document's (`Window.siteForCookies`: the top-level site, or a cross-site null site for opaque origins and cross-site frames), both for the `Cookie` header and for `Set-Cookie` in the response (`webapi/network_ws.go`). Jars without SameSite support only get same-site handshakes. | `TestReauditSameSiteCrossSiteContexts` |
| N7 (P3): `history.back()` from a sandboxed frame moves the top-level page | `host.HistoryGo` (`engine/host.go`): `go(0)` reloads the caller's own browsing context. Frames have no session history entries, so any other traversal changes the top-level navigable and needs `allowedToNavigate(source, top)` (sandboxed frames: `allow-top-navigation`, or `…-by-user-activation` with activation). | `TestReauditSandboxTopNavigationRoutes` (history cases) |
| N8 (P3): `unhandledrejection` not muted | `Window.mutedRejection` (`webapi/window.go`): an unhandled rejection whose reason is an error object created in a muted script (the innermost frame of its stack) fires no event and is logged to the console only. | `TestReauditMutedScriptErrorChannels` |
| N9 (P3): `import()` rejection carries fetch-policy detail | `loadModuleSource` (`webapi/security.go`) rejects with a generic `network error`. The detail (ACAO value, redirect, status, MIME type) goes to the console only. | `TestReauditCORSFailureErrorDetail` |
| Extra: blob: URL frame navigation | A frame may load a `blob:` URL only if the initiator's effective origin key equals the blob creator's (`navigateFrame`, `engine/frames.go`, via `webapi.BlobURLOriginKey`). `blobSchemeHandler` (`webapi/network_blob.go`) adds a URL-level check for `DestIframe`. Top-level navigations stay allowed, as in Chrome. | `TestBlobURLFrameNavigationOrigin` |
| Extra: `[[SetPrototypeOf]]` of cross-origin objects | `installProtoGuards` (`webapi/frames.go`): `Object.setPrototypeOf` throws a TypeError, `Reflect.setPrototypeOf` returns false and the `Object.prototype.__proto__` setter throws for a WindowProxy or a cross-origin Location (now a marked host object), unless the value is unchanged. Assigning `P.__proto__` on a cross-origin proxy throws SecurityError (cross-origin `[[Set]]`). | `TestSetPrototypeOfCrossOriginObjects` |

Still open after this change:

- N8 is an approximation. The js runtime reports unhandled rejections after the fact, without the running script (HostPromiseRejectionTracker). A muted script that rejects with a non-error value (a string, or an object without a stack) is not attributed. Noted in `webapi/TODO.md`.
- `allow-forms` is still not enforced.
- `window.open` never returns a WindowProxy and ignores the features argument.
- User activation is per document plus its ancestors. Same-origin descendants do not get it.
- Elements of an SVG image document that reach the page provider without a node are covered only through the `svg.ImageProvider` and `layout.RenderSVGDocument` hooks. Any future render path for SVG-as-image documents must use `restrictSVGImage`.
