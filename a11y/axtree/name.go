package axtree

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/css"
	"browser/dom"
)

// Bounds of one name/description computation.
const (
	nameVisitBudget = 4000     // DOM nodes visited
	nameMaxBytes    = 16 << 10 // result length
	maxIDRefs       = 64       // ids followed per IDREFS attribute
)

// nameCtx is the state of one accname traversal.
type nameCtx struct {
	b        *builder
	doc      *Doc
	visited  map[*dom.Node]bool
	budget   int
	inRef    bool // inside an aria-labelledby/-describedby traversal
	hiddenOK bool // the referenced node was hidden: hidden descendants count
	inLabel  bool // inside a <label> (embedded controls give their value)
	out      int  // bytes produced so far
}

func (b *builder) newNameCtx(d *Doc) *nameCtx {
	return &nameCtx{b: b, doc: d, visited: map[*dom.Node]bool{}, budget: nameVisitBudget}
}

// accName computes the accessible name of element n with role r.
func (b *builder) accName(d *Doc, n *dom.Node, r a11y.Role) (string, a11y.NameFrom) {
	switch r {
	case a11y.RoleRootWebArea:
		return collapseAll(d.Doc.Title()), a11y.NameFromRelatedElement
	case a11y.RoleNone, a11y.RoleLineBreak:
		return "", a11y.NameFromNone
	}
	c := b.newNameCtx(d)
	if r == a11y.RoleOption && n.IsHTMLElement("option") {
		c.hiddenOK = true // options of a closed <select> are not rendered
	}
	s, from := c.text(n, true, r)
	return clampName(collapseAll(s)), from
}

func clampName(s string) string {
	if len(s) > nameMaxBytes {
		return truncUTF8(s, nameMaxBytes)
	}
	return s
}

// idrefs resolves an IDREFS attribute in n's tree scope.
func idrefs(n *dom.Node, attr string) []*dom.Node {
	v, ok := n.GetAttribute(attr)
	if !ok {
		return nil
	}
	if len(v) > 4096 {
		v = v[:4096]
	}
	ids := strings.Fields(v)
	if len(ids) > maxIDRefs {
		ids = ids[:maxIDRefs]
	}
	scope := n.ContainingShadowRoot()
	var out []*dom.Node
	for _, id := range ids {
		var t *dom.Node
		if scope != nil {
			t = scope.GetElementByID(id)
		} else if n.OwnerDocument != nil {
			t = n.OwnerDocument.GetElementByID(id)
		}
		if t != nil {
			out = append(out, t)
		}
	}
	return out
}

// text is the accname "compute the text alternative" of cur. root is
// true for the node whose name is being computed.
func (c *nameCtx) text(cur *dom.Node, root bool, role a11y.Role) (string, a11y.NameFrom) {
	if c.budget <= 0 || c.out > nameMaxBytes {
		return "", a11y.NameFromNone
	}
	c.budget--
	if cur.Type == dom.TextNode {
		cs := c.b.style(c.doc, cur.Parent)
		if cs != nil && cs.Visibility != css.VisibilityVisible && !c.hiddenOK {
			return "", a11y.NameFromNone
		}
		t := collapseRuns(cur.Data)
		if cs != nil && cs.TextTransform != css.TextTransformNone {
			t = transformText(t, cs.TextTransform)
		}
		c.out += len(t)
		return t, a11y.NameFromContents
	}
	if !cur.IsElement() {
		return "", a11y.NameFromNone
	}
	if c.visited[cur] {
		return "", a11y.NameFromNone
	}
	c.visited[cur] = true
	defer delete(c.visited, cur)
	// 2A: hidden
	if !c.hiddenOK && c.b.hiddenForName(c.doc, cur) {
		return "", a11y.NameFromNone
	}
	if !root {
		role = c.b.roleForName(c.doc, cur)
	}
	// 2B: aria-labelledby
	if !c.inRef {
		if refs := idrefs(cur, "aria-labelledby"); len(refs) > 0 {
			var parts []string
			for _, t := range refs {
				sub := &nameCtx{b: c.b, doc: c.doc, visited: map[*dom.Node]bool{}, budget: c.budget, inRef: true,
					hiddenOK: c.b.hiddenForName(c.doc, t), out: c.out}
				s, _ := sub.text(t, true, c.b.roleForName(c.doc, t))
				c.budget, c.out = sub.budget, sub.out
				if s = strings.TrimSpace(s); s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " "), a11y.NameFromRelatedElement
			}
		}
	}
	// 2C/2E: embedded controls inside a label, aria-labelledby or
	// name-from-content traversal give their value (aria-label ignored)
	if !root || c.inRef {
		if v, ok := c.embeddedValue(cur, role); ok {
			return v, a11y.NameFromValue
		}
	}
	// 2C: aria-label
	if v, ok := cur.GetAttribute("aria-label"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v), a11y.NameFromAttribute
	}
	// Chromium: in a name-from-content (or <label>) traversal, landmark
	// and container descendants (nav, header, article, table, ...)
	// contribute only an author name (aria-labelledby/-label, title) or a
	// native label, not their contents; aria-labelledby/-describedby
	// traversals take everything.
	skipContents := !root && !c.inRef && excludedFromContents(cur, role)
	// 2D: native host language label
	if (role != a11y.RoleNone || !root) && !(skipContents && cur.IsHTMLElement("figure")) {
		if s, from := c.native(cur, role, root); s != "" {
			return s, from
		}
	}
	// 2F: name from content
	if !skipContents && (!root || nameFromContents(role) || c.inRef || c.inLabel) {
		s := c.contents(cur)
		if strings.TrimSpace(s) != "" {
			if root {
				return strings.TrimSpace(s), a11y.NameFromContents
			}
			return s, a11y.NameFromContents
		}
		if !root && s != "" {
			// white-space-only content (e.g. <span>&nbsp;</span> between
			// words) still separates the surrounding text (Chromium)
			if t, from := c.tooltip(cur, root, role); t != "" {
				return t, from
			}
			return s, a11y.NameFromContents
		}
	}
	// 2I: tooltip
	return c.tooltip(cur, root, role)
}

func (c *nameCtx) tooltip(cur *dom.Node, root bool, role a11y.Role) (string, a11y.NameFrom) {
	if titleNotName(role) { // in recursion too: a generic descendant's title is not used (Chromium)
		return "", a11y.NameFromNone
	}
	if v, ok := cur.GetAttribute("title"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v), a11y.NameFromTitle
	}
	if root {
		if v := placeholder(cur); v != "" {
			return v, a11y.NameFromPlaceholder
		}
	}
	return "", a11y.NameFromNone
}

func placeholder(n *dom.Node) string {
	if n.IsHTMLElement("input") || n.IsHTMLElement("textarea") {
		if v, ok := n.GetAttribute("placeholder"); ok && strings.TrimSpace(v) != "" {
			return collapseAll(v)
		}
	}
	if v, ok := n.GetAttribute("aria-placeholder"); ok && strings.TrimSpace(v) != "" {
		return collapseAll(v)
	}
	return ""
}

func isEmbeddedTextual(r a11y.Role) bool {
	return r == a11y.RoleTextField || r == a11y.RoleSearchBox
}

// embeddedValue is accname step 2E for embedded controls.
func (c *nameCtx) embeddedValue(n *dom.Node, r a11y.Role) (string, bool) {
	switch r {
	case a11y.RoleTextField, a11y.RoleSearchBox:
		if n.IsHTMLElement("input") || n.IsHTMLElement("textarea") {
			if n.InputType() == "password" {
				return passwordMask(n.Value()), true
			}
			return n.Value(), true
		}
		return collapseRuns(n.TextContent()), true
	case a11y.RoleComboBox, a11y.RoleListBox:
		if n.IsHTMLElement("select") {
			var parts []string
			for _, o := range n.SelectedOptions() {
				parts = append(parts, collapseAll(o.OptionText()))
				if len(parts) > 64 {
					break
				}
			}
			return strings.Join(parts, " "), true
		}
		if n.IsHTMLElement("input") {
			return n.Value(), true
		}
		// ARIA: the selected option(s) among descendants
		var parts []string
		cnt := 0
		n.Walk(func(d *dom.Node) bool {
			cnt++
			if cnt > 2000 {
				return false
			}
			if d.IsElement() && d.GetAttr("aria-selected") == "true" {
				parts = append(parts, collapseAll(d.TextContent()))
			}
			return true
		})
		return strings.Join(parts, " "), true
	case a11y.RoleSlider, a11y.RoleSpinButton, a11y.RoleProgressBar, a11y.RoleScrollBar, a11y.RoleMeter:
		if v := strings.TrimSpace(n.GetAttr("aria-valuetext")); v != "" {
			return v, true
		}
		if v := strings.TrimSpace(n.GetAttr("aria-valuenow")); v != "" {
			return v, true
		}
		if n.IsHTMLElement("input") {
			return n.Value(), true
		}
		return "", true
	}
	return "", false
}

// native is accname step 2D (HTML-AAM accessible name computations).
func (c *nameCtx) native(n *dom.Node, r a11y.Role, root bool) (string, a11y.NameFrom) {
	if n.Namespace == dom.NamespaceSVG {
		if t := svgTitle(n); t != "" {
			return t, a11y.NameFromRelatedElement
		}
		return "", a11y.NameFromNone
	}
	if n.Namespace != dom.NamespaceHTML {
		return "", a11y.NameFromNone
	}
	switch n.LocalName {
	case "input":
		switch n.InputType() {
		case "button", "submit", "reset":
			if v, ok := n.GetAttribute("value"); ok && v != "" {
				return v, a11y.NameFromValue
			}
			if s, from := c.labels(n); s != "" {
				return s, from
			}
			switch n.InputType() {
			case "submit":
				return "Submit", a11y.NameFromValue
			case "reset":
				return "Reset", a11y.NameFromValue
			}
			return "", a11y.NameFromNone
		case "image":
			if s, from := c.labels(n); s != "" {
				return s, from
			}
			if v, ok := n.GetAttribute("alt"); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v), a11y.NameFromAttribute
			}
			if v, ok := n.GetAttribute("value"); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v), a11y.NameFromValue
			}
			if v := strings.TrimSpace(n.GetAttr("title")); v != "" {
				return v, a11y.NameFromTitle
			}
			return "Submit", a11y.NameFromValue
		case "file":
			if s, from := c.labels(n); s != "" {
				return s, from
			}
			return "Choose File", a11y.NameFromContents
		}
		if s, from := c.labels(n); s != "" {
			return s, from
		}
		return "", a11y.NameFromNone
	case "textarea", "select", "meter", "progress", "output", "button":
		if s, from := c.labels(n); s != "" {
			return s, from
		}
		if n.LocalName == "button" {
			return "", a11y.NameFromNone // contents next
		}
		return "", a11y.NameFromNone
	case "img", "area":
		if v, ok := n.GetAttribute("alt"); ok {
			if v = strings.TrimSpace(v); v != "" {
				return v, a11y.NameFromAttribute
			}
		}
	case "fieldset":
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.IsHTMLElement("legend") {
				s := strings.TrimSpace(c.contents(ch))
				if s != "" {
					return s, a11y.NameFromRelatedElement
				}
				break
			}
		}
	case "table":
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.IsHTMLElement("caption") {
				if s := strings.TrimSpace(c.contents(ch)); s != "" {
					return s, a11y.NameFromRelatedElement
				}
				break
			}
		}
		if v := strings.TrimSpace(n.GetAttr("summary")); v != "" && root {
			return v, a11y.NameFromAttribute
		}
	case "figure":
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			if ch.IsHTMLElement("figcaption") {
				if s := strings.TrimSpace(c.contents(ch)); s != "" {
					return s, a11y.NameFromRelatedElement
				}
				break
			}
		}
	case "optgroup":
		if v := strings.TrimSpace(n.GetAttr("label")); v != "" {
			return v, a11y.NameFromAttribute
		}
	case "option":
		if v, ok := n.GetAttribute("label"); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), a11y.NameFromAttribute
		}
		// the option's text (it is usually not rendered: closed popup)
		if v := collapseAll(truncUTF8(n.TextContent(), nameMaxBytes)); v != "" {
			return v, a11y.NameFromContents
		}
	case "iframe", "frame":
		if v := strings.TrimSpace(n.GetAttr("title")); v != "" {
			return v, a11y.NameFromTitle
		}
	case "abbr":
		if root {
			if v := strings.TrimSpace(n.GetAttr("title")); v != "" {
				return v, a11y.NameFromTitle
			}
		}
	}
	return "", a11y.NameFromNone
}

// labels returns the text of the <label> elements of a labelable element.
func (c *nameCtx) labels(n *dom.Node) (string, a11y.NameFrom) {
	labs := c.b.labelsOf(n)
	if len(labs) == 0 {
		return "", a11y.NameFromNone
	}
	var parts []string
	for _, l := range labs {
		sub := &nameCtx{b: c.b, doc: c.doc, visited: c.visited, budget: c.budget, inRef: c.inRef, hiddenOK: c.hiddenOK,
			inLabel: true, out: c.out}
		if !c.hiddenOK && c.b.hiddenForName(c.doc, l) {
			// hidden labels still name the control (Chromium)
			sub.hiddenOK = true
		}
		c.visited[n] = true
		s := strings.TrimSpace(sub.contents(l))
		c.budget, c.out = sub.budget, sub.out
		if s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return "", a11y.NameFromNone
	}
	return strings.Join(parts, " "), a11y.NameFromRelatedElement
}

// contents is accname step 2F: the text of n's (flat tree) children,
// with CSS generated content, block-level children separated by spaces.
func (c *nameCtx) contents(n *dom.Node) string {
	var b strings.Builder
	if s, sep := c.b.pseudoText(c.doc, n, css.PseudoBefore); s != "" {
		b.WriteString(s)
		if sep {
			b.WriteByte(' ')
		}
	}
	i := 0
	for ch := range dom.FlatTreeChildren(n) {
		if i++; i > 10000 || c.budget <= 0 {
			break
		}
		if ch.Type != dom.TextNode && !ch.IsElement() {
			continue
		}
		if ch.IsHTMLElement("br") || ch.IsHTMLElement("wbr") {
			b.WriteByte(' ') // a line break (opportunity) separates words in Chromium's names
			continue
		}
		s, from := c.text(ch, false, 0)
		// Chromium separates a child's text by a space when the child is
		// not in the same inline formatting context as its neighbours:
		// block-level, an atomic inline (inline-block, replaced element)
		// or display:contents (no box of its own); also when its text
		// is an attribute/title/value text alternative. Adjacent inline
		// children and text runs are joined as they are (their own white
		// space is kept, collapsed).
		block := false
		if ch.IsElement() {
			if cs := c.b.style(c.doc, ch); cs != nil {
				switch {
				case cs.Display.Outer == css.DisplayOuterContents:
					block = true
				case s == "":
					// an empty block-level box (e.g. an icon) still
					// splits the text around it into separate lines
					block = isBlockLevel(ch, cs)
				default:
					block = cs.Display.Outer != css.DisplayOuterInline || isAtomicInline(ch, cs)
				}
			}
		}
		if s == "" {
			if block {
				b.WriteByte(' ')
			}
			continue
		}
		switch from {
		case a11y.NameFromAttribute, a11y.NameFromTitle, a11y.NameFromValue:
			block = true
		}
		if block {
			b.WriteByte(' ')
		}
		b.WriteString(s)
		if block {
			b.WriteByte(' ')
		}
		if b.Len() > nameMaxBytes {
			break
		}
	}
	if s, sep := c.b.pseudoText(c.doc, n, css.PseudoAfter); s != "" {
		if sep {
			b.WriteByte(' ')
		}
		b.WriteString(s)
	}
	return b.String()
}

// pseudoText returns the string content of ::before/::after, with the
// pseudo-element's text-transform applied (Chromium names use the rendered
// text). sep reports that the pseudo-element is not an inline box in its
// element's line (block, inline-block, float, absolutely positioned...):
// Chromium then separates its text from the element's other text by a
// space.
func (b *builder) pseudoText(d *Doc, n *dom.Node, p css.PseudoElement) (s string, sep bool) {
	if d == nil || d.Res == nil || !n.IsElement() {
		return "", false
	}
	cs := d.Res.PseudoStyle(n, p)
	if cs == nil || cs.Display.Outer == css.DisplayOuterNone {
		return "", false
	}
	sep = cs.Display.Outer != css.DisplayOuterInline || cs.Display.Inner != css.DisplayInnerFlow
	var sb strings.Builder
	for _, it := range cs.Content.Items {
		switch it.Kind {
		case css.ContentString:
			sb.WriteString(it.Text)
		case css.ContentAttr:
			sb.WriteString(n.GetAttr(it.Text))
		}
		if sb.Len() > 4096 {
			break
		}
	}
	s = collapseRuns(sb.String())
	if cs.TextTransform != css.TextTransformNone {
		s = transformText(s, cs.TextTransform)
	}
	return s, sep
}

// accDescription computes the accessible description.
func (b *builder) accDescription(d *Doc, n *dom.Node, r a11y.Role, nameFrom a11y.NameFrom) string {
	if refs := idrefs(n, "aria-describedby"); len(refs) > 0 {
		var parts []string
		c := b.newNameCtx(d)
		c.inRef = true
		for _, t := range refs {
			c.hiddenOK = b.hiddenForName(d, t)
			s, _ := c.text(t, true, b.roleForName(d, t))
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return clampName(collapseAll(strings.Join(parts, " ")))
		}
	}
	if v := strings.TrimSpace(n.GetAttr("aria-description")); v != "" {
		return clampName(collapseAll(v))
	}
	if nameFrom != a11y.NameFromTitle {
		if v := strings.TrimSpace(n.GetAttr("title")); v != "" {
			return clampName(collapseAll(v))
		}
	}
	if nameFrom != a11y.NameFromPlaceholder && nameFrom != a11y.NameFromNone {
		if v := placeholder(n); v != "" && r.IsTextField() {
			return v
		}
	}
	return ""
}

// roleForName returns the role of an element for name computation
// (explicit role, else implicit; presentational roles are kept as none).
func (b *builder) roleForName(d *Doc, n *dom.Node) a11y.Role {
	if !n.IsElement() {
		return a11y.RoleStaticText
	}
	if r, ok := explicitRole(n); ok {
		return r
	}
	return b.implicitRole(n, b.style(d, n))
}

// hiddenForName reports whether an element is hidden for accname:
// not rendered (display:none, visibility), aria-hidden, or inert.
func (b *builder) hiddenForName(d *Doc, n *dom.Node) bool {
	if v, ok := b.hiddenCache[n]; ok {
		return v
	}
	h := false
	cs := b.style(d, n)
	switch {
	case cs == nil:
		h = true
	case cs.Display.Outer == css.DisplayOuterNone, cs.Visibility != css.VisibilityVisible:
		h = true
	default:
		for p, i := n, 0; p != nil && p.IsElement() && i < 512; p, i = p.Parent, i+1 {
			if strings.EqualFold(strings.TrimSpace(p.GetAttr("aria-hidden")), "true") {
				h = true
				break
			}
			if p != n {
				if pcs := b.style(d, p); pcs == nil || pcs.Display.Outer == css.DisplayOuterNone {
					h = true
					break
				}
			}
		}
	}
	if b.hiddenCache != nil {
		b.hiddenCache[n] = h
	}
	return h
}

func atoi32(s string) (int32, bool) {
	s = strings.TrimSpace(s)
	x, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		f, err2 := strconv.ParseFloat(s, 64)
		if err2 != nil || f != f || f > 1e9 || f < -1e9 {
			return 0, false
		}
		return int32(f), true
	}
	return int32(x), true
}

func parseNum(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f != f || f > 1e300 || f < -1e300 {
		return 0, false
	}
	return f, true
}
