# spell TODO

Hunspell features not implemented (their test-suite cases fail; see
suite_test.go, run with SPELL_HUNSPELL_TESTS=<hunspell tests dir>):

- COMPLEXPREFIXES (right-to-left affixing: complexprefixes, complexprefixes2,
  complexprefixesutf).
- CHECKCOMPOUNDPATTERN replacements (the optional third field): done
  (2026-12-25) in `spell/aff.go` and `spell/check.go`; remaining
  checkcompoundpattern2/3/4/6/7 edge cases still need verification against
  the Hunspell suite.
- Hungarian-specific compounding (hu), the nepali case, alias3 (AM morphology
  aliases combined with complex prefixes).
- Morphological analysis/generation (st:, is:, ... fields are parsed and
  ignored; only ph: is used, as REP).
- Phonetic suggestions (PHONE table) are not used; n-gram suggestions cover
  most of what they find.

Integration follow-ups:

- Grammar checking and "Ask Google for suggestions" equivalents are out of
  scope.
- A private window does not read the regular profile's personal dictionary
  (Chromium does); words added there live in memory only.
- spell/dbg_scratch_test.go holds TestRealRegressions (French "apeller");
  it could be renamed realdict_regress_test.go by someone allowed to move
  files.
