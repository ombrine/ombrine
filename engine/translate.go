package engine

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"browser/dom"
	"browser/internal/geom"
)

// In-page translation (the AI assistant's "Translate this page"; the UI
// drives it from ui/translate.go and assistant/translate.go talks to the
// model).
//
// The engine side collects the text to translate from the top-level
// document, hands it out in batches, writes the translations back and
// restores the originals:
//
//   - Text is grouped into blocks: a run of inline content (text and
//     inline elements such as a, b, em, span) between block boundaries.
//     A block's source marks inline element boundaries with numbered
//     placeholders, <gN>…</gN> around an inline element's content and
//     <xN/> for inline content that is kept as it is (br, img, inline
//     code), so the translation can keep links and emphasis. Translatable
//     attributes (alt, title, placeholder, aria-label, the value of
//     input buttons) are blocks of their own.
//   - Never collected: script, style, noscript, template, code, pre, kbd,
//     samp, textarea, SVG and MathML content, frames, translate="no" and
//     class="notranslate" subtrees, contenteditable content, form field
//     values (only the value attribute of input buttons), password fields.
//   - A translation only ever changes the data of existing text nodes and
//     the values of those attributes: plain text, never markup (the model's
//     output can't become elements or script). When its placeholders come
//     back in the same order the text is split over the original text
//     nodes; otherwise the whole block goes into one text node and the
//     block's other text nodes are emptied (elements are never moved,
//     added or removed).
//   - The originals are kept, so "Show original" puts them back at once and
//     "Show translation" re-applies the stored translations. A text node or
//     attribute the page changes afterwards belongs to the page again.
//   - While a translation is shown a document mutation observer notes new
//     or changed content and calls the UI's watch function, debounced, so
//     it can translate it. Translations are cached per document by source
//     text, so a block the page re-creates unchanged is not sent again.
//   - Bounded: nodes visited per scan, blocks per document, characters per
//     block, text nodes and placeholders per block, the cache, and the
//     rate of watch calls. The state belongs to the document: a navigation
//     ends it (the next document starts untranslated).
//
// Pages can't see or start a translation: nothing is added to the DOM (no
// class, attribute or event), only the text changes, as with any browser
// translation.

// Bounds of a document's translation.
const (
	xlMaxVisit      = 200000 // nodes visited per scan
	xlMaxDepth      = 256    // element depth walked
	xlMaxBlocks     = 5000   // blocks collected per document
	xlMaxBlockChars = 4000   // longer blocks are left untranslated
	xlMaxSlots      = 128    // text nodes of a block with placeholders
	xlMaxTags       = 64     // placeholders per block
	xlMaxTagDepth   = 8      // nested inline elements with placeholders
	xlMaxNodes      = 60000  // text nodes remembered (disconnected ones are pruned)
	xlCacheBytes    = 4 << 20
	xlCacheEntries  = 20000
	xlDebounce      = 700 * time.Millisecond
	xlMinNotify     = 1500 * time.Millisecond
	xlLangSample    = 6000 // bytes of text the language detector reads
)

// TranslateBlock is one piece of text to translate.
type TranslateBlock struct {
	ID int
	// Text is the source: plain text with placeholders (<gN>…</gN> around
	// inline elements, <xN/> for kept inline content) unless Plain.
	Text string
	// Plain: the text has no placeholders (an attribute, a block too
	// complex for them, or text that looks like one).
	Plain bool
	// InView: the block is in or near the viewport.
	InView bool
}

// TranslateBatch is the next blocks of the document to translate.
type TranslateBatch struct {
	Doc    uint64 // the document's generation
	Blocks []TranslateBlock
	// Pending counts the blocks still waiting after this batch; Done the
	// blocks translated so far (from the model or the cache); Failed the
	// blocks that got no translation.
	Pending, Done, Failed int
	// Err says why nothing can be translated ("" otherwise): the page
	// changed, or it may not be translated.
	Err string
}

// TranslatePageInfo describes the current document for translation.
type TranslatePageInfo struct {
	Doc uint64 // the document's generation
	URL string
	// Allowed: an http(s) web page (never a browser page, a local file, an
	// error page, view-source or the PDF viewer).
	Allowed bool
	// Lang is the page's language as a BCP 47 tag ("" unknown); LangFrom
	// says where it comes from: "html" (the lang attribute), "meta", "header"
	// (Content-Language) or "detected" (the text).
	Lang, LangFrom string
	// Active: a translation of this document is shown or kept; Original:
	// the original is shown.
	Active, Original bool
	// Loaded: the document's load event fired.
	Loaded bool
}

// xlDoc is a document's translation state (docState.xl).
type xlDoc struct {
	contentLang string   // Content-Language of the response (first tag)
	st          *xlState // nil: not translating
	lastID      int      // the last block id handed out (ids never repeat in a document)
}

type xlState struct {
	nodes  map[*dom.Node]*xlText
	attrs  map[xlAttrKey]*xlText
	flying map[int]*xlBlock // blocks handed out, waiting for TranslateApply
	queue  []*xlBlock       // collected, not handed out yet
	nextID int

	cache      map[string]string // source -> translation
	cacheBytes int

	lang, langFrom string // the page language when the translation started

	original bool // the originals are shown
	applying bool // our own mutations (the observer ignores them)
	dirty    bool // the page changed since the last scan
	recheck  bool // a scan skipped a block in flight
	blocks   int  // blocks collected so far (xlMaxBlocks)
	done     int
	failed   int

	notify        func()
	notifyPending bool
	lastNotify    time.Time
	unobs         func()
}

type xlAttrKey struct {
	el   *dom.Node
	name string
}

// xlText is a text node or attribute value the translation knows.
type xlText struct {
	orig   string // the page's text
	tr     string // the translation (when has)
	has    bool
	busy   bool // in a queued or flying block
	fly    bool // in a flying block (handed out, not applied yet)
	failed bool // its block got no translation
}

// xlTok is a placeholder of a block's source.
type xlTok struct {
	kind byte // 'o' <gN>, 'c' </gN>, 'x' <xN/>
	n    int
}

type xlBlock struct {
	id    int
	el    *dom.Node // for the viewport check
	src   string
	plain bool
	toks  []xlTok
	gaps  [][]*dom.Node // text nodes between placeholders (len(toks)+1)
	slots []*dom.Node   // every text node, in order
	cur   []string      // their data when collected
	// attribute blocks
	attrName, attrCur string
	attrNode          *dom.Node
	inView            bool
	rank              int     // 0 in view, 1 rendered, 2 not rendered
	dist              float64 // distance to the viewport (rank 1)
}

// ---------------------------------------------------------------------------
// Page API (goroutine-safe; callbacks run on the page goroutine)

// TranslateInfo calls fn with the current document's translation facts
// (a zero value when the page is closed).
func (p *Page) TranslateInfo(fn func(TranslatePageInfo)) {
	if fn == nil {
		return
	}
	if !p.post("user-interaction", func() {
		var info TranslatePageInfo
		p.safely("TranslateInfo", func() { info = p.xlInfo() })
		fn(info)
	}) {
		fn(TranslatePageInfo{})
	}
}

// TranslateNext starts (or continues) the translation of document doc and
// calls fn with its next blocks, those in or near the viewport first, at
// most maxBlocks of them and maxChars characters of source. Blocks whose
// source is in the document's cache are translated at once and not
// returned. While the original is shown no blocks are returned.
func (p *Page) TranslateNext(doc uint64, maxBlocks, maxChars int, fn func(TranslateBatch)) {
	if fn == nil {
		return
	}
	if !p.post("user-interaction", func() {
		b := TranslateBatch{Doc: doc, Err: "the page was closed"}
		p.safely("TranslateNext", func() { b = p.xlNext(doc, maxBlocks, maxChars) })
		fn(b)
	}) {
		fn(TranslateBatch{Doc: doc, Err: "the page was closed"})
	}
}

// TranslateApply writes the translations of blocks handed out by
// TranslateNext (block id -> translated text, placeholders included);
// blocks of failed get none and are not handed out again. fn (may be nil)
// gets the counts.
func (p *Page) TranslateApply(doc uint64, tr map[int]string, failed []int, fn func(TranslateBatch)) {
	if !p.post("user-interaction", func() {
		b := TranslateBatch{Doc: doc, Err: "the page was closed"}
		p.safely("TranslateApply", func() { b = p.xlApply(doc, tr, failed) })
		if fn != nil {
			fn(b)
		}
	}) && fn != nil {
		fn(TranslateBatch{Doc: doc, Err: "the page was closed"})
	}
}

// TranslateShow shows the original text of document doc (original) or
// its translation again.
func (p *Page) TranslateShow(doc uint64, original bool) {
	p.post("user-interaction", func() {
		p.safely("TranslateShow", func() {
			if ds := p.xlDocOf(doc); ds != nil && ds.xl.st != nil {
				ds.xlShow(original)
			}
		})
	})
}

// TranslateStop restores the original text of document doc and forgets
// its translation.
func (p *Page) TranslateStop(doc uint64) {
	p.post("user-interaction", func() {
		p.safely("TranslateStop", func() {
			if ds := p.xlDocOf(doc); ds != nil {
				ds.xlStop()
			}
		})
	})
}

// TranslateRetry makes the blocks of document doc that got no
// translation candidates again (the UI's "Try again").
func (p *Page) TranslateRetry(doc uint64) {
	p.post("user-interaction", func() {
		ds := p.xlDocOf(doc)
		if ds == nil || ds.xl.st == nil {
			return
		}
		st := ds.xl.st
		for n, t := range st.nodes {
			if t.failed {
				t.failed = false
				if !t.has && !t.busy {
					delete(st.nodes, n)
				}
			}
		}
		for k, t := range st.attrs {
			if t.failed {
				t.failed = false
				if !t.has && !t.busy {
					delete(st.attrs, k)
				}
			}
		}
		st.failed = 0
		st.dirty = true
	})
}

// TranslateWatch sets the function called (on the page goroutine,
// debounced, at most every 1.5 s) when content to translate appears or
// changes in document doc while its translation is shown. nil stops it.
func (p *Page) TranslateWatch(doc uint64, fn func()) {
	p.post("user-interaction", func() {
		ds := p.xlDocOf(doc)
		if ds == nil {
			return
		}
		if ds.xl.st == nil && fn != nil && ds.xlAllowed() == "" {
			ds.xlStart()
		}
		if ds.xl.st != nil {
			ds.xl.st.notify = fn
		}
	})
}

// ---------------------------------------------------------------------------
// Loop goroutine

// xlDocOf returns the current top-level document if its generation is
// doc.
func (p *Page) xlDocOf(doc uint64) *docState {
	ds := p.cur
	if ds == nil || ds.gen != doc || ds.doc == nil || ds.unloaded {
		return nil
	}
	return ds
}

func (p *Page) xlInfo() TranslatePageInfo {
	ds := p.cur
	if ds == nil || ds.doc == nil {
		return TranslatePageInfo{}
	}
	info := TranslatePageInfo{Doc: ds.gen, URL: ds.urlString(), Loaded: ds.loadFired}
	info.Allowed = ds.xlAllowed() == ""
	if st := ds.xl.st; st != nil {
		info.Active, info.Original = true, st.original
		// the text is translated now: the language found before stays
		info.Lang, info.LangFrom = st.lang, st.langFrom
	}
	if info.Allowed && info.Lang == "" {
		info.Lang, info.LangFrom = ds.xlPageLang()
	}
	return info
}

// xlAllowed says why ds may not be translated ("" if it may).
func (ds *docState) xlAllowed() string {
	switch {
	case ds == nil || ds.doc == nil || ds.unloaded:
		return "the page is not loaded"
	case ds.parent != nil:
		return "frames are not translated"
	case agentInternal(ds):
		return "browser pages are not translated"
	case ds.pdf != nil:
		return "the PDF viewer is not translated"
	case ds.bf.errorPage:
		return "error pages are not translated"
	}
	if !xlWebURL(ds.url) {
		return "only web pages are translated"
	}
	return ""
}

func xlWebURL(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (p *Page) xlNext(doc uint64, maxBlocks, maxChars int) TranslateBatch {
	b := TranslateBatch{Doc: doc}
	ds := p.xlDocOf(doc)
	if ds == nil {
		b.Err = "the page changed"
		return b
	}
	if why := ds.xlAllowed(); why != "" {
		b.Err = why
		return b
	}
	st := ds.xlStart()
	maxBlocks = min(max(maxBlocks, 1), 200)
	maxChars = min(max(maxChars, 100), 64<<10)
	if !st.original {
		if st.dirty || st.queue == nil {
			ds.xlScan()
		}
		ds.xlRank()
		chars := 0
		var keep []*xlBlock
		for _, bl := range st.queue {
			if len(b.Blocks) >= maxBlocks || chars+len(bl.src) > maxChars && len(b.Blocks) > 0 {
				keep = append(keep, bl)
				continue
			}
			if !ds.xlStillSame(bl) {
				ds.xlRelease(bl)
				st.dirty = true
				continue
			}
			chars += len(bl.src)
			st.flying[bl.id] = bl
			ds.xlMark(bl, func(t *xlText) { t.fly = true })
			b.Blocks = append(b.Blocks, TranslateBlock{ID: bl.id, Text: bl.src, Plain: bl.plain || bl.attrNode != nil, InView: bl.inView})
		}
		st.queue = keep
		if st.queue == nil {
			st.queue = []*xlBlock{}
		}
	}
	b.Pending, b.Done, b.Failed = len(st.queue), st.done, st.failed
	return b
}

// xlStart returns ds's translation state, making it (and its mutation
// observer) on first use.
func (ds *docState) xlStart() *xlState {
	if st := ds.xl.st; st != nil {
		return st
	}
	st := &xlState{
		nodes:  map[*dom.Node]*xlText{},
		attrs:  map[xlAttrKey]*xlText{},
		flying: map[int]*xlBlock{},
		cache:  map[string]string{},
	}
	st.lang, st.langFrom = ds.xlPageLang()
	st.nextID = ds.xl.lastID
	ds.xl.st = st
	st.unobs = ds.doc.AddObserver(func(r dom.MutationRecord) { ds.xlMutation(st, r) })
	return st
}

// xlStop restores the originals and drops the state.
func (ds *docState) xlStop() {
	st := ds.xl.st
	if st == nil {
		return
	}
	ds.xlShow(true)
	if st.unobs != nil {
		st.unobs()
	}
	st.notify = nil
	ds.xl.lastID = max(ds.xl.lastID, st.nextID)
	ds.xl.st = nil
}

// xlMutation notes changes the page makes while a translation is kept.
func (ds *docState) xlMutation(st *xlState, r dom.MutationRecord) {
	if st.applying || ds.xl.st != st {
		return
	}
	switch r.Type {
	case dom.MutationChildList:
		if len(r.AddedNodes) == 0 {
			return
		}
	case dom.MutationCharacterData:
	case dom.MutationAttributes:
		if r.AttributeNamespace != "" || !xlAttrName(r.AttributeName) {
			return
		}
	}
	st.dirty = true
	ds.xlScheduleNotify(st)
}

// xlScheduleNotify calls st.notify after the debounce delay (and at
// least xlMinNotify after the last call).
func (ds *docState) xlScheduleNotify(st *xlState) {
	if st.notify == nil || st.notifyPending || st.original {
		return
	}
	st.notifyPending = true
	d := xlDebounce
	if w := xlMinNotify - time.Since(st.lastNotify); w > d {
		d = w
	}
	time.AfterFunc(d, func() {
		ds.p.post("user-interaction", func() {
			st.notifyPending = false
			if ds.xl.st != st || !st.dirty || st.original || st.notify == nil || ds.unloaded {
				return
			}
			st.lastNotify = time.Now()
			f := st.notify
			ds.p.safely("translate watch", f)
		})
	})
}

// xlShow puts back the originals (original) or the translations.
func (ds *docState) xlShow(original bool) {
	st := ds.xl.st
	if st == nil || st.original == original {
		return
	}
	st.original = original
	st.applying = true
	defer func() { st.applying = false }()
	for n, t := range st.nodes {
		if !t.has {
			continue
		}
		from, to := t.tr, t.orig
		if !original {
			from, to = t.orig, t.tr
		}
		if n.Data == from && from != to {
			n.SetData(to)
		} else if n.Data != from && n.Data != to {
			delete(st.nodes, n) // the page changed it: its text now
		}
	}
	for k, t := range st.attrs {
		if !t.has {
			continue
		}
		from, to := t.tr, t.orig
		if !original {
			from, to = t.orig, t.tr
		}
		v, ok := k.el.GetAttribute(k.name)
		switch {
		case ok && v == from && from != to:
			k.el.SetAttribute(k.name, to)
		case !ok || v != to:
			delete(st.attrs, k)
		}
	}
	if !original && st.dirty {
		ds.xlScheduleNotify(st)
	}
}

// xlApply writes translations of flying blocks.
func (p *Page) xlApply(doc uint64, tr map[int]string, failed []int) TranslateBatch {
	b := TranslateBatch{Doc: doc}
	ds := p.xlDocOf(doc)
	if ds == nil || ds.xl.st == nil {
		b.Err = "the page changed"
		return b
	}
	st := ds.xl.st
	for _, id := range failed {
		if bl := st.flying[id]; bl != nil {
			delete(st.flying, id)
			ds.xlFail(bl)
		}
	}
	// in id order (a deterministic result)
	ids := make([]int, 0, len(tr))
	for id := range tr {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		bl := st.flying[id]
		if bl == nil {
			continue
		}
		delete(st.flying, id)
		if !ds.xlStillSame(bl) {
			ds.xlRelease(bl)
			st.dirty = true
			continue
		}
		t := xlCutTranslation(tr[id], bl.src)
		if strings.TrimSpace(t) == "" && strings.TrimSpace(xlStripTags(bl.src)) != "" {
			ds.xlFail(bl)
			continue
		}
		ds.xlWrite(bl, t)
		ds.xlCachePut(bl.src, t)
	}
	if st.recheck && len(st.flying) == 0 {
		st.recheck = false
		st.dirty = true
	}
	if st.dirty {
		ds.xlScheduleNotify(st)
	}
	b.Pending, b.Done, b.Failed = len(st.queue), st.done, st.failed
	return b
}

// xlCutTranslation bounds a translation's size by its source's (a model
// can't make a page grow without bound) and drops control characters.
func xlCutTranslation(t, src string) string {
	if limit := 4*len(src) + 256; len(t) > limit {
		for limit > 0 && !utf8.RuneStart(t[limit]) {
			limit--
		}
		t = t[:limit]
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r == utf8.RuneError {
			return -1
		}
		return r
	}, t)
}

// xlMark calls f for the state of each text node (or the attribute) of
// bl.
func (ds *docState) xlMark(bl *xlBlock, f func(*xlText)) {
	st := ds.xl.st
	for _, n := range bl.slots {
		if t := st.nodes[n]; t != nil {
			f(t)
		}
	}
	if bl.attrNode != nil {
		if t := st.attrs[xlAttrKey{bl.attrNode, bl.attrName}]; t != nil {
			f(t)
		}
	}
}

func (ds *docState) xlFail(bl *xlBlock) {
	ds.xl.st.failed++
	ds.xlMark(bl, func(t *xlText) { t.busy, t.fly, t.failed = false, false, true })
}

// xlRelease forgets a block whose text changed before it was written.
func (ds *docState) xlRelease(bl *xlBlock) {
	st := ds.xl.st
	for _, n := range bl.slots {
		if t := st.nodes[n]; t != nil && t.busy {
			t.busy, t.fly = false, false
			if !t.has {
				delete(st.nodes, n)
			}
		}
	}
	if bl.attrNode != nil {
		k := xlAttrKey{bl.attrNode, bl.attrName}
		if t := st.attrs[k]; t != nil && t.busy {
			t.busy, t.fly = false, false
			if !t.has {
				delete(st.attrs, k)
			}
		}
	}
}

// xlStillSame reports whether a block's text is what it was when
// collected.
func (ds *docState) xlStillSame(bl *xlBlock) bool {
	if bl.attrNode != nil {
		v, ok := bl.attrNode.GetAttribute(bl.attrName)
		return ok && v == bl.attrCur && bl.attrNode.IsConnected()
	}
	for i, n := range bl.slots {
		if n.Data != bl.cur[i] || n.Parent == nil {
			return false
		}
	}
	return len(bl.slots) > 0 && bl.slots[0].IsConnected()
}

// xlWrite applies translation t of block bl (and shows it unless the
// originals are shown).
func (ds *docState) xlWrite(bl *xlBlock, t string) {
	st := ds.xl.st
	st.done++
	st.applying = true
	defer func() { st.applying = false }()
	if bl.attrNode != nil {
		k := xlAttrKey{bl.attrNode, bl.attrName}
		x := st.attrs[k]
		if x == nil {
			return
		}
		x.busy, x.fly, x.failed, x.has = false, false, false, true
		x.tr = strings.TrimSpace(t)
		if !st.original {
			bl.attrNode.SetAttribute(bl.attrName, x.tr)
		}
		return
	}
	parts := xlSplit(bl, t)
	for i, n := range bl.slots {
		x := st.nodes[n]
		if x == nil {
			continue
		}
		x.busy, x.fly, x.failed, x.has = false, false, false, true
		x.tr = parts[i]
		if !st.original && n.Data != x.tr {
			n.SetData(x.tr)
		}
	}
}

// ---------------------------------------------------------------------------
// Collecting blocks

// xlScan walks the document and queues the blocks that are not
// translated (new, or changed by the page), dropping the previous queue.
func (ds *docState) xlScan() {
	st := ds.xl.st
	for _, bl := range st.queue {
		ds.xlRelease(bl)
	}
	st.queue = []*xlBlock{}
	st.dirty = false
	if len(st.nodes) > xlMaxNodes {
		for n, t := range st.nodes {
			if !t.busy && !n.IsConnected() {
				delete(st.nodes, n)
			}
		}
		for k, t := range st.attrs {
			if !t.busy && !k.el.IsConnected() {
				delete(st.attrs, k)
			}
		}
	}
	root := ds.doc.Body()
	if root == nil {
		root = ds.doc.DocumentElement()
	}
	if root == nil {
		return
	}
	w := &xlWalker{ds: ds, st: st}
	w.container(root, 0)
}

type xlWalker struct {
	ds     *docState
	st     *xlState
	visits int
	// the inline run being built
	run []*dom.Node
}

func (w *xlWalker) full() bool {
	return w.visits >= xlMaxVisit || w.st.blocks >= xlMaxBlocks
}

// xlSkip: elements whose subtree is never translated.
func xlSkip(n *dom.Node) bool {
	if n.Namespace != dom.NamespaceHTML {
		return true // SVG, MathML and other content
	}
	switch n.LocalName {
	case "script", "style", "noscript", "template", "code", "pre", "kbd", "samp", "textarea",
		"iframe", "frame", "frameset", "object", "embed", "canvas", "video", "audio", "head",
		"select", "datalist", "math", "svg", "xmp", "listing", "plaintext":
		return true
	}
	return xlNoTranslate(n)
}

// xlNoTranslate: translate="no", class="notranslate" and contenteditable
// elements (neither their content nor their attributes are translated).
func xlNoTranslate(n *dom.Node) bool {
	if v, ok := n.GetAttribute("translate"); ok && strings.EqualFold(strings.TrimSpace(v), "no") {
		return true
	}
	if v, ok := n.GetAttribute("contenteditable"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "true", "plaintext-only":
			return true
		}
	}
	return n.HasClass("notranslate")
}

// xlInline: phrasing elements that stay inside a block.
func xlInline(n *dom.Node) bool {
	if n.Namespace != dom.NamespaceHTML {
		return true // inline SVG/MathML: kept as it is
	}
	switch n.LocalName {
	case "a", "abbr", "b", "bdi", "bdo", "cite", "data", "dfn", "em", "i", "mark", "q", "s", "small",
		"span", "strong", "sub", "sup", "time", "u", "font", "big", "tt", "del", "ins", "label",
		"nobr", "acronym", "strike", "var", "ruby", "rb", "rt", "rp", "br", "wbr", "img", "code",
		"kbd", "samp", "input", "select", "textarea", "output", "meter", "progress", "picture",
		"svg", "math", "canvas", "video", "audio", "iframe", "embed", "object", "slot":
		return true
	}
	return false
}

// container walks the children of block container el.
func (w *xlWalker) container(el *dom.Node, depth int) {
	if depth > xlMaxDepth || w.full() {
		return
	}
	w.attrs(el)
	if sr := el.ShadowRoot(); sr != nil {
		w.children(sr, depth+1)
	}
	w.children(el, depth)
}

func (w *xlWalker) children(parent *dom.Node, depth int) {
	for c := parent.FirstChild; c != nil && !w.full(); c = c.NextSibling {
		w.visits++
		switch {
		case c.IsText():
			w.run = append(w.run, c)
		case c.Type != dom.ElementNode:
		case xlInline(c) && w.inlineOK(c, 0):
			w.run = append(w.run, c)
		default:
			w.flush()
			if !xlSkip(c) {
				w.container(c, depth+1)
			} else if !xlNoTranslate(c) {
				w.attrs(c)
			}
		}
	}
	w.flush()
}

// inlineOK reports whether inline element el holds only inline content
// (else it is walked as a container); it also collects the attributes of
// its subtree once the run is flushed.
func (w *xlWalker) inlineOK(el *dom.Node, depth int) bool {
	if depth > 32 || el.ShadowRoot() != nil {
		return false
	}
	if xlSkip(el) || xlOpaque(el) {
		return true
	}
	for c := el.FirstChild; c != nil; c = c.NextSibling {
		w.visits++
		if w.visits >= xlMaxVisit {
			return false
		}
		if c.Type == dom.ElementNode && (!xlInline(c) || !w.inlineOK(c, depth+1)) {
			return false
		}
	}
	return true
}

// xlOpaque: inline elements kept as they are (a <xN/> placeholder).
func xlOpaque(n *dom.Node) bool {
	if n.Namespace != dom.NamespaceHTML {
		return true
	}
	switch n.LocalName {
	case "br", "wbr", "img", "input", "select", "textarea", "output", "meter", "progress", "picture",
		"canvas", "video", "audio", "iframe", "embed", "object", "slot", "code", "kbd", "samp", "ruby":
		return true
	}
	return false
}

// flush turns the inline run into a block.
func (w *xlWalker) flush() {
	run := w.run
	w.run = w.run[:0]
	if len(run) == 0 {
		return
	}
	// attribute blocks of the run's elements
	for _, n := range run {
		if n.Type == dom.ElementNode {
			w.inlineAttrs(n, 0)
		}
	}
	if w.st.blocks >= xlMaxBlocks {
		return
	}
	bl := &xlBlock{}
	var enc xlEncoder
	enc.bl = bl
	enc.gap = []*dom.Node{}
	for _, n := range run {
		enc.node(n, 0)
	}
	enc.end()
	if !enc.anyText || enc.tooBig {
		return
	}
	if len(bl.toks) > xlMaxTags || enc.deep || len(bl.slots) > xlMaxSlots || enc.looksTagged {
		xlMakePlain(bl)
	} else {
		bl.src = strings.TrimSpace(enc.src.String())
	}
	if len(bl.src) > xlMaxBlockChars || bl.src == "" {
		return
	}
	// settled: every text node known (translated, in flight or failed)
	// and unchanged
	st := w.st
	settled, flying := true, false
	for _, n := range bl.slots {
		t := st.nodes[n]
		if t == nil || !xlNodeSame(t, n.Data) {
			settled = false
			continue
		}
		flying = flying || t.fly
	}
	if settled {
		return
	}
	if flying {
		st.recheck = true // looked at again once its block is written
		return
	}
	for _, n := range bl.slots {
		t := st.nodes[n]
		if t == nil || !xlNodeSame(t, n.Data) {
			t = &xlText{orig: n.Data} // new, or changed by the page
			st.nodes[n] = t
		}
		t.busy, t.failed = true, false
	}
	bl.cur = make([]string, len(bl.slots))
	for i, n := range bl.slots {
		bl.cur[i] = n.Data
	}
	// the source uses the original text of nodes already translated
	w.rebuildFromOrig(bl)
	if len(bl.src) > xlMaxBlockChars {
		w.ds.xlRelease(bl)
		return
	}
	bl.el = run[0].Parent
	w.queue(bl)
}

// rebuildFromOrig rewrites the block's source with the original text of
// its translated nodes (the source was built from the current text).
func (w *xlWalker) rebuildFromOrig(bl *xlBlock) {
	changed := false
	for _, n := range bl.slots {
		if t := w.st.nodes[n]; t != nil && t.has && n.Data != t.orig {
			changed = true
			break
		}
	}
	if !changed {
		return
	}
	text := func(n *dom.Node) string {
		if t := w.st.nodes[n]; t != nil && t.has {
			return t.orig
		}
		return n.Data
	}
	if bl.plain {
		var sb strings.Builder
		for _, n := range bl.slots {
			sb.WriteString(xlCollapse(text(n)))
		}
		bl.src = strings.TrimSpace(xlCollapseSpaces(sb.String()))
		return
	}
	var sb strings.Builder
	for i := 0; i <= len(bl.toks); i++ {
		for _, n := range bl.gaps[i] {
			sb.WriteString(xlCollapse(text(n)))
		}
		if i < len(bl.toks) {
			sb.WriteString(xlTokString(bl.toks[i]))
		}
	}
	bl.src = strings.TrimSpace(xlCollapseSpaces(sb.String()))
}

// xlNodeSame: t's node still shows what the translation left there.
func xlNodeSame(t *xlText, data string) bool {
	if t.has {
		return data == t.tr || data == t.orig
	}
	return data == t.orig
}

func (w *xlWalker) queue(bl *xlBlock) {
	w.st.nextID++
	bl.id = w.st.nextID
	w.st.blocks++
	if t, ok := w.st.cache[bl.src]; ok {
		w.ds.xlWrite(bl, t)
		return
	}
	w.st.queue = append(w.st.queue, bl)
}

// xlAttrName: attributes that are translated.
func xlAttrName(name string) bool {
	switch name {
	case "alt", "title", "placeholder", "aria-label", "value":
		return true
	}
	return false
}

// attrs queues the translatable attributes of el.
func (w *xlWalker) attrs(el *dom.Node) {
	if el.Type != dom.ElementNode || el.Namespace != dom.NamespaceHTML || w.st.blocks >= xlMaxBlocks {
		return
	}
	in := el.IsHTMLElement("input")
	typ := ""
	if in {
		typ = el.InputType()
		if typ == "password" || typ == "hidden" {
			return
		}
	}
	for _, name := range [...]string{"title", "aria-label", "alt", "placeholder", "value"} {
		switch name {
		case "alt":
			if !el.IsHTMLElement("img") && !el.IsHTMLElement("area") && !(in && typ == "image") {
				continue
			}
		case "placeholder":
			if !in && !el.IsHTMLElement("textarea") {
				continue
			}
		case "value":
			if !in || (typ != "button" && typ != "submit" && typ != "reset") {
				continue
			}
		}
		v, ok := el.GetAttribute(name)
		if !ok || strings.TrimSpace(v) == "" || len(v) > xlMaxBlockChars || !xlHasLetter(v) {
			continue
		}
		k := xlAttrKey{el, name}
		t := w.st.attrs[k]
		if t != nil && (t.has && (v == t.tr || v == t.orig) || !t.has && v == t.orig) {
			continue // translated, in flight or failed
		}
		if t == nil || !(t.has && v == t.tr) {
			t = &xlText{orig: v}
			w.st.attrs[k] = t
		}
		t.busy, t.failed = true, false
		src := strings.TrimSpace(xlCollapseSpaces(t.orig))
		bl := &xlBlock{el: el, src: src, plain: true, attrNode: el, attrName: name, attrCur: v}
		w.queue(bl)
	}
}

// inlineAttrs queues the attributes inside an inline element of a run.
func (w *xlWalker) inlineAttrs(el *dom.Node, depth int) {
	if depth > 32 || xlNoTranslate(el) {
		return
	}
	w.attrs(el)
	if xlSkip(el) {
		return
	}
	for c := el.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == dom.ElementNode {
			w.inlineAttrs(c, depth+1)
		}
	}
}

func xlHasLetter(s string) bool {
	for _, r := range s {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r > 0x7f && !xlSpace(r) {
			return true
		}
	}
	return false
}

func xlSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\f', 0xa0, 0x2009, 0x200a, 0x202f, 0x3000:
		return true
	}
	return false
}

// xlEncoder builds a block's source and placeholders from an inline run.
type xlEncoder struct {
	bl          *xlBlock
	src         strings.Builder
	gap         []*dom.Node
	tag         int
	anyText     bool
	deep        bool
	tooBig      bool
	looksTagged bool
}

func (e *xlEncoder) text(n *dom.Node) {
	e.gap = append(e.gap, n)
	e.bl.slots = append(e.bl.slots, n)
	s := xlCollapse(n.Data)
	if xlHasLetter(s) {
		e.anyText = true
	}
	if xlLooksTagged(s) {
		e.looksTagged = true
	}
	if e.src.Len() < 4*xlMaxBlockChars {
		e.src.WriteString(s)
	} else {
		e.tooBig = true
	}
}

func (e *xlEncoder) tok(t xlTok) {
	e.bl.gaps = append(e.bl.gaps, e.gap)
	e.gap = []*dom.Node{}
	e.bl.toks = append(e.bl.toks, t)
	e.src.WriteString(xlTokString(t))
}

func (e *xlEncoder) end() {
	e.bl.gaps = append(e.bl.gaps, e.gap)
}

func (e *xlEncoder) node(n *dom.Node, depth int) {
	if len(e.bl.slots) > 4*xlMaxSlots || len(e.bl.toks) > 4*xlMaxTags {
		e.tooBig = true
		return
	}
	if n.IsText() {
		e.text(n)
		return
	}
	if n.Type != dom.ElementNode {
		return
	}
	if xlSkip(n) || xlOpaque(n) || !xlHasText(n, 0) {
		e.tag++
		e.tok(xlTok{'x', e.tag})
		return
	}
	if depth >= xlMaxTagDepth {
		e.deep = true
	}
	e.tag++
	t := e.tag
	e.tok(xlTok{'o', t})
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		e.node(c, depth+1)
	}
	e.tok(xlTok{'c', t})
}

// xlHasText: the subtree of inline element n has translatable letters.
func xlHasText(n *dom.Node, depth int) bool {
	if depth > 32 {
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.IsText() && xlHasLetter(c.Data) {
			return true
		}
		if c.Type == dom.ElementNode && !xlSkip(c) && !xlOpaque(c) && xlHasText(c, depth+1) {
			return true
		}
	}
	return false
}

func xlTokString(t xlTok) string {
	switch t.kind {
	case 'o':
		return "<g" + strconv.Itoa(t.n) + ">"
	case 'c':
		return "</g" + strconv.Itoa(t.n) + ">"
	}
	return "<x" + strconv.Itoa(t.n) + "/>"
}

// xlMakePlain turns bl into a block without placeholders.
func xlMakePlain(bl *xlBlock) {
	bl.plain = true
	var sb strings.Builder
	for _, n := range bl.slots {
		sb.WriteString(xlCollapse(n.Data))
	}
	bl.src = strings.TrimSpace(xlCollapseSpaces(sb.String()))
	bl.toks = nil
	bl.gaps = [][]*dom.Node{bl.slots}
}

// xlCollapse collapses white space runs to one space.
func xlCollapse(s string) string {
	if !strings.ContainsAny(s, "\t\n\r\f") && !strings.Contains(s, "  ") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	sp := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' {
			if !sp {
				b.WriteByte(' ')
			}
			sp = true
			continue
		}
		sp = false
		b.WriteRune(r)
	}
	return b.String()
}

// xlCollapseSpaces collapses runs of spaces (joined text nodes).
func xlCollapseSpaces(s string) string {
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

// xlLooksTagged: text that contains something like a placeholder (the
// block is then sent without them, so the page's text can't forge one).
func xlLooksTagged(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		j := i + 1
		if j < len(s) && s[j] == '/' {
			j++
		}
		if j+1 < len(s) && (s[j] == 'g' || s[j] == 'x' || s[j] == 'G' || s[j] == 'X') && s[j+1] >= '0' && s[j+1] <= '9' {
			return true
		}
	}
	return false
}

// xlStripTags removes placeholders from a translation (whole-block
// fallback).
func xlStripTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' {
			if _, n := xlParseTok(s[i:]); n > 0 {
				i += n
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// xlParseTok parses a placeholder at the start of s (case-insensitive,
// spaces tolerated before > and /), returning its length (0: none).
func xlParseTok(s string) (xlTok, int) {
	if len(s) < 4 || s[0] != '<' {
		return xlTok{}, 0
	}
	i := 1
	closing := false
	if s[i] == '/' {
		closing = true
		i++
	}
	if i >= len(s) {
		return xlTok{}, 0
	}
	k := s[i] | 0x20
	if k != 'g' && k != 'x' {
		return xlTok{}, 0
	}
	i++
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' && i-start < 6 {
		i++
	}
	if i == start {
		return xlTok{}, 0
	}
	num, _ := strconv.Atoi(s[start:i])
	for i < len(s) && s[i] == ' ' {
		i++
	}
	self := false
	if i < len(s) && s[i] == '/' {
		self = true
		i++
		for i < len(s) && s[i] == ' ' {
			i++
		}
	}
	if i >= len(s) || s[i] != '>' {
		return xlTok{}, 0
	}
	i++
	switch {
	case k == 'x' && !closing:
		return xlTok{'x', num}, i
	case k == 'g' && closing && !self:
		return xlTok{'c', num}, i
	case k == 'g' && !closing && !self:
		return xlTok{'o', num}, i
	}
	return xlTok{}, 0
}

// xlSplit maps translation t of block bl onto its text nodes: per gap
// between placeholders when t has the source's placeholders in the same
// order, else all of it into one node (the first one outside inline
// elements if any) and the others emptied.
func xlSplit(bl *xlBlock, t string) []string {
	out := make([]string, len(bl.slots))
	idx := make(map[*dom.Node]int, len(bl.slots))
	for i, n := range bl.slots {
		idx[n] = i
	}
	if !bl.plain {
		if gaps, ok := xlParseGaps(t, bl.toks); ok {
			pending := "" // text of a gap without a node of its own
			last := -1    // the slot that got text last
			for g, nodes := range bl.gaps {
				txt := gaps[g]
				if len(nodes) == 0 {
					if strings.TrimSpace(txt) == "" {
						continue
					}
					if last >= 0 {
						out[last] += txt
					} else {
						pending += txt
					}
					continue
				}
				first := idx[nodes[0]]
				out[first] = xlEdges(bl.cur[first], pending+txt)
				pending = ""
				for _, n := range nodes[1:] {
					i := idx[n]
					out[i] = ""
					if strings.TrimSpace(bl.cur[i]) == "" && strings.TrimSpace(txt) == "" {
						out[i] = bl.cur[i]
					}
				}
				last = first
			}
			if pending != "" && len(out) > 0 {
				out[0] = pending + out[0]
			}
			return out
		}
	}
	// whole-block fallback: into the first text node with letters outside
	// inline elements (else the first with letters), the others emptied
	whole := strings.TrimSpace(xlCollapseSpaces(xlStripTags(t)))
	target, depth := -1, 0
	for g, nodes := range bl.gaps {
		if depth == 0 {
			for _, n := range nodes {
				if i := idx[n]; xlHasLetter(bl.cur[i]) {
					target = i
					break
				}
			}
		}
		if target >= 0 {
			break
		}
		if g < len(bl.toks) {
			switch bl.toks[g].kind {
			case 'o':
				depth++
			case 'c':
				depth--
			}
		}
	}
	if target < 0 {
		target = 0
		for i := range bl.slots {
			if xlHasLetter(bl.cur[i]) {
				target = i
				break
			}
		}
	}
	for i := range out {
		if i == target {
			out[i] = whole
		} else if strings.TrimSpace(bl.cur[i]) == "" {
			out[i] = bl.cur[i]
		}
	}
	return out
}

// xlParseGaps splits t at its placeholders; ok when they are exactly toks
// (same placeholders, same order).
func xlParseGaps(t string, toks []xlTok) ([]string, bool) {
	gaps := make([]string, 0, len(toks)+1)
	var cur strings.Builder
	k := 0
	for i := 0; i < len(t); {
		if t[i] == '<' {
			if tok, n := xlParseTok(t[i:]); n > 0 {
				if k >= len(toks) || toks[k] != tok {
					return nil, false
				}
				gaps = append(gaps, cur.String())
				cur.Reset()
				k++
				i += n
				continue
			}
		}
		cur.WriteByte(t[i])
		i++
	}
	if k != len(toks) {
		return nil, false
	}
	gaps = append(gaps, cur.String())
	return gaps, true
}

// xlEdges is the text a node gets: the translation of its gap as the
// model wrote it (its spacing included), except that a node of white
// space only keeps it when the gap is empty.
func xlEdges(orig, t string) string {
	if strings.TrimSpace(t) == "" && strings.TrimSpace(orig) == "" {
		return orig
	}
	return t
}

// xlCachePut remembers a translation by source (bounded).
func (ds *docState) xlCachePut(src, t string) {
	st := ds.xl.st
	if _, ok := st.cache[src]; ok {
		return
	}
	if len(st.cache) >= xlCacheEntries || st.cacheBytes+len(src)+len(t) > xlCacheBytes {
		return
	}
	st.cache[src] = t
	st.cacheBytes += len(src) + len(t)
}

// xlRank orders the queue: blocks in or near the viewport first, then
// rendered blocks by distance to it, then the others, in document order
// within each group.
func (ds *docState) xlRank() {
	st := ds.xl.st
	if len(st.queue) == 0 {
		return
	}
	t := ds.layoutTree()
	vp := ds.viewport()
	view := geom.RectXYWH(ds.scrollX, ds.scrollY-vp.H*0.25, vp.W, vp.H*1.75)
	for _, bl := range st.queue {
		bl.rank, bl.dist, bl.inView = 2, 0, false
		if t == nil || bl.el == nil {
			continue
		}
		r, ok := t.BorderBox(bl.el)
		if !ok || r.Empty() && r.W() == 0 && r.H() == 0 {
			continue
		}
		if !r.Intersect(view).Empty() {
			bl.rank, bl.inView = 0, true
			continue
		}
		bl.rank = 1
		switch {
		case r.Max.Y <= view.Min.Y:
			bl.dist = view.Min.Y - r.Max.Y + vp.H // above: after what is below
		default:
			bl.dist = r.Min.Y - view.Max.Y
		}
	}
	sort.SliceStable(st.queue, func(i, j int) bool {
		a, b := st.queue[i], st.queue[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.rank == 1 {
			return a.dist < b.dist
		}
		return false
	})
}
