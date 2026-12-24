package profile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := netload.ParseURL(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func open(t *testing.T, dir string) *Profile {
	t.Helper()
	p, err := Open(Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPersistenceRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	site := mustURL(t, "https://example.com/")
	p.Cookies().SetCookies(site, []*http.Cookie{
		{Name: "persist", Value: "1", MaxAge: 3600, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode},
		{Name: "session", Value: "2"},
		{Name: "dom", Value: "3", Domain: "example.com", Path: "/x", Expires: time.Now().Add(time.Hour)},
	})
	p.HSTS().ProcessHeader(site, []string{"max-age=3600; includeSubDomains"})
	ls := p.LocalStorage("https://example.com")
	ls.Set("b", "2")
	ls.Set("a", "1")
	ls.Set("c", "3")
	ls.Remove("c")
	p.History().Add("https://example.com/", "Example", time.Unix(1000, 0))
	p.History().Add("https://example.org/", "", time.Unix(2000, 0))
	p.History().SetTitle("https://example.org/", "Org")
	if _, err := p.Bookmarks().Add("https://example.com/", "Ex"); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	p = open(t, dir)
	defer p.Close()
	var names []string
	for _, c := range p.Cookies().All() {
		names = append(names, c.Name)
		if c.Name == "persist" && (!c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || !c.HostOnly) {
			t.Errorf("attributes lost: %+v", c)
		}
		if c.Name == "dom" && (c.HostOnly || c.Path != "/x" || c.Domain != "example.com") {
			t.Errorf("domain cookie: %+v", c)
		}
	}
	if strings.Join(names, ",") != "persist,dom" {
		t.Errorf("cookies after reopen: %v (session cookies must not persist)", names)
	}
	if h := p.Cookies().CookieHeader(mustURL(t, "https://www.example.com/x/y"), netload.CookieContext{}); h != "dom=3" {
		t.Errorf("cookie header %q", h)
	}
	if !p.HSTS().ShouldUpgrade("sub.example.com") {
		t.Error("HSTS entry lost")
	}
	ls = p.LocalStorage("https://example.com")
	if ls.Len() != 2 {
		t.Fatalf("localStorage len %d", ls.Len())
	}
	if k0, _ := ls.Key(0); k0 != "b" {
		t.Errorf("localStorage order: first key %q", k0)
	}
	if v, ok := ls.Get("a"); !ok || v != "1" {
		t.Errorf("localStorage a=%q", v)
	}
	if p.LocalStorage("https://other.example").Len() != 0 {
		t.Error("origins not separated")
	}
	if p.LocalStorage("null") != nil || p.LocalStorage("") != nil {
		t.Error("opaque origin got storage")
	}
	vs := p.History().Recent(0)
	if len(vs) != 2 || vs[0].URL != "https://example.org/" || vs[0].Title != "Org" || !vs[1].Time.Equal(time.Unix(1000, 0)) {
		t.Errorf("history: %+v", vs)
	}
	bms := p.Bookmarks().List()
	if len(bms) != 1 || bms[0].Title != "Ex" {
		t.Errorf("bookmarks: %+v", bms)
	}
	if bm, err := p.Bookmarks().Add("https://example.net/", "Net"); err != nil || bm.ID <= bms[0].ID {
		t.Errorf("new bookmark id %d after %d: %v", bm.ID, bms[0].ID, err)
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX modes: the profile directory's ACL (user-only under %LOCALAPPDATA%) protects it")
	}
	dir := filepath.Join(t.TempDir(), "a", "prof")
	p := open(t, dir)
	p.Cookies().SetCookies(mustURL(t, "https://example.com/"), []*http.Cookie{{Name: "x", Value: "1", MaxAge: 60}})
	p.HSTS().ProcessHeader(mustURL(t, "https://example.com/"), []string{"max-age=60"})
	p.LocalStorage("https://example.com").Set("k", "v")
	p.History().Add("https://example.com/", "t", time.Time{})
	p.Bookmarks().Add("https://example.com/", "t")
	p.Cache().Store.Save(&netload.CachedResponse{Key: "k", URL: "u", Status: 200, Body: []byte("x")})
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	n := 0
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if info.IsDir() && mode != 0o700 || !info.IsDir() && mode != 0o600 {
			t.Errorf("%s: mode %o", path, mode)
		}
		n++
		return nil
	})
	if n < 9 {
		t.Errorf("only %d paths in profile", n)
	}
}

func TestLocking(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	if _, err := Open(Options{Dir: dir}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second instance: %v", err)
	}
	p.Close()
	p2, err := Open(Options{Dir: dir})
	if err != nil {
		t.Fatalf("after close: %v", err)
	}
	p2.Close()
}

func TestInMemoryWritesNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	p := OpenInMemory()
	if !p.InMemory() || p.Dir() != "" || p.DiskCache() != nil {
		t.Fatal("not in memory")
	}
	l := p.NewLoader()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "p", Value: "1", MaxAge: 3600})
		w.Header().Set("Cache-Control", "max-age=60")
		w.Write([]byte("hi"))
	}))
	defer srv.Close()
	resp, err := l.Fetch(context.Background(), netload.Request{URL: mustURL(t, srv.URL+"/"), Dest: netload.DestDocument})
	if err != nil || string(resp.Body) != "hi" {
		t.Fatal(err)
	}
	if p.Cookies().Len() != 1 || p.Cache().Len() != 1 {
		t.Errorf("state not kept in memory: %d cookies, %d cached", p.Cookies().Len(), p.Cache().Len())
	}
	p.LocalStorage("https://a.example").Set("k", "v")
	p.History().Add("https://a.example/", "A", time.Time{})
	p.Bookmarks().Add("https://a.example/", "A")
	p.HSTS().ProcessHeader(mustURL(t, "https://a.example/"), []string{"max-age=60"})
	if v, _ := p.LocalStorage("https://a.example").Get("k"); v != "v" || p.History().Len() != 1 || len(p.Bookmarks().List()) != 1 {
		t.Error("in-memory state broken")
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	p.Close()
	ents, _ := os.ReadDir(home)
	if len(ents) != 0 {
		t.Errorf("in-memory profile wrote %d entries to $HOME", len(ents))
	}
}

func TestCorruptionTolerance(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	p.Cookies().SetCookies(mustURL(t, "https://example.com/"), []*http.Cookie{{Name: "x", Value: "1", MaxAge: 3600}})
	p.HSTS().ProcessHeader(mustURL(t, "https://example.com/"), []string{"max-age=3600"})
	p.LocalStorage("https://example.com").Set("k", "v")
	p.Bookmarks().Add("https://example.com/", "t")
	for i := 0; i < 3; i++ {
		p.History().Add(fmt.Sprintf("https://example.com/%d", i), "t", time.Time{})
	}
	p.Close()

	truncate := func(name string, keep int) {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if keep < 0 {
			keep = len(b) + keep
		}
		if err := os.WriteFile(path, b[:keep], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	truncate("cookies.json", 20)
	truncate("bookmarks.json", -3)
	os.WriteFile(filepath.Join(dir, "hsts.json"), []byte("\x00\xff garbage"), 0o600)
	os.WriteFile(filepath.Join(dir, "localstorage", storageFileName("https://example.com")), []byte(`{"version":1,"origin":"https://evil.example","items":[{"k":"k","v":"evil"}]}`), 0o600)
	truncate("history.jsonl", -5) // cut the last record short

	p = open(t, dir)
	if p.Cookies().Len() != 0 || len(p.Bookmarks().List()) != 0 || p.HSTS().ShouldUpgrade("example.com") {
		t.Error("corrupt files not ignored")
	}
	if _, ok := p.LocalStorage("https://example.com").Get("k"); ok {
		t.Error("storage file for another origin accepted")
	}
	if n := p.History().Len(); n != 2 {
		t.Errorf("history after truncation: %d visits, want 2", n)
	}
	p.History().Add("https://example.com/new", "n", time.Time{})
	p.Close()
	p = open(t, dir)
	defer p.Close()
	vs := p.History().Recent(0)
	if len(vs) != 3 || vs[0].URL != "https://example.com/new" {
		t.Errorf("append after truncated record: %+v", vs)
	}
	// Overlong and garbage journal lines are skipped.
	hp := filepath.Join(dir, "history2.jsonl")
	os.WriteFile(hp, []byte(`{"op":"v","u":"a","ts":1}`+"\n"+strings.Repeat("x", 100<<10)+"\n{bad\n"+`{"op":"v","u":"b","ts":2}`+"\n"), 0o600)
	h, err := openHistory(hp)
	if err != nil || h.Len() != 2 {
		t.Errorf("journal with junk: %v %d", err, h.Len())
	}
	h.close()
}

func TestHistoryOps(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	h := p.History()
	h.Add("https://go.dev/doc", "Documentation - Go", time.Unix(1, 0))
	h.Add("https://example.com/", "Example Domain", time.Unix(2, 0))
	h.Add("https://go.dev/doc", "Documentation - Go", time.Unix(3, 0))
	h.Add(strings.Repeat("x", 9000), "too long", time.Time{})
	h.Add("https://long.title/", strings.Repeat("é", 2000), time.Unix(4, 0))
	if r := h.Search("GO", 0); len(r) != 1 || r[0].Time != time.Unix(3, 0) {
		t.Errorf("search dedup: %+v", r)
	}
	if r := h.Search("domain", 0); len(r) != 1 || r[0].URL != "https://example.com/" {
		t.Errorf("title search: %+v", r)
	}
	if r := h.Recent(2); len(r) != 2 || r[0].URL != "https://long.title/" || len(r[0].Title) > maxHistoryTitle {
		t.Errorf("recent: %d", len(r))
	}
	h.Delete("https://go.dev/doc")
	if h.Len() != 2 {
		t.Errorf("after delete: %d", h.Len())
	}
	p.Close()
	p = open(t, dir)
	if p.History().Len() != 2 {
		t.Errorf("delete not persisted: %d", p.History().Len())
	}
	p.History().Clear()
	p.Close()
	p = open(t, dir)
	defer p.Close()
	if p.History().Len() != 0 {
		t.Error("clear not persisted")
	}
	// Compaction keeps the journal bounded.
	for i := 0; i < 3000; i++ {
		p.History().Add("https://a.example/", "a", time.Time{})
		p.History().Delete("https://a.example/")
	}
	if p.History().lines > 2000 {
		t.Errorf("journal not compacted: %d lines", p.History().lines)
	}
}

func TestStorageQuota(t *testing.T) {
	p := OpenInMemory()
	s := p.LocalStorage("https://q.example")
	big := strings.Repeat("v", StorageQuotaUnits/2) // with the keys: past the 5 Mi code unit quota
	if err := s.Set("a", big); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", big); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("over quota: %v", err)
	}
	if err := s.Set("a", "small"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", big); err != nil {
		t.Fatalf("after shrinking: %v", err)
	}
	s.Clear()
	if s.Len() != 0 {
		t.Error("clear")
	}
	if p.LocalStorage("https://q.example") != s {
		t.Error("areas not shared per origin")
	}
}

// End to end with netload: the disk cache serves responses across
// restarts, keeps partitions apart, honors no-store, strips Set-Cookie
// and never persists Vary: Cookie responses.
func TestDiskCacheWithLoader(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/cached":
			w.Header().Set("Cache-Control", "max-age=3600")
			http.SetCookie(w, &http.Cookie{Name: "sess", Value: "SECRET-SESSION"})
		case "/nostore":
			w.Header().Set("Cache-Control", "no-store")
		case "/varycookie":
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Header().Set("Vary", "Cookie")
		}
		fmt.Fprintf(w, "body %s", r.URL.Path)
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := open(t, dir)
	l := p.NewLoader()
	l.AllowPrivateNetwork = true // public-looking top-level document, loopback server
	top := mustURL(t, "https://top.example/")
	fetch := func(l *netload.Loader, path string, top *url.URL) *netload.Response {
		t.Helper()
		resp, err := l.Fetch(context.Background(), netload.Request{URL: mustURL(t, srv.URL+path), Dest: netload.DestImage, Initiator: top, TopLevel: top})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for _, path := range []string{"/cached", "/nostore", "/varycookie"} {
		fetch(l, path, top)
	}
	p.DiskCache().flush() // saves are written in the background
	if n := p.DiskCache().Len(); n != 1 {
		t.Errorf("disk cache holds %d entries, want 1 (no-store and Vary: Cookie excluded)", n)
	}
	files, _ := os.ReadDir(filepath.Join(dir, "cache"))
	for _, f := range files {
		b, _ := os.ReadFile(filepath.Join(dir, "cache", f.Name()))
		if bytes.Contains(b, []byte("SECRET-SESSION")) {
			t.Error("Set-Cookie written to the disk cache")
		}
		if !bytes.Contains(b, []byte("https://top.example")) {
			t.Error("partition key not stored")
		}
	}
	p.Close()

	p = open(t, dir)
	defer p.Close()
	l = p.NewLoader()
	l.AllowPrivateNetwork = true
	before := hits.Load()
	if resp := fetch(l, "/cached", top); !resp.FromCache || string(resp.Body) != "body /cached" {
		t.Errorf("not served from disk after restart: fromCache=%v", resp.FromCache)
	}
	if hits.Load() != before {
		t.Error("network hit for a fresh disk-cached response")
	}
	// Another top-level site is another partition.
	if resp := fetch(l, "/cached", mustURL(t, "https://other.example/")); resp.FromCache {
		t.Error("disk cache entry served across partitions")
	}
	// Invalidate and Clear reach the disk.
	p.Cache().Invalidate(mustURL(t, srv.URL+"/cached"))
	if p.DiskCache().Len() != 0 {
		t.Errorf("invalidate left %d disk entries", p.DiskCache().Len())
	}
}

func TestDiskCacheBudgetAndCorruption(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenDiskCache(dir, 80<<10) // entries up to 10 KiB
	if err != nil {
		t.Fatal(err)
	}
	save := func(i int, n int) {
		c.Save(&netload.CachedResponse{Key: fmt.Sprintf("p\nhttps://x/%d", i), URL: fmt.Sprintf("https://x/%d", i),
			Status: 200, Header: http.Header{"Content-Type": {"text/plain"}}, Body: bytes.Repeat([]byte{byte(i)}, n)})
		c.flush() // saves are written in the background
	}
	for i := 0; i < 20; i++ {
		save(i, 8<<10)
		if i == 2 {
			c.Load("p\nhttps://x/0") // keep 0 recently used
		}
		time.Sleep(2 * time.Millisecond) // distinct mtimes
	}
	if c.Size() > 80<<10 {
		t.Errorf("over budget: %d", c.Size())
	}
	if _, ok := c.Load("p\nhttps://x/1"); ok {
		t.Error("LRU entry not evicted")
	}
	if r, ok := c.Load("p\nhttps://x/19"); !ok || len(r.Body) != 8<<10 || r.Body[0] != 19 || r.Header.Get("Content-Type") != "text/plain" {
		t.Error("newest entry missing")
	}
	save(99, 20<<10) // over 1/8 of the budget
	if _, ok := c.Load("p\nhttps://x/99"); ok {
		t.Error("oversized entry stored")
	}
	// Corrupt one file, truncate another, leave a temp file behind.
	name19 := diskFileName("p\nhttps://x/19")
	name18 := diskFileName("p\nhttps://x/18")
	b, _ := os.ReadFile(filepath.Join(dir, name19))
	b[len(b)-1] ^= 0xff
	os.WriteFile(filepath.Join(dir, name19), b, 0o600)
	b, _ = os.ReadFile(filepath.Join(dir, name18))
	os.WriteFile(filepath.Join(dir, name18), b[:len(b)/2], 0o600)
	os.WriteFile(filepath.Join(dir, ".x.tmp-1234"), []byte("junk"), 0o600)
	os.WriteFile(filepath.Join(dir, strings.Repeat("a", 64)), []byte("junk"), 0o600)
	n := c.Len()
	c2, err := OpenDiskCache(dir, 80<<10)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Len() != n-1 {
		t.Errorf("reopen: %d entries, want %d (truncated file dropped)", c2.Len(), n-1)
	}
	if _, ok := c2.Load("p\nhttps://x/19"); ok {
		t.Error("corrupt body served")
	}
	if _, ok := c2.Load("p\nhttps://x/17"); !ok {
		t.Error("intact entry lost")
	}
	if _, err := os.Stat(filepath.Join(dir, ".x.tmp-1234")); err == nil {
		t.Error("temp file not cleaned")
	}
	c2.Clear()
	if c2.Len() != 0 || c2.Size() != 0 {
		t.Error("clear")
	}
}

func TestDefaultDir(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LOCALAPPDATA", `C:\u\AppData\Local`)
		if d, _ := DefaultDir(); d != `C:\u\AppData\Local\Ombrine\User Data` {
			t.Errorf("default dir %q", d)
		}
		return
	case "darwin": // XDG_DATA_HOME does not apply
		t.Setenv("HOME", "/Users/u")
		for _, x := range []string{"", "/data"} {
			t.Setenv("XDG_DATA_HOME", x)
			if d, _ := DefaultDir(); d != "/Users/u/Library/Application Support/Ombrine/profile" {
				t.Errorf("XDG_DATA_HOME=%q: default dir %q", x, d)
			}
		}
		return
	}
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "/home/u")
	if d, _ := DefaultDir(); d != "/home/u/.local/share/ombrine/profile" {
		t.Errorf("default dir %q", d)
	}
	t.Setenv("XDG_DATA_HOME", "/data")
	if d, _ := DefaultDir(); d != "/data/ombrine/profile" {
		t.Errorf("XDG dir %q", d)
	}
}

func TestCookieExpiryOnLoad(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "cookies.json"), []byte(fmt.Sprintf(`{"version":1,"cookies":[
		{"name":"old","value":"1","domain":"example.com","path":"/","hostOnly":true,"expires":%q},
		{"name":"new","value":"2","domain":"example.com","path":"/","hostOnly":true,"expires":%q},
		{"name":"bad","value":"3","domain":"com","path":"/","expires":%q},
		{"name":"evil;x","value":"3","domain":"example.com","path":"/","expires":%q}]}`,
		time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339),
		time.Now().Add(time.Hour).Format(time.RFC3339), time.Now().Add(time.Hour).Format(time.RFC3339))), 0o600)
	p := open(t, dir)
	defer p.Close()
	cs := p.Cookies().All()
	if len(cs) != 1 || cs[0].Name != "new" {
		t.Errorf("loaded cookies: %+v", cs)
	}
}

func TestDebouncedSaveAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	defer p.Close()
	p.Cookies().SetCookies(mustURL(t, "https://example.com/"), []*http.Cookie{{Name: "x", Value: "1", MaxAge: 60}})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "cookies.json")); err == nil && bytes.Contains(b, []byte(`"x"`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("debounced cookie save never happened")
		}
		time.Sleep(5 * time.Millisecond)
	}
	done := make(chan struct{})
	for g := 0; g < 8; g++ {
		go func(g int) {
			defer func() { done <- struct{}{} }()
			s := p.LocalStorage(fmt.Sprintf("https://o%d.example", g%3))
			for i := 0; i < 200; i++ {
				s.Set(fmt.Sprint(i), "v")
				p.Cookies().SetCookies(mustURL(t, "https://example.com/"), []*http.Cookie{{Name: fmt.Sprint("c", g), Value: fmt.Sprint(i), MaxAge: 60}})
				p.History().Add(fmt.Sprintf("https://h.example/%d/%d", g, i), "t", time.Time{})
				if i%50 == 0 {
					p.Flush()
				}
			}
		}(g)
	}
	for g := 0; g < 8; g++ {
		<-done
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if p.History().Len() != 1600 {
		t.Errorf("history %d", p.History().Len())
	}
}
