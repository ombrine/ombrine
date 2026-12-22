package netload

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Cached bodies obey the request's body limit like network bodies:
// fresh hits, force-cache, only-if-cached and 304 revalidations.
func TestCacheHitsRespectBodyLimit(t *testing.T) {
	body := strings.Repeat("x", 4096)
	var revalidated atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fresh":
			w.Header().Set("Cache-Control", "max-age=3600")
		case "/etag":
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"v1"`)
			if r.Header.Get("If-None-Match") == `"v1"` {
				revalidated.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	l := NewLoader()
	small := func(mode CacheMode) func(*Request) {
		return func(r *Request) { r.MaxBodySize = 64; r.Cache = mode }
	}
	// Uncached: too large.
	if _, err := get(t, l, srv.URL+"/fresh", small(CacheNoStore)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("uncached: err = %v", err)
	}
	for _, p := range []string{"/fresh", "/etag"} {
		if resp, err := get(t, l, srv.URL+p); err != nil || len(resp.Body) != 4096 {
			t.Fatalf("populate %s: %v", p, err)
		}
	}
	cases := []struct {
		name string
		path string
		mode CacheMode
	}{
		{"fresh hit", "/fresh", CacheDefault},
		{"force-cache", "/fresh", CacheForceCache},
		{"only-if-cached", "/fresh", CacheOnlyIfCached},
		{"304 revalidated", "/etag", CacheDefault},
	}
	for _, c := range cases {
		if _, err := get(t, l, srv.URL+c.path, small(c.mode)); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: err = %v, want ErrTooLarge", c.name, err)
		}
		// control: a sufficient limit is served from the cache
		resp, err := get(t, l, srv.URL+c.path, func(r *Request) { r.MaxBodySize = 8192; r.Cache = c.mode })
		if err != nil || !resp.FromCache || len(resp.Body) != 4096 {
			t.Errorf("%s with a sufficient limit: %v", c.name, err)
		}
	}
	if revalidated.Load() == 0 {
		t.Error("the 304 path was not exercised")
	}
}

// Directory listings obey the body limit while they are generated.
func TestDirectoryListingLimit(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "one.txt"), []byte("1"), 0o600)
	os.Mkdir(filepath.Join(dir, "sub"), 0o700)
	l := &Loader{}
	u := FilePathToURL(dir) + "/"
	if _, err := get(t, l, u, func(r *Request) { r.MaxBodySize = 64 }); !errors.Is(err, ErrTooLarge) {
		t.Errorf("listing over the limit: err = %v", err)
	}
	resp, err := get(t, l, u)
	if err != nil {
		t.Fatal(err)
	}
	s := string(resp.Body)
	if !strings.Contains(s, `href="one.txt"`) || !strings.Contains(s, `href="sub/"`) {
		t.Errorf("listing: %s", s)
	}
	// A large directory stops at maxDirEntries and at the limit.
	big := t.TempDir()
	for i := 0; i < 300; i++ {
		os.WriteFile(filepath.Join(big, "file-with-a-long-name-"+strings.Repeat("n", 40)+itoa3(i)), nil, 0o600)
	}
	if _, err := get(t, l, FilePathToURL(big)+"/", func(r *Request) { r.MaxBodySize = 4096 }); !errors.Is(err, ErrTooLarge) {
		t.Errorf("large listing: err = %v", err)
	}
	if resp, err := get(t, l, FilePathToURL(big)+"/"); err != nil || strings.Count(string(resp.Body), "<li>") != 301 {
		t.Errorf("large listing without limit: %v", err)
	}
}

func itoa3(i int) string {
	return string([]byte{byte('0' + i/100%10), byte('0' + i/10%10), byte('0' + i%10)})
}
