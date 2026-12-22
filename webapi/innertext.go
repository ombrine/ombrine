package webapi

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// innerText implements the HTML "rendered text collection steps"
// (HTMLElement.innerText getter) over computed styles: display:none
// subtrees are skipped, visibility:hidden text is omitted, white space is
// collapsed per formatting context as CSS does (trimmed at line starts and
// ends, kept around atomic inlines), text-transform is applied, <br>
// yields "\n", block-level boxes are surrounded by one required line break
// and <p> by two, table cells are separated by "\t" and rows by "\n".
func (w *Window) innerText(n *dom.Node) string {
	r := w.host.Resolver()
	if r == nil || !n.IsConnected() || !elementRendered(r, n) {
		return n.TextContent()
	}
	c := &itCollector{r: r}
	c.push()
	c.children(n, 0)
	return c.result()
}

// elementRendered reports whether n and its ancestors are displayed (no
// display:none in the ancestor chain).
func elementRendered(r *style.Resolver, n *dom.Node) bool {
	for x, i := n, 0; x != nil && x.Type == dom.ElementNode && i < 4096; x, i = x.FlatTreeParent(), i+1 {
		cs := r.Style(x)
		if cs == nil || cs.Display.IsNone() {
			return false
		}
	}
	return true
}

// itItem is a string or a required line break count (str == "" && brk >= 0).
type itItem struct {
	str string
	brk int // -1 for strings
}

// itCtx is the white-space state of one inline formatting context.
type itCtx struct {
	pendingSpace bool // a collapsible space waits for following content
	lineContent  bool // the current line has content
}

type itCollector struct {
	r     *style.Resolver
	items []itItem
	ctxs  []itCtx
	size  int
	// capitalize state: the previous character was part of a word
	inWord bool
}

const innerTextMaxBytes = 64 << 20

func (c *itCollector) push() { c.ctxs = append(c.ctxs, itCtx{}) }
func (c *itCollector) pop() {
	if len(c.ctxs) > 1 {
		c.ctxs = c.ctxs[:len(c.ctxs)-1]
	}
}
func (c *itCollector) ctx() *itCtx { return &c.ctxs[len(c.ctxs)-1] }

func (c *itCollector) emit(s string) {
	if s == "" || c.size > innerTextMaxBytes {
		return
	}
	c.size += len(s)
	c.items = append(c.items, itItem{str: s, brk: -1})
}

// content flushes a pending collapsible space before visible content.
func (c *itCollector) content() {
	x := c.ctx()
	if x.pendingSpace && x.lineContent {
		c.emit(" ")
	}
	x.pendingSpace = false
	x.lineContent = true
}

// lineBreak ends the current line: pending collapsible spaces are dropped.
func (c *itCollector) lineBreak() {
	x := c.ctx()
	x.pendingSpace = false
	x.lineContent = false
	c.inWord = false
}

func (c *itCollector) required(k int) {
	c.lineBreak()
	c.items = append(c.items, itItem{brk: k})
}

// noTextChildren are elements whose DOM children are not rendered as text.
var noTextChildren = map[string]bool{
	"textarea": true, "input": true, "select": true, "img": true, "video": true,
	"audio": true, "canvas": true, "iframe": true, "object": true, "embed": true,
	"meter": true, "progress": true, "frame": true, "frameset": true, "math": false,
}

func (c *itCollector) children(n *dom.Node, depth int) {
	if depth > 512 {
		return
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		switch ch.Type {
		case dom.TextNode, dom.CDATASectionNode:
			c.text(ch)
		case dom.ElementNode:
			c.element(ch, depth+1)
		}
	}
}

func (c *itCollector) element(el *dom.Node, depth int) {
	cs := c.r.Style(el)
	if cs == nil || cs.Display.IsNone() {
		return
	}
	visible := cs.GetPropertyValue("visibility") == "visible"
	if cs.Display.IsContents() {
		c.children(el, depth)
		return
	}
	if el.IsHTMLElement("br") {
		if visible {
			c.lineBreak()
			c.emit("\n")
		}
		return
	}
	disp := cs.Display
	html := el.Namespace == dom.NamespaceHTML
	isP := visible && html && el.LocalName == "p"
	blockLevel := visible && (disp.IsBlockLevel() || disp.Inner == css.DisplayTableCaption)
	// boxes that start their own inline formatting context
	ownContext := !disp.IsInlineFlow()
	atomic := ownContext && !disp.IsBlockLevel() && !disp.IsInternal()
	switch {
	case isP:
		c.required(2)
	case blockLevel:
		c.required(1)
	case ownContext && !atomic:
		c.lineBreak()
	}
	if atomic && visible {
		c.content()
	}
	if ownContext {
		c.push()
	}
	if html && el.LocalName == "select" {
		c.selectOptions(el, depth)
	} else if !(html && noTextChildren[el.LocalName]) {
		c.children(el, depth)
	}
	if ownContext {
		c.pop()
	}
	if atomic {
		c.ctx().pendingSpace = false
		c.ctx().lineContent = true
		c.inWord = false
	}
	if visible {
		switch disp.Inner {
		case css.DisplayTableCell:
			if nextSiblingWithDisplay(c.r, el, css.DisplayTableCell) {
				c.emit("\t")
			}
		case css.DisplayTableRow:
			if nextRow(c.r, el) {
				c.emit("\n")
			}
		}
	}
	switch {
	case isP:
		c.required(2)
	case blockLevel:
		c.required(1)
	case ownContext && !atomic:
		c.lineBreak()
	}
}

// nextSiblingWithDisplay reports whether a later sibling of el has the
// given internal display (the next cell of a row).
func nextSiblingWithDisplay(r *style.Resolver, el *dom.Node, inner css.DisplayInner) bool {
	for s, i := el.NextSibling, 0; s != nil && i < 100000; s, i = s.NextSibling, i+1 {
		if s.Type != dom.ElementNode {
			continue
		}
		if cs := r.Style(s); cs != nil && cs.Display.Inner == inner && cs.Display.IsInternal() {
			return true
		}
	}
	return false
}

// nextRow reports whether a table row follows el in its table (in a later
// row group too).
func nextRow(r *style.Resolver, el *dom.Node) bool {
	if nextSiblingWithDisplay(r, el, css.DisplayTableRow) {
		return true
	}
	p := el.Parent
	if p == nil || p.Type != dom.ElementNode {
		return false
	}
	pcs := r.Style(p)
	if pcs == nil || !pcs.Display.IsInternal() {
		return false
	}
	for s, i := p.NextSibling, 0; s != nil && i < 100000; s, i = s.NextSibling, i+1 {
		if s.Type != dom.ElementNode {
			continue
		}
		for k := s.FirstChild; k != nil; k = k.NextSibling {
			if k.Type == dom.ElementNode {
				if cs := r.Style(k); cs != nil && cs.Display.Inner == css.DisplayTableRow && cs.Display.IsInternal() {
					return true
				}
			}
		}
	}
	return false
}

func isCollapsibleWS(ch rune) bool {
	return ch == ' ' || ch == '\n' || ch == '\t' || ch == '\r' || ch == '\f'
}

func (c *itCollector) text(t *dom.Node) {
	cs := c.r.Style(t)
	if cs == nil {
		return
	}
	if cs.GetPropertyValue("visibility") != "visible" {
		return
	}
	data := t.Data
	if data == "" {
		return
	}
	wsc := cs.GetPropertyValue("white-space-collapse")
	tt := cs.TextTransform
	switch wsc {
	case "preserve", "break-spaces":
		c.content()
		c.emit(c.transform(data, tt))
		if strings.HasSuffix(data, "\n") {
			c.ctx().lineContent = false
		}
		return
	}
	preserveBreaks := wsc == "preserve-breaks"
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			c.emit(c.transform(b.String(), tt))
			b.Reset()
		}
	}
	for _, ch := range data {
		if preserveBreaks && ch == '\n' {
			flush()
			c.lineBreak()
			c.emit("\n")
			continue
		}
		if isCollapsibleWS(ch) {
			x := c.ctx()
			if x.lineContent {
				x.pendingSpace = true
			}
			continue
		}
		x := c.ctx()
		if x.pendingSpace && x.lineContent {
			b.WriteByte(' ')
			c.inWord = false
		}
		x.pendingSpace = false
		x.lineContent = true
		b.WriteRune(ch)
	}
	flush()
}

// transform applies text-transform.
func (c *itCollector) transform(s string, tt css.TextTransform) string {
	switch tt {
	case css.TextTransformUppercase:
		return strings.ToUpper(s)
	case css.TextTransformLowercase:
		return strings.ToLower(s)
	case css.TextTransformCapitalize:
		var b strings.Builder
		for _, ch := range s {
			word := unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '\'' || ch == '\u2019'
			if word && !c.inWord && unicode.IsLetter(ch) {
				b.WriteRune(unicode.ToTitle(ch))
			} else {
				b.WriteRune(ch)
			}
			c.inWord = word
		}
		return b.String()
	case css.TextTransformFullWidth:
		var b strings.Builder
		for _, ch := range s {
			switch {
			case ch == ' ':
				b.WriteRune('\u3000')
			case ch >= 0x21 && ch <= 0x7e:
				b.WriteRune(ch + 0xfee0)
			default:
				b.WriteRune(ch)
			}
		}
		return b.String()
	}
	if tt != css.TextTransformCapitalize && s != "" {
		r, _ := utf8.DecodeLastRuneInString(s)
		c.inWord = unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return s
}

// result joins the items: required line breaks at the start and end are
// removed, and each run of them becomes as many "\n" as its largest count.
func (c *itCollector) result() string {
	var b strings.Builder
	pending := -1 // largest break count of the current run; -1 outside a run
	started := false
	for _, it := range c.items {
		if it.brk >= 0 {
			if it.brk > pending {
				pending = it.brk
			}
			continue
		}
		if started && pending > 0 {
			b.WriteString(strings.Repeat("\n", pending))
		}
		pending = -1
		started = true
		b.WriteString(it.str)
	}
	return b.String()
}

// selectOptions renders a <select>'s options one per line (as Chromium
// does).
func (c *itCollector) selectOptions(sel *dom.Node, depth int) {
	n := 0
	sel.Walk(func(x *dom.Node) bool {
		n++
		if n > 100000 || x == sel {
			return n <= 100000
		}
		if x.Type == dom.ElementNode && x.IsHTMLElement("option") {
			c.required(1)
			c.content()
			c.emit(strings.Join(strings.Fields(x.TextContent()), " "))
			c.required(1)
			return false
		}
		return x.Type == dom.ElementNode && x.IsHTMLElement("optgroup")
	})
}
