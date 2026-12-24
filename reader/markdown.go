package reader

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// Markdown renders the article as Markdown (CommonMark with GFM tables
// and strikethrough): a title heading, a byline/date/source line, then
// the content. The result is at most maxBytes long (0: 4 MiB).
func (a *Article) Markdown(maxBytes int) string {
	w := newTextWriter(true, maxBytes)
	if a.Title != "" {
		w.para("# " + mdEscape(a.Title))
	}
	if meta := a.metaLine(); meta != "" {
		w.para("_" + mdEscape(meta) + "_")
	}
	if a.LeadImage != "" {
		w.para("![](" + mdURL(a.LeadImage) + ")")
	}
	if a.Content != nil {
		w.blocks(a.Content, "", 0)
	}
	return w.result()
}

// Text renders the article as plain text (title, meta line, paragraphs
// separated by blank lines, list bullets, tab-separated table cells).
func (a *Article) Text(maxBytes int) string {
	w := newTextWriter(false, maxBytes)
	if a.Title != "" {
		w.para(a.Title)
	}
	if meta := a.metaLine(); meta != "" {
		w.para(meta)
	}
	if a.Content != nil {
		w.blocks(a.Content, "", 0)
	}
	return w.result()
}

// longestRun is the length of the longest run of c in s.
func longestRun(s string, c byte) int {
	best, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			run++
			best = max(best, run)
		} else {
			run = 0
		}
	}
	return best
}

// metaLine is "Byline · Date · Site · N min read".
func (a *Article) metaLine() string {
	var parts []string
	for _, s := range []string{a.Byline, a.Date, a.SiteName} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	if a.Minutes > 0 {
		parts = append(parts, ReadingTime(a.Minutes))
	}
	return strings.Join(parts, " · ")
}

// ReadingTime formats a reading time estimate ("5 min read").
func ReadingTime(min int) string {
	if min < 1 {
		min = 1
	}
	return strconv.Itoa(min) + " min read"
}

// textOf returns the plain text of n (for counting), at most max bytes.
func textOf(n *dom.Node, max int) string {
	w := newTextWriter(false, max)
	w.blocks(n, "", 0)
	return w.result()
}

type textWriter struct {
	md   bool
	b    strings.Builder
	max  int
	full bool
}

func newTextWriter(md bool, max int) *textWriter {
	if max <= 0 {
		max = 4 << 20
	}
	return &textWriter{md: md, max: max}
}

func (w *textWriter) result() string {
	s := strings.TrimRight(w.b.String(), "\n ") + "\n"
	if w.full {
		s += "…\n"
	}
	return s
}

func (w *textWriter) write(s string) {
	if w.full {
		return
	}
	if w.b.Len()+len(s) > w.max {
		s = cutUTF8(s, w.max-w.b.Len())
		w.full = true
	}
	w.b.WriteString(s)
}

// para writes a block, separated from the previous one by a blank line.
func (w *textWriter) para(s string) { w.paraPrefix(s, "") }

func (w *textWriter) paraPrefix(s, prefix string) {
	s = strings.TrimRight(s, " \n")
	if strings.TrimSpace(s) == "" {
		return
	}
	if w.b.Len() > 0 {
		w.write(strings.TrimRight(prefix, " ") + "\n")
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if i > 0 {
			w.write("\n")
		}
		w.write(prefix + l)
	}
	w.write("\n")
}

const maxTextDepth = 160

var blockTags = map[string]bool{"p": true, "div": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "ul": true, "ol": true, "li": true, "dl": true, "dt": true, "dd": true,
	"table": true, "figure": true, "figcaption": true, "hr": true, "details": true, "summary": true, "address": true,
	"caption": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true}

// blocks renders n's children as blocks with prefix on every line.
func (w *textWriter) blocks(n *dom.Node, prefix string, depth int) {
	var inl []*dom.Node
	flush := func() {
		if len(inl) == 0 {
			return
		}
		var b strings.Builder
		for _, x := range inl {
			w.inline(&b, x, depth+1)
		}
		inl = inl[:0]
		w.paraPrefix(collapseLines(b.String()), prefix)
	}
	for c := n.FirstChild; c != nil && !w.full; c = c.NextSibling {
		if c.Type == dom.ElementNode && blockTags[c.LocalName] {
			flush()
			w.block(c, prefix, depth+1)
			continue
		}
		if c.Type == dom.ElementNode && c.LocalName == "img" && w.md && n.LocalName != "p" {
			flush()
			w.paraPrefix(w.imageMD(c), prefix)
			continue
		}
		inl = append(inl, c)
	}
	flush()
}

func (w *textWriter) block(n *dom.Node, prefix string, depth int) {
	if depth > maxTextDepth {
		w.paraPrefix(collapseLines(cutUTF8(n.TextContent(), 1<<16)), prefix)
		return
	}
	switch n.LocalName {
	case "h2", "h3", "h4", "h5", "h6":
		var b strings.Builder
		w.inline(&b, n, depth)
		t := strings.Join(strings.Fields(b.String()), " ")
		if w.md {
			t = strings.Repeat("#", int(n.LocalName[1]-'0')) + " " + t
		}
		w.paraPrefix(t, prefix)
	case "blockquote":
		if w.md {
			w.blocks(n, prefix+"> ", depth)
		} else {
			w.blocks(n, prefix+"    ", depth)
		}
	case "pre":
		code := cutUTF8(n.TextContent(), 1<<20)
		code = strings.TrimRight(code, "\n ")
		code = strings.TrimPrefix(code, "\n")
		if w.md {
			// longer than any backtick run inside: the code cannot
			// close the block early
			fence := strings.Repeat("`", max(3, longestRun(code, '`')+1))
			w.paraPrefix(fence+"\n"+code+"\n"+fence, prefix)
		} else {
			w.paraPrefix(code, prefix+"    ")
		}
	case "ul", "ol":
		i := 1
		if s := n.GetAttr("start"); s != "" {
			if v, err := strconv.Atoi(s); err == nil && v >= 0 && v < 1e6 {
				i = v
			}
		}
		first := true
		for c := n.FirstChild; c != nil && !w.full; c = c.NextSibling {
			if !c.IsHTMLElement("li") {
				continue
			}
			mark := "- "
			if !w.md {
				mark = "• "
			}
			if n.LocalName == "ol" {
				mark = strconv.Itoa(i) + ". "
				i++
			}
			w.listItem(c, prefix, mark, depth, first)
			first = false
		}
	case "li":
		w.listItem(n, prefix, "- ", depth, false)
	case "hr":
		if w.md {
			w.paraPrefix("---", prefix)
		}
	case "table":
		w.table(n, prefix, depth)
	case "figure":
		w.blocks(n, prefix, depth)
	case "figcaption", "caption", "summary":
		var b strings.Builder
		w.inline(&b, n, depth)
		t := strings.Join(strings.Fields(b.String()), " ")
		if w.md && t != "" {
			if n.LocalName == "summary" {
				t = "**" + t + "**"
			} else {
				t = "_" + t + "_"
			}
		}
		w.paraPrefix(t, prefix)
	case "dl":
		for c := n.FirstChild; c != nil && !w.full; c = c.NextSibling {
			var b strings.Builder
			switch {
			case c.IsHTMLElement("dt"):
				w.inline(&b, c, depth)
				t := strings.Join(strings.Fields(b.String()), " ")
				if w.md && t != "" {
					t = "**" + t + "**"
				}
				w.paraPrefix(t, prefix)
			case c.IsHTMLElement("dd"):
				w.blocks(c, prefix+"    ", depth)
			}
		}
	default: // p, div, details, address, dt, dd, cells out of tables
		w.blocks(n, prefix, depth)
	}
}

func (w *textWriter) listItem(li *dom.Node, prefix, mark string, depth int, first bool) {
	// the item's first block gets the mark, the rest is indented
	sub := &textWriter{md: w.md, max: w.max - w.b.Len()}
	sub.blocks(li, "", depth+1)
	body := strings.TrimRight(sub.b.String(), "\n ")
	if sub.full {
		w.full = true
	}
	if body == "" {
		return
	}
	pad := strings.Repeat(" ", utf8.RuneCountInString(mark))
	lines := strings.Split(body, "\n")
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == 0 {
			b.WriteString(mark + l)
		} else if l == "" {
			b.WriteString("")
		} else {
			b.WriteString(pad + l)
		}
	}
	// tight lists: no blank line between items
	if !first && w.b.Len() > 0 {
		for _, l := range strings.Split(b.String(), "\n") {
			w.write(prefix + l + "\n")
		}
		return
	}
	w.paraPrefix(b.String(), prefix)
}

func (w *textWriter) table(t *dom.Node, prefix string, depth int) {
	var rows [][]string
	header := false
	var caption string
	k := 0
	for x := t.FirstChild; x != nil && k < 100000 && len(rows) < 2000; x = nextDOM(x, t, false) {
		k++
		if x.IsHTMLElement("caption") {
			var b strings.Builder
			w.inline(&b, x, depth)
			caption = strings.Join(strings.Fields(b.String()), " ")
			x = skipSubtree(x, t)
			if x == nil {
				break
			}
			continue
		}
		if x.IsHTMLElement("table") && x != t {
			continue // nested tables: their cells are read as text
		}
		if !x.IsHTMLElement("tr") {
			continue
		}
		var row []string
		for c := x.FirstChild; c != nil && len(row) < 64; c = c.NextSibling {
			if !c.IsHTMLElement("td") && !c.IsHTMLElement("th") {
				continue
			}
			if len(rows) == 0 && c.LocalName == "th" {
				header = true
			}
			var b strings.Builder
			w.inline(&b, c, depth)
			cell := strings.Join(strings.Fields(b.String()), " ")
			if w.md {
				cell = strings.ReplaceAll(cell, "|", `\|`)
			}
			row = append(row, cell)
			span := atoiBounded(c.GetAttr("colspan"), 1, 16)
			for i := 1; i < span && len(row) < 64; i++ {
				row = append(row, "")
			}
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return
	}
	if caption != "" {
		if w.md {
			caption = "_" + caption + "_"
		}
		w.paraPrefix(caption, prefix)
	}
	cols := 0
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	var b strings.Builder
	if !w.md {
		for i, r := range rows {
			if i > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(strings.Join(r, "\t"))
		}
		w.paraPrefix(b.String(), prefix)
		return
	}
	line := func(r []string) {
		b.WriteString("|")
		for i := 0; i < cols; i++ {
			c := ""
			if i < len(r) {
				c = r[i]
			}
			b.WriteString(" " + c + " |")
		}
		b.WriteByte('\n')
	}
	start := 0
	if header {
		line(rows[0])
		start = 1
	} else {
		line(make([]string, cols))
	}
	b.WriteString("|")
	for i := 0; i < cols; i++ {
		b.WriteString(" --- |")
	}
	b.WriteByte('\n')
	for _, r := range rows[start:] {
		line(r)
	}
	w.paraPrefix(b.String(), prefix)
}

// skipSubtree returns the last node of x's subtree, so that the next
// nextDOM step leaves it.
func skipSubtree(x, root *dom.Node) *dom.Node {
	last := x
	for last.LastChild != nil {
		last = last.LastChild
	}
	return last
}

// inline appends n's inline rendering to b.
func (w *textWriter) inline(b *strings.Builder, n *dom.Node, depth int) {
	if b.Len() > w.max {
		return
	}
	if n.Type == dom.TextNode {
		if w.md {
			b.WriteString(mdEscape(n.Data))
		} else {
			b.WriteString(n.Data)
		}
		return
	}
	if n.Type != dom.ElementNode {
		return
	}
	if depth > maxTextDepth {
		b.WriteString(cutUTF8(n.TextContent(), 1<<16))
		return
	}
	kids := func() {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.inline(b, c, depth+1)
		}
	}
	wrap := func(m string) {
		var s strings.Builder
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.inline(&s, c, depth+1)
		}
		t := s.String()
		inner := strings.TrimSpace(t)
		if inner == "" {
			b.WriteString(t)
			return
		}
		if t[0] == ' ' || t[0] == '\n' {
			b.WriteByte(' ')
		}
		b.WriteString(m + inner + m)
		if l := t[len(t)-1]; l == ' ' || l == '\n' {
			b.WriteByte(' ')
		}
	}
	switch n.LocalName {
	case "br":
		b.WriteString("\n")
	case "img":
		if w.md {
			b.WriteString(w.imageMD(n))
		} else if alt := cleanSpace(n.GetAttr("alt")); alt != "" {
			b.WriteString("[" + alt + "]")
		}
	case "a":
		if !w.md {
			kids()
			return
		}
		var s strings.Builder
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			w.inline(&s, c, depth+1)
		}
		t := strings.Join(strings.Fields(s.String()), " ")
		h := n.GetAttr("href")
		if t == "" || h == "" || h[0] == '#' {
			b.WriteString(t)
			return
		}
		b.WriteString("[" + t + "](" + mdURL(h) + ")")
	case "code", "kbd", "samp":
		if !w.md {
			kids()
			return
		}
		t := strings.Join(strings.Fields(cutUTF8(n.TextContent(), 1<<16)), " ")
		if t == "" {
			return
		}
		fence := strings.Repeat("`", longestRun(t, '`')+1)
		pad := ""
		if strings.HasPrefix(t, "`") || strings.HasSuffix(t, "`") {
			pad = " "
		}
		b.WriteString(fence + pad + t + pad + fence)
	case "em", "i", "cite", "dfn":
		if w.md {
			wrap("_")
		} else {
			kids()
		}
	case "strong", "b":
		if w.md {
			wrap("**")
		} else {
			kids()
		}
	case "del", "s":
		if w.md {
			wrap("~~")
		} else {
			kids()
		}
	case "rp", "rt":
		// ruby annotations: keep the base text only
	default:
		if blockTags[n.LocalName] {
			b.WriteString(" ")
			kids()
			b.WriteString(" ")
			return
		}
		kids()
	}
}

func (w *textWriter) imageMD(n *dom.Node) string {
	src := n.GetAttr("src")
	if src == "" || isDataURL(src) {
		if alt := cleanSpace(n.GetAttr("alt")); alt != "" {
			return "[" + mdEscape(alt) + "]"
		}
		return ""
	}
	return "![" + mdEscape(cleanSpace(n.GetAttr("alt"))) + "](" + mdURL(src) + ")"
}

// collapseLines collapses white space within lines and drops empty lines.
func collapseLines(s string) string {
	parts := strings.Split(s, "\n")
	out := parts[:0]
	for _, p := range parts {
		if f := strings.Fields(p); len(f) > 0 {
			out = append(out, strings.Join(f, " "))
		}
	}
	return strings.Join(out, "\n")
}

var mdEscaper = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", `\<`)

func mdEscape(s string) string { return mdEscaper.Replace(s) }

// mdURL makes a URL safe inside (...) of a Markdown link.
func mdURL(u string) string {
	return strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "\n", "").Replace(u)
}
