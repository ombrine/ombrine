//go:build linux

// Package perfbench is a reproducible speed comparison of our engine
// against Chromium (cmd/perfbench). It is a developer tool, linux only, and
// never linked into the browser.
//
// # Record and replay
//
// Real page loads of popular public sites (sites.go) are recorded once into
// one archive per site (archive.go: a zip of every response, with URL,
// method, status, headers and the decoded body) under
// ~/.cache/perfbench/archives. Recording drives Chromium and then our
// engine through the recording server, which forwards cache misses to the
// real site, so the archive also holds what our engine asks for and
// Chromium does not.
//
// Replay (server.go) serves an archive from a local server with TLS
// (certificates for every host name, signed by a local CA kept in
// ~/.cache/perfbench/ca) and plain HTTP, the same bytes to both browsers.
// Chromium reaches it through --host-resolver-rules and
// --ignore-certificate-errors; our engine through a netload.Loader whose
// HTTP client dials the server and trusts the CA. Every HTML response gets
// a small script first (determinism.go): Math.random is a fixed-seed PRNG,
// and Date starts at a fixed instant (it still advances in real time).
// Content-Security-Policy headers are dropped so that script runs.
//
// # Metrics
//
// Each page run starts a fresh browser: a fresh Chromium with a new
// profile (site isolation off, so the page and its iframes share one
// renderer as in our engine; workers and any remaining out-of-process
// frames are auto-attached so their requests are seen to finish), or a fresh child process of this binary
// running engine.Page in-process (ours.go). Both report, relative to
// navigation start: first paint, first contentful paint, the load event,
// and the time until the page is quiet (scenario.go waitQuiet: the start
// of the first 1 s window after load with no network activity and at most
// 250 ms of main-thread work; POST beacons, blob: and data: URLs do not
// count, and an open request stops counting after 10 s); main-thread and
// process CPU until quiet and per second of the step; the CPU rate over 2 s
// after quiet (background animations and timers); peak memory; then
// interaction latencies (scenario.go): a fixed wheel sequence, hovering
// links, clicking text and typing into a text field, each measured from
// input dispatch to the end of the next rendered frame.
//
// The per-phase CPU breakdown comes from one instrumented run per page
// and browser. For ours, a 200 Hz CPU profile per step (pprof.go
// attributes every sample to network, HTML parse, script compile, script
// execution, style, layout, paint/raster, image decode, GC or other by its
// innermost classified frame, else by its event-loop task label) scaled to
// the process CPU measured over the same interval; for Chromium a
// DevTools trace (chrometrace.go maps trace events to the same phases by
// self time, scaled to thread time). The other runs are not instrumented
// and give the timings (median).
//
// Our engine reports its event-loop spans through engine.Tracer
// (tracer.go): the loop goroutine is locked to its OS thread so that the
// thread's CPU time (schedstat) is the main-thread CPU, and in
// instrumented runs it carries the pprof label task=<outermost span>, so
// that style and layout forced by script are told apart from rendering.
//
// Runs on one host are serialised by a host-wide lock and wait while the
// host is loaded (hostcheck.go); the load at each run start is recorded.
//
// # Benchmarks
//
// Speedometer 3 (per suite), JetStream (JS-only tests) and MotionMark run
// from local clones under ~/.cache/perfbench/bench, served by a plain local
// HTTP server (bench.go). Nothing is fetched from the network during a run.
//
// # os/exec exception
//
// Like internal/oracle, this package launches external programs
// (Chromium, and this binary as the child that runs our engine); it is
// one of the few places in the module allowed to import os/exec, and only
// because it is a linux-only developer tool.
package perfbench
