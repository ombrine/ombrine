# js/regexp — status and known gaps

## Implemented
- Full ES2024 pattern grammar, plus ES2025 duplicate named groups (only allowed
  in different alternatives) and pattern modifiers `(?ims-ims:...)`.
- Annex B web-compat syntax in non-unicode mode: lone `]`, `{`, `}`; `a{`, `a{,5}`
  as literals; legacy octal escapes; `\8`, `\9`; `\c` quirks inside and outside
  classes; identity escapes; `\k` as a literal when the pattern has no named
  groups; `[\d-z]`; quantified lookaheads.
- u-mode: matching by code point, `\u{...}`, combined `\uD83D\uDE00`, a lastIndex
  that falls inside a surrogate pair moves back to the pair start (as V8 does),
  and backreferences/literals never split a pair.
- v-mode: nested classes, `&&`, `--`, `\q{...}`, folded set arithmetic under `i`
  (MaybeSimpleCaseFolding and CharacterComplement over the folded universe), and
  properties of strings.
- Canonicalize: simple case folding in u/v mode; toUppercase in legacy mode,
  using the SpecialCasing multi-character exception list.
- `\p{...}`: General_Category, Script, Script_Extensions, and all binary
  properties in the spec table.
- Backtracking VM with an explicit backtrack/undo stack (no Go recursion that
  grows with input length). Atomic lookarounds. Lookbehind runs right-to-left.
  Spec empty-check and per-iteration capture reset.
- Limits: step budget (`SetStepLimit`, `DefaultStepLimit` = 200M, about 1 s),
  interrupt hook (`SetInterrupt`), `ExecContext`, backtrack-stack bound
  (`SetStackLimit`, `DefaultStackLimit` = 8M entries, about 128 MB), nesting
  depth 500, program size 2M instructions, and a class-string budget
  (`maxClassStrings`, parser.go: 2^17 units of strings materialized by
  properties of strings, `\q{}` and v-mode set operations per pattern;
  about 16 `\p{RGI_Emoji}` occurrences, added for the URL review H2:
  URLPattern compiles with the v flag).
- Scan acceleration: literal prefix search, first-code-unit set filter,
  `^`-anchored regexps try position 0 only (checking the prefix / first
  set there instead of scanning the input), follow-char skipping when a
  greedy single-character loop gives back characters (the next
  instruction, or the first-code-unit set of the rest of the sequence when
  that cannot match empty: `\S+(@|%40)` gives back one step per char),
  and alternation guards (an `opSplit` skips a branch whose first code
  units cannot match the next input unit; first-set computation for guards
  and follow sets is capped at 2^16 node visits per pattern).
- Leading-loop skip: when every attempt starts with an unbounded forward
  single-character loop (optionally inside a capture group that no
  backreference reads), a failed attempt at pos skips the whole run the
  loop accepts, since later starts in it only retry a subset of the loop's
  ends. Makes `\S+@\S+\.\S+`, `.*x`, `[^,]+,y` linear instead of O(n^2)
  (dogfood: verge/aljazeera/guardian e-mail detectors on 4 KB strings hit
  the JS 50M step budget; now ~0.2 ms).
- Per-exec overhead: one cached machine per Regexp (atomic swap; concurrent
  callers allocate their own), and `ExecInto` reuses the caller's Match
  (no allocation per match; `Names` is left nil, use `GroupIndex`).

## Known gaps
- Unicode data versions are mixed. gc, sc and most binary properties come from
  Go's `unicode` package (Unicode 17). Emoji*, Extended_Pictographic,
  Bidi_Mirrored, Case_Ignorable, Default_Ignorable_Code_Point, Changes_When_*,
  the XID_* adjustments and the Script_Extensions deltas come from UCD 15.0
  (generated from Perl's unicore into `unicode_tables.go`). Characters added in
  Unicode 16/17 may be missing from those properties.
- `unicode_tables.go` has no generator in the tree (it was produced once from
  Perl's compiled copy of the UCD 15.0 files). To regenerate (and move to a
  newer Unicode version), write a `//go:build ignore` gen_unicode.go that
  reads the UCD files directly (Unicode-3.0 licence, see
  THIRD_PARTY_NOTICES.md): emoji/emoji-data.txt (Emoji*,
  Extended_Pictographic), DerivedCoreProperties.txt (Case_Ignorable,
  Default_Ignorable_Code_Point, Changes_When_*, ID_/XID_Start/Continue for
  xidStartRemove/xidContinueRemove), extracted/DerivedBinaryProperties.txt
  (Bidi_Mirrored), ScriptExtensions.txt (scxDelta, against Go's `unicode`
  scripts) and PropertyValueAliases.txt (scriptAliases), and writes the same
  range-pair format.
- Properties of strings (v-mode) are reconstructed because emoji-sequences.txt
  and emoji-zwj-sequences.txt are not available offline:
  - Emoji_Keycap_Sequence and RGI_Emoji_Tag_Sequence are exact.
  - RGI_Emoji_Flag_Sequence is the ISO 3166 list plus AC CP CQ DG EA EU IC TA
    UN XK.
  - RGI_Emoji_Modifier_Sequence is every Emoji_Modifier_Base character times
    the 5 modifiers.
  - Basic_Emoji is derived from Emoji_Presentation and Emoji+FE0F.
  - **RGI_Emoji_ZWJ_Sequence is empty.**
  Regenerating these from the real UCD files would fix them.
- scf (simple case folding) is derived from Go's SimpleFold orbits with a small
  rule set (`casefold.go`). TestScfConsistency checks it against known values.
- Error messages approximate V8's wording. They are not guaranteed to be
  identical.
- Performance: no memoization or linear-time fallback, so pathological patterns
  hit the step limit. No Boyer-Moore. Patterns like `(\w+)\s+cat` on large text
  run at about 15 MB/s. Next steps (by profile, Octane regexp and
  tokenizers): a compact instruction encoding (`inst` is ~200 bytes),
  lazy slot reset per start position, guards on loop entry (opRepStart)
  like the alternation guards, and matching ASCII/Latin-1 subjects as
  bytes (the JS side converts ASCII strings to UTF-16 once per string and
  shares the view with substrings).
- Superlinear patterns whose loop is not the first instruction (e.g.
  `,\S+(@|%40)\S+`) are still O(n^2) like in V8; the JS budget (50M steps,
  js/runtime.go) is fixed, so such a pattern throws RangeError from about
  20K units of comma-dense input where V8 just spends some ms. Not seen on sites yet;
  options if it shows up: a required-literal prefilter (reject in O(n) when
  a mandatory literal/set never occurs after pos), or scaling the budget
  with input length in package js.
- `RegExp.escape` / `lastIndex` / `flags` / `source` escaping live in the JS
  engine's RegExp builtin (`js/builtins_regexp.go`, already implemented;
  verified 2026-12-25).

## Notes for the JS engine (package js)
- `*SyntaxError` → throw SyntaxError with `err.Error()`. Its text is
  "Invalid regular expression: /src/flags: reason".
- `ErrStepLimit`, `ErrBacktrackLimit`, `ErrInterrupted` and `ErrInputTooLong`
  come from `ExecErr`/`ExecContext`. The engine should probably throw an
  uncatchable interrupt or a RangeError. `Exec` returns nil for these.
- Groups object: iterate `re.NamedGroups()` (source order) and use
  `m.Names[name]` to find the group index. A group that did not participate has
  `Indices[g] == [-1,-1]`, which means undefined.
- In u/v mode, use `Indices[0][0]` as the match index rather than lastIndex,
  because a lastIndex inside a surrogate pair is moved back one unit.
- `SetStepLimit`, `SetInterrupt` and `SetStackLimit` mutate the Regexp. Call them
  before sharing it across goroutines.

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, no JIT, bounded compile
and execution). Gain figures are study estimates to confirm with
benchmarks before landing.

- **Compact 16-byte regexp bytecode with side tables**: Replace the
  ~200-byte `inst` struct with a 16-byte fixed struct (`op`, `flags`,
  `a`, `b`, `c` int32 indices) or packed byte stream backed by side tables
  on `Regexp` (`classes`, `strs`, `charSets`, `stars`, `refs`, `altTables`),
  keeping the first literal code unit inline for fast rejection
  (`js/regexp/compile.go`, `vm.go`, `regexp.go`). Estimated gain: 8x–12x
  smaller compiled programs (shrinking the 2M-instruction worst-case cap
  from ~360 MB to ~30 MB) and 15–35% faster VM throughput from cache
  density (estimate). Effort: medium. Risk: low. Idea from: Ladybird
  (LibRegex), QuickJS-ng (libregexp), Hermes.

- **Required-literal prefilter, trailing anchor reject, and
  `LiteralAlternatives` dispatch table**: Extract a bounded common
  required literal across disjunctions (`strings.Index` O(n) prefilter),
  trailing literals/ASCII bitmaps for `$`-anchored patterns, a 128-entry
  ASCII jump table (`opAltTable`) replacing split chains of >= 8 literal
  branches, and `same_matcher_suffix_min` on `opStar` for consecutive
  identical loops (`a+a+`) (`js/regexp/compile.go`, `ascii.go`, `vm.go`).
  Estimated gain: 10x–1000x faster on non-matching inputs (making patterns
  like `,\S+(@|%40)\S+` linear on misses) and 15–40% faster multi-branch
  tokenizers (estimate). Effort: medium. Risk: low (bound LCS intersection
  to e.g. 64 code units / 16 runs). Idea from: Ladybird (LibRegex).

- **Lazy capture-slot reset, loop-entry constraints, `Validate`, and batch
  `FindAll`**: Reset only capture slots dirtied since the previous start
  position instead of zeroing all `m.slots` on every miss, attach
  `firstSet`/`NonASCII` constraint bits to loop entries (`opRepStart`) so
  ASCII runs skip non-ASCII branches in O(1), add a validate-only
  `Validate(pattern, flags)` entry for `js/scope.go`, and add an internal
  `FindAll` loop for pristine `/g` operations (`js/regexp/vm.go`,
  `compile.go`, `regexp.go`). Estimated gain: 15–35% faster multi-group
  tokenizers and less compile work on unused regexp literals (estimate).
  Effort: small–medium. Risk: low. Idea from: Ladybird (LibRegex), Hermes.
