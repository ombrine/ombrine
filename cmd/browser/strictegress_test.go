package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"browser/engine"
	"browser/netload"
)

// -strict-egress: refused with -webrtc and -mcp-allow-file; on, the
// operator's own navigation to a loopback server is refused.
func TestStrictEgressFlag(t *testing.T) {
	if err := applyStrictEgress(false, true, true); err != nil {
		t.Fatalf("off: %v", err)
	}
	if applyStrictEgress(true, true, false) == nil {
		t.Error("-strict-egress -webrtc accepted")
	}
	if applyStrictEgress(true, false, true) == nil {
		t.Error("-strict-egress -mcp-allow-file accepted")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	t.Cleanup(func() {
		netload.SetStrictEgress(false)
		engine.SetRTCEnabledOverride(nil)
	})
	if err := applyStrictEgress(true, false, false); err != nil {
		t.Fatal(err)
	}
	u, err := netload.ParseURL(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_, err = netload.NewLoader().Fetch(context.Background(), netload.Request{URL: u, Dest: netload.DestDocument})
	if !errors.Is(err, netload.ErrLocalNetworkAccess) {
		t.Errorf("operator navigation to loopback under -strict-egress: err = %v", err)
	}
}
