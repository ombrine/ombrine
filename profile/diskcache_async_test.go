package profile

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"

	"browser/netload"
)

func cachedResp(key string, b byte, n int) *netload.CachedResponse {
	return &netload.CachedResponse{Key: "p\n" + key, URL: key, Status: 200,
		Header: http.Header{"Content-Type": {"text/plain"}}, Body: bytes.Repeat([]byte{b}, n)}
}

// Saves are written by a background goroutine: entries are visible to
// Load at once, deletes cancel queued writes, a later save of a key wins,
// and close writes what is queued.
func TestDiskCacheAsyncSaves(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenDiskCache(dir, 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	c.Save(cachedResp("https://x/a", 1, 1000))
	if r, ok := c.Load("p\nhttps://x/a"); !ok || r.Body[0] != 1 {
		t.Fatal("entry not visible right after Save")
	}
	c.Save(cachedResp("https://x/a", 2, 1000)) // supersedes
	c.Save(cachedResp("https://x/b", 3, 1000))
	c.Delete("p\nhttps://x/b")
	c.Save(cachedResp("https://x/c", 4, 1000))
	c.DeleteURL("https://x/c")
	c.flush()
	if r, ok := c.Load("p\nhttps://x/a"); !ok || r.Body[0] != 2 {
		t.Error("later save of a key lost")
	}
	for _, k := range []string{"https://x/b", "https://x/c"} {
		if _, ok := c.Load("p\n" + k); ok {
			t.Errorf("%s: deleted entry served", k)
		}
		if _, err := os.Stat(dir + "/" + diskFileName("p\n"+k)); err == nil {
			t.Errorf("%s: deleted entry written", k)
		}
	}
	if c.Len() != 1 {
		t.Errorf("%d entries, want 1", c.Len())
	}
	c.Save(cachedResp("https://x/d", 5, 1000))
	c.close()
	c2, err := OpenDiskCache(dir, 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := c2.Load("p\nhttps://x/d"); !ok || r.Body[0] != 5 {
		t.Error("queued save not written by close")
	}
	c2.Save(cachedResp("https://x/e", 6, 10))
	c2.Clear()
	c2.flush()
	if c2.Len() != 0 {
		t.Errorf("clear: %d entries", c2.Len())
	}
}

// Many concurrent saves (a page's subresources arriving together) must
// not serialize on the disk: Save returns without waiting for the write.
// The flush is timed too: ns/op is 30 saves until all are on disk.
func BenchmarkDiskCacheParallelSaves(b *testing.B) {
	dir := b.TempDir()
	c, err := OpenDiskCache(dir, 256<<20)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var wg sync.WaitGroup
		for j := 0; j < 30; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				c.Save(cachedResp(fmt.Sprintf("https://x/%d/%d", i%16, j), byte(j), 24<<10))
			}(j)
		}
		wg.Wait()
		c.flush()
	}
}
