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
