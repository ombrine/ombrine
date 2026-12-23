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
The dom, html, url, encoding, fetch, css/cssom, css/CSS2 and svg rows were re-measured
later on 2026-12-23, after the XML document, encoding and charset work.

The subtest % counts subtests of testharness tests; a test without subtests counts as
one unit. The reftest % counts whole reftests. Rows overlap: css/*/parsing includes the
parsing directories of the css rows below it, and "dom (all)" includes the dom rows above it.

| directory | tests | skip | harness OK | err | timeout | subtests | subtest pass | subtest % | reftests | reftest pass | reftest % |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| dom/nodes | 471 | 5 | 416 | 2 | 9 | 15697 | 13232 | 84.3% | 39 | 36 | 92.3% |
| dom/events | 220 | 0 | 196 | 2 | 20 | 861 | 624 | 72.5% | 2 | 2 | 100.0% |
| dom/ranges | 74 | 0 | 69 | 0 | 0 | 44708 | 44472 | 99.5% | 5 | 5 | 100.0% |
| dom/traversal | 18 | 0 | 18 | 0 | 0 | 1610 | 1580 | 98.1% | 0 | 0 | - |
| dom/collections | 13 | 0 | 12 | 0 | 0 | 60 | 47 | 78.3% | 1 | 1 | 100.0% |
| dom (all) | 889 | 7 | 791 | 4 | 31 | 66029 | 62115 | 94.1% | 56 | 53 | 94.6% |
| html/semantics/forms | 781 | 5 | 546 | 1 | 17 | 5723 | 4167 | 72.8% | 212 | 113 | 53.3% |
| html/semantics/scripting-1 | 631 | 154 | 435 | 20 | 5 | 3347 | 2106 | 62.9% | 17 | 16 | 94.1% |
| html/semantics/embedded-content (no media) | 523 | 28 | 360 | 6 | 59 | 2773 | 1793 | 64.7% | 70 | 55 | 78.6% |
| html/dom | 403 | 2 | 251 | 5 | 14 | 72487 | 67761 | 93.5% | 131 | 63 | 48.1% |
| html/syntax | 440 | 55 | 350 | 1 | 0 | 8805 | 8750 | 99.4% | 34 | 31 | 91.2% |
| url | 79 | 0 | 79 | 0 | 0 | 13183 | 10766 | 81.7% | 0 | 0 | - |
| encoding | 1350 | 32 | 1309 | 2 | 2 | 1151630 | 1151431 | 100.0% | 5 | 5 | 100.0% |
| console | 19 | 0 | 17 | 0 | 2 | 107 | 88 | 82.2% | 0 | 0 | - |
| webidl | 63 | 4 | 56 | 3 | 0 | 820 | 660 | 80.5% | 0 | 0 | - |
| fetch/api/basic | 121 | 55 | 66 | 0 | 0 | 801 | 723 | 90.3% | 0 | 0 | - |
| fetch/api/headers | 56 | 28 | 28 | 0 | 0 | 551 | 432 | 78.4% | 0 | 0 | - |
| fetch/api/request | 98 | 50 | 47 | 0 | 0 | 774 | 699 | 90.3% | 1 | 1 | 100.0% |
| fetch/api/response | 101 | 44 | 56 | 0 | 0 | 521 | 513 | 98.5% | 1 | 1 | 100.0% |
| cors | 27 | 1 | 25 | 0 | 1 | 462 | 416 | 90.0% | 0 | 0 | - |
| xhr | 447 | 5 | 435 | 4 | 3 | 2200 | 1854 | 84.3% | 0 | 0 | - |
| FileAPI | 118 | 8 | 100 | 2 | 5 | 1554 | 1303 | 83.8% | 3 | 3 | 100.0% |
| streams | 322 | 144 | 162 | 3 | 1 | 2966 | 2746 | 92.6% | 12 | 12 | 100.0% |
| compression | 78 | 38 | 40 | 0 | 0 | 678 | 506 | 74.6% | 0 | 0 | - |
| WebCryptoAPI | 340 | 3 | 335 | 2 | 0 | 70581 | 61430 | 87.0% | 0 | 0 | - |
| workers | 353 | 53 | 279 | 10 | 11 | 1084 | 753 | 69.5% | 0 | 0 | - |
| webmessaging | 174 | 7 | 161 | 3 | 3 | 310 | 268 | 86.5% | 0 | 0 | - |
| css/cssom | 310 | 0 | 267 | 3 | 9 | 4440 | 3526 | 79.4% | 31 | 26 | 83.9% |
| css/css-syntax | 50 | 0 | 45 | 1 | 0 | 527 | 362 | 68.7% | 4 | 4 | 100.0% |
| css/*/parsing | 1232 | 0 | 1228 | 1 | 0 | 33769 | 21746 | 64.4% | 3 | 2 | 66.7% |
| css/CSS2 | 6324 | 0 | 77 | 0 | 0 | 2575 | 1732 | 67.3% | 6247 | 5444 | 87.1% |
| css/css-flexbox | 1450 | 0 | 393 | 0 | 0 | 4940 | 3277 | 66.3% | 1057 | 554 | 52.4% |
| css/css-grid | 2723 | 0 | 780 | 0 | 6 | 16052 | 11805 | 73.5% | 1943 | 746 | 38.4% |
| css/css-backgrounds | 674 | 0 | 65 | 0 | 0 | 3434 | 2325 | 67.7% | 609 | 377 | 61.9% |
| css/css-box | 96 | 0 | 53 | 0 | 0 | 982 | 573 | 58.4% | 43 | 0 | 0.0% |
| css/css-text | 2081 | 0 | 379 | 10 | 0 | 4875 | 3411 | 70.0% | 1692 | 729 | 43.1% |
| css/css-values | 556 | 4 | 293 | 7 | 1 | 10384 | 4795 | 46.2% | 251 | 108 | 43.0% |
| svg | 1467 | 0 | 583 | 23 | 27 | 14451 | 11006 | 76.2% | 834 | 472 | 56.6% |
| acid (Acid2, Acid3) | 3 | 0 | 1 | 0 | 0 | 100 | 79 | 79.0% | 2 | 0 | 0.0% |

Totals:

- **dom, html, apis, fetch, misc, cssom:** 1406914 of 1446122 subtests pass (97.3%).
  Without encoding, 255483 of 294492 pass (86.8%). Reftests: 385 of 580 pass.
  (The re-measured rows above replace their part of the full run; WebCryptoAPI was
  re-measured after the Web Crypto fixes, 44139 to 61430.)
- **layout + acid:** 39003 of 57793 subtests pass, and 8430 of 12678 reftests pass.
  The combined rate is 67.3%. (css/css-grid re-measured on 2026-12-23 after the grid
  fixes: subtests 7886 to 11805, reftests 513 to 746; css/CSS2 and svg re-measured
  after the XML document work: CSS2 reftests 2888 to 5444; the rest is from the full
  run.)
- **encoding:** 1151431 of 1151630 subtests pass. About 766k of them are generated
  subtests of the legacy multibyte form and href encoders.
- **Acid3:** 79 of 100 numbered tests pass. The Acid2 and Acid3 reftests fail.
