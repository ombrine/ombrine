package profile

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"browser/netload"
)

func TestContainersDefaultsAndPersistence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prof")
	p := open(t, dir)
	cs := p.Containers()
	if cs == nil {
		t.Fatal("no containers")
	}
	if got := cs.List(); len(got) != len(DefaultContainers) || got[1].Name != "Work" {
		t.Fatalf("defaults = %+v", got)
	}
	c, err := cs.Create("  Gaming ", "purple")
	if err != nil || c.Name != "Gaming" || c.Color != "purple" || !validContainerID(c.ID) {
		t.Fatalf("Create = %+v, %v", c, err)
	}
	if err := cs.Update("work", "Office", "nope"); err != nil {
		t.Fatal(err)
	}
	if err := cs.Assign("https://www.example.com/x", "work"); err != nil {
		t.Fatal(err)
	}
	if err := cs.Assign("bank.example", "banking"); err != nil {
		t.Fatal(err)
	}
	if err := cs.Assign("x.example", "missing"); err != ErrNoContainer {
		t.Errorf("assign to a missing container: %v", err)
	}
	p.Close()

	p = open(t, dir)
	defer p.Close()
	cs = p.Containers()
	w, ok := cs.Get("work")
	if !ok || w.Name != "Office" || w.Color != "blue" {
		t.Errorf("work after reopen = %+v %v", w, ok)
	}
	if _, ok := cs.Get(c.ID); !ok {
		t.Error("custom container lost")
	}
	if got := cs.AssignedTo(mustURL(t, "http://sub.example.com/")); got != "work" {
		t.Errorf("AssignedTo = %q", got)
	}
	if got := cs.AssignedTo(mustURL(t, "about:blank")); got != "" {
		t.Errorf("AssignedTo(about:blank) = %q", got)
	}
	if s := cs.Sites(); len(s) != 2 || s[0].Site != "bank.example" {
		t.Errorf("Sites = %+v", s)
	}
	if err := cs.Remove("banking"); err != nil {
		t.Fatal(err)
	}
	if s := cs.Sites(); len(s) != 1 {
		t.Errorf("removing a container keeps its sites: %+v", s)
	}
}

func TestContainerNames(t *testing.T) {
	cs := OpenInMemory().Containers()
	for _, bad := range []string{"", "   ", "a\x00b", "evil\u202ecod.exe", strings.Repeat("x", MaxContainerName+1), "\xff"} {
		if _, err := cs.Create(bad, "red"); err != ErrContainerName {
			t.Errorf("Create(%q) = %v", bad, err)
		}
	}
	for len(cs.List()) < MaxContainers {
		if _, err := cs.Create("n", "red"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cs.Create("n", "red"); err != ErrTooManyContainers {
		t.Errorf("over the limit: %v", err)
	}
}

func TestPrivateHasNoContainers(t *testing.T) {
	if OpenPrivate(DefaultPrefs(), nil).Containers() != nil {
		t.Error("private profile has containers")
	}
	cp, _ := OpenInMemory().Containers().Open("work")
	if cp.Containers() != nil {
		t.Error("containers nest")
	}
}

// TestContainerIsolation: cookies, localStorage, IndexedDB buckets, the
// HTTP cache, HSTS and permission prefs are separate per container and
// from the root profile; history, bookmarks and settings are shared.
func TestContainerIsolation(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	defer p.Close()
	cs := p.Containers()
	work, err := cs.Open("work")
	if err != nil {
		t.Fatal(err)
	}
	shop, _ := cs.Open("shopping")
	if again, _ := cs.Open("work"); again != work {
		t.Error("Open is not memoized")
	}
	if work.Root() != p || work.ContainerID() != "work" || p.Root() != p || p.ContainerID() != "" {
		t.Error("Root/ContainerID")
	}
	if work.Namespace() == "" || work.Namespace() == shop.Namespace() || p.Namespace() != "" {
		t.Errorf("namespaces %q %q %q", p.Namespace(), work.Namespace(), shop.Namespace())
	}
	if work.Dir() != p.Dir() || work.InMemory() {
		t.Error("container Dir/InMemory")
	}
	u := mustURL(t, "https://site.example/")
	work.Cookies().SetCookies(u, []*http.Cookie{{Name: "id", Value: "work"}})
	if len(p.Cookies().Cookies(u)) != 0 || len(shop.Cookies().Cookies(u)) != 0 {
		t.Error("cookie leaked out of the container")
	}
	key := StorageKey{TopSite: "https://site.example", Origin: "https://site.example"}
	_ = work.LocalStorageFor(key).Set("k", "v")
	if _, ok := p.LocalStorageFor(key).Get("k"); ok {
		t.Error("localStorage leaked")
	}
	if work.StorageBucket(key) == p.StorageBucket(key) || work.StorageBucket(key) == nil {
		t.Error("IndexedDB bucket shared")
	}
	if work.Cache() == p.Cache() || work.HSTS() == p.HSTS() {
		t.Error("cache or HSTS shared")
	}
	if work.PermissionPrefs() == p.PermissionPrefs() || p.PermissionPrefs() != p.Prefs() {
		t.Error("permission prefs")
	}
	// shared
	if work.History() != p.History() || work.Bookmarks() != p.Bookmarks() || work.Prefs() != p.Prefs() || work.Favicons() != p.Favicons() {
		t.Error("history/bookmarks/prefs/favicons not shared")
	}
	_ = work.PermissionPrefs().SetExtra("mediaPermissions", []byte(`{"x":1}`))
	if p.Prefs().Extra("mediaPermissions") != nil {
		t.Error("permission decision leaked to the root profile")
	}
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	// on disk under containers/work
	if b, err := os.ReadFile(filepath.Join(dir, "containers", "work", "cookies.json")); err == nil {
		t.Errorf("session cookie written: %s", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "containers", "work", "localstorage")); err != nil {
		t.Error(err)
	}
}

// TestContainerPersistentCookiesAndClear: persistent cookies survive a
// restart in their container only; Clear and Remove delete them.
func TestContainerPersistentCookiesAndClear(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	u := mustURL(t, "https://site.example/")
	work, _ := p.Containers().Open("work")
	work.Cookies().SetCookies(u, []*http.Cookie{{Name: "id", Value: "w", MaxAge: 3600}})
	_ = work.PermissionPrefs().SetExtra("mediaPermissions", []byte(`{"a":1}`))
	p.Close()

	p = open(t, dir)
	defer p.Close()
	cs := p.Containers()
	work, _ = cs.Open("work")
	if len(work.Cookies().Cookies(u)) != 1 {
		t.Fatal("persistent container cookie lost")
	}
	if len(p.Cookies().Cookies(u)) != 0 {
		t.Fatal("container cookie loaded into the root profile")
	}
	if work.PermissionPrefs().Extra("mediaPermissions") == nil {
		t.Fatal("container permission lost")
	}
	if err := cs.Clear("work"); err != nil {
		t.Fatal(err)
	}
	if len(work.Cookies().Cookies(u)) != 0 || work.PermissionPrefs().Extra("mediaPermissions") != nil {
		t.Error("Clear left data")
	}
	shop, _ := cs.Open("shopping")
	shop.Cookies().SetCookies(u, []*http.Cookie{{Name: "id", Value: "s", MaxAge: 3600}})
	_ = p.Flush()
	if err := cs.Remove("shopping"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "containers", "shopping")); !os.IsNotExist(err) {
		t.Errorf("removed container's directory kept: %v", err)
	}
	if _, err := cs.Open("shopping"); err != ErrNoContainer {
		t.Errorf("open removed: %v", err)
	}
}

// TestContainerHTTPCache: a response cached in one container is not
// served from cache in another one (no cache-timing side channel across
// containers), on disk either.
func TestContainerHTTPCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=3600")
		fmt.Fprint(w, "x")
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := open(t, dir)
	defer p.Close()
	work, _ := p.Containers().Open("work")
	shop, _ := p.Containers().Open("shopping")
	top := mustURL(t, "https://top.example/")
	fetch := func(prof *Profile) bool {
		l := prof.NewLoader()
		l.AllowPrivateNetwork = true
		resp, err := l.Fetch(context.Background(), netload.Request{URL: mustURL(t, srv.URL+"/a"), Dest: netload.DestImage, Initiator: top, TopLevel: top})
		if err != nil {
			t.Fatal(err)
		}
		return resp.FromCache
	}
	if fetch(work) {
		t.Fatal("first fetch from cache")
	}
	if !fetch(work) {
		t.Error("second fetch in the same container not cached")
	}
	if fetch(shop) || fetch(p) {
		t.Error("cached response crossed containers")
	}
	if work.DiskCache() == nil || work.DiskCache() == p.DiskCache() {
		t.Error("container disk cache")
	}
	if hits.Load() != 3 {
		t.Errorf("hits = %d, want 3", hits.Load())
	}
}

// TestContainerMemory measures the heap cost of an opened container
// profile with a loader (reported; the bound is generous).
func TestContainerMemory(t *testing.T) {
	p := open(t, t.TempDir())
	defer p.Close()
	cs := p.Containers()
	for i := 0; i < 20; i++ {
		_, _ = cs.Create(fmt.Sprintf("c%d", i), "red")
	}
	ids := cs.List()
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	before := ms.HeapAlloc
	var keep []*netload.Loader
	for _, c := range ids {
		cp, err := cs.Open(c.ID)
		if err != nil {
			t.Fatal(err)
		}
		keep = append(keep, cp.NewLoader())
	}
	runtime.GC()
	runtime.ReadMemStats(&ms)
	per := (int64(ms.HeapAlloc) - int64(before)) / int64(len(ids))
	t.Logf("heap per opened container (profile + loader): %d bytes", per)
	if per > 1<<20 {
		t.Errorf("an empty container costs %d bytes", per)
	}
	runtime.KeepAlive(keep)
}

func FuzzDecodeContainers(f *testing.F) {
	f.Add([]byte(`{"version":1,"containers":[{"id":"work","name":"Work","color":"orange"}],"sites":{"example.com":"work"}}`))
	f.Add([]byte(`{"version":1,"containers":[{"id":"A","name":""}],"sites":{"":"x"}}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		list, sites, ok := decodeContainers(b)
		if !ok {
			return
		}
		if len(list) > MaxContainers || len(sites) > MaxContainerSites {
			t.Fatal("limits")
		}
		ids := map[string]bool{}
		for _, c := range list {
			if !validContainerID(c.ID) || ids[c.ID] {
				t.Fatalf("bad id %q", c.ID)
			}
			if _, ok := cleanContainerName(c.Name); !ok {
				t.Fatalf("bad name %q", c.Name)
			}
			ids[c.ID] = true
		}
		for s, id := range sites {
			if !ids[id] || NormalizeSite(s) != s {
				t.Fatalf("bad site %q -> %q", s, id)
			}
		}
	})
}
