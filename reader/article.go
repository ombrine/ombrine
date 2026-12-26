package reader

import (
	"errors"
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/dom"
)

// Options configures Extract.
type Options struct {
	// URL is the document's base URL; links and images are resolved
	// against it (nil: they must already be absolute).
	URL *url.URL
	// Hidden, when set, reports elements that are not rendered (the
	// engine passes computed display: none); the hidden, aria-hidden
	// and inline display:none checks apply regardless.
	Hidden func(*dom.Node) bool
	// Fixed, when set, reports elements with computed position: fixed
	// or sticky (overlays named by utility classes or stylesheets).
	Fixed func(*dom.Node) bool
	// Blockified, when set, reports inline elements laid out as blocks
	// (e.g. flex or grid items) so adjacent siblings get separated.
	Blockified func(*dom.Node) bool
	Limits     Limits
}

// Article is an extracted article. Content is a sanitized, freshly
// built DOM (a <div> in its own Document) holding only allowlisted
// elements and attributes.
type Article struct {
	Title     string
	Byline    string
	SiteName  string
	Excerpt   string
	Date      string // for display ("2 January 2006", or the page's text)
	DateISO   string // machine date (2006-01-02) when Date parsed
	LeadImage string // absolute http(s) URL, only when Content has no image near its start
	Lang, Dir string
	URL       string // the page URL (without credentials)

	Content *dom.Node
	Doc     *dom.Document

	Words     int // words (each CJK character counts as one)
	Minutes   int // estimated reading time
	Truncated bool
}

// ErrNoArticle is returned when no article text was found.
var ErrNoArticle = errors.New("reader: no article found")

// minArticleChars is the least text an extracted article must have.
const minArticleChars = 200

// Extract finds the article in doc. doc is only read.
func Extract(doc *dom.Document, o Options) (a *Article, err error) {
	defer func() {
		if r := recover(); r != nil { // never take the browser down
			a, err = nil, errors.New("reader: internal error")
		}
	}()
	if doc == nil {
		return nil, ErrNoArticle
	}
	body := doc.Body()
	if body == nil {
		return nil, ErrNoArticle
	}
	lim := o.Limits.withDefaults()
	meta := readMetadata(doc)
	// the title: metadata, else from <title> and the page's headings
	title := meta.title
	if title == "" {
		var heads, h1s []string
		n := 0
		for x := body.FirstChild; x != nil && n < 50000; x = nextDOM(x, body, false) {
			n++
			if x.Type == dom.ElementNode && (x.IsHTMLElement("h1") || x.IsHTMLElement("h2")) && len(heads) < 64 {
				t := cleanSpace(domText(x, 2000))
				heads = append(heads, t)
				if x.LocalName == "h1" {
					h1s = append(h1s, t)
				}
			}
		}
		title = articleTitle(docTitle(doc), heads, h1s)
	}

	e := &ex{maxSteps: lim.MaxSteps, title: title, noByline: meta.byline != ""}
	flags := flagStripUnlikelys | flagWeightClasses | flagCleanConditionally
	type attempt struct {
		art *node
		n   int
	}
	var best attempt
	truncated := false
	for {
		c := &copier{lim: lim, hidden: o.Hidden, fixed: o.Fixed, blockified: o.Blockified}
		tree := c.copyTree(body)
		truncated = truncated || c.full
		e.flags = flags
		e.byline = ""
		art, n := e.grab(tree)
		if e.over {
			return nil, ErrTooComplex
		}
		if art != nil && n > best.n {
			best = attempt{art, n}
		}
		if n >= charThreshold {
			break
		}
		switch {
		case flags&flagStripUnlikelys != 0:
			flags &^= flagStripUnlikelys
		case flags&flagWeightClasses != 0:
			flags &^= flagWeightClasses
		case flags&flagCleanConditionally != 0:
			flags &^= flagCleanConditionally
		default:
			flags = -1
		}
		if flags == -1 {
			break
		}
	}
	if best.art == nil || best.n < minArticleChars {
		return nil, ErrNoArticle
	}
	bld := newBuilder(o.URL)
	content := bld.build(best.art)
	if len(meta.recipeIngredients) >= 2 {
		maybeAppendRecipeIngredients(bld, content, meta.recipeIngredients)
	}
	a = &Article{
		Title: title, SiteName: meta.siteName, Lang: meta.lang, Dir: meta.dir,
		Content: content, Doc: bld.doc, Truncated: truncated || bld.nodes >= bld.max,
	}
	if a.Dir != "rtl" && a.Dir != "ltr" {
		a.Dir = ""
	}
	if !isLangTag(a.Lang) || len(a.Lang) > 35 {
		a.Lang = ""
	}
	a.Byline = meta.byline
	if a.Byline == "" {
		a.Byline = e.byline
	}
	a.Byline = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(a.Byline, "By "), "by "))
	a.Date, a.DateISO = formatDate(meta.date)
	if o.URL != nil {
		u := *o.URL
		u.User = nil
		a.URL = u.String()
	}
	text := textOf(content, 4<<20)
	a.Excerpt = meta.excerpt
	if a.Excerpt == "" {
		if p := firstParagraph(content); p != "" {
			a.Excerpt = clip(p, 300)
		}
	}
	a.Words = wordCount(text)
	a.Minutes = readingMinutes(text)
	if meta.image != "" && !imageNearStart(content) {
		a.LeadImage = bld.imageURL(meta.image)
		if isDataURL(a.LeadImage) {
			a.LeadImage = ""
		}
	}
	return a, nil
}

// readingMinutes estimates the reading time: 230 words a minute, 500
// characters a minute for CJK text.
func readingMinutes(s string) int {
	words, cjk := 0, 0
	in := false
	for _, r := range s {
		switch {
		case isCJK(r):
			cjk++
			in = false
		case unicode.IsSpace(r):
			in = false
		default:
			if !in {
				words++
			}
			in = true
		}
	}
	m := float64(words)/230 + float64(cjk)/500
	return max(1, int(math.Round(m)))
}

// imageNearStart reports an image among the first blocks of content.
func imageNearStart(content *dom.Node) bool {
	text := 0
	k := 0
	for n := content.FirstChild; n != nil && k < 2000; n = nextDOM(n, content, false) {
		k++
		if n.IsHTMLElement("img") {
			return true
		}
		if n.Type == dom.TextNode {
			text += len(strings.TrimSpace(n.Data))
			if text > 1500 {
				return false
			}
		}
	}
	return false
}

func firstParagraph(content *dom.Node) string {
	k := 0
	for n := content.FirstChild; n != nil && k < 5000; n = nextDOM(n, content, false) {
		k++
		if n.IsHTMLElement("p") {
			if t := cleanSpace(domText(n, 4000)); utf8.RuneCountInString(t) > 40 {
				return t
			}
		}
	}
	return ""
}

// maybeAppendRecipeIngredients adds an Ingredients section from JSON-LD
// Recipe.recipeIngredient when the extracted article text misses most of
// the ingredients (e.g. ingredient lists built by script or in a tab).
func maybeAppendRecipeIngredients(bld *builder, content *dom.Node, ingredients []string) {
	existing := strings.ToLower(textOf(content, 1<<20))
	missing := 0
	for _, ing := range ingredients {
		if !ingredientPresent(existing, ing) {
			missing++
		}
	}
	if missing*2 <= len(ingredients) {
		return
	}
	h2 := bld.doc.CreateElement("h2")
	bld.append(h2, bld.doc.CreateTextNode("Ingredients"))
	bld.append(content, h2)
	ul := bld.doc.CreateElement("ul")
	for _, ing := range ingredients {
		if bld.nodes >= bld.max {
			break
		}
		li := bld.doc.CreateElement("li")
		bld.append(li, bld.doc.CreateTextNode(ing))
		bld.append(ul, li)
	}
	bld.append(content, ul)
}

func ingredientPresent(existing, ing string) bool {
	low := strings.ToLower(ing)
	if strings.Contains(existing, low) {
		return true
	}
	words, matched := 0, 0
	for _, f := range strings.FieldsFunc(low, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if utf8.RuneCountInString(f) < 3 {
			continue
		}
		words++
		if strings.Contains(existing, f) {
			matched++
		}
	}
	return words > 0 && matched*2 >= words
}

// hasElementChild reports whether n has an element child.
func hasElementChild(n *dom.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == dom.ElementNode {
			return true
		}
	}
	return false
}

// Probe reports whether doc probably holds an article (Readability's
// isProbablyReaderable): enough long paragraphs outside page furniture.
// It reads at most a bounded number of nodes and is cheap enough to run
// on every page load.
func Probe(doc *dom.Document, hidden func(*dom.Node) bool) bool {
	if doc == nil {
		return false
	}
	body := doc.Body()
	if body == nil {
		return false
	}
	score := 0.0
	visits := 0
	for n := body.FirstChild; n != nil && visits < 200000; {
		visits++
		if n.Type != dom.ElementNode {
			n = nextDOM(n, body, true)
			continue
		}
		if n.Namespace != dom.NamespaceHTML {
			n = nextDOM(n, body, true)
			continue
		}
		switch n.LocalName {
		case "script", "style", "template", "svg", "nav", "footer", "aside", "form", "select", "textarea":
			n = nextDOM(n, body, true)
			continue
		case "noscript":
			// parsed as markup only when scripting was off, and then
			// shown (Discourse serves its posts this way)
			if !hasElementChild(n) {
				n = nextDOM(n, body, true)
				continue
			}
		}
		if n.HasAttribute("hidden") || (hidden != nil && hidden(n)) {
			n = nextDOM(n, body, true)
			continue
		}
		if (boilerplateRoles[strings.ToLower(strings.TrimSpace(n.GetAttr("role")))] || strings.EqualFold(strings.TrimSpace(n.GetAttr("aria-modal")), "true")) &&
			!holdsArticle(n, &visits) {
			// dialogs: consent and cookie banners, sign-up prompts
			n = nextDOM(n, body, true)
			continue
		}
		match := n.GetAttr("class") + " " + n.GetAttr("id")
		if len(match) < 2048 {
			if (reUnlikelyExtra.MatchString(match) || boilerplateName(match)) && !holdsArticle(n, &visits) {
				// consent banners, newsletter boxes: never the article
				n = nextDOM(n, body, true)
				continue
			}
			if reUnlikely.MatchString(match) && !reMaybe.MatchString(match) {
				// like Readability, an unlikely class only disqualifies
				// the element itself ("ContainerWithSidebarWrapper"
				// around a whole BBC article)
				n = nextDOM(n, body, false)
				continue
			}
		}
		isPara := n.LocalName == "p" || n.LocalName == "pre" || n.LocalName == "article"
		brBox := false
		switch n.LocalName {
		case "div", "td", "font", "section", "center", "blockquote", "span":
			brBox = true
		}
		if !isPara && brBox {
			// text blocks split by <br> (div > br; old table-and-font
			// layouts put essays in td > font > br)
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.IsHTMLElement("br") {
					isPara = true
					break
				}
			}
		}
		if isPara && !(n.LocalName == "p" && n.Parent != nil && n.Parent.IsHTMLElement("li")) {
			l, v := domTextLen(n, 1<<14)
			visits += v
			if l >= 140 {
				score += math.Sqrt(float64(l - 140))
				if score > 20 {
					return true
				}
			}
			if !brBox {
				n = nextDOM(n, body, true)
				continue
			}
		}
		n = nextDOM(n, body, false)
	}
	return false
}

// holdsArticle reports whether n is or holds a <main>, an <article> or
// a role=main element (a page wrapper named after a banner's state):
// looking at a bounded number of nodes (counted in visits), and true
// when it cannot tell.
func holdsArticle(n *dom.Node, visits *int) bool {
	k := 0
	for x := n; x != nil; x = nextDOM(x, n, false) {
		*visits++
		if k++; k > 5000 {
			return true
		}
		if x.Type == dom.ElementNode && (x.IsHTMLElement("main") || x.IsHTMLElement("article") || x.GetAttr("role") == "main") {
			return true
		}
	}
	return false
}

// domTextLen counts the non-space-trimmed text runes under n, up to
// limit, and the nodes it visited.
func domTextLen(n *dom.Node, limit int) (l, visits int) {
	for x := n.FirstChild; x != nil && l < limit && visits < 100000; x = nextDOM(x, n, false) {
		visits++
		if x.Type == dom.TextNode {
			l += utf8.RuneCountInString(x.Data)
		}
	}
	// leading and trailing white space do not count
	if l > 0 && l < limit {
		t := domText(n, limit*4)
		l = utf8.RuneCountInString(strings.TrimSpace(t))
	}
	return l, visits
}

// domText returns the text under n, at most max bytes.
func domText(n *dom.Node, max int) string {
	var b strings.Builder
	k := 0
	for x := n.FirstChild; x != nil && b.Len() < max && k < 100000; x = nextDOM(x, n, false) {
		k++
		if x.Type == dom.TextNode {
			b.WriteString(x.Data)
		}
	}
	return cutUTF8(b.String(), max)
}
