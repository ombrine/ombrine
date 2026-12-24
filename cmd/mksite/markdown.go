package main

// A small Markdown renderer for the subset the manual uses: ATX headings,
// paragraphs, nested lists, fenced code, block quotes, GitHub tables,
// rules, links (inline and reference), images, emphasis and code spans.
// Raw HTML is never passed through: every text run and attribute is
// escaped, HTML comment blocks are dropped, and link targets go through a
// scheme check and the caller's Link function. Work is bounded: input
// size, block nesting, inline nesting and inline length are capped, and
// every closer search is either precomputed or memoised, so hostile input
// renders in roughly linear time and never panics.

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	mdMaxInput       = 2 << 20  // bytes read from a source
	mdMaxBlockDepth  = 8        // nested lists and quotes
	mdMaxInlineDepth = 6        // nested emphasis and link text
	mdMaxInlineLen   = 64 << 10 // longer paragraphs are written as plain text
	mdMaxTableCols   = 64
	mdMaxRefs        = 1000
	mdMaxTickRun     = 32
)

// mdOptions holds the caller's hooks. Both may be nil.
type mdOptions struct {
	// Link maps a link or image destination that passed the scheme check
	// to the URL to write. An empty href writes the text without a link;
	// a non-empty note is written after the text in parentheses.
	Link func(dest string, img bool) (href, note string)
	// ImageSize returns an image's intrinsic size, or zeros.
	ImageSize func(href string) (w, h int)
}

// mdHeading is a heading of the rendered document.
type mdHeading struct {
	Level int
	ID    string
	Text  string // plain text
	HTML  string // inline HTML
}

// mdResult is a rendered document.
type mdResult struct {
	Title     string // plain text of the first level-1 heading
	TitleHTML string
	Body      string // HTML, without that heading
	Headings  []mdHeading
}

type blockKind int

const (
	bPara blockKind = iota
	bHeading
	bCode
	bQuote
	bList
	bTable
	bRule
)

type mdBlock struct {
	kind     blockKind
	level    int
	text     string
	children []mdBlock   // quote
	items    [][]mdBlock // list
	ordered  bool
	start    int
	tight    bool
	align    []string
	header   []string
	rows     [][]string
}

type mdRenderer struct {
	opt   mdOptions
	refs  map[string]string
	slugs map[string]int
	heads []mdHeading
}

// renderMarkdown renders src.
func renderMarkdown(src string, opt mdOptions) mdResult {
	if len(src) > mdMaxInput {
		src = src[:mdMaxInput]
	}
	src = strings.ToValidUTF8(src, "\uFFFD")
	src = strings.ReplaceAll(src, "\x00", "\uFFFD")
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		lines[i] = expandIndent(l)
	}
	r := &mdRenderer{opt: opt, refs: map[string]string{}, slugs: map[string]int{}}
	lines = r.collectRefs(lines)
	blocks := r.parseBlocks(lines, 0)
	var res mdResult
	var b strings.Builder
	for i, bl := range blocks {
		if bl.kind == bHeading && bl.level == 1 && res.Title == "" && i == firstNonRule(blocks) {
			h := r.heading(bl)
			res.Title, res.TitleHTML = h.Text, h.HTML
			continue
		}
		r.renderBlock(&b, bl, false)
	}
	res.Body = b.String()
	res.Headings = r.heads
	return res
}

func firstNonRule(bs []mdBlock) int {
	for i, b := range bs {
		if b.kind != bRule {
			return i
		}
	}
	return -1
}

// expandIndent turns tabs in the leading whitespace into spaces (tab stop 4).
func expandIndent(l string) string {
	if !strings.Contains(l, "\t") {
		return l
	}
	var b strings.Builder
	col := 0
	i := 0
	for ; i < len(l) && (l[i] == ' ' || l[i] == '\t'); i++ {
		if l[i] == '\t' {
			n := 4 - col%4
			b.WriteString("    "[:n])
			col += n
		} else {
			b.WriteByte(' ')
			col++
		}
	}
	b.WriteString(l[i:])
	return b.String()
}

func indentOf(l string) int {
	n := 0
	for n < len(l) && l[n] == ' ' {
		n++
	}
	return n
}

func isBlank(l string) bool { return strings.TrimSpace(l) == "" }

// collectRefs removes reference definitions ("[label]: url") outside
// fenced code and records them.
func (r *mdRenderer) collectRefs(lines []string) []string {
	out := lines[:0]
	fence := ""
	for _, l := range lines {
		t := strings.TrimLeft(l, " ")
		if fence != "" {
			if strings.HasPrefix(t, fence) && strings.TrimSpace(strings.TrimLeft(t, fence[:1])) == "" {
				fence = ""
			}
			out = append(out, l)
			continue
		}
		if f := fenceOpen(l); f != "" {
			fence = f
			out = append(out, l)
			continue
		}
		if indentOf(l) < 4 && strings.HasPrefix(t, "[") && !strings.HasPrefix(t, "[^") {
			if end := strings.Index(t, "]:"); end > 1 && end < 1000 && !strings.ContainsAny(t[1:end], "[]") {
				dest := strings.TrimSpace(t[end+2:])
				if f := strings.Fields(dest); len(f) > 0 {
					label := normLabel(t[1:end])
					if _, dup := r.refs[label]; !dup && len(r.refs) < mdMaxRefs {
						r.refs[label] = strings.Trim(f[0], "<>")
					}
					continue
				}
			}
		}
		out = append(out, l)
	}
	return out
}

func normLabel(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// fenceOpen returns the fence string (``` or ~~~, possibly longer) that
// opens a code block on l, or "".
func fenceOpen(l string) string {
	if indentOf(l) > 3 {
		return ""
	}
	t := strings.TrimLeft(l, " ")
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	if t[0] == '`' && strings.Contains(t[n:], "`") {
		return ""
	}
	return t[:n]
}

func headingLevel(t string) int {
	n := 0
	for n < len(t) && n < 7 && t[n] == '#' {
		n++
	}
	if n == 0 || n > 6 {
		return 0
	}
	if n < len(t) && t[n] != ' ' {
		return 0
	}
	return n
}

func isRule(t string) bool {
	t = strings.TrimSpace(t)
	if len(t) < 3 {
		return false
	}
	c := t[0]
	if c != '-' && c != '*' && c != '_' {
		return false
	}
	n := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case c:
			n++
		case ' ':
		default:
			return false
		}
	}
	return n >= 3
}

// listMarker parses a list item marker at the start of l. It returns the
// marker kind ('-', '*', '+', '.' or ')'), the number of an ordered item,
// and the column where the item's content starts.
func listMarker(l string) (kind byte, num, content int, ok bool) {
	ind := indentOf(l)
	if ind > 3 {
		return 0, 0, 0, false
	}
	t := l[ind:]
	if t == "" {
		return 0, 0, 0, false
	}
	m := 0
	switch t[0] {
	case '-', '*', '+':
		kind, m = t[0], 1
	default:
		for m < len(t) && m < 9 && t[m] >= '0' && t[m] <= '9' {
			m++
		}
		if m == 0 || m >= len(t) || (t[m] != '.' && t[m] != ')') {
			return 0, 0, 0, false
		}
		num, _ = strconv.Atoi(t[:m])
		kind = t[m]
		m++
	}
	rest := t[m:]
	if rest == "" || isBlank(rest) {
		return kind, num, ind + m + 1, true
	}
	if rest[0] != ' ' {
		return 0, 0, 0, false
	}
	sp := indentOf(rest)
	if sp > 4 {
		sp = 1
	}
	return kind, num, ind + m + sp, true
}

// tableCells splits a table row into trimmed cells. Pipes inside code
// spans and escaped pipes don't split.
func tableCells(l string) []string {
	t := strings.TrimSpace(l)
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, "\\|") {
		t = t[:len(t)-1]
	}
	var cells []string
	var cur strings.Builder
	tick := 0
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '\\' && i+1 < len(t) && t[i+1] == '|':
			cur.WriteByte('|')
			i++
		case c == '`':
			n := 1
			for i+n < len(t) && t[i+n] == '`' {
				n++
			}
			if tick == 0 {
				tick = n
			} else if tick == n {
				tick = 0
			}
			cur.WriteString(t[i : i+n])
			i += n - 1
		case c == '|' && tick == 0:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			if len(cells) >= mdMaxTableCols {
				return cells
			}
		default:
			cur.WriteByte(c)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func delimiterRow(l string) ([]string, bool) {
	if !strings.Contains(l, "-") || !strings.Contains(l, "|") {
		return nil, false
	}
	cells := tableCells(l)
	align := make([]string, len(cells))
	for i, c := range cells {
		if c == "" {
			return nil, false
		}
		left, right := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":")
		core := strings.Trim(c, ":")
		if core == "" || strings.Trim(core, "-") != "" {
			return nil, false
		}
		switch {
		case left && right:
			align[i] = "center"
		case right:
			align[i] = "right"
		case left:
			align[i] = "left"
		}
	}
	return align, true
}

// tableStart reports whether lines[i] and lines[i+1] start a table.
func tableStart(lines []string, i int) ([]string, []string, bool) {
	if i+1 >= len(lines) || indentOf(lines[i]) > 3 || !strings.Contains(lines[i], "|") {
		return nil, nil, false
	}
	align, ok := delimiterRow(lines[i+1])
	if !ok {
		return nil, nil, false
	}
	head := tableCells(lines[i])
	if len(head) != len(align) {
		return nil, nil, false
	}
	return head, align, true
}

// blockStart reports whether l starts a block other than a paragraph
// (used to end lazy continuation lines).
func blockStart(l string) bool {
	if indentOf(l) > 3 {
		return false
	}
	t := strings.TrimLeft(l, " ")
	if fenceOpen(l) != "" || headingLevel(t) > 0 || isRule(t) || strings.HasPrefix(t, ">") || strings.HasPrefix(t, "<!--") {
		return true
	}
	_, _, _, ok := listMarker(l)
	return ok
}

func (r *mdRenderer) parseBlocks(lines []string, depth int) []mdBlock {
	var out []mdBlock
	var para []string
	flush := func() {
		if len(para) > 0 {
			out = append(out, mdBlock{kind: bPara, text: strings.Join(para, "\n")})
			para = nil
		}
	}
	for i := 0; i < len(lines); {
		l := lines[i]
		if isBlank(l) {
			flush()
			i++
			continue
		}
		if depth >= mdMaxBlockDepth {
			para = append(para, strings.TrimSpace(l))
			i++
			continue
		}
		ind := indentOf(l)
		t := l[ind:]
		if f := fenceOpen(l); f != "" {
			flush()
			var code strings.Builder
			j := i + 1
			for ; j < len(lines); j++ {
				c := lines[j]
				ct := strings.TrimLeft(c, " ")
				if indentOf(c) < 4 && strings.HasPrefix(ct, f) && strings.TrimSpace(strings.TrimLeft(ct, f[:1])) == "" {
					break
				}
				strip := indentOf(c)
				if strip > ind {
					strip = ind
				}
				code.WriteString(c[strip:])
				code.WriteByte('\n')
			}
			out = append(out, mdBlock{kind: bCode, text: code.String()})
			i = j + 1
			continue
		}
		if ind < 4 && strings.HasPrefix(t, "<!--") {
			flush()
			j := i
			rest := t[4:]
			for !strings.Contains(rest, "-->") {
				j++
				if j >= len(lines) {
					break
				}
				rest = lines[j]
			}
			i = j + 1
			continue
		}
		if ind < 4 {
			if lv := headingLevel(t); lv > 0 {
				flush()
				h := strings.TrimSpace(t[lv:])
				// Drop a closing run of #s.
				if k := strings.TrimRight(h, "#"); k != h && (k == "" || strings.HasSuffix(k, " ")) {
					h = strings.TrimSpace(k)
				}
				out = append(out, mdBlock{kind: bHeading, level: lv, text: h})
				i++
				continue
			}
			if isRule(t) {
				flush()
				out = append(out, mdBlock{kind: bRule})
				i++
				continue
			}
			if strings.HasPrefix(t, ">") {
				flush()
				var q []string
				j := i
				for ; j < len(lines); j++ {
					c := lines[j]
					ct := strings.TrimLeft(c, " ")
					if indentOf(c) > 3 || !strings.HasPrefix(ct, ">") {
						break
					}
					ct = ct[1:]
					if strings.HasPrefix(ct, " ") {
						ct = ct[1:]
					}
					q = append(q, ct)
				}
				out = append(out, mdBlock{kind: bQuote, children: r.parseBlocks(q, depth+1)})
				i = j
				continue
			}
			if head, align, ok := tableStart(lines, i); ok {
				flush()
				tb := mdBlock{kind: bTable, header: head, align: align}
				j := i + 2
				for ; j < len(lines); j++ {
					c := lines[j]
					if isBlank(c) || !strings.Contains(c, "|") || (blockStart(c) && !strings.HasPrefix(strings.TrimSpace(c), "|")) {
						break
					}
					cells := tableCells(c)
					row := make([]string, len(head))
					copy(row, cells)
					tb.rows = append(tb.rows, row)
				}
				out = append(out, tb)
				i = j
				continue
			}
		}
		if kind, num, _, ok := listMarker(l); ok && (len(para) == 0 || kind == '-' || kind == '*' || kind == '+' || num == 1) {
			flush()
			bl, next := r.parseList(lines, i, depth)
			out = append(out, bl)
			i = next
			continue
		}
		para = append(para, strings.TrimSpace(l))
		i++
	}
	flush()
	return out
}

// parseList parses the list that starts at lines[i] and returns it with
// the index of the first line after it.
func (r *mdRenderer) parseList(lines []string, i, depth int) (mdBlock, int) {
	kind, num, _, _ := listMarker(lines[i])
	bl := mdBlock{kind: bList, ordered: kind == '.' || kind == ')', start: num, tight: true}
	baseInd := indentOf(lines[i])
	for i < len(lines) {
		k, _, content, ok := listMarker(lines[i])
		if !ok || k != kind || indentOf(lines[i]) > baseInd+3 {
			break
		}
		first := lines[i]
		item := []string{""}
		if content < len(first) {
			item[0] = first[content:]
		}
		j := i + 1
		blank := false
		inFence := fenceOpen(item[0])
		for j < len(lines) {
			c := lines[j]
			if isBlank(c) {
				item = append(item, "")
				blank = true
				j++
				continue
			}
			ci := indentOf(c)
			if ci >= content {
				s := c[content:]
				if inFence != "" {
					if st := strings.TrimLeft(s, " "); strings.HasPrefix(st, inFence) && strings.TrimSpace(strings.TrimLeft(st, inFence[:1])) == "" {
						inFence = ""
					}
				} else {
					inFence = fenceOpen(s)
				}
				item = append(item, s)
				blank = false
				j++
				continue
			}
			if blank || inFence != "" || blockStart(c) {
				break
			}
			if _, _, ok := tableStart(lines, j); ok {
				break
			}
			// Lazy continuation of the item's last paragraph.
			item = append(item, strings.TrimLeft(c, " "))
			j++
		}
		// Trailing blank lines belong between items, not to this one.
		trail := 0
		for len(item) > 1 && isBlank(item[len(item)-1]) {
			item = item[:len(item)-1]
			trail++
		}
		for _, s := range item {
			if isBlank(s) {
				bl.tight = false
				break
			}
		}
		bl.items = append(bl.items, r.parseBlocks(item, depth+1))
		i = j
		if trail > 0 && i < len(lines) {
			if k2, _, _, ok := listMarker(lines[i]); ok && k2 == kind && indentOf(lines[i]) <= baseInd+3 {
				bl.tight = false
			}
		}
	}
	return bl, i
}

var htmlEsc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")

func esc(s string) string { return htmlEsc.Replace(s) }

func (r *mdRenderer) heading(bl mdBlock) mdHeading {
	var b strings.Builder
	r.inline(&b, bl.text, 0, false)
	h := b.String()
	text := plainText(h)
	return mdHeading{Level: bl.level, ID: r.slug(text), Text: text, HTML: h}
}

// slug makes a GitHub-style heading anchor, unique in the document.
func (r *mdRenderer) slug(text string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(text) {
		switch {
		case c == ' ':
			b.WriteByte('-')
		case c == '-' || c == '_' || unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.Is(unicode.Mn, c):
			b.WriteRune(c)
		}
	}
	s := b.String()
	if s == "" {
		s = "section"
	}
	base := s
	if n, ok := r.slugs[base]; ok {
		for {
			n++
			s = base + "-" + strconv.Itoa(n)
			if _, taken := r.slugs[s]; !taken {
				break
			}
		}
		r.slugs[base] = n
	}
	r.slugs[s] = 0
	return s
}

// plainText strips tags from inline HTML we produced and unescapes it.
func plainText(h string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(h); i++ {
		switch c := h[i]; {
		case c == '<':
			in = true
		case c == '>':
			in = false
		case !in:
			b.WriteByte(c)
		}
	}
	s := b.String()
	s = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'", "&amp;", "&").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func (r *mdRenderer) renderBlock(b *strings.Builder, bl mdBlock, tight bool) {
	switch bl.kind {
	case bPara:
		if !tight {
			b.WriteString("<p>")
		}
		r.inline(b, bl.text, 0, false)
		if !tight {
			b.WriteString("</p>\n")
		}
	case bHeading:
		h := r.heading(bl)
		r.heads = append(r.heads, h)
		lv := strconv.Itoa(bl.level)
		b.WriteString("<h" + lv + ` id="` + esc(h.ID) + `">` + h.HTML + "</h" + lv + ">\n")
	case bCode:
		b.WriteString("<pre><code>")
		b.WriteString(esc(bl.text))
		b.WriteString("</code></pre>\n")
	case bRule:
		b.WriteString("<hr>\n")
	case bQuote:
		b.WriteString("<blockquote>\n")
		for _, c := range bl.children {
			r.renderBlock(b, c, false)
		}
		b.WriteString("</blockquote>\n")
	case bList:
		tag := "ul"
		if bl.ordered {
			tag = "ol"
		}
		b.WriteString("<" + tag)
		if bl.ordered && bl.start != 1 {
			b.WriteString(` start="` + strconv.Itoa(bl.start) + `"`)
		}
		b.WriteString(">\n")
		for _, it := range bl.items {
			b.WriteString("<li>")
			for k, c := range it {
				if bl.tight && c.kind == bPara && k > 0 {
					b.WriteByte('\n')
				}
				r.renderBlock(b, c, bl.tight)
			}
			b.WriteString("</li>\n")
		}
		b.WriteString("</" + tag + ">\n")
	case bTable:
		b.WriteString(`<div class="table" tabindex="0">` + "\n<table>\n<thead>\n<tr>")
		for k, c := range bl.header {
			b.WriteString(`<th scope="col"` + alignClass(bl.align[k]) + ">")
			r.inline(b, c, 0, false)
			b.WriteString("</th>")
		}
		b.WriteString("</tr>\n</thead>\n")
		if len(bl.rows) > 0 {
			b.WriteString("<tbody>\n")
			for _, row := range bl.rows {
				b.WriteString("<tr>")
				for k, c := range row {
					b.WriteString("<td" + alignClass(bl.align[k]) + ">")
					r.inline(b, c, 0, false)
					b.WriteString("</td>")
				}
				b.WriteString("</tr>\n")
			}
			b.WriteString("</tbody>\n")
		}
		b.WriteString("</table>\n</div>\n")
	}
}

func alignClass(a string) string {
	if a == "" || a == "left" {
		return ""
	}
	return ` class="` + a + `"`
}

// matchPairs maps each unescaped open byte to its matching close byte,
// with a stack (linear time).
func matchPairs(s string, open, close byte) map[int]int {
	if strings.IndexByte(s, open) < 0 {
		return nil
	}
	m := map[int]int{}
	var stack []int
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case open:
			stack = append(stack, i)
		case close:
			if n := len(stack); n > 0 {
				m[stack[n-1]] = i
				stack = stack[:n-1]
			}
		}
	}
	return m
}

func isASCIIPunct(c byte) bool {
	return c > ' ' && c < 0x7f && !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

func isSpaceByte(c byte) bool { return c == ' ' || c == '\n' || c == '\t' }

func isAlnumAt(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c, _ := utf8.DecodeRuneInString(s[i:])
	if i > 0 && s[i]&0xC0 == 0x80 {
		// i is inside a rune; look back for its start.
		j := i
		for j > 0 && s[j]&0xC0 == 0x80 {
			j--
		}
		c, _ = utf8.DecodeRuneInString(s[j:])
	}
	return unicode.IsLetter(c) || unicode.IsDigit(c)
}

// inlineState holds the per-call memo tables of inline.
type inlineState struct {
	brackets map[int]int
	parens   map[int]int
	failTick [mdMaxTickRun + 1]bool
	failEm   [2][4]bool // [_ or *][run length]
}

func (r *mdRenderer) inline(b *strings.Builder, s string, depth int, inLink bool) {
	if depth > mdMaxInlineDepth || len(s) > mdMaxInlineLen {
		b.WriteString(esc(s))
		return
	}
	st := inlineState{brackets: matchPairs(s, '[', ']'), parens: matchPairs(s, '(', ')')}
	last := 0
	flush := func(to int) {
		if to > last {
			b.WriteString(esc(s[last:to]))
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch c {
		case '\\':
			if i+1 < len(s) && isASCIIPunct(s[i+1]) {
				flush(i)
				b.WriteString(esc(s[i+1 : i+2]))
				i += 2
				last = i
				continue
			}
		case '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			if n <= mdMaxTickRun && !st.failTick[n] {
				if end := closeTicks(s, i+n, n); end >= 0 {
					flush(i)
					code := strings.ReplaceAll(s[i+n:end], "\n", " ")
					if len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.Trim(code, " ") != "" {
						code = code[1 : len(code)-1]
					}
					b.WriteString("<code>" + esc(code) + "</code>")
					i = end + n
					last = i
					continue
				}
				st.failTick[n] = true
			}
			i += n
			continue
		case '!', '[':
			img := c == '!'
			o := i
			if img {
				if i+1 >= len(s) || s[i+1] != '[' {
					break
				}
				o = i + 1
			}
			if next, ok := r.link(b, s, i, o, img, depth, inLink, &st, func() { flush(i) }); ok {
				i = next
				last = i
				continue
			}
		case '*', '_':
			if next, ok := r.emphasis(b, s, i, depth, inLink, &st, func() { flush(i) }); ok {
				i = next
				last = i
				continue
			}
			// Skip the whole run so a closer search isn't repeated per byte.
			n := 1
			for i+n < len(s) && s[i+n] == c {
				n++
			}
			i += n
			continue
		case '<':
			if !inLink {
				if end := strings.IndexByte(s[i:], '>'); end > 0 && end < 2048 {
					u := s[i+1 : i+end]
					if (strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) && !strings.ContainsAny(u, " \n<") {
						href, note := r.resolve(u, false)
						flush(i)
						r.writeLink(b, href, note, esc(u))
						i += end + 1
						last = i
						continue
					}
				}
			}
		}
		i++
	}
	flush(len(s))
}

// closeTicks finds a run of exactly n backticks at or after from.
func closeTicks(s string, from, n int) int {
	for k := from; k < len(s); {
		j := strings.IndexByte(s[k:], '`')
		if j < 0 {
			return -1
		}
		j += k
		m := 1
		for j+m < len(s) && s[j+m] == '`' {
			m++
		}
		if m == n {
			return j
		}
		k = j + m
	}
	return -1
}

func (r *mdRenderer) emphasis(b *strings.Builder, s string, i, depth int, inLink bool, st *inlineState, flush func()) (int, bool) {
	c := s[i]
	n := 1
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	if n > 3 || i+n >= len(s) || isSpaceByte(s[i+n]) {
		return 0, false
	}
	ci := 0
	if c == '*' {
		ci = 1
	}
	if c == '_' && isAlnumAt(s, i-1) {
		return 0, false
	}
	if st.failEm[ci][n] {
		return 0, false
	}
	end := -1
	for k := i + n; k < len(s); {
		j := strings.IndexByte(s[k:], c)
		if j < 0 {
			break
		}
		j += k
		m := 1
		for j+m < len(s) && s[j+m] == c {
			m++
		}
		if m == n && j > i+n && !isSpaceByte(s[j-1]) && (c == '*' || !isAlnumAt(s, j+m)) {
			end = j
			break
		}
		k = j + m
	}
	if end < 0 {
		st.failEm[ci][n] = true
		return 0, false
	}
	flush()
	open, close := "<em>", "</em>"
	switch n {
	case 2:
		open, close = "<strong>", "</strong>"
	case 3:
		open, close = "<strong><em>", "</em></strong>"
	}
	b.WriteString(open)
	r.inline(b, s[i+n:end], depth+1, inLink)
	b.WriteString(close)
	return end + n, true
}

// link parses a link or image whose '[' is at o (i is '!' for images).
func (r *mdRenderer) link(b *strings.Builder, s string, i, o int, img bool, depth int, inLink bool, st *inlineState, flush func()) (int, bool) {
	cb, ok := st.brackets[o]
	if !ok {
		return 0, false
	}
	label := s[o+1 : cb]
	var dest string
	next := cb + 1
	switch {
	case next < len(s) && s[next] == '(':
		cp, ok := st.parens[next]
		if !ok {
			return 0, false
		}
		d, ok := parseDest(s[next+1 : cp])
		if !ok {
			return 0, false
		}
		dest, next = d, cp+1
	case next < len(s) && s[next] == '[':
		cb2, ok := st.brackets[next]
		if !ok {
			return 0, false
		}
		key := s[next+1 : cb2]
		if strings.TrimSpace(key) == "" {
			key = label
		}
		d, ok := r.refs[normLabel(key)]
		if !ok {
			return 0, false
		}
		dest, next = d, cb2+1
	default:
		d, ok := r.refs[normLabel(label)]
		if !ok || label == "" {
			return 0, false
		}
		dest = d
	}
	href, note := r.resolve(dest, img)
	flush()
	if img {
		var lb strings.Builder
		r.inline(&lb, label, depth+1, true)
		alt := plainText(lb.String())
		if href == "" {
			b.WriteString(esc(alt))
			return next, true
		}
		b.WriteString(`<img src="` + esc(href) + `" alt="` + esc(alt) + `"`)
		if r.opt.ImageSize != nil {
			if w, h := r.opt.ImageSize(href); w > 0 && h > 0 {
				b.WriteString(` width="` + strconv.Itoa(w) + `" height="` + strconv.Itoa(h) + `"`)
			}
		}
		b.WriteString(` loading="lazy">`)
		return next, true
	}
	var lb strings.Builder
	r.inline(&lb, label, depth+1, true)
	if inLink {
		b.WriteString(lb.String())
		return next, true
	}
	r.writeLink(b, href, note, lb.String())
	return next, true
}

func (r *mdRenderer) writeLink(b *strings.Builder, href, note, textHTML string) {
	if href == "" {
		b.WriteString(textHTML)
	} else {
		b.WriteString(`<a href="` + esc(href) + `">` + textHTML + "</a>")
	}
	if note != "" {
		b.WriteString(" (" + esc(note) + ")")
	}
}

// parseDest reads "dest" or "<dest>" with an optional title.
func parseDest(s string) (string, bool) {
	s = strings.TrimSpace(s)
	var d string
	if strings.HasPrefix(s, "<") {
		e := strings.IndexByte(s, '>')
		if e < 0 {
			return "", false
		}
		d, s = s[1:e], s[e+1:]
	} else {
		e := strings.IndexAny(s, " \n")
		if e < 0 {
			e = len(s)
		}
		d, s = s[:e], s[e:]
	}
	s = strings.TrimSpace(s)
	if s != "" {
		if len(s) < 2 || !(s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'' || s[0] == '(' && s[len(s)-1] == ')') {
			return "", false
		}
	}
	if strings.ContainsAny(d, "\n<>") {
		return "", false
	}
	// Backslash escapes.
	if strings.Contains(d, "\\") {
		var b strings.Builder
		for i := 0; i < len(d); i++ {
			if d[i] == '\\' && i+1 < len(d) && isASCIIPunct(d[i+1]) {
				i++
			}
			b.WriteByte(d[i])
		}
		d = b.String()
	}
	return d, true
}

// resolve checks a destination's scheme and asks the caller for the URL.
func (r *mdRenderer) resolve(dest string, img bool) (href, note string) {
	if !safeDest(dest) {
		return "", ""
	}
	if r.opt.Link == nil {
		return dest, ""
	}
	return r.opt.Link(dest, img)
}

// safeDest accepts relative references and http(s) and mailto URLs.
func safeDest(d string) bool {
	if d == "" || len(d) > 4096 {
		return false
	}
	for i := 0; i < len(d); i++ {
		if d[i] < ' ' || d[i] == 0x7f {
			return false
		}
	}
	for i := 0; i < len(d); i++ {
		switch c := d[i]; {
		case c == ':':
			sch := strings.ToLower(d[:i])
			return sch == "http" || sch == "https" || sch == "mailto"
		case c == '/' || c == '?' || c == '#':
			return true
		}
	}
	return true
}
