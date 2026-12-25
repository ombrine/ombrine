package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
)

// TestSRPrivilegedNetObserverNoCrossTabFallback verifies that a request
// without PageFromContext is NOT attributed to another registered tab's
// Recorder (preventing cross-tab / cross-container / private-window leaks).
func TestSRPrivilegedNetObserverNoCrossTabFallback(t *testing.T) {
	p := engine.NewPage(engine.Config{Width: 100, Height: 100})
	t.Cleanup(func() { p.Close() })
	rec := NewRecorder()
	rec.lastURL = "https://mail.example.com/"
	registerPage(p, rec)
	t.Cleanup(func() { unregisterPage(p) })

	u, _ := url.Parse("https://mail.example.com/api/inbox")
	top, _ := url.Parse("https://mail.example.com/")
	req := &netload.Request{URL: u, TopLevel: top}
	if got := recorderFor(context.Background(), req); got != nil {
		t.Fatalf("recorderFor attributed untagged request to unrelated tab recorder %p", got)
	}
}

// TestSRPrivilegedNetworkFiltersFileURLs verifies that browser_network does
// not expose file:// URLs or their bodies when AllowFile is false.
func TestSRPrivilegedNetworkFiltersFileURLs(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP_SECRET_LOCAL_FILE"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, testScopes(), ControllerConfig{AllowFile: false})
	tab := h.host.Tabs()[0]

	// Simulate a file:// load recorded earlier on this tab, then navigate to http://.
	tab.Page.Navigate("file://" + secret)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(tab.Rec.Network()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.call("browser_navigate", map[string]any{"url": h.srv.URL + "/"}, false)
	// List network requests: file:// entry must not appear.
	txt, _ := h.call("browser_network", map[string]any{}, false)
	if strings.Contains(txt, "secret.txt") || strings.Contains(txt, "file://") {
		t.Fatalf("browser_network leaked file:// URL when AllowFile=false: %s", txt)
	}
	// Direct detail fetch by ID for any recorded file:// entry must be refused.
	for _, e := range tab.Rec.Network() {
		if strings.HasPrefix(strings.ToLower(e.URL), "file:") {
			dtxt, dr := h.call("browser_network", map[string]any{"id": e.ID, "body": true}, true)
			if !dr.IsError || strings.Contains(dtxt, "TOP_SECRET_LOCAL_FILE") {
				t.Fatalf("browser_network(id=%d, body=true) leaked file:// content: isErr=%v text=%s", e.ID, dr.IsError, dtxt)
			}
		}
	}
}

// TestSRPrivilegedSaveHTMLMasksPasswordValue verifies that browser_save with
// format="html" does not expose unmasked <input type="password" value="...">.
func TestSRPrivilegedSaveHTMLMasksPasswordValue(t *testing.T) {
	pwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><title>login</title><form><input type="password" value="Hunter2SecretPW"></form>`))
	}))
	defer pwSrv.Close()

	h := newHarness(t, Scopes{ScopeInspect: true, ScopeInteract: true}, ControllerConfig{})
	h.call("browser_navigate", map[string]any{"url": pwSrv.URL + "/"}, false)
	_, r := h.call("browser_save", map[string]any{"format": "html"}, false)
	for _, ct := range r.Content {
		if ct.URI != "" {
			res, err := h.c.ReadResource(context.Background(), ct.URI)
			if err != nil {
				t.Fatalf("ReadResource: %v", err)
			}
			for _, rc := range res {
				if strings.Contains(rc.Text, "Hunter2SecretPW") || strings.Contains(string(rc.Blob), "Hunter2SecretPW") {
					t.Fatalf("browser_save format=html leaked password value attribute")
				}
			}
		}
	}
}

// TestSRPrivilegedEmulatePixelAreaCap verifies that browser_emulate rejects
// viewport * dpr combinations that would allocate huge RGBA framebuffers.
func TestSRPrivilegedEmulatePixelAreaCap(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{})
	h.call("browser_emulate", map[string]any{"width": 4096, "height": 4096, "dpr": 4}, true)
}

// TestSRPrivilegedHistoryBlockedReload verifies that browser_history cannot
// reload or traverse onto internal pages or blocked file:// pages.
func TestSRPrivilegedHistoryBlockedReload(t *testing.T) {
	h := newHarness(t, testScopes(), ControllerConfig{AllowFile: false})
	tab := h.host.Tabs()[0]
	tab.Page.Navigate("about:settings")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		info, err := pageInfo(context.Background(), tab)
		if err == nil && info.Internal {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.call("browser_history", map[string]any{"action": "reload"}, true)
}

// TestSRPrivilegedAfterActionHidesBlockedPendingURL verifies that afterAction
// does not disclose a blocked PendingURL (e.g. view-source: or file: when
// AllowFile=false) while a navigation is still in flight.
func TestSRPrivilegedAfterActionHidesBlockedPendingURL(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}))
	t.Cleanup(func() {
		close(release)
		slowSrv.Close()
	})

	h := newHarness(t, testScopes(), ControllerConfig{AllowFile: false})
	h.call("browser_navigate", map[string]any{"url": h.srv.URL + "/"}, false)
	tab := h.host.Tabs()[0]

	secretPath := "/secret-pending-token-98765"
	blockedURL := "view-source:" + slowSrv.URL + secretPath
	tab.Page.Navigate(blockedURL)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("slow view-source navigation did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, _, err := h.ctl.afterAction(ctx, &call{c: h.ctl, tab: tab}, before{url: h.srv.URL + "/"}, "Clicked.", false)
	if err != nil {
		t.Fatalf("afterAction: %v", err)
	}
	if strings.Contains(out, secretPath) || strings.Contains(out, "view-source:") {
		t.Fatalf("afterAction disclosed blocked PendingURL: %s", out)
	}
	if !strings.Contains(out, "cannot read") {
		t.Fatalf("afterAction did not report blocked pending navigation: %s", out)
	}
}
