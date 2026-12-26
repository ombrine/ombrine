package dom

import (
	"net/url"
	"strings"
	"sync"
	"weak"

	"browser/internal/whatwgurl"
)

// Attached returns the value stored in the document under key, storing
// mk() first if there is none. Other packages keep per-document caches
// here (layout's foreignObject trees): a process-wide cache keyed by a
// document's nodes would keep closed pages alive. Safe for concurrent use.
func (d *Document) Attached(key any, mk func() any) any {
	if v, ok := d.attach.Load(key); ok {
		return v
	}
	v, _ := d.attach.LoadOrStore(key, mk())
	return v
}

// QuirksMode is the document mode.
type QuirksMode int

const (
	NoQuirks QuirksMode = iota
	Quirks
	LimitedQuirks
)

func (m QuirksMode) String() string {
	switch m {
	case Quirks:
		return "quirks"
	case LimitedQuirks:
		return "limited-quirks"
	}
	return "no-quirks"
}

// Document is a DOM Document. It embeds its root Node: &d.Node is the
// document node, and all Node methods are available on *Document.
type Document struct {
	Node

	// URL is the document's address (document.URL); "about:blank" by default.
	URL string
	// ContentType is the MIME type ("text/html", "application/xhtml+xml", ...).
	ContentType string
	// IsHTML distinguishes HTML documents from XML documents.
	IsHTML bool
	// Mode is the quirks mode set by the parser from the DOCTYPE.
	Mode QuirksMode
	// CharacterSet is the document encoding name (WHATWG casing; "UTF-8" by
	// default, or the detected source encoding set by the HTML/XML parser).
	CharacterSet string
	// ReadyState is "loading", "interactive" or "complete".
	ReadyState string
	// ScriptingEnabled is the scripting flag used by the parser (<noscript>)
	// and by the serializer.
	ScriptingEnabled bool

	// Window is the event target above the document in event paths (the
	// JS Window, owned by webapi). nil if the document has no browsing context.
	Window EventTarget

	// ActivationHook, if set, is called for activation behaviors that the dom
	// package does not implement itself (link navigation, form submission,
	// label activation, ...). target is the activation target.
	ActivationHook func(target *Node, ev *Event)

	// ValidityHook, if set, reports whether form control n (input,
	// textarea, select) satisfies its constraints, for :valid/:invalid
	// (pattern, type and range checks need the script window's helpers);
	// ok false falls back to the dom's own required check.
	ValidityHook func(n *Node) (valid, ok bool)

	// Version increases monotonically on every tree, attribute, character
	// data or element state change. Read-only for other packages.
	Version uint64

	// FallbackBaseURL is the base URL of the document's creator, used
	// instead of an about:blank or about:srcdoc document URL when there is
	// no <base> element (iframe srcdoc documents use their container
	// document's base URL).
	FallbackBaseURL string

	// BaseAllowed, if set, is asked whether the href of the document's
	// first <base> element may become the base URL (the engine's Content
	// Security Policy base-uri check); refused, the base URL is the
	// document's (or fallback) URL, as HTML "set the frozen base URL"
	// does when the policy blocks it.
	BaseAllowed func(u *url.URL) bool

	observers  []observerEntry
	stateObs   []stateObserver // AddStateObserver
	unrecorded uint64          // UnrecordedVersion
	nextObsID  int
	firingRecs int

	focused *Node
	hovered *Node
	active  *Node
	target  *Node

	// modals are the modal dialogs in top layer order (toplayer.go);
	// inertAttr: an HTML element of the document had an inert attribute.
	modals    []*Node
	inertAttr bool

	// attach holds per-document values of other packages (Attached)
	attach sync.Map

	ids idIndex // id -> element map for getElementById (idindex.go)

	// selCache caches parsed selectors for the querySelector family
	// (query.go), bounded by maxSelCache entries.
	selCache map[string]selCacheEntry

	// Base URL cache: valid while the document URL and baseGen are
	// unchanged. baseGen is bumped when a <base> element is inserted or
	// removed or its href changes; hasBase records whether this document
	// ever owned a <base> element (until then no tree scan is needed).
	baseURLCache    *url.URL
	baseURLCacheGen uint64
	baseURLCacheDoc string
	baseURLCacheFB  string
	baseURLCacheOK  bool
	baseGen         uint64
	hasBase         bool

	ranges    []weak.Pointer[Range]
	iterators []weak.Pointer[NodeIterator]

	inert   *Document
	isInert bool

	selection *Selection

	signalSlots []*Node
	// OnSlotChange, if set, is called when the first slot is added to the
	// document's signal slots; webapi queues a microtask that takes them
	// with TakeSignalSlots and fires slotchange events.
	OnSlotChange func()
	// CustomElements receives custom element reaction triggers (webapi).
	CustomElements CustomElementHooks
	ceDefsAnywhere bool // a custom element was adopted into this document
	// ceAny: some node of this document has custom element data (ceData);
	// until then insertion and removal skip the custom element walks.
	ceAny          bool
	hasShadowRoots bool
	scopeHint      scopeHint // shadow.go
	// OnSelectionChange, if set, is called after every change of the
	// document's selection (engine repaint, webapi selectionchange).
	OnSelectionChange func()

	// InterruptHook, if set, is polled by long-running host work done for
	// this document (tree algorithms here, style resolution, layout,
	// canvas rasterization; see interrupt.go). It reports whether the
	// script that asked for the work was interrupted (Stop, time limit,
	// window close); the work then stops early and returns a partial
	// result, leaving every structure consistent. Set by webapi, which
	// throttles the poll and keeps it true until the binding returns.
	InterruptHook func() bool

	// budget is the aggregate DOM budget the document's nodes are
	// charged to (budget.go; nil: none).
	budget *Budget
}

// NewDocument returns a new, empty HTML document (as created by
// document.implementation.createHTMLDocument without children, or by the
// HTML parser).
func NewDocument() *Document {
	d := &Document{
		URL:          "about:blank",
		ContentType:  "text/html",
		IsHTML:       true,
		CharacterSet: "UTF-8",
		ReadyState:   "complete",
	}
	d.Node.Type = DocumentNode
	d.Node.OwnerDocument = d
	return d
}

// NewXMLDocument returns a new, empty XML document.
func NewXMLDocument() *Document {
	d := NewDocument()
	d.IsHTML = false
	d.ContentType = "application/xml"
	return d
}

// Root returns the document node (&d.Node).
func (d *Document) Root() *Node { return &d.Node }

// templateContentsOwner returns the document's "appropriate template contents owner document".
func (d *Document) templateContentsOwner() *Document {
	if d.isInert {
		return d
	}
	if d.inert == nil {
		nd := NewDocument()
		nd.IsHTML = d.IsHTML
		nd.ContentType = d.ContentType
		nd.isInert = true
		nd.Mode = d.Mode
		nd.SetBudget(d.budget)
		d.inert = nd
	}
	return d.inert
}

// IsInert reports whether d is a template contents owner document.
func (d *Document) IsInert() bool { return d.isInert }

// ---------------------------------------------------------------------------
// Node factories

func (d *Document) newNode(t NodeType) *Node {
	if d.budget != nil {
		d.budget.charge(1, 0) // budget.go
	}
	return &Node{Type: t, OwnerDocument: d}
}

// NewElement creates an element without any name validation (used by the
// HTML parser). For HTML <template> elements the template contents fragment
// is created too.
func (d *Document) NewElement(ns, local string) *Node {
	return d.NewElementPrefix(ns, "", local)
}

// NewElementPrefix is NewElement with a namespace prefix.
func (d *Document) NewElementPrefix(ns, prefix, local string) *Node {
	n := d.newNode(ElementNode)
	n.Namespace = ns
	n.Prefix = prefix
	n.LocalName = local
	if ns == NamespaceHTML && local == "base" {
		d.hasBase = true
	}
	if ns == NamespaceHTML && IsValidCustomElementName(local) {
		n.ceData().state = CEUndefined
	}
	if ns == NamespaceHTML && local == "template" {
		owner := d.templateContentsOwner()
		frag := owner.newNode(DocumentFragmentNode)
		frag.Host = n
		n.TemplateContent = frag
	}
	return n
}

// CreateElement implements document.createElement without name validation:
// the name is lowercased in HTML documents and the element is in the HTML
// namespace for HTML and XHTML documents. Use CreateElementChecked for the
// JS-facing variant that throws InvalidCharacterError.
func (d *Document) CreateElement(local string) *Node {
	if d.IsHTML {
		local = asciiLower(local)
	}
	ns := ""
	if d.IsHTML || d.ContentType == "application/xhtml+xml" {
		ns = NamespaceHTML
	}
	return d.NewElement(ns, local)
}

// CreateElementChecked is CreateElement with name validation.
func (d *Document) CreateElementChecked(local string) (*Node, error) {
	if !IsValidElementLocalName(local) {
		return nil, newErr("InvalidCharacterError", "invalid element name")
	}
	return d.CreateElement(local), nil
}

// CreateElementNS implements document.createElementNS.
func (d *Document) CreateElementNS(ns, qname string) (*Node, error) {
	ns, prefix, local, err := ValidateAndExtract(ns, qname, true)
	if err != nil {
		return nil, err
	}
	return d.NewElementPrefix(ns, prefix, local), nil
}

// CreateTextNode creates a Text node.
func (d *Document) CreateTextNode(data string) *Node {
	n := d.newNode(TextNode)
	n.Data = data
	d.charge(0, int64(len(data)))
	return n
}

// CreateComment creates a Comment node.
func (d *Document) CreateComment(data string) *Node {
	n := d.newNode(CommentNode)
	n.Data = data
	d.charge(0, int64(len(data)))
	return n
}

// CreateCDATASection implements document.createCDATASection.
func (d *Document) CreateCDATASection(data string) (*Node, error) {
	if d.IsHTML {
		return nil, newErr("NotSupportedError", "CDATA sections are not supported in HTML documents")
	}
	if strings.Contains(data, "]]>") {
		return nil, newErr("InvalidCharacterError", "data contains ]]>")
	}
	n := d.newNode(CDATASectionNode)
	n.Data = data
	d.charge(0, int64(len(data)))
	return n, nil
}

// NewProcessingInstruction creates a ProcessingInstruction without validation.
func (d *Document) NewProcessingInstruction(target, data string) *Node {
	n := d.newNode(ProcessingInstructionNode)
	n.Target = target
	n.Data = data
	d.charge(0, int64(len(target)+len(data)))
	return n
}

// CreateProcessingInstruction implements document.createProcessingInstruction.
func (d *Document) CreateProcessingInstruction(target, data string) (*Node, error) {
	if !isXMLName(target) {
		return nil, newErr("InvalidCharacterError", "invalid processing instruction target")
	}
	if strings.Contains(data, "?>") {
		return nil, newErr("InvalidCharacterError", "data contains ?>")
	}
	return d.NewProcessingInstruction(target, data), nil
}

// CreateDocumentFragment creates an empty DocumentFragment.
func (d *Document) CreateDocumentFragment() *Node {
	return d.newNode(DocumentFragmentNode)
}

// CreateDocumentType creates a DocumentType node without validation.
func (d *Document) CreateDocumentType(name, publicID, systemID string) *Node {
	n := d.newNode(DocumentTypeNode)
	n.Name = name
	n.PublicID = publicID
	n.SystemID = systemID
	return n
}

// CreateDocumentTypeChecked implements DOMImplementation.createDocumentType.
func (d *Document) CreateDocumentTypeChecked(name, publicID, systemID string) (*Node, error) {
	if !IsValidDoctypeName(name) {
		return nil, newErr("InvalidCharacterError", "invalid doctype name")
	}
	return d.CreateDocumentType(name, publicID, systemID), nil
}

// ImportNode implements document.importNode.
func (d *Document) ImportNode(n *Node, deep bool) (*Node, error) {
	if n.Type == DocumentNode || n.IsShadowRoot() {
		return nil, newErr("NotSupportedError", "cannot import a document or shadow root")
	}
	return cloneNode(n, d, deep, nil), nil
}

// AdoptNode implements document.adoptNode.
func (d *Document) AdoptNode(n *Node) (*Node, error) {
	if n.Type == DocumentNode {
		return nil, newErr("NotSupportedError", "cannot adopt a document")
	}
	if n.Type == DocumentFragmentNode && n.Host != nil {
		if n.IsShadowRoot() {
			return nil, newErr("HierarchyRequestError", "cannot adopt a shadow root")
		}
		return n, nil
	}
	if err := d.adopt(n); err != nil {
		return nil, err
	}
	return n, nil
}

// CreateHTMLDocument implements DOMImplementation.createHTMLDocument.
// If title is nil no <title> is created.
func CreateHTMLDocument(title *string) *Document {
	d := NewDocument()
	d.appendChildFast(d.CreateDocumentType("html", "", ""))
	html := d.NewElement(NamespaceHTML, "html")
	d.appendChildFast(html)
	head := d.NewElement(NamespaceHTML, "head")
	html.appendChildFast(head)
	if title != nil {
		t := d.NewElement(NamespaceHTML, "title")
		head.appendChildFast(t)
		if *title != "" {
			t.appendChildFast(d.CreateTextNode(*title))
		}
	}
	html.appendChildFast(d.NewElement(NamespaceHTML, "body"))
	return d
}

// CreateXMLDocument implements DOMImplementation.createDocument.
func CreateXMLDocument(ns, qname string, doctype *Node) (*Document, error) {
	d := NewXMLDocument()
	var el *Node
	if qname != "" {
		var err error
		el, err = d.CreateElementNS(ns, qname)
		if err != nil {
			return nil, err
		}
	}
	if doctype != nil {
		if err := d.AppendChild(doctype); err != nil {
			return nil, err
		}
	}
	if el != nil {
		if err := d.AppendChild(el); err != nil {
			return nil, err
		}
	}
	switch ns {
	case NamespaceHTML:
		d.ContentType = "application/xhtml+xml"
	case NamespaceSVG:
		d.ContentType = "image/svg+xml"
	}
	return d, nil
}

// ---------------------------------------------------------------------------
// Accessors

// Doctype returns the document's DocumentType child, or nil.
func (d *Document) Doctype() *Node {
	for c := d.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == DocumentTypeNode {
			return c
		}
	}
	return nil
}

// DocumentElement returns the document element (first element child).
func (d *Document) DocumentElement() *Node { return d.FirstElementChild() }

// Head returns the head element: the first head child of the html document element.
func (d *Document) Head() *Node {
	de := d.DocumentElement()
	if !de.IsHTMLElement("html") {
		return nil
	}
	for c := de.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("head") {
			return c
		}
	}
	return nil
}

// Body returns the body element: the first body or frameset child of the
// html document element.
func (d *Document) Body() *Node {
	de := d.DocumentElement()
	if !de.IsHTMLElement("html") {
		return nil
	}
	for c := de.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("body") || c.IsHTMLElement("frameset") {
			return c
		}
	}
	return nil
}

// SetBody implements the document.body setter.
func (d *Document) SetBody(b *Node) error {
	if !b.IsHTMLElement("body") && !b.IsHTMLElement("frameset") {
		return newErr("HierarchyRequestError", "body must be a body or frameset element")
	}
	old := d.Body()
	if old == b {
		return nil
	}
	if old != nil {
		return old.Parent.ReplaceChild(b, old)
	}
	de := d.DocumentElement()
	if de == nil {
		return newErr("HierarchyRequestError", "no document element")
	}
	return de.AppendChild(b)
}

// GetElementByID returns the first element in tree order whose id is id.
// The lookup uses an index kept up to date from mutation records
// (idindex.go).
func (d *Document) GetElementByID(id string) *Node {
	if id == "" {
		return nil
	}
	return d.ids.lookup(d, id)
}

// GetElementByID on an arbitrary node (DocumentFragment.getElementById):
// tree-order search of descendants.
func (n *Node) GetElementByID(id string) *Node {
	if n.Type == DocumentNode {
		return n.OwnerDocument.GetElementByID(id)
	}
	if id == "" {
		return nil
	}
	var found *Node
	n.Descendants(func(x *Node) bool {
		if x.Type == ElementNode {
			if v, ok := x.getAttrNoNS("id"); ok && v == id {
				found = x
				return false
			}
		}
		return true
	})
	return found
}

// Title implements the document.title getter.
func (d *Document) Title() string {
	de := d.DocumentElement()
	if de.Is(NamespaceSVG, "svg") {
		for c := de.FirstChild; c != nil; c = c.NextSibling {
			if c.Is(NamespaceSVG, "title") {
				return c.ChildTextContent()
			}
		}
		return ""
	}
	t := d.titleElement()
	if t == nil {
		return ""
	}
	return StripAndCollapseWhitespace(t.ChildTextContent())
}

func (d *Document) titleElement() *Node {
	var found *Node
	d.Descendants(func(x *Node) bool {
		if x.IsHTMLElement("title") {
			found = x
			return false
		}
		return true
	})
	return found
}

// SetTitle implements the document.title setter.
func (d *Document) SetTitle(s string) {
	de := d.DocumentElement()
	if de.Is(NamespaceSVG, "svg") {
		var t *Node
		for c := de.FirstChild; c != nil; c = c.NextSibling {
			if c.Is(NamespaceSVG, "title") {
				t = c
				break
			}
		}
		if t == nil {
			t = d.NewElement(NamespaceSVG, "title")
			de.InsertBefore(t, de.FirstChild)
		}
		t.SetTextContent(s)
		return
	}
	if de == nil || de.Namespace != NamespaceHTML {
		return
	}
	t := d.titleElement()
	head := d.Head()
	if t == nil && head == nil {
		return
	}
	if t == nil {
		t = d.NewElement(NamespaceHTML, "title")
		head.AppendChild(t)
	}
	t.SetTextContent(s)
}

// SetReadyState updates document.readyState (the caller fires readystatechange).
func (d *Document) SetReadyState(s string) { d.ReadyState = s }

// ---------------------------------------------------------------------------
// URLs

// documentURL parses d.URL with the browser's URL parser ("" is
// about:blank; a URL that does not parse gives an opaque URL, never
// another document's URL).
func (d *Document) documentURL() *url.URL {
	if d.URL == "" {
		return &url.URL{Scheme: "about", Opaque: "blank"}
	}
	u, ok := whatwgurl.ParseNetURL(nil, d.URL)
	if !ok {
		return &url.URL{Scheme: "about", Opaque: "invalid"}
	}
	return u
}

// BaseURL returns the document base URL: the frozen base URL of the first
// <base href> element in tree order, else the document URL. The result is
// cached until a <base> element is inserted or removed, a <base> href
// changes, or the document URL changes.
func (d *Document) BaseURL() *url.URL {
	if d.baseURLCacheOK && d.baseURLCacheGen == d.baseGen && d.baseURLCacheDoc == d.URL && d.baseURLCacheFB == d.FallbackBaseURL {
		u := *d.baseURLCache
		return &u
	}
	docURL := d.documentURL()
	if d.FallbackBaseURL != "" && (d.URL == "about:srcdoc" || d.URL == "about:blank" || d.URL == "") {
		if fb, ok := whatwgurl.ParseNetURL(nil, d.FallbackBaseURL); ok {
			docURL = fb
		}
	}
	base := docURL
	if d.hasBase {
		d.Descendants(func(x *Node) bool {
			if x.IsHTMLElement("base") {
				if href, ok := x.getAttrNoNS("href"); ok {
					// the browser's WHATWG URL parser, as everywhere else
					if r, ok := whatwgurl.ParseNetURL(docURL, href); ok && (d.BaseAllowed == nil || d.BaseAllowed(r)) {
						base = r
					}
					return false
				}
			}
			return true
		})
	}
	d.baseURLCache = base
	d.baseURLCacheGen = d.baseGen
	d.baseURLCacheDoc = d.URL
	d.baseURLCacheFB = d.FallbackBaseURL
	d.baseURLCacheOK = true
	u := *base
	return &u
}

// baseTreeChanged invalidates the base URL cache if n (being inserted or
// removed) is or contains a <base> element.
func (d *Document) baseTreeChanged(n *Node) {
	if d == nil || !d.hasBase || n == nil {
		return
	}
	if n.Type != ElementNode && n.Type != DocumentFragmentNode {
		return
	}
	found := false
	n.Walk(func(x *Node) bool {
		if found {
			return false
		}
		if x.IsHTMLElement("base") {
			found = true
			return false
		}
		return true
	})
	if found {
		d.baseGen++
	}
}

// BaseURI implements Node.baseURI.
func (n *Node) BaseURI() string { return n.OwnerDocument.BaseURL().String() }

// ResolveURL parses s relative to the document base URL with the
// browser's URL parser and returns the result in the form document URLs
// have (whatwgurl NetURL, as netload produces). ok is false if s cannot
// be parsed.
func (d *Document) ResolveURL(s string) (string, bool) {
	r, ok := whatwgurl.ParseRef(d.BaseURL(), s)
	if !ok {
		return "", false
	}
	if r.HasFragment && r.Fragment == "" {
		// an empty fragment ("#"), which *url.URL drops: href="#" is a
		// fragment navigation, and a.href keeps the "#"
		return r.NetURL().String() + "#", true
	}
	return r.NetURL().String(), true
}

// ---------------------------------------------------------------------------
// Convenience collections

// GetElementsByName returns elements (in any namespace) whose name attribute is name.
func (d *Document) GetElementsByName(name string) []*Node {
	var out []*Node
	d.Descendants(func(x *Node) bool {
		if x.Type == ElementNode {
			if v, ok := x.getAttrNoNS("name"); ok && v == name {
				out = append(out, x)
			}
		}
		return true
	})
	return out
}

func (d *Document) collect(pred func(*Node) bool) []*Node {
	var out []*Node
	d.Descendants(func(x *Node) bool {
		if x.Type == ElementNode && pred(x) {
			out = append(out, x)
		}
		return true
	})
	return out
}

// Forms returns all form elements.
func (d *Document) Forms() []*Node {
	return d.collect(func(x *Node) bool { return x.IsHTMLElement("form") })
}

// Images returns all img elements.
func (d *Document) Images() []*Node {
	return d.collect(func(x *Node) bool { return x.IsHTMLElement("img") })
}

// Scripts returns all script elements.
func (d *Document) Scripts() []*Node {
	return d.collect(func(x *Node) bool { return x.IsHTMLElement("script") })
}

// Links returns all a and area elements with an href attribute.
func (d *Document) Links() []*Node {
	return d.collect(func(x *Node) bool {
		return (x.IsHTMLElement("a") || x.IsHTMLElement("area")) && x.HasAttribute("href")
	})
}

// StyleSheetNodes returns <style> and <link rel=stylesheet> elements and
// SVG <style> elements in tree order (for the style engine).
func (d *Document) StyleSheetNodes() []*Node {
	return d.collect(func(x *Node) bool {
		if x.IsHTMLElement("style") || x.Is(NamespaceSVG, "style") {
			return true
		}
		if x.IsHTMLElement("link") {
			for _, t := range SplitASCIIWhitespace(asciiLower(x.GetAttr("rel"))) {
				if t == "stylesheet" {
					return true
				}
			}
		}
		return false
	})
}
