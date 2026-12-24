package svg

import (
	"strings"
	"sync"
	"weak"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Presentation attributes.
//
// Neither css nor style maps SVG presentation attributes (fill="red") into
// the cascade, so the svg package computes SVG element styles itself:
//
//	decls := presentation declarations for properties that no matching author
//	         rule declares, followed by the style="" declarations
//	cs    := resolver.Engine.Compute(el, decls, parentStyle, PseudoNone)
//
// Compute treats the passed declarations as inline (highest author
// priority). Presentation attributes must instead behave as author-level
// declarations with specificity 0 that precede every author style sheet, so
// they lose to any matching author rule. We emulate that exactly by
// dropping a presentation declaration whenever some matching author rule
// declares the same property (or a shorthand/longhand overlapping it); the
// rest can safely be passed as "inline" because nothing else at author level
// competes with them. Explicitly passing the parent style also lets <use>
// instances inherit from the <use> element instead of the DOM parent.

// presentationProps lists the SVG 2 presentation attributes that map to CSS
// properties of the same name (transform is handled separately because its
// attribute grammar differs from CSS).
var presentationProps = []string{
	"alignment-baseline", "baseline-shift", "clip-path", "clip-rule", "color",
	"color-interpolation", "color-interpolation-filters", "cursor", "direction",
	"display", "dominant-baseline", "fill", "fill-opacity", "fill-rule", "filter",
	"flood-color", "flood-opacity", "font-family", "font-size", "font-size-adjust",
	"font-stretch", "font-style", "font-variant", "font-weight", "image-rendering",
	"letter-spacing", "lighting-color", "marker-end", "marker-mid", "marker-start",
	"mask-type", "opacity", "overflow", "paint-order", "pointer-events",
	"shape-rendering", "stop-color", "stop-opacity", "stroke", "stroke-dasharray",
	"stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit",
	"stroke-opacity", "stroke-width", "text-anchor", "text-decoration",
	"text-overflow", "text-rendering", "transform-origin", "unicode-bidi",
	"vector-effect", "visibility", "white-space", "word-spacing", "writing-mode",
	"mix-blend-mode", "isolation",
	// SVG 1.1 presentation attribute; maps to the CSS mask shorthand.
	"mask",
}

var presentationSet = func() map[string]bool {
	m := map[string]bool{}
	for _, p := range presentationProps {
		m[p] = true
	}
	return m
}()

// geometryProps lists, per element, the geometry properties (SVG 2 §10)
// whose attributes are presentation attributes.
var geometryProps = map[string][]string{
	"rect":          {"x", "y", "width", "height", "rx", "ry"},
	"circle":        {"cx", "cy", "r"},
	"ellipse":       {"cx", "cy", "rx", "ry"},
	"image":         {"x", "y", "width", "height"},
	"foreignObject": {"x", "y", "width", "height"},
	"svg":           {"x", "y", "width", "height"},
}

// lengthProps get a "px" unit appended to bare numbers (SVG allows unitless
// lengths in presentation attributes, CSS does not).
var lengthProps = map[string]bool{
	"font-size": true, "letter-spacing": true, "word-spacing": true, "baseline-shift": true,
	"stroke-width": true, "stroke-dashoffset": true, "stroke-dasharray": true,
	"x": true, "y": true, "cx": true, "cy": true, "r": true, "rx": true, "ry": true,
	"width": true, "height": true, "transform-origin": true,
}

// shorthandParts lists the longhands of shorthands that overlap
// presentation attributes.
var shorthandParts = map[string][]string{
	"font": {"font-style", "font-variant", "font-variant-caps", "font-weight", "font-stretch",
		"font-size", "line-height", "font-family", "font-size-adjust", "font-kerning",
		"font-variant-numeric", "font-variant-ligatures", "font-variant-east-asian", "font-variant-position"},
	"font-variant": {"font-variant-caps", "font-variant-numeric", "font-variant-ligatures",
		"font-variant-east-asian", "font-variant-position"},
	"text-decoration": {"text-decoration-line", "text-decoration-style", "text-decoration-color", "text-decoration-thickness"},
	"overflow":        {"overflow-x", "overflow-y"},
	"white-space":     {"white-space-collapse", "text-wrap-mode"},
	"marker":          {"marker-start", "marker-mid", "marker-end"},
	"font-synthesis":  {"font-synthesis-weight", "font-synthesis-style", "font-synthesis-small-caps"},
	"mask": {"mask-image", "mask-position-x", "mask-position-y", "mask-size", "mask-repeat",
		"mask-origin", "mask-clip", "mask-composite", "mask-mode", "mask-position"},
	"-webkit-mask": {"mask-image", "mask-position-x", "mask-position-y", "mask-size", "mask-repeat",
		"mask-origin", "mask-clip", "mask-composite", "mask-mode", "mask-position"},
}

// affectedAttrs returns the presentation attribute names that an author
// declaration named d competes with.
func affectedAttrs(d string) []string {
	if v, ok := affectedCache[d]; ok {
		return v
	}
	return nil
}

var affectedCache = func() map[string][]string {
	all := append([]string{}, presentationProps...)
	all = append(all, "x", "y", "width", "height", "cx", "cy", "r", "rx", "ry")
	parts := func(n string) []string {
		if p, ok := shorthandParts[n]; ok {
			return p
		}
		return []string{n}
	}
	overlap := func(a, b string) bool {
		if a == b {
			return true
		}
		pa, pb := parts(a), parts(b)
		for _, x := range pa {
			if x == b {
				return true
			}
			for _, y := range pb {
				if x == y {
					return true
				}
			}
		}
		for _, y := range pb {
			if y == a {
				return true
			}
		}
		return false
	}
	names := map[string]bool{}
	for _, a := range all {
		names[a] = true
		for _, p := range parts(a) {
			names[p] = true
		}
	}
	for s, ps := range shorthandParts {
		names[s] = true
		for _, p := range ps {
			names[p] = true
		}
	}
	m := map[string][]string{}
	for n := range names {
		for _, a := range all {
			if overlap(n, a) {
				m[n] = append(m[n], a)
			}
		}
	}
	m["all"] = all
	return m
}()

// authorIndex maps presentation attribute names to the selectors of author
// rules (currently applicable) that declare a competing property, bucketed
// by the subject compound of each selector (id, else first class, else
// type, else universal) like css.Engine's rule sets, so that authorSets
// only matches the selectors that can apply to the element.
type authorIndex struct {
	byAttr map[string]*selIndex
	env    css.MediaEnv
}

// selIndex buckets selector lists. A list goes into the bucket of each of
// its selectors; keys are ASCII-lowercased (a superset of the matches in
// every mode: Matches makes the exact test).
type selIndex struct {
	last  css.SelectorList // most recently added list (consecutive duplicates)
	byID  map[string][]css.SelectorList
	byCls map[string][]css.SelectorList
	byTag map[string][]css.SelectorList
	univ  []css.SelectorList
}

func appendSel(m map[string][]css.SelectorList, k string, sel css.SelectorList) {
	l := m[k]
	if n := len(l); n > 0 && sameSelectorList(l[n-1], sel) {
		return
	}
	m[k] = append(l, sel)
}

func (si *selIndex) add(sel css.SelectorList) {
	if si.last != nil && sameSelectorList(si.last, sel) {
		return
	}
	si.last = sel
	for _, s := range sel {
		if s == nil {
			continue
		}
		f := s.SubjectFilter()
		switch {
		case f.Never:
		case f.ID != "":
			appendSel(si.byID, strings.ToLower(f.ID), sel)
		case len(f.Classes) > 0:
			appendSel(si.byCls, strings.ToLower(f.Classes[0]), sel)
		case f.TypeRaw != "":
			appendSel(si.byTag, strings.ToLower(f.TypeRaw), sel)
		default:
			if n := len(si.univ); n == 0 || !sameSelectorList(si.univ[n-1], sel) {
				si.univ = append(si.univ, sel)
			}
		}
	}
}

func buildAuthorIndex(sheets []*css.Stylesheet, env css.MediaEnv) *authorIndex {
	ix := &authorIndex{byAttr: map[string]*selIndex{}, env: env}
	for _, s := range sheets {
		ix.addSheet(s, 0)
	}
	return ix
}

func (ix *authorIndex) addSheet(s *css.Stylesheet, depth int) {
	if s == nil || s.Disabled || depth > 16 {
		return
	}
	if len(s.Media) > 0 && !s.Media.Matches(&ix.env) {
		return
	}
	ix.addRules(s.Rules, depth)
}

// addDecl records that a rule with selectors sel declares the property
// name.
func (ix *authorIndex) addDecl(sel css.SelectorList, name string) {
	for _, a := range affectedAttrs(name) {
		si := ix.byAttr[a]
		if si == nil {
			si = &selIndex{byID: map[string][]css.SelectorList{}, byCls: map[string][]css.SelectorList{}, byTag: map[string][]css.SelectorList{}}
			ix.byAttr[a] = si
		}
		si.add(sel)
	}
}

func sameSelectorList(a, b css.SelectorList) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func (ix *authorIndex) addRules(rules []css.Rule, depth int) {
	if depth > 32 {
		return
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *css.StyleRule:
			// the names only: Declarations() would parse the rule again
			sel := r.Selectors
			r.EachDeclarationName(func(name string) { ix.addDecl(sel, name) })
			ix.addRules(r.Rules, depth+1)
		case *css.NestedDeclarationsRule:
			if r.Parent != nil {
				sel := r.Parent.Selectors
				r.EachDeclarationName(func(name string) { ix.addDecl(sel, name) })
			}
		case *css.MediaRule:
			if r.Media.Matches(&ix.env) {
				ix.addRules(r.Rules, depth+1)
			}
		case *css.SupportsRule:
			if r.Condition == nil || r.Condition.Eval() {
				ix.addRules(r.Rules, depth+1)
			}
		case *css.LayerBlockRule:
			ix.addRules(r.Rules, depth+1)
		case *css.ContainerRule:
			ix.addRules(r.Rules, depth+1) // conservative: may apply
		case *css.ScopeRule:
			ix.addRules(r.Rules, depth+1)
		case *css.ImportRule:
			if r.Sheet != nil && (len(r.Media) == 0 || r.Media.Matches(&ix.env)) {
				ix.addSheet(r.Sheet, depth+1)
			}
		}
	}
}

// authorIndexCache keeps the author index of the most recently used
// style engines. One page paints many inline <svg> elements per frame, and
// rebuilding the index of every author rule for each of them made scrolling
// a page with a large stylesheet take seconds per step. Entries are keyed
// by a weak pointer to the css.Engine and its index generation, so a closed
// page's engine is not kept alive and any sheet, CSSOM or media change
// rebuilds the index.
var authorIndexCache struct {
	mu   sync.Mutex
	ents [4]authorIndexEnt // most recently used first
}

type authorIndexEnt struct {
	eng weak.Pointer[css.Engine]
	gen uint64
	ix  *authorIndex
}

// cachedAuthorIndex returns the author index for r's current sheets and
// their generation. The index is read-only once built.
func cachedAuthorIndex(r *style.Resolver) (*authorIndex, uint64) {
	sheets, gen := r.AuthorSheetsGen() // also syncs the resolver with the document
	rules := 0
	for _, sh := range sheets {
		if sh != nil {
			rules += len(sh.Rules)
		}
	}
	if rules < 64 {
		// cheap to build: keep the slots for pages with big sheets (SVG
		// image documents get a fresh resolver per render)
		return buildAuthorIndex(sheets, r.Engine.Media()), gen
	}
	key := weak.Make(r.Engine)
	c := &authorIndexCache
	c.mu.Lock()
	for i := range c.ents {
		e := &c.ents[i]
		if e.ix != nil && e.eng == key && e.gen == gen {
			ix := e.ix
			ent := *e
			copy(c.ents[1:i+1], c.ents[:i])
			c.ents[0] = ent
			c.mu.Unlock()
			return ix, gen
		}
	}
	c.mu.Unlock()
	ix := buildAuthorIndex(sheets, r.Engine.Media())
	c.mu.Lock()
	// drop the stale entry of this engine and entries of collected engines
	n := 0
	for _, e := range c.ents {
		if e.ix != nil && e.eng != key && e.eng.Value() != nil {
			c.ents[n] = e
			n++
		}
	}
	for i := n; i < len(c.ents); i++ {
		c.ents[i] = authorIndexEnt{}
	}
	copy(c.ents[1:], c.ents[:len(c.ents)-1])
	c.ents[0] = authorIndexEnt{eng: key, gen: gen, ix: ix}
	c.mu.Unlock()
	return ix, gen
}

// authorSets reports whether a matching author rule declares a property
// competing with presentation attribute attr on element n (e is its
// css.Element).
func (ix *authorIndex) authorSets(n *dom.Node, e css.Element, attr string) bool {
	si := ix.byAttr[attr]
	if si == nil {
		return false
	}
	match := func(l []css.SelectorList) bool {
		for _, sel := range l {
			if sel.Matches(e) {
				return true
			}
		}
		return false
	}
	if id := n.ID(); id != "" && len(si.byID) > 0 && match(si.byID[strings.ToLower(id)]) {
		return true
	}
	if len(si.byCls) > 0 {
		for _, c := range n.ClassList() {
			if match(si.byCls[strings.ToLower(c)]) {
				return true
			}
		}
	}
	if len(si.byTag) > 0 && match(si.byTag[strings.ToLower(n.LocalName)]) {
		return true
	}
	return match(si.univ)
}

// styler computes SVG element styles (with presentation attributes) on top
// of a style.Resolver, caching per (element, parent style).
type styler struct {
	r     *style.Resolver
	ix    *authorIndex
	cache map[styleKey]*css.ComputedStyle
	decls map[string][]css.Declaration // "prop\x00value" -> parsed
	dom   map[*dom.Node]*css.ComputedStyle
	rd    *renderer // animated values (may be nil)

	// cross-render cache of base styles (stylecache.go; nil: off) and the
	// resolver generations it is validated against
	shared      *sharedStyles
	gen, lg, pg uint64
}

// share turns on the cross-render style cache (stylecache.go). Only for
// resolvers that outlive the render (a page's): renders with a resolver
// of their own would only churn it.
func (st *styler) share() {
	if st.r == nil {
		return
	}
	st.shared = sharedStylesFor(st.r)
	st.lg, st.pg = st.r.Settle()
}

type styleKey struct {
	n      *dom.Node
	parent *css.ComputedStyle
}

func newStyler(r *style.Resolver) *styler {
	st := &styler{r: r, cache: map[styleKey]*css.ComputedStyle{}, decls: map[string][]css.Declaration{}, dom: map[*dom.Node]*css.ComputedStyle{}}
	if r != nil {
		st.ix, st.gen = cachedAuthorIndex(r)
	} else {
		st.ix = &authorIndex{byAttr: map[string]*selIndex{}}
	}
	return st
}

// presDecl parses one presentation attribute into declarations (cached).
func (st *styler) presDecl(prop, value string) []css.Declaration {
	key := prop + "\x00" + value
	if d, ok := st.decls[key]; ok {
		return d
	}
	v := strings.TrimSpace(value)
	var out []css.Declaration
	if v != "" && !strings.ContainsAny(v, "!;{}") {
		if lengthProps[prop] {
			v = addPxUnits(v)
		}
		ds := css.ParseDeclarations(prop + ":" + v)
		if len(ds) == 1 && ds[0].Name == prop && !ds[0].Important {
			out = ds
		}
	}
	if len(st.decls) > 1<<14 {
		st.decls = map[string][]css.Declaration{}
	}
	st.decls[key] = out
	return out
}

// addPxUnits appends "px" to bare numbers in a space/comma separated list.
func addPxUnits(v string) string {
	if strings.ContainsAny(v, "()") {
		return v
	}
	var b strings.Builder
	i := 0
	for i < len(v) {
		c := v[i]
		if isWsp(c) || c == ',' {
			b.WriteByte(c)
			i++
			continue
		}
		j := i
		for j < len(v) && !isWsp(v[j]) && v[j] != ',' {
			j++
		}
		tok := v[i:j]
		if n := numberLen(tok, 0); n == len(tok) && n > 0 {
			b.WriteString(tok)
			b.WriteString("px")
		} else {
			b.WriteString(tok)
		}
		i = j
	}
	return b.String()
}

// compute returns the style of SVG element n given its parent's style.
func (st *styler) compute(n *dom.Node, parent *css.ComputedStyle) *css.ComputedStyle {
	k := styleKey{n, parent}
	if cs, ok := st.cache[k]; ok {
		return cs
	}
	var cs *css.ComputedStyle
	if st.r == nil {
		cs = css.InitialStyle()
	} else {
		el := style.Element(n)
		var decls []css.Declaration
		// cross-render cache (stylecache.go): only for elements of the
		// resolver's document (not those of external <use> documents)
		share := st.shared != nil && n.OwnerDocument == st.r.Doc
		var sh *sharedStyle
		if share {
			sh = st.sharedBase(n, parent)
		}
		if sh != nil {
			decls, cs = sh.decls, sh.base
		} else {
			decls, cs = st.computeBase(n, el, parent)
			if share {
				st.storeShared(n, parent, cs, decls)
			}
		}
		// CSS animations/transitions (style.Resolver.Override).
		if st.r.Override != nil {
			if o := st.r.Override(n, cs); o != nil {
				cs = o
			}
		}
		// SMIL animated properties and presentation attributes override
		// everything at author level.
		if st.rd != nil && st.rd.anim != nil {
			if ad := st.animatedDecls(n, cs); len(ad) > 0 {
				all := make([]css.Declaration, 0, len(decls)+len(ad))
				all = append(all, decls...)
				all = append(all, ad...)
				cs = st.r.Engine.Compute(el, all, parent, css.PseudoNone)
				if st.r.Override != nil {
					if o := st.r.Override(n, cs); o != nil {
						cs = o
					}
				}
			}
		}
	}
	if st.r != nil && st.r.ForcedColors {
		cs = st.r.ForcedColorsPass(n, cs, parent) // style/forced.go
	}
	if len(st.cache) > 1<<20 {
		st.cache = map[styleKey]*css.ComputedStyle{}
	}
	st.cache[k] = cs
	return cs
}

// computeBase returns the presentation attribute and style="" declarations
// of n and its cascaded style under parent, before CSS animations and SMIL.
func (st *styler) computeBase(n *dom.Node, el css.Element, parent *css.ComputedStyle) ([]css.Declaration, *css.ComputedStyle) {
	var decls []css.Declaration
	geo := geometryProps[n.LocalName]
	for _, a := range n.Attrs {
		if a.Namespace != "" {
			continue
		}
		if !presentationSet[a.Name] {
			isGeo := false
			for _, g := range geo {
				if g == a.Name {
					isGeo = true
					break
				}
			}
			if !isGeo {
				continue
			}
		}
		d := st.presDecl(a.Name, a.Value)
		if len(d) == 0 {
			continue
		}
		if st.ix.authorSets(n, el, a.Name) {
			continue
		}
		decls = append(decls, d...)
	}
	if s, ok := n.GetAttribute("style"); ok && s != "" {
		decls = append(decls, st.styleAttr(s)...)
	}
	return decls, st.r.Engine.Compute(el, decls, parent, css.PseudoNone)
}

func (st *styler) styleAttr(s string) []css.Declaration {
	key := "\x01" + s
	if d, ok := st.decls[key]; ok {
		return d
	}
	d := css.ParseDeclarations(s)
	st.decls[key] = d
	return d
}

// styleOf returns the style of n in its DOM position (inheriting from its
// DOM ancestors). Non-SVG elements use the resolver directly.
func (st *styler) styleOf(n *dom.Node) *css.ComputedStyle {
	if n == nil {
		return nil
	}
	if n.Type != dom.ElementNode {
		return st.styleOf(n.ParentElement())
	}
	if cs, ok := st.dom[n]; ok {
		return cs
	}
	// Collect the SVG ancestor chain iteratively (no deep recursion).
	var chain []*dom.Node
	var base *css.ComputedStyle
	for a := n; a != nil; a = a.ParentElement() {
		if cs, ok := st.dom[a]; ok {
			base = cs
			break
		}
		if a.Namespace != dom.NamespaceSVG {
			if st.r != nil {
				base = st.r.Style(a)
			}
			break
		}
		chain = append(chain, a)
		if len(chain) > 100000 {
			break
		}
	}
	for i := len(chain) - 1; i >= 0; i-- {
		base = st.compute(chain[i], base)
		st.dom[chain[i]] = base
	}
	if base == nil {
		base = css.InitialStyle()
	}
	return base
}
