package webapi

import (
	"strconv"
	"strings"

	"browser/dom"
	"browser/html"
	"browser/js"
	"browser/xml"
)

// serializeChildren implements the innerHTML getter (HTML or XML
// serialization depending on the node document).
func (w *Window) serializeChildren(n *dom.Node) string {
	if n.OwnerDocument != nil && !n.OwnerDocument.IsHTML {
		var b strings.Builder
		target := n
		if n.TemplateContent != nil {
			target = n.TemplateContent
		}
		serializeXMLChildren(&b, target)
		return b.String()
	}
	return html.SerializeChildren(n)
}

func (w *Window) serializeNode(n *dom.Node) string {
	if n.OwnerDocument != nil && !n.OwnerDocument.IsHTML {
		return XMLString(n)
	}
	return html.Serialize(n)
}

// setInnerXML implements innerHTML for elements of XML documents.
func (w *Window) setInnerXML(n *dom.Node, s string) error {
	frag, err := parseXMLFragment(n, s)
	if err != nil {
		return err
	}
	return n.ReplaceChildren(frag)
}

// parseXMLFragment implements the HTML "XML fragment parsing algorithm"
// for context element n: s is parsed as the content of a wrapper element
// declaring the namespace prefixes and the default namespace in scope at
// n, and the result is a fragment of n's document.
func parseXMLFragment(n *dom.Node, s string) (*dom.Node, error) {
	src := `<__wrap` + inScopeNamespaceDecls(n) + `>` + s + `</__wrap>`
	d := dom.NewXMLDocument()
	var abort func() bool
	if n.OwnerDocument != nil {
		d.SetBudget(n.OwnerDocument.Budget())
		abort = n.OwnerDocument.InterruptHook
	}
	d, err := xml.ParseString(src, xml.Options{Document: d, Abort: abort})
	if err != nil {
		if b := d.Budget(); b != nil {
			b.Discard(&d.Node)
		}
		return nil, DOMErr("SyntaxError", "The provided markup is not well-formed XML.")
	}
	root := d.DocumentElement()
	frag := n.OwnerDocument.CreateDocumentFragment()
	for c := root.FirstChild; c != nil; c = root.FirstChild {
		c.Remove()
		an, err := n.OwnerDocument.AdoptNode(c)
		if err != nil {
			return nil, err
		}
		frag.AppendChild(an)
	}
	return frag, nil
}

// inScopeNamespaceDecls returns xmlns attributes declaring the default
// namespace and the prefixes in scope at element n (nearest wins).
func inScopeNamespaceDecls(n *dom.Node) string {
	var b strings.Builder
	seen := map[string]bool{}
	bind := func(prefix, ns string) {
		if seen[prefix] || prefix == "xml" || prefix == "xmlns" || (prefix != "" && ns == "") {
			return
		}
		seen[prefix] = true
		if prefix == "" {
			b.WriteString(` xmlns="` + escapeXMLAttr(ns) + `"`)
		} else {
			b.WriteString(` xmlns:` + prefix + `="` + escapeXMLAttr(ns) + `"`)
		}
	}
	for e, i := n, 0; e != nil && e.Type == dom.ElementNode && i < 1024 && len(seen) < 256; e, i = e.Parent, i+1 {
		// an element's xmlns attributes win over its own name
		for _, a := range e.Attrs {
			if a.Namespace != dom.NamespaceXMLNS {
				continue
			}
			if a.Prefix == "" && a.Name == "xmlns" {
				bind("", a.Value)
			} else if a.Prefix == "xmlns" {
				bind(a.Name, a.Value)
			}
		}
		bind(e.Prefix, e.Namespace)
	}
	return b.String()
}

// XMLString serializes n with the DOM Parsing "XML serialization"
// algorithm (require well-formed false), as used by
// XMLSerializer.serializeToString and the outerHTML getter of nodes in
// XML documents.
func XMLString(n *dom.Node) string {
	var b strings.Builder
	s := newXMLSerializer(&b)
	s.node(n, "", s.root, 0)
	return b.String()
}

// serializeXMLChildren appends the XML serialization of n's children (the
// innerHTML getter of nodes in XML documents) to b. The children share one
// serialization (one prefix index), starting with no default namespace.
func serializeXMLChildren(b *strings.Builder, n *dom.Node) {
	s := newXMLSerializer(b)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s.node(c, "", s.root, 0)
	}
}

// maxXMLSerializeDepth bounds the tree depth the XML serializer descends;
// deeper subtrees are omitted.
const maxXMLSerializeDepth = 1000

// xmlSerializer holds the state shared by one run of the XML
// serialization algorithm. Namespaces are strings with "" standing for
// null (the DOM stores no namespace as ""); likewise for prefixes.
type xmlSerializer struct {
	b           *strings.Builder
	prefixIndex int // the "prefix index" for generated ns1, ns2, ... prefixes
	root        *nsPrefixMap
}

func newXMLSerializer(b *strings.Builder) *xmlSerializer {
	s := &xmlSerializer{b: b, prefixIndex: 1, root: &nsPrefixMap{}}
	s.root.add(dom.NamespaceXML, "xml")
	return s
}

// nsPrefixMap is the spec's "namespace prefix map": namespace -> list of
// prefixes, the most recent last. Each element gets a child map that
// shares its parent's storage and copies it (the map, then each touched
// list) only when it adds an entry, so elements that declare nothing cost
// nothing ("copy a namespace prefix map" made copy-on-write).
type nsPrefixMap struct {
	m     map[string]*nsPrefixList
	bound map[string]struct{} // every prefix in m, whatever its namespace
	owned bool                // m and bound belong to this map (not shared with the parent)
}

type nsPrefixList struct {
	prefixes []string
	set      map[string]struct{} // lazy index of prefixes for long lists
	owner    *nsPrefixMap        // the map that may append in place
}

func (p *nsPrefixMap) child() *nsPrefixMap { return &nsPrefixMap{m: p.m, bound: p.bound} }

// add implements "add a string prefix to a namespace prefix map".
func (p *nsPrefixMap) add(ns, prefix string) {
	if !p.owned {
		m := make(map[string]*nsPrefixList, len(p.m)+1)
		for k, v := range p.m {
			m[k] = v
		}
		bound := make(map[string]struct{}, len(p.bound)+1)
		for k := range p.bound {
			bound[k] = struct{}{}
		}
		p.m, p.bound, p.owned = m, bound, true
	}
	p.bound[prefix] = struct{}{}
	l := p.m[ns]
	if l == nil || l.owner != p {
		nl := &nsPrefixList{owner: p}
		if l != nil {
			nl.prefixes = make([]string, len(l.prefixes), len(l.prefixes)+1)
			copy(nl.prefixes, l.prefixes)
		}
		p.m[ns] = nl
		l = nl
	}
	l.prefixes = append(l.prefixes, prefix)
	if l.set != nil {
		l.set[prefix] = struct{}{}
	}
}

// found implements "prefix is found in a namespace prefix map given ns".
func (p *nsPrefixMap) found(prefix, ns string) bool {
	l := p.m[ns]
	if l == nil {
		return false
	}
	if len(l.prefixes) <= 8 {
		for _, q := range l.prefixes {
			if q == prefix {
				return true
			}
		}
		return false
	}
	if l.set == nil {
		// Only a cache: lists are never appended to once shared, so it
		// stays valid; the owner keeps it current on append.
		l.set = make(map[string]struct{}, len(l.prefixes))
		for _, q := range l.prefixes {
			l.set[q] = struct{}{}
		}
	}
	_, ok := l.set[prefix]
	return ok
}

// preferred implements "retrieve a preferred prefix string": ok is false
// for the spec's null result.
func (p *nsPrefixMap) preferred(preferred, ns string) (string, bool) {
	l := p.m[ns]
	if l == nil || len(l.prefixes) == 0 {
		return "", false
	}
	if preferred != "" && p.found(preferred, ns) {
		return preferred, true
	}
	return l.prefixes[len(l.prefixes)-1], true
}

// generatePrefix implements "generate a prefix". As specified (and as
// tested by WPT), it does not check for collisions with existing prefixes.
func (s *xmlSerializer) generatePrefix(m *nsPrefixMap, ns string) string {
	p := "ns" + strconv.Itoa(s.prefixIndex)
	s.prefixIndex++
	m.add(ns, p)
	return p
}

var (
	xmlTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	xmlAttrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "\t", "&#x9;", "\n", "&#xA;", "\r", "&#xD;")
)

func escapeXMLText(s string) string { return xmlTextEscaper.Replace(s) }

// escapeXMLAttr implements "serializing an attribute value" (also
// escaping ">", as browsers do).
func escapeXMLAttr(s string) string { return xmlAttrEscaper.Replace(s) }

// node runs the XML serialization algorithm for n given the context
// namespace ns and namespace prefix map m.
func (s *xmlSerializer) node(n *dom.Node, ns string, m *nsPrefixMap, depth int) {
	if depth > maxXMLSerializeDepth {
		return
	}
	b := s.b
	switch n.Type {
	case dom.ElementNode:
		s.element(n, ns, m, depth)
	case dom.DocumentNode, dom.DocumentFragmentNode:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			s.node(c, ns, m, depth+1)
		}
	case dom.DocumentTypeNode:
		// Browsers (and WPT xml-serialization.xhtml) always use double
		// quotes, even around ids containing '"'.
		b.WriteString("<!DOCTYPE " + n.Name)
		if n.PublicID != "" {
			b.WriteString(` PUBLIC "` + n.PublicID + `"`)
		} else if n.SystemID != "" {
			b.WriteString(" SYSTEM")
		}
		if n.SystemID != "" {
			b.WriteString(` "` + n.SystemID + `"`)
		}
		b.WriteString(">")
	case dom.TextNode:
		b.WriteString(escapeXMLText(n.Data))
	case dom.CDATASectionNode:
		b.WriteString("<![CDATA[" + n.Data + "]]>")
	case dom.CommentNode:
		b.WriteString("<!--" + n.Data + "-->")
	case dom.ProcessingInstructionNode:
		b.WriteString("<?" + n.Target + " " + n.Data + "?>")
	}
	// Attr (and anything else): the empty string.
}

// isXMLSerializerVoid reports whether an HTML-namespace element with this
// local name and no children serializes as "<x />" (the DOM Parsing list).
func isXMLSerializerVoid(local string) bool {
	switch local {
	case "area", "base", "basefont", "bgsound", "br", "col", "embed", "frame", "hr", "img",
		"input", "keygen", "link", "menuitem", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

// element implements "XML serializing an Element node".
func (s *xmlSerializer) element(n *dom.Node, namespace string, parent *nsPrefixMap, depth int) {
	b := s.b
	ignoreNSDef := false
	m := parent.child()
	var local map[string]string // the "local prefixes map" (allocated on demand)
	localDefault, hasLocalDefault := s.recordNamespaces(n, m, &local)
	inherited := namespace
	ns := n.Namespace
	var qname string
	if inherited == ns {
		if hasLocalDefault {
			ignoreNSDef = true
		}
		if ns == dom.NamespaceXML {
			qname = "xml:" + n.LocalName
		} else {
			qname = n.LocalName
		}
		b.WriteString("<" + qname)
	} else {
		prefix := n.Prefix
		cand, ok := m.preferred(prefix, ns)
		if prefix == "xmlns" {
			cand, ok = prefix, true
		}
		switch {
		case ok: // found a suitable namespace prefix
			qname = cand + ":" + n.LocalName
			if hasLocalDefault && localDefault != dom.NamespaceXML {
				inherited = localDefault // "" is null
			}
			b.WriteString("<" + qname)
		case prefix != "":
			if _, dup := local[prefix]; dup {
				prefix = s.generatePrefix(m, ns)
			}
			m.add(ns, prefix)
			qname = prefix + ":" + n.LocalName
			b.WriteString("<" + qname + " xmlns:" + prefix + `="` + escapeXMLAttr(ns) + `"`)
			if hasLocalDefault {
				inherited = localDefault
			}
		case !hasLocalDefault || localDefault != ns:
			ignoreNSDef = true
			qname = n.LocalName
			inherited = ns
			b.WriteString("<" + qname + ` xmlns="` + escapeXMLAttr(ns) + `"`)
		default:
			qname = n.LocalName
			inherited = ns
			b.WriteString("<" + qname)
		}
	}
	s.attributes(n, m, &local, ignoreNSDef)
	if n.FirstChild == nil {
		if ns == dom.NamespaceHTML && isXMLSerializerVoid(n.LocalName) {
			b.WriteString(" />")
			return
		}
		if ns != dom.NamespaceHTML {
			b.WriteString("/>")
			return
		}
	}
	b.WriteString(">")
	kids := n.FirstChild
	if ns == dom.NamespaceHTML && n.LocalName == "template" && n.TemplateContent != nil {
		kids = n.TemplateContent.FirstChild
		depth++ // the template contents fragment
	}
	for c := kids; c != nil; c = c.NextSibling {
		s.node(c, inherited, m, depth+1)
	}
	b.WriteString("</" + qname + ">")
}

// recordNamespaces implements "recording the namespace information" for
// n's attributes: it returns the local default namespace (ok false for
// null).
func (s *xmlSerializer) recordNamespaces(n *dom.Node, m *nsPrefixMap, local *map[string]string) (def string, ok bool) {
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if a.Namespace != dom.NamespaceXMLNS {
			continue
		}
		if a.Prefix == "" {
			def, ok = a.Value, true
			continue
		}
		prefixDef, nsDef := a.Name, a.Value // nsDef "" is null
		if nsDef == dom.NamespaceXML || m.found(prefixDef, nsDef) {
			continue
		}
		m.add(nsDef, prefixDef)
		setLocalPrefix(local, prefixDef, nsDef)
	}
	return def, ok
}

func setLocalPrefix(local *map[string]string, prefix, ns string) {
	if *local == nil {
		*local = map[string]string{}
	}
	(*local)[prefix] = ns
}

// attributes implements "XML serialization of the attributes of an
// Element" (require well-formed false, so no localname set is kept).
func (s *xmlSerializer) attributes(n *dom.Node, m *nsPrefixMap, local *map[string]string, ignoreNSDef bool) {
	b := s.b
	for i := range n.Attrs {
		a := &n.Attrs[i]
		attrNS := a.Namespace
		cand, hasCand := "", false
		if attrNS != "" {
			prefix := a.Prefix
			cand, hasCand = m.preferred(prefix, attrNS)
			if attrNS == dom.NamespaceXMLNS {
				if a.Value == dom.NamespaceXML {
					continue
				}
				if prefix == "" && ignoreNSDef {
					continue
				}
				if prefix != "" {
					// skip a prefix definition made exactly on an ancestor
					lv, in := (*local)[a.Name]
					if (!in || lv != a.Value) && m.found(a.Name, a.Value) {
						continue
					}
				}
				if prefix == "xmlns" {
					cand, hasCand = "xmlns", true
				}
			} else if !hasCand {
				// The spec only checks the local prefixes map; like Chrome
				// (WPT "...same prefix declared in an ancestor element") a
				// prefix bound to any namespace in scope is not reused, so
				// e.g. xml: or an ancestor's p: is never redeclared.
				if _, in := m.bound[prefix]; prefix != "" && !in {
					cand = prefix
				} else {
					cand = s.generatePrefix(m, attrNS)
				}
				hasCand = true
				m.add(attrNS, cand)
				setLocalPrefix(local, cand, attrNS)
				b.WriteString(" xmlns:" + cand + `="` + escapeXMLAttr(attrNS) + `"`)
			}
		}
		if attrNS == "" && a.Name == "xmlns" {
			// Compat (Firefox; WPT "Drop inconsistent xmlns=... by
			// matching on local name"): a null-namespace attribute named
			// xmlns would turn into a namespace declaration on reparse.
			continue
		}
		b.WriteByte(' ')
		if hasCand {
			b.WriteString(cand + ":")
		}
		b.WriteString(a.Name + `="` + escapeXMLAttr(a.Value) + `"`)
	}
}

// installParsers defines DOMParser, XMLSerializer and DOMImplementation.
func (w *Window) installParsers() {
	w.installImplementation()
	dp := w.DefineClass("DOMParser", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&struct{ dp bool }{true})
		return js.Undefined
	}, 0)
	dp.Method("parseFromString", 2, func(c *Call) js.Value {
		c.Need(2)
		src := w.ttValue(c, c.Arg(0), ttHTML, false, "DOMParser parseFromString", ttExecErr("DOMParser", "parseFromString")) // trustedtypes.go
		typ := c.Str(1)
		switch typ {
		case "text/html":
			d, _ := html.ParseChecked(src, w.scriptParseOptions(w.doc.URL)) // interruptible, budgeted
			d.ScriptingEnabled = false
			d.ReadyState = "complete"
			return w.Wrap(&d.Node)
		case "text/xml", "application/xml", "application/xhtml+xml", "image/svg+xml":
			xd := dom.NewXMLDocument()
			xd.SetBudget(w.domBudget())
			d, err := xml.ParseString(src, xml.Options{Document: xd, URL: w.doc.URL, ContentType: typ, Abort: w.doc.InterruptHook})
			if err != nil {
				if b := xd.Budget(); b != nil {
					b.Discard(&xd.Node)
				}
				// parsererror document
				d = dom.NewXMLDocument()
				d.URL = w.doc.URL
				d.ContentType = typ
				pe := d.NewElement("http://www.mozilla.org/newlayout/xml/parsererror.xml", "parsererror")
				pe.AppendChild(d.CreateTextNode(err.Error()))
				d.AppendChild(pe)
			}
			return w.Wrap(&d.Node)
		}
		c.TypeError("The provided value '%s' is not a valid enum value of type DOMParserSupportedType.", typ)
		return js.Undefined
	})
	xs := w.DefineClass("XMLSerializer", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&struct{ xs bool }{true})
		return js.Undefined
	}, 0)
	xs.Method("serializeToString", 1, func(c *Call) js.Value {
		c.Need(1)
		if _, ok := ArgHost[*attrHost](c, 0); ok {
			return Str("") // Attr nodes serialize as the empty string
		}
		n := c.NodeArg(0)
		return Str(XMLString(n))
	})
}
