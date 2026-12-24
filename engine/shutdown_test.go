package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// TestCloseVisibilityChangeBounded: a visibilitychange handler that loops
// forever must be cut short within closeUnloadBudget, not hang for the full
// script time limit.
func TestCloseVisibilityChangeBounded(t *testing.T) {
	s := newUnloadServer(t, `<!doctype html><body>p<script>
document.addEventListener("visibilitychange", function() {
	localStorage.setItem("vis", document.visibilityState);
	for (;;) {}
});
addEventListener("unload", function() {
	localStorage.setItem("unload_after_vis", "1");
});
</script>`)
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.ScriptTimeLimit = 8 * time.Second
	})
	tp.load(s.URL + "/p")
	tp.SetVisible(true)
	tp.idle()

	start := time.Now()
	tp.Close()
	d := time.Since(start)
	if d > closeUnloadBudget+2*time.Second {
		t.Errorf("Close with hanging visibilitychange took %v (want <= %v)", d, closeUnloadBudget+2*time.Second)
	}
	st := prof.LocalStorage(strings.TrimSuffix(s.URL, "/"))
	if v, _ := st.Get("vis"); v != "hidden" {
		t.Errorf("visibilitychange did not run: vis=%q", v)
	}
	if v, _ := st.Get("unload_after_vis"); v != "" {
		t.Errorf("unload ran after visibilitychange exhausted the budget: %q", v)
	}
}

// TestClosePageHideThenUnloadBounded: when pagehide exhausts closeUnloadBudget,
// unload must not get a second unbounded script run.
func TestClosePageHideThenUnloadBounded(t *testing.T) {
	s := newUnloadServer(t, `<!doctype html><body>p<script>
addEventListener("pagehide", function() {
	localStorage.setItem("ph", "1");
	for (;;) {}
});
addEventListener("unload", function() {
	localStorage.setItem("ul", "1");
	for (;;) {}
});
</script>`)
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.ScriptTimeLimit = 8 * time.Second
	})
	tp.load(s.URL + "/p")

	start := time.Now()
	tp.Close()
	d := time.Since(start)
	if d > closeUnloadBudget+2*time.Second {
		t.Errorf("Close with hanging pagehide+unload took %v (want <= %v)", d, closeUnloadBudget+2*time.Second)
	}
	st := prof.LocalStorage(strings.TrimSuffix(s.URL, "/"))
	if v, _ := st.Get("ph"); v != "1" {
		t.Errorf("pagehide did not run: ph=%q", v)
	}
	if v, _ := st.Get("ul"); v != "" {
		t.Errorf("unload ran after pagehide exhausted the budget: ul=%q", v)
	}
}

// TestCloseChildFrameScriptInterrupted: Close must interrupt a running script
// in a child iframe, not only the top-level document.
func TestCloseChildFrameScriptInterrupted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/child" {
			io.WriteString(w, `<!doctype html><script>addEventListener("message", function(){ for (;;) {} });</script>`)
			return
		}
		io.WriteString(w, `<!doctype html><iframe id=f src="/child"></iframe>`)
	}))
	t.Cleanup(srv.Close)

	tp := newWebPage(t, func(c *Config) {
		c.ScriptTimeLimit = 8 * time.Second
	})
	tp.load(srv.URL + "/")
	tp.Eval(`document.getElementById("f").contentWindow.postMessage("spin", "*")`)
	// Wait until the child frame's infinite loop has started.
	deadline := time.Now().Add(3 * time.Second)
	for tp.Busy() < 50*time.Millisecond && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if tp.Busy() == 0 {
		t.Fatal("child frame script did not start")
	}

	start := time.Now()
	tp.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close with busy child iframe took %v (want <= 2s)", d)
	}
}

// TestCloseManyPagesStorageIntact opens many local pages against an on-disk
// profile, exercises cookies, localStorage and slow/hanging unload handlers,
// closes the pages and profile, and verifies both shutdown latency and data
// integrity after reopening the profile.
func TestCloseManyPagesStorageIntact(t *testing.T) {
	const numPages = 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name:    "tab",
			Value:   strings.TrimPrefix(r.URL.Path, "/tab/"),
			Path:    "/",
			Expires: time.Now().Add(time.Hour),
		})
		w.Header().Set("Content-Type", "text/html")
		id := strings.TrimPrefix(r.URL.Path, "/tab/")
		if strings.HasPrefix(r.URL.Path, "/hang/") {
			io.WriteString(w, fmt.Sprintf(`<!doctype html><title>hang-%s</title><script>
localStorage.setItem("page_%s", "loaded");
addEventListener("unload", function() { for (;;) {} });
</script>`, id, id))
			return
		}
		io.WriteString(w, fmt.Sprintf(`<!doctype html><title>tab-%s</title><script>
localStorage.setItem("page_%s", "loaded");
addEventListener("pagehide", function() { localStorage.setItem("bye_%s", "ok"); });
</script>`, id, id, id))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, SaveDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	loader := prof.NewLoader()
	pages := make([]*Page, numPages)
	var loaded atomic.Int32
	for i := 0; i < numPages; i++ {
		var done atomic.Bool
		p := NewPage(Config{
			Width:            320,
			Height:           240,
			ScriptingEnabled: true,
			Profile:          prof,
			Loader:           loader,
			ScriptTimeLimit:  8 * time.Second,
			OnTitle: func(title string) {
				if (strings.HasPrefix(title, "tab-") || strings.HasPrefix(title, "hang-")) && done.CompareAndSwap(false, true) {
					loaded.Add(1)
				}
			},
		})
		pages[i] = p
		if i%10 == 0 {
			p.Navigate(fmt.Sprintf("%s/hang/%d", srv.URL, i))
		} else {
			p.Navigate(fmt.Sprintf("%s/tab/%d", srv.URL, i))
		}
	}
	// Wait for pages to finish initial load.
	loadDeadline := time.Now().Add(15 * time.Second)
	for int(loaded.Load()) < numPages && time.Now().Before(loadDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := int(loaded.Load()); n < numPages {
		t.Fatalf("only %d/%d pages loaded", n, numPages)
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	ok := ClosePages(ctx, pages)
	cancel()
	if !ok {
		t.Errorf("ClosePages did not finish all %d pages before deadline", numPages)
	}
	if err := prof.Close(); err != nil {
		t.Fatalf("profile.Close: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("ClosePages(%d pages) + profile.Close took %v", numPages, elapsed)
	if elapsed > 4*time.Second {
		t.Errorf("shutdown of %d pages took %v (want <= 4s)", numPages, elapsed)
	}

	// Reopen profile and verify storage and cookies are intact.
	p2, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	defer p2.Close()
	st := p2.LocalStorage(strings.TrimSuffix(srv.URL, "/"))
	for i := 0; i < numPages; i++ {
		if i%10 == 0 {
			continue
		}
		k := fmt.Sprintf("page_%d", i)
		if v, _ := st.Get(k); v != "loaded" {
			t.Errorf("localStorage[%q] = %q, want loaded", k, v)
		}
	}
	if n := p2.Cookies().Len(); n == 0 {
		t.Error("persistent cookies were lost on shutdown")
	}
}

// TestClosePagesExpiredDeadlineSkipsUnload verifies that ClosePages with an
// already-expired deadline skips slow unload handlers and still destroys all
// pages cleanly and immediately.
func TestClosePagesExpiredDeadlineSkipsUnload(t *testing.T) {
	s := newUnloadServer(t, `<!doctype html><body>p<script>
addEventListener("unload", function() { localStorage.setItem("ran", "1"); for (;;) {} });
</script>`)
	prof := profile.OpenInMemory()
	const n = 10
	pages := make([]*Page, n)
	for i := 0; i < n; i++ {
		tp := newWebPage(t, withProfile(prof))
		tp.load(s.URL + "/p")
		pages[i] = tp.Page
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Millisecond))
	defer cancel()
	start := time.Now()
	ClosePages(ctx, pages)
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("ClosePages with expired deadline took %v", d)
	}
	// Every page's loop must still exit quickly without running the infinite unload loop.
	for i, p := range pages {
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
			t.Errorf("page %d did not finish teardown", i)
		}
	}
	if v, _ := prof.LocalStorage(strings.TrimSuffix(s.URL, "/")).Get("ran"); v != "" {
		t.Errorf("unload handler ran despite expired deadline: %q", v)
	}
}
