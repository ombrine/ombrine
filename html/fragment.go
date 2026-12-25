package html

import (
	"io"

	"browser/dom"
)

// ParseFragment implements the HTML fragment parsing algorithm with the
// given context element. The returned nodes are detached, owned by the
// context element's node document.
func ParseFragment(r io.Reader, context *dom.Node) ([]*dom.Node, error) {
	lim := DefaultLimits()
	maxBytes := int64(lim.MaxInputSize)*4 + 4
	data, err := io.ReadAll(io.LimitReader(r, maxBytes))
	if err != nil {
		return nil, err
	}
	return ParseFragmentString(string(data), context, ParseOptions{}), nil
}

// ParseFragmentString is ParseFragment over a string with options (Limits,
// StripControlChars, OnError). If context is nil a <body> context in a new
// document is used. ScriptingEnabled is taken from the context's document.
func ParseFragmentString(s string, context *dom.Node, opts ParseOptions) []*dom.Node {
	nodes, _ := ParseFragmentChecked(s, context, opts)
	return nodes
}

// ParseFragmentChecked is ParseFragmentString that gives up when the
// script that asked for the parse is interrupted (opts.Interrupt, else
// the context document's InterruptHook: Stop, the script time limit,
// page close) or the context document's DOM budget is exhausted: it
// then returns no nodes and ErrInterrupted or ErrDOMBudget, so callers
// abort before touching the tree (innerHTML leaves the old children).
func ParseFragmentChecked(s string, context *dom.Node, opts ParseOptions) ([]*dom.Node, error) {
	var owner *dom.Document
	if context == nil {
		owner = dom.NewDocument()
		context = owner.NewElement(dom.NamespaceHTML, "body")
	} else {
		owner = context.OwnerDocument
	}
	if context.Type == dom.DocumentFragmentNode && context.Host != nil {
		context = context.Host
	}
	tmp := dom.NewDocument()
	tmp.Mode = owner.Mode
	tmp.URL = owner.URL
	tmp.SetBudget(owner.Budget()) // the nodes are the owner page's (dom/budget.go)
	opts.ScriptingEnabled = owner.ScriptingEnabled
	p := newParser(tmp, opts)
	p.intrDoc = owner // its InterruptHook and budget
	p.fragment = true
	p.context = context
	p.scripting = owner.ScriptingEnabled

	if context.Namespace == dom.NamespaceHTML {
		switch context.LocalName {
		case "title", "textarea":
			p.tok.state = sRCDATA
		case "style", "xmp", "iframe", "noembed", "noframes":
			p.tok.state = sRAWTEXT
		case "script":
			p.tok.state = sScriptData
		case "noscript":
			if p.scripting {
				p.tok.state = sRAWTEXT
			}
		case "plaintext":
			p.tok.state = sPLAINTEXT
		}
	}
	root := tmp.NewElement(dom.NamespaceHTML, "html")
	tmp.AppendChild(root)
	p.push(root)
	if isHTML(context, "template") {
		p.templateModes = append(p.templateModes, modeInTemplate)
	}
	p.contextTok = &token{typ: tkStartTag, name: context.LocalName, attrs: context.Attrs}
	p.resetInsertionMode()
	for n := context; n != nil; n = n.Parent {
		if isHTML(n, "form") {
			p.form = n
			break
		}
	}
	p.Write(s)
	if p.abort == nil {
		p.Close()
	}
	if p.abort != nil {
		p.Stop()
		// the partial tree is garbage: stop counting it now, so the
		// page (whose script was stopped) can go on parsing
		owner.Budget().Discard(&tmp.Node)
		return nil, p.abort
	}

	if p.pendingShadow != nil {
		if realSR, err := context.AttachShadow(p.pendingShadowInit); err == nil {
			sh := realSR.Shadow()
			sh.Declarative = true
			sh.AvailableToElementInternals = true
			for c := p.pendingShadow.FirstChild; c != nil; c = p.pendingShadow.FirstChild {
				c.Remove()
				owner.AdoptNode(c)
				realSR.AppendChild(c)
			}
		}
	}

	var out []*dom.Node
	for c := root.FirstChild; c != nil; c = root.FirstChild {
		c.Remove()
		owner.AdoptNode(c)
		out = append(out, c)
	}
	return out, nil
}

// FragmentToNode wraps nodes into a DocumentFragment of doc.
func FragmentToNode(doc *dom.Document, nodes []*dom.Node) *dom.Node {
	f := doc.CreateDocumentFragment()
	for _, n := range nodes {
		f.AppendChild(n)
	}
	return f
}

// InnerHTML returns the innerHTML of n.
func InnerHTML(n *dom.Node) string { return SerializeChildren(n) }

// OuterHTML returns the outerHTML of n.
func OuterHTML(n *dom.Node) string { return Serialize(n) }

// SetInnerHTML implements the innerHTML setter: the markup is parsed with
// n as context and replaces n's children (or a template's contents).
func SetInnerHTML(n *dom.Node, markup string) error {
	ctx := n
	if n.Type == dom.DocumentNode {
		// document.documentElement replacement is not supported via innerHTML
		return &dom.DOMException{Name: "NoModificationAllowedError", Message: "cannot set innerHTML on a document"}
	}
	return setInner(n, ctx, markup, ParseOptions{})
}

// SetHTMLUnsafe implements Element/ShadowRoot.setHTMLUnsafe: like the
// innerHTML setter, but declarative shadow roots are allowed.
func SetHTMLUnsafe(n *dom.Node, markup string) error {
	if n.Type == dom.DocumentNode {
		return &dom.DOMException{Name: "NoModificationAllowedError", Message: "cannot set HTML on a document"}
	}
	return setInner(n, n, markup, ParseOptions{AllowDeclarativeShadowRoots: true})
}

// ParseHTMLUnsafe implements Document.parseHTMLUnsafe: a new HTML document
// (declarative shadow roots enabled, scripting disabled).
func ParseHTMLUnsafe(markup string, url string) *dom.Document {
	return ParseString(markup, ParseOptions{URL: url})
}

func setInner(n, ctx *dom.Node, markup string, opts ParseOptions) error {
	nodes, err := ParseFragmentChecked(markup, ctx, opts)
	if err != nil {
		return err // interrupted or over budget: the old children stay
	}
	target := n
	if isHTML(n, "template") && n.TemplateContent != nil {
		target = n.TemplateContent
		for _, c := range nodes {
			target.OwnerDocument.AdoptNode(c)
		}
	}
	frag := target.OwnerDocument.CreateDocumentFragment()
	for _, c := range nodes {
		frag.AppendChild(c)
	}
	return target.ReplaceChildren(frag)
}

// SetOuterHTML implements the outerHTML setter.
func SetOuterHTML(n *dom.Node, markup string) error {
	parent := n.Parent
	if parent == nil {
		return nil
	}
	if parent.Type == dom.DocumentNode {
		return &dom.DOMException{Name: "NoModificationAllowedError", Message: "cannot replace the document element"}
	}
	ctx := parent
	if parent.Type == dom.DocumentFragmentNode {
		ctx = n.OwnerDocument.NewElement(dom.NamespaceHTML, "body")
	}
	nodes, err := ParseFragmentChecked(markup, ctx, ParseOptions{})
	if err != nil {
		return err
	}
	frag := n.OwnerDocument.CreateDocumentFragment()
	for _, c := range nodes {
		frag.AppendChild(c)
	}
	return parent.ReplaceChild(frag, n)
}

// InsertAdjacentHTML implements Element.insertAdjacentHTML.
func InsertAdjacentHTML(n *dom.Node, position, markup string) error {
	var ctx *dom.Node
	switch dom.ASCIILower(position) {
	case "beforebegin", "afterend":
		ctx = n.Parent
		if ctx == nil || ctx.Type == dom.DocumentNode {
			return &dom.DOMException{Name: "NoModificationAllowedError", Message: "no parent element"}
		}
	case "afterbegin", "beforeend":
		ctx = n
	default:
		return &dom.DOMException{Name: "SyntaxError", Message: "invalid position"}
	}
	if ctx.Type != dom.ElementNode || (n.OwnerDocument.IsHTML && isHTML(ctx, "html")) {
		ctx = n.OwnerDocument.NewElement(dom.NamespaceHTML, "body")
	}
	nodes, err := ParseFragmentChecked(markup, ctx, ParseOptions{})
	if err != nil {
		return err
	}
	frag := n.OwnerDocument.CreateDocumentFragment()
	for _, c := range nodes {
		frag.AppendChild(c)
	}
	_, err = n.InsertAdjacent(position, frag)
	return err
}
