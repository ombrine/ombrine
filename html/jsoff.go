package html

import (
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// Script-free page fix-ups: heuristics the engine applies to documents
// whose scripts the user blocks (engine/jsoff.go), so that pages written
// for script-driven loaders look less broken. They never run when
// scripts run.
//
//   - Lazy images: script loaders (lazysizes, lozad, vanilla-lazyload,
//     jQuery lazyload, WP Rocket, ...) keep the real URL of an image in a
//     data attribute and a placeholder in src. LazyEdits returns the
//     attribute changes that put the real URL where the browser looks
//     (src, srcset, sizes; background-image for data-bg). Only URLs that
//     resolve to http(s) are promoted; the engine then fetches them like
//     any other image (content blocking, image settings, CSP).
//   - Empty shells: DetectShell measures a parsed document for the signs
//     of a page that renders nothing without scripts (single-page
//     application roots, a "please enable JavaScript" <noscript>, almost
//     no text but scripts).
//
// Everything is bounded: attribute values by length, walks by node count.

const (
	maxLazyURL    = 4096     // bytes of a promoted URL
	maxLazySrcset = 16 << 10 // bytes of a promoted srcset
	shellMaxNodes = 200000   // nodes DetectShell visits
	shellTextCap  = 1 << 14  // text runes DetectShell counts at most
	noscriptScan  = 4096     // bytes of a <noscript>'s text examined
	noscriptNodes = 2000     // nodes of a <noscript> examined for an <img>
)

// lazySrcAttrs hold an image's real URL, in priority order.
var lazySrcAttrs = [...]string{"data-src", "data-lazy-src", "data-original", "data-lazy", "data-echo"}

// lazySrcsetAttrs hold an image's (or picture source's) real srcset.
var lazySrcsetAttrs = [...]string{"data-srcset", "data-lazy-srcset"}

// lazyBgAttrs hold an element's real background image URL.
var lazyBgAttrs = [...]string{"data-bg", "data-background", "data-bg-src", "data-background-image"}

// LazyEdit is one attribute change: set Name to Value, or remove Name.
type LazyEdit struct {
	Name, Value string
	Remove      bool
}

// LazyCandidate reports cheaply whether element n carries one of the
// lazy-loading attributes LazyEdits looks at (an img, a picture's source,
// or any HTML element with a data-bg-style attribute).
func LazyCandidate(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode || n.Namespace != dom.NamespaceHTML || len(n.Attrs) == 0 {
		return false
	}
	img := n.LocalName == "img"
	src := img || n.LocalName == "source" && n.Parent != nil && n.Parent.IsHTMLElement("picture")
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if a.Namespace != "" || !strings.HasPrefix(a.Name, "data-") {
			continue
		}
		if img && isOneOf(a.Name, lazySrcAttrs[:]) {
			return true
		}
		if src && isOneOf(a.Name, lazySrcsetAttrs[:]) {
			return true
		}
		if !src && isOneOf(a.Name, lazyBgAttrs[:]) {
			return true
		}
	}
	return false
}

func isOneOf(s string, list []string) bool {
	for _, x := range list {
		if s == x {
			return true
		}
	}
	return false
}

// LazyEdits returns the attribute changes that promote n's lazy-loading
// attributes (nil if none apply). n must be connected to a document (URLs
// resolve against its base URL).
func LazyEdits(n *dom.Node) []LazyEdit {
	if !LazyCandidate(n) || n.OwnerDocument == nil {
		return nil
	}
	switch n.LocalName {
	case "img":
		return imgEdits(n)
	case "source":
		return sourceEdits(n)
	}
	return bgEdits(n)
}

func imgEdits(n *dom.Node) []LazyEdit {
	var edits []LazyEdit
	src := ""
	for _, name := range lazySrcAttrs {
		if v, ok := n.GetAttribute(name); ok {
			if v = trimSpace(v); httpURL(n, v) {
				src = v
				break
			}
		}
	}
	srcset := lazySrcset(n)
	if src == "" && srcset == "" {
		return nil
	}
	if src != "" {
		if cur, _ := n.GetAttribute("src"); trimSpace(cur) != src {
			edits = append(edits, LazyEdit{Name: "src", Value: src})
		}
	}
	if srcset != "" {
		if cur, _ := n.GetAttribute("srcset"); trimSpace(cur) != srcset {
			edits = append(edits, LazyEdit{Name: "srcset", Value: srcset})
		}
	} else if cur, ok := n.GetAttribute("srcset"); ok && placeholderSrcset(cur) {
		// a placeholder srcset would win over the promoted src
		edits = append(edits, LazyEdit{Name: "srcset", Remove: true})
	}
	edits = appendSizes(n, edits)
	return edits
}

func sourceEdits(n *dom.Node) []LazyEdit {
	srcset := lazySrcset(n)
	if srcset == "" {
		return nil
	}
	var edits []LazyEdit
	if cur, _ := n.GetAttribute("srcset"); trimSpace(cur) != srcset {
		edits = append(edits, LazyEdit{Name: "srcset", Value: srcset})
	}
	return appendSizes(n, edits)
}

// appendSizes promotes data-sizes, unless it is lazysizes' "auto" (the
// element's layout width, which needs the script).
func appendSizes(n *dom.Node, edits []LazyEdit) []LazyEdit {
	if len(edits) == 0 {
		return edits
	}
	v, ok := n.GetAttribute("data-sizes")
	v = trimSpace(v)
	if !ok || v == "" || len(v) > 1024 || strings.EqualFold(v, "auto") {
		return edits
	}
	if cur, _ := n.GetAttribute("sizes"); trimSpace(cur) == v {
		return edits
	}
	return append(edits, LazyEdit{Name: "sizes", Value: v})
}

// lazySrcset returns n's first lazy srcset whose candidates all resolve
// to http(s) URLs ("" if none).
func lazySrcset(n *dom.Node) string {
	for _, name := range lazySrcsetAttrs {
		v, ok := n.GetAttribute(name)
		if !ok {
			continue
		}
		v = trimSpace(v)
		if v == "" || len(v) > maxLazySrcset {
			continue
		}
		// every candidate, not the first 64: the engine's srcset parser
		// skips entries with bad descriptors, so a cap here would let a
		// later, unchecked candidate through (v is at most maxLazySrcset
		// bytes, which bounds the count)
		urls := srcsetURLs(v, len(v))
		good := len(urls) > 0
		for _, u := range urls {
			if !httpURL(n, u) {
				good = false
				break
			}
		}
		if good {
			return v
		}
	}
	return ""
}

// placeholderSrcset reports whether every candidate of a srcset is a
// data: URL (a lazy loader's placeholder).
func placeholderSrcset(s string) bool {
	urls := srcsetURLs(s, 64)
	for _, u := range urls {
		if !hasPrefixFold(u, "data:") {
			return false
		}
	}
	return len(urls) > 0
}

// srcsetURLs returns the URLs of a srcset attribute (at most max), split
// as HTML's "parse a srcset attribute" does (descriptors are skipped).
func srcsetURLs(s string, max int) []string {
	var out []string
	for len(s) > 0 && len(out) < max {
		s = strings.TrimLeft(s, " \t\n\r\f,")
		if s == "" {
			break
		}
		end := strings.IndexAny(s, " \t\n\r\f")
		u := s
		if end < 0 {
			s = ""
		} else {
			u, s = s[:end], s[end:]
		}
		if strings.HasSuffix(u, ",") {
			u = strings.TrimRight(u, ",")
		} else if c := strings.IndexByte(s, ','); c >= 0 {
			s = s[c+1:] // skip the descriptors
		} else {
			s = ""
		}
		if u != "" {
			out = append(out, u)
		}
	}
	return out
}

func bgEdits(n *dom.Node) []LazyEdit {
	for _, name := range lazyBgAttrs {
		v, ok := n.GetAttribute(name)
		if !ok {
			continue
		}
		v = trimSpace(v)
		// url(...) forms: data-bg="url(/a.jpg)"
		if len(v) > 5 && hasPrefixFold(v, "url(") && strings.HasSuffix(v, ")") {
			v = trimSpace(v[4 : len(v)-1])
			if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
		}
		if !httpURL(n, v) || !cssURLSafe(v) {
			continue
		}
		decl := `background-image: url("` + cssEscapeString(v) + `")`
		style, _ := n.GetAttribute("style")
		if strings.Contains(style, decl) {
			return nil
		}
		if len(style) > 32<<10 || !cssBalanced(style) {
			// appended to an unterminated string, comment or block, the
			// declaration would be read as part of it and the URL as
			// CSS: leave such an element alone
			return nil
		}
		st := strings.TrimRight(trimSpace(style), ";")
		if st != "" {
			st += "; "
		}
		return []LazyEdit{{Name: "style", Value: st + decl}}
	}
	return nil
}

// cssBalanced reports whether a style attribute ends outside any CSS
// string, comment, escape and (), [] or {} block, so that text appended
// after it starts a new declaration. Strings may not hold a raw newline
// (CSS ends them there as a bad string). Conservative: what it cannot
// tell is unbalanced.
func cssBalanced(s string) bool {
	var quote byte
	var open []byte // closing brackets expected, innermost last
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			if i+1 >= len(s) {
				return false
			}
			i++ // the escaped character (a newline included)
		case quote != 0:
			switch c {
			case quote:
				quote = 0
			case '\n', '\r', '\f':
				return false
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += 2 + end + 1
		case c == '(':
			open = append(open, ')')
		case c == '[':
			open = append(open, ']')
		case c == '{':
			open = append(open, '}')
		case c == ')' || c == ']' || c == '}':
			if len(open) == 0 || open[len(open)-1] != c {
				return false
			}
			open = open[:len(open)-1]
		}
	}
	return quote == 0 && len(open) == 0
}

// cssURLSafe rejects URLs with control characters (they cannot be
// escaped meaningfully in a CSS string and no real image URL has them).
func cssURLSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return utf8.ValidString(s)
}

// cssEscapeString escapes s for a double-quoted CSS string.
func cssEscapeString(s string) string {
	if !strings.ContainsAny(s, `"\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// httpURL reports whether raw (an attribute value, already trimmed)
// resolves against n's document base URL to an http or https URL that a
// lazy loader would fetch: not empty, not too long, not a data: or other
// scheme, not an unexpanded template ("{{img}}", "${src}").
func httpURL(n *dom.Node, raw string) bool {
	if raw == "" || len(raw) > maxLazyURL || n.OwnerDocument == nil {
		return false
	}
	if strings.Contains(raw, "{{") || strings.Contains(raw, "${") || strings.Contains(raw, "%7B%7B") {
		return false
	}
	r, ok := n.OwnerDocument.ResolveURL(raw)
	if !ok {
		return false
	}
	return hasPrefixFold(r, "http://") || hasPrefixFold(r, "https://")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// trimSpace trims ASCII whitespace (HTML's definition).
func trimSpace(s string) string { return strings.Trim(s, " \t\n\r\f") }

// HasNoscriptFallback reports whether a lazy image n comes with a
// <noscript> copy that the script-free parse already shows (the usual
// "<img data-src=x><noscript><img src=x></noscript>" pattern): promoting
// n would show the image twice. It looks at the element siblings of n
// (of its <picture>, for an img in one) and, for a wrapper holding only
// n, at the wrapper's siblings.
func HasNoscriptFallback(n *dom.Node) bool {
	if n == nil {
		return false
	}
	t := n
	if p := n.Parent; p != nil && p.IsHTMLElement("picture") {
		t = p
	}
	if noscriptImg(t.PreviousElementSibling()) || noscriptImg(t.NextElementSibling()) {
		return true
	}
	w := t.Parent
	if w == nil || w.Type != dom.ElementNode || w.IsHTMLElement("body") || w.IsHTMLElement("html") {
		return false
	}
	if t.PreviousElementSibling() != nil || t.NextElementSibling() != nil {
		return false
	}
	return noscriptImg(w.PreviousElementSibling()) || noscriptImg(w.NextElementSibling())
}

// noscriptImg reports whether n is a <noscript> element containing an
// <img> (parsed as markup: scripting is off).
func noscriptImg(n *dom.Node) bool {
	if n == nil || !n.IsHTMLElement("noscript") {
		return false
	}
	found, count := false, 0
	n.Descendants(func(x *dom.Node) bool {
		count++
		if found || count > noscriptNodes {
			return false
		}
		if x.IsHTMLElement("img") {
			found = true
			return false
		}
		return true
	})
	return found
}

// LazySettled reports whether the parser has moved past n far enough for
// HasNoscriptFallback to see its siblings: n's parent is closed (an
// ancestor has a following sibling), or n's next element sibling is not
// a <noscript>, or is one that is complete.
func LazySettled(n *dom.Node) bool {
	if e := n.NextElementSibling(); e != nil {
		if !e.IsHTMLElement("noscript") || e.NextSibling != nil {
			return true
		}
	}
	d := 0
	for a := n.Parent; a != nil && d < 1024; a, d = a.Parent, d+1 {
		if a.NextSibling != nil {
			return true
		}
	}
	return false
}

// Shell is what DetectShell measured in a document.
type Shell struct {
	Text       int    // runes of visible-looking body text (no script, style, noscript, template), capped
	Content    int    // media in the body: img, picture, video, audio, iframe, embed, object
	Controls   int    // form controls in the body (a search box alone is no content)
	Scripts    int    // script elements with a JavaScript type
	ScriptSize int    // bytes of inline JavaScript
	RootID     string // id (or tag) of a single-page application root, "" if none
	RootText   int    // runes of text inside that root
	NoscriptJS bool   // a <noscript> mentions JavaScript
	Wall       string // a "please enable JavaScript" or robot-check phrase in the body or a <noscript> ("" if none)
	WallInBody bool   // Wall was found in the body's own text (not only in a <noscript>)
	BodyHidden bool   // the body itself is hidden (DetectShellWith)
	Truncated  bool   // the walk hit its node bound
}

// spaRootIDs are the ids of common single-page application mount points.
var spaRootIDs = map[string]bool{
	"app": true, "root": true, "__next": true, "__nuxt": true, "___gatsby": true,
	"react-root": true, "app-root": true, "main-app": true, "svelte": true,
	"application": true, "react-app": true, "vue-app": true, "q-app": true, "ember-app": true,
	"mount": true, "appmount": true, "app-container": true, "root-container": true, "js-app": true,
}

// DetectShell measures doc (scripts blocked: <noscript> parsed as markup).
func DetectShell(doc *dom.Document) Shell { return DetectShellWith(doc, nil) }

// DetectShellWith is DetectShell skipping the body elements for which
// hidden reports true (the engine passes computed display: none once style
// sheets are in), so text a page keeps hidden for its scripts to reveal
// is not counted. hidden may be nil.
func DetectShellWith(doc *dom.Document, hidden func(*dom.Node) bool) Shell {
	var s Shell
	if doc == nil {
		return s
	}
	count := 0
	var root *dom.Node
	var sample strings.Builder // the start of the body text, for wallPhrase
	var walk func(n *dom.Node, inBody, inRoot bool, depth int)
	walk = func(n *dom.Node, inBody, inRoot bool, depth int) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			count++
			if count > shellMaxNodes || depth > 512 {
				s.Truncated = true
				return
			}
			switch c.Type {
			case dom.TextNode, dom.CDATASectionNode:
				if inBody {
					if sample.Len() < wallSample {
						sample.WriteString(c.Data[:min(len(c.Data), wallSample)])
						sample.WriteByte(' ')
					}
					k := countVisibleRunes(c.Data, shellTextCap-s.Text)
					s.Text += k
					if inRoot {
						s.RootText += k
					}
				}
				continue
			case dom.ElementNode:
			default:
				continue
			}
			if c.Namespace != dom.NamespaceHTML {
				continue // inline SVG and MathML: mostly icons, not counted
			}
			switch c.LocalName {
			case "script":
				if jsScriptType(c) {
					s.Scripts++
					if !c.HasAttribute("src") {
						s.ScriptSize += min(len(c.TextContent()), 1<<24)
					}
				}
				continue
			case "style", "template", "head", "title":
				if c.LocalName == "head" {
					walk(c, false, false, depth+1)
				}
				continue
			case "noscript":
				if !s.NoscriptJS || s.Wall == "" {
					t := noscriptText(c)
					if strings.Contains(t, "javascript") {
						s.NoscriptJS = true
					}
					if s.Wall == "" {
						s.Wall = wallPhrase(t)
					}
				}
				continue
			case "body":
				if hidden != nil && hidden(c) {
					s.BodyHidden = true // shown by a script (anti-flicker snippets)
				}
				walk(c, true, inRoot, depth+1)
				continue
			}
			if c.HasAttribute("hidden") || inBody && hidden != nil && hidden(c) {
				continue
			}
			switch c.LocalName {
			case "img", "video", "iframe", "embed", "object", "audio", "picture":
				if inBody {
					s.Content++
				}
				if c.LocalName != "picture" {
					continue
				}
			case "input", "select", "textarea", "button":
				if inBody {
					s.Controls++
				}
				continue
			}
			r := inRoot
			if root == nil && inBody && isSPARoot(c) {
				root = c
				s.RootID = rootName(c)
				r = true
			}
			walk(c, inBody, r, depth+1)
		}
	}
	walk(&doc.Node, false, false, 0)
	if w := wallPhrase(strings.ToLower(sample.String())); w != "" {
		s.Wall, s.WallInBody = w, true
	}
	return s
}

// Empty reports whether the measurements describe a page that shows
// (almost) nothing without its scripts.
func (s Shell) Empty() bool {
	if s.Scripts == 0 {
		return false
	}
	switch {
	case s.BodyHidden:
		return true
	case s.Wall != "" && s.WallInBody && s.Text < 3000:
		// "JavaScript is disabled", a robot check: the page says so
		return true
	case s.Wall != "" && s.Text < 1000 && s.Content <= 6:
		// the same in a <noscript> over a nearly empty page
		return true
	case s.Text < 150 && s.Content <= 2:
		// next to nothing but scripts
		return true
	case s.RootID != "" && s.RootText < 40 && s.Text < 1500 && s.Content <= 8:
		// an empty application root: the rest is a header or footer
		return true
	case s.NoscriptJS && s.Text < 600 && s.Content <= 6:
		return true
	}
	return false
}

func isSPARoot(n *dom.Node) bool {
	switch n.LocalName {
	case "app-root", "app":
		return true // Angular's default root component
	}
	if id, ok := n.GetAttribute("id"); ok && spaRootIDs[strings.ToLower(trimSpace(id))] {
		return true
	}
	return n.HasAttribute("ng-app") || n.HasAttribute("data-reactroot") || n.HasAttribute("data-v-app") || n.HasAttribute("ng-version")
}

func rootName(n *dom.Node) string {
	if id, ok := n.GetAttribute("id"); ok && id != "" {
		if len(id) > 64 {
			id = id[:64]
		}
		return "#" + id
	}
	return n.LocalName
}

// jsScriptType reports whether a script element's type is JavaScript (or
// a module): data blocks (application/json, ld+json, templates) are not
// counted.
func jsScriptType(n *dom.Node) bool {
	t, ok := n.GetAttribute("type")
	if !ok {
		if l, ok := n.GetAttribute("language"); ok && trimSpace(l) != "" {
			return strings.Contains(strings.ToLower(l), "javascript") || strings.EqualFold(trimSpace(l), "js")
		}
		return true
	}
	t = strings.ToLower(trimSpace(t))
	switch t {
	case "", "module", "text/javascript", "application/javascript", "application/ecmascript",
		"text/ecmascript", "text/jscript", "application/x-javascript", "text/x-javascript", "text/babel":
		return true
	}
	return false
}

// noscriptText returns the start of a <noscript> element's text, lower
// case.
func noscriptText(n *dom.Node) string {
	var b strings.Builder
	count := 0
	n.Descendants(func(x *dom.Node) bool {
		count++
		if count > noscriptNodes || b.Len() >= noscriptScan {
			return false
		}
		if x.IsText() {
			b.WriteString(x.Data[:min(len(x.Data), noscriptScan)])
			b.WriteByte(' ')
		}
		return true
	})
	t := b.String()
	if len(t) > noscriptScan {
		t = t[:noscriptScan]
	}
	return strings.ToLower(t)
}

// wallSample is how much of the body text wallPhrase looks at.
const wallSample = 8 << 10

// wallPhrases are lower-case phrases of pages that refuse to work without
// scripts: "enable JavaScript" walls (in the languages of the browser's
// users) and robot checks that need a script to pass.
var wallPhrases = []string{
	"enable javascript", "enable js", "javascript is disabled", "javascript is not available",
	"javascript is required", "javascript required", "requires javascript", "require javascript",
	"javascript must be enabled", "javascript needs to be enabled", "turn on javascript", "activate javascript",
	"javascript to continue", "javascript to run this app", "browser does not support javascript",
	"activez javascript", "activer javascript", "activer le javascript", "javascript est désactivé", "javascript est desactive",
	"javascript aktivieren", "javascript ist deaktiviert", "javascript einschalten",
	"habilita javascript", "habilitar javascript", "activa javascript", "activar javascript",
	"attiva javascript", "abilita javascript", "javascript inschakelen", "ative o javascript", "włącz javascript",
	"verify you are human", "verify you're human", "verify you are not a robot", "verify you're not a robot",
	"checking your browser", "checking if the site connection is secure", "are you a robot", "i'm not a robot",
	"unusual traffic", "press and hold", "press & hold", "just a moment...", "access to this page has been denied",
}

// wallPhrase returns the first of wallPhrases found in t (lower case;
// curly apostrophes count as straight ones), "" if none.
func wallPhrase(t string) string {
	t = strings.ReplaceAll(t, "\u2019", "'")
	t = strings.Join(strings.Fields(t), " ")
	for _, p := range wallPhrases {
		if strings.Contains(t, p) {
			return p
		}
	}
	return ""
}

// countVisibleRunes counts the non-whitespace runes of s, at most max.
func countVisibleRunes(s string, max int) int {
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		switch r {
		case ' ', '\t', '\n', '\r', '\f', 0xa0, 0x200b:
			continue
		}
		n++
	}
	return n
}
