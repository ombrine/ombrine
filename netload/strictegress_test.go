package netload

import (
	"errors"
	"testing"
)

// Strict egress (EMBED-02): even browser-initiated navigations, the
// operator's own URLs in headless and MCP runs, reach neither loopback,
// private and link-local addresses nor cloud metadata, and file: URLs are
// refused. Off by default (TestLocalNetworkAccess: typed navigations to
// loopback succeed).
func TestStrictEgress(t *testing.T) {
	srv, hits := okServer(t)
	port := mustURL(t, srv.URL).Port()
	l := NewLoader()
	l.StrictEgress = true
	l.AllowPrivateNetwork = true // strict egress wins over the harness option
	l.LookupIP = lookupTo(map[string]string{"intranet.test": "127.0.0.1", "lan.test": "192.168.1.20", "localhost": "127.0.0.1"})

	cases := []struct {
		name string
		url  string
		want error
	}{
		{"loopback IP literal", srv.URL + "/", ErrLocalNetworkAccess},
		{"name resolving to loopback", "http://intranet.test:" + port + "/", ErrLocalNetworkAccess},
		{"localhost", "http://localhost:" + port + "/", ErrLocalNetworkAccess},
		{"IPv6 loopback", "http://[::1]:" + port + "/", ErrLocalNetworkAccess},
		{"private IP literal", "http://10.1.2.3:" + port + "/", ErrLocalNetworkAccess},
		{"name resolving to private", "http://lan.test:" + port + "/", ErrLocalNetworkAccess},
		{"link-local", "http://169.254.10.1:" + port + "/", ErrLocalNetworkAccess},
		{"IPv6 link-local", "http://[fe80::1]:" + port + "/", ErrLocalNetworkAccess},
		{"cloud metadata", "http://169.254.169.254/latest/meta-data/", ErrCloudMetadata},
		{"file URL", "file:///etc/hostname", ErrFileNotAllowed},
	}
	for _, c := range cases {
		before := hits.Load()
		_, err := get(t, l, c.url) // Initiator nil: a typed URL / the operator's URL
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
		if hits.Load() != before {
			t.Errorf("%s: refused request reached the server", c.name)
		}
	}

	// Redirect hops and page requests use the same class.
	u := mustURL(t, srv.URL)
	for _, redirected := range []bool{false, true} {
		if c := l.netClassFor(&Request{URL: u, Dest: DestDocument}, u, "GET", redirected); c != classPublic {
			t.Errorf("navigation (redirected %v): class %v, want public", redirected, c)
		}
	}
	if c := l.netClassFor(&Request{URL: u, Dest: DestImage, Initiator: mustURL(t, "file:///tmp/a.html")}, u, "GET", false); c != classPublic {
		t.Errorf("file: page subresource: class %v, want public", c)
	}

	// The process-wide switch (the -strict-egress flag) covers loaders
	// made without the field, and turning it off restores the default.
	l2 := NewLoader()
	if _, err := get(t, l2, srv.URL+"/"); err != nil {
		t.Fatalf("default loader: %v", err)
	}
	SetStrictEgress(true)
	_, err := get(t, l2, srv.URL+"/x") // a new path: no cached response
	SetStrictEgress(false)
	if !errors.Is(err, ErrLocalNetworkAccess) {
		t.Errorf("SetStrictEgress(true): err = %v, want ErrLocalNetworkAccess", err)
	}
	if _, err := get(t, l2, srv.URL+"/y"); err != nil {
		t.Errorf("after SetStrictEgress(false): %v", err)
	}
}
