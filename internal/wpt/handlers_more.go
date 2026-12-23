//go:build linux

package wpt

// More Python handlers reimplemented in Go (see handlers.go for the
// handlerCtx API). Each port follows the .py file at the same URL path in
// the WPT checkout, including its failure modes where cheap (a Python
// exception becomes a 500, e.g. a missing required query parameter or a
// header set to None because the request had no Origin).
//
// Not ported (requests keep getting the "needs handler" 404):
//   - fetch/api/resources/huge-response.py: streams 8 GiB.
//   - fetch/api/resources/echo-content.h2.py, redirect.h2.py: H2 frame handlers.
//   - fetch/api/resources/keepalive*: not in this directory; out of scope.
//   - xhr/resources/accept-language.py: returns a malformed list (broken in wptserve too) and is unused.
//   - cors/resources/checkandremove.py: calls stash.remove(), which wptserve lacks (always 500); unused.
//   - workers/support/dedicated-worker-in-shared-worker/controllable-script.py: 100+ lines, long-poll stash protocol.
//   - workers/same-site-cookies/resources/*.py: tentative tests; depend on cookies/resources/helpers.py.
//   - common/dispatcher/*: executor framework.
//
// Handlers that write raw bytes (echo-method.py, both bad-chunk-encoding.py,
// cors expose-headers.py) hijack the HTTP/1.x connection; over HTTP/2 they
// fall back to an approximation or a 500.

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// hmMaxStream bounds how long a streaming handler keeps a response open.
const hmMaxStream = 90 * time.Second

// hmFail answers like wptserve does when a handler raises.
func hmFail(h *handlerCtx) {
	h.Text(500, hdr("Content-Type", "text/plain"), "wpt (Go server): handler error")
}

func hmNew() *response { return &response{status: 200} }

func hmSend(h *handlerCtx, r *response, body string) { h.Respond(r.status, r.headers, []byte(body)) }

// hmHeader is request.headers.get(name, def).
func hmHeader(h *handlerCtx, name, def string) string {
	if v, ok := h.Header(name); ok {
		return v
	}
	return def
}

// hmContentLength is request.headers.get("Content-Length", "NO") (Go may
// keep the length only in r.ContentLength).
func hmContentLength(h *handlerCtx) string {
	if v, ok := h.Header("Content-Length"); ok {
		return v
	}
	if h.r.ContentLength > 0 {
		return strconv.FormatInt(h.r.ContentLength, 10)
	}
	return "NO"
}

// hmInt is Python int() of a query value: ok=false when it would raise.
func hmInt(s string) (int, bool) {
	n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(s), "_", ""))
	return n, err == nil
}

// hmFloat is Python float() (NaN rejected).
func hmFloat(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// hmDur converts f units to a duration clamped to [0, 1 minute].
func hmDur(f float64, unit time.Duration) time.Duration {
	if !(f > 0) {
		return 0
	}
	d := f * float64(unit)
	if d > float64(time.Minute) {
		return time.Minute
	}
	return time.Duration(d)
}

// hmMS reads a millisecond query parameter (Python float(GET.first(k, def))).
func hmMS(h *handlerCtx, name string, def float64) (time.Duration, bool) {
	f := def
	if v, ok := h.GET(name); ok {
		var good bool
		if f, good = hmFloat(v); !good {
			return 0, false
		}
	}
	return hmDur(f, time.Millisecond), true
}

// hmLatin1 is isomorphic_decode: bytes to code points U+0000..U+00FF.
func hmLatin1(s string) string {
	rs := make([]rune, len(s))
	for i := 0; i < len(s); i++ {
		rs[i] = rune(s[i])
	}
	return string(rs)
}

// hmJSON is json.dumps (output is equivalent after JSON.parse).
func hmJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte("null")
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// hmUnquotePlus is urllib's unquote_plus on bytes (invalid escapes kept).
func hmUnquotePlus(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '+':
			b.WriteByte(' ')
		case c == '%' && i+2 < len(s) && hmIsHex(s[i+1]) && hmIsHex(s[i+2]):
			v, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b.WriteByte(byte(v))
			i += 2
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func hmIsHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// hmAuth mirrors wptserve's request.auth (Basic only). errStatus is 400
// for another scheme and 500 for a malformed header, else 0.
func hmAuth(h *handlerCtx) (user, pass string, has bool, errStatus int) {
	vs := h.r.Header.Values("Authorization")
	if len(vs) == 0 {
		return "", "", false, 0
	}
	typ, data, ok := strings.Cut(strings.Join(vs, ", "), " ")
	if !ok {
		return "", "", false, 500
	}
	if typ != "Basic" {
		return "", "", false, 400
	}
	// b64decode(validate=False) drops characters outside the alphabet.
	clean := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		c := data[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '=' {
			clean = append(clean, c)
		}
	}
	dec, err := base64.StdEncoding.DecodeString(string(clean))
	if err != nil {
		return "", "", false, 500
	}
	u, p, ok := strings.Cut(string(dec), ":")
	if !ok {
		return "", "", false, 500
	}
	return u, p, true, 0
}

// hmCookies is request.cookies as ordered (name, value) pairs; a repeated
// name keeps its first position and its last value (Python dict).
func hmCookies(h *handlerCtx) [][2]string {
	var out [][2]string
	idx := map[string]int{}
	for _, c := range h.r.Cookies() {
		if i, ok := idx[c.Name]; ok {
			out[i][1] = c.Value
			continue
		}
		if len(out) >= 1000 {
			break
		}
		idx[c.Name] = len(out)
		out = append(out, [2]string{c.Name, c.Value})
	}
	return out
}

func hmCookie(h *handlerCtx, name string) (string, bool) {
	for _, kv := range hmCookies(h) {
		if kv[0] == name {
			return kv[1], true
		}
	}
	return "", false
}

// hmSetCookie appends a Set-Cookie header formatted like wptserve's
// response.set_cookie (Morsel.OutputString, path "/"). exp is relative to
// now; nil means a session cookie.
func hmSetCookie(r *response, name, value string, exp *time.Duration, secure bool) {
	var b strings.Builder
	b.WriteString(name + "=" + value)
	if exp != nil {
		t := time.Now().UTC().Add(*exp)
		fmt.Fprintf(&b, "; expires=%02d %s %d %02d:%02d:%02d GMT", t.Day(),
			strings.ToLower(t.Month().String()[:3]), t.Year(), t.Hour(), t.Minute(), t.Second())
	}
	b.WriteString("; Path=/")
	if secure {
		b.WriteString("; Secure")
	}
	r.add("Set-Cookie", b.String())
}

// hmField is one request.POST entry.
type hmField struct {
	name, value string
	filename    string // non-empty: a file upload
	ctype       string
	hasCT       bool
}

// hmPOST parses the body like cgi.FieldStorage does for wptserve's
// request.POST: urlencoded (or no Content-Type) and multipart/form-data
// bodies of POST requests.
func hmPOST(h *handlerCtx) []hmField {
	if h.r.Method != "POST" {
		return nil
	}
	ct := h.r.Header.Get("Content-Type")
	mt, params, err := mime.ParseMediaType(ct)
	if ct == "" {
		mt, err = "application/x-www-form-urlencoded", nil
	}
	if err != nil {
		return nil
	}
	var out []hmField
	switch mt {
	case "multipart/form-data":
		if params["boundary"] == "" {
			return nil
		}
		mr := multipart.NewReader(bytes.NewReader(h.Body()), params["boundary"])
		for i := 0; i < 1000; i++ {
			p, err := mr.NextRawPart()
			if err != nil {
				break
			}
			_, dp, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
			data, _ := io.ReadAll(io.LimitReader(p, maxHandlerBody))
			f := hmField{name: dp["name"], value: string(data), filename: dp["filename"]}
			if v := p.Header.Values("Content-Type"); len(v) > 0 {
				f.ctype, f.hasCT = v[0], true
			}
			out = append(out, f)
		}
	case "application/x-www-form-urlencoded":
		for i, kv := range strings.Split(string(h.Body()), "&") {
			if i >= 10000 {
				break
			}
			if kv == "" {
				continue
			}
			k, v, _ := strings.Cut(kv, "=")
			out = append(out, hmField{name: hmUnquotePlus(k), value: hmUnquotePlus(v)})
		}
	}
	return out
}

func hmPOSTFirst(fs []hmField, name string) (string, bool) {
	for _, f := range fs {
		if f.name == name {
			return f.value, true
		}
	}
	return "", false
}

// hmStream is a response written incrementally (response.writer).
type hmStream struct {
	h        *handlerCtx
	fl       http.Flusher
	deadline time.Time
}

// hmStart sends the status and headers now (write_status_headers). No
// Content-Length is added, so HTTP/1.1 bodies are chunked unless headers
// carry one.
func hmStart(h *handlerCtx, status int, headers [][2]string) *hmStream {
	h.written = true
	hd := h.w.Header()
	for k := range hd {
		delete(hd, k)
	}
	for _, kv := range headers {
		if !validHeaderName(kv[0]) {
			continue
		}
		k := textproto.CanonicalMIMEHeaderKey(kv[0])
		hd[k] = append(hd[k], kv[1])
	}
	if _, ok := hd["Content-Type"]; !ok {
		hd["Content-Type"] = nil
	}
	if status < 100 || status > 999 {
		status = 200
	}
	h.w.WriteHeader(status)
	st := &hmStream{h: h, deadline: time.Now().Add(hmMaxStream)}
	st.fl, _ = h.w.(http.Flusher)
	if st.fl != nil {
		st.fl.Flush()
	}
	return st
}

// write sends b as its own chunk; false once the client is gone or the
// stream deadline passed.
func (st *hmStream) write(b []byte) bool {
	if st.h.r.Context().Err() != nil || time.Now().After(st.deadline) {
		return false
	}
	if _, err := st.h.w.Write(b); err != nil {
		return false
	}
	if st.fl != nil {
		st.fl.Flush()
	}
	return true
}

// hmRaw hijacks an HTTP/1.x connection and returns a writer for raw bytes
// plus a close function; ok=false when hijacking is impossible (HTTP/2).
func hmRaw(h *handlerCtx) (write func([]byte) bool, closeFn func(), ok bool) {
	hj, isHJ := h.w.(http.Hijacker)
	if !isHJ || h.r.ProtoMajor != 1 {
		return nil, nil, false
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, nil, false
	}
	h.written = true
	deadline := time.Now().Add(hmMaxStream)
	conn.SetWriteDeadline(deadline)
	write = func(b []byte) bool {
		if time.Now().After(deadline) {
			return false
		}
		if _, err := rw.Write(b); err != nil {
			return false
		}
		return rw.Flush() == nil
	}
	return write, func() { rw.Flush(); conn.Close() }, true
}

// hmRawHead is the status line and default headers wptserve writes.
func hmRawHead(code int, headers [][2]string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", code, http.StatusText(code))
	for _, kv := range headers {
		b.WriteString(kv[0] + ": " + kv[1] + "\r\n")
	}
	b.WriteString("Server: BaseHTTP/0.6 Python\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(http.TimeFormat) + "\r\n\r\n")
	return b.Bytes()
}

// hmURLDir is '/'.join(request.url_parts.path.split('/')[:-1]) + '/'.
func hmURLDir(h *handlerCtx) string {
	p := h.r.URL.Path
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i] + "/"
	}
	return "/"
}

// hmStashString takes a string value from the stash ("" when absent or
// not a string).
func hmStashString(h *handlerCtx, path, key string) string {
	v, _ := h.s.stash.Take(path, key).(string)
	return v
}

func init() {
	statusPy := func(h *handlerCtx) {
		code, ok := hmInt(h.GETDefault("code", "200"))
		if !ok {
			hmFail(h)
			return
		}
		h.Text(code, hdr("Content-Type", h.GETDefault("type", ""), "X-Request-Method", h.r.Method), h.GETDefault("content", ""))
	}
	handle([]string{"/fetch/api/resources/status.py", "/xhr/resources/status.py"}, statusPy)

	// fetch/api/resources/echo-content.py
	handle([]string{"/fetch/api/resources/echo-content.py"}, func(h *handlerCtx) {
		h.Respond(200, hdr("X-Request-Method", h.r.Method, "X-Request-Content-Length", hmContentLength(h),
			"X-Request-Content-Type", hmHeader(h, "Content-Type", "NO"), "Content-Type", "text/plain"), h.Body())
	})

	// fetch/api/resources/method.py
	handle([]string{"/fetch/api/resources/method.py"}, func(h *handlerCtx) {
		var hs [][2]string
		if h.Has("cors") {
			hs = hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Credentials", "true",
				"Access-Control-Allow-Methods", "GET, POST, PUT, FOO", "Access-Control-Allow-Headers", "x-test, x-foo",
				"Access-Control-Expose-Headers", "x-request-method")
		}
		hs = append(hs, hdr("x-request-method", h.r.Method,
			"x-request-content-type", hmHeader(h, "Content-Type", "NO"),
			"x-request-content-length", hmContentLength(h),
			"x-request-content-encoding", hmHeader(h, "Content-Encoding", "NO"),
			"x-request-content-language", hmHeader(h, "Content-Language", "NO"),
			"x-request-content-location", hmHeader(h, "Content-Location", "NO"))...)
		h.Respond(200, hs, h.Body())
	})

	// fetch/api/resources/preflight.py
	handle([]string{"/fetch/api/resources/preflight.py"}, func(h *handlerCtx) {
		type data struct {
			CtrlHeaders  string
			CtrlSet      bool // control_request_headers is not None
			Preflight    string
			Referrer, UA string
			Count        int
			FailNext     bool
		}
		hs := hdr("Content-Type", "text/plain")
		st := data{CtrlSet: true, Preflight: "0"}
		token, _ := h.GET("token")
		if token != "" {
			if v, ok := h.s.stash.Take(h.stashPath(), token).(data); ok {
				st = v
			}
		}
		put := func() {
			if token != "" {
				h.s.stash.Put(h.stashPath(), token, st)
			}
		}
		if h.r.Method != "OPTIONS" && st.FailNext {
			st.FailNext = false
		} else if v, ok := h.GET("origin"); ok {
			for _, o := range strings.Split(v, ", ") {
				hs = append(hs, [2]string{"Access-Control-Allow-Origin", o})
			}
		} else {
			hs = append(hs, hdr("Access-Control-Allow-Origin", "*")...)
		}
		if h.Has("clear-stash") {
			if st.Preflight == "1" {
				h.Text(200, hs, "1")
			} else {
				h.Text(200, hs, "0")
			}
			return
		}
		if h.Has("options-count") {
			put()
			h.Text(200, hs, strconv.Itoa(st.Count))
			return
		}
		if h.Has("fail-next") {
			st.FailNext = true
			put()
			h.Text(200, hs, "1")
			return
		}
		if h.Has("credentials") {
			hs = append(hs, hdr("Access-Control-Allow-Credentials", "true")...)
		}
		if h.r.Method == "OPTIONS" {
			if _, ok := h.Header("Access-Control-Request-Method"); !ok {
				h.Text(400, hdr("Content-Type", "application/json"), "ERROR: No access-control-request-method in preflight!")
				return
			}
			if hmHeader(h, "Accept", "") != "*/*" {
				h.Text(400, hdr("Content-Type", "application/json"), "ERROR: Invalid access in preflight!")
				return
			}
			if h.Has("control_request_headers") {
				st.CtrlHeaders, st.CtrlSet = h.Header("Access-Control-Request-Headers")
			}
			if v, ok := h.GET("max_age"); ok {
				hs = append(hs, [2]string{"Access-Control-Max-Age", v})
			}
			if v, ok := h.GET("allow_headers"); ok {
				hs = append(hs, [2]string{"Access-Control-Allow-Headers", v})
			}
			if v, ok := h.GET("allow_methods"); ok {
				hs = append(hs, [2]string{"Access-Control-Allow-Methods", v})
			}
			status := 200
			if v, ok := h.GET("preflight_status"); ok {
				n, good := hmInt(v)
				if !good {
					hmFail(h)
					return
				}
				status = n
			}
			st.Preflight = "1"
			st.Referrer = hmHeader(h, "Referer", "")
			st.UA = hmHeader(h, "User-Agent", "")
			st.Count++
			put()
			h.Text(status, hs, "")
			return
		}
		if h.Has("checkUserAgentHeaderInPreflight") {
			ua, ok := h.Header("User-Agent")
			if !ok || ua != st.UA {
				h.Text(400, hs, "ERROR: No user-agent header in preflight")
				return
			}
		}
		hs = append(hs, hdr("Access-Control-Expose-Headers", "x-did-preflight, x-control-request-headers, x-referrer, x-preflight-referrer, x-origin",
			"x-did-preflight", st.Preflight)...)
		if st.CtrlSet {
			hs = append(hs, [2]string{"x-control-request-headers", st.CtrlHeaders})
		}
		hs = append(hs, hdr("x-preflight-referrer", st.Referrer, "x-referrer", hmHeader(h, "Referer", ""),
			"x-origin", hmHeader(h, "Origin", ""))...)
		put()
		h.Text(200, hs, "")
	})

	// fetch/api/resources/trickle.py
	handle([]string{"/fetch/api/resources/trickle.py"}, func(h *handlerCtx) {
		delay, ok := hmMS(h, "ms", 500)
		count, ok2 := hmInt(h.GETDefault("count", "50"))
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		count = min(count, 100000)
		h.Body()
		h.Sleep(delay)
		var hs [][2]string
		if !h.Has("notype") {
			hs = hdr("Content-type", "text/plain")
		}
		st := hmStart(h, 200, hs)
		h.Sleep(delay)
		for i := 0; i < count; i++ {
			if !st.write([]byte("TEST_TRICKLE\n")) {
				return
			}
			h.Sleep(delay)
		}
	})

	// fetch/api/resources/clean-stash.py
	handle([]string{"/fetch/api/resources/clean-stash.py"}, func(h *handlerCtx) {
		token, ok := h.GET("token")
		if !ok {
			hmFail(h)
			return
		}
		if h.s.stash.Take(h.stashPath(), token) != nil {
			h.Text(200, nil, "1")
		} else {
			h.Text(200, nil, "0")
		}
	})

	// fetch/api/resources/stash-take.py (json_handler)
	handle([]string{"/fetch/api/resources/stash-take.py"}, func(h *handlerCtx) {
		key, ok := h.GET("key")
		if !ok {
			hmFail(h)
			return
		}
		v := h.s.stash.Take(hmURLDir(h), key)
		h.Respond(200, hdr("Access-Control-Allow-Origin", "*", "Content-Type", "application/json"), hmJSON(v))
	})

	// fetch/api/resources/stash-put.py
	handle([]string{"/fetch/api/resources/stash-put.py"}, func(h *handlerCtx) {
		if h.r.Method == "OPTIONS" {
			h.Text(200, hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Methods", "*",
				"Access-Control-Allow-Headers", "*"), "done")
			return
		}
		var hs [][2]string
		if !h.Has("disallow_cross_origin") {
			hs = hdr("Access-Control-Allow-Origin", "*")
		} else {
			mode, ok := h.GET("mode")
			if !ok || mode != "no-cors" {
				// The original asserts on a misspelled str key that can
				// never match, so this path always raises.
				hmFail(h)
				return
			}
		}
		key, ok := h.GET("key")
		value, ok2 := h.GET("value")
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		h.s.stash.Put(hmURLDir(h), key, hmLatin1(value))
		h.Text(200, hs, "done")
	})

	// fetch/api/resources/authentication.py
	handle([]string{"/fetch/api/resources/authentication.py"}, func(h *handlerCtx) {
		u, p, _, es := hmAuth(h)
		if es != 0 {
			h.Text(es, nil, "")
			return
		}
		if u == "user" && p == "password" {
			h.Text(200, nil, "Authentication done")
			return
		}
		realm := h.GETDefault("realm", "test")
		h.Text(401, hdr("WWW-Authenticate", `Basic realm="`+realm+`"`), "Please login with credentials 'user' and 'password'")
	})

	// fetch/api/resources/cache.py
	handle([]string{"/fetch/api/resources/cache.py"}, func(h *handlerCtx) {
		const etag = `"123abc"`
		if v, ok := h.Header("If-None-Match"); ok && v == etag {
			h.Text(304, hdr("X-HTTP-STATUS", "304"), "")
			return
		}
		h.Text(200, hdr("ETag", etag, "Content-Type", "text/plain"), "lorem ipsum dolor sit amet")
	})

	// fetch/api/resources/bad-chunk-encoding.py and xhr/resources/bad-chunk-encoding.py
	badChunk := func(xhr bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			delay, ok := time.Duration(100*time.Millisecond), true
			count := 5
			if !xhr {
				delay, ok = hmMS(h, "ms", 1000)
				c, ok2 := hmInt(h.GETDefault("count", "50"))
				if !ok || !ok2 {
					hmFail(h)
					return
				}
				count = min(c, 100000)
			}
			h.Sleep(delay)
			write, closeFn, ok := hmRaw(h)
			if !ok {
				hmFail(h)
				return
			}
			defer closeFn()
			hs := hdr("Transfer-Encoding", "chunked")
			if xhr {
				hs = append(hs, hdr("Content-Type", "text/plain", "X-Content-Type-Options", "nosniff", "Connection", "close")...)
			}
			if !write(hmRawHead(200, hs)) {
				return
			}
			h.Sleep(delay)
			for i := 0; i < count; i++ {
				if !write([]byte("a\r\nTEST_CHUNK\r\n")) {
					return
				}
				h.Sleep(delay)
			}
			write([]byte("garbage"))
		}
	}
	handle([]string{"/fetch/api/resources/bad-chunk-encoding.py"}, badChunk(false))
	handle([]string{"/xhr/resources/bad-chunk-encoding.py"}, badChunk(true))

	// fetch/api/resources/infinite-slow-response.py
	handle([]string{"/fetch/api/resources/infinite-slow-response.py"}, func(h *handlerCtx) {
		stateKey := h.GETDefault("stateKey", "")
		abortKey := h.GETDefault("abortKey", "")
		dir := hmURLDir(h)
		if stateKey != "" {
			h.s.stash.Take(dir, stateKey)
			h.s.stash.Put(dir, stateKey, "open")
		}
		st := hmStart(h, 200, hdr("Content-type", "text/plain"))
		if st.write(bytes.Repeat([]byte("."), 2048)) {
			for st.write([]byte(".")) {
				if abortKey != "" {
					if v := h.s.stash.Take(dir, abortKey); v != nil && v != "" && v != false {
						break
					}
				}
				h.Sleep(10 * time.Millisecond)
			}
		}
		if stateKey != "" {
			h.s.stash.Take(dir, stateKey)
			h.s.stash.Put(dir, stateKey, "closed")
		}
	})

	// fetch/api/resources/dump-authorization-header.py
	handle([]string{"/fetch/api/resources/dump-authorization-header.py"}, func(h *handlerCtx) {
		hs := hdr("Content-Type", "text/html", "Cache-Control", "no-cache")
		if h.GETDefault("strip_auth_header", "") != "" && h.r.Method == "OPTIONS" &&
			strings.Contains(strings.ToLower(hmHeader(h, "Access-Control-Request-Headers", "")), "authorization") {
			h.Text(500, hs, "fail")
			return
		}
		if o, ok := h.Header("Origin"); ok {
			hs = append(hs, hdr("Access-Control-Allow-Origin", o, "Access-Control-Allow-Credentials", "true")...)
		} else {
			hs = append(hs, hdr("Access-Control-Allow-Origin", "*")...)
		}
		hs = append(hs, hdr("Access-Control-Allow-Headers", "Authorization")...)
		if v, ok := h.Header("Authorization"); ok {
			h.Text(200, hs, v)
			return
		}
		h.Text(200, hs, "none")
	})

	// fetch/api/resources/echo-header-bytes.py
	handle([]string{"/fetch/api/resources/echo-header-bytes.py"}, func(h *handlerCtx) {
		names, ok := h.GET("headers")
		if !ok {
			hmFail(h)
			return
		}
		var lines []string
		for _, n := range strings.Split(names, "|") {
			lines = append(lines, n+": "+hex.EncodeToString([]byte(hmHeader(h, n, ""))))
		}
		h.Text(200, hdr("content-type", "text/plain"), strings.Join(lines, "\n"))
	})

	// fetch/api/resources/redirect-empty-location.py
	handle([]string{"/fetch/api/resources/redirect-empty-location.py"}, func(h *handlerCtx) {
		status, ok := hmInt(h.GETDefault("status", "302"))
		if !ok {
			hmFail(h)
			return
		}
		h.Text(status, hdr("Location", ""), "")
	})

	// fetch/api/resources/script-with-header.py
	handle([]string{"/fetch/api/resources/script-with-header.py"}, func(h *handlerCtx) {
		mt, ok := h.GET("mime")
		if !ok {
			hmFail(h)
			return
		}
		body := "console.log('Script loaded')"
		if h.GETDefault("content", "") == "empty" {
			body = ""
		}
		h.Text(200, hdr("Content-type", mt), body)
	})

	// fetch/api/resources/stashed-chunk.py
	handle([]string{"/fetch/api/resources/stashed-chunk.py"}, func(h *handlerCtx) {
		st := hmStart(h, 200, hdr("Content-Type", "application/octet-stream", "Cache-Control", "no-store"))
		for i, c := range []byte("ABC") {
			if !st.write(bytes.Repeat([]byte{c}, 4096)) {
				return
			}
			if i < 2 {
				h.Sleep(100 * time.Millisecond)
			}
		}
		h.Sleep(5 * time.Second)
	})

	// fetch/api/resources/preflight-unterminated-body.py
	handle([]string{"/fetch/api/resources/preflight-unterminated-body.py"}, func(h *handlerCtx) {
		hs := hdr("Access-Control-Allow-Origin", hmHeader(h, "Origin", "*"), "Access-Control-Allow-Methods", "GET",
			"Access-Control-Allow-Headers", "x-preflight-test", "Access-Control-Max-Age", "0", "Content-Type", "text/plain")
		if h.r.Method != "OPTIONS" {
			h.Text(200, hs, "actual request")
			return
		}
		st := hmStart(h, 200, hs)
		dots := bytes.Repeat([]byte("."), 1024)
		for st.write(dots) {
			h.Sleep(10 * time.Millisecond)
		}
	})

	// xhr/resources/delay.py
	handle([]string{"/xhr/resources/delay.py"}, func(h *handlerCtx) {
		d, ok := hmMS(h, "ms", 500)
		if !ok {
			hmFail(h)
			return
		}
		h.Sleep(d)
		h.Text(200, hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Methods", "YO", "Content-type", "text/plain"), "TEST_DELAY")
	})

	// xhr/resources/corsenabled.py
	handle([]string{"/xhr/resources/corsenabled.py"}, func(h *handlerCtx) {
		hs := hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Credentials", "true",
			"Access-Control-Allow-Methods", "GET, POST, PUT, FOO", "Access-Control-Allow-Headers", "x-test, x-foo",
			"Access-Control-Expose-Headers", "x-request-method, x-request-content-type, x-request-query, x-request-content-length, x-request-data")
		if v, ok := h.GET("delay"); ok {
			n, good := hmInt(v)
			if !good {
				hmFail(h)
				return
			}
			h.Sleep(hmDur(float64(n), time.Second))
		}
		if h.Has("safelist_content_type") {
			hs = append(hs, hdr("Access-Control-Allow-Headers", "content-type")...)
		}
		q := h.r.URL.RawQuery
		if q == "" {
			q = "NO"
		}
		hs = append(hs, hdr("X-Request-Method", h.r.Method, "X-Request-Query", q,
			"X-Request-Content-Length", hmContentLength(h), "X-Request-Content-Type", hmHeader(h, "Content-Type", "NO"),
			"X-Request-Data", string(h.Body()))...)
		h.Text(200, hs, "Test")
	})

	// xhr/resources/headers.py
	handle([]string{"/xhr/resources/headers.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Content-Type", "text/plain", "X-Custom-Header", "test", "Set-Cookie", "test",
			"Set-Cookie2", "test", "X-Custom-Header-Empty", "", "X-Custom-Header-Comma", "1",
			"X-Custom-Header-Comma", "2", "X-Custom-Header-Bytes", "…"), "TEST")
	})

	// xhr/resources/echo-headers.py: str(request.raw_headers), i.e.
	// "Name: value\n" per header and a final "\n" (Go keeps neither the
	// wire order nor the case).
	handle([]string{"/xhr/resources/echo-headers.py"}, func(h *handlerCtx) {
		var b strings.Builder
		for _, kv := range h.RawHeaders() {
			b.WriteString(kv[0] + ": " + kv[1] + "\n")
		}
		b.WriteString("\n")
		h.Text(200, hdr("Content-Type", "text/plain", "Connection", "close"), b.String())
	})

	// xhr/resources/echo-method.py: headers and body in one raw write.
	handle([]string{"/xhr/resources/echo-method.py"}, func(h *handlerCtx) {
		m := h.r.Method
		write, closeFn, ok := hmRaw(h)
		if !ok {
			h.Text(200, hdr("Content-type", "text/plain"), m)
			return
		}
		defer closeFn()
		write([]byte(fmt.Sprintf("HTTP/1.1 200 OK\nContent-type: text/plain\nContent-Length: %d\n\n%s", len(m), m)))
	})

	// xhr/resources/access-control-basic-allow.py (+ -no-credentials, -star)
	acAllow := func(creds, star bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			r := hmNew()
			r.set("Content-Type", "text/plain")
			if creds {
				r.set("Access-Control-Allow-Credentials", "true")
			}
			if star {
				r.set("Access-Control-Allow-Origin", "*")
			} else {
				o, ok := h.Header("Origin")
				if !ok {
					hmFail(h)
					return
				}
				r.set("Access-Control-Allow-Origin", o)
			}
			hmSend(h, r, "PASS: Cross-domain access allowed.")
		}
	}
	handle([]string{"/xhr/resources/access-control-basic-allow.py"}, acAllow(true, false))
	handle([]string{"/xhr/resources/access-control-basic-allow-no-credentials.py"}, acAllow(false, false))
	handle([]string{"/xhr/resources/access-control-basic-allow-star.py"}, acAllow(false, true))

	// xhr/resources/access-control-basic-denied.py (response.text is a
	// no-op attribute: the body is empty).
	handle([]string{"/xhr/resources/access-control-basic-denied.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Cache-Control", "no-store", "Content-Type", "text/plain"), "")
	})

	// xhr/resources/access-control-basic-preflight-cache{,-invalidation,-timeout}.py
	type pcState struct{ options, allowHeaders, maxAge string }
	preflightCache := func(variant string) func(*handlerCtx) {
		return func(h *handlerCtx) {
			o, ok := h.Header("Origin")
			token, hasToken := h.GET("token")
			if !ok || !hasToken {
				hmFail(h)
				return
			}
			r := hmNew()
			r.set("Access-Control-Allow-Origin", o)
			r.set("Access-Control-Allow-Credentials", "true")
			body := ""
			fail := func(msg string) {
				body = "FAIL " + h.r.Method + ": " + msg
				if variant == "cache" {
					r.status = 400
				}
			}
			state := hmStashString(h, h.stashPath(), token)
			if state == "" {
				state = "Uninitialized"
			}
			set := func(s string) { h.s.stash.Put(h.stashPath(), token, s) }
			m := h.r.Method
			switch state {
			case "Uninitialized":
				if m == "OPTIONS" {
					r.set("Access-Control-Allow-Methods", "PUT")
					if variant == "timeout" {
						r.set("Access-Control-Allow-Headers", "x-test")
						r.set("Access-Control-Max-Age", "1")
					} else {
						r.set("Access-Control-Max-Age", "10")
					}
					set("OPTIONSSent")
				} else {
					fail(state)
				}
			case "OPTIONSSent":
				if m == "PUT" {
					body = "PASS: First PUT request."
					set("FirstPUTSent")
				} else {
					fail(state)
				}
			case "FirstPUTSent":
				switch {
				case variant == "cache" && m == "PUT":
					body = "PASS: Second PUT request. Preflight worked."
				case variant == "cache" && m == "OPTIONS":
					r.set("Access-Control-Allow-Methods", "PUT")
					set("FAILSecondOPTIONSSent")
				case m == "OPTIONS":
					if variant == "timeout" {
						r.set("Access-Control-Allow-Methods", "PUT")
					} else {
						r.set("Access-Control-Allow-Methods", "PUT, XMETHOD")
					}
					r.set("Access-Control-Allow-Headers", "x-test")
					set("SecondOPTIONSSent")
				case m == "PUT":
					fail("Second PUT request sent without preflight")
				default:
					fail(state)
				}
			case "FAILSecondOPTIONSSent":
				if variant == "cache" && m == "PUT" {
					fail("Second OPTIONS request was sent. Preflight failed.")
				} else {
					fail(state)
				}
			case "SecondOPTIONSSent":
				if variant != "cache" && (m == "PUT" || (variant == "invalidation" && m == "XMETHOD")) {
					body = "PASS: Second OPTIONS request was sent."
				} else {
					fail(state)
				}
			default:
				fail(state)
			}
			hmSend(h, r, body)
		}
	}
	handle([]string{"/xhr/resources/access-control-basic-preflight-cache.py"}, preflightCache("cache"))
	handle([]string{"/xhr/resources/access-control-basic-preflight-cache-invalidation.py"}, preflightCache("invalidation"))
	handle([]string{"/xhr/resources/access-control-basic-preflight-cache-timeout.py"}, preflightCache("timeout"))

	// xhr/resources/access-control-basic-options-not-supported.py
	handle([]string{"/xhr/resources/access-control-basic-options-not-supported.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Cache-Control", "no-store")
		if h.r.Method != "OPTIONS" {
			if o, ok := h.Header("Origin"); ok {
				r.set("Access-Control-Allow-Credentials", "true")
				r.set("Access-Control-Allow-Origin", o)
			} else {
				r.status = 500
			}
		} else {
			r.status = 400
		}
		hmSend(h, r, "")
	})

	// xhr/resources/access-control-basic-put-allow.py
	handle([]string{"/xhr/resources/access-control-basic-put-allow.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Content-Type", "text/plain")
		body := ""
		switch h.r.Method {
		case "OPTIONS", "PUT":
			o, ok := h.Header("Origin")
			if !ok {
				hmFail(h)
				return
			}
			r.set("Access-Control-Allow-Credentials", "true")
			if h.r.Method == "OPTIONS" {
				r.set("Access-Control-Allow-Methods", "PUT")
			}
			r.set("Access-Control-Allow-Origin", o)
			if h.r.Method == "PUT" {
				body = "PASS: Cross-domain access allowed.\n" + string(h.Body())
			}
		default:
			body = "Wrong method: " + h.r.Method
		}
		hmSend(h, r, body)
	})

	// xhr/resources/access-control-preflight-denied.py
	handle([]string{"/xhr/resources/access-control-preflight-denied.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		token, hasToken := h.GET("token")
		if !ok || !hasToken {
			hmFail(h)
			return
		}
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", o)
		r.set("Access-Control-Max-Age", "1")
		body := ""
		fail := func(msg string) { body = "FAIL: " + msg; r.status = 400 }
		set := func(s string) { h.s.stash.Put(h.stashPath(), token, s) }
		state := hmStashString(h, h.stashPath(), token)
		if state == "" {
			state = "Uninitialized"
		}
		command, hasCmd := h.GET("command")
		m := h.r.Method
		switch {
		case hasCmd && command == "reset":
			if m == "GET" {
				set("")
				body = "Server state reset"
			} else {
				fail("Invalid Method.")
			}
		case state == "Uninitialized":
			if m == "OPTIONS" {
				body = "This request should not be displayed."
				set("Denied")
			} else {
				fail(state)
			}
		case state == "Denied":
			if m == "GET" && hasCmd && command == "complete" {
				set("")
				body = "Request successfully blocked."
			} else {
				set("Deny Ignored")
				fail("The request was not denied.")
			}
		case state == "Deny Ignored":
			set("")
			fail(state)
		default:
			set("")
			fail("Unknown Error.")
		}
		hmSend(h, r, body)
	})

	// xhr/resources/redirect.py
	handle([]string{"/xhr/resources/redirect.py"}, func(h *handlerCtx) {
		code, ok := hmInt(h.GETDefault("code", "302"))
		if !ok {
			hmFail(h)
			return
		}
		loc := h.GETDefault("location", h.r.URL.EscapedPath()+"?followed")
		if loc != "" {
			// parse_qs("location=" + location)["location"][0]
			seg, _, _ := strings.Cut("location="+loc, "&")
			_, v, _ := strings.Cut(seg, "=")
			if v == "" {
				hmFail(h)
				return
			}
			loc = hmUnquotePlus(v)
			if strings.HasPrefix(loc, "redirect.py") {
				loc += "&code=" + strconv.Itoa(code)
			}
		}
		if h.Has("delay") {
			d, ok := hmMS(h, "delay", 0)
			if !ok {
				hmFail(h)
				return
			}
			h.Sleep(d)
		}
		if h.Has("followed") {
			// The original's "Content:Type" header name is invalid; it is dropped.
			h.Text(200, nil, "MAGIC HAPPENED")
			return
		}
		h.Text(code, hdr("Location", loc), "TEST")
	})

	// xhr/resources/trickle.py
	handle([]string{"/xhr/resources/trickle.py"}, func(h *handlerCtx) {
		const chunk = "TEST_TRICKLE\n"
		delay, ok := hmMS(h, "ms", 500)
		count, ok2 := hmInt(h.GETDefault("count", "50"))
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		count = max(min(count, 100000), 0)
		var hs [][2]string
		if h.Has("specifylength") {
			hs = hdr("Content-Length", strconv.Itoa(count*len(chunk)))
		}
		h.Sleep(delay)
		hs = append(hs, hdr("Content-type", "text/plain")...)
		st := hmStart(h, 200, hs)
		h.Sleep(delay)
		for i := 0; i < count; i++ {
			if !st.write([]byte(chunk)) {
				return
			}
			h.Sleep(delay)
		}
	})

	// xhr/resources/authentication.py and the auth*/ wrappers that load it.
	authPy := func(h *handlerCtx, r *response) {
		u, p, has, es := hmAuth(h)
		if es != 0 {
			h.Text(es, nil, "")
			return
		}
		expected, hasExpected := h.Header("X-User")
		token := expected
		if !has {
			if hasExpected && h.s.stash.Take(h.stashPath(), token) != nil {
				hmSend(h, r, "FAIL (did not authorize)")
				return
			}
			if hasExpected {
				h.s.stash.Put(h.stashPath(), token, "1")
			}
			r.status = 401
			r.add("WWW-Authenticate", `Basic realm="test"`)
			hmSend(h, r, "FAIL (should be transparent)")
			return
		}
		challenge := "DID-NOT"
		if v, _ := h.s.stash.Take(h.stashPath(), token).(string); v == "1" {
			challenge = "DID"
		}
		if !hasExpected {
			hmFail(h) // header value None
			return
		}
		r.add("XHR-USER", expected)
		r.add("SES-USER", u)
		r.add("X-challenge", challenge)
		hmSend(h, r, u+"\n"+p)
	}
	handle([]string{"/xhr/resources/authentication.py", "/xhr/resources/auth1/auth.py", "/xhr/resources/auth2/auth.py",
		"/xhr/resources/auth3/auth.py", "/xhr/resources/auth4/auth.py", "/xhr/resources/auth9/auth.py",
		"/xhr/resources/auth10/auth.py", "/xhr/resources/auth11/auth.py"}, func(h *handlerCtx) { authPy(h, hmNew()) })
	authCors := func(allowHeaders string) func(*handlerCtx) {
		return func(h *handlerCtx) {
			o, ok := h.Header("Origin")
			if !ok {
				hmFail(h)
				return
			}
			r := hmNew()
			r.set("Access-Control-Allow-Origin", o)
			r.set("Access-Control-Allow-Credentials", "true")
			r.set("Access-Control-Allow-Methods", "GET")
			r.set("Access-Control-Allow-Headers", allowHeaders)
			r.set("Access-Control-Expose-Headers", "x-challenge, xhr-user, ses-user")
			if h.r.Method == "OPTIONS" {
				hmSend(h, r, "")
				return
			}
			authPy(h, r)
		}
	}
	handle([]string{"/xhr/resources/auth2/corsenabled.py", "/xhr/resources/auth7/corsenabled.py"}, authCors("authorization, x-user, x-pass"))
	handle([]string{"/xhr/resources/auth8/corsenabled-no-authorize.py"}, authCors("x-user, x-pass"))
	// auth5/auth.py and auth6/auth.py (auth6 raises when credentials are missing).
	usrSecret := func(strict bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			u, p, has, es := hmAuth(h)
			if es != 0 {
				h.Text(es, nil, "")
				return
			}
			if strict && !has {
				hmFail(h)
				return
			}
			r := hmNew()
			body := ""
			if u == "usr" && p == "secret" {
				r.set("Content-type", "text/plain")
			} else {
				r.status = 401
				r.set("Status", "401 Authorization required")
				r.set("WWW-Authenticate", `Basic realm="test"`)
				body = "User name/password wrong or not given: "
			}
			hmSend(h, r, body+u+"\n"+p)
		}
	}
	handle([]string{"/xhr/resources/auth5/auth.py"}, usrSecret(false))
	handle([]string{"/xhr/resources/auth6/auth.py"}, usrSecret(true))

	// xhr/resources/access-control-auth-basic.py
	handle([]string{"/xhr/resources/access-control-auth-basic.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", o)
		r.set("Access-Control-Allow-Credentials", "true")
		uid, hasUID := h.GET("uid")
		if h.r.Method == "OPTIONS" {
			r.set("Access-Control-Allow-Methods", "PUT")
			hmSend(h, r, "")
			return
		}
		u, p, _, es := hmAuth(h)
		if es != 0 {
			h.Text(es, nil, "")
			return
		}
		if u == "" || !hasUID || u != uid {
			r.set("WWW-Authenticate", "Basic realm='Test Realm/Cross Origin'")
			r.status = 401
			hmSend(h, r, "Authentication cancelled")
			return
		}
		hmSend(h, r, "User: "+u+", Password: "+p)
	})

	// xhr/resources/requri.py
	handle([]string{"/xhr/resources/requri.py"}, func(h *handlerCtx) {
		if h.Has("full") {
			h.Text(200, nil, h.scheme+"://"+h.r.Host+h.r.RequestURI)
			return
		}
		h.Text(200, nil, h.r.RequestURI)
	})

	// xhr/resources/last-modified.py
	handle([]string{"/xhr/resources/last-modified.py"}, func(h *handlerCtx) {
		fp := filepath.Join(h.s.Root, "xhr", "resources", "well-formed.xml")
		st, err := os.Stat(fp)
		if err != nil || st.Size() > maxServedFile {
			hmFail(h)
			return
		}
		data, err := os.ReadFile(fp)
		if err != nil {
			hmFail(h)
			return
		}
		h.Respond(200, hdr("Last-Modified", st.ModTime().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT"),
			"Content-Type", "application/xml"), data)
	})

	// xhr/resources/chunked.py: four chunks and a trailer.
	handle([]string{"/xhr/resources/chunked.py"}, func(h *handlerCtx) {
		st := hmStart(h, 200, hdr("Trailer", "X-Test-Me", "Content-Type", "text/plain"))
		for _, c := range []string{"First chunk\r\n", "Second chunk\r\n", "Yet another (third) chunk\r\n", "Yet another (fourth) chunk\r\n"} {
			if !st.write([]byte(c)) {
				return
			}
		}
		h.w.Header().Set("X-Test-Me", "Trailer header value")
	})

	// xhr/resources/content-in-chunks.py
	handle([]string{"/xhr/resources/content-in-chunks.py"}, func(h *handlerCtx) {
		ct := h.GETDefault("type", "text/plain")
		delay, ok := hmMS(h, "ms", 100)
		if !ok {
			hmFail(h)
			return
		}
		var chunks [][]byte
		for _, c := range h.Query()["chunk"] {
			b, err := hex.DecodeString(strings.Join(strings.Fields(c), ""))
			if err != nil {
				hmFail(h)
				return
			}
			chunks = append(chunks, b)
		}
		st := hmStart(h, 200, hdr("Content-Type", ct))
		for _, c := range chunks {
			h.Sleep(delay)
			if len(c) == 0 {
				return // a zero-size chunk ends the body
			}
			if !st.write(c) {
				return
			}
		}
	})

	// xhr/resources/conditional.py
	handle([]string{"/xhr/resources/conditional.py"}, func(h *handlerCtx) {
		tag, hasTag := h.GET("tag")
		match, hasMatch := h.Header("If-None-Match")
		date := h.GETDefault("date", "")
		modified, hasMod := h.Header("If-Modified-Since")
		cors := h.GETDefault("cors", "")
		r := hmNew()
		if h.r.Method == "OPTIONS" {
			r.set("Access-Control-Allow-Origin", "*")
			r.set("Access-Control-Allow-Headers", "IF-NONE-MATCH")
			hmSend(h, r, "")
			return
		}
		if tag != "" {
			r.set("ETag", `"`+tag+`"`)
		} else if date != "" {
			r.set("Last-Modified", date)
		}
		if cors != "" {
			r.set("Access-Control-Allow-Origin", "*")
		}
		if (hasMatch && hasTag && match == tag) || (hasMod && modified == date) {
			r.status = 304
			hmSend(h, r, "")
			return
		}
		if cors == "" {
			r.set("Access-Control-Allow-Origin", "*")
		}
		r.set("Content-Type", "text/plain")
		hmSend(h, r, "MAYBE NOT")
	})

	// Small fixed-body xhr handlers.
	fixed := func(ct string, body string) func(*handlerCtx) {
		return func(h *handlerCtx) { h.Text(200, hdr("Content-type", ct), body) }
	}
	handle([]string{"/xhr/resources/empty-div-utf8-html.py"}, fixed("text/html;charset=utf-8", "<!DOCTYPE html><div></div>"))
	handle([]string{"/xhr/resources/img-utf8-html.py"}, fixed("text/html;charset=utf-8", "<img>foo"))
	handle([]string{"/xhr/resources/invalid-utf8-html.py"}, fixed("text/html;charset=utf-8", "\xff"))
	handle([]string{"/xhr/resources/invalid-utf8.py"}, fixed("application/json", "{\"key\":\"\xff\"}"))
	handle([]string{"/xhr/resources/json-with-bom.py"}, fixed("application/json", "\xef\xbb\xbf{\"key\":\"value\"}"))
	// chr(0xff) is a str: encoded as UTF-8 by wptserve.
	handle([]string{"/xhr/resources/win-1252-html.py"}, fixed("text/html;charset=windows-1252", "\u00ff"))
	handle([]string{"/xhr/resources/win-1252-xml.py"}, fixed("application/xml;charset=windows-1252", "<\xff/>"))
	handle([]string{"/xhr/resources/shift-jis-html.py"}, fixed("text/html;charset=shift-jis", "\x83\x65\x83\x58\x83\x67"))

	// xhr/resources/accept.py
	handle([]string{"/xhr/resources/accept.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Content-Type", "text/plain"), hmHeader(h, "Accept", "NO"))
	})

	// xhr/resources/form.py
	handle([]string{"/xhr/resources/form.py"}, func(h *handlerCtx) {
		fs := hmPOST(h)
		id, ok := hmPOSTFirst(fs, "id")
		v, ok2 := hmPOSTFirst(fs, "value")
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		h.Text(200, nil, "id:"+id+";value:"+v+";")
	})

	// xhr/resources/upload.py
	handle([]string{"/xhr/resources/upload.py"}, func(h *handlerCtx) {
		// Group by name (first value per name), sorted by name.
		first := map[string]hmField{}
		var plain, files []string
		for _, f := range hmPOST(h) {
			if _, seen := first[f.name]; seen {
				continue
			}
			first[f.name] = f
			if f.filename != "" {
				files = append(files, f.name)
			} else {
				plain = append(plain, f.name)
			}
		}
		sort.Strings(plain)
		sort.Strings(files)
		var b strings.Builder
		for _, n := range plain {
			b.WriteString(n + "=" + first[n].value + ",")
		}
		b.WriteString("\n")
		for _, n := range files {
			f := first[n]
			ct := "None"
			if f.hasCT {
				ct = f.ctype
			}
			fmt.Fprintf(&b, "%s=%s:%s:%d,", n, f.filename, ct, len(f.value))
		}
		h.Text(200, nil, b.String())
	})

	// xhr/resources/echo-content-type.py
	handle([]string{"/xhr/resources/echo-content-type.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Content-Type", "text/plain", "Connection", "close"), hmHeader(h, "Content-Type", ""))
	})

	// xhr/resources/parse-headers.py
	handle([]string{"/xhr/resources/parse-headers.py"}, func(h *handlerCtx) {
		var hs [][2]string
		if v, ok := h.GET("my-custom-header"); ok {
			hs = hdr("My-Custom-Header", v)
		}
		h.Text(200, hs, "")
	})

	// xhr/resources/reset-token.py
	handle([]string{"/xhr/resources/reset-token.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		token, ok2 := h.GET("token")
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		h.s.stash.Put(h.stashPath(), token, "")
		h.Text(200, hdr("Access-Control-Allow-Origin", o), "PASS")
	})

	// xhr/resources/access-control-origin-header.py
	handle([]string{"/xhr/resources/access-control-origin-header.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(200, hdr("Content-Type", "text/plain", "Cache-Control", "no-cache, no-store",
			"Access-Control-Allow-External", "true", "Access-Control-Allow-Origin", "*"),
			"PASS: Cross-domain access allowed.\nHTTP_ORIGIN: "+o)
	})

	// xhr/resources/access-control-preflight-request-allow-headers-returns-star.py
	// and access-control-preflight-request-header-returns-origin.py
	preflightXTest := func(echoOrigin bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			r := hmNew()
			body := ""
			switch h.r.Method {
			case "OPTIONS":
				if echoOrigin {
					o, ok := h.Header("Origin")
					if !ok {
						hmFail(h)
						return
					}
					r.set("Access-Control-Allow-Origin", o)
					r.set("Access-Control-Allow-Headers", "X-Test")
				} else {
					r.set("Access-Control-Allow-Origin", "*")
					r.set("Access-Control-Allow-Headers", "*")
				}
			case "GET":
				r.set("Access-Control-Allow-Origin", "*")
				if hmHeader(h, "X-Test", "") != "" {
					r.set("Content-Type", "text/plain")
					body = "PASS"
				} else {
					r.status = 400
				}
			}
			hmSend(h, r, body)
		}
	}
	handle([]string{"/xhr/resources/access-control-preflight-request-allow-headers-returns-star.py"}, preflightXTest(false))
	handle([]string{"/xhr/resources/access-control-preflight-request-header-returns-origin.py"}, preflightXTest(true))

	// xhr/resources/access-control-preflight-request-headers-origin.py
	handle([]string{"/xhr/resources/access-control-preflight-request-headers-origin.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", "*")
		body := ""
		if h.r.Method == "OPTIONS" {
			acrh, ok := h.Header("Access-Control-Request-Headers")
			if !ok {
				hmFail(h)
				return
			}
			if strings.Contains(strings.ToLower(acrh), "origin") {
				r.status = 400
				body = "Error: 'origin' included in Access-Control-Request-Headers"
			} else {
				r.set("Access-Control-Allow-Headers", "x-pass")
			}
		} else {
			body = hmHeader(h, "x-pass", "")
		}
		hmSend(h, r, body)
	})

	// xhr/resources/access-control-preflight-request-must-not-contain-cookie.py
	handle([]string{"/xhr/resources/access-control-preflight-request-must-not-contain-cookie.py"}, func(h *handlerCtx) {
		foo, hasFoo := hmCookie(h, "foo")
		if h.r.Method == "OPTIONS" && hasFoo {
			h.Text(400, nil, "")
			return
		}
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(200, hdr("Cache-Control", "no-store", "Access-Control-Allow-Origin", o,
			"Access-Control-Allow-Credentials", "true", "Access-Control-Allow-Headers", "X-Proprietary-Header",
			"Connection", "close"), foo)
	})

	// xhr/resources/access-control-allow-with-body.py
	handle([]string{"/xhr/resources/access-control-allow-with-body.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Cache-Control", "no-store", "Access-Control-Allow-Headers", "X-Requested-With",
			"Access-Control-Max-Age", "0", "Access-Control-Allow-Origin", "*", "Access-Control-Allow-Methods", "*",
			"Vary", "Accept-Encoding", "Content-Type", "text/plain"), "PASS")
	})

	// xhr/resources/header-user-agent.py
	handle([]string{"/xhr/resources/header-user-agent.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Access-Control-Allow-Origin", "*")
		r.set("Access-Control-Max-Age", "0")
		r.set("Access-Control-Allow-Headers", "x-test")
		ua := hmHeader(h, "User-Agent", "")
		body := ""
		if h.r.Method == "OPTIONS" {
			if ua == "" {
				body = "FAIL: User-Agent header missing in preflight request."
				r.status = 400
			}
		} else if ua != "" {
			body = "PASS"
		} else {
			body = "FAIL: User-Agent header missing in request"
			r.status = 400
		}
		hmSend(h, r, body)
	})

	// xhr/resources/access-control-basic-cors-safelisted-request-headers.py
	handle([]string{"/xhr/resources/access-control-basic-cors-safelisted-request-headers.py"}, func(h *handlerCtx) {
		if h.r.Method != "POST" {
			h.Text(400, hdr("Cache-Control", "no-store"), "")
			return
		}
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		var b strings.Builder
		for _, n := range []string{"Accept", "Accept-Language", "Content-Language", "Content-Type"} {
			v := hmHeader(h, n, "")
			if v == "" {
				v = "<None>"
			}
			b.WriteString(n + ": " + v + "\n")
		}
		h.Text(200, hdr("Cache-Control", "no-store", "Access-Control-Allow-Credentials", "true",
			"Access-Control-Allow-Origin", o), b.String())
	})

	// xhr/resources/access-control-basic-cors-safelisted-response-headers.py
	handle([]string{"/xhr/resources/access-control-basic-cors-safelisted-response-headers.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("content-type", "text/plain", "cache-control", "no cache", "content-language", "en",
			"expires", "Fri, 30 Oct 1998 14:19:41 GMT", "last-modified", "Tue, 15 Nov 1994 12:45:26 GMT",
			"pragma", "no-cache", "x-test", "foobar", "Access-Control-Allow-Origin", "*"),
			"PASS: Cross-domain access allowed.")
	})

	// xhr/resources/access-control-cookie.py
	handle([]string{"/xhr/resources/access-control-cookie.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", o)
		r.set("Access-Control-Allow-Credentials", "true")
		past, future := -24*time.Hour, 24*time.Hour
		for _, c := range hmCookies(h) {
			hmSetCookie(r, c[0], "deleted", &past, false)
		}
		if n := h.GETDefault("cookie_name", ""); n != "" {
			hmSetCookie(r, n, "COOKIE", &future, false)
		}
		hmSend(h, r, "")
	})

	// xhr/resources/access-control-preflight-request-header-lowercase.py
	handle([]string{"/xhr/resources/access-control-preflight-request-header-lowercase.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", "*")
		r.set("Access-Control-Max-Age", "0")
		body := ""
		switch h.r.Method {
		case "OPTIONS":
			acrh, ok := h.Header("Access-Control-Request-Headers")
			if !ok {
				hmFail(h)
				return
			}
			found := false
			for _, p := range strings.Split(acrh, ",") {
				found = found || strings.Trim(p, " ") == "x-test"
			}
			if found {
				r.set("Access-Control-Allow-Headers", "X-Test")
			} else {
				r.status = 400
			}
		case "GET":
			if hmHeader(h, "X-Test", "") != "" {
				body = "PASS"
			} else {
				r.status = 400
			}
		}
		hmSend(h, r, body)
	})

	// xhr/resources/access-control-preflight-request-invalid-status.py
	handle([]string{"/xhr/resources/access-control-preflight-request-invalid-status.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		if h.r.Method == "OPTIONS" {
			if c, ok := hmInt(h.GETDefault("code", "")); ok && c != 0 {
				r.status = c
			}
			r.set("Access-Control-Max-Age", "1")
			r.set("Access-Control-Allow-Headers", "x-pass")
		}
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", o)
		hmSend(h, r, "")
	})

	// xhr/resources/access-control-preflight-request-header-sorted.py
	handle([]string{"/xhr/resources/access-control-preflight-request-header-sorted.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		const want = "x-custom-s,x-custom-test,x-custom-u,x-custom-ua,x-custom-v"
		r := hmNew()
		r.set("Cache-Control", "no-store")
		r.set("Access-Control-Allow-Origin", o)
		body := ""
		if h.r.Method == "OPTIONS" {
			r.set("Access-Control-Max-Age", "0")
			r.set("Access-Control-Allow-Headers", want)
			if v, ok := h.Header("Access-Control-Request-Headers"); !ok || v != want {
				r.status = 400
			}
		} else if hmHeader(h, "x-custom-s", "") != "" {
			body = "PASS"
		} else {
			r.status = 400
			body = "FAIL"
		}
		hmSend(h, r, body)
	})

	// xhr/resources/access-control-allow-lists.py
	handle([]string{"/xhr/resources/access-control-allow-lists.py"}, func(h *handlerCtx) {
		r := hmNew()
		for _, p := range [][2]string{{"origin", "Access-Control-Allow-Origin"}, {"headers", "Access-Control-Allow-Headers"},
			{"methods", "Access-Control-Allow-Methods"}} {
			if v, ok := h.GET(p[0]); ok {
				r.set(p[1], v)
			}
		}
		m := map[string]string{}
		for _, kv := range h.RawHeaders() {
			k := hmLatin1(strings.ToLower(kv[0]))
			if _, ok := m[k]; !ok {
				m[k] = hmLatin1(kv[1])
			}
		}
		h.Respond(r.status, r.headers, hmJSON(m))
	})

	// xhr/resources/get-set-cookie.py
	handle([]string{"/xhr/resources/get-set-cookie.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Content-type", "text/plain")
		var exp *time.Duration
		if h.GETDefault("clear", "") != "" {
			d := -24 * time.Hour
			exp = &d
		}
		hmSetCookie(r, "WK-test", "1", exp, false)
		hmSetCookie(r, "WK-test-secure", "1", exp, true)
		var b strings.Builder
		for _, c := range hmCookies(h) {
			b.WriteString(" " + c[0] + "=" + c[1])
		}
		hmSend(h, r, b.String())
	})

	// xhr/resources/zlib.py and gzip.py
	compressed := func(gz bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			var in []byte
			if v, ok := h.GET("content"); ok {
				in = []byte(v)
			} else {
				in = h.Body()
			}
			var b bytes.Buffer
			enc := "deflate"
			if gz {
				enc = "gzip"
				zw := gzip.NewWriter(&b)
				zw.Write(in)
				zw.Close()
			} else {
				zw, _ := zlib.NewWriterLevel(&b, 9)
				zw.Write(in)
				zw.Close()
			}
			q := h.r.URL.RawQuery
			if q == "" {
				q = "NO"
			}
			h.Respond(200, hdr("Content-type", "text/plain", "Content-Encoding", enc, "X-Request-Method", h.r.Method,
				"X-Request-Query", q, "X-Request-Content-Length", hmContentLength(h),
				"X-Request-Content-Type", hmHeader(h, "Content-Type", "NO"), "Content-Length", strconv.Itoa(b.Len())), b.Bytes())
		}
	}
	handle([]string{"/xhr/resources/zlib.py"}, compressed(false))
	handle([]string{"/xhr/resources/gzip.py"}, compressed(true))

	// xhr/resources/redirect-cors.py
	handle([]string{"/xhr/resources/redirect-cors.py"}, func(h *handlerCtx) {
		loc, ok := h.GET("location")
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		switch h.r.Method {
		case "OPTIONS":
			if h.Has("redirect_preflight") {
				r.status = 302
				r.set("Location", loc)
			}
			r.set("Access-Control-Allow-Methods", "GET")
			r.set("Access-Control-Max-Age", "1")
		case "GET":
			r.status = 302
			r.set("Location", loc)
		}
		if h.Has("allow_origin") {
			o, ok := h.Header("Origin")
			if !ok {
				hmFail(h)
				return
			}
			r.set("Access-Control-Allow-Origin", o)
		}
		if v, ok := h.GET("allow_header"); ok {
			r.set("Access-Control-Allow-Headers", v)
		}
		hmSend(h, r, "")
	})

	// xhr/resources/echo-content-cors.py (the original reads the "origin"
	// query parameter as the default for all three values).
	handle([]string{"/xhr/resources/echo-content-cors.py"}, func(h *handlerCtx) {
		hs := hdr("X-Request-Method", h.r.Method, "X-Request-Content-Length", hmContentLength(h),
			"X-Request-Content-Type", hmHeader(h, "Content-Type", "NO"), "Access-Control-Allow-Credentials", "true",
			"Content-Type", "text/plain")
		pick := func(header string) (string, bool) {
			if v, ok := h.GET("origin"); ok {
				return v, true
			}
			return h.Header(header)
		}
		if v, ok := pick("Origin"); ok {
			hs = append(hs, [2]string{"Access-Control-Allow-Origin", v})
		}
		if v, ok := pick("Access-Control-Request-Headers"); ok {
			hs = append(hs, [2]string{"Access-Control-Allow-Headers", v})
		}
		if v, ok := pick("Access-Control-Request-Method"); ok {
			hs = append(hs, [2]string{"Access-Control-Allow-Methods", "OPTIONS, " + v})
		}
		h.Respond(200, hs, h.Body())
	})

	// xhr/resources/infinite-redirects.py
	handle([]string{"/xhr/resources/infinite-redirects.py"}, func(h *handlerCtx) {
		loc := h.scheme + "://" + h.r.Host + h.r.URL.EscapedPath()
		page, typ, mix := "alternate", 302, 0
		if h.GETDefault("page", "") == "alternate" {
			page = "default"
		}
		if h.GETDefault("type", "") == "301" {
			typ = 301
		}
		if h.GETDefault("mix", "") == "1" {
			mix = 1
			if typ == 301 {
				typ = 302
			} else {
				typ = 301
			}
		}
		nl := fmt.Sprintf("%s?page=%s&type=%d&mix=%d", loc, page, typ, mix)
		h.Text(301, hdr("Cache-Control", "no-cache", "Pragma", "no-cache", "Location", nl),
			"Hello guest. You have been redirected to "+nl)
	})

	// xhr/resources/no-custom-header-on-preflight.py
	handle([]string{"/xhr/resources/no-custom-header-on-preflight.py"}, func(h *handlerCtx) {
		r := hmNew()
		r.set("Access-Control-Allow-Origin", "*")
		r.set("Access-Control-Allow-Headers", "x-test")
		r.set("Access-Control-Max-Age", "0")
		token, hasToken := h.GET("token")
		xt := hmHeader(h, "x-test", "")
		body := ""
		if h.r.Method == "OPTIONS" {
			if xt != "" {
				body = "FAIL: Invalid header in preflight request."
				r.status = 400
			} else {
				if !hasToken {
					hmFail(h)
					return
				}
				h.s.stash.Put(h.stashPath(), token, "PASS")
			}
		} else if xt != "" {
			if !hasToken {
				hmFail(h)
				return
			}
			body = hmStashString(h, h.stashPath(), token)
			if body == "" {
				body = "Uninitialized"
			}
		} else {
			body = "FAIL: X-Test header missing in request"
			r.status = 400
		}
		hmSend(h, r, body)
	})

	// xhr/resources/cors-upload-listener-timing.py
	handle([]string{"/xhr/resources/cors-upload-listener-timing.py"}, func(h *handlerCtx) {
		key, ok := h.GET("id")
		if !ok {
			hmFail(h)
			return
		}
		if h.Has("read") {
			v, _ := h.s.stash.Take(h.stashPath(), key).([]string)
			if v == nil {
				v = []string{}
			}
			h.Respond(200, hdr("Cache-Control", "no-store", "Access-Control-Allow-Origin", "*",
				"Content-Type", "application/json"), hmJSON(v))
			return
		}
		methods, _ := h.s.stash.Take(h.stashPath(), key).([]string)
		if len(methods) < 1000 {
			methods = append(methods, h.r.Method)
		}
		h.s.stash.Put(h.stashPath(), key, methods)
		cors, ok := h.GET("cors")
		if !ok {
			hmFail(h)
			return
		}
		hs := hdr("Cache-Control", "no-store")
		if cors == "allow" {
			hs = append(hs, hdr("Access-Control-Allow-Origin", "*", "Access-Control-Allow-Methods", "POST",
				"Access-Control-Max-Age", "0")...)
		}
		hs = append(hs, hdr("Content-Type", "text/plain")...)
		if h.r.Method == "OPTIONS" {
			h.Text(200, hs, "")
			return
		}
		h.Respond(200, hs, h.Body())
	})

	// cors/resources/status.py
	handle([]string{"/cors/resources/status.py"}, func(h *handlerCtx) {
		o, ok := h.Header("Origin")
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		r.set("Access-Control-Allow-Origin", o)
		r.set("Access-Control-Expose-Headers", "X-Request-Method")
		if h.r.Method == "OPTIONS" {
			r.set("Access-Control-Allow-Methods", "GET, CHICKEN, HEAD, POST, PUT")
		}
		if v, ok := h.GET("headers"); ok {
			r.set("Access-Control-Allow-Headers", v)
		}
		r.set("X-Request-Method", h.r.Method)
		r.set("X-A-C-Request-Method", hmHeader(h, "Access-Control-Request-Method", ""))
		code, ok := hmInt(h.GETDefault("code", "200"))
		if !ok {
			code = 200
		}
		if h.r.Method == "OPTIONS" {
			if v, ok := h.GET("preflight"); ok {
				n, good := hmInt(v)
				if !good {
					hmFail(h)
					return
				}
				code = n
			}
		}
		r.status = code
		if v, ok := h.GET("type"); ok {
			r.set("Content-Type", v)
		}
		hmSend(h, r, h.GETDefault("content", ""))
	})

	// cors/resources/preflight.py and preflight-partitioning.py
	corsPreflight := func(partitioning bool) func(*handlerCtx) {
		return func(h *handlerCtx) {
			hs := hdr("Content-Type", "text/plain")
			if partitioning {
				hs = append(hs, hdr("Access-Control-Allow-Origin", "*")...)
			}
			if (!partitioning && h.Has("check")) || (partitioning && h.r.Method == "GET") {
				token, ok := h.GET("token")
				if !ok {
					hmFail(h)
					return
				}
				v := h.s.stash.Take(h.stashPath(), token)
				body := "0"
				if v != nil {
					if h.GETDefault("check", "") == "keep" {
						h.s.stash.Put(h.stashPath(), token, v)
					}
					body = "1"
				}
				h.Text(200, hs, body)
				return
			}
			if h.r.Method == "OPTIONS" {
				acrm, ok := h.Header("Access-Control-Request-Method")
				if !ok {
					h.Text(400, hdr("Content-Type", "application/json"), "ERROR: No access-control-request-method in preflight!")
					return
				}
				hs = append(hs, [2]string{"Access-Control-Allow-Methods", acrm})
				if v, ok := h.GET("max_age"); ok {
					hs = append(hs, [2]string{"Access-Control-Max-Age", v})
				}
				if v, ok := h.GET("token"); ok {
					h.s.stash.Put(h.stashPath(), v, 1)
				}
			}
			if !partitioning {
				hs = append(hs, hdr("Access-Control-Allow-Origin", "*")...)
			}
			hs = append(hs, hdr("Access-Control-Allow-Headers", "x-print")...)
			h.Text(200, hs, hmHeader(h, "x-print", "NO"))
		}
	}
	handle([]string{"/cors/resources/preflight.py"}, corsPreflight(false))
	handle([]string{"/cors/resources/preflight-partitioning.py"}, corsPreflight(true))

	// cors/resources/304.py
	handle([]string{"/cors/resources/304.py"}, func(h *handlerCtx) {
		const stateHeader, etag = "content-language", "abcdef"
		errResp := func(msg string) {
			h.Text(299, hdr("content-type", "text/plain", "access-control-allow-origin", "*",
				"access-control-expose-headers", stateHeader, "cache-control", "no-store"), msg)
		}
		inm, hasINM := h.Header("If-None-Match")
		raw, ok := h.Header(stateHeader)
		if !ok {
			errResp("no req_num header in request")
			return
		}
		n, ok := hmInt(raw)
		if !ok {
			hmFail(h)
			return
		}
		if n > 8 {
			errResp(fmt.Sprintf("req_num %d out of range", n))
			return
		}
		ns := strconv.Itoa(n)
		hs := hdr("Access-Control-Expose-Headers", stateHeader, stateHeader, ns, "A", ns, "B", ns)
		if n%2 != 0 {
			if inm != "" {
				errResp("If-None-Match on first request")
				return
			}
			hs = append(hs, hdr("Access-Control-Allow-Origin", "*", "Content-Type", "text/plain",
				"Cache-Control", "private, max-age=3, must-revalidate", "ETag", etag)...)
			h.Text(200, hs, "Success")
			return
		}
		if !hasINM || inm != etag {
			if !hasINM {
				errResp("If-None-Match missing")
			} else {
				errResp("If-None-Match '%s' mismatches")
			}
			return
		}
		switch n {
		case 4:
			hs = append(hs, hdr("Access-Control-Expose-Headers", "a, b")...)
		case 6:
			hs = append(hs, hdr("Access-Control-Expose-Headers", "a")...)
		case 8:
			hs = append(hs, hdr("Access-Control-Allow-Origin", "other.origin.example:80")...)
		}
		h.Text(304, hs, "")
	})

	// cors/resources/cache-304.py
	handle([]string{"/cors/resources/cache-304.py"}, func(h *handlerCtx) {
		if v, ok := h.Header("If-None-Match"); ok && v == "mybestscript-v1" {
			h.Text(304, nil, "")
			return
		}
		h.Text(200, hdr("Access-Control-Allow-Origin", "*", "Cache-Control", "must-revalidate",
			"ETag", "mybestscript-v1", "Content-Type", "text/javascript"), "function hep() { }")
	})

	// cors/resources/cors-cookie.py
	handle([]string{"/cors/resources/cors-cookie.py"}, func(h *handlerCtx) {
		hOrigin, ok := h.Header("Origin") // evaluated eagerly as the default
		if !ok {
			hmFail(h)
			return
		}
		origin := h.GETDefault("origin", hOrigin)
		creds := h.GETDefault("credentials", "true")
		r := hmNew()
		r.add("Content-Type", "text/plain")
		if origin != "none" {
			r.add("Access-Control-Allow-Origin", origin)
		}
		if creds != "none" {
			r.add("Access-Control-Allow-Credentials", creds)
		}
		ident := h.GETDefault("ident", "test")
		body := "NO_COOKIE"
		if v, ok := hmCookie(h, ident); ok {
			body = v
			past := -24 * time.Hour
			hmSetCookie(r, ident, "", &past, false)
		} else {
			hmSetCookie(r, ident, "COOKIE", nil, false)
		}
		hmSend(h, r, body)
	})

	// cors/resources/expose-headers.py: raw response; the "expose" query
	// parameter is a whole header line.
	handle([]string{"/cors/resources/expose-headers.py"}, func(h *handlerCtx) {
		expose, ok := h.GET("expose")
		if !ok {
			hmFail(h)
			return
		}
		write, closeFn, ok := hmRaw(h)
		if !ok {
			hs := hdr("Access-Control-Allow-Origin", "*", "BB-8", "hey", "Content-Language", "mkay")
			for _, line := range strings.Split(expose, "\r\n") {
				if k, v, ok := strings.Cut(line, ":"); ok {
					hs = append(hs, [2]string{k, strings.TrimSpace(v)})
				}
			}
			h.Text(221, hs, "")
			return
		}
		defer closeFn()
		write([]byte("HTTP/1.1 221 ALL YOUR BASE BELONG TO H1\r\nAccess-Control-Allow-Origin: *\r\nConnection: close\r\n" +
			"BB-8: hey\r\nContent-Language: mkay\r\n" + expose + "\r\n\r\n"))
	})

	// common/CustomCorsResponse.py. It assigns response.status_code, which
	// wptserve ignores, so the status is always 200.
	handle([]string{"/common/CustomCorsResponse.py"}, func(h *handlerCtx) {
		hsJSON := h.GETDefault("headers", `"{}"`)
		var hsAny any
		if json.Unmarshal([]byte(hsJSON), &hsAny) != nil {
			hmFail(h)
			return
		}
		obj, ok := hsAny.(map[string]any)
		if !ok {
			hmFail(h)
			return
		}
		r := hmNew()
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch v := obj[k].(type) {
			case string:
				r.set(k, v)
			case bool:
				if v {
					r.set(k, "1")
				} else {
					r.set(k, "0")
				}
			case float64:
				if v != math.Trunc(v) || math.Abs(v) > 1e18 {
					hmFail(h)
					return
				}
				r.set(k, strconv.FormatInt(int64(v), 10))
			default:
				hmFail(h)
				return
			}
		}
		var content any
		if json.Unmarshal([]byte(h.GETDefault("content", `"/* CustomCorsResponse.py content */"`)), &content) != nil {
			hmFail(h)
			return
		}
		cs, ok := content.(string)
		if !ok {
			hmFail(h)
			return
		}
		var status any
		if json.Unmarshal([]byte(h.GETDefault("status", "200")), &status) != nil {
			hmFail(h)
			return
		}
		hmSend(h, r, cs)
	})

	// common/echo.py
	handle([]string{"/common/echo.py"}, func(h *handlerCtx) {
		c, ok := h.GET("content")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(200, hdr("X-XSS-Protection", "0", "Content-Type", "text/html"), c)
	})

	// common/redirect-opt-in.py
	handle([]string{"/common/redirect-opt-in.py"}, func(h *handlerCtx) {
		status := 302
		if v, ok := h.GET("status"); ok {
			if n, ok := hmInt(v); ok {
				status = n
			}
		}
		loc, ok := h.GET("location")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(status, hdr("Location", loc, "Timing-Allow-Origin", "*"), "")
	})

	// common/refresh.py
	handle([]string{"/common/refresh.py"}, func(h *handlerCtx) {
		loc, ok := h.GET("location")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(200, hdr("Content-Type", "text/html", "Refresh", "0; URL="+loc), "")
	})

	// common/slow.py
	handle([]string{"/common/slow.py"}, func(h *handlerCtx) {
		d, ok := hmMS(h, "delay", 2000)
		if !ok {
			hmFail(h)
			return
		}
		h.Sleep(d)
		h.Text(200, nil, "")
	})

	// common/slow-redirect.py
	handle([]string{"/common/slow-redirect.py"}, func(h *handlerCtx) {
		status, delay := 302, 2
		if v, ok := h.GET("status"); ok {
			if n, ok := hmInt(v); ok {
				status = n
			}
		}
		if v, ok := h.GET("delay"); ok {
			if n, ok := hmInt(v); ok {
				delay = n
			}
		}
		h.Sleep(hmDur(float64(delay), time.Second))
		loc, ok := h.GET("location")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(status, hdr("Location", loc), "")
	})

	// url/resources/percent-encoding.py
	handle([]string{"/url/resources/percent-encoding.py"}, func(h *handlerCtx) {
		value, ok := h.GET("value")
		enc, ok2 := h.GET("encoding")
		if !ok || !ok2 {
			hmFail(h)
			return
		}
		value = strings.ReplaceAll(value, " ", "+")
		clean := make([]byte, 0, len(value))
		for i := 0; i < len(value); i++ {
			c := value[i]
			if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '=' {
				clean = append(clean, c)
			}
		}
		dec, err := base64.StdEncoding.DecodeString(string(clean))
		if err != nil || !hmUTF8Valid(dec) {
			hmFail(h)
			return
		}
		var refs strings.Builder
		for _, r := range string(dec) {
			fmt.Fprintf(&refs, "&#x%X;", r)
		}
		out := refs.String()
		h.Text(200, hdr("Content-Type", "text/html;charset="+enc),
			"<!doctype html>\n<a href=\"https://doesnotmatter.invalid/?"+out+"#"+out+"\">test</a>\n")
	})

	// FileAPI/file/resources/echo-content-escaped.py
	handle([]string{"/FileAPI/file/resources/echo-content-escaped.py"}, func(h *handlerCtx) {
		var b bytes.Buffer
		for _, c := range h.Body() {
			switch {
			case c <= 0x1f || c >= 0x7f:
				fmt.Fprintf(&b, "\\x%02x", c)
			case c == '\\':
				b.WriteString(`\\`)
			default:
				b.WriteByte(c)
			}
		}
		out := bytes.ReplaceAll(b.Bytes(), []byte(`\x0d\x0a`), []byte("\r\n"))
		h.Respond(200, hdr("X-Request-Method", h.r.Method, "X-Request-Content-Length", hmContentLength(h),
			"X-Request-Content-Type", hmHeader(h, "Content-Type", "NO"), "Content-Type", "text/plain; charset=UTF-8"), out)
	})

	// encoding/resources/*.py
	handle([]string{"/encoding/resources/json-charset.py"}, func(h *handlerCtx) {
		ct := h.GETDefault("type", "application/json")
		if v, ok := h.GET("charset"); ok {
			ct += ";charset=" + v
		}
		h.Text(200, hdr("Content-Type", ct, "X-Content-Type-Options", "nosniff"), `{"text":"☃é"}`)
	})
	labelled := func(f func(label string) (ct, body string)) func(*handlerCtx) {
		return func(h *handlerCtx) {
			label, ok := h.GET("label")
			if !ok {
				hmFail(h)
				return
			}
			ct, body := f(label)
			h.Text(200, hdr("Content-Type", ct), body)
		}
	}
	handle([]string{"/encoding/resources/single-byte-raw.py"}, labelled(func(l string) (string, string) {
		b := make([]byte, 255)
		for i := range b {
			b[i] = byte(i)
		}
		return "text/plain;charset=" + l, string(b)
	}))
	handle([]string{"/encoding/resources/text-html-meta-charset.py"}, labelled(func(l string) (string, string) {
		return "text/html", `<meta charset="` + l + `">hello encoding`
	}))
	handle([]string{"/encoding/resources/text-plain-charset.py"}, labelled(func(l string) (string, string) {
		return "text/plain;charset=" + l, "hello encoding"
	}))

	// workers/support/imported_script.py
	handle([]string{"/workers/support/imported_script.py"}, func(h *handlerCtx) {
		mt, ok := h.GET("mime")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(200, hdr("Content-Type", mt), "")
	})

	// workers/support/nosiniff-error-worker.py
	handle([]string{"/workers/support/nosiniff-error-worker.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Content-Type", "text/html", "X-Content-Type-Options", "nosniff"), "")
	})

	// workers/baseurl/beta/*.py: redirects into ../gamma/.
	for _, n := range []string{"worker", "import", "xhr", "importScripts", "xhr-worker"} {
		loc := "../gamma/" + n + ".js"
		handle([]string{"/workers/baseurl/beta/" + n + ".py"}, func(h *handlerCtx) {
			h.Text(302, hdr("Location", loc), "postMessage('executed redirecting script');")
		})
	}

	// workers/interfaces/WorkerGlobalScope/location/helper-redirect.py
	handle([]string{"/workers/interfaces/WorkerGlobalScope/location/helper-redirect.py"}, func(h *handlerCtx) {
		h.Text(302, hdr("Location", "post-location-members.js?a"), "")
	})

	// workers/semantics/encodings/003-1.py
	handle([]string{"/workers/semantics/encodings/003-1.py"}, func(h *handlerCtx) {
		x, ok := h.GET("x")
		if !ok || !hmUTF8Valid([]byte(x)) {
			hmFail(h)
			return
		}
		if x == "å" {
			h.Text(200, nil, "PASS")
		} else {
			h.Text(200, nil, "FAIL")
		}
	})

	// workers/modules/resources/*.py
	jsHdr := hdr("Content-Type", "text/javascript", "Access-Control-Allow-Origin", "*")
	handle([]string{"/workers/modules/resources/export-referrer-checker.py"}, func(h *handlerCtx) {
		h.Text(200, jsHdr, "export const referrer = '"+hmHeader(h, "Referer", "")+"';")
	})
	postBoth := func(v string) string {
		return "if ('DedicatedWorkerGlobalScope' in self &&" +
			"    self instanceof DedicatedWorkerGlobalScope) {" +
			"  postMessage('" + v + "');" +
			"} else if (" +
			"    'SharedWorkerGlobalScope' in self &&" +
			"    self instanceof SharedWorkerGlobalScope) {" +
			"  onconnect = e => e.ports[0].postMessage('" + v + "');" +
			"}"
	}
	handle([]string{"/workers/modules/resources/postmessage-referrer-checker.py"}, func(h *handlerCtx) {
		h.Text(200, jsHdr, postBoth(hmHeader(h, "Referer", "")))
	})
	credHeaders := func(h *handlerCtx) [][2]string {
		hs := hdr("Content-Type", "text/javascript", "Access-Control-Allow-Credentials", "true")
		if o := hmHeader(h, "Origin", ""); o != "" {
			hs = append(hs, [2]string{"Access-Control-Allow-Origin", o})
		}
		return hs
	}
	handle([]string{"/workers/modules/resources/postmessage-credentials.py"}, func(h *handlerCtx) {
		v, _ := hmCookie(h, "COOKIE_NAME")
		h.Text(200, credHeaders(h), postBoth(v))
	})
	handle([]string{"/workers/modules/resources/export-credentials.py"}, func(h *handlerCtx) {
		v, _ := hmCookie(h, "COOKIE_NAME")
		h.Text(200, credHeaders(h), "export const cookie = '"+v+"';")
	})
	handle([]string{"/workers/modules/resources/export-on-load-script.py"}, func(h *handlerCtx) {
		h.Text(200, hdr("Content-Type", "text/javascript", "Access-Control-Allow-Origin", "*",
			"Access-Control-Allow-Headers", "Service-Worker"),
			"export const importedModules = ['export-on-load-script.js'];// "+strconv.FormatInt(time.Now().Unix(), 10))
	})
	handle([]string{"/workers/modules/resources/redirect.py"}, func(h *handlerCtx) {
		loc, ok := h.GET("location")
		if !ok {
			hmFail(h)
			return
		}
		h.Text(302, hdr("Location", loc), "")
	})
}

// hmUTF8Valid reports whether b is valid UTF-8 (Python .decode("utf-8")).
func hmUTF8Valid(b []byte) bool { return utf8.Valid(b) }
