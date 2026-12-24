package reader

import (
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
)

// The output allowlist: element -> its allowed attributes (besides lang
// and dir, allowed everywhere, and id, renamed). Elements not listed are
// unwrapped (their children kept) unless dropTags lists them.
var allowTags = map[string][]string{
	"p": nil, "h2": nil, "h3": nil, "h4": nil, "h5": nil, "h6": nil, "div": nil,
	"blockquote": nil, "pre": nil, "code": nil, "kbd": nil, "samp": nil, "var": nil,
	"em": nil, "strong": nil, "b": nil, "i": nil, "u": nil, "s": nil, "del": nil, "ins": nil,
	"mark": nil, "sub": nil, "sup": nil, "small": nil, "abbr": {"title"}, "cite": nil, "q": nil,
	"dfn": nil, "bdi": nil, "ruby": nil, "rt": nil, "rp": nil, "br": nil, "hr": nil, "wbr": nil,
	"ul": nil, "ol": {"start", "reversed"}, "li": {"value"}, "dl": nil, "dt": nil, "dd": nil,
	"table": nil, "caption": nil, "thead": nil, "tbody": nil, "tfoot": nil, "tr": nil,
	"th": {"colspan", "rowspan", "scope"}, "td": {"colspan", "rowspan"}, "colgroup": nil, "col": {"span"},
	"figure": nil, "figcaption": nil, "img": {"src", "srcset", "alt", "title", "width", "height"},
	"a": {"href", "title"}, "time": {"datetime"}, "details": nil, "summary": nil, "address": nil,
}

// dropTags never reach the output, nor does their content.
var dropTags = map[string]bool{
	"object": true, "embed": true, "audio": true, "video": true, "source": true, "track": true,
	"form": true, "fieldset": true, "label": true, "legend": true, "output": true, "meter": true, "progress": true,
	"iframe": true, "nav": true, "aside": true, "footer": true, "img": false,
}

// renames maps elements onto allowed ones.
var renames = map[string]string{
	"h1": "h2", "section": "div", "article": "div", "main": "div", "header": "div", "center": "div",
	"tt": "code", "strike": "s", "big": "span", "listing": "pre", "xmp": "pre", "plaintext": "pre",
}

// builder writes the sanitized output DOM.
type builder struct {
	doc   *dom.Document
	base  *url.URL
	page  string // base without fragment, for in-page links
	nodes int
	max   int
	imgs  int

	pend    *dom.Node       // text node whose merged text is in pendBuf
	pendBuf strings.Builder // (see flushText)
}

const maxOutNodes = 200000

func newBuilder(base *url.URL) *builder {
	b := &builder{doc: dom.NewDocument(), base: base, max: maxOutNodes}
	if base != nil {
		u := *base
		u.Fragment, u.RawFragment = "", ""
		b.page = u.String()
	}
	return b
}

type buildFrame struct {
	src *node
	dst *dom.Node
}

// build copies the private tree under src into a fresh <div>.
func (b *builder) build(src *node) *dom.Node {
	root := b.doc.CreateElement("div")
	stack := []buildFrame{}
	for c := src.last; c != nil; c = c.prev {
		stack = append(stack, buildFrame{c, root})
	}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if b.nodes >= b.max {
			break
		}
		s := f.src
		if s.isText() {
			if s.text == "" {
				continue
			}
			// merge with a preceding text node (an unwrapped element
			// left it there): buffered, as repeated += is quadratic
			if l := f.dst.LastChild; l != nil && l.Type == dom.TextNode {
				if l != b.pend {
					b.flushText()
					b.pend = l
					b.pendBuf.WriteString(l.Data)
				}
				b.pendBuf.WriteString(s.text)
				continue
			}
			b.append(f.dst, b.doc.CreateTextNode(s.text))
			continue
		}
		tag := s.tag
		if r, ok := renames[tag]; ok {
			tag = r
		}
		if inLayoutTable(s) {
			// layout tables (Hacker News threads, old essays) become
			// plain blocks; data tables stay tables
			switch tag {
			case "table", "td", "th", "caption":
				tag = "div"
			case "tbody", "thead", "tfoot", "tr", "colgroup", "col":
				tag = "-" // not allowed: unwrapped
			}
		}
		if dropTags[tag] {
			if el := b.videoLink(s); el != nil {
				b.append(f.dst, el)
			}
			continue
		}
		if tag == "picture" {
			if el := b.pictureImg(s); el != nil {
				b.append(f.dst, el)
			}
			continue
		}
		names, ok := allowTags[tag]
		dst := f.dst
		if ok {
			el := b.element(s, tag, names)
			if el == nil {
				continue
			}
			b.append(f.dst, el)
			dst = el
		} else if s.id != "" && f.dst != root {
			// an unwrapped element's id stays reachable (footnotes)
			if id := sanitizeID(s.id); id != "" {
				if f.dst.ID() == "" {
					f.dst.SetAttribute("id", id)
				}
			}
		}
		if tag == "img" || tag == "br" || tag == "hr" || tag == "wbr" || tag == "col" {
			continue
		}
		for c := s.last; c != nil; c = c.prev {
			stack = append(stack, buildFrame{c, dst})
		}
	}
	b.flushText()
	b.tidy(root)
	return root
}

// flushText stores the buffered merged text into its node.
func (b *builder) flushText() {
	if b.pend != nil {
		b.pend.Data = b.pendBuf.String()
		b.pend = nil
	}
	b.pendBuf.Reset()
}

// inLayoutTable reports whether s is a table marked as layout, or a
// table part whose nearest table is one.
func inLayoutTable(s *node) bool {
	switch s.tag {
	case "table", "td", "th", "tr", "tbody", "thead", "tfoot", "caption", "colgroup", "col":
	default:
		return false
	}
	for n, i := s, 0; n != nil && i < 64; n, i = n.parent, i+1 {
		if n.tag == "table" {
			return n.dataTable == -1
		}
	}
	return false
}

func (b *builder) append(parent, c *dom.Node) {
	b.nodes++
	_ = parent.AppendChild(c)
}

// element creates the output element for s, or nil to drop it.
func (b *builder) element(s *node, tag string, names []string) *dom.Node {
	el := b.doc.CreateElement(tag)
	if l := strings.TrimSpace(s.get("lang")); l != "" && len(l) <= 35 && isLangTag(l) {
		el.SetAttribute("lang", l)
	}
	switch d := strings.ToLower(strings.TrimSpace(s.get("dir"))); d {
	case "ltr", "rtl", "auto":
		el.SetAttribute("dir", d)
	}
	if id := sanitizeID(s.id); id != "" {
		el.SetAttribute("id", id)
	}
	for _, k := range names {
		v := s.get(k)
		if k == "reversed" {
			if s.has(k) { // boolean: present with an empty value
				el.SetAttribute(k, "")
			}
			continue
		}
		if v == "" {
			continue
		}
		switch k {
		case "href":
			if h := b.href(v); h != "" {
				el.SetAttribute("href", h)
			}
		case "src":
			if u := b.imageURL(v); u != "" {
				el.SetAttribute("src", u)
			}
		case "srcset":
			if ss := b.srcset(v); ss != "" {
				el.SetAttribute("srcset", ss)
			}
		case "width", "height", "colspan", "rowspan", "start", "value", "span":
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= 10000 {
				if (k == "colspan" || k == "rowspan" || k == "span") && n > 100 {
					n = 100
				}
				el.SetAttribute(k, strconv.Itoa(n))
			}
		case "scope":
			switch v {
			case "row", "col", "rowgroup", "colgroup":
				el.SetAttribute(k, v)
			}
		default: // alt, title, datetime: text
			el.SetAttribute(k, clip(cleanSpace(v), 500))
		}
	}
	if tag == "img" {
		if !el.HasAttribute("src") && !el.HasAttribute("srcset") {
			return nil
		}
		if w, h := el.GetAttr("width"), el.GetAttr("height"); w == "0" || w == "1" || w == "2" || h == "0" || h == "1" || h == "2" {
			return nil // spacer or tracking pixel
		}
		if el.HasAttribute("srcset") && isPlaceholder(el.GetAttr("src")) {
			el.RemoveAttribute("src")
		}
		if !el.HasAttribute("src") {
			// keep a src: the first srcset candidate
			if f := strings.Fields(el.GetAttr("srcset")); len(f) > 0 {
				el.SetAttribute("src", strings.TrimSuffix(f[0], ","))
			}
		}
		b.imgs++
	}
	return el
}

// href resolves a link; "" drops it (the link text stays).
func (b *builder) href(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 4096 {
		return ""
	}
	if v[0] == '#' {
		if id := sanitizeID(v[1:]); id != "" {
			return "#" + id
		}
		return ""
	}
	u, err := b.resolve(v)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Fragment != "" && b.page != "" {
			p := *u
			p.Fragment, p.RawFragment = "", ""
			if p.String() == b.page {
				if id := sanitizeID(u.Fragment); id != "" {
					return "#" + id
				}
			}
		}
		return u.String()
	case "mailto":
		return u.String()
	}
	return ""
}

func (b *builder) resolve(v string) (*url.URL, error) {
	u, err := url.Parse(v)
	if err != nil {
		return nil, err
	}
	if b.base != nil {
		u = b.base.ResolveReference(u)
	}
	if u.User != nil {
		u.User = nil // no credentials in reader links
	}
	return u, nil
}

// imageURL resolves an image URL: http(s), or an inline raster image.
func (b *builder) imageURL(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if isDataURL(v) {
		lv := strings.ToLower(v[:min(len(v), 40)])
		for _, t := range []string{"data:image/png", "data:image/jpeg", "data:image/jpg", "data:image/gif", "data:image/webp", "data:image/avif"} {
			// the MIME type must end there: not "image/png+svg+xml"
			if strings.HasPrefix(lv, t) && len(lv) > len(t) && (lv[len(t)] == ';' || lv[len(t)] == ',') &&
				!isPlaceholder(v) && len(v) <= 1<<20 {
				return "data:" + v[5:] // scheme in lower case for later checks
			}
		}
		return ""
	}
	if len(v) > 4096 {
		return ""
	}
	u, err := b.resolve(v)
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return u.String()
	}
	return ""
}

// srcset rebuilds a srcset from its resolvable http(s) candidates.
func (b *builder) srcset(v string) string {
	var out []string
	for _, cand := range splitSrcset(v) {
		if len(out) >= 16 {
			break
		}
		u := b.imageURL(cand[0])
		if u == "" || isDataURL(u) || strings.ContainsAny(u, ", ") {
			continue
		}
		if d := cand[1]; d != "" {
			u += " " + d
		}
		out = append(out, u)
	}
	return strings.Join(out, ", ")
}

// splitSrcset parses "url [descriptor], ..." into (url, descriptor) pairs
// with valid w/x descriptors only.
func splitSrcset(v string) [][2]string {
	var out [][2]string
	s := v
	for len(s) > 0 && len(out) < 64 {
		s = strings.TrimLeft(s, " \t\n\r\f,")
		if s == "" {
			break
		}
		i := strings.IndexAny(s, " \t\n\r\f")
		var u string
		if i < 0 {
			u, s = s, ""
		} else {
			u, s = s[:i], s[i:]
		}
		trailing := strings.HasSuffix(u, ",")
		u = strings.TrimRight(u, ",")
		desc := ""
		if !trailing {
			s = strings.TrimLeft(s, " \t\n\r\f")
			j := strings.IndexByte(s, ',')
			if j < 0 {
				desc, s = s, ""
			} else {
				desc, s = s[:j], s[j+1:]
			}
			desc = strings.TrimSpace(desc)
		}
		if desc != "" && !validDescriptor(desc) {
			desc = ""
		}
		out = append(out, [2]string{u, desc})
	}
	return out
}

func validDescriptor(d string) bool {
	if len(d) < 2 || len(d) > 12 {
		return false
	}
	last := d[len(d)-1]
	if last != 'w' && last != 'x' {
		return false
	}
	f, err := strconv.ParseFloat(d[:len(d)-1], 64)
	return err == nil && f > 0 && f < 100000
}

// pictureImg turns <picture> into one <img>.
func (b *builder) pictureImg(s *node) *dom.Node {
	var img, src *node
	for x := s.first; x != nil; x = x.following(s, false) {
		switch x.tag {
		case "img":
			if img == nil {
				img = x
			}
		case "source":
			if src == nil && (x.get("srcset") != "" || x.get("src") != "") {
				t := strings.ToLower(x.get("type"))
				if t == "" || strings.HasPrefix(t, "image/jpeg") || strings.HasPrefix(t, "image/png") || strings.HasPrefix(t, "image/webp") || strings.HasPrefix(t, "image/avif") || strings.HasPrefix(t, "image/gif") {
					src = x
				}
			}
		}
	}
	if img == nil && src == nil {
		return nil
	}
	tmp := &node{tag: "img"}
	if img != nil {
		tmp.attrs = append(tmp.attrs, img.attrs...)
		tmp.id = img.id
	}
	if (tmp.get("src") == "" || isPlaceholder(tmp.get("src"))) && tmp.get("srcset") == "" {
		if src != nil {
			if ss := src.get("srcset"); ss != "" {
				tmp.set("srcset", ss)
				tmp.set("src", "")
			} else {
				tmp.set("src", src.get("src"))
			}
		}
	}
	return b.element(tmp, "img", allowTags["img"])
}

// videoLink replaces a video embed by a link to it.
func (b *builder) videoLink(s *node) *dom.Node {
	if s.tag != "iframe" && s.tag != "video" && s.tag != "embed" && s.tag != "object" {
		return nil
	}
	v := s.get("src")
	if v == "" {
		v = s.get("data-src")
	}
	if !isVideoURL(v) {
		return nil
	}
	h := b.href(v)
	if h == "" || h[0] == '#' {
		return nil
	}
	p := b.doc.CreateElement("p")
	a := b.doc.CreateElement("a")
	a.SetAttribute("href", h)
	label := "Video"
	if u, err := url.Parse(h); err == nil {
		label += " (" + strings.TrimPrefix(u.Hostname(), "www.") + ")"
	}
	a.AppendChild(b.doc.CreateTextNode("▶ " + label))
	p.AppendChild(a)
	return p
}

// tidy removes empty inline wrappers and links without content.
func (b *builder) tidy(root *dom.Node) {
	var list []*dom.Node
	for n := root.FirstChild; n != nil; n = nextDOM(n, root, false) {
		if n.Type == dom.ElementNode {
			list = append(list, n)
		}
	}
	for i := len(list) - 1; i >= 0; i-- {
		n := list[i]
		switch n.LocalName {
		case "a", "span", "em", "strong", "b", "i", "u", "s", "small", "mark", "sub", "sup", "code", "cite", "q", "abbr", "p", "li", "figcaption", "div", "blockquote", "h2", "h3", "h4", "h5", "h6":
			if n.FirstChild == nil && n.ID() == "" {
				if n.Parent != nil {
					_ = n.Parent.RemoveChild(n)
				}
			}
		case "figure":
			// a figure whose image went away keeps only its caption: drop
			// it when nothing is left
			if n.FirstChild == nil && n.Parent != nil {
				_ = n.Parent.RemoveChild(n)
			}
		}
	}
}

// sanitizeID renames a page id into the reader's namespace.
func sanitizeID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return ""
	}
	var b strings.Builder
	b.WriteString("rd-")
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func isLangTag(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}
