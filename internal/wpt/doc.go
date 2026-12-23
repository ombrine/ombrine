//go:build linux

// Package wpt runs web-platform-tests (WPT) against our engine, headlessly
// and with no other browser: a pure-Go wptserve substitute serves a WPT
// checkout on loopback, every test loads in a fresh engine.Page, and
// results are compared with checked-in expectations so regressions are
// caught and work can be prioritised by failing subtests. cmd/wpt is the
// command-line front end; this comment is its README.
//
// # Getting WPT
//
// WPT is never vendored into the repository. Make a shallow clone:
//
//	git clone --depth 1 https://github.com/web-platform-tests/wpt ~/.cache/wpt
//
// (about 1.2 GB on disk). The commit used for the checked-in expectations
// is recorded in every expectations file (wpt_commit) and in
// testdata/wpt/README.md; results from a different commit may differ
// because tests change upstream.
//
// # Usage
//
//	go build -o /tmp/wpt ./cmd/wpt
//	wpt -suite smoke                          # quick check against expectations
//	wpt -suite dom,apis -out /tmp/wpt-out     # results + per-directory summary
//	wpt dom/nodes url/url-constructor.any.js  # ad-hoc paths (dirs, files, globs)
//	wpt -suite all -j 12 -out DIR -resume     # full run; restart after a crash
//	wpt -suite fetch -update                  # rewrite the expectations
//	wpt -list -suite cssom                    # list tests (and why some are SKIPped)
//
// Flags: -wpt DIR (default $BROWSER_WPT, else ~/.cache/wpt), -j N parallel
// pages (default GOMAXPROCS), -timeout-mult F (default 2), -kinds
// testharness,reftest,crashtest, -shard i/n, -limit N, -depth N (summary
// table depth), -mem MiB (JS heap per page), -v (print every result),
// -no-compare, -expectations DIR (default testdata/wpt/expectations,
// relative to the current directory: run from the repository root),
// -exclude PREFIX,... (skip paths), -shots DIR (save PNGs of failing
// reftests and their references), -from FILE,... (summarize, compare or
// -update from earlier results.json/results.jsonl files instead of
// running; this is how lab runs become expectations).
//
// Suites (suites.go): dom; html (semantics/forms, scripting-1,
// embedded-content without media-elements, html/dom, html/syntax); apis (url, urlpattern, encoding, console,
// webidl); fetch (fetch/api/{basic,headers,request,response}, cors, xhr);
// misc (FileAPI, streams, compression, WebCryptoAPI, workers,
// webmessaging); cssom (css/cssom, css/css-syntax, css/*/parsing); layout
// (css/CSS2, css-flexbox, css-grid, css-backgrounds, css-box, css-text,
// css-values, svg; reftests plus their testharness tests); acid (Acid2,
// Acid3 reftests and numbered tests); smoke (a handful of files, used by
// the Go test); all (everything but smoke).
//
// The exit status is 1 when a test regressed against the expectations.
// With -out DIR the run writes results.jsonl (one line per started and
// finished test; -resume continues from it, retrying a test that was in
// flight once and marking it CRASH if it takes the process down again),
// results.json (all results), summary.json and summary.txt.
//
// # Server
//
// server.go serves the tree on two HTTP and two HTTPS loopback ports
// (8000/8001 and 8443/8444 when free, else automatic) with WPT's own
// pregenerated certificates (tools/certs; the test pages' loader trusts
// tools/certs/cacert.pem). Every WPT host name (web-platform.test, www.,
// www1., www2., the IDN subdomains, not-web-platform.test and products)
// resolves to 127.0.0.1 through a per-test http.Transport dial hook, so no
// /etc/hosts change is needed; nonexistent.* names fail to resolve.
// Supported: static files with WPT content types, __dir__.headers and
// <file>.headers (and .sub.headers), .asis files, .sub. substitution
// ({{host}}, {{domains[..]}}, {{hosts[..][..]}}, {{ports[..][..]}},
// {{location[..]}}, {{headers[..]}}, {{GET[..]}}, {{uuid()}},
// {{file_hash(..)}}, {{fs_path(..)}}, {{header_or_default(..)}}, $variables),
// ?pipe= (status, header, sub, slice, gzip, trickle), and the generated
// wrappers for .any.js (window, dedicatedworker, window-module,
// dedicatedworker-module), .window.js and .worker.js. Shared/service
// worker variants are listed as SKIP. /resources/testharnessreport.js is
// replaced by report.go.
//
// Python handlers (*.py) are not run. handlers.go and handlers_more.go
// reimplement the frequently used cheap ones in Go (redirect, status,
// inspect-headers, echo, preflight, stash, cors-makeheader, ...). Every
// other .py request answers 404 and is attributed to the requesting test
// (by the client port of the connection); a test that requested an
// unsupported handler and did not fully pass is reported as SKIP with the
// handler names, so it neither counts against the pass rate nor enters
// the expectations. Such a test is stopped 5 s after the first
// unsupported request instead of waiting for its timeout. WebSocket
// handlers are not supported.
//
// # Harness
//
// Each test gets a fresh engine.Page (800x600, DPR 1, no scrollbar
// gutters, scripting on) with its own netload.Loader (fresh cookie jar,
// no HSTS) and http.Transport. The replaced testharnessreport.js calls
// setup({output:false, timeout_multiplier}) and streams subtest results
// (add_result_callback) and the harness status (add_completion_callback)
// to the runner as batched console.log lines carrying a random token.
// testharness.js enforces its own timeouts (10 s, 60 s with <meta
// name=timeout content=long> or META: timeout=long, times the
// multiplier); the runner adds a hard timeout 10 s × multiplier later,
// flushes partial results and reports TIMEOUT. A page whose
// testharnessreport.js never ran is ERROR 3 s after load. Engine panics
// recovered by the page loop (engine.Doc.PanicCount) turn a non-passing
// test into CRASH. JS heaps are capped per runtime (-mem) and process-wide
// (jobs × mem, at most 3/4 of RAM), so a runaway test is terminated.
//
// Reftests (<link rel=match/mismatch>) render the test and the reference
// in our engine at 800x600 after load, reftest-wait removal and font
// loading, and compare RGB pixels with wptrunner's rules: references of
// one file are alternatives, references of references form a chain, and
// <meta name=fuzzy content="[ref:]maxDifference=a-b;totalPixels=c-d">
// allows differences. Reference screenshots are cached per run.
// Crashtests pass when the page loads and settles without engine panics.
//
// testdriver.js: /resources/testdriver-vendor.js is replaced
// (testdriver.go) so test_driver.click, send_keys, action_sequence (key,
// pointer, wheel sources) and set_permission work in the top-level
// document; the runner turns them into platform input events sent to the
// page. Other testdriver commands reject as unsupported, and actions in
// child frames are not supported.
//
// # Results and expectations
//
// Statuses: testharness tests have a harness status (OK, ERROR, TIMEOUT,
// PRECONDITION_FAILED) and subtests (PASS, FAIL, TIMEOUT, NOTRUN,
// PRECONDITION_FAILED); reftests and crashtests are PASS/FAIL/TIMEOUT;
// any kind may be CRASH or SKIP. Pass rates count subtests of testharness
// tests (a test without subtests counts as one unit) plus whole reftests.
//
// testdata/wpt/expectations/<group>.json holds, per test that does not
// fully pass, its non-OK status and the names of the subtests expected
// not to pass; the group is the first path component (two for css/ and
// html/). Tests not listed are expected to pass. A run reports
// REGRESSION lines (an expected-pass subtest or test-level status now
// failing) and FIXED lines (an expected failure now passing; XPASS in
// oracle terms), and exits 1 on regressions. -update rewrites the entries
// of the tests that ran, keeping other tests and "flaky": true marks
// (flaky tests are never reported). Groups without a file are reported as
// lacking a baseline.
//
// # Go test
//
// TestWPTSmoke runs the smoke suite against the expectations when
// BROWSER_WPT points at a checkout:
//
//	BROWSER_WPT=~/.cache/wpt go test ./internal/wpt -run WPTSmoke
//
// # Developer tool
//
// Like internal/oracle, this package and cmd/wpt are test tooling and are
// never linked into the browser binary; they use only the standard
// library and the engine's public API (plus the tiny engine/panichook.go
// accessor).
package wpt
