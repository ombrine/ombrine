# contentblock TODO

Owner: contentblock agent. See doc.go for the design and limits.

## Open
- Second review leftovers (netload/TODO.md): redirect stubs are served
  before netload's mixed-content and bad-port checks, and a
  `$removeparam` rewrite logs twice ("parameters removed", then
  "allowed" for the new URL). Procedural passes now also have a 50 ms
  deadline (ProcBudget.Deadline): if that proves too tight on slow
  machines, raise maxProcTime rather than the visit budget.
- `$csp`, `$header=`, `$permissions`, `$replace` and `$urlskip` rules are
  ignored (never applied wrongly). uBO scriptlet rules (`##+js(...)` and
  `#@#+js(...)` / `#@#+js()`) are now parsed, indexed, serialized and
  selected (`Engine.ScriptletsFor`, `Page.ScriptletsFor`) following uBO's
  documented semantics, for native Go execution in `webapi` when
  JavaScript is enabled (which scriptlet names the runtime implements is
  owned by `webapi`). Trusted scriptlets (`trusted-*` after alias
  resolution and `prevent-clipboard-write`) are accepted only from the
  uBlock filters catalog lists (`ListInfo.Trusted`), "My filters" and
  built-in/config rules, and dropped at parse time from other lists. ABP
  snippets (`#$#`), AdGuard script/CSS injection (`#%#`), and
  ancestor-scoped (`>>`) scriptlets remain unsupported (skipped). uBO's
  dynamic filtering is not implemented. `$redirect` covers only the
  resources in resources.go; rules naming others are dropped.
- Procedural cosmetic filters: :xpath(), :matches-css-before/after,
  :matches-attr, :matches-prop, :matches-path, :watch-attr, :others,
  :shadow, :remove-attr/:remove-class are unsupported (rule dropped);
  generic (domain-less) procedural rules are dropped; :remove() hides
  instead of removing; :style() only after a plain selector. Exceptions
  match the rule text exactly.
- `$ping` / `$beacon` rules parse and match TypePing, but no request has
  that type yet: netload has no ping destination and webapi sends
  sendBeacon / `<a ping>` as DestEmpty (netload/TODO.md, webapi/TODO.md).
  Map it in typeFor (service.go) once a destination exists.
- Probe B3 (netload): preconnects ignore the document context (no Page:
  rules with $domain= decided without it), and HSTS upgrade happens after
  the blocker decision (an http:// rule may miss the upgraded URL):
  netload/TODO.md.
- getComputedStyle sees keyed hiding selectors immediately (host.Resolver
  flushes them); other webapi style queries going through the layout tree
  wait for the next frame.
- `$to=` and `$method=` are unsupported options (the rule is ignored);
  `$from=` is supported as an alias of `$domain=`.
- `$removeparam` with a negated value (`~name`) is unsupported.
- Cosmetic exception rules apply only by host (no `$elemhide` per path
  beyond what CheckPage handles).
- Collapsing covers `<img>` (blocked image loads) and frames; `<object>`/
  `<embed>` and CSS background images keep their box.
- Script-initiated requests are attributed to the latest page at their
  top-level URL (webapi/TODO.md: base context).
- My filters edits in a private window cannot be saved (the regular
  profile's file is read-only there); they apply for the private session
  ("Applied for this private session").
- The shield's count is direct blocks only; what a blocked script would
  have requested in turn is never seen, so it cannot be counted (the
  popup says "plus what they would have loaded").
- -dump and -text use the blocker (cmd/browser/blocker.go, -block=false
  turns it off); MCP and -headless automation do not: they would need an
  engine.Config/automation option to install one (mcp.go), left as is by
  decision; make it configurable there when asked.
- -dump does not download lists (stored copies or the starter list); its
  per-site overrides are not applied (global switch only).
- The starter list carries the redirect stand-ins (GA, gtag, GTM, GPT,
  adsbygoogle) as $redirect-rule (they apply only when a list blocks the
  script) and a fixed $removeparam set (utm_*, fbclid, gclid, msclkid,
  ...). The set is our own and small; uBlock filters – Privacy has more.
- The block page names the list; uBO also offers "Proceed once" vs
  "don't warn me again for this site": only the session-wide allow exists.
- ARCHITECTURE.md's contentblock contract does not yet mention
  netload.Decider/BlockedError, about:blocked or My filters.

## Requests from engine (about:settings list status)

- `ListStatus` has no byte progress: the settings page shows list-level progress ("1 of 3 ready"), queued /
  downloading / failed states and refreshes every second, but a large list shows "Downloading…" without a
  percentage. Wanted: `ListStatus.Received, Expected int64` (Content-Length when known), fed by a progress
  callback in `FetchFunc`/`HTTPFetcher`; engine/settings_contentblock.go would draw them in the existing bar.
- `ListStatus.Failures` (consecutive failures) would let the page say "failed 3 times".

## Phishing and malware lists (threat*.go, lookalike.go, popular.go)

- The first-run "Strict" posture should turn on the recommended threat
  lists: `p.BlockLists = contentblock.WithThreatLists(p.BlockLists,
  contentblock.RecommendedThreatLists())` (nothing is fetched before).
- The compiled ThreatIndex is not cached on disk: it is rebuilt from the
  stored lists at start (in the background; about 0.5 s for the 400k
  entries of Phishing.Database on a slow core, a few ms for the
  recommended lists). Protection starts once it is built. A validated
  binary cache like engine.bin would make it immediate.
- Host+path entries match `^`-terminated prefixes only: an entry without
  `^` (`||host/path`) is treated as if it had one, and percent-encoding
  differences between a list and the request are not normalized.
- uBO's Badware list has ~1200 rules the threat parser skips (regular
  expressions, `$to=`, type options, scriptlets); uBO applies them.
  Adding the list to the ad Engine as well would apply most of them, at
  the cost of a block page without the warning.
- URLhaus is used through the malware-filter "online hosts" list (2.5k
  hosts); its URL-based list (28 MB, mostly github and
  raw.githubusercontent.com payload URLs) is not offered: too large for
  12-hourly updates.
- "Continue anyway" lasts for the session and covers the matched entry
  (a listed host, or the listed pages of a host+path entry); there is no
  permanent exception or "report a mistake" flow.
- Lookalike checks only the registrable label of IDN hosts against the
  ~550 popular domains; no ASCII typosquats (paypa1.com), no
  subdomain spoofs (paypal.com.evil.example), no mixed-script rule.
  The confusables table is UTS #39 data trimmed to ASCII prototypes
  (confusables_tr39.go): regenerate it with gen_confusables.go when
  Unicode publishes a new confusables.txt.
- Site styles (userstyles.go): CheckUserCSS reports unknown properties,
  invalid values, @import and unbalanced braces, but not selector syntax
  errors inside a rule list the parser silently drops (css only reports
  an error count). No per-page (URL pattern) styles, only per site.
- (Done 2026-12-24 by memcss on memlead's decision.) From css (memcss,
  2026-12-24): userstyles.go `checkRule` ranges over
  `(*css.StyleRule).Decls`; it must range over `r.Declarations()` (exists
  now, same result today) before css keeps the declarations of user and
  author sheet rules as source text (`Decls` nil; css/TODO.md "Parsed
  sheet memory"). Without it CheckUserCSS would stop reporting unknown
  properties and invalid values.
- From engine (memory retention, 2026-12-24), done: the service kept
  every closed tab's engine page alive, through the OnEngineChange
  listener (until the next engine change) and through `Service.byID`
  (the latest 64 Pages, each with its `onBlock`). Now OnEngineChange
  returns a cancel func (the engine calls it when its page closes) and
  `Page.Close` drops the page's callbacks (`onBlock`, the script limit's
  `onBlock`); the engine's closures also hold their page weakly. A
  closed Page stays in `byID` on purpose: about:blocked?page=ID shows
  the request log of a tab that was just closed or navigated. Left: the
  script limit's `allow` func stays with a closed Page (it must keep
  refusing late requests), so it must not reference the document (the
  engine's captures a site string only); a closed Page still costs its
  log (up to 500 entries) until 64 newer pages were made.
