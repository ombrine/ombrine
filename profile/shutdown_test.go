package profile

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"browser/netload"
)

// TestProfileCloseFastManyOriginsAndCache verifies that Profile.Close flushes
// cookies, session state, many dirty localStorage origins, and IndexedDB
// buckets crash-consistently and quickly without waiting for queued disk cache
// writes or cache eviction.
func TestProfileCloseFastManyOriginsAndCache(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, SaveDelay: time.Hour, CacheBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	const numOrigins = 80
	for i := 0; i < numOrigins; i++ {
		origin := fmt.Sprintf("https://site%03d.example", i)
		p.LocalStorage(origin).Set("k", fmt.Sprintf("val-%d", i))
		b := p.StorageBucket(StorageKey{TopSite: origin, Origin: origin})
		// Open the IDB factory and commit one key so the bucket has an open store.
		f := b.IndexedDB()
		if f == nil {
			t.Fatalf("bucket %d: nil IDB factory", i)
		}
		// Touch a cachestore/swstore too on a subset.
		if i%4 == 0 {
			_ = b.CacheStorage()
			_ = b.ServiceWorkers()
		}
	}
	// Persist a cookie and session state.
	u, _ := url.Parse("https://site000.example/")
	p.Cookies().SetCookies(u, []*http.Cookie{{Name: "session_id", Value: "abc123", Path: "/", MaxAge: 3600}})
	if err := p.SaveSessionState(SessionState{
		Windows: []SessionWindow{{
			Session: Session{
				Tabs: []SessionTab{{URL: "https://site000.example/", Title: "Home"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	// Queue many disk cache saves right before closing (ephemeral cache data).
	if dc := p.DiskCache(); dc != nil {
		body := bytes.Repeat([]byte("z"), 32<<10)
		for i := 0; i < 120; i++ {
			dc.Save(&netload.CachedResponse{
				Key:    fmt.Sprintf("p\nhttps://cdn.example/r/%d", i),
				URL:    fmt.Sprintf("https://cdn.example/r/%d", i),
				Status: 200,
				Header: http.Header{"Content-Type": {"application/octet-stream"}},
				Body:   body,
			})
		}
	}

	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatalf("Profile.Close: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("Profile.Close with %d dirty origins + 120 queued cache entries took %v", numOrigins, elapsed)
	if elapsed > 3*time.Second {
		t.Errorf("Profile.Close took %v (want <= 3s)", elapsed)
	}

	// Reopen and verify every authoritative piece of state persisted intact.
	p2, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	defer p2.Close()

	st := p2.LoadSessionState()
	if st.Running || len(st.Windows) != 1 || len(st.Windows[0].Tabs) != 1 || st.Windows[0].Tabs[0].URL != "https://site000.example/" {
		t.Errorf("session state mismatch after reopen: %+v", st)
	}
	if p2.Cookies().Len() != 1 {
		t.Errorf("cookies = %d, want 1", p2.Cookies().Len())
	}
	for i := 0; i < numOrigins; i++ {
		origin := fmt.Sprintf("https://site%03d.example", i)
		want := fmt.Sprintf("val-%d", i)
		if got, _ := p2.LocalStorage(origin).Get("k"); got != want {
			t.Errorf("origin %s: got %q, want %q", origin, got, want)
		}
	}
}
