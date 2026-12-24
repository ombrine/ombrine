package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"browser/engine"
	"browser/internal/brand"
	"browser/profile"
)

// Container tabs: a tab opened in a container has the container's
// profile and loader (cookies apart from the window's), a stripe and the
// toolbar label; tabs it opens stay in it; menus offer containers;
// assigned sites switch container; removing a container closes its tabs.
func TestContainerTabs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: r.URL.Query().Get("v"), Path: "/", MaxAge: 3600})
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<title>C " + r.URL.Query().Get("v") + "</title>cookies: " + r.Header.Get("Cookie") +
			`<a id=l href="/set?v=popup" target=_blank>pop</a>`))
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)
	prof := profile.OpenInMemory()
	h := startTabs(t, Config{Profile: prof}, true)
	cs := prof.Containers()

	h.shot("container-before.png")
	var wt *tab
	h.on(func() { wt = h.b.newTabIn(srv.URL+"/set?v=work", "work") })
	waitUntil(t, "work page", func() bool {
		ti := ""
		h.on(func() { ti = wt.title })
		return ti == "C work"
	})
	work, _ := cs.Open("work")
	if len(work.Cookies().Cookies(srvURL)) != 1 || len(prof.Cookies().Cookies(srvURL)) != 0 {
		t.Fatalf("cookies: work %d, window %d", len(work.Cookies().Cookies(srvURL)), len(prof.Cookies().Cookies(srvURL)))
	}
	if prof.History().Len() == 0 {
		t.Error("container visit not in the shared history")
	}
	h.on(func() {
		if h.b.tabLoader(wt) == h.b.loader || h.b.tabProfile(wt) != work {
			t.Error("container tab uses the window's loader or profile")
		}
		c, ok := h.b.curContainer()
		if !ok || c.Name != "Work" || !h.b.privateLabelShown() || h.b.windowTitleSuffix() != " — "+brand.Name {
			t.Errorf("label: %+v %v", c, ok)
		}
		if ax := h.b.privateLabelAX(); ax.Name != "Work container" {
			t.Errorf("a11y name %q", ax.Name)
		}
	})
	h.shot("container-tab.png")

	// a tab the page opens stays in the container
	h.on(func() {
		h.b.openTabFromPageIn(wt.ctr.id, engine.NewTabRequest{URL: srv.URL + "/set?v=popup", Initiator: srv.URL})
	})
	var pop *tab
	waitUntil(t, "popup", func() bool {
		h.on(func() {
			pop = nil
			if len(h.b.tabs) == 3 {
				pop = h.b.tabs[2]
			}
		})
		return pop != nil
	})
	h.on(func() {
		if pop.ctr.id != "work" {
			t.Errorf("page-opened tab in container %q", pop.ctr.id)
		}
	})

	// menus
	h.on(func() {
		labels := func(es []menuEntry) string {
			var s []string
			for _, e := range es {
				s = append(s, e.label)
			}
			return strings.Join(s, "|")
		}
		le := h.b.linkContainerEntry(wt, srv.URL+"/x", srv.URL)
		if len(le) != 1 || le[0].sub == nil || !strings.HasPrefix(labels(le[0].sub()), "No container||Personal|Shopping|Banking") {
			t.Errorf("link menu: %v", le)
		}
		if got := labels(h.b.containerTabMenuEntries(wt)); !strings.Contains(got, "Reopen in container") || !strings.Contains(got, "Always open 127.0.0.1 in") {
			t.Errorf("tab menu: %s", got)
		}
		if ne := h.b.newTabContainerEntry(); len(ne) != 1 || !strings.Contains(labels(ne[0].sub()), "Work") {
			t.Errorf("new tab menu: %v", ne)
		}
	})

	// a site assigned to Shopping: typing it in a plain tab opens a
	// Shopping tab
	if err := cs.Assign("http://127.0.0.1/", "shopping"); err != nil {
		t.Fatal(err)
	}
	var plain *tab
	h.on(func() {
		plain = h.b.tabs[0]
		h.b.navigateInput(plain, srv.URL+"/set?v=typed")
	})
	waitUntil(t, "shopping tab", func() bool {
		ok := false
		h.on(func() { c := h.b.cur(); ok = c != nil && c.ctr.id == "shopping" && c.title == "C typed" })
		return ok
	})
	shop, _ := cs.Open("shopping")
	if len(shop.Cookies().Cookies(srvURL)) != 1 || len(prof.Cookies().Cookies(srvURL)) != 0 {
		t.Error("assigned site did not get the Shopping cookie jar")
	}

	// session entries keep the container
	h.on(func() {
		st := h.b.sessionTab(&profile.Session{}, map[*tabGroup]int{}, wt)
		if st.Container != "work" {
			t.Errorf("session tab container %q", st.Container)
		}
	})

	// removing Work closes its tabs
	if err := cs.Remove("work"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "work tabs closed", func() bool {
		n := -1
		h.on(func() {
			n = 0
			for _, x := range h.b.tabs {
				if x.ctr.id == "work" {
					n++
				}
			}
		})
		return n == 0
	})
}

// Private windows offer no containers.
func TestContainersNotInPrivate(t *testing.T) {
	h := startTabs(t, Config{Profile: profile.OpenPrivate(profile.DefaultPrefs(), nil), Private: true}, false)
	h.on(func() {
		if h.b.containers() != nil || h.b.newTabContainerEntry() != nil || h.b.linkContainerEntry(h.b.cur(), "https://x.example/", "") != nil {
			t.Error("containers offered in a private window")
		}
		if nt := h.b.newTabIn("", "work"); nt != nil && nt.ctr.id != "" {
			t.Error("container tab in a private window")
		}
	})
}
