package engine

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"net/url"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/internal/brand"
	"browser/netload"
	"browser/pagesave"
	"browser/style"
)

// Page snapshot for "Save page as" (savepage.go): the DOM of the document
// and its frames serialized as they are now, with form values, canvas
// pixels, shadow trees (declarative) and constructed style sheets, scripts
// and event handler attributes removed, and every resource URL resolved
// and recorded so the saved files can point at their saved copies.

// pieceKind tells how a savePiece is rendered.
type pieceKind uint8

const (
	pLit   pieceKind = iota // literal markup
	pRes                    // a resource URL (rewritten to the saved copy)
	pLink                   // a navigation URL (absolute; same-document fragments kept)
	pCSS                    // CSS text whose url()s are rewritten
	pFrame                  // a frame document reference
)

type savePiece struct {
	kind  pieceKind
	s     string // pLit: markup; pRes/pLink: absolute URL; pCSS: CSS text
	base  string // pCSS: base URL of the CSS
	attr  bool   // inside an attribute value (escape & and ")
	frame int    // pFrame: index in saveSnap.docs
}

type saveDoc struct {
	url    string // the document URL (MHTML Content-Location)
	pieces []savePiece
	// lit accumulates literal markup before it is flushed into pieces
	lit strings.Builder
}

func (d *saveDoc) w(s string) { d.lit.WriteString(s) }

func (d *saveDoc) flush() {
	if d.lit.Len() > 0 {
		d.pieces = append(d.pieces, savePiece{kind: pLit, s: d.lit.String()})
		d.lit.Reset()
	}
}

func (d *saveDoc) piece(p savePiece) {
	d.flush()
	d.pieces = append(d.pieces, p)
}

// saveRes is a resource of the snapshot.
type saveRes struct {
	url   string // absolute, no fragment
	dest  netload.Destination
	css   bool // a style sheet: its url()s are rewritten, @imports followed
	depth int  // @import depth of a sheet
	// data/ctype: bytes from memory (decoded images keep their file) or
	// the fetch; ok when the resource was saved
	data    []byte
	ctype   string
	ok      bool
	blocked bool
	// fallback for a linked sheet that cannot be fetched again: its
	// CSSOM serialization (taken on the loop)
	cssText, cssBase string
	name             string // "complete": file name in the folder
	gen              string // generated (not fetched): its file name
}

// Snapshot limits.
const (
	saveMaxNodes      = 1 << 20
	saveMaxFrames     = 64
	saveMaxFrameDepth = 8
	saveMaxCanvasPx   = 4096 * 4096
	saveMaxCanvasPNG  = 16 << 20
	saveMaxCSSText    = 32 << 20
)

// saveSnap is the snapshot taken on the event loop.
type saveSnap struct {
	docs  []*saveDoc
	res   map[string]*saveRes
	order []string
	nodes int
	title string
	url   string
	// fonts are the web font URLs the documents loaded: other @font-face
	// sources (other formats, unused unicode ranges) stay links
	fonts map[string]bool
	// gen are the files made from constructed (adopted) style sheets
	gen map[*css.Stylesheet]*saveRes
}

// snapCollector serializes one document.
type snapCollector struct {
	snap  *saveSnap
	ds    *docState
	doc   *saveDoc
	base  *url.URL
	depth int
}

// takeSaveSnapshot serializes ds (and its frames) on the loop.
func takeSaveSnapshot(ds *docState) *saveSnap {
	s := &saveSnap{res: map[string]*saveRes{}, url: ds.url.String(), title: ds.doc.Title(), fonts: map[string]bool{}}
	s.serializeDoc(ds, 0)
	return s
}

// serializeDoc appends the snapshot of ds to s.docs and returns its index.
func (s *saveSnap) serializeDoc(ds *docState, depth int) int {
	idx := len(s.docs)
	ds.addLoadedFonts(s.fonts)
	d := &saveDoc{url: ds.url.String()}
	s.docs = append(s.docs, d)
	c := &snapCollector{snap: s, ds: ds, doc: d, base: ds.baseURL(), depth: depth}
	c.document()
	d.flush()
	return idx
}

// resolve resolves an attribute URL against the document base ("" for
// unusable values).
func (c *snapCollector) resolve(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1<<16 {
		return "", ""
	}
	u, err := netload.Resolve(c.base, raw)
	if err != nil || u == nil {
		return "", ""
	}
	abs := u.String()
	frag := ""
	if u.Fragment != "" || strings.HasSuffix(abs, "#") {
		if i := strings.IndexByte(abs, '#'); i >= 0 {
			abs, frag = abs[:i], abs[i:]
		}
	}
	return abs, frag
}

// addRes records a resource to save and returns its key.
func (s *saveSnap) addRes(abs string, dest netload.Destination, css bool, depth int) *saveRes {
	if abs == "" {
		return nil
	}
	if r := s.res[abs]; r != nil {
		return r
	}
	switch {
	case strings.HasPrefix(abs, "http:"), strings.HasPrefix(abs, "https:"), strings.HasPrefix(abs, "file:"):
	default:
		return nil // data: stays inline; blob:, about: and others are not saved
	}
	if len(s.order) >= saveMaxResources {
		return nil
	}
	r := &saveRes{url: abs, dest: dest, css: css, depth: depth}
	s.res[abs] = r
	s.order = append(s.order, abs)
	return r
}

// resAttr writes attribute name with a resource URL value.
func (c *snapCollector) resAttr(name, raw string, dest netload.Destination) {
	abs, frag := c.resolve(raw)
	if abs == "" {
		c.plainAttr(name, raw)
		return
	}
	if c.snap.addRes(abs, dest, false, 0) == nil {
		c.plainAttr(name, abs+frag)
		return
	}
	c.doc.w(" " + name + `="`)
	c.doc.piece(savePiece{kind: pRes, s: abs + frag, attr: true})
	c.doc.w(`"`)
}

// linkAttr writes a navigation URL attribute: absolute, except a
// fragment into this document, which stays "#frag" so it works in the
// saved file.
func (c *snapCollector) linkAttr(name, raw string) {
	if strings.HasPrefix(strings.TrimSpace(raw), "#") {
		c.plainAttr(name, strings.TrimSpace(raw))
		return
	}
	abs, frag := c.resolve(raw)
	if abs == "" {
		c.plainAttr(name, raw)
		return
	}
	if strings.HasPrefix(strings.ToLower(abs), "javascript:") {
		c.plainAttr(name, "#")
		return
	}
	c.doc.w(" " + name + `="`)
	c.doc.piece(savePiece{kind: pLink, s: abs + frag, attr: true})
	c.doc.w(`"`)
}

func (c *snapCollector) plainAttr(name, v string) {
	c.doc.w(" " + name + `="` + escapeAttr(v) + `"`)
}

func (c *snapCollector) cssAttr(name, v string) {
	c.collectCSS(v, c.base.String(), 0)
	c.doc.w(" " + name + `="`)
	c.doc.piece(savePiece{kind: pCSS, s: v, base: c.base.String(), attr: true})
	c.doc.w(`"`)
}

// collectCSS records the resources CSS text refers to (url() and
// @import targets resolved against base).
func (c *snapCollector) collectCSS(text, base string, depth int) {
	collectCSSResources(c.snap, text, base, depth)
}

func collectCSSResources(s *saveSnap, text, base string, depth int) {
	bu, err := url.Parse(base)
	if err != nil {
		return
	}
	pagesave.RewriteCSSURLs(text, func(raw string) (string, bool) {
		if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(strings.ToLower(raw), "data:") {
			return "", false
		}
		u, err := netload.Resolve(bu, raw)
		if err != nil || u == nil {
			return "", false
		}
		u.Fragment, u.RawFragment = "", ""
		abs := u.String()
		isCSS := strings.HasSuffix(strings.ToLower(u.Path), ".css") || isImportURL(text, raw)
		dest := cssURLDest(u.Path)
		if dest == netload.DestFont && s.fonts != nil && !s.fonts[abs] {
			return "", false
		}
		if isCSS {
			dest = netload.DestStyle
			if depth >= saveMaxImportDepth {
				return "", false
			}
		}
		s.addRes(abs, dest, isCSS, depth+1)
		return "", false
	})
}

// isImportURL reports whether raw appears as an @import target in text
// (cheap check; a false positive only fetches a style sheet as one).
func isImportURL(text, raw string) bool {
	i := strings.Index(text, raw)
	if i < 0 {
		return false
	}
	pre := strings.ToLower(text[max(0, i-20):i])
	return strings.Contains(pre, "@import")
}

func cssURLDest(p string) netload.Destination {
	p = strings.ToLower(p)
	for _, e := range []string{".woff2", ".woff", ".ttf", ".otf", ".eot"} {
		if strings.HasSuffix(p, e) {
			return netload.DestFont
		}
	}
	return netload.DestImage
}

// document serializes the document's children.
func (c *snapCollector) document() {
	doc := c.ds.doc
	for n := doc.FirstChild; n != nil; n = n.NextSibling {
		if n.Type == dom.DocumentTypeNode {
			c.doc.w("<!DOCTYPE " + n.Name + ">")
			continue
		}
		c.subtree(n)
	}
}

type serFrame struct {
	el     *dom.Node // end tag pending (nil: none)
	next   *dom.Node
	shadow *dom.Node // a declarative shadow root template of this root
}

// subtree serializes root and its descendants iteratively.
func (c *snapCollector) subtree(root *dom.Node) {
	var stack []serFrame
	visit := func(n *dom.Node) {
		c.snap.nodes++
		if c.snap.nodes > saveMaxNodes {
			return
		}
		if n.Type != dom.ElementNode {
			c.leaf(n)
			return
		}
		children, sr, ok := c.element(n)
		if !ok || dom.IsVoidElement(n.LocalName) && n.Namespace == dom.NamespaceHTML {
			return
		}
		stack = append(stack, serFrame{el: n, next: children})
		if sr != nil {
			// the shadow root first, as <template shadowrootmode>
			sh := sr.Shadow()
			c.doc.w(`<template shadowrootmode="` + sh.Mode.String() + `"`)
			if sh.DelegatesFocus {
				c.doc.w(` shadowrootdelegatesfocus=""`)
			}
			c.doc.w(">")
			stack = append(stack, serFrame{next: sr.FirstChild, shadow: sr})
		}
	}
	visit(root)
	for len(stack) > 0 && c.snap.nodes <= saveMaxNodes {
		top := &stack[len(stack)-1]
		n := top.next
		if n != nil {
			top.next = n.NextSibling
			visit(n)
			continue
		}
		switch {
		case top.shadow != nil:
			c.adoptedShadowSheets(top.shadow) // after the tree's own sheets
			c.doc.w("</template>")
		case top.el != nil:
			if el := top.el; el.Namespace == dom.NamespaceHTML && el.LocalName == "body" && el == c.ds.doc.Body() {
				c.docAdoptedSheets() // last in tree order: after every document sheet
			}
			c.doc.w("</" + tagName(top.el) + ">")
		}
		stack = stack[:len(stack)-1]
	}
	// a node cap stop: close what is open so the markup stays balanced
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i].shadow != nil {
			c.doc.w("</template>")
		} else if stack[i].el != nil {
			c.doc.w("</" + tagName(stack[i].el) + ">")
		}
	}
}

func tagName(n *dom.Node) string {
	switch n.Namespace {
	case dom.NamespaceHTML, dom.NamespaceSVG, dom.NamespaceMathML:
		return n.LocalName
	}
	return n.QualifiedName()
}

func (c *snapCollector) leaf(n *dom.Node) {
	switch n.Type {
	case dom.TextNode, dom.CDATASectionNode:
		p := n.Parent
		if p != nil && p.Type == dom.ElementNode && p.Namespace == dom.NamespaceHTML {
			switch p.LocalName {
			case "style":
				return // written by element()
			case "xmp", "noembed", "noframes", "plaintext", "iframe":
				c.doc.w(escapeRawText(n.Data, p.LocalName))
				return
			}
		}
		c.doc.w(escapeText(n.Data))
	case dom.CommentNode:
		// no '>' in the data: every comment end ("-->", "--!>", "<!-->",
		// "<!--->") needs one
		c.doc.w("<!--" + strings.ReplaceAll(n.Data, ">", "&gt;") + "-->")
	case dom.ProcessingInstructionNode:
		// an HTML parser reads "<?" as a bogus comment ending at the
		// first '>'
		c.doc.w("<?" + strings.ReplaceAll(n.Target+" "+n.Data, ">", "&gt;") + "?>")
	}
}

// element writes the start tag of n (and, for <style>, <textarea> and
// replaced elements, its content) and returns the children to serialize
// (nil: none), the shadow root to serialize first, and ok=false when the
// element is dropped entirely.
func (c *snapCollector) element(n *dom.Node) (*dom.Node, *dom.Node, bool) {
	html := n.Namespace == dom.NamespaceHTML
	name := n.LocalName
	if html {
		switch name {
		case "script", "base":
			return nil, nil, false
		case "noscript":
			if c.ds.scripting {
				return nil, nil, false // its content was not shown
			}
		case "meta":
			if eq, _ := n.GetAttribute("http-equiv"); eq != "" {
				switch strings.ToLower(strings.TrimSpace(eq)) {
				case "refresh", "content-security-policy", "content-type", "set-cookie":
					return nil, nil, false
				}
			}
			if n.HasAttribute("charset") {
				return nil, nil, false // we write UTF-8 and say so
			}
		case "link":
			rel, _ := n.GetAttribute("rel")
			if dropLinkRel(rel) {
				return nil, nil, false
			}
		case "canvas":
			if c.canvas(n) {
				return nil, nil, false
			}
		case "source":
			if p := n.Parent; p != nil && p.LocalName == "picture" {
				return nil, nil, false // the <img> carries the chosen source
			}
		}
	}
	if name == "script" && n.Namespace == dom.NamespaceSVG {
		return nil, nil, false
	}
	c.doc.w("<" + tagName(n))
	c.attributes(n)
	c.doc.w(">")
	if html && name == "head" {
		c.doc.w(`<meta charset="utf-8">`)
	}
	children := n.FirstChild
	if html {
		switch name {
		case "template":
			if n.TemplateContent != nil {
				children = n.TemplateContent.FirstChild
			}
		case "style":
			c.styleContent(n)
			children = nil
		case "textarea":
			c.doc.w(escapeText(n.Value()))
			children = nil
		case "iframe", "frame":
			children = nil
		}
	}
	return children, n.ShadowRoot(), true
}

// dropLinkRel reports <link> types that make no sense in a saved page
// (they would fetch or run something when it is opened).
func dropLinkRel(rel string) bool {
	for _, t := range strings.Fields(strings.ToLower(rel)) {
		switch t {
		case "preload", "prefetch", "modulepreload", "preconnect", "dns-prefetch", "prerender", "manifest",
			"serviceworker", "import", "expect":
			return true
		}
	}
	return false
}

// attributes writes n's attributes, rewritten for the saved page.
func (c *snapCollector) attributes(n *dom.Node) {
	html := n.Namespace == dom.NamespaceHTML
	name := n.LocalName
	itype := ""
	if html && name == "input" {
		itype = n.InputType()
	}
	for _, a := range n.Attrs {
		an := attrName(a)
		lower := strings.ToLower(an)
		if strings.HasPrefix(lower, "on") || lower == "integrity" || lower == "nonce" {
			continue
		}
		if html {
			switch {
			case lower == "style":
				c.cssAttr(an, a.Value)
				continue
			case lower == "srcset" || lower == "sizes" && name == "img":
				continue // the current source is in src
			case lower == "crossorigin" && (name == "img" || name == "link"):
				continue // saved copies are not CORS resources
			case lower == "loading" && name == "img":
				continue
			case name == "img" && lower == "src":
				continue // written below from the current request
			case name == "input" && (lower == "value" || lower == "checked"):
				continue // written below from the current state
			case name == "option" && lower == "selected":
				continue
			case (name == "iframe" || name == "frame") && (lower == "src" || lower == "srcdoc"):
				continue // written below
			case lower == "src" && name == "input" && itype == "image":
				c.resAttr(an, a.Value, netload.DestImage)
				continue
			case lower == "poster" && name == "video":
				c.resAttr(an, a.Value, netload.DestImage)
				continue
			case lower == "background" && (name == "body" || name == "table" || name == "td" || name == "th"):
				c.resAttr(an, a.Value, netload.DestImage)
				continue
			case lower == "href" && name == "link":
				rel, _ := n.GetAttribute("rel")
				switch {
				case style.IsStylesheetLink(n):
					c.linkSheet(n, an, a.Value)
				case strings.Contains(strings.ToLower(rel), "icon"):
					c.resAttr(an, a.Value, netload.DestImage)
				default:
					c.linkAttr(an, a.Value)
				}
				continue
			case lower == "ping":
				continue // no pings from a saved page
			case lower == "href" || lower == "action" || lower == "formaction" || lower == "cite" || lower == "longdesc":
				c.linkAttr(an, a.Value)
				continue
			case lower == "src" || lower == "data" || lower == "codebase":
				// media, embed, object, track: absolute, not saved
				c.linkAttr(an, a.Value)
				continue
			}
		} else if n.Namespace == dom.NamespaceSVG {
			if lower == "href" || lower == "xlink:href" {
				if name == "image" || name == "feImage" {
					c.resAttr(an, a.Value, netload.DestImage)
				} else {
					c.linkAttr(an, a.Value)
				}
				continue
			}
			if lower == "style" {
				c.cssAttr(an, a.Value)
				continue
			}
		}
		c.plainAttr(an, a.Value)
	}
	if !html {
		return
	}
	switch name {
	case "img":
		src := ""
		if u, ok := c.ds.imgCurrentURL(n); ok && u != "" {
			src = u
		} else if v, ok := n.GetAttribute("src"); ok {
			src = v
		}
		if src != "" {
			c.resAttr("src", src, netload.DestImage)
		}
	case "input":
		switch itype {
		case "checkbox", "radio":
			if n.Checked() {
				c.doc.w(` checked=""`)
			}
			if v, ok := n.GetAttribute("value"); ok {
				c.plainAttr("value", v)
			}
		case "password", "file":
			// never written to disk
		default:
			if v := n.Value(); v != "" {
				c.plainAttr("value", v)
			}
		}
	case "option":
		if n.Selected() {
			c.doc.w(` selected=""`)
		}
	case "iframe", "frame":
		c.frameSrc(n)
	}
}

func attrName(a dom.Attr) string {
	switch a.Namespace {
	case "":
		return a.Name
	case dom.NamespaceXML:
		return "xml:" + a.Name
	case dom.NamespaceXMLNS:
		if a.Name == "xmlns" {
			return "xmlns"
		}
		return "xmlns:" + a.Name
	case dom.NamespaceXLink:
		return "xlink:" + a.Name
	}
	return a.QualifiedName()
}

// linkSheet writes the href of a <link rel=stylesheet>: the sheet is
// saved (its text fetched again, the CSSOM serialization as fallback).
func (c *snapCollector) linkSheet(n *dom.Node, an, raw string) {
	abs, frag := c.resolve(raw)
	r := c.snap.addRes(abs, netload.DestStyle, true, 0)
	if r == nil {
		c.plainAttr(an, abs+frag)
		return
	}
	if r.cssText == "" {
		if sl := c.ds.sheets[n]; sl != nil && sl.sheet != nil {
			if t := sl.sheet.CSSText(); len(t) <= saveMaxCSSText {
				r.cssText, r.cssBase = t, sl.sheet.BaseURL
				if r.cssBase == "" {
					r.cssBase = abs
				}
			}
		}
	}
	c.doc.w(" " + an + `="`)
	c.doc.piece(savePiece{kind: pRes, s: abs + frag, attr: true})
	c.doc.w(`"`)
}

// styleContent writes the CSS of a <style> element: its text, or the
// CSSOM serialization of its sheet when the text is empty and rules were
// inserted by script (CSS-in-JS libraries).
func (c *snapCollector) styleContent(n *dom.Node) {
	text := n.TextContent()
	if strings.TrimSpace(text) == "" && c.ds.res != nil && n.ContainingShadowRoot() == nil {
		for _, o := range c.ds.res.SheetOwners() {
			if o.Node == n && o.Inline && o.Sheet != nil && len(o.Sheet.Rules) > 0 {
				text = o.Sheet.CSSText()
				break
			}
		}
	}
	if len(text) > saveMaxCSSText {
		text = text[:saveMaxCSSText]
	}
	c.collectCSS(text, c.base.String(), 0)
	c.doc.piece(savePiece{kind: pCSS, s: text, base: c.base.String()})
}

// docAdoptedSheets writes document.adoptedStyleSheets as <style>
// elements at the end of <head> (after the document's own sheets, where
// they apply in the cascade).
func (c *snapCollector) docAdoptedSheets() {
	r := c.ds.res
	if r == nil {
		return
	}
	all := r.Sheets()
	own := len(r.SheetOwners())
	if own > len(all) {
		return
	}
	c.sheetsAsStyle(all[own:])
}

// adoptedShadowSheets writes a shadow root's adoptedStyleSheets as
// <style> elements at the start of its template: ScopeSheets lists the
// root's own <style>/<link> sheets first, then the adopted ones.
func (c *snapCollector) adoptedShadowSheets(root *dom.Node) {
	r := c.ds.res
	if r == nil {
		return
	}
	all := r.ScopeSheets(root)
	own := 0
	for _, n := range style.ScopeStyleSheetNodes(root) {
		if n.LocalName == "link" {
			if r.ShadowStyleSheet(n) != nil {
				own++
			}
		} else if t, ok := n.GetAttribute("type"); !ok || t == "" || strings.EqualFold(strings.TrimSpace(t), "text/css") {
			own++
		}
	}
	if own > len(all) {
		return
	}
	c.sheetsAsStyle(all[own:])
}

func (c *snapCollector) sheetsAsStyle(sheets []*css.Stylesheet) {
	for _, s := range sheets {
		if s == nil || s.Disabled {
			continue
		}
		text := s.CSSText()
		if len(text) > saveMaxCSSText {
			continue
		}
		base := s.BaseURL
		if base == "" {
			base = c.base.String()
		}
		// one file per sheet, linked from every tree that adopts it (a
		// component's shadow roots share their sheets)
		r := c.snap.gen[s]
		if r == nil {
			if len(c.snap.order) >= saveMaxResources {
				continue
			}
			k := len(c.snap.gen) + 1
			r = &saveRes{url: "cid:sheet-" + itoa(k) + "@" + brand.ID, css: true, data: []byte(text), ctype: "text/css",
				ok: true, cssBase: base, gen: "adopted-" + itoa(k) + ".css"}
			if c.snap.gen == nil {
				c.snap.gen = map[*css.Stylesheet]*saveRes{}
			}
			c.snap.gen[s] = r
			c.snap.res[r.url] = r
			c.snap.order = append(c.snap.order, r.url)
			c.collectCSS(text, base, 0)
		}
		c.doc.w(`<link rel="stylesheet" data-adopted="" href="`)
		c.doc.piece(savePiece{kind: pRes, s: r.url, attr: true})
		c.doc.w(`">`)
	}
}

// canvas writes a <canvas> as an <img> of its current pixels (PNG data:
// URL) with the canvas's attributes; false when there is no bitmap.
func (c *snapCollector) canvas(n *dom.Node) bool {
	img := c.ds.win.CanvasBitmap(n)
	if img == nil {
		return false
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 || b.Dx()*b.Dy() > saveMaxCanvasPx {
		return false
	}
	data := encodePNG(img)
	if data == nil || len(data) > saveMaxCanvasPNG {
		return false
	}
	c.doc.w("<img")
	hasW, hasH := false, false
	for _, a := range n.Attrs {
		an := attrName(a)
		l := strings.ToLower(an)
		if strings.HasPrefix(l, "on") {
			continue
		}
		hasW = hasW || l == "width"
		hasH = hasH || l == "height"
		if l == "style" {
			c.cssAttr(an, a.Value)
			continue
		}
		c.plainAttr(an, a.Value)
	}
	if !hasW {
		c.plainAttr("width", itoa(b.Dx()))
	}
	if !hasH {
		c.plainAttr("height", itoa(b.Dy()))
	}
	c.doc.w(` data-canvas="" src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(data) + `">`)
	return true
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// frameSrc writes the src of a frame: its document is saved too (a
// pFrame piece), else the absolute URL of its src attribute.
func (c *snapCollector) frameSrc(n *dom.Node) {
	child := c.ds.frames[n]
	if child != nil && child.doc != nil && !child.unloaded && !child.viewSource && child.ipage == nil &&
		!isInternalPage(child.url) && c.depth+1 < saveMaxFrameDepth && len(c.snap.docs) < saveMaxFrames {
		idx := c.snap.serializeDoc(child, c.depth+1)
		c.doc.w(` src="`)
		c.doc.piece(savePiece{kind: pFrame, frame: idx, attr: true})
		c.doc.w(`"`)
		return
	}
	if v, ok := n.GetAttribute("src"); ok {
		c.linkAttr("src", v)
	}
}

// ---- escaping ----

func escapeText(s string) string {
	if !strings.ContainsAny(s, "&<>\u00a0") {
		return s
	}
	return textEscaper.Replace(s)
}

func escapeAttr(s string) string {
	if !strings.ContainsAny(s, "&\"<>\u00a0") {
		return s
	}
	return attrEscaper.Replace(s)
}

var (
	textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\u00a0", "&nbsp;")
	attrEscaper = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;", "\u00a0", "&nbsp;")
)

// addLoadedFonts adds the URLs of the web fonts ds fetched successfully.
func (ds *docState) addLoadedFonts(m map[string]bool) {
	if ds.wfonts == nil || m == nil {
		return
	}
	for k, ff := range ds.wfonts.fetches {
		if ff != nil && ff.done && ff.err == nil && len(m) < saveMaxResources {
			m[stripFrag(k)] = true
		}
	}
}

// escapeRawText keeps the text of a raw text element (<style>, <xmp>...)
// from ending it early: "</tag" in any letter case becomes "<\/tag", which
// an HTML parser does not take for an end tag (and CSS reads as "</tag").
func escapeRawText(s, tag string) string {
	out := []byte(nil)
	last := 0
	for i := 0; i+2+len(tag) <= len(s); i++ {
		if s[i] != '<' || s[i+1] != '/' || !strings.EqualFold(s[i+2:i+2+len(tag)], tag) {
			continue
		}
		out = append(out, s[last:i+1]...)
		out = append(out, '\\')
		last = i + 1
	}
	if out == nil {
		return s
	}
	return string(append(out, s[last:]...))
}
