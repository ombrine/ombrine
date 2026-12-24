package engine

import (
	htmltemplate "html/template"
	"strconv"
	"strings"

	"browser/dom"
	htmlp "browser/html"
)

// about:settings post-processing of each section's rendered body (the
// sections are opaque HTML from many features, so this works on markup
// conventions rather than on their data):
//
//   - Accessibility: a form control in a settings row (class "opt") that
//     has no label of its own gets aria-label from the row's label text
//     (class "lab", without its description) and aria-describedby
//     pointing at the description (class "desc"); a group of radio
//     buttons (class "radio") becomes a labelled radiogroup.
//   - Search (?search=): a section whose title or Keywords contain every
//     search term is shown whole; otherwise only its rows that contain
//     them (text, option labels, a data-keywords attribute, plus the
//     section's title and keywords) stay visible, the others get the
//     hidden attribute (they stay in their forms, so a data-apply form
//     still submits every control), and a section without matching rows
//     is left out. Matches are wrapped in <mark class="hit">.
//
// Rows are elements with class "opt", "sgrid" rows other than the header
// ("shead"), table rows with cells, labels directly inside a form, and
// any element with a data-row attribute.

// maxSettingsSearch bounds the search text (bytes) and its terms.
const (
	maxSettingsSearch = 100
	maxSearchTerms    = 8
	maxSearchMarks    = 400 // per section
	maxPassNodes      = 1 << 16
)

// settingsSearchTerms splits a search into lower-case terms.
func settingsSearchTerms(q string) []string {
	q = strings.ToLower(strings.TrimSpace(clipUTF8(q, maxSettingsSearch)))
	var out []string
	for _, t := range strings.Fields(q) {
		dup := false
		for _, o := range out {
			dup = dup || o == t
		}
		if !dup && len(out) < maxSearchTerms {
			out = append(out, t)
		}
	}
	return out
}

func containsAll(hay string, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

// settingsPass post-processes the body of one section.
type settingsPass struct {
	section string
	terms   []string
	context string // lower-case section title and keywords
	seq     int
	marks   int
	nodes   int
}

// run returns the processed body and the number of matches (rows, or 1
// for a section matched by its title; always 1 without search). A
// result of 0 matches means the section is left out.
func (sp *settingsPass) run(body string) (string, int) {
	doc := dom.NewDocument()
	root := doc.NewElement(dom.NamespaceHTML, "div")
	for _, n := range htmlp.ParseFragmentString(body, root, htmlp.ParseOptions{}) {
		_ = root.AppendChild(n)
	}
	sp.label(root)
	matches := 1
	if len(sp.terms) > 0 {
		matches = 0
		if containsAll(sp.context, sp.terms) {
			matches = 1
			sp.highlight(root)
		} else {
			for _, row := range sp.rows(root) {
				hay := strings.ToLower(passText(row, nil)+" "+row.GetAttr("data-keywords")) + " " + sp.context
				if containsAll(hay, sp.terms) {
					matches++
					sp.highlight(row)
				} else {
					row.SetAttribute("hidden", "")
				}
			}
		}
		if matches == 0 {
			return "", 0
		}
	}
	return htmlp.SerializeChildren(root), matches
}

// walk visits the elements under root (bounded).
func (sp *settingsPass) walk(root *dom.Node, fn func(*dom.Node) bool) {
	root.Walk(func(n *dom.Node) bool {
		sp.nodes++
		if sp.nodes > maxPassNodes {
			return false
		}
		if n.Type != dom.ElementNode {
			return n.Type == dom.DocumentFragmentNode
		}
		if n == root {
			return true
		}
		return fn(n)
	})
}

func isSettingsRow(n *dom.Node) bool {
	switch {
	case n.HasAttribute("data-row"), n.HasClass("opt"):
		return true
	case n.HasClass("sgrid"):
		return !n.HasClass("shead")
	case n.IsHTMLElement("tr"):
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("td") {
				return true
			}
		}
	case n.IsHTMLElement("label"):
		return n.Parent != nil && n.Parent.IsHTMLElement("form")
	}
	return false
}

// rows returns the outermost rows under root.
func (sp *settingsPass) rows(root *dom.Node) []*dom.Node {
	var out []*dom.Node
	sp.walk(root, func(n *dom.Node) bool {
		if isSettingsRow(n) {
			out = append(out, n)
			return false
		}
		return true
	})
	return out
}

// passText returns the text of n without style/script content, and
// without the subtrees for which skip reports true.
func passText(n *dom.Node, skip func(*dom.Node) bool) string {
	var b strings.Builder
	count := 0
	n.Walk(func(x *dom.Node) bool {
		count++
		if count > maxPassNodes || b.Len() > 4096 {
			return false
		}
		switch x.Type {
		case dom.TextNode:
			b.WriteString(x.Data)
			return false
		case dom.ElementNode:
			if x != n && (x.IsHTMLElement("style") || x.IsHTMLElement("script") || x.IsHTMLElement("template") || skip != nil && skip(x)) {
				return false
			}
			if x.IsHTMLElement("option") || x.IsHTMLElement("td") || x.IsHTMLElement("div") || x.IsHTMLElement("br") {
				b.WriteByte(' ')
			}
		}
		return true
	})
	return b.String()
}

// collapse trims s and collapses its white space, at most 200 bytes.
func collapse(s string) string {
	return clipUTF8(strings.Join(strings.Fields(s), " "), 200)
}

// label gives the unlabelled controls of settings rows accessible names.
func (sp *settingsPass) label(root *dom.Node) {
	forIDs := map[string]bool{}
	var rows []*dom.Node
	sp.walk(root, func(n *dom.Node) bool {
		if n.IsHTMLElement("label") {
			if f := n.GetAttr("for"); f != "" {
				forIDs[f] = true
			}
		}
		if n.HasClass("opt") {
			rows = append(rows, n)
		}
		return true
	})
	for _, row := range rows {
		var lab, desc *dom.Node
		var controls, radios []*dom.Node
		sp.walk(row, func(n *dom.Node) bool {
			switch {
			case n.HasClass("lab") && lab == nil:
				lab = n
			case n.HasClass("desc") && desc == nil && lab != nil && lab.IsInclusiveAncestorOf(n):
				desc = n
			case n.HasClass("radio"):
				radios = append(radios, n)
			}
			if n.IsHTMLElement("label") {
				return false // labelled by it
			}
			if isLabelable(n) {
				controls = append(controls, n)
			}
			return true
		})
		if lab == nil {
			continue
		}
		name := collapse(passText(lab, func(x *dom.Node) bool { return x.HasClass("desc") }))
		descID := ""
		describe := func(c *dom.Node) {
			if desc == nil || c.HasAttribute("aria-describedby") {
				return
			}
			if descID == "" {
				descID = desc.GetAttr("id")
				if descID == "" {
					sp.seq++
					descID = "sd-" + sp.section + "-" + strconv.Itoa(sp.seq)
					desc.SetAttribute("id", descID)
				}
			}
			c.SetAttribute("aria-describedby", descID)
		}
		for _, r := range radios {
			if name != "" && !r.HasAttribute("aria-label") && !r.HasAttribute("role") {
				r.SetAttribute("role", "radiogroup")
				r.SetAttribute("aria-label", name)
				describe(r)
			}
		}
		for _, c := range controls {
			if c.HasAttribute("aria-label") || c.HasAttribute("aria-labelledby") || c.GetAttr("id") != "" && forIDs[c.GetAttr("id")] {
				continue
			}
			n := name
			if p := c.Parent; p != nil && p != row && p != lab {
				// "<span>JavaScript <select>…" names its control
				own := ""
				for t := p.FirstChild; t != nil; t = t.NextSibling {
					if t.Type == dom.TextNode {
						own += t.Data
					}
				}
				if s := collapse(own); s != "" {
					n = s
				}
			}
			if n == "" {
				continue
			}
			c.SetAttribute("aria-label", n)
			describe(c)
		}
	}
}

// isLabelable reports whether n is a form control that needs a label.
func isLabelable(n *dom.Node) bool {
	switch {
	case n.IsHTMLElement("select"), n.IsHTMLElement("textarea"):
		return true
	case n.IsHTMLElement("input"):
		switch n.InputType() {
		case "hidden", "submit", "reset", "button", "image":
			return false
		}
		return true
	}
	return false
}

// highlight wraps the search terms in the text under n in <mark>.
func (sp *settingsPass) highlight(n *dom.Node) {
	var texts []*dom.Node
	count := 0
	n.Walk(func(x *dom.Node) bool {
		count++
		if count > maxPassNodes {
			return false
		}
		switch x.Type {
		case dom.TextNode:
			texts = append(texts, x)
			return false
		case dom.ElementNode:
			for _, tag := range []string{"option", "select", "textarea", "style", "script", "template", "mark", "title"} {
				if x.IsHTMLElement(tag) {
					return false
				}
			}
		}
		return true
	})
	for _, t := range texts {
		if sp.marks >= maxSearchMarks {
			return
		}
		sp.markText(t)
	}
}

// markText splits text node t around the matches of the terms.
func (sp *settingsPass) markText(t *dom.Node) {
	s := t.Data
	low := strings.ToLower(s)
	if len(low) != len(s) {
		return // case mapping changed the length: offsets would not match
	}
	type span struct{ a, b int }
	var spans []span
	for _, term := range sp.terms {
		for i := 0; i < len(low) && len(spans) < 64; {
			j := strings.Index(low[i:], term)
			if j < 0 {
				break
			}
			spans = append(spans, span{i + j, i + j + len(term)})
			i += j + len(term)
		}
	}
	if len(spans) == 0 {
		return
	}
	// sort and merge
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].a < spans[j-1].a; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	merged := spans[:1]
	for _, sp2 := range spans[1:] {
		last := &merged[len(merged)-1]
		if sp2.a <= last.b {
			if sp2.b > last.b {
				last.b = sp2.b
			}
			continue
		}
		merged = append(merged, sp2)
	}
	parent := t.Parent
	if parent == nil {
		return
	}
	doc := t.OwnerDocument
	pos := 0
	for _, m := range merged {
		if m.a > pos {
			_ = parent.InsertBefore(doc.CreateTextNode(s[pos:m.a]), t)
		}
		mk := doc.NewElement(dom.NamespaceHTML, "mark")
		mk.SetAttribute("class", "hit")
		_ = mk.AppendChild(doc.CreateTextNode(s[m.a:m.b]))
		_ = parent.InsertBefore(mk, t)
		sp.marks++
		pos = m.b
	}
	if pos < len(s) {
		_ = parent.InsertBefore(doc.CreateTextNode(s[pos:]), t)
	}
	_ = parent.RemoveChild(t)
}

// markedTitle returns title as HTML with the search terms marked.
func markedTitle(title string, terms []string) htmltemplate.HTML {
	if len(terms) == 0 {
		return htmltemplate.HTML(htmltemplate.HTMLEscapeString(title))
	}
	sp := &settingsPass{terms: terms}
	doc := dom.NewDocument()
	root := doc.NewElement(dom.NamespaceHTML, "span")
	_ = root.AppendChild(doc.CreateTextNode(title))
	sp.highlight(root)
	return htmltemplate.HTML(htmlp.SerializeChildren(root))
}
