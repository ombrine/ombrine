// Package contentblock is the browser's ad and tracker blocker: a filter
// engine for the common subset of the Adblock Plus / uBlock Origin filter
// syntax, the filter list subscriptions (download, update, storage in the
// profile) and the per-page state the engine and the UI use.
//
// # Filter engine
//
// Builder parses filter lists (parse.go) into an Engine (engine.go):
//
//   - network rules: `||host^`, `|` anchors, `*` wildcards, `^`
//     separators and /regex/ rules (Go regexp: linear time), with the
//     options third-party/first-party, the request types, domain= (with
//     negations and entities such as `google.*`, resolved with the
//     public suffix list), match-case, important, badfilter, and `@@`
//     exceptions including $document, $elemhide, $generichide and
//     $specifichide;
//
//   - $redirect= / $redirect-rule= to the built-in neutered resources
//     (resources.go: noop.js/css/html/txt/json, 1x1.gif and small PNGs,
//     Google Analytics / Tag Manager / AdSense stubs written for this
//     package), with priorities and `@@...$redirect-rule` exceptions;
//
//   - $removeparam= (a name or a /regex/) on subresources and, for named
//     parameters or with an explicit $doc, navigations (params.go). A
//     rule stripping every parameter needs an explicit type option.
//     Authentication parameters (OAuth 1.0a/2.0, OpenID Connect, PKCE,
//     SAML, signed-URL fields, CSRF tokens: protectedParams) are never
//     removed, and a URL carrying a signature over its query or an
//     OAuth response (code + state) is left alone entirely (signedQuery);
//
//   - cosmetic rules: `##selector` (generic and domain-specific), `#@#`
//     exceptions and `~domain` negations (per rule: `~a.example` exempts
//     that host and its subdomains from that rule only, unless a more
//     specific included host names one of them again). Every plain
//     cosmetic rule only hides (`selector{display:none!important}`): a
//     rule carrying CSS of its own is refused;
//
//   - procedural cosmetic rules (procedural.go; `##` or `#?#`, scoped to
//     named domains: generic ones are dropped, by design, since each
//     would cost a budgeted pass on every page of every site; My filters
//     says "procedural rules must name a site"): a plain CSS start
//     followed by :has-text(text or /regex/flags) (alias
//     :-abp-contains, :contains), :upward(n or selector) (alias
//     :nth-ancestor), :matches-css(prop: value or /regex/),
//     :min-text-length(n), :has() and :not() with procedural arguments,
//     :remove() (hides, like uBO's cosmetic fallback; nothing is
//     removed from the DOM) and, after a plain selector only,
//     :style(declarations) (no url(), image functions or unknown
//     properties). The engine evaluates them against the document after
//     it changes, at most every 250 ms, within ProcBudget (node visits
//     and text read per pass); each rule is bounded in nesting
//     (maxProcDepth), steps (maxProcSteps), argument length and regex
//     size. :xpath() and the uBO operators that alter the DOM or watch
//     properties are not supported (the rule is dropped). ABP's plain
//     :-abp-has(.x) becomes the CSS rule it spells.
//
//   - scriptlet rules (scriptlet.go; `example.com##+js(name, arg1, ...)`
//     and `#@#+js(...)` / `#@#+js()` exceptions), following uBlock
//     Origin's documented scriptlet syntax and selection semantics:
//     arguments are split, unquoted (`'`, `"`, “ ` “) and unescaped
//     (`\,` and escaped quotes), optional `.js` suffixes are stripped and
//     documented uBO aliases are resolved to canonical names. Generic
//     non-exception `+js` rules (no positive domain or entity) are
//     ignored, as in uBO. Domain scoping supports subdomains, `~domain`
//     negations and entity domains (`google.*`). Exceptions cancel a
//     matching canonical call (`#@#+js(...)`) or all scriptlets on the
//     matching host or globally (`#@#+js()`). Following uBO, `$document`,
//     per-site allow-listing and Pause disable scriptlets while
//     `$elemhide`/`$generichide`/`$specifichide` affect cosmetic
//     filtering only. Scriptlets are applied natively in Go by webapi
//     only when JavaScript is enabled for the document (no script text is
//     injected into pages, no eval); this package keeps any valid name
//     and webapi decides which names the runtime implements.
//     Trust policy: `trusted-*` scriptlets (after alias resolution, e.g.
//     `rpnt` -> `trusted-replace-node-text`, `trusted-rpfr` ->
//     `trusted-replace-fetch-response`, plus `prevent-clipboard-write`)
//     are accepted only from lists marked Trusted in Catalog (the uBlock
//     filters family), the user's own "My filters" and the built-in
//     starter/configuration lists; from any other list they are dropped
//     at parse time. `Scriptlet.Trusted` records whether the rule came
//     from a trusted list. Rules are bounded (MaxScriptletRuleLen 8 KiB,
//     name <= 64 bytes, <= 16 args, each arg <= 4 KiB, <= 8,192 rules per
//     list, <= 32,768 per engine, <= 256 per document), and
//     Engine.ScriptletsFor performs no allocation for hosts with no
//     scriptlets.
//
// A rule with an option the engine does not implement (csp, header=,
// popup-only, method=, ...) is dropped, never applied in a weaker form;
// so are ABP snippets (`#$#`), AdGuard script/CSS injection (`#%#`),
// ancestor-scoped (`>>`) rules, HTML filters (`##^`, `$$`), unsupported
// procedural operators and selectors our CSS parser rejects.
//
// Matching follows uBlock Origin and adblock-rust: every network rule is
// indexed by its rarest token (a run of [a-z0-9] the URL must contain as a
// whole token), rules that are just a host name (`||ads.example^`) by the
// hash of that host, so a request only looks at the rules of its URL's
// tokens and its host's suffixes. Generic cosmetic rules whose selector
// starts with a class or id (`##.ad-box`, `##.ad > img`) are keyed by it
// and only injected into documents that have such an element, as uBO
// does. Likewise rules with an attribute condition are keyed by the host
// of an `[href^="https://host/..."]`, the first bytes of an `[id^=...]`
// or `[class^=...]` prefix, or a rare attribute's name (`[data-ad-slot]`):
// attribute selectors are matched against every element by the style
// engine, so injecting them all would slow every page down. The few
// remaining generic rules form one shared, pre-parsed sheet.
//
// An Engine is immutable and safe for concurrent use. Its compact binary
// form (serialize.go: string arena, fixed-size records, hash tables) is
// cached in the profile so that lists are not parsed again at start-up.
//
// # Lists and limits
//
// Filter lists are untrusted input: lines longer than MaxLineLen, rules
// beyond MaxRules, lists larger than MaxListBytes and overlong patterns
// and selectors are skipped, regular expressions are length-capped and
// compiled by Go's linear-time regexp, and nothing in parsing or matching
// recurses on input. The parser is fuzzed (fuzz_test.go). A hostile list
// cannot make matching expensive: regular expressions are capped in
// number (maxRegexRules), compiled size per rule (maxRegexInsts) and in
// total (maxRegexCost); token-less rules (maxNoTokRules), rules sharing a
// token (maxBucketRules) and always-injected generic selectors
// (maxGenericOther) are bounded, and a generic selector with a universal
// subject or a :has() is never injected everywhere. Host names are
// compared without a trailing dot. A list update that parses to no rules
// or to fewer than half the stored copy's is refused (the stored list is
// kept), as is a download redirected through http.
//
// # User filters, request log, picker
//
// The user's own rules ("My filters", userrules.go) are stored in the
// profile next to the lists, checked line by line (CheckRules: OK,
// comment, unsupported, error with a message) and compiled with the lists
// as one more list; SetUserRules applies them to open pages
// (OnEngineChange). Each Page keeps a bounded log of its requests with the
// deciding rule and its list (pagelog.go, RuleText, RuleList), which
// about:blocked shows, with fixes for a broken site that go to My
// filters: AllowRuleFor (an exception for that request's host and path on
// that site, or frame: RuleHost keeps "www.com" whole) and DisableRule (a
// $badfilter for the deciding list rule; none for the threat lists' and
// JavaScript tiers' entries); FixRule limits what the page may add to
// exceptions and $badfilter rules cancelling a blocking rule. The element picker
// (engine and ui) proposes cosmetic rules validated by ValidSelector
// (stable classes and attributes before generated ids), and for a
// page-covering fixed dialog the `html` / `body` :style(overflow: auto)
// rules that undo its scroll lock. The starter list (starter.go) also
// answers blocked Google Analytics, Tag Manager, GPT and AdSense scripts
// with the local stand-ins, answers the logging requests of Google's
// consent pages (consent.google.*, consent.youtube.com), which
// EasyPrivacy blocks and whose failure makes the consent choice loop,
// with an empty response (netload grants their CORS preflight), and
// strips common click-tracking parameters. A private window gets its
// own Service (NewPrivate): its own policy, exceptions and pages, the
// regular profile's lists and filters read-only.
//
// Pause (pause.go) turns blocking off everywhere for a while (at most
// MaxPause) or until Resume or the end of the session; nothing is saved.
// Pages created while paused are not filtered, and cached per-page state
// is dropped when the policy or the pause changes (pages are looked up
// again for their policy generation). CosmeticFor computes a frame's
// cosmetic state from its own page flags, its embedder's and the top
// document's ($elemhide on a page covers its frames); Page.Close drops a
// page from the live set.
//
// Service (service.go) owns the subscriptions (lists.go: EasyList and
// EasyPrivacy by default, Peter Lowe's list and uBlock filters opt-in,
// the cookie-banner lists EasyList Cookie and uBlock's Annoyances
// cookie notices opt-in and switched together (CookieLists,
// WithCookieLists: the "Hide cookie banners" switch), a small built-in
// starter list) and implements netload.Blocker: the loader
// asks it before every request is dialled (netload.Decider: block,
// answer locally with a redirect resource, or rewrite the URL), and a
// blocked request fails with a netload.BlockedError (errors.Is
// netload.ErrBlockedByClient, net::ERR_BLOCKED_BY_CLIENT) without DNS,
// connection or preconnect. Page (page.go) carries the per-document
// decisions (site allowed by the user, $document/$elemhide exceptions)
// and the blocked-request count shown on the toolbar badge; Cosmetic
// (cosmetic.go) builds the hiding style sheet of one document.
//
// # Phishing and malware protection
//
// Threat lists (threat_lists.go: uBlock's Badware risks, URLhaus online
// hosts and the Phishing URL Blocklist of the malware-filter project,
// Phishing.Database, NetAPI compromised domains) are catalog entries
// with a Threat category, none on by default: nothing is fetched until
// the user turns one on or a posture does (RecommendedThreatLists,
// WithThreatLists). They are not compiled into the Engine but into a
// ThreatIndex (threat.go): sorted 64-bit hashes of hosts (a host covers
// its subdomains, hashed from the right so a request's suffixes are one
// pass) and of host+path prefixes cut at `^` separators, about 11 bytes
// per entry (400k hosts: under 5 MB) and a few hundred nanoseconds per
// request. Matching is local; no
// address is sent anywhere. A match blocks top-level navigations (the
// engine shows a full-page "Deceptive site ahead" / "Dangerous site"
// warning naming the list) and frames, downloads (also after the user
// went past the warning: AllowThreat lets the matched entry's pages
// through, never downloads), and for entries not limited to $doc every
// request to the host, whatever the ad-blocking switches say. Entries
// and requests are compared canonicalized (IPv4 forms and IPv4-mapped
// IPv6, default ports, fragments, repeated slashes); a path entry
// without a port matches any port. Entries that would block a popular site or a public suffix as a
// whole are dropped (popular.go); lists and lines are size-capped and
// the parser is fuzzed. Lookalike (lookalike.go) flags internationalized
// names that imitate a popular domain (skeleton comparison), for the
// site information popup.
package contentblock
