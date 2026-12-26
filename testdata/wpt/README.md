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
The css/cssom, css/css-syntax, css/*/parsing, css/css-values, css/css-color and
css/css-color-hdr rows were re-measured later on 2026-12-23 (lab), after the CSS color,
math function, substitution (attr(), if()) and parsing work.
The url and urlpattern rows were re-measured after the URL parser work (one WHATWG
parser for loads and the URL API, UTS #46 on Unicode 18, URLPattern).
The dom, html/semantics, html/dom, html/syntax, encoding, console, webidl, xhr, FileAPI,
streams, WebCryptoAPI, workers and webmessaging rows were re-measured later on 2026-12-23
(lab), after the WebIDL binding and realm work (idlharness conformance, reflection,
per-realm wrappers for other windows' nodes).

The wasm rows were measured (lab) on 2026-12-23 after the WebAssembly JS API work
(webapi/wasm*.go; before it 6 of 1854 subtests passed). Most remaining failures are
proposals outside M1 (esm-integration, exception handling, GC, JSPI, JS string builtins,
type reflection and WebAssembly.Function, shared memory) and cross-realm frame tests.

The css/css-flexbox and css/css-grid rows were re-measured on 2026-12-25 after the CSS
Flexbox Level 1 conformance work (intrinsic sizing, vertical writing modes, abspos static
alignment, negative scroll overflow, table flex items, automatic min-size and aspect-ratio
transfer, baselines, visibility: collapse, percentage height definiteness, and flex
shorthand parsing).

The subtest % counts subtests of testharness tests; a test without subtests counts as
one unit. The reftest % counts whole reftests. Rows overlap: css/*/parsing includes the
parsing directories of the css rows below it, and "dom (all)" includes the dom rows above it.

| directory | tests | skip | harness OK | err | timeout | subtests | subtest pass | subtest % | reftests | reftest pass | reftest % |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| dom/nodes | 471 | 5 | 420 | 2 | 5 | 16077 | 14305 | 89.0% | 39 | 36 | 92.3% |
| dom/events | 220 | 0 | 199 | 1 | 18 | 857 | 653 | 76.2% | 2 | 2 | 100.0% |
| dom/ranges | 74 | 0 | 69 | 0 | 0 | 44708 | 44472 | 99.5% | 5 | 5 | 100.0% |
| dom/traversal | 18 | 0 | 18 | 0 | 0 | 1610 | 1583 | 98.3% | 0 | 0 | - |
| dom/collections | 13 | 0 | 12 | 0 | 0 | 60 | 47 | 78.3% | 1 | 1 | 100.0% |
| dom (all) | 889 | 7 | 798 | 3 | 25 | 66404 | 63456 | 95.6% | 56 | 53 | 94.6% |
| html/semantics/forms | 781 | 5 | 546 | 1 | 17 | 5741 | 4225 | 73.6% | 212 | 113 | 53.3% |
| html/semantics/scripting-1 | 631 | 154 | 436 | 19 | 5 | 3457 | 2140 | 61.9% | 17 | 16 | 94.1% |
| html/semantics/embedded-content (no media) | 523 | 28 | 360 | 4 | 61 | 2743 | 1951 | 71.1% | 70 | 55 | 78.6% |
| html/dom | 403 | 2 | 252 | 4 | 14 | 72476 | 70066 | 96.7% | 131 | 63 | 48.1% |
| html/syntax | 440 | 55 | 350 | 1 | 0 | 8889 | 8764 | 98.6% | 34 | 31 | 91.2% |
| url | 79 | 0 | 79 | 0 | 0 | 13183 | 13180 | 100.0% | 0 | 0 | - |
| urlpattern | 32 | 14 | 18 | 0 | 0 | 1639 | 1635 | 99.8% | 1 | 1 | 100.0% |
| encoding | 1350 | 32 | 1308 | 3 | 2 | 1151630 | 1151450 | 100.0% | 5 | 5 | 100.0% |
| console | 19 | 0 | 18 | 0 | 1 | 106 | 93 | 87.7% | 0 | 0 | - |
| webidl | 63 | 4 | 58 | 1 | 0 | 822 | 756 | 92.0% | 0 | 0 | - |
| fetch/api/basic | 121 | 55 | 66 | 0 | 0 | 801 | 723 | 90.3% | 0 | 0 | - |
| fetch/api/headers | 56 | 28 | 28 | 0 | 0 | 551 | 432 | 78.4% | 0 | 0 | - |
| fetch/api/request | 98 | 50 | 47 | 0 | 0 | 774 | 699 | 90.3% | 1 | 1 | 100.0% |
| fetch/api/response | 101 | 44 | 56 | 0 | 0 | 521 | 513 | 98.5% | 1 | 1 | 100.0% |
| cors | 27 | 1 | 25 | 0 | 1 | 462 | 416 | 90.0% | 0 | 0 | - |
| xhr | 447 | 5 | 435 | 4 | 3 | 2193 | 1891 | 86.2% | 0 | 0 | - |
| FileAPI | 118 | 8 | 101 | 2 | 4 | 1555 | 1366 | 87.8% | 3 | 3 | 100.0% |
| streams | 322 | 144 | 162 | 3 | 1 | 2964 | 2848 | 96.1% | 12 | 12 | 100.0% |
| compression | 78 | 38 | 40 | 0 | 0 | 678 | 506 | 74.6% | 0 | 0 | - |
| WebCryptoAPI | 340 | 3 | 335 | 2 | 0 | 70579 | 61453 | 87.1% | 0 | 0 | - |
| workers | 353 | 53 | 278 | 10 | 12 | 1133 | 776 | 68.5% | 0 | 0 | - |
| webmessaging | 174 | 7 | 161 | 3 | 3 | 308 | 278 | 90.3% | 0 | 0 | - |
| webstorage (2026-12-24; before the storage event: 31 OK, 24 timeouts, 1231 subtests pass) | 57 | 1 | 47 | 1 | 8 | 1298 | 1268 | 97.7% | 0 | 0 | - |
| css/cssom | 310 | 0 | 268 | 2 | 10 | 4441 | 3841 | 86.5% | 31 | 26 | 83.9% |
| css/css-syntax | 50 | 0 | 45 | 1 | 0 | 527 | 418 | 79.3% | 4 | 4 | 100.0% |
| css/*/parsing | 1232 | 0 | 1228 | 1 | 0 | 33766 | 30090 | 89.1% | 3 | 2 | 66.7% |
| css/css-color | 398 | 0 | 74 | 0 | 0 | 12808 | 12531 | 97.8% | 324 | 296 | 91.4% |
| css/css-color-hdr | 25 | 0 | 7 | 0 | 0 | 406 | 406 | 100.0% | 18 | 18 | 100.0% |
| css/CSS2 | 6324 | 0 | 77 | 0 | 0 | 2575 | 1732 | 67.3% | 6247 | 5444 | 87.1% |
| css/css-flexbox | 1450 | 0 | 393 | 0 | 0 | 4941 | 4708 | 95.3% | 1057 | 910 | 86.1% |
| css/css-grid | 2723 | 0 | 780 | 0 | 6 | 16052 | 13576 | 84.6% | 1943 | 896 | 46.1% |
| css/css-backgrounds | 674 | 0 | 65 | 0 | 0 | 3434 | 2325 | 67.7% | 609 | 377 | 61.9% |
| css/css-box | 96 | 0 | 53 | 0 | 0 | 982 | 573 | 58.4% | 43 | 0 | 0.0% |
| css/css-text | 2081 | 0 | 379 | 10 | 0 | 4875 | 3411 | 70.0% | 1692 | 729 | 43.1% |
| css/css-values | 556 | 4 | 300 | 0 | 1 | 10543 | 6313 | 59.9% | 251 | 161 | 64.1% |
| css/css-transitions | 155 | 0 | 142 | 1 | 12 | 3458 | 3169 | 91.6% | 21 | 20 | 95.2% |
| css/css-animations | 225 | 0 | 197 | 15 | 13 | 1457 | 958 | 65.8% | 85 | 69 | 81.2% |
| web-animations | 214 | 1 | 201 | 9 | 3 | 4214 | 3639 | 86.4% | 67 | 59 | 88.1% |
| css/\*/\*-interpolation\* (other css dirs) | 168 | 0 | 154 | 14 | 0 | 26366 | 17423 | 66.1% | 30 | 16 | 53.3% |
| svg | 1467 | 0 | 583 | 23 | 27 | 14451 | 11006 | 76.2% | 834 | 472 | 56.6% |
| wasm/jsapi | 174 | 2 | 150 | 21 | 1 | 2349 | 2020 | 86.0% | 0 | 0 | - |
| wasm/webapi | 87 | 27 | 48 | 8 | 4 | 600 | 574 | 95.7% | 0 | 0 | - |
| wasm/serialization | 30 | 3 | 24 | 2 | 1 | 64 | 37 | 57.8% | 0 | 0 | - |
| acid (Acid2, Acid3) | 3 | 0 | 1 | 0 | 0 | 100 | 79 | 79.0% | 2 | 0 | 0.0% |

Totals:

- **dom, html, apis, fetch, misc, cssom:** 1423835 of 1447778 subtests pass (98.3%),
  re-measured after the WebIDL binding work (was 1410963 of 1447761).
  Without encoding, 272385 of 296148 pass (92.0%). Reftests: 386 of 581 pass.
  (The re-measured rows above replace their part of the full run; WebCryptoAPI was
  re-measured after the Web Crypto fixes, 44139 to 61430; url after the URL parser
  work, 10766 to 13180, and urlpattern joined apis with 1635 of 1639.)
- **layout + acid:** 42205 of 57794 subtests pass, and 8936 of 12678 reftests pass.
  The combined rate is 72.6%. (css/css-flexbox re-measured on 2026-12-25 after the
  flexbox conformance fixes: subtests 3277 to 4708, reftests 554 to 910; css/css-grid
  re-measured on 2026-12-23 after the grid fixes: subtests 7886 to 11805, reftests 513 to
  746; then after subgrid: subtests 13070, reftests 791; then on 2026-12-25 after grid
  and flexbox conformance fixes: subtests 13576, reftests 896 — excluding out-of-scope
  grid-lanes/, L1/L2 is 12114/13220 subtests and 771/895 reftests; css/CSS2 and svg
  re-measured after the XML document work: CSS2 reftests 2888 to 5444; the rest is from
  the full run.)
- **encoding:** 1151431 of 1151630 subtests pass. About 766k of them are generated
  subtests of the legacy multibyte form and href encoders.
- **animations** (css/css-transitions, css/css-animations, web-animations and the
  `*-interpolation*.html` tests of the other css directories; measured on 2026-12-23
  after the interpolation work): 25189 of 35495 subtests pass (was 17339 of 35467),
  and 164 of 203 reftests (was 158). About 8,900 of the failing subtests only fail
  because `CSS.supports` rejects a property that is not implemented yet (offset-*,
  shape-outside, backdrop-filter, scrollbar-color, anchor positioning, ...).
- **Acid3:** 79 of 100 numbered tests pass. The Acid2 and Acid3 reftests fail.
