# web-platform-tests

`cmd/wpt` (package `internal/wpt`) runs [web-platform-tests](https://github.com/web-platform-tests/wpt)
against the engine headlessly, with a pure-Go wptserve substitute. Full usage is in
`internal/wpt/doc.go` (`go doc browser/internal/wpt`).

WPT is not vendored. The expectations here were generated at WPT commit
**3c4f8d14b68d3648f8dd44f8d304eb4cef318419** (shallow clone, 2026-12-22).

```sh
git clone --depth 1 https://github.com/web-platform-tests/wpt ~/.cache/wpt
go build -o /tmp/wpt ./cmd/wpt
/tmp/wpt -suite smoke                       # run from the repo root; compares with expectations/
/tmp/wpt -suite dom,html -j 12 -out /tmp/wpt-out
/tmp/wpt -suite cssom -update               # rewrite expectations for the tests that ran
/tmp/wpt -from /tmp/wpt-out/results.json -update   # or update from a saved run
BROWSER_WPT=~/.cache/wpt go test ./internal/wpt -run WPTSmoke
```

`expectations/<group>.json` lists, per test that does not fully pass, its expected
non-OK status and the subtests expected not to pass (`fail`), or, when most fail, the
subtests expected to pass (`pass` with `fail_others`). Tests not listed are expected to
pass. A run prints REGRESSION and FIXED lines and exits 1 on regressions. Mark unstable
tests with `"flaky": true`; `-update` keeps the mark.

Tests that need a Python handler we have not ported, shared/service workers, or
WebSockets are reported as SKIP. They are excluded from pass rates and expectations.
html/semantics/embedded-content/media-elements is excluded from the html suite: it is
mostly long timeouts.

## Pass rates

Measured at the commit above on 2026-12-23. The suites were dom, html, apis, fetch, misc
and cssom (9005 tests, 920 s at -j 16), then layout and acid (15374 tests, 560 s at -j 12).

The subtest % counts subtests of testharness tests; a test without subtests counts as
one unit. The reftest % counts whole reftests. Rows overlap: css/*/parsing includes the
parsing directories of the css rows below it, and "dom (all)" includes the dom rows above it.

| directory | tests | skip | harness OK | err | timeout | subtests | subtest pass | subtest % | reftests | reftest pass | reftest % |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| dom/nodes | 471 | 5 | 394 | 22 | 11 | 13655 | 11261 | 82.5% | 39 | 35 | 89.7% |
| dom/events | 220 | 0 | 196 | 3 | 19 | 860 | 622 | 72.3% | 2 | 2 | 100.0% |
| dom/ranges | 74 | 0 | 69 | 0 | 0 | 44708 | 44472 | 99.5% | 5 | 5 | 100.0% |
| dom/traversal | 18 | 0 | 18 | 0 | 0 | 1610 | 1580 | 98.1% | 0 | 0 | - |
| dom/collections | 13 | 0 | 12 | 0 | 0 | 60 | 47 | 78.3% | 1 | 1 | 100.0% |
| dom (all) | 889 | 7 | 769 | 25 | 32 | 63986 | 60141 | 94.0% | 56 | 52 | 92.9% |
| html/semantics/forms | 781 | 4 | 546 | 1 | 18 | 5732 | 4001 | 69.8% | 212 | 114 | 53.8% |
| html/semantics/scripting-1 | 631 | 154 | 430 | 22 | 8 | 3347 | 2065 | 61.7% | 17 | 16 | 94.1% |
| html/semantics/embedded-content (no media) | 523 | 27 | 356 | 8 | 62 | 2768 | 1772 | 64.0% | 70 | 52 | 74.3% |
| html/dom | 403 | 2 | 250 | 5 | 15 | 72483 | 67688 | 93.4% | 131 | 83 | 63.4% |
| html/syntax | 440 | 55 | 333 | 2 | 16 | 8566 | 5200 | 60.7% | 34 | 24 | 70.6% |
| url | 79 | 0 | 79 | 0 | 0 | 13183 | 10759 | 81.6% | 0 | 0 | - |
| encoding | 1350 | 32 | 1309 | 2 | 2 | 1151630 | 377247 | 32.8% | 5 | 5 | 100.0% |
| console | 19 | 0 | 17 | 0 | 2 | 107 | 88 | 82.2% | 0 | 0 | - |
| webidl | 63 | 4 | 56 | 3 | 0 | 820 | 660 | 80.5% | 0 | 0 | - |
| fetch/api/basic | 121 | 55 | 66 | 0 | 0 | 801 | 722 | 90.1% | 0 | 0 | - |
| fetch/api/headers | 56 | 28 | 28 | 0 | 0 | 551 | 432 | 78.4% | 0 | 0 | - |
| fetch/api/request | 98 | 50 | 47 | 0 | 0 | 774 | 699 | 90.3% | 1 | 1 | 100.0% |
| fetch/api/response | 101 | 44 | 56 | 0 | 0 | 521 | 512 | 98.3% | 1 | 1 | 100.0% |
| cors | 27 | 1 | 25 | 0 | 1 | 462 | 416 | 90.0% | 0 | 0 | - |
| xhr | 447 | 5 | 434 | 5 | 3 | 2177 | 1824 | 83.8% | 0 | 0 | - |
| FileAPI | 118 | 8 | 100 | 2 | 5 | 1554 | 1303 | 83.8% | 3 | 3 | 100.0% |
| streams | 322 | 144 | 162 | 3 | 1 | 2966 | 2746 | 92.6% | 12 | 12 | 100.0% |
| compression | 78 | 38 | 40 | 0 | 0 | 678 | 506 | 74.6% | 0 | 0 | - |
| WebCryptoAPI | 340 | 3 | 335 | 2 | 0 | 70581 | 61430 | 87.0% | 0 | 0 | - |
| workers | 353 | 53 | 279 | 10 | 11 | 1084 | 753 | 69.5% | 0 | 0 | - |
| webmessaging | 174 | 7 | 161 | 3 | 3 | 310 | 268 | 86.5% | 0 | 0 | - |
| css/cssom | 310 | 0 | 265 | 5 | 9 | 4436 | 3519 | 79.3% | 31 | 26 | 83.9% |
| css/css-syntax | 50 | 0 | 45 | 1 | 0 | 527 | 362 | 68.7% | 4 | 4 | 100.0% |
| css/*/parsing | 1232 | 0 | 1228 | 1 | 0 | 33769 | 21746 | 64.4% | 3 | 2 | 66.7% |
| css/CSS2 | 6324 | 0 | 77 | 0 | 0 | 2575 | 1727 | 67.1% | 6247 | 2888 | 46.2% |
| css/css-flexbox | 1450 | 0 | 393 | 0 | 0 | 4940 | 3277 | 66.3% | 1057 | 554 | 52.4% |
| css/css-grid | 2723 | 0 | 780 | 0 | 6 | 16052 | 11805 | 73.5% | 1943 | 746 | 38.4% |
| css/css-backgrounds | 674 | 0 | 65 | 0 | 0 | 3434 | 2325 | 67.7% | 609 | 377 | 61.9% |
| css/css-box | 96 | 0 | 53 | 0 | 0 | 982 | 573 | 58.4% | 43 | 0 | 0.0% |
| css/css-text | 2081 | 0 | 379 | 10 | 0 | 4875 | 3411 | 70.0% | 1692 | 729 | 43.1% |
| css/css-values | 556 | 4 | 293 | 7 | 1 | 10384 | 4795 | 46.2% | 251 | 108 | 43.0% |
| svg | 1467 | 0 | 583 | 23 | 27 | 14451 | 11006 | 76.2% | 834 | 462 | 55.4% |
| acid (Acid2, Acid3) | 3 | 0 | 1 | 0 | 0 | 100 | 79 | 79.0% | 2 | 0 | 0.0% |

Totals:

- **dom, html, apis, fetch, misc, cssom:** 626859 of 1443813 subtests pass (43.4%).
  Without encoding, 249612 of 292183 pass (85.4%). Reftests: 395 of 580 pass.
  (WebCryptoAPI re-measured on 2026-12-23 after the Web Crypto fixes: 44139 to 61430;
  the rest is from the full run.)
- **layout + acid:** 38998 of 57793 subtests pass, and 5864 of 12678 reftests pass.
  The combined rate is 63.7%. (css/css-grid re-measured on 2026-12-23 after the grid
  fixes: subtests 7886 to 11805, reftests 513 to 746; the rest is from the full run.)
- **encoding:** dominated by about 766k generated subtests of the legacy multibyte
  form and href encoders.
- **Acid3:** 79 of 100 numbered tests pass. The Acid2 and Acid3 reftests fail.
