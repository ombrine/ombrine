//go:build linux

package wpt

import (
	"encoding/json"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Python handlers reimplemented in Go. Only cheap, frequently used ones
// are ported; any other *.py request gets a 404 and is recorded against
// the requesting test (reported as SKIP "needs handler" when the test
// does not fully pass). Each port follows the .py file at the same path
// in the WPT checkout; keep them close to the original semantics.

// handlerCtx is the request/response API handlers use.
type handlerCtx struct {
	s      *Server
	w      http.ResponseWriter
	r      *http.Request
	scheme string
	tc     *testCtx
	sc     *subContext

	query   url.Values
	body    []byte
	bodyRd  bool
	written bool
}

// maxHandlerBody caps request bodies read by handlers.
const maxHandlerBody = 16 << 20

// Query returns all values of a query parameter (raw query, as wptserve
// request.GET; keys and values are percent-decoded).
func (h *handlerCtx) Query() url.Values {
	if h.query == nil {
		h.query, _ = url.ParseQuery(h.r.URL.RawQuery)
		if h.query == nil {
			h.query = url.Values{}
		}
	}
	return h.query
}

// GET returns the first value of a query parameter.
func (h *handlerCtx) GET(name string) (string, bool) {
	vs, ok := h.Query()[name]
	if !ok || len(vs) == 0 {
		return "", false
	}
	return vs[0], true
}

// GETDefault returns the first value of a query parameter or def.
func (h *handlerCtx) GETDefault(name, def string) string {
	if v, ok := h.GET(name); ok {
		return v
	}
	return def
}

// Has reports whether the query has the parameter.
func (h *handlerCtx) Has(name string) bool { _, ok := h.Query()[name]; return ok }

// Body returns the request body (capped).
func (h *handlerCtx) Body() []byte {
	if !h.bodyRd {
		h.bodyRd = true
		if h.r.Body != nil {
			h.body, _ = io.ReadAll(io.LimitReader(h.r.Body, maxHandlerBody))
		}
	}
	return h.body
}

// POST returns the first value of an urlencoded body parameter.
func (h *handlerCtx) POST(name string) (string, bool) {
	ct := h.r.Header.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(ct), "application/x-www-form-urlencoded") {
		return "", false
	}
	v, _ := url.ParseQuery(string(h.Body()))
	if vs, ok := v[name]; ok && len(vs) > 0 {
		return vs[0], true
	}
	return "", false
}

// Header returns a request header ("" if absent) and whether it exists.
func (h *handlerCtx) Header(name string) (string, bool) {
	vs := h.r.Header.Values(name)
	if len(vs) == 0 {
		if strings.EqualFold(name, "host") {
			return h.r.Host, true
		}
		return "", false
	}
	return strings.Join(vs, ", "), true
}

// RawHeaders returns the request headers as (name, value) pairs in a
// stable order (Go does not keep the wire order or case).
func (h *handlerCtx) RawHeaders() [][2]string {
	var out [][2]string
	out = append(out, [2]string{"Host", h.r.Host})
	keys := make([]string, 0, len(h.r.Header))
	for k := range h.r.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range h.r.Header[k] {
			out = append(out, [2]string{k, v})
		}
	}
	if h.r.ContentLength > 0 && h.r.Header.Get("Content-Length") == "" {
		out = append(out, [2]string{"Content-Length", strconv.FormatInt(h.r.ContentLength, 10)})
	}
	return out
}

// Respond writes the response (once).
func (h *handlerCtx) Respond(status int, headers [][2]string, body []byte) {
	if h.written {
		return
	}
	h.written = true
	resp := &response{status: status, headers: headers, body: body}
	h.s.write(h.w, h.r, resp, h.sc)
}

// Text is Respond with a string body.
func (h *handlerCtx) Text(status int, headers [][2]string, body string) {
	h.Respond(status, headers, []byte(body))
}

// Sleep waits d (capped at 30s) or until the client goes away.
func (h *handlerCtx) Sleep(d time.Duration) {
	d = min(d, 30*time.Second)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-h.r.Context().Done():
	}
}

// stash is wptserve's cross-request key/value store, keyed by (path, key).
type stash struct {
	mu sync.Mutex
	m  map[string]any
}

func newStash() *stash { return &stash{m: map[string]any{}} }

func (s *stash) key(path, key string) string { return path + "\x00" + key }

// Put stores a value. wptserve raises when the key exists; we overwrite.
func (s *stash) Put(path, key string, v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) > 100000 {
		s.m = map[string]any{}
	}
	s.m[s.key(path, key)] = v
}

// Take removes and returns a value (nil if absent).
func (s *stash) Take(path, key string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.key(path, key)
	v, ok := s.m[k]
	if !ok {
		return nil
	}
	delete(s.m, k)
	return v
}

// stashPath is the default stash path: the request path (wptserve uses
// request.url_parts.path).
func (h *handlerCtx) stashPath() string { return h.r.URL.Path }

var goHandlers = map[string]func(*handlerCtx){}

func handle(paths []string, f func(*handlerCtx)) {
	for _, p := range paths {
		goHandlers[p] = f
	}
}

func hdr(kv ...string) [][2]string {
	var out [][2]string
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, [2]string{kv[i], kv[i+1]})
	}
	return out
}

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}

func init() {
	// common/redirect.py
	handle([]string{"/common/redirect.py"}, func(h *handlerCtx) {
		status := 302
		if v, ok := h.GET("status"); ok {
			status = atoiDefault(v, 302)
		}
		loc, _ := h.GET("location")
		hs := hdr("Location", loc)
		if h.Has("enable-cors") {
			if o, ok := h.Header("Origin"); ok && o != "" {
				hs = append(hs, hdr("Content-Type", "text/plain", "Access-Control-Allow-Origin", o, "Access-Control-Allow-Credentials", "true")...)
			}
		}
		h.Text(status, hs, "")
	})

	// fetch/api/resources/redirect.py
	handle([]string{"/fetch/api/resources/redirect.py"}, func(h *handlerCtx) {
		type data struct {
			Count     int
			Preflight string
		}
		st := data{Preflight: "0"}
		status := 302
		hs := hdr("Content-Type", "text/plain", "Cache-Control", "no-cache", "Pragma", "no-cache")
		if o, ok := h.Header("Origin"); ok {
			hs = append(hs, hdr("Access-Control-Allow-Origin", o, "Access-Control-Allow-Credentials", "true")...)
		} else {
			hs = append(hs, hdr("Access-Control-Allow-Origin", "*")...)
		}
		token, hasToken := h.GET("token")
		if hasToken {
			if v, ok := h.s.stash.Take(h.stashPath(), token).(data); ok {
				st = v
			}
		}
		if h.r.Method == "OPTIONS" {
			if v, ok := h.GET("allow_headers"); ok {
				hs = append(hs, hdr("Access-Control-Allow-Headers", v)...)
			}
			st.Preflight = "1"
			if !h.Has("redirect_preflight") {
				if hasToken {
					h.s.stash.Put(h.stashPath(), token, st)
				}
				h.Text(200, hs, "")
				return
			}
		}
		if v, ok := h.GET("redirect_status"); ok {
			status = atoiDefault(v, 302)
		} else if v, ok := h.POST("redirect_status"); ok {
			status = atoiDefault(v, 302)
		}
		st.Count++
		if loc, ok := h.GET("location"); ok {
			if !h.Has("simple") {
				u, err := url.Parse(loc)
				if err == nil && (u.Scheme == "" || u.Scheme == "http" || u.Scheme == "https") {
					if strings.Contains(loc, "?") {
						loc += "&"
					} else {
						loc += "?"
					}
					// urlencode of the first value of every parameter, in
					// query order.
					var parts []string
					seen := map[string]bool{}
					for _, kv := range strings.Split(h.r.URL.RawQuery, "&") {
						k, _, _ := strings.Cut(kv, "=")
						dk, err := url.QueryUnescape(k)
						if err != nil || seen[dk] {
							continue
						}
						seen[dk] = true
						v, _ := h.GET(dk)
						parts = append(parts, url.QueryEscape(dk)+"="+url.QueryEscape(v))
					}
					loc += strings.Join(parts, "&")
					loc += "&count=" + strconv.Itoa(st.Count)
				}
			}
			hs = append(hs, hdr("Location", loc)...)
		}
		if v, ok := h.GET("redirect_referrerpolicy"); ok {
			hs = append(hs, hdr("Referrer-Policy", v)...)
		}
		if v, ok := h.GET("delay"); ok {
			f, _ := strconv.ParseFloat(v, 64)
			h.Sleep(time.Duration(f * float64(time.Millisecond)))
		}
		if hasToken {
			h.s.stash.Put(h.stashPath(), token, st)
			if v, ok := h.GET("max_count"); ok {
				if st.Count > atoiDefault(v, 0) {
					h.Text(200, nil, strconv.Itoa(st.Count-1))
					return
				}
			}
		}
		h.Text(status, hs, "")
	})

	// xhr/resources/content.py
	handle([]string{"/xhr/resources/content.py"}, func(h *handlerCtx) {
		ct := "text/plain"
		if v, ok := h.GET("response_charset_label"); ok {
			ct += ";charset=" + v
		}
		q := h.r.URL.RawQuery
		if q == "" {
			q = "NO"
		}
		cl, ok := h.Header("Content-Length")
		if !ok {
			if h.r.ContentLength > 0 {
				cl = strconv.FormatInt(h.r.ContentLength, 10)
			} else if h.r.ContentLength == 0 && h.r.Method != "GET" && h.r.Method != "HEAD" && h.r.Body != nil && h.r.Body != http.NoBody {
				cl = "0"
			} else {
				cl = "NO"
			}
		}
		ctype, ok := h.Header("Content-Type")
		if !ok {
			ctype = "NO"
		}
		hs := hdr("Content-type", ct, "X-Request-Method", h.r.Method, "X-Request-Query", q,
			"X-Request-Content-Length", cl, "X-Request-Content-Type", ctype)
		var body []byte
		if v, ok := h.GET("content"); ok {
			body = []byte(v)
		} else {
			body = h.Body()
		}
		h.Respond(200, hs, body)
	})

	// cors/resources/cors-makeheader.py
	handle([]string{"/cors/resources/cors-makeheader.py"}, func(h *handlerCtx) {
		origin := "none"
		if o, ok := h.Header("Origin"); ok && o != "" {
			origin = o
		}
		origin = h.GETDefault("origin", origin)
		if h.Has("check") {
			token := h.GETDefault("token", "")
			v := h.s.stash.Take(h.stashPath(), token)
			body := "0"
			if v != nil {
				if h.GETDefault("check", "") == "keep" {
					h.s.stash.Put(h.stashPath(), token, v)
				}
				body = "1"
			}
			h.Text(200, hdr("Content-Type", "text/plain"), body)
			return
		}
		var hs [][2]string
		set := func(k, v string) {
			for i := range hs {
				if strings.EqualFold(hs[i][0], k) {
					hs[i][1] = v
					return
				}
			}
			hs = append(hs, [2]string{k, v})
		}
		if origin != "none" {
			set("Access-Control-Allow-Origin", origin)
		}
		if v, ok := h.GET("origin2"); ok {
			hs = append(hs, [2]string{"Access-Control-Allow-Origin", v})
		}
		if v, ok := h.GET("headers"); ok {
			set("Access-Control-Allow-Headers", v)
		}
		if v, ok := h.GET("credentials"); ok {
			set("Access-Control-Allow-Credentials", v)
		}
		if v, ok := h.GET("methods"); ok {
			set("Access-Control-Allow-Methods", v)
		}
		code := 0
		if v, ok := h.GET("code"); ok && v != "" {
			code = atoiDefault(v, 0)
		}
		if h.r.Method == "OPTIONS" {
			if v, ok := h.GET("preflight"); ok {
				code = atoiDefault(v, 0)
			}
			if v, ok := h.GET("token"); ok {
				h.s.stash.Put(h.stashPath(), v, true)
			}
		}
		if v, ok := h.GET("location"); ok {
			if code == 0 {
				code = 302
			}
			if code >= 300 && code < 400 {
				set("Location", v)
			}
		}
		m := map[string]any{}
		for _, kv := range h.RawHeaders() {
			name := strings.ToLower(kv[0])
			if prev, ok := m[name]; ok {
				switch p := prev.(type) {
				case string:
					m[name] = []string{p, kv[1]}
				case []string:
					m[name] = append(p, kv[1])
				}
				continue
			}
			m[name] = kv[1]
		}
		m["get_value"] = h.GETDefault("get_value", "")
		body, _ := json.Marshal(m)
		if code == 0 {
			code = 200
		}
		h.Respond(code, hs, body)
	})

	// fetch/api/resources/inspect-headers.py
	handle([]string{"/fetch/api/resources/inspect-headers.py"}, func(h *handlerCtx) {
		var hs [][2]string
		var checked []string
		if v, ok := h.GET("headers"); ok {
			checked = strings.Split(v, "|")
			for _, name := range checked {
				if val, ok := h.Header(name); ok {
					hs = append(hs, [2]string{"x-request-" + name, val})
				}
			}
		}
		if h.Has("cors") {
			if o, ok := h.Header("Origin"); ok {
				hs = append(hs, [2]string{"Access-Control-Allow-Origin", o})
			} else {
				hs = append(hs, [2]string{"Access-Control-Allow-Origin", "*"})
			}
			hs = append(hs, hdr("Access-Control-Allow-Credentials", "true", "Access-Control-Allow-Methods", "GET, POST, HEAD")...)
			var exp []string
			for _, c := range checked {
				exp = append(exp, "x-request-"+c)
			}
			hs = append(hs, [2]string{"Access-Control-Expose-Headers", strings.Join(exp, ", ")})
			if v, ok := h.GET("allow_headers"); ok {
				hs = append(hs, [2]string{"Access-Control-Allow-Headers", v})
			} else {
				var names []string
				for _, kv := range h.RawHeaders() {
					names = append(names, strings.ToLower(kv[0]))
				}
				hs = append(hs, [2]string{"Access-Control-Allow-Headers", strings.Join(names, ", ")})
			}
		}
		hs = append(hs, [2]string{"content-type", "text/plain"})
		h.Text(200, hs, "")
	})

	// xhr/resources/inspect-headers.py
	handle([]string{"/xhr/resources/inspect-headers.py"}, func(h *handlerCtx) {
		var hs [][2]string
		if h.Has("cors") {
			hs = hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Credentials", "true",
				"Access-Control-Allow-Methods", "GET, POST, PUT, FOO", "Access-Control-Allow-Headers", "x-test, x-foo",
				"Access-Control-Expose-Headers", "x-request-method, x-request-content-type, x-request-query, x-request-content-length")
		}
		hs = append(hs, [2]string{"content-type", "text/plain"})
		fv := h.GETDefault("filter_value", "")
		fn := strings.ToLower(h.GETDefault("filter_name", ""))
		var b strings.Builder
		for _, kv := range h.RawHeaders() {
			name := strings.ToLower(kv[0])
			if fv != "" {
				if kv[1] == fv {
					b.WriteString(name + ",")
				}
			} else if name == fn {
				b.WriteString(name + ": " + kv[1] + "\n")
			}
		}
		h.Text(200, hs, b.String())
	})
}

// canonical is textproto's canonical header key (helper for ports).
func canonical(s string) string { return textproto.CanonicalMIMEHeaderKey(s) }
