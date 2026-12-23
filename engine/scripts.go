package engine

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/webapi"
)

const (
	blockingScriptTimeout = 30 * time.Second
	sheetBlockTimeout     = 10 * time.Second
	maxPreloads           = 256
)

type pendingScript struct {
	el     *dom.Node
	fut    *future // nil for inline
	src    string  // inline source
	url    string
	module bool
	done   bool
	prov   *fetchProv // CORS-mode fetch (modules, crossorigin); nil: no-cors
}

// preloadKey identifies a speculative fetch: a preload is reused only by
// a fetch of the same URL for the same destination (Sec-Fetch-Dest, MIME
// checks), so a stylesheet preload never becomes a script.
type preloadKey struct {
	dest netload.Destination
	url  string
}

// fetchSub fetches a subresource of the document, counting it against the
// per-document caps. Preloaded fetches are reused.
func (ds *docState) fetchSub(u *url.URL, dest netload.Destination) *future {
	key := u.String()
	pk := preloadKey{dest, key}
	if f, ok := ds.preloads[pk]; ok {
		delete(ds.preloads, pk)
		return f
	}
	if ds.resCount >= maxResourcesPerDoc || ds.resBytes >= maxBytesPerDoc {
		f := newFuture(key)
		f.resolve(nil, errResourceLimit)
		return f
	}
	if err := subresourceAllowed(ds.policyURL(), u); err != nil {
		f := newFuture(key)
		f.resolve(nil, err)
		ds.p.console("error", err.Error()+": "+redactURL(u))
		return f
	}
	ds.resCount++
	return ds.trackRes(ds.p.fetch.startObserved(ds.ctx, ds.subRequest(u, dest), ds.mixedContentObserver(u, dest)), dest, false)
}

// subRequest is the netload request of a subresource of the document.
// TopLevel lets netload apply the mixed content rules of the top-level
// document to about:blank/srcdoc frames, whose own URL is not https.
func (ds *docState) subRequest(u *url.URL, dest netload.Destination) netload.Request {
	return netload.Request{URL: u, Dest: dest, Initiator: ds.url, TopLevel: ds.top().url, InitiatorAddressSpace: ds.addrSpace}
}

// mixedContentObserver returns a fetch observer that logs a console
// warning when netload blocked the request as mixed content (runs on a
// worker goroutine; the message is posted to the loop).
func (ds *docState) mixedContentObserver(u *url.URL, dest netload.Destination) func(error) {
	docURL := ds.url.String()
	if aboutName(ds.url) == "blank" || aboutName(ds.url) == "srcdoc" {
		docURL = ds.top().url.String()
	}
	return func(err error) {
		if !errors.Is(err, netload.ErrMixedContent) {
			return
		}
		ds.post("networking", func() { ds.warnMixedContent(docURL, u, dest) })
	}
}

func (ds *docState) warnMixedContent(docURL string, u *url.URL, dest netload.Destination) {
	ds.p.console("warn", "Mixed Content: The page at '"+redactRaw(docURL)+"' was loaded over HTTPS, but requested an insecure "+
		mixedDestName(dest)+" '"+redactURL(u)+"'. This request has been blocked; the content must be served over HTTPS.")
}

func mixedDestName(d netload.Destination) string {
	switch d {
	case netload.DestScript:
		return "script"
	case netload.DestStyle:
		return "stylesheet"
	case netload.DestFont:
		return "font"
	case netload.DestIframe:
		return "frame"
	case netload.DestImage:
		return "image"
	}
	return "resource"
}

// accountBytes adds a response's size to the document's total.
func (ds *docState) accountBytes(r *netload.Response) {
	if r != nil {
		ds.resBytes += int64(len(r.Body))
	}
}

// preloadScan is a speculative pre-parser: it starts fetching external
// scripts and stylesheets found in the markup so parser-blocking loads
// overlap. The contents of raw-text, escapable raw-text and inert
// elements (script, style, textarea, title, template, noscript when
// scripting, ...) are skipped: the parser never loads markup found there.
func (ds *docState) preloadScan(src string) {
	if len(src) > 4<<20 {
		src = src[:4<<20]
	}
	lower := strings.ToLower(src)
	base := ds.url
	if i := strings.Index(lower, "<base"); i >= 0 {
		if href := attrIn(src[i:], lower[i:], "href"); href != "" {
			if b, err := netload.Resolve(ds.url, href); err == nil {
				base = b
			}
		}
	}
	pos := 0
	n := 0
	for n < maxPreloads {
		i := strings.IndexByte(lower[pos:], '<')
		if i < 0 {
			break
		}
		pos += i + 1
		end := strings.IndexByte(lower[pos:], '>')
		if end < 0 {
			break
		}
		tag := lower[pos : pos+end]
		otag := src[pos : pos+end]
		if name := preloadTagName(tag); rawTextForPreload(name, ds.scripting) {
			body := pos + end + 1
			if name == "template" {
				pos = skipTemplate(lower, body)
			} else if c := strings.Index(lower[body:], "</"+name); c >= 0 {
				pos = body + c
			} else {
				pos = len(lower)
			}
			if name != "script" {
				continue
			}
		}
		var href string
		dest := netload.DestScript
		switch {
		case strings.HasPrefix(tag, "script") && (len(tag) == 6 || tag[6] == ' ' || tag[6] == '\t' || tag[6] == '\n'):
			if !ds.scripting {
				continue
			}
			t := attrIn(otag, tag, "type")
			if t != "" && !isJSType(t) {
				continue // modules are fetched in CORS mode, not preloaded
			}
			if strings.Contains(tag, "crossorigin") {
				continue // CORS-mode fetch: a no-cors preload must not be reused
			}
			if strings.Contains(tag, "nomodule") {
				continue
			}
			href = attrIn(otag, tag, "src")
		case strings.HasPrefix(tag, "link "):
			rel := strings.ToLower(attrIn(otag, tag, "rel"))
			if !hasToken(rel, "stylesheet") || hasToken(rel, "alternate") {
				continue
			}
			href = attrIn(otag, tag, "href")
			dest = netload.DestStyle
			if strings.Contains(tag, "crossorigin") {
				continue
			}
		case strings.HasPrefix(tag, "!--"):
			if c := strings.Index(lower[pos:], "-->"); c >= 0 {
				pos += c
			}
			continue
		default:
			continue
		}
		if href == "" {
			continue
		}
		u, err := netload.Resolve(base, htmlUnescapeAttr(href))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file" && u.Scheme != "data") {
			continue
		}
		if subresourceAllowed(ds.policyURL(), u) != nil {
			continue
		}
		key := preloadKey{dest, u.String()}
		if _, ok := ds.preloads[key]; ok {
			continue
		}
		ds.resCount++
		ds.preloads[key] = ds.trackRes(ds.p.fetch.startObserved(ds.ctx, ds.subRequest(u, dest), ds.mixedContentObserver(u, dest)), dest, false)
		n++
	}
}

// preloadTagName is the element name at the start of tag (the text after
// '<', lower case).
func preloadTagName(tag string) string {
	i := 0
	for i < len(tag) && (tag[i] >= 'a' && tag[i] <= 'z' || tag[i] >= '0' && tag[i] <= '9' || tag[i] == '-') {
		i++
	}
	return tag[:i]
}

// rawTextForPreload reports elements whose contents preloadScan skips.
func rawTextForPreload(name string, scripting bool) bool {
	switch name {
	case "script", "style", "textarea", "title", "template", "xmp", "iframe", "noembed", "noframes", "plaintext":
		return true
	case "noscript":
		return scripting
	}
	return false
}

// skipTemplate returns the index of the "</template" that closes the
// template whose contents start at i (nested templates counted), or
// len(lower). Linear: every tag is searched for once.
func skipTemplate(lower string, i int) int {
	depth := 1
	nextO, nextC := -2, -2 // absolute positions; -2 unknown, -1 none
	for i < len(lower) {
		if nextO != -1 && nextO < i {
			nextO = -1
			if o := strings.Index(lower[i:], "<template"); o >= 0 {
				nextO = i + o
			}
		}
		if nextC < i {
			c := strings.Index(lower[i:], "</template")
			if c < 0 {
				return len(lower)
			}
			nextC = i + c
		}
		if nextO >= 0 && nextO < nextC {
			depth++
			i = nextO + len("<template")
			continue
		}
		depth--
		if depth == 0 {
			return nextC
		}
		i = nextC + len("</template")
	}
	return len(lower)
}

func hasToken(s, tok string) bool {
	for _, f := range strings.Fields(s) {
		if f == tok {
			return true
		}
	}
	return false
}

func htmlUnescapeAttr(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	r := strings.NewReplacer("&amp;", "&", "&quot;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">")
	return r.Replace(s)
}

// attrIn extracts an attribute value from the inside of a tag (lower is
// the lowercased copy of tag).
func attrIn(tag, lower, name string) string {
	idx := 0
	for {
		i := strings.Index(lower[idx:], name)
		if i < 0 {
			return ""
		}
		i += idx
		idx = i + len(name)
		if i > 0 {
			c := lower[i-1]
			if c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '/' && c != '"' && c != '\'' {
				continue
			}
		}
		j := idx
		for j < len(lower) && (lower[j] == ' ' || lower[j] == '\t' || lower[j] == '\n') {
			j++
		}
		if j >= len(lower) || lower[j] != '=' {
			continue
		}
		j++
		for j < len(lower) && (lower[j] == ' ' || lower[j] == '\t' || lower[j] == '\n') {
			j++
		}
		if j >= len(lower) {
			return ""
		}
		q := lower[j]
		if q == '"' || q == '\'' {
			k := strings.IndexByte(tag[j+1:], q)
			if k < 0 {
				return ""
			}
			return strings.TrimSpace(tag[j+1 : j+1+k])
		}
		k := j
		for k < len(tag) && tag[k] != ' ' && tag[k] != '\t' && tag[k] != '\n' && tag[k] != '>' {
			k++
		}
		return tag[j:k]
	}
}

func isJSType(t string) bool {
	t = strings.ToLower(strings.TrimSpace(t))
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch t {
	case "", "text/javascript", "application/javascript", "application/ecmascript", "application/x-ecmascript",
		"application/x-javascript", "text/ecmascript", "text/javascript1.0", "text/javascript1.1",
		"text/javascript1.2", "text/javascript1.3", "text/javascript1.4", "text/javascript1.5",
		"text/jscript", "text/livescript", "text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// importMapper is implemented by script windows that support import maps.
type importMapper interface {
	AddImportMap(src string, base *url.URL) error
}

// scriptKind returns "classic", "module", "importmap" or "" (not
// executable).
func scriptKind(el *dom.Node) string {
	if t, ok := el.GetAttribute("type"); ok {
		tt := strings.ToLower(strings.TrimSpace(t))
		if tt == "module" {
			return "module"
		}
		if tt == "importmap" {
			return "importmap"
		}
		if tt == "" || isJSType(tt) {
			return "classic"
		}
		return ""
	}
	if l, ok := el.GetAttribute("language"); ok && strings.TrimSpace(l) != "" {
		if isJSType("text/" + l) {
			return "classic"
		}
		return ""
	}
	return "classic"
}

// onScript is the parser's callback for a </script> end tag.
func (ds *docState) onScript(el *dom.Node) {
	if ds.unloaded || ds.aborted {
		return
	}
	ds.prepareScript(el, true)
}

// prepareScript implements "prepare the script element".
func (ds *docState) prepareScript(el *dom.Node, parserInserted bool) {
	if el.ScriptAlreadyStarted() || !el.IsConnected() || ds.unloaded {
		return
	}
	if el.Namespace == dom.NamespaceSVG {
		if src, ok := el.GetAttribute("href"); !ok || src == "" {
			if ds.scripting {
				el.SetScriptAlreadyStarted(true)
				ds.runScript(el, el.TextContent(), ds.url.String(), false)
			}
		}
		return
	}
	srcAttr, hasSrc := el.GetAttribute("src")
	if !hasSrc && el.TextContent() == "" {
		return // wait for children (dynamic scripts)
	}
	kind := scriptKind(el)
	if kind == "" {
		return
	}
	if !ds.scripting {
		el.SetScriptAlreadyStarted(true)
		return
	}
	if kind == "classic" && el.HasAttribute("nomodule") {
		el.SetScriptAlreadyStarted(true)
		return
	}
	el.SetScriptAlreadyStarted(true)
	if kind == "importmap" {
		// inline only; external import maps are not supported by browsers
		if im, ok := ds.win.(importMapper); ok && !hasSrc {
			im.AddImportMap(el.TextContent(), ds.baseURL())
		} else if hasSrc {
			ds.post("dom-manipulation", func() { ds.fireSimple(el, "error") })
		}
		return
	}
	async := el.HasAttribute("async")
	deferAttr := el.HasAttribute("defer")
	module := kind == "module"

	if !hasSrc {
		src := el.TextContent()
		switch {
		case module && parserInserted && !async:
			ds.deferred = append(ds.deferred, &pendingScript{el: el, src: src, url: ds.url.String(), module: true})
		case module:
			ds.asyncCount++
			ds.post("dom-manipulation", func() {
				ds.asyncCount--
				ds.runScript(el, src, ds.url.String(), true)
				ds.checkLoad()
			})
		default:
			if parserInserted {
				ds.waitForSheets()
			}
			ds.runScript(el, src, ds.url.String(), false)
		}
		return
	}
	srcAttr = strings.TrimSpace(srcAttr)
	u, err := netload.ResolveEncoding(ds.baseURL(), srcAttr, ds.doc.CharacterSet)
	if srcAttr == "" || err != nil {
		ds.post("dom-manipulation", func() { ds.fireSimple(el, "error") })
		return
	}
	// module scripts and <script crossorigin> are fetched in CORS mode
	// (modules default to anonymous); classic scripts use no-cors and are
	// muted when cross-origin
	var fut *future
	var prov *fetchProv
	if cors := webapi.CrossOriginSetting(el); module || cors != webapi.CORSNone {
		prov = &fetchProv{}
		fut = ds.fetchCORS(u, netload.DestScript, cors, prov)
	} else {
		fut = ds.fetchSub(u, netload.DestScript)
	}
	ps := &pendingScript{el: el, fut: fut, url: u.String(), module: module, prov: prov}
	switch {
	case parserInserted && !async && (deferAttr || module):
		ds.deferred = append(ds.deferred, ps)
	case parserInserted && !async:
		// parser-blocking: wait synchronously
		ok := fut.wait(ds.ctx, blockingScriptTimeout)
		if !ok {
			return
		}
		ds.waitForSheets()
		ds.execFetched(ps)
	default:
		ds.asyncCount++
		ds.onDone(fut, "networking", func() {
			ds.asyncCount--
			ds.execFetched(ps)
			ds.checkLoad()
		})
	}
}

// execFetched runs a fetched external script and fires load/error.
func (ds *docState) execFetched(ps *pendingScript) {
	if ps.done {
		return
	}
	ps.done = true
	resp, err := ps.fut.resp, ps.fut.err
	if err != nil || resp == nil || !resp.OK() {
		if err != nil && err != errResourceLimit {
			ds.p.console("warn", "failed to load script "+ps.url+": "+err.Error())
		}
		ds.fireSimple(ps.el, "error")
		return
	}
	ds.accountBytes(resp)
	if ps.module && !secfetch.ScriptMIMEOK(resp) {
		// strict MIME type checking for module scripts
		ds.p.console("error", "Failed to load module script "+redactURL(resp.URL)+": the server responded with a non-JavaScript MIME type of \""+resp.Header.Get("Content-Type")+"\"")
		ds.fireSimple(ps.el, "error")
		return
	}
	if !ps.module {
		// classic scripts (mimecheck.go): image/audio/video/text/csv
		// never run; with nosniff only JavaScript MIME types run
		if blocked, mime := scriptMIMEBlocked(resp); blocked {
			ds.p.console("error", "Refused to execute script from '"+redactURL(resp.URL)+"' because its MIME type ('"+mime+"') is not executable, and strict MIME type checking is enabled.")
			ds.fireSimple(ps.el, "error")
			return
		}
	}
	label := resp.Charset
	if label == "" && !ps.module {
		label = ds.doc.CharacterSet // classic scripts fall back to the document's encoding
	}
	src, derr := netload.DecodeText(resp.Body, label)
	if derr != nil {
		src = netload.DecodeUTF8(resp.Body)
	}
	muted := false
	if !ps.module {
		if ps.prov != nil {
			muted = ps.prov.tainting == secfetch.Opaque
		} else {
			muted = !ds.noCORSClean(resp)
		}
	}
	ds.runScriptMuted(ps.el, src, resp.URL.String(), ps.module, muted)
	ds.fireSimple(ps.el, "load")
}

// runScript executes JS. Nested executions (a script inserting an inline
// script) skip the microtask checkpoint, as the spec requires.
func (ds *docState) runScript(el *dom.Node, src, url string, module bool) {
	ds.runScriptMuted(el, src, url, module, false)
}

// mutedRunner is implemented by script windows that support muted errors
// (webapi.Window.ExecuteClassicScript).
type mutedRunner interface {
	ExecuteClassicScript(el *dom.Node, src, url string, muted bool)
}

// runScriptMuted is runScript for a classic script whose errors are muted
// (a cross-origin script fetched without CORS: window.onerror sees only
// "Script error.").
func (ds *docState) runScriptMuted(el *dom.Node, src, url string, module, muted bool) {
	if ds.unloaded || !ds.scripting {
		return
	}
	if ds.scriptDepth > 32 {
		return
	}
	wasParsing := ds.parsing
	ds.parsing = false
	ds.scriptDepth++
	ds.p.safely("script", func() {
		if mr, ok := ds.win.(mutedRunner); ok && muted && !module {
			mr.ExecuteClassicScript(el, src, url, true)
		} else if module {
			ds.win.ExecuteModule(el, src, url)
		} else {
			ds.win.ExecuteScript(el, src, url)
		}
	})
	ds.scriptDepth--
	ds.parsing = wasParsing
	if ds.scriptDepth == 0 && !ds.unloaded {
		ds.checkpoint()
	}
	ds.p.dirty = true
}

// fireSimple fires a non-bubbling trusted event at el.
func (ds *docState) fireSimple(el *dom.Node, typ string) {
	if el == nil || ds.unloaded {
		return
	}
	ev := dom.NewEvent(typ, false, false)
	ev.IsTrusted = true
	ds.win.DispatchEvent(el, ev)
}

// runDeferred executes deferred scripts in order, waiting for each fetch
// without blocking the loop, then fires DOMContentLoaded.
func (ds *docState) runDeferred() {
	for len(ds.deferred) > 0 {
		if ds.unloaded {
			return
		}
		ps := ds.deferred[0]
		if ps.fut != nil && !ps.fut.ready() {
			ds.onDone(ps.fut, "networking", ds.runDeferred)
			return
		}
		ds.deferred = ds.deferred[1:]
		if ps.fut == nil {
			ds.runScript(ps.el, ps.src, ps.url, ps.module)
		} else {
			ds.execFetched(ps)
		}
	}
	ds.afterDeferred()
}

// waitForSheets blocks until pending script-blocking stylesheets are
// applied (bounded).
func (ds *docState) waitForSheets() {
	deadline := time.Now().Add(sheetBlockTimeout)
	for _, sl := range ds.sheets {
		if sl.applied || sl.fut == nil {
			continue
		}
		d := time.Until(deadline)
		if d <= 0 {
			return
		}
		if sl.fut.wait(ds.ctx, d) {
			ds.applySheet(sl)
		}
	}
}

// documentWrite implements document.write for the webapi binding. It
// returns false if the write was ignored.
func (ds *docState) documentWrite(s string) bool {
	if ds.unloaded {
		return false
	}
	if ds.parser != nil && !ds.parseDone && ds.parser.InsertionPoint() {
		was := ds.parsing
		ds.parsing = true
		ok := false
		ds.p.safely("document.write", func() { ok = ds.parser.DocumentWrite(s) })
		ds.parsing = was
		return ok
	}
	if !ds.parseDone {
		// write from an async script or timer during loading: ignored
		// (would blow away the document).
		return false
	}
	// document.open() semantics on a loaded document: replace content.
	ds.documentOpen()
	ds.parser.Write(s)
	return true
}

// documentOpen clears the document and starts a new script-created
// parser (document.open()).
func (ds *docState) documentOpen() {
	if ds.parser != nil && !ds.parseDone {
		return
	}
	for c := ds.doc.FirstChild; c != nil; {
		next := c.NextSibling
		ds.doc.RemoveChild(c)
		c = next
	}
	ds.parser = nil
	ds.p.safely("document.open", func() {
		ds.parser = newScriptParser(ds)
	})
	ds.setParser()
	ds.parseDone = false
	ds.parsing = true
	ds.scriptParser = true
	ds.parseSrc, ds.parsePos = "", 0
}

// scriptParserClosed runs part of "the end" for a parser created by
// document.open() on a loaded document, after document.close(): in a
// frame, a task fires the frame element's load event (WPT html5lib_write
// relies on it). The load event at the window itself is not fired again:
// document.open() would first have to erase the window's event handlers
// (webapi does not), else an onload that reopens its document loops.
// Before the initial load the normal load path fires these events.
func (ds *docState) scriptParserClosed() {
	if ds.unloaded || !ds.loadFired || ds.parent == nil {
		return
	}
	ds.post("dom manipulation", func() {
		if ds.unloaded || ds.parent == nil {
			return
		}
		ds.parent.frameLoaded(ds)
	})
}

// documentClose implements document.close().
func (ds *docState) documentClose() {
	if ds.parser == nil || ds.parseDone || !ds.scriptParser {
		return
	}
	ds.p.safely("document.close", func() { ds.parser.Close() })
	ds.parseDone = true
	ds.parsing = false
}
