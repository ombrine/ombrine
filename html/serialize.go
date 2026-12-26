package html

import (
	"strings"

	"browser/dom"
)

// Serialize returns the HTML serialization of n itself (outerHTML for
// elements; for a Document or DocumentFragment, the serialization of its
// children; for text/comment/PI/doctype nodes, their markup).
func Serialize(n *dom.Node) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	switch n.Type {
	case dom.DocumentNode, dom.DocumentFragmentNode:
		sb.Grow(childrenSizeHint(n))
		serializeChildren(&sb, n)
	default:
		sb.Grow(nodeSizeHint(n))
		serializeNode(&sb, n)
	}
	return sb.String()
}

// SerializeChildren returns the HTML fragment serialization of n's
// children (innerHTML). For <template> the template contents are used.
func SerializeChildren(n *dom.Node) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	sb.Grow(childrenSizeHint(n))
	serializeChildren(&sb, n)
	return sb.String()
}

// childrenSizeHint estimates the length of n's children serialization
// (escaping aside), so that the builder is allocated once instead of
// growing by doubling: scripts read innerHTML of large subtrees in event
// handlers (amazon.fr: ~0.6 GB of builder growth per run).
func childrenSizeHint(n *dom.Node) int {
	const maxHint = 64 << 20
	root := childrenRoot(n)
	size := 0
	for c := root.FirstChild; c != nil && size < maxHint; {
		switch c.Type {
		case dom.ElementNode:
			size += 2*len(c.LocalName) + 5
			for i := range c.Attrs {
				size += len(c.Attrs[i].Name) + len(c.Attrs[i].Value) + 4
			}
		default:
			size += len(c.Data) + 7
		}
		if c.FirstChild != nil {
			c = c.FirstChild
			continue
		}
		for c != nil && c != root && c.NextSibling == nil {
			c = c.Parent
		}
		if c == root || c == nil {
			break
		}
		c = c.NextSibling
	}
	return min(size+size/16, maxHint)
}

// nodeSizeHint estimates the outer serialization length of n so Serialize
// allocates its builder once rather than growing by doubling.
func nodeSizeHint(n *dom.Node) int {
	const maxHint = 64 << 20
	size := 0
	switch n.Type {
	case dom.ElementNode:
		size = 2*len(n.LocalName) + 5
		for i := range n.Attrs {
			size += len(n.Attrs[i].Name) + len(n.Attrs[i].Value) + 4
		}
		if !serializesAsVoid(n) {
			size += childrenSizeHint(n)
		}
	case dom.DocumentTypeNode:
		size = len(n.Name) + 12
	case dom.ProcessingInstructionNode:
		size = len(n.Target) + len(n.Data) + 5
	default:
		size = len(n.Data) + 7
	}
	return min(size+size/16, maxHint)
}

func serializesAsVoid(n *dom.Node) bool {
	return n.Type == dom.ElementNode && n.Namespace == dom.NamespaceHTML && dom.IsVoidElement(n.LocalName)
}

func tagNameFor(n *dom.Node) string {
	switch n.Namespace {
	case dom.NamespaceHTML, dom.NamespaceSVG, dom.NamespaceMathML:
		return n.LocalName
	}
	return n.QualifiedName()
}

func childrenRoot(n *dom.Node) *dom.Node {
	if n.Type == dom.ElementNode && n.Namespace == dom.NamespaceHTML && n.LocalName == "template" && n.TemplateContent != nil {
		return n.TemplateContent
	}
	return n
}

func writeStartTag(sb *strings.Builder, n *dom.Node) {
	sb.WriteByte('<')
	sb.WriteString(tagNameFor(n))
	for _, a := range n.Attrs {
		sb.WriteByte(' ')
		switch a.Namespace {
		case "":
			sb.WriteString(a.Name)
		case dom.NamespaceXML:
			sb.WriteString("xml:")
			sb.WriteString(a.Name)
		case dom.NamespaceXMLNS:
			if a.Name == "xmlns" {
				sb.WriteString("xmlns")
			} else {
				sb.WriteString("xmlns:")
				sb.WriteString(a.Name)
			}
		case dom.NamespaceXLink:
			sb.WriteString("xlink:")
			sb.WriteString(a.Name)
		default:
			sb.WriteString(a.QualifiedName())
		}
		sb.WriteString(`="`)
		escapeString(sb, a.Value, true)
		sb.WriteByte('"')
	}
	if is := n.IsValue(); is != "" && !n.HasAttribute("is") {
		sb.WriteString(` is="`)
		escapeString(sb, is, true)
		sb.WriteByte('"')
	}
	sb.WriteByte('>')
}

func isRawTextParent(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "style", "script", "xmp", "iframe", "noembed", "noframes", "plaintext":
		return true
	case "noscript":
		return n.OwnerDocument != nil && n.OwnerDocument.ScriptingEnabled
	}
	return false
}

// writeLeaf serializes a non-element node.
func writeLeaf(sb *strings.Builder, n *dom.Node) {
	switch n.Type {
	case dom.TextNode, dom.CDATASectionNode:
		if isRawTextParent(n.Parent) {
			sb.WriteString(n.Data)
		} else {
			escapeString(sb, n.Data, false)
		}
	case dom.CommentNode:
		sb.WriteString("<!--")
		sb.WriteString(n.Data)
		sb.WriteString("-->")
	case dom.ProcessingInstructionNode:
		sb.WriteString("<?")
		sb.WriteString(n.Target)
		sb.WriteByte(' ')
		sb.WriteString(n.Data)
		sb.WriteString("?>")
	case dom.DocumentTypeNode:
		sb.WriteString("<!DOCTYPE ")
		sb.WriteString(n.Name)
		sb.WriteByte('>')
	}
}

// serializeNode writes the outer serialization of n.
func serializeNode(sb *strings.Builder, n *dom.Node) {
	if n.Type != dom.ElementNode {
		writeLeaf(sb, n)
		return
	}
	writeStartTag(sb, n)
	if serializesAsVoid(n) {
		return
	}
	serializeChildren(sb, n)
	sb.WriteString("</")
	sb.WriteString(tagNameFor(n))
	sb.WriteByte('>')
}

// SerializeOptions are the getHTML() options.
type SerializeOptions struct {
	// SerializableShadowRoots includes shadow roots whose serializable
	// flag is set.
	SerializableShadowRoots bool
	// ShadowRoots lists further shadow roots to include.
	ShadowRoots []*dom.Node
}

// GetHTML implements Element/ShadowRoot.getHTML(options): the children of n
// serialized with the given shadow roots as declarative shadow roots
// (<template shadowrootmode=...>).
func GetHTML(n *dom.Node, opts SerializeOptions) string {
	if n == nil {
		return ""
	}
	var sb strings.Builder
	sb.Grow(childrenSizeHint(n))
	serializeChildrenOpts(&sb, n, &opts)
	return sb.String()
}

func (o *SerializeOptions) includes(sr *dom.Node) bool {
	if o == nil || sr == nil {
		return false
	}
	if o.SerializableShadowRoots && sr.Shadow().Serializable {
		return true
	}
	for _, x := range o.ShadowRoots {
		if x == sr {
			return true
		}
	}
	return false
}

func writeShadowTemplate(sb *strings.Builder, sh *dom.ShadowRoot) {
	sb.WriteString(`<template shadowrootmode="`)
	sb.WriteString(sh.Mode.String())
	sb.WriteByte('"')
	if sh.DelegatesFocus {
		sb.WriteString(` shadowrootdelegatesfocus=""`)
	}
	if sh.Serializable {
		sb.WriteString(` shadowrootserializable=""`)
	}
	if sh.Clonable {
		sb.WriteString(` shadowrootclonable=""`)
	}
	sb.WriteByte('>')
}

// serializeChildren is iterative so that deep trees cannot overflow the stack.
func serializeChildren(sb *strings.Builder, n *dom.Node) { serializeChildrenOpts(sb, n, nil) }

func serializeChildrenOpts(sb *strings.Builder, n *dom.Node, opts *SerializeOptions) {
	if serializesAsVoid(n) {
		return
	}
	type frame struct {
		el   *dom.Node // element whose end tag is pending (nil for the root)
		next *dom.Node // next child to serialize
		tmpl bool      // a declarative shadow root template: end tag </template>
	}
	var stackBuf [16]frame
	stackBuf[0] = frame{nil, childrenRoot(n).FirstChild, false}
	stack := stackBuf[:1]
	if opts != nil && n.Type == dom.ElementNode {
		if sr := n.ShadowRoot(); opts.includes(sr) {
			writeShadowTemplate(sb, sr.Shadow())
			stack = append(stack, frame{nil, sr.FirstChild, true})
		}
	}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		c := top.next
		if c == nil {
			if top.tmpl {
				sb.WriteString("</template>")
			} else if top.el != nil {
				sb.WriteString("</")
				sb.WriteString(tagNameFor(top.el))
				sb.WriteByte('>')
			}
			stack = stack[:len(stack)-1]
			continue
		}
		top.next = c.NextSibling
		if c.Type != dom.ElementNode {
			writeLeaf(sb, c)
			continue
		}
		writeStartTag(sb, c)
		if serializesAsVoid(c) {
			continue
		}
		stack = append(stack, frame{c, childrenRoot(c).FirstChild, false})
		if opts != nil {
			if sr := c.ShadowRoot(); opts.includes(sr) {
				writeShadowTemplate(sb, sr.Shadow())
				stack = append(stack, frame{nil, sr.FirstChild, true})
			}
		}
	}
}

// escapeString implements "escaping a string" (attribute mode escapes '"').
func escapeString(sb *strings.Builder, s string, attr bool) {
	last := 0
	for i := 0; i < len(s); i++ {
		var rep string
		switch s[i] {
		case '&':
			rep = "&amp;"
		case '<':
			rep = "&lt;"
		case '>':
			rep = "&gt;"
		case '"':
			if !attr {
				continue
			}
			rep = "&quot;"
		case 0xC2:
			if i+1 < len(s) && s[i+1] == 0xA0 {
				sb.WriteString(s[last:i])
				sb.WriteString("&nbsp;")
				i++
				last = i + 1
			}
			continue
		default:
			continue
		}
		sb.WriteString(s[last:i])
		sb.WriteString(rep)
		last = i + 1
	}
	sb.WriteString(s[last:])
}

// EscapeText escapes s for use as HTML text content.
func EscapeText(s string) string {
	var sb strings.Builder
	escapeString(&sb, s, false)
	return sb.String()
}

// EscapeAttr escapes s for use inside a double-quoted attribute value.
func EscapeAttr(s string) string {
	var sb strings.Builder
	escapeString(&sb, s, true)
	return sb.String()
}
