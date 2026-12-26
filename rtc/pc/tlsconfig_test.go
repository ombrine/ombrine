package pc

import (
	"slices"
	"testing"

	"browser/netload"
)

// TestBrowserTLS checks that TURN over TLS and the HTTPS proxy hop send
// the browser's ClientHello (netload.NewTLSConfig).
func TestBrowserTLS(t *testing.T) {
	got, want := browserTLS("turn.example", nil), netload.NewTLSConfig()
	if got.ServerName != "turn.example" || got.MinVersion != want.MinVersion ||
		got.ClientSessionCache == nil || got.VerifyConnection == nil ||
		!slices.Equal(got.CipherSuites, want.CipherSuites) || !slices.Equal(got.CurvePreferences, want.CurvePreferences) {
		t.Errorf("got %+v", got)
	}
}
