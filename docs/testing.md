# Testing Ombrine

Ombrine has several test systems, from plain unit tests to comparisons
with Chromium. This guide explains what each one checks, what it needs,
and how to run it.

For the rules about tests in a change, see
[CONTRIBUTING.md](../CONTRIBUTING.md#tests). To build, see
[building.md](building.md). For how the packages fit together, see
[internals.md](internals.md).

| What | Command | Needs |
|---|---|---|
| [Unit tests](#unit-tests) | `go test -timeout 60m ./...` | Go |
| [Chromium oracle](#the-chromium-oracle) | `go run ./cmd/oracle` | Linux, Chromium |
| [web-platform-tests](#web-platform-tests) | `go run ./cmd/wpt -suite smoke` | Linux, a WPT checkout |
| [test262](#test262) | `go run ./cmd/test262 -root DIR` | a test262 checkout |
| [WebGL conformance](#webgl-conformance-tests) | `go run ./cmd/webglcts -cts DIR` | Linux, a WebGL checkout |
| [Print oracle](#print-oracle) | `go run ./cmd/printoracle` | Linux, Chromium, poppler-utils |
| [Speed benchmarks](#speed-benchmarks) | `go run ./cmd/perfbench run` | Linux, Chromium |
| [Long sessions (soak)](#long-sessions-soak) | `go run ./cmd/soak run` | Linux |
| [Fuzzing](#fuzzing) | `go test -fuzz ...` | Go |
| [Race detector](#race-detector) | `CGO_ENABLED=1 go test -race ...` | Go, a C compiler |
| [WebRTC interop](#webrtc-interoperability) | `go run ./cmd/rtcinterop`, `go test -tags interop` | Linux, Chromium, OpenSSL |

All the tools under `cmd/` here are developer tools. They are never
linked into the browser, and they are the only code allowed to start
other programs (Chromium, Firefox, poppler).

## Unit tests

Every package has unit tests. Run them all from the repository root:

```sh
go test -timeout 60m ./...
```

The `engine` package alone takes 10 to 15 minutes on a busy machine,
longer than `go test`'s default 10-minute timeout. Without `-timeout`,
the timeout panic names whichever test happens to be running, which looks
like a hang in that test.

Or run the packages you changed, which is much faster:

```sh
go test ./css/... ./style
go test -run TestNthChild -v ./css
```

- Tests must pass with `CGO_ENABLED=0`, like the build.
- Each package's tests should finish within about 30 seconds.
  `go test -short` skips the slower ones in about 80 packages.
- Platform tests run on their own system: `platform/windows` on Windows,
  `platform/darwin` on macOS. Code shared between platforms is tested
  everywhere. Cross-build with `GOOS=windows go build ./...` and
  `GOOS=darwin go build ./...` to check that the rest compiles.
- Fuzz targets also run as normal tests over their seed corpus
  (`testdata/fuzz/FuzzName/`), so every crash found so far is retested by
  `go test`.

### Tests that need an environment variable

Some tests need a real display, a browser or a long time. They skip
themselves unless you opt in:

| Variable | Runs |
|---|---|
| `BROWSER_ORACLE=1` | `internal/oracle`: the oracle self-test and corpus against Chromium (`ORACLE_FILTER=regexp` limits the cases) |
| `BROWSER_WPT=DIR` | `internal/wpt`: the WPT smoke suite against a checkout |
| `BROWSER_RTC_CHROMIUM=1` | `rtc/pc`, `internal/rtctest/chromium`: calls with headless Chromium |
| `BROWSER_STRESS=1` | `engine`: stress tests (best combined with `-race`) |
| `BROWSER_RACE_REPRO=1` | reproducers for races fixed in the past |
| `BROWSER_X11_TEST_DISPLAY=:N` | `platform/x11`: tests against a real X server (Xvfb works) |
| `BROWSER_WAYLAND_TEST_DISPLAY=NAME` | `platform/wayland`: tests against a real compositor |
| `BROWSER_DBUS_REAL=1`, `BROWSER_KEYRING_REAL=1` | D-Bus and Secret Service tests on your session bus |
| `BROWSER_UI_SHOT_DIR=DIR` | `ui`: saves screenshots from the keyboard focus tests |

## The Chromium oracle

The oracle is the main check for rendering. It loads the same small HTML
cases in Ombrine and in headless Chromium, asks both the same questions,
and compares the answers: box positions and sizes, computed styles,
script results, hit testing, link targets, painted areas and pixels. It
also replays real input (clicks, typing, wheel, Tab) in both.

### Install Chromium

On Debian or Ubuntu:

```sh
sudo apt install chromium fonts-dejavu-core
```

Google Chrome works too. The oracle looks for `$CHROME`, then
`/bin/chromium`, then `chromium` on your `PATH`; `-chrome PATH` overrides
all of them. Cases use the DejaVu fonts, so install them, or text metrics
won't match.

### Run it

```sh
go run ./cmd/oracle                          # the whole corpus
go run ./cmd/oracle -filter '^grid/'         # one category (a regexp on category/name)
go run ./cmd/oracle -filter 'flex/wrap' -v   # also show expected and actual values of XFAIL cases
```

The run ends with a table per category and exits non-zero when a case
fails:

```text
category       total  pass  fail xfail xpass error  skip
block             91    70     0    21     0     0     0
TOTAL             91    70     0    21     0     0     0
oracle: OK in 15.7s (Chrome/156.0.8078.73)
```

- **pass**: every probe matches Chromium.
- **fail**: a probe differs. This must be fixed (or explained) before a
  change goes in.
- **xfail**: a known difference. The case's JSON has a `known_failure`
  note saying why.
- **xpass**: a known failure that now passes. This also fails the run, so
  that the stale note gets removed. `-update-known` updates the notes for
  you.
- **error**: the case itself is broken, for example a script error in
  Chromium.

The full corpus has about 1,370 cases and takes a few minutes. Useful
flags: `-j N` (parallel pages in our engine), `-tabs N` (parallel Chromium
tabs), `-artifacts DIR` (reference, ours and diff PNGs for failing pixel
probes), `-report out.json` and `-text out.txt` (reports), and `-a11y`
(compares accessibility trees with Chromium's).

You can also run it as a Go test:

```sh
BROWSER_ORACLE=1 ORACLE_FILTER='^float/' go test -run 'TestOracle$' ./internal/oracle
```

### Write a case

A case is an HTML file and a JSON spec with the same name, under
`testdata/oracle/<category>/`. The spec lists the probes: `layout` (a
border box), `css` (a computed value), `js` (an expression's JSON value),
`hit` (the element at a point), `link`, `paint` and `pixels`. Interaction
cases (`"kind": "interact"`) add input steps. The format is documented in
`internal/oracle` (`go doc browser/internal/oracle`); copy a nearby case
to start.

Cases are served from a local server on 127.0.0.1. They never touch the
internet.

### Firefox and WebKitGTK second opinions

When Ombrine and Chromium disagree, it helps to know what the other
engines do. The oracle can drive Firefox (over WebDriver BiDi) and
WebKitGTK (MiniBrowser over WebDriver) as well:

```sh
sudo apt install firefox-esr webkit2gtk-driver xvfb
go run ./cmd/oracle -engine firefox -filter '^inline/'
go run ./cmd/oracle -engine webkit -filter '^inline/'
go run ./cmd/oracle -second-opinion          # re-run failing and XFAIL cases on the other two engines
```

`-second-opinion` prints, for each disputed case, whether Firefox and
WebKit side with Ombrine or with Chromium. If both side with us, the
difference is a Chromium quirk or an unspecified area, and the case
records that in its `second_opinion` field. WebKitGTK's MiniBrowser has no
headless mode, so the oracle starts an Xvfb server for it. Executables
are found through `$FIREFOX` and `$WEBKIT_DRIVER` (or `-firefox`,
`-webkit`), then the usual paths.

## web-platform-tests

`cmd/wpt` runs [web-platform-tests](https://github.com/web-platform-tests/wpt)
(WPT) in our engine, headless, with a WPT server written in Go. It needs
no Python and no other browser. Results are compared with checked-in
expectations, so a run reports regressions.

WPT is not part of the repository. Clone it (about 1.2 GB):

```sh
git clone --depth 1 https://github.com/web-platform-tests/wpt ~/.cache/wpt
```

The expectations in `testdata/wpt/expectations/` were recorded at the WPT
commit named in [testdata/wpt/README.md](../testdata/wpt/README.md); other
commits may give different results. Run from the repository root:

```sh
go build -o /tmp/wpt ./cmd/wpt
/tmp/wpt -suite smoke                            # a quick check against the expectations
/tmp/wpt -suite dom,html -j 8 -out /tmp/wpt-out  # suites, with results and a summary
/tmp/wpt dom/nodes url/url-constructor.any.js    # some directories or files
/tmp/wpt -suite cssom -update                    # rewrite the expectations of the tests that ran
```

- Suites: `dom`, `html`, `apis`, `fetch`, `misc`, `cssom`, `layout`,
  `acid`, `smoke` and `all`.
- `-wpt DIR` points to the checkout (default `$BROWSER_WPT`, then
  `~/.cache/wpt`).
- A run prints `REGRESSION` lines (an expected pass now fails) and `FIXED`
  lines (an expected failure now passes), and exits 1 on regressions. Tests
  that need a Python handler we haven't ported, service workers or
  WebSockets are reported as SKIP.
- `-out DIR` writes `results.jsonl`, `results.json` and a summary.
  `-resume` continues an interrupted run, and `-from FILE -update` turns
  a saved run into expectations.

The full option list and the expectation format are in
`go doc browser/internal/wpt`. Current pass rates per directory are in
[testdata/wpt/README.md](../testdata/wpt/README.md).

## test262

`cmd/test262` runs the [ECMAScript conformance suite](https://github.com/tc39/test262)
against the JavaScript engine, in-process. Every test gets a fresh
runtime with a time limit (10 s) and a memory limit (512 MiB).

```sh
git clone --depth 1 https://github.com/tc39/test262 ~/test262
go run ./cmd/test262 -root ~/test262 -j 8                       # language and built-ins
go run ./cmd/test262 -root ~/test262 built-ins/Array/prototype/map
go run ./cmd/test262 -root ~/test262 -failures /tmp/fail.txt -depth 2
```

Paths are relative to the checkout's `test/` directory. The summary gives
pass rates per directory. Features the engine deliberately lacks are
skipped; the list and the current results are in
[js/TEST262.md](../js/TEST262.md).

## WebGL conformance tests

`cmd/webglcts` runs the [Khronos WebGL conformance tests](https://github.com/KhronosGroup/WebGL)
against the software WebGL implementation, one fresh page per test file.

```sh
git clone --depth 1 https://github.com/KhronosGroup/WebGL ~/webgl
go build -o /tmp/webglcts ./cmd/webglcts
/tmp/webglcts -cts ~/webgl/sdk/tests -out /tmp/cts               # WebGL 1 and WebGL 2
/tmp/webglcts -cts ~/webgl/sdk/tests -suite webgl1 conformance/glsl
/tmp/webglcts -from /tmp/cts/results.jsonl -base /tmp/old/results.jsonl   # compare two runs
```

A file passes when it finishes with no failed assertion. The summary
gives the pass rate per directory and over the core directories.

## Print oracle

`cmd/printoracle` prints the cases in `testdata/print/` to PDF with our
engine and with Chromium, reads both PDFs back, and compares the page
count and the first and last line of every page.

```sh
sudo apt install chromium poppler-utils
go run ./cmd/printoracle                       # ours against Chromium
go run ./cmd/printoracle -run 'table|flex'     # some cases
go run ./cmd/printoracle -chrome=false         # ours against the recorded Chromium results
go run ./cmd/printoracle -update -ours=false   # record Chromium's results in testdata/print/expect
```

The run ends with a table: each case's page count in Chromium and in
Ombrine, and the first difference. As in the layout oracle, XFAIL marks a
known difference. `-chrome=false` needs neither Chromium nor poppler.
`-out DIR` keeps the PDFs and, using poppler's `pdftoppm`, PNGs of failing
pages. `-validate file.pdf` checks the oracle's own PDF text reader
against poppler's `pdftotext`.

## Speed benchmarks

`cmd/perfbench` compares Ombrine's speed with Chromium's on recorded
copies of real sites, on multi-step scenarios and on public benchmarks.
Both browsers get the same bytes from a local replay server, so runs are
repeatable and need no network.

```sh
go run ./cmd/perfbench list                                   # scenarios and recorded archives
go run ./cmd/perfbench record -scenario amazon-search         # record from the live site (once)
go run ./cmd/perfbench run -scenario amazon-search -browsers ours
go run ./cmd/perfbench run -scenario amazon-search -baseline ~/.cache/perfbench/runs/OLD
go run ./cmd/perfbench run -no-pages -bench sp3,jetstream,motionmark
```

- Data lives in `~/.cache/perfbench` (archives, runs, the latest
  `scoreboard.md`), never in the repository. `-root DIR` moves it.
- Each run reports first paint, the load event, the time until the page
  is quiet, main-thread and process CPU, memory, and the latency of
  scrolling, hovering, clicking and typing. Run 0 of each scenario is
  profiled and gives a CPU breakdown by phase (parse, script, style,
  layout, paint, image decoding, GC).
- `-runs N` sets the runs per browser (default 3); the timings are
  medians.
- Runs on one machine are serialized by a lock, and wait while the
  machine is busy, so results stay comparable.
- The benchmarks (Speedometer 3, JetStream, MotionMark) run from local
  clones under `~/.cache/perfbench/bench`.

### The amazon.fr workflow

`amazon-search` is the main speed yardstick. It loads the amazon.fr home
page, types a search, opens the results, scrolls them while they are
still loading, and opens a product. Record it once, then compare against
a saved run after every performance change:

```sh
go run ./cmd/perfbench run -scenario amazon-search -browsers ours -baseline ~/.cache/perfbench/runs/BEFORE
```

The `scoreboard.md` of the run shows each step's timings next to the
baseline's.

## Long sessions (soak)

`cmd/soak` browses for hours the way a person does and records how
memory, the garbage collector and responsiveness hold up. It drives the
real browser (the `ui` package and the engine, the code the GUI runs)
through headless windows, on recorded sites served by the perfbench
replay server, so a session is repeatable and needs no network.

```sh
go run ./cmd/soak serve -info /tmp/replay.json &            # replay server (perfbench archives)
go run ./cmd/soak run -replay /tmp/replay.json -out /tmp/soak-a -profile a
go run ./cmd/soak run -replay /tmp/replay.json -out /tmp/soak-e -profile e -memory 8G
go run ./cmd/soak report -out /tmp/soak-a                   # rebuild the charts of a run
go run ./cmd/soak record -site youtube-watch -loads 2       # record a soak-only site (once)
go run ./cmd/soak chrome -replay /tmp/replay.json -out /tmp/soak-chrome -tabs 20  # Chromium reference
```

- Profiles (`-profile`): `smoke` (6 min, 6 tabs), `a` (1 h, 20 tabs),
  `b` (4 h, 50 tabs, tabs closed and reopened, idle periods of 10–30
  min), `c` (100 tabs, mostly idle), `e` (1 h, 50 tabs, meant for
  `-memory 8G`, an 8 GB laptop: the GC soft limit and the DOM budget
  shrink to match), `compare` (20 tabs, for `soak chrome`).
  `-duration` and `-tabs` override a profile; `-seed` changes the
  random session (same seed, same session).
- A session opens tabs (a window holds 30, then Ctrl+N opens another),
  then mixes amazon.fr-style flows (search, results, product, gallery,
  back and forward), news, video, maps and long articles with scrolling,
  typing, tab switching, history navigation, closing and reopening tabs,
  and idle pauses. At the end it closes every tab but one, waits, forces
  a collection and checks that the heap and RSS come back.
- Every `-interval` (15 s) it samples RSS and PSS, the Go heap (live,
  goal, stacks), GC cycles and pauses (p50, p99, max), GC CPU share,
  goroutines, threads and file descriptors, the governor's per-tab
  weights, discards and restores, the live page and document counts, the
  size of every registered cache (`internal/memstats`), and the latency
  of wheel and key input on the foreground tab.
- Output, in `-out`: `samples.csv` and `samples.jsonl`, `events.jsonl`
  (every action), `summary.json`, `report.html` with the charts (also
  as `chart-*.svg`), heap and goroutine profiles every 30 min, and
  `retained.txt` when closed pages survive the final collection (their
  reference paths from the GC roots, from `internal/retain`).
- A run uses up to the memory it is given: run it in a memory-capped
  scope (`systemd-run --user --scope -p MemoryMax=16G ...`) on a shared
  machine. `GOMAXPROCS` caps the cores.
- The unit tests `ui/soakleak_test.go` and `engine/leak_test.go` are the
  CI-sized versions of the close-everything check.

## Memory benchmark

`cmd/membench` answers "what does a tab cost, and who holds it": it
loads recorded pages (the same replay server as the soak) in the real
browser through a headless window, and in Chromium, and compares.

```sh
go run ./cmd/soak serve -info /tmp/replay.json &
for s in blank wikipedia-en amazon-search lemonde mix10; do
  go run ./cmd/membench run    -replay /tmp/replay.json -out /tmp/mem -scenario $s
  go run ./cmd/membench chrome -replay /tmp/replay.json -out /tmp/mem -scenario $s
done
go run ./cmd/membench report -out /tmp/mem      # writes /tmp/mem/report.md
go run ./cmd/membench list                      # scenario names
```

- A scenario is a list of URLs, one tab each (`mix10` opens ten
  different sites); `-urls a,b` with `-scenario NAME` measures pages
  that have no scenario. One process per scenario, so that one page's
  garbage is never charged to the next; `blank` is the baseline that
  the report subtracts.
- Each tab is loaded from the address bar, left to settle, scrolled to
  the bottom and back. Samples are taken when everything has settled
  and again after a forced collection: private memory of the process
  (`RssAnon` plus swap), PSS, and the Go heap (live, unused spans,
  stacks, runtime metadata). For Chromium the same figures are summed
  over all its processes, before and after
  `HeapProfiler.collectGarbage`.
- The live heap is attributed to owners (DOM, style, layout, paint,
  raster tiles, frame buffers, images, fonts and text, JS heap, JS
  code, webapi, network, ...) from the heap profile: each allocation
  goes to the first frame of its stack, innermost first, that matches
  a rule in `internal/membench/heap.go`. The report lists the largest
  allocation sites of each scenario, and `heap-ours-*.pprof` is kept
  for `go tool pprof`.
- Options: `-w`, `-h` (in device pixels), `-dpr` (a phone is
  `-w 1080 -h 2190 -dpr 2.625`; Chromium then gets the same viewport
  and pixel ratio, and the log shows what its page reports),
  `-settle` and `-final` (waits; use `-final 45s` or more to see what
  background tabs give back once they have been hidden for a while),
  `-hidden-layout 20s` (hidden tabs give their layout back after that
  long; the browser only does it under memory pressure, which `-trim`
  reports), `-behind` (an empty tab in front, so that every page is
  hidden), `-show` (at the end, show each hidden tab again and time its
  first frame: `show_ms` in the result),
  `-idle` (extra samples while idle), `-tag` (a name for a variant, to
  compare two builds in one directory), `-nogctune` (the Go defaults
  instead of the browser's GC policy).
- The heap profile's own bookkeeping is subtracted from our totals. A
  run is repeatable to a few percent; compare builds on the same
  machine.

## Fuzzing

Every parser of untrusted input has fuzz targets, written with Go's
native fuzzing. There are about 450.

### Naming and layout

- Targets are `func FuzzXxx(f *testing.F)` in the package's `_test.go`
  files, named after what they parse: `FuzzDataURL`, `FuzzCMap`,
  `FuzzAV1`, `FuzzParseManifest`. A suffix tells variants apart, such as
  `FuzzCFFDeep` or `FuzzAV1StructuredStill`.
- The seed corpus is added with `f.Add`, and found inputs live in
  `testdata/fuzz/FuzzXxx/`. Plain `go test` runs all of them.

### Budgets: internal/fuzzcheck

A target should catch inputs that are too slow or allocate too much, not
only panics. Wrap the body in `fuzzcheck.Run`:

```go
func FuzzDecode(f *testing.F) {
	f.Add([]byte("seed"))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			_, _ = Decode(data)
		}, data)
	})
}
```

| Limit | Default | Override | When exceeded |
|---|---|---|---|
| Wall time of one input | 1 s | `FUZZ_SLOW` | logged (an error with `FUZZ_STRICT=1`) |
| Bytes allocated by one input | 256 MiB | `FUZZ_ALLOC` (MiB) | logged (an error with `FUZZ_STRICT=1`) |
| Hang | 20 s | `FUZZ_HANG` | the process crashes with all goroutine stacks |
| Live heap | 2 GiB | `FUZZ_HEAP` (MiB) | the process crashes with all goroutine stacks |

The hard limits crash the process, so the fuzzer records the input as a
crasher. `fuzzcheck.RunLimits` sets other limits for one target. With
`FUZZ_FINDINGS=DIR`, slow and allocation-heavy inputs are also saved to
DIR in the corpus format, ready to copy into `testdata/fuzz/FuzzXxx/`.

### Run a target

`-fuzz` takes a regexp that must match exactly one target in the
package, so anchor it:

```sh
go test -run '^$' -fuzz '^FuzzDataURL$' -fuzztime 60s ./netload
```

When the fuzzer finds a crash, it writes the input to
`testdata/fuzz/FuzzDataURL/` and prints the command that reproduces it.
Fix the bug, and keep the file: it is now a regression test.

To reproduce a slow input with the budgets enforced:

```sh
FUZZ_STRICT=1 go test -run 'FuzzDataURL/0123abcd' ./netload
```

### Run a campaign

For a longer campaign, run one target at a time per process, cap the
memory, and restart after each crash so that one finding doesn't stop
the run:

```sh
export GOMEMLIMIT=2GiB FUZZ_FINDINGS=$HOME/fuzz-findings
for t in FuzzDataURL FuzzSetCookie FuzzSniff; do
  ( ulimit -v 8000000
    nice -n 19 go test -run '^$' -fuzz "^$t\$" -fuzztime 1h -parallel 4 ./netload ) > "$t.log" 2>&1
done
```

List a package's targets with `go test -list '^Fuzz' ./netload`. After
the campaign, check the logs and `testdata/fuzz/` for new crashers, and
`$FUZZ_FINDINGS` for slow inputs.

## Race detector

The race detector needs cgo, so this is the one place where you turn it
on, for the test run only. You need a C compiler (gcc or clang):

```sh
CGO_ENABLED=1 go test -race ./js/regexp ./internal/fuzzcheck
CGO_ENABLED=1 go test -race ./engine/...
BROWSER_STRESS=1 CGO_ENABLED=1 go test -race -run Stress ./engine
```

- Never ship a cgo build: this is for testing only.
- Code runs 5 to 20 times slower under `-race`. Tests that check timing
  read a `raceSlowdown` constant (from `racebuild_on_test.go`) to scale
  their limits. Use it in new timing-sensitive tests.
- `CGO_ENABLED=1 go test -race ./...` covers everything but takes a long
  time. Run it on a machine with many cores.
- Memory grows 5 to 10 times under `-race`. The engine package run as one
  process reached 28 GB, so never run it whole. Split it by test name and
  cap each process:

  ```sh
  CGO_ENABLED=1 go test -race -c -o /tmp/engine.race ./engine
  cd engine && /tmp/engine.race -test.list . > /tmp/engine.tests
  # then, for each group of about 60 names:
  GOMAXPROCS=2 GOMEMLIMIT=6GiB /tmp/engine.race -test.cpu=2 \
      -test.run '^(TestA|TestB|...)$'
  ```

  `TestHostilePagesBudgets` alone goes past 8 GB under `-race`, by
  design (it fills its heap budget, and the detector's shadow memory comes
  on top). The other engine tests stay under 3 GB per group of 55.
- Full sweep routine (before a release, and nightly on a spare machine):
  build a `-race` test binary for each package in `go list ./...`. Run
  each one once with `-test.cpu=2`. Run packages with more than about 60
  tests in groups, as above. Kill any process that goes over 8 GB and
  report it. Then run the engine stress tests and two minutes of `-race`
  fuzzing on the concurrent targets (rtc ice/dtls/sctp/turn/pc, netload
  Fetch/Cache, media/pipeline, vp9 and av1 sequences, webapi WebSocket,
  MediaSource and StructuredClone). Group the reports by the first
  `browser/` frames of the two accesses. Tests that only time out or miss
  a time limit under `-race` are not races. Fix them with
  `raceSlowdown`.

## WebRTC interoperability

WebRTC is tested at three levels.

1. **Unit and hostile-peer tests** run with `go test ./rtc/...`, in
   memory, with no network.
2. **Protocol interop** with OpenSSL (DTLS 1.2, SRTP keys) and Chromium
   (data channels over our DTLS and SCTP). These tests are behind the
   `interop` build tag because they open real sockets and start other
   programs:

   ```sh
   sudo apt install openssl chromium
   go test -tags interop -run OpenSSL -v ./rtc/dtls
   go test -tags interop -run Chromium -v ./rtc/dtls ./rtc/datachannel
   BROWSER_RTC_CHROMIUM=1 go test -run TestChromiumCall ./rtc/pc
   ```

   Tests skip when OpenSSL or Chromium is missing.
3. **`cmd/rtcinterop`** compares the JavaScript API with Chromium's and
   runs a call matrix:

   ```sh
   go run ./cmd/rtcinterop probe -out /tmp/chromium.json     # record Chromium's API answers
   go run ./cmd/rtcinterop probe -diff testdata/rtc/probes/chromium.json /tmp/chromium.json
   go run ./cmd/rtcinterop call -codecs VP8                  # Chromium-to-Chromium call rows
   go build -o /tmp/ombrine ./cmd/browser
   go run ./cmd/rtcinterop call -codecs VP8 -browser /tmp/ombrine   # plus rows with Ombrine
   ```

   `probe` loads a page that checks interface shapes, defaults, error
   names and capabilities, and writes the answers. The recorded answers
   in `testdata/rtc/probes/chromium.json` are what our engine must match;
   `-diff` compares two answer files (after a Chromium update, for
   example), and `probe -serve ADDR` serves the page so you can load it
   in Ombrine by hand. `call` checks frames, audio tone, and data
   channel round trips from received media. It exits 1 when a row fails.
   With `-browser`, Ombrine calls Chromium and Chromium calls Ombrine on
   the same page, each Ombrine page in its own process driven over MCP;
   without it those rows are listed as "n/a".
   `BROWSER_RTC_CHROMIUM=1 go test -run TestChromiumCall ./rtc/pc` calls
   Chromium from our WebRTC stack without the browser around it.

Known limits of the WebRTC implementation are in `rtc/LIMITATIONS.md`.
