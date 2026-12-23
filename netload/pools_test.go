package netload

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// fetchCred fetches host's /r from a document on top (frame: the
// initiating frame's host, "" for the top document), credentialed or not.
func (ts *netTestServer) fetchCred(t *testing.T, l *Loader, top, frame, host string, cred CredentialsMode) {
	t.Helper()
	topU := mustURL(t, ts.url(top, "/doc"))
	init := topU
	if frame != "" {
		init = mustURL(t, ts.url(frame, "/frame"))
	}
	_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, ts.url(host, "/r")), Dest: DestEmpty, Initiator: init, TopLevel: topU,
		InitiatorAddressSpace: AddressLoopback, Credentials: cred})
	if err != nil {
		t.Fatal(err)
	}
}

// Open connections (HTTP/1.1 keep-alive and HTTP/2 sessions) are reused
// within a network partition only: never across top-level sites, between
// a site's own documents and its cross-site frames, or between
// credentialed and uncredentialed requests.
func TestConnectionPoolsPartitioned(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprint("h2=", h2), func(t *testing.T) {
			ts := newNetTestServer(t, h2)
			l := ts.loader(t, nil)
			step := func(what string, top, frame string, cred CredentialsMode, want int64) {
				t.Helper()
				ts.fetchCred(t, l, top, frame, "c.test", cred)
				if n := ts.conns.Load(); n != want {
					t.Fatalf("%s: %d connections, want %d", what, n, want)
				}
			}
			step("first", "a.test", "", CredentialsInclude, 1)
			step("same partition reuses", "a.test", "", CredentialsInclude, 1)
			step("other top-level site", "b.test", "", CredentialsInclude, 2)
			step("back on a.test reuses its own", "a.test", "", CredentialsInclude, 2)
			step("cross-site frame under a.test", "a.test", "b.test", CredentialsInclude, 3)
			step("uncredentialed", "a.test", "", CredentialsOmit, 4)
			step("uncredentialed again reuses", "a.test", "", CredentialsOmit, 4)
			// clearing site data: nothing made before is reused
			l.Net.Clear()
			step("after Clear", "a.test", "", CredentialsInclude, 5)
			// another loader (a private profile) has its own pools
			lp := ts.loader(t, NewNetworkState(false))
			ts.fetchCred(t, lp, "a.test", "", "c.test", CredentialsInclude)
			if n := ts.conns.Load(); n != 6 {
				t.Fatalf("private loader: %d connections, want 6", n)
			}
		})
	}
}

// An opaque top-level site (partition "") keeps no connection.
func TestConnectionPoolOpaqueNoReuse(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	opaque := mustURL(t, "data:text/html,x")
	for i := 0; i < 2; i++ {
		_, err := l.Fetch(context.Background(), Request{URL: mustURL(t, ts.url("c.test", "/r")), Dest: DestEmpty, Initiator: opaque, TopLevel: opaque,
			InitiatorAddressSpace: AddressLoopback})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := ts.conns.Load(); n != 2 {
		t.Fatalf("%d connections for 2 requests of an opaque site", n)
	}
}

// The pools are an LRU: the oldest are retired beyond maxPools, and
// unused ones after poolIdle; a retired pool's idle connections close.
func TestConnectionPoolsBounded(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	now := time.Now()
	l.pools.now = func() time.Time { return now }
	ts.fetchCred(t, l, "a.test", "", "c.test", CredentialsInclude)
	for i := 0; i < maxPools+10; i++ {
		now = now.Add(time.Millisecond)
		l.pool(fmt.Sprintf("https://s%d.test", i), classPage, false)
	}
	if n := l.pools.len(); n > maxPools {
		t.Fatalf("%d pools, max %d", n, maxPools)
	}
	if n := len(l.pools.retired); n > maxRetiredPools {
		t.Fatalf("%d retired pools, max %d", n, maxRetiredPools)
	}
	// a.test's pool was retired: its idle connection is closed, a new
	// request opens a new one
	ts.fetchCred(t, l, "a.test", "", "c.test", CredentialsInclude)
	if n := ts.conns.Load(); n != 2 {
		t.Fatalf("retired pool's connection reused (%d connections)", n)
	}
	now = now.Add(poolIdle + time.Second)
	l.pool("https://new.test", classPage, false)
	if n := l.pools.len(); n != 1 {
		t.Fatalf("%d pools after poolIdle, want 1", n)
	}
}

// The connection caps: per host over all pools and in total. At a cap,
// idle connections of other pools are closed to make room; otherwise the
// dial waits until a connection closes or the request ends.
func TestConnectionLimits(t *testing.T) {
	var cl connLimits
	cl.maxHost, cl.maxTotal = 2, 3
	relieved := 0
	cl.relieve = func() { relieved++ }
	ctx := context.Background()
	r1, _ := cl.acquire(ctx, "a.test")
	r2, _ := cl.acquire(ctx, "A.test")
	if _, n := cl.counts("a.test"); n != 2 {
		t.Fatalf("host count %d", n)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := cl.acquire(short, "a.test"); err == nil {
		t.Fatal("third connection to a host beyond the cap")
	}
	if relieved != 1 {
		t.Fatalf("relieve called %d times", relieved)
	}
	r3, err := cl.acquire(ctx, "b.test")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		r, err := cl.acquire(ctx, "c.test") // total cap: waits
		if err == nil {
			r()
		}
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("connection beyond the total cap")
	case <-time.After(50 * time.Millisecond):
	}
	r1()
	r1() // idempotent
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r2()
	r3()
	if total, _ := cl.counts(""); total != 0 {
		t.Fatalf("%d slots leaked", total)
	}
}

// Under the total cap, a request of another partition closes an idle
// connection of the least recently used pool instead of waiting.
func TestConnectionLimitRelievesIdle(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	l.pools.limits.maxTotal = 1
	ts.fetchCred(t, l, "a.test", "", "c.test", CredentialsInclude)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.fetchCred(t, l, "b.test", "", "c.test", CredentialsInclude)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("request waited for an idle connection of another pool")
	}
	if total, _ := l.pools.limits.counts(""); total > 1 {
		t.Fatalf("%d connections, cap 1", total)
	}
}

// Every pool caps its connections per host (Chromium's 6 per group).
func TestConnectionPoolPerGroupCap(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	p := l.pool("https://a.test", classPage, false)
	if p.tr.MaxConnsPerHost != maxConnsPerGroup {
		t.Fatalf("MaxConnsPerHost %d", p.tr.MaxConnsPerHost)
	}
	if !l.pool("", classPage, false).tr.DisableKeepAlives {
		t.Fatal("opaque pool keeps connections")
	}
}

// Preconnect honours crossorigin: anonymous (CredentialsSameOrigin to
// another origin) warms the uncredentialed pool only.
func TestPreconnectCrossOrigin(t *testing.T) {
	ts := newNetTestServer(t, false)
	l := ts.loader(t, nil)
	doc := mustURL(t, ts.url("a.test", "/doc"))
	pre := Request{URL: mustURL(t, ts.url("c.test", "/")), Dest: DestEmpty, Initiator: doc, TopLevel: doc,
		InitiatorAddressSpace: AddressLoopback, Credentials: CredentialsSameOrigin}
	if err := l.Preconnect(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	ts.fetchCred(t, l, "a.test", "", "c.test", CredentialsInclude)
	if n := ts.conns.Load(); n != 2 {
		t.Fatalf("a credentialed request used the anonymous preconnect (%d connections)", n)
	}
	ts.fetchCred(t, l, "a.test", "", "c.test", CredentialsSameOrigin)
	if n := ts.conns.Load(); n != 2 {
		t.Fatalf("the uncredentialed request did not use the preconnect (%d connections)", n)
	}
}
