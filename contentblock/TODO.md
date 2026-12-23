# contentblock TODO

Owner: contentblock agent. See doc.go for the design and limits.

## Open
- Redirect rules (`$redirect=`, `$redirect-rule=`), `$removeparam`, `$csp`,
  `$header=`, `$permissions`, `$replace` and `$urlskip` rules are ignored
  (never applied wrongly). Scriptlets (`##+js`) and procedural cosmetic
  filters (`:has-text`, `:upward`, `:xpath`, ...) are skipped.
- `$to=` and `$method=` are unsupported options (the rule is ignored);
  `$from=` is supported as an alias of `$domain=`.
- Entity domains in `domain=` (`google.*`) are rejected; uBO resolves
  them with the public suffix list.
- No "My filters" UI yet: `Options.Rules` takes the user's own rules but
  nothing stores or edits them.
- Cosmetic exception rules apply only by host (no `$elemhide` per path
  beyond what CheckPage handles).
- Blocked `<img>`/`<iframe>` keep their box (uBO collapses them by
  default); the engine would need a "collapse" hint on blocked loads.
- Script-initiated requests are attributed to the latest page at their
  top-level URL (webapi/TODO.md: base context).
