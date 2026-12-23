package engine

import (
	"strings"

	"browser/css"
	"browser/dom"
)

// Rendered text for agents (Doc.AgentText): an innerText-like
// collection over computed styles, frames inlined, bounded in output
// bytes and visited nodes, with an explicit stack.

// agentTextMaxVisits bounds the nodes AgentText visits.
const agentTextMaxVisits = 500000

// AgentText returns the rendered text of root (nil: the body of the top
// document) like innerText: display:none subtrees and visibility:hidden
// text are skipped, white space collapses (except in pre-formatted
// text), block boxes are separated by line breaks (paragraphs and
// headings by an empty line), <br> breaks lines, table cells are
// separated by tabs, and frame documents are inlined at their frame
// elements. The result is cut at maxBytes (default 1 MiB; "…" marks the
// cut).
func (d *Doc) AgentText(root *dom.Node, maxBytes int) (out string) {
	defer agentQuiet()
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	if d.ds == nil || d.ds.doc == nil {
		return ""
	}
	ds := d.ds
	if root == nil {
		root = ds.doc.Body()
		if root == nil {
			root = ds.doc.DocumentElement()
		}
		if root == nil {
			return ""
		}
	} else if ds = d.agentDocOf(root); ds == nil || !root.IsConnected() {
		return ""
	}
	if agentInternal(ds) {
		return ""
	}
	c := &agentTextCol{max: maxBytes}
	c.run(ds, root)
	return c.result()
}

type agentTextCol struct {
	b       strings.Builder
	max     int
	full    bool
	breaks  int  // required line breaks pending before the next content
	space   bool // a collapsible space is pending
	lineHas bool // the current line has content
	visits  int
}

func (c *agentTextCol) emit(s string) {
	if c.full || s == "" {
		return
	}
	if c.breaks > 0 {
		if c.b.Len() > 0 {
			c.write(strings.Repeat("\n", min(c.breaks, 2)))
		}
		c.breaks = 0
		c.space = false
		c.lineHas = false
	} else if c.space && c.lineHas {
		c.write(" ")
	}
	c.space = false
	c.write(s)
	c.lineHas = true
}

func (c *agentTextCol) write(s string) {
	if c.full {
		return
	}
	if room := c.max + 1 - c.b.Len(); len(s) > room {
		c.b.WriteString(agentCutBytes(s, room)) // result() cuts at max and marks the cut
		c.full = true
		return
	}
	c.b.WriteString(s)
}

func (c *agentTextCol) breakLine(k int) {
	if c.lineHas || c.b.Len() > 0 {
		c.breaks = max(c.breaks, k)
	}
	c.space = false
}

// literal emits pre-formatted text (line breaks kept).
func (c *agentTextCol) literal(s string) {
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			c.write("\n")
			c.breaks, c.space, c.lineHas = 0, false, false
		}
		if line != "" {
			c.emit(line)
		}
	}
}

func (c *agentTextCol) result() string {
	s := c.b.String()
	if !c.full {
		s = strings.TrimRight(s, " \n\t")
	}
	s = strings.TrimLeft(s, " \n")
	if c.full || len(s) > c.max {
		s = agentCutBytes(strings.TrimSuffix(s, "…"), c.max)
		if !strings.HasSuffix(s, "…") {
			s = agentCutBytes(s, max(len(s)-1, 0)) // full but within max: still mark the cut
		}
	}
	return s
}

// agentTextItem is a stack entry: a node to visit, or the end of an
// element (its trailing break).
type agentTextItem struct {
	ds    *docState
	n     *dom.Node
	end   bool
	brk   int  // trailing required breaks of an element
	pre   bool // pre-formatted white space inherited for text children
	depth int
}

func (c *agentTextCol) run(ds0 *docState, root *dom.Node) {
	for d, i := ds0, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		d.layoutTree() // styles up to date
	}
	stack := []agentTextItem{{ds: ds0, n: root}}
	for len(stack) > 0 && !c.full {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if it.end {
			if it.brk > 0 {
				c.breakLine(it.brk)
			}
			continue
		}
		c.visits++
		if c.visits > agentTextMaxVisits || it.depth > 4096 {
			c.full = true
			break
		}
		n, ds := it.n, it.ds
		switch n.Type {
		case dom.TextNode, dom.CDATASectionNode:
			p := n.FlatTreeParent()
			if p == nil || p.Type != dom.ElementNode {
				continue
			}
			cs := ds.res.Style(p)
			if cs == nil || cs.Visibility != css.VisibilityVisible {
				continue
			}
			if cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserve || cs.WhiteSpaceCollapse == css.WhiteSpaceCollapseBreakSpaces {
				c.literal(n.Data)
				continue
			}
			c.text(n.Data, cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserveBreaks)
			continue
		case dom.ElementNode:
		case dom.DocumentNode, dom.DocumentFragmentNode:
			for k := n.LastChild; k != nil; k = k.PrevSibling {
				stack = append(stack, agentTextItem{ds: ds, n: k, depth: it.depth + 1})
			}
			continue
		default:
			continue
		}
		cs := ds.res.Style(n)
		if cs == nil || cs.Display.IsNone() {
			continue
		}
		switch n.LocalName {
		case "script", "style", "template", "noscript", "head", "title":
			// noscript content is shown (and parsed as elements) when
			// scripts are blocked (sitesettings.go)
			if n.IsHTML() && (n.LocalName != "noscript" || ds.scripting) {
				continue
			}
		case "br":
			if cs.Visibility == css.VisibilityVisible {
				c.write("\n")
				c.breaks, c.space, c.lineHas = 0, false, false
			}
			continue
		case "input", "textarea", "select", "img", "video", "audio", "canvas", "svg", "iframe", "frame", "object", "embed":
			if child := ds.frames[n]; child != nil && !child.unloaded && child.doc != nil {
				child.layoutTree()
				body := child.doc.Body()
				if body == nil {
					body = child.doc.DocumentElement()
				}
				if body != nil && !agentInternal(child) {
					c.breakLine(1)
					stack = append(stack, agentTextItem{end: true, brk: 1})
					stack = append(stack, agentTextItem{ds: child, n: body, depth: it.depth + 1})
				}
				continue
			}
			if n.LocalName == "select" && cs.Visibility == css.VisibilityVisible {
				if o := n.SelectedOption(); o != nil {
					c.space = true
					c.emit(agentCollapse(o.OptionText()))
					c.space = true
				}
			}
			if n.LocalName == "img" && cs.Visibility == css.VisibilityVisible {
				c.space = true // atomic inline: keeps the words around it apart
			}
			continue
		}
		brk := 0
		switch d := cs.Display; {
		case d.IsContents():
		case d.Outer == css.DisplayOuterInternal && d.Inner == css.DisplayTableCell:
			if agentPrevCell(ds, n) {
				c.emit("\t")
				c.space = false
			}
		case d.Outer == css.DisplayOuterInternal && (d.Inner == css.DisplayTableRow || d.Inner == css.DisplayTableCaption):
			brk = 1
		case d.IsBlockLevel():
			brk = 1
			switch n.LocalName {
			case "p", "h1", "h2", "h3", "h4", "h5", "h6":
				brk = 2
			}
		}
		if brk > 0 {
			c.breakLine(brk)
		}
		stack = append(stack, agentTextItem{end: true, brk: brk})
		kids := dom.FlatTreeChildList(n)
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, agentTextItem{ds: ds, n: kids[i], depth: it.depth + 1})
		}
	}
}

// text emits collapsible text (keepBreaks: pre-line).
func (c *agentTextCol) text(s string, keepBreaks bool) {
	if keepBreaks {
		for i, line := range strings.Split(s, "\n") {
			if i > 0 {
				c.write("\n")
				c.breaks, c.space, c.lineHas = 0, false, false
			}
			c.text(line, false)
		}
		return
	}
	if s == "" {
		return
	}
	lead := agentIsSpace(s[0])
	trail := agentIsSpace(s[len(s)-1])
	words := strings.Fields(s)
	if len(words) == 0 {
		c.space = true
		return
	}
	if lead {
		c.space = true
	}
	c.emit(strings.Join(words, " "))
	if trail {
		c.space = true
	}
}

func agentIsSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\t' || b == '\r' || b == '\f' }

// agentPrevCell reports whether a table cell has a preceding cell in its
// row.
func agentPrevCell(ds *docState, n *dom.Node) bool {
	for x, i := n.PrevSibling, 0; x != nil && i < 10000; x, i = x.PrevSibling, i+1 {
		if x.Type != dom.ElementNode {
			continue
		}
		if cs := ds.res.Style(x); cs != nil && !cs.Display.IsNone() {
			return true
		}
	}
	return false
}
