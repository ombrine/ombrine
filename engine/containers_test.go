package engine

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/profile"
)

// Container isolation (profile/containers.go): pages of different
// containers of one profile, and of the profile itself, share no
// cookies, storage, HTTP cache entries, BroadcastChannel messages, code
// cache partition or permission decisions.

type ctrServer struct {
	port    string
	client  *http.Client
	mu      sync.Mutex
	cookies map[string]string // tag -> Cookie header seen by /probe
	cached  atomic.Int32      // fetches of /cached.png reaching the server
}

func newCtrServer(t *testing.T) *ctrServer {
	t.Helper()
	cs := &ctrServer{cookies: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := r.URL.Query().Get("tag")
		switch r.URL.Path {
		case "/probe":
			cs.mu.Lock()
			cs.cookies[tag] = r.Header.Get("Cookie")
			cs.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "id", Value: tag, MaxAge: 3600})
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(storageProbe + `<img src="/cached.png">`))
		case "/cached.png":
			cs.cached.Add(1)
			w.Header().Set("Cache-Control", "max-age=3600")
			w.Header().Set("Content-Type", "image/gif")
			w.Write([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"))
		case "/bc":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<script>var bc = new BroadcastChannel("c"); bc.onmessage = function(e) { console.log("bc got " + e.data) };
console.log("bc ready");</script>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	_, cs.port, _ = net.SplitHostPort(addr)
	cs.client = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	return cs
}

func (cs *ctrServer) with(prof *profile.Profile) func(*Config) {
	return func(c *Config) {
		c.Profile = prof
		l := prof.NewLoader()
		l.Client = cs.client
		c.Loader = l
	}
}

func (cs *ctrServer) cookie(tag string) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.cookies[tag]
}

func TestContainerIsolationPages(t *testing.T) {
	srv := newCtrServer(t)
	root, err := profile.Open(profile.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	work, _ := root.Containers().Open("work")
	shop, _ := root.Containers().Open("shopping")
	u := func(tag string) string { return "http://a.test:" + srv.port + "/probe?tag=" + tag }

	steps := []struct {
		prof            *profile.Profile
		tag, want, ckie string
		cacheHits       int32
	}{
		{root, "root1", "ls=null idb=undefined", "", 1},
		{work, "work1", "ls=null idb=undefined", "", 2}, // nothing of root's, the image not cached
		{shop, "shop1", "ls=null idb=undefined", "", 3},
		{work, "work2", "ls=work1 idb=work1", "id=work1", 3}, // the container's own state, cached image
		{root, "root2", "ls=root1 idb=root1", "id=root1", 3},
	}
	for _, s := range steps {
		tp := newWebPage(t, srv.with(s.prof))
		tp.load(u(s.tag))
		if got := probeLog(tp, s.tag); got != s.want {
			t.Errorf("%s: storage %q, want %q", s.tag, got, s.want)
		}
		if got := srv.cookie(s.tag); got != s.ckie {
			t.Errorf("%s: Cookie %q, want %q", s.tag, got, s.ckie)
		}
		tp.idle()
		if got := srv.cached.Load(); got != s.cacheHits {
			t.Errorf("%s: %d image fetches reached the server, want %d (HTTP cache shared across containers?)", s.tag, got, s.cacheHits)
		}
		var part string
		tp.do(func(d *Doc) { part = d.ds.ccPart })
		if wantNS := s.prof.Namespace(); (wantNS == "") != !strings.Contains(part, "\x00") || (wantNS != "" && !strings.HasPrefix(part, wantNS)) {
			t.Errorf("%s: code cache partition %q (namespace %q)", s.tag, part, wantNS)
		}
		tp.Close()
	}
}

func TestContainerBroadcastChannel(t *testing.T) {
	srv := newCtrServer(t)
	root := profile.OpenInMemory()
	work, _ := root.Containers().Open("work")
	open := func(prof *profile.Profile) *testPage {
		tp := newWebPage(t, srv.with(prof))
		tp.load("http://a.test:" + srv.port + "/bc")
		tp.waitFor("bc ready", func(*Doc) bool { return len(tp.logs.get("log bc ready")) > 0 })
		return tp
	}
	inRoot, inWork, inWork2 := open(root), open(work), open(work)
	inWork2.Eval(`bc.postMessage("hello")`)
	inWork.waitFor("message in the same container", func(*Doc) bool { return len(inWork.logs.get("log bc got hello")) > 0 })
	time.Sleep(100 * time.Millisecond)
	inRoot.idle()
	if got := inRoot.logs.get("log bc got"); len(got) != 0 {
		t.Errorf("BroadcastChannel message crossed into the root profile: %v", got)
	}
}

func TestContainerPermissionStore(t *testing.T) {
	root := profile.OpenInMemory()
	work, _ := root.Containers().Open("work")
	pRoot := &Page{cfg: Config{Profile: root}}
	pWork := &Page{cfg: Config{Profile: work}}
	if pWork.prefStore() == pRoot.prefStore() || pWork.prefStore() != work.PermissionPrefs() {
		t.Fatal("container pages use the root's permission store")
	}
	o := "https://cam.example"
	if err := SetMediaPermission(pWork.prefStore(), o, PermissionCamera, profile.ToggleAllow); err != nil {
		t.Fatal(err)
	}
	if MediaPermission(pRoot.prefStore(), o, PermissionCamera) != profile.ToggleDefault {
		t.Error("camera grant leaked from the container to the root profile")
	}
	if !bytes.Equal(deviceSalt(pWork.prefStore()), deviceSalt(pWork.prefStore())) || bytes.Equal(deviceSalt(pWork.prefStore()), deviceSalt(pRoot.prefStore())) {
		t.Error("media device ids are not per container")
	}
	// WebRTC settings stay the profile's
	if err := root.Prefs().SetExtra("webrtc", []byte(`{"enabled":false,"enabledSet":true}`)); err != nil {
		t.Fatal(err)
	}
	if pWork.rtcPrefs().Enabled {
		t.Error("container page does not see the WebRTC setting")
	}
	// clearing the container forgets its decisions
	if err := root.Containers().Clear("work"); err != nil {
		t.Fatal(err)
	}
	if MediaPermission(pWork.prefStore(), o, PermissionCamera) != profile.ToggleDefault {
		t.Error("Clear kept the camera grant")
	}
}

func TestContainerSettingsSection(t *testing.T) {
	root := profile.OpenInMemory()
	work, _ := root.Containers().Open("work")
	c := &SettingsContext{Profile: work, Prefs: work.Prefs()} // opened in a container tab
	if msg := containerSettingsAction(c, map[string][]string{"op": {"add"}, "name": {"Travel"}, "color": {"cyan"}}); !strings.Contains(msg, "Travel") {
		t.Errorf("add: %q", msg)
	}
	html := string(renderContainerSettings(c))
	for _, want := range []string{"Travel", "Work", "Clear data", "#007b83"} {
		if !strings.Contains(html, want) {
			t.Errorf("section lacks %q", want)
		}
	}
	if msg := containerSettingsAction(c, map[string][]string{"op": {"site-add"}, "site": {"https://mail.example.org/x"}, "id": {"work"}}); msg != "Settings saved." {
		t.Errorf("site-add: %q", msg)
	}
	if got := root.Containers().Sites(); len(got) != 1 || got[0].Site != "example.org" {
		t.Errorf("sites %+v", got)
	}
	if msg := containerSettingsAction(c, map[string][]string{"op": {"ctr"}, "id": {"shopping"}, "do2": {"remove"}}); !strings.Contains(msg, "Removed") {
		t.Errorf("remove: %q", msg)
	}
	if _, ok := root.Containers().Get("shopping"); ok {
		t.Error("not removed")
	}
	priv := &SettingsContext{Profile: profile.OpenPrivate(profile.DefaultPrefs(), nil)}
	if !strings.Contains(string(renderContainerSettings(priv)), "not available") {
		t.Error("private window section")
	}
}

// TestClearBrowsingDataReachesContainers: "Clear browsing data" of the
// profile clears every container's cookies too.
func TestClearBrowsingDataReachesContainers(t *testing.T) {
	root := profile.OpenInMemory()
	work, _ := root.Containers().Open("work")
	u, _ := http.NewRequest("GET", "https://site.example/", nil)
	work.Cookies().SetCookies(u.URL, []*http.Cookie{{Name: "a", Value: "1", MaxAge: 100}})
	root.Cookies().SetCookies(u.URL, []*http.Cookie{{Name: "a", Value: "1", MaxAge: 100}})
	clearBrowsingData(root, nil, map[string]bool{"cookies": true}, time.Time{})
	if len(work.Cookies().All()) != 0 || len(root.Cookies().All()) != 0 {
		t.Error("container cookies survived clearing")
	}
}
