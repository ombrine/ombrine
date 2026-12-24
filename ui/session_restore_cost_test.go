package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// TestSessionRestoreCost measures a 30-tab session restore: the time
// until the active tab has loaded, the requests the restore made, and
// the process RSS and Go heap once the restore has settled. It only runs
// with BROWSERGO_RESTORE_COST=1 (a measurement, not a check).
func TestSessionRestoreCost(t *testing.T) {
	if os.Getenv("BROWSERGO_RESTORE_COST") == "" {
		t.Skip("set BROWSERGO_RESTORE_COST=1 to measure")
	}
	const tabs = 30
	var reqs atomic.Int64
	var served0 atomic.Bool
	var page strings.Builder
	page.WriteString(`<style>.c{border:1px solid #ccc;padding:4px;margin:2px;display:flex;gap:4px}.c span{flex:1}</style>`)
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&page, `<div class="c"><span>Item %d</span><span><b>bold</b> text %d</span><a href="#%d">link</a></div>`, i, i, i)
	}
	body := page.String()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		n := strings.TrimPrefix(r.URL.Path, "/p/")
		defer func() { served0.Store(served0.Load() || n == "0") }()
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "<title>P %s</title>%s", n, body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer prof.Close()
	prof.Prefs().Update(func(p *profile.Prefs) { p.StartupMode = profile.StartupRestore })
	var s profile.Session
	for i := 0; i < tabs; i++ {
		s.Tabs = append(s.Tabs, profile.SessionTab{URL: srv.URL + "/p/" + strconv.Itoa(i), Title: "P " + strconv.Itoa(i)})
	}
	if err := prof.SaveSession(s); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	rss0 := vmRSS()
	start := time.Now()
	h := startUIWith(t, Config{Profile: prof})
	waitUntil(t, "active tab painted", func() bool {
		ok := false
		h.call(func() {
			c := h.b.cur()
			c.mu.Lock()
			ok = served0.Load() && !c.loading && c.url == srv.URL+"/p/0"
			c.mu.Unlock()
			ok = ok && tabHasFrame(c) // (framemem.go)
		})
		return ok
	})
	active := time.Since(start)
	settled, last := time.Now(), reqs.Load()
	for time.Since(start) < 30*time.Second {
		busy := false
		h.call(func() {
			for _, x := range h.b.tabs {
				busy = busy || x.loading
			}
		})
		if n := reqs.Load(); busy || n != last {
			settled, last = time.Now(), n
		} else if time.Since(settled) > 2*time.Second {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	settle := settled.Sub(start)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	rss := vmRSS()
	t.Logf("RESTORE-COST tabs=%d active_loaded=%v settled=%v requests=%d rss_delta_MB=%.1f rss_MB=%.1f heap_inuse_MB=%.1f goroutines=%d",
		tabs, active.Round(time.Millisecond), settle.Round(time.Millisecond), reqs.Load(),
		float64(rss-rss0)/(1<<20), float64(rss)/(1<<20), float64(ms.HeapInuse)/(1<<20), runtime.NumGoroutine())
	h.quit()
}

// vmRSS returns the process's resident set size in bytes (Linux; 0
// elsewhere).
func vmRSS() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "VmRSS:" {
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			return kb << 10
		}
	}
	return 0
}
