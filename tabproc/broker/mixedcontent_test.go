package broker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"browser/netload"
)

// TestMixedContentOfOpaqueDocument: a CSP-sandboxed document has an
// opaque origin, so its fetches reach netload with about:blank as
// initiator and top level — but it is still a secure context over
// https, and its insecure subresources are blocked, as the engine
// inside the tab blocks them (the stand-ins would let them through).
func TestMixedContentOfOpaqueDocument(t *testing.T) {
	commit := func(t *testing.T, csp string) (*Net, DocID) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if csp != "" {
				w.Header().Set("Content-Security-Policy", csp)
			}
			w.Write([]byte("<!doctype html><title>a</title>"))
		}))
		t.Cleanup(srv.Close)
		n := NewNet(NewDocs(), &netload.Loader{Client: srv.Client()})
		u, _ := url.Parse(srv.URL + "/")
		resp, s, err := n.Do(context.Background(), NetRequest{URL: u.String(), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: n.IssueNavToken(u)})
		if s != nil {
			s.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return n, DocID(resp.Client)
	}
	fetch := func(n *Net, doc DocID, target string, dest netload.Destination) error {
		_, _, err := n.Do(context.Background(), NetRequest{Client: doc, URL: target, Dest: dest, Mode: "no-cors", Credentials: "include"})
		return err
	}

	// the sandbox without allow-same-origin makes the origin opaque
	n, doc := commit(t, "sandbox")
	if d, ok := n.Docs.Get(doc); !ok || d.Origin != "" {
		t.Fatal("the document is not opaque")
	}
	insecure := "http://insecure.example/x"
	if err := fetch(n, doc, insecure, netload.DestEmpty); !errors.Is(err, netload.ErrMixedContent) {
		t.Errorf("fetch of an opaque https document: %v, want mixed content blocked", err)
	}
	// an image would be upgraded, not blocked: the context is carried
	q, err := n.Build(NetRequest{Client: doc, URL: insecure, Dest: netload.DestImage, Mode: "no-cors", Credentials: "include"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(insecure)
	if a := netload.MixedContentPolicy(&q, u); a != netload.MixedContentUpgrade {
		t.Errorf("image of an opaque https document: %v, want upgrade", a)
	}
	// a secure subresource is not mixed content
	if err := fetch(n, doc, "https://127.0.0.1:1/x", netload.DestEmpty); errors.Is(err, netload.ErrMixedContent) {
		t.Errorf("secure fetch of an opaque https document: %v", err)
	}

	// a document without the sandbox is refused the same way: the
	// opaque document's stand-ins must not give it more reach
	n, doc = commit(t, "")
	if d, ok := n.Docs.Get(doc); !ok || d.Origin == "" {
		t.Fatal("the document is not a normal https origin")
	}
	if err := fetch(n, doc, insecure, netload.DestEmpty); !errors.Is(err, netload.ErrMixedContent) {
		t.Errorf("fetch of an https document: %v, want mixed content blocked", err)
	}
}
