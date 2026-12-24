package ui

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
)

// TestCloseWindowManyActivatedTabsFast verifies that clicking the window close
// button (platform.CloseEvent) with many tabs that received user activation
// (and may be busy running scripts) closes quickly instead of waiting
// sequentially per tab.
func TestCloseWindowManyActivatedTabsFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<title>Busy</title><body><button id=b autofocus>ok</button><script>
addEventListener("keydown", function() {
	setTimeout(function() { for (;;) {} }, 20);
});
</script>`)
	}))
	t.Cleanup(srv.Close)

	win := headless.New(900, 600)
	done := make(chan error, 1)
	got := make(chan *Browser, 1)
	go func() {
		done <- run(Config{
			Window:    win,
			Home:      srv.URL + "/0",
			Width:     900,
			Height:    530,
			Quiet:     true,
			Scripting: true,
		}, func(b *Browser) { got <- b })
	}()
	var b *Browser
	select {
	case b = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}

	const numTabs = 8
	// Open numTabs tabs and give each sticky user activation (starting an infinite loop).
	for i := 0; i < numTabs; i++ {
		if i > 0 {
			ch := make(chan struct{})
			b.postUser(func() {
				b.newTab(fmt.Sprintf("%s/%d", srv.URL, i))
				close(ch)
			})
			<-ch
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			loaded := make(chan bool, 1)
			b.postUser(func() {
				t := b.cur()
				loaded <- t != nil && t.title == "Busy" && !t.loading
			})
			if <-loaded {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		// Focus page and send a key press to grant sticky activation.
		ch := make(chan struct{})
		b.postUser(func() {
			b.setChromeFocus("")
			close(ch)
		})
		<-ch
		win.Inject(platform.KeyEvent{Key: "x", Text: "x", Down: true})
		win.Inject(platform.KeyEvent{Key: "x", Down: false})
		time.Sleep(60 * time.Millisecond)
	}

	// Trigger window close via CloseEvent.
	start := time.Now()
	win.Inject(platform.CloseEvent{})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned error: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("window close hung >15s with %d busy activated tabs", numTabs)
	}
	elapsed := time.Since(start)
	t.Logf("window close with %d busy activated tabs took %v", numTabs, elapsed)
	if elapsed > 6*time.Second {
		t.Errorf("window close took %v (want <= 6s)", elapsed)
	}
}

// TestQuitAllManyTabsPersistsSessionAndStorage opens multiple windows totaling
// 60+ tabs against an on-disk profile (some with hanging unload handlers,
// others persisting cookies and localStorage), triggers QuitAll() (as SIGTERM
// does), and verifies fast exit plus crash-consistent session, cookie, and
// storage persistence after reopening the profile.
func TestQuitAllManyTabsPersistsSessionAndStorage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{
			Name:    "sid",
			Value:   "persist-ok",
			Path:    "/",
			Expires: time.Now().Add(time.Hour),
		})
		w.Header().Set("Content-Type", "text/html")
		id := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(id, "hang-") {
			io.WriteString(w, fmt.Sprintf(`<title>%s</title><script>
localStorage.setItem("k_%s", "v");
document.addEventListener("visibilitychange", function() { for (;;) {} });
addEventListener("pagehide", function() { for (;;) {} });
addEventListener("unload", function() { for (;;) {} });
</script>`, id, id))
			return
		}
		io.WriteString(w, fmt.Sprintf(`<title>%s</title><script>
localStorage.setItem("k_%s", "v");
addEventListener("pagehide", function() { localStorage.setItem("bye_%s", "1"); });
</script>`, id, id, id))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	prof, err := profile.Open(profile.Options{Dir: dir, SaveDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	win0 := headless.New(900, 600)
	done := make(chan error, 1)
	got := make(chan *Browser, 1)
	go func() {
		done <- run(Config{
			Window:    win0,
			Profile:   prof,
			Home:      srv.URL + "/tab-0",
			Width:     900,
			Height:    530,
			Quiet:     true,
			Scripting: true,
			Dev: &DevHooks{
				NewWindow: func(title string, w, h int) (platform.Window, error) {
					return headless.New(w, h), nil
				},
			},
		}, func(b *Browser) { got <- b })
	}()
	var b0 *Browser
	select {
	case b0 = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("browser did not start")
	}

	// Open 3 windows with 22 tabs each (66 tabs total).
	wins := []*Browser{b0}
	for w := 1; w < 3; w++ {
		ch := make(chan *Browser, 1)
		b0.postUser(func() {
			nb, err := b0.openWindow(nil, nil)
			if err != nil {
				ch <- nil
				return
			}
			ch <- nb
		})
		nb := <-ch
		if nb == nil {
			t.Fatalf("openWindow %d failed", w)
		}
		wins = append(wins, nb)
	}

	tabNum := 1
	for wi, bw := range wins {
		ch := make(chan struct{})
		bw.postUser(func() {
			// Window 0 already has tab-0; windows 1..2 start with a new tab.
			startIdx := 1
			if wi > 0 {
				bw.navigateInput(bw.tabs[0], fmt.Sprintf("%s/tab-%d", srv.URL, tabNum))
				tabNum++
			}
			for j := startIdx; j < 22; j++ {
				if tabNum%11 == 0 {
					bw.newTab(fmt.Sprintf("%s/hang-%d", srv.URL, tabNum))
				} else {
					bw.newTab(fmt.Sprintf("%s/tab-%d", srv.URL, tabNum))
				}
				tabNum++
			}
			close(ch)
		})
		<-ch
	}

	// Wait until tabs have loaded.
	loadDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(loadDeadline) {
		allDone := true
		for _, bw := range wins {
			ch := make(chan bool, 1)
			bw.postUser(func() {
				ok := true
				for _, tb := range bw.tabs {
					if tb.loading || tb.title == "" || tb.title == "New Tab" {
						ok = false
						break
					}
				}
				ch <- ok
			})
			if !<-ch {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Trigger QuitAll() (the SIGTERM / Ctrl+Q path) and time full shutdown + prof.Close().
	start := time.Now()
	if !QuitAll() {
		t.Fatal("QuitAll returned false")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ui.Run error: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("QuitAll did not exit within 15s")
	}
	if err := prof.Close(); err != nil {
		t.Fatalf("profile.Close error: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("QuitAll + profile.Close with %d tabs took %v", tabNum, elapsed)
	if elapsed > 6*time.Second {
		t.Errorf("QuitAll + profile.Close took %v (want <= 6s)", elapsed)
	}

	// Reopen profile and verify session, cookies, and localStorage are intact.
	p2, err := profile.Open(profile.Options{Dir: dir})
	if err != nil {
		t.Fatalf("reopen profile: %v", err)
	}
	defer p2.Close()

	st := p2.LoadSessionState()
	if st.Running {
		t.Error("session.json still marked Running=true after clean QuitAll")
	}
	totalSavedTabs := 0
	for _, sw := range st.Windows {
		totalSavedTabs += len(sw.Tabs)
	}
	if totalSavedTabs != tabNum {
		t.Errorf("saved session has %d tabs across %d windows, want %d tabs", totalSavedTabs, len(st.Windows), tabNum)
	}
	if p2.Cookies().Len() == 0 {
		t.Error("persistent cookie was lost")
	}
	ls := p2.LocalStorage(strings.TrimSuffix(srv.URL, "/"))
	if v, _ := ls.Get("k_tab-0"); v != "v" {
		t.Errorf("localStorage k_tab-0 = %q, want v", v)
	}
}
