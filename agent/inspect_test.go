package agent

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"browser/netload"
)

// What the recorder keeps for "Copy as cURL" (about:inspect): the
// request body within its cap, the whole URL, the Referer and the
// cookie rules, dropped with the response bodies of older requests.
func TestRecorderCurlInfo(t *testing.T) {
	mu := func(s string) *url.URL { u, _ := url.Parse(s); return u }
	req := &netload.Request{URL: mu("https://api.test/v1?" + strings.Repeat("q", 5000)), Method: "POST",
		Body: []byte(`{"a":1}`), Dest: netload.DestEmpty, Initiator: mu("https://site.test/page"),
		TopLevel: mu("https://site.test/"), Credentials: netload.CredentialsSameOrigin,
		Header: http.Header{"Content-Type": {"application/json"}}}
	c := curlInfoFor(req)
	if string(c.body) != `{"a":1}` || !c.urlClipped || c.fullURL != req.URL.String() || c.hdrClipped ||
		c.referer == "" || c.cookieSite != "https://site.test/" || c.topNav || !c.noCookies {
		t.Errorf("curl info: %+v", c)
	}
	req.Credentials = netload.CredentialsInclude
	req.Body = make([]byte, maxReqBodyBytes+1)
	req.NoReferrer = true
	if c := curlInfoFor(req); c.body != nil || c.noCookies || c.referer != "" {
		t.Errorf("large body / no referrer: %+v", c)
	}

	r := NewRecorder()
	e := &NetEntry{Method: "POST", URL: "https://api.test/", ReqBodySize: 7, curl: curlInfoFor(&netload.Request{URL: mu("https://api.test/"), Body: []byte("payload")})}
	r.addNet(e)
	r.finishNet(e, func(*NetEntry) {})
	got, ok := r.Inspect().Request(e.ID)
	if !ok || got.Curl == nil || string(got.Curl.Body) != "payload" || got.Curl.BodySize != 7 || got.Curl.URL != "https://api.test/" {
		t.Fatalf("inspect request: %+v %+v", got, got.Curl)
	}
	if l := r.Inspect().Network(); len(l) != 1 || l[0].Curl != nil {
		t.Errorf("the list carries details: %+v", l)
	}
	for i := 0; i < maxBodyEntries; i++ {
		n := &NetEntry{URL: "https://api.test/x", curl: &curlInfo{}}
		r.addNet(n)
		r.finishNet(n, func(*NetEntry) {})
	}
	if got, ok := r.Inspect().Request(e.ID); !ok || got.Curl != nil {
		t.Errorf("an old request keeps its body: %+v", got.Curl)
	}
}

// A streamed body (live fetch() and EventSource bodies, FetchStream) is
// followed after the response: size, end, and the text body within
// maxBodyBytes (netobs.go ObserveStream).
func TestRecorderStreamedBody(t *testing.T) {
	r := NewRecorder()
	start := func(ct string) (*NetEntry, func([]byte, error)) {
		e := &NetEntry{Method: "GET", URL: "https://api.test/s"}
		r.addNet(e)
		resp := &netload.Response{ContentType: ct}
		streamEntries.Store(resp, streamEntry{r, e})
		r.finishNet(e, func(*NetEntry) {})
		tap := netObserver{}.ObserveStream(resp, true)
		if _, ok := streamEntries.Load(resp); ok {
			t.Error("the stream entry stays behind")
		}
		return e, tap
	}
	body := func(e *NetEntry) (*NetEntry, []byte) {
		c, b, _ := r.NetEntry(e.ID)
		return c, b
	}
	e, tap := start("application/json")
	tap([]byte(`{"a":`), nil)
	if c, b := body(e); !c.streaming || !c.Streamed || string(b) != `{"a":` || c.Size != 5 {
		t.Errorf("while streaming: %+v %q", c, b)
	}
	tap([]byte(`1}`), nil)
	tap(nil, io.EOF)
	if c, b := body(e); c.streaming || string(b) != `{"a":1}` || c.Size != 7 || c.Err != "" {
		t.Errorf("complete: %+v %q", c, b)
	}
	e, tap = start("text/plain")
	tap(make([]byte, maxBodyBytes+1), nil)
	tap(nil, io.EOF)
	if c, b := body(e); b != nil || c.Size != maxBodyBytes+1 {
		t.Errorf("too large: kept %d bytes, size %d", len(b), c.Size)
	}
	e, tap = start("image/png")
	tap([]byte("\x89PNG"), nil)
	tap(nil, errors.New("connection reset"))
	if c, b := body(e); b != nil || !strings.Contains(c.Err, "connection reset") {
		t.Errorf("binary, failed: %+v %q", c, b)
	}
	e, tap = start("text/event-stream")
	tap([]byte("data: x\n\n"), nil)
	tap(nil, io.ErrClosedPipe)
	if c, b := body(e); b != nil || c.Err != "" {
		t.Errorf("closed by the page: %+v %q", c, b)
	}
	if tap := (netObserver{}).ObserveStream(&netload.Response{}, true); tap != nil {
		t.Error("a response without entry got a tap")
	}
}
