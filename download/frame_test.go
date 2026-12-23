package download

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// A download started in a frame is fetched as a nested navigation (the
// frame's cookie context), also when it is retried after a restart; a
// stored frame download whose context was lost is not retried
// (fable-sec2 CK-4).
func TestDownloadFrameContext(t *testing.T) {
	var mu sync.Mutex
	var dests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dests = append(dests, r.URL.Path+" "+r.Header.Get("Sec-Fetch-Dest"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte("data"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	store := &memStore{}
	m, _ := newTestManager(t, dir, func(c *Config) { c.Store = store })
	top := mustParse(t, "http://top.example/")
	ini := mustParse(t, srv.URL+"/frame")
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/f.bin"), Initiator: ini, TopLevel: top, Frame: true, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	waitItem(t, m, lastID(m), finished)
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/t.bin"), Initiator: ini, TopLevel: ini, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	waitItem(t, m, lastID(m), finished)
	mu.Lock()
	got := append([]string(nil), dests...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "/f.bin iframe" || got[1] != "/t.bin document" {
		t.Fatalf("requests %q, want the frame download as a nested navigation", got)
	}
	m.Close()

	m2 := &Manager{}
	j, ok := m2.fromRecord(record{ID: 1, URL: srv.URL + "/f.bin", State: StateFailed, Req: srv.URL + "/f.bin", Retryable: true,
		Initiator: ini.String(), TopLevel: top.String(), Frame: true})
	if !ok || !j.req.Frame || j.req.TopLevel == nil || j.req.TopLevel.String() != top.String() || j.req.URL == nil {
		t.Fatalf("restored frame download: %+v", j)
	}
	j, ok = m2.fromRecord(record{ID: 2, URL: srv.URL + "/f.bin", State: StateFailed, Req: srv.URL + "/f.bin", Retryable: true,
		Initiator: ini.String(), Frame: true})
	if !ok || j.req.URL != nil {
		t.Fatalf("frame download without its top-level site is retryable: %+v", j)
	}
}
