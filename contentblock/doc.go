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
//   - $redirect= / $redirect-rule= to the built-in neutered resources
//     (resources.go: noop.js/css/html/txt/json, 1x1.gif and small PNGs,
//     Google Analytics / Tag Manager / AdSense stubs written for this
//     package), with priorities and `@@...$redirect-rule` exceptions;
//   - $removeparam= (a name or a /regex/) on subresources and, for named
//     parameters or with an explicit $doc, navigations (params.go). A
//     rule stripping every parameter needs an explicit type option.
//     Authentication parameters (OAuth, OpenID Connect, PKCE, SAML,
//     CSRF tokens: protectedParams) are never removed;
//   - cosmetic rules: `##selector` (generic and domain-specific), `#@#`
//     exceptions and `~domain` negations. Every cosmetic rule only hides
//     (`selector{display:none!important}`): a rule carrying CSS of its
//     own is refused.
//
// A rule with an option the engine does not implement (csp, header=,
// popup-only, method=, ...) is dropped, never applied in a weaker form;
// so are procedural and scriptlet cosmetic rules (`##+js(...)`,
// `:has-text()`, `#?#`, `#$#`, HTML filters) and selectors our CSS
// parser rejects.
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
// about:blocked shows. The element picker (engine and ui) proposes
// cosmetic rules validated by ValidSelector. A private window gets its
// own Service (NewPrivate): its own policy, exceptions and pages, the
// regular profile's lists and filters read-only.
//
// Service (service.go) owns the subscriptions (lists.go: EasyList and
// EasyPrivacy by default, Peter Lowe's list and uBlock filters opt-in, a
// small built-in starter list) and implements netload.Blocker: the loader
// asks it before every request is dialled (netload.Decider: block,
// answer locally with a redirect resource, or rewrite the URL), and a
// blocked request fails with a netload.BlockedError (errors.Is
// netload.ErrBlockedByClient, net::ERR_BLOCKED_BY_CLIENT) without DNS,
// connection or preconnect. Page (page.go) carries the per-document
// decisions (site allowed by the user, $document/$elemhide exceptions)
// and the blocked-request count shown on the toolbar badge; Cosmetic
// (cosmetic.go) builds the hiding style sheet of one document.
package contentblock
