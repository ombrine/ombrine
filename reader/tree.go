package reader

import (
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// node is the extractor's private copy of an element or text node. Only
// the attributes the extractor or the output allowlist need are kept.
type node struct {
	tag   string // lowercase element name; "" for text
	text  string // text nodes
	attrs []attr
	class string
	id    string

	parent, first, last, prev, next *node

	// fixed is set for elements with position: fixed/sticky (inline or
	// computed: overlays such as banners, cookie bars, chat widgets).
	fixed bool
	// blockified is set for inline elements laid out as block/flex/grid
	// items (from computed styles).
	blockified bool

	// content signature (dedupe, extract.go): a hash of the subtree's
	// text and image sources, the base power it carries, its text length
	// (non-space runes) and its images
	sig, sigPow    uint64
	sigLen, sigImg int32

	// scoring (extract.go)
	score       float64
	initialized bool
	dataTable   int8 // 0 unknown, 1 data table, -1 layout table
}

type attr struct{ k, v string }

func (n *node) isText() bool { return n.tag == "" }

func (n *node) get(k string) string {
	for _, a := range n.attrs {
		if a.k == k {
			return a.v
		}
	}
	return ""
}

func (n *node) has(k string) bool {
	for _, a := range n.attrs {
		if a.k == k {
			return true
		}
	}
	return false
}

func (n *node) set(k, v string) {
	for i := range n.attrs {
		if n.attrs[i].k == k {
			n.attrs[i].v = v
			return
		}
	}
	n.attrs = append(n.attrs, attr{k, v})
}

func (n *node) appendChild(c *node) {
	if c.parent != nil {
		c.remove()
	}
	c.parent = n
	c.prev = n.last
	c.next = nil
	if n.last != nil {
		n.last.next = c
	} else {
		n.first = c
	}
	n.last = c
}

func (n *node) insertBefore(c, ref *node) {
	if ref == nil {
		n.appendChild(c)
		return
	}
	if c.parent != nil {
		c.remove()
	}
	c.parent = n
	c.next = ref
	c.prev = ref.prev
	if ref.prev != nil {
		ref.prev.next = c
	} else {
		n.first = c
	}
	ref.prev = c
}

func (n *node) remove() {
	p := n.parent
	if p == nil {
		return
	}
	if n.prev != nil {
		n.prev.next = n.next
	} else {
		p.first = n.next
	}
	if n.next != nil {
		n.next.prev = n.prev
	} else {
		p.last = n.prev
	}
	n.parent, n.prev, n.next = nil, nil, nil
}

// replaceWith puts c where n is.
func (n *node) replaceWith(c *node) {
	if n.parent == nil || c == n {
		return
	}
	n.parent.insertBefore(c, n)
	n.remove()
}

// unwrap replaces n by its children.
func (n *node) unwrap() {
	p := n.parent
	if p == nil {
		return
	}
	for c := n.first; c != nil; {
		nx := c.next
		p.insertBefore(c, n)
		c = nx
	}
	n.remove()
}

// firstElem / nextElem iterate element children.
func (n *node) firstElem() *node {
	for c := n.first; c != nil; c = c.next {
		if !c.isText() {
			return c
		}
	}
	return nil
}

func (n *node) nextElem() *node {
	for c := n.next; c != nil; c = c.next {
		if !c.isText() {
			return c
		}
	}
	return nil
}

func (n *node) elemCount() int {
	k := 0
	for c := n.first; c != nil; c = c.next {
		if !c.isText() {
			k++
		}
	}
	return k
}

// following returns the node after n in document order, skipping n's
// children when skip is set, never leaving root.
func (n *node) following(root *node, skip bool) *node {
	if !skip && n.first != nil {
		return n.first
	}
	for x := n; x != nil && x != root; x = x.parent {
		if x.next != nil {
			return x.next
		}
	}
	return nil
}

// Limits bounds the private copy of a page and the work done on it.
// Zero fields take the defaults.
type Limits struct {
	MaxNodes     int // element and text nodes copied (default 150000)
	MaxDepth     int // nesting kept; deeper nodes are flattened (default 128)
	MaxTextBytes int // text copied (default 8 MiB)
	MaxSteps     int // node visits for one extraction (default 40 million)
}

func (l Limits) withDefaults() Limits {
	if l.MaxNodes <= 0 {
		l.MaxNodes = 150000
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = 128
	}
	if l.MaxTextBytes <= 0 {
		l.MaxTextBytes = 8 << 20
	}
	if l.MaxSteps <= 0 {
		l.MaxSteps = 40_000_000
	}
	return l
}

// keptAttrs are the source attributes copied into the private tree.
var keptAttrs = map[string]bool{
	"href": true, "src": true, "srcset": true, "alt": true, "title": true, "datetime": true,
	"colspan": true, "rowspan": true, "scope": true, "headers": true, "lang": true, "dir": true,
	"start": true, "reversed": true, "type": true, "value": true, "width": true, "height": true,
	"role": true, "aria-modal": true, "rel": true, "itemprop": true, "summary": true, "datatable": true, "name": true,
	"cite": true, "abbr": true, "media": true, "sizes": true, "aria-label": true,
	"data-src": true, "data-srcset": true, "data-lazy-src": true, "data-lazy-srcset": true,
	"data-original": true, "data-url": true, "data-hi-res-src": true, "data-full-src": true,
	"data-lazy": true, "data-orig-file": true, "data-large-file": true,
}

// skipTags are never copied (nor their content).
var skipTags = map[string]bool{
	"script": true, "style": true, "template": true, "head": true, "link": true, "meta": true,
	"base": true, "title": true, "noembed": true, "noframes": true, "frameset": true, "frame": true,
	"canvas": true, "dialog": true, "select": true, "textarea": true, "option": true,
	"datalist": true, "slot": true, "map": true, "area": true, "param": true, "track": true,
	"input": true, "button": true, "menu": true,
}

// copier builds the private tree from a DOM subtree.
type copier struct {
	lim        Limits
	nodes      int
	text       int
	hidden     func(*dom.Node) bool
	fixed      func(*dom.Node) bool
	blockified func(*dom.Node) bool
	full       bool // a limit was reached
	visits     int  // source nodes looked at, skipped ones included

	pend    *node           // text node whose merged text is in pendBuf
	pendBuf strings.Builder // (see flushText)
}

// flushText stores the buffered merged text into its node.
func (c *copier) flushText() {
	if c.pend != nil {
		c.pend.text = c.pendBuf.String()
		c.pend = nil
	}
	c.pendBuf.Reset()
}

// maxAttrName bounds the class and id strings kept for scoring (the
// regexps run over them once per element and attempt).
const maxAttrName = 2048

type copyFrame struct {
	src   *dom.Node
	dst   *node
	depth int
}

// copyTree copies root (an element) into a private tree.
func (c *copier) copyTree(root *dom.Node) *node {
	out := &node{tag: "body"}
	stack := []copyFrame{}
	for k := root.LastChild; k != nil; k = k.PrevSibling {
		stack = append(stack, copyFrame{k, out, 1})
	}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		c.visits++
		if c.nodes >= c.lim.MaxNodes || c.text >= c.lim.MaxTextBytes || c.visits > 4*c.lim.MaxNodes {
			c.full = true
			break
		}
		s := f.src
		switch s.Type {
		case dom.TextNode, dom.CDATASectionNode:
			d := s.Data
			if d == "" {
				continue
			}
			if room := c.lim.MaxTextBytes - c.text; len(d) > room {
				d = cutUTF8(d, room)
				c.full = true
			}
			c.text += len(d)
			// merge adjacent text (comments between pieces):
			// buffered, as repeated += is quadratic
			if l := f.dst.last; l != nil && l.isText() {
				if l != c.pend {
					c.flushText()
					c.pend = l
					c.pendBuf.WriteString(l.text)
				}
				c.pendBuf.WriteString(d)
				continue
			}
			c.nodes++
			f.dst.appendChild(&node{text: d})
			continue
		case dom.ElementNode:
		default:
			continue
		}
		tag := s.LocalName
		switch s.Namespace {
		case dom.NamespaceHTML:
		case dom.NamespaceSVG:
			continue // icons, charts: not article text
		case dom.NamespaceMathML:
			if tag != "math" {
				// inside a formula without alttext: its tokens
				// (mi, mo, mn, mrow...) keep their text
				if tag == "annotation" || tag == "annotation-xml" {
					continue
				}
				tag = "span"
				break
			}
			// formulas: keep their text (annotation alttext when given)
			if alt, ok := s.GetAttribute("alttext"); ok && strings.TrimSpace(alt) != "" {
				if room := c.lim.MaxTextBytes - c.text; len(alt) > room {
					alt = cutUTF8(alt, room)
					c.full = true
				}
				c.text += len(alt)
				c.nodes += 2
				f.dst.appendChild(&node{tag: "code"})
				f.dst.last.appendChild(&node{text: alt})
				continue
			}
			tag = "span"
		default:
			continue
		}
		if skipTags[tag] || c.isHidden(s, tag) {
			continue
		}
		if tag == "noscript" {
			// with scripting off its content is ordinary markup; with
			// scripting on it is raw text: images of lazy loaders are
			// recovered from either form only when nothing else shows
			if s.FirstChild != nil && s.FirstChild == s.LastChild && s.FirstChild.Type == dom.TextNode {
				continue
			}
			tag = "span"
		}
		n := &node{tag: tag}
		for _, a := range s.Attrs {
			if a.Namespace != "" {
				continue
			}
			switch {
			case a.Name == "class":
				n.class = cutUTF8(a.Value, maxAttrName)
			case a.Name == "id":
				n.id = cutUTF8(a.Value, maxAttrName)
			case a.Name == "style":
				n.fixed = inlineFixed(a.Value)
			case keptAttrs[a.Name]:
				if len(a.Value) > 8192 && a.Name != "src" {
					continue
				}
				if len(a.Value) > 1<<20 {
					continue // huge data: URL
				}
				n.attrs = append(n.attrs, attr{a.Name, a.Value})
			}
		}
		if !n.fixed && c.fixed != nil && c.fixed(s) {
			n.fixed = true
		}
		if c.blockified != nil && c.blockified(s) {
			n.blockified = true
		}
		c.nodes++
		f.dst.appendChild(n)
		depth := f.depth + 1
		dst := n
		if depth > c.lim.MaxDepth {
			// flatten: children go to the deepest kept ancestor
			dst = f.dst
			depth = f.depth
			c.full = true
		}
		kids := s
		if s.LocalName == "template" && s.TemplateContent != nil {
			kids = s.TemplateContent
		}
		if sr := s.ShadowRoot(); sr != nil && s.FirstChild == nil {
			kids = sr // open or closed: web components that render text
		}
		for k := kids.LastChild; k != nil; k = k.PrevSibling {
			stack = append(stack, copyFrame{k, dst, depth})
		}
		if dst != n {
			// the element itself stays as an empty marker in place;
			// its children follow it as siblings
			continue
		}
	}
	c.flushText()
	return out
}

// isHidden reports elements the reader never shows.
func (c *copier) isHidden(s *dom.Node, tag string) bool {
	if s.HasAttribute("hidden") {
		return true
	}
	if v, ok := s.GetAttribute("aria-hidden"); ok && strings.EqualFold(strings.TrimSpace(v), "true") {
		// Wikimedia marks its fallback images aria-hidden
		if !strings.Contains(s.GetAttr("class"), "fallback-image") {
			return true
		}
	}
	if st, ok := s.GetAttribute("style"); ok && len(st) < 4096 {
		st = strings.ToLower(st)
		if strings.Contains(st, "display") || strings.Contains(st, "visibility") {
			st = strings.ReplaceAll(st, " ", "")
			if strings.Contains(st, "display:none") || strings.Contains(st, "visibility:hidden") {
				return true
			}
		}
	}
	if cls := s.GetAttr("class"); cls != "" && isScreenReaderOnlyClass(cls) {
		return true
	}
	if c.hidden != nil && tag != "body" {
		return c.hidden(s)
	}
	return false
}

// srOnlyClasses are standard CSS utility classes that visually hide
// icon labels and skip links for screen readers only.
var srOnlyClasses = map[string]bool{
	"sr-only":            true,
	"sr_only":            true,
	"sr-only-focusable":  true,
	"visually-hidden":    true,
	"visuallyhidden":     true,
	"screen-reader-text": true,
	"screen-reader-only": true,
	"u-visually-hidden":  true,
	"a11y-hidden":        true,
}

func isScreenReaderOnlyClass(cls string) bool {
	for _, f := range strings.Fields(cls) {
		if srOnlyClasses[strings.ToLower(f)] {
			return true
		}
	}
	return false
}

// inlineFixed reports an inline style with position: fixed.
func inlineFixed(st string) bool {
	if len(st) > 4096 {
		return false
	}
	st = strings.ToLower(st)
	if !strings.Contains(st, "fixed") {
		return false
	}
	st = strings.ReplaceAll(st, " ", "")
	return strings.Contains(st, "position:fixed")
}

func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
