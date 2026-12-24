package contentblock

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"

	"browser/netload"
	"browser/profile"
)

type countingResolver struct{ calls atomic.Int64 }

func (r *countingResolver) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	r.calls.Add(1)
	return netload.Resolution{Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}}, nil
}

// Filter and threat list downloads resolve with the profile's secure DNS
// resolver, never the system resolver (the host does not exist there).
func TestListLoaderUsesProfileResolver(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "! list") }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	r := &countingResolver{}
	prof.NetworkState().SetResolver(r)
	l := ListLoader(prof)
	defer l.CloseIdleConnections()
	u, _ := url.Parse("http://lists.invalid:" + port + "/easylist.txt")
	resp, err := l.Fetch(context.Background(), netload.Request{URL: u, Credentials: netload.CredentialsOmit, Cache: netload.CacheNoStore})
	if err != nil || string(resp.Body) != "! list" || r.calls.Load() == 0 {
		t.Fatalf("list download: %v (%d lookups)", err, r.calls.Load())
	}
}
