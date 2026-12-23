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
  cookies. Request for profile: persist `Cookie.Priority` (cookies.json
  drops it, so restored cookies are medium priority).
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
  br and zstd stream too (network-latency round, below); only nested
  codings are read whole. This also gives webapi a body reader for the
  request above.
- Ideas not done (measure first): RFC 9218 `Priority` request headers
  (Chrome sends them; servers like Cloudflare honor urgency), HTTP/2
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
  the two address families (300ms fallback delay, per-address time split
  like net.Dialer); the address checks still run in ControlContext on
  every connect.
- TLS session resumption: class transports set `DialTLSContext`
  (guardDialer.dialTLS, the transport's TLSClientConfig, own handshake
  timeout); the session cache view is per network partition
  (`TLSSessionCache`, one LRU of 1024 keyed "partition\x00server name");
  off when `NetworkState.TLS` is nil (private profiles). Proxied requests
  are TLS'd by the transport through the tunnel, without resumption.
- Network partition key (`netPartition`): top-level site + " cross-site"
  when the frame (or iframe target) is another site; mirrors Chromium's
  NetworkAnonymizationKey. Chromium's session key also has the
  destination IP and privacy mode (not here).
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
  - No TTLs (would need our own resolver; see the TLS/DNS decision below).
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
  Open: no CHIPS (Partitioned cookies) yet, so blocking is all-or-nothing
  for third-party contexts; no per-site exceptions.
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
