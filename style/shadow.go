package style

import (
	"strings"

	"browser/css"
	"browser/dom"
)

// Shadow DOM support: tree-scoped style sheets and the css.ShadowElement
// view of elements.

// TreeScope implements css.ShadowElement: the shadow root the element is in
// (nil for the document tree).
func (e el) TreeScope() any {
	if sr := e.a.TreeScope(); sr != nil {
		return sr
	}
	return nil
}

// ScopeHost implements css.ShadowElement.
func (e el) ScopeHost() css.Element { return wrap(e.a.ScopeHost()) }

// ShadowScope implements css.ShadowElement: the element's own shadow root.
func (e el) ShadowScope() any {
	if sr := e.a.Node().ShadowRoot(); sr != nil {
		return sr
	}
	return nil
}

// AssignedSlot implements css.ShadowElement.
func (e el) AssignedSlot() css.Element { return wrap(e.a.AssignedSlot()) }

// HasCustomState implements css.CustomStateElement (:state()).
func (e el) HasCustomState(name string) bool { return e.a.HasCustomState(name) }

// selectorScopeHost returns the shadow host of the tree scope node is in, as
// the featureless host for selector matching (nil outside shadow trees).
func selectorScopeHost(scope *dom.Node) css.Element {
	if scope == nil {
		return nil
	}
	if sr := scope.ContainingShadowRoot(); sr != nil {
		return Element(sr.ShadowHost())
	}
	return nil
}

// SetAdoptedSheets sets the adoptedStyleSheets of a shadow root (root must
// be a shadow root node; nil sheets removes them). Document-level adopted
// sheets go through SetExtraSheets.
func (r *Resolver) SetAdoptedSheets(root *dom.Node, sheets []*css.Stylesheet) {
	if root == nil {
		return
	}
	if r.adopted == nil {
		r.adopted = map[*dom.Node][]*css.Stylesheet{}
	}
	if len(sheets) == 0 {
		delete(r.adopted, root)
	} else {
		r.adopted[root] = append([]*css.Stylesheet(nil), sheets...)
	}
	r.sheetsChanged()
	r.bumpVersion()
}

// ShadowRoots returns the shadow roots of the document's connected shadow
// trees in shadow-including tree order.
func ShadowRoots(doc *dom.Document) []*dom.Node {
	if doc == nil || !doc.HasShadowRoots() {
		return nil
	}
	var out []*dom.Node
	doc.WalkShadowIncluding(func(n *dom.Node) bool {
		if n.IsShadowRoot() {
			out = append(out, n)
			return true
		}
		if n.Type != dom.ElementNode && n.Type != dom.DocumentNode {
			return false
		}
		return true
	})
	return out
}

// ScopeStyleSheetNodes returns the <style> and <link rel=stylesheet>
// elements of one tree (a shadow root's tree, not entering nested shadow
// trees), in tree order.
func ScopeStyleSheetNodes(root *dom.Node) []*dom.Node {
	var out []*dom.Node
	root.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return n.Type == dom.DocumentFragmentNode || n.Type == dom.DocumentNode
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

// shadowSheet parses a <style> element of a shadow tree. Sheets are shared
// between elements with the same text and media so that the engine can
// share one rule index between instances of a component.
func (r *Resolver) shadowSheet(n *dom.Node) *css.Stylesheet {
	if t, ok := n.GetAttribute("type"); ok && t != "" && !strings.EqualFold(strings.TrimSpace(t), "text/css") {
		return nil
	}
	text := n.TextContent()
	media, _ := n.GetAttribute("media")
	if e, ok := r.shadowOwn[n]; ok {
		return r.ownShadowSheet(n, e, text, media)
	}
	if r.StyleBlocked != nil && r.StyleBlocked(n, text) {
		return nil // Content Security Policy: no sheet
	}
	key := media + "\x00" + text
	if s, ok := r.shadowText[key]; ok {
		return s
	}
	if r.shadowText == nil || len(r.shadowText) > 2048 {
		r.shadowText = map[string]*css.Stylesheet{}
	}
	s := css.ParseStylesheet(text, baseURL(r.Doc), css.OriginAuthor)
	if strings.TrimSpace(media) != "" {
		s.Media = css.ParseMediaQueryList(media)
	}
	r.shadowText[key] = s
	return s
}

// ShadowStyleSheet returns the CSS style sheet of a connected <style> or
// <link rel=stylesheet> element in a shadow tree of this resolver's
// document, for CSSOM (LinkStyle.sheet), or nil. A <style>'s sheet is
// n's own: elements with
// the same text share one parsed sheet (shadowSheet) until CSSOM asks
// for it, so that rules inserted through one element's sheet never reach
// another's. It keeps its identity (and CSSOM edits) until n's text
// changes.
func (r *Resolver) ShadowStyleSheet(n *dom.Node) *css.Stylesheet {
	if n == nil || r.Doc == nil || n.OwnerDocument != r.Doc || n.ContainingShadowRoot() == nil || !n.IsConnected() {
		return nil
	}
	if n.LocalName == "link" {
		if !IsStylesheetLink(n) {
			return nil
		}
		return r.linked[n]
	}
	if n.LocalName != "style" {
		return nil
	}
	if t, ok := n.GetAttribute("type"); ok && t != "" && !strings.EqualFold(strings.TrimSpace(t), "text/css") {
		return nil
	}
	if _, ok := r.shadowOwn[n]; ok {
		return r.shadowSheet(n)
	}
	if r.shadowOwn == nil {
		r.shadowOwn = map[*dom.Node]styleSheetEntry{}
	}
	if len(r.shadowOwn) > 4096 {
		r.pruneShadowOwn()
	}
	text := n.TextContent()
	media, _ := n.GetAttribute("media")
	parsed := text
	if r.StyleBlocked != nil && r.StyleBlocked(n, text) {
		parsed = "" // Content Security Policy: an empty sheet
	}
	e := styleSheetEntry{text: text, media: media, sheet: css.ParseStylesheet(parsed, baseURL(r.Doc), css.OriginAuthor)}
	if strings.TrimSpace(media) != "" {
		e.sheet.Media = css.ParseMediaQueryList(media)
	}
	r.shadowOwn[n] = e
	// the scope swaps the shared sheet for this one at the next sync
	r.sheetsChanged()
	r.bumpVersion()
	return e.sheet
}

// ownShadowSheet returns the sheet of entry e of shadowOwn for n with its
// current text and media attribute: the same sheet while the text is the
// same (a media change updates it in place), a new one otherwise.
func (r *Resolver) ownShadowSheet(n *dom.Node, e styleSheetEntry, text, media string) *css.Stylesheet {
	if e.text == text {
		if e.media != media {
			e.media = media
			e.sheet.Media = nil
			if strings.TrimSpace(media) != "" {
				e.sheet.Media = css.ParseMediaQueryList(media)
			}
			r.shadowOwn[n] = e
			r.recordChangedSheet(e.sheet)
		}
		return e.sheet
	}
	parsed := text
	if r.StyleBlocked != nil && r.StyleBlocked(n, text) {
		parsed = "" // Content Security Policy: an empty sheet
	}
	e = styleSheetEntry{text: text, media: media, sheet: css.ParseStylesheet(parsed, baseURL(r.Doc), css.OriginAuthor)}
	if strings.TrimSpace(media) != "" {
		e.sheet.Media = css.ParseMediaQueryList(media)
	}
	r.shadowOwn[n] = e
	return e.sheet
}

// pruneShadowOwn drops the shadowOwn entries of elements no longer in a
// connected shadow tree (their sheets are re-created on request).
func (r *Resolver) pruneShadowOwn() {
	for n := range r.shadowOwn {
		if !n.IsConnected() || n.ContainingShadowRoot() == nil {
			delete(r.shadowOwn, n)
		}
	}
}

// collectScopeSheets hands every connected shadow tree's sheets to the
// engine and drops scopes that disappeared.
func (r *Resolver) collectScopeSheets() {
	roots := ShadowRoots(r.Doc)
	if len(roots) == 0 && len(r.Engine.ScopeKeys()) == 0 {
		return
	}
	live := make(map[any]bool, len(roots))
	for _, root := range roots {
		var sheets []*css.Stylesheet
		for _, n := range ScopeStyleSheetNodes(root) {
			if n.LocalName == "link" {
				if s := r.linked[n]; s != nil {
					sheets = append(sheets, s)
				}
				continue
			}
			if s := r.shadowSheet(n); s != nil {
				sheets = append(sheets, s)
			}
		}
		sheets = append(sheets, r.adopted[root]...)
		if len(sheets) > 0 {
			live[root] = true
		}
		for _, s := range sheets {
			r.addSheetFeatures(s)
		}
		if len(sheets) > 0 {
			if r.sheetDiff.scopes == nil {
				r.sheetDiff.scopes = map[any][]*css.Stylesheet{}
			}
			r.sheetDiff.scopes[root] = sheets
		}
		r.Engine.SetScopeSheets(root, sheets)
	}
	for _, k := range r.Engine.ScopeKeys() {
		if !live[k] {
			r.Engine.SetScopeSheets(k, nil)
		}
	}
	if len(r.shadowOwn) > 0 {
		r.pruneShadowOwn()
	}
	for root := range r.adopted {
		if !root.IsConnected() && root.ShadowHost() == nil {
			delete(r.adopted, root)
		}
	}
}

// ScopeSheets returns the author sheets of a shadow tree (its <style> and
// <link> sheets, then adopted sheets), as the engine uses them.
func (r *Resolver) ScopeSheets(root *dom.Node) []*css.Stylesheet {
	r.sync()
	var out []*css.Stylesheet
	for _, n := range ScopeStyleSheetNodes(root) {
		if n.LocalName == "link" {
			if s := r.linked[n]; s != nil {
				out = append(out, s)
			}
		} else if s := r.shadowSheet(n); s != nil {
			out = append(out, s)
		}
	}
	return append(out, r.adopted[root]...)
}
