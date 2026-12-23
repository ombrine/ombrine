# internal/perfbench TODO

## Needs from other packages (found by perfbench runs)

- css / layout / engine: on the amazon-search scenario our main thread
  never goes quiet. Style recalc plus GC is about 60x Chromium on every
  step, and wheel scrolling on the results and product pages produced no
  frame within 10 s. Profiles: runs/<date>/amazon-search/ours-cpu-0-stepNN.pprof.
- engine (github-repo): in ours the "click" step follows a link to
  https://github.com/solutions/executive-insights (Chromium's clicks
  land elsewhere). From then on no Page.Eval is ever answered: the loop
  is idle, and every evaluation times out after 30 s, about 8 min per run.
  Page.Eval silently drops the script when the current document has
  scripting disabled (engine/page.go). Either that document commits as a
  failed or internal page with scripting off, or the eval is lost across
  the navigation. Please check why scripting is off there. If this is
  intended, a way for tooling to tell would help. (Another suspect is a rAF
  callback that is never scheduled on that page. MessagePort was cleared:
  it never dropped messages.)

- webapi (svg): MotionMark does not finish in ours (66e7aef). Error:
  "this.stage.element.createSVGTransform is not a function" in
  tests/core/resources/suits.js:83 (the Suits test). The fix is
  SVGSVGElement.createSVGTransform plus the SVGTransform setters it needs
  (setTranslate/setRotate/setScale). Under 166f588 it failed later:
  "TypeError: [object Object] is not iterable" at
  resources/runner/results.js:280:53, which is `new Set(array.map(...))`
  over samples recorded in the test iframe. That could be cross-realm
  array iteration; check again once Suits runs.
  (benchfix-svg, 2026-12-23) Done: webapi/svg_transform.go adds
  SVGTransform/SVGTransformList/SVGAnimatedTransformList and the
  SVGSVGElement.createSVG* factories; MotionMark now finishes in ours
  (5 of 6 runs gave a score, the results.js:280 error did not show up
  again). One run ended with no score and no js_errors: the score
  calculator had partial results, which fits an exception inside
  showResults whose "Uncaught (in promise)" report came after the result
  step and was lost when the browser was closed. Two requests:
  (1) report the per-test MotionMark scores too, e.g. a result step of
  `s.results[0][Strings.json.results.tests][suite][test][Strings.json.score]`
  (s.results is already the iterations array), and (2) wrap
  ScoreCalculator.prototype._processData in the start step to record any
  exception, so a run without a score says why.
- style (HEAD 66e7aef): in amazon-search "scroll results during load",
  Resolver.NoteMutation -> childListChanged -> hasAnchors (the :has()
  invalidation on each DOM insert) takes 2.8 s, 17% of the window. Most
  of it is applySetParts/applyDesc walking descendants
  (dom.WalkShadowIncluding plus FlatTreeChildren, which allocates).
  Profile: runs/2026-12-23-66e7aef-amazon/amazon-search/ours-cpu-0-step04.pprof.
- layout (HEAD 66e7aef): layout.hashReflect with reflect.Value.Field and
  NumField costs about 1.2 s in the same window.

## Harness

- amazon-search: no cookie-consent step (the recording session got no
  "Accepter" banner) and no variant step (the recorded product has none).
  Re-recording a session that gets the banner would bring the consent step
  back, at the cost of a new baseline.
- JetStream: with 66e7aef, ours runs 60 of 65 tests. Failures:
  - (benchfix, 2026-12-23, fixed) Sunspider and bomb-workers: "bad vector
    sum for CubeSize = 20": Math.cos(5*Math.PI/180) was one ulp off V8
    (Go's math.Cos). js/internal/jsmath now gives Chromium's Math results;
    Sunspider passes (ours 32.07, Chromium 678.96 on the lab host).
    bomb-workers then hung: it starts 26 workers at once and waits for all,
    and webapi failed the 17th and later (16-worker limit); they now queue
    for a slot (ours 31.25, Chromium 80.84).
  - (benchfix, 2026-12-23, fixed) WSL and typescript-lib: not hung; the
    engine's 30 s per-task limit stopped them (the child now runs with a
    15 min ScriptTimeLimit, and "Script terminated" counts as a page
    error). Both are 15-25x slower than Chromium (WSL 0.20 vs 3.35,
    typescript-lib 0.31 vs 6.56): interpreter loop, IC-miss property
    reads, shape lookup and GC (20-25 GB allocated per run).
  - source-map-wtb: needs WebAssembly, which is out of scope.
- amazon-search "scroll results during load": wheel scrolling from 1 s
  after the results page's first-contentful-paint entry, without waiting
  for quiet. It needs PerformancePaintTiming in ours (webapi has it). Kept
  alongside the post-quiet "scroll results" step for comparison.
- MotionMark: check how stable it is in ours once scrolling and animation
  frames are fast enough.
- (perf-gc-alloc, done) The child calls gctune.Start like cmd/browser
  (runtime_tuning.go; left out of trees without internal/gctune). Per-step
  runtime/metrics (allocated MB, GC CPU, GC cycles, live heap) are in each
  step's "runtime" and in the scenario's runtime table.

## Request from engine (compositor-thread scrolling, threadscroll agent, 2026-12-23)
- "ours" input-to-frame latency is measured with JS on the page's event loop (rAF + task, then
  scrollY), so frames presented by the engine's compositor goroutine while the loop is busy (wheel
  scrolls, engine/compositor.go) do not count. A presented-frame metric would time SendInput to the first
  OnFrame whose content reflects the input (e.g. an engine hook reporting the scroll offset of each
  presented frame); Chromium's equivalent is the presentation timestamp of the frame containing the
  scroll update. The lab measurement of that round instrumented SendInput/OnFrame by hand.
