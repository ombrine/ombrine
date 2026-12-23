# netload — status and known gaps

## User-Agent and request metadata (clienthints.go)
- `DefaultUserAgent` is exactly desktop Chrome's reduced UA for the host OS
  (`ChromeUA(runtime.GOOS)`: `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36
  (KHTML, like Gecko) Chrome/<ChromeMajor>.0.0.0 Safari/537.36`, or the
  `Windows NT 10.0; Win64; x64` / `Macintosh; Intel Mac OS X 10_15_7`
  forms). No product token: `... Safari/537.36 browser-go/0.1` got twitch's
  mobile site, and `browser-go/0.1 (like Gecko)` got "Browser not
  supported" pages. We identify ourselves only as a `browser-go` brand in
  `UABrands` (Sec-CH-UA, navigator.userAgentData), like Edge/Opera/Brave.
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
- URL parsing builds on net/url: queries are always UTF-8 percent-encoded
  (no document-charset query encoding), "%zz" in paths serializes as
  "%25zz", percent-encoded hosts are refused. WHATWG IPv4 numbers
  (http://0x7f.1/, 2130706433, 0177.0.0.1) are canonicalized; other hosts
  ending in a number are invalid.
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
  Gaps: br and zstd bodies (and nested codings) are read whole because
  internal/brotli and internal/zstd decode whole buffers; a streaming
  brotli decoder would let br HTML stream too (amazon sends gzip). Interim
  (perf round 2026-12-23): top-level navigations send `Accept-Encoding:
  gzip, deflate` (decode.go acceptEncodingFor), so documents always stream;
  restore br/zstd for them once the decoders stream. This
  also gives webapi a body reader for the request above, for gzip and
  identity bodies.
- Ideas not done (measure first): `<link rel=preconnect>` / dns-prefetch
  (net/http has no "dial ahead" API: needs a dialer-level warm pool per
  class), a DNS cache in the guard dialer, TLS session resumption
  (tls.ClientSessionCache keyed per class; check privacy with partitioned
  pools first), RFC 9218 `Priority` request headers (Chrome sends them;
  servers like Cloudflare honor urgency), HTTP/2 connection coalescing
  across hosts sharing an IP and certificate (x/net/http2 does not).
