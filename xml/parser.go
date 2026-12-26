package xml

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"browser/dom"
	"browser/html"
)

type rawAttr struct {
	qname, value string
	off          int
}

type openElem struct {
	node   *dom.Node
	qname  string
	nsMark int // len(p.declared) before this element's declarations
	frame  int // len(p.frames) when the element was opened
}

// frame is a suspended input: the parent's text while an entity's
// replacement text is being parsed as content.
type frame struct {
	src    string
	pos    int // resume position in src (after the reference)
	refOff int // offset of the reference in src
	ent    *entity
	depth  int // len(p.stack) when the entity was entered
}

type entity struct {
	name     string
	value    string // replacement text (character references already expanded)
	external bool
	literal  bool // HTML named reference: value is character data, never markup
	active   bool // currently being expanded (recursion detection)
}

type parser struct {
	doc    *dom.Document
	lim    Limits
	docSrc string
	bad    int
	badMsg string

	src string // current input (document or entity replacement text)
	pos int

	frames []frame
	stack  []openElem

	ns       map[string][]string // prefix → stack of bound URIs ("" = default namespace)
	declared []string            // prefixes bound, in order, for unbinding

	text  []byte // pending character data
	buf   []byte // attribute value scratch
	attrs []rawAttr

	nodes        int
	nodeLimitHit bool
	rootSeen     bool
	doctypeSeen  bool
	standalone   bool
	hasExtSubset bool
	peRefSeen    bool

	entities    map[string]*entity
	expansions  int
	entityBytes int

	names map[string]string // interned names

	onScript     func(*dom.Node)
	abort        func() bool
	pollN        int
	htmlEntities bool // DOCTYPE public ID of XHTML/MathML: HTML named references are known
}

func newParser(doc *dom.Document, lim Limits, in input) *parser {
	return &parser{
		doc: doc, lim: lim,
		docSrc: in.src, src: in.src, bad: in.bad, badMsg: in.badMsg,
		ns:    map[string][]string{},
		names: map[string]string{},
	}
}

// ---------------------------------------------------------------------------
// errors

func (p *parser) errAt(off int, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if n := len(p.frames); n > 0 {
		msg += fmt.Sprintf(" (in replacement text of entity %q)", p.frames[n-1].ent.name)
		off = p.frames[0].refOff
	}
	return newSyntaxError(p.docSrc, off, msg)
}

func (p *parser) limitErr(off int, format string, args ...any) error {
	return p.errAt(off, "limit exceeded: "+format, args...)
}

// eof reports reaching the end of the current input inside a construct.
func (p *parser) eof(what string) error {
	if len(p.frames) > 0 {
		return p.errAt(len(p.src), "%s not terminated within entity", what)
	}
	if p.bad >= 0 {
		return p.errAt(p.bad, "%s", p.badMsg)
	}
	return p.errAt(len(p.src), "unexpected end of input in %s", what)
}

// ---------------------------------------------------------------------------
// small helpers

func (p *parser) intern(s string) string {
	if v, ok := p.names[s]; ok {
		return v
	}
	v := strings.Clone(s)
	if len(p.names) < 50000 {
		p.names[v] = v
	}
	return v
}

func (p *parser) skipSpace() bool {
	start := p.pos
	for p.pos < len(p.src) && isSpace(p.src[p.pos]) {
		p.pos++
	}
	return p.pos > start
}

func (p *parser) requireSpace(what string) error {
	if p.skipSpace() {
		return nil
	}
	if p.pos >= len(p.src) {
		return p.eof(what)
	}
	return p.errAt(p.pos, "whitespace required in %s", what)
}

func (p *parser) expect(lit, what string) error {
	if strings.HasPrefix(p.src[p.pos:], lit) {
		p.pos += len(lit)
		return nil
	}
	if strings.HasPrefix(lit, p.src[p.pos:]) {
		return p.eof(what)
	}
	return p.errAt(p.pos, "expected %q in %s", lit, what)
}

// atPrefix reports whether the input continues with lit. If the remaining
// input is a proper prefix of lit, eofErr is true.
func (p *parser) atPrefix(lit string) (match, eofPrefix bool) {
	rest := p.src[p.pos:]
	if strings.HasPrefix(rest, lit) {
		return true, false
	}
	return false, len(rest) < len(lit) && strings.HasPrefix(lit, rest)
}

// scanName scans a Name at p.pos.
func (p *parser) scanName(what string) (string, error) {
	start := p.pos
	end, ok := scanNameAt(p.src, start)
	if !ok {
		if start >= len(p.src) {
			return "", p.eof(what)
		}
		r, _ := utf8.DecodeRuneInString(p.src[start:])
		return "", p.errAt(start, "invalid character %q at start of %s", r, what)
	}
	if end-start > p.lim.MaxNameLen {
		return "", p.limitErr(start, "%s longer than %d bytes", what, p.lim.MaxNameLen)
	}
	p.pos = end
	return p.intern(p.src[start:end]), nil
}

// pollSteps is the number of loop steps between abort/interrupt checks.
const pollSteps = 2048

func (p *parser) checkAbort() error {
	if p.abort != nil && p.abort() {
		return ErrAborted
	}
	if p.doc.BudgetExceeded() {
		return ErrAborted
	}
	if p.doc.InterruptHook != nil && p.doc.InterruptHook() {
		return ErrAborted
	}
	return nil
}

func (p *parser) pollAbort() error {
	if p.pollN++; p.pollN < pollSteps {
		return nil
	}
	p.pollN = 0
	return p.checkAbort()
}

func (p *parser) countNode(off int) error {
	if p.doc.BudgetExceeded() {
		p.nodeLimitHit = true
		return ErrAborted
	}
	if p.nodes >= p.lim.MaxNodes {
		p.nodeLimitHit = true
		return p.limitErr(off, "more than %d nodes", p.lim.MaxNodes)
	}
	p.nodes++
	return nil
}

func (p *parser) parent() *dom.Node {
	if n := len(p.stack); n > 0 {
		e := p.stack[n-1].node
		if e.TemplateContent != nil {
			// HTML "parsing XHTML documents": a template's children go
			// into its template contents
			return e.TemplateContent
		}
		return e
	}
	return &p.doc.Node
}

func (p *parser) appendNode(off int, n *dom.Node) error {
	if err := p.countNode(off); err != nil {
		return err
	}
	p.parent().AppendChild(n)
	return nil
}

func (p *parser) flushText() error {
	if len(p.text) == 0 {
		return nil
	}
	if err := p.countNode(p.pos); err != nil {
		return err
	}
	p.parent().AppendChild(p.doc.CreateTextNode(string(p.text)))
	p.text = p.text[:0]
	return nil
}

// flushOnError appends pending text to the partial document.
func (p *parser) flushOnError() {
	if len(p.text) > 0 && len(p.stack) > 0 && !p.nodeLimitHit && p.nodes < p.lim.MaxNodes {
		p.nodes++
		p.parent().AppendChild(p.doc.CreateTextNode(string(p.text)))
		p.text = p.text[:0]
	}
}

// ---------------------------------------------------------------------------
// main loop

func (p *parser) parse() error {
	if err := p.parseXMLDecl(); err != nil {
		return err
	}
	for {
		if err := p.pollAbort(); err != nil {
			return err
		}
		if p.pos >= len(p.src) {
			if len(p.frames) > 0 {
				if err := p.popFrame(); err != nil {
					return err
				}
				continue
			}
			break
		}
		c := p.src[p.pos]
		if len(p.stack) == 0 {
			// Prolog or epilog (always in the document frame).
			if isSpace(c) {
				p.skipSpace()
				continue
			}
			if c != '<' {
				if p.rootSeen {
					return p.errAt(p.pos, "content after the root element")
				}
				return p.errAt(p.pos, "content before the root element")
			}
			if err := p.parseMarkup(); err != nil {
				return err
			}
			continue
		}
		switch c {
		case '<':
			if err := p.flushText(); err != nil {
				return err
			}
			if err := p.parseMarkup(); err != nil {
				return err
			}
		case '&':
			if err := p.contentRef(); err != nil {
				return err
			}
		default:
			rest := p.src[p.pos:]
			j := strings.IndexAny(rest, "<&")
			if j < 0 {
				j = len(rest)
			}
			// Process large text runs in chunks so abort/interrupt polling runs
			// regularly without splitting a UTF-8 rune or literal "]]>" across chunks.
			if j > 1<<16 {
				j = 1 << 16
				for j > 1 && rest[j]&0xC0 == 0x80 {
					j--
				}
				if j >= 2 && rest[j-1] == ']' {
					if rest[j] == '>' && rest[j-2] == ']' {
						j++
					} else if rest[j] == ']' && j+1 < len(rest) && rest[j+1] == '>' {
						j += 2
					}
				}
			}
			run := rest[:j]
			if strings.IndexByte(run, ']') >= 0 {
				if k := strings.Index(run, "]]>"); k >= 0 {
					return p.errAt(p.pos+k, "']]>' not allowed in character data")
				}
			}
			p.text = append(p.text, run...)
			p.pos += j
		}
	}
	if p.bad >= 0 {
		return p.errAt(p.bad, "%s", p.badMsg)
	}
	if n := len(p.stack); n > 0 {
		return p.errAt(len(p.src), "unexpected end of input: element <%s> not closed", p.stack[n-1].qname)
	}
	if !p.rootSeen {
		return p.errAt(len(p.src), "missing root element")
	}
	return nil
}

func (p *parser) popFrame() error {
	f := p.frames[len(p.frames)-1]
	if n := len(p.stack); n != f.depth {
		return p.errAt(len(p.src), "element <%s> not closed", p.stack[n-1].qname)
	}
	f.ent.active = false
	p.frames = p.frames[:len(p.frames)-1]
	p.src, p.pos = f.src, f.pos
	return nil
}

// parseMarkup parses a construct starting with '<' at p.pos.
func (p *parser) parseMarkup() error {
	s := p.src
	i := p.pos
	if i+1 >= len(s) {
		return p.eof("markup")
	}
	switch s[i+1] {
	case '/':
		return p.parseEndTag()
	case '?':
		return p.parsePI(true)
	case '!':
		if m, e := p.atPrefix("<!--"); m {
			return p.parseComment(true)
		} else if e {
			return p.eof("comment")
		}
		if m, e := p.atPrefix("<![CDATA["); m {
			if len(p.stack) == 0 {
				return p.errAt(i, "CDATA section outside the root element")
			}
			return p.parseCDATA()
		} else if e {
			return p.eof("CDATA section")
		}
		if m, e := p.atPrefix("<!DOCTYPE"); m {
			return p.parseDoctype()
		} else if e {
			return p.eof("DOCTYPE")
		}
		return p.errAt(i, "invalid markup")
	}
	return p.parseStartTag()
}

// ---------------------------------------------------------------------------
// XML declaration

func (p *parser) parseXMLDecl() error {
	s := p.src
	if !strings.HasPrefix(s, "<?xml") {
		return nil
	}
	if len(s) > 5 {
		if end, ok := scanNameAt(s, 2); ok && end > 5 {
			return nil // a PI such as <?xml-stylesheet ...?>
		}
	}
	p.pos = 5
	const what = "XML declaration"
	if err := p.requireSpace(what); err != nil {
		return err
	}
	if err := p.expect("version", what); err != nil {
		return err
	}
	v, voff, err := p.declValue(what)
	if err != nil {
		return err
	}
	if len(v) < 3 || !strings.HasPrefix(v, "1.") || strings.Trim(v[2:], "0123456789") != "" {
		return p.errAt(voff, "unsupported XML version %q", v)
	}
	ws := p.skipSpace()
	if m, _ := p.atPrefix("encoding"); m {
		if !ws {
			return p.errAt(p.pos, "whitespace required before encoding")
		}
		p.pos += len("encoding")
		e, eoff, err := p.declValue(what)
		if err != nil {
			return err
		}
		if !validEncName(e) {
			return p.errAt(eoff, "invalid encoding name %q", e)
		}
		ws = p.skipSpace()
	}
	if m, _ := p.atPrefix("standalone"); m {
		if !ws {
			return p.errAt(p.pos, "whitespace required before standalone")
		}
		p.pos += len("standalone")
		sd, soff, err := p.declValue(what)
		if err != nil {
			return err
		}
		switch sd {
		case "yes":
			p.standalone = true
		case "no":
		default:
			return p.errAt(soff, "standalone must be \"yes\" or \"no\"")
		}
		p.skipSpace()
	}
	return p.expect("?>", what)
}

// declValue parses Eq followed by a quoted value without markup.
func (p *parser) declValue(what string) (string, int, error) {
	p.skipSpace()
	if err := p.expect("=", what); err != nil {
		return "", 0, err
	}
	p.skipSpace()
	if p.pos >= len(p.src) {
		return "", 0, p.eof(what)
	}
	q := p.src[p.pos]
	if q != '"' && q != '\'' {
		return "", 0, p.errAt(p.pos, "expected quoted value in %s", what)
	}
	start := p.pos + 1
	end := strings.IndexByte(p.src[start:], q)
	if end < 0 {
		return "", 0, p.eof(what)
	}
	v := p.src[start : start+end]
	if k := strings.IndexAny(v, "<>?"); k >= 0 {
		return "", 0, p.errAt(start+k, "invalid character in %s", what)
	}
	p.pos = start + end + 1
	return v, start, nil
}

func validEncName(s string) bool {
	if s == "" || !(('A' <= s[0] && s[0] <= 'Z') || ('a' <= s[0] && s[0] <= 'z')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// comments, PIs, CDATA

func (p *parser) parseComment(create bool) error {
	start := p.pos
	body := start + 4
	idx := strings.Index(p.src[body:], "--")
	if idx < 0 {
		return p.eof("comment")
	}
	dd := body + idx
	if dd+2 >= len(p.src) {
		return p.eof("comment")
	}
	if p.src[dd+2] != '>' {
		return p.errAt(dd, "'--' not allowed in comment")
	}
	if idx > p.lim.MaxCommentLen {
		return p.limitErr(start, "comment longer than %d bytes", p.lim.MaxCommentLen)
	}
	p.pos = dd + 3
	if !create {
		return nil
	}
	return p.appendNode(start, p.doc.CreateComment(strings.Clone(p.src[body:dd])))
}

func (p *parser) parsePI(create bool) error {
	start := p.pos
	p.pos += 2
	target, err := p.scanName("processing instruction target")
	if err != nil {
		return err
	}
	if strings.EqualFold(target, "xml") {
		if target == "xml" {
			return p.errAt(start, "XML declaration allowed only at the start of the document")
		}
		return p.errAt(start+2, "reserved processing instruction target %q", target)
	}
	if strings.IndexByte(target, ':') >= 0 {
		return p.errAt(start+2, "colon in processing instruction target %q", target)
	}
	var data string
	if m, _ := p.atPrefix("?>"); m {
		p.pos += 2
	} else {
		if err := p.requireSpace("processing instruction"); err != nil {
			return err
		}
		ds := p.pos
		idx := strings.Index(p.src[ds:], "?>")
		if idx < 0 {
			return p.eof("processing instruction")
		}
		if idx > p.lim.MaxCommentLen {
			return p.limitErr(start, "processing instruction longer than %d bytes", p.lim.MaxCommentLen)
		}
		data = p.src[ds : ds+idx]
		p.pos = ds + idx + 2
	}
	if !create {
		return nil
	}
	return p.appendNode(start, p.doc.NewProcessingInstruction(target, strings.Clone(data)))
}

func (p *parser) parseCDATA() error {
	start := p.pos
	body := start + 9
	idx := strings.Index(p.src[body:], "]]>")
	if idx < 0 {
		return p.eof("CDATA section")
	}
	if idx > p.lim.MaxCommentLen {
		return p.limitErr(start, "CDATA section longer than %d bytes", p.lim.MaxCommentLen)
	}
	p.pos = body + idx + 3
	n, err := p.doc.CreateCDATASection(strings.Clone(p.src[body : body+idx]))
	if err != nil {
		return p.errAt(start, "%v", err)
	}
	return p.appendNode(start, n)
}

// ---------------------------------------------------------------------------
// tags

func (p *parser) parseStartTag() error {
	start := p.pos
	if len(p.stack) == 0 && p.rootSeen {
		return p.errAt(start, "more than one root element")
	}
	p.pos++
	qname, err := p.scanName("element name")
	if err != nil {
		return err
	}
	p.attrs = p.attrs[:0]
	empty := false
	for {
		if err := p.pollAbort(); err != nil {
			return err
		}
		ws := p.skipSpace()
		if p.pos >= len(p.src) {
			return p.eof("start tag")
		}
		c := p.src[p.pos]
		if c == '>' {
			p.pos++
			break
		}
		if c == '/' {
			if p.pos+1 >= len(p.src) {
				return p.eof("start tag")
			}
			if p.src[p.pos+1] != '>' {
				return p.errAt(p.pos+1, "expected '>' after '/' in empty-element tag")
			}
			p.pos += 2
			empty = true
			break
		}
		aoff := p.pos
		if !ws {
			if _, ok := scanNameAt(p.src, aoff); ok {
				return p.errAt(aoff, "whitespace required before attribute")
			}
			r, _ := utf8.DecodeRuneInString(p.src[aoff:])
			return p.errAt(aoff, "unexpected character %q in start tag", r)
		}
		aname, err := p.scanName("attribute name")
		if err != nil {
			return err
		}
		p.skipSpace()
		if p.pos >= len(p.src) {
			return p.eof("start tag")
		}
		if p.src[p.pos] != '=' {
			return p.errAt(p.pos, "expected '=' after attribute name %q", aname)
		}
		p.pos++
		p.skipSpace()
		val, err := p.parseAttrValue()
		if err != nil {
			return err
		}
		if len(p.attrs) >= p.lim.MaxAttrs {
			return p.limitErr(aoff, "more than %d attributes on element <%s>", p.lim.MaxAttrs, qname)
		}
		p.attrs = append(p.attrs, rawAttr{qname: aname, value: val, off: aoff})
	}
	return p.startElement(start, qname, empty)
}

func (p *parser) startElement(start int, qname string, empty bool) error {
	if len(p.stack) >= p.lim.MaxDepth {
		return p.limitErr(start, "element nesting deeper than %d", p.lim.MaxDepth)
	}
	attrs := p.attrs
	// WFC: Unique Att Spec (qualified names).
	if len(attrs) > 1 {
		if len(attrs) <= 16 {
			for j := 1; j < len(attrs); j++ {
				for i := 0; i < j; i++ {
					if attrs[i].qname == attrs[j].qname {
						return p.errAt(attrs[j].off, "duplicate attribute %q", attrs[j].qname)
					}
				}
			}
		} else {
			seen := make(map[string]struct{}, len(attrs))
			for _, a := range attrs {
				if _, dup := seen[a.qname]; dup {
					return p.errAt(a.off, "duplicate attribute %q", a.qname)
				}
				seen[a.qname] = struct{}{}
			}
		}
	}
	// Namespace declarations.
	mark := len(p.declared)
	fail := func(err error) error { p.unbind(mark); return err }
	for _, a := range attrs {
		if a.qname == "xmlns" {
			if a.value == dom.NamespaceXML || a.value == dom.NamespaceXMLNS {
				return fail(p.errAt(a.off, "the default namespace cannot be bound to %q", a.value))
			}
			p.bind("", a.value)
			continue
		}
		if !strings.HasPrefix(a.qname, "xmlns:") {
			continue
		}
		pfx := a.qname[6:]
		if !isNCNameStart(pfx) || strings.IndexByte(pfx, ':') >= 0 {
			return fail(p.errAt(a.off, "invalid namespace prefix in %q", a.qname))
		}
		switch {
		case pfx == "xmlns":
			return fail(p.errAt(a.off, "the xmlns prefix must not be declared"))
		case pfx == "xml":
			if a.value != dom.NamespaceXML {
				return fail(p.errAt(a.off, "the xml prefix cannot be bound to %q", a.value))
			}
			continue
		case a.value == "":
			return fail(p.errAt(a.off, "namespace prefix %q cannot be bound to the empty string", pfx))
		case a.value == dom.NamespaceXML || a.value == dom.NamespaceXMLNS:
			return fail(p.errAt(a.off, "prefix %q cannot be bound to the reserved namespace %q", pfx, a.value))
		}
		p.bind(pfx, a.value)
	}
	// Element name.
	prefix, local, ok := splitQName(qname)
	if !ok {
		return fail(p.errAt(start+1, "invalid qualified name %q", qname))
	}
	if prefix == "xmlns" {
		return fail(p.errAt(start+1, "element name %q must not use the xmlns prefix", qname))
	}
	ns, bound := p.lookup(prefix)
	if !bound {
		return fail(p.errAt(start+1, "unbound namespace prefix %q", prefix))
	}
	// Attributes.
	var dattrs []dom.Attr
	if len(attrs) > 0 {
		dattrs = make([]dom.Attr, len(attrs))
		nsAttrs := 0
		for i, a := range attrs {
			if a.qname == "xmlns" {
				dattrs[i] = dom.Attr{Namespace: dom.NamespaceXMLNS, Name: "xmlns", Value: a.value}
				continue
			}
			ap, al, ok := splitQName(a.qname)
			if !ok {
				return fail(p.errAt(a.off, "invalid qualified name %q", a.qname))
			}
			switch ap {
			case "":
				dattrs[i] = dom.Attr{Name: al, Value: a.value}
			case "xmlns":
				dattrs[i] = dom.Attr{Namespace: dom.NamespaceXMLNS, Prefix: ap, Name: al, Value: a.value}
				nsAttrs++
			default:
				ans, ok := p.lookup(ap)
				if !ok {
					return fail(p.errAt(a.off, "unbound namespace prefix %q", ap))
				}
				dattrs[i] = dom.Attr{Namespace: ans, Prefix: ap, Name: al, Value: a.value}
				nsAttrs++
			}
		}
		// Expanded-name uniqueness among namespaced attributes.
		if nsAttrs > 1 {
			if err := p.checkExpandedDup(attrs, dattrs, nsAttrs); err != nil {
				return fail(err)
			}
		}
	}
	if err := p.countNode(start); err != nil {
		return fail(err)
	}
	el := p.doc.NewElementPrefix(ns, prefix, local)
	if len(dattrs) > 0 {
		el.InitAttrs(dattrs)
	}
	if isScript(el) {
		el.SetParserInserted(true) // HTML "XML parser": parser-inserted, not force-async
	}
	p.parent().AppendChild(el)
	p.rootSeen = true
	if empty {
		p.unbind(mark)
		if p.onScript != nil && isScript(el) {
			p.onScript(el)
			if err := p.checkAbort(); err != nil {
				return err
			}
		}
		return nil
	}
	p.stack = append(p.stack, openElem{node: el, qname: qname, nsMark: mark, frame: len(p.frames)})
	return nil
}

func (p *parser) checkExpandedDup(attrs []rawAttr, dattrs []dom.Attr, n int) error {
	if n <= 16 {
		for j := range dattrs {
			if dattrs[j].Namespace == "" {
				continue
			}
			for i := 0; i < j; i++ {
				if dattrs[i].Namespace == dattrs[j].Namespace && dattrs[i].Name == dattrs[j].Name {
					return p.errAt(attrs[j].off, "duplicate attribute {%s}%s", dattrs[j].Namespace, dattrs[j].Name)
				}
			}
		}
		return nil
	}
	seen := make(map[[2]string]struct{}, n)
	for j, a := range dattrs {
		if a.Namespace == "" {
			continue
		}
		k := [2]string{a.Namespace, a.Name}
		if _, dup := seen[k]; dup {
			return p.errAt(attrs[j].off, "duplicate attribute {%s}%s", a.Namespace, a.Name)
		}
		seen[k] = struct{}{}
	}
	return nil
}

// splitQName splits a QName into prefix and local part.
func splitQName(q string) (prefix, local string, ok bool) {
	c := strings.IndexByte(q, ':')
	if c < 0 {
		return "", q, true
	}
	prefix, local = q[:c], q[c+1:]
	if prefix == "" || !isNCNameStart(local) || strings.IndexByte(local, ':') >= 0 {
		return "", "", false
	}
	return prefix, local, true
}

func (p *parser) bind(prefix, uri string) {
	p.ns[prefix] = append(p.ns[prefix], uri)
	p.declared = append(p.declared, prefix)
}

func (p *parser) unbind(mark int) {
	for i := len(p.declared) - 1; i >= mark; i-- {
		pfx := p.declared[i]
		st := p.ns[pfx]
		p.ns[pfx] = st[:len(st)-1]
	}
	p.declared = p.declared[:mark]
}

func (p *parser) lookup(prefix string) (string, bool) {
	if prefix == "xml" {
		return dom.NamespaceXML, true
	}
	st := p.ns[prefix]
	if len(st) == 0 {
		return "", prefix == ""
	}
	return st[len(st)-1], true
}

func (p *parser) parseEndTag() error {
	start := p.pos
	if len(p.stack) == 0 {
		return p.errAt(start, "unexpected end tag")
	}
	p.pos += 2
	nstart := p.pos
	end, ok := scanNameAt(p.src, nstart)
	if !ok {
		if nstart >= len(p.src) {
			return p.eof("end tag")
		}
		r, _ := utf8.DecodeRuneInString(p.src[nstart:])
		return p.errAt(nstart, "invalid character %q at start of end tag name", r)
	}
	name := p.src[nstart:end]
	p.pos = end
	top := p.stack[len(p.stack)-1]
	if name != top.qname {
		return p.errAt(start, "mismatched end tag: expected </%s>, found </%s>", top.qname, name)
	}
	if top.frame != len(p.frames) {
		return p.errAt(start, "end tag </%s> closes an element opened outside this entity", name)
	}
	p.skipSpace()
	if p.pos >= len(p.src) {
		return p.eof("end tag")
	}
	if p.src[p.pos] != '>' {
		return p.errAt(p.pos, "expected '>' in end tag </%s>", name)
	}
	p.pos++
	p.stack = p.stack[:len(p.stack)-1]
	p.unbind(top.nsMark)
	if p.onScript != nil && isScript(top.node) {
		if err := p.flushText(); err != nil {
			return err
		}
		p.onScript(top.node)
		if err := p.checkAbort(); err != nil {
			return err
		}
	}
	return nil
}

// isScript reports whether n is an HTML or SVG script element.
func isScript(n *dom.Node) bool {
	return n.LocalName == "script" && (n.Namespace == dom.NamespaceHTML || n.Namespace == dom.NamespaceSVG)
}

// ---------------------------------------------------------------------------
// attribute values and references

func (p *parser) parseAttrValue() (string, error) {
	if p.pos >= len(p.src) {
		return "", p.eof("attribute value")
	}
	q := p.src[p.pos]
	if q != '"' && q != '\'' {
		return "", p.errAt(p.pos, "attribute value must be quoted")
	}
	start := p.pos + 1
	s := p.src
	slow := false
	i := start
	for ; i < len(s); i++ {
		c := s[i]
		if c == q {
			break
		}
		switch c {
		case '<':
			return "", p.errAt(i, "'<' not allowed in attribute value")
		case '&', '\t', '\n', '\r':
			slow = true
		}
	}
	if i >= len(s) {
		return "", p.eof("attribute value")
	}
	p.pos = i + 1
	if i-start > p.lim.MaxAttrValueLen {
		return "", p.limitErr(start, "attribute value longer than %d bytes", p.lim.MaxAttrValueLen)
	}
	if !slow {
		return strings.Clone(s[start:i]), nil
	}
	p.buf = p.buf[:0]
	if err := p.appendAttrText(s[start:i], start, 0, 0); err != nil {
		return "", err
	}
	return string(p.buf), nil
}

// appendAttrText normalizes attribute value text into p.buf, expanding
// references. If depth == 0, text is p.src[base:...]; otherwise text is
// entity replacement text and errors are reported at refOff.
func (p *parser) appendAttrText(text string, base, refOff, depth int) error {
	at := func(i int) int {
		if depth == 0 {
			return base + i
		}
		return refOff
	}
	for i := 0; i < len(text); {
		if err := p.pollAbort(); err != nil {
			return err
		}
		c := text[i]
		switch c {
		case '\t', '\n', '\r':
			p.buf = append(p.buf, ' ')
			i++
		case '<':
			return p.errAt(at(i), "'<' not allowed in attribute value")
		case '&':
			r, name, n, msg := parseRef(text, i)
			if msg != "" {
				return p.errAt(at(i), "%s", msg)
			}
			roff := at(i)
			i += n
			if name == "" {
				p.buf = utf8.AppendRune(p.buf, r)
				break
			}
			if pre, ok := predefined(name); ok {
				p.buf = append(p.buf, pre)
				break
			}
			e, err := p.lookupEntity(name, roff)
			if err != nil {
				return err
			}
			if e == nil {
				break // undeclared, but declarations may be in unread DTD parts
			}
			if e.external {
				return p.errAt(roff, "reference to external entity %q in attribute value", name)
			}
			if e.literal {
				p.buf = append(p.buf, e.value...)
				break
			}
			if err := p.enterEntity(e, roff, depth); err != nil {
				return err
			}
			e.active = true
			err = p.appendAttrText(e.value, 0, roff, depth+1)
			e.active = false
			if err != nil {
				return err
			}
		default:
			j := i + 1
			for j < len(text) {
				c := text[j]
				if c == '\t' || c == '\n' || c == '\r' || c == '<' || c == '&' {
					break
				}
				j++
			}
			p.buf = append(p.buf, text[i:j]...)
			i = j
		}
		if len(p.buf) > p.lim.MaxAttrValueLen {
			return p.limitErr(at(0), "attribute value longer than %d bytes", p.lim.MaxAttrValueLen)
		}
	}
	return nil
}

func predefined(name string) (byte, bool) {
	switch name {
	case "lt":
		return '<', true
	case "gt":
		return '>', true
	case "amp":
		return '&', true
	case "apos":
		return '\'', true
	case "quot":
		return '"', true
	}
	return 0, false
}

// parseRef parses a reference at s[i] == '&'. For a character reference it
// returns the character (name == ""); for an entity reference the name.
// n is the length of the reference; msg is non-empty on error.
func parseRef(s string, i int) (r rune, name string, n int, msg string) {
	j := i + 1
	if j < len(s) && s[j] == '#' {
		j++
		hex := false
		if j < len(s) && s[j] == 'x' {
			hex = true
			j++
		}
		ds := j
		var v rune
		for j < len(s) {
			c := s[j]
			var d rune
			switch {
			case '0' <= c && c <= '9':
				d = rune(c - '0')
			case hex && 'a' <= c && c <= 'f':
				d = rune(c-'a') + 10
			case hex && 'A' <= c && c <= 'F':
				d = rune(c-'A') + 10
			default:
				d = -1
			}
			if d < 0 {
				break
			}
			if v <= 0x10FFFF {
				if hex {
					v = v*16 + d
				} else {
					v = v*10 + d
				}
			}
			j++
		}
		if j == ds || j >= len(s) || s[j] != ';' {
			return 0, "", 0, "malformed character reference"
		}
		if !isXMLChar(v) {
			return 0, "", 0, "character reference to an illegal character"
		}
		return v, "", j + 1 - i, ""
	}
	end, ok := scanNameAt(s, j)
	if !ok {
		return 0, "", 0, "'&' must start a character or entity reference (use &amp;)"
	}
	if end >= len(s) || s[end] != ';' {
		return 0, "", 0, "entity reference missing ';'"
	}
	return 0, s[j:end], end + 1 - i, ""
}

// lookupEntity returns the declared entity, nil if an undeclared reference
// may be ignored, or an error.
func (p *parser) lookupEntity(name string, off int) (*entity, error) {
	if e := p.entities[name]; e != nil {
		return e, nil
	}
	if p.htmlEntities {
		if v, ok := html.LookupNamedReference(name); ok {
			return &entity{name: name, value: v, literal: true}, nil
		}
	}
	if (p.hasExtSubset || p.peRefSeen) && !p.standalone {
		return nil, nil
	}
	return nil, p.errAt(off, "undefined entity %q", name)
}

// enterEntity checks recursion and budgets before expanding e.
func (p *parser) enterEntity(e *entity, off, depth int) error {
	if e.active {
		return p.errAt(off, "recursive reference to entity %q", e.name)
	}
	if depth >= p.lim.MaxEntityDepth {
		return p.limitErr(off, "entity references nested deeper than %d", p.lim.MaxEntityDepth)
	}
	p.expansions++
	if p.expansions > p.lim.MaxEntityExpansions {
		return p.limitErr(off, "more than %d entity expansions", p.lim.MaxEntityExpansions)
	}
	p.entityBytes += len(e.value)
	if p.entityBytes > p.lim.MaxEntityBytes {
		return p.limitErr(off, "entity expansion produced more than %d bytes", p.lim.MaxEntityBytes)
	}
	return nil
}

func (p *parser) contentRef() error {
	off := p.pos
	r, name, n, msg := parseRef(p.src, off)
	if msg != "" {
		return p.errAt(off, "%s", msg)
	}
	if name == "" {
		p.text = utf8.AppendRune(p.text, r)
		p.pos += n
		return nil
	}
	if c, ok := predefined(name); ok {
		p.text = append(p.text, c)
		p.pos += n
		return nil
	}
	e, err := p.lookupEntity(name, off)
	if err != nil {
		return err
	}
	if e == nil || e.external {
		p.pos += n // never loaded
		return nil
	}
	if e.literal {
		p.text = append(p.text, e.value...)
		p.pos += n
		return nil
	}
	if err := p.enterEntity(e, off, len(p.frames)); err != nil {
		return err
	}
	e.active = true
	p.frames = append(p.frames, frame{src: p.src, pos: off + n, refOff: off, ent: e, depth: len(p.stack)})
	p.src, p.pos = e.value, 0
	return nil
}
