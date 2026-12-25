// Package html implements the WHATWG HTML parser (tokenizer and tree
// builder), the HTML fragment parsing algorithm and the HTML fragment
// serialization algorithm, building trees of package dom.
//
// Input is UTF-8 text (charset decoding happens in netload). Parse errors
// are recovered silently as the spec requires; they can optionally be
// reported through ParseOptions.OnError. Pathological input is bounded by
// ParseOptions.Limits (nesting depth, attribute counts/lengths, node
// count, input size), see Limits.
package html

import (
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// Limits bounds the resources the parser spends on pathological input.
// Zero (or negative) fields mean "use the default".
type Limits struct {
	// MaxDepth is the maximum number of open elements. Start tags that would
	// nest deeper are ignored (their text ends up in the deepest allowed
	// element). Default 512.
	MaxDepth int
	// MaxAttrs is the maximum number of attributes kept per element (extras
	// are dropped). Default 1024.
	MaxAttrs int
	// MaxAttrNameLen drops attributes with longer names (bytes). Default 1 KiB.
	MaxAttrNameLen int
	// MaxAttrValueLen drops attributes with longer values (bytes). Default 1 MiB.
	MaxAttrValueLen int
	// MaxTagNameLen: tags with longer names are dropped. Default 256.
	MaxTagNameLen int
	// MaxCommentLen truncates comment / processing instruction data. Default 1 MiB.
	MaxCommentLen int
	// MaxDoctypeLen truncates DOCTYPE names and identifiers. Default 1 KiB.
	MaxDoctypeLen int
	// MaxNodes stops tree construction after this many nodes were created;
	// the rest of the input is ignored. Default 2,000,000.
	MaxNodes int
	// MaxInputSize truncates the input after this many characters. Default 64 Mi.
	MaxInputSize int
}

// DefaultLimits returns the default limits.
func DefaultLimits() Limits {
	return Limits{
		MaxDepth:        512,
		MaxAttrs:        1024,
		MaxAttrNameLen:  1 << 10,
		MaxAttrValueLen: 1 << 20,
		MaxTagNameLen:   256,
		MaxCommentLen:   1 << 20,
		MaxDoctypeLen:   1 << 10,
		MaxNodes:        2000000,
		MaxInputSize:    64 << 20,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxDepth <= 0 {
		l.MaxDepth = d.MaxDepth
	}
	if l.MaxAttrs <= 0 {
		l.MaxAttrs = d.MaxAttrs
	}
	if l.MaxAttrNameLen <= 0 {
		l.MaxAttrNameLen = d.MaxAttrNameLen
	}
	if l.MaxAttrValueLen <= 0 {
		l.MaxAttrValueLen = d.MaxAttrValueLen
	}
	if l.MaxTagNameLen <= 0 {
		l.MaxTagNameLen = d.MaxTagNameLen
	}
	if l.MaxCommentLen <= 0 {
		l.MaxCommentLen = d.MaxCommentLen
	}
	if l.MaxDoctypeLen <= 0 {
		l.MaxDoctypeLen = d.MaxDoctypeLen
	}
	if l.MaxNodes <= 0 {
		l.MaxNodes = d.MaxNodes
	}
	if l.MaxInputSize <= 0 {
		l.MaxInputSize = d.MaxInputSize
	}
	return l
}

// ParseOptions configures Parse / NewParser.
type ParseOptions struct {
	// URL becomes the document URL.
	URL string
	// ScriptingEnabled selects the <noscript> parsing rules (raw text when true).
	ScriptingEnabled bool
	// OnScript is called synchronously after a script end tag was processed
	// (HTML and SVG script elements) so the engine can run parser-blocking
	// scripts. It may call Parser.DocumentWrite.
	OnScript func(script *dom.Node)
	// Limits bounds resource usage; zero fields use defaults.
	Limits Limits
	// StripControlChars removes C0/C1 control characters (except tab, LF,
	// FF, CR and NUL) and noncharacters from the input. Off by default: the
	// spec and browsers keep them (a parse error only), so "<scr\x01ipt>" is
	// an unknown element and "java\x01script:" no javascript: URL. Stripping
	// would turn markup a sanitizer treats as inert into live script.
	StripControlChars bool
	// OnError, if set, receives parse errors (spec error codes) with 1-based
	// line and column.
	OnError func(code string, line, col int)
	// IframeSrcdoc marks the document as an iframe srcdoc document (no quirks mode).
	IframeSrcdoc bool
	// Document, if non-nil, is the (empty) document to parse into.
	Document *dom.Document
	// NoDeclarativeShadowRoots disables declarative shadow roots
	// (<template shadowrootmode>) when parsing a document; they are
	// enabled by default, as for documents created by the HTML parser.
	NoDeclarativeShadowRoots bool
	// AllowDeclarativeShadowRoots enables declarative shadow roots in
	// fragment parsing (setHTMLUnsafe); innerHTML leaves them disabled.
	AllowDeclarativeShadowRoots bool
	// Budget, if set, becomes the DOM budget of the new document
	// (dom.Budget). The parser stops when the budget is exceeded.
	Budget *dom.Budget
	// Interrupt, if set, is polled every few thousand tokenizer steps
	// instead of the document's InterruptHook (a parse done for a
	// script: DOMParser, document.write). When it reports true the
	// current Write or DocumentWrite returns early (fragment parsing and
	// ParseChecked give up with ErrInterrupted).
	Interrupt func() bool
}

type insertionMode int

const (
	modeInitial insertionMode = iota
	modeBeforeHTML
	modeBeforeHead
	modeInHead
	modeInHeadNoscript
	modeAfterHead
	modeInBody
	modeText
	modeInTable
	modeInTableText
	modeInCaption
	modeInColumnGroup
	modeInTableBody
	modeInRow
	modeInCell
	modeInTemplate
	modeAfterBody
	modeInFrameset
	modeAfterFrameset
	modeAfterAfterBody
	modeAfterAfterFrameset
)

type afeEntry struct {
	el       *dom.Node // nil for a marker
	tok      *token
	attrHash uint64
}

// Parser is an HTML parser instance. It supports incremental input (Write,
// Close) and script-inserted input (DocumentWrite) while an OnScript
// callback is running.
type Parser struct {
	doc  *dom.Document
	tok  *tokenizer
	opts ParseOptions
	lim  Limits

	mode, origMode insertionMode
	templateModes  []insertionMode
	oe             []*dom.Node
	oi             []stackInfo
	partial        string // incomplete UTF-8 sequence held back by Write
	afe            []afeEntry
	head, form     *dom.Node
	framesetOK     bool
	foster         bool
	scripting      bool
	ignoreLF       bool

	pendingTable      strings.Builder
	pendingTableNonWS bool

	context  *dom.Node // fragment context element
	fragment bool

	nodeCount int
	stopped   bool
	done      bool
	// intrDoc is the document whose InterruptHook and DOM budget the
	// parse honours (the fragment context's for fragment parsing);
	// abort records why the parse gave up (ErrInterrupted,
	// ErrDOMBudget; nil: it did not)
	intrDoc *dom.Document
	abort   error

	scriptNesting  int
	writeNesting   int
	inCustomHook   int
	insertionPoint int   // -1 = undefined
	savedIPs       []int // outer insertion points (for shifting on insert)
	savedLimits    []int // outer DocumentWrite tokenizer limits (for shifting on insert)

	// pendingShadow holds a top-level declarative shadow root created during
	// ParseFragmentChecked so the live context is mutated only if parsing completes.
	pendingShadow     *dom.Node
	pendingShadowInit dom.ShadowRootInit

	// contextTok is the fake start tag token of the fragment context element.
	contextTok *token

	pendText *dom.Node
	pendBuf  strings.Builder
}

// NewParser creates a parser for a new document.
func NewParser(opts ParseOptions) *Parser {
	doc := opts.Document
	if doc == nil {
		doc = dom.NewDocument()
	}
	if opts.URL != "" {
		doc.URL = opts.URL
	}
	doc.ScriptingEnabled = opts.ScriptingEnabled
	doc.ReadyState = "loading"
	if opts.Budget != nil {
		doc.SetBudget(opts.Budget)
	}
	p := newParser(doc, opts)
	return p
}

func newParser(doc *dom.Document, opts ParseOptions) *Parser {
	lim := opts.Limits.withDefaults()
	p := &Parser{
		doc:            doc,
		opts:           opts,
		lim:            lim,
		framesetOK:     true,
		scripting:      opts.ScriptingEnabled,
		insertionPoint: -1,
	}
	t := newTokenizer(lim, !opts.StripControlChars)
	t.emitFn = p.processToken
	p.intrDoc = doc
	t.pollFn = p.pollStop
	t.cdataAllowed = func() bool {
		n := p.adjustedCurrentNode()
		return n != nil && n.Namespace != dom.NamespaceHTML
	}
	if opts.OnError != nil {
		t.errFn = func(code string, pos int) {
			line, col := p.lineCol(pos)
			opts.OnError(code, line, col)
		}
	}
	p.tok = t
	return p
}

func (p *Parser) lineCol(pos int) (int, int) {
	line, col := 1, 1
	if pos > len(p.tok.buf) {
		pos = len(p.tok.buf)
	}
	for _, r := range p.tok.buf[:pos] {
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func (p *Parser) parseError(code string) {
	if p.opts.OnError != nil {
		line, col := p.lineCol(p.tok.pos)
		p.opts.OnError(code, line, col)
	}
}

// Document returns the document being built.
func (p *Parser) Document() *dom.Document { return p.doc }

// Write appends input and tokenizes as much as possible.
func (p *Parser) Write(s string) {
	if p.done || p.stopped {
		return
	}
	if p.partial != "" {
		s = p.partial + s
		p.partial = ""
	}
	// Hold back an incomplete UTF-8 sequence at the end of the chunk.
	for k := 1; k <= 3 && k <= len(s); k++ {
		c := s[len(s)-k]
		if c < 0x80 {
			break
		}
		if c >= 0xC0 { // lead byte
			if !utf8.FullRuneInString(s[len(s)-k:]) {
				p.partial = s[len(s)-k:]
				s = s[:len(s)-k]
			}
			break
		}
	}
	p.tok.appendInput(s)
	if p.scriptNesting == 0 {
		p.pump()
	}
}

// Close signals the end of the input and finishes parsing.
func (p *Parser) Close() {
	if p.done {
		return
	}
	if p.partial != "" {
		p.tok.appendInput(p.partial)
		p.partial = ""
	}
	p.tok.closed = true
	p.pump()
	p.finish()
}

// recoverPanics is disabled by the fuzz test to surface bugs.
var recoverPanics = true

func (p *Parser) pump() {
	defer p.flushPendingText()
	defer func() {
		if !recoverPanics {
			return
		}
		if r := recover(); r != nil {
			// Never let a parser bug take down the process: stop parsing and
			// keep the tree built so far.
			p.stopped = true
			p.tok.stopped = true
		}
	}()
	p.tok.run()
}

func (p *Parser) finish() {
	if p.done {
		return
	}
	p.flushPendingText()
	p.done = true
	if !p.stopped && !p.tok.stopped {
		// tokenizer did not reach EOF (should not happen); force EOF processing
		p.tok.stopped = true
	}
	if !p.fragment {
		p.doc.ReadyState = "interactive"
	}
	p.oe = nil
	p.oi = nil
	p.afe = nil
}

// Stop aborts parsing (the tree built so far is kept).
func (p *Parser) Stop() {
	p.flushPendingText()
	p.stopped = true
	p.tok.stopped = true
}

// DocumentWrite inserts s at the current insertion point (document.write)
// and tokenizes it immediately. It returns false if there is no insertion
// point (the caller must then perform document.open semantics) or if called
// reentrantly from a custom element hook.
func (p *Parser) DocumentWrite(s string) bool {
	if p.insertionPoint < 0 || p.done || p.stopped || p.inCustomHook > 0 {
		return false
	}
	at := p.insertionPoint
	n := p.tok.insertInput(at, s)
	p.insertionPoint += n
	for i := range p.savedIPs {
		if p.savedIPs[i] >= at {
			p.savedIPs[i] += n
		}
	}
	if p.tok.limit >= at {
		p.tok.limit += n
	}
	for i := range p.savedLimits {
		if p.savedLimits[i] >= at {
			p.savedLimits[i] += n
		}
	}
	if p.scriptNesting > 32 || p.writeNesting > 32 {
		return true // too deeply nested: tokenize later from the outer loop
	}
	p.writeNesting++
	p.savedLimits = append(p.savedLimits, p.tok.limit)
	p.tok.limit = p.insertionPoint
	defer func() {
		p.flushPendingText()
		p.writeNesting--
		if n := len(p.savedLimits); n > 0 {
			p.tok.limit = p.savedLimits[n-1]
			p.savedLimits = p.savedLimits[:n-1]
		}
	}()
	p.tok.run()
	return true
}

// IsOpen reports whether n is on the parser's stack of open elements: the
// parser may still append children to it (HTML "update a style block"
// waits until the parser pops a <style> element). False once parsing
// finished or stopped.
func (p *Parser) IsOpen(n *dom.Node) bool {
	if n == nil || p.done || p.stopped {
		return false
	}
	for i := len(p.oe) - 1; i >= 0; i-- {
		if p.oe[i] == n {
			return true
		}
	}
	return false
}

// InsertionPoint reports whether the parser currently has a defined
// insertion point (document.write allowed without implicit document.open).
func (p *Parser) InsertionPoint() bool { return p.insertionPoint >= 0 }

// Parse parses a complete HTML document from r.
func Parse(r io.Reader, opts ParseOptions) (*dom.Document, error) {
	lim := opts.Limits.withDefaults()
	// UTF-8 is at most 4 bytes per rune; bound ReadAll before preprocessing.
	maxBytes := int64(lim.MaxInputSize)*4 + 4
	data, err := io.ReadAll(io.LimitReader(r, maxBytes))
	if err != nil {
		return nil, err
	}
	return ParseString(string(data), opts), nil
}

// ParseString parses a complete HTML document from s.
func ParseString(s string, opts ParseOptions) *dom.Document {
	d, _ := ParseChecked(s, opts)
	return d
}

// ParseChecked is ParseString that reports a parse given up early
// (ErrInterrupted: opts.Interrupt or the document's hook reported true;
// ErrDOMBudget). The document then holds what was parsed so far.
func ParseChecked(s string, opts ParseOptions) (*dom.Document, error) {
	p := NewParser(opts)
	p.Write(s)
	if p.abort != nil {
		p.Stop()
	}
	p.Close()
	return p.doc, p.abort
}

// ---------------------------------------------------------------------------
// Stack helpers

func (p *Parser) currentNode() *dom.Node {
	if len(p.oe) == 0 {
		return nil
	}
	return p.oe[len(p.oe)-1]
}

func (p *Parser) adjustedCurrentNode() *dom.Node {
	if p.context != nil && len(p.oe) == 1 {
		return p.context
	}
	return p.currentNode()
}

// stackInfo caches, per stack entry, what scope checks need, so that the
// O(depth) scope scans touch one contiguous slice instead of the nodes.
type stackInfo struct {
	name  string // local name for HTML elements, "" otherwise
	scope uint8  // bit k set: boundary for scope kind k
}

func makeStackInfo(n *dom.Node) stackInfo {
	var si stackInfo
	if n.Type == dom.ElementNode && n.Namespace == dom.NamespaceHTML {
		si.name = n.LocalName
	}
	for k := scopeKind(0); k < numScopeKinds; k++ {
		if isScopeBoundary(n, k) {
			si.scope |= 1 << k
		}
	}
	return si
}

func (p *Parser) push(n *dom.Node) {
	p.oe = append(p.oe, n)
	p.oi = append(p.oi, makeStackInfo(n))
}

// setStack replaces the stack entry at i.
func (p *Parser) setStack(i int, n *dom.Node) {
	p.oe[i] = n
	p.oi[i] = makeStackInfo(n)
}

// insertStackAt inserts n at index i.
func (p *Parser) insertStackAt(i int, n *dom.Node) {
	p.oe = append(p.oe, nil)
	copy(p.oe[i+1:], p.oe[i:])
	p.oe[i] = n
	p.oi = append(p.oi, stackInfo{})
	copy(p.oi[i+1:], p.oi[i:])
	p.oi[i] = makeStackInfo(n)
}

func (p *Parser) pop() *dom.Node {
	if len(p.oe) == 0 {
		return nil
	}
	n := p.oe[len(p.oe)-1]
	p.oe = p.oe[:len(p.oe)-1]
	p.oi = p.oi[:len(p.oi)-1]
	p.childrenParsed(n)
	return n
}

func (p *Parser) removeFromStack(n *dom.Node) {
	for i := len(p.oe) - 1; i >= 0; i-- {
		if p.oe[i] == n {
			p.removeStackAt(i)
			return
		}
	}
}

func (p *Parser) removeStackAt(i int) {
	n := p.oe[i]
	p.oe = append(p.oe[:i], p.oe[i+1:]...)
	p.oi = append(p.oi[:i], p.oi[i+1:]...)
	p.childrenParsed(n)
}

// childrenParsed runs the "HTML element children parsed steps" when an
// element is removed from the stack of open elements.
func (p *Parser) childrenParsed(n *dom.Node) {
	if n.Namespace == dom.NamespaceHTML && n.LocalName == "option" {
		n.MaybeCloneIntoSelectedContent()
	}
}

// parsingTemplateContents reports whether the parser is parsing template contents.
func (p *Parser) parsingTemplateContents() bool {
	return p.hasTemplateOnStack() || isHTML(p.context, "template")
}

func (p *Parser) stackIndex(n *dom.Node) int {
	for i := len(p.oe) - 1; i >= 0; i-- {
		if p.oe[i] == n {
			return i
		}
	}
	return -1
}

func (p *Parser) inStack(n *dom.Node) bool { return p.stackIndex(n) >= 0 }

func isHTML(n *dom.Node, names ...string) bool {
	if n == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceHTML {
		return false
	}
	for _, s := range names {
		if n.LocalName == s {
			return true
		}
	}
	return false
}

// popUntilHTML pops until an HTML element with one of the names was popped.
func (p *Parser) popUntilHTML(names ...string) {
	// Callers check that such an element is open, but a resource limit can
	// make e.g. insertSynthetic("p") insert nothing: never pop the whole
	// stack (lab fuzz finding: "</p>" under the depth limit emptied it and a
	// later insertion dereferenced a nil current node).
	found := false
	for i := len(p.oe) - 1; i >= 0 && !found; i-- {
		found = isHTML(p.oe[i], names...)
	}
	if !found {
		return
	}
	for len(p.oe) > 0 {
		n := p.pop()
		if isHTML(n, names...) {
			return
		}
	}
}

func (p *Parser) popUntilNode(target *dom.Node) {
	if !slices.Contains(p.oe, target) {
		return // see popUntilHTML
	}
	for len(p.oe) > 0 {
		if p.pop() == target {
			return
		}
	}
}

func (p *Parser) hasTemplateOnStack() bool {
	for _, n := range p.oe {
		if isHTML(n, "template") {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Element categories and scopes

var specialHTML = map[string]bool{
	"address": true, "applet": true, "area": true, "article": true, "aside": true, "base": true,
	"basefont": true, "bgsound": true, "blockquote": true, "body": true, "br": true, "button": true,
	"caption": true, "center": true, "col": true, "colgroup": true, "dd": true, "details": true,
	"dir": true, "div": true, "dl": true, "dt": true, "embed": true, "fieldset": true,
	"figcaption": true, "figure": true, "footer": true, "form": true, "frame": true,
	"frameset": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"head": true, "header": true, "hgroup": true, "hr": true, "html": true, "iframe": true,
	"img": true, "input": true, "keygen": true, "li": true, "link": true, "listing": true,
	"main": true, "marquee": true, "menu": true, "meta": true, "nav": true, "noembed": true,
	"noframes": true, "noscript": true, "object": true, "ol": true, "p": true, "param": true,
	"plaintext": true, "pre": true, "script": true, "search": true, "section": true,
	"select": true, "source": true, "style": true, "summary": true, "table": true,
	"tbody": true, "td": true, "template": true, "textarea": true, "tfoot": true, "th": true,
	"thead": true, "title": true, "tr": true, "track": true, "ul": true, "wbr": true, "xmp": true,
}

func isSpecial(n *dom.Node) bool {
	switch n.Namespace {
	case dom.NamespaceHTML:
		return specialHTML[n.LocalName]
	case dom.NamespaceMathML:
		switch n.LocalName {
		case "mi", "mo", "mn", "ms", "mtext", "annotation-xml":
			return true
		}
	case dom.NamespaceSVG:
		switch n.LocalName {
		case "foreignObject", "desc", "title":
			return true
		}
	}
	return false
}

func isFormatting(n *dom.Node) bool {
	return isHTML(n, "a", "b", "big", "code", "em", "font", "i", "nobr", "s", "small",
		"strike", "strong", "tt", "u")
}

type scopeKind int

const (
	scopeDefault scopeKind = iota
	scopeListItem
	scopeButton
	scopeTable
	numScopeKinds
)

func isScopeBoundary(n *dom.Node, k scopeKind) bool {
	switch n.Namespace {
	case dom.NamespaceHTML:
		switch n.LocalName {
		case "html", "table", "template":
			return true
		case "applet", "caption", "td", "th", "marquee", "object", "select":
			return k != scopeTable
		case "ol", "ul":
			return k == scopeListItem
		case "button":
			return k == scopeButton
		}
	case dom.NamespaceMathML:
		if k == scopeTable {
			return false
		}
		switch n.LocalName {
		case "mi", "mo", "mn", "ms", "mtext", "annotation-xml":
			return true
		}
	case dom.NamespaceSVG:
		if k == scopeTable {
			return false
		}
		switch n.LocalName {
		case "foreignObject", "desc", "title":
			return true
		}
	}
	return false
}

// inScope reports whether an HTML element with one of names is in the given scope.
func (p *Parser) inScopeK(k scopeKind, names ...string) bool {
	bit := uint8(1) << k
	for i := len(p.oi) - 1; i >= 0; i-- {
		si := &p.oi[i]
		if si.name != "" {
			for _, s := range names {
				if si.name == s {
					return true
				}
			}
		}
		if si.scope&bit != 0 {
			return false
		}
	}
	return false
}

func (p *Parser) inScope(names ...string) bool { return p.inScopeK(scopeDefault, names...) }

func (p *Parser) nodeInScope(target *dom.Node) bool {
	for i := len(p.oe) - 1; i >= 0; i-- {
		if p.oe[i] == target {
			return true
		}
		if p.oi[i].scope&(1<<scopeDefault) != 0 {
			return false
		}
	}
	return false
}

var impliedEndTags = map[string]bool{
	"dd": true, "dt": true, "li": true, "optgroup": true, "option": true, "p": true,
	"rb": true, "rp": true, "rt": true, "rtc": true,
}

func (p *Parser) generateImpliedEndTags(except ...string) {
	for {
		n := p.currentNode()
		if n == nil || n.Namespace != dom.NamespaceHTML || !impliedEndTags[n.LocalName] {
			return
		}
		for _, e := range except {
			if n.LocalName == e {
				return
			}
		}
		p.pop()
	}
}

func (p *Parser) generateImpliedEndTagsThoroughly() {
	for {
		n := p.currentNode()
		if n == nil || n.Namespace != dom.NamespaceHTML {
			return
		}
		switch n.LocalName {
		case "caption", "colgroup", "dd", "dt", "li", "optgroup", "option", "p", "rb", "rp",
			"rt", "rtc", "tbody", "td", "tfoot", "th", "thead", "tr":
			p.pop()
		default:
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Insertion

// appropriatePlace returns the parent and reference child for inserting a node.
func (p *Parser) appropriatePlace(override *dom.Node) (parent, before *dom.Node) {
	target := override
	if target == nil {
		target = p.currentNode()
	}
	if target == nil {
		// empty stack (should not happen): insert into the document, which
		// insertAt refuses for a second root element; never a nil parent
		return &p.doc.Node, nil
	}
	if p.foster && isHTML(target, "table", "tbody", "tfoot", "thead", "tr") {
		var lastTemplate, lastTable *dom.Node
		ti, tbi := -1, -1
		for i := len(p.oe) - 1; i >= 0; i-- {
			if ti < 0 && isHTML(p.oe[i], "template") {
				ti, lastTemplate = i, p.oe[i]
			}
			if tbi < 0 && isHTML(p.oe[i], "table") {
				tbi, lastTable = i, p.oe[i]
			}
		}
		switch {
		case lastTemplate != nil && (lastTable == nil || ti > tbi):
			target = lastTemplate
		case lastTable == nil:
			target = p.oe[0]
		case lastTable.Parent != nil:
			return lastTable.Parent, lastTable
		default:
			target = p.oe[tbi-1]
		}
	}
	if isHTML(target, "template") && target.TemplateContent != nil {
		return target.TemplateContent, nil
	}
	return target, nil
}

func (p *Parser) countNode() bool {
	p.nodeCount++
	if p.nodeCount > p.lim.MaxNodes {
		p.Stop()
		return false
	}
	if p.intrDoc.BudgetExceeded() || p.doc.BudgetExceeded() {
		// over the DOM budget (dom/budget.go): stop, keeping the tree
		// built so far (fragment parsing then inserts nothing)
		p.abort = p.budgetAbort()
		p.Stop()
		return false
	}
	return true
}

// budgetAbort is the error of a parse stopped by the page's DOM budget:
// ErrInterrupted while the browser replaces the page (dom.Budget.Abandon:
// the memory governor stopped it, nothing is over the DOM size limit),
// else ErrDOMBudget.
func (p *Parser) budgetAbort() error {
	if p.intrDoc.BudgetAbandoned() || p.doc.BudgetAbandoned() {
		return ErrInterrupted
	}
	return ErrDOMBudget
}

// ErrInterrupted is the error of a parse given up because the script
// that asked for it was interrupted (Stop, the script time limit, page
// close); ErrDOMBudget of one given up because the page's DOM budget is
// exhausted.
var (
	ErrInterrupted = &dom.DOMException{Name: "AbortError", Message: "parsing interrupted"}
	ErrDOMBudget   = &dom.DOMException{Name: "QuotaExceededError", Message: "the DOM size limit of the page is exceeded"}
)

// pollStop is the tokenizer's poll: true pauses tokenization.
func (p *Parser) pollStop() bool {
	if p.intrDoc.BudgetExceeded() || p.doc.BudgetExceeded() {
		p.abort = p.budgetAbort()
		p.Stop()
		return true
	}
	hook := p.opts.Interrupt
	if hook == nil && p.intrDoc != nil {
		hook = p.intrDoc.InterruptHook
	}
	if hook != nil && hook() {
		p.abort = ErrInterrupted
		return true
	}
	return false
}

// Aborted reports why the parse gave up early (ErrInterrupted,
// ErrDOMBudget), or nil.
func (p *Parser) Aborted() error { return p.abort }

// createElementHook runs the custom element constructor hook while keeping
// inCustomHook balanced even if the hook panics and is recovered by runScript.
func (p *Parser) createElementHook(h dom.ParserCustomElementHooks, doc *dom.Document, ns, name string, attrs []dom.Attr) *dom.Node {
	p.inCustomHook++
	defer func() { p.inCustomHook-- }()
	return h.CreateElementForToken(doc, ns, name, attrs)
}

// createElement implements "create an element for a token".
func (p *Parser) createElement(t *token, ns string, intendedParent *dom.Node) *dom.Node {
	doc := p.doc
	if intendedParent != nil && intendedParent.OwnerDocument != nil {
		doc = intendedParent.OwnerDocument
	}
	var el *dom.Node
	if h, ok := doc.CustomElements.(dom.ParserCustomElementHooks); ok && !p.fragment && ns == dom.NamespaceHTML {
		p.flushPendingText()
		el = p.createElementHook(h, doc, ns, t.name, t.attrs)
	}
	if el == nil {
		el = doc.NewElement(ns, t.name)
		if len(t.attrs) > 0 {
			attrs := make([]dom.Attr, len(t.attrs))
			copy(attrs, t.attrs)
			el.InitAttrs(attrs)
		}
	}
	if ns == dom.NamespaceHTML {
		switch t.name {
		case "link", "style":
			// created by the document's parser: implicitly potentially
			// render-blocking and script-blocking (HTML); fragment
			// parsing (innerHTML) creates neither
			if !p.fragment {
				el.SetParserInserted(true)
			}
		case "input", "button", "select", "textarea", "fieldset", "object", "output", "img":
			if p.form != nil && !p.parsingTemplateContents() && p.context == nil {
				if _, hasForm := t.attr("form"); !hasForm || t.name == "img" {
					if intendedParent != nil && intendedParent.Root() == p.form.Root() {
						el.SetUserData("formOwner", p.form)
					}
				}
			}
		}
	}
	return el
}

// insertAt inserts node at (parent, before), respecting the Document rule.
func insertAt(parent, before, node *dom.Node) {
	if parent.Type == dom.DocumentNode && node.Type == dom.ElementNode && parent.FirstElementChild() != nil {
		return
	}
	if before != nil && before.Parent != parent {
		before = nil
	}
	if node.Type == dom.ElementNode && node.OwnerDocument != nil {
		if h, ok := node.OwnerDocument.CustomElements.(dom.ParserCustomElementHooks); ok {
			pushed := h.BeforeParserInsert()
			parent.InsertBefore(node, before)
			h.AfterParserInsert(pushed)
			return
		}
	}
	parent.InsertBefore(node, before)
}

// insertElementForToken creates and inserts an element for t in ns. If push
// is true the element is pushed onto the stack of open elements. Returns nil
// if the depth or node limit prevented creation.
func (p *Parser) insertElementForToken(t *token, ns string, push bool) *dom.Node {
	if push && len(p.oe) >= p.lim.MaxDepth {
		p.parseError("nesting-too-deep")
		t.ackSelf = true
		return nil
	}
	if !p.countNode() {
		return nil
	}
	parent, before := p.appropriatePlace(nil)
	el := p.createElement(t, ns, parent)
	insertAt(parent, before, el)
	if push {
		p.push(el)
	}
	return el
}

func (p *Parser) insertHTML(t *token) *dom.Node {
	return p.insertElementForToken(t, dom.NamespaceHTML, true)
}

// insertHTMLVoid inserts an element that is immediately popped.
func (p *Parser) insertHTMLVoid(t *token) *dom.Node {
	el := p.insertElementForToken(t, dom.NamespaceHTML, false)
	t.ackSelf = true
	return el
}

// insertRawText inserts an element whose contents are text only (allowed
// one level past the depth limit since it cannot nest further).
func (p *Parser) insertRawText(t *token) *dom.Node {
	if !p.countNode() {
		return nil
	}
	parent, before := p.appropriatePlace(nil)
	el := p.createElement(t, dom.NamespaceHTML, parent)
	insertAt(parent, before, el)
	p.push(el)
	return el
}

func (p *Parser) insertSynthetic(name string) *dom.Node {
	return p.insertHTML(&token{typ: tkStartTag, name: name})
}

// insertText implements "insert a character" for a run of characters.
// Text appended to the same Text node is buffered (the spec's "pending
// text") so that many small appends stay linear; flushPendingText writes it.
func (p *Parser) insertText(s string) {
	if s == "" {
		return
	}
	parent, before := p.appropriatePlace(nil)
	if parent.Type == dom.DocumentNode {
		return
	}
	var prev *dom.Node
	if before != nil {
		prev = before.PrevSibling
	} else {
		prev = parent.LastChild
	}
	if prev != nil && prev == p.pendText {
		if p.pendBuf.Len() == 0 {
			// second token into the same node: start buffering (the
			// node holds the first one as is)
			p.pendBuf.WriteString(prev.Data)
		}
		p.pendBuf.WriteString(s)
		return
	}
	p.flushPendingText()
	if prev != nil && prev.Type == dom.TextNode {
		p.pendText = prev
		p.pendBuf.WriteString(prev.Data)
		p.pendBuf.WriteString(s)
		return
	}
	if !p.countNode() {
		return
	}
	doc := parent.OwnerDocument
	if doc == nil {
		doc = p.doc
	}
	tn := doc.CreateTextNode(s)
	insertAt(parent, before, tn)
	// buffered only when another token coalesces into it (copying every
	// text, inline scripts included, cost a copy of the whole document)
	p.pendText = tn
}

// flushPendingText stores buffered text into its Text node.
func (p *Parser) flushPendingText() {
	if p.pendText == nil {
		return
	}
	if p.pendBuf.Len() != 0 && p.pendBuf.Len() != len(p.pendText.Data) {
		p.pendText.SetDataFast(p.pendBuf.String())
	}
	p.pendText = nil
	p.pendBuf.Reset()
}

func (p *Parser) insertComment(data string, parent *dom.Node) {
	if !p.countNode() {
		return
	}
	var before *dom.Node
	if parent == nil {
		parent, before = p.appropriatePlace(nil)
	}
	c := parent.OwnerDocument.CreateComment(data)
	insertAt(parent, before, c)
}

func (p *Parser) insertPI(t *token, parent *dom.Node) {
	if !p.countNode() {
		return
	}
	var before *dom.Node
	if parent == nil {
		parent, before = p.appropriatePlace(nil)
	}
	pi := parent.OwnerDocument.NewProcessingInstruction(t.name, t.data)
	insertAt(parent, before, pi)
}

// ---------------------------------------------------------------------------
// Active formatting elements

const maxAFELen = 4096

func (p *Parser) pushMarker() {
	if len(p.afe) >= maxAFELen {
		return
	}
	p.afe = append(p.afe, afeEntry{})
}

func hashAttrs(attrs []dom.Attr) uint64 {
	var sum uint64
	for _, a := range attrs {
		var h uint64 = 14695981039346656037
		for i := 0; i < len(a.Namespace); i++ {
			h ^= uint64(a.Namespace[i])
			h *= 1099511628211
		}
		h ^= 0xff
		h *= 1099511628211
		for i := 0; i < len(a.Name); i++ {
			h ^= uint64(a.Name[i])
			h *= 1099511628211
		}
		h ^= 0xfe
		h *= 1099511628211
		for i := 0; i < len(a.Value); i++ {
			h ^= uint64(a.Value[i])
			h *= 1099511628211
		}
		// Order-independent combination.
		sum += h
	}
	return sum
}

func sameAttrs(a, b []dom.Attr) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) > 8 {
		type key struct{ ns, name string }
		m := make(map[key]string, len(a))
		for _, x := range a {
			m[key{x.Namespace, x.Name}] = x.Value
		}
		for _, y := range b {
			v, ok := m[key{y.Namespace, y.Name}]
			if !ok || v != y.Value {
				return false
			}
		}
		return true
	}
	for _, x := range a {
		found := false
		for _, y := range b {
			if x.Name == y.Name && x.Namespace == y.Namespace && x.Value == y.Value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (p *Parser) pushAFE(el *dom.Node, t *token) {
	if el == nil {
		return
	}
	h := hashAttrs(t.attrs)
	count, earliest := 0, -1
	for i := len(p.afe) - 1; i >= 0; i-- {
		e := p.afe[i]
		if e.el == nil {
			break
		}
		if e.attrHash == h && e.el.LocalName == el.LocalName && e.el.Namespace == el.Namespace && sameAttrs(e.tok.attrs, t.attrs) {
			count++
			earliest = i
		}
	}
	if count >= 3 {
		p.afe = append(p.afe[:earliest], p.afe[earliest+1:]...)
	}
	if len(p.afe) >= maxAFELen {
		return
	}
	tc := &token{typ: tkStartTag, name: t.name, attrs: append([]dom.Attr(nil), t.attrs...)}
	p.afe = append(p.afe, afeEntry{el: el, tok: tc, attrHash: h})
}

func (p *Parser) afeIndex(el *dom.Node) int {
	for i := len(p.afe) - 1; i >= 0; i-- {
		if p.afe[i].el == nil {
			return -1
		}
		if p.afe[i].el == el {
			return i
		}
	}
	return -1
}

func (p *Parser) removeAFE(el *dom.Node) {
	if i := p.afeIndex(el); i >= 0 {
		p.afe = append(p.afe[:i], p.afe[i+1:]...)
	}
}

func (p *Parser) reconstructAFE() {
	if len(p.afe) == 0 {
		return
	}
	last := p.afe[len(p.afe)-1]
	if last.el == nil || p.inStack(last.el) {
		return
	}
	i := len(p.afe) - 1
	for i > 0 {
		e := p.afe[i-1]
		if e.el == nil || p.inStack(e.el) {
			break
		}
		i--
	}
	for ; i < len(p.afe); i++ {
		el := p.insertHTML(p.afe[i].tok)
		if el == nil {
			return
		}
		p.afe[i].el = el
	}
}

func (p *Parser) clearAFEToMarker() {
	for len(p.afe) > 0 {
		e := p.afe[len(p.afe)-1]
		p.afe = p.afe[:len(p.afe)-1]
		if e.el == nil {
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Reset the insertion mode appropriately

func (p *Parser) resetInsertionMode() {
	for i := len(p.oe) - 1; i >= 0; i-- {
		node := p.oe[i]
		last := i == 0
		if last && p.context != nil {
			node = p.context
		}
		if node.Namespace == dom.NamespaceHTML {
			switch node.LocalName {
			case "td", "th":
				if !last {
					p.mode = modeInCell
					return
				}
			case "tr":
				p.mode = modeInRow
				return
			case "tbody", "thead", "tfoot":
				p.mode = modeInTableBody
				return
			case "caption":
				p.mode = modeInCaption
				return
			case "colgroup":
				p.mode = modeInColumnGroup
				return
			case "table":
				p.mode = modeInTable
				return
			case "template":
				if len(p.templateModes) > 0 {
					p.mode = p.templateModes[len(p.templateModes)-1]
				} else {
					p.mode = modeInTemplate
				}
				return
			case "head":
				if !last {
					p.mode = modeInHead
					return
				}
			case "body":
				p.mode = modeInBody
				return
			case "frameset":
				p.mode = modeInFrameset
				return
			case "html":
				if p.head == nil {
					p.mode = modeBeforeHead
				} else {
					p.mode = modeAfterHead
				}
				return
			}
		}
		if last {
			p.mode = modeInBody
			return
		}
	}
	p.mode = modeInBody
}

// ---------------------------------------------------------------------------
// Token dispatch

func (p *Parser) processToken(t *token) {
	if p.stopped {
		return
	}
	if p.ignoreLF {
		p.ignoreLF = false
		if t.typ == tkChars && strings.HasPrefix(t.data, "\n") {
			t.data = t.data[1:]
			if t.data == "" {
				return
			}
		}
	}
	for i := 0; i < 64; i++ {
		var again bool
		if p.useHTMLRules(t) {
			again = p.processIn(p.mode, t)
		} else {
			again = p.foreignContent(t)
		}
		if !again || p.stopped {
			break
		}
	}
	if t.typ == tkStartTag && t.selfClosing && !t.ackSelf {
		p.parseError("non-void-html-element-start-tag-with-trailing-solidus")
	}
}

func (p *Parser) useHTMLRules(t *token) bool {
	if len(p.oe) == 0 {
		return true
	}
	n := p.adjustedCurrentNode()
	if n.Namespace == dom.NamespaceHTML {
		return true
	}
	if isMathMLTextIntegrationPoint(n) {
		if t.typ == tkStartTag && t.name != "mglyph" && t.name != "malignmark" {
			return true
		}
		if t.typ == tkChars {
			return true
		}
	}
	if n.Namespace == dom.NamespaceMathML && n.LocalName == "annotation-xml" && t.typ == tkStartTag && t.name == "svg" {
		return true
	}
	if p.isHTMLIntegrationPoint(n) && (t.typ == tkStartTag || t.typ == tkChars) {
		return true
	}
	return t.typ == tkEOF
}

func isMathMLTextIntegrationPoint(n *dom.Node) bool {
	if n.Namespace != dom.NamespaceMathML {
		return false
	}
	switch n.LocalName {
	case "mi", "mo", "mn", "ms", "mtext":
		return true
	}
	return false
}

func (p *Parser) isHTMLIntegrationPoint(n *dom.Node) bool {
	switch n.Namespace {
	case dom.NamespaceMathML:
		if n.LocalName == "annotation-xml" {
			var enc string
			var ok bool
			if n == p.context && p.contextTok != nil {
				enc, ok = p.contextTok.attr("encoding")
			} else {
				enc, ok = n.GetAttributeNS("", "encoding")
			}
			if ok {
				enc = dom.ASCIILower(enc)
				return enc == "text/html" || enc == "application/xhtml+xml"
			}
		}
	case dom.NamespaceSVG:
		switch n.LocalName {
		case "foreignObject", "desc", "title":
			return true
		}
	}
	return false
}

func (p *Parser) processIn(m insertionMode, t *token) bool {
	switch m {
	case modeInitial:
		return p.initialMode(t)
	case modeBeforeHTML:
		return p.beforeHTMLMode(t)
	case modeBeforeHead:
		return p.beforeHeadMode(t)
	case modeInHead:
		return p.inHeadMode(t)
	case modeInHeadNoscript:
		return p.inHeadNoscriptMode(t)
	case modeAfterHead:
		return p.afterHeadMode(t)
	case modeInBody:
		return p.inBodyMode(t)
	case modeText:
		return p.textMode(t)
	case modeInTable:
		return p.inTableMode(t)
	case modeInTableText:
		return p.inTableTextMode(t)
	case modeInCaption:
		return p.inCaptionMode(t)
	case modeInColumnGroup:
		return p.inColumnGroupMode(t)
	case modeInTableBody:
		return p.inTableBodyMode(t)
	case modeInRow:
		return p.inRowMode(t)
	case modeInCell:
		return p.inCellMode(t)
	case modeInTemplate:
		return p.inTemplateMode(t)
	case modeAfterBody:
		return p.afterBodyMode(t)
	case modeInFrameset:
		return p.inFramesetMode(t)
	case modeAfterFrameset:
		return p.afterFramesetMode(t)
	case modeAfterAfterBody:
		return p.afterAfterBodyMode(t)
	case modeAfterAfterFrameset:
		return p.afterAfterFramesetMode(t)
	}
	return false
}

// stopParsing implements "stop parsing" (the parts relevant to tree construction).
func (p *Parser) stopParsing() {
	for len(p.oe) > 0 {
		p.pop()
	}
	p.tok.stopped = true
}

// ---------------------------------------------------------------------------
// character helpers

func isWSByte(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// splitLeadingWS splits s into its leading ASCII-whitespace prefix and the rest.
func splitLeadingWS(s string) (string, string) {
	i := 0
	for i < len(s) && isWSByte(s[i]) {
		i++
	}
	return s[:i], s[i:]
}

func isAllWS(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isWSByte(s[i]) {
			return false
		}
	}
	return true
}

func stripNUL(s string) string {
	if strings.IndexByte(s, 0) < 0 {
		return s
	}
	return strings.ReplaceAll(s, "\x00", "")
}
