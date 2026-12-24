// Package style glues the DOM to the CSS engine: it adapts dom nodes to
// css.Element, installs the querySelector hook, collects the document's
// author style sheets and computes (and caches) ComputedStyle per node.
//
// Consumers: layout (box generation), svg (presentation styles), webapi
// (getComputedStyle, querySelector, element.style).
package style

import (
	"strings"

	"browser/css"
	"browser/dom"
)

// el wraps a dom adapter so it satisfies css.Element. One pointer: converting
// to the interface does not allocate, and it is comparable.
type el struct{ a *dom.ElementAdapter }

// Element returns n as a css.Element, or nil when n is not an element.
func Element(n *dom.Node) css.Element {
	a := n.Adapter()
	if a == nil {
		return nil
	}
	return el{a}
}

// Node returns the dom node behind a css.Element created by this package.
func Node(e css.Element) *dom.Node {
	if w, ok := e.(el); ok {
		return w.a.Node()
	}
	return nil
}

func wrap(a *dom.ElementAdapter) css.Element {
	if a == nil {
		return nil
	}
	return el{a}
}

func (e el) LocalName() string                  { return e.a.LocalName() }
func (e el) Namespace() string                  { return e.a.Namespace() }
func (e el) ID() string                         { return e.a.ID() }
func (e el) HasClass(name string) bool          { return e.a.HasClass(name) }
func (e el) Classes() []string                  { return e.a.Node().ClassList() }
func (e el) Attr(name string) (string, bool)    { return e.a.Attr(name) }
func (e el) AttrNS(ns, l string) (string, bool) { return e.a.AttrNS(ns, l) }

// EachAttrName implements css.AttrNamesElement (attribute rule buckets).
func (e el) EachAttrName(fn func(name string)) {
	for _, a := range e.a.Node().Attrs {
		fn(a.Name)
		if a.Prefix != "" {
			fn(a.Prefix + ":" + a.Name) // [xlink\:href] tests the qualified name
		}
	}
}
func (e el) Parent() css.Element             { return wrap(e.a.Parent()) }
func (e el) PrevElementSibling() css.Element { return wrap(e.a.PrevElementSibling()) }
func (e el) NextElementSibling() css.Element { return wrap(e.a.NextElementSibling()) }
func (e el) FirstElementChild() css.Element  { return wrap(e.a.FirstElementChild()) }
func (e el) LastElementChild() css.Element   { return wrap(e.a.LastElementChild()) }
func (e el) IsRoot() bool                    { return e.a.IsRoot() }
func (e el) IsEmpty() bool                   { return e.a.IsEmpty() }
func (e el) State(s css.ElementState) bool {
	if s >= 0 && int(s) < len(domStates) {
		if d := domStates[s]; d != 0 {
			return e.a.State(d)
		}
	}
	return e.a.StateByName(s.String())
}

// domStates maps css element states to dom's (0: none; State then falls
// back to the name lookup), so that matching does not look states up by
// name.
var domStates = func() (t [64]dom.ElementState) {
	for i := range t {
		if name := css.ElementState(i).String(); name != "" {
			if d, ok := dom.StateByName(name); ok {
				t[i] = d
			}
		}
	}
	return t
}()

func (e el) Lang() string { return e.a.Lang() }
func (e el) IsHTML() bool { return e.a.IsHTML() }

// InstallSelectorHook wires dom's querySelector family to the css selector
// engine. Safe to call more than once.
func InstallSelectorHook() {
	dom.CompileSelector = func(sel string, scope *dom.Node) (dom.Selector, error) {
		list, err := css.ParseSelector(sel)
		if err != nil {
			return nil, &dom.DOMException{Name: "SyntaxError", Message: "'" + sel + "' is not a valid selector"}
		}
		ctx := &css.MatchContext{Scope: Element(scope), ScopeHost: selectorScopeHost(scope)}
		if scope != nil && scope.OwnerDocument != nil {
			ctx.Quirks = scope.OwnerDocument.Mode == dom.Quirks
			ctx.Interrupt = scope.OwnerDocument.Interrupted
		}
		return dom.SelectorFunc(func(n *dom.Node) bool {
			e := Element(n)
			return e != nil && list.MatchesContext(e, ctx)
		}), nil
	}
	dom.ParseSelectorHook = parseQuerySelector // query.go
}

func init() { InstallSelectorHook() }

// Resolver computes and caches styles for one document. Author sheets come
// from <style> elements (parsed here) and <link rel=stylesheet> sheets that
// the engine fetches and hands over with SetLinkedSheet. Not goroutine-safe.
type Resolver struct {
	Doc    *dom.Document
	Engine *css.Engine

	sheetsGen uint64 // bumped by sheetsChanged (query.go SheetsGeneration)

	// Override, if set, post-processes every computed element style before
	// it is cached and before descendants inherit from it. It returns cs
	// itself or a modified copy and must not mutate cs. anim.Timeline.Apply
	// implements it (CSS animations and transitions).
	Override func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle

	// StyleOpen, if set, reports whether a <style> element is still open
	// in the HTML parser. Its text is neither read nor parsed until the
	// parser pops it (HTML "update a style block"; Chromium processes a
	// parser-created <style> when its children are parsed): a sheet
	// streamed in many chunks used to be parsed again for every chunk.
	// The owner calls StyleBlocksUpdated once such an element is closed.
	StyleOpen func(n *dom.Node) bool

	// StyleBlocked, if set, reports whether the text of a <style> element
	// must not apply (the engine's Content Security Policy style-src
	// check); the element then contributes an empty sheet. StyleAttrBlocked
	// likewise for a style attribute value (style-src-attr): the element
	// gets no inline declarations from it. Both are asked when the sheet
	// or declarations are (re)built, i.e. when the text or value changes.
	StyleBlocked     func(n *dom.Node, text string) bool
	StyleAttrBlocked func(n *dom.Node, value string) bool

	// ForcedDark enables the forced dark reading mode (dark.go): a
	// post-cascade pass that remaps text, background, border, outline,
	// shadow and SVG fill/stroke colours by brightness, keeping hue and
	// alpha and never touching images. Order: cascade, then Override
	// (animations), then the dark remap, then caching/inheritance. Pages
	// that support a dark scheme themselves are left alone. Call
	// InvalidateStyles (or Invalidate) after changing it.
	ForcedDark bool

	// ForcedColors enables forced colors mode (forced.go): a
	// post-cascade pass replacing author colors with ForcedPalette (nil:
	// css.DefaultForcedPalette) for elements whose forced-color-adjust
	// is auto. It takes precedence over ForcedDark. Call
	// InvalidateStyles (or Invalidate) after changing either.
	ForcedColors  bool
	ForcedPalette *css.ForcedPalette
	forcedRoot    *css.ComputedStyle // root style with a synthesized Canvas background (forced.go)

	tryCache map[tryKey]tryEntry // position-try styles (anchor.go)
	dropped  styleInputs         // the style inputs when every style was last dropped (SetMedia)

	formMoves []*dom.Node // form controls in the subtrees of a child list record (formstate.go)

	version  uint64 // doc.Version the cache corresponds to
	bloomVer uint64 // doc.Version of the engine's ancestor filter cache

	// incremental invalidation (invalidate.go)
	incr        bool        // NoteMutation receives the document's records
	clean       bool        // every Version bump since the last sync was handled by a record
	unrec       uint64      // Doc.UnrecordedVersion() at the last full flush
	sheetsDirty bool        // a record touched a style sheet node
	feat        selFeatures // selector features of the sheets in effect
	fs          featSets    // invalidation sets of the sheets in effect (one per sheet)
	featCache   map[*css.Stylesheet]*sheetFeat
	oldFeat     map[*css.Stylesheet]*sheetFeat // previous featCache during a collection
	restyle     map[*dom.Node]bool             // cached elements to recompute (value: pseudo-element styles may change too)
	ruleInval   []ruleInval                    // subjects of inserted/removed rules to restyle at the next sync (rulechange.go)
	sheetDiff   sheetDiffState                 // sheet sets of the last collection (rulechange.go)

	// change tracking for the owner (Settle, PaintChanges)
	layoutGen  uint64
	paintGen   uint64
	paintNodes []*dom.Node

	cache  map[*dom.Node]*css.ComputedStyle
	pseudo map[*dom.Node]*pseudoSet
	// prev holds dropped styles (dropTree, full flushes) until their
	// elements are computed again: a new style equal to the dropped one
	// (css.DiffStyles) is replaced by the old pointer, so layout, which
	// keys subtree reuse on style pointers, keeps the subtree. Entries
	// live through at most two syncs (rotatePrev), so removed nodes are
	// not kept alive for long.
	prev    [2]map[*dom.Node]*css.ComputedStyle
	prevVer uint64 // Doc.Version at the last rotatePrev
	inline  map[string][]css.Declaration
	// inlineMemo is this document's css.DeclMemo: element.style blocks
	// of the document serialize into it (InlineMemo) and inlineDecls
	// reparses from it. Never shared with another document.
	inlineMemo *css.DeclMemo

	// hasEval flags the elements at which a :has() was evaluated since
	// the cache was last emptied (invalidate.go noteHasEval)
	hasEval map[*dom.Node]hasMark

	linked        map[*dom.Node]*css.Stylesheet // <link> element -> parsed sheet
	styleCache    map[*dom.Node]styleSheetEntry
	sheetsVersion uint64
	extra         []*css.Stylesheet // e.g. adopted / injected sheets
	metaScheme    struct {          // <meta name=color-scheme> sheet (metascheme.go)
		value string
		sheet *css.Stylesheet
	}

	// sheetNodeList caches StyleSheetNodes(Doc) (SheetNodes): valid
	// while every mutation since it was built reached NoteMutation and
	// none touched a sheet node (sheetNodesGen counts those, and every
	// full flush).
	sheetNodeList  []*dom.Node
	sheetNodesOK   bool
	sheetNodesGen  uint64
	sheetNodesAt   uint64 // sheetNodesGen of sheetNodeList
	sheetNodesUnre uint64 // Doc.UnrecordedVersion() of sheetNodeList

	// document base URL, for url() in inline styles (Engine.BaseURL),
	// looked up again when Doc.Version or Doc.URL changed
	baseVer uint64
	baseDoc string

	// shadow DOM (shadow.go)
	adopted    map[*dom.Node][]*css.Stylesheet // shadow root -> adoptedStyleSheets
	shadowText map[string]*css.Stylesheet      // parsed shadow <style> sheets by media+text
	shadowOwn  map[*dom.Node]styleSheetEntry   // shadow <style> sheets CSSOM holds (unshared)

	// forced dark state (dark.go)
	authorSheets []*css.Stylesheet
	darkSkip     bool // the page supports dark itself (decided at the root)
	darkRoot     *css.ComputedStyle

	// container query sizes from the latest layout (container.go)
	containerSizes map[*dom.Node][2]float64
	containerDeps  bool // styles have depended on container queries

	// changes records what changed for incremental consumers (changes.go)
	changes changeLog
}

// pseudoSet caches the pseudo-element styles of one element, indexed by
// css.PseudoElement (a pointer-keyed map plus an array index is much
// cheaper than a struct-keyed map on the layout hot path).
type pseudoSet [css.PseudoUnsupported + 1]*css.ComputedStyle

type styleSheetEntry struct {
	text  string
	media string // the element's media attribute ("" when absent or blank)
	sheet *css.Stylesheet
}

// NewResolver creates a resolver for doc with the default HTML UA sheet.
func NewResolver(doc *dom.Document) *Resolver {
	eng := css.NewEngine(css.DefaultUAStylesheet())
	r := &Resolver{
		Doc:        doc,
		Engine:     eng,
		linked:     map[*dom.Node]*css.Stylesheet{},
		styleCache: map[*dom.Node]styleSheetEntry{},
		inline:     map[string][]css.Declaration{},
		inlineMemo: css.NewDeclMemo(),
	}
	eng.Containers = (*containerHost)(r)
	eng.Interrupt = func() bool { return r.Doc.Interrupted() }
	eng.OnHas = r.noteHasEval
	hc := &hintCache{m: map[string][]css.Declaration{}}
	eng.PresentationalHints = func(e css.Element) []css.Declaration {
		return hc.parse(Hints(Node(e)))
	}
	r.Invalidate()
	return r
}

// SetMedia sets the media environment (viewport size, DPR, preferences)
// and drops every cached style, unless neither it nor the forced color
// modes changed since styles were last dropped (a layout viewport
// re-measured to the same size, a restored back/forward cache entry).
func (r *Resolver) SetMedia(m css.MediaEnv) {
	if m.DPR <= 0 {
		m.DPR = 1 // as css.Engine.SetMedia
	}
	if r.dropped.ok && m == r.Engine.Media() && r.dropped == r.styleInputs(m) {
		return
	}
	r.Engine.SetMedia(m)
	r.Invalidate()
}

// styleInputs are the inputs of every cached style that the owner sets
// through SetMedia and the forced color fields.
type styleInputs struct {
	ok           bool
	env          css.MediaEnv
	dark, colors bool
	pal          css.ForcedPalette
	palSet       bool
}

func (r *Resolver) styleInputs(env css.MediaEnv) styleInputs {
	in := styleInputs{ok: true, env: env, dark: r.ForcedDark, colors: r.ForcedColors}
	if r.ForcedPalette != nil {
		in.pal, in.palSet = *r.ForcedPalette, true
	}
	return in
}

// SetLinkedSheet records the parsed sheet for a <link rel=stylesheet>
// element (nil removes it).
func (r *Resolver) SetLinkedSheet(link *dom.Node, s *css.Stylesheet) {
	old := r.linked[link]
	if s == nil {
		delete(r.linked, link)
	} else {
		r.linked[link] = s
	}
	if old != nil && old == s {
		r.recordChangedSheet(s) // its media changed in place
	}
	r.sheetsChanged()
}

// sheetsChanged notes a change of the sheet set made outside the
// document's records: the next sync re-collects the sheets and restyles
// what the added and removed sheets can affect (rulechange.go), or drops
// every style when the cache is not tracked incrementally.
//
// The engine's rule index is not dropped here: the collection hands it
// the new sheet list (css.Engine.SetSheets keeps the index for the same
// sheets and extends it for sheets appended at the end); a sheet changed
// in place drops it (recordChangedSheet, CSSOM edits).
func (r *Resolver) sheetsChanged() {
	r.sheetsDirty = true
	r.sheetNodesGen++
	r.sheetsGen++ // query.go SheetsGeneration
}

// StyleBlocksUpdated notes that <style> elements StyleOpen reported as
// open were closed by the parser: the next sync re-collects the sheets.
func (r *Resolver) StyleBlocksUpdated() {
	r.sheetsChanged()
}

// bumpVersion bumps Doc.Version for a change the resolver accounts for
// itself (so the owner re-renders without a full style flush).
func (r *Resolver) bumpVersion() {
	tracked := r.Doc.UnrecordedVersion() == r.unrec
	r.Doc.BumpVersion()
	if tracked {
		r.unrec = r.Doc.UnrecordedVersion()
	}
}

// SetExtraSheets sets additional author sheets appended after the
// document's own (constructed/adopted sheets, user-agent injected CSS).
func (r *Resolver) SetExtraSheets(s []*css.Stylesheet) {
	r.extra = s
	r.sheetsChanged()
	r.bumpVersion()
}

// InvalidateFontStyles drops the cached styles that depended on font
// metrics (ex, ch, cap, ic: css.ComputedStyle.UsesFontUnits), with their
// subtrees, and the pseudo-element styles that did, after the document's
// fonts changed (a web font arrived). The other styles stay cached: a font
// arrival on a page using ch units no longer restyles the whole document.
func (r *Resolver) InvalidateFontStyles() {
	var drop []*dom.Node
	for n, cs := range r.cache {
		if cs.UsesFontUnits() {
			drop = append(drop, n)
		}
	}
	for n, set := range r.pseudo {
		for _, cs := range set {
			if cs.UsesFontUnits() {
				delete(r.pseudo, n)
				r.noteChanged(n)
				r.layoutChanged()
				break
			}
		}
	}
	for _, n := range drop {
		r.dropSubtree(n)
	}
}

// InvalidateStyles drops the cached computed styles but keeps the parsed
// sheets and the selector index (cheap; used after animated values change).
func (r *Resolver) InvalidateStyles() {
	r.dropped = r.styleInputs(r.Engine.Media())
	r.keepPrev()
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.hasEval = nil
	r.restyle = nil
	r.ruleInval = nil
	r.layoutChanged()
	r.noteAllChanged()
}

// Invalidate drops all cached computed styles.
func (r *Resolver) Invalidate() {
	r.dropped = r.styleInputs(r.Engine.Media())
	r.keepPrev()
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.hasEval = nil
	r.restyle = nil
	r.ruleInval = nil
	r.layoutChanged()
	r.noteAllChanged()
	r.version = r.Doc.Version
	r.Engine.Invalidate()
}

// sync re-collects sheets and drops caches when the document changed.
// Changes reported through NoteMutation were already applied to the
// cache (invalidate.go); anything else drops every cached style.
func (r *Resolver) sync() {
	v := r.Doc.Version
	if v != r.baseVer || r.Doc.URL != r.baseDoc {
		r.baseVer, r.baseDoc = v, r.Doc.URL
		if b := baseURL(r.Doc); b != r.Engine.BaseURL {
			r.Engine.BaseURL = b
			if len(r.cache) > 0 {
				r.Invalidate() // cached inline url() values used the old base
			}
		}
	}
	if v != r.bloomVer {
		// the ancestor filters reflect ids and classes of the old tree
		r.Engine.ResetAncestorCache()
		r.bloomVer = v
	}
	if v == r.version && r.sheetsVersion == v && r.sheetsVersion != 0 && !r.sheetsDirty && len(r.restyle) == 0 {
		return
	}
	if v != r.prevVer {
		r.rotatePrev()
		r.prevVer = v
	}
	tracked := r.incr && r.clean && r.unrec == r.Doc.UnrecordedVersion()
	if tracked && r.sheetsVersion != 0 && (!r.sheetsDirty || r.collectIncremental()) {
		// the records (and rule changes, rulechange.go) kept the cache
		// up to date, but for the elements queued for restyling
		r.applyRuleInval()
		if r.clean {
			r.version = v
			if len(r.restyle) > 0 {
				r.flushRestyle()
			}
			return
		}
	}
	if r.sheetsVersion != v || r.sheetsVersion == 0 || r.sheetsDirty {
		r.collectSheets()
		r.sheetsVersion = v
	}
	r.sheetDiff.changed, r.sheetDiff.tooMany = nil, false
	r.keepPrev()
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.hasEval = nil
	r.restyle = nil
	r.ruleInval = nil
	r.layoutChanged()
	r.noteAllChanged()
	r.version = v
	r.clean, r.unrec, r.sheetsDirty = true, r.Doc.UnrecordedVersion(), false
	r.sheetNodesGen++ // records may have been dropped while !clean
}

// SheetNodes returns StyleSheetNodes(r.Doc), cached across mutations
// that cannot change it (the records say no sheet node was inserted,
// removed or changed). The slice must not be modified.
func (r *Resolver) SheetNodes() []*dom.Node {
	r.sync()
	if r.sheetNodesOK && r.incr && r.clean && r.sheetNodesAt == r.sheetNodesGen &&
		r.sheetNodesUnre == r.Doc.UnrecordedVersion() {
		return r.sheetNodeList
	}
	nodes := StyleSheetNodes(r.Doc)
	r.sheetNodeList, r.sheetNodesOK = nodes, r.incr && r.clean
	r.sheetNodesAt, r.sheetNodesUnre = r.sheetNodesGen, r.Doc.UnrecordedVersion()
	return nodes
}

// SheetsKey returns a value that stays the same while SheetNodes and
// Sheets return the same lists (and the sheets' URLs keep their base),
// so callers can cache what they derive from them; 0 means unknown
// (derive again).
func (r *Resolver) SheetsKey() uint64 {
	r.SheetNodes()
	if !r.sheetNodesOK {
		return 0
	}
	return r.sheetNodesGen
}

// StyleSheetNodes returns <style> and <link rel=stylesheet> elements in
// tree order (the engine uses it to know which links to fetch).
func StyleSheetNodes(doc *dom.Document) []*dom.Node {
	var out []*dom.Node
	doc.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if n.Namespace == dom.NamespaceHTML || n.Namespace == dom.NamespaceSVG {
			switch n.LocalName {
			case "style":
				out = append(out, n)
				return false
			case "link":
				if n.Namespace == dom.NamespaceHTML && IsStylesheetLink(n) {
					out = append(out, n)
				}
			case "template":
				return false
			}
		}
		return true
	})
	return out
}

// IsStylesheetLink reports whether n is <link rel=stylesheet> (not alternate).
func IsStylesheetLink(n *dom.Node) bool {
	rel, _ := n.GetAttribute("rel")
	hasSS, alt := false, false
	for _, t := range strings.Fields(strings.ToLower(rel)) {
		switch t {
		case "stylesheet":
			hasSS = true
		case "alternate":
			alt = true
		}
	}
	return hasSS && !alt
}

func (r *Resolver) collectSheets() {
	var sheets []*css.Stylesheet
	seen := map[*dom.Node]bool{}
	for _, n := range StyleSheetNodes(r.Doc) {
		if n.LocalName == "link" {
			if s := r.linked[n]; s != nil && mediaAttrOK(n) {
				sheets = append(sheets, s)
			}
			continue
		}
		if !styleTypeCSS(n) {
			continue // its cached sheet (if any) is dropped below
		}
		if r.StyleOpen != nil && r.StyleOpen(n) {
			// still being parsed: keep what it had (normally nothing)
			if ent, ok := r.styleCache[n]; ok {
				seen[n] = true
				sheets = append(sheets, ent.sheet)
			}
			continue
		}
		seen[n] = true
		text := n.TextContent()
		media, _ := n.GetAttribute("media")
		if strings.TrimSpace(media) == "" {
			media = ""
		}
		ent, ok := r.styleCache[n]
		if !ok || ent.text != text {
			parsed := text
			if r.StyleBlocked != nil && r.StyleBlocked(n, text) {
				parsed = "" // Content Security Policy: an empty sheet
			}
			ent = styleSheetEntry{text: text, media: media, sheet: css.ParseStylesheet(parsed, baseURL(r.Doc), css.OriginAuthor)}
			if media != "" {
				ent.sheet.Media = css.ParseMediaQueryList(media)
			}
			r.styleCache[n] = ent
		} else if ent.media != media {
			// script changed the media attribute: update the media of the
			// same sheet (keeps its identity and CSSOM edits)
			ent.media = media
			ent.sheet.Media = nil
			if media != "" {
				ent.sheet.Media = css.ParseMediaQueryList(media)
			}
			r.styleCache[n] = ent
			r.recordChangedSheet(ent.sheet)
		}
		sheets = append(sheets, ent.sheet)
	}
	for n := range r.styleCache {
		if !seen[n] {
			delete(r.styleCache, n)
		}
	}
	sheets = append(sheets, r.extra...)
	if ms := r.metaSchemeSheet(); ms != nil {
		sheets = append([]*css.Stylesheet{ms}, sheets...)
	}
	r.authorSheets = sheets
	r.sheetDiff.doc = sheets
	r.sheetDiff.scopes = nil
	r.sheetDiff.quirks = r.Doc.Mode == dom.Quirks
	r.sheetDiff.valid = true
	r.Engine.SetSheets(sheets)
	r.Engine.SetQuirks(r.Doc.Mode == dom.Quirks)
	r.beginFeatures()
	for _, s := range sheets {
		r.addSheetFeatures(s)
	}
	r.collectScopeSheets()
	r.endFeatures()
}

// media on <link> is carried by the sheet itself (the engine sets Stylesheet.Media).
func mediaAttrOK(n *dom.Node) bool { return true }

func baseURL(d *dom.Document) string {
	if u := d.BaseURL(); u != nil {
		return u.String()
	}
	return ""
}

// AuthorSheetsGen returns the document's author sheets in effect (as
// Sheets does, but without walking the document) and a generation
// (css.Engine.IndexGeneration) that changes whenever the sheets, their
// rules or the media environment may have changed. The slice must not be
// modified.
func (r *Resolver) AuthorSheetsGen() ([]*css.Stylesheet, uint64) {
	r.sync()
	return r.authorSheets, r.Engine.IndexGeneration()
}

// styleTypeCSS reports whether a <style> element's type attribute makes
// it a CSS style sheet (absent, empty or text/css).
func styleTypeCSS(n *dom.Node) bool {
	t, ok := n.GetAttribute("type")
	return !ok || t == "" || strings.EqualFold(strings.TrimSpace(t), "text/css")
}

// Sheets returns the author sheets currently in effect.
func (r *Resolver) Sheets() []*css.Stylesheet {
	var out []*css.Stylesheet
	for _, o := range r.SheetOwners() {
		out = append(out, o.Sheet)
	}
	return append(out, r.extra...)
}

// SheetOwner is a document style sheet with the element it belongs to.
// Inline is true when Sheet was parsed from Node's own text (a <style>
// element), false when it is a fetched <link> sheet.
type SheetOwner struct {
	Sheet  *css.Stylesheet
	Node   *dom.Node
	Inline bool
}

// SheetOwners returns the document's own style sheets (those of
// SheetNodes; not the extra sheets) in tree order, each paired with its
// owner element from the same map entry the sheet comes from. CSSOM code
// must take owners from here, never by matching positions of separately
// derived lists: a mispairing would hand a fetched sheet out as inline.
func (r *Resolver) SheetOwners() []SheetOwner {
	var out []SheetOwner
	for _, n := range r.SheetNodes() {
		if n.LocalName == "link" {
			if s := r.linked[n]; s != nil {
				out = append(out, SheetOwner{Sheet: s, Node: n})
			}
		} else if e, ok := r.styleCache[n]; ok && styleTypeCSS(n) {
			out = append(out, SheetOwner{Sheet: e.sheet, Node: n, Inline: true})
		}
	}
	return out
}

// InlineSheet reports whether s is the sheet parsed from the text of the
// <style> element n in this resolver's document.
func (r *Resolver) InlineSheet(s *css.Stylesheet, n *dom.Node) bool {
	if s == nil || n == nil {
		return false
	}
	if e, ok := r.styleCache[n]; ok && e.sheet == s {
		return true
	}
	e, ok := r.shadowOwn[n]
	return ok && e.sheet == s
}

func (r *Resolver) inlineDecls(n *dom.Node) []css.Declaration {
	if n.Namespace != dom.NamespaceHTML && n.Namespace != dom.NamespaceSVG && n.Namespace != dom.NamespaceMathML {
		return nil
	}
	s, ok := n.GetAttribute("style")
	if !ok || s == "" {
		return nil
	}
	if r.StyleAttrBlocked != nil && r.StyleAttrBlocked(n, s) {
		return nil // Content Security Policy style-src-attr
	}
	if d, ok := r.inline[s]; ok {
		return d
	}
	if len(r.inline) > 4096 {
		r.inline = map[string][]css.Declaration{}
	}
	d := css.ParseDeclarationsMemo(s, r.inlineMemo)
	r.inline[s] = d
	return d
}

// InlineMemo returns the memo that this document's inline style
// declaration blocks (element.style) must use as DeclarationBlock.Memo so
// that their serialized cssText restyles with the values as set.
func (r *Resolver) InlineMemo() *css.DeclMemo {
	if r == nil {
		return nil
	}
	return r.inlineMemo
}

// Style returns the computed style of n. For text and other non-element
// nodes it returns the parent element's style. Returns nil for nodes not in
// a document tree with an element ancestor.
func (r *Resolver) Style(n *dom.Node) *css.ComputedStyle {
	r.sync()
	return r.style(n, 0)
}

func (r *Resolver) style(n *dom.Node, _ int) *css.ComputedStyle {
	if n == nil {
		return nil
	}
	if n.Type != dom.ElementNode {
		n = n.StyleParent() // flat tree: a slotted text node inherits from its slot
		if n == nil {
			return nil
		}
	}
	if cs, ok := r.cache[n]; ok {
		return cs
	}
	// Walk up to the nearest cached ancestor (iteratively: DOMs built by
	// script can be arbitrarily deep), then compute top-down. Inheritance
	// follows the flat tree (StyleParent: assigned slot, shadow host).
	chain := []*dom.Node{n}
	var parent *css.ComputedStyle
	for p := n.StyleParent(); p != nil; p = p.StyleParent() {
		if cs, ok := r.cache[p]; ok {
			parent = cs
			break
		}
		chain = append(chain, p)
	}
	// The chain can be as deep as the tree: answer each element's tree
	// scope query from its parent's (dom.SetScopeHint), and stop early when
	// the script that asked for the style was interrupted.
	if len(chain) > 1 {
		r.Doc.SetScopeHint(chain[len(chain)-1])
		defer r.Doc.ClearScopeHint()
	}
	poll := dom.NewPoller(r.Doc)
	for i := len(chain) - 1; i >= 0; i-- {
		e := chain[i]
		if poll.TickN(64) {
			// abandoned: the ancestors computed so far stay cached and
			// valid; n gets a placeholder that is not cached
			if parent == nil {
				return css.InitialStyle()
			}
			return parent
		}
		cs := r.computeReuse(e, parent)
		r.cache[e] = cs
		parent = cs
	}
	return parent
}

// keepPrev records every cached style as dropped (see prev), before a
// full flush empties the cache. Elements no longer in the document (a
// change no mutation record described removed them) are left out, so
// that the kept map does not keep detached subtrees alive.
func (r *Resolver) keepPrev() {
	if len(r.cache) == 0 {
		return
	}
	r.pruneDetached(r.cache)
	// styles dropped since the last rotatePrev stay as young as the
	// cached ones (merged, the smaller map into the larger; a cached
	// style is newer than a dropped one of the same element)
	if len(r.prev[0]) > len(r.cache) {
		for n, cs := range r.cache {
			r.prev[0][n] = cs
		}
		return
	}
	for n, cs := range r.prev[0] {
		if _, ok := r.cache[n]; !ok {
			r.cache[n] = cs
		}
	}
	r.prev[0] = r.cache
}

// rotatePrev ages the dropped styles at the first sync after a document
// change: those dropped before the previous such sync are forgotten, and
// those of elements removed since are dropped now.
func (r *Resolver) rotatePrev() {
	if len(r.prev[0]) == 0 && len(r.prev[1]) == 0 {
		return
	}
	r.pruneDetached(r.prev[0])
	r.prev[1], r.prev[0] = r.prev[0], nil
}

// pruneDetached deletes the entries of elements that are not in the
// document from m.
func (r *Resolver) pruneDetached(m map[*dom.Node]*css.ComputedStyle) {
	for n := range m {
		if n.OwnerDocument != r.Doc || !n.IsConnected() {
			delete(m, n)
		}
	}
}

// notePrev records the dropped style of element x (see prev).
func (r *Resolver) notePrev(x *dom.Node, cs *css.ComputedStyle) {
	if r.prev[0] == nil {
		r.prev[0] = map[*dom.Node]*css.ComputedStyle{}
	}
	r.prev[0][x] = cs
}

// computeReuse computes the style of element e from its parent's style
// and returns its dropped style (prev) in place of the new one when the
// two are equal (css.DiffStyles), with the new style's dependencies
// merged in (KeepDeps), as flushRestyle keeps the style of a restyled
// element. The dropped style is reused without computing a new one when
// the matched-properties cache says nothing it depends on changed
// (css.Engine.ComputeReusing).
func (r *Resolver) computeReuse(e *dom.Node, parent *css.ComputedStyle) *css.ComputedStyle {
	var old *css.ComputedStyle
	for i := range r.prev {
		if o, ok := r.prev[i][e]; ok {
			delete(r.prev[i], e)
			if old == nil {
				old = o
			}
		}
	}
	cs := r.computeOne(e, parent, old)
	if old == nil || old == cs || cs == nil || css.DiffStyles(old, cs) != 0 {
		return cs
	}
	old.KeepDeps(cs)
	return old
}

// computeOne computes the style of element e from its parent's style.
// old, if not nil, is e's previous style: it is returned (before the
// Override hook) when the matched-properties cache can reuse it.
func (r *Resolver) computeOne(e *dom.Node, parent, old *css.ComputedStyle) *css.ComputedStyle {
	if r.postPass() {
		old = nil // (the post pass decides per element at the root; keep it simple)
	}
	cs := r.Engine.ComputeReusing(Element(e), r.inlineDecls(e), parent, old)
	if r.Override != nil {
		if o := r.Override(e, cs); o != nil {
			cs = o
		}
	}
	if r.ForcedColors {
		cs = r.applyForced(e, cs, parent)
	} else if r.ForcedDark {
		cs = r.applyDark(e, cs)
	}
	return cs
}

// PseudoStyle returns the style of a pseudo-element of n (::before, ::after,
// ::marker, ::first-line, ::first-letter, ::placeholder, ::selection), or nil
// when no rules target it (for ::before/::after also when content is none).
func (r *Resolver) PseudoStyle(n *dom.Node, p css.PseudoElement) *css.ComputedStyle {
	r.sync()
	if n == nil || n.Type != dom.ElementNode {
		return nil
	}
	if p != css.PseudoMarker && !r.Engine.HasPseudoRules(p) {
		return nil
	}
	if p > css.PseudoUnsupported {
		return nil
	}
	set := r.pseudo[n]
	if set != nil && set[p] != nil && set[p] != noPseudoBox {
		if set[p] == noPseudo {
			return nil
		}
		return set[p]
	}
	base := r.style(n, 0)
	cs := r.Engine.Compute(Element(n), nil, base, p)
	if r.ForcedColors && cs != nil && cs.ForcedColorAdjust == css.ForcedColorAdjustAuto {
		kind := forcePlain
		if p == css.PseudoPlaceholder {
			kind = forceDisabled // placeholder text: GrayText
		}
		cs = forceColors(cs, base, kind, false, r.forcedPalette(), p)
	} else if r.ForcedDark && cs != nil && !r.darkSkip {
		cs = darken(cs)
	}
	if set == nil {
		set = &pseudoSet{}
		r.pseudo[n] = set
	}
	if cs == nil {
		set[p] = noPseudo
		return nil
	}
	set[p] = cs
	return cs
}

// noPseudo marks a pseudoSet slot whose pseudo-element has no style (no
// rule targets it, or content computes to none), so PseudoBox and
// PseudoStyle do not match again until the entry is dropped (it is
// dropped with the element's other pseudo styles). It is an initial
// style, so readers of the set that only test style properties
// (usesAttr, animations) see nothing.
var noPseudo = css.InitialStyle()

// noPseudoBox marks a ::before/::after slot that no rule targets:
// PseudoBox answers nil, PseudoStyle computes (and replaces it).
var noPseudoBox = css.InitialStyle()

// PseudoBox is PseudoStyle for rendering: for every pseudo-element but
// ::marker it returns nil without computing a style when no rule targets
// that pseudo-element of n (::before/::after: the computed content would
// be none, as it is too when none of the matched rules declares content;
// ::first-letter, ::first-line, ::selection: nothing applies).
// The answer is cached with the pseudo styles. Use PseudoStyle where a
// style is needed regardless (getComputedStyle). Matching is cheap;
// computing the style is what costs (on a 5k-element page about 40% of
// style resolution goes into ::before/::after styles that generate no
// box).
func (r *Resolver) PseudoBox(n *dom.Node, p css.PseudoElement) *css.ComputedStyle {
	if p != css.PseudoMarker && p <= css.PseudoUnsupported {
		r.sync()
		if n == nil || n.Type != dom.ElementNode || !r.Engine.HasPseudoRules(p) {
			return nil
		}
		if set := r.pseudo[n]; set != nil && set[p] != nil {
			if set[p] == noPseudo || set[p] == noPseudoBox {
				return nil
			}
			if (p == css.PseudoBefore || p == css.PseudoAfter) && set[p].Content.Kind == css.ContentNone {
				return nil // computed by PseudoStyle: no box either way
			}
			return set[p]
		}
		var has bool
		if p == css.PseudoBefore || p == css.PseudoAfter {
			// matched rules without a content declaration: content
			// computes to none, no box (and no style to compute)
			_, has = r.Engine.PseudoContentRules(Element(n), p)
		} else {
			has = r.Engine.HasMatchingRules(Element(n), p)
		}
		if !has {
			set := r.pseudo[n]
			if set == nil {
				set = &pseudoSet{}
				r.pseudo[n] = set
			}
			set[p] = noPseudoBox
			return nil
		}
	}
	return r.PseudoStyle(n, p)
}
