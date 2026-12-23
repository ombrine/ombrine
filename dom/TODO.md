# dom — known gaps and cross-package notes

## Cross-package needs
- **css adapter**: `dom.ElementAdapter` has the method set of `css.Element`, but
  Go has no covariant return types: its navigation methods return
  `*dom.ElementAdapter`, not `css.Element`, and `State` takes
  `dom.ElementState`. Glue code (engine/layout) needs a small wrapper, e.g.
  `type cssEl struct{ a *dom.ElementAdapter }` whose `Parent()` returns
  `css.Element`. It should map css state constants with `dom.StateByName(name)`.
  `Node.Adapter()` caches one adapter per element.
- **querySelector**: `dom.CompileSelector` (a `func(sel string, scope *Node) (Selector, error)`
  variable) has to be set by engine/webapi, wrapping `css.ParseSelector` and
  the adapter above. Until it is set, `QuerySelector`/`QuerySelectorAll`/
  `Matches`/`Closest` return a `NotSupportedError` DOMException.
- **Window**: `Document.Window` (an `EventTarget`) is the top of the event
  path. webapi should set it. `Document.ActivationHook` receives click
  activation for links, submit buttons, and labels. webapi/engine has to
  implement navigation, form submission, and label forwarding there.
- The HTML parser stores the form owner pointer in `UserData("formOwner")`.
  `FormOwner()` uses it when there is no `form` attribute.

## Not implemented / simplified
- Shadow DOM (shadow.go) follows the DOM spec for attachment, slot
  assignment (named + manual), slotchange signals, event retargeting and
  composedPath, and focus delegation. Simplified: slot assignment of a
  whole shadow tree is recomputed on each slot-relevant mutation (no
  incremental per-slottable bookkeeping); `MaxShadowDepth` (128) caps nested
  shadow roots (attachShadow throws NotSupportedError beyond it). Custom
  element state lives in dom (CEState, is value, custom state set), and the
  reactions themselves are in webapi (`Document.CustomElements` hooks).
- MutationObserver queuing semantics (microtasks, subtree/attributeFilter
  options). `AddObserver` delivers records synchronously, and webapi has to
  buffer and filter them. Records are only built when an observer exists.
- Live `HTMLCollection`s are snapshot-cached by `Document.Version`. Every
  mutation, including attribute changes, invalidates all collections.
- Range: Ranges work within one document. Ranges whose boundary points move
  across documents through adopt are not updated. Recursion in
  Extract/CloneContents is capped at depth 4096: deeper partially-contained
  subtrees are truncated.
- Selection (`Document.Selection()`) holds at most one range, as in
  browsers. Selection painting and mouse selection are in the engine.
- NodeIterator/TreeWalker are complete, but filter exceptions are only
  propagated as Go errors.
- `HasClass` in quirks mode uses an ASCII case-insensitive comparison, as
  the spec does.
- Form controls: validity (`:valid`/`:invalid`) only checks `required` and
  value emptiness. There is no constraint validation API, and no
  `input type=file`/color/date value sanitization beyond the basics.
- Focus: `IsFocusable` approximates the spec (tabindex, links, form
  controls, contenteditable, summary). There is no sequential navigation order.
- `Lang()` doesn't consult the HTTP Content-Language header or `<meta http-equiv>`.
- XML documents: `NewXMLDocument` exists, but there is no XML parser or serializer.
- Pre-insertion validity walks ancestors (O(depth)), as the spec does. It
  has a fast path for inserting leaf nodes.

## Requests for the engine (shadow DOM)
- Click focus: use `n.ClickFocusTarget()` for the hit node (finds the
  flat-tree ancestor that is focusable or a delegatesFocus host), and
  `n.FocusTarget()` for programmatic/keyboard focus.
- Sequential (Tab) focus navigation should walk the flat tree
  (`dom.FlatTreeChildren`) and skip delegatesFocus hosts in favor of their
  delegate. It currently walks the light tree.
- Trusted UI events created in engine are marked composed by
  `webapi.Window.DispatchEvent` based on `Event.Interface`; engine should
  keep setting Interface (MouseEvent/PointerEvent/KeyboardEvent/...).
- Linked stylesheets inside shadow trees (`<link rel=stylesheet>` in a
  shadow root) are loaded only if engine's sheet loader walks shadow trees
  (`style.ShadowRoots(doc)` + `style.ScopeStyleSheetNodes(root)`) and calls
  `SetLinkedSheet` for them; style picks the result up per scope.

## Requests from engine (fullscreen)
- `:fullscreen` pseudo-class: css already parses it (`css.StateFullscreen`,
  also `:-webkit-full-screen`), but `dom.StateByName("fullscreen")` is
  unknown, so it never matches. Please add a stored state flag (e.g.
  `StateFullscreen`, settable with `SetState`) so the engine can mark the
  fullscreen element; the engine currently applies the UA `:fullscreen`
  rules through a style override instead.

## Requests from webapi (oracle findings)

- **Blur on removal of the focused element** (`dom/focus-removal-blur`,
  known_failure). Chromium fires `blur` then `focusout` (relatedTarget
  null, `document.activeElement` already the body, the node already
  disconnected) synchronously when the focused element or an ancestor is
  removed; `Document.removedSubtreeState` (dom/state.go) clears
  `d.focused` silently. Please add a callback, e.g.
  `Document.OnFocusedRemoved func(old *Node)`, called after the removal
  (outside the tree mutation), so webapi can dispatch the events.

## Interruptible host work (SECURITY_STATUS top 9, 2026-12-22)

- `Document.InterruptHook` + `Poller` (interrupt.go): long tree algorithms
  poll the hook (webapi sets it to its runtime's interrupt state) and stop
  early with a consistent, partial result. Polled: deep clone
  (`cloneChildrenInto`), querySelector(All) walks, `Normalize`, Range
  toString/deleteContents/cloneContents/extractContents. A new Poller polls
  on its first Tick, so nested work notices an interrupt at once.
- Range algorithms rewritten in O(depth + range size) (`sides`,
  `eachContained`; differential test against the old contains()-based code
  in range_ref_test.go, mutation records included). The old recursion was
  capped at 4096 levels and silently truncated deeper ranges; the new code
  has no depth cap.
- `Normalize` built merged data with `+=` (quadratic: 25 s for 300k text
  nodes, now 0.15 s).
- `ContainingShadowRoot` is O(1) in documents that never had a shadow root
  and follows `SetScopeHint` during style passes; otherwise it is still a
  walk to the root, as are `Root`/`IsConnected`. That keeps building a deep
  tree one node at a time quadratic (each insertion's IsConnected, and the
  subtree walks of webapi's insertion hooks), though each call is linear.
  A cached root/connected bit per node would fix it; not done.
- `Document.GetElementByID` rebuilds its whole-document id map on the first
  call after any mutation (`idCacheVersion != Version`), so a script that
  alternates insertions and `getElementById` is quadratic (4000 rounds of
  append + lookup: ~1.1 s). webapi's named-property index (webapi/wrap.go)
  is now maintained incrementally from mutation records and no longer has
  this problem; the same reconcile-on-record approach (or per-id lazy
  invalidation) would fix GetElementByID. Noted by dogfix-webapi-perf.
- (dogfix-style) `Document.AddStateObserver` reports stored state flips;
  computed states (checked, disabled, :defined, custom :state(), form
  validity) still change through attribute records or `BumpVersion`
  without a record, which makes the style resolver flush everything. A
  record for `.checked`/`.value`/defined changes would let it scope those.
