# netload — status and known gaps

## User-Agent and request metadata (clienthints.go)
- `DefaultUserAgent` uses Chromium's frozen UA format
  (`Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko)
  Chrome/<ChromeMajor>.0.0.0 Safari/537.36`) plus a `browser-go/0.1`
  product token; the old `browser-go/0.1 (like Gecko)` string got
  "Browser not supported" pages from bot checks.
- With a Chromium-like UA, requests to potentially trustworthy URLs carry
  the low-entropy UA client hints (`Sec-CH-UA` from `UABrands`,
  `Sec-CH-UA-Mobile: ?0`, `Sec-CH-UA-Platform: "Linux"`) and Fetch
  Metadata (`Sec-Fetch-Site` from Initiator vs URL, `Sec-Fetch-Mode` from
  the destination unless the caller passes the real mode, as webapi's
  fetch/XHR do, `Sec-Fetch-Dest`, `Sec-Fetch-User: ?1` for
  browser-initiated navigations); navigations also send
  `Upgrade-Insecure-Requests: 1`. A custom non-Chromium UA sends none.
- Gaps: no `Accept-CH`/`Critical-CH` handling (high-entropy hints are
  never sent as headers, only through `navigator.userAgentData`), and
  Sec-Fetch-Site is computed per hop, not across the redirect chain.

## Security posture (implemented)
- Size caps before buffering: body 50 MiB default (images 32 MiB,
  scripts/styles 16 MiB, per-request override), 256 KiB response headers,
  64 MiB serialized data: URLs, 20 redirects.
- Content-Encoding gzip/x-gzip/deflate (zlib or raw), br (internal/brotli)
  and zstd (internal/zstd, own RFC 8878 decoder, window capped at 8 MiB per
  RFC 9659, dictionaries rejected); `Accept-Encoding: gzip, deflate, br,
  zstd`. At most 2 nested layers; decompressed output capped by the body
  limit and aborted when > 10 MiB and > 100x the compressed size (br/zstd
  decode whole buffers and are handed min(limit, ratio cap) as their
  output cap, so they stop without allocating past it).
- HTTP/2: the default transport negotiates h2 via ALPN
  (ForceAttemptHTTP2, needed because of the custom dialer/TLS config) and
  falls back to HTTP/1.1. Body caps and the Fetch timeout apply per stream
  (tested: a stalled or oversized stream fails alone, the shared
  connection survives). The 256 KiB response header cap also applies, but
  an oversized h2 header block is a connection error (HPACK can't be
  resynchronized), which only affects that server's own connection.
  `Response.Proto` reports the protocol. Alt-Svc is ignored (no HTTP/3).
- HSTS (hsts.go): built-in preload list (hsts_preload.txt, ~450 curated
  hosts/TLDs) plus Strict-Transport-Security learned only from https
  responses with a verified chain, never for IP hosts; max-age capped at
  1 year, max-age=0 deletes, includeSubDomains, invalid/duplicate
  directives void the header, 10000 entries max. http(ws) URLs of known
  hosts are rewritten to https(wss) before connecting, on every redirect
  hop (port 80 → 443, other ports kept); not counted as a redirect.
- Mixed Content (mixed.go): `MixedContentPolicy(req, target)` keyed on
  Initiator/TopLevel; applied on every hop unless
  `Loader.AllowMixedContent`. https contexts: script/style/iframe/font/
  object/fetch to http → ErrMixedContent; image/media → upgraded to https
  (Chrome autoupgrade, no http fallback); loopback targets and top-level
  navigations allowed.
- Timeouts: dial 15s, TLS handshake 15s, response header 30s, idle conn
  90s, whole fetch 60s (Loader.Timeout); context cancellation.
- TLS: stdlib, MinVersion TLS 1.2, verification always on.
- Redirects only to http(s); embedded credentials rejected on subresources
  and never sent; Authorization dropped on cross-origin redirects.
- Referer: policies implemented; https→http never gets a Referer (stricter
  than spec, even for unsafe-url and loopback targets); file:/data:/about:
  referrers never sent.
- Cookies: own CookieJar (public-suffix checks, 4 KiB per cookie, 180 per
  registrable domain, 3000 total with LRU eviction, 400-day max age,
  Secure/HttpOnly/SameSite (Lax by default), __Secure-/__Host- prefixes,
  "leave secure cookies alone"). HttpOnly is recorded; DocumentCookie /
  SetDocumentCookie implement document.cookie semantics for webapi.
- Sniffing bounded: MIME sniffing reads 1445 bytes, meta prescan 1024
  bytes, UTF-8 autodetection 64 KiB.
- HTTP cache is partitioned by (top-level site, frame site), so a
  credentialed first-party response is never served to a cross-site
  context. `Cache.Invalidate(u)` clears every partition.
- SameSite: a request is same-site only if the target, the initiating
  document and the top-level document are all same-site (a cross-site or
  data: frame inside a page is a cross-site context). Callers must pass the
  *document* URL as `Request.Initiator` (the creator's URL for
  about:blank/srcdoc documents, or leave it about:).
- Forbidden methods (CONNECT/TRACE/TRACK) are refused; a Referrer-Policy
  response header on a redirect applies to the following hops.
- Persistence hooks for package profile: `CookieJar.OnChange`/`Import`
  (only persistent-cookie changes notify), `HSTS.OnChange`/`Entries`/
  `Import`, `Cache.Store` (a `CacheStore` second level: write-through
  without Set-Cookie, never for responses varying on Cookie/Authorization;
  Invalidate/Clear propagate; partition keys kept in `CachedResponse`).

- file: URLs (fileurl.go): the path rules are chosen by GOOS through pure
  functions (`filePathFor`, `filePathToURLFor`), and both rule sets are
  tested on every OS. Windows: `file:///C:/x` maps to `C:\x` (also `C|`,
  `file://C:/x` and `file:C:/x`, which `Resolve` normalizes as WHATWG
  does), and `file://srv/share/x` or `file:////srv/share/x` maps to
  `\\srv\share\x`. Paths are percent-decoded, and a decoded `%5C` counts
  as a separator. These are rejected (`ErrDevicePath`): the `\\.\`,
  `\\?\` and `\??\` namespaces, reserved DOS names (CON, PRN, AUX, NUL,
  COM0-9, LPT0-9, superscript digits, CONIN$, CONOUT$, CLOCK$) in any
  component or with any extension, `:` streams, `*?"<>|`, control
  characters and ports. A UNC path is opened only when there is no
  initiator or the initiating file: document is on the same server: SMB
  would offer the user's NTLM credentials to any server a local page
  names. Elsewhere a remote file host is still an error.
  `FilePathToURL(path)` is the inverse for the ui (relative paths are made
  absolute; `\\?\C:\` and `\\?\UNC\` are unwrapped; returns "" when the
  path cannot be represented).

## Known gaps
- `internal/brotli` duplicates `gfx/text/internal/brotli` (see its
  README.md) until gfx/text switches its import.
- No DNS-over-HTTPS option (system resolver via net.Dialer).
- Whole bodies are buffered; no streaming/progress API, no Range requests.
- CORS, CSP and Sec-Fetch-* headers are not implemented here (CORS
  checks belong to internal/secfetch / webapi using Response.Header and
  Request.Credentials; IsForbiddenRequestHeader is provided for filtering
  script-supplied headers).
- HTTP cache: memory, optionally backed by profile.DiskCache; no
  stale-while-revalidate, no request coalescing of concurrent identical
  fetches, s-maxage ignored (private cache), POST/PUT invalidate only the
  target URL.
- Cookie jar persistence lives in package profile; Partitioned (CHIPS)
  attribute ignored; no 2-minute "Lax+POST" exception for default-Lax
  cookies.
- URL parsing builds on net/url: IPv4 shorthand (http://0x7f.1/) isn't
  normalized, queries are always UTF-8 percent-encoded (no document-charset
  query encoding), "%zz" in paths serializes as "%25zz".
- No HTTP authentication (401 challenges) and no proxy authentication.
- MIME sniffing: feed (RSS/Atom) detection inside "text/html" and MP3
  without ID3 are not implemented.
- about: supports only about:blank (about:srcdoc is the engine's job).


---
## Security review requests (2026-12-22, from SECURITY_STATUS.md top 10)
- [Top 1] DONE (2026-12-22): file: documents have opaque per-document origins (internal/origin), `fileAllowed` refuses DestEmpty (fetch/XHR) from file: documents, and page-initiated file: loads never reach protected paths (profile dir, default data dir, /proc, /sys, /dev; lexical, symlink-resolved and opened-file checks: filepolicy.go). Symlinks are still followed elsewhere (Chrome does too; the opaque origin makes embedded files unreadable).
- [Top 2] No connection caps for script traffic: set Transport MaxConnsPerHost and provide a per-page request scheduler webapi can use (about 6 per host, 256 in total).
- [Top 7] DONE (2026-12-22): Fetch bad ports on every hop, local network access decided on the connected IP in the dialer (four class transports with separate pools), cloud metadata blocking, `AllowPrivateNetwork` option (localnet.go). Not done: a fully strict egress mode for headless (all private/loopback denied even for typed URLs).
- [Top 10, netload half] DONE (2026-12-22): `Loader.DialWebSocket` (websocket.go) with the same policy, proxy (CONNECT) and bounded handshake; webapi must switch `wsConnect` to it (webapi/TODO.md).

## Local network access: known limits
- A document's address space is derived from its URL host and the most
  public address this loader connected to that host at, not recorded per
  document. Documents loaded through a proxy have no recorded space
  (public). The engine could pass `Request.InitiatorAddressSpace` from the
  navigation response for exactness (needs a `Response.AddressSpace`).
- Through a proxy only IP-literal/localhost targets are checked.
- Host records are per Loader and bounded (16384 names, FIFO eviction): a
  page that makes the loader connect to more names than that can make it
  forget that a host was public.
- No permission prompt (Chrome's LNA asks); blocked requests just fail.


## Request from webapi: streaming bodies for script fetches (2026-12-22)
webapi's per-page network budget (webapi/netbudget.go) must reserve a
request's whole body limit before it starts, because netload buffers the
body and webapi sees no byte until Fetch returns. A body reader (or a
per-request callback `Request.OnBodyBytes func(n int) error` called as
bytes are read, whose error aborts the read) would let webapi charge
the bytes actually received and apply backpressure, instead of shrinking
the limits of concurrent requests.
