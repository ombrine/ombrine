package agent

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/netload"
)

// Network observation: WrapLoader installs a netload.Observer (every
// Fetch with its outcome; it also fails fetches of tabs emulating
// offline). The loader's Blocker is left alone: the engine recognizes
// the content blocker by its type. Requests are attributed to a tab's Recorder by the page
// that started them (engine.PageFromContext: engine fetches carry their
// document's context) or, for fetches without it (fetch()/XHR from
// webapi), by the top-level URL the request belongs to.

var registry struct {
	sync.RWMutex
	pages map[*engine.Page]*Recorder
}

func registerPage(p *engine.Page, r *Recorder) {
	registry.Lock()
	if registry.pages == nil {
		registry.pages = map[*engine.Page]*Recorder{}
	}
	registry.pages[p] = r
	registry.Unlock()
}

func unregisterPage(p *engine.Page) {
	registry.Lock()
	delete(registry.pages, p)
	registry.Unlock()
}

// recorderFor finds the recorder a request belongs to (nil: none).
func recorderFor(ctx context.Context, req *netload.Request) *Recorder {
	registry.RLock()
	defer registry.RUnlock()
	if len(registry.pages) == 0 {
		return nil
	}
	if p := engine.PageFromContext(ctx); p != nil {
		return registry.pages[p]
	}
	// fallback: the tab whose current URL is the request's top-level
	// document (same origin and path), else the only registered tab
	top := req.TopLevel
	if top == nil {
		top = req.Initiator
	}
	var only *Recorder
	for _, r := range registry.pages {
		only = r
		if top == nil {
			continue
		}
		r.mu.Lock()
		u := r.lastURL
		r.mu.Unlock()
		if pu, err := url.Parse(u); err == nil && pu.Host == top.Host && pu.Scheme == top.Scheme && pu.Path == top.Path {
			return r
		}
	}
	if len(registry.pages) == 1 {
		return only
	}
	return nil
}

type netObserver struct{}

// WrapLoader prepares l for agent inspection: network observation and
// offline emulation. Call it before l's first fetch; it is cheap when no
// tab is being recorded.
func WrapLoader(l *netload.Loader) {
	if l == nil {
		return
	}
	if _, ok := l.Observer.(netObserver); !ok {
		l.Observer = netObserver{}
	}
}

// errOffline is the failure of fetches from a tab emulating offline.
var errOffline = errors.New("net::ERR_INTERNET_DISCONNECTED (offline emulation)")

func (netObserver) ObserveFetch(ctx context.Context, req *netload.Request) (func(*netload.Response, error), error) {
	if req.URL == nil {
		return nil, nil
	}
	r := recorderFor(ctx, req)
	if r == nil {
		return nil, nil
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme == "data" || scheme == "blob" || scheme == "about" {
		return nil, nil // inline data: not network traffic
	}
	var fail error
	if r.Offline() && scheme != "file" {
		fail = errOffline
	}
	e := &NetEntry{Start: time.Now(), Method: req.Method, URL: clipString(req.URL.String(), 4096),
		Dest: destName(req.Dest), ReqHeaders: clipHeader(req.Header)}
	if e.Method == "" {
		e.Method = "GET"
	}
	if req.Initiator != nil {
		e.Initiator = clipString(req.Initiator.String(), 1024)
	}
	e.ReqBodySize = int64(len(req.Body))
	e.curl = curlInfoFor(req)
	r.addNet(e)
	return func(resp *netload.Response, err error) {
		if resp != nil {
			streamEntries.Store(resp, streamEntry{r, e}) // taken by ObserveStream right after
		}
		r.finishNet(e, func(e *NetEntry) {
			e.Duration = time.Since(e.Start)
			if err != nil {
				e.Err = clipString(err.Error(), 512)
				e.Blocked = errors.Is(err, netload.ErrBlockedByClient)
			}
			if resp == nil {
				return
			}
			e.Status, e.StatusText = resp.Status, resp.StatusText
			e.MIME = resp.ContentType
			e.Proto = resp.Proto
			e.FromCache = resp.FromCache
			e.RespHeaders = clipHeader(resp.Header)
			e.Size = int64(len(resp.Body))
			if resp.Redirected {
				for i, u := range resp.URLList {
					if i >= 20 {
						break
					}
					e.Redirects = append(e.Redirects, clipString(u.String(), 1024))
				}
			}
			if textLike(resp.ContentType, resp.Header) && len(resp.Body) <= maxBodyBytes {
				e.body = append([]byte(nil), resp.Body...)
			}
			e.Streamed = resp.Header != nil && len(resp.Body) > 0 && resp.Header.Get("Content-Length") != "" &&
				resp.Header.Get("Content-Length") != itoa(len(resp.Body))
		})
	}, fail
}

// streamEntries hands a fetch's entry from its done function to
// ObserveStream, which netload calls right after it for every response
// (so nothing stays behind).
var streamEntries sync.Map // *netload.Response → streamEntry

type streamEntry struct {
	r *Recorder
	e *NetEntry
}

// ObserveStream follows a streamed body (FetchStream; live fetch() and
// EventSource bodies) after the response: its size, its end and, for
// text types, the body itself within maxBodyBytes (netload.StreamObserver).
func (netObserver) ObserveStream(resp *netload.Response, streamed bool) func([]byte, error) {
	v, ok := streamEntries.LoadAndDelete(resp)
	if !ok || !streamed {
		return nil
	}
	se := v.(streamEntry)
	se.r.mu.Lock()
	se.e.Streamed, se.e.streaming = true, true
	se.e.bodyGrow = textLike(resp.ContentType, resp.Header) && len(resp.Body) <= maxBodyBytes
	if se.e.bodyGrow && se.e.body == nil {
		se.e.body = []byte{} // kept, even before the first chunk
	}
	se.r.mu.Unlock()
	return func(b []byte, err error) { se.r.streamNet(se.e, b, err) }
}

// curlInfoFor copies what "Copy as cURL" needs of req (recorder.go).
func curlInfoFor(req *netload.Request) *curlInfo {
	c := &curlInfo{topNav: req.Dest == netload.DestDocument}
	if len(req.Body) <= maxReqBodyBytes {
		c.body = append([]byte(nil), req.Body...)
	}
	if s := req.URL.String(); len(s) > 4096 {
		c.urlClipped = true
		if len(s) <= maxCurlURLBytes {
			c.fullURL = s
		}
	}
	n := 0
	for k, vs := range req.Header {
		for _, v := range vs {
			n += len(k) + len(v)
		}
	}
	c.hdrClipped = n > maxHeaderBytes
	ref := req.Referrer
	if ref == nil {
		ref = req.Initiator
	}
	if ref != nil && !req.NoReferrer {
		c.referer = clipString(netload.ReferrerFor(req.ReferrerPolicy, ref, req.URL), 4096)
	}
	site := req.TopLevel
	if site == nil || c.topNav {
		site = req.Initiator
	}
	if site != nil {
		c.cookieSite = clipString(site.String(), 4096)
	}
	switch req.Credentials {
	case netload.CredentialsOmit:
		c.noCookies = true
	case netload.CredentialsSameOrigin:
		c.noCookies = req.Initiator != nil && !netload.SameOrigin(req.Initiator, req.URL)
	}
	return c
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func clipHeader(h http.Header) http.Header {
	if len(h) == 0 {
		return nil
	}
	out := http.Header{}
	total := 0
	for k, vs := range h {
		for _, v := range vs {
			total += len(k) + len(v)
			if total > maxHeaderBytes {
				out["X-Truncated"] = []string{"(more headers omitted)"}
				return out
			}
			out[k] = append(out[k], v)
		}
	}
	return out
}

func textLike(ct string, h http.Header) bool {
	if ct == "" && h != nil {
		ct = h.Get("Content-Type")
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mt = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	}
	switch {
	case strings.HasPrefix(mt, "text/"):
		return true
	case strings.HasSuffix(mt, "+json"), strings.HasSuffix(mt, "+xml"):
		return true
	}
	switch mt {
	case "application/json", "application/javascript", "application/x-javascript", "application/xml",
		"application/x-www-form-urlencoded", "application/manifest+json", "image/svg+xml", "application/ld+json":
		return true
	}
	return false
}

func destName(d netload.Destination) string {
	switch d {
	case netload.DestDocument:
		return "document"
	case netload.DestIframe:
		return "iframe"
	case netload.DestScript:
		return "script"
	case netload.DestStyle:
		return "style"
	case netload.DestImage:
		return "image"
	case netload.DestFont:
		return "font"
	case netload.DestEmpty:
		return "fetch"
	}
	return "other"
}
