# contentblock TODO

Owner: contentblock agent. See doc.go for the design and limits.

## Open
- `$csp`, `$header=`, `$permissions`, `$replace` and `$urlskip` rules are
  ignored (never applied wrongly). Scriptlets (`##+js`) and procedural
  cosmetic filters (`:has-text`, `:upward`, `:xpath`, ...) are skipped, as
  is uBO's dynamic filtering. `$redirect` covers only the resources in
  resources.go; rules naming others are dropped.
- `$to=` and `$method=` are unsupported options (the rule is ignored);
  `$from=` is supported as an alias of `$domain=`.
- `$removeparam` with a negated value (`~name`) is unsupported.
- Cosmetic exception rules apply only by host (no `$elemhide` per path
  beyond what CheckPage handles).
- Collapsing covers `<img>` (blocked image loads) and frames; `<object>`/
  `<embed>` and CSS background images keep their box.
- Script-initiated requests are attributed to the latest page at their
  top-level URL (webapi/TODO.md: base context).
- The element picker works on the top-level document only (not inside
  frames) and has no "zap mode" that keeps zapping after one element.
- My filters edits in a private window cannot be saved (the regular
  profile's file is read-only there); the picker says so.
- The block page names the list; uBO also offers "Proceed once" vs
  "don't warn me again for this site": only the session-wide allow exists.
- ARCHITECTURE.md's contentblock contract does not yet mention
  netload.Decider/BlockedError, about:blocked or My filters.
