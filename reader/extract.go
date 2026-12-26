// Derived from Mozilla Readability (Apache-2.0), adapted for Ombrine; see THIRD_PARTY_NOTICES.md.

package reader

import (
	"errors"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The scoring follows Mozilla Readability (Apache-2.0): paragraphs score
// their ancestors by length and commas, class and id names weigh in,
// link density discounts, the best candidate gathers its siblings, and
// the result is cleaned conditionally. Up to four attempts relax the
// filters when too little text survives.

var (
	reUnlikely = regexp.MustCompile(`(?i)-ad-|ai2html|banner|breadcrumbs|combx|comment|community|cover-wrap|disqus|extra|footer|gdpr|header|legends|menu|related|remark|replies|rss|shoutbox|sidebar|skyscraper|social|sponsor|supplemental|ad-break|agegate|pagination|pager|popup|yom-remote`)
	// extra page furniture names (reader-specific, beyond Readability)
	reUnlikelyExtra = regexp.MustCompile(`(?i)newsletter|cookie|consent|subscribe|signup|sign-up|paywall|outbrain|taboola|recirc|trending|most-?popular|navbox|mw-editsection|noprint|catlinks|mw-jump|printfooter|share-?bar|sharing|toolbar|skip-?link|backlink`)
	reMaybe         = regexp.MustCompile(`(?i)and|article|body|column|content|main|mathjax|shadow`)
	rePositive      = regexp.MustCompile(`(?i)article|body|content|entry|hentry|h-entry|main|page|pagination|post|text|blog|story`)
	reNegative      = regexp.MustCompile(`(?i)-ad-|hidden|^hid$| hid$| hid |^hid |banner|combx|comment|com-|contact|footer|gdpr|masthead|media|meta|outbrain|promo|related|scroll|share|shoutbox|sidebar|skyscraper|sponsor|shopping|tags|widget`)
	reLogoAlt       = regexp.MustCompile(`(?i)\blogos?\b|sponsor|partner`)
	reByline        = regexp.MustCompile(`(?i)byline|author|dateline|writtenby|p-author`)
	reVideoHosts    = regexp.MustCompile(`^((dailymotion|youtube|youtube-nocookie|player\.vimeo|v\.qq)\.com|(archive|upload\.wikimedia)\.org|player\.twitch\.tv)$`)
	reShare         = regexp.MustCompile(`(?i)(\b|_)(share|sharedaddy)(\b|_)`)
	reAdWords       = regexp.MustCompile(`(?i)^(ad(vertising|vertisement)?|pub(licité)?|werb(ung)?|广告|Реклама|Anuncio)$`)
	reLoadingWords  = regexp.MustCompile(`(?i)^((loading|正在加载|Загрузка|chargement|cargando)(…|\.\.\.)?)$`)
	reSentenceEnd   = regexp.MustCompile(`[.!?。！？]( |$)`)
)

var unlikelyRoles = map[string]bool{"menu": true, "menubar": true, "complementary": true, "navigation": true, "alert": true, "alertdialog": true, "dialog": true}

var divToPElems = map[string]bool{"blockquote": true, "dl": true, "div": true, "img": true, "ol": true, "p": true, "pre": true, "table": true, "ul": true,
	// beyond Readability: block content a <p> must not swallow
	"figure": true, "section": true, "article": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"header": true, "footer": true, "aside": true, "nav": true, "hr": true, "details": true, "address": true, "fieldset": true,
	"form": true, "main": true, "picture": true, "video": true, "iframe": true}

var phrasingElems = map[string]bool{"abbr": true, "audio": true, "b": true, "bdo": true, "br": true, "button": true, "cite": true, "code": true,
	"data": true, "datalist": true, "dfn": true, "em": true, "embed": true, "i": true, "img": true, "input": true, "kbd": true, "label": true,
	"mark": true, "math": true, "meter": true, "noscript": true, "object": true, "output": true, "progress": true, "q": true, "ruby": true,
	"samp": true, "script": true, "select": true, "small": true, "span": true, "strong": true, "sub": true, "sup": true, "textarea": true,
	"time": true, "var": true, "wbr": true, "u": true, "s": true, "font": true, "bdi": true, "big": true, "tt": true, "strike": true}

// boilerplateWords name page furniture that is never the article,
// whatever the attempt: consent and cookie banners, fundraising
// appeals, newsletter and paywall boxes, modal dialogs, recommendation
// rails. (strings.Contains is much cheaper than a regexp alternation
// over every element's class and id.)
var boilerplateWords = []string{"cookie", "consent", "gdpr", "onetrust", "didomi", "donate", "donation", "fundrais",
	"newsletter", "paywall", "modal", "recommendation", "recommended", "you-may-also", "youmayalso", "you_may_also",
	"also-like", "alsolike", "also_like"}

// boilerplateName reports a class/id string naming page furniture.
func boilerplateName(s string) bool {
	if len(s) < 4 {
		return false
	}
	s = strings.ToLower(s)
	for _, w := range boilerplateWords {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// boilerplateRoles are dialogs and banners: never the article.
var boilerplateRoles = map[string]bool{"dialog": true, "alertdialog": true}

var scoreTags = map[string]bool{"section": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "p": true, "td": true, "pre": true}

const (
	flagStripUnlikelys = 1 << iota
	flagWeightClasses
	flagCleanConditionally
	charThreshold  = 500
	nTopCandidates = 5
)

// ErrTooComplex is returned when an extraction exceeds its step budget.
var ErrTooComplex = errors.New("reader: page too complex")

// ex holds the state of one extraction attempt.
type ex struct {
	flags    int
	steps    int
	maxSteps int
	over     bool
	title    string
	byline   string // found in the content (checkByline)
	date     string // a <time datetime> in the byline area
	noByline bool   // metadata already gave a byline
}

// step charges n node visits; false once the budget is spent.
func (e *ex) step() bool {
	e.steps++
	if e.steps > e.maxSteps {
		e.over = true
	}
	return !e.over
}

// ---------------------------------------------------------------------------
// Text measures

// textLen is the length in runes of n's text with white space runs
// collapsed (Readability's getInnerText(n).length, approximately).
func (e *ex) textLen(n *node) int {
	if n.isText() {
		return collapsedLen(n.text)
	}
	t := 0
	for x := n.first; x != nil; x = x.following(n, false) {
		if !e.step() {
			break
		}
		if x.isText() {
			t += collapsedLen(x.text)
		}
	}
	return t
}

func collapsedLen(s string) int {
	n := 0
	sp := true // leading space dropped
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !sp {
				n++
				sp = true
			}
			continue
		}
		sp = false
		n++
	}
	return n
}

// innerText returns n's text, white space collapsed and trimmed, at most
// max bytes.
func (e *ex) innerText(n *node, max int) string {
	if n.isText() {
		return cleanSpace(cutUTF8(n.text, max))
	}
	var b strings.Builder
	for x := n.first; x != nil && b.Len() < max; x = x.following(n, false) {
		if !e.step() {
			break
		}
		if x.isText() {
			b.WriteString(x.text)
		} else if x.tag == "br" || divToPElems[x.tag] || x.tag == "li" || x.tag == "td" || x.tag == "th" {
			b.WriteByte(' ')
		}
	}
	return cleanSpace(cutUTF8(b.String(), max))
}

func countCommas(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ',', '\u060C', '\uFE50', '\uFE10', '\uFE11', '\u2E41', '\u2E34', '\u2E32', '\uFF0C', '\u3001':
			n++
		}
	}
	return n
}

// linkDensity is the share of n's text inside links (in-page links
// count 0.3).
func (e *ex) linkDensity(n *node) float64 {
	tl := e.textLen(n)
	if tl == 0 {
		return 0
	}
	ll := 0.0
	for x := n.first; x != nil; {
		if !e.step() {
			break
		}
		if x.tag == "a" {
			c := 1.0
			l := e.textLen(x)
			if h := x.get("href"); len(h) > 1 && h[0] == '#' {
				c = 0.3
			} else if e.lineLink(x, l) {
				c = 0 // a line of the text itself
			}
			ll += float64(l) * c
			x = x.following(n, true)
			continue
		}
		x = x.following(n, false)
	}
	return ll / float64(tl)
}

// hasSameClassSibling reports an element near n with n's class.
func hasSameClassSibling(n *node) bool {
	if n.class == "" {
		return false
	}
	k := 0
	for s := n.prev; s != nil && k < 8; s = s.prev {
		if !s.isText() {
			if s.class == n.class {
				return true
			}
			k++
		}
	}
	k = 0
	for s := n.next; s != nil && k < 8; s = s.next {
		if !s.isText() {
			if s.class == n.class {
				return true
			}
			k++
		}
	}
	return false
}

// verseScore scores line-broken text (lyrics, poems: short lines
// separated by <br>) line by line, as if each line were a paragraph;
// 0 when el is not verse (fewer than four lines, or long lines).
func (e *ex) verseScore(el *node) float64 {
	lines, total := 0, 0
	score := 0.0
	cur, commas := 0, 0
	end := func() {
		if cur > 0 {
			lines++
			total += cur
			if cur >= 10 {
				score += 1 + float64(commas)
			}
		}
		cur, commas = 0, 0
	}
	for x := el.first; x != nil; x = x.following(el, false) {
		if !e.step() {
			return 0
		}
		switch {
		case x.isText():
			n := collapsedLen(x.text)
			cur += n
			if n > 0 {
				commas += countCommas(x.text)
			}
		case x.tag == "br" || divToPElems[x.tag] || x.tag == "li":
			end()
		}
	}
	end()
	if lines < 4 || total > lines*60 {
		return 0
	}
	return score
}

// lineLink reports a link that makes up whole lines of line-broken
// text: annotated lyrics and poems link line after line, which is
// content, not navigation. The link holds a <br>, or a <br> ends it on
// one side and a <br> or a block edge on the other; its text is long
// enough to be a line rather than a menu entry.
func (e *ex) lineLink(a *node, l int) bool {
	if l < 8 {
		return false
	}
	if l < 20 {
		r := e.edgeRune(a, false)
		if !isCJK(r) {
			return false
		}
	}
	pe, pbr := e.lineEdge(a, true)
	ne, nbr := e.lineEdge(a, false)
	if pe && ne && (pbr || nbr) {
		return true
	}
	return e.hasDesc(a, func(x *node) bool { return x.tag == "br" })
}

// textAtLeast reports whether n has at least k non-space runes of text
// (it stops reading there).
func (e *ex) textAtLeast(n *node, k int) bool {
	c := 0
	for x := n.first; x != nil; x = x.following(n, false) {
		if !e.step() {
			return false
		}
		if x.isText() {
			for _, r := range x.text {
				if !unicode.IsSpace(r) {
					if c++; c >= k {
						return true
					}
				}
			}
		}
	}
	return false
}

// lineEdge looks from n towards its previous (prev) or next sibling,
// past white space and elements without text, out of inline parents:
// edge when a <br>, a block or the end of a block comes first, br when
// it is a <br>.
func (e *ex) lineEdge(n *node, prev bool) (edge, br bool) {
	x := n
	for up := 0; up < 4; up++ {
		s := x.next
		if prev {
			s = x.prev
		}
		for k := 0; s != nil && k < 16; k++ {
			if !e.step() {
				return false, false
			}
			switch {
			case s.tag == "br":
				return true, true
			case s.isText():
				if strings.TrimSpace(s.text) != "" {
					return false, false
				}
			case divToPElems[s.tag] || s.tag == "li" || s.tag == "td" || s.tag == "th":
				return true, false
			case s.tag == "img" || e.textAtLeast(s, 1):
				return false, false
			}
			if prev {
				s = s.prev
			} else {
				s = s.next
			}
		}
		if s != nil {
			return false, false
		}
		p := x.parent
		if p == nil || !phrasingElems[p.tag] && p.tag != "a" {
			return true, false // the end of a block
		}
		x = p
	}
	return false, false
}

// edgeRune returns the first (or last) non-space rune of n's text, 0
// when there is none.
func (e *ex) edgeRune(n *node, last bool) rune {
	if n.isText() {
		t := strings.TrimSpace(n.text)
		if t == "" {
			return 0
		}
		if last {
			r, _ := utf8.DecodeLastRuneInString(t)
			return r
		}
		r, _ := utf8.DecodeRuneInString(t)
		return r
	}
	if !last {
		for x := n.first; x != nil; x = x.following(n, false) {
			if !e.step() {
				return 0
			}
			if x.isText() {
				if r := e.edgeRune(x, false); r != 0 {
					return r
				}
			}
		}
		return 0
	}
	// reverse document order: last child first
	x := n.last
	for x != nil {
		if !e.step() {
			return 0
		}
		if x.isText() {
			if r := e.edgeRune(x, true); r != 0 {
				return r
			}
		} else if x.last != nil {
			x = x.last
			continue
		}
		for x != nil && x != n && x.prev == nil {
			x = x.parent
		}
		if x == nil || x == n {
			return 0
		}
		x = x.prev
	}
	return 0
}

// textDensity is the share of n's text inside elements with the given tags.
func (e *ex) textDensity(n *node, tags map[string]bool) float64 {
	tl := e.textLen(n)
	if tl == 0 {
		return 0
	}
	cl := 0
	for x := n.first; x != nil; {
		if !e.step() {
			break
		}
		if tags[x.tag] {
			cl += e.textLen(x)
			x = x.following(n, true)
			continue
		}
		x = x.following(n, false)
	}
	return float64(cl) / float64(tl)
}

// count returns the number of descendants with tag.
func (e *ex) count(n *node, tag string) int {
	k := 0
	for x := n.first; x != nil; x = x.following(n, false) {
		if !e.step() {
			break
		}
		if x.tag == tag {
			k++
		}
	}
	return k
}

func (e *ex) hasDesc(n *node, pred func(*node) bool) bool {
	for x := n.first; x != nil; x = x.following(n, false) {
		if !e.step() {
			break
		}
		if pred(x) {
			return true
		}
	}
	return false
}

func hasAncestorTag(n *node, tag string, maxDepth int, pred func(*node) bool) bool {
	d := 0
	for p := n.parent; p != nil; p = p.parent {
		if maxDepth > 0 && d >= maxDepth {
			return false
		}
		if p.tag == tag && (pred == nil || pred(p)) {
			return true
		}
		d++
	}
	return false
}

func isWhitespace(n *node) bool {
	if n.isText() {
		return strings.TrimSpace(n.text) == ""
	}
	return n.tag == "br"
}

func (e *ex) isPhrasing(n *node) bool {
	if n.isText() || phrasingElems[n.tag] {
		return true
	}
	if n.tag == "a" || n.tag == "del" || n.tag == "ins" {
		for c := n.first; c != nil; c = c.next {
			if !e.step() || !e.isPhrasing(c) {
				return false
			}
		}
		return true
	}
	return false
}

func (e *ex) hasChildBlock(n *node) bool {
	return e.hasDesc(n, func(x *node) bool { return divToPElems[x.tag] })
}

func (e *ex) withoutContent(n *node) bool {
	if e.textLen(n) != 0 {
		return false
	}
	for c := n.first; c != nil; c = c.next {
		if !c.isText() && c.tag != "br" && c.tag != "hr" {
			return false
		}
	}
	return true
}

func hasSingleTag(n *node, tag string) bool {
	var only *node
	for c := n.first; c != nil; c = c.next {
		if c.isText() {
			if strings.TrimSpace(c.text) != "" {
				return false
			}
			continue
		}
		if only != nil {
			return false
		}
		only = c
	}
	return only != nil && only.tag == tag
}

func (e *ex) classWeight(n *node) float64 {
	if e.flags&flagWeightClasses == 0 {
		return 0
	}
	w := 0.0
	for _, s := range []string{n.class, n.id} {
		if s == "" {
			continue
		}
		if reNegative.MatchString(s) {
			w -= 25
		}
		if rePositive.MatchString(s) {
			w += 25
		}
	}
	return w
}

func (e *ex) initNode(n *node) {
	n.initialized = true
	n.score = 0
	switch n.tag {
	case "div":
		n.score += 5
	case "pre", "td", "blockquote":
		n.score += 3
	case "address", "ol", "ul", "dl", "dd", "dt", "li", "form":
		n.score -= 3
	case "h1", "h2", "h3", "h4", "h5", "h6", "th":
		n.score -= 5
	}
	n.score += e.classWeight(n)
}

// textSimilarity is Readability's token similarity of b to a (0..1).
func textSimilarity(a, b string) float64 {
	ta := tokens(a)
	tb := tokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	in := map[string]bool{}
	for _, t := range ta {
		in[t] = true
	}
	var uniq []string
	for _, t := range tb {
		if !in[t] {
			uniq = append(uniq, t)
		}
	}
	d := float64(len(strings.Join(uniq, " "))) / float64(len(strings.Join(tb, " ")))
	return 1 - d
}

func tokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' })
}

// ---------------------------------------------------------------------------
// Document preparation

// replaceBrs turns runs of two or more <br> into paragraph breaks.
func (e *ex) replaceBrs(root *node) {
	nextNode := func(n *node) *node {
		for n != nil && n.isText() && strings.TrimSpace(n.text) == "" {
			n = n.next
		}
		return n
	}
	var brs []*node
	for x := root.first; x != nil; x = x.following(root, false) {
		if !e.step() {
			return
		}
		if x.tag == "br" {
			brs = append(brs, x)
		}
	}
	for _, br := range brs {
		if br.parent == nil {
			continue
		}
		next := br.next
		replaced := false
		for next = nextNode(next); next != nil && next.tag == "br"; next = nextNode(next) {
			replaced = true
			sib := next.next
			next.remove()
			next = sib
		}
		if !replaced {
			continue
		}
		p := &node{tag: "p"}
		br.replaceWith(p)
		for next = p.next; next != nil; {
			if !e.step() {
				return
			}
			if next.tag == "br" {
				if ne := nextNode(next.next); ne != nil && ne.tag == "br" {
					break
				}
			}
			if !e.isPhrasing(next) {
				break
			}
			sib := next.next
			p.appendChild(next)
			next = sib
		}
		for p.last != nil && isWhitespace(p.last) {
			p.last.remove()
		}
		if p.parent != nil && p.parent.tag == "p" {
			p.parent.tag = "div"
		}
	}
}

// checkByline removes and records a byline element.
func (e *ex) checkByline(n *node, match string) bool {
	if e.byline != "" || e.noByline {
		return false
	}
	rel := n.get("rel")
	ip := n.get("itemprop")
	if rel == "author" || strings.Contains(ip, "author") || reByline.MatchString(match) {
		t := e.innerText(n, 400)
		if l := utf8.RuneCountInString(t); l > 0 && l < 100 {
			e.byline = t
			return true
		}
	}
	return false
}

// isOverlay reports elements positioned over the page: an inline
// position: fixed, or a utility class that means it (Tailwind's
// "fixed", Bootstrap's "fixed-top"/"fixed-bottom").
func isOverlay(n *node) bool {
	if n.fixed {
		return true
	}
	if !strings.Contains(n.class, "fixed") {
		return false
	}
	for _, t := range strings.Fields(n.class) {
		switch t {
		case "fixed", "fixed-top", "fixed-bottom":
			return true
		}
	}
	return false
}

// isBoilerplate reports page furniture that is never the article: modal
// dialogs and alert dialogs, and containers named as consent banners,
// fundraising appeals, newsletter boxes or recommendation rails.
func (e *ex) isBoilerplate(n *node, match string) bool {
	switch n.tag {
	case "body", "main", "article":
		return false
	}
	if boilerplateRoles[strings.ToLower(strings.TrimSpace(n.get("role")))] ||
		strings.EqualFold(strings.TrimSpace(n.get("aria-modal")), "true") {
		return true
	}
	if !boilerplateName(match) {
		return false
	}
	// a cookie table in a privacy policy, a "modal" token in code
	return n.tag != "table" && !hasAncestorTag(n, "table", 0, nil) && !hasAncestorTag(n, "code", 0, nil) && !hasAncestorTag(n, "pre", 0, nil)
}

// removableBoilerplate guards the removal of boilerplate: never a
// container of the article itself (a <main>, an <article>, an
// itemprop=articleBody) nor one holding most of the page's text (a
// wrapper named after a cookie state, say).
func (e *ex) removableBoilerplate(n *node, bodyLen int) bool {
	if e.hasDesc(n, isArticleContainer) {
		return false
	}
	tl := e.textLen(n)
	return tl < 3000 || tl*2 < bodyLen
}

// removableOverlay guards the removal of fixed overlays (banners, cookie
// bars, chat widgets, sticky headers): a container, not a paragraph,
// heading or table part, short, and not around the article.
func (e *ex) removableOverlay(n *node) bool {
	return !textBlocks[n.tag] && n.tag != "table" && !hasAncestorTag(n, "table", 0, nil) && !e.textAtLeast(n, 2000) && !e.hasDesc(n, isArticleContainer)
}

func isArticleContainer(x *node) bool {
	return x.tag == "main" || x.tag == "article" || x.get("role") == "main" || strings.Contains(x.get("itemprop"), "articleBody")
}

// ---------------------------------------------------------------------------
// Article extraction

// grab finds the article content in body (a private copy, modified).
// It returns the content root and its text length.
func (e *ex) grab(body *node) (*node, int) {
	e.replaceBrs(body)
	strip := e.flags&flagStripUnlikelys != 0
	var toScore []*node
	var mains []*node
	removeTitle := e.title != ""
	bodyLen := e.textLen(body)
	for n := body.first; n != nil; {
		if !e.step() {
			return nil, 0
		}
		if n.isText() {
			n = n.following(body, false)
			continue
		}
		match := n.class + " " + n.id
		skipRemove := func() {
			nx := n.following(body, true)
			n.remove()
			n = nx
		}
		if e.isBoilerplate(n, match) && e.removableBoilerplate(n, bodyLen) ||
			n.tag != "body" && n.tag != "main" && n.tag != "article" && isOverlay(n) && e.removableOverlay(n) {
			skipRemove()
			continue
		}
		if n.tag == "main" || n.get("role") == "main" {
			mains = append(mains, n)
		}
		if e.checkByline(n, match) {
			skipRemove()
			continue
		}
		if removeTitle && (n.tag == "h1" || n.tag == "h2") && textSimilarity(e.title, e.innerText(n, 1000)) > 0.75 {
			removeTitle = false
			skipRemove()
			continue
		}
		if n.tag == "nav" || n.tag == "iframe" && !isVideoURL(n.get("src")) {
			skipRemove()
			continue
		}
		if strip {
			if (reUnlikely.MatchString(match) && !reMaybe.MatchString(match) || reUnlikelyExtra.MatchString(match)) &&
				!hasAncestorTag(n, "table", 0, nil) && !hasAncestorTag(n, "code", 0, nil) && !hasAncestorTag(n, "pre", 0, nil) &&
				n.tag != "body" && n.tag != "a" && n.tag != "article" && n.tag != "main" && !e.hasDesc(n, isArticleContainer) {
				skipRemove()
				continue
			}
			if unlikelyRoles[n.get("role")] {
				skipRemove()
				continue
			}
		}
		switch n.tag {
		case "div", "section", "header", "h1", "h2", "h3", "h4", "h5", "h6":
			if e.withoutContent(n) {
				skipRemove()
				continue
			}
		}
		if scoreTags[n.tag] {
			toScore = append(toScore, n)
		}
		if n.tag == "div" {
			// phrasing content into paragraphs
			var p *node
			for c := n.first; c != nil; {
				nx := c.next
				if e.isPhrasing(c) {
					if p != nil {
						p.appendChild(c)
					} else if !isWhitespace(c) {
						p = &node{tag: "p"}
						c.replaceWith(p)
						p.appendChild(c)
					}
				} else if p != nil {
					for p.last != nil && isWhitespace(p.last) {
						p.last.remove()
					}
					p = nil
				}
				c = nx
			}
			if hasSingleTag(n, "p") && e.linkDensity(n) < 0.25 {
				c := n.firstElem()
				n.replaceWith(c)
				n = c
				toScore = append(toScore, n)
			} else if !e.hasChildBlock(n) {
				n.tag = "p"
				toScore = append(toScore, n)
			}
		}
		n = n.following(body, false)
	}

	// score paragraphs into their ancestors
	var candidates []*node
	for _, el := range toScore {
		if !e.step() {
			return nil, 0
		}
		if el.parent == nil || !attached(el, body) {
			continue
		}
		txt := e.innerText(el, 64<<10)
		l := utf8.RuneCountInString(txt)
		if l < 25 {
			continue
		}
		score := 1 + float64(countCommas(txt)) + math.Min(math.Floor(float64(l)/100), 3)
		if vs := e.verseScore(el); vs > score {
			score = vs
		}
		level := 0
		// text split over repeated containers (lyrics broken up by ad
		// slots, one wrapper per paragraph): their common parent takes
		// the full score, as if the text were its own
		split := el.parent != nil && hasSameClassSibling(el.parent)
		for a := el.parent; a != nil && level < 5; a = a.parent {
			if a.parent == nil {
				break // body itself is never a candidate
			}
			if !a.initialized {
				e.initNode(a)
				candidates = append(candidates, a)
			}
			div := 1.0
			switch level {
			case 0:
			case 1:
				if !split {
					div = 2
				}
			default:
				div = float64(level) * 3
			}
			a.score += score / div
			level++
		}
	}
	for _, c := range candidates {
		c.score *= 1 - e.linkDensity(c)
		if e.over {
			return nil, 0
		}
	}
	// the page's one <main> (or role=main) with real text: candidates
	// elsewhere (comments, rails, banners) count for less
	var mainEl *node
	for _, m := range mains {
		if !attached(m, body) {
			continue
		}
		if mainEl != nil {
			mainEl = nil
			break
		}
		mainEl = m
	}
	if mainEl != nil && e.textLen(mainEl) >= charThreshold {
		for _, c := range candidates {
			if !attached(c, mainEl) && !attached(mainEl, c) {
				c.score *= 0.5
			}
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	if len(candidates) > nTopCandidates {
		candidates = candidates[:nTopCandidates]
	}
	var top *node
	created := false
	if len(candidates) > 0 {
		top = candidates[0]
	}
	if top == nil {
		top = &node{tag: "div"}
		for c := body.first; c != nil; {
			nx := c.next
			top.appendChild(c)
			c = nx
		}
		body.appendChild(top)
		e.initNode(top)
		created = true
	} else {
		// several good candidates sharing an ancestor: take the ancestor
		var alts [][]*node
		for _, c := range candidates[1:] {
			if top.score > 0 && c.score/top.score >= 0.75 {
				alts = append(alts, ancestors(c, 0))
			}
		}
		if len(alts) >= 3 {
			for p := top.parent; p != nil && p != body; p = p.parent {
				k := 0
				for _, al := range alts {
					for _, a := range al {
						if a == p {
							k++
							break
						}
					}
				}
				if k >= 3 {
					top = p
					break
				}
			}
		}
		if !top.initialized {
			e.initNode(top)
		}
		// climb while the parent scores better
		last := top.score
		threshold := last / 3
		for p := top.parent; p != nil && p != body; p = p.parent {
			if !p.initialized {
				continue
			}
			if p.score < threshold {
				break
			}
			if p.score > last {
				top = p
				break
			}
			last = p.score
		}
		for p := top.parent; p != nil && p != body && p.elemCount() == 1 && p.first == p.last; p = top.parent {
			top = p
		}
		if !top.initialized {
			e.initNode(top)
		}
	}

	// gather the siblings that belong to the article
	article := &node{tag: "div"}
	threshold := math.Max(10, top.score*0.2)
	parent := top.parent
	var sibs []*node
	if parent != nil {
		for c := parent.first; c != nil; c = c.next {
			sibs = append(sibs, c)
		}
	} else {
		sibs = []*node{top}
	}
	for _, s := range sibs {
		if !e.step() {
			return nil, 0
		}
		app := false
		if s == top {
			app = true
		} else if !s.isText() {
			bonus := 0.0
			if s.class != "" && s.class == top.class {
				bonus += top.score * 0.2
			}
			if s.initialized && s.score+bonus >= threshold {
				app = true
			} else if s.tag == "p" {
				ld := e.linkDensity(s)
				txt := e.innerText(s, 4096)
				l := utf8.RuneCountInString(txt)
				if l > 80 && ld < 0.25 {
					app = true
				} else if l < 80 && l > 0 && ld == 0 && reSentenceEnd.MatchString(txt) {
					app = true
				}
			}
		}
		if app {
			article.appendChild(s)
		}
	}
	_ = created
	e.prepArticle(article)
	if e.over {
		return nil, 0
	}
	return article, e.textLen(article)
}

func attached(n, root *node) bool {
	for p := n; p != nil; p = p.parent {
		if p == root {
			return true
		}
	}
	return false
}

func ancestors(n *node, max int) []*node {
	var a []*node
	for p := n.parent; p != nil && (max == 0 || len(a) < max); p = p.parent {
		a = append(a, p)
		if len(a) > 4096 {
			break
		}
	}
	return a
}

// ---------------------------------------------------------------------------
// Cleaning

func (e *ex) prepArticle(art *node) {
	e.markDataTables(art)
	e.fixLazyImages(art)
	e.dedupe(art)
	e.removeLogoWalls(art)
	e.cleanConditionally(art, "form")
	e.cleanConditionally(art, "fieldset")
	e.clean(art, "object")
	e.clean(art, "embed")
	e.clean(art, "footer")
	e.clean(art, "link")
	e.clean(art, "aside")
	e.clean(art, "iframe")
	// share widgets among the top-level blocks
	for c := art.first; c != nil; c = c.next {
		e.cleanMatched(c, func(n *node, m string) bool {
			return reShare.MatchString(m) && e.textLen(n) < charThreshold
		})
	}
	// headings with negative weight
	e.removeIf(art, func(n *node) bool {
		return (n.tag == "h1" || n.tag == "h2") && e.classWeight(n) < 0
	})
	e.cleanConditionally(art, "table")
	e.cleanConditionally(art, "ul")
	e.cleanConditionally(art, "div")
	e.forEach(art, func(n *node) {
		if n.tag == "h1" {
			n.tag = "h2"
		}
	})
	// empty paragraphs
	e.removeIf(art, func(n *node) bool {
		if n.tag != "p" {
			return false
		}
		return !e.hasDesc(n, func(x *node) bool { return x.tag == "img" || x.tag == "picture" || x.tag == "iframe" }) && e.textLen(n) == 0
	})
	// <br> before <p>
	e.removeIf(art, func(n *node) bool {
		if n.tag != "br" {
			return false
		}
		nx := n.next
		for nx != nil && nx.isText() && strings.TrimSpace(nx.text) == "" {
			nx = nx.next
		}
		return nx != nil && nx.tag == "p"
	})
	e.spaceInlines(art)
	e.interlinear(art)
	// single-cell tables
	e.forEachRev(art, "table", func(t *node) {
		tb := t
		if hasSingleTag(t, "tbody") {
			tb = t.firstElem()
		}
		if !hasSingleTag(tb, "tr") {
			return
		}
		row := tb.firstElem()
		if !hasSingleTag(row, "td") {
			return
		}
		cell := row.firstElem()
		allPhrasing := true
		for c := cell.first; c != nil; c = c.next {
			if !e.isPhrasing(c) {
				allPhrasing = false
				break
			}
		}
		if allPhrasing {
			cell.tag = "p"
		} else {
			cell.tag = "div"
		}
		t.replaceWith(cell)
	})
}

// ---------------------------------------------------------------------------
// Repeated blocks, logo walls, glued inline text, interlinear annotations

// Content signatures are polynomial hashes of a subtree's visible
// content in document order (non-space runes and image sources), so that
// a parent's hash follows from its children's: H(ab) = H(a)·B^|b| + H(b)
// (mod 2^64). Markup does not count: a clone with one wrapper more or
// less has the same signature.
const sigBase = 1000003

func hashString(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

// signatures computes the content signature of every element under
// root, children first.
func (e *ex) signatures(root *node) {
	var list []*node
	e.forEach(root, func(n *node) { list = append(list, n) })
	for i := len(list) - 1; i >= 0; i-- {
		n := list[i]
		var h uint64
		pow := uint64(1)
		l, imgs := 0, 0
		if n.tag == "img" {
			h = hashString(n.get("src") + " " + n.get("srcset"))
			pow = sigBase
			imgs = 1
		}
		for c := n.first; c != nil; c = c.next {
			if c.isText() {
				for _, r := range c.text {
					if !unicode.IsSpace(r) {
						h = h*sigBase + uint64(r) + 1
						pow *= sigBase
						l++
					}
				}
				continue
			}
			h = h*c.sigPow + c.sig
			pow *= c.sigPow
			l += int(c.sigLen)
			imgs += int(c.sigImg)
		}
		n.sig, n.sigPow = h, pow
		n.sigLen = int32(min(l, math.MaxInt32))
		n.sigImg = int32(min(imgs, math.MaxInt32))
	}
}

var tableParts = map[string]bool{"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true, "td": true, "th": true, "colgroup": true, "col": true, "caption": true}

// textBlocks are blocks of running text: a repeated one is the text's
// own (a chorus sung twice), never a clone.
var textBlocks = map[string]bool{"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "pre": true,
	"blockquote": true, "dl": true, "dt": true, "dd": true, "code": true, "address": true}

// dedupe removes the clones of marquees and carousels: a ticker track
// rendered twice, a logo strip repeated to fill the width. A clone is a
// sibling block with the same content (some text or an image) that
// directly follows its original, or that starts a repeat of the whole
// run of siblings since the original. Blocks of running text, table
// parts and code are left alone.
func (e *ex) dedupe(root *node) {
	e.signatures(root)
	if e.over {
		return
	}
	var kids []*node
	for p := root; p != nil; {
		if !e.step() {
			return
		}
		if p.tag == "pre" || p.tag == "code" || tableParts[p.tag] {
			p = p.following(root, true)
			continue
		}
		kids = kids[:0]
		for c := p.first; c != nil; c = c.next {
			if !c.isText() {
				kids = append(kids, c)
			}
		}
		if len(kids) >= 2 {
			e.dedupeKids(kids)
		}
		p = p.following(root, false)
	}
}

func (e *ex) dedupeKids(kids []*node) {
	cloneable := func(c *node) bool {
		if tableParts[c.tag] || c.sigLen < 20 && c.sigImg == 0 {
			return false
		}
		return !textBlocks[c.tag] || c.sigLen == 0 // image-only blocks may repeat
	}
	first := map[uint64]int{}
	dup := make([]bool, len(kids))
	for i, c := range kids {
		if !e.step() {
			return
		}
		j, seen := first[c.sig]
		if !seen {
			first[c.sig] = i
			continue
		}
		if !cloneable(c) {
			continue
		}
		if j == i-1 || j > 0 && dup[i-1] && kids[i-1].sig == kids[j-1].sig {
			dup[i] = true
			continue
		}
		// a repeat of the whole run j..i-1 (as far as the siblings go,
		// two blocks at least)
		p := i - j
		if i+1 >= len(kids) {
			continue
		}
		run := true
		for t := 1; t < p && i+t < len(kids); t++ {
			if kids[i+t].sig != kids[j+t].sig {
				run = false
				break
			}
		}
		dup[i] = run
	}
	for i, c := range kids {
		if dup[i] {
			c.remove()
		}
	}
}

// removeLogoWalls removes containers of images without any text whose
// images are mostly labelled as logos ("trusted by" strips).
func (e *ex) removeLogoWalls(root *node) {
	e.removeIf(root, func(n *node) bool {
		if n.tag == "img" || n.sigImg < 3 || e.textLen(n) != 0 {
			return false
		}
		k, logos := 0, 0
		for x := n.first; x != nil; x = x.following(n, false) {
			if !e.step() {
				return false
			}
			if x.tag == "img" {
				k++
				if reLogoAlt.MatchString(x.get("alt")) {
					logos++
				}
			}
		}
		return k >= 3 && logos*2 >= k
	})
}

// glueTags are inline elements whose adjacent siblings may have been
// laid out as separate blocks (flex or grid items) by the page's CSS.
var glueTags = map[string]bool{"span": true, "a": true, "b": true, "strong": true, "em": true, "i": true, "small": true,
	"label": true, "cite": true, "time": true, "abbr": true, "q": true, "mark": true, "font": true, "u": true, "s": true, "bdi": true, "big": true}

// spaceInlines puts a space between adjacent inline siblings whose texts
// would otherwise run together as one word across a case change
// ("Jane Doe" + "Staff Engineer": a name and a title the page
// stacks with CSS). Single letters (drop caps, per-letter animations)
// and CJK text are left alone.
func (e *ex) spaceInlines(root *node) {
	var pairs [][2]*node
	e.forEach(root, func(n *node) {
		if !glueTags[n.tag] || hasAncestorTag(n, "pre", 0, nil) || hasAncestorTag(n, "code", 0, nil) {
			return
		}
		if p := n.prev; p != nil && !p.isText() && glueTags[p.tag] {
			pairs = append(pairs, [2]*node{p, n})
		}
	})
	for _, pr := range pairs {
		if e.over {
			return
		}
		a, b := pr[0], pr[1]
		if b.prev != a || a.parent == nil {
			continue
		}
		la, fb := e.edgeRune(a, true), e.edgeRune(b, false)
		if a.blockified || b.blockified {
			if la != 0 && fb != 0 && !unicode.IsSpace(la) && !unicode.IsSpace(fb) {
				a.parent.insertBefore(&node{text: " "}, b)
			}
			continue
		}
		if !(unicode.IsLower(la) || strings.ContainsRune(".,:;!?)", la)) || !(unicode.IsUpper(fb) || unicode.IsDigit(fb)) {
			continue
		}
		if !e.textAtLeast(a, 2) || !e.textAtLeast(b, 2) {
			continue
		}
		a.parent.insertBefore(&node{text: " "}, b)
	}
}

// interlinear turns Unicode interlinear annotations (U+FFF9 anchor,
// U+FFFA separator, U+FFFB terminator) into ruby: base text with its
// annotation in <rt>, which the text renderers leave out. Stray
// annotation characters are dropped.
func (e *ex) interlinear(root *node) {
	var list []*node
	for x := root.first; x != nil; x = x.following(root, false) {
		if !e.step() {
			return
		}
		if x.isText() && strings.ContainsAny(x.text, "\uFFF9\uFFFA\uFFFB") {
			list = append(list, x)
		}
	}
	for _, t := range list {
		if t.parent == nil {
			continue
		}
		for _, c := range splitInterlinear(t.text) {
			t.parent.insertBefore(c, t)
		}
		t.remove()
	}
}

func stripInterlinear(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0xFFF9 && r <= 0xFFFB {
			return -1
		}
		return r
	}, s)
}

// splitInterlinear splits s into text and <ruby> nodes (at most 1024
// annotations; the rest keeps only its plain text).
func splitInterlinear(s string) []*node {
	var out []*node
	text := func(t string) {
		if t = stripInterlinear(t); t != "" {
			out = append(out, &node{text: t})
		}
	}
	for n := 0; n < 1024; n++ {
		i := strings.IndexRune(s, '\uFFF9')
		if i < 0 {
			break
		}
		rest := s[i+len("\uFFF9"):]
		j := strings.IndexRune(rest, '\uFFFA')
		k := strings.IndexRune(rest, '\uFFFB')
		if j < 0 || k < j {
			text(s[:i])
			s = rest
			continue
		}
		text(s[:i])
		base := stripInterlinear(rest[:j])
		ann := stripInterlinear(rest[j+len("\uFFFA") : k])
		if strings.TrimSpace(base) != "" {
			r := &node{tag: "ruby"}
			r.appendChild(&node{text: base})
			if strings.TrimSpace(ann) != "" {
				rt := &node{tag: "rt"}
				rt.appendChild(&node{text: ann})
				r.appendChild(rt)
			}
			out = append(out, r)
		}
		s = rest[k+len("\uFFFB"):]
	}
	text(s)
	return out
}

// forEach visits every element of root (pre-order).
func (e *ex) forEach(root *node, fn func(*node)) {
	for x := root.first; x != nil; x = x.following(root, false) {
		if !e.step() {
			return
		}
		if !x.isText() {
			fn(x)
		}
	}
}

// forEachRev visits root's elements with tag, last first (so that
// removing one never skips another).
func (e *ex) forEachRev(root *node, tag string, fn func(*node)) {
	var list []*node
	e.forEach(root, func(n *node) {
		if n.tag == tag {
			list = append(list, n)
		}
	})
	for i := len(list) - 1; i >= 0; i-- {
		if e.over {
			return
		}
		if attached(list[i], root) {
			fn(list[i])
		}
	}
}

// removeIf removes the elements matching pred (subtrees not visited).
func (e *ex) removeIf(root *node, pred func(*node) bool) {
	for x := root.first; x != nil; {
		if !e.step() {
			return
		}
		if !x.isText() && pred(x) {
			nx := x.following(root, true)
			x.remove()
			x = nx
			continue
		}
		x = x.following(root, false)
	}
}

// clean removes elements with tag, except video embeds.
func (e *ex) clean(root *node, tag string) {
	isEmbed := tag == "object" || tag == "embed" || tag == "iframe"
	e.removeIf(root, func(n *node) bool {
		if n.tag != tag {
			return false
		}
		if isEmbed {
			for _, a := range n.attrs {
				if isVideoURL(a.v) {
					return false
				}
			}
		}
		return true
	})
}

func (e *ex) cleanMatched(root *node, pred func(*node, string) bool) {
	e.removeIf(root, func(n *node) bool { return pred(n, n.class+" "+n.id) })
}

// markDataTables classifies tables as data or layout tables.
func (e *ex) markDataTables(root *node) {
	e.forEach(root, func(t *node) {
		if t.tag != "table" {
			return
		}
		t.dataTable = -1
		if t.get("role") == "presentation" || t.get("datatable") == "0" {
			return
		}
		if t.get("summary") != "" {
			t.dataTable = 1
			return
		}
		if c := t.firstElem(); c != nil && c.tag == "caption" && c.first != nil {
			t.dataTable = 1
			return
		}
		if e.hasDesc(t, func(x *node) bool {
			switch x.tag {
			case "col", "colgroup", "tfoot", "thead", "th":
				return true
			}
			return false
		}) {
			t.dataTable = 1
			return
		}
		if e.hasDesc(t, func(x *node) bool { return x.tag == "table" }) {
			return
		}
		rows, cols := e.tableSize(t)
		if rows == 1 || cols == 1 {
			return
		}
		if rows >= 10 || cols > 4 || rows*cols > 10 {
			t.dataTable = 1
		}
	})
}

func (e *ex) tableSize(t *node) (rows, cols int) {
	e.forEach(t, func(tr *node) {
		if tr.tag != "tr" {
			return
		}
		rs := atoiBounded(tr.get("rowspan"), 1, 64)
		rows += rs
		c := 0
		for td := tr.first; td != nil; td = td.next {
			if td.tag == "td" || td.tag == "th" {
				c += atoiBounded(td.get("colspan"), 1, 64)
			}
		}
		cols = max(cols, c)
	})
	return
}

func atoiBounded(s string, def, hi int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
		if n > hi {
			return hi
		}
	}
	if n == 0 {
		return def
	}
	return n
}

var textishTags = map[string]bool{"span": true, "li": true, "td": true, "blockquote": true, "dl": true, "div": true, "img": true, "ol": true, "p": true, "pre": true, "table": true, "ul": true,
	// beyond Readability: a wrapper around a section heading (MediaWiki's
	// div.mw-heading) is content
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true}
var headingTags = map[string]bool{"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true}

// cleanConditionally removes elements with tag that look like page
// furniture rather than content.
func (e *ex) cleanConditionally(root *node, tag string) {
	if e.flags&flagCleanConditionally == 0 {
		return
	}
	e.forEachRev(root, tag, func(n *node) {
		if e.shouldRemove(n, tag) {
			n.remove()
		}
	})
}

func (e *ex) shouldRemove(n *node, tag string) bool {
	isDT := func(x *node) bool { return x.dataTable == 1 }
	if tag == "table" && n.dataTable == 1 {
		return false
	}
	if hasAncestorTag(n, "table", 0, isDT) || hasAncestorTag(n, "code", 0, nil) || hasAncestorTag(n, "pre", 0, nil) {
		return false
	}
	isList := tag == "ul" || tag == "ol"
	tl := e.textLen(n)
	if !isList {
		ll := 0
		for x := n.first; x != nil; {
			if !e.step() {
				break
			}
			if x.tag == "ul" || x.tag == "ol" {
				ll += e.textLen(x)
				x = x.following(n, true)
				continue
			}
			x = x.following(n, false)
		}
		isList = tl > 0 && float64(ll)/float64(tl) > 0.9
	}
	if e.hasDesc(n, func(x *node) bool { return x.tag == "table" && x.dataTable == 1 }) {
		return false
	}
	// code blocks and figures are content
	if e.hasDesc(n, func(x *node) bool { return x.tag == "pre" }) && e.linkDensity(n) < 0.5 {
		return false
	}
	weight := e.classWeight(n)
	if weight < 0 {
		return true
	}
	txt := e.innerText(n, 64<<10)
	if countCommas(txt) >= 10 {
		return false
	}
	p := e.count(n, "p")
	img := e.count(n, "img")
	li := e.count(n, "li") - 100
	input := e.count(n, "input")
	headingDensity := e.textDensity(n, headingTags)
	embeds := 0
	for x := n.first; x != nil; x = x.following(n, false) {
		if !e.step() {
			break
		}
		if x.tag == "object" || x.tag == "embed" || x.tag == "iframe" || x.tag == "video" {
			for _, a := range x.attrs {
				if isVideoURL(a.v) {
					return false
				}
			}
			embeds++
		}
	}
	if reAdWords.MatchString(txt) || reLoadingWords.MatchString(txt) {
		return true
	}
	cl := utf8.RuneCountInString(txt)
	ld := e.linkDensity(n)
	td := e.textDensity(n, textishTags)
	fig := hasAncestorTag(n, "figure", 0, nil)
	remove := false
	switch {
	case !fig && img > 1 && float64(p)/float64(img) < 0.5:
		remove = true
	case !isList && li > p:
		remove = true
	case input > p/3:
		remove = true
	case !isList && !fig && headingDensity < 0.9 && cl < 25 && (img == 0 || img > 2) && ld > 0:
		remove = true
	case !isList && weight < 25 && ld > 0.2:
		remove = true
	case weight >= 25 && ld > 0.5:
		remove = true
	case embeds == 1 && cl < 75 || embeds > 1:
		remove = true
	case img == 0 && td == 0:
		remove = true
	}
	if isList && remove {
		// simple lists of images stay
		for c := n.first; c != nil; c = c.next {
			if c.elemCount() > 1 {
				return remove
			}
		}
		if img == e.count(n, "li") {
			return false
		}
	}
	return remove
}

// ---------------------------------------------------------------------------
// Lazy images

var lazyAttrs = []string{"data-src", "data-lazy-src", "data-original", "data-url", "data-hi-res-src", "data-full-src", "data-lazy", "data-orig-file", "data-large-file"}
var lazySrcsetAttrs = []string{"data-srcset", "data-lazy-srcset"}

var reImageURL = regexp.MustCompile(`(?i)^\s*\S+\.(jpe?g|png|webp|gif|avif)(\?\S*)?\s*$`)

// fixLazyImages promotes the real image URLs of lazy loaders.
func (e *ex) fixLazyImages(root *node) {
	e.forEach(root, func(n *node) {
		if n.tag != "img" && n.tag != "source" {
			return
		}
		src := n.get("src")
		placeholder := src == "" || isPlaceholder(src)
		for _, k := range lazySrcsetAttrs {
			if v := n.get(k); v != "" && (placeholder || n.get("srcset") == "") {
				n.set("srcset", v)
			}
		}
		if placeholder {
			for _, k := range lazyAttrs {
				if v := strings.TrimSpace(n.get(k)); v != "" && !isDataURL(v) && len(v) < 4096 {
					n.set("src", v)
					placeholder = false
					break
				}
			}
		}
		if placeholder && n.get("srcset") == "" {
			// any attribute that holds an image URL
			for _, a := range n.attrs {
				if a.k != "src" && reImageURL.MatchString(a.v) {
					n.set("src", strings.TrimSpace(a.v))
					break
				}
			}
		}
	})
}

// isDataURL reports a data: URL, whatever the case of the scheme.
func isDataURL(s string) bool {
	return len(s) >= 5 && strings.EqualFold(s[:5], "data:")
}

// isVideoURL reports embeds of the known video hosts (Readability's
// list), matched on the URL's host rather than anywhere in the string:
// "https://evil.example/?x=//youtube.com" is not a video. PeerTube runs
// on any domain, so it is recognised by its embed path instead.
func isVideoURL(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 4096 {
		return false
	}
	if strings.HasPrefix(v, "//") {
		v = "https:" + v
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if reVideoHosts.MatchString(host) {
		return true
	}
	return strings.Contains(host, "peertube") && strings.HasPrefix(u.Path, "/videos/embed/")
}

// isPlaceholder reports tiny inline images and common placeholder names.
func isPlaceholder(src string) bool {
	s := strings.TrimSpace(src)
	if isDataURL(s) {
		if i := strings.Index(s, ","); i >= 0 {
			if strings.Contains(strings.ToLower(s[:i]), "svg") {
				return true
			}
			return len(s)-i < 200 // a 1x1 GIF or PNG
		}
		return true
	}
	ls := strings.ToLower(s)
	return strings.Contains(ls, "placeholder") || strings.Contains(ls, "blank.gif") || strings.Contains(ls, "spacer.gif") ||
		strings.Contains(ls, "lazy-load") || strings.Contains(ls, "lazyload") || strings.HasSuffix(ls, "/grey.gif") || strings.HasSuffix(ls, "1x1.gif")
}
