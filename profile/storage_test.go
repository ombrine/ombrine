package profile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fpKey(origin string) StorageKey { return StorageKey{TopSite: SiteOf(origin), Origin: origin} }

// TestStorageSwapTakeClear: Swap, Take and ClearAll return what the
// storage event reports, and the area keeps insertion order.
func TestStorageSwapTakeClear(t *testing.T) {
	s := NewMemoryStorage("https://a.example")
	if old, had, err := s.Swap("k", "1"); err != nil || had || old != "" {
		t.Fatalf("first Swap = %q %v %v", old, had, err)
	}
	s.Set("b", "x")
	s.Set("a", "y")
	if old, had, _ := s.Swap("k", "2"); !had || old != "1" {
		t.Errorf("second Swap = %q %v", old, had)
	}
	var keys []string
	for i := 0; i < s.Len(); i++ {
		k, _ := s.Key(i)
		keys = append(keys, k)
	}
	if strings.Join(keys, ",") != "k,b,a" {
		t.Errorf("order %v", keys)
	}
	if old, ok := s.Take("b"); !ok || old != "x" {
		t.Errorf("Take = %q %v", old, ok)
	}
	if _, ok := s.Take("b"); ok {
		t.Error("Take of a missing key")
	}
	if !s.ClearAll() || s.ClearAll() || s.Len() != 0 {
		t.Error("ClearAll")
	}
}

// TestStorageQuotaUnits: the 5 Mi code unit quota counts UTF-16 units
// (keys and values; astral characters count two, as in Chromium).
func TestStorageQuotaUnits(t *testing.T) {
	s := NewMemoryStorage("https://a.example")
	if err := s.Set("k", strings.Repeat("x", StorageQuotaUnits-1)); err != nil {
		t.Fatalf("exactly the quota: %v", err)
	}
	if err := s.Set("j", "x"); !errors.Is(err, ErrQuotaExceeded) {
		t.Errorf("one past the quota: %v", err)
	}
	s.Clear()
	if err := s.Set("k", strings.Repeat("é", StorageQuotaUnits-1)); err != nil {
		t.Errorf("two-byte characters count one unit: %v", err)
	}
	s.Clear()
	if err := s.Set("k", strings.Repeat("😀", StorageQuotaUnits/2)); !errors.Is(err, ErrQuotaExceeded) {
		t.Errorf("astral characters count two units: %v", err)
	}
	if err := s.Set("k", strings.Repeat("😀", StorageQuotaUnits/2-1)); err != nil {
		t.Errorf("astral characters within the quota: %v", err)
	}
	if units16("a\xed\xa0\x80😀é") != 5 { // a, a lone surrogate (WTF-8), a pair, é
		t.Errorf("units16 = %d", units16("a\xed\xa0\x80😀é"))
	}
}

// TestStorageSubscribe: Publish reaches every other subscriber, never
// the publisher, and nobody after Cancel.
func TestStorageSubscribe(t *testing.T) {
	s := NewMemoryStorage("https://a.example")
	var got []string
	a := s.Subscribe(func(c StorageChange) { got = append(got, "a:"+c.Key) })
	b := s.Subscribe(func(c StorageChange) { got = append(got, "b:"+c.Key) })
	c := s.Subscribe(func(c StorageChange) { got = append(got, "c:"+c.Key) })
	a.Publish(StorageChange{Key: "1"})
	b.Cancel()
	b.Cancel()
	c.Publish(StorageChange{Key: "2"})
	if strings.Join(got, ",") != "b:1,c:1,a:2" {
		t.Errorf("deliveries %v", got)
	}
	if !s.inUse() {
		t.Error("not in use with subscribers")
	}
	a.Cancel()
	c.Cancel()
	if s.inUse() {
		t.Error("in use without subscribers")
	}
}

// fill stores n bytes (key "k" + value) in origin's first-party area.
func fill(t *testing.T, p *Profile, origin string, n int) *Storage {
	t.Helper()
	s := p.LocalStorageFor(fpKey(origin))
	if err := s.Set("k", strings.Repeat("v", n-1)); err != nil {
		t.Fatalf("fill %s: %v", origin, err)
	}
	return s
}

// TestLocalStorageEvictionLRU: past the profile's localStorage cap, a
// write evicts the least recently used origins' areas (not the writer's,
// not one an open document uses); when even that cannot make room the
// write fails with ErrQuotaExceeded and changes nothing.
func TestLocalStorageEvictionLRU(t *testing.T) {
	p := open(t, t.TempDir())
	defer p.Close()
	p.storage.limit = 4000
	a := fill(t, p, "https://a.example", 1000)
	time.Sleep(2 * time.Millisecond)
	b := fill(t, p, "https://b.example", 1000)
	time.Sleep(2 * time.Millisecond)
	c := fill(t, p, "https://c.example", 1000)
	time.Sleep(2 * time.Millisecond)
	p.LocalStorageFor(fpKey("https://a.example")) // a is used again: b is now the oldest
	time.Sleep(2 * time.Millisecond)
	d := fill(t, p, "https://d.example", 1500)
	if b.Len() != 0 || a.Len() != 1 || c.Len() != 1 || d.Len() != 1 {
		t.Fatalf("after d: a=%d b=%d c=%d d=%d, want b evicted", a.Len(), b.Len(), c.Len(), d.Len())
	}
	// the writer's own origin is never evicted, even in another partition
	third := p.LocalStorageFor(StorageKey{TopSite: "https://x.example", Origin: "https://d.example"})
	if err := third.Set("k", strings.Repeat("v", 900)); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 0 || a.Len() != 1 || d.Len() != 1 {
		t.Fatalf("after d's third-party area: a=%d c=%d d=%d, want c evicted", a.Len(), c.Len(), d.Len())
	}
	// an area an open document uses is kept
	sub := a.Subscribe(func(StorageChange) {})
	if err := d.Set("k2", strings.Repeat("v", 1500)); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("nothing evictable: %v", err)
	}
	if a.Len() != 1 || d.Len() != 1 {
		t.Errorf("a failed write changed something: a=%d d=%d", a.Len(), d.Len())
	}
	sub.Cancel()
	if err := d.Set("k2", strings.Repeat("v", 1500)); err != nil {
		t.Fatalf("a no longer in use: %v", err)
	}
	if a.Len() != 0 {
		t.Error("a not evicted")
	}
	// shrinking and same-size writes never need room
	if err := d.Set("k2", "small"); err != nil {
		t.Error(err)
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"https://a.example", "https://b.example", "https://c.example"} {
		if _, err := os.Stat(filepath.Join(p.Dir(), "localstorage", storageFileName(o))); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("file of evicted %s: %v", o, err)
		}
	}
}

// TestLocalStorageEvictionAfterRestart: areas stored in an earlier run
// count against the cap without being loaded, and are evicted by their
// last use (file time; opening an area refreshes it).
func TestLocalStorageEvictionAfterRestart(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	for _, o := range []string{"https://a.example", "https://b.example", "https://c.example"} {
		fill(t, p, o, 1000)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	sdir := filepath.Join(dir, "localstorage")
	old := time.Now().Add(-time.Hour)
	for i, o := range []string{"https://b.example", "https://a.example", "https://c.example"} {
		ts := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(filepath.Join(sdir, storageFileName(o)), ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	p = open(t, dir)
	defer p.Close()
	p.storage.limit = 3500                        // the three files are a bit larger than their 1000 bytes
	p.LocalStorageFor(fpKey("https://b.example")) // opened now: no longer the oldest
	fill(t, p, "https://d.example", 1000)
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	_, errA := os.Stat(filepath.Join(sdir, storageFileName("https://a.example")))
	_, errB := os.Stat(filepath.Join(sdir, storageFileName("https://b.example")))
	_, errC := os.Stat(filepath.Join(sdir, storageFileName("https://c.example")))
	if !errors.Is(errA, os.ErrNotExist) || errB != nil || errC != nil {
		t.Errorf("files after eviction: a=%v b=%v c=%v, want only a evicted", errA, errB, errC)
	}
	if p.LocalStorageFor(fpKey("https://b.example")).Len() != 1 {
		t.Error("b lost")
	}
}

// TestLocalStorageCapPrivate: an in-memory profile has its own cap
// (MemoryLocalStorageTotal) and evicts the same way.
func TestLocalStorageCapPrivate(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	if p.storage.limit != MemoryLocalStorageTotal {
		t.Fatalf("limit %d", p.storage.limit)
	}
	p.storage.limit = 2500
	a := fill(t, p, "https://a.example", 1000)
	time.Sleep(2 * time.Millisecond)
	fill(t, p, "https://b.example", 1000)
	fill(t, p, "https://c.example", 1000)
	if a.Len() != 0 {
		t.Error("a not evicted")
	}
	if err := p.LocalStorageFor(fpKey("https://c.example")).Set("big", strings.Repeat("v", 3000)); !errors.Is(err, ErrQuotaExceeded) {
		t.Errorf("larger than the cap: %v", err)
	}
	if p.LocalStorageFor(fpKey("https://b.example")).Len() != 1 {
		t.Error("a write that cannot fit evicted b anyway")
	}
}

// TestLocalStorageAccountingClear: clearing site data and removals give
// the space back.
func TestLocalStorageAccountingClear(t *testing.T) {
	p := open(t, t.TempDir())
	defer p.Close()
	p.storage.limit = 2500
	a := fill(t, p, "https://a.example", 1000)
	sub := a.Subscribe(func(StorageChange) {}) // keep it from eviction
	defer sub.Cancel()
	b := fill(t, p, "https://b.example", 1000)
	bs := b.Subscribe(func(StorageChange) {})
	defer bs.Cancel()
	if err := p.LocalStorageFor(fpKey("https://c.example")).Set("k", strings.Repeat("v", 1000)); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("over the cap: %v", err)
	}
	p.ClearSiteData("https://a.example")
	b.Remove("k")
	fill(t, p, "https://c.example", 2400)
	p.storage.mu.Lock()
	total := p.storage.total
	p.storage.mu.Unlock()
	if total != 2400 {
		t.Errorf("total %d, want 2400", total)
	}
}
