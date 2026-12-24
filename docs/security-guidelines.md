# Browser security guidelines

**Keep this entire file at or below 32,000 UTF-8 bytes (32 KB decimal).**
Canonical implementation guide, consolidated 22 December 2026. Byte size is not
a token count.

Prospective requirements; no control or audit-fix status is assumed implemented.
All 80 IDs are **required when applicable** to the supported feature/security
claim; imperative subchecks are required, explicit “should” wording is advisory,
and examples are informative. Record justified scope omissions and exceptions.
Assess every required subcheck before closing an ID. Standards-dependent
evidence must name the selected revision and algorithm; living standards and
drafts can change.

Read [repository instructions](../CLAUDE.md) and [architecture](../ARCHITECTURE.md)
first. For each change identify initiator, requested authority, trusted
enforcement point, ownership, revocation and budget. Assume compromised
children; verify memory safety, web policy, OS containment, availability and
delivery separately. Read standards and the source
register on demand; vendor policies and
old designs are not universal standards or deployment proof. [Engine
policy](../engine/SECURITY.md) records implementation behavior separately.

## 1. Threat model and feature contracts

- **BASE-01:** Protect sites' sessions, credentials, profiles, files, devices,
  browser controls and availability. Include malicious pages/frames/servers,
  local documents, extensions, compromised children, networks and
  dependencies/updates. State same-account local, kernel and physical attacker
  limits.
- **BASE-02:** Assign each boundary/feature an owner. Record initiator, inputs,
  privileged operations, persistence, quotas, revocation, tests and patch
  responsibility. Maintain component/authority and per-platform isolation maps,
  including normal, crash and fallback behavior.
- **BASE-03:** Ship security semantics with functionality; permissions,
  filtering and lifecycle checks cannot be stubs. Feature disabling must cover
  privileged receivers after compromise, not just JS exposure. Handle unknown
  policy syntax according to the standard.
- **BASE-04:** Review authority/observability before exposure. Separate design,
  build inclusion, runtime experiments and product/platform shipping approval.
  Record mitigations, residual risks and evidence. Reopen review after
  substantive authority, dependency, process or security-UI changes; use the
  feature worksheet.
- **BASE-05:** Inventory hostile-input implementations, unsafe/native
  dependencies and effective privilege. Avoid combining untrusted input,
  memory-unsafe code and high privilege; review exceptions. Safe wrappers do not
  make dependencies safe. Authorization and availability still need separate
  controls.

## 2. Principals, origins, sites and URLs

- **ID-01:** Use typed tuple/opaque origins; distinct origins cannot compare
  equal through serialized `null`. Preserve prescribed inheritance. Distinguish
  principal, origin/site, context generation, process assignment,
  profile/partition and activation; none substitutes universally for another.
- **ID-02:** Keep browser URL parsing/canonicalization consistent across UI,
  network, permissions and storage. Cover ports, IDNA, IP forms, delimiters,
  backslashes, credentials and schemes. Never authorize one interpretation and
  access another; generic URL utilities are insufficient.
- **ID-03:** Define creation/inheritance/lifetime for `about:blank`, `srcdoc`,
  `data:`, `blob:`, `file:` and internal/custom schemes. Base URLs do not confer
  authority. Blob records need creator identity, partition and lifetime, not a
  guessed textual origin. Local-file access needs explicit policy.

## 3. Navigation, frames and lifecycle

- **NAV-01:** Carry trusted source identity, target browsing context,
  activation, policies and destination through navigation. Permission to
  navigate does not authorize script execution in the target. Check
  `javascript:` against the active target principal on all entry paths,
  including proxies, attributes, delayed execution, links and forms.
- **NAV-02:** Commit URL, principal, policy container, process, history and UI
  identity coherently. Distinguish authoritative from replicated state and
  provisional from committed identity. Reject stale updates after provisional
  cancellation or reuse. Error/certificate/view-source pages cannot execute
  page-controlled content with internal authority.
- **NAV-03:** Define revocation for navigation, detach, BFCache entry/restore,
  process reuse, crash and destruction. Delayed fetch/decode/timer results need
  the correct surviving document and generation. Workers and legitimate
  survivors need independent ownership. Cached wrappers and late callbacks
  cannot authorize through a destroyed document.
- **NAV-04:** Enforce sandbox inheritance, ancestor navigation, framing policy,
  opener relationships, COOP/COEP and cross-origin WindowProxy rules. Check
  message source/origin/target and transfer rights. Carry source permission
  through history traversal and new-tab creation. Enforce popup restrictions and
  inherited sandbox flags, including supported escape exceptions. Recheck
  wrappers after navigation; use the specified settings object and review
  supported `document.domain` separately.

## 4. Processes and OS sandboxing

- **PROC-01:** Minimize the privileged broker/UI. Restrict page execution and
  complex parsing where feasible, including helpers'
  filesystem/network/device/service access. Name the isolation unit,
  co-residency and confidentiality limits. Separate address spaces alone do not
  restrict authority.
- **PROC-02:** Verify effective policy per OS, architecture, packaging and
  fallback; sandbox levels do not transfer. Mobile app isolation does not
  isolate sites. Restrict unsupported configurations or verify alternatives; do
  not casually introduce privileged/setuid launchers.
- **PROC-03:** Apply restrictions before hostile work. Review inherited
  handles/descriptors, environment, startup libraries, shared memory, crash
  reporting and display connections. Verify all relevant threads/launch paths.
  Runtime needs cannot justify undocumented blanket OS allowances.
- **PROC-04:** Define safe initialization failure; refuse affected work when
  required containment is unavailable. Helper crashes must not move hostile work
  into the privileged parent. Whole-browser VMs may protect hosts while leaving
  guest accounts/sites exposed.

## 5. IPC, capabilities and shared data

- **IPC-01:** Authenticate sender process/context through broker-owned state.
  Receivers validate operation, target, owner, rights, lifetime and state
  transition. Schema validity, child-claimed origins and random-looking IDs do
  not authorize actions.
- **IPC-02:** Expose narrow scoped operations, such as approved download
  destinations rather than arbitrary paths. Limit descriptor
  inheritance/delegation and close unused resources. Avoid generic reflection,
  host-object export, arbitrary invocation and privileged evaluation interfaces.
- **IPC-03:** Bound framing before decode/allocation; check arithmetic, depth
  and sequencing in production outside attacker control. Handle duplicate
  initialization/replies, replay, cancellation and cross-channel teardown. Treat
  helper outputs as untrusted; malformed child input must not crash the parent.
- **IPC-04:** Copy sensitive metadata or enforce exclusive ownership during use;
  writable shared bytes can change after validation. Separate trusted metadata
  from payload. Transfer, reparenting, ID reuse and revocation are authority
  transitions even with GC.
- **IPC-05:** Document roles, pre/postconditions, sequence, completion,
  cancellation and checks. Avoid fragile synchronized setup. Outgoing
  bearer-capability disclosure transfers authority. Define possession, scope,
  delegation and expiry deliberately; tokens work only within the verifier's
  capability model.

## 6. Transport and destinations

- **NET-01:** Use maintained TLS, hostname/chain validation and trust-store
  policy; never silently accept certificate failure. Define revocation,
  Certificate Transparency, root updates, enterprise trust and any narrowly
  mediated overrides. Specify proxy/DNS/authentication, reuse and private-mode
  behavior. Use maintained crypto providers; protect key handles. Keep real
  secrets out of diagnostic output.
- **NET-02:** Implement HTTPS upgrades, HSTS, mixed-content and secure-context
  policy around TLS. Transport success does not authorize cross-origin reading.
  An HTTPS leaf URL alone cannot establish eligibility when its embedding
  environment fails secure-context requirements.
- **NET-03:** Enforce scheme, bad-port and selected local-network policy at the
  trusted connector through DNS, redirects and reuse. Record policy revision and
  proxy/transport coverage. Prevent forged principal/Cookie/Origin metadata;
  bound headers, decompression, connections and deadlines. Sending and reading
  differ.

## 7. Fetch and response provenance

- **FETCH-01:** Centralize trusted principal, destination, credentials/request
  modes, partition, redirect state, referrer policy and cancellation. Cover
  modules and imports, fonts, CSS resources, images, XHR, workers and alternate
  loaders. Web-influenced URLs cannot inherit browser authority from privileged
  initiators. Preserve intended principal selection through redirects and error
  handling.
- **FETCH-02:** Implement applicable preflight, credentials, redirect and
  exposed header rules. Opaque responses must not reveal hidden body, status or
  metadata through alternate APIs or serialization. CORS does not generally
  prevent cross-origin writes. Embedding differs from reading; WebSockets use
  their own handshake rather than CORS preflight.
- **FETCH-03:** Apply destination-specific MIME/`nosniff`, module types,
  CORP/COEP and supported SRI through redirects, ranges, encodings,
  cache/preload reuse and errors. Prevent referrer/report leaks. Isolated
  features need full eligibility. Bind immutable provenance to each actual
  stylesheet, including imports/retained objects; new owner loads cannot
  authorize old rules or mutation.
- **FETCH-04:** Enforce protected-byte delivery in trusted network/cache
  services before handing data to compromised renderers. An opaque JS wrapper
  cannot hide bytes already delivered. Document blocking coverage; legitimately
  embeddable resources may expose bytes after compromise. ORB and canvas taint
  are not universal post-compromise confidentiality guarantees.

Keep policy roles separate:

Mechanism|Main question
---|---
Same-origin policy|May these principals access each other's protected data?
CORS|May this response be exposed for this request/credentials mode?
CORP / COEP|May this resource be embedded under the applicable policies?
COOP|Which opener and browsing-context-group relationships survive?
CSP / SRI|May this action/resource execute or be used under site policy?
Permissions Policy|May this embedding context use/delegate the feature?
Secure Contexts|Is the environment eligible for the powerful feature?

None of these establishes OS containment or substitutes for required user
consent.

## 8. Cookies, storage, credentials and privacy

- **STATE-01:** Cookie URL matching and document authority are separate. Opaque
  principals cannot recover DOM cookie/storage access from an HTTP URL. Honor
  HttpOnly, Secure, domain/path, public-suffix, SameSite and supported
  prefix/partition semantics. Sites and origins are distinct; a URL alone cannot
  restore authority.
- **STATE-02:** Define trusted keys per state type: cookies, storage, caches,
  authentication, connections, blobs, workers, preloads, DNS-related state and
  permissions. Separate profiles, sites, private sessions and opaque contexts.
  Not everything shares one key; global caches can defeat isolation.
- **STATE-03:** Define clear-data and private-session scope across derived
  caches, background state, restore, logs and temporary files. Test normal and
  crash cleanup. Explain saved downloads/bookmarks and OS trace limits. Follow
  supported Clear-Site-Data semantics. Local deletion, credential revocation and
  server-session invalidation are different operations.
- **STATE-04:** Treat password filling, HTTP authentication, client
  certificates, passkeys and identity APIs as privileged. Validate the current
  origin/target and applicable user mediation. Prior authorization cannot
  justify filling a replacement context. Supported WebAuthn needs RP ID, origin,
  secure-context and mediation rules through maintained integration.
- **STATE-05:** Define deletion completion across pending writes, handles,
  responses, workers and restored documents; pre-clear work must not restore old
  state contrary to that contract. Distinguish new permitted activity. Review
  timing/cache/visited-link/font/canvas/audio/device leaks; timer coarsening or
  memory safety does not eliminate side channels.
- **STATE-06:** Inventory identifiers and observability beyond cookies:
  navigation and bounce tracking, link decoration, network/cache state and
  pre-permission metadata. Minimize data, private-mode/assistive-technology
  signaling and unnecessary entropy. Record compatibility exceptions and
  residual exposure. A permission prompt cannot retract metadata already
  disclosed or establish anonymity.

## 9. JavaScript, host bindings, Wasm and JIT

- **EXEC-01:** Treat guest getters, proxies, coercions, exceptions, callbacks
  and prototype mutations as hostile execution. Validate host receiver identity,
  arguments and authority independently of mutable guest intrinsics. Privileged
  UI cannot run page-controlled handlers or reuse page objects with broker
  powers. Apply specified classic-script error/rejection reporting rules across
  supported channels.
- **EXEC-02:** Assume property reads and conversions can navigate, detach or
  mutate state. Revalidate after reentry; do not hold locks across callbacks or
  blocking waits. Inventory wrapper bypasses and transitive cross-realm
  exposure. Define roots/ownership across guest GC, Go GC,
  native/reference-counted objects, callbacks and teardown. Retained objects can
  hold revoked authority.
- **EXEC-03:** Interpreters still need correct semantics and bounded execution.
  Review JIT executable memory and write/execute policy; document exceptions.
  Wasm does not contain browser host calls or drivers. Internal library
  confinement differs from website exposure. Verify production hardening
  coverage; diagnostic/sampled detectors are not universal prevention.
- **EXEC-04:** Protect bytecode, compiled-code and snapshot
  production/validation. Authorize cache reads/writes; check source, provenance,
  format/build compatibility, partition and invalidation. Untrusted processes
  must not poison artifacts consumed with greater authority. Reuse cannot bypass
  source-loading policy.

## 10. DOM, markup, styles and injection

- **PARSE-01:** Bound tokens, nesting, attributes, trees, intermediate forms,
  regex, error recovery and quadratic rescans. Disable XML external entities and
  DTD/network retrieval unless specifically safely brokered. Prevent unbounded
  expansion, recursive inclusion and nonterminating recovery; input length alone
  is insufficient.
- **PARSE-02:** Preserve contextual semantics across fragments, SVG/MathML,
  encodings, MIME, serialization and DOM adoption. A string must not become
  privileged code through reinterpretation. A sanitizer/escape function suitable
  for one context is not universally safe. Review round trips and adoption where
  interpretation or authority can change.
- **PARSE-03:** Enforce supported CSP, Trusted Types and related policies at all
  applicable execution, navigation, module, worker and injection sinks. Preserve
  inheritance and report-only distinctions. Browser UI needs separate policy.
  Site CSP, Trusted Types and SRI are not OS containment or a repair for native
  memory handling.

## 11. Images, fonts, media and graphics

- **MEDIA-01:** Before commitment, check dimensions, strides, backing extents,
  units, arithmetic, decoded size, frames, recursion, filter/shader complexity
  and shaping work. Budget shared/intermediate surfaces and retained caches.
  Small compressed input can cause expensive output and aggregate exhaustion.
- **MEDIA-02:** Store verified CORS/origin-clean state and lifetime with decoded
  resources. Propagate taint through draw, pattern, clone, transfer, composition
  and export. Attributes and cache hits cannot relabel old bytes. Follow
  specified bitmap-reset rules; initialize exposed padding and pooled-buffer
  tails before readback.
- **MEDIA-03:** Review fonts, codecs, PDF, DRM, shaders and drivers separately;
  restrict helper privilege and IPC. Go callers and software rendering do not
  guarantee containment. Enforce restricted SVG-as-image mode, including
  cached/nested resources; clean wrappers cannot launder external pixels through
  filters, patterns, bitmaps or animation.

## 12. Permissions, activation and UI

- **UI-01:** Keep origin/security identity in browser-controlled UI, independent
  of titles, icons, status and fullscreen content. Handle IDN, bidi/control
  text, userinfo, truncation and lookalike pages. Preserve identity legibility
  through resizing, themes and keyboard overlays. Render untrusted prompt/error
  text safely; page content cannot replace browser security identity.
- **UI-02:** Bind powerful-feature checks to the current requester and embedding
  context. Apply secure-context, activation, permission and embedding policies
  as required. Frame/widget reuse cannot transfer operation authorization.
  Persistent grants still need fresh requester checks; stored permission differs
  from the current operation's scope.
- **UI-03:** Synthetic events do not manufacture activation. Define consumption,
  expiry and propagation. Keep capture indicators/revocation outside page
  control through navigation/crash. Validate trusted input, compositor surface,
  routing and capture identity. Bound prompt abuse; missing UI cannot mean
  approval, including headless operation.

## 13. Files, downloads and desktop integration

- **FILE-01:** Broker scoped file handles/capabilities with operation and
  lifetime rights. Prevent validation/use races, symlink traversal, special
  files, device names, network paths and archive traversal. String-prefix checks
  do not establish directory confinement. Prefer scoped handles over arbitrary
  path access and preserve rights through validation/use races.
- **FILE-02:** Treat download names, types and headers as untrusted. Prevent
  sensitive overwrites and automatic execution. Mediate protocols, printing,
  drag/drop, clipboard and desktop integrations. Preserve supported
  quarantine/provenance metadata through placement; review accessibility, input
  methods and portals as privileged surfaces.
- **FILE-03:** Local files remain untrusted. Keep profile files, internal
  resources, extension installation, debug services and update state
  inaccessible to ordinary document schemes. Remote requests cannot become
  browser-authorized local reads. Minimize renderer access to display servers,
  clipboard, accessibility and desktop credentials.

## 14. Background execution and alternate transports

- **BG-01:** Give workers/worklets trusted origin, partition, script policy,
  cancellation and ownership. Enforce service-worker registration, scope, update
  and response algorithms. Interception grants no browser authority and cannot
  bypass response restrictions. Clear-data/private shutdown must reach
  background and persistent state.
- **BG-02:** Review every network API, not only Fetch. WebSockets need the
  correct origin/credential handshake, server validation and bounded
  frames/connections; CORS preflight is not their model. Alternate transports
  must honor advertised proxy/local-network restrictions. Define
  WebRTC/WebTransport destination, identity, privacy and permission behavior
  separately.
- **BG-03:** Structured clone and transferred buffers, ports, streams and
  bitmaps need explicit ownership. Transfer must not leave aliases that bypass
  validation or retain revoked access. Test transfer against close, navigation,
  process failure and worker termination, including pending asynchronous
  delivery and revocation races.

## 15. Extensions, internal pages and debugging

- **PRIV-01:** Give extensions, browser UI, content scripts and ordinary pages
  explicit principals/capabilities. Permissions and updates must not silently
  widen access. Validate content-script messages at privileged receivers;
  installation and trusted sender labels do not authorize every operation or
  permission expansion.
- **PRIV-02:** Keep remote debugging, automation and diagnostic endpoints
  deliberately enabled and authenticated/authorized, with transport binding and
  origin checks. Loopback-only binding is not authentication against web pages.
  Production must not inherit development control channels accidentally. Bind
  control endpoints narrowly and protect them against malicious web clients.
- **PRIV-03:** Scope test bypasses, certificate exceptions, file access and
  privileged evaluation. Content cannot mutate security-critical settings
  through preferences, storage or bridges. Scope enterprise/debug exceptions
  with owners and expiry where applicable. Enforce automation authority outside
  pages/models: instructions cannot authorize host commands, profile access or
  cross-account actions.
- **PRIV-04:** Authorize privileged web-hosted contexts by context class, not
  merely network origin/partition. Review shared/service workers, interception,
  prerendering, extensions, capture and automation for crossing that boundary.
  Disable or isolate paths unable to preserve the distinction.

## 16. Availability, concurrency and failure

- **RES-01:** Budget individual operations and aggregate document, process,
  site/profile and browser consumption. Include decoded objects, JS/native
  heaps, surfaces, caches, timers, jobs, goroutines, sockets, handles and
  pending work. Thousands of individually valid resources can exhaust the
  browser. Account for queues and retained work across contexts, not just
  per-resource limits.
- **RES-02:** Declare numerical limits, accounting domains and
  exhaustion/recovery behavior for supported configurations. Reserve before
  allocation or expansion; bound queues before spawning work. Release correct
  reservations on cancellation/retry. Distinguish cooperative quotas from
  enforcement surviving compromise; protect authoritative accounting outside
  untrusted processes where required.
- **RES-03:** Provide independent termination for the claimed availability
  boundary, or a verified equally effective alternative. Specify supervisor
  response deadlines for CPU, memory and responsiveness, including
  runtime/native loops. Cooperative flags cannot stop unchecked code. Do not
  rely on surviving process-wide memory exhaustion or recovering every
  runtime/native failure.
- **RES-04:** Define safe failure units: request, task, document, helper or
  process. A recovered panic does not prove partially mutated state reusable. Do
  not restart corrupted privileged state with old grants. Bound and redact
  diagnostics; URLs, forms, cookies, headers and dumps may contain secrets.

## 17. Dependencies, delivery and operations

- **OPS-01:** Inventory direct/transitive libraries, codecs, generated data,
  runtime, compiler, OS APIs and drivers. Track advisories and owners. Maintain
  security data such as suffix lists, roots, preloads and blocklists.
  Reimplementation or standard-library-only code changes maintenance burden, not
  proof of fewer bugs.
- **OPS-02:** Isolate CI/release credentials from hostile content/contributions.
  Review pinned dependencies and generated artifacts; record source, toolchain,
  flags and binary provenance. Use established authenticated updates with
  protected keys, freshness/rollback, recovery and rotation. Do not invent a
  signing/checksum scheme or expose release credentials to hostile tests.
- **OPS-03:** Deliver emergency patches and feature shutdowns with receiver
  enforcement. Recover from bad releases without silently restoring known
  vulnerable code. Authenticate/bound remote configuration; define
  expiry/rollback and prevent unreviewed privilege expansion or core-policy
  bypass. Review installer/profile permissions and platform signing separately.
- **OPS-04:** Establish reporting, triage, reproducible build IDs, variant fixes
  and user notification before launch. Preserve useful minimal evidence without
  real credentials or unnecessary history. Filing time is not introduction time;
  exposure age requires introduction/release evidence. Incident response also
  considers persisted malicious state and revoked grants.
- **OPS-05:** Monitor upstream/port advisories and supported branches; assign
  backport and product delivery owners. Test each shipped backport. Follow fixes
  to consumer builds; upstream availability or advisory publication does not
  prove installation. Coordinate disclosure/test visibility without blanket
  embargoes delaying useful patches.

## 18. Verification and evidence

- **TEST-01:** Test properties and sequences, both allowed and denied behavior.
  Prove negative fixtures executed rather than failed earlier. Assert principal,
  accessible data and gained authority, not only lack of crashes. Sequence
  navigation, callbacks, clearing, reuse and revocation around operations.
- **TEST-02:** Exercise trusted receivers directly as a hostile child, bypassing
  ordinary guest API checks. Verify OS restrictions from the restricted context
  on supported platforms/builds and fallbacks. Unit/conformance tests alone
  cannot establish OS containment. Configuration preferences are not evidence of
  effective restrictions; test the restricted context directly.
- **TEST-03:** Combine conformance, authorization unit/property tests,
  parser/protocol fuzzing, concurrency instrumentation, resource checks and
  independent review. Differential results establish disagreement, not
  correctness. Keep regressions/seeds tracked and runnable from clean checkouts;
  distinguish fixture failures from security evidence.
- **TEST-04:** Record owner, configuration, revision/date, evidence artifact and
  exceptions per claim; name standard algorithms/revisions. Assess required
  subchecks separately. Missing evidence remains unestablished; counts are not
  efficacy percentages. Reopen review after authority, placement, dependency or
  fallback changes.

## 19. Go implementation rules

- **GO-01:** Inventory `unsafe`, assembly, cgo and native/OS calls throughout
  dependencies; FFI can exist without cgo. Keep hostile parsing/authorization in
  safe Go where feasible. Runtime/compiler/driver trust remains; package
  interfaces are not sandboxes.
- **GO-02:** Define mutable ownership. Document loops with immutable worker
  results help, but shared services/caches need synchronization. Avoid retained
  document/runtime pointers; validate result generations. Loops do not prevent
  reentry; multiword-value races can undermine Go memory safety.
- **GO-03:** Check products, sums, conversions and signedness before
  allocation/authorization. Go overflow generally does not panic; bounds checks
  cannot repair overflowed calculations. Account for retained backing arrays and
  copies between Go, JS, graphics and network forms.
- **GO-04:** Bound goroutines, channels, regex work and native bindings
  independently. Context cancellation is cooperative. `GOMEMLIMIT` is soft, not
  a hard per-origin quota; `recover` misses fatal runtime failures. Accommodate
  runtime threads without opening unbounded OS interfaces.
- **GO-05:** Use maintained Go and appropriate build/vet, vulnerability, fuzz
  and concurrency checks. Keep diagnostics explicit; respect `CGO_ENABLED=0`.
  Record missing instrumentation; arrange permitted dedicated configurations
  when needed. Race checks cover executed paths only.
- **GO-06:** Go HTTP/TLS/URL utilities are mechanisms, not browser policy.
  Preserve certificate validation and maintained defaults; add trusted
  principals, cookies/partitions, CORS, redirects, MIME, permissions and
  lifecycle. Every loader/helper/cache path must preserve security metadata and
  credentials policy.
- **GO-07:** Do not use `encoding/gob` for attacker-controlled IPC or page
  formats; it is not hardened for adversarial input. Any replacement still needs
  bounded framing, allocation control and state/authority checks. Schema
  validity does not confer authority. Any IPC replacement must bound object
  graphs, lifetime and work as well as payload length.

Repository rules govern package ownership and native FFI exceptions.

## 20. Embedded, headless and server-side deployments

- **EMBED-01:** Define who supplies content and authority. Separate trusted host
  pages/bridges from remote documents; a widget previously displaying trusted
  content must not keep granting host methods after navigation. Reevaluate
  bridge access through lifecycle transitions and queued callbacks. Prior
  trusted content in a widget cannot authorize a replacement remote document.
- **EMBED-02:** Rendering services need trusted egress/file policy covering DNS,
  redirects, loopback, intranet and cloud metadata. An attacker-supplied URL is
  not operator consent. Separate tenant profiles, credentials, storage and
  outputs; bound aggregate work/concurrency. Desktop compatibility policy is not
  automatically suitable server egress policy.
- **EMBED-03:** Headless operation does not waive origin, certificate or
  permission rules. Explicitly govern dialogs, downloads, external handlers,
  output paths, control endpoints and authenticated sessions. Absent UI is not
  approval. Keep caller-selected and document-suggested names away from
  privileged output destinations; define authenticated-session and
  remote-control ownership.

## Focused regression checks

Use local synthetic fixtures. Prove setup, completion, allowed behavior and
denial:

- Independent opaque origins stay distinct; prescribed blank/srcdoc inheritance
  works.
- Cross-origin `javascript:` cannot run in the target; same-origin cases still
  work.
- Opaque sandbox frames cannot recover cookie/storage authority from their URL.
- Image mutation, redirects, cache reuse, SVG wrappers, patterns and bitmaps
  preserve taint.
- Imported/retained stylesheet objects keep their own response provenance.
- Module entry, transitive/dynamic/import-map paths enforce CORS and MIME
  checks.
- History/new-tab routes preserve sandbox restrictions; callbacks cannot lose
  flags.
- Navigation, revocation and clearing invalidate stale work without restoring
  old grants/data.
- Direct hostile IPC and effective OS restrictions are checked independently of
  guest APIs.

## Handoff and deeper reading

Report boundary, IDs, revision/configuration, checks and gaps. One passing
reproduction does not close an entire class. Distinguish
protected-data/authority loss from compatibility, fixture faults and
speculation; a literal named “secret” proves nothing.

Maintain owners/status/evidence in the
worksheet. Use the feature
review for new
authority/observability. Consult the vendor
map and source
register on demand. The review
notes concern earlier drafts; this
consolidation has document checks, not a new independent security sign-off.
