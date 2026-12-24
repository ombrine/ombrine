package profile

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/netload"
)

// Corrupt profile files must never crash the browser.

// diskEntryBytes builds a cache entry file with the given metadata JSON
// and body.
func diskEntryBytes(meta string, body []byte) []byte {
	var b bytes.Buffer
	b.WriteString(diskCacheMagic)
	var l [4]byte
	binary.LittleEndian.PutUint32(l[:], uint32(len(meta)))
	b.Write(l[:])
	b.WriteString(meta)
	b.Write(body)
	return b.Bytes()
}

func validDiskEntry() []byte {
	body := []byte("<p>hello</p>")
	meta := `{"key":"https://a.example https://a.example\nhttps://a.example/x","partition":"https://a.example https://a.example","url":"https://a.example/x","status":200,` +
		`"header":{"Content-Type":["text/html"],"Cache-Control":["max-age=60"]},"reqTime":"2026-01-01T00:00:00Z","respTime":"2026-01-01T00:00:01Z",` +
		`"vary":{"Accept-Language":"en"},"bodyLen":12,"bodyCRC":` + strconv.FormatUint(uint64(crc32.ChecksumIEEE(body)), 10) + `}`
	return diskEntryBytes(meta, body)
}

func FuzzDiskHeader(f *testing.F) {
	f.Add([]byte("BGCACHE1\x10\x00\x00\x00{\"key\":\"k\"}"))
	f.Add([]byte("BGCACHE1\xff\xff\xff\xff"))
	f.Add(validDiskEntry())
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			m, off, ok := parseDiskHeader(bytes.NewReader(b), int64(len(b)))
			if ok {
				if m == nil || m.Key == "" || m.BodyLen < 0 || off+m.BodyLen != int64(len(b)) || off > int64(len(b)) {
					t.Fatalf("inconsistent header: off %d len %d meta %+v", off, len(b), m)
				}
			}
			// A lying file size must not be trusted either.
			parseDiskHeader(bytes.NewReader(b), int64(len(b))*4+1)
		}, b)
	})
}

func FuzzJournal(f *testing.F) {
	f.Add([]byte(`{"op":"v","u":"a","ts":1}` + "\n" + `{"op":"t","u":"a","t":"x"}` + "\n{bad\n"))
	f.Add([]byte(`{"op":"d","u":"a"}` + "\n" + `{"op":"c"}`))
	f.Add([]byte(`{"op":"v","u":"https://x/","t":"` + strings.Repeat("\u00e9", 600) + `","ts":-9223372036854775808}` + "\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			h := &History{}
			r := bufio.NewReaderSize(bytes.NewReader(b), 16)
			for {
				line, err := readLine(r, 1024)
				if len(line) > 1024 {
					t.Fatalf("readLine returned %d bytes > limit", len(line))
				}
				h.apply(bytes.TrimSpace(line))
				if err != nil {
					break
				}
			}
			if h.Len() > MaxHistoryVisits {
				t.Fatalf("%d visits", h.Len())
			}
			for _, v := range h.Visits() {
				if v.URL == "" || len(v.URL) > maxHistoryURL || len(v.Title) > maxHistoryTitle {
					t.Fatalf("bad visit %q (%d) title %d", v.URL, len(v.URL), len(v.Title))
				}
			}
			h.Search("a", 10)
			h.Recent(0)
		}, b)
	})
}

// FuzzHistoryFile loads a history journal file (with crash recovery and
// compaction) and appends to it.
func FuzzHistoryFile(f *testing.F) {
	f.Add([]byte(`{"op":"v","u":"https://a/","t":"A","ts":1700000000000}` + "\n" + `{"op":"t","u":"https://a/","t":"B"}` + "\n" + `{"op":"v","u":"https://b/"`))
	f.Add([]byte("\n\n{}\n" + `{"op":"c"}` + "\n" + `{"op":"d","u":""}`))
	f.Add([]byte(strings.Repeat(`{"op":"v","u":"x"}`+"\n", 50)))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			h, err := openHistory(path)
			if err != nil {
				return
			}
			defer h.close()
			if h.Len() > MaxHistoryVisits {
				t.Fatalf("%d visits", h.Len())
			}
			h.Add("https://new.example/", "new", time.Unix(1, 0))
			h.SetTitle("https://new.example/", "t")
			if len(h.Search("new.example", 1)) != 1 {
				t.Fatal("added visit not found")
			}
			h.Delete("https://new.example/")
			h.Recent(5)
			h.close()
			// The journal written so far must load again.
			h2, err := openHistory(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			h2.close()
		}, data)
	})
}

// writeState writes a profile state file into a fresh directory.
func writeState(t *testing.T, name string, data []byte) (dir, path string) {
	dir = t.TempDir()
	path = filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

// FuzzCookieFile loads cookies.json.
func FuzzCookieFile(f *testing.F) {
	f.Add([]byte(`{"version":1,"cookies":[{"name":"a","value":"b","domain":"example.com","path":"/","secure":true,"sameSite":4,"expires":"2099-01-01T00:00:00Z","created":"2020-01-01T00:00:00Z","lastAccess":"2021-01-01T00:00:00Z"}]}`))
	f.Add([]byte(`{"version":1,"cookies":[{"name":"","value":"","domain":".CO.UK.","path":"x","hostOnly":true,"sameSite":-7,"expires":"2099-01-01T00:00:00Z"},{"name":"x;y","value":"v","domain":"a.b","path":"/","expires":"1999-01-01T00:00:00Z"}]}`))
	f.Add([]byte(`{"version":1,"cookies":[{"name":"n","value":"v","domain":"com","path":"/","hostOnly":true,"expires":"9999-12-31T23:59:59Z","created":"9999-01-01T00:00:00Z"}]}`))
	f.Add([]byte(`{"version":2,"cookies":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			dir, _ := writeState(t, "cookies.json", data)
			p := &Profile{dir: dir, jar: netload.NewCookieJar()}
			p.loadCookies()
			all := p.jar.All()
			if len(all) > netload.DefaultMaxCookiesTotal {
				t.Fatalf("%d cookies", len(all))
			}
			now := time.Now()
			for _, c := range all {
				if !c.Persistent || c.Path == "" || c.Path[0] != '/' || c.Domain == "" ||
					len(c.Name)+len(c.Value) > netload.DefaultMaxCookieSize || c.Expires.After(now.Add(401*24*time.Hour)) ||
					c.Created.After(now) || c.LastAccess.After(now) {
					t.Fatalf("bad imported cookie %+v", c)
				}
			}
			// Re-import of the snapshot never grows the jar.
			j2 := netload.NewCookieJar()
			j2.Import(all)
			if j2.Len() > len(all) {
				t.Fatalf("re-import grew the jar: %d > %d", j2.Len(), len(all))
			}
			for _, c := range all {
				u := "https://" + c.Domain + c.Path
				if pu, err := netload.ParseURL(u); err == nil {
					p.jar.CookieHeader(pu, netload.CookieContext{})
				}
			}
		}, data)
	})
}

// FuzzHSTSFile loads hsts.json.
func FuzzHSTSFile(f *testing.F) {
	f.Add([]byte(`{"version":1,"entries":[{"host":"example.com","includeSubdomains":true,"expires":"2099-01-01T00:00:00Z"}]}`))
	f.Add([]byte(`{"version":1,"entries":[{"host":"127.0.0.1","expires":"2099-01-01T00:00:00Z"},{"host":"[::1]","expires":"2099-01-01T00:00:00Z"},{"host":"A.B.","expires":"1999-01-01T00:00:00Z"},{"host":"x y","expires":"2099-01-01T00:00:00Z"}]}`))
	f.Add([]byte(`{"version":1,"entries":[{"host":"","expires":"0001-01-01T00:00:00Z"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			dir, _ := writeState(t, "hsts.json", data)
			p := &Profile{dir: dir, hsts: netload.NewHSTS()}
			p.loadHSTS()
			es := p.hsts.Entries()
			if len(es) > netload.DefaultMaxHSTSEntries {
				t.Fatalf("%d entries", len(es))
			}
			now := time.Now()
			for _, e := range es {
				if e.Host == "" || strings.ContainsAny(e.Host, "/ \t\r\n:@") || e.Expires.After(now.Add(netload.MaxHSTSAge)) {
					t.Fatalf("bad imported entry %+v", e)
				}
				p.hsts.ShouldUpgrade(e.Host)
				p.hsts.ShouldUpgrade("sub." + e.Host)
			}
		}, data)
	})
}

// FuzzBookmarksFile loads bookmarks.json and edits the list.
func FuzzBookmarksFile(f *testing.F) {
	f.Add([]byte(`{"version":1,"bookmarks":[{"id":1,"url":"https://a/","title":"A","added":"2020-01-01T00:00:00Z"},{"id":5,"url":"https://b/","title":"B"}]}`))
	f.Add([]byte(`{"version":1,"bookmarks":[{"id":9223372036854775807,"url":"x"},{"id":1,"url":"x"},{"id":0,"url":"z"},{"id":2,"url":""}]}`))
	f.Add([]byte(`{"version":1,"bookmarks":[{"id":3,"url":"u","title":"` + strings.Repeat("\u4e00", 400) + `"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			_, path := writeState(t, "bookmarks.json", data)
			b := openBookmarks(path)
			b.path = "" // edits stay in memory
			check := func() {
				items := b.List()
				if len(items) > MaxBookmarks {
					t.Fatalf("%d bookmarks", len(items))
				}
				seen := map[int64]bool{}
				for _, bm := range items {
					if bm.ID <= 0 || seen[bm.ID] {
						t.Fatalf("bad or duplicate id %d", bm.ID)
					}
					seen[bm.ID] = true
					if bm.URL == "" || len(bm.URL) > maxBookmarkURL || len(bm.Title) > maxBookmarkTitle {
						t.Fatalf("bad bookmark %q (%d) title %d", bm.URL, len(bm.URL), len(bm.Title))
					}
				}
			}
			check()
			nb, err := b.Add("https://new.example/", strings.Repeat("t", 2000))
			if err == nil {
				check()
				if got, ok := b.Find("https://new.example/"); !ok || got.ID != nb.ID {
					t.Fatalf("Find after Add: %+v %v", got, ok)
				}
				b.Update(nb.ID, "https://upd.example/", "u")
				b.Add("https://second.example/", "")
				check()
				b.Remove(nb.ID)
			}
			b.RemoveURL("https://a/")
			check()
		}, data)
	})
}

// FuzzStorageFile loads a localStorage file.
func FuzzStorageFile(f *testing.F) {
	const origin = "https://example.com"
	f.Add([]byte(`{"version":1,"origin":"https://example.com","items":[{"k":"a","v":"b"},{"k":"a","v":"dup"},{"k":"","v":""}]}`))
	f.Add([]byte(`{"version":1,"origin":"https://other.example","items":[{"k":"x","v":"y"}]}`))
	f.Add([]byte(`{"version":1,"origin":"https://example.com","items":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			dir, _ := writeState(t, storageFileName(origin), data)
			ss := newStorageSet(dir, time.Hour)
			s := ss.get("", origin)
			ss.dir = "" // edits stay in memory
			check := func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if len(s.keys) != len(s.m) {
					t.Fatalf("%d keys, %d map entries", len(s.keys), len(s.m))
				}
				size, units := 0, 0
				for _, k := range s.keys {
					v, ok := s.m[k]
					if !ok {
						t.Fatalf("key %q not in map", k)
					}
					size += len(k) + len(v)
					units += units16(k) + units16(v)
				}
				if size != s.size || size > MaxStorageBytes {
					t.Fatalf("size %d, recorded %d", size, s.size)
				}
				if units != s.units || units > StorageQuotaUnits {
					t.Fatalf("units %d, recorded %d", units, s.units)
				}
			}
			check()
			for i := 0; i < s.Len(); i++ {
				if k, ok := s.Key(i); ok {
					s.Get(k)
				}
			}
			s.Set("new", "value")
			if k, ok := s.Key(0); ok {
				s.Remove(k)
			}
			check()
			s.Clear()
			check()
		}, data)
	})
}

// FuzzDiskCacheEntry indexes a cache directory holding one arbitrary
// entry file and loads it.
func FuzzDiskCacheEntry(f *testing.F) {
	f.Add(validDiskEntry(), uint16(0))
	f.Add(validDiskEntry(), uint16(40))
	f.Add(diskEntryBytes(`{"key":"k","url":"u","status":99999,"header":null,"bodyLen":0,"bodyCRC":0}`, nil), uint16(1))
	f.Add(diskEntryBytes(`{"key":"k","bodyLen":3,"bodyCRC":1}`, []byte("abc")), uint16(2))
	f.Fuzz(func(t *testing.T, data []byte, budget uint16) {
		fuzzcheck.Run(t, func() {
			key := "fixed"
			if m, _, ok := parseDiskHeader(bytes.NewReader(data), int64(len(data))); ok {
				key = m.Key
			}
			dir, _ := writeState(t, filepath.Join("cache", diskFileName(key)), data)
			max := int64(budget) * 16
			c, err := OpenDiskCache(filepath.Join(dir, "cache"), max)
			if err != nil {
				return
			}
			if max <= 0 {
				max = DefaultCacheBytes
			}
			if c.Len() > 1 || c.Size() > max || c.Size() < 0 {
				t.Fatalf("index: %d entries, %d bytes (budget %d)", c.Len(), c.Size(), max)
			}
			if r, ok := c.Load(key); ok {
				if r.Key != key {
					t.Fatalf("loaded key %q, want %q", r.Key, key)
				}
				if int64(len(r.Body)) > int64(len(data)) {
					t.Fatalf("body %d bytes from a %d byte file", len(r.Body), len(data))
				}
				// What the store hands out must be usable by the memory cache.
				mc := netload.NewCache(1 << 20)
				mc.Store = c
				if u, err := netload.ParseURL(r.URL); err == nil {
					mc.Invalidate(u)
				}
			}
			c.Load("other")
			c.DeleteURL("https://a.example/x")
			c.Clear()
			if c.Len() != 0 || c.Size() != 0 {
				t.Fatalf("Clear left %d entries, %d bytes", c.Len(), c.Size())
			}
		}, data, budget)
	})
}
