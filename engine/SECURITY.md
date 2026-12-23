# engine — security policy

This file documents the security rules the engine enforces. Each topic
has its own `##` section; add new topics as new sections at the end.

## URL scheme policy (navigations and subresources)

Implemented in `engine/policy.go` (`navigationAllowed`,
`subresourceAllowed`, `openTab`); tests in `engine/policy_test.go`.
`netload` adds its own `file:` check (`Loader.FilePolicy`, default: only
browser-initiated requests, or subresources and frames of `file:`
documents, never their fetch/XHR) as a second layer; see "Local files and
network access" below.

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
Every `file:` document gets a fresh opaque origin (`origin.NewOpaqueFile`,
as in Chrome): it is cross-origin with every other document, other
`file:` documents included (see "Local files and network access").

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

A sandboxed frame without `allow-scripts` still gets a script window (as in
browsers: a same-origin parent, i.e. with `allow-same-origin`, can use its
builtins and document; bot challenges read `contentWindow.eval` of such a
frame), but scripting stays disabled for its document
(`dom.Document.ScriptingEnabled` false, `docState.scripting` false): no
script elements, event handler content attributes (`compileSlot` returns
null), `javascript:` URLs or string timers run (`Window.ExecuteScript` /
`ExecuteModule` refuse), and code generation from strings in that realm
throws `EvalError` (`js.Runtime.SetCompileStringsCheck`), even when the
parent calls `contentWindow.eval(...)` or `contentWindow.Function(...)`.
Chromium runs the latter two; we refuse them on purpose
(`TestReauditSandboxNoScripts`, `TestFrameSandboxNoScriptsRealm`).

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
documents (opaque per document, `Origin.IsFile`) share a per-page memory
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

### Saved passwords and form autofill (engine/autofill.go)

The vault (`profile/vault`) is encrypted with AES-256-GCM (the whole
payload, header as AAD); its data key is wrapped by the OS keyring, a
PBKDF2 primary password, or kept in plaintext only after the user ticked a
consent box on `about:passwords`. A file that fails authentication is
"broken" and never overwritten until the user resets it (the old file is
kept as `passwords.vault.bad`). Private profiles get a disabled vault.
Every change of mode or primary password makes a fresh data key and
deletes the previous keyring item. A plaintext-mode file (forgeable by
anyone who can write the profile) is not opened while a keyring is
available until the user confirms it on `about:passwords`, which moves it
to the keyring; without any keyring a swap from a primary-password vault
to a plaintext one cannot be authenticated (no secret to check it with),
so the mode is shown on `about:passwords`. A wrong key from the keyring
(header key check value) leaves the vault locked with "Try again", not
broken. Keyring calls and PBKDF2 run outside the vault lock, keyring
calls bounded by a timeout. The keyring item is readable by any program
of the user's session (Secret Service, DPAPI): it protects against other
users and offline copies of the profile, not against the user's own
processes; a primary password does.

Engine rules:

* Only the **top-level** document of an http(s) **tuple origin** may use
  saved logins and addresses: frames (same- or cross-origin), opaque
  origins (data:, sandboxed, srcdoc), file:, view-source and internal
  pages get nothing. Logins match by exact origin; same-site (PSL)
  logins and http logins on the https page of the same host are listed
  with their site but never picked automatically; https logins are never
  offered to http pages.
* **Nothing is filled before a user gesture**: the suggestion dropdown
  opens only after a trusted mouse press on the field itself focused it
  (a press elsewhere that moved focus there, e.g. through a
  `delegatesFocus` host or a label, opens nothing) or a trusted ArrowDown
  in it; script focus, `click()` and synthetic events do not open it.
  The dropdown is drawn by the engine (not part of the DOM or the
  accessibility tree); the page sees values only after the user picks a
  row (input + change events, as for typing).
* **The dropdown is seen before it is used** (Chromium's autofill popup
  protections): it is shown only when it fits entirely inside the
  viewport, for a focused field that is visible, uncovered and inside the
  viewport, in a focused, visible window. Before every frame and every
  pick it is checked again and closed (field blurred, hidden, covered or
  scrolled away; window unfocused) or moved with its field. A pick, by
  click or by Enter alike, needs the dropdown painted at its current place
  for 500 ms (a move restarts the delay; key repeat never picks), and a
  click pick needs the press and the release on the same row.
* At fill time everything is checked again: same document, same origin,
  field still connected, enabled and writable, and **visible**: box at
  least 8×8 CSS px, visibility visible, accumulated opacity (opacity and
  `filter: opacity()` of the field and its flat-tree ancestors) at least
  0.5, legible text (not transparent, font size at least 6 px), within one
  viewport of the visible area, no `clip: rect()` on a positioned box, no
  tiny ancestor clipping its overflow, and a hit test across its middle
  lands on it (or its `<label for>`), which catches overflow clipping,
  `clip-path`, opaque elements on top and `z-index` below an opaque
  background. Hidden companion fields (a hidden password next to a visible
  username, hidden address fields next to the clicked one) stay empty.
  (An opaque overlay with `pointer-events: none` is not seen by the hit
  test; layout/TODO.md.)
* Saving: only values the user typed (trusted edits, recorded before the
  page's input handlers run) or the browser filled form a candidate;
  values written by scripts are never offered, and a field script changed
  between two user edits counts as script-written until the user empties
  it. The dropdown rows are filtered by typed text only. A submission is
  a form submission or script navigation (offer after the next top-level
  load, unless that page shows an empty visible password field again:
  failed sign-in), `pushState`, or removal of the typed password field
  (SPA). `autocomplete=off` is ignored for passwords, honoured for
  addresses; one-time-code fields are never saved or filled. The PDF
  viewer's document-password prompt is not a sign-in form.
* "Use a strong password" presaves the generated password only as a new
  login: an existing login with that user name is never overwritten
  without the "Update password?" bubble.
* The save/update bubble (ui/passwords.go) does not take the keyboard when
  it opens by itself (the page chooses when an offer fires): keys go on to
  the page until the user clicks into it; its buttons and Enter ignore
  input for 500 ms after it appears or changes. Saves run off the UI
  goroutine.
* `about:passwords` and `about:addresses` follow the profile-page rules
  above (internal initiator + single-use token). Secret-carrying forms
  are POSTed; the engine zeroes and drops the body before the history
  entry is created, so reload, history and session restore never repeat
  them. Passwords appear in the page only in the response to a
  confirmation (and the primary password when one is set); export
  needs the same and writes a new 0600 file (never overwrites).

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
| N3 (P1): sandboxed frames escape via `target=_blank` | Sandbox popup rules apply in `openTab` (`engine/policy.go`) and `navigateNamed` (`engine/navsec.go`):<br>• without `allow-popups`, no new browsing context is created (links, unknown target names, forms, `window.open`), and there is no fallback to self-navigation;<br>• with `allow-popups` but without `allow-popups-to-escape-sandbox`, the URL goes to the new `Config.OnOpenSandboxedTab(url, Sandbox)` with the inherited flags, never to `OnOpenTab`. The UI creates that tab with `Config.Sandbox` (`ui/browser.go` `newTabWith`), and every top-level document of such a page is sandboxed (`newDocIn`).<br>Popup blocking: new tabs need transient user activation and consume it (`engine/activation.go`). Activation is notified before dispatch of trusted keydown (not Escape, bare modifiers or auto-repeat), mousedown, mouse pointerdown, non-mouse pointerup and touchend, on the document and its ancestors, at most once per platform input event (the pointerdown and mousedown of one press are one gesture). It lasts 5 s and is consumed in the whole frame tree. `el.click()`, `form.submit()` and timers have no activation. `window.open` is now implemented through the `WindowOpener` host extension (`webapi/globals.go`, `engine/webapi_glue.go` `OpenWindow`): it acts as a link with that target, always returns `null` (noopener), and `_blank`/unknown names go through `openTab`. `allow-top-navigation-by-user-activation` now requires transient activation (it used to be treated as `allow-top-navigation`). | `TestReauditSandboxPopupEscape`, `TestPopupBlockingUserActivation`, `TestSandboxedPopups`, `TestSandboxTopNavigationByUserActivation`, `TestLinkTargetBlankAndMiddleClick` |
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

## Local files and network access (SECURITY_STATUS.md top 1, 7, 10)

### `file:` documents

Chrome's model. Implemented in `internal/origin` (`FromURL`), `netload`
(`fileAllowed`, `filepolicy.go`) and the engine/webapi origin checks.

- Every `file:` document has its own opaque origin (`origin.NewOpaqueFile`;
  `Origin.IsFile` reports it). Two `file:` documents, even the same file
  loaded twice, are never same-origin.
- fetch()/XHR/sendBeacon of `file:` URLs fail (network error, `TypeError`)
  from every document. Three layers refuse them: webapi `doFetch` (the URL
  is not same-origin with the document), `secfetch` ("Cross origin
  requests are only supported for HTTP") and `netload.fileAllowed`
  (`DestEmpty` from a `file:` initiator). Dedicated workers and module
  scripts from `file:` fail the same way (cross-origin).
- Subresources (img, classic script, link stylesheet, fonts) and frames of
  `file:` documents still load from other files, as in Chrome, but are
  cross-origin: canvases drawn with them are tainted, `cssRules` throws
  `SecurityError`, errors of the scripts are muted ("Script error."), and
  a `file:` frame's `contentDocument` is `null`.
- localStorage/sessionStorage keep working in `file:` documents (Chrome
  allows them): one per-page memory area shared by the page's `file:`
  documents, never the profile. `document.cookie` reads `""`.
- `history.pushState` in a `file:` document follows HTML "can have its URL
  rewritten" (path, query and fragment may change).
- Web documents (http/https and anything else that is not `file:`) can
  neither load nor navigate to `file:` URLs (engine `policy.go`, netload
  `fileAllowed`, webapi `navigate`). Only browser-initiated loads (typed
  URL, command line, bookmarks/history) and `file:` documents can.
- Protected paths (`netload/filepolicy.go`): page-initiated `file:` loads
  (subresources and frames of `file:` documents, links followed from them)
  never open anything under the profile directory (`Loader.ProtectedPaths`,
  set by `profile.ConfigureLoader` with the profile and its disk cache;
  the OS's default data and cache folders from `internal/appdirs` are
  always protected: `$XDG_DATA_HOME/browser-go` / `~/.local/share/
  browser-go` and `$XDG_CACHE_HOME/browser-go`, `~/Library/Application
  Support/browser-go` and `~/Library/Caches/browser-go` on macOS,
  `%LOCALAPPDATA%\browser-go` on Windows, plus the older
  `~/.local/share` location everywhere), `/proc`, `/sys` or `/dev`. The path is checked lexically,
  again after resolving every symlink (`..`, symlinked directories, links
  to links, `/proc/self/root`, `/proc/self/cwd`), and after opening the
  opened file must be the checked one (`os.SameFile`), so a symlink swapped
  in between is refused. A typed `file:` URL may still open any file.
- Directory listings are generated as before and follow the same rules.

Tests: `engine/filesec_test.go` (`TestFileDocumentIsolation`: fetch/XHR
denial, canvas taint, CSSOM, frames, localStorage, profile through a
symlink and `..`, `/proc`; `TestWebPageCannotLoadFiles`),
`netload/filepolicy_test.go`, `internal/origin` `TestOpaqueOrigins`.

### Bad ports, local network access and cloud metadata

Implemented in `netload/localnet.go`, for every http(s) request and
redirect hop and for WebSocket connections (`Loader.DialWebSocket`).

- **Bad ports**: the Fetch "bad port" list (0, 1, 7, ..., 25, ..., 6697,
  10080; `IsBadPort`) is refused on every hop, browser-initiated loads
  included (as in Chrome), before any connection: `ErrBadPort`.
- **Address spaces**: loopback (127/8, ::1, 0.0.0.0/8, ::, `localhost`
  names, `file:` documents), private (10/8, 172.16/12, 192.168/16,
  169.254/16, 100.64/10, fc00::/7, fe80::/10, fec0::/10, 198.18/15,
  255.255.255.255, the local-use NAT64 prefix 64:ff9b:1::/48; IPv4-mapped,
  IPv4-translated, NAT64 and 6to4 addresses by their IPv4 address), public
  (everything else).
- **Rule**: a page-initiated request from a public document may not
  connect to a private or loopback address; one from a private document
  may not connect to a loopback address (same-origin targets included:
  the host may have been rebound to 127.0.0.1). Violations fail with
  `ErrLocalNetworkAccess`
  (network error / `TypeError` / image error event).
- **Decided at connect time.** The target's address is checked in the
  dialer (`net.Dialer.ControlContext`) on the IP actually connected to, so
  DNS rebinding cannot get past it. Requests go through one of four
  transports by network class (browser, page, private initiator, public
  initiator) with separate connection pools, so a connection opened for a
  typed navigation to a router is never reused by a public page.
- **The document's address space** is fixed when the document is
  created (engine/addrspace.go, `docState.addrSpace`) and passed with
  every request it starts (`Request.InitiatorAddressSpace`, also through
  secfetch and webapi's `AddressSpacer` host hook for fetch, XHR,
  WebSocket, scripts, fonts and workers): http(s) documents get the more
  public of the address their response came from
  (`Response.AddressSpace`) and the loader's host record (a host once
  seen public stays public); `file:` documents loopback;
  about:blank/about:srcdoc (and blob:) documents inherit their creator's
  space; `data:`, error and internal pages are public. Requests without
  an explicit space fall back to the URL (IP literals by address,
  `localhost` names loopback, other names by the host records, bounded at
  16384 names), and documents without a host count as public, never as
  the top-level document's. A navigation to a host never connected to is
  revalidated instead of served from the cache, so the connection records
  the address space. The HTTP cache is partitioned by network class as
  well, so a response fetched under a looser class (a top-level
  navigation, a typed URL) is never served to a stricter one.
- **Exempt**: browser-initiated loads (typed URL, bookmarks, history,
  reload) and page-initiated top-level GET navigations (links: they
  replace the page in view, as in Chrome). Top-level form POSTs and
  frames are checked. The hops after a redirect of a browser-initiated
  load are page-initiated (cloud metadata refused).
- **Cloud metadata** (169.254.169.254, fd00:ec2::254, 169.254.170.2,
  100.100.100.200, 168.63.129.16) is refused to every page-initiated
  request, headless mode included, also with `AllowPrivateNetwork`:
  `ErrCloudMetadata`.
- **Proxies**: with `HTTP(S)_PROXY` the dialer connects to the proxy, not
  the target, so only IP-literal and `localhost` targets can be checked
  (by URL; every WHATWG IPv4 spelling such as `0x7f000001`, `2130706433`
  or `127.1` counts as the address, and `ParseURL` canonicalizes them);
  host names are resolved by the proxy.
- **Option**: `Loader.AllowPrivateNetwork` turns the address-space rule
  off (bad ports and metadata stay) for harnesses whose documents have
  public-looking URLs but whose servers are on loopback (webapitest).
  Pages served from 127.0.0.1 loading from 127.0.0.1 (engine tests, the
  oracle) are same-address-space and need nothing. A supplied
  `Loader.Client` gets no address checks (tests with their own dialers).

Tests: `netload/localnet_test.go` (classification, bad ports incl.
redirects and leading zeros, every rule and exemption, DNS rebinding with
a test resolver, no pooled-connection bypass, metadata, proxies, bounded
host records), `engine/netsec_test.go`.

### WebSocket transport

`netload.Loader.DialWebSocket` opens ws:/wss: connections with the same
policy: Mixed Content, HSTS upgrade, bad ports, local network access on
the connected IP, metadata, the loader's proxy (`HTTP(S)_PROXY` through a
CONNECT tunnel; unsupported proxy schemes fail instead of connecting
directly), cookies with the document's site for cookies, and a bounded
handshake (response head at most 256 KiB, each line at most 8 KiB, the
whole setup bounded by the caller's context). webapi's `wsConnect` must
switch to it (webapi/TODO.md). Tests: `netload/websocket_test.go`.

## Strict MIME checks for style sheets and classic scripts (SECURITY_STATUS.md top 4)

`engine/mimecheck.go`, applied in `applySheet` (`engine/styles.go`, for
`<link>` and `@import` at any depth) and when a fetched classic script
would execute (`execFetched`, `engine/scripts.go`: parser-blocking,
defer, async, script-inserted and preloaded scripts). The MIME type comes
from the `Content-Type` header only (`netload.ExtractMIMEType`), never from
sniffing; data: URLs carry their own type, file: URLs get one from the
extension.

| Resource | Rule (as Chrome) |
|---|---|
| Style sheet, `X-Content-Type-Options: nosniff` | only `text/css` |
| Style sheet, no nosniff | `text/css`, an empty type or `application/x-unknown-content-type`; any type only if the document is in quirks mode and the response is same-origin with the document's effective origin on every redirect hop |
| Classic script | `image/*`, `audio/*`, `video/*`, `text/csv` always refused; with nosniff a JavaScript MIME type (`secfetch.IsJavaScriptMIME`) is required |
| Module script | JavaScript MIME type required (secfetch, unchanged) |

A refused `<link>` sheet applies no rules and fires `error`; a refused
`@import` gets an empty sheet; a refused script fires `error`, not `load`.
The console gets Chrome's "Refused to apply style from ..." / "Refused to
execute script from ..." messages (redacted URLs). Provenance is still
recorded for refused sheets. Tests: `engine/security_mime_test.go`.
Open: webapi's own classic-script fallback (`Window.fetchScript`) and
worker scripts on non-HTTP schemes need the same check (engine/TODO.md).

## Browser UI integrity (SECURITY_STATUS.md top 3, 8 and next tier)

`engine/navui.go` (engine side), `ui/navui.go`, `ui/dialog.go`,
`ui/features.go` (UI side). Tests: `engine/security_browserui_test.go`,
`engine/platform_test.go` `TestFullscreenAPI`, `ui/security_test.go`.

### Address bar

- A navigation is **browser-initiated** when the user started it through
  the UI: `Page.Navigate` (address bar, command line), Back/Forward and
  Reload buttons or keys, mouse back/forward buttons, and the resubmission
  interstitial's Continue link. Everything else is page-initiated, also
  without a source document: `history.back()/go()`, top-level
  `location.reload()` (`navRequest.pageInit`) and the first navigation of
  a page-opened tab (`openerTab`).
- A page-initiated cross-document navigation never cancels a pending
  browser-initiated one: it is dropped with a console warning
  (`pageNavBlocked`), also when it was started from `beforeunload` of the
  document being left. Page-initiated same-document changes (fragment,
  `pushState`) still apply to the current document.
- `Config.OnURL` reports what the address bar must show (`notifyURL`):
  the URL of a pending browser-initiated navigation (or of a page-opened
  tab's first navigation, which no other document can script) while it is
  pending, else the committed URL of the current top-level document. It is
  re-sent after every commit (also to an unchanged URL), when a pending
  navigation is cancelled, stopped or fails to start, and after every
  `Page.Navigate` call, so the UI can show typed input optimistically and is
  always corrected. The UI keeps the latest value per tab and re-applies it
  from its ticker if a post was dropped.

### Tabs opened by pages

With `Config.OnNewTab` the engine hands the UI a `NewTabRequest` (URL,
opener URL, inherited sandbox flags) after the policy, sandbox popup and
activation checks (`openTab`). The UI creates the tab and calls
`Page.NavigateFrom(url, initiator)`: a page-initiated navigation with the
opener as `netload.Request.Initiator`, so SameSite=Strict cookies are not
sent cross-site and Sec-Fetch-Site/Referer describe the opener; the
page-initiated navigation policy applies again. `OnOpenTab` and
`OnOpenSandboxedTab` remain for embedders without `OnNewTab`. Open: an
opaque opener is represented by its URL.

### Form resubmission

A history traversal to, or a reload of, an entry created by a POST (from
the UI or from page script) never re-sends the body: it commits a "Confirm
Form Resubmission" interstitial at the entry (`confirmResubmit`): entry
URL, opaque origin, static escaped HTML, no scripts. Its Continue link
navigates to `about:resubmit?token=...`; `resubmitAction` accepts it only
from the interstitial document itself while it is current, with transient
user activation and the unused 128-bit token, and then reloads the entry
as a browser-initiated POST. view-source reloads of a POST result use GET.

### JavaScript dialogs

`host.Dialog` → `jsDialog`:

- Ignored (alert returns, confirm false, prompt null, console warning):
  dialogs from a subframe that is not same-origin with the top-level
  document, from sandboxed documents without `allow-modals` (now parsed
  and inherited), from documents that are not current, and after the user
  chose to suppress dialogs (`DialogResult.Suppress`) or dismissed one by
  navigating/closing (`Abort`), until the next top-level document.
- `Config.OnJSDialog` gets a `DialogRequest` (kind, message and default
  truncated to 16 KiB, serialized origin, `OfferSuppress` from the second
  dialog of a document on, and `Closed`, closed when the page closes). The
  page's event loop blocks until it returns. `Abort` terminates the
  script. Fullscreen is left before a dialog is shown.
- Without `OnJSDialog`/`OnDialog` (headless) alert is logged, confirm()
  returns false and prompt() null.
- While a dialog is open `Page.Busy` reports idle (no unresponsive-page
  notice). Afterwards the hang clock is moved forward by the waiting time,
  and a script time-limit interrupt that fired during the dialog is
  cleared unless the user stopped the script or the engine interrupted it
  for another reason meanwhile (`afterDialog`; the js time limit cannot be
  paused, see engine/TODO.md).
- No dialogs while the document or an ancestor is in beforeunload,
  pagehide or unload (`docState.unloading`).
- The UI (`ui/dialog.go`) draws a tab-modal overlay "<host> says" with the
  message stripped of control and bidi characters, OK/Cancel, a prompt
  field and the suppression checkbox. Page input is not delivered while it
  is open; the browser chrome keeps working. Closing the tab or a user
  navigation, reload or stop in that tab dismisses it with `Abort`.

### Fullscreen

- `requestFullscreen` (entering, or switching the fullscreen element)
  consumes the document's transient activation (`consumeActivation`, the
  whole frame tree), so one gesture enters fullscreen once and cannot also
  open a popup. Escape is not an activation-triggering key.
- When the user leaves fullscreen (Escape in the page, Escape/F11/window
  manager in the UI through `SetFullscreenState(false)`),
  `noteUserFullscreenExit` clears the activation of every document of the
  page and re-entry is refused for `fsReentryDelay` (1 s), doubled for
  every further user exit within a minute (at most 16 s). A
  page-initiated `exitFullscreen()` has no delay.
- The UI shows "<host> is now full screen. Press Esc to exit full screen"
  (F11: "Press Esc to exit full screen") for 3.5 s on every entry, and
  Escape always leaves fullscreen, whatever has focus (there is no keyboard
  lock).

### Terminal output

`engine.TerminalSafe` escapes C0 controls except newline and tab, DEL, C1
controls and bidi formatting characters (`\xNN`, `\u{NNNN}`) and replaces
invalid UTF-8. It is applied to console output written to stderr (ui,
cmd/browser, engine `Verbose`) and to text-mode and `-dump-dom` output
when stdout is a terminal.

## Decoded image and web font budgets (SECURITY_STATUS.md top 6)

`engine/imagebudget.go`; tests `engine/imagebudget_test.go`.

- Every decoded image byte is charged to the document's account before
  allocation: a still image is sized from its header and reserves twice
  its size more while decoding (decoder working memory); animations are
  charged for all frames. Accounts roll up into a per-page budget (all
  documents and frames of a tab: 512 MiB on 64-bit, 128 MiB on 32-bit) and
  a process-wide one (2 GiB, 384 MiB on 32-bit). A destroyed document
  returns its charges, also for decodes that finish later.
- Hard per-image cap: 256 MiB including all animation frames (the codecs
  already cap a still image at 24 MP); an animation over budget falls
  back to its first frame.
- An image that does not fit keeps its encoded bytes and a transparent
  placeholder of its size (no relayout). Before painting, discarded images
  in the painted region plus half a viewport are re-decoded, discarding the
  least recently painted bitmaps first; images painted in the last two
  passes are pinned, and images beyond the budget stay blank (no thrash).
  CSS and SVG images re-decode at paint time; canvas `drawImage` and
  `createImageBitmap` re-decode on demand and keep their own reference.
- Decode admission (`engine/decodesched.go`): every page image decode
  (arrival, paint-time redecode, animation) holds one of
  min(max(GOMAXPROCS, 2), 8) process-wide slots and charges the decoder's
  working set (`imagecodec.DecodeInfo`, e.g. AVIF padded planes, grid and
  alpha canvases) against 1 GiB (256 MiB on 32-bit); one page gets at most
  all slots but one and half the bytes, and waiting pages are served
  round-robin. Decodes stop when the document goes away. A paint-time
  redecode runs on the event loop only when it is estimated under 30 ms;
  slower ones run on a worker and the image appears when done. A redecode
  that fails is never retried. Images in bands prepainted ahead of the
  viewport are decoded only when they fit the budget without discarding
  anything, and are not pinned, so they never keep a visible image blank.
- Web fonts: 128 MiB per page and 512 MiB per process, counted after
  WOFF/WOFF2 decompression, besides the 64 MiB per-document cap (fetched
  fonts and `new FontFace(data)`).

Not counted: parsed SVG image documents, SMIL canvas rasters, canvas
patterns and ImageBitmaps that hold discarded bitmaps, glyph caches and
parsed font tables. A WOFF2 file is decompressed (at most 64 MiB) before
the budget check (gfx/text request in engine/TODO.md).

## Accessibility tree and platform bridges (engine/a11y.go, a11y, platform/atspi)

A page controls the size and shape of its accessibility tree, and an
assistive-technology bus peer controls what is asked of it; both are
untrusted.

- Off by default: the tree is built only while a `Mirror` is attached,
  which the ui does only while an assistive technology has talked to the
  bridge (`Hub.Active`).
- Building (`a11y/axtree`) is bounded: at most 200k nodes and depth 512 per
  page, a per-update work budget, accessible-name computation capped at
  4000 visited nodes and 16 KiB per name, at most 64 IDREFs per relation,
  rebuilds rate-limited to one per 40 ms on the page loop.
- Published trees (`a11y.Mirror`) cap nodes (400k), children per node
  (100k) and strings (1 MiB); malformed updates are applied best-effort,
  never panic.
- Actions from a bridge (`Mirror.Do`) only post work to the page loop;
  unknown node ids are refused, strings over 1 MiB are refused, and an
  action does what a user's click, focus or typing could do, through the
  same code paths (no script injection, no navigation that a click could
  not cause). Text geometry queries wait at most 300 ms for the page loop.
- AT-SPI (`platform/atspi`): object paths are parsed strictly, every
  offset, index and count from the bus is clamped, replies are bounded
  (children 64k, text 1 MiB, collection results 10k after at most 200k
  visited objects, relation targets 256), method calls are served one at
  a time by the D-Bus client with its own message limits, and events are
  queued (bounded, dropped when full) so a slow bus never blocks a page.
  `NO_AT_BRIDGE=1` (or `BROWSER_NO_A11Y=1` in the ui) disables the bridge.

## PDF viewer (engine/pdfview.go, pdfread, pdfrender, pdffont)

PDFs are parsed and rendered in-process (Chrome isolates PDFium in a
separate process; we have no process isolation), so memory safety and
resource bounds are the defence, as for the image decoders.

- No JavaScript, ever: the viewer document is built by the engine with
  scripting disabled and no script window (like internal pages), so
  neither the PDF nor a same-origin opener or parent can run script in
  it. PDF actions are parsed into links only (URI, GoTo, named page
  actions); JavaScript, Launch, SubmitForm, ImportData, GoToE, Rendition
  and the like are never represented. Link URIs are limited to http(s)
  and mailto; internal destinations become `#page=` fragments.
- Toolbar, page box, password prompt: handled by the engine on trusted
  activation and implicit submission only; script-dispatched events do
  nothing (TestPDFViewerUntrustedClickIgnored).
- Text from the PDF enters the DOM as text nodes and escaped attributes
  only (title, outline, text layer).
- Budgets per render (pdfread.Budget): 20 M operators, 256 MiB decoded
  stream bytes (128 MiB for text extraction; checked while inflating),
  64 M image pixels, 2000 fonts, a 60 s deadline, and an interrupt
  polled every 4096 operators that fires when the page is no longer
  wanted or the document goes away. Recursion (forms, patterns, Type 3
  glyphs, soft masks, annotation appearances) is capped at depth 12,
  page trees and outlines at depth 64 with cycle detection, xref chains
  at 1024 sections, objects at 4 M, PostScript calculator programs at
  64 K tokens with a 100-entry stack and no loops, sampled functions at
  4 M samples, CMaps at 128 K entries, tiling cells at 4 M pixels, mesh
  shadings per budget. CCITT, JBIG2 and JPX decoders check output sizes
  before allocating. Font programs: pdffont caps (64 MiB program, 65536
  glyphs, charstring operation budgets).
- Memory: page bitmaps are at most 16 M pixels (deeper zooms are
  upscaled), at most two render workers, an LRU of 192 MiB of bitmaps per
  viewer and a 96 MiB decoded-image cache per document. These are not
  charged to the page image budget (imagebudget.go) yet.
- Hostile structure is never fatal: broken xref tables are rebuilt by
  scanning, damaged content streams render up to the damage, and every
  render/text extraction recovers from panics into an error.
- Fuzz targets: pdfread FuzzOpen/FuzzFilters/FuzzContent, pdfrender
  FuzzRender/FuzzPSCalculator/FuzzCMap, plus the pdffont, ccitt, jbig2
  and jpx targets.
