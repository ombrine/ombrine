package engine

import (
	"net/url"
	"strings"

	"browser/css"
	htmlp "browser/html"
	"browser/internal/csp"
	"browser/netload"
	"browser/webapi"
)

// The preload scanner (speculative pre-parser).
//
// preloadScan starts fetching the subresources found in the markup so
// parser-blocking loads overlap and images do not wait for the parser and
// the first layout: external scripts (classic no-cors, module and
// crossorigin ones in CORS mode), style sheets, <link rel=preload>
// (style, script, image, font) and images (src/srcset, <picture>
// sources; not loading=lazy ones, which wait for layout).
//
// It fetches only what the parser itself would fetch, and only as the
// parser's consumer will fetch it:
//
//   - The markup is tokenized as the HTML tokenizer does (scanTag): tags
//     and their attributes (quoted values may hold '<' and '>'), end tags
//     with attributes, comments (including <!--> and --!>), bogus comments
//     (<!x>, <?x>, </3>), DOCTYPEs, and CDATA sections in foreign content.
//     Attribute values are decoded as the tokenizer decodes them; a value
//     whose character references cannot be decoded exactly here makes the
//     element ineligible. A URL is only ever read from the attribute
//     itself, never from text that merely looks like one.
//   - The tokenizer states the tree builder switches to are followed:
//     RCDATA (title, textarea), RAWTEXT (style, xmp, iframe, noembed,
//     noframes, noscript when scripting), script data with its escaped and
//     double-escaped states, and plaintext (the rest of the document is
//     text). Like other browsers' scanners, the tree builder is simulated
//     only as far as namespaces go (svg/math, breakout tags, HTML
//     integration points): raw-text switching applies in HTML content
//     only, and nothing is preloaded in foreign content.
//   - <template> contents are inert: tokenized, never preloaded.
//   - Each element's own conditions are those of its consumer: script
//     type/language/nomodule (scriptKind), link rel/disabled
//     (linkChanged), rel=preload as/type/media/imagesrcset,
//     img loading=lazy (deferLazyImage) and source selection
//     (chooseImageSource, <picture> only when its sources are the img's
//     preceding siblings), the URL resolved against the frozen base URL
//     with the document's encoding.
//   - The fetch is the consumer's: destination, CORS mode and
//     credentials mode (crossorigin; module scripts and fonts are
//     CORS), per-document caps and the subresource policy
//     (subresourceAllowed). A preload is reused only by a fetch with the
//     same destination, URL and CORS/credentials mode (preloadKey,
//     corsPreloadKey).
//   - Referrer policy: the element's referrerpolicy attribute, else the
//     last <meta name=referrer> seen, applies to the preload request.
//   - CSP (csp.go): every speculative fetch is checked against the
//     document's policies with the element's nonce, integrity and parser
//     metadata (startPreload -> cspPrecheck), silently: the consumer
//     reports the violation when it makes the real request. A <base>
//     the policy refuses (base-uri) is not used. So that the scanner can
//     never run ahead of a policy the parser would install, it stops
//     preloading at a <meta http-equiv=content-security-policy>.
func (ds *docState) preloadScan(src string) {
	ds.scanPreloads(&preloadScanner{}, src, 0, true)
}

// preloadScanner is the state of a preload scan over a document that
// arrives in pieces (streamparse.go): scanPreloads is called with the
// text so far and resumes where the previous call stopped. Only complete
// constructs change it.
type preloadScanner struct {
	base     *url.URL // frozen base URL (fallback base URL until a <base href>)
	baseSeen bool     // a <base href> was seen
	n, nImg  int      // preloads started (all, images)
	scanned  int      // bytes scanned (capped at maxScanBytes)
	work     int      // bytes tokenized, re-reads of held text included (maxScanWork)
	done     bool     // nothing more to scan (plaintext, CSP, a hold too long, budgets)

	ns        []scanNS // namespace frames (svg, math, HTML integration points)
	template  int      // depth of open <template> elements (inert contents)
	tableSeen bool     // a <table> start tag was seen (a later <base> may be foster-parented)
	refPol    string   // the document referrer policy from <meta name=referrer>

	inPicture  bool
	picComplex bool // something other than <source> came first in the <picture>
	sources    []imgSourceAttrs

	attrBuf []scanAttr // reused attribute storage of the current tag

	// start replaces startPreload in tests
	start func(u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prio int, refPolicy string) bool
}

func (ds *docState) scanStart(sc *preloadScanner, u *url.URL, dest netload.Destination, cors webapi.CORSSetting, prio int, refPolicy string) {
	start := ds.startPreload
	if sc.start != nil {
		start = sc.start
	}
	if start(u, dest, cors, prio, refPolicy) {
		sc.n++
	}
}

// scanNS is a namespace frame of the scanner's tree builder simulation.
type scanNS struct {
	ns   uint8 // nsHTMLFrame, nsSVGFrame, nsMathFrame
	name string
}

const (
	nsHTMLFrame uint8 = iota
	nsSVGFrame
	nsMathFrame
)

const (
	maxScanBytes = 4 << 20
	// maxScanHold bounds how much unterminated text (a raw-text element,
	// comment or tag still arriving) a resumed scan re-reads: beyond it the
	// scan stops (resuming inside it would read its text as markup).
	maxScanHold = 1 << 20
	// maxScanWork bounds the total bytes tokenized, re-reads included.
	maxScanWork = 32 << 20
	// maxScanNS bounds the namespace stack; deeper nesting stops the scan.
	maxScanNS = 256
	// maxScanAttrs bounds the attributes kept per tag; a tag with more is
	// not preloaded (an attribute that would forbid it might be lost).
	maxScanAttrs = 64
	// maxImagePreloads caps the images preloadScan starts (of maxPreloads).
	maxImagePreloads = 128
)

func (sc *preloadScanner) inHTML() bool {
	return len(sc.ns) == 0 || sc.ns[len(sc.ns)-1].ns == nsHTMLFrame
}

// scanPreloads scans src[from:] and returns the offset where a later
// call must resume (the start of a construct not complete yet; len(src)
// when final).
func (ds *docState) scanPreloads(sc *preloadScanner, src string, from int, final bool) int {
	if sc.done || sc.scanned >= maxScanBytes || sc.n >= maxPreloads {
		sc.done = true
		return len(src)
	}
	text := src[from:]
	if len(text) > maxScanBytes-sc.scanned {
		text, final = text[:maxScanBytes-sc.scanned], true
	}
	if sc.work += len(text); sc.work > maxScanWork {
		sc.done = true
		return len(src)
	}
	if sc.base == nil {
		sc.base = ds.baseURL()
	}
	// hold returns the resume offset for an incomplete construct that
	// starts at start (the '<').
	hold := func(start int) int {
		if final || len(text)-start > maxScanHold {
			sc.done = true
			sc.scanned += len(text)
			return from + len(text)
		}
		sc.scanned += start
		return from + start
	}
	pos := 0
	for !sc.done && sc.n < maxPreloads {
		i := strings.IndexByte(text[pos:], '<')
		if i < 0 {
			break
		}
		start := pos + i
		if start+1 >= len(text) {
			return hold(start)
		}
		c := text[start+1]
		switch {
		case c == '!':
			// CDATA sections are allowed when the adjusted current node
			// is foreign: anywhere inside svg/math, integration points
			// included (startTag stops at HTML elements opened there)
			end, ok := skipMarkupDecl(text, start, len(sc.ns) > 0)
			if !ok {
				return hold(start)
			}
			pos = end
			continue
		case c == '?':
			// bogus comment up to the first '>'
			e := strings.IndexByte(text[start:], '>')
			if e < 0 {
				return hold(start)
			}
			pos = start + e + 1
			continue
		case c == '/':
			if start+2 >= len(text) {
				return hold(start)
			}
			c2 := text[start+2]
			if c2 == '>' { // "</>": nothing
				pos = start + 3
				continue
			}
			if !isASCIIAlphaByte(c2) { // bogus comment
				e := strings.IndexByte(text[start:], '>')
				if e < 0 {
					return hold(start)
				}
				pos = start + e + 1
				continue
			}
		case isASCIIAlphaByte(c):
		default:
			pos = start + 1 // '<' as text
			continue
		}
		tag, next, ok := readScanTag(text, start, sc.attrBuf[:0])
		sc.attrBuf = tag.attrs[:0]
		if !ok {
			return hold(start)
		}
		if tag.end {
			sc.endTag(&tag)
			pos = next
			continue
		}
		// raw text: find where the element's text ends before acting on
		// the tag, so a held tag is re-read with the state unchanged
		if sc.inHTML() {
			if kind := rawTextKind(tag.name, ds.scripting); kind != rawNone {
				if kind == rawPlaintext {
					sc.done = true
					break
				}
				var e int
				if kind == rawScript {
					e = scriptDataEnd(text, next)
				} else {
					e = rawTextEnd(text, next, tag.name)
				}
				if e < 0 {
					return hold(start)
				}
				pos = e // the end tag is tokenized next
				if sc.startTag(&tag) && tag.name == "script" {
					ds.scanElement(sc, &tag)
				}
				continue
			}
		}
		pos = next
		if !sc.startTag(&tag) {
			continue
		}
		ds.scanElement(sc, &tag)
	}
	sc.scanned += len(text)
	return from + len(text)
}

// startTag updates the namespace, template and picture state for a start
// tag and reports whether the element is an HTML element outside a
// template (a candidate for preloading).
//
// Foreign content is followed exactly or not at all (sc.done): every open
// svg/MathML element is a frame, so end tags are matched as the tree
// builder matches them; an <svg> or <math> start tag inside the other
// namespace stays in that namespace (it is no integration point); and
// inside an HTML integration point only void HTML elements are followed
// (an open HTML element there changes how later end tags, CDATA sections
// and mglyph/malignmark are handled).
func (sc *preloadScanner) startTag(t *scanTag) bool {
	if n := len(sc.ns); n > 0 && sc.inHTML() {
		// HTML content of an integration point
		top := sc.ns[n-1].name
		if (t.name == "mglyph" || t.name == "malignmark") && isMathTextIP(top) {
			sc.done = true // a MathML element: foreign content again
			return false
		}
		if t.name != "svg" && t.name != "math" && !isVoidHTML(t.name) {
			sc.done = true
			return false
		}
	}
	if !sc.inHTML() {
		if !breaksOutOfForeign(t) {
			top := sc.ns[len(sc.ns)-1]
			push, name := top.ns, t.name
			switch {
			case t.selfClosing:
				push = 255
			case top.ns == nsSVGFrame && (t.name == "foreignobject" || t.name == "desc" || t.name == "title"):
				push = nsHTMLFrame
			case top.ns == nsMathFrame && isMathTextIP(t.name):
				push = nsHTMLFrame
			case top.ns == nsMathFrame && t.name == "annotation-xml":
				if enc, _ := t.attr("encoding"); strings.EqualFold(enc, "text/html") || strings.EqualFold(enc, "application/xhtml+xml") {
					push = nsHTMLFrame
				}
			case top.ns == nsMathFrame && top.name == "annotation-xml" && t.name == "svg":
				push = nsSVGFrame // HTML "tree construction dispatcher"
			}
			if push != 255 {
				sc.pushNS(push, name)
			}
			return false
		}
		for !sc.inHTML() {
			sc.ns = sc.ns[:len(sc.ns)-1]
		}
		if len(sc.ns) > 0 && !isVoidHTML(t.name) {
			sc.done = true // an HTML element opened in an integration point
			return false
		}
	}
	switch t.name {
	case "svg", "math":
		if !t.selfClosing {
			if t.name == "svg" {
				sc.pushNS(nsSVGFrame, t.name)
			} else {
				sc.pushNS(nsMathFrame, t.name)
			}
		}
		sc.pictureChild(t)
		return false
	case "template":
		sc.template++
		sc.pictureChild(t)
		return false
	case "frameset":
		sc.done = true // the body's content is dropped (frameset mode)
		return false
	case "table":
		sc.tableSeen = true
	}
	if sc.template > 0 {
		return false
	}
	sc.pictureChild(t)
	return true
}

// isMathTextIP reports MathML text integration points.
func isMathTextIP(name string) bool {
	switch name {
	case "mi", "mo", "mn", "ms", "mtext":
		return true
	}
	return false
}

// isVoidHTML reports HTML elements the tree builder pops at once (void
// elements, and image, which becomes img).
func isVoidHTML(name string) bool {
	switch name {
	case "area", "base", "basefont", "bgsound", "br", "col", "embed", "frame", "hr", "image", "img", "input",
		"keygen", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func (sc *preloadScanner) pushNS(ns uint8, name string) {
	if len(sc.ns) >= maxScanNS {
		sc.done = true
		return
	}
	sc.ns = append(sc.ns, scanNS{ns, name})
}

// pictureChild records a start tag inside a <picture>: only <source>
// elements may precede the <img> whose sources they are.
func (sc *preloadScanner) pictureChild(t *scanTag) {
	if sc.inPicture && t.name != "source" && t.name != "img" && t.name != "picture" {
		sc.picComplex = true
	}
}

// endTag updates the scanner state for an end tag.
func (sc *preloadScanner) endTag(t *scanTag) {
	if !sc.inHTML() && (t.name == "br" || t.name == "p") {
		for !sc.inHTML() {
			sc.ns = sc.ns[:len(sc.ns)-1]
		}
		if len(sc.ns) > 0 {
			sc.done = true // HTML rules inside an integration point
			return
		}
	}
	if len(sc.ns) > 0 {
		// the current node is foreign (startTag stops at HTML elements
		// in integration points): HTML "any other end tag" in foreign
		// content pops to the nearest open element of that name through
		// foreign elements only; reaching HTML content hands the token
		// to the HTML rules, which the scanner does not simulate
		for i := len(sc.ns) - 1; i >= 0; i-- {
			if sc.ns[i].name == t.name {
				sc.ns = sc.ns[:i]
				return
			}
			if i == 0 || sc.ns[i-1].ns == nsHTMLFrame {
				sc.done = true
				return
			}
		}
		return
	}
	switch t.name {
	case "template":
		if sc.template > 0 {
			sc.template--
		}
	case "picture":
		sc.inPicture, sc.picComplex = false, false
	case "source", "img":
	default:
		if sc.inPicture {
			sc.picComplex = true
		}
	}
}

// breaksOutOfForeign reports start tags that end foreign content (HTML
// "rules for parsing tokens in foreign content").
func breaksOutOfForeign(t *scanTag) bool {
	switch t.name {
	case "b", "big", "blockquote", "body", "br", "center", "code", "dd", "div", "dl", "dt", "em", "embed",
		"h1", "h2", "h3", "h4", "h5", "h6", "head", "hr", "i", "img", "li", "listing", "menu", "meta", "nobr",
		"ol", "p", "pre", "ruby", "s", "small", "span", "strong", "strike", "sub", "sup", "table", "tt", "u",
		"ul", "var":
		return true
	case "font":
		for _, a := range []string{"color", "face", "size"} {
			if _, ok := t.attr(a); ok {
				return true
			}
		}
	}
	return false
}

// scanElement acts on a start tag of an HTML element outside templates.
func (ds *docState) scanElement(sc *preloadScanner, t *scanTag) {
	name := t.name
	if name == "image" {
		name = "img" // the tree builder renames it
	}
	switch name {
	case "base":
		if href, ok := t.attr("href"); ok && !sc.baseSeen {
			if sc.tableSeen {
				// in a table it may be foster-parented ahead of an
				// earlier one in tree order: the base URL is unknown
				sc.done = true
				return
			}
			sc.baseSeen = true
			if !t.exact("href") {
				sc.done = true // the base URL is unknown: nothing can be resolved
				return
			}
			if b, err := netload.Resolve(sc.base, href); err == nil {
				// a base URL the document's policy refuses (base-uri)
				// stays unused (the parser reports it)
				if l := ds.cspList(); l.Empty() || l.CheckRequest(csp.Request{Directive: csp.BaseURI, URL: b}).Allowed {
					sc.base = b
				}
			}
		}
		return
	case "meta":
		if he, ok := t.attr("http-equiv"); ok && strings.EqualFold(strings.TrimSpace(he), "content-security-policy") {
			sc.done = true // see preloadScan: never run ahead of a policy
			return
		}
		if nm, ok := t.attr("name"); ok && strings.EqualFold(strings.TrimSpace(nm), "referrer") {
			content, _ := t.attr("content")
			if !t.exact("content") {
				sc.done = true
				return
			}
			if p := metaReferrerPolicy(content); p != "" {
				sc.refPol = p // (scanRefOK)
			}
		}
		return
	case "picture":
		sc.inPicture, sc.picComplex, sc.sources = true, false, sc.sources[:0]
		return
	case "source":
		if sc.inPicture && len(sc.sources) < 16 && !t.uncertain {
			if !t.exactAll("srcset", "sizes", "media", "type") {
				sc.picComplex = true
				return
			}
			sc.sources = append(sc.sources, scanImgAttrs(t))
		} else if sc.inPicture {
			sc.picComplex = true
		}
		return
	}
	if t.uncertain {
		return
	}
	var href string
	dest := netload.DestScript
	cors := webapi.CORSNone
	prio := -1 // prioFor(dest)
	switch name {
	case "script":
		if !ds.scripting {
			return
		}
		kind := scanScriptKind(t)
		if kind != "classic" && kind != "module" {
			return
		}
		module := kind == "module"
		if _, ok := t.attr("nomodule"); ok && !module {
			return
		}
		src, ok := t.attr("src")
		if !ok || !t.exactAll("src", "type", "language", "crossorigin", "referrerpolicy", "fetchpriority") {
			return
		}
		cors = scanCORS(t)
		if module && cors == webapi.CORSNone {
			cors = webapi.CORSAnonymous
		}
		_, async := t.attr("async")
		_, deferAttr := t.attr("defer")
		prio = prioHigh
		switch {
		case async:
			prio = prioLow
		case deferAttr || module:
			prio = prioMedium
		}
		fp, _ := t.attr("fetchpriority")
		prio = adjustPrio(prio, fp)
		href = src
	case "link":
		if !t.exactAll("rel", "as", "type", "media", "href", "crossorigin", "referrerpolicy") {
			return
		}
		rel, _ := t.attr("rel")
		rel = strings.ToLower(rel)
		if hasToken(rel, "icon") || hasToken(rel, "shortcut") {
			return // linkChanged: not loaded
		}
		if pre := hasToken(rel, "preconnect"); pre || hasToken(rel, "dns-prefetch") {
			// resource hints (hints.go): the connection is warmed while
			// the parser is still behind
			if h, ok := t.attr("href"); ok && strings.TrimSpace(h) != "" {
				if u, err := netload.ResolveEncoding(sc.base, strings.TrimSpace(h), ds.doc.CharacterSet); err == nil {
					ds.startHint(u, pre, scanCORS(t))
				}
			}
		}
		switch {
		case hasToken(rel, "stylesheet") && !hasToken(rel, "alternate"):
			if _, ok := t.attr("disabled"); ok {
				return // linkChanged: a disabled sheet is not fetched
			}
			dest = netload.DestStyle
			if m, _ := t.attr("media"); strings.TrimSpace(m) != "" && !ds.mediaMatches(m) {
				prio = prioLowest // as linkChanged (styles.go sheetPrio)
			}
		case hasToken(rel, "preload"):
			if _, ok := t.attr("imagesrcset"); ok {
				return // the source would be chosen from imagesrcset
			}
			as, _ := t.attr("as")
			typ, hasType := t.attr("type")
			switch strings.ToLower(strings.TrimSpace(as)) {
			case "style":
				dest = netload.DestStyle
				if hasType && !strings.EqualFold(strings.TrimSpace(typ), "text/css") && strings.TrimSpace(typ) != "" {
					return
				}
			case "script":
				dest = netload.DestScript
				if hasType && !isJSType(typ) {
					return
				}
			case "image":
				dest = netload.DestImage
				if hasType && !imageTypeSupported(typ) {
					return
				}
			case "font":
				dest = netload.DestFont
				if hasType && !fontTypeSupported(typ) {
					return
				}
			default:
				return
			}
			if m, _ := t.attr("media"); strings.TrimSpace(m) != "" && !ds.mediaMatches(m) {
				return
			}
		default:
			return
		}
		cors = scanCORS(t)
		if dest == netload.DestFont {
			cors = webapi.CORSAnonymous // fonts are always fetched in CORS mode (webfonts.go)
		}
		href, _ = t.attr("href")
	case "img":
		if !t.exactAll("src", "srcset", "sizes", "loading", "crossorigin", "referrerpolicy") {
			return
		}
		if v, ok := t.attr("loading"); ds.scripting && ok && strings.EqualFold(strings.TrimSpace(v), "lazy") {
			return // lazyimg.go: waits for layout
		}
		if sc.nImg >= maxImagePreloads {
			return
		}
		var srcs []imgSourceAttrs
		if sc.inPicture {
			if sc.picComplex {
				return
			}
			srcs = sc.sources
		}
		u, _ := ds.chooseImageSource(srcs, scanImgAttrs(t), sc.base)
		if u == "" {
			return
		}
		pu, err := netload.ParseURL(u)
		if err != nil || !preloadScheme(pu) || subresourceAllowed(ds.policyURL(), pu) != nil {
			return
		}
		if !ds.scanRefOK(sc, t, pu) {
			return
		}
		sc.nImg++
		ds.scanStart(sc, pu, netload.DestImage, scanCORS(t), prioFor(netload.DestImage), sc.referrerPolicy(t))
		return
	default:
		return
	}
	href = strings.TrimSpace(href)
	if href == "" {
		return
	}
	u, err := netload.ResolveEncoding(sc.base, href, ds.doc.CharacterSet)
	if err != nil || !preloadScheme(u) || subresourceAllowed(ds.policyURL(), u) != nil {
		return
	}
	if prio < 0 {
		prio = prioFor(dest)
	}
	if !ds.scanRefOK(sc, t, u) {
		return
	}
	// a module script's preload is not compiled as a classic script
	// (scripts.go compileWhenFetched)
	ds.preloadNoCompile = name == "script" && scanScriptKind(t) == "module"
	// Content Security Policy (csp.go): the speculative fetch is checked
	// with the element's nonce and parser metadata, silently
	nonce, _ := t.attr("nonce")
	integ, _ := t.attr("integrity")
	ds.withFetchCSP(cspReq{nonce: nonce, integrity: integ, parserInserted: name == "script"}, func() {
		ds.scanStart(sc, u, dest, cors, prio, sc.referrerPolicy(t))
	})
	ds.preloadNoCompile = false
}

func preloadScheme(u *url.URL) bool {
	switch u.Scheme {
	case "http", "https", "file", "data":
		return true
	}
	return false
}

// mediaMatches evaluates a media query list against the document's
// current environment.
func (ds *docState) mediaMatches(m string) bool {
	env := ds.mediaEnv()
	return css.ParseMediaQueryList(m).Matches(&env)
}

// referrerPolicy is the policy of a preload request for t: its
// referrerpolicy attribute, else the document's <meta name=referrer>.
func (sc *preloadScanner) referrerPolicy(t *scanTag) string {
	if v, ok := t.attr("referrerpolicy"); ok {
		if p := attrRefPolicy(v); p != "" { // as the consumer (referrer.go)
			return p
		}
	}
	return sc.refPol
}

// scanRefOK reports whether u may be preloaded with t's referrer policy.
// A policy taken from a speculatively seen <meta name=referrer> is never
// allowed to send more than the default policy would (a <meta> the
// scanner saw where the tree builder does not, such as in text, would
// otherwise leak the page URL cross-origin): such a resource is left to
// its consumer, which fetches it with the policy the parser installs.
func (ds *docState) scanRefOK(sc *preloadScanner, t *scanTag, u *url.URL) bool {
	p := sc.referrerPolicy(t)
	if p == "" || p != sc.refPol || referrerAtLeastDefault(p) || ds.url == nil {
		return true
	}
	if v, ok := t.attr("referrerpolicy"); ok && attrRefPolicy(v) == p {
		return true // the element's own attribute
	}
	return len(netload.ReferrerFor(p, ds.url, u)) <= len(netload.ReferrerFor(netload.PolicyStrictOriginWhenCrossOrigin, ds.url, u))
}

// referrerAtLeastDefault reports referrer policies that never send more
// than strict-origin-when-cross-origin, the default.
func referrerAtLeastDefault(p string) bool {
	switch p {
	case netload.PolicyNoReferrer, netload.PolicySameOrigin, netload.PolicyStrictOrigin, netload.PolicyStrictOriginWhenCrossOrigin:
		return true
	}
	return false
}

// metaReferrerPolicy maps a <meta name=referrer> content value to a
// referrer policy (HTML: including the legacy keywords); "" if invalid.
func metaReferrerPolicy(v string) string {
	// ASCII case-insensitive, no whitespace trimming (as Chromium)
	switch strings.ToLower(v) {
	case "never":
		return netload.PolicyNoReferrer
	case "default":
		return netload.PolicyStrictOriginWhenCrossOrigin
	case "always":
		return netload.PolicyUnsafeURL
	case "origin-when-crossorigin":
		return netload.PolicyOriginWhenCrossOrigin
	}
	if p := netload.ParseReferrerPolicy(v); strings.EqualFold(v, p) {
		return p
	}
	return ""
}

// fontTypeSupported reports font MIME types a font preload may name.
func fontTypeSupported(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "", "font/woff2", "font/woff", "font/ttf", "font/otf", "font/sfnt", "font/collection",
		"application/font-woff", "application/font-woff2", "application/x-font-ttf",
		"application/x-font-otf", "application/font-sfnt":
		return true
	}
	return false
}

// scanScriptKind is scriptKind for a scanned tag.
func scanScriptKind(t *scanTag) string {
	if ty, ok := t.attr("type"); ok {
		tt := strings.ToLower(strings.TrimSpace(ty))
		switch {
		case tt == "module":
			return "module"
		case tt == "importmap":
			return "importmap"
		case tt == "" || isJSType(tt):
			return "classic"
		}
		return ""
	}
	if l, ok := t.attr("language"); ok && strings.TrimSpace(l) != "" {
		if isJSType("text/" + l) {
			return "classic"
		}
		return ""
	}
	return "classic"
}

// scanCORS is webapi.CrossOriginSetting for a scanned tag.
func scanCORS(t *scanTag) webapi.CORSSetting {
	v, ok := t.attr("crossorigin")
	if !ok {
		return webapi.CORSNone
	}
	if strings.EqualFold(strings.TrimSpace(v), "use-credentials") {
		return webapi.CORSUseCredentials
	}
	return webapi.CORSAnonymous
}

// scanImgAttrs is imgSourceAttrsOf for a scanned <img> or <source>.
func scanImgAttrs(t *scanTag) imgSourceAttrs {
	var a imgSourceAttrs
	a.srcset, a.hasSrcset = t.attr("srcset")
	a.sizes, a.hasSizes = t.attr("sizes")
	a.media, _ = t.attr("media")
	// the value becomes a key of ds.srcMedia (sourceMedia): as a
	// substring of the scanned text it kept the whole document source
	// alive with the document
	a.media = strings.Clone(a.media)
	a.typ, a.hasType = t.attr("type")
	a.src, a.hasSrc = t.attr("src")
	return a
}

// ---------------------------------------------------------------------------
// Tokenizer

// scanTag is a start or end tag as the HTML tokenizer emits it.
type scanTag struct {
	name        string // ASCII lower case
	end         bool
	selfClosing bool
	attrs       []scanAttr
	uncertain   bool // more than maxScanAttrs attributes
}

type scanAttr struct {
	name, val string
	exact     bool // val is the value the tokenizer produces
}

// attr returns an attribute's value (the first of duplicates, as the
// tokenizer keeps).
func (t *scanTag) attr(name string) (string, bool) {
	for i := range t.attrs {
		if t.attrs[i].name == name {
			return t.attrs[i].val, true
		}
	}
	return "", false
}

// exact reports whether attribute name is absent or decoded exactly.
func (t *scanTag) exact(name string) bool {
	for i := range t.attrs {
		if t.attrs[i].name == name {
			return t.attrs[i].exact
		}
	}
	return true
}

func (t *scanTag) exactAll(names ...string) bool {
	for _, n := range names {
		if !t.exact(n) {
			return false
		}
	}
	return true
}

func (t *scanTag) add(name, raw string, quotedOrUnquoted bool) {
	for i := range t.attrs {
		if t.attrs[i].name == name {
			return // duplicate: dropped
		}
	}
	if len(t.attrs) >= maxScanAttrs {
		t.uncertain = true
		return
	}
	a := scanAttr{name: name, exact: true}
	if quotedOrUnquoted {
		a.val, a.exact = decodeAttrValue(raw)
	}
	t.attrs = append(t.attrs, a)
}

func isASCIIAlphaByte(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isASCIIAlnumByte(c byte) bool { return isASCIIAlphaByte(c) || c >= '0' && c <= '9' }

// isScanSpace: the tokenizer's whitespace (CR is normalized to LF before
// tokenizing).
func isScanSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// readScanTag tokenizes the tag at s[i] ('<' followed by an ASCII letter,
// or "</" and a letter). next is the offset after its '>'; ok is false
// if the tag does not end within s. The attributes are appended to buf.
func readScanTag(s string, i int, buf []scanAttr) (t scanTag, next int, ok bool) {
	t.attrs = buf
	j := i + 1
	if s[j] == '/' {
		t.end = true
		j++
	}
	k := j
	for k < len(s) && !isScanSpace(s[k]) && s[k] != '/' && s[k] != '>' {
		k++
	}
	if k >= len(s) {
		return t, 0, false
	}
	t.name = asciiLower(s[j:k])
	j = k
	for {
		// before attribute name
		for j < len(s) && isScanSpace(s[j]) {
			j++
		}
		if j >= len(s) {
			return t, 0, false
		}
		switch s[j] {
		case '>':
			return t, j + 1, true
		case '/':
			// self-closing start tag
			j++
			if j >= len(s) {
				return t, 0, false
			}
			if s[j] == '>' {
				t.selfClosing = true
				return t, j + 1, true
			}
			continue
		}
		// attribute name (a leading '=' is part of it)
		ns := j
		j++
		for j < len(s) && !isScanSpace(s[j]) && s[j] != '/' && s[j] != '>' && s[j] != '=' {
			j++
		}
		name := asciiLower(s[ns:j])
		// after attribute name
		for j < len(s) && isScanSpace(s[j]) {
			j++
		}
		if j >= len(s) {
			return t, 0, false
		}
		if s[j] != '=' {
			t.add(name, "", false)
			continue
		}
		j++
		// before attribute value
		for j < len(s) && isScanSpace(s[j]) {
			j++
		}
		if j >= len(s) {
			return t, 0, false
		}
		switch q := s[j]; q {
		case '"', '\'':
			e := strings.IndexByte(s[j+1:], q)
			if e < 0 {
				return t, 0, false
			}
			t.add(name, s[j+1:j+1+e], true)
			j += e + 2 // after attribute value (quoted): handled as before attribute name
		case '>':
			t.add(name, "", false)
			return t, j + 1, true
		default:
			e := j
			for e < len(s) && !isScanSpace(s[e]) && s[e] != '>' {
				e++
			}
			if e >= len(s) {
				return t, 0, false
			}
			t.add(name, s[j:e], true)
			j = e
		}
	}
}

// skipMarkupDecl skips the construct at s[i:] ("<!..."): a comment, a
// DOCTYPE or bogus comment (up to the first '>'), or in foreign content a
// CDATA section. It returns the offset after it, or false if it does not
// end within s.
func skipMarkupDecl(s string, i int, foreign bool) (int, bool) {
	rest := s[i+2:]
	if len(rest) < 2 && strings.HasPrefix("--", rest) || foreign && len(rest) < 7 && strings.HasPrefix("[CDATA[", rest) {
		return 0, false // cannot tell yet
	}
	switch {
	case strings.HasPrefix(rest, "--"):
		j := i + 4
		if j >= len(s) {
			return 0, false
		}
		if s[j] == '>' { // <!-->
			return j + 1, true
		}
		if strings.HasPrefix(s[j:], "->") { // <!--->
			return j + 2, true
		}
		for k := j; k < len(s); {
			d := strings.Index(s[k:], "--")
			if d < 0 {
				return 0, false
			}
			k += d + 2
			for k < len(s) && s[k] == '-' {
				k++
			}
			if k >= len(s) {
				return 0, false
			}
			if s[k] == '>' {
				return k + 1, true
			}
			if s[k] == '!' {
				if k+1 >= len(s) {
					return 0, false
				}
				if s[k+1] == '>' {
					return k + 2, true
				}
			}
		}
		return 0, false
	case foreign && strings.HasPrefix(rest, "[CDATA["):
		e := strings.Index(rest[7:], "]]>")
		if e < 0 {
			return 0, false
		}
		return i + 2 + 7 + e + 3, true
	}
	e := strings.IndexByte(s[i:], '>')
	if e < 0 {
		return 0, false
	}
	return i + e + 1, true
}

// Raw text kinds of the tokenizer states the tree builder switches to.
const (
	rawNone = iota
	rawText // RCDATA or RAWTEXT: ends at the appropriate end tag
	rawScript
	rawPlaintext
)

func rawTextKind(name string, scripting bool) int {
	switch name {
	case "title", "textarea", "style", "xmp", "iframe", "noembed", "noframes":
		return rawText
	case "noscript":
		if scripting {
			return rawText
		}
	case "script":
		return rawScript
	case "plaintext":
		return rawPlaintext
	}
	return rawNone
}

// endTagAt reports whether s[i:] starts with the appropriate end tag
// "</name" followed by whitespace, '/' or '>'. more is true when s ends
// before that can be decided.
func endTagAt(s string, i int, name string) (match, more bool) {
	p := i + 2 // s[i:p] is "</"
	n := p + len(name)
	if n >= len(s) {
		return false, foldPrefixOf(s[p:], name)
	}
	if !hasPrefixFold(s[p:], name) {
		return false, false
	}
	c := s[n]
	return isScanSpace(c) || c == '/' || c == '>', false
}

// foldPrefixOf reports whether part is a prefix of name (ASCII lower
// case), ignoring ASCII case.
func foldPrefixOf(part, name string) bool {
	return len(part) <= len(name) && hasPrefixFold(part, name[:len(part)])
}

// rawTextEnd returns the offset of the end tag that closes RCDATA or
// RAWTEXT text starting at i, or -1 if it is not within s.
func rawTextEnd(s string, i int, name string) int {
	for {
		k := strings.Index(s[i:], "</")
		if k < 0 {
			return -1
		}
		i += k
		match, more := endTagAt(s, i, name)
		if match {
			return i
		}
		if more {
			return -1
		}
		i += 2
	}
}

// scriptDataEnd returns the offset of the end tag that closes script data
// starting at i (HTML script data, escaped and double-escaped states), or
// -1 if it is not within s.
func scriptDataEnd(s string, i int) int {
	const (
		data = iota
		esc
		escDash
		escDashDash
		dbl
		dblDash
		dblDashDash
	)
	// tagNameAt reports "<script" (or "</script" when end) followed by a
	// tag name delimiter at s[k:].
	tagAt := func(k int, end bool) (match, more bool) {
		p := k + 1
		if end {
			if p >= len(s) {
				return false, true
			}
			if s[p] != '/' {
				return false, false
			}
			p++
		}
		if len(s)-p <= len("script") {
			return false, foldPrefixOf(s[p:], "script")
		}
		if !hasPrefixFold(s[p:], "script") {
			return false, false
		}
		c := s[p+len("script")]
		return isScanSpace(c) || c == '/' || c == '>', false
	}
	st := data
	for k := i; k < len(s); k++ {
		c := s[k]
		switch st {
		case data:
			if c == '<' {
				m, more := tagAt(k, true)
				if more {
					return -1
				}
				if m {
					return k
				}
				if k+4 > len(s) && strings.HasPrefix("<!--", s[k:]) {
					return -1
				}
				if strings.HasPrefix(s[k:], "<!--") {
					st = escDashDash
					k += 3
				}
			}
		case esc, escDash, escDashDash:
			switch {
			case c == '-':
				if st == esc {
					st = escDash
				} else {
					st = escDashDash
				}
			case c == '<':
				m, more := tagAt(k, true)
				if more {
					return -1
				}
				if m {
					return k
				}
				st = esc
				if m, more := tagAt(k, false); more {
					return -1
				} else if m {
					st = dbl
					k += len("<script")
				}
			case c == '>' && st == escDashDash:
				st = data
			default:
				st = esc
			}
		default: // double escaped
			switch {
			case c == '-':
				if st == dbl {
					st = dblDash
				} else {
					st = dblDashDash
				}
			case c == '<':
				st = dbl
				if m, more := tagAt(k, true); more {
					return -1
				} else if m {
					st = esc
					k += len("</script")
				}
			case c == '>' && st == dblDashDash:
				st = data
			default:
				st = dbl
			}
		}
	}
	return -1
}

// hasPrefixFold reports whether s starts with lower (ASCII lower case),
// ignoring ASCII case.
func hasPrefixFold(s, lower string) bool {
	if len(s) < len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// asciiLower lowercases ASCII letters only, so offsets into the result
// are offsets into s (strings.ToLower may change the length of non-ASCII
// text).
func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if c := b[j]; c >= 'A' && c <= 'Z' {
					b[j] = c + ('a' - 'A')
				}
			}
			return string(b)
		}
	}
	return s
}

// legacyRefs are named character references the tokenizer decodes in
// attribute values without a trailing ';' (a subset of the legacy list;
// a reference whose legacy status is unknown makes the value inexact).
var legacyRefs = map[string]bool{
	"amp": true, "AMP": true, "lt": true, "LT": true, "gt": true, "GT": true, "quot": true, "QUOT": true,
	"nbsp": true, "copy": true, "COPY": true, "reg": true, "REG": true,
}

// decodeAttrValue decodes the character references of an attribute
// value as the tokenizer does (and its newline normalization). exact is
// false when a reference cannot be decoded with certainty here.
func decodeAttrValue(raw string) (string, bool) {
	if !strings.ContainsAny(raw, "&\r\x00") {
		return raw, true
	}
	var b strings.Builder
	exact := true
	for i := 0; i < len(raw); {
		c := raw[i]
		switch c {
		case '\r':
			b.WriteByte('\n')
			i++
			if i < len(raw) && raw[i] == '\n' {
				i++
			}
			continue
		case 0:
			b.WriteString("\uFFFD")
			i++
			continue
		case '&':
		default:
			b.WriteByte(c)
			i++
			continue
		}
		j := i + 1
		if j < len(raw) && raw[j] == '#' {
			// numeric character reference
			k := j + 1
			hex := k < len(raw) && (raw[k] == 'x' || raw[k] == 'X')
			if hex {
				k++
			}
			ds := k
			v := 0
			for k < len(raw) {
				d := -1
				switch ch := raw[k]; {
				case ch >= '0' && ch <= '9':
					d = int(ch - '0')
				case hex && ch|0x20 >= 'a' && ch|0x20 <= 'f':
					d = int(ch|0x20-'a') + 10
				}
				if d < 0 {
					break
				}
				if hex {
					v = v*16 + d
				} else {
					v = v*10 + d
				}
				if v > 0x10FFFF {
					v = 0x110000
				}
				k++
			}
			if k == ds { // no digits: not a reference
				b.WriteString(raw[i:k])
				i = k
				continue
			}
			if k < len(raw) && raw[k] == ';' {
				k++
			}
			switch {
			case v == 0 || v > 0x10FFFF || v >= 0xD800 && v <= 0xDFFF:
				b.WriteString("\uFFFD")
			case v >= 0x80 && v <= 0x9F:
				exact = false // windows-1252 replacement table
				b.WriteRune(rune(v))
			default:
				b.WriteRune(rune(v))
			}
			i = k
			continue
		}
		k := j
		for k < len(raw) && isASCIIAlnumByte(raw[k]) {
			k++
		}
		run := raw[j:k]
		if run == "" {
			b.WriteByte('&')
			i++
			continue
		}
		repl, known := htmlp.LookupNamedReference(run)
		switch {
		case k < len(raw) && raw[k] == ';':
			if known {
				b.WriteString(repl)
				i = k + 1
				continue
			}
		case !known, k < len(raw) && raw[k] == '=':
			// not decoded in an attribute value
		case legacyRefs[run]:
			b.WriteString(repl)
			i = k
			continue
		default:
			exact = false // decoded only if run is a legacy name
		}
		b.WriteString(raw[i:k])
		i = k
	}
	return b.String(), exact
}
