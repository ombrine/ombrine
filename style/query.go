package style

import (
	"browser/css"
	"browser/dom"
)

// Selector glue for dom's querySelector family (dom.ParseSelectorHook).
// The parsed list is scope-independent, so dom caches it per document; each
// query binds it to its :scope element. Matching first checks the subject
// compound's type, ID and classes directly on the node (SubjectFilter), so
// most elements of a walk are rejected without the generic matcher.

type parsedSelector struct {
	list    css.SelectorList
	filters []css.SubjectFilter
	id      string // ID required by every selector of the list ("" if none)
}

func parseQuerySelector(sel string) (dom.ParsedSelector, error) {
	list, err := css.ParseSelector(sel)
	if err != nil {
		return nil, &dom.DOMException{Name: "SyntaxError", Message: "'" + sel + "' is not a valid selector"}
	}
	p := &parsedSelector{list: list, filters: make([]css.SubjectFilter, len(list))}
	sameID := true
	for i, s := range list {
		f := s.SubjectFilter()
		p.filters[i] = f
		if f.Never {
			continue
		}
		if f.ID == "" || (p.id != "" && p.id != f.ID) {
			sameID = false
		}
		if p.id == "" {
			p.id = f.ID
		}
	}
	if !sameID {
		p.id = ""
	}
	return p, nil
}

// Bind implements dom.ParsedSelector.
func (p *parsedSelector) Bind(scope *dom.Node) dom.Selector {
	b := &boundSelector{p: p}
	b.ctx.Scope = Element(scope)
	b.ctx.ScopeHost = selectorScopeHost(scope)
	if b.ctx.ScopeHost != nil {
		b.host = Node(b.ctx.ScopeHost)
	}
	if scope != nil && scope.OwnerDocument != nil {
		b.quirks = scope.OwnerDocument.Mode == dom.Quirks
		b.ctx.Quirks = b.quirks
		b.ctx.Interrupt = scope.OwnerDocument.Interrupted
	}
	return b
}

type boundSelector struct {
	p      *parsedSelector
	ctx    css.MatchContext
	host   *dom.Node // the featureless shadow host of the scope's tree
	quirks bool
}

// QueryID implements dom.QueryHints.
func (b *boundSelector) QueryID() string {
	if b.quirks {
		return ""
	}
	return b.p.id
}

// Match implements dom.Selector.
func (b *boundSelector) Match(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	if n != b.host && !b.p.mayMatch(n, b.quirks) {
		return false
	}
	return b.p.list.MatchesContext(Element(n), &b.ctx)
}

// mayMatch reports whether n satisfies the subject conditions of at least
// one selector of the list.
func (p *parsedSelector) mayMatch(n *dom.Node, quirks bool) bool {
next:
	for i := range p.filters {
		f := &p.filters[i]
		if f.Never {
			continue
		}
		if f.Type != "" && n.LocalName != f.Type && n.LocalName != f.TypeRaw {
			continue
		}
		if quirks {
			return true
		}
		if f.ID != "" && n.ID() != f.ID {
			continue
		}
		for _, c := range f.Classes {
			if !n.HasClass(c) {
				continue next
			}
		}
		return true
	}
	return false
}

// SheetsGeneration changes whenever the sheet set returned by Sheets can
// change other than through a document mutation (linked sheets loaded or
// dropped, extra sheets replaced). Sheets is a function of Doc.Version and
// this value, so callers may cache its result under both.
func (r *Resolver) SheetsGeneration() uint64 { return r.sheetsGen }
