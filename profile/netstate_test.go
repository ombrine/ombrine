package profile

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

// The loaders of a profile share its network state; a private profile
// has its own and no TLS session resumption.
func TestProfileNetworkState(t *testing.T) {
	p, err := Open(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	l1, l2 := p.NewLoader(), p.NewLoader()
	if l1.Net == nil || l1.Net != l2.Net || l1.Net.TLS == nil || l1.Net.DNS == nil {
		t.Fatalf("persistent profile: %+v %+v", l1.Net, l2.Net)
	}
	priv := OpenInMemory()
	lp := priv.NewLoader()
	if lp.Net == nil || lp.Net == l1.Net || lp.Net.DNS == l1.Net.DNS {
		t.Fatal("private profile shares the normal network state")
	}
	if lp.Net.TLS != nil {
		t.Fatal("private profile resumes TLS sessions")
	}
	p.ClearAllSiteData() // must not panic with loaders registered or not
	priv.ClearNetworkState()
}

// Profile.Close closes the connections of its loaders, in every partition.
func TestProfileCloseClosesConnections(t *testing.T) {
	var opened, closed atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	srv.Config.ConnState = func(c net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed:
			closed.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	p := OpenInMemory()
	l := p.NewLoader()
	l.AllowPrivateNetwork = true
	for _, top := range []string{"https://a.example/", "https://b.example/"} {
		tu, _ := url.Parse(top)
		u, _ := url.Parse(srv.URL + "/r")
		if _, err := l.Fetch(context.Background(), netload.Request{URL: u, Dest: netload.DestEmpty, Initiator: tu, TopLevel: tu}); err != nil {
			t.Fatal(err)
		}
	}
	if opened.Load() != 2 {
		t.Fatalf("%d connections, want one per partition", opened.Load())
	}
	p.Close()
	for i := 0; i < 100 && closed.Load() < 2; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if closed.Load() != 2 {
		t.Fatalf("%d of 2 connections closed by Profile.Close", closed.Load())
	}
}
