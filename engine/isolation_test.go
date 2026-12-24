package engine

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/download"
	"browser/js"
	"browser/netload"
	"browser/platform"
	"browser/profile"
	"browser/profile/vault"
	"browser/webauthn"
)

func multiHostClient(t *testing.T, addr string) *http.Client {
	t.Helper()
	tr := netload.NewTransport()
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func probeLoader(t *testing.T, prof *profile.Profile, cl *http.Client) *netload.Loader {
	t.Helper()
	l := prof.NewLoader()
	l.Client = cl
	return l
}

// Probe 1b (End-to-end engine): Cross-site attacker iframe creates nested about:srcdoc iframe
// and steals SameSite=Strict/Lax cookies on subresource requests to victim.test.
func TestIsolationEngineCrossSiteSrcdocSameSiteBypass(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		switch {
		case host == "victim.test" && r.URL.Path == "/top":
			http.SetCookie(w, &http.Cookie{Name: "strict_sid", Value: "SECRET", Path: "/", SameSite: http.SameSiteStrictMode})
			http.SetCookie(w, &http.Cookie{Name: "lax_sid", Value: "LAX", Path: "/", SameSite: http.SameSiteLaxMode})
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><iframe src="http://attacker.test:` + port + `/frame"></iframe>`))
		case host == "attacker.test" && r.URL.Path == "/frame":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html>
				<img src="http://victim.test:` + port + `/beacon?from=direct">
				<iframe srcdoc="<img src='http://victim.test:` + port + `/beacon?from=srcdoc'>"></iframe>`))
		case host == "victim.test" && r.URL.Path == "/beacon":
			mu.Lock()
			seen[r.URL.Query().Get("from")] = r.Header.Get("Cookie")
			mu.Unlock()
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()

	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp.load("http://victim.test:" + port + "/top")
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	direct, srcdoc := seen["direct"], seen["srcdoc"]
	mu.Unlock()
	t.Logf("EVIDENCE engine cross-site iframe beacons: direct=%q srcdoc=%q", direct, srcdoc)
	if strings.Contains(srcdoc, "strict_sid=SECRET") || strings.Contains(srcdoc, "lax_sid=LAX") {
		t.Errorf("leak: cross-site attacker.test iframe bypassed SameSite=Strict/Lax via nested <iframe srcdoc>: direct=%q srcdoc=%q", direct, srcdoc)
	}
}

// Probe 2: Window.secureContext() only checks topWindow(), so insecure http:// and data: iframes
// embedded inside http://localhost get isSecureContext === true and crypto.subtle / navigator.locks!
func TestIsolationSecureContextInsecureIframes(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		w.Header().Set("Content-Type", "text/html")
		switch {
		case host == "localhost" && r.URL.Path == "/top":
			_, _ = w.Write([]byte(`<!doctype html>
				<iframe src="http://insecure.test:` + port + `/child"></iframe>
				<iframe src="data:text/html,<script>console.log('DATA:' + window.isSecureContext + ':' + typeof crypto.subtle + ':' + typeof navigator.locks)</script>"></iframe>`))
		case host == "insecure.test" && r.URL.Path == "/child":
			_, _ = w.Write([]byte(`<!doctype html><script>console.log('HTTP:' + window.isSecureContext + ':' + typeof crypto.subtle + ':' + typeof navigator.locks)</script>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()

	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp.load("http://localhost:" + port + "/top")
	waitProbeLog(t, tp, "HTTP:")
	waitProbeLog(t, tp, "DATA:")
	httpLine := findProbeLog(tp, "HTTP:")
	dataLine := findProbeLog(tp, "DATA:")
	t.Logf("EVIDENCE http://localhost top -> insecure iframes: %q | %q", httpLine, dataLine)
	if strings.Contains(httpLine, "HTTP:true:") {
		t.Errorf("leak: http://insecure.test iframe inside http://localhost got isSecureContext=true (%q)", httpLine)
	}
	if strings.Contains(dataLine, "DATA:true:") {
		t.Errorf("leak: data: iframe inside http://localhost got isSecureContext=true (%q)", dataLine)
	}
}

// Probe 2b: Reverse Secure Context bug — because engine/webapi_glue.go calls
// w.SetFrameParent AFTER webapi.NewWindow, a potentially-trustworthy iframe
// (http://localhost or https://) embedded inside an INSECURE http:// top-level page
// gets crypto.subtle, navigator.locks, and navigator.storage installed during NewWindow
// even though window.isSecureContext later reports false!
func TestIsolationSecureContextReverseInstallLeak(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		w.Header().Set("Content-Type", "text/html")
		switch {
		case host == "insecure.test" && r.URL.Path == "/top":
			_, _ = w.Write([]byte(`<!doctype html><iframe src="http://localhost:` + port + `/child"></iframe>`))
		case host == "localhost" && r.URL.Path == "/child":
			_, _ = w.Write([]byte(`<!doctype html><script>
				console.log('REV:isc=' + window.isSecureContext + '|subtle=' + typeof crypto.subtle + '|locks=' + typeof navigator.locks + '|storage=' + typeof navigator.storage);
			</script>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()

	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp.load("http://insecure.test:" + port + "/top")
	waitProbeLog(t, tp, "REV:")
	revLine := findProbeLog(tp, "REV:")
	t.Logf("EVIDENCE 2b: http://insecure.test top -> http://localhost child: %q", revLine)
	if strings.Contains(revLine, "subtle=object") || strings.Contains(revLine, "locks=object") || strings.Contains(revLine, "storage=object") {
		t.Errorf("leak (2b): [SecureContext] APIs (crypto.subtle/navigator.locks/navigator.storage) installed in iframe under insecure top-level page (%q)", revLine)
	}
}

// Probe 5a, 5c, 5d: A->B->A nested cross-site ancestor & sandboxed iframe subresource SameSite bypass,
// plus A->B->A storage/BroadcastChannel/hasStorageAccess sharing with top-level A.
func TestIsolationABANestedAndSandboxedLeaks(t *testing.T) {
	var mu sync.Mutex
	cookies := map[string]string{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		w.Header().Set("Content-Type", "text/html")
		switch {
		case host == "a.test" && r.URL.Path == "/top":
			http.SetCookie(w, &http.Cookie{Name: "strict_a", Value: "SECRET", Path: "/", SameSite: http.SameSiteStrictMode})
			_, _ = w.Write([]byte(`<!doctype html><script>
				localStorage.setItem("top_secret", "A1P");
			</script>
			<iframe src="http://b.test:` + port + `/mid"></iframe>
			<iframe sandbox="allow-scripts" src="http://a.test:` + port + `/sandboxed"></iframe>`))
		case host == "b.test" && r.URL.Path == "/mid":
			_, _ = w.Write([]byte(`<!doctype html><iframe src="http://a.test:` + port + `/inner"></iframe>`))
		case host == "a.test" && r.URL.Path == "/inner":
			_, _ = w.Write([]byte(`<!doctype html>
				<img src="http://a.test:` + port + `/beacon?from=aba_img">
				<script>
					var dc = document.cookie;
					var ls = localStorage.getItem("top_secret");
					document.hasStorageAccess().then(function(hsa) {
						console.log("ABA:dc=" + dc + "|ls=" + ls + "|hsa=" + hsa);
					});
				</script>`))
		case host == "a.test" && r.URL.Path == "/sandboxed":
			_, _ = w.Write([]byte(`<!doctype html><img src="http://a.test:` + port + `/beacon?from=sandbox_img">`))
		case host == "a.test" && r.URL.Path == "/beacon":
			mu.Lock()
			cookies[r.URL.Query().Get("from")] = r.Header.Get("Cookie")
			mu.Unlock()
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()

	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp.load("http://a.test:" + port + "/top")
	waitProbeLog(t, tp, "ABA:")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(cookies)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	abaImg, sbImg := cookies["aba_img"], cookies["sandbox_img"]
	mu.Unlock()
	abaLog := findProbeLog(tp, "ABA:")
	t.Logf("EVIDENCE A->B->A & sandbox: aba_img=%q sandbox_img=%q log=%q", abaImg, sbImg, abaLog)
	if strings.Contains(abaImg, "strict_a=SECRET") {
		t.Errorf("leak (5a): A->B->A inner iframe subresource sent SameSite=Strict cookie: %q (while document.cookie in same frame was empty: %q)", abaImg, abaLog)
	}
	if strings.Contains(sbImg, "strict_a=SECRET") {
		t.Errorf("leak (5c): sandboxed iframe without allow-same-origin sent SameSite=Strict cookie on subresource: %q", sbImg)
	}
	if strings.Contains(abaLog, "ls=A1P") || strings.Contains(abaLog, "hsa=true") {
		t.Errorf("leak (5d): A->B->A inner iframe accessed top-level A's 1P localStorage / hasStorageAccess=true: %q", abaLog)
	}
}

// Probe 8a & 8c: Storage Access API succeeds on insecure HTTP (no secureContext check)
// and resolves inside a sandboxed iframe when a grant or Allow mode exists.
func TestIsolationStorageAccessInsecureAndSandbox(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		w.Header().Set("Content-Type", "text/html")
		switch {
		case host == "top.test" && r.URL.Path == "/http-top":
			_, _ = w.Write([]byte(`<!doctype html><iframe id=f width=200 height=100 src="http://embed.test:` + port + `/ask"></iframe>`))
		case host == "embed.test" && r.URL.Path == "/ask":
			_, _ = w.Write([]byte(`<!doctype html><button id=b style="width:180px;height:80px">go</button><script>
				b.onclick = function() {
					document.requestStorageAccess().then(
						function(){ console.log("SA_HTTP:GRANTED"); },
						function(e){ console.log("SA_HTTP:REJECTED:" + e.name); }
					);
				};
			</script>`))
		case host == "top.test" && r.URL.Path == "/sandbox-top":
			_, _ = w.Write([]byte(`<!doctype html><iframe sandbox="allow-scripts allow-same-origin" src="http://embed.test:` + port + `/check"></iframe>`))
		case host == "embed.test" && r.URL.Path == "/check":
			_, _ = w.Write([]byte(`<!doctype html><script>
				Promise.all([
					document.hasStorageAccess(),
					document.requestStorageAccess().then(function(){ return "GRANTED"; }, function(e){ return "REJECTED:" + e.name; })
				]).then(function(r){ console.log("SA_SB:hsa=" + r[0] + "|rsa=" + r[1]); });
			</script>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()

	var prompted atomic.Bool
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.Loader = probeLoader(t, prof, cl)
		c.OnPermissionRequest = func(r PermissionRequest, decide func(PermissionDecision)) {
			if r.StorageAccess {
				prompted.Store(true)
				decide(PermissionDecision{Allow: true})
			}
		}
	})
	tp.load("http://top.test:" + port + "/http-top")
	tp.idle()
	// Click inside the iframe button to grant transient activation.
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	waitProbeLog(t, tp, "SA_HTTP:")

	httpLog := findProbeLog(tp, "SA_HTTP:")
	t.Logf("EVIDENCE 8a: insecure http://top.test -> http://embed.test requestStorageAccess prompted=%v result=%q", prompted.Load(), httpLog)

	// Now test 8c: sandboxed iframe without allow-storage-access-by-user-activation
	// (now that top.test -> embed.test has a grant).
	tp2 := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp2.load("http://top.test:" + port + "/sandbox-top")
	waitProbeLog(t, tp2, "SA_SB:")
	sbLog := findProbeLog(tp2, "SA_SB:")
	t.Logf("EVIDENCE 8c: sandboxed iframe without allow-storage-access-by-user-activation: %q", sbLog)

	if strings.Contains(httpLog, "SA_HTTP:GRANTED") {
		t.Errorf("leak (8a): requestStorageAccess() prompted and resolved on insecure HTTP context (%q)", httpLog)
	}
	if strings.Contains(sbLog, "hsa=true") || strings.Contains(sbLog, "rsa=GRANTED") {
		t.Errorf("leak (8c): sandboxed iframe bypassed sandbox check in Storage Access API (%q)", sbLog)
	}
}

// Probe 9: Cross-container Notification tag hijack, quota exhaustion, and eviction covert channel.
type probeNotifier struct {
	mu     sync.Mutex
	shown  []Notification
	closed []uint64
}

func (n *probeNotifier) ShowNotification(nf Notification, events func(NotificationEvent)) {
	n.mu.Lock()
	n.shown = append(n.shown, nf)
	n.mu.Unlock()
	events(NotificationShown)
}
func (n *probeNotifier) CloseNotification(id uint64) {
	n.mu.Lock()
	n.closed = append(n.closed, id)
	n.mu.Unlock()
}

func TestIsolationCrossContainerNotificationInterference(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><script>
			var tag = location.search.slice(1);
			var n = new Notification("msg-" + tag, {tag: "shared-tag"});
			n.onshow = function(){ console.log("SHOW:" + tag); };
			n.onerror = function(){ console.log("ERR:" + tag); };
		</script>`))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	originURL := "http://localhost:" + port

	root := profile.OpenInMemory()
	defer root.Close()
	work, _ := root.Containers().Open("work")
	personal, _ := root.Containers().Open("personal")
	_ = SetNotificationPermission(work.PermissionPrefs(), originURL, profile.ToggleAllow)
	_ = SetNotificationPermission(personal.PermissionPrefs(), originURL, profile.ToggleAllow)

	nfWork := &probeNotifier{}
	nfPersonal := &probeNotifier{}

	tpW := newWebPage(t, withProfile(work), func(c *Config) { c.Loader = work.NewLoader(); c.Notifier = nfWork })
	tpW.load(originURL + "/?work")
	waitProbeLog(t, tpW, "SHOW:work")

	tpP := newWebPage(t, withProfile(personal), func(c *Config) { c.Loader = personal.NewLoader(); c.Notifier = nfPersonal })
	tpP.load(originURL + "/?personal")
	waitProbeLog(t, tpP, "SHOW:personal")

	nfWork.mu.Lock()
	workShown := len(nfWork.shown)
	workClosed := append([]uint64(nil), nfWork.closed...)
	nfWork.mu.Unlock()

	t.Logf("EVIDENCE 9: Work shown=%d, Work notifications closed by Personal container=%v", workShown, workClosed)
	if len(workClosed) > 0 {
		t.Errorf("leak (9): Personal container replaced/closed Work container's notification with same tag (closed IDs=%v)", workClosed)
	}
}

// Probe 10: clearBrowsingData ("All time", all kinds) leaves device-ID salt, Favicons,
// Storage Access grants, JS code cache, and CORS preflight cache intact;
// settings_privacy "dataclearall" leaves all containers untouched.
func TestIsolationClearBrowsingDataIncomplete(t *testing.T) {
	dir := t.TempDir()
	root, err := profile.Open(profile.Options{Dir: dir, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Seed tracking state: device-ID salt, favicon, Storage Access grant, JS code cache, container data.
	saltBefore := string(deviceSalt(root.PermissionPrefs()))
	root.Favicons().Put("https://visited.example", make([]byte, profile.FaviconSize*profile.FaviconSize*4))
	root.SetStorageAccess("top.example", "embed.example", true)
	work, _ := root.Containers().Open("work")
	work.SetStorageAccess("top.example", "embed.example", true)
	work.Cookies().SetCookies(mustEngineURL(t, "https://work.example/"), []*http.Cookie{
		{Name: "w", Value: "1", Path: "/", MaxAge: 3600},
	})

	// Seed JS code cache.
	js.ClearCodeCache()
	rt := js.New()
	rt.SetCodeCachePartition("https://visited.example")
	bigScript := "var x = 0;\n" + strings.Repeat("x += 1;\n", 400)
	_, _ = rt.RunScript("a.js", bigScript)

	// Run Clear browsing data (All time, EVERY kind).
	allKinds := map[string]bool{"history": true, "downloads": true, "cookies": true, "cache": true, "hsts": true}
	clearBrowsingData(root, nil, allKinds, time.Time{})

	saltAfter := string(deviceSalt(root.PermissionPrefs()))
	favAfter := root.Favicons().Get("https://visited.example")
	saRoot, saRootAllow := root.StorageAccess("top.example", "embed.example")
	saWork, saWorkAllow := work.StorageAccess("top.example", "embed.example")

	t.Logf("EVIDENCE 10a after clearBrowsingData(all): saltUnchanged=%v favStillPresent=%v saRoot=(%v,%v) saWork=(%v,%v)",
		saltBefore == saltAfter, favAfter != nil, saRoot, saRootAllow, saWork, saWorkAllow)

	if saltBefore == saltAfter {
		t.Errorf("leak (10a): clearBrowsingData did not rotate media device-ID salt")
	}
	if favAfter != nil {
		t.Errorf("leak (10a): clearBrowsingData did not clear Favicons (visited.example still stored)")
	}
	if saRoot && saRootAllow {
		t.Errorf("leak (10a): clearBrowsingData did not revoke root Storage Access grants")
	}
	if saWork && saWorkAllow {
		t.Errorf("leak (10a): clearBrowsingData did not revoke container Storage Access grants")
	}

	// Probe 10c: settings_privacy "dataclearall" leaves Work container cookies intact.
	work.Cookies().SetCookies(mustEngineURL(t, "https://work.example/"), []*http.Cookie{
		{Name: "w2", Value: "2", Path: "/", MaxAge: 3600},
	})
	_ = siteDataAction(&SettingsContext{Profile: root, Prefs: root.Prefs()}, url.Values{"op": {"dataclearall"}})
	workCookiesAfter := len(work.Cookies().All())
	t.Logf("EVIDENCE 10c after siteDataAction(dataclearall): work container cookies remaining=%d", workCookiesAfter)
	if workCookiesAfter > 0 {
		t.Errorf("leak (10c): Settings 'Delete all cookies and site data' (dataclearall) left %d cookies in Work container", workCookiesAfter)
	}
}

// Probe 12b (engine + download.Manager wired as ui/downloads.go does): clicking <a download>
// inside a Container tab downloads using the shared download.Manager's root Loader
// (sending ROOT cookies and storing Set-Cookie in ROOT jar instead of container!).
func TestIsolationContainerLinkDownloadUsesRootLoader(t *testing.T) {
	var mu sync.Mutex
	var dlCookie string
	dlDone := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><a id=a href="/file.txt" download="out.txt" style="display:block;width:200px;height:100px">Download</a>`))
		case "/file.txt":
			mu.Lock()
			dlCookie = r.Header.Get("Cookie")
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "from_dl", Value: "leaked", Path: "/", MaxAge: 3600})
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("secret-file"))
			select {
			case dlDone <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	srvURL, _ := url.Parse(srv.URL)
	root := profile.OpenInMemory()
	defer root.Close()
	dlDir := t.TempDir()
	rootLoader := root.NewLoader()
	work, _ := root.Containers().Open("work")
	workLoader := work.NewLoader()

	root.Cookies().SetCookies(srvURL, []*http.Cookie{{Name: "acct", Value: "ROOT_IDENTITY", Path: "/", MaxAge: 3600}})
	work.Cookies().SetCookies(srvURL, []*http.Cookie{{Name: "acct", Value: "WORK_IDENTITY", Path: "/", MaxAge: 3600}})

	// Exactly how ui/downloads.go:147 configures the window's shared download.Manager:
	dm := download.NewManager(download.Config{
		Loader:  rootLoader,
		Dir:     func() string { return dlDir },
		Private: true,
	})
	defer dm.Close()

	tpW := newWebPage(t, withProfile(work), func(c *Config) {
		c.Loader = workLoader
		c.Downloads = dm
	})
	tpW.load(srv.URL + "/page")
	tpW.idle()

	tpW.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseMove})
	tpW.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tpW.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})

	select {
	case <-dlDone:
	case <-time.After(5 * time.Second):
		t.Fatal("download request did not fire")
	}
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	gotCookie := dlCookie
	mu.Unlock()
	var rootGotFromDL, workGotFromDL bool
	for _, c := range root.Cookies().Cookies(srvURL) {
		if c.Name == "from_dl" {
			rootGotFromDL = true
		}
	}
	for _, c := range work.Cookies().Cookies(srvURL) {
		if c.Name == "from_dl" {
			workGotFromDL = true
		}
	}

	t.Logf("EVIDENCE 12b: <a download> clicked in Work container sent Cookie=%q; Set-Cookie from_dl landed in root=%v work=%v",
		gotCookie, rootGotFromDL, workGotFromDL)
	if strings.Contains(gotCookie, "ROOT_IDENTITY") || !strings.Contains(gotCookie, "WORK_IDENTITY") {
		t.Errorf("leak (12b): <a download> in Work container sent ROOT cookies (%q) instead of Work container cookies", gotCookie)
	}
	if rootGotFromDL && !workGotFromDL {
		t.Errorf("leak (12b): Set-Cookie from <a download> in Work container stored in ROOT jar instead of Work container")
	}
}

// Probe 12c: PublicKeyCredential.signalUnknownCredential in Container A silently hides
// a passkey in the shared root vault used by Container B without any user prompt.
func TestIsolationCrossContainerPasskeySignalMutation(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	credID := []byte("cred-shared-1234")
	if _, err := v.SavePasskey(vault.Passkey{
		RPID: "localhost", CredentialID: credID, UserHandle: []byte("u1"),
		UserName: "alice", DisplayName: "Alice", Alg: webauthn.AlgES256,
		PrivateKey: []byte("dummy-pkcs8"),
	}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><script>
			PublicKeyCredential.signalUnknownCredential({
				rpId: "localhost",
				credentialId: "Y3JlZC1zaGFyZWQtMTIzNA"
			}).then(function(){ console.log("SIG:OK"); }, function(e){ console.log("SIG:ERR:" + e); });
		</script>`))
	}))
	defer srv.Close()
	localURL := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	root := profile.OpenInMemory()
	defer root.Close()
	work, _ := root.Containers().Open("work")
	// Work container page shares root's Vault (as ui/passwords.go wires it!).
	tpW := newWebPage(t, withProfile(work), func(c *Config) {
		c.Loader = work.NewLoader()
		c.Vault = v
	})
	tpW.load(localURL)
	waitProbeLog(t, tpW, "SIG:")

	// Give async vault goroutine a moment to apply signalUnknownCredential.
	deadline := time.Now().Add(2 * time.Second)
	hidden := false
	for time.Now().Before(deadline) {
		if len(v.PasskeysFor("", "localhost")) == 0 { // root tabs' view (container-partitioned API)
			hidden = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Logf("EVIDENCE 12c: Work container called signalUnknownCredential without prompt; passkey hidden from root/other containers=%v", hidden)
	if hidden {
		t.Errorf("leak (12c): page in Work container silently hid a passkey in shared Vault affecting root/other containers")
	}
}

func findProbeLog(tp *testPage, substr string) string {
	tp.logs.mu.Lock()
	defer tp.logs.mu.Unlock()
	for _, l := range tp.logs.lines {
		if strings.Contains(l, substr) {
			return l
		}
	}
	return ""
}

func waitProbeLog(t *testing.T, tp *testPage, substr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if findProbeLog(tp, substr) != "" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	tp.logs.mu.Lock()
	all := append([]string(nil), tp.logs.lines...)
	tp.logs.mu.Unlock()
	t.Fatalf("timed out waiting for console log containing %q; got %v", substr, all)
}

func mustEngineURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// WEB-1 coverage: every kind of request of a document with a cross-site
// ancestor (A>B>A, a nested about:srcdoc frame of B, a sandboxed frame
// without allow-same-origin and its child) is cross-site for SameSite
// cookies, whatever its URL: no SameSite=Strict cookie of the top site.
func TestIsolationCrossSiteAncestorRequestKinds(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
		a := "http://a.test:" + port
		record := func(from string) {
			mu.Lock()
			got[from] = r.Header.Get("Cookie")
			mu.Unlock()
		}
		if o := r.Header.Get("Origin"); o != "" {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		html := func(s string) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(s))
		}
		js := func(s string) {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(s))
		}
		switch {
		case host == "a.test" && r.URL.Path == "/top":
			http.SetCookie(w, &http.Cookie{Name: "strict_a", Value: "SECRET", Path: "/", SameSite: http.SameSiteStrictMode})
			html(`<!doctype html><iframe src="http://b.test:` + port + `/mid"></iframe>
<iframe sandbox="allow-scripts" src="` + a + `/sandboxed"></iframe>`)
		case host == "b.test" && r.URL.Path == "/mid":
			html(`<!doctype html><iframe src="` + a + `/inner"></iframe>
<iframe srcdoc="<img src='` + a + `/beacon?from=srcdoc'>"></iframe>`)
		case host == "a.test" && r.URL.Path == "/inner":
			html(`<!doctype html>
<img crossorigin="anonymous" src="/beacon?from=img-cors">
<link rel="stylesheet" crossorigin="anonymous" href="/beacon?from=link&type=css">
<script type="module" src="/mod.js"></script>
<script>
fetch("/beacon?from=fetch", {credentials: "include"}).catch(function(){});
var x = new XMLHttpRequest(); x.open("GET", "/beacon?from=xhr"); x.withCredentials = true; x.send();
new Worker("/worker.js");
</script>`)
		case host == "a.test" && r.URL.Path == "/mod.js":
			record("module")
			js(`import "/beacon?from=module-import&type=js";`)
		case host == "a.test" && r.URL.Path == "/worker.js":
			record("worker")
			js(`importScripts("/beacon?from=importScripts&type=js"); fetch("/beacon?from=worker-fetch").catch(function(){});`)
		case host == "a.test" && r.URL.Path == "/sandboxed":
			html(`<!doctype html><img src="/beacon?from=sandboxed"><iframe src="` + a + `/sbchild"></iframe>`)
		case host == "a.test" && r.URL.Path == "/sbchild":
			html(`<!doctype html><img src="/beacon?from=sandboxed-child">`)
		case host == "a.test" && r.URL.Path == "/beacon":
			record(r.URL.Query().Get("from"))
			switch r.URL.Query().Get("type") {
			case "js":
				js(`void 0;`)
			case "css":
				w.Header().Set("Content-Type", "text/css")
				_, _ = w.Write([]byte(`p{}`))
			default:
				w.Header().Set("Content-Type", "image/gif")
				_, _ = w.Write([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	cl := multiHostClient(t, srv.Listener.Addr().String())
	prof := profile.OpenInMemory()
	defer prof.Close()
	tp := newWebPage(t, withProfile(prof), func(c *Config) { c.Loader = probeLoader(t, prof, cl) })
	tp.load("http://a.test:" + port + "/top")
	want := []string{"img-cors", "link", "module", "module-import", "fetch", "xhr", "worker", "importScripts", "worker-fetch",
		"srcdoc", "sandboxed", "sandboxed-child"}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := 0
		for _, k := range want {
			if _, ok := got[k]; ok {
				n++
			}
		}
		mu.Unlock()
		if n == len(want) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, k := range want {
		c, ok := got[k]
		switch {
		case !ok:
			t.Errorf("%s: no request", k)
		case strings.Contains(c, "strict_a"):
			t.Errorf("%s: sent the top site's SameSite=Strict cookie: %q", k, c)
		}
	}
}
