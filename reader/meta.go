package reader

import (
	"encoding/json"
	stdhtml "html"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/dom"
)

// metadata is what the page says about itself (JSON-LD, Open Graph,
// Dublin Core, Twitter cards, plain meta tags).
type metadata struct {
	title, byline, date, siteName, excerpt, image, lang, dir string
	jsonLDArticle                                            bool // JSON-LD names an article type
	ldName, ldHeadline                                       string
	recipeIngredients                                        []string
}

const (
	maxJSONLDBytes   = 1 << 20
	maxJSONLDScripts = 16
	maxMetaTags      = 2000
)

var jsonLDArticleTypes = regexp.MustCompile(`^(Article|AdvertiserContentArticle|NewsArticle|AnalysisNewsArticle|AskPublicNewsArticle|BackgroundNewsArticle|OpinionNewsArticle|ReportageNewsArticle|ReviewNewsArticle|Report|SatiricalArticle|ScholarlyArticle|MedicalScholarlyArticle|SocialMediaPosting|BlogPosting|LiveBlogPosting|DiscussionForumPosting|TechArticle|APIReference|Recipe|HowTo|QAPage)$`)

// readMetadata collects metadata from doc's meta tags and JSON-LD.
func readMetadata(doc *dom.Document) metadata {
	var m metadata
	values := map[string]string{}
	var ld []string
	seen := 0
	if root := doc.DocumentElement(); root != nil {
		m.lang = strings.TrimSpace(root.GetAttr("lang"))
		m.dir = strings.ToLower(strings.TrimSpace(root.GetAttr("dir")))
	}
	// iterative walk over the whole document (meta tags may sit in the
	// body), bounded
	n := &doc.Node
	steps := 0
	for n != nil && steps < 400000 {
		steps++
		skip := false
		if n.Type == dom.ElementNode && n.Namespace == dom.NamespaceHTML {
			switch n.LocalName {
			case "meta":
				if seen < maxMetaTags {
					seen++
					content := n.GetAttr("content")
					if content != "" {
						for _, k := range []string{n.GetAttr("property"), n.GetAttr("name"), n.GetAttr("itemprop")} {
							for _, f := range strings.Fields(strings.ToLower(k)) {
								if _, dup := values[f]; !dup && len(content) < 8192 {
									values[f] = content
								}
							}
						}
					}
				}
				skip = true
			case "title":
				skip = true
			case "script":
				if len(ld) < maxJSONLDScripts && strings.EqualFold(strings.TrimSpace(n.GetAttr("type")), "application/ld+json") {
					if t := domText(n, maxJSONLDBytes+1); len(t) <= maxJSONLDBytes {
						ld = append(ld, t)
					}
				}
				skip = true
			case "style", "svg", "template":
				skip = true
			}
		}
		n = nextDOM(n, &doc.Node, skip)
	}
	for _, src := range ld {
		readJSONLD(src, &m)
	}
	m.title = jsonLDTitle(m.ldName, m.ldHeadline, docTitle(doc))
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := cleanSpace(values[k]); v != "" {
				return v
			}
		}
		return ""
	}
	if m.title == "" {
		m.title = pick("dc:title", "dcterm:title", "og:title", "weibo:article:title", "weibo:webpage:title", "twitter:title", "parsely-title")
	}
	if m.byline == "" {
		m.byline = pick("dc:creator", "dcterm:creator", "author", "parsely-author", "article:author", "sailthru.author", "byl")
		if strings.HasPrefix(m.byline, "http://") || strings.HasPrefix(m.byline, "https://") {
			m.byline = "" // article:author is often a profile URL
		}
	}
	if m.date == "" {
		m.date = pick("article:published_time", "datepublished", "date", "dc.date", "dc.date.issued", "dcterms.created", "parsely-pub-date", "sailthru.date", "og:article:published_time", "pubdate", "publish-date", "article.published")
	}
	if m.excerpt == "" {
		m.excerpt = pick("dc:description", "dcterm:description", "og:description", "weibo:article:description", "weibo:webpage:description", "description", "twitter:description")
	}
	if m.siteName == "" {
		m.siteName = pick("og:site_name", "application-name")
	}
	if m.image == "" {
		m.image = pick("og:image:secure_url", "og:image:url", "og:image", "twitter:image", "twitter:image:src", "thumbnailurl")
	}
	m.title = clip(unescape(m.title), 400)
	m.byline = clip(unescape(m.byline), 200)
	m.excerpt = clip(unescape(m.excerpt), 600)
	m.siteName = clip(unescape(m.siteName), 120)
	m.image = unescape(m.image)
	return m
}

// unescape decodes the character references some sites double-escape
// in meta content and JSON-LD ("Codice della strada&#44; ecco").
func unescape(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	return cleanSpace(stdhtml.UnescapeString(s))
}

// jsonLDTitle picks between JSON-LD name and headline as Readability
// does: name, unless only the headline resembles the document title
// (Wikipedia's headline is a description, its name the title).
func jsonLDTitle(name, headline, title string) string {
	if name == "" || headline == "" || name == headline {
		if name != "" {
			return name
		}
		return headline
	}
	if textSimilarity(title, headline) > 0.75 && textSimilarity(title, name) <= 0.75 {
		return headline
	}
	return name
}

// docTitle returns the document's own <title>.
func docTitle(doc *dom.Document) string {
	h := doc.Head()
	if h == nil {
		return ""
	}
	for c := h.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("title") {
			return cleanSpace(domText(c, 4096))
		}
	}
	return ""
}

// nextDOM returns the node after n in document order within root.
func nextDOM(n, root *dom.Node, skip bool) *dom.Node {
	if !skip && n.FirstChild != nil {
		return n.FirstChild
	}
	for x := n; x != nil && x != root; x = x.Parent {
		if x.NextSibling != nil {
			return x.NextSibling
		}
	}
	return nil
}

// readJSONLD fills m from a JSON-LD script describing an article.
func readJSONLD(src string, m *metadata) {
	src = strings.TrimSpace(src)
	// CDATA wrappers some CMSes add
	src = strings.TrimPrefix(src, "<![CDATA[")
	src = strings.TrimSuffix(src, "]]>")
	var v any
	if err := json.Unmarshal([]byte(src), &v); err != nil {
		return
	}
	// find the first object with an article type (top level, an array,
	// or @graph), breadth-first and bounded
	queue := []any{v}
	for steps := 0; len(queue) > 0 && steps < 500; steps++ {
		x := queue[0]
		queue = queue[1:]
		switch t := x.(type) {
		case []any:
			queue = append(queue, t...)
		case map[string]any:
			if isArticleType(t["@type"]) {
				fillFromJSONLD(t, m)
				return
			}
			if g, ok := t["@graph"]; ok {
				queue = append(queue, g)
			}
			if me, ok := t["mainEntity"]; ok {
				queue = append(queue, me)
			}
		}
	}
}

func isArticleType(t any) bool {
	switch v := t.(type) {
	case string:
		return jsonLDArticleTypes.MatchString(v)
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && jsonLDArticleTypes.MatchString(s) {
				return true
			}
		}
	}
	return false
}

func isRecipeType(t any) bool {
	switch v := t.(type) {
	case string:
		return v == "Recipe"
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && s == "Recipe" {
				return true
			}
		}
	}
	return false
}

const maxRecipeIngredients = 200

func parseRecipeIngredients(v any) []string {
	var out []string
	add := func(s string) {
		s = clip(cleanSpace(unescape(s)), 500)
		if s != "" && len(out) < maxRecipeIngredients {
			out = append(out, s)
		}
	}
	switch t := v.(type) {
	case string:
		add(t)
	case []any:
		for _, x := range t {
			if len(out) >= maxRecipeIngredients {
				break
			}
			if s, ok := x.(string); ok {
				add(s)
			}
		}
	}
	return out
}

func fillFromJSONLD(o map[string]any, m *metadata) {
	m.jsonLDArticle = true
	str := func(v any) string {
		switch t := v.(type) {
		case string:
			return cleanSpace(t)
		case []any:
			if len(t) > 0 {
				if s, ok := t[0].(string); ok {
					return cleanSpace(s)
				}
			}
		}
		return ""
	}
	name := func(v any) string {
		switch t := v.(type) {
		case string:
			return cleanSpace(t)
		case map[string]any:
			return str(t["name"])
		case []any:
			var names []string
			for _, x := range t {
				if len(names) >= 6 {
					break
				}
				var s string
				switch y := x.(type) {
				case string:
					s = cleanSpace(y)
				case map[string]any:
					s = str(y["name"])
				}
				if s != "" {
					names = append(names, s)
				}
			}
			return strings.Join(names, ", ")
		}
		return ""
	}
	m.ldName, m.ldHeadline = str(o["name"]), str(o["headline"])
	if a := name(o["author"]); a != "" && !strings.HasPrefix(a, "http") {
		m.byline = a
	}
	if d := str(o["datePublished"]); d != "" {
		m.date = d
	} else if d := str(o["dateCreated"]); d != "" {
		m.date = d
	}
	if d := str(o["description"]); d != "" {
		m.excerpt = d
	}
	if p, ok := o["publisher"].(map[string]any); ok {
		m.siteName = str(p["name"])
	}
	if isRecipeType(o["@type"]) && len(m.recipeIngredients) == 0 {
		m.recipeIngredients = parseRecipeIngredients(o["recipeIngredient"])
	}
	switch im := o["image"].(type) {
	case string:
		m.image = im
	case map[string]any:
		m.image = str(im["url"])
	case []any:
		if len(im) > 0 {
			switch f := im[0].(type) {
			case string:
				m.image = f
			case map[string]any:
				m.image = str(f["url"])
			}
		}
	}
}

// cleanSpace collapses white space and trims.
func cleanSpace(s string) string {
	if s == "" {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}

// clip cuts s to at most n runes (adding "…").
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n])) + "…"
}

var titleSeps = regexp.MustCompile(` [\|\-–—\\/>»] `)
var titleSepsHier = regexp.MustCompile(` [\\/>»] `)

// articleTitle derives the article title from the document title, as
// Readability does: a site name after (or before) a separator goes, a
// "Site: Title" prefix goes unless a heading repeats the whole title.
func articleTitle(orig string, headings []string, h1s []string) string {
	orig = cleanSpace(orig)
	cur := orig
	hier := false
	if titleSeps.MatchString(cur) {
		hier = titleSepsHier.MatchString(cur)
		locs := titleSeps.FindAllStringIndex(orig, -1)
		last := locs[len(locs)-1]
		cur = orig[:last[0]]
		if wordCount(cur) < 3 {
			first := locs[0]
			cur = orig[first[1]:]
		}
	} else if strings.Contains(cur, ": ") {
		match := false
		for _, h := range headings {
			if h == cur {
				match = true
				break
			}
		}
		if !match {
			cur = strings.TrimSpace(orig[strings.LastIndex(orig, ":")+1:])
			if wordCount(cur) < 3 {
				cur = strings.TrimSpace(orig[strings.Index(orig, ":")+1:])
			} else if wordCount(orig[:strings.Index(orig, ":")]) > 5 {
				cur = orig
			}
		}
	} else if (utf8.RuneCountInString(cur) > 150 || utf8.RuneCountInString(cur) < 15) && len(h1s) == 1 {
		cur = h1s[0]
	}
	cur = cleanSpace(cur)
	wc := wordCount(cur)
	if wc <= 4 && (!hier || wc != wordCount(titleSepsAll.ReplaceAllString(orig, ""))-1) {
		cur = orig
	}
	return cur
}

var titleSepsAll = regexp.MustCompile(`[\|\-–—\\/>»]+`)

// wordCount counts words; a run of CJK characters counts each one.
func wordCount(s string) int {
	n := 0
	in := false
	for _, r := range s {
		switch {
		case isCJK(r):
			n++
			in = false
		case unicode.IsSpace(r):
			in = false
		default:
			if !in {
				n++
			}
			in = true
		}
	}
	return n
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Thai, r)
}

// formatDate renders a machine date as "2 January 2006"; other text is
// returned cleaned (bounded).
func formatDate(s string) (display, machine string) {
	s = cleanSpace(s)
	if s == "" {
		return "", ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02", time.RFC1123Z, time.RFC1123, "20060102"} {
		if t, err := time.Parse(layout, s); err == nil && t.Year() > 1900 && t.Year() < 3000 {
			return t.Format("2 January 2006"), t.Format("2006-01-02")
		}
	}
	return clip(s, 60), ""
}
