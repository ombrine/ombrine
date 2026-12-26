# netload — status and known gaps

## User-Agent and request metadata (clienthints.go)
- `DefaultUserAgent` is `BrowserUA(runtime.GOOS)`: desktop Chrome's reduced
  UA for the host OS (`ChromeUA(goos)`: `Mozilla/5.0 (X11; Linux x86_64)
  AppleWebKit/537.36 (KHTML, like Gecko) Chrome/<ChromeMajor>.0.0.0
  Safari/537.36`, or the `Windows NT 10.0; Win64; x64` / `Macintosh; Intel
  Mac OS X 10_15_7` forms) plus the product token `Ombrine/<major.minor>`
  (owner decision 2026-12-23, Edge/Opera/Vivaldi style; version from
  internal/buildinfo's build version, "0.1" for dev builds). `UABrands`
  (Sec-CH-UA, navigator.userAgentData) is Chromium, the GREASE brand and
  "Ombrine" (never "Google Chrome"). History: `browser-go/0.1 (like
  Gecko)` got "Browser not supported" pages and `... Safari/537.36
  browser-go/0.1` got twitch's mobile site. If the token breaks a site,
  add a per-site override to `ChromeUA` (none exists yet).
- With a Chromium-like UA, requests to potentially trustworthy URLs carry
  the low-entropy UA client hints (`Sec-CH-UA` from `UABrands` with the
  UA's Chrome major, `Sec-CH-UA-Mobile`, `Sec-CH-UA-Platform` derived from
  the UA string by `UAPlatformOf`, so a custom UA gets matching hints) and Fetch
  Metadata (`Sec-Fetch-Site` from Initiator vs URL, `Sec-Fetch-Mode` from
  the destination unless the caller passes the real mode, as webapi's
  fetch/XHR do, `Sec-Fetch-Dest`, `Sec-Fetch-User: ?1` for
  browser-initiated navigations); navigations also send
  `Upgrade-Insecure-Requests: 1`. A custom non-Chromium UA sends none.
- Accept-Language and navigator.language(s) come from the process-wide
  `SystemLanguages()` (locale.go; Chromium's list shape `fr-FR,fr,en-US,en`
  and q-values) unless `Loader.AcceptLanguage` is set; `Loader.Languages()`
  is what webapi exposes (navigator.languages, Intl default locale). The
  default is en-US (deterministic headless/tests); the GUI installs
  `OSLanguages()` (LANGUAGE/LC_ALL/LC_MESSAGES/LANG, Windows
  GetUserPreferredUILanguages) or, on macOS, `platform.PreferredLanguages()`;
  `browser -lang` overrides both (cmd/browser).
- Gaps: Chromium uses its own per-locale IDS_ACCEPT_LANGUAGES table; we
  approximate it with "tag, base, en-US, en", so e.g. a Swiss German locale
  gets `de-CH,de,en-US,en` where Chromium may list `de-DE` too.
- Gaps: DONE (`Accept-CH`/`Critical-CH` in acceptch.go, 2026-12-24;
  `Sec-Fetch-Site` across the redirect chain in `fetchMetadataSiteChain`,
  clienthints.go).

## Security posture (implemented)
- Size caps before buffering: body 50 MiB default (images 32 MiB,
  scripts/styles 16 MiB, per-request override), 256 KiB response headers,
  64 MiB serialized data: URLs, 20 redirects.
- Content-Encoding gzip/x-gzip/deflate (zlib or raw), br (internal/brotli)
  and zstd (internal/zstd, own RFC 8878 decoder, window capped at 8 MiB per
  RFC 9659, dictionaries rejected); `Accept-Encoding: gzip, deflate, br,
  zstd`. At most 2 nested layers; decompressed output capped by the body
  limit and aborted when > 10 MiB and > 100x the compressed size (whole
  bodies: br/zstd are handed min(limit, ratio cap) as their output cap, so
  they stop without allocating past it; streamed bodies: the incremental
  readers are capped at the limit and Stream checks the ratio per chunk).
- HTTP/2: the default transport negotiates h2 via ALPN
  (ForceAttemptHTTP2, needed because of the custom dialer/TLS config) and
  falls back to HTTP/1.1. Body caps and the Fetch timeout apply per stream
  (tested: a stalled or oversized stream fails alone, the shared
  connection survives). The 256 KiB response header cap also applies, but
  an oversized h2 header block is a connection error (HPACK can't be
  resynchronized), which only affects that server's own connection.
  `Response.Proto` reports the protocol. Alt-Svc is ignored (no HTTP/3).
- HSTS (hsts.go): built-in preload list (Chromium's list plus the
  curated hsts_preload.txt, generated into hsts_preload.gz; see "TLS
  trust" below) plus Strict-Transport-Security learned only from https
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
- Cookies: own CookieJar (public-suffix checks, a Domain attribute must
  share the host's registrable domain incl. the PSL private section, 4 KiB
  per cookie, 400-day max age, Secure/HttpOnly/SameSite (Lax by default),
  __Secure-/__Host-/__Http-/__Host-Http- prefixes, "leave secure cookies
  alone"). Limits as Chromium's CookieMonster: over 180 per registrable
  domain the domain is purged to 150 by Priority attribute, Secure-ness
  and recency with quotas; over 3000 in all the jar is purged by 300,
  first of cookies unused for 30 days, then from the registrable domains
  holding the most cookies (Chromium has no hard cap there). HttpOnly is
  recorded; DocumentCookie / SetDocumentCookie implement document.cookie
  semantics for webapi.
- HSTS dynamic store: at most 64 entries per registrable domain and 10000
  in all, evicting from the domains holding the most entries. A flood
  from 10000+ distinct registrable domains can still flush other entries
  (Chromium's store is unbounded).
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
- DONE (2026-12-23): DNS-over-HTTPS via package doh and
  `NetworkState.SetResolver` (resolver.go).
- Fetch buffers whole bodies; FetchStream streams them (Live: from the headers on); no progress API, no Range requests.
- CORS and CSP live in internal/secfetch and internal/csp
  (IsForbiddenRequestHeader is provided here); Sec-Fetch-* headers are
  done (clienthints.go).
- HTTP cache: memory, optionally backed by profile.DiskCache; no
  stale-while-revalidate, no request coalescing of concurrent identical
  fetches, s-maxage ignored (private cache). Unsafe-method invalidation
  of same-origin Location/Content-Location (RFC 9111 §4.4, safe OPTIONS
  excluded): DONE (2026-12-25, isolation.go/http.go).
- Cookie jar persistence lives in package profile; Partitioned (CHIPS)
  done (cookiepartition.go); 2-minute "Lax+POST" exception for
  default-Lax cookies: DONE (2026-12-25, cookies.go). Request for
  profile: persist `Cookie.Priority` (cookies.json drops it, so restored
  cookies are medium priority).
- URL parsing: DONE (2026-12-23, switched to internal/whatwgurl; see
  "URL parser" below).
- HTTP authentication (401 Basic/Digest) and Basic proxy authentication:
  DONE (httpauth*.go).
- MIME sniffing: MP3 without ID3 (WHATWG mimesniff §6.2.1): DONE
  (2026-12-25, mime.go). Feed (RSS/Atom) detection inside "text/html" is
  intentionally skipped (matches Chrome).
- about: supports only about:blank (about:srcdoc is the engine's job).


---
## Security review requests (2026-12-22, from docs/security-status.md top 10)
- [Top 1] DONE (2026-12-22): file: documents have opaque per-document origins (internal/origin), `fileAllowed` refuses DestEmpty (fetch/XHR) from file: documents, and page-initiated file: loads never reach protected paths (profile dir, default data dir, /proc, /sys, /dev; lexical, symlink-resolved and opened-file checks: filepolicy.go). Symlinks are still followed elsewhere (Chrome does too; the opaque origin makes embedded files unreadable).
- [Top 2] DONE: Transport MaxConnsPerHost=6 and loader-wide caps (pools.go: 6/host/pool, 64/host, 256 total) plus webapi's per-page request scheduler (webapi/netbudget.go).
- [Top 7] DONE (2026-12-22): Fetch bad ports on every hop, local network access decided on the connected IP in the dialer (four class transports with separate pools), cloud metadata blocking, `AllowPrivateNetwork` option (localnet.go). Strict egress mode (`StrictEgress`, `SetStrictEgress`, `-strict-egress`): DONE.
- [Top 10, netload half] DONE (2026-12-22): `Loader.DialWebSocket` (websocket.go) with the same policy, proxy (CONNECT) and bounded handshake; webapi switched `wsConnect` to it (DONE, webapi/network_ws.go).

## Local network access: known limits
- `Response.AddressSpace` reports the address a response came from; the
  engine records it per document and passes it as
  `Request.InitiatorAddressSpace` (webapi through its `AddressSpacer`
  host hook). Requests without it fall back to the initiator URL's host
  and the loader's host records; hostless initiators (about:, data:)
  are then public. Documents loaded through a proxy have no recorded
  space (public).
- Through a proxy only IP-literal/localhost targets are checked (every
  WHATWG IPv4 spelling included).
- Host records are per Loader and bounded (16384 names, FIFO eviction): a
  page that makes the loader connect to more names than that can make it
  forget that a host was public. Documents keep the space recorded at
  commit, so this only affects callers that pass no space.
- No permission prompt (Chrome's LNA asks); blocked requests just fail.


## Request from webapi: streaming bodies for script fetches (2026-12-22)
webapi's per-page network budget (webapi/netbudget.go) must reserve a
request's whole body limit before it starts, because netload buffers the
body and webapi sees no byte until Fetch returns. A body reader (or a
per-request callback `Request.OnBodyBytes func(n int) error` called as
bytes are read, whose error aborts the read) would let webapi charge
the bytes actually received and apply backpressure, instead of shrinking
the limits of concurrent requests.
(done 2026-12-23 by webapi itself with `Request.Live`, see below: fetch()
bodies are streamed and charged chunk by chunk; XHR stays buffered.)

## Requests from webapi (fs-webapp, 2026-12-23): Live streams
webapi made one self-contained change here for streaming fetch() bodies
and EventSource (netload/live.go, live_test.go; `secfetch.Request.Live`
passes it through):
- `Request.Live`: FetchStream returns at the final response's headers
  (prefix 0: `streamHop(..., live)`), the fetch timeout is a fetchTimer
  that is stopped once the headers are in (`Stream.liveHeadersIn`; a
  timer that already fired closes the stream with ErrTimeout), a
  truncated body ends with io.ErrUnexpectedEOF (strictEOF).
- Size: the streamed part is capped only by an explicit
  `Request.MaxBodySize` (`liveStreamLimit`; else 1<<62); the
  destination default does not apply, including the
  `hresp.ContentLength <= limit` streaming condition (http.go). Bodies
  read whole (nested codings, cache hits, redirect bodies) keep the normal
  limit. The decompression ratio check applies. The consumer bounds what
  it keeps (webapi: 512 KiB read-ahead per fetch body, SSE line/event cap).
- Caching is unchanged (the caller's cache mode decides: EventSource uses
  CacheNoStore, fetch() bodies are stored when complete and cacheable).
- `readPrefix(0)` returns nil without allocating.
Please keep these semantics if stream.go/netload.go are reworked.

## Note from engine (Neon review, 2026-12-23)
Added `Response.Method` (the method of the final HTTP request, after
301/302/303 POST->GET rewriting; set in `http.go`). engine uses it so a
redirected POST is not recorded (and later resubmitted) as a POST of the
final URL.


## Independent review (Neon) findings (2026-12-23)
Report: ~/.cache/neon/rv-netload/report/REPORT.md. Regression tests in
neon_review_test.go (and engine/addrspace_test.go, internal/origin).
- HIGH-1 (about:srcdoc/blank/data: frames took the top-level page's
  address space): fixed. `initiatorSpace` no longer falls back to
  TopLevel: a hostless initiator without an explicit space is public.
  The engine fixes each document's space at creation/commit
  (engine/addrspace.go: inherited from the creator for about:blank/srcdoc,
  public for data:) and passes it on every request, also through
  secfetch and webapi (`AddressSpacer`, workers inherit their creator's).
  Tests: TestNeonNestedFrameAddressSpace, engine
  TestAddressSpaceInheritedByFrames.
- HIGH-2 (redirect of a browser-initiated navigation into cloud
  metadata): fixed; hops after a redirect are never classBrowser
  (classPage: metadata refused). TestNeonRedirectToMetadata.
- HIGH-3 (numeric IPv4 spellings bypassing the proxy-path check): fixed;
  `ParseURL` canonicalizes WHATWG IPv4 numbers (after IDNA) and refuses
  other hosts ending in a number; `hostAllowed`, `HostAddressSpace` and
  the dialer's literal check parse them too (`hostIP`).
  TestNeonNumericIPv4Hosts.
- HIGH-4 (file: TOCTOU symlink swap): fixed structurally; guarded loads
  open the checked, resolved path component by component through os.Root
  with a no-follow stat compared (os.SameFile) at every step
  (`openResolved`); a file or a parent directory swapped for a symlink
  fails with ErrProtectedPath. A path that did not exist at check time is
  not opened. TestNeonFileTOCTOURace, TestFileProtectedSwap.
- HIGH-5 (HTTP cache shared across network classes): fixed; the cache
  partition includes the network class (`netClass.cacheTag`), like the
  connection pools. Entries also record the server's address space.
  TestNeonCacheAcrossNetClasses.
- MEDIUM-1 (host-record eviction re-recording a public host as
  loopback): fixed for engine/webapi documents, which now carry the space
  recorded at commit (more public of `Response.AddressSpace` and the host
  record); the host records stay as the fallback for callers that pass
  no space. TestNeonResponseAddressSpace, engine
  TestDocumentAddressSpaceFixed.
- MEDIUM-2 (data race on the conn variable in the AfterFunc closures):
  fixed (closures capture the raw connection). Reproduced with -race:
  TestNeonWebSocketCancelDuringTLS.
- MEDIUM-3 (cache size: 304 header growth, uncounted Vary/URL): fixed;
  `entrySize` counts URL, header and Vary bytes, storing checks the
  whole entry against MaxEntryBytes, `freshen` drops an entry that grew
  past it and evicts to MaxBytes. TestNeonCacheSizeAccounting.
- MEDIUM-4 (nil request panic in wsConnect, raw request-line injection):
  fixed; errors from http.NewRequest are returned, host/path/query and
  the CONNECT address must be free of spaces/controls (ErrInvalidURL).
  TestNeonWebSocketURLValidation.
- MEDIUM-5 (private→loopback same-origin exemption): fixed (removed);
  TestLocalNetworkAccess case updated.
- LOW-1 (symlinks to /proc/self/exe, /proc/self/cwd): fixed;
  `checkSymlinkChain` checks every symlink target on the way against the
  protected roots. TestNeonProcMagicSymlinks.
- LOW-2 (special-purpose ranges; origin.Tuple("file")): fixed; 64:ff9b:1::/48
  (at least private), ::ffff:0:0:0/96, 2002::/16 (embedded IPv4),
  255.255.255.255 and 198.18/15 (private); Tuple("file") returns a fresh
  opaque file origin. TestNeonSpecialPurposeAddresses,
  internal/origin TestTupleFileIsOpaque.
- Suspected 1 (DialWebSocket without a deadline): fixed; the handshake is
  bounded by Loader.Timeout (default 60s) when ctx has no deadline.
  TestNeonWebSocketDefaultTimeout.
- Suspected 2 (per-page file: localStorage shared between opaque file:
  documents): not netload's; documented Chrome-like behaviour in
  engine/SECURITY.md, left as is.

## URL parser (internal/whatwgurl), 2026-12-23

- netload.Resolve/ResolveEncoding/ParseURL now run internal/whatwgurl (the
  WHATWG basic URL parser, shared with the URL API, Location,
  HTMLHyperlinkElementUtils, reflected URL attributes and dom base URLs) and
  convert the record with whatwgurl.URL.NetURL. *url.URL.Host is the record's
  serialized host, so policy checks and the dialer see the parser's host;
  FuzzResolveConsistency checks this. net/url cannot keep '|', '\', '^', '{',
  '}', a bare '%' or a '#' in a fragment unescaped in special URLs: NetURL
  percent-encodes them (the URL API strings come from the record and keep
  them). data: URLs up to the parser's 8 MiB input limit go through the
  parser; longer opaque ones (64 MiB cap) are split by hand with the same
  percent-encoding (splitOpaqueDataURL, FuzzDataURLSplit).
- URL security review fixes (2026-12-23): Origin, IsPotentiallyTrustworthy,
  siteURL, origin.FromURL and engine docAddrSpace read blob: inner URLs with
  whatwgurl.BlobInner (one parse, http(s) only); about: is trustworthy only
  for about:blank/about:srcdoc (webapi secureContext applies the top-level
  rule); requests are built with httpRequest (no String()/Parse round trip)
  and hosts net/http cannot send (netHostOK: '{', '}', '`', '"') are never
  dialed; cookies keep a host's trailing dot (example.com. is its own host);
  normHost trims every trailing dot. Tests: url_review_test.go.
- Needs elsewhere:
  - css (parser.go ResolveURL, compute.go resolveURL) resolves url() with
    net/url's ResolveReference, which reads "\\host\x" as a path and
    "https:x" as absolute; loads re-parse the result with netload, so policy
    and dialer still agree, but the resolved URL can differ from the WHATWG
    one. Use whatwgurl.ParseNetURL there (css owners).
  - engine: no test covers isSecureContext of nested frames (data:/srcdoc/
    blob: iframes, popups) through a real frame tree; webapi tests cover the
    document-URL part only. secure-contexts/ WPT is not in a suite.
  - html (tokenizer.go numericCharRefEnd): numeric character references to
    C0 controls ("&#xE;") are dropped (isStripped) unless keepCtrl; the HTML
    standard keeps them. url/percent-encoding.window.html (3 subtests).
  - webapi/frames.go: functions of a detached frame throw "the window of this
    function is closed"; urlpattern-detached-frame-regexp.html (4 subtests)
    expects them to keep working.
  - engine stores document URLs as *url.URL (NetURL form); location.href of a
    URL with '|' in its path shows "%7C" (Chromium shows '|').
- Request-target encoding (news dogfix, 2026-12-23): NetURL left RawPath
  empty unless the path had a %-escape, so net/url re-escaped sub-delims the
  URL Standard keeps: "filters:format(png)" went out as "format%28png%29"
  and every francetvinfo/thumbor image was a 404. NetURL now sets
  RawPath/RawFragment whenever net/url's own escaping differs. Differential
  test TestRequestTargetMatchesURLSerialization (all printable ASCII bytes,
  escapes, non-ASCII, 3000 random paths) compares the written request line
  with the record's path+query. Chromium 156 (raw-path server) also sends
  '|' and '^' in paths as %7C/%5E, as we do. Remaining difference: a '%'
  that starts no escape goes out as "%25" (Chromium sends it as is); net/url
  can only express it with Opaque, which other code reads as "opaque URL".

## Page-load latency (load-pipeline, perf round, 2026-12-23)
- Shared connection pools (localnet.go transportClasses, http.go doShared):
  a navigation (browser or page class) first tries the pool of the
  stricter class its subresources will use (public > private > page, from
  the host's known address space); a dial refused by that class's address
  rules (ErrLocalNetworkAccess/ErrCloudMetadata, nothing sent) falls back
  to the next class and finally the request's own. The cache partition
  stays the request's class. Before, every page paid a second TCP+TLS
  handshake for its own subresources (www.amazon.fr: 3 dials -> 1).
  Tests: connshare_test.go.
- Multiplexing hints (connhints.go): origins that negotiated h2 (ALPN at
  GotConn, or a response's protocol) are recorded; `Loader.Multiplexed(u)`
  lets the engine scheduler lift the per-host cap of six.
- Streaming (stream.go): `FetchStream` returns at the headers plus the
  first bytes (the 1445-byte sniff window unless the Content-Type gives an
  HTML/XML type with a charset, plus whatever has already arrived, up to
  16 KiB: a small document comes in one piece and parses without
  yielding, as before); `Stream.Next` yields the decoded rest
  under the body limit, the ratio limit and the fetch timeout (which keeps
  running until Close); a complete cacheable body is stored at the end.
  `TextDecoder` decodes a byte stream incrementally (split sequences, BOM).
  br and zstd stream too (network-latency round, below); only nested
  codings are read whole. This also gives webapi a body reader for the
  request above.
- Ideas not done (measure first): RFC 9218 `Priority` request headers
  (done since for Chromium identities: "HTTP/2 connection shape"), HTTP/2
  connection coalescing across hosts sharing an IP and certificate
  (x/net/http2 does not). Done since: see "Network latency" below.

## Network latency (netlat round, 2026-12-23)
- Streaming br/zstd: `brotli.Reader` (internal/brotli/reader.go: state
  machine over meta-blocks/commands, window ring grown lazily up to the
  stream's window + 64 KiB, literals/copies/uncompressed blocks produced
  in pieces, returns output as soon as the buffered input is used up, so a
  flushed prefix decodes before the rest arrives; the bit reader never
  reads ahead for bits it does not need) and `zstd.Reader`
  (internal/zstd/reader.go: block by block, history compacted to the
  frame window, grown by doubling, incremental XXH64). Both cap the output
  (the body limit; Stream adds the ratio limit per chunk), report
  truncation as ErrTruncated+io.ErrUnexpectedEOF (rendered like truncated
  gzip) and source errors as is. Differential fuzz targets FuzzReader
  (both packages) check them against the whole-buffer decoders under any
  chunking. Navigations send `gzip, deflate, br, zstd` again. The
  whole-body path (decodeContent) still uses the whole-buffer decoders.
- Resource hints (preconnect.go; engine/hints.go): `Loader.Preconnect`
  dials (+TLS) in the dialer of the first transport class the document's
  requests will try and parks the connection under (server, partition)
  for warmIdle (10s); a request arriving while the preconnect runs waits
  for it; 16 parked and 8 in flight per class; http(s) only, Mixed
  Content/HSTS/bad ports/proxy/opaque-partition checks first; every dial
  passes the class's address rules. `PrefetchDNS` fills the DNS cache.
  The engine takes them from markup (preload scanner and connected
  `<link>`), and from `Link` response headers of documents (RFC 8288
  parser, 8 KiB / 32 links), 6 preconnects and 16 prefetches per document,
  each origin once (per credentials mode).
- DNS cache (netstate.go `DNSCache`, in `NetworkState`): keyed by
  (network partition, host); 60s for answers (the system resolver gives
  no TTLs; Chromium also keeps system-resolver answers a minute), 10s for
  NXDOMAIN, failures/timeouts not cached; 1000 entries (expired first,
  then random); concurrent lookups of a key share one query (detached
  from the first caller's cancellation, 15s cap); 32 lookups at once;
  partition "" (opaque top-level) bypasses it. The dialer now resolves
  itself (cache in front of `LookupIP` or `net.DefaultResolver`) and races
  the host's addresses (RFC 8305, happyeyeballs.go, 2026-12-24: families
  alternating, the next address 250ms after the previous attempt started
  or at once when one fails, 15s for the whole race; the browser's own
  clients, `netload.DialContext`, race the same way); the address checks
  run before each attempt and again in ControlContext on every connect.
  When every address fails the error is the first failure and names how
  the others ended (`raceError`): without IPv6 the first failure is
  always "network is unreachable", whatever happened to IPv4. Last
  working address/family remembered per (partition, host) in
  `NetworkState.addrPrefs`: DONE (2026-12-25, happyeyeballs.go/localnet.go).
  Left: no Resolution Delay (the resolvers answer with both families at
  once), and the WebSocket fallback dialer of a loader with a custom
  Client (websocket.go) still lets net.Dialer pick.
- TLS session resumption: class transports set `DialTLSContext`
  (guardDialer.dialTLS, the transport's TLSClientConfig, own handshake
  timeout); the session cache view is per network partition
  (`TLSSessionCache`, one LRU of 1024 keyed by partition, port,
  destination IP, privacy mode, UA identity and server name); off when
  `NetworkState.TLS` is nil (private profiles). Proxied requests are
  TLS'd by the transport through the tunnel, without resumption.
- Network partition key (`netPartition`): top-level site + " cross-site"
  when the frame (or iframe target) is another site; mirrors Chromium's
  NetworkAnonymizationKey. Destination IP and privacy mode in the TLS
  session key: DONE (2026-12-25, localnet.go/resolver.go).
- Profile: one `NetworkState` per profile (`ConfigureLoader` sets
  `Loader.Net`), without TLS resumption for in-memory profiles;
  `Profile.ClearNetworkState` (also from ClearSiteData/ClearAllSiteData and
  the settings page's "cookies" clearing) empties both caches and closes
  idle and preconnected connections of the loaders registered (weak refs).
- Partitioned connection pools (pools.go, follow-up round): one
  http.Transport + guardDialer per (network partition, network class,
  credentialed or not), so idle and open connections, HTTP/2 sessions,
  preconnected connections, DNS answers and TLS sessions are never shared
  across top-level sites, between a site and its cross-site frames, or
  between credentialed and uncredentialed requests (Chromium's privacy
  mode; TLS sessions are keyed by it too). The dialer takes its partition
  from the pool, not the request, so a dial can no longer be handed to a
  request of another partition. Bounds: 48 pools (LRU; unused 5 min ->
  retired: idle connections closed, the rest close when idle), 6
  connections per host per pool (MaxConnsPerHost, Chromium's per-group
  limit), 32 per host over all pools and 256 in total per loader (at a cap
  the idle connections of retired and least recently used pools are
  closed first, then the dial waits). Opaque top-level sites get pools
  that keep nothing (DisableKeepAlives). Clear retires every pool.
  Preconnect honours crossorigin (anonymous warms the uncredentialed
  pool). WebSockets dial through their partition's dialer.
  `NetworkState.CloseConnections` (Profile.Close) and
  `Loader.CloseIdleConnections` (engine Page.Close for a loader the page
  made itself) close every partition's idle and preconnected connections.
  Note the per-pool cap of 6: a page holding 6 hanging requests to one
  HTTP/1.1 host stalls its further requests there (as in Chromium);
  engine/netlimits_test.go TestWebGoroutineLeakAfterClose was changed
  to hang its 320 requests on a second server for that reason.
- Left:
  - Per-loader state still shared across partitions: `muxHosts` (origins
    seen speaking HTTP/2: a scheduling hint for the engine) and
    `hostSpaces` (address space a host name was reached at, used to pick
    the transport class). Neither carries a connection or a secret, but a
    page could time the difference; partition them if it matters.
  - The HTTP cache partition key (cachePartition) and the network
    partition differ in form (top + frame site vs top + cross-site bit);
    fine, both follow Chromium.
  - Preconnect does not open a second socket for HTTP/1.1 servers
    (Chromium may), and the transport's own dial is not joined with a
    preconnect that starts after it.
  - No TTLs from the OS resolver (doh.Resolver returns real TTLs,
    clamped 10 s..10 min; see the TLS/DNS decision below).
  - The brotli Reader is ~1.5x slower than Decode (580 vs 890 MB/s on
    the html vector, laptop: per-literal ring writes); fine for documents.

## Decision: TLS and DNS on macOS and Windows (2026-12-23)
Use our implementation where it is the more secure one.
- TLS: keep Go crypto/tls (memory-safe record and handshake parsing in our
  process) rather than SChannel or Network.framework. Certificate
  verification already goes through the OS verifier on both systems (Go's
  default for SystemCertPool), which gives enterprise roots and policy
  plus revocation; keep that.
- DNS: keep the OS resolver (Go's default without cgo: libSystem on macOS,
  GetAddrInfoW on Windows). The pure-Go resolver is not more secure there:
  it has no system configuration source, so it would bypass VPN split
  DNS, system DoH/DoT and mDNS and send queries in the clear to whichever
  server it guessed. The OS resolver parses responses in a system service,
  not in our process. Reconsider if we add our own DoH (memory-safe and
  encrypted).

## Request from engine (secfix load budgets, 2026-12-23)
- Every HTTP-cache hit copies the cached body (http.go cache read path),
  so N fetches of one cached 8 MiB response hold N copies. The engine now
  caps the bytes a document receives (engine/fetch.go docBytes) and the
  unconsumed preloads it keeps (engine/preloadbudget.go), but sharing the
  cached bytes (immutable []byte handed out read-only) would remove the
  amplification at the source.

---
## Privacy settings knobs (settings agent, 2026-12-23)
- `CookieJar.SetThirdPartyBlocker(func() bool)`: when it returns true,
  cookies are neither sent, stored nor visible to document.cookie when the
  request's/document's SiteForCookies is cross-site with the cookie URL
  (top-level navigations stay first-party). Set by
  `profile.ConfigureLoader` from `Prefs.ThirdPartyCookies == "block"`.
  CHIPS (`Partitioned`), Total Cookie Protection, per-site exceptions
  and Storage Access API grants: DONE (cookiepartition.go,
  profile/privacy.go).
- `Loader.GPC func() bool`: true adds `Sec-GPC: 1` to every http(s)
  request and WebSocket handshake (set from `Prefs.GPC`).

## Request from platform (macOS/Windows VM test, 2026-12-23)
- DONE (platfix): `defaultDataDirs` is now `appdirs.ProtectedRoots()`
  (internal/appdirs, shared with profile): native profile and cache
  folders plus the old `~/.local/share` location.
- (old) `defaultDataDirs` (filepolicy.go) mirrors `profile.DefaultDir`, which
  uses `~/.local/share/browser-go` on every OS. When profile moves to the
  native locations (see profile/TODO.md: `~/Library/Application
  Support/browser-go` on macOS, `%LOCALAPPDATA%\browser-go` on Windows),
  the protected-path list must follow.

## Content blocking (contentblock agent, 2026-12-23)
- `Loader.Blocker` (blocker.go) is asked before every http(s) fetch and
  redirect hop (http.go), WebSocket dial (websocket.go) and
  preconnect/dns-prefetch (preconnect.go); a true answer fails with
  `ErrBlockedByClient` before DNS, cache or connection. Keep these hooks in
  place when refactoring those files. Not hooked: file:, data:, blob:
  (never blocked by design).

## Downloads (feat-downloads, 2026-12-23)
- download.go: Request.Download and Stream.ContinueAsDownload/RawBytes for
  package download (see ARCHITECTURE.md netload contract). Navigation
  streams now use an extendable fetch timer (fetchTimer) instead of
  context.WithTimeout; keep that when refactoring Fetch.

## Media streams (media pipeline agent, 2026-12-23)
- `<video>/<audio>` downloads (webapi/media.go startFetch, Dest=DestMedia,
  FetchStream) run under the loader's whole-fetch Timeout (60 s): a long
  progressive download is cut and resumed with `Range: bytes=N-` (up to 8
  times); a server without range support loses the rest. Wanted: for
  DestMedia streams an idle (no bytes for N s) timeout instead of a
  whole-fetch one, as Chromium's media loader has no total timeout.
- Media requests carry `Range: bytes=0-` like Chromium (206 responses);
  check that the HTTP cache stores and serves them (not verified).
- Security review CK-1..CK-3 (fixed on the webapi side): `<video>/<audio>/<track>` requests now
  carry the document as Initiator, TopLevel and InitiatorAddressSpace (they used the `<base>` URL
  and no TopLevel). Hardening asked by the review, for netload: in `cookieContext` treat a
  non-document request with an Initiator but no TopLevel as cross-site (only requests with neither
  are browser-initiated), and make `cachePartition` (http.go) fail closed the same way. A
  `DestTrack` destination would give `<track>` its Chromium `Sec-Fetch-Dest: track` (it uses
  DestEmpty now).

## Requests from LEAD-PC / ICE (WebRTC, 2026-12-23; design e.5)
- `Blocker` kind `webrtc` (STUN/TURN server URLs named by a page are checked against the content
  blocker before any packet is sent).
- Access for the real `rtc.Net` (rtc/pc/netreal.go): the loader's resolver with its partitioned
  state, the configured proxy (to switch ICE to TURN-over-TCP/TLS through CONNECT), and the
  bad-port list and private/loopback address-space checks of localnet.go as exported helpers, so
  WebRTC applies exactly the same rules (checked on the resolved IP at connect time).

## Observer (observer.go)
- `Loader.Observer` was added for the built-in MCP server's network
  inspection (package agent). It wraps `Fetch` only: WebSocket handshakes,
  preconnects and the redirect hops inside one Fetch are not reported
  individually (the Response's URLList has the chain), and request headers
  are the caller's (netload adds cookies, UA, client hints later).
  ObserveFetch can fail a fetch before it starts (the agent's offline
  emulation); WebSockets and preconnects are not affected by that.
- `StreamObserver` (optional, fs-console 2026-12-23): after done, every
  observed response gets `ObserveStream(resp, streamed)`; for a streamed
  body (FetchStream, Live fetch()/EventSource bodies) the returned tap sees
  each later chunk from `Stream.Next` and the end once (from `Close`,
  which Next calls at the end): io.EOF, io.ErrClosedPipe for a reader
  that stopped, or the error. Without it the agent recorder (MCP
  browser_network, about:inspect) kept no body for live fetch() responses.
  Taps are recovered on panic. A stream continued with
  ContinueAsDownload keeps its tap (the agent only counts bytes past its
  cap). Still missing for exact "Copy as cURL": the final sent request
  headers (Cookie, UA, Accept*, client hints, cached Authorization).

## Containers and the partition key (fs-containers, 2026-12-23; for fs-privacy)
- Containers (profile/containers.go) need no new key in netload: every container profile has its
  own CookieJar, HSTS, Cache (+ disk store), NetworkState, and the UI gives each container its own
  Loader (ui/containers.go newContainerLoader), so pools, muxHosts, hostSpaces, DNS and TLS caches
  are separate objects. The effective partition is (container, top-level site) by construction:
  the top-level-site partitioning inside netload (cachePartition, netPartition, cookie
  partitioning) applies unchanged within each container. Proposal to fs-privacy: keep the
  partition key type a plain top-level-site string (or struct) without a container field; if a
  process-wide store keyed by partition is ever added outside Loader/Profile objects, prefix it
  with `profile.Profile.Namespace()` ("" for the regular profile), as webapi does for
  BroadcastChannel/Web Locks and engine for the JS code cache.
- Open: `Loader.Auth` (HTTP auth cache) is per loader, so per container; `AuthPrompt` is not yet
  copied to container loaders by the UI (add it in newContainerLoader once the UI sets it).

## Cookie partitioning and HTTPS-Only (fs-privacy, 2026-12-23)
- The partition key is the top-level site only; CHIPS (2024) adds a cross-site ancestor bit
  (A embeds B embeds A keeps the A-in-B frame apart). We use A's unpartitioned jar there, as Firefox.
- HTTPS-Only has no HTTPS-First style fallback timer: a host that drops port 443 makes the upgraded
  navigation wait for the dial timeout before the interstitial shows.

## Secure DNS and ECH (resolver.go, package doh; 2026-12-23)
- Done: `NetworkState.SetResolver` (doh installs it per profile), TTLs from
  the resolver (clamped 10 s..10 min) in the partitioned DNS cache, ECH
  from the host's HTTPS record on port 443 with retry-config and
  "securely disabled" handling, ALPN narrowed to the record's list.
- Gaps: HTTPS records are looked up for the host name only (port 443);
  `_port._https` names, AliasMode and ServiceMode targets other than "."
  are not followed. An HTTPS record does not upgrade http:// navigations
  (Chromium does). The server's ECH retry configs are used for one
  connection but not stored back into the cache. No ECH (or HTTPS
  records) with the system resolver: Go's resolver has no HTTPS type
  lookup. Proxied requests never use ECH.
- Gaps: no OS network-change notification, so "with fallback" retries DoH
  after 30 s rather than on a network change; Windows search domains are
  not read (resolv.conf only), so company names on Windows need the
  settings list.
- Possible: offer secure DNS in the strict first-run posture
  (engine/welcomepage.go) once the owner decides a third-party resolver is
  acceptable by default (it is off now: "no cloud lookups unless asked").

## Requests from contentblock (blocker review, 2026-12-23)

- Preconnects ask the Blocker with `context.Background()` (preconnect.go,
  around L176): pass the caller's ctx so the document's contentblock Page
  (contentblock.WithPage) is there; rules with `$domain=`/`$third-party`
  are decided without it today.
- fetchHTTP asks the Blocker before the mixed-content / HSTS upgrade:
  rules written for `https://` (`|https://ads.example/`) miss requests
  that are upgraded afterwards. Upgrade first, then ask the Blocker with
  the final URL (or ask again after an upgrade).
- No destination for pings: sendBeacon and `<a ping>` would need e.g. a
  `DestPing` (or an initiator type) so contentblock can apply `$ping` /
  `$beacon` rules (it maps the destination to TypePing in typeFor).
- Redirect stubs (BlockResult.Resource, `$redirect=`) are served before
  the mixed-content block and the bad-port check: an `http://` script on
  an https page, or one on port 25, gets a 200 stub instead of the
  network error it would get unblocked. Run those checks first (a
  request that would fail anyway needs no stub); keep the stub's CORS
  answer as is.
- One rewritten fetch (BlockResult.Rewrite, `$removeparam`) logs twice
  in the contentblock request log: "parameters removed" for the
  original URL, then "allowed" when the rewritten URL is asked again.
  Skip the second Blocker query for the URL a Rewrite produced (or pass
  a flag so contentblock does not log it).
- HTTP authentication (httpauth*.go) leftovers: Digest (and NTLM/Negotiate)
  for proxies (only Basic is answered; Digest would need per-request
  Proxy-Authorization instead of the proxy URL's userinfo); WebSocket
  dials through a proxy (websocket.go) use only the environment's proxy
  userinfo, not AuthCache; Digest auth-int is refused; the auth cache is
  not partitioned by top-level site (credentials are only ever sent in
  first-party contexts instead).

## Custom trust anchors for test servers (vc-infra, 2026-12-23)

- There is no flag or profile setting to trust an extra CA. The lab's
  self-hosted videoconferencing servers (Jitsi, BigBlueButton) use a private
  test CA, so WebRTC interop runs need one. Wanted: a `-extra-ca FILE` flag
  (PEM bundle, appended to the system pool, never replacing it) plumbed into
  every TLS client config netload builds (class transports, the localnet
  guard dialer, websocket.go including its proxied `tls.Client` path,
  preconnect), and ideally a per-profile setting with the same effect.
  Optionally a test-only `-ignore-certificate-errors-spki-list` equivalent
  (SHA-256 SPKI pins) to match Chromium's interop flag.
- Workaround today, Linux only: Go's crypto/x509 honours
  `SSL_CERT_FILE=/path/ca.pem SSL_CERT_DIR=/etc/ssl/certs` (file plus the
  normal system dir), which works because netload leaves `RootCAs` nil. It
  does nothing on macOS/Windows (platform verifier).
- Done (2026-12-23, trust.go): `-extra-ca FILE` (`SetProcessExtraRoots`)
  and per-profile roots (`NetworkState.SetExtraRoots`, about:settings
  Advanced > Trusted certificates, profile/trustedcerts.go), added to
  `x509.SystemCertPool()` (never replacing it) in the class transports
  (direct and proxied TLS), the guard dialer, wss and the HTTPS-proxy
  TLS of websocket.go; preconnect goes through the guard dialer. Changing
  the set clears TLS sessions and closes connections. Hosts verified only
  through an added root are reported (`VerifiedByAddedRoot`, the site
  information line). Tested against the lab's private-CA server.
  Left: the DoH client (doh) does not use added roots yet (a home DoH
  server with a private CA needs its own RootCAs: doh.Config.RootCAs
  exists); no SPKI-pin flag (`-ignore-certificate-errors-spki-list`).

## Cross-site isolation (isolation.go, 2026-12-23, privacy review)
- Done: `Request.CrossSiteAncestor` (also `secfetch.Request.CrossSiteAncestor`,
  passed to every hop and the preflight): the initiating document or an
  ancestor frame is cross-site with the top-level site, or its origin is
  opaque. Such requests carry no SameSite Strict/Lax cookies, no
  preemptive HTTP auth, and get a cross-site cache ("xs:" frame marker)
  and network partition. about: initiators without the flag still count
  as the top-level document's own (the engine must set the flag).
  **engine needs**: set `CrossSiteAncestor` in `docState.subRequest`,
  frame navigations, workers, beacons, WebSocket/EventSource and the
  secfetch requests (fetch/XHR) from the frame-chain walk that
  `document.cookie` already does, and for sandboxed (opaque) documents.
- Done: subresource/frame redirect chains through another site lose
  SameSite Strict/Lax on the later hops (`Request.crossSiteChain`).
- Done: unsafe-method invalidation only in the request's own cache
  partition (`Cache.invalidateIn`; disk store via `Delete` per class).
- Done: Strict-Transport-Security honoured only for top-level navigations
  and requests of the top-level site's own documents to its own site
  (`hstsHeaderAllowed`): no third-party HSTS supercookies.
- Done: requests of opaque top-level documents (data:, file:, about:)
  neither read nor write the HTTP cache.
- Done: the CORS-preflight cache moved from a process global in
  internal/secfetch to the profile's `NetworkState` (`Loader.Preflights`,
  `PreflightCache`), keyed by network partition + origin + URL +
  credentials; opaque origins and opaque partitions are never cached;
  `NetworkState.Clear` empties it (`secfetch.ClearPreflightCache` is
  gone). **profile needs**: clear paths that should forget preflights
  call `NetworkState.Clear` (they already do for DNS/TLS).
- New: `HSTS.RemoveSite(site) int` (dynamic entries of the registrable
  domain and its subdomains). **profile needs**: call it from
  `Profile.ClearSite`.

## External TLS fuzzing findings (2026-12-24, tlsfix)

- Done: generation-stamped pools/preconnects/TLS sessions
  (`ErrNetworkChanged`), ECH fails closed after an attempt (oversized or
  unusable retry lists), resolver ECH lists checked against crypto/tls
  (`echUsable`: unusable = no ECH), wss: through `dialTLSProtos` (ECH,
  `tlsHandshakeLimit`), typed TLS failures (`TLSError`, `IsTLSError`),
  HSTS-covered redirect back is no `HTTPSOnlyError`, added-root note for
  IP literal hosts (`noteIPVerified`).
- Open: through an env proxy, http.Transport does TLS itself and its
  `VerifyConnection` sees no ServerName for IP literals, so
  `VerifiedByAddedRoot(ip)` stays false there (the direct path is fixed).
- Open: Windows reports a refused connection as WSAECONNREFUSED, which
  `errors.Is(err, syscall.ECONNREFUSED)` does not match; the engine error
  page says "Unable to load page" instead of "Unable to connect" there
  (it never matched before either). A per-OS helper here would fix it.
- **webapi needs** (already listed): `wsConnect` switching to
  `Loader.DialWebSocket` gets ECH and the handshake bound for free.

## Android (android-fixes, 2026-12-24)
Under the Android shell (`internal/androidenv.Active()`; the x86_64
build is GOOS=linux, so never test runtime.GOOS):
- file: (filepolicy_linux.go): openResolved walks with O_PATH|O_NOFOLLOW
  directory handles (fstat of each descriptor), since untrusted_app may
  search "/" and /data but not open them for reading (os.OpenRoot did).
  Desktop Linux keeps the os.Root walk.
- DNS (androiddns.go): net.DefaultResolver dials the active network's
  DNS servers (androidenv.CurrentNetwork, read per query). Android
  Private DNS strict ("hostname") = DoT to that host on 853 for every
  system lookup (Go's resolver frames stream connections like DoT;
  connections reused, the provider's own name looked up with plain DNS,
  failures never fall back to plain DNS). Opportunistic and off = plain
  DNS. The profile's secure DNS (doh) stays authoritative; only what it
  leaves to the system resolver reaches this.
- Trust (androidtrust.go): netload's TLS verifies against the Conscrypt
  APEX store (/apex/com.android.conscrypt/cacerts) when present, else
  /system/etc/security/cacerts, never both (bounded: 1024 files, 64 KiB
  each, 16 MiB). init sets SSL_CERT_DIR to the same directory for
  crypto/x509 users unless the shell set SSL_CERT_DIR/SSL_CERT_FILE.
- Not done: user-disabled system CAs (/data/misc/user/0/cacerts-removed:
  unreadable for apps), Android's opportunistic DoT, link-local IPv6
  DNS servers (androidenv drops the zone), flushing NetworkState DNS
  caches on a network change (only the DoT connections are reset).

## Stopped timers and closed pages (fixed 2026-12-24, soak harness)
- Since Go 1.23 a stopped timer stays in its P's timer heap until the
  runtime cleans it up, at the latest at its original deadline. The
  fetch timer's closure used to capture the context's cancel function,
  so a stopped 60 s fetch timer kept the request context, and the closed
  page behind it, alive. It now reaches cancel only through the
  fetchTimer, which `stop()` and the returned cancel func clear
  (download.go). Keep timer closures free of anything big: capture a
  small holder or a weak pointer.

## User-Agent client hints: Accept-CH and Critical-CH (2026-12-24)
- acceptch.go: an Accept-CH header on a top-level navigation response
  of a potentially trustworthy http(s) origin is remembered for that
  origin (in memory, at most 1000 origins, for the Loader's life, like
  Chromium's session-scoped store with no persistence). Requests whose
  top-level document is that origin then carry the high-entropy
  Sec-CH-UA-* hints it asked for: Arch, Bitness, Full-Version,
  Full-Version-List, Model, Platform-Version, WoW64, Form-Factors.
- Critical-CH: when the response names a critical hint that it accepts
  and the request lacked, a GET/HEAD navigation is retried once with
  the hints (fetchHTTP in http.go), only with a Chromium UA. The retry
  bypasses the HTTP cache (CacheReload for that hop only), so a first
  response stored without Vary does not answer it.
- The values must match navigator.userAgentData.getHighEntropyValues
  (webapi/uadata.go). Keep both in step when either changes.
- Not done: delegating hints to third-party subresources (the
  Permissions-Policy ch-* features), the Accept-CH HTTP/2 or HTTP/3
  frame, the ALPS settings, persisting the store in the profile, and
  clearing it with site data.
- Sec-CH-UA-Arch/-Bitness (2026-12-24): UAArchBitness reports "" for
  Android and iOS UA strings and under the Android shell, as Chrome on
  phones does; webapi/uadata.go uses the same function.
- HTTP/2 connection shape (2026-12-24, h2shape.go). Done: with a
  Chromium identity (the default, Chrome, Edge, custom "Chrome/"
  strings) HTTP/2 connections look like Chromium 156's. Akamai
  fingerprint `1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p` (was
  `2:0;4:4194304;5:65536;6:262464|1073741824|0|a,m,p,s`), Chromium's
  regular header order per request type (navigations, subresources;
  it replaces net/http's random map order), the RFC 9218 `Priority`
  header (HTTP/2 only, as in Chromium; from Sec-Fetch-Dest), RFC 7540
  priorities in HEADERS frames (Chromium's weights and dependency
  chain: a new stream depends on the newest open stream of the same or
  a higher priority), `:path` as an HPACK literal without indexing.
  The windows and table sizes are the transport's own
  (configureChromiumHTTP2: 6 MiB stream, 15 MiB connection, 64 KiB
  decoder table); h2ShapeConn wraps negotiated h2 connections in
  DialTLSContext, reorders the first SETTINGS frame (keeping its
  values, less MAX_FRAME_SIZE) and re-encodes header blocks with its
  own HPACK encoder; every other frame passes through byte for byte.
  Firefox, Safari, curl and wget identities get pools of their own
  (poolKey.h2) with net/http's shape. Left:
  - Connections through an HTTPS proxy are not shaped: net/http runs
    TLS inside the CONNECT tunnel without our dialer. They keep
    net/http's frame layout, with Chromium's window sizes and no
    Priority header.
  - No Firefox or Safari HTTP/2 shape (settings, pseudo-header and
    header order); those identities keep net/http's.
  - Urgency is per destination; Chromium's is per request (a
    render-blocking script is MEDIUM, a late image LOWEST, and it
    reprioritizes).
  - Chromium sends `Origin` on same-origin font fetches, with the
    stylesheet as Referer (the engine's font fetches do neither).
  - Chromium 156 lists `image/jxl` in its Accept headers; ours do not,
    since we do not decode JPEG XL and servers that negotiate formats
    would send it.
  - A request header block over 256 KiB fails the connection, with
    every stream on it, not just that request.
- Critical-CH restart (2026-12-24): Chromium restarts the navigation
  from the first URL of the redirect chain; fetchHTTP retries only the
  hop whose response had Critical-CH. Harmless; noted.
- Memory of response bodies (2026-12-24). Done: with a Store, the
  memory cache keeps 8 MiB of the bodies the Store holds too
  (Cache.MaxStoredBytes) and as much of entries without their body; a
  declared length no longer leaves a body in a buffer of twice its size;
  HTTP/2 read buffers are bounded to 64 KiB per connection. Left:
  - profile.DiskCache does not implement CacheStoreHolder yet
    (profile/TODO.md): a save the disk cache dropped becomes a miss once
    the body is let go.
  - A hit still copies the body (toHop), and storing copies it once for
    the memory cache and once more for the disk cache's write queue.
    Sharing one immutable buffer between the response, the cache and
    the queue needs every consumer of Response.Body to treat it as
    read-only (webapi hands bodies to scripts as ArrayBuffers).
  - Bodies without a usable declared length (compressed ones, over
    1 MiB) grow by doubling and keep up to half of their buffer unused
    while the response lives (a 10.2 MB script in a 16 MB buffer); the
    engine now drops script and style bodies once they are decoded, so
    what is left is short-lived.
  - MaxEntryBytes (8 MiB) keeps the largest bundles out of the cache
    altogether (bsky.app's 10 MB main script is fetched on every load).
  - A memory-only cache (private windows, no Store) may still hold
    64 MiB of bodies.
- Request contexts and net/http (2026-12-24, hopctx.go): the transport
  gets a context that holds nothing of the request's once the exchange
  is over, because it keeps contexts made from a request's with the
  requests it queued (connsPerHostWait, until a connection of the host
  closes). Whoever adds another way to hand a request context to an
  http.Transport (a second client, a Clone of the pools' transports)
  must go through newHopContext too; TestPooledConnectionKeepsNoRequestContext
  only covers httpHop. Not concerned, checked by reading: Preconnect
  and WebSocket dial without the transport; the DoH client's transport
  has no MaxConnsPerHost and is reached from a page request only
  through the hop context.

## Request contexts held by stopped fetch timers (netload.go Fetch)
- The default path of `Fetch` bounds a fetch with `context.WithTimeout(ctx,
  Loader.Timeout)`. Go keeps a stopped timer, with its function, in the
  runtime's timer heap until its deadline (unless the heap is tidied
  earlier, which depends on scheduling), so a finished subresource fetch
  can keep its request context, and the document behind it, reachable
  for up to `Loader.Timeout` (60 s by default). Bounded, but a closed page
  can outlive its close by that long. `fetchTimer` (download.go) already
  avoids it for streamed navigations by reaching the cancel function only
  through an atomic pointer that `stop` clears; the default path could do
  the same, keeping `context.DeadlineExceeded` as the error a timeout
  gives (data:, file: and scheme handlers see the context's error).
  The tests that check reachability (`waitCollected`) set a short
  `Loader.Timeout` for this reason.

## TLS trust: HSTS preload list and revocation (2026-12-24)
- Built-in HSTS list: Chromium's transport_security_state_static.json
  (force-https entries, include_subdomains kept; pinning, expect-CT and
  test policy dropped) merged with hsts_preload.txt by
  internal/hstsgen into hsts_preload.gz (98,363 hosts, 567 KB gzip,
  1.5 MB inflated lazily on first lookup; the lookup binary-searches the
  text and allocates nothing). Refresh: bump the revision in the
  go:generate line of hsts.go, `go generate ./netload`, update the
  revision in THIRD_PARTY_NOTICES.md and `go generate ./engine`.
- Revocation (ocsp.go): stapled OCSP checked in VerifyConnection
  (`VerifyStapledOCSP`): revoked fails (`CertRevokedError`), anything
  unusable is ignored, except Must-Staple leaves (`MustStapleError`).
  Both are certificate errors for `IsTLSError`. Installed by
  NewTLSConfig (tlsconfig.go), which every browser TLS path starts from:
  the pools (and http.Transport's own CONNECT-proxy handshakes),
  WebSocket, https proxies, Android DoT, package doh's client and
  rtc/pc's TURN over TLS; useAnchors chains it. A loader with a
  supplied Client uses that client's TLS config as is.
  Must-Staple is not re-enforced on resumed sessions (the handshake that
  made the session enforced it). No network OCSP/CRL fetches, by design.
- Open (design in docs/security-status.md, "Open gaps" item 10): a
  pushed revocation list shipped with releases, and CT (SCT) enforcement.
- Request for engine: the certificate error page could name the cause
  for `*netload.CertRevokedError` and `*netload.MustStapleError` (as
  Chrome's ERR_CERT_REVOKED); it shows the error text today.

- WebSocket handshake request parity (found by the Cloudflare lead on
  quora's Turnstile, 2026-12-24): netload/websocket.go sends only Host,
  Upgrade, Connection, Sec-WebSocket-Key, Sec-WebSocket-Version, Origin
  and User-Agent (plus Cookie and Sec-WebSocket-Protocol). Chrome also
  sends Pragma: no-cache, Cache-Control: no-cache, Accept-Encoding,
  Accept-Language and Sec-WebSocket-Extensions (permessage-deflate;
  client_max_window_bits), in its own order. Add the first four in
  Chrome's order for the Chrome identities; advertise permessage-deflate
  only once it is implemented (RFC 7692, with bounded inflate).

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, strictly partitioned by
site and bounded against starvation). Gain figures are study estimates to
confirm with benchmarks before landing.

- **In-flight HTTP cache waiter coalescing and background stale
  revalidation**: When a cacheable `GET` misses while an identical
  `(partition, url, credentials, cacheMode)` fetch is already in flight,
  wait on the leader's cache entry instead of opening a duplicate request,
  bounded by a progress-stall timeout, a hard max-wait timeout, and an
  in-flight map cap (waking waiters immediately on `no-store`/`Vary`
  mismatch/error), and support `stale-while-revalidate` background refresh
  (`netload/cache.go`, `netload/http.go`). Estimated gain: eliminates 100%
  of duplicate concurrent fetches for preload races, repeated image/font
  URLs, and same-site iframes, cutting cold load latency and connection
  pool pressure (estimate). Effort: small. Risk: low. Idea from: Ladybird
  (RequestServer).

- **Read-only zero-copy HTTP cache hits and small-block disk cache
  packing**: Return immutable read-only `[]byte` slices on HTTP cache hits
  (and between the memory cache and disk write queue) instead of copying
  multi-megabyte bodies per caller (copying only at mutating boundaries
  like `ArrayBuffer`), and optionally pack tiny disk-cache entries
  (`< 8 KiB`) into fixed-size block files to avoid inode churn on slow
  flash/SD storage (`netload/cache.go`, `netload/http.go`,
  `profile/diskcache.go`). Estimated gain: eliminates N-fold memory
  amplification on repeated large cache hits and speeds up warm disk-cache
  loads on flash/SBC devices (estimate). Effort: small–medium (zero-copy) /
  medium (block files). Risk: low–medium (audit `Response.Body` callers
  for read-only discipline). Idea from: NetSurf.
