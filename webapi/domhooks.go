package webapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"browser/dom"
	"browser/style"
)

// attachDocument registers the window's DOM mutation observer on d (used
// for content-attribute event handlers, dynamically inserted scripts,
// MutationObserver records and CSSOM invalidation).
func (w *Window) attachDocument(d *dom.Document) {
	if d == nil || w.removeDomObs[d] != nil {
		return
	}
	w.removeDomObs[d] = d.AddObserver(func(rec dom.MutationRecord) {
		defer func() {
			if r := recover(); r != nil {
				w.consoleOut("error", "internal error in mutation observer hook")
			}
		}()
		w.onMutation(d, rec)
	})
	if d == w.doc {
		w.scanHandlers(&d.Node)
	}
}

func (w *Window) onMutation(d *dom.Document, rec dom.MutationRecord) {
	if w.closed {
		return
	}
	if w.observers != nil {
		w.observers.queue(w, rec)
	}
	if d != w.doc {
		return
	}
	w.noteNamedMutation(rec)
	switch rec.Type {
	case dom.MutationChildList:
		for _, n := range rec.AddedNodes {
			w.scanHandlers(n)
		}
		if len(rec.AddedNodes) > 0 {
			w.nodesInserted(rec.AddedNodes)
		}
		if len(rec.RemovedNodes) > 0 {
			w.mediaNodesRemoved(rec.RemovedNodes) // media.go: removed media pauses
		}
		if t := rec.Target; t != nil && t.IsHTMLElement("script") && t.IsConnected() && !t.HasAttrNoNS("src") {
			w.maybeRunScript(t)
		}
		if t := rec.Target; t != nil && (t.IsHTMLElement("style") || (t.IsSVG() && t.LocalName == "style")) {
			w.sheetsChanged()
		}
	case dom.MutationAttributes:
		// dom delivers attribute records after the value changed
		w.attrChanged(rec)
	}
}

func (w *Window) attrChanged(rec dom.MutationRecord) {
	{
		el := rec.Target
		name := rec.AttributeName
		if rec.AttributeNamespace == "" && strings.HasPrefix(name, "on") {
			w.contentAttrHandler(el, name)
		}
		if rec.AttributeNamespace == "" && name == "nonce" && !w.hidingNonce && el.UserData(nonceSlotKey) != nil {
			el.SetUserData(nonceSlotKey, nil) // the content attribute sets the slot again
		}
		if rec.AttributeNamespace == "" && el.IsHTML() {
			switch {
			case el.LocalName == "script" && name == "src" && el.IsConnected() && !rec.HasOldValue:
				w.maybeRunScript(el)
			case el.LocalName == "img" && (name == "src" || name == "srcset" || name == "sizes" || name == "crossorigin"):
				w.imageRequest(el)
			case el.LocalName == "link" && (name == "href" || name == "rel" || name == "media" || name == "crossorigin") && el.IsConnected():
				if style.IsStylesheetLink(el) && w.OnStylesheetChange != nil {
					w.OnStylesheetChange(el)
				}
				w.sheetsChanged()
			case el.LocalName == "style" && name == "media":
				w.sheetsChanged()
			case (el.LocalName == "video" || el.LocalName == "audio") && name == "src":
				w.mediaSrcChanged(el) // media.go: the load algorithm
			}
		}
	}
}

// nodesInserted handles post-insertion steps for script, img and link
// elements in the inserted subtrees.
func (w *Window) nodesInserted(nodes []*dom.Node) {
	var scripts []*dom.Node
	for _, root := range nodes {
		if !root.IsConnected() {
			continue
		}
		root.Walk(func(n *dom.Node) bool {
			if n.Type != dom.ElementNode {
				return true
			}
			if n.HasAttrNoNS("nonce") {
				w.hideNonce(n) // csp.go
			}
			if n.IsHTML() {
				switch n.LocalName {
				case "script":
					scripts = append(scripts, n)
				case "link":
					if style.IsStylesheetLink(n) {
						if w.OnStylesheetChange != nil {
							w.OnStylesheetChange(n)
						}
						w.sheetsChanged()
					}
				case "style":
					w.sheetsChanged()
				case "video", "audio", "source", "track":
					w.mediaNodesInserted(n) // media.go
				case "template":
					return false
				}
			}
			return true
		})
	}
	for _, s := range scripts {
		w.maybeRunScript(s)
	}
}

func (w *Window) imageRequest(el *dom.Node) {
	if w.OnImageRequest != nil {
		w.OnImageRequest(el)
	}
}

// maybeRunScript implements the parts of "prepare the script element"
// relevant to script-inserted scripts.
func (w *Window) maybeRunScript(el *dom.Node) {
	if el.ScriptAlreadyStarted() || el.ParserInserted() || !el.IsConnected() {
		return
	}
	if !el.HasAttrNoNS("src") && el.ChildTextContent() == "" {
		return
	}
	if scriptKind(el) == "" {
		return
	}
	if w.OnScriptInserted != nil {
		w.OnScriptInserted(el)
		return
	}
	el.SetScriptAlreadyStarted(true)
	w.runScriptElement(el)
}

// scriptKind returns "classic", "module" or "" (not executable).
func scriptKind(el *dom.Node) string {
	if t, ok := el.GetAttrNoNS("type"); ok {
		t = strings.ToLower(strings.TrimSpace(t))
		switch {
		case t == "" || isJSMIME(t):
			return "classic"
		case t == "module":
			return "module"
		}
		return ""
	}
	if lang, ok := el.GetAttrNoNS("language"); ok && lang != "" {
		if isJSMIME("text/" + strings.ToLower(lang)) {
			return "classic"
		}
		return ""
	}
	return "classic"
}

func isJSMIME(t string) bool {
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch t {
	case "application/ecmascript", "application/javascript", "application/x-ecmascript", "application/x-javascript",
		"text/ecmascript", "text/javascript", "text/javascript1.0", "text/javascript1.1", "text/javascript1.2",
		"text/javascript1.3", "text/javascript1.4", "text/javascript1.5", "text/jscript", "text/livescript",
		"text/x-ecmascript", "text/x-javascript":
		return true
	}
	return false
}

// parserBlockingTimeout bounds the synchronous fetch of a parser-blocking
// script written into a document.open()ed document.
const parserBlockingTimeout = 30 * time.Second

// runParserScriptElement runs a script element inserted by the parser of
// a document.open()ed document. A parser-blocking script (external,
// classic, neither async nor defer) is fetched and run before the parser
// goes on, as the engine's document parser does, so that the scripts one
// document.write() call writes run in document order and see each other
// (JetStream's driver writes its benchmark files, then the code using
// them, into a fresh about:blank frame). Other scripts run as
// runScriptElement does.
func (w *Window) runParserScriptElement(el *dom.Node) {
	if w.scriptingDisabled() {
		return // sandboxed without allow-scripts, or scripts blocked
	}
	src, hasSrc := el.GetAttrNoNS("src")
	if !hasSrc || scriptKind(el) != "classic" || el.HasAttrNoNS("nomodule") ||
		el.HasAttrNoNS("async") || el.HasAttrNoNS("defer") {
		w.runScriptElement(el)
		return
	}
	u, err := w.resolveURLEnc(src)
	if err != nil || src == "" || w.host.Loader() == nil {
		w.runScriptElement(el) // fires error from a task
		return
	}
	if w.hostPoll.intr != nil {
		return // the writing script was already interrupted
	}
	u = w.cspUpgrade(u)
	if !w.cspAllowsScriptElement(el, u) {
		w.FireEvent(el, "error", false, false)
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, parserBlockingTimeout)
	defer cancel()
	// the fetch runs on its own goroutine while the event loop, blocked
	// inside document.write, watches for an interrupt of the writing
	// script (Stop, page close, the script time limit:
	// hostinterrupt.go), as a synchronous XHR does
	type result struct {
		sf  *scriptFetch
		err error
	}
	ch := make(chan result, 1)
	fetch := w.scriptFetcherCSP(u, false, CrossOriginSetting(el), cspScriptElementRequest(el))
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- result{nil, fmt.Errorf("internal error: %v", r)}
			}
		}()
		sf, err := fetch(ctx)
		ch <- result{sf, err}
	}()
	r, ok := awaitInterruptible(w, ch, cancel)
	if !ok {
		return // terminated: the script neither runs nor fires events
	}
	sf, err := r.sf, r.err
	if err != nil {
		w.consoleOut("error", "Failed to load script "+redactForConsole(u)+": "+err.Error())
		w.FireEvent(el, "error", false, false)
		return
	}
	w.ExecuteClassicScript(el, sf.text, sf.url, sf.muted)
	w.FireEvent(el, "load", false, false)
}

// runScriptElement executes a script element (inline synchronously,
// external after an asynchronous fetch). Used when the engine does not
// install OnScriptInserted, and for document.open()ed parsers.
func (w *Window) runScriptElement(el *dom.Node) {
	if w.scriptingDisabled() {
		return // sandboxed without allow-scripts, or scripts blocked
	}
	kind := scriptKind(el)
	if kind == "" {
		return
	}
	if kind == "classic" && el.HasAttrNoNS("nomodule") {
		return
	}
	src, hasSrc := el.GetAttrNoNS("src")
	if !hasSrc {
		text, ok := w.TrustedScriptText(el, el.ChildTextContent()) // trustedtypes.go
		if !ok || !w.cspAllowsInlineScriptElement(el, text) {
			return
		}
		if kind == "module" {
			w.ExecuteModule(el, text, w.docURL().String())
		} else {
			w.ExecuteScript(el, text, w.docURL().String())
		}
		return
	}
	u, err := w.resolveURLEnc(src)
	ld := w.host.Loader()
	if err != nil || src == "" || ld == nil {
		w.Post("script", func() { w.FireEvent(el, "error", false, false) })
		return
	}
	u = w.cspUpgrade(u)
	if !w.cspAllowsScriptElement(el, u) {
		w.Post("script", func() { w.FireEvent(el, "error", false, false) })
		return
	}
	module := kind == "module"
	cors := CrossOriginSetting(el) // the CORS mode is fixed when the fetch starts
	// the window is read here, not on the fetch goroutine
	fetch := w.scriptFetcherCSP(u, module, cors, cspScriptElementRequest(el))
	select {
	case scriptFallbackSem <- struct{}{}:
	default:
		w.Post("script", func() { w.FireEvent(el, "error", false, false) })
		return
	}
	go func() {
		defer func() {
			<-scriptFallbackSem
			if r := recover(); r != nil {
				w.Post("script", func() {
					w.consoleOut("error", fmt.Sprintf("internal error loading script: %v", r))
					w.FireEvent(el, "error", false, false)
				})
			}
		}()
		ctx, cancel := context.WithTimeout(w.ctx, 60*time.Second)
		defer cancel()
		sf, err := fetch(ctx)
		w.Post("script", func() {
			if err != nil {
				w.consoleOut("error", "Failed to load script "+redactForConsole(u)+": "+err.Error())
				w.FireEvent(el, "error", false, false)
				return
			}
			if module {
				w.ExecuteModule(el, sf.text, sf.url)
			} else {
				w.ExecuteClassicScript(el, sf.text, sf.url, sf.muted)
			}
			w.FireEvent(el, "load", false, false)
		})
	}()
}

// scriptFallbackSem caps concurrent fallback/document.open() script
// fetch goroutines so a script-insertion flood cannot exhaust goroutines.
var scriptFallbackSem = make(chan struct{}, 64)

// sheetsChanged invalidates the cached CSSOM style sheet list.
func (w *Window) sheetsChanged() {
	w.sheetListDirty = true
}
