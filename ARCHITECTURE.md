# browser-go — Architecture & Cross-Package Contracts

A web browser written in **pure Go**. No cgo, no C libraries, no shelling out
to external programs at runtime. Every byte of untrusted input (HTML, CSS, JS,
images, fonts, network data) is parsed by memory-safe Go code.

## Ground rules (all contributors)

* Module path: `browser`. Go toolchain: `go` (1.27, on PATH via ~/.local/bin).
* `CGO_ENABLED=0` always. `go build ./... && go vet ./...` must pass.
* Allowed dependencies: Go standard library and `golang.org/x/{image,text,net}`
  (all pure Go). Nothing else without approval. Never `import "C"`, never
  `unsafe` for parsing, never `os/exec`.
* Untrusted input must never panic the process: parsers return errors or
  recover; recursion depth is bounded; allocations sized from input are capped.
* Each package ships unit tests (`go test ./<pkg>/...`). Keep tests fast (<30s).
* Only edit the packages you own. If you need something from another package
  that does not exist yet, write a minimal local adapter/interface and note it
  in your package's `TODO.md`; don't edit others' code.
* Public APIs listed below are contracts. You may add to them; don't rename or
  remove without updating every caller.

## Package map

| Package | Owner phase | Purpose |
|---|---|---|
| `internal/geom` | done | Point, Rect, affine `Matrix` (canvas a..f layout) |
| `js` | 1 | JavaScript engine: lexer, parser, bytecode compiler, stack VM, object model, builtins, embedding API |
| `js/regexp` | 1 | ECMAScript regular expressions (backtracking, unicode, named groups, lookbehind) |
| `dom` | 1 | DOM tree: Node, Document, Element, Text, Comment, attributes, events (Go-side) |
| `html` | 1 | HTML5 tokenizer + tree builder (WHATWG), fragment parsing, serialization |
| `css` | 1 | CSS syntax, parser, selectors L4, cascade, computed values, media queries |
| `gfx` | 1 | 2D vector rasterizer (paths, AA fill, stroke, gradients, patterns, clip, compositing); DecodeImage wraps imagecodec |
| `imagecodec` | 1 | Our own PNG/APNG, JPEG, GIF, WebP, BMP, ICO decoders + own inflate (no stdlib/x decoders); strict limits, fuzzed |
| `gfx/text` | 1 | Font loading (own hardened sfnt parser in gfx/text/sfnt), glyph outlines → gfx paths, shaping, line metrics |
| `netload` | 1 | Resource loading: http(s), file, data:, about:; cookies; charset sniffing |
| `internal/brotli`, `internal/zstd` | netload | Pure-Go Brotli (copy of gfx/text's, plus an incremental Reader) and Zstandard (RFC 8878, whole-buffer and incremental Reader) decoders with output/window caps |
| `internal/whatwgurl` | netload | The single WHATWG URL parser: basic URL parser with state overrides, host parser (IPv4/IPv6/opaque, UTS #46 domain to ASCII), serializer, origins, URL API setters, x-www-form-urlencoded; `NetURL` converts records to `*url.URL`. netload.Resolve, dom base URLs and the URL/Location/hyperlink bindings all use it |
| `internal/urlpattern` | netload | URLPattern (tokenizer, pattern parser, constructor string parser, canonicalization via whatwgurl, matching with js/regexp under step limits); bound in webapi/urlpattern.go |
| `internal/gctune` | memory | Process GC policy for `cmd/browser`: heap-goal floor (GOGC raised while the live heap is small: faster start-up), soft memory limit at 70% of RAM, idle release of free heap pages; GOGC/GOMEMLIMIT env override |
| `profile` | netload | On-disk user profile: persistent cookies, HSTS, HTTP disk cache, localStorage, history, bookmarks; in-memory private mode |
| `platform` | 1 | Window abstraction; `platform/x11` (pure-Go X11 wire protocol), `platform/headless` |
| `style` | done | dom↔css glue: css.Element wrapper, querySelector hook, sheet collection, cached ComputedStyle per node |
| `xml` | 2 | Own XML parser → dom.Document (SVG files, XHTML); no DTD/entity expansion beyond predefined |
| `layout` | 2 | Box tree, block/inline/float/positioned/flex/grid/table layout, display list painting |
| `svg` | 2 | SVG rendering from DOM subtree onto `gfx` |
| `canvas` | 2 | CanvasRenderingContext2D on `gfx` |
| `webapi` | 3 | JS bindings for DOM/CSSOM/Canvas/events/timers/fetch/XHR/storage (window object) |
| `engine` | 3 | Page pipeline: load → parse → script → style → layout → paint; navigation |
| `cmd/browser` | 3 | GUI browser (X11) and `-headless -o out.png URL` screenshot mode |
| `internal/wpt`, `cmd/wpt` | test | web-platform-tests runner: pure-Go wptserve substitute, testharness/reftest/crashtest harness on headless `engine` pages, expectations in `testdata/wpt/` (see testdata/wpt/README.md); developer tool, linux-only, never linked into the browser |
| `internal/perfbench`, `cmd/perfbench` | perf | speed comparison with Chromium: record/replay of real sites and named scenarios (amazon-search), per-phase CPU (engine.Tracer spans, pprof), public benchmarks; developer tool, linux-only, may use os/exec like internal/oracle, never linked into the browser; data in ~/.cache/perfbench |

## Contracts

### internal/geom
See source. `Matrix{A,B,C,D,E,F}` maps (x,y) → (A·x + C·y + E, B·x + D·y + F).
`m.Mul(n)` applies n first. Units are CSS px; device scale handled by a matrix.

### js — embedding API (package `browser/js`)
Internals (AST, bytecode, VM) are free-form, but the VM must be a real
bytecode interpreter in the SpiderMonkey tradition (compile AST → bytecode,
run on a stack/register VM), not an AST walker. Target: ES2020+ (let/const,
classes, arrow functions, destructuring, spread, template literals, generators,
async/await, Promises, Symbols, Map/Set/WeakMap, Proxy/Reflect, typed arrays,
JSON, RegExp via `js/regexp`, Date, Math, getters/setters, labeled
break/continue, try/catch/finally, strict mode). Must not stack-overflow the Go
process: bounded call depth → RangeError. Supports interrupting a runaway
script (`rt.Interrupt()`).

Minimum public surface (names are binding):

```go
type Runtime struct{ ... }
func New() *Runtime
func (rt *Runtime) RunScript(name, src string) (Value, error)  // classic script; error is *Exception or *SyntaxError
func (rt *Runtime) Global() *Object
func (rt *Runtime) RunJobs()                                    // drain the microtask (promise) queue
func (rt *Runtime) EnqueueJob(func())                           // schedule a microtask
func (rt *Runtime) Interrupt(reason any)                        // makes running code throw ASAP (goroutine-safe)
func (rt *Runtime) Call(fn Value, this Value, args ...Value) (Value, error)
func (rt *Runtime) Construct(fn Value, args ...Value) (Value, error)

// Value is a small tagged value (undefined, null, bool, number, string, symbol, bigint?, object).
type Value struct{ ... }
var Undefined, Null Value
func Bool(bool) Value; func Number(float64) Value; func String(string) Value  // String accepts Go UTF-8, stored as UTF-16-semantic JS string
func (v Value) IsUndefined()/IsNull()/IsObject()/IsString()/IsNumber()/IsBool()/IsCallable() bool
func (v Value) Object() *Object                // nil if not object
func (rt *Runtime) ToString(v Value) (string, error); ToNumber; ToBoolean(v) bool; ToObject
func (v Value) Export() any                    // best-effort Go value (string, float64, bool, nil, map, []any)

type NativeFunc func(rt *Runtime, this Value, args []Value) (Value, error)
func (rt *Runtime) NewObject() *Object
func (rt *Runtime) NewArray(vals ...Value) *Object
func (rt *Runtime) NewFunction(name string, length int, fn NativeFunc) *Object
func (rt *Runtime) NewError(kind ErrorKind, format string, args ...any) error   // returns a throwable *Exception (TypeError, RangeError, ...)
func (rt *Runtime) Throw(v Value) error
func (rt *Runtime) NewPromise() (p *Object, resolve, reject func(Value))

// Host classes for DOM bindings: a constructor function + prototype object
// whose instances carry a Go pointer in an internal slot.
type ClassDef struct {
    Name        string
    Parent      *Class             // inheritance (Node -> Element -> HTMLElement)
    Constructor NativeFunc         // nil => "Illegal constructor" TypeError when called via new
    Length      int
}
func (rt *Runtime) DefineClass(def ClassDef) *Class
func (c *Class) Prototype() *Object; func (c *Class) Ctor() *Object
func (c *Class) Method(name string, length int, fn NativeFunc)
func (c *Class) Accessor(name string, get NativeFunc, set NativeFunc)   // set may be nil (readonly)
func (c *Class) StaticMethod(name string, length int, fn NativeFunc)
func (rt *Runtime) NewHostObject(c *Class, host any) *Object           // wrapper with internal Go pointer
func (o *Object) Host() any                                             // retrieve it (nil for normal objects)

// Exotic host behaviour (NodeList[0], element.dataset.foo, style.cssText, window named props):
type HostHooks interface {
    GetOwn(rt *Runtime, key PropertyKey) (v Value, ok bool, err error)
    SetOwn(rt *Runtime, key PropertyKey, v Value) (handled bool, err error)
    Delete(rt *Runtime, key PropertyKey) (handled bool, err error)
    OwnKeys(rt *Runtime) []PropertyKey
}
func (rt *Runtime) NewExoticObject(c *Class, host any, hooks HostHooks) *Object

func (o *Object) Get(rt *Runtime, key string) (Value, error)
func (o *Object) Set(rt *Runtime, key string, v Value) error
func (o *Object) DefineDataProperty(key string, v Value, writable, enumerable, configurable bool)
func (o *Object) DefineAccessor(key string, get, set *Object, enumerable, configurable bool)
func (o *Object) Value() Value
```
`Exception` implements `error`, has `.Value Value` and a `.Stack string`.
The engine never calls `os.Exit`/prints; `console` is provided by `webapi`.

### js/regexp
```go
type Flags struct{ Global, IgnoreCase, Multiline, DotAll, Unicode, UnicodeSets, Sticky, HasIndices bool }
func Compile(pattern []uint16, flags Flags) (*Regexp, error)   // pattern & input are UTF-16 code units (JS strings)
func (re *Regexp) Exec(input []uint16, start int) *Match        // nil if no match; anchored at start if Sticky, else scans
type Match struct{ Indices [][2]int /* -1,-1 for unmatched groups */; Names map[string]int }
func (re *Regexp) GroupCount() int; func (re *Regexp) GroupNames() []string
```
Must have a step budget / interrupt hook to avoid catastrophic-backtracking hangs
(`ExecContext(ctx, ...)` or `SetStepLimit`).

### dom (package `browser/dom`)
Plain Go tree, no JS knowledge. Key types:
```go
type NodeType int  // ElementNode=1, TextNode=3, CommentNode=8, DocumentNode=9, DocumentTypeNode=10, DocumentFragmentNode=11, ...
type Node struct {
    Type NodeType
    Parent, FirstChild, LastChild, PrevSibling, NextSibling *Node
    OwnerDocument *Document
    // element fields
    Namespace string      // dom.NamespaceHTML / NamespaceSVG / NamespaceMathML
    LocalName string      // lowercase for HTML elements
    Attrs []Attr
    // character data
    Data string
    // misc
    Wrapper any           // JS wrapper cache, owned by webapi
    LayoutData any        // owned by layout
    TemplateContent *Node // <template> contents (DocumentFragment)
}
type Attr struct{ Namespace, Prefix, Name, Value string }
type Document struct{ *Node is embedded or a root *Node; URL; ContentType; Mode (quirks/limited/no); Listeners for mutations }
func (n *Node) AppendChild(c *Node) error; InsertBefore(c, ref *Node) error; RemoveChild(c *Node) error; ReplaceChild
func (n *Node) GetAttribute(name string) (string, bool); SetAttribute(name, value string); RemoveAttribute(name string)
func (n *Node) ID() string; ClassList() []string; HasClass(string) bool
func (n *Node) TextContent() string; SetTextContent(string)
func (d *Document) CreateElement(local string) *Node; CreateElementNS(ns, qname string); CreateTextNode(s string); CreateComment
func (d *Document) GetElementByID(id string) *Node; DocumentElement(); Head(); Body(); Title()
func (n *Node) Walk(fn func(*Node) bool)   // pre-order, return false to skip children
```
Mutation notification: `Document.AddObserver(func(MutationRecord))` so layout
can invalidate and webapi can implement MutationObserver.
Element state notification (:hover, :focus, :active, ... flags set through
`SetState` and the Document setters): `Document.AddStateObserver(func(n
*Node, changed ElementState))`, called right after the Version bump.
Version bumps that neither a mutation record nor a state notification
describes (form values and checkedness, shadow attachment, slot
assignment, custom element state, `BumpVersion`) are counted by
`Document.UnrecordedVersion()`; incremental consumers fall back to a full
invalidation when it moves. A record may account for several bumps
(innerHTML, replaceChildren).
Events (Go side): `dom.Event` struct (Type, Target, CurrentTarget, Bubbles,
Cancelable, DefaultPrevented, phase, stop flags, `Detail any`) and
`dom.Dispatch(target *Node, ev *Event, invoke func(listener *Listener, ev *Event))`
implementing capture/target/bubble path; listeners stored per node
(`n.AddEventListener(type string, l *Listener)`, Listener has `Callback any`,
`Capture, Once, Passive bool`). The window is a pseudo-target at the top of
the path supplied by the caller.

### html (package `browser/html`)
```go
func Parse(r io.Reader, opts ParseOptions) (*dom.Document, error)   // full WHATWG tree construction incl. adoption agency, foster parenting, foreign content (svg/math), quirks mode
func ParseFragment(r io.Reader, context *dom.Node) ([]*dom.Node, error)
func Serialize(n *dom.Node) string   // outerHTML; SerializeChildren for innerHTML
type ParseOptions struct{ URL string; ScriptingEnabled bool; OnScript func(script *dom.Node) }  // OnScript is called when </script> is processed so the engine can execute parser-blocking scripts (document.write may be a stub)
```
Charset decoding happens before `Parse` (netload) — input is UTF-8.

### css (package `browser/css`)
Must not import `dom`. Matching works against an interface:
```go
type Element interface {
    LocalName() string; Namespace() string; ID() string
    HasClass(name string) bool
    Attr(name string) (string, bool)          // case per HTML rules
    Parent() Element                          // nil at root
    PrevElementSibling() Element; NextElementSibling() Element
    FirstElementChild() Element; LastElementChild() Element
    IsRoot() bool; IsEmpty() bool              // :empty (no element or non-empty text children)
    State(s ElementState) bool                 // hover, active, focus, focus-visible, focus-within, checked, disabled, enabled, link, visited, target, placeholder-shown...
    Lang() string
}
func ParseStylesheet(src string, baseURL string, origin Origin) *Stylesheet  // never fails; error-recovering
func ParseDeclarations(src string) []Declaration                             // for style="" attribute
func ParseSelector(src string) (SelectorList, error); func (s SelectorList) Matches(e Element) bool
type Engine struct{...}  // holds UA sheet + author sheets, media environment, rule hash index
func NewEngine(ua *Stylesheet) *Engine; (*Engine).SetSheets([]*Stylesheet); SetMedia(MediaEnv{Width, Height, DPR, PrefersDark, Print})
func (e *Engine) Compute(el Element, inline []Declaration, parent *ComputedStyle, pseudo PseudoElement) *ComputedStyle
func DefaultUAStylesheet() *Stylesheet   // HTML UA stylesheet (embedded .css), plus SVG presentation defaults
```
`ComputedStyle` has typed fields for every supported property (display,
position, float, clear, box-sizing, width/height/min/max, margin/padding/border
(width/style/color/radius), inset, z-index, overflow-x/y, color, background
(color, image layers incl. gradients, position/size/repeat/clip/origin),
font (family list, size, weight, style, stretch, line-height), text-align,
text-decoration, text-transform, text-indent, white-space, word-break,
overflow-wrap, letter/word-spacing, vertical-align, list-style, opacity,
visibility, transform + transform-origin, box-shadow, text-shadow, cursor,
flex-* , grid-*, gap, align-*/justify-*, order, table props, content (for
::before/::after), counters, outline, filter (basic), SVG props (fill, stroke,
stroke-*, fill-rule, opacity variants, stop-color, marker, paint-order, etc.),
custom properties (`--x`) with `var()` substitution, `calc()`/min/max/clamp,
`inherit`/`initial`/`unset`/`revert`. Lengths that depend on layout are kept
as `css.Length{Value, Unit}` / percentages and resolved by `layout` via
`l.Resolve(base, fontSize, rootFontSize, viewport)`; font-relative units are
resolved during computation.

### gfx (package `browser/gfx`)
Pure-Go anti-aliased rasterizer over `*image.RGBA` (premultiplied).
```go
type Path struct{...}   // MoveTo, LineTo, QuadTo, CubicTo, ArcTo (canvas semantics), Arc(cx,cy,r,a0,a1,ccw), Ellipse, Rect, RoundRect, Close, Transform(m), Bounds(), Append
type FillRule int       // NonZero, EvenOdd
type Paint interface{}  // Solid(color.RGBA premultiplied or NRGBA), *LinearGradient, *RadialGradient (two-circle canvas semantics), *ConicGradient, *Pattern (image + repeat + matrix). Gradients have stops, spread (pad/repeat/reflect), and a gradient transform.
type StrokeStyle struct{ Width float64; Cap (Butt/Round/Square); Join (Miter/Round/Bevel); MiterLimit float64; Dash []float64; DashOffset float64 }
type Canvas struct{...}
func NewCanvas(img *image.RGBA) *Canvas
func (c *Canvas) Save(); Restore()
func (c *Canvas) SetTransform(m geom.Matrix); Transform() geom.Matrix
func (c *Canvas) ClipPath(p *Path, rule FillRule); ClipRect(r geom.Rect)
func (c *Canvas) SetGlobalAlpha(a float64); SetCompositeOp(op CompositeOp)  // all Porter-Duff + blend modes (multiply, screen, overlay, darken, lighten, ...)
func (c *Canvas) Fill(p *Path, rule FillRule, paint Paint)
func (c *Canvas) Stroke(p *Path, s StrokeStyle, paint Paint)
func (c *Canvas) FillRect(r geom.Rect, paint Paint)        // fast path for axis-aligned
func (c *Canvas) DrawImage(src image.Image, srcRect, dstRect geom.Rect, smooth bool)
func (c *Canvas) SetShadow(Shadow{OffsetX, OffsetY, Blur float64; Color})   // gaussian-ish blur
func (c *Canvas) PushLayer(opacity float64) / PopLayer()   // group opacity / isolation for CSS opacity, SVG groups, masks
func (c *Canvas) PushMask(mask *image.Alpha) / PopMask()
func StrokeToPath(p *Path, s StrokeStyle, tolerance float64) *Path  // reusable stroker (used by SVG hit testing, canvas isPointInStroke)
func (p *Path) Contains(pt geom.Point, rule FillRule) bool
func DecodeImage(r io.Reader) (image.Image, string, error)  // wraps our own imagecodec (PNG/APNG, JPEG, GIF, WebP, BMP, ICO); DecodeImageAll for animation; limits enforced
```

### gfx/text
```go
type Face interface{ Metrics() Metrics /*Ascent, Descent, LineGap, XHeight, CapHeight, UnderlinePos/Thickness*/; ... }
type FontDB struct{...}    // embedded Go fonts (x/image/font/gofont data) as guaranteed fallback + system fonts discovered by scanning /usr/share/fonts, ~/.fonts (TTF/OTF/TTC parsed by gfx/text/sfnt in pure Go); @font-face web fonts (TTF/OTF/WOFF/WOFF2) added at runtime
func (db *FontDB) Match(families []string, weight int, style Style, stretch int) Face   // CSS font matching incl. generic families serif/sans-serif/monospace/system-ui
func Shape(face Face, size float64, s string, opts ShapeOptions) []Glyph  // glyph IDs + advances + kerning; per-rune fallback across faces; letter/word spacing
func (g Glyphs) Path(origin geom.Point) *gfx.Path                       // outlines for gfx fill
func DrawText(c *gfx.Canvas, run ShapedRun, origin geom.Point, paint gfx.Paint)  // with a glyph cache
func Measure(...) width; line breaking helper: BreakOpportunities(s string) []int (UAX #14 subset)
```

### netload
```go
type Loader struct{ Client *http.Client; Jar http.CookieJar; ... }
func (l *Loader) Fetch(ctx context.Context, req Request) (*Response, error)  // http, https, file, data:, about:blank; redirects; size limits; timeouts
func (l *Loader) FetchStream(ctx context.Context, req Request) (*Response, *Stream, error) // returns at headers + first bytes; Stream.Next yields the rest (gzip/deflate/br/zstd/identity; nested codings and cache hits come back whole, stream nil); same limits; caller must Close
func (l *Loader) Multiplexed(u *url.URL) bool  // origin seen speaking HTTP/2 (scheduler hint)
func (l *Loader) Preconnect(ctx, req Request) error / PrefetchDNS(ctx, req Request) error // <link rel=preconnect/dns-prefetch>: warm a connection / DNS entry in the class and network partition of req (preconnect.go)
// Loader.Net *NetworkState: DNS cache + TLS session cache, partitioned by top-level site (+cross-site bit); profile shares one per profile, none of TLS in private profiles; Profile.ClearNetworkState / ClearAllSiteData flush it
// connection pools (pools.go): one transport per (network partition, class, credentialed or not); nothing is reused across top-level sites; LRU of 48, 6/host/pool, 32/host, 256 total per loader
type Response struct{ URL *url.URL; Status int; Header http.Header; Body []byte; ContentType, Charset string }
func DecodeHTML(body []byte, contentType string) (string, error)   // BOM / meta charset prescan / Content-Type → UTF-8 via x/text
func DecodeText(body []byte, label string) (string, error)
```

### platform
```go
type Window interface {
    Size() (w, h int)
    Present(img *image.RGBA, dirty image.Rectangle) error
    SetTitle(string); SetCursor(Cursor)
    Events() <-chan Event   // Key, Text input, MouseMove/Down/Up/Wheel, Resize, Close, Expose
    Close() error
}
func Open(title string, w, h int) (Window, error)   // picks x11 when $DISPLAY set; error otherwise
```
`platform/x11` speaks the X11 wire protocol directly over the unix socket
(MIT-MAGIC-COOKIE auth from ~/.Xauthority, MIT-SHM shared-memory present on local servers, else PutImage in chunks/BIG-REQUESTS,
keymap → keysym → text, WM_DELETE_WINDOW, clipboard optional). No xgb, no Xlib.
`platform/headless` renders into memory for tests and screenshots.

### style (done)
```go
func Element(n *dom.Node) css.Element; func Node(e css.Element) *dom.Node
func InstallSelectorHook()                       // also run from init(): dom.QuerySelector works once style is imported
type Resolver struct{ Doc *dom.Document; Engine *css.Engine; ... }
func NewResolver(doc *dom.Document) *Resolver
func (r *Resolver) Style(n *dom.Node) *css.ComputedStyle            // text nodes -> parent element style
func (r *Resolver) PseudoStyle(n *dom.Node, p css.PseudoElement) *css.ComputedStyle  // nil if no rules
func (r *Resolver) SetMedia(css.MediaEnv); SetLinkedSheet(link *dom.Node, s *css.Stylesheet); SetExtraSheets([]*css.Stylesheet); Invalidate(); Sheets()
func StyleSheetNodes(doc) []*dom.Node; IsStylesheetLink(n) bool
```
func (r *Resolver) NoteMutation(dom.MutationRecord); NoteState(n *dom.Node, changed dom.ElementState)  // feed from dom observers
func (r *Resolver) Settle() (layoutGen, paintGen uint64); PaintChanges() []*dom.Node
func (r *Resolver) RestyleElements(nodes []*dom.Node)  // recompute + diff at the next sync (animated values: paint-only changes keep layoutGen)
func (r *Resolver) ChangeEpoch() uint64; SubtreeChangedSince(n *dom.Node, epoch uint64) bool  // style change log (layout's clean walk)
```
Incremental invalidation (style/invalidate.go): owners that feed the
document's mutation records (`Document.AddObserver`) and element state
changes (`Document.AddStateObserver`) get targeted restyles through css
invalidation sets (`css.RuleFeatureSet`, cached per sheet); a change
no record describes (`Document.UnrecordedVersion`) drops every cached
style, and so does `Invalidate` (CSSOM edits, sheet loads). A container
size change (`SetContainerSizes`) drops only the styles below that
container. `Settle` returns generations: a layout tree
built from the resolver stays valid while both are unchanged, and when
only the paint generation moved, `PaintChanges` lists the elements whose
style changed in paint-level properties only (`css.DiffStyles`).
The change log (style/changes.go) tags every element whose computed
style or pseudo-element styles were dropped or replaced, and its style
tree (`dom.StyleParent`) ancestors, with the current epoch: `SubtreeChangedSince(n, e)` is
false only when nothing at or below n changed since `ChangeEpoch()`
returned e (conservatively true after full invalidations, without
incremental invalidation, or when the log overflows).

### Resources provided to layout/svg by the engine
```go
// package resource (shared by layout and svg; implemented by engine). resource.Null{} for tests.
type Provider interface {
    Image(n *dom.Node, url string) (img image.Image, ok bool)  // decoded <img>/CSS background/SVG <image>; ok=false while loading/broken
    SVGImage(url string) (*dom.Document, bool)                 // parsed standalone SVG document for <img src=x.svg> / background-image
    Canvas(n *dom.Node) *image.RGBA                            // current bitmap of a <canvas> element (nil if none)
    Fonts() *text.FontDB
}
```

### layout (package `browser/layout`)
```go
type Viewport struct{ W, H float64; DPR float64 }
func Layout(doc *dom.Document, r *style.Resolver, res resource.Provider, vp Viewport) *Tree   // full layout (incremental later)
func (t *Tree) Paint(c *gfx.Canvas, dirty geom.Rect)       // paints in CSS px, caller sets DPR/scroll transform
func (t *Tree) HitTest(x, y float64) (n *dom.Node, local geom.Point)   // in document coordinates (viewport scroll applied by caller)
func (t *Tree) DocumentSize() (w, h float64)
func (t *Tree) BorderBox(n *dom.Node) (geom.Rect, bool)    // first box, document coords
func (t *Tree) ClientRects(n *dom.Node) []geom.Rect        // getClientRects (one per fragment/line box)
func (t *Tree) Offset(n *dom.Node) (parent *dom.Node, r geom.Rect)  // offsetParent/offsetTop/Left/Width/Height
func (t *Tree) ScrollInfo(n *dom.Node) (scrollW, scrollH, clientW, clientH float64)
func (t *Tree) SetScroll(n *dom.Node, x, y float64)        // element scroll offsets (nil = viewport); clamps
func (t *Tree) CursorAt(x, y float64) string              // CSS cursor for hover feedback
func (t *Tree) LinkAt(x, y float64) *dom.Node
func (t *Tree) CaretAt / TextAt optional
```

### svg (package `browser/svg`)
```go
func Render(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect)  // inline <svg> or standalone root; establishes viewBox/preserveAspectRatio
func IntrinsicSize(root *dom.Node, r *style.Resolver) (w, h float64, ratio float64, ok bool)
func RenderDocument(doc *dom.Document, w, h int, res resource.Provider) *image.RGBA                 // standalone SVG as image
func HitTest(root *dom.Node, r *style.Resolver, viewport geom.Rect, p geom.Point) *dom.Node    // pointer-events aware
func BBox(n *dom.Node, r *style.Resolver) geom.Rect                                          // getBBox
func (various) path length / point at length for SVGGeometryElement
```
### xml (package `browser/xml`)
```go
func Parse(r io.Reader, opts Options) (*dom.Document, error)   // namespaces, CDATA, PIs, predefined + numeric entities only, internal DTD subset parsed but entity expansion bounded/disabled; limits like html.Limits
```

### canvas (package `browser/canvas`) — Go side of the Canvas 2D API, JS bindings live in webapi
```go
type Context2D struct{...}
func NewContext2D(w, h int, fonts *text.FontDB, opts Options) *Context2D   // Options{Alpha bool, ColorSpace, WillReadFrequently}
func (c *Context2D) Bitmap() *image.RGBA; Resize(w, h int) (resets state per spec)
// Every CanvasRenderingContext2D attribute/method, spec names in Go case: FillStyle()/SetFillStyleString/SetFillStyleGradient/Pattern,
// LineWidth/SetLineWidth, ..., Font/SetFont (CSS font shorthand via css), TextAlign, TextBaseline, Direction, LetterSpacing, ...
// BeginPath, MoveTo..., Fill(path *Path2D, rule), Stroke, Clip, IsPointInPath/Stroke, FillRect/StrokeRect/ClearRect, FillText/StrokeText/MeasureText,
// DrawImage(src image.Image, sx,sy,sw,sh,dx,dy,dw,dh), CreateImageData/GetImageData/PutImageData (non-premultiplied RGBA), CreateLinearGradient/Radial/Conic,
// CreatePattern, Save/Restore/Reset, transforms, globalAlpha/globalCompositeOperation, shadows, imageSmoothing, filter (CSS filter string), roundRect, ellipse, setLineDash...
type Path2D struct{...}; func NewPath2D(); ParsePath2D(svgPathData string); AddPath(p, m)
func (c *Context2D) ToPNG() []byte; ToJPEG(q) []byte  // toDataURL/toBlob (encoding our own pixels with stdlib encoders is fine)
```
Errors use DOMException names (IndexSizeError, InvalidStateError, SyntaxError) as Go error values.

### Threading model (Phase 3)
One event-loop goroutine per page runs ALL DOM, JS, style, layout and paint
work. Network fetches and image decodes run on worker goroutines and post
results back with `Host.PostTask`. JS never runs on any other goroutine. The
UI/window goroutine only sends input events to the loop and receives finished
frames.

### webapi (package `browser/webapi`): JS bindings + Web platform APIs
```go
type Host interface {                 // implemented by engine
    Document() *dom.Document
    Resolver() *style.Resolver
    Layout() *layout.Tree              // brings style/layout up to date synchronously (for offsetTop, getBoundingClientRect, ...)
    Loader() *netload.Loader
    Fonts() *text.FontDB
    BaseURL() *url.URL
    Navigate(url string, replace bool) // location.href = ..., form submission (GET/POST later)
    HistoryGo(delta int); PushState(state js.Value?, title, url string, replace bool)   // engine owns the session history
    PostTask(source string, fn func()) // goroutine-safe: queue a task on the event loop
    RequestRender()                    // something changed visually; engine schedules a frame
    ImageFor(n *dom.Node) image.Image  // decoded image of an <img> (drawImage/createPattern); nil if not loaded
    Viewport() (w, h float64); Scroll() (x, y float64); ScrollTo(x, y float64)
    Storage(session bool) Storage      // per-origin key/value store
    Dialog(kind, msg, def string) (string, bool)   // alert/confirm/prompt (headless: auto-answer)
    Console(level string, args string) // printed by the engine (stdout or devtools pane)
    Now() time.Time                    // for timers/performance (virtualizable in tests)
}
type Window struct{...}
func NewWindow(h Host, opts Options) *Window       // fresh js.Runtime whose global object is window; Options{TimeLimit, MemoryLimit, UserAgent}
func (w *Window) Runtime() *js.Runtime
func (w *Window) ExecuteScript(el *dom.Node, src, url string)   // classic script: currentScript, error -> window.onerror + console
func (w *Window) ExecuteModule(el *dom.Node, src, url string)
func (w *Window) DispatchEvent(target *dom.Node, ev *dom.Event) bool   // target nil = window; invokes JS listeners & on* handler attributes/properties
func (w *Window) NextTimerDeadline() (time.Time, bool); RunDueTimers(now time.Time)
func (w *Window) HasAnimationFrameCallbacks() bool; RunAnimationFrameCallbacks(ts float64)
func (w *Window) PerformMicrotaskCheckpoint()       // promise jobs + MutationObserver delivery
func (w *Window) CanvasBitmap(n *dom.Node) *image.RGBA                // for resource.Provider.Canvas
func (w *Window) FireLifecycle(name string)         // DOMContentLoaded, load, pageshow, beforeunload, unload, visibilitychange
func (w *Window) Close()
```

### engine (package `browser/engine`)
```go
type Page struct{...}
func NewPage(cfg Config) *Page    // Config{Viewport, DPR, Loader, Fonts, ScriptingEnabled, OnFrame func(img *image.RGBA, dirty image.Rectangle), OnTitle, OnURL, OnCursor, OnStatus}
func (p *Page) Navigate(url string)
func (p *Page) Back(); Forward(); Reload(); Stop()
func (p *Page) SendInput(ev platform.Event)        // goroutine-safe; mouse/key/wheel/resize -> DOM events + default actions
func (p *Page) Screenshot(ctx) (*image.RGBA, error) // waits for load + idle (headless mode)
func (p *Page) Close()
```
Default actions handled by the engine: link navigation, focus, text editing
in input/textarea, checkbox/radio toggling, select popups (simple), button
and form submission (GET + urlencoded POST), wheel/keyboard scrolling,
:hover/:active/:focus state, cursor feedback, find-in-page optional.
Image decode limits for web content: 24 MP per image.
