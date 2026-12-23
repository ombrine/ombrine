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
func (e el) Parent() css.Element                { return wrap(e.a.Parent()) }
func (e el) PrevElementSibling() css.Element    { return wrap(e.a.PrevElementSibling()) }
func (e el) NextElementSibling() css.Element    { return wrap(e.a.NextElementSibling()) }
func (e el) FirstElementChild() css.Element     { return wrap(e.a.FirstElementChild()) }
func (e el) LastElementChild() css.Element      { return wrap(e.a.LastElementChild()) }
func (e el) IsRoot() bool                       { return e.a.IsRoot() }
func (e el) IsEmpty() bool                      { return e.a.IsEmpty() }
func (e el) State(s css.ElementState) bool      { return e.a.StateByName(s.String()) }
func (e el) Lang() string                       { return e.a.Lang() }
func (e el) IsHTML() bool                       { return e.a.IsHTML() }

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
}

func init() { InstallSelectorHook() }

// Resolver computes and caches styles for one document. Author sheets come
// from <style> elements (parsed here) and <link rel=stylesheet> sheets that
// the engine fetches and hands over with SetLinkedSheet. Not goroutine-safe.
type Resolver struct {
	Doc    *dom.Document
	Engine *css.Engine

	// Override, if set, post-processes every computed element style before
	// it is cached and before descendants inherit from it. It returns cs
	// itself or a modified copy and must not mutate cs. anim.Timeline.Apply
	// implements it (CSS animations and transitions).
	Override func(n *dom.Node, cs *css.ComputedStyle) *css.ComputedStyle

	// ForcedDark enables the forced dark reading mode (dark.go): a
	// post-cascade pass that remaps text, background, border, outline,
	// shadow and SVG fill/stroke colours by brightness, keeping hue and
	// alpha and never touching images. Order: cascade, then Override
	// (animations), then the dark remap, then caching/inheritance. Pages
	// that support a dark scheme themselves are left alone. Call
	// InvalidateStyles (or Invalidate) after changing it.
	ForcedDark bool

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

	// change tracking for the owner (Settle, PaintChanges)
	layoutGen  uint64
	paintGen   uint64
	paintNodes []*dom.Node

	cache  map[*dom.Node]*css.ComputedStyle
	pseudo map[*dom.Node]*pseudoSet
	inline map[string][]css.Declaration

	linked        map[*dom.Node]*css.Stylesheet // <link> element -> parsed sheet
	styleCache    map[*dom.Node]styleSheetEntry
	sheetsVersion uint64
	extra         []*css.Stylesheet // e.g. adopted / injected sheets

	// shadow DOM (shadow.go)
	adopted    map[*dom.Node][]*css.Stylesheet // shadow root -> adoptedStyleSheets
	shadowText map[string]*css.Stylesheet      // parsed shadow <style> sheets by media+text

	// forced dark state (dark.go)
	authorSheets []*css.Stylesheet
	sheetDark    bool   // authorSheets have prefers-color-scheme: dark rules
	sheetDarkVer uint64 // sheetsVersion sheetDark was computed for
	darkSkip     bool   // the page supports dark itself (decided at the root)
	darkRoot     *css.ComputedStyle

	// container query sizes from the latest layout (container.go)
	containerSizes map[*dom.Node][2]float64
	containerDeps  bool // styles have depended on container queries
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
	}
	eng.Containers = (*containerHost)(r)
	eng.Interrupt = func() bool { return r.Doc.Interrupted() }
	hc := &hintCache{m: map[string][]css.Declaration{}}
	eng.PresentationalHints = func(e css.Element) []css.Declaration {
		return hc.parse(Hints(Node(e)))
	}
	r.Invalidate()
	return r
}

// SetMedia sets the media environment (viewport size, DPR, preferences).
func (r *Resolver) SetMedia(m css.MediaEnv) {
	r.Engine.SetMedia(m)
	r.Invalidate()
}

// SetLinkedSheet records the parsed sheet for a <link rel=stylesheet>
// element (nil removes it).
func (r *Resolver) SetLinkedSheet(link *dom.Node, s *css.Stylesheet) {
	if s == nil {
		delete(r.linked, link)
	} else {
		r.linked[link] = s
	}
	r.sheetsVersion = 0
	r.Invalidate()
}

// SetExtraSheets sets additional author sheets appended after the
// document's own (constructed/adopted sheets, user-agent injected CSS).
func (r *Resolver) SetExtraSheets(s []*css.Stylesheet) {
	r.extra = s
	r.sheetsVersion = 0
	r.Invalidate()
}

// InvalidateStyles drops the cached computed styles but keeps the parsed
// sheets and the selector index (cheap; used after animated values change).
func (r *Resolver) InvalidateStyles() {
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.restyle = nil
	r.layoutChanged()
}

// Invalidate drops all cached computed styles.
func (r *Resolver) Invalidate() {
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.restyle = nil
	r.layoutChanged()
	r.version = r.Doc.Version
	r.Engine.Invalidate()
}

// sync re-collects sheets and drops caches when the document changed.
// Changes reported through NoteMutation were already applied to the
// cache (invalidate.go); anything else drops every cached style.
func (r *Resolver) sync() {
	v := r.Doc.Version
	if v != r.bloomVer {
		// the ancestor filters reflect ids and classes of the old tree
		r.Engine.ResetAncestorCache()
		r.bloomVer = v
	}
	if v == r.version && r.sheetsVersion == v && r.sheetsVersion != 0 && !r.sheetsDirty {
		return
	}
	tracked := r.incr && r.clean && r.unrec == r.Doc.UnrecordedVersion() && !r.sheetsDirty
	if tracked && r.sheetsVersion != 0 {
		r.version = v // the records kept the cache up to date
		if len(r.restyle) > 0 {
			r.flushRestyle()
		}
		return
	}
	if r.sheetsVersion != v || r.sheetsVersion == 0 || r.sheetsDirty {
		r.collectSheets()
		r.sheetsVersion = v
	}
	r.cache = map[*dom.Node]*css.ComputedStyle{}
	r.pseudo = map[*dom.Node]*pseudoSet{}
	r.restyle = nil
	r.layoutChanged()
	r.version = v
	r.clean, r.unrec, r.sheetsDirty = true, r.Doc.UnrecordedVersion(), false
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
		seen[n] = true
		if n.LocalName == "link" {
			if s := r.linked[n]; s != nil && mediaAttrOK(n) {
				sheets = append(sheets, s)
			}
			continue
		}
		if t, ok := n.GetAttribute("type"); ok && t != "" && !strings.EqualFold(strings.TrimSpace(t), "text/css") {
			continue
		}
		text := n.TextContent()
		media, _ := n.GetAttribute("media")
		if strings.TrimSpace(media) == "" {
			media = ""
		}
		ent, ok := r.styleCache[n]
		if !ok || ent.text != text {
			ent = styleSheetEntry{text: text, media: media, sheet: css.ParseStylesheet(text, baseURL(r.Doc), css.OriginAuthor)}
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
		}
		sheets = append(sheets, ent.sheet)
	}
	for n := range r.styleCache {
		if !seen[n] {
			delete(r.styleCache, n)
		}
	}
	sheets = append(sheets, r.extra...)
	r.authorSheets = sheets
	r.sheetDarkVer = 0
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

// Sheets returns the author sheets currently in effect.
func (r *Resolver) Sheets() []*css.Stylesheet {
	r.sync()
	var out []*css.Stylesheet
	for _, n := range StyleSheetNodes(r.Doc) {
		if n.LocalName == "link" {
			if s := r.linked[n]; s != nil {
				out = append(out, s)
			}
		} else if e, ok := r.styleCache[n]; ok {
			out = append(out, e.sheet)
		}
	}
	return append(out, r.extra...)
}

func (r *Resolver) inlineDecls(n *dom.Node) []css.Declaration {
	if n.Namespace != dom.NamespaceHTML && n.Namespace != dom.NamespaceSVG && n.Namespace != dom.NamespaceMathML {
		return nil
	}
	s, ok := n.GetAttribute("style")
	if !ok || s == "" {
		return nil
	}
	if d, ok := r.inline[s]; ok {
		return d
	}
	if len(r.inline) > 4096 {
		r.inline = map[string][]css.Declaration{}
	}
	d := css.ParseDeclarations(s)
	r.inline[s] = d
	return d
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
		cs := r.computeOne(e, parent)
		r.cache[e] = cs
		parent = cs
	}
	return parent
}

// computeOne computes the style of element e from its parent's style.
func (r *Resolver) computeOne(e *dom.Node, parent *css.ComputedStyle) *css.ComputedStyle {
	cs := r.Engine.Compute(Element(e), r.inlineDecls(e), parent, css.PseudoNone)
	if r.Override != nil {
		if o := r.Override(e, cs); o != nil {
			cs = o
		}
	}
	if r.ForcedDark {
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
	if set != nil && set[p] != nil {
		return set[p]
	}
	base := r.style(n, 0)
	cs := r.Engine.Compute(Element(n), nil, base, p)
	if r.ForcedDark && cs != nil && !r.darkSkip {
		cs = darken(cs)
	}
	if cs == nil {
		return nil
	}
	if set == nil {
		set = &pseudoSet{}
		r.pseudo[n] = set
	}
	set[p] = cs
	return cs
}

// PseudoBox is PseudoStyle for box generation of ::before/::after: it
// returns nil without computing a style when no rule targets that
// pseudo-element of n (the computed content would be none). Use
// PseudoStyle where a style is needed regardless (getComputedStyle).
// Matching is cheap; computing the style is what costs (on a 5k-element
// page about 40% of style resolution goes into ::before/::after styles
// that generate no box).
func (r *Resolver) PseudoBox(n *dom.Node, p css.PseudoElement) *css.ComputedStyle {
	if p == css.PseudoBefore || p == css.PseudoAfter {
		r.sync()
		if n == nil || n.Type != dom.ElementNode || !r.Engine.HasPseudoRules(p) {
			return nil
		}
		if set := r.pseudo[n]; set != nil && set[p] != nil {
			return set[p]
		}
		if len(r.Engine.MatchedSelectors(Element(n), p)) == 0 {
			return nil
		}
	}
	return r.PseudoStyle(n, p)
}
