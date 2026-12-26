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

## Interruptible host work (docs/security-status.md top 9, 2026-12-22)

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
- (done, dom-bindings) `Document.GetElementByID` used to rebuild its
  whole-document id map on the first call after any mutation (quadratic
  for alternating insertions and lookups). The index (idindex.go) is now
  updated from the document's mutation records (queueChildList/queueAttr)
  and only rebuilt when UnrecordedVersion moves; `TestIDIndexRandomMutations`
  checks it against a tree walk.
- (dogfix-style) `Document.AddStateObserver` reports stored state flips;
  computed states (checked, disabled, :defined, custom :state(), form
  validity) still change through attribute records or `BumpVersion`
  without a record, which makes the style resolver flush everything. A
  record for `.checked`/`.value`/defined changes would let it scope those.

## Perf notes (dom-bindings, 2026-12-23)

- querySelector family (query.go): parsed selectors are cached per
  document (`ParseSelectorHook`, set by style/query.go; 256 entries,
  cleared when full); a selector whose every match carries one ID is
  answered from the ID index when the root is in the document tree and the
  ID is unique (`QueryHints`).
- Custom element walks on insert/remove (`hasCECandidate`) are skipped
  until some node of the document has custom element data (`ceAny`).
- DOMTokenList updates of `class` prime the class cache with the new set
  instead of re-parsing the attribute.
- style/query.go (dom-bindings) holds the querySelector glue for style
  (`parseQuerySelector`, prefilters) and `Resolver.SheetsGeneration`
  (bumped in style.go `sheetsChanged`), which webapi uses to cache
  `document.styleSheets`.
- Ideas not done: a per-node "connected" bit (IsConnected and Root() are
  O(depth)); moving doctype/PI-only fields of Node (Target, Name,
  PublicID, SystemID, TemplateContent, Host) to rareData would shrink
  Node from 272 to ~190 bytes (cross-package API change).
- From style (:has() invalidation work): `WalkShadowIncluding` allocates
  its stack slice on every call (`[]*Node{n}` grown by append); style's
  invalidation walks (`applyDesc`, `dropTree`, `scanInserted`,
  `insArgNodes`) call it once per mutation record, mostly on one-node
  subtrees. A small fixed array for the first levels (or a fast path for
  leaves) would make those calls allocation-free.

## Request from engine (compositor-thread scrolling, threadscroll agent, 2026-12-23)
- DONE (engine compositor round 2, small hunk in events.go, for review): `(*Node).ListenersIfAny()`
  (nil without rare data) and `WheelListenerGen()` (a process-wide count of wheel/mousewheel listener
  registrations, bumped in `ListenerList.Add`): engine/compositor.go keys its cached wheel regions on it
  instead of re-walking the boxes every 250 ms.

## Requests from engine (password manager, engine/autofill.go)

- An element state for autofilled fields so `:autofill` and
  `:-webkit-autofill` can match: the engine would set it when it fills a
  field and clear it on the next user or script edit of the value.

## Request from media pipeline (2026-12-23)
- `IsFocusableByDefault`: `<video controls>` / `<audio controls>` should be focusable (Chromium:
  HTMLMediaElement::SupportsFocus when controls show; tabIndex reflects 0). The engine's media
  keyboard shortcuts use the focused media element (engine/media.go mediaKey; it falls back to the
  last used element meanwhile).

## Form state bumps (2026-12-23, style invalidation)
- SetChecked/SetSelected/SetIndeterminate no longer bump the unrecorded version for same-value
  assignments (React re-assigns `checked` each render: 71 full restyles on a vercel blog page).
  Real changes still bump; they are now also reported to state observers with
  `StateFormControl` (formStateChanged, right after the unrecorded bump): the style resolver
  restyles only the affected elements, layout and a11y keep relying on the unrecorded counter.
- Slot assignment (assignSlottables, AssignSlot) now calls notifyState(slot, StateFlatTree) and
  bumps the unrecorded version only when no state observer is registered, like shadow root
  attachment (styleperf3).

## Ideas from other engines (2026-12-26)

Merged from independent-engine studies (pure Go, bounded work). Gain
figures are study estimates to confirm with benchmarks before landing.

- **Per-node 64-bit descendant Bloom summary for invalidation and `:has()`**:
  Add a monotonic OR-only `descBloom uint64` on `dom.Node` summarizing
  class and ASCII-lowercased attribute names present anywhere below the
  node, propagated up ancestors on insert and attribute writes (stopping at
  the first ancestor already holding those bits, amortized O(1); never
  cleared on removal) (`dom/node.go`, `dom/mutate.go`, consumed by
  `css/invalidation.go`, `css/match.go`, `style/invalidate.go`). Subtree
  invalidation and `:has()` walks skip entire subtrees whenever
  `(descBloom & requiredMask) != requiredMask`. Estimated gain: 2x–6x
  faster body/container class toggles, hover descendant invalidations, and
  `:has()` evaluation on large DOMs, for 8 B/node (estimate). Effort:
  small–medium. Risk: low (monotonic OR-only cannot cause false negatives;
  propagate across shadow slots or skip Bloom pruning at shadow
  boundaries). Idea from: Ladybird (LibWeb).

- **`dom.Node` struct diet (272 B -> ~190 B) and cached `connected` bit**:
  Move doctype, processing-instruction, template, and shadow-host fields
  (`Target`, `Name`, `PublicID`, `SystemID`, `TemplateContent`, `Host`)
  into `rareData`, and maintain a `connected` bitflag on attach/detach so
  `IsConnected()` is O(1) instead of walking to the root (`dom/node.go`,
  `dom/mutate.go`, plus callers in `html/`, `xml/`, `webapi/`). Estimated
  gain: ~30% smaller DOM nodes (~8 MB saved per 100k nodes), lower Go GC
  mark work, and elimination of quadratic insertion on deep trees
  (estimate). Effort: small (`connected` bit) to small–medium (moving
  exported fields). Risk: low. Idea from: Blitz, NetSurf (LibCSS).
