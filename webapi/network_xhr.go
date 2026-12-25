package webapi

// XMLHttpRequest and XMLHttpRequestUpload.

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"browser/dom"
	"browser/html"
	"browser/internal/csp"
	"browser/js"
	"browser/netload"
	"browser/xml"
)

const (
	xhrUnsent = iota
	xhrOpened
	xhrHeadersReceived
	xhrLoading
	xhrDone
)

type xhrUpload struct {
	Target
}

type xhr struct {
	Target
	w      *Window
	upload *xhrUpload

	state    int
	sendFlag bool
	async    bool
	method   string
	urlStr   string
	auth     string // Authorization header from user/password
	headers  *headers

	timeout         uint32
	withCredentials bool
	responseType    string
	overrideMime    string

	resp            *netResponse // nil: network error / no response
	gen             int
	cancel          context.CancelFunc
	timer           int
	uploadComplete  bool
	uploadListeners bool
	reqBodyLen      int

	cached    js.Value
	hasCached bool
	scrPlan   *fetchResponsePlan // matched XHR response scriptlets (scriptlets_json.go)
}

func (x *xhr) terminate() {
	x.gen++
	if x.cancel != nil {
		x.cancel()
		x.cancel = nil
	}
	if x.timer != 0 {
		x.w.clearTimer(x.timer)
		x.timer = 0
	}
}

func (x *xhr) progress(t dom.EventTarget, typ string, loaded, total int) {
	x.w.FireEventData(t, typ, "ProgressEvent", false, false, &EventData{LengthComputable: total > 0, Loaded: float64(loaded), Total: float64(total)})
}

// finalMIME returns the override MIME type or the response's MIME type.
func (x *xhr) finalMIME() netload.MIMEType {
	if x.overrideMime != "" {
		if m, ok := netload.ParseMIMEType(x.overrideMime); ok {
			return m
		}
	}
	if x.resp != nil && x.resp.header != nil {
		if v, ok := x.resp.header.getRaw("content-type"); ok {
			if m, ok := netload.ExtractMIMEType([]string{v}); ok {
				return m
			}
		}
	}
	m, _ := netload.ParseMIMEType("text/xml")
	return m
}

func (x *xhr) charset() string {
	if x.overrideMime != "" {
		if m, ok := netload.ParseMIMEType(x.overrideMime); ok && m.Param("charset") != "" {
			return m.Param("charset")
		}
	}
	if x.resp != nil && x.resp.header != nil {
		if v, ok := x.resp.header.getRaw("content-type"); ok {
			if m, ok := netload.ExtractMIMEType([]string{v}); ok {
				return m.Param("charset")
			}
		}
	}
	return ""
}

func (x *xhr) body() []byte {
	if x.resp == nil {
		return nil
	}
	return x.resp.body
}

func (x *xhr) text() string {
	return decodeWithBOM(x.body(), x.charset())
}

// requestError implements the XHR "request error steps". For synchronous
// requests it returns the exception to throw.
func (x *xhr) requestError(event, exception string) error {
	x.state = xhrDone
	x.sendFlag = false
	x.resp = nil
	x.hasCached = false
	if !x.async {
		return DOMErr(exception, "Failed to execute 'send' on 'XMLHttpRequest': Failed to load '"+x.urlStr+"'.")
	}
	gen := x.gen
	x.w.FireEvent(x, "readystatechange", false, false)
	if x.gen != gen {
		return nil
	}
	if !x.uploadComplete {
		x.uploadComplete = true
		if x.uploadListeners {
			x.progress(x.upload, event, 0, 0)
			x.progress(x.upload, "loadend", 0, 0)
		}
	}
	x.progress(x, event, 0, 0)
	x.progress(x, "loadend", 0, 0)
	return nil
}

// handleResponse processes a completed fetch (async or sync).
func (x *xhr) handleResponse(resp *netResponse) {
	if x.scrPlan != nil && resp != nil {
		resp.body = x.w.transformResponseBody(resp, x.scrPlan)
		x.scrPlan = nil
	}
	gen := x.gen
	x.resp = resp
	x.hasCached = false
	if !x.uploadComplete {
		x.uploadComplete = true
		if x.uploadListeners && x.async {
			x.progress(x.upload, "progress", x.reqBodyLen, x.reqBodyLen)
			x.progress(x.upload, "load", x.reqBodyLen, x.reqBodyLen)
			x.progress(x.upload, "loadend", x.reqBodyLen, x.reqBodyLen)
			if x.gen != gen {
				return
			}
		}
	}
	x.state = xhrHeadersReceived
	if x.async {
		x.w.FireEvent(x, "readystatechange", false, false)
		if x.gen != gen || x.state != xhrHeadersReceived {
			return
		}
	}
	n := len(resp.body)
	total := 0
	if v, ok := resp.header.getRaw("content-length"); ok {
		if i := atoiSafe(v); i >= 0 {
			total = i
		}
	}
	if n > 0 && x.async {
		x.state = xhrLoading
		x.w.FireEvent(x, "readystatechange", false, false)
		if x.gen != gen {
			return
		}
	}
	if x.async {
		x.progress(x, "progress", n, total)
		if x.gen != gen {
			return
		}
	}
	x.state = xhrDone
	x.sendFlag = false
	x.w.FireEvent(x, "readystatechange", false, false)
	if x.gen != gen {
		return
	}
	x.progress(x, "load", n, total)
	if x.gen != gen {
		return
	}
	x.progress(x, "loadend", n, total)
}

func atoiSafe(s string) int {
	s = trimHTTPWS(s)
	if s == "" || len(s) > 15 {
		return -1
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func (w *Window) installXHR() {
	et := w.DefineClass("XMLHttpRequestEventTarget", "EventTarget", nil, 0)
	et.Handlers("loadstart", "progress", "abort", "error", "load", "timeout", "loadend")
	up := w.DefineClass("XMLHttpRequestUpload", "XMLHttpRequestEventTarget", nil, 0)
	_ = up

	xc := w.DefineClass("XMLHttpRequest", "XMLHttpRequestEventTarget", func(c *Call) js.Value {
		x := &xhr{w: w, headers: &headers{}}
		x.SetJSObject(c.This.Object())
		x.upload = &xhrUpload{}
		x.upload.SetJSObject(w.rt.NewHostObject(w.classes["XMLHttpRequestUpload"].JS, x.upload))
		c.This.Object().SetHost(x)
		return js.Undefined
	}, 0)
	xc.Const("UNSENT", 0).Const("OPENED", 1).Const("HEADERS_RECEIVED", 2).Const("LOADING", 3).Const("DONE", 4)
	xh := func(c *Call) *xhr { return HostAs[*xhr](c) }
	xc.Handlers("readystatechange")
	xc.Getter("readyState", func(c *Call) js.Value { return Int(xh(c).state) })
	xc.Getter("upload", func(c *Call) js.Value { return xh(c).upload.JSObject().Value() })

	xc.Method("open", 2, func(c *Call) js.Value {
		x := xh(c)
		c.Need(2)
		m, ok := byteString(c.Str(0))
		if !ok || !isToken(m) {
			c.DOMError("SyntaxError", "Failed to execute 'open' on 'XMLHttpRequest': '"+c.Str(0)+"' is not a valid HTTP method.")
		}
		if forbiddenMethods[strings.ToUpper(m)] {
			c.DOMError("SecurityError", "Failed to execute 'open' on 'XMLHttpRequest': '"+m+"' HTTP method is unsupported.")
		}
		m = normalizeMethodName(m)
		base, _ := parseURL(w.baseURL().String(), nil)
		rec, ok := parseURL(c.Str(1), base)
		if !ok {
			c.DOMError("SyntaxError", "Failed to execute 'open' on 'XMLHttpRequest': Invalid URL")
		}
		w.encodeRecQuery(rec, c.Str(1))
		async := true
		if len(c.Args) >= 3 {
			async = c.Bool(2)
		}
		user, pass := rec.Username, rec.Password
		userSet := rec.IncludesCredentials()
		if len(c.Args) >= 4 && !c.Arg(3).IsNullish() {
			user, userSet = pctEncodeString(c.Str(3), inUserinfoSet), true
		}
		if len(c.Args) >= 5 && !c.Arg(4).IsNullish() {
			pass, userSet = pctEncodeString(c.Str(4), inUserinfoSet), true
		}
		rec.Username, rec.Password = "", ""
		if !async && (x.timeout != 0 || x.responseType != "") {
			c.DOMError("InvalidAccessError", "Failed to execute 'open' on 'XMLHttpRequest': Synchronous requests must not set a timeout or responseType.")
		}
		x.terminate()
		x.sendFlag = false
		x.uploadListeners = false
		x.method = m
		x.urlStr = rec.String()
		x.auth = ""
		if userSet {
			x.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(string(pctDecode(user))+":"+string(pctDecode(pass))))
		}
		x.async = async
		x.headers = &headers{}
		x.resp = nil
		x.hasCached = false
		x.scrPlan = nil
		if x.state != xhrOpened {
			x.state = xhrOpened
			w.FireEvent(x, "readystatechange", false, false)
		}
		return js.Undefined
	})
	xc.Method("setRequestHeader", 2, func(c *Call) js.Value {
		x := xh(c)
		c.Need(2)
		name, value := c.ByteStr(0), trimHTTPWS(c.ByteStr(1))
		if x.state != xhrOpened || x.sendFlag {
			c.DOMError("InvalidStateError", "Failed to execute 'setRequestHeader' on 'XMLHttpRequest': The object's state must be OPENED.")
		}
		if !isToken(name) {
			c.DOMError("SyntaxError", "Failed to execute 'setRequestHeader' on 'XMLHttpRequest': '"+name+"' is not a valid HTTP header field name.")
		}
		if !validHeaderValue(value) {
			c.DOMError("SyntaxError", "Failed to execute 'setRequestHeader' on 'XMLHttpRequest': '"+value+"' is not a valid HTTP header field value.")
		}
		if isForbiddenRequestHeader(name, value) {
			return js.Undefined
		}
		if x.headers.totalBytes()+len(name)+len(value)+2 > maxHeaderBytes {
			c.RangeError("Failed to execute 'setRequestHeader' on 'XMLHttpRequest': request headers too large.")
		}
		if old, ok := x.headers.getRaw(name); ok {
			x.headers.rawSet(name, old+", "+value)
		} else if len(x.headers.list) < 4096 {
			x.headers.list = append(x.headers.list, kvPair{strings.ToLower(name), value})
		}
		return js.Undefined
	})
	xc.Prop("timeout", func(c *Call) js.Value { return Num(float64(xh(c).timeout)) }, func(c *Call, v js.Value) {
		x := xh(c)
		t := toUint32(w.toNum(v))
		if !x.async && x.state != xhrUnsent {
			c.DOMError("InvalidAccessError", "Failed to set the 'timeout' property on 'XMLHttpRequest': Timeouts cannot be set for synchronous requests made from a document.")
		}
		x.timeout = t
	})
	xc.Prop("withCredentials", func(c *Call) js.Value { return Bool(xh(c).withCredentials) }, func(c *Call, v js.Value) {
		x := xh(c)
		if (x.state != xhrUnsent && x.state != xhrOpened) || x.sendFlag {
			c.DOMError("InvalidStateError", "Failed to set the 'withCredentials' property on 'XMLHttpRequest': The value may only be set if the object's state is UNSENT or OPENED.")
		}
		x.withCredentials = w.toBool(v)
	})
	xc.Prop("responseType", func(c *Call) js.Value { return Str(xh(c).responseType) }, func(c *Call, v js.Value) {
		x := xh(c)
		s := w.toStr(v)
		switch s {
		case "", "arraybuffer", "blob", "document", "json", "text":
		default:
			return
		}
		if x.state == xhrLoading || x.state == xhrDone {
			c.DOMError("InvalidStateError", "Failed to set the 'responseType' property on 'XMLHttpRequest': The response type cannot be set if the object's state is LOADING or DONE.")
		}
		if !x.async && x.state != xhrUnsent {
			c.DOMError("InvalidAccessError", "Failed to set the 'responseType' property on 'XMLHttpRequest': The response type cannot be changed for synchronous requests made from a document.")
		}
		x.responseType = s
	})
	xc.Method("overrideMimeType", 1, func(c *Call) js.Value {
		x := xh(c)
		c.Need(1)
		if x.state == xhrLoading || x.state == xhrDone {
			c.DOMError("InvalidStateError", "Failed to execute 'overrideMimeType' on 'XMLHttpRequest': MimeType cannot be overridden when the state is LOADING or DONE.")
		}
		s := c.Str(0)
		if m, ok := netload.ParseMIMEType(s); ok {
			x.overrideMime = m.String()
		} else {
			x.overrideMime = "application/octet-stream"
		}
		return js.Undefined
	})
	xc.Method("send", 0, func(c *Call) js.Value {
		x := xh(c)
		if x.state != xhrOpened || x.sendFlag {
			c.DOMError("InvalidStateError", "Failed to execute 'send' on 'XMLHttpRequest': The object's state must be OPENED.")
		}
		bv := c.Arg(0)
		if x.method == "GET" || x.method == "HEAD" {
			bv = js.Null
		}
		var data []byte
		hasBody := false
		if !bv.IsNullish() {
			hasBody = true
			ct := ""
			isDocOrString := false
			if n := w.nodeOf(bv); n != nil && n.Type == dom.DocumentNode {
				isDocOrString = true
				data = []byte(w.serializeNode(n))
				if n.OwnerDocument != nil && n.OwnerDocument.IsHTML {
					ct = "text/html;charset=UTF-8"
				} else {
					ct = "application/xml;charset=UTF-8"
				}
			} else {
				isDocOrString = bv.IsString()
				data, ct = c.extractBody(bv)
			}
			if old, ok := x.headers.getRaw("content-type"); ok {
				if isDocOrString {
					if m, ok := netload.ParseMIMEType(old); ok && m.Param("charset") != "" && !strings.EqualFold(m.Param("charset"), "UTF-8") {
						for i := range m.Params {
							if m.Params[i].Name == "charset" {
								m.Params[i].Value = "UTF-8"
							}
						}
						x.headers.rawSet("content-type", m.String())
					}
				}
			} else if ct != "" {
				x.headers.rawSet("content-type", ct)
			}
		}
		x.uploadListeners = x.upload.Listeners().Len() > 0
		u, err := netload.ParseURL(x.urlStr)
		if err != nil {
			c.DOMError("SyntaxError", "Failed to execute 'send' on 'XMLHttpRequest': Invalid URL")
		}
		u = w.cspUpgrade(u) // upgrade-insecure-requests (csp.go)
		docURL, org := w.netContext()
		hdr := x.headers.toHTTP()
		if x.auth != "" && hdr.Get("Authorization") == "" {
			hdr.Set("Authorization", x.auth)
		}
		cred := "same-origin"
		if x.withCredentials {
			cred = "include"
		}
		nr := &netRequest{url: u, method: x.method, header: hdr, body: data, mode: "cors", credentials: cred,
			cache: "default", redirect: "follow", referrer: w.clientReferrer("client"), docURL: docURL, origin: org.Serialize(), org: org,
			topURL: w.topDocURL(), preflight: x.uploadListeners && hasBody, loader: w.host.Loader(), space: w.addrSpace(),
			crossSite: w.crossSiteAncestor(), refPolicy: w.docReferrerPolicy(), // referrer.go
			blobClient: w.blobClient()} // network_blob.go
		if !hasBody {
			nr.body = nil
		}
		w.cspNetRequest(nr)
		w.swNetRequest(nr, "") // sw_fetch.go: through the controlling service worker
		x.reqBodyLen = len(data)
		x.uploadComplete = !hasBody
		x.sendFlag = true
		x.resp = nil
		x.hasCached = false
		x.scrPlan = nil

		if w.scr != nil {
			if synth, blocked := w.scriptletPreventXHR(x, data); blocked {
				if !x.async {
					x.handleResponse(synth)
					return js.Undefined
				}
				gen := x.gen
				x.progress(x, "loadstart", 0, 0)
				if x.gen != gen || x.state != xhrOpened || !x.sendFlag {
					return js.Undefined
				}
				w.Post("networking", func() {
					if x.gen == gen && x.sendFlag {
						x.handleResponse(synth)
					}
				})
				return js.Undefined
			}
			x.scrPlan = w.matchXHRResponseRules(x, data)
		}

		if !x.async {
			if !w.cspAllowsRequest(csp.ConnectSrc, u) {
				c.Check(x.requestError("error", "NetworkError"))
				return js.Undefined
			}
			ctx, cancel := w.ctx, context.CancelFunc(func() {})
			if x.timeout > 0 {
				ctx, cancel = context.WithTimeout(ctx, time.Duration(x.timeout)*time.Millisecond)
			}
			resp, err := w.fetchSync(ctx, nr, "xmlhttprequest")
			cancel()
			if err == errSyncInterrupted {
				return js.Undefined // wrapFn turns this into the termination
			}
			if err != nil {
				w.consoleOut("error", "XMLHttpRequest "+x.urlStr+": "+err.Error())
				if ne, ok := err.(*netError); ok && ne.timeout {
					c.Check(x.requestError("timeout", "TimeoutError"))
				}
				c.Check(x.requestError("error", "NetworkError"))
				return js.Undefined
			}
			x.handleResponse(resp)
			return js.Undefined
		}

		// a loadstart listener may abort, or open() and send() again (which
		// then owns the request): this send() continues only if neither
		// happened
		gen := x.gen
		x.progress(x, "loadstart", 0, 0)
		if x.gen == gen && !x.uploadComplete && x.uploadListeners {
			x.progress(x.upload, "loadstart", 0, x.reqBodyLen)
		}
		if x.gen != gen || x.state != xhrOpened || !x.sendFlag {
			return js.Undefined
		}
		if !w.cspAllowsRequest(csp.ConnectSrc, u) {
			// blocked by connect-src: a network error from a task, as in
			// Chromium (send() does not throw)
			w.Post("networking", func() {
				if x.gen == gen && x.sendFlag {
					x.requestError("error", "NetworkError")
				}
			})
			return js.Undefined
		}
		ctx, cancel := context.WithCancel(w.ctx)
		x.cancel = cancel
		if x.timeout > 0 {
			x.timer = w.addTimer(float64(x.timeout), false, func() {
				x.timer = 0
				if x.gen != gen || !x.sendFlag {
					return
				}
				x.terminate()
				x.requestError("timeout", "TimeoutError")
			})
		}
		// the page's request scheduler bounds concurrency and buffered
		// bytes (netbudget.go); abort/timeout cancel ctx, which also
		// withdraws a request still waiting for a slot
		var ticket *netTicket
		ticket = w.fetchScheduled(ctx, nr, "xmlhttprequest", func(fn func()) { w.Post("networking", fn) }, func(resp *netResponse, err error) {
			if x.gen != gen {
				return
			}
			x.cancel = nil
			cancel()
			if x.timer != 0 {
				w.clearTimer(x.timer)
				x.timer = 0
			}
			if err != nil {
				w.consoleOut("error", "XMLHttpRequest "+x.urlStr+": "+err.Error())
				x.requestError("error", "NetworkError")
				return
			}
			x.handleResponse(resp)
		})
		x.cancel = func() {
			cancel()
			ticket.cancel()
		}
		return js.Undefined
	})
	xc.Method("abort", 0, func(c *Call) js.Value {
		x := xh(c)
		x.terminate()
		if (x.state == xhrOpened && x.sendFlag) || x.state == xhrHeadersReceived || x.state == xhrLoading {
			x.requestError("abort", "AbortError")
		}
		if x.state == xhrDone {
			x.state = xhrUnsent
			x.resp = nil
			x.hasCached = false
		}
		return js.Undefined
	})
	xc.Getter("responseURL", func(c *Call) js.Value {
		x := xh(c)
		if x.resp == nil {
			return Str("")
		}
		return Str(x.resp.url)
	})
	xc.Getter("status", func(c *Call) js.Value {
		x := xh(c)
		if x.resp == nil {
			return Int(0)
		}
		return Int(x.resp.status)
	})
	xc.Getter("statusText", func(c *Call) js.Value {
		x := xh(c)
		if x.resp == nil {
			return Str("")
		}
		return Str(latin1([]byte(x.resp.statusText)))
	})
	xc.Method("getResponseHeader", 1, func(c *Call) js.Value {
		x := xh(c)
		c.Need(1)
		name := c.ByteStr(0)
		if x.resp == nil || x.state < xhrHeadersReceived || !isToken(name) {
			return js.Null
		}
		v, ok := x.resp.header.getRaw(name)
		return StrOrNull(latin1([]byte(v)), ok)
	})
	xc.Method("getAllResponseHeaders", 0, func(c *Call) js.Value {
		x := xh(c)
		if x.resp == nil || x.state < xhrHeadersReceived {
			return Str("")
		}
		var b strings.Builder
		for _, kv := range x.resp.header.sorted() {
			b.WriteString(kv.name)
			b.WriteString(": ")
			b.WriteString(kv.value)
			b.WriteString("\r\n")
		}
		return Str(latin1([]byte(b.String())))
	})
	xc.Getter("responseText", func(c *Call) js.Value {
		x := xh(c)
		if x.responseType != "" && x.responseType != "text" {
			c.DOMError("InvalidStateError", "Failed to read the 'responseText' property from 'XMLHttpRequest': The value is only accessible if the object's 'responseType' is '' or 'text' (was '"+x.responseType+"').")
		}
		if x.state != xhrLoading && x.state != xhrDone {
			return Str("")
		}
		return Str(x.text())
	})
	xc.Getter("responseXML", func(c *Call) js.Value {
		x := xh(c)
		if x.responseType != "" && x.responseType != "document" {
			c.DOMError("InvalidStateError", "Failed to read the 'responseXML' property from 'XMLHttpRequest': The value is only accessible if the object's 'responseType' is '' or 'document' (was '"+x.responseType+"').")
		}
		if x.state != xhrDone {
			return js.Null
		}
		return w.xhrDocument(x)
	})
	xc.Getter("response", func(c *Call) js.Value {
		x := xh(c)
		switch x.responseType {
		case "", "text":
			if x.state != xhrLoading && x.state != xhrDone {
				return Str("")
			}
			return Str(x.text())
		}
		if x.state != xhrDone || x.resp == nil {
			return js.Null
		}
		if x.hasCached {
			return x.cached
		}
		var v js.Value = js.Null
		switch x.responseType {
		case "arraybuffer":
			ab, err := w.NewArrayBuffer(x.body())
			c.Check(err)
			v = ab
		case "blob":
			v = w.newBlob(&blobData{data: x.body(), typ: normalizeBlobType(x.finalMIME().String())})
		case "document":
			return w.xhrDocument(x)
		case "json":
			if jv, err := w.rt.JSONParse(decodeUTF8BOM(x.body())); err == nil {
				v = jv
			}
		}
		x.cached, x.hasCached = v, true
		return v
	})
}

// xhrDocument implements the document response.
func (w *Window) xhrDocument(x *xhr) js.Value {
	if x.resp == nil || w.wk != nil { // workers have no Document
		return js.Null
	}
	if x.resp == nil {
		return js.Null
	}
	if x.hasCached {
		return x.cached
	}
	m := x.finalMIME()
	var v js.Value = js.Null
	switch {
	case m.IsHTML():
		if x.responseType != "document" {
			return js.Null
		}
		src, enc := netload.DecodeHTMLForXHR(x.body(), x.charset())
		d, _ := html.ParseChecked(src, w.scriptParseOptions(x.resp.url)) // interruptible, budgeted (dombudget.go)
		d.ScriptingEnabled = false
		d.ReadyState = "complete"
		d.URL = x.resp.url
		d.ContentType = "text/html"
		d.CharacterSet = enc
		v = w.Wrap(&d.Node)
	case m.IsXML():
		d, err := xml.ParseBytes(x.body(), xml.Options{URL: x.resp.url, ContentType: m.Essence(), Charset: x.charset()})
		if err == nil && d != nil {
			v = w.Wrap(&d.Node)
		}
	}
	x.cached, x.hasCached = v, true
	return v
}
