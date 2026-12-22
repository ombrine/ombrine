# webapi

Package `webapi` exposes the Web platform to scripts: it binds the `js`
engine to the `dom`, `css`/`style`, `layout`, `netload` and `canvas`
packages. One `*webapi.Window` is one browsing context's global object
(`window`) plus its `js.Runtime`. The engine creates it through
`NewWindow(host, opts)` and drives it from its event-loop goroutine.

All Window methods (and every JS callback) must run on the engine's loop
goroutine. The only goroutine-safe entry points are `Interrupt` and the
`Host.PostTask` callbacks that bindings post themselves (fetch, XHR,
FileReader, external scripts) via `Window.Post`.

## Engine-facing API

Driving the event loop:

| Method | Purpose |
|---|---|
| `NewWindow(h Host, opts Options) *Window` | Creates the window for `h.Document()`. Sets `doc.Window` and, if the engine has not installed one, `doc.ActivationHook`. |
| `SetParser(p *html.Parser)` | Parser building the document, so `document.write` inserts at the insertion point. Pass `nil` once parsing is done. After that, `document.write` implicitly calls `document.open()` and replaces the document. |
| `ExecuteScript(el, src, url)` / `ExecuteModule(el, src, url)` | Runs a classic or module script (`el` becomes `document.currentScript`). Exceptions are reported through the `error` event and the console. A microtask checkpoint follows. |
| `DispatchEvent(target *dom.Node, ev *dom.Event) bool` | Dispatches a trusted event (`isTrusted` true). Set `ev.Interface` (for example `"MouseEvent"`) and `ev.Detail = &webapi.EventData{...}`. A `nil` target means the window. UI events (Mouse/Pointer/Wheel/Keyboard/Focus/Input/Composition/Touch, click, input) are marked `composed` so they cross shadow boundaries. |
| `DispatchTo(t dom.EventTarget, ev)` | Same as `DispatchEvent`, but for any target. |
| `NextTimerDeadline() (time.Time, bool)` / `RunDueTimers(now)` | Timers. Each timer runs as its own task, followed by a checkpoint. |
| `HasAnimationFrameCallbacks()` / `RunAnimationFrameCallbacks(ts)` | rAF. `ts` uses the `performance.now()` timebase (`NowMS()`). |
| `UpdateRenderingObservers()` / `HasRenderingObservers()` | Re-evaluates `matchMedia` lists, then runs ResizeObserver and IntersectionObserver steps. Call it once per frame after layout (the engine does). |
| `PerformMicrotaskCheckpoint()` | Drains promise jobs, delivers MutationObserver records and reports unhandled rejections. |
| `FireLifecycle(name)` | `"DOMContentLoaded"`, `"load"` (plus `pageshow`), `"pagehide"`, `"beforeunload"`, `"unload"`, `"visibilitychange"`; any other name fires a plain event at the window. |
| `FireBeforeUnload() bool`, `SetHidden(bool)` | Prompt-to-unload check and visibility state. |
| `PopState(state any, url string)` | Same-document history traversal: sets the URL and `history.state`, fires `popstate`, and fires `hashchange` if only the fragment changed. `state` is the value webapi passed to `Host.PushState`. |
| `FireScroll(n *dom.Node)` | Queues a `scroll` event after user scrolling (`nil` means the viewport). |
| `Click(n, trusted)`, `Focus(n)`, `Blur(n)` | Script-like activation and focus helpers. |
| `FormActivation(target, ev)` | webapi's submit/reset button activation (`requestSubmit` semantics, `submit`/`formdata` events, GET via `Host.Navigate`, POST via `FormSubmitter`). For an engine whose own ActivationHook wants it. |
| `ImplicitSubmission(field)` | Enter in a text field (default button activation, or submission). |
| `LookupBlobURL(u)` (package func) | Bytes and type behind a live `blob:` URL (also registered as a netload scheme). |
| `CanvasBitmap(n) *image.RGBA` | Current bitmap of a `<canvas>` with a 2D context. |
| `Interrupt(reason)` | Aborts running JS (goroutine-safe). The script is reported as terminated and the page stays usable. |
| `Close()` | Stops timers and callbacks and releases the window. |
| `Eval(src) (js.Value, error)` | Evaluates code and returns the error instead of reporting it (for tests and devtools). |

Console output is capped: one message is at most `ConsoleMaxMessageBytes`
(64 KiB, cut with "…"), and a window sends at most `ConsoleMaxMessages`
(10000) messages, then one `ConsoleTruncatedNotice` warning and nothing
more.

Options: `TimeLimit` caps every entry into JS (default 10s, negative
disables it). When it fires, the script gets the console warning
`Script terminated: ...` and the page stays usable. `MemoryLimit`,
`UserAgent`, `DevicePixelRatio`, `ScreenWidth`/`ScreenHeight`,
`Language` and `Debug` (prints Go stacks of internal errors) are also
available.

### Host

The interface is defined in `host.go`. Optional extensions are discovered
by type assertion:

* `HistoryLengther` provides `history.length`.
* `FormSubmitter` handles POST form submission. Otherwise the form
  bindings use `Host.Navigate` for GET.
* `DevicePixelRatioer` provides a live `devicePixelRatio`.
* `FocusHandler` is notified when script moves focus.
* `ElementScroller` stores element scroll offsets set by script
  (`el.scrollTop = ...`, `scrollTo`) so they survive relayouts. Without
  it, webapi writes to the layout tree directly.
* `ImageStater` reports an `<img>`'s request state (loading, available,
  broken). `img.complete`, `decode()` and canvas `drawImage` (which throws
  InvalidStateError for broken images) use it.
* `FrameHost` gives access to nested browsing contexts: the frame
  element's `*Window`, document and origin key. Without it,
  `contentWindow`/`contentDocument` are `null` and `window.length` is 0.
  The engine also calls `SetFrameParent(parent, el)` and, for documents
  that inherit or sandbox their origin, `SetOrigin(serialized, key)` on
  each child window.

#### SVG animation (`SVGTimelineHost`)

```go
type SVGTimelineHost interface {
    SVGTimeline() (tl *svg.Timeline, now float64) // tl nil: no timeline
}
```

The engine implements it to expose the document's SMIL timeline
(svg/README.md). `now` is the current value (seconds) of the same clock
the engine passes to `tl.Update`, read at call time. It is called on the
event-loop goroutine, only for nodes of `Host.Document()` (other documents
use the fallback). Bindings (`svg_anim.go`):

* `SVGAnimationElement` (`SVGAnimateElement`, `SVGSetElement`,
  `SVGAnimateTransformElement`, `SVGAnimateMotionElement`):
  `beginElement[At]` / `endElement[At]` → `tl.BeginElementAt` /
  `tl.EndElementAt` (errors ignored, returns undefined);
  `getStartTime()` → `tl.StartTime` (InvalidStateError when `!ok`);
  `getCurrentTime()` → `tl.CurrentTime(now)`; `getSimpleDuration()` →
  `tl.SimpleDuration` (NotSupportedError when `!ok`); `targetElement`;
  `onbegin`/`onend`/`onrepeat` (IDL and content attributes) for
  `beginEvent`/`endEvent`/`repeatEvent`. `SVGMPathElement.href`.
* `SVGSVGElement`: `pauseAnimations()` → `tl.Pause`,
  `unpauseAnimations()` → `tl.Unpause`, `animationsPaused()` →
  `tl.Paused`, `getCurrentTime()` → `tl.CurrentTime`, `setCurrentTime(t)`
  → `tl.SetCurrentTime` (negative → 0). Every `<svg>` of the document
  shares the timeline.
* `SVGAnimatedLength`/`SVGAnimatedString` (and the `transform` stub)
  `.animVal` → `tl.AnimatedValue(el, attr, baseVal)`, i.e. the snapshot of
  the latest `Update`.
* Times are IDL `float`: results are rounded to single precision and
  non-finite arguments throw TypeError.

After a call that changes the timeline (`beginElement*`, `endElement*`,
`pauseAnimations`, `unpauseAnimations`, `setCurrentTime`) webapi calls
`Host.RequestRender()`; the engine must run `tl.Update` on the next frame
(start times and `animVal` reflect the change after that Update).

Events: after each `Update` the engine dispatches every `tl.TakeEvents()`
entry with `Window.DispatchEvent(ev.Target, e)`, where `e` is
`dom.NewEvent(ev.Type, false, false)` (non-bubbling, not cancelable),
`e.Interface = "TimeEvent"` and `e.Detail = &webapi.EventData{Detail:
ev.Detail}`. Script sees a TimeEvent (`detail`, `view` = window,
`initTimeEvent(type, view, detail)`). The `TimeEvent` interface object is
not exposed on the global (as in Chromium, which has none), so it has no
constructor.

Without the extension (or with `tl == nil`) webapi keeps a per-document
fallback: `pauseAnimations`/`unpauseAnimations`/`animationsPaused`/
`setCurrentTime`/`getCurrentTime` round-trip on a clock of
`performance.now()/1000`; `beginElement*`/`endElement*` do nothing,
`getStartTime()` throws InvalidStateError, `getSimpleDuration()` parses
the `dur` attribute (NotSupportedError otherwise) and `animVal` equals
`baseVal`.

`Host.Layout()` must return an up-to-date `*layout.Tree` (or `nil`).
Geometry APIs call it synchronously. That is a forced layout, as in
browsers. Layout coordinates are document coordinates; webapi subtracts
`Host.Scroll()` for viewport-relative APIs.

### Hooks (Window fields set by the engine)

* `OnScriptInserted func(el *dom.Node)`: a script element that the parser
  did not insert became connected (or got `src`/text while connected) and
  has not "already started". The engine should run "prepare the script
  element" (fetch, then `ExecuteScript`/`ExecuteModule`, then
  `load`/`error`). If the hook is `nil`, webapi runs such scripts itself:
  inline scripts synchronously, external ones fetched with
  `Host.Loader()` on a goroutine and executed from a posted task.
  Detection uses webapi's `dom.Document` observer (childList records for
  insertions; attribute records for `src`).
* `OnImageRequest func(el *dom.Node)`: an `<img>`'s
  `src`/`srcset`/`sizes`/`crossorigin` changed, connected or not
  (`new Image()`). The engine loads the image, makes `Host.ImageFor`
  return it, and dispatches `load`/`error`.
* `OnStylesheetChange func(el *dom.Node)`: a `<link rel=stylesheet>` was
  inserted or its `href`/`rel`/`media` changed.
* `doc.ActivationHook`: if `nil` at `NewWindow`, webapi installs its own:
  links navigate through `Host.Navigate` (fragment-only links do a
  same-document fragment navigation with `hashchange`), labels activate
  their control, and submit/reset buttons are handled by the form
  bindings. The engine installs its own hook, and that one wins.

dom delivers attribute mutation records after the value has changed
(with the old value in the record), so webapi handles attribute-dependent
work (event handler content attributes, script `src`, image requests)
synchronously in its observer.

### Structured clone and history

`history.pushState` serializes the state on the Go side, so the value
handed to `Host.PushState` does not depend on the runtime. Give the same
value back to `PopState`. Platform objects take part in cloning through
`RegisterCloneable`.

## Shadow DOM and custom elements

- `shadow.go`: ShadowRoot (mode, host, delegatesFocus, slotAssignment,
  clonable, serializable, innerHTML, getHTML/setHTMLUnsafe, activeElement,
  styleSheets, adoptedStyleSheets → `style.Resolver.SetAdoptedSheets`),
  `Element.attachShadow/shadowRoot/assignedSlot/getHTML/setHTMLUnsafe`,
  `Node.getRootNode({composed})`, `HTMLSlotElement.assignedNodes/
  assignedElements({flatten})/assign()`, `Document.parseHTMLUnsafe`, and
  `slotchange` (dom signals the slot through `Document.OnSlotChange`, the
  event fires in a microtask).
- `customelements.go`: `customElements` (define/get/getName/whenDefined/
  upgrade), upgrades in shadow-including tree order, lifecycle callbacks
  queued on per-element reaction queues. Every binding call (`wrapFn`) is a
  `[CEReactions]` scope once a definition exists: it pushes an element
  queue and runs its reactions when the call returns; reactions queued
  outside a binding call go to the backup queue (a microtask). The HTML
  parser runs constructors synchronously for defined elements through
  `dom.ParserCustomElementHooks`. HTMLElement and every HTML*Element class
  have an [HTMLConstructor] (`htmlElementCtor`) so `class X extends
  HTMLElement` and customized built-ins (`extends HTMLButtonElement`,
  `{extends:'button'}`, `is=`) work. ElementInternals: form-associated
  custom elements (setFormValue → form entry list, formAssociatedCallback,
  formResetCallback, setValidity/checkValidity, labels, form), `states`
  (CustomStateSet → `:state()`), `shadowRoot`.
- Per-window CE state lives in the registry host object
  (`w.customElements.Host().(*ceRegistry)`); per-element state in
  `dom.Node.CEExtra()`.

## Internal binding layer

`binding.go` is a small declarative layer over `js.DefineClass`:

```go
cl := w.DefineClass("Foo", "EventTarget", ctor, 0) // global constructor, brand checks
cl.Method("bar", 1, func(c *Call) js.Value { h := HostAs[*foo](c); return Str(h.name) })
cl.Prop("name", getter, setter).Const("X", 1).Handlers("load", "error")
cl.Reflect("title", "hidden:bool", "tabIndex:long", "href:url", "dir:enum:ltr|rtl|auto::")
```

Methods check `this` (TypeError "Illegal invocation"). Go panics are
recovered and turned into JS errors. `c.Check(err)` turns a
`dom.DOMException` into a DOMException object (or `TypeErr`/`RangeErr`
into native errors). Node wrappers are cached in `dom.Node.Wrapper`, so
identity holds. Collections, `style`, `dataset` and Storage are exotic
objects (`js.NewExoticObject`).

## Tests

`webapitest` is a fake host with a real DOM, style and layout, a virtual
clock (`Env.Advance`), a task queue (`Env.RunTasks`, `Env.Wait` for
network tests), console capture and in-memory storage. Tests are
JavaScript snippets (`env.Expect(expr, want)`).
