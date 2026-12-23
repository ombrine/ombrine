//go:build linux

package wpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func hmTestServer() *Server {
	return &Server{stash: newStash(), hosts: &hostConfig{ports: Ports{HTTP: []int{8000, 8001}, HTTPS: []int{8443, 8444}}}}
}

// hmCall runs the Go handler registered for the target's path.
func hmCall(t *testing.T, s *Server, method, target, body string, headers ...string) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://web-platform.test:8000"+target, rd)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Add(headers[i], headers[i+1])
	}
	f := goHandlers[req.URL.Path]
	if f == nil {
		t.Fatalf("no handler for %s", req.URL.Path)
	}
	rec := httptest.NewRecorder()
	f(&handlerCtx{s: s, w: rec, r: req, scheme: "http", sc: &subContext{srv: s, req: req, scheme: "http"}})
	return rec.Result()
}

func hmBody(t *testing.T, r *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

func TestHandlerMoreStatus(t *testing.T) {
	s := hmTestServer()
	r := hmCall(t, s, "POST", "/fetch/api/resources/status.py?code=404&content=hi&type=text/foo", "")
	if r.StatusCode != 404 || r.Header.Get("Content-Type") != "text/foo" || r.Header.Get("X-Request-Method") != "POST" || hmBody(t, r) != "hi" {
		t.Fatalf("status.py: %d %v", r.StatusCode, r.Header)
	}
	if r := hmCall(t, s, "GET", "/xhr/resources/status.py?code=abc", ""); r.StatusCode != 500 {
		t.Fatalf("bad code: got %d, want 500", r.StatusCode)
	}
}

func TestHandlerMorePreflightStash(t *testing.T) {
	s := hmTestServer()
	tok := "0f2cc6c0-0f4b-4b5a-9a43-7a1c1f3c9a11"
	r := hmCall(t, s, "OPTIONS", "/fetch/api/resources/preflight.py?token="+tok+"&allow_headers=x-a", "",
		"Access-Control-Request-Method", "PUT", "Accept", "*/*", "Referer", "http://x/")
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Headers") != "x-a" {
		t.Fatalf("preflight OPTIONS: %d %v", r.StatusCode, r.Header)
	}
	r = hmCall(t, s, "GET", "/fetch/api/resources/preflight.py?token="+tok+"&origin=a,%20b", "")
	if r.Header.Get("x-did-preflight") != "1" || r.Header.Get("x-preflight-referrer") != "http://x/" ||
		len(r.Header.Values("Access-Control-Allow-Origin")) != 2 {
		t.Fatalf("preflight GET: %v", r.Header)
	}
	r = hmCall(t, s, "GET", "/fetch/api/resources/preflight.py?token="+tok+"&options-count", "")
	if b := hmBody(t, r); b != "1" {
		t.Fatalf("options-count = %q", b)
	}
	if r := hmCall(t, s, "OPTIONS", "/fetch/api/resources/preflight.py", "", "Accept", "*/*"); r.StatusCode != 400 {
		t.Fatalf("preflight without ACRM: %d", r.StatusCode)
	}

	hmCall(t, s, "GET", "/fetch/api/resources/stash-put.py?key="+tok+"&value=v%C3%A9", "")
	r = hmCall(t, s, "GET", "/fetch/api/resources/stash-take.py?key="+tok, "")
	if b := hmBody(t, r); b != `"vÃ©"` || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("stash-take = %q", b)
	}
	if b := hmBody(t, hmCall(t, s, "GET", "/fetch/api/resources/stash-take.py?key="+tok, "")); b != "null" {
		t.Fatalf("second stash-take = %q", b)
	}
}

func TestHandlerMoreAuth(t *testing.T) {
	s := hmTestServer()
	r := hmCall(t, s, "GET", "/xhr/resources/auth1/auth.py", "", "X-User", "tok")
	if r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("auth without credentials: %d", r.StatusCode)
	}
	cred := "Basic " + base64.StdEncoding.EncodeToString([]byte("tok:pw"))
	r = hmCall(t, s, "GET", "/xhr/resources/auth1/auth.py", "", "X-User", "tok", "Authorization", cred)
	if b := hmBody(t, r); r.StatusCode != 200 || b != "tok\npw" || r.Header.Get("X-challenge") != "DID" || r.Header.Get("SES-USER") != "tok" {
		t.Fatalf("auth: %d %q %v", r.StatusCode, b, r.Header)
	}
	if r := hmCall(t, s, "GET", "/fetch/api/resources/authentication.py", "", "Authorization", "Digest x"); r.StatusCode != 400 {
		t.Fatalf("unsupported scheme: %d", r.StatusCode)
	}
	r = hmCall(t, s, "GET", "/fetch/api/resources/authentication.py", "", "Authorization",
		"Basic "+base64.StdEncoding.EncodeToString([]byte("user:password")))
	if hmBody(t, r) != "Authentication done" {
		t.Fatal("fetch authentication.py")
	}
}

func TestHandlerMoreRedirectTrickleChunked(t *testing.T) {
	s := hmTestServer()
	r := hmCall(t, s, "GET", "/xhr/resources/redirect.py?location=redirect.py%3Ffollowed%26x&code=307", "")
	if r.StatusCode != 307 || r.Header.Get("Location") != "redirect.py?followed&code=307" {
		t.Fatalf("redirect.py: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	r = hmCall(t, s, "GET", "/xhr/resources/redirect.py?followed", "")
	if hmBody(t, r) != "MAGIC HAPPENED" {
		t.Fatal("redirect.py followed")
	}
	r = hmCall(t, s, "GET", "/xhr/resources/trickle.py?ms=0&count=3&specifylength", "")
	if b := hmBody(t, r); b != strings.Repeat("TEST_TRICKLE\n", 3) || r.Header.Get("Content-Length") != "39" {
		t.Fatalf("trickle: %q %v", b, r.Header)
	}
	r = hmCall(t, s, "GET", "/xhr/resources/chunked.py", "")
	if b := hmBody(t, r); !strings.HasPrefix(b, "First chunk\r\n") || r.Trailer.Get("X-Test-Me") != "Trailer header value" {
		t.Fatalf("chunked: %q %v", b, r.Trailer)
	}
}

func TestHandlerMoreUploadAndMisc(t *testing.T) {
	s := hmTestServer()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("b", "2")
	mw.WriteField("a", "1")
	fw, _ := mw.CreateFormFile("f", "dir/x.txt")
	fw.Write([]byte("hello"))
	mw.Close()
	r := hmCall(t, s, "POST", "/xhr/resources/upload.py", buf.String(), "Content-Type", mw.FormDataContentType())
	if b := hmBody(t, r); b != "a=1,b=2,\nf=dir/x.txt:application/octet-stream:5," {
		t.Fatalf("upload.py = %q", b)
	}
	r = hmCall(t, s, "POST", "/xhr/resources/form.py", "id=7&value=a+b", "Content-Type", "application/x-www-form-urlencoded")
	if b := hmBody(t, r); b != "id:7;value:a b;" {
		t.Fatalf("form.py = %q", b)
	}
	v := url.QueryEscape(base64.StdEncoding.EncodeToString([]byte("é")))
	r = hmCall(t, s, "GET", "/url/resources/percent-encoding.py?encoding=utf-8&value="+v, "")
	if b := hmBody(t, r); !strings.Contains(b, "?&#xE9;#&#xE9;") {
		t.Fatalf("percent-encoding = %q", b)
	}
	r = hmCall(t, s, "GET", `/common/CustomCorsResponse.py?headers=`+url.QueryEscape(`{"X-A":"b","X-N":3}`)+`&content=`+url.QueryEscape(`"body"`), "")
	if b := hmBody(t, r); b != "body" || r.Header.Get("X-A") != "b" || r.Header.Get("X-N") != "3" {
		t.Fatalf("CustomCorsResponse = %q %v", b, r.Header)
	}
	r = hmCall(t, s, "GET", "/cors/resources/cors-cookie.py?ident=c", "", "Origin", "http://o")
	if sc := r.Header.Get("Set-Cookie"); sc != "c=COOKIE; Path=/" || hmBody(t, r) != "NO_COOKIE" {
		t.Fatalf("cors-cookie: %q", sc)
	}
	r = hmCall(t, s, "GET", "/cors/resources/cors-cookie.py?ident=c", "", "Origin", "http://o", "Cookie", "c=v")
	if sc := r.Header.Get("Set-Cookie"); !strings.HasPrefix(sc, "c=; expires=") || hmBody(t, r) != "v" {
		t.Fatalf("cors-cookie delete: %q", sc)
	}
	r = hmCall(t, s, "POST", "/FileAPI/file/resources/echo-content-escaped.py", "a\\\x01\r\n\xff", "Content-Type", "x/y")
	if b := hmBody(t, r); b != "a\\\\\\x01\r\n\\xff" {
		t.Fatalf("echo-content-escaped = %q", b)
	}
	if r := hmCall(t, s, "GET", "/cors/resources/status.py", ""); r.StatusCode != 500 {
		t.Fatalf("cors status.py without Origin: %d", r.StatusCode)
	}
}

// TestHandlerMoreOddInput feeds every handler hostile query strings,
// headers and bodies with an already-cancelled request: none may panic or
// block.
func TestHandlerMoreOddInput(t *testing.T) {
	queries := []string{"", "?code=99999999999999999999&ms=NaN&delay=-1&count=-5&token=&location=%",
		"?code=1&ms=1e308&delay=1e308&count=999999999999&chunk=zz&value=%%%&headers=%7B&content=[1]&status=x&label=",
		"?location=&a&location=b&origin=&check=keep&preflight=abc&max_age=&key=k&value=v&mode=cors&disallow_cross_origin",
		"?headers=" + url.QueryEscape(`{"a":[1],"b":1.5}`) + "&chunk=0&x=%FF&full&specifylength&followed&clear=1"}
	for path, f := range goHandlers {
		for _, q := range queries {
			for _, m := range []string{"GET", "POST", "OPTIONS", "PUT", "HEAD"} {
				req := httptest.NewRequest(m, "http://web-platform.test:8000"+path+q, strings.NewReader("--x\r\n\xff=\x00&&=%"))
				req.Header.Set("Authorization", "Basic !!!")
				req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
				req.Header.Set("Cookie", "a=b; =; c")
				req.Header.Set("Access-Control-Request-Headers", "x-test")
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
				s := hmTestServer()
				rec := httptest.NewRecorder()
				func() {
					defer func() {
						if x := recover(); x != nil {
							t.Errorf("%s %s%s panicked: %v", m, path, q, x)
						}
					}()
					f(&handlerCtx{s: s, w: rec, r: req, scheme: "http", sc: &subContext{srv: s, req: req, scheme: "http"}})
				}()
			}
		}
	}
}

// TestHandlerMoreRawHijack checks the hijacking handlers over a real
// HTTP/1.1 connection.
func TestHandlerMoreRawHijack(t *testing.T) {
	s := hmTestServer()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goHandlers[r.URL.Path](&handlerCtx{s: s, w: w, r: r, scheme: "http", sc: &subContext{srv: s, req: r, scheme: "http"}})
	}))
	defer ts.Close()
	r, err := http.Get(ts.URL + "/cors/resources/expose-headers.py?expose=" + url.QueryEscape("Access-Control-Expose-Headers: BB-8"))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 221 || r.Header.Get("Access-Control-Expose-Headers") != "BB-8" || r.Header.Get("Content-Language") != "mkay" {
		t.Fatalf("expose-headers: %d %v", r.StatusCode, r.Header)
	}
	r, err = http.Post(ts.URL+"/xhr/resources/echo-method.py", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	if b := hmBody(t, r); b != "POST" {
		t.Fatalf("echo-method = %q", b)
	}
	r.Body.Close()
}
