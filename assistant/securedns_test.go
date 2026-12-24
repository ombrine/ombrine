package assistant

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"browser/netload"
)

type countingResolver struct{ calls atomic.Int64 }

func (r *countingResolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	r.calls.Add(1)
	return netload.Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}, nil
}

// The assistant's provider client resolves with the browser's secure DNS
// resolver (the default network state), never the system resolver.
func TestHTTPClientUsesSecureDNS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r := &countingResolver{}
	st := netload.NewNetworkState(false)
	st.SetResolver(r)
	old := netload.DefaultNetworkState()
	netload.SetDefaultNetworkState(st)
	defer netload.SetDefaultNetworkState(old)
	hc := NewHTTPClient()
	hc.Transport.(*http.Transport).Proxy = nil
	resp, err := hc.Get("http://provider.invalid:" + port + "/v1/models")
	if err != nil {
		t.Fatalf("assistant client: %v", err)
	}
	resp.Body.Close()
	if r.calls.Load() != 1 {
		t.Fatalf("%d secure lookups, want 1", r.calls.Load())
	}
}
