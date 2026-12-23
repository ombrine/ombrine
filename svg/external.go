package svg

import (
	"net/url"
	"strings"

	"browser/dom"
)

// ExternalDocuments is optionally implemented by a resource.Provider that
// loads external SVG resource documents for <use href="file.svg#id">
// (SVG 2 §5.6). The engine fetches them in CORS mode "same-origin",
// parses them once per page without scripting or subresources, and
// repaints when one arrives. SVG documents rendered as images get a
// restricted provider without it, so they never load external documents.
type ExternalDocuments interface {
	// SVGResource returns the parsed document at url (absolute, without
	// fragment); ok=false while it loads, or if it is refused or broken.
	SVGResource(url string) (doc *dom.Document, ok bool)
}

// useTarget resolves a <use> element's href: a same-document element, or
// an element of an external SVG resource document from the provider.
// Content of an external document may only refer within that document.
func (r *renderer) useTarget(n *dom.Node) *dom.Node {
	if t := r.hrefElement(n); t != nil || r.ext != nil {
		return t
	}
	h, ok := r.href(n)
	if !ok {
		return nil
	}
	u, id := ExternalRef(n.OwnerDocument, h)
	if u == "" {
		return nil
	}
	ed, ok := r.res.(ExternalDocuments)
	if !ok {
		return nil
	}
	doc, ok := ed.SVGResource(u)
	if !ok || doc == nil || doc == r.doc {
		return nil
	}
	t := doc.GetElementByID(id)
	if t == nil || t.Type != dom.ElementNode || t.Namespace != dom.NamespaceSVG {
		return nil
	}
	return t
}

// ExternalRef splits a <use> href into the absolute URL of an external
// document (resolved against doc's base URL, without fragment) and the
// target id; u is "" for same-document references and unusable values.
// The engine calls it when a <use> is inserted or its href changes, so
// the document starts loading before the first paint.
func ExternalRef(doc *dom.Document, href string) (u, id string) {
	h := strings.TrimSpace(href)
	i := strings.IndexByte(h, '#')
	if i <= 0 || i == len(h)-1 || len(h) > 8192 || doc == nil {
		return "", ""
	}
	ref, err := url.Parse(h[:i])
	if err != nil {
		return "", ""
	}
	abs := ref
	if base := doc.BaseURL(); base != nil {
		abs = base.ResolveReference(ref)
	}
	if !abs.IsAbs() {
		return "", ""
	}
	abs.Fragment, abs.RawFragment = "", ""
	u = abs.String()
	self := doc.URL
	if j := strings.IndexByte(self, '#'); j >= 0 {
		self = self[:j]
	}
	if u == self {
		return "", ""
	}
	return u, unescapeID(h[i+1:])
}

// enterDoc makes t's document the one local references (#id) resolve in
// while an instance of t is processed, if t is in an external document;
// the returned function restores the previous one.
func (r *renderer) enterDoc(t *dom.Node) func() {
	prev := r.ext
	if t != nil && t.OwnerDocument != nil && t.OwnerDocument != r.doc {
		r.ext = t.OwnerDocument
	}
	return func() { r.ext = prev }
}

// extAllowsURL reports whether content being rendered may load url:
// inside an external resource document only data: URLs (it is a resource
// document: no subresource requests, like an SVG image).
func (r *renderer) extAllowsURL(u string) bool {
	if r.ext == nil {
		return true
	}
	u = strings.TrimSpace(u)
	return len(u) >= 5 && strings.EqualFold(u[:5], "data:")
}
