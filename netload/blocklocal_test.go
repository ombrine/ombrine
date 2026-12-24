package netload

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// stubDecider answers every fetch hop with a local stand-in (a $redirect
// rule).
type stubDecider struct{}

func (stubDecider) Block(context.Context, *Request, *url.URL, BlockKind) bool { return true }
func (stubDecider) Decide(context.Context, *Request, *url.URL) BlockResult {
	return BlockResult{Block: true, Local: &LocalResponse{ContentType: "text/plain", Body: []byte("x")}}
}

// TestLocalResponsePreflight: a blocked request answered by a stand-in
// passes CORS: its preflight gets an empty 204 granting the method and
// headers asked for, the request itself the stand-in with its method.
func TestLocalResponsePreflight(t *testing.T) {
	l := &Loader{Blocker: stubDecider{}}
	page := mustURL(t, "https://consent.example/page")
	u := mustURL(t, "https://log.example/log?format=json")
	ph := http.Header{}
	ph.Set("Access-Control-Request-Method", "POST")
	ph.Set("Access-Control-Request-Headers", "content-encoding,x-custom\r\nInjected: 1")
	pre, err := l.Fetch(context.Background(), Request{URL: u, Method: "OPTIONS", Header: ph, Initiator: page, Credentials: CredentialsOmit})
	if err != nil {
		t.Fatal(err)
	}
	if pre.Status != 204 || len(pre.Body) != 0 || pre.Method != "OPTIONS" ||
		pre.Header.Get("Access-Control-Allow-Origin") != "https://consent.example" ||
		pre.Header.Get("Access-Control-Allow-Methods") != "POST" ||
		pre.Header.Get("Access-Control-Allow-Headers") != "content-encoding,x-customInjected: 1" ||
		pre.Header.Get("Injected") != "" {
		t.Fatalf("preflight: %d %q %v %q", pre.Status, pre.Method, pre.Header, pre.Body)
	}
	resp, err := l.Fetch(context.Background(), Request{URL: u, Method: "POST", Body: []byte("[]"), Initiator: page})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 || string(resp.Body) != "x" || resp.Method != "POST" || resp.ContentType != "text/plain" ||
		resp.Header.Get("Access-Control-Allow-Credentials") != "true" || resp.Header.Get("Access-Control-Allow-Methods") != "" {
		t.Fatalf("stand-in: %d %q %v %q", resp.Status, resp.Method, resp.Header, resp.Body)
	}
	// a plain OPTIONS request (no preflight) gets the stand-in itself
	resp, err = l.Fetch(context.Background(), Request{URL: u, Method: "OPTIONS", Initiator: page})
	if err != nil || resp.Status != 200 || string(resp.Body) != "x" {
		t.Fatalf("plain OPTIONS: %v %+v", err, resp)
	}
}
