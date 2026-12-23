// Package dom implements the DOM tree (WHATWG DOM Standard) as plain Go
// structs: nodes, documents, elements, attributes, character data, tree
// mutation algorithms, mutation observation, live ranges, traversal and a
// Go-side event dispatch implementation.
//
// The package has no JavaScript knowledge. The JS binding layer (webapi)
// wraps these structs (Node.Wrapper is reserved for it), the layout engine
// reads them (Node.LayoutData is reserved for it) and the css package matches
// selectors against them through ElementAdapter.
//
// Strings are Go UTF-8 strings. DOM APIs that take offsets (CharacterData,
// Range, Text.splitText) count UTF-16 code units, like JavaScript.
package dom

import (
	"strings"
)

// Namespaces.
const (
	NamespaceHTML   = "http://www.w3.org/1999/xhtml"
	NamespaceSVG    = "http://www.w3.org/2000/svg"
	NamespaceMathML = "http://www.w3.org/1998/Math/MathML"
	NamespaceXLink  = "http://www.w3.org/1999/xlink"
	NamespaceXML    = "http://www.w3.org/XML/1998/namespace"
	NamespaceXMLNS  = "http://www.w3.org/2000/xmlns/"
)

// NodeType is the DOM nodeType value.
type NodeType int

const (
	ElementNode               NodeType = 1
	AttributeNode             NodeType = 2 // not used for tree nodes; attributes are Attr values
	TextNode                  NodeType = 3
	CDATASectionNode          NodeType = 4
	EntityReferenceNode       NodeType = 5 // legacy
	EntityNode                NodeType = 6 // legacy
	ProcessingInstructionNode NodeType = 7
	CommentNode               NodeType = 8
	DocumentNode              NodeType = 9
	DocumentTypeNode          NodeType = 10
	DocumentFragmentNode      NodeType = 11
	NotationNode              NodeType = 12 // legacy
)

func (t NodeType) String() string {
	switch t {
	case ElementNode:
		return "Element"
	case AttributeNode:
		return "Attr"
	case TextNode:
		return "Text"
	case CDATASectionNode:
		return "CDATASection"
	case ProcessingInstructionNode:
		return "ProcessingInstruction"
	case CommentNode:
		return "Comment"
	case DocumentNode:
		return "Document"
	case DocumentTypeNode:
		return "DocumentType"
	case DocumentFragmentNode:
		return "DocumentFragment"
	}
	return "Node"
}

// Attr is one attribute of an element. Name is the attribute's local name;
// the qualified name is Prefix + ":" + Name when Prefix is non-empty.
// Namespace is "" for attributes in no namespace.
type Attr struct {
	Namespace, Prefix, Name, Value string
}

// QualifiedName returns prefix:localName (or just the local name).
func (a Attr) QualifiedName() string {
	if a.Prefix == "" {
		return a.Name
	}
	return a.Prefix + ":" + a.Name
}

// Node is a node in a DOM tree. A single struct type represents every kind of
// node; Type says which fields are meaningful.
//
// Tree links (Parent, FirstChild, ...) and Attrs are exported for fast
// read-only traversal by layout/css/webapi. Never modify them directly: use
// the mutation methods (AppendChild, SetAttribute, ...) so that validity
// checks, live ranges, mutation records and caches stay consistent.
type Node struct {
	Type NodeType

	Parent, FirstChild, LastChild, PrevSibling, NextSibling *Node

	// OwnerDocument is the node document. For a Document node it points to
	// the document itself (the JS ownerDocument getter must return null for
	// documents).
	OwnerDocument *Document

	// Element fields.
	Namespace string // NamespaceHTML, NamespaceSVG, NamespaceMathML, other, or "" (null)
	LocalName string // lowercase for HTML elements created by the parser / createElement
	Prefix    string
	Attrs     []Attr

	// Character data (Text, Comment, CDATASection, ProcessingInstruction).
	Data string
	// ProcessingInstruction target.
	Target string
	// DocumentType fields.
	Name, PublicID, SystemID string

	// Wrapper caches the JS wrapper object (owned by webapi).
	Wrapper any
	// LayoutData is owned by the layout engine.
	LayoutData any

	// TemplateContent is the template contents DocumentFragment of an HTML
	// <template> element (nil for every other node).
	TemplateContent *Node
	// Host is set on a template contents fragment and points to its template.
	Host *Node

	// State holds the dynamic element state flags (hover, focus, ...).
	// Use Document.SetHover/SetActive/SetFocus/SetTarget or SetState to
	// change it so that Version is bumped.
	State ElementState

	rare *rareData
}

// rareData holds per-node data that most nodes never need.
type rareData struct {
	events ListenerList

	classSrc   string
	classList  []string
	classValid bool
	classBloom uint64              // classBit of every class (HasClass fast rejection)
	classSet   map[string]struct{} // for long class lists
	classAt    int32               // position+1 of the class attribute last seen (attrNoNSAt)
	idAt       int32               // same for the id attribute

	adapter *ElementAdapter

	form *formState

	// script element flags (HTML "already started" etc.), used by html/engine.
	scriptAlreadyStarted bool
	parserInserted       bool

	// custom data for other packages, keyed by a string.
	userData map[string]any

	// shadow DOM (shadow.go)
	shadowRoot   *Node       // element: attached shadow root
	shadow       *ShadowRoot // shadow root node: its data
	slot         *slotData   // slot element: assignment state
	assignedSlot *Node       // slottable: assigned slot
	manualSlot   *Node       // slottable: manual slot assignment

	// custom elements
	ce *ceData
}

func (n *Node) rareData() *rareData {
	if n.rare == nil {
		n.rare = &rareData{}
	}
	return n.rare
}

// UserData returns a value previously stored with SetUserData.
func (n *Node) UserData(key string) any {
	if n.rare == nil || n.rare.userData == nil {
		return nil
	}
	return n.rare.userData[key]
}

// SetUserData attaches an arbitrary Go value to the node (nil deletes).
func (n *Node) SetUserData(key string, v any) {
	r := n.rareData()
	if v == nil {
		delete(r.userData, key)
		return
	}
	if r.userData == nil {
		r.userData = make(map[string]any)
	}
	r.userData[key] = v
}

// ScriptAlreadyStarted reports the HTML "already started" flag of a script element.
func (n *Node) ScriptAlreadyStarted() bool { return n.rare != nil && n.rare.scriptAlreadyStarted }

// SetScriptAlreadyStarted sets the HTML "already started" flag of a script element.
func (n *Node) SetScriptAlreadyStarted(v bool) { n.rareData().scriptAlreadyStarted = v }

// ParserInserted reports whether the element was inserted by the HTML parser
// (the script "parser document" non-null / form "parser inserted" flags).
func (n *Node) ParserInserted() bool { return n.rare != nil && n.rare.parserInserted }

// SetParserInserted sets the parser-inserted flag.
func (n *Node) SetParserInserted(v bool) { n.rareData().parserInserted = v }

// ---------------------------------------------------------------------------
// Type predicates

// IsElement reports whether n is an Element.
func (n *Node) IsElement() bool { return n != nil && n.Type == ElementNode }

// IsText reports whether n is a Text node (including CDATASection).
func (n *Node) IsText() bool {
	return n != nil && (n.Type == TextNode || n.Type == CDATASectionNode)
}

// IsCharacterData reports whether n is Text, CDATASection, Comment or ProcessingInstruction.
func (n *Node) IsCharacterData() bool {
	if n == nil {
		return false
	}
	switch n.Type {
	case TextNode, CDATASectionNode, CommentNode, ProcessingInstructionNode:
		return true
	}
	return false
}

// IsHTML reports whether n is an element in the HTML namespace.
func (n *Node) IsHTML() bool {
	return n != nil && n.Type == ElementNode && n.Namespace == NamespaceHTML
}

// IsHTMLElement reports whether n is an HTML element with the given local name.
func (n *Node) IsHTMLElement(local string) bool {
	return n != nil && n.Type == ElementNode && n.Namespace == NamespaceHTML && n.LocalName == local
}

// Is reports whether n is an element with namespace ns and local name local.
func (n *Node) Is(ns, local string) bool {
	return n != nil && n.Type == ElementNode && n.Namespace == ns && n.LocalName == local
}

// IsSVG reports whether n is an element in the SVG namespace.
func (n *Node) IsSVG() bool { return n != nil && n.Type == ElementNode && n.Namespace == NamespaceSVG }

// IsMathML reports whether n is an element in the MathML namespace.
func (n *Node) IsMathML() bool {
	return n != nil && n.Type == ElementNode && n.Namespace == NamespaceMathML
}

// Doc returns the node document (alias of OwnerDocument; for a Document node,
// the document itself).
func (n *Node) Doc() *Document { return n.OwnerDocument }

// AsDocument returns the Document for a Document node, nil otherwise.
func (n *Node) AsDocument() *Document {
	if n == nil || n.Type != DocumentNode {
		return nil
	}
	return n.OwnerDocument
}

// ---------------------------------------------------------------------------
// Names

// QualifiedName returns the element's qualified name (prefix:local).
func (n *Node) QualifiedName() string {
	if n.Prefix == "" {
		return n.LocalName
	}
	return n.Prefix + ":" + n.LocalName
}

// TagName returns the DOM tagName: the qualified name, ASCII-uppercased for
// HTML elements in HTML documents.
func (n *Node) TagName() string {
	q := n.QualifiedName()
	if n.Namespace == NamespaceHTML && n.OwnerDocument != nil && n.OwnerDocument.IsHTML {
		return asciiUpper(q)
	}
	return q
}

// NodeName returns the DOM nodeName.
func (n *Node) NodeName() string {
	switch n.Type {
	case ElementNode:
		return n.TagName()
	case TextNode:
		return "#text"
	case CDATASectionNode:
		return "#cdata-section"
	case ProcessingInstructionNode:
		return n.Target
	case CommentNode:
		return "#comment"
	case DocumentNode:
		return "#document"
	case DocumentTypeNode:
		return n.Name
	case DocumentFragmentNode:
		return "#document-fragment"
	}
	return ""
}

// NodeValue returns the DOM nodeValue (ok=false means null).
func (n *Node) NodeValue() (string, bool) {
	if n.IsCharacterData() {
		return n.Data, true
	}
	return "", false
}

// SetNodeValue implements the nodeValue setter.
func (n *Node) SetNodeValue(v string) {
	if n.IsCharacterData() {
		n.ReplaceData(0, n.Length(), v)
	}
}

// ---------------------------------------------------------------------------
// Navigation

// ParentElement returns the parent if it is an element.
func (n *Node) ParentElement() *Node {
	if n.Parent != nil && n.Parent.Type == ElementNode {
		return n.Parent
	}
	return nil
}

// HasChildNodes reports whether n has children.
func (n *Node) HasChildNodes() bool { return n.FirstChild != nil }

// ChildNodes returns a snapshot of the children.
func (n *Node) ChildNodes() []*Node {
	var out []*Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, c)
	}
	return out
}

// ChildCount returns the number of children.
func (n *Node) ChildCount() int {
	k := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		k++
	}
	return k
}

// ChildAt returns the i-th child or nil.
func (n *Node) ChildAt(i int) *Node {
	if i < 0 {
		return nil
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if i == 0 {
			return c
		}
		i--
	}
	return nil
}

// Index returns the node's index among its siblings.
func (n *Node) Index() int {
	i := 0
	for c := n.PrevSibling; c != nil; c = c.PrevSibling {
		i++
	}
	return i
}

// Length returns the DOM "length" of a node: UTF-16 length of data for
// character data, 0 for doctypes, otherwise the number of children.
func (n *Node) Length() int {
	switch n.Type {
	case DocumentTypeNode:
		return 0
	case TextNode, CDATASectionNode, CommentNode, ProcessingInstructionNode:
		return utf16Len(n.Data)
	}
	return n.ChildCount()
}

// Root returns the root of the node's tree (the topmost ancestor).
func (n *Node) Root() *Node {
	r := n
	for r.Parent != nil {
		r = r.Parent
	}
	return r
}

// IsConnected reports whether the node's shadow-including root is a document.
func (n *Node) IsConnected() bool {
	r := n.Root()
	if r.Type == DocumentNode {
		return true
	}
	if r.rare != nil && r.rare.shadow != nil {
		return n.ShadowIncludingRoot().Type == DocumentNode
	}
	return false
}

// FirstElementChild returns the first child element.
func (n *Node) FirstElementChild() *Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == ElementNode {
			return c
		}
	}
	return nil
}

// LastElementChild returns the last child element.
func (n *Node) LastElementChild() *Node {
	for c := n.LastChild; c != nil; c = c.PrevSibling {
		if c.Type == ElementNode {
			return c
		}
	}
	return nil
}

// NextElementSibling returns the next sibling element.
func (n *Node) NextElementSibling() *Node {
	for c := n.NextSibling; c != nil; c = c.NextSibling {
		if c.Type == ElementNode {
			return c
		}
	}
	return nil
}

// PreviousElementSibling returns the previous sibling element.
func (n *Node) PreviousElementSibling() *Node {
	for c := n.PrevSibling; c != nil; c = c.PrevSibling {
		if c.Type == ElementNode {
			return c
		}
	}
	return nil
}

// ChildElementCount returns the number of child elements.
func (n *Node) ChildElementCount() int {
	k := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == ElementNode {
			k++
		}
	}
	return k
}

// Children returns a snapshot of the child elements.
func (n *Node) Children() []*Node {
	var out []*Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == ElementNode {
			out = append(out, c)
		}
	}
	return out
}

// NextInTree returns the node following n in tree order within root
// (pre-order), or nil.
func (n *Node) NextInTree(root *Node) *Node {
	if n.FirstChild != nil {
		return n.FirstChild
	}
	return n.NextSkippingChildren(root)
}

// NextSkippingChildren returns the node following n in tree order, skipping
// n's descendants, staying within root.
func (n *Node) NextSkippingChildren(root *Node) *Node {
	for x := n; x != nil && x != root; x = x.Parent {
		if x.NextSibling != nil {
			return x.NextSibling
		}
	}
	return nil
}

// PrevInTree returns the node preceding n in tree order within root, or nil.
func (n *Node) PrevInTree(root *Node) *Node {
	if n == root {
		return nil
	}
	if p := n.PrevSibling; p != nil {
		for p.LastChild != nil {
			p = p.LastChild
		}
		return p
	}
	return n.Parent
}

// Walk visits n and its descendants in pre-order (tree order). If fn returns
// false the node's children are skipped. Walk is iterative, so arbitrarily
// deep trees are safe.
func (n *Node) Walk(fn func(*Node) bool) {
	x := n
	for x != nil {
		if fn(x) && x.FirstChild != nil {
			x = x.FirstChild
			continue
		}
		x = x.NextSkippingChildren(n)
	}
}

// Descendants calls fn for every descendant of n (not n itself) in tree
// order until fn returns false.
func (n *Node) Descendants(fn func(*Node) bool) {
	for x := n.FirstChild; x != nil; x = x.NextInTree(n) {
		if !fn(x) {
			return
		}
	}
}

// IsInclusiveAncestorOf reports whether n is other or an ancestor of other.
func (n *Node) IsInclusiveAncestorOf(other *Node) bool {
	for x := other; x != nil; x = x.Parent {
		if x == n {
			return true
		}
	}
	return false
}

// Contains implements Node.contains (inclusive descendant).
func (n *Node) Contains(other *Node) bool {
	if other == nil {
		return false
	}
	return n.IsInclusiveAncestorOf(other)
}

// isHostIncludingInclusiveAncestorOf: like inclusive ancestor, but crossing
// from a template contents fragment to its host template.
func (n *Node) isHostIncludingInclusiveAncestorOf(other *Node) bool {
	if n.FirstChild == nil && n.TemplateContent == nil && (n.rare == nil || n.rare.shadowRoot == nil) {
		return n == other // a leaf is nobody's ancestor (fast path)
	}
	for x := other; x != nil; {
		if x == n {
			return true
		}
		if x.Parent != nil {
			x = x.Parent
		} else if x.Type == DocumentFragmentNode && x.Host != nil {
			x = x.Host
		} else {
			x = nil
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Text content

// TextContent implements the textContent getter (empty for documents and
// doctypes, whose JS value is null).
func (n *Node) TextContent() string {
	switch n.Type {
	case ElementNode, DocumentFragmentNode:
		return descendantText(n)
	case TextNode, CDATASectionNode, CommentNode, ProcessingInstructionNode:
		return n.Data
	}
	return ""
}

func descendantText(n *Node) string {
	// Fast path: single text child.
	if n.FirstChild != nil && n.FirstChild == n.LastChild && n.FirstChild.IsText() {
		return n.FirstChild.Data
	}
	var sb strings.Builder
	n.Descendants(func(x *Node) bool {
		if x.IsText() {
			sb.WriteString(x.Data)
		}
		return true
	})
	return sb.String()
}

// ChildTextContent returns the concatenation of the data of n's Text children.
func (n *Node) ChildTextContent() string {
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.IsText() {
			sb.WriteString(c.Data)
		}
	}
	return sb.String()
}

// SetTextContent implements the textContent setter.
func (n *Node) SetTextContent(s string) {
	switch n.Type {
	case ElementNode, DocumentFragmentNode:
		var t *Node
		if s != "" {
			t = n.OwnerDocument.CreateTextNode(s)
		}
		n.replaceAll(t)
	case TextNode, CDATASectionNode, CommentNode, ProcessingInstructionNode:
		n.ReplaceData(0, n.Length(), s)
	}
}

// ---------------------------------------------------------------------------
// small helpers

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if 'A' <= b[j] && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func asciiUpper(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if 'a' <= b[j] && b[j] <= 'z' {
					b[j] -= 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// ASCIILower lowercases ASCII letters only.
func ASCIILower(s string) string { return asciiLower(s) }

// ASCIIUpper uppercases ASCII letters only.
func ASCIIUpper(s string) string { return asciiUpper(s) }

func isASCIIWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// SplitASCIIWhitespace splits s on ASCII whitespace, dropping empty tokens.
func SplitASCIIWhitespace(s string) []string {
	var out []string
	i := 0
	for i < len(s) {
		for i < len(s) && isASCIIWhitespace(s[i]) {
			i++
		}
		j := i
		for j < len(s) && !isASCIIWhitespace(s[j]) {
			j++
		}
		if j > i {
			out = append(out, s[i:j])
		}
		i = j
	}
	return out
}

// StripAndCollapseWhitespace strips leading/trailing ASCII whitespace and
// collapses internal runs to a single space.
func StripAndCollapseWhitespace(s string) string {
	return strings.Join(SplitASCIIWhitespace(s), " ")
}

// TrimASCIIWhitespace strips leading and trailing ASCII whitespace.
func TrimASCIIWhitespace(s string) string {
	i, j := 0, len(s)
	for i < j && isASCIIWhitespace(s[i]) {
		i++
	}
	for j > i && isASCIIWhitespace(s[j-1]) {
		j--
	}
	return s[i:j]
}
