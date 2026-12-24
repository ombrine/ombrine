package doh

import (
	"slices"
	"testing"

	"browser/netload"
)

// TestClientTLSConfig checks that DNS over HTTPS connections send the
// browser's ClientHello (netload.NewTLSConfig) and keep a session cache.
func TestClientTLSConfig(t *testing.T) {
	c, err := NewClient(Server{Template: "https://dns.example/dns-query"})
	if err != nil {
		t.Fatal(err)
	}
	got, want := c.tr.TLSClientConfig, netload.NewTLSConfig()
	if !slices.Equal(got.CipherSuites, want.CipherSuites) || !slices.Equal(got.CurvePreferences, want.CurvePreferences) ||
		got.MinVersion != want.MinVersion {
		t.Errorf("suites %x groups %v min %x, want %x %v %x", got.CipherSuites, got.CurvePreferences, got.MinVersion,
			want.CipherSuites, want.CurvePreferences, want.MinVersion)
	}
	if got.ClientSessionCache == nil {
		t.Error("no session cache")
	}
}
