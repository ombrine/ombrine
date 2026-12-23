# anim: CSS transitions and animations

`anim.Timeline` runs CSS Transitions and CSS Animations (`@keyframes`) for
one document. The style resolver hands every freshly computed element
style to the timeline through its `Override` hook (`Apply`): that is the
style change event, where transitions start and `animation-name` lists are
matched to running animations. Once per frame `Update` advances only the
elements that have running animations or transitions, fires events, and
reports which elements' animated values changed. Layout, paint and
`getComputedStyle` all see the animated styles. The per-frame cost is
proportional to the number of animated elements, not to the document.

## API

```go
tl := anim.New()
tl.OnEvent = func(ev anim.Event) { ... }      // queue a DOM event task
tl.SetResolver(resolver)                       // keyframes lookup (Update also sets it)
resolver.Override = tl.Apply                   // the style change hook

changed := tl.Update(doc, resolver, now)       // once per frame
resolver.InvalidateElements(tl.Dirty())        // when changed
tl.Forget(n)                                   // n was removed from the document
tl.Running() bool                              // schedule another frame?
tl.Animated(n) bool                            // n has animated values now
```

- `now` is a `time.Duration` on the document timeline: monotonic time
  since the document was created, the same clock as
  `performance.now()` and `document.timeline.currentTime`. Going
  backwards is ignored.
- `Event{Type, Target, Name, ElapsedTime, PseudoElement}`: `Type` is one of
  `animationstart`, `animationiteration`, `animationend`,
  `animationcancel`, `transitionrun`, `transitionstart`, `transitionend`,
  `transitioncancel`. `Name` is the `animationName` or the `propertyName`;
  `ElapsedTime` is in seconds; `PseudoElement` is always `""`. Events are
  delivered synchronously during `Update` (and `transitionrun` during
  `Apply`), in the order they happen. The callback must not run script
  re-entrantly: queue the dispatch (they bubble, are not cancelable, and
  use the AnimationEvent/TransitionEvent interfaces).

## What the engine does

At document creation (or before the first style computation; styles
computed before the hook was installed must be recomputed):

```go
ds.anim = anim.New()
ds.anim.OnEvent = func(ev anim.Event) { ds.queueAnimationEvent(ev) }
ds.anim.SetResolver(ds.resolver)
ds.resolver.Override = ds.anim.Apply
```

In the "update the rendering" step, after requestAnimationFrame callbacks
and before style, layout and paint:

```go
if ds.anim.Update(ds.doc, ds.resolver, ds.timelineNow()) {
    ds.resolver.InvalidateElements(ds.anim.Dirty()) // those subtrees only
    ds.needLayout = true                            // relayout and repaint
}
// ... layout (recomputes styles: Apply sees the style changes) ...
if ds.anim.Running() {
    ds.requestFrame()                               // keep animating (~60 Hz)
}
```

From the document's mutation observer, for every removed element:
`ds.anim.Forget(n)` (cancels its animations; a re-inserted element starts
without transitions).

Notes:

- `Apply` and `Update` must run on the thread that owns the resolver.
  `Update` looks up the styles of the animated elements' ancestors (to
  cancel animations in `display: none` subtrees).
- New animations and transitions start at the next `Update` (their start
  time is that frame's time); until then `Apply` renders them at their
  start, so the frame that shows a style change already shows the start
  value of its transition. Play-state changes also take effect at the next
  `Update`.
- When a document is unloaded, drop the timeline. No events are fired.
- Removing an element, or setting `display: none` on it or on an ancestor,
  cancels its animations and transitions (`animationcancel`,
  `transitioncancel`).
- While `Running()` is false, nothing changes over time. Finished and
  paused animations cost nothing per frame; they are revisited when the
  element is restyled.
- Element hit-testing and scrolling need no changes: they use the layout
  tree built from the animated styles.

## How it works

- **Base styles.** `Apply` records each element's latest base
  (un-animated) style; the previous one is the before-change style of the
  next style change. The effect of an animated element is its base style
  with the animated values applied, recomputed by `Update` at each frame
  and by `Apply` when the base changes.
- **Transitions** (CSS Transitions 1 §3). A transition starts when an
  element's new base style differs from its previous base style for a
  property listed in the new style's `transition-property` (typed
  comparisons of only those properties, propeq.go; no reflection). The property
  must be interpolable, or `transition-behavior: allow-discrete` must be
  set, and the combined duration must be positive. The start value is the
  current animated value when a transition was already running on that
  property, otherwise the previous base value. Reversing a running
  transition back to its start value shortens it by the reversing
  shortening factor. A transition is cancelled when its property is
  removed from `transition-property`, or when its target changes with a
  zero duration. Shorthands expand to longhands, and `all` means
  `css.AnimatableProperties()` (with allow-discrete,
  `css.TransitionableProperties()`). A change between values that do not
  interpolate (`css.Interpolable`) starts no transition, and cancels a
  running one, unless allow-discrete is set. Changes of inherited
  properties are ignored while an ancestor animates them, so an animated
  parent color does not start transitions on its children. A property
  that a script effect in effect animates starts no transition either (the
  animation covers both values, as in browsers).
- **Animations** (CSS Animations 1). `animation-name` entries are matched
  to running animations by name, so a re-styled element keeps its running
  animations. The other `animation-*` lists repeat cyclically. Supported:
  duration, delay (negative too), iteration count (fractional and
  infinite), direction, fill mode, play state (pausing freezes the local
  time), and the per-keyframe `animation-timing-function`. Implicit
  `from`/`to` keyframes use the base value. Keyframe styles come from
  `css.Engine.ApplyKeyframe` (it handles var(), em and inherit) and are
  cached per base style. Logical properties in keyframes map to physical
  ones by the element's writing mode and direction.
- **Composition.** Animations apply in `animation-name` order, and
  transitions apply on top of them (transitions rank above animations in
  the cascade). Values interpolate with `css.InterpolateProperty`.
  Non-interpolable values flip at 50%, and `visibility` follows the
  special rule. `animation-composition` (and its per-keyframe form)
  composites explicit keyframe values onto the underlying value (the
  result of the animations below) with `css.CompositeProperty`; implicit
  keyframes are the underlying value.
- **Bounds.** At most 200 000 elements with animation state, with 32
  animations and 128 transitions per element, 256 keyframes per rule and
  ancestor walks of depth 4096. There is no recursion. A nil Timeline, document or
  resolver is a no-op.

## Script effects and inspection (Web Animations API)

The timing model of `element.animate()` animations lives in webapi; the
timeline only renders their effects (script.go):

```go
tl.SetScriptSource(resolver, func() []*anim.ScriptEffect { ... })
tl.InvalidateScript()          // effects or progress changed (then restyle the targets)
tl.SetScriptRunning(bool)      // script animations need frames (Running includes it)
tl.HasScriptEffects(n) bool
tl.EffectStyle(r, n, under, e) // under with e applied (commitStyles)

anim.ParseDecl(name, value) (string, bool)   // validate/serialize a keyframe value
anim.CompileKeyframe([]anim.Decl) *css.Keyframe
anim.KeyframeProperties([]anim.ScriptKeyframe) []string
anim.ScriptAnimatable(name) bool
```

`ScriptEffect{Target, Keyframes []ScriptKeyframe{Offset, Easing, Props,
Composite, HasComposite}, Progress, Composite, Accumulate, Iteration}`:
`Progress` is the iteration progress (NaN: not in effect). Keyframes
composite onto the underlying value by their own composite operation, or
the effect's (`css.CompositeProperty`). With `Accumulate` (iteration
composite accumulate), `Iteration` times the final keyframe value is added
(`css.AccumulateIteration`): after interpolation for linearly additive
types, so only the result is clamped, and onto the keyframe values for
transforms (which interpolate by decomposition).
The source is called lazily, at most once per `InvalidateScript`, while
styles are computed (it must not run script). `Apply` composes, for each
element with effects, the CSS layer (transitions over animations) and
then the effects in list order (the animation composite order). Each
effect interpolates every property between its property-specific
keyframes per Web Animations §5.3 (implicit 0%/100% keyframes are the
underlying value; keyframe easing applies per interval; values are
computed with `Engine.ApplyKeyframe` against the underlying style and the
parent style). Limits: 100000 effects, 256 per element (the last ones),
1000 keyframes, 512 declarations per keyframe.

`tl.CSSAnimatedElements()` and `tl.CSSAnimations(n, now)` describe the
running CSS animations and transitions (inspect.go:
`CSSAnimationInfo{Key, Transition, Name, Index, Pending, Start, Elapsed,
Paused, Done, Delay, Duration, Iterations, Direction, Fill, Easing, Rule,
From, To, Base}`; `Key` is stable while the animation runs) for
`CSSAnimation`/`CSSTransition` objects. Read-only.

## Gaps

- Pseudo-elements (`::before`/`::after`) are not animated.
- Script effects do not animate custom properties.
- `animation-timeline` (scroll timelines) and `animation-range` are
  ignored. `@starting-style` is not applied (needs a cascade mode in css
  and style: css/TODO.md).
- Keyframe values are computed (and clamped) before they composite, so
  `opacity: 2` added to `-1` gives 0, not 1 (WPT
  clamping-001.tentative.html).
- Style change events happen when the resolver recomputes a style
  (layout, getComputedStyle), so a style that changes and changes back
  before anything computes it starts no transition (as in browsers).
  Elements whose styles are never computed (inside `display: none`) do
  not animate.
- Animated values override `!important` declarations. The spec ranks
  important declarations above animations (but below transitions).
