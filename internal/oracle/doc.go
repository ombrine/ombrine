//go:build linux

// Package oracle is a differential test harness: it loads the same small
// HTML cases into our engine (in-process, through engine.Page in headless
// mode) and into a headless reference engine, runs the same probes on
// both, and compares the results.
//
// # Reference engines
//
// Chromium (the default reference, against which known_failure markers
// are kept) is driven over the DevTools protocol (cdp.go, cdp_input.go);
// Firefox over WebDriver BiDi (firefox.go: Firefox's own remote agent on
// a loopback WebSocket); WebKitGTK over classic WebDriver HTTP
// (webkit.go: WebKitWebDriver driving MiniBrowser). All three clients are
// pure Go (stdlib only; websocket.go is a minimal RFC 6455 client). Each
// implements RefBrowser/RefPage (refengine.go): a page whose viewport is
// exactly width×800 CSS px at DPR 1 before navigation, JSON evaluation,
// viewport screenshots, real input, and (CDP, BiDi) a protocol-level
// exception channel.
//
//	go run ./cmd/oracle -engine chromium|firefox|webkit
//	go run ./cmd/oracle -second-opinion
//
// With -second-opinion every case that fails or is XFAIL against the
// reference is re-run on the other two engines, and an agreement matrix is
// printed: for each such case and each engine, whether that engine sides
// with ours or with the reference on the failing probes (or neither, n/a
// when its driver cannot perform a step, error when the case does not run
// cleanly there). If both side with us, the difference is a reference
// quirk or an underspecified area, and the case records that in its
// second_opinion field; if both side with the reference, it is our bug.
//
// Engine differences are normalized: cases pin DejaVu fonts; scrollbars
// take no layout space (Chromium Emulation.setScrollbarsHidden, Firefox
// overlay scrollbars, WebKitGTK overlay scrolling, ours
// layout.ScrollbarSize = 0) unless a case sets "scrollbars" (Chromium and
// ours only: classic 15px scrollbars); light colour scheme unless a case
// sets "color_scheme": "dark" (Chromium and ours only); no smooth
// scrolling; DPR 1.
//
// # os/exec exception
//
// The browser itself must never launch external programs (no os/exec; see
// ARCHITECTURE.md). This package and cmd/oracle are developer tools that
// are never linked into the browser binary (linux-only build tag), and they
// are the ONLY places in the module allowed to import os/exec: they launch
// the reference browsers (and WebKitWebDriver, and Xvfb if WebKitGTK needs
// a display). Every browser runs in its own process group with a fresh
// profile directory (default: <user cache dir>/oracle-profiles, or
// $ORACLE_TMP / -tmp); the group is killed on exit, on panic and on
// SIGINT/SIGTERM (KillAll), and any process still carrying the profile
// directory or the run's token is killed as a fallback. Close then removes
// the profile directory (only an uncatchable SIGKILL or crash leaves one).
//
// # Cases and probes
//
// A case is one HTML file plus a JSON spec next to it
// (testdata/oracle/<category>/<name>.html and <name>.json). Cases are
// served from a local httptest server bound to 127.0.0.1; nothing touches
// the internet. See Spec and Probe for the probe kinds: layout (border
// box rect), css (computed value), link (href of the link at a point), hit
// (element at a point), js (expression → JSON), paint (bounding box of the
// pixels painted in a marker colour) and pixels (screenshot comparison).
// A case may set extra response headers (Spec.Headers; static resources
// use a "<file>.headers" sidecar), e.g. Content-Security-Policy for
// header-only directives; the monitor then carries nonce="oracle-monitor"
// (testdata/oracle/csp).
//
// Our engine answers layout/link/hit probes from layout.Tree (BorderBox,
// LinkAt, HitTest), css/js probes through Page.Eval (getComputedStyle and
// plain expressions), and paint/pixels probes from Page.Screenshot. The
// reference engines answer everything from page JavaScript and their
// screenshot command.
//
// # Interaction cases
//
// A spec with "kind": "interact" carries steps (see Step): pointer moves,
// button presses, clicks (single, double, triple) at element-relative or
// absolute viewport points (optionally inside a same-origin iframe),
// wheel scrolls, key presses, typed text, IME-less text insertion, Tab
// traversal, and waits for frames, milliseconds or a JS condition. Steps
// run after load and settling, as real input: CDP
// Input.dispatchMouseEvent/dispatchKeyEvent/insertText in Chromium,
// WebDriver actions in Firefox and WebKit (no text insertion there:
// n/a), and Page.SendInput in ours, the path the GUI uses for window
// system events. After every step each engine waits two animation frames
// and a task. The probes then run as usual (case category: interact).
//
// # Harness integrity
//
// The server injects a monitor script right after the doctype of every
// served page, so it runs before any fixture script in every engine. It
// records runtime and syntax errors, script load failures and unhandled
// rejections (a same-origin child frame records into its parent), tracks
// external scripts still loading (settling waits for them, so late,
// script-inserted loads are not missed), and removes itself from the DOM.
// Independently, Chromium's Runtime.exceptionThrown, Firefox's
// log.entryAdded and our console hook report uncaught errors the monitor
// cannot see (srcdoc frames). A comparison fails if either side had a
// script error during the run, even when every probe matches: errors in
// the reference make the case an error (fix it or set allow_errors),
// errors in ours make it a failure.
//
// Full runs start with self-checks: alternating viewport widths (800,
// 480, 1000, 600, 800) must give exactly that innerWidth/clientWidth
// (no scrollbar gutter on a tall page), 800px height, DPR 1 and a
// matching width media query in every engine of the run; every fault
// fixture (syntax error, runtime error, script load error, late load,
// load-handler error and rejection, async load-handler rejection, child
// frame error, timer error, srcdoc frame error where a channel exists)
// must be reported by each engine; an interaction control page must give
// fixed results (click, type, Backspace, wheel, Tab) in each engine; and
// deliberately wrong expectations must fail.
//
// # Scoring
//
// Results are normalized (rect rounding, numeric precision inside computed
// values) and compared for exact JSON equality. A spec may carry
// known_failure: a failing case is then XFAIL, a passing one XPASS, and
// XPASS fails the run so the annotation gets removed once the bug is fixed.
package oracle
