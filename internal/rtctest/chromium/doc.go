// Package chromium drives headless Chromium as the reference WebRTC peer
// (design d.2 item 3): it launches headless Chromium with the fake-device
// switches, opens the signal test pages (internal/rtctest/signal) as
// peers and reads their reports.
//
// The DevTools client (cdp.go) is a small copy of internal/oracle's with
// the same headless switches. It does not import internal/oracle because
// that package links the whole browser engine, and with it every rtc
// package under construction, into this harness.
//
//	b, err := chromium.Launch(chromium.Options{DisableMDNS: true})
//	p, err := b.OpenPeer(ctx, srvURL+"/call.html?room=r&peer=a&fake=1")
//	err = p.WaitFor(ctx, `window.__rtcReport().ready`, 20*time.Second)
//	rep, err := p.Report(ctx)
//
// Options.Args is the exact switch list (unit-tested without Chromium).
// Report mirrors window.__rtcReport() of call.html and loopback.html with
// typed fields for what the checks need and the raw JSON kept.
//
// Process handling (own process group, kill on exit) is Linux-only like
// internal/oracle's; elsewhere only the browser process is killed.
//
// Tests: the unit tests need no browser; TestChromiumCall runs a real
// Chromium-to-Chromium call and is skipped unless Chromium is found and
// BROWSER_RTC_CHROMIUM=1 is set (lab hosts only).
//
// Limits: report JSON is capped at MaxReportBytes, WaitFor polls at most
// every 100 ms and always ends at its timeout or the context deadline.
//
// Owner: API-INTEROP (videoconferencing design, seat 13). Test-only tooling
// (uses os/exec): never import it from browser code.
package chromium
