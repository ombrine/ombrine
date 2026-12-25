// The quirks mode doctype lists come from the HTML Standard (WHATWG, BSD-3-Clause); see THIRD_PARTY_NOTICES.md.

package html

import (
	"strings"

	"browser/dom"
)

// Each mode function returns true if the token must be reprocessed (in the
// possibly changed insertion mode).

// ---------------------------------------------------------------------------
// initial

var quirkyPublicPrefixes = []string{
	"+//silmaril//dtd html pro v0r11 19970101//",
	"-//as//dtd html 3.0 aswedit + extensions//",
	"-//advasoft ltd//dtd html 3.0 aswedit + extensions//",
	"-//ietf//dtd html 2.0 level 1//",
	"-//ietf//dtd html 2.0 level 2//",
	"-//ietf//dtd html 2.0 strict level 1//",
	"-//ietf//dtd html 2.0 strict level 2//",
	"-//ietf//dtd html 2.0 strict//",
	"-//ietf//dtd html 2.0//",
	"-//ietf//dtd html 2.1e//",
	"-//ietf//dtd html 3.0//",
	"-//ietf//dtd html 3.2 final//",
	"-//ietf//dtd html 3.2//",
	"-//ietf//dtd html 3//",
	"-//ietf//dtd html level 0//",
	"-//ietf//dtd html level 1//",
	"-//ietf//dtd html level 2//",
	"-//ietf//dtd html level 3//",
	"-//ietf//dtd html strict level 0//",
	"-//ietf//dtd html strict level 1//",
	"-//ietf//dtd html strict level 2//",
	"-//ietf//dtd html strict level 3//",
	"-//ietf//dtd html strict//",
	"-//ietf//dtd html//",
	"-//metrius//dtd metrius presentational//",
	"-//microsoft//dtd internet explorer 2.0 html strict//",
	"-//microsoft//dtd internet explorer 2.0 html//",
	"-//microsoft//dtd internet explorer 2.0 tables//",
	"-//microsoft//dtd internet explorer 3.0 html strict//",
	"-//microsoft//dtd internet explorer 3.0 html//",
	"-//microsoft//dtd internet explorer 3.0 tables//",
	"-//netscape comm. corp.//dtd html//",
	"-//netscape comm. corp.//dtd strict html//",
	"-//o'reilly and associates//dtd html 2.0//",
	"-//o'reilly and associates//dtd html extended 1.0//",
	"-//o'reilly and associates//dtd html extended relaxed 1.0//",
	"-//sq//dtd html 2.0 hotmetal + extensions//",
	"-//softquad software//dtd hotmetal pro 6.0::19990601::extensions to html 4.0//",
	"-//softquad//dtd hotmetal pro 4.0::19971010::extensions to html 4.0//",
	"-//spyglass//dtd html 2.0 extended//",
	"-//sun microsystems corp.//dtd hotjava html//",
	"-//sun microsystems corp.//dtd hotjava strict html//",
	"-//w3c//dtd html 3 1995-03-24//",
	"-//w3c//dtd html 3.2 draft//",
	"-//w3c//dtd html 3.2 final//",
	"-//w3c//dtd html 3.2//",
	"-//w3c//dtd html 3.2s draft//",
	"-//w3c//dtd html 4.0 frameset//",
	"-//w3c//dtd html 4.0 transitional//",
	"-//w3c//dtd html experimental 19960712//",
	"-//w3c//dtd html experimental 970421//",
	"-//w3c//dtd w3 html//",
	"-//w3o//dtd w3 html 3.0//",
	"-//webtechs//dtd mozilla html 2.0//",
	"-//webtechs//dtd mozilla html//",
}

func doctypeMode(t *token) dom.QuirksMode {
	pub := strings.ToLower(t.publicID)
	sys := strings.ToLower(t.systemID)
	if t.forceQuirks || t.name != "html" {
		return dom.Quirks
	}
	if t.hasPublic {
		switch pub {
		case "-//w3o//dtd w3 html strict 3.0//en//", "-/w3c/dtd html 4.0 transitional/en", "html":
			return dom.Quirks
		}
		for _, pre := range quirkyPublicPrefixes {
			if strings.HasPrefix(pub, pre) {
				return dom.Quirks
			}
		}
	}
	if t.hasSystem && sys == "http://www.ibm.com/data/dtd/v11/ibmxhtml1-transitional.dtd" {
		return dom.Quirks
	}
	if t.hasPublic {
		if (!t.hasSystem || t.systemID == "") &&
			(strings.HasPrefix(pub, "-//w3c//dtd html 4.01 frameset//") ||
				strings.HasPrefix(pub, "-//w3c//dtd html 4.01 transitional//")) {
			return dom.Quirks
		}
		if strings.HasPrefix(pub, "-//w3c//dtd xhtml 1.0 frameset//") ||
			strings.HasPrefix(pub, "-//w3c//dtd xhtml 1.0 transitional//") {
			return dom.LimitedQuirks
		}
		if t.hasSystem && t.systemID != "" &&
			(strings.HasPrefix(pub, "-//w3c//dtd html 4.01 frameset//") ||
				strings.HasPrefix(pub, "-//w3c//dtd html 4.01 transitional//")) {
			return dom.LimitedQuirks
		}
	}
	return dom.NoQuirks
}

func (p *Parser) initialMode(t *token) bool {
	switch t.typ {
	case tkChars:
		_, rest := splitLeadingWS(t.data)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		p.insertComment(t.data, &p.doc.Node)
		return false
	case tkPI:
		p.insertPI(t, &p.doc.Node)
		return false
	case tkDoctype:
		if t.name != "html" || t.hasPublic || (t.hasSystem && t.systemID != "about:legacy-compat") {
			p.parseError("bad-doctype")
		}
		if p.countNode() {
			dt := p.doc.CreateDocumentType(t.name, t.publicID, t.systemID)
			if p.doc.Doctype() == nil && p.doc.DocumentElement() == nil {
				p.doc.AppendChild(dt)
			}
		}
		if !p.opts.IframeSrcdoc {
			p.doc.Mode = doctypeMode(t)
		}
		p.mode = modeBeforeHTML
		return false
	}
	if !p.opts.IframeSrcdoc {
		p.parseError("missing-doctype")
		p.doc.Mode = dom.Quirks
	}
	p.mode = modeBeforeHTML
	return true
}

func (p *Parser) beforeHTMLMode(t *token) bool {
	switch t.typ {
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkComment:
		p.insertComment(t.data, &p.doc.Node)
		return false
	case tkPI:
		p.insertPI(t, &p.doc.Node)
		return false
	case tkChars:
		_, rest := splitLeadingWS(t.data)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkStartTag:
		if t.name == "html" {
			p.countNode()
			el := p.createElement(t, dom.NamespaceHTML, &p.doc.Node)
			insertAt(&p.doc.Node, nil, el)
			p.push(el)
			p.mode = modeBeforeHead
			return false
		}
	case tkEndTag:
		switch t.name {
		case "head", "body", "html", "br":
		default:
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	p.countNode()
	el := p.doc.NewElement(dom.NamespaceHTML, "html")
	insertAt(&p.doc.Node, nil, el)
	p.push(el)
	p.mode = modeBeforeHead
	return true
}

func (p *Parser) beforeHeadMode(t *token) bool {
	switch t.typ {
	case tkChars:
		_, rest := splitLeadingWS(t.data)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "head":
			p.head = p.insertHTML(t)
			p.mode = modeInHead
			return false
		}
	case tkEndTag:
		switch t.name {
		case "head", "body", "html", "br":
		default:
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	p.head = p.insertSynthetic("head")
	p.mode = modeInHead
	return true
}

func (p *Parser) inHeadMode(t *token) bool {
	switch t.typ {
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		p.insertText(ws)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "base", "basefont", "bgsound", "link", "meta":
			p.insertHTMLVoid(t)
			return false
		case "title":
			p.genericRCDATA(t, sRCDATA)
			return false
		case "noscript":
			if p.scripting {
				p.genericRCDATA(t, sRAWTEXT)
				return false
			}
			p.insertHTML(t)
			p.mode = modeInHeadNoscript
			return false
		case "noframes", "style":
			p.genericRCDATA(t, sRAWTEXT)
			return false
		case "script":
			p.insertScript(t)
			return false
		case "template":
			p.startTemplate(t)
			return false
		case "head":
			p.parseError("unexpected-start-tag")
			return false
		}
	case tkEndTag:
		switch t.name {
		case "head":
			p.pop()
			p.mode = modeAfterHead
			return false
		case "body", "html", "br":
		case "template":
			p.endTemplate()
			return false
		default:
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	p.pop()
	p.mode = modeAfterHead
	return true
}

func (p *Parser) genericRCDATA(t *token, state tState) {
	p.insertRawText(t)
	p.tok.state = state
	p.origMode = p.mode
	p.mode = modeText
}

func (p *Parser) insertScript(t *token) {
	if !p.countNode() {
		return
	}
	parent, before := p.appropriatePlace(nil)
	el := p.createElement(t, dom.NamespaceHTML, parent)
	el.SetParserInserted(true)
	if p.fragment {
		el.SetScriptAlreadyStarted(true)
	}
	insertAt(parent, before, el)
	p.push(el)
	p.tok.state = sScriptData
	p.origMode = p.mode
	p.mode = modeText
}

func (p *Parser) startTemplate(t *token) {
	if len(p.oe) >= p.lim.MaxDepth {
		p.parseError("nesting-too-deep")
		return
	}
	p.pushMarker()
	p.framesetOK = false
	p.mode = modeInTemplate
	p.templateModes = append(p.templateModes, modeInTemplate)
	if p.declarativeShadowRoot(t) {
		return
	}
	p.insertHTML(t)
}

// declarativeShadowRoot handles <template shadowrootmode=open|closed>: the
// template element is only pushed onto the stack (never inserted) and its
// contents are the new shadow root of the adjusted current node. It returns
// false when the template must be inserted normally.
func (p *Parser) declarativeShadowRoot(t *token) bool {
	allowed := !p.opts.NoDeclarativeShadowRoots
	if p.fragment {
		allowed = p.opts.AllowDeclarativeShadowRoots
	}
	modeAttr, ok := t.attr("shadowrootmode")
	if !ok || !allowed || len(p.oe) == 0 {
		return false
	}
	var mode dom.ShadowRootMode
	switch dom.ASCIILower(modeAttr) {
	case "open":
		mode = dom.ShadowOpen
	case "closed":
		mode = dom.ShadowClosed
	default:
		return false
	}
	host := p.adjustedCurrentNode()
	if host == nil || host == p.oe[0] {
		return false
	}
	if !p.countNode() {
		return true
	}
	parent, before := p.appropriatePlace(nil)
	tmpl := p.createElement(t, dom.NamespaceHTML, parent)
	_, delegates := t.attr("shadowrootdelegatesfocus")
	_, clonable := t.attr("shadowrootclonable")
	_, serializable := t.attr("shadowrootserializable")
	if host.IsShadowHost() || (p.fragment && host == p.context && p.pendingShadow != nil) {
		p.parseError("duplicate-declarative-shadow-root")
		insertAt(parent, before, tmpl)
		p.push(tmpl)
		return true
	}
	init := dom.ShadowRootInit{Mode: mode, DelegatesFocus: delegates,
		Clonable: clonable, Serializable: serializable}
	attachHost := host
	if p.fragment && host == p.context {
		// Stage the shadow root on a temporary host in p.doc so an aborted
		// fragment parse never mutates the live context element.
		if host.Type != dom.ElementNode || host.Namespace != dom.NamespaceHTML ||
			(!dom.IsValidCustomElementName(host.LocalName) && !dom.IsValidShadowHostName(host.LocalName)) ||
			host.ShadowDepth() >= dom.MaxShadowDepth {
			p.parseError("invalid-declarative-shadow-root")
			insertAt(parent, before, tmpl)
			p.push(tmpl)
			return true
		}
		attachHost = p.doc.NewElement(host.Namespace, host.LocalName)
	}
	sr, err := attachHost.AttachShadow(init)
	if err != nil {
		p.parseError("invalid-declarative-shadow-root")
		insertAt(parent, before, tmpl)
		p.push(tmpl)
		return true
	}
	if p.fragment && host == p.context {
		p.pendingShadow = sr
		p.pendingShadowInit = init
	}
	sh := sr.Shadow()
	sh.Declarative = true
	sh.AvailableToElementInternals = true
	tmpl.TemplateContent = sr
	p.push(tmpl)
	return true
}

func isAFEMarkerElement(n *dom.Node) bool {
	if n == nil || n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "applet", "marquee", "object", "td", "th", "caption", "template":
		return true
	}
	return false
}

func (p *Parser) endTemplate() {
	if !p.hasTemplateOnStack() {
		p.parseError("unexpected-end-tag")
		return
	}
	p.generateImpliedEndTagsThoroughly()
	if !isHTML(p.currentNode(), "template") {
		p.parseError("unexpected-end-tag")
	}
	// Clear markers pushed by any nested marker-creating elements unwound
	// alongside <template>, plus the template's own marker.
	markers := 0
	for len(p.oe) > 0 {
		n := p.pop()
		if isAFEMarkerElement(n) {
			markers++
		}
		if isHTML(n, "template") {
			break
		}
	}
	for i := 0; i < markers; i++ {
		p.clearAFEToMarker()
	}
	if len(p.templateModes) > 0 {
		p.templateModes = p.templateModes[:len(p.templateModes)-1]
	}
	p.resetInsertionMode()
}

func (p *Parser) inHeadNoscriptMode(t *token) bool {
	switch t.typ {
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		if ws != "" {
			p.inHeadMode(&token{typ: tkChars, data: ws})
		}
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment, tkPI:
		return p.inHeadMode(t)
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "basefont", "bgsound", "link", "meta", "noframes", "style":
			return p.inHeadMode(t)
		case "head", "noscript":
			p.parseError("unexpected-start-tag")
			return false
		}
	case tkEndTag:
		switch t.name {
		case "noscript":
			p.pop()
			p.mode = modeInHead
			return false
		case "br":
		default:
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	p.parseError("unexpected-token-in-head-noscript")
	p.pop()
	p.mode = modeInHead
	return true
}

func (p *Parser) afterHeadMode(t *token) bool {
	switch t.typ {
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		p.insertText(ws)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "body":
			p.insertHTML(t)
			p.framesetOK = false
			p.mode = modeInBody
			return false
		case "frameset":
			p.insertHTML(t)
			p.mode = modeInFrameset
			return false
		case "base", "basefont", "bgsound", "link", "meta", "noframes", "script", "style", "template", "title":
			p.parseError("unexpected-start-tag")
			if p.head == nil {
				return false
			}
			p.push(p.head)
			r := p.inHeadMode(t)
			p.removeFromStack(p.head)
			return r
		case "head":
			p.parseError("unexpected-start-tag")
			return false
		}
	case tkEndTag:
		switch t.name {
		case "template":
			return p.inHeadMode(t)
		case "body", "html", "br":
		default:
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	p.insertSynthetic("body")
	p.framesetOK = true
	p.mode = modeInBody
	return true
}

// ---------------------------------------------------------------------------
// in body

func (p *Parser) closeP() {
	p.generateImpliedEndTags("p")
	if !isHTML(p.currentNode(), "p") {
		p.parseError("unexpected-end-tag")
	}
	p.popUntilHTML("p")
}

func (p *Parser) closePInButtonScope() {
	if p.inScopeK(scopeButton, "p") {
		p.closeP()
	}
}

func (p *Parser) inBodyChars(t *token) {
	s := t.data
	if strings.IndexByte(s, 0) >= 0 {
		p.parseError("unexpected-null-character")
		s = stripNUL(s)
		if s == "" {
			return
		}
	}
	p.reconstructAFE()
	p.insertText(s)
	if p.framesetOK && !isAllWS(s) {
		p.framesetOK = false
	}
}

func (p *Parser) inBodyMode(t *token) bool {
	switch t.typ {
	case tkChars:
		p.inBodyChars(t)
		return false
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkEOF:
		if len(p.templateModes) > 0 {
			return p.inTemplateMode(t)
		}
		p.stopParsing()
		return false
	case tkStartTag:
		return p.inBodyStartTag(t)
	case tkEndTag:
		return p.inBodyEndTag(t)
	}
	return false
}

func (p *Parser) mergeAttrs(el *dom.Node, t *token) {
	if el == nil || len(el.Attrs) >= p.lim.MaxAttrs {
		return
	}
	var seen map[string]struct{}
	if len(el.Attrs) > 16 {
		seen = make(map[string]struct{}, len(el.Attrs))
		for _, a := range el.Attrs {
			if a.Namespace == "" {
				seen[a.Name] = struct{}{}
			}
		}
	}
	for _, a := range t.attrs {
		if len(el.Attrs) >= p.lim.MaxAttrs {
			break
		}
		if seen != nil {
			if _, ok := seen[a.Name]; ok {
				continue
			}
			seen[a.Name] = struct{}{}
			el.AppendAttrUnchecked(dom.Attr{Name: a.Name, Value: a.Value})
		} else if !el.HasAttributeNS("", a.Name) {
			el.AppendAttrUnchecked(dom.Attr{Name: a.Name, Value: a.Value})
		}
	}
}

func (p *Parser) inBodyStartTag(t *token) bool {
	switch t.name {
	case "html":
		p.parseError("unexpected-start-tag")
		if p.hasTemplateOnStack() || len(p.oe) == 0 {
			return false
		}
		p.mergeAttrs(p.oe[0], t)
	case "base", "basefont", "bgsound", "link", "meta", "noframes", "script", "style", "template", "title":
		return p.inHeadMode(t)
	case "body":
		p.parseError("unexpected-start-tag")
		if len(p.oe) < 2 || !isHTML(p.oe[1], "body") || p.hasTemplateOnStack() {
			return false
		}
		p.framesetOK = false
		p.mergeAttrs(p.oe[1], t)
	case "frameset":
		p.parseError("unexpected-start-tag")
		if len(p.oe) < 2 || !isHTML(p.oe[1], "body") || !p.framesetOK {
			return false
		}
		if b := p.oe[1]; b.Parent != nil {
			b.Remove()
		}
		for len(p.oe) > 1 {
			p.pop()
		}
		p.insertHTML(t)
		p.mode = modeInFrameset
	case "address", "article", "aside", "blockquote", "center", "details", "dialog", "dir", "div",
		"dl", "fieldset", "figcaption", "figure", "footer", "header", "hgroup", "main", "menu", "nav",
		"ol", "p", "search", "section", "summary", "ul":
		p.closePInButtonScope()
		p.insertHTML(t)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		p.closePInButtonScope()
		if isHTML(p.currentNode(), "h1", "h2", "h3", "h4", "h5", "h6") {
			p.parseError("unexpected-start-tag")
			p.pop()
		}
		p.insertHTML(t)
	case "pre", "listing":
		p.closePInButtonScope()
		p.insertHTML(t)
		p.ignoreLF = true
		p.framesetOK = false
	case "form":
		if p.form != nil && !p.parsingTemplateContents() {
			p.parseError("unexpected-start-tag")
			return false
		}
		p.closePInButtonScope()
		el := p.insertHTML(t)
		if !p.parsingTemplateContents() && el != nil {
			p.form = el
		}
	case "li":
		p.framesetOK = false
		for i := len(p.oe) - 1; i >= 0; i-- {
			node := p.oe[i]
			if isHTML(node, "li") {
				p.generateImpliedEndTags("li")
				if !isHTML(p.currentNode(), "li") {
					p.parseError("unexpected-start-tag")
				}
				p.popUntilHTML("li")
				break
			}
			if isSpecial(node) && !isHTML(node, "address", "div", "p") {
				break
			}
		}
		p.closePInButtonScope()
		p.insertHTML(t)
	case "dd", "dt":
		p.framesetOK = false
		for i := len(p.oe) - 1; i >= 0; i-- {
			node := p.oe[i]
			if isHTML(node, "dd", "dt") {
				name := node.LocalName
				p.generateImpliedEndTags(name)
				if !isHTML(p.currentNode(), name) {
					p.parseError("unexpected-start-tag")
				}
				p.popUntilHTML(name)
				break
			}
			if isSpecial(node) && !isHTML(node, "address", "div", "p") {
				break
			}
		}
		p.closePInButtonScope()
		p.insertHTML(t)
	case "plaintext":
		p.closePInButtonScope()
		if p.insertHTML(t) != nil {
			p.tok.state = sPLAINTEXT
		}
	case "button":
		if p.inScope("button") {
			p.parseError("unexpected-start-tag")
			p.generateImpliedEndTags()
			p.popUntilHTML("button")
		}
		p.reconstructAFE()
		p.insertHTML(t)
		p.framesetOK = false
	case "a":
		for i := len(p.afe) - 1; i >= 0; i-- {
			e := p.afe[i]
			if e.el == nil {
				break
			}
			if isHTML(e.el, "a") {
				p.parseError("unexpected-start-tag")
				existing := e.el
				p.adoptionAgency(t)
				p.removeAFE(existing)
				p.removeFromStack(existing)
				break
			}
		}
		p.reconstructAFE()
		p.pushAFE(p.insertHTML(t), t)
	case "b", "big", "code", "em", "font", "i", "s", "small", "strike", "strong", "tt", "u":
		p.reconstructAFE()
		p.pushAFE(p.insertHTML(t), t)
	case "nobr":
		p.reconstructAFE()
		if p.inScope("nobr") {
			p.parseError("unexpected-start-tag")
			p.adoptionAgency(t)
			p.reconstructAFE()
		}
		p.pushAFE(p.insertHTML(t), t)
	case "applet", "marquee", "object":
		p.reconstructAFE()
		if p.insertHTML(t) != nil {
			p.pushMarker()
		}
		p.framesetOK = false
	case "table":
		if p.doc.Mode != dom.Quirks {
			p.closePInButtonScope()
		}
		if p.insertHTML(t) != nil {
			p.framesetOK = false
			p.mode = modeInTable
		}
	case "area", "br", "embed", "img", "keygen", "wbr":
		p.reconstructAFE()
		p.insertHTMLVoid(t)
		p.framesetOK = false
	case "input":
		if isHTML(p.context, "select") {
			p.parseError("unexpected-start-tag")
			return false
		}
		if p.inScope("select") {
			p.parseError("unexpected-start-tag")
			p.popUntilHTML("select")
		}
		p.reconstructAFE()
		p.insertHTMLVoid(t)
		if v, ok := t.attr("type"); !ok || dom.ASCIILower(v) != "hidden" {
			p.framesetOK = false
		}
	case "param", "source", "track":
		p.insertHTMLVoid(t)
	case "hr":
		p.closePInButtonScope()
		if p.inScope("select") {
			p.generateImpliedEndTags()
			if p.inScope("option") || p.inScope("optgroup") {
				p.parseError("unexpected-start-tag")
			}
		}
		p.insertHTMLVoid(t)
		p.framesetOK = false
	case "image":
		p.parseError("unexpected-start-tag")
		t.name = "img"
		return true
	case "textarea":
		if p.insertRawText(t) != nil {
			p.ignoreLF = true
			p.tok.state = sRCDATA
			p.origMode = p.mode
			p.framesetOK = false
			p.mode = modeText
		}
	case "xmp":
		p.closePInButtonScope()
		p.reconstructAFE()
		p.framesetOK = false
		p.genericRCDATA(t, sRAWTEXT)
	case "iframe":
		p.framesetOK = false
		p.genericRCDATA(t, sRAWTEXT)
	case "noembed":
		p.genericRCDATA(t, sRAWTEXT)
	case "noscript":
		if p.scripting {
			p.genericRCDATA(t, sRAWTEXT)
			return false
		}
		p.reconstructAFE()
		p.insertHTML(t)
	case "select":
		if isHTML(p.context, "select") {
			p.parseError("unexpected-start-tag")
			return false
		}
		if p.inScope("select") {
			p.parseError("unexpected-start-tag")
			p.popUntilHTML("select")
			return false
		}
		p.reconstructAFE()
		p.insertHTML(t)
		p.framesetOK = false
	case "option":
		if p.inScope("select") {
			p.generateImpliedEndTags("optgroup")
			if p.inScope("option") {
				p.parseError("unexpected-start-tag")
			}
		} else if isHTML(p.currentNode(), "option") {
			p.pop()
		}
		p.reconstructAFE()
		p.insertHTML(t)
	case "optgroup":
		if p.inScope("select") {
			p.generateImpliedEndTags()
			if p.inScope("option") || p.inScope("optgroup") {
				p.parseError("unexpected-start-tag")
			}
		} else if isHTML(p.currentNode(), "option") {
			p.pop()
		}
		p.reconstructAFE()
		p.insertHTML(t)
	case "rb", "rtc":
		if p.inScope("ruby") {
			p.generateImpliedEndTags()
			if !isHTML(p.currentNode(), "ruby") {
				p.parseError("unexpected-start-tag")
			}
		}
		p.insertHTML(t)
	case "rp", "rt":
		if p.inScope("ruby") {
			p.generateImpliedEndTags("rtc")
			if !isHTML(p.currentNode(), "rtc", "ruby") {
				p.parseError("unexpected-start-tag")
			}
		}
		p.insertHTML(t)
	case "math":
		p.reconstructAFE()
		adjustMathMLAttrs(t)
		adjustForeignAttrs(t)
		p.insertElementForToken(t, dom.NamespaceMathML, !t.selfClosing)
		if t.selfClosing {
			t.ackSelf = true
		}
	case "svg":
		p.reconstructAFE()
		adjustSVGAttrs(t)
		adjustForeignAttrs(t)
		p.insertElementForToken(t, dom.NamespaceSVG, !t.selfClosing)
		if t.selfClosing {
			t.ackSelf = true
		}
	case "caption", "col", "colgroup", "frame", "head", "tbody", "td", "tfoot", "th", "thead", "tr":
		p.parseError("unexpected-start-tag")
	default:
		p.reconstructAFE()
		p.insertHTML(t)
	}
	return false
}

func (p *Parser) inBodyEndTag(t *token) bool {
	switch t.name {
	case "template":
		return p.inHeadMode(t)
	case "body", "html":
		if !p.inScope("body") {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.mode = modeAfterBody
		return t.name == "html"
	case "address", "article", "aside", "blockquote", "button", "center", "details", "dialog",
		"dir", "div", "dl", "fieldset", "figcaption", "figure", "footer", "header", "hgroup",
		"listing", "main", "menu", "nav", "ol", "pre", "search", "section", "select", "summary", "ul":
		if !p.inScope(t.name) {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.generateImpliedEndTags()
		if !isHTML(p.currentNode(), t.name) {
			p.parseError("unexpected-end-tag")
		}
		p.popUntilHTML(t.name)
	case "form":
		if !p.parsingTemplateContents() {
			node := p.form
			p.form = nil
			if node == nil || !p.nodeInScope(node) {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.generateImpliedEndTags()
			if p.currentNode() != node {
				p.parseError("unexpected-end-tag")
			}
			p.removeFromStack(node)
		} else {
			if !p.inScope("form") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.generateImpliedEndTags()
			if !isHTML(p.currentNode(), "form") {
				p.parseError("unexpected-end-tag")
			}
			p.popUntilHTML("form")
		}
	case "p":
		if !p.inScopeK(scopeButton, "p") {
			p.parseError("unexpected-end-tag")
			p.insertSynthetic("p")
		}
		p.closeP()
	case "li":
		if !p.inScopeK(scopeListItem, "li") {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.generateImpliedEndTags("li")
		if !isHTML(p.currentNode(), "li") {
			p.parseError("unexpected-end-tag")
		}
		p.popUntilHTML("li")
	case "dd", "dt":
		if !p.inScope(t.name) {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.generateImpliedEndTags(t.name)
		if !isHTML(p.currentNode(), t.name) {
			p.parseError("unexpected-end-tag")
		}
		p.popUntilHTML(t.name)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if !p.inScope("h1", "h2", "h3", "h4", "h5", "h6") {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.generateImpliedEndTags()
		if !isHTML(p.currentNode(), t.name) {
			p.parseError("unexpected-end-tag")
		}
		p.popUntilHTML("h1", "h2", "h3", "h4", "h5", "h6")
	case "a", "b", "big", "code", "em", "font", "i", "nobr", "s", "small", "strike", "strong", "tt", "u":
		p.adoptionAgency(t)
	case "applet", "marquee", "object":
		if !p.inScope(t.name) {
			p.parseError("unexpected-end-tag")
			return false
		}
		p.generateImpliedEndTags()
		if !isHTML(p.currentNode(), t.name) {
			p.parseError("unexpected-end-tag")
		}
		p.popUntilHTML(t.name)
		p.clearAFEToMarker()
	case "br":
		p.parseError("unexpected-end-tag")
		bt := &token{typ: tkStartTag, name: "br"}
		p.reconstructAFE()
		p.insertHTMLVoid(bt)
		p.framesetOK = false
	default:
		p.anyOtherEndTag(t)
	}
	return false
}

func (p *Parser) anyOtherEndTag(t *token) {
	for i := len(p.oe) - 1; i >= 0; i-- {
		node := p.oe[i]
		if isHTML(node, t.name) {
			p.generateImpliedEndTags(t.name)
			if p.currentNode() != node {
				p.parseError("unexpected-end-tag")
			}
			p.popUntilNode(node)
			return
		}
		if isSpecial(node) {
			p.parseError("unexpected-end-tag")
			return
		}
	}
}

// adoptionAgency implements the adoption agency algorithm.
func (p *Parser) adoptionAgency(t *token) {
	subject := t.name
	if cn := p.currentNode(); isHTML(cn, subject) && p.afeIndex(cn) < 0 {
		p.pop()
		return
	}
	for outer := 0; outer < 8; outer++ {
		// formatting element: last in AFE after last marker with tag name subject
		fi := -1
		for i := len(p.afe) - 1; i >= 0; i-- {
			e := p.afe[i]
			if e.el == nil {
				break
			}
			if isHTML(e.el, subject) {
				fi = i
				break
			}
		}
		if fi < 0 {
			p.anyOtherEndTag(t)
			return
		}
		fe := p.afe[fi].el
		feStack := p.stackIndex(fe)
		if feStack < 0 {
			p.parseError("adoption-agency-1.2")
			p.afe = append(p.afe[:fi], p.afe[fi+1:]...)
			return
		}
		if !p.nodeInScope(fe) {
			p.parseError("adoption-agency-4.4")
			return
		}
		if fe != p.currentNode() {
			p.parseError("adoption-agency-1.3")
		}
		var furthest *dom.Node
		fbStack := -1
		for i := feStack + 1; i < len(p.oe); i++ {
			if isSpecial(p.oe[i]) {
				furthest, fbStack = p.oe[i], i
				break
			}
		}
		if furthest == nil {
			for len(p.oe) > feStack {
				p.pop()
			}
			p.removeAFE(fe)
			return
		}
		common := p.oe[feStack-1]
		bookmark := fi // position in AFE: new element goes here
		node, lastNode := furthest, furthest
		nodeStack := fbStack
		for inner := 1; ; inner++ {
			nodeStack--
			node = p.oe[nodeStack]
			if node == fe {
				break
			}
			ni := p.afeIndex(node)
			if inner > 3 && ni >= 0 {
				p.afe = append(p.afe[:ni], p.afe[ni+1:]...)
				if ni < bookmark {
					bookmark--
				}
				ni = -1
			}
			if ni < 0 {
				p.removeStackAt(nodeStack)
				continue
			}
			p.countNode()
			nel := p.createElement(p.afe[ni].tok, dom.NamespaceHTML, common)
			p.afe[ni].el = nel
			p.setStack(nodeStack, nel)
			node = nel
			if lastNode == furthest {
				bookmark = ni + 1
			}
			node.AppendChild(lastNode)
			lastNode = node
		}
		// insert lastNode at the appropriate place for inserting a node, with common as override
		parent, before := p.appropriatePlace(common)
		if lastNode.Parent != nil {
			lastNode.Remove()
		}
		insertAt(parent, before, lastNode)
		// new element for the formatting element's token
		p.countNode()
		fi = p.afeIndex(fe)
		newEl := p.createElement(p.afe[fi].tok, dom.NamespaceHTML, furthest)
		for c := furthest.FirstChild; c != nil; c = furthest.FirstChild {
			newEl.AppendChild(c)
		}
		furthest.AppendChild(newEl)
		entry := afeEntry{el: newEl, tok: p.afe[fi].tok, attrHash: p.afe[fi].attrHash}
		p.afe = append(p.afe[:fi], p.afe[fi+1:]...)
		if fi < bookmark {
			bookmark--
		}
		if bookmark > len(p.afe) {
			bookmark = len(p.afe)
		}
		p.afe = append(p.afe, afeEntry{})
		copy(p.afe[bookmark+1:], p.afe[bookmark:])
		p.afe[bookmark] = entry
		p.removeFromStack(fe)
		fbi := p.stackIndex(furthest)
		p.insertStackAt(fbi+1, newEl)
	}
}

// ---------------------------------------------------------------------------
// text

func (p *Parser) textMode(t *token) bool {
	switch t.typ {
	case tkChars:
		p.insertText(t.data)
	case tkEOF:
		p.parseError("eof-in-text")
		cn := p.currentNode()
		if isHTML(cn, "script") {
			cn.SetScriptAlreadyStarted(true)
		}
		p.pop()
		p.mode = p.origMode
		return true
	case tkEndTag:
		if t.name == "script" {
			script := p.pop()
			p.mode = p.origMode
			p.runScript(script)
			return false
		}
		p.pop()
		p.mode = p.origMode
	}
	return false
}

// runScript invokes OnScript for a script element whose end tag was seen.
func (p *Parser) runScript(script *dom.Node) {
	if p.opts.OnScript == nil || p.fragment || script == nil || script.ScriptAlreadyStarted() {
		return
	}
	p.flushPendingText()
	p.savedIPs = append(p.savedIPs, p.insertionPoint)
	p.insertionPoint = p.tok.pos
	p.scriptNesting++
	func() {
		defer func() {
			if !recoverPanics {
				return
			}
			if r := recover(); r != nil {
				_ = r // a panicking callback must not corrupt the parser state
			}
		}()
		p.opts.OnScript(script)
	}()
	p.scriptNesting--
	p.insertionPoint = p.savedIPs[len(p.savedIPs)-1]
	p.savedIPs = p.savedIPs[:len(p.savedIPs)-1]
}

// ---------------------------------------------------------------------------
// tables

func (p *Parser) clearStackBackTo(names ...string) {
	for len(p.oe) > 0 && !isHTML(p.currentNode(), names...) {
		p.pop()
	}
}

func (p *Parser) clearToTableContext() { p.clearStackBackTo("table", "template", "html") }
func (p *Parser) clearToTableBodyContext() {
	p.clearStackBackTo("tbody", "tfoot", "thead", "template", "html")
}
func (p *Parser) clearToTableRowContext() { p.clearStackBackTo("tr", "template", "html") }

func (p *Parser) inTableMode(t *token) bool {
	switch t.typ {
	case tkChars:
		if isHTML(p.currentNode(), "table", "tbody", "template", "tfoot", "thead", "tr") {
			p.pendingTable.Reset()
			p.pendingTableNonWS = false
			p.origMode = p.mode
			p.mode = modeInTableText
			return true
		}
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		switch t.name {
		case "caption":
			p.clearToTableContext()
			if p.insertHTML(t) != nil {
				p.pushMarker()
				p.mode = modeInCaption
			}
			return false
		case "colgroup":
			p.clearToTableContext()
			if p.insertHTML(t) != nil {
				p.mode = modeInColumnGroup
			}
			return false
		case "col":
			p.clearToTableContext()
			if p.insertSynthetic("colgroup") == nil {
				return false
			}
			p.mode = modeInColumnGroup
			return true
		case "tbody", "tfoot", "thead":
			p.clearToTableContext()
			if p.insertHTML(t) != nil {
				p.mode = modeInTableBody
			}
			return false
		case "td", "th", "tr":
			p.clearToTableContext()
			if p.insertSynthetic("tbody") == nil {
				return false
			}
			p.mode = modeInTableBody
			return true
		case "table":
			p.parseError("unexpected-start-tag")
			if !p.inScopeK(scopeTable, "table") {
				return false
			}
			p.popUntilHTML("table")
			p.resetInsertionMode()
			return true
		case "style", "script", "template":
			return p.inHeadMode(t)
		case "input":
			if v, ok := t.attr("type"); ok && dom.ASCIILower(v) == "hidden" {
				p.parseError("unexpected-start-tag")
				p.insertHTMLVoid(t)
				return false
			}
		case "form":
			p.parseError("unexpected-start-tag")
			if p.form != nil && !p.parsingTemplateContents() {
				return false
			}
			el := p.insertHTMLVoid(t)
			if !p.parsingTemplateContents() && el != nil {
				p.form = el
			}
			return false
		}
	case tkEndTag:
		switch t.name {
		case "table":
			if !p.inScopeK(scopeTable, "table") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.popUntilHTML("table")
			p.resetInsertionMode()
			return false
		case "body", "caption", "col", "colgroup", "html", "tbody", "td", "tfoot", "th", "thead", "tr":
			p.parseError("unexpected-end-tag")
			return false
		case "template":
			return p.inHeadMode(t)
		}
	case tkEOF:
		return p.inBodyMode(t)
	}
	p.parseError("foster-parenting")
	p.foster = true
	r := p.inBodyMode(t)
	p.foster = false
	return r
}

func (p *Parser) inTableTextMode(t *token) bool {
	if t.typ == tkChars {
		s := t.data
		if strings.IndexByte(s, 0) >= 0 {
			p.parseError("unexpected-null-character")
			s = stripNUL(s)
		}
		p.pendingTable.WriteString(s)
		if !p.pendingTableNonWS && !isAllWS(s) {
			p.pendingTableNonWS = true
		}
		return false
	}
	s := p.pendingTable.String()
	p.pendingTable.Reset()
	if p.pendingTableNonWS {
		p.parseError("foster-parenting-text")
		p.foster = true
		p.inBodyChars(&token{typ: tkChars, data: s})
		p.foster = false
	} else {
		p.insertText(s)
	}
	p.pendingTableNonWS = false
	p.mode = p.origMode
	return true
}

func (p *Parser) closeCaption() bool {
	if !p.inScopeK(scopeTable, "caption") {
		p.parseError("unexpected-end-tag")
		return false
	}
	p.generateImpliedEndTags()
	if !isHTML(p.currentNode(), "caption") {
		p.parseError("unexpected-end-tag")
	}
	p.popUntilHTML("caption")
	p.clearAFEToMarker()
	p.mode = modeInTable
	return true
}

func (p *Parser) inCaptionMode(t *token) bool {
	switch t.typ {
	case tkStartTag:
		switch t.name {
		case "caption", "col", "colgroup", "tbody", "td", "tfoot", "th", "thead", "tr":
			return p.closeCaption()
		}
	case tkEndTag:
		switch t.name {
		case "caption":
			p.closeCaption()
			return false
		case "table":
			return p.closeCaption()
		case "body", "col", "colgroup", "html", "tbody", "td", "tfoot", "th", "thead", "tr":
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	return p.inBodyMode(t)
}

func (p *Parser) inColumnGroupMode(t *token) bool {
	switch t.typ {
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		p.insertText(ws)
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "col":
			p.insertHTMLVoid(t)
			return false
		case "template":
			return p.inHeadMode(t)
		}
	case tkEndTag:
		switch t.name {
		case "colgroup":
			if !isHTML(p.currentNode(), "colgroup") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.pop()
			p.mode = modeInTable
			return false
		case "col":
			p.parseError("unexpected-end-tag")
			return false
		case "template":
			return p.inHeadMode(t)
		}
	case tkEOF:
		return p.inBodyMode(t)
	}
	if !isHTML(p.currentNode(), "colgroup") {
		p.parseError("unexpected-token-in-column-group")
		return false
	}
	p.pop()
	p.mode = modeInTable
	return true
}

func (p *Parser) inTableBodyMode(t *token) bool {
	switch t.typ {
	case tkStartTag:
		switch t.name {
		case "tr":
			p.clearToTableBodyContext()
			if p.insertHTML(t) != nil {
				p.mode = modeInRow
			}
			return false
		case "th", "td":
			p.parseError("unexpected-start-tag")
			p.clearToTableBodyContext()
			if p.insertSynthetic("tr") == nil {
				return false
			}
			p.mode = modeInRow
			return true
		case "caption", "col", "colgroup", "tbody", "tfoot", "thead":
			if !p.inScopeK(scopeTable, "tbody", "thead", "tfoot") {
				p.parseError("unexpected-start-tag")
				return false
			}
			p.clearToTableBodyContext()
			p.pop()
			p.mode = modeInTable
			return true
		}
	case tkEndTag:
		switch t.name {
		case "tbody", "tfoot", "thead":
			if !p.inScopeK(scopeTable, t.name) {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.clearToTableBodyContext()
			p.pop()
			p.mode = modeInTable
			return false
		case "table":
			if !p.inScopeK(scopeTable, "tbody", "thead", "tfoot") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.clearToTableBodyContext()
			p.pop()
			p.mode = modeInTable
			return true
		case "body", "caption", "col", "colgroup", "html", "td", "th", "tr":
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	return p.inTableMode(t)
}

func (p *Parser) inRowMode(t *token) bool {
	switch t.typ {
	case tkStartTag:
		switch t.name {
		case "th", "td":
			p.clearToTableRowContext()
			if p.insertHTML(t) != nil {
				p.mode = modeInCell
				p.pushMarker()
			}
			return false
		case "caption", "col", "colgroup", "tbody", "tfoot", "thead", "tr":
			if !p.inScopeK(scopeTable, "tr") {
				p.parseError("unexpected-start-tag")
				return false
			}
			p.clearToTableRowContext()
			p.pop()
			p.mode = modeInTableBody
			return true
		}
	case tkEndTag:
		switch t.name {
		case "tr":
			if !p.inScopeK(scopeTable, "tr") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.clearToTableRowContext()
			p.pop()
			p.mode = modeInTableBody
			return false
		case "table":
			if !p.inScopeK(scopeTable, "tr") {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.clearToTableRowContext()
			p.pop()
			p.mode = modeInTableBody
			return true
		case "tbody", "tfoot", "thead":
			if !p.inScopeK(scopeTable, t.name) {
				p.parseError("unexpected-end-tag")
				return false
			}
			if !p.inScopeK(scopeTable, "tr") {
				return false
			}
			p.clearToTableRowContext()
			p.pop()
			p.mode = modeInTableBody
			return true
		case "body", "caption", "col", "colgroup", "html", "td", "th":
			p.parseError("unexpected-end-tag")
			return false
		}
	}
	return p.inTableMode(t)
}

func (p *Parser) closeCell() {
	p.generateImpliedEndTags()
	if !isHTML(p.currentNode(), "td", "th") {
		p.parseError("unexpected-end-tag")
	}
	p.popUntilHTML("td", "th")
	p.clearAFEToMarker()
	p.mode = modeInRow
}

func (p *Parser) inCellMode(t *token) bool {
	switch t.typ {
	case tkEndTag:
		switch t.name {
		case "td", "th":
			if !p.inScopeK(scopeTable, t.name) {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.generateImpliedEndTags()
			if !isHTML(p.currentNode(), t.name) {
				p.parseError("unexpected-end-tag")
			}
			p.popUntilHTML(t.name)
			p.clearAFEToMarker()
			p.mode = modeInRow
			return false
		case "body", "caption", "col", "colgroup", "html":
			p.parseError("unexpected-end-tag")
			return false
		case "table", "tbody", "tfoot", "thead", "tr":
			if !p.inScopeK(scopeTable, t.name) {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.closeCell()
			return true
		}
	case tkStartTag:
		switch t.name {
		case "caption", "col", "colgroup", "tbody", "td", "tfoot", "th", "thead", "tr":
			if !p.inScopeK(scopeTable, "td", "th") {
				// can happen at the depth limit; ignore
				p.parseError("unexpected-start-tag")
				return false
			}
			p.closeCell()
			return true
		}
	}
	return p.inBodyMode(t)
}

// ---------------------------------------------------------------------------
// template

func (p *Parser) switchTemplateMode(m insertionMode) bool {
	if len(p.templateModes) > 0 {
		p.templateModes = p.templateModes[:len(p.templateModes)-1]
	}
	p.templateModes = append(p.templateModes, m)
	p.mode = m
	return true
}

func (p *Parser) inTemplateMode(t *token) bool {
	switch t.typ {
	case tkChars, tkComment, tkPI, tkDoctype:
		return p.inBodyMode(t)
	case tkStartTag:
		switch t.name {
		case "base", "basefont", "bgsound", "link", "meta", "noframes", "script", "style", "template", "title":
			return p.inHeadMode(t)
		case "caption", "colgroup", "tbody", "tfoot", "thead":
			return p.switchTemplateMode(modeInTable)
		case "col":
			return p.switchTemplateMode(modeInColumnGroup)
		case "tr":
			return p.switchTemplateMode(modeInTableBody)
		case "td", "th":
			return p.switchTemplateMode(modeInRow)
		default:
			return p.switchTemplateMode(modeInBody)
		}
	case tkEndTag:
		if t.name == "template" {
			return p.inHeadMode(t)
		}
		p.parseError("unexpected-end-tag")
		return false
	case tkEOF:
		if !p.hasTemplateOnStack() {
			p.stopParsing()
			return false
		}
		p.parseError("eof-in-template")
		p.popUntilHTML("template")
		p.clearAFEToMarker()
		if len(p.templateModes) > 0 {
			p.templateModes = p.templateModes[:len(p.templateModes)-1]
		}
		p.resetInsertionMode()
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// after body / frameset

func (p *Parser) afterBodyMode(t *token) bool {
	switch t.typ {
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		if ws != "" {
			p.inBodyMode(&token{typ: tkChars, data: ws})
		}
		if rest == "" {
			return false
		}
		t.data = rest
	case tkComment:
		if len(p.oe) > 0 {
			p.insertComment(t.data, p.oe[0])
		}
		return false
	case tkPI:
		if len(p.oe) > 0 {
			p.insertPI(t, p.oe[0])
		}
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		if t.name == "html" {
			return p.inBodyMode(t)
		}
	case tkEndTag:
		if t.name == "html" {
			if p.context != nil {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.mode = modeAfterAfterBody
			return false
		}
	case tkEOF:
		p.stopParsing()
		return false
	}
	p.parseError("unexpected-token-after-body")
	p.mode = modeInBody
	return true
}

func (p *Parser) inFramesetMode(t *token) bool {
	switch t.typ {
	case tkChars:
		var sb strings.Builder
		for i := 0; i < len(t.data); i++ {
			if isWSByte(t.data[i]) {
				sb.WriteByte(t.data[i])
			}
		}
		if sb.Len() != len(t.data) {
			p.parseError("unexpected-character-in-frameset")
		}
		p.insertText(sb.String())
	case tkComment:
		p.insertComment(t.data, nil)
	case tkPI:
		p.insertPI(t, nil)
	case tkDoctype:
		p.parseError("unexpected-doctype")
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "frameset":
			p.insertHTML(t)
		case "frame":
			p.insertHTMLVoid(t)
		case "noframes":
			return p.inHeadMode(t)
		default:
			p.parseError("unexpected-start-tag")
		}
	case tkEndTag:
		if t.name == "frameset" {
			if len(p.oe) == 1 {
				p.parseError("unexpected-end-tag")
				return false
			}
			p.pop()
			if p.context == nil && !isHTML(p.currentNode(), "frameset") {
				p.mode = modeAfterFrameset
			}
			return false
		}
		p.parseError("unexpected-end-tag")
	case tkEOF:
		p.stopParsing()
	}
	return false
}

func wsOnly(s string) (string, bool) {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if isWSByte(s[i]) {
			sb.WriteByte(s[i])
		}
	}
	return sb.String(), sb.Len() == len(s)
}

func (p *Parser) afterFramesetMode(t *token) bool {
	switch t.typ {
	case tkChars:
		ws, all := wsOnly(t.data)
		if !all {
			p.parseError("unexpected-character-after-frameset")
		}
		p.insertText(ws)
	case tkComment:
		p.insertComment(t.data, nil)
	case tkPI:
		p.insertPI(t, nil)
	case tkDoctype:
		p.parseError("unexpected-doctype")
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "noframes":
			return p.inHeadMode(t)
		default:
			p.parseError("unexpected-start-tag")
		}
	case tkEndTag:
		if t.name == "html" {
			p.mode = modeAfterAfterFrameset
			return false
		}
		p.parseError("unexpected-end-tag")
	case tkEOF:
		p.stopParsing()
	}
	return false
}

func (p *Parser) afterAfterBodyMode(t *token) bool {
	switch t.typ {
	case tkComment:
		p.insertComment(t.data, &p.doc.Node)
		return false
	case tkPI:
		p.insertPI(t, &p.doc.Node)
		return false
	case tkDoctype:
		return p.inBodyMode(t)
	case tkChars:
		ws, rest := splitLeadingWS(t.data)
		if ws != "" {
			p.inBodyMode(&token{typ: tkChars, data: ws})
		}
		if rest == "" {
			return false
		}
		t.data = rest
	case tkStartTag:
		if t.name == "html" {
			return p.inBodyMode(t)
		}
	case tkEOF:
		p.stopParsing()
		return false
	}
	p.parseError("unexpected-token-after-after-body")
	p.mode = modeInBody
	return true
}

func (p *Parser) afterAfterFramesetMode(t *token) bool {
	switch t.typ {
	case tkComment:
		p.insertComment(t.data, &p.doc.Node)
	case tkPI:
		p.insertPI(t, &p.doc.Node)
	case tkDoctype:
		return p.inBodyMode(t)
	case tkChars:
		ws, all := wsOnly(t.data)
		if ws != "" {
			p.inBodyMode(&token{typ: tkChars, data: ws})
		}
		if !all {
			p.parseError("unexpected-character-after-after-frameset")
		}
	case tkStartTag:
		switch t.name {
		case "html":
			return p.inBodyMode(t)
		case "noframes":
			return p.inHeadMode(t)
		default:
			p.parseError("unexpected-start-tag")
		}
	case tkEOF:
		p.stopParsing()
	default:
		p.parseError("unexpected-token")
	}
	return false
}
