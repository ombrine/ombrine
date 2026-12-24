package doh

import "testing"

// The resolver's own TLS connections apply stapled OCSP and Must-Staple
// (netload.VerifyStapledOCSP, tested there).
func TestClientChecksRevocation(t *testing.T) {
	c, err := NewClient(Server{Template: "https://dns.example/dns-query"})
	if err != nil {
		t.Fatal(err)
	}
	if c.tr.TLSClientConfig.VerifyConnection == nil {
		t.Fatal("no revocation check on the DoH client")
	}
	if c.tr.TLSClientConfig.Clone().VerifyConnection == nil {
		t.Fatal("dialTLS's clone loses the revocation check")
	}
}
