package contentblock

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"browser/netload"
)

// Fix 5 (25e): a fetch rewritten by $removeparam must log once
// (ActionParamsRemoved), not a second time as ActionAllowed, while still
// blocking if the rewritten URL matches a blocking rule.
func TestRemoveParamLogsOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.URL.RawQuery))
	}))
	defer srv.Close()

	svc := New(Options{})
	defer svc.Close()
	b := NewBuilder()
	b.AddList("test", []byte("$removeparam=utm_source\n/blocked?keep=1$script\n"))
	svc.eng.Store(b.Build())

	top, _ := url.Parse("https://page.example/")
	pg := svc.NewPage(top, nil)
	defer pg.Close()

	l := netload.NewLoader()
	l.Blocker = svc
	l.AllowPrivateNetwork = true

	ctx := WithPage(context.Background(), pg)
	u, _ := url.Parse(srv.URL + "/api?utm_source=tracker&keep=1")
	resp, err := l.Fetch(ctx, netload.Request{
		URL:       u,
		Dest:      netload.DestScript,
		Initiator: top,
		TopLevel:  top,
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if string(resp.Body) != "keep=1" {
		t.Fatalf("body = %q, want keep=1", resp.Body)
	}

	entries, total := pg.Log()
	if len(entries) != 1 || total != 1 {
		t.Fatalf("got %d log entries (total %d), want 1: %+v", len(entries), total, entries)
	}
	if entries[0].Action != ActionParamsRemoved {
		t.Errorf("log entry action = %v, want ActionParamsRemoved", entries[0].Action)
	}

	// A rewritten URL that matches a blocking rule is still blocked on the
	// follow-up check.
	u2, _ := url.Parse(srv.URL + "/blocked?utm_source=tracker&keep=1")
	_, err = l.Fetch(ctx, netload.Request{
		URL:       u2,
		Dest:      netload.DestScript,
		Initiator: top,
		TopLevel:  top,
	})
	if !errors.Is(err, netload.ErrBlockedByClient) {
		t.Fatalf("rewritten blocked URL err = %v, want ErrBlockedByClient", err)
	}
}
