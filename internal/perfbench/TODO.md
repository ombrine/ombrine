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

- js / webapi: MotionMark does not finish in ours: "TypeError: [object
  Object] is not iterable" at resources/runner/results.js:280:53, which
  is `new Set(animationSamplesData.map(...))`. The array is derived from
  samples that the test iframe recorded. Hypothesis: arrays (or their
  Symbol.iterator) from another realm do not iterate in ours, while the
  spec says well-known symbols are shared by all realms. To check:
  `new Set(frames[0].eval('[1,2]'))`.

## Harness

- amazon-search: no cookie-consent step (the recording session got no
  "Accepter" banner) and no variant step (the recorded product has none).
  Re-recording a session that gets the banner would bring the consent step
  back, at the cost of a new baseline.
- JetStream: the nested-iframe fix that lets its driver run in ours is in
  the working tree, not in the HEAD the 2026-12-23b baseline measured.
  Re-baseline JetStream for ours once it is committed.
- MotionMark: check how stable it is in ours once scrolling and animation
  frames are fast enough.
- (perf-gc-alloc, done) The child calls gctune.Start like cmd/browser
  (runtime_tuning.go; left out of trees without internal/gctune). Per-step
  runtime/metrics (allocated MB, GC CPU, GC cycles, live heap) are in each
  step's "runtime" and in the scenario's runtime table.
