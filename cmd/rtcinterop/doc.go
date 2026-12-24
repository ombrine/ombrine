// Command rtcinterop is the WebRTC interop harness of design d.2: it drives
// headless Chromium (internal/rtctest/chromium) as the reference peer and
// records the API answers our engine must match.
//
// Usage:
//
//	rtcinterop probe [-out testdata/rtc/probes/chromium.json] [-chrome exe]
//	    Load the embedded probe page (probe.html) in Chromium and write the
//	    normalised answers: interface shapes, defaults, capabilities, error
//	    names and messages, legacy behaviours, the services'
//	    feature-detection checks. The Chromium version is recorded.
//	rtcinterop probe -serve 127.0.0.1:8090
//	    Only serve the probe page (to load it in another engine by hand).
//	rtcinterop probe -diff a.json b.json
//	    Compare two probe files (a = reference): missing and extra members
//	    and answers that differ. Exit status 1 when they differ.
//	rtcinterop call [-codecs VP8,H264,VP9,AV1] [-offerers A,B] [-dc both] [-browser exe]
//	    Run the call matrix: Chromium to Chromium, and with -browser our
//	    browser to Chromium and back, over the in-process signal server
//	    (internal/rtctest/signal call.html with fake=1 sources), and print
//	    pass/warn/FAIL with time to connected,
//	    frames, marker loss, tone frequency and data channel RTT, plus Go
//	    cross-checks (internal/rtctest/check): frame markers decoded from
//	    screenshots of the remote video, and tone, burst period and
//	    glitches from 2.5 s of received PCM. FAIL: not connected, wrong
//	    codec, too few frames, no marker, wrong tone, no data channel RTT;
//	    warn: marker anomalies (loss > 25 %, misordered counters). Exit
//	    status 1 when a row fails. Our browser runs one process per page,
//	    driven over MCP on stdio (-mcp -mcp-eval, see ours.go); without
//	    -browser its rows are listed as n/a.
//
// Limits: every wait has a timeout, page results are capped by the
// chromium package (MaxReportBytes), probe files by maxProbeFile.
//
// Owner: API-INTEROP (videoconferencing design, seat 13). Test-only tooling
// for lab hosts (uses os/exec through internal/rtctest/chromium); never
// linked into the browser.
package main
