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

// Holds (netload.CacheStoreHolder) says whether a Save was kept: queued
// or written yes; dropped (queue full, too large), deleted or closed no,
// and a dropped save of a key also drops its older version on disk.
func TestDiskCacheHolds(t *testing.T) {
	c, err := OpenDiskCache(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	k := func(s string) string { return "p\nhttps://x/" + s }
	c.Save(cachedResp("https://x/a", 1, 1000))
	if !c.Holds(k("a")) {
		t.Error("queued save not held")
	}
	c.flush()
	if !c.Holds(k("a")) || c.Holds(k("none")) {
		t.Error("written save not held, or a missing key held")
	}
	// too large (over 1/8 of the budget): dropped, the old version too
	c.Save(cachedResp("https://x/a", 2, 200<<10))
	if c.Holds(k("a")) {
		t.Error("oversized save held")
	}
	if _, ok := c.Load(k("a")); ok {
		t.Error("an older version stands in for a dropped save")
	}
	// queue full
	c.Save(cachedResp("https://x/b", 3, 1000))
	c.flush()
	c.mu.Lock()
	c.queueBytes = maxSaveQueueBytes
	c.mu.Unlock()
	c.Save(cachedResp("https://x/b", 4, 1000))
	c.Save(cachedResp("https://x/c", 5, 1000))
	c.mu.Lock()
	c.queueBytes = 0
	c.mu.Unlock()
	if c.Holds(k("b")) || c.Holds(k("c")) {
		t.Error("save dropped by a full queue held")
	}
	if r, ok := c.Load(k("b")); ok {
		t.Errorf("stale version %d served", r.Body[0])
	}
	c.Save(cachedResp("https://x/d", 6, 1000))
	c.Delete(k("d"))
	if c.Holds(k("d")) {
		t.Error("deleted entry held")
	}
	c.Save(cachedResp("https://x/e", 7, 1000))
	c.close()
	if c.Holds(k("e")) {
		t.Error("closed cache holds entries")
	}
}
