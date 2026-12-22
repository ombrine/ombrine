//go:build linux

// Package oracle is a differential test harness: it loads the same small
// HTML cases into our engine (in-process, through engine.Page in headless
// mode) and into headless Chromium (over the DevTools protocol), runs the
// same probes on both, and compares the results.
//
// # os/exec exception
//
// The browser itself must never launch external programs (no os/exec; see
// ARCHITECTURE.md). This package and cmd/oracle are developer tools that
// are never linked into the browser binary, and they are the ONLY places in
// the module allowed to import os/exec: they launch /bin/chromium as the
// reference engine. Chromium runs in its own process group with a fresh
// profile directory under the scratchpad; the group is killed on exit, on
// panic and on SIGINT/SIGTERM, and any process still carrying the profile
// directory on its command line is killed as a fallback.
//
// # Cases and probes
//
// A case is one HTML file plus a JSON spec next to it
// (testdata/oracle/<category>/<name>.html and <name>.json). Cases are
// served from a local httptest server bound to 127.0.0.1; nothing touches
// the internet. The server injects a small monitor script right after the
// doctype that records script errors (runtime, syntax, script load
// failures, unhandled rejections) and removes itself from the DOM before
// the fixture runs. See Spec and Probe for the probe kinds: layout (border
// box rect), css (computed value), link (href of the link at a point), hit
// (element at a point), js (expression → JSON), paint (bounding box of the
// pixels painted in a marker colour) and pixels (screenshot comparison).
//
// Our engine answers layout/link/hit probes from layout.Tree (BorderBox,
// LinkAt, HitTest), css/js probes through Page.Eval (getComputedStyle and
// plain expressions), and paint/pixels probes from Page.Screenshot.
// Chromium answers everything from page JavaScript and
// Page.captureScreenshot. Both run at width×800 CSS px, DPR 1, light colour
// scheme and without scrollbar gutters (Chromium --hide-scrollbars, ours
// layout.ScrollbarSize = 0).
//
// # Scoring
//
// Results are normalized (rect rounding, numeric precision inside computed
// values) and compared for exact JSON equality. A spec may carry
// known_failure: a failing case is then XFAIL, a passing one XPASS, and
// XPASS fails the run so the annotation gets removed once the bug is fixed.
package oracle
