package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// "Always open private windows" (Prefs.AlwaysPrivate): off by default,
// saved in the regular profile's prefs.json, read back by Open and by
// ReadPrefs (text mode and the locked-profile fallback), and copied into
// a private profile's in-memory settings.
func TestAlwaysPrivatePrefRoundTrip(t *testing.T) {
	if DefaultPrefs().AlwaysPrivate {
		t.Fatal("AlwaysPrivate is on by default")
	}
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if p.Prefs().Get().AlwaysPrivate {
		t.Fatal("a new profile has AlwaysPrivate on")
	}
	if err := p.Prefs().Update(func(x *Prefs) { x.AlwaysPrivate = true }); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, prefsFileName))
	if err != nil || !strings.Contains(string(data), `"alwaysPrivate": true`) && !strings.Contains(string(data), `"alwaysPrivate":true`) {
		t.Fatalf("prefs.json: %v %s", err, data)
	}
	if rp, _ := ReadPrefs(dir); !rp.AlwaysPrivate {
		t.Error("ReadPrefs lost AlwaysPrivate")
	}
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if !p2.Prefs().Get().AlwaysPrivate {
		t.Error("AlwaysPrivate not read back")
	}
	priv := OpenPrivate(p2.Prefs().Get(), p2.Prefs().Sites())
	if !priv.Prefs().Get().AlwaysPrivate {
		t.Error("the private copy lost AlwaysPrivate")
	}
	if err := p2.Prefs().Update(func(x *Prefs) { x.AlwaysPrivate = false }); err != nil {
		t.Fatal(err)
	}
	p2.Close()
	if rp, _ := ReadPrefs(dir); rp.AlwaysPrivate {
		t.Error("turning AlwaysPrivate off was not saved")
	}
	// a bad value falls back to the default without losing the rest
	if err := os.WriteFile(filepath.Join(dir, prefsFileName), []byte(`{"version":1,"alwaysPrivate":"yes","theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rp, _ := ReadPrefs(dir); rp.AlwaysPrivate || rp.Theme != ThemeDark {
		t.Errorf("bad alwaysPrivate value: %+v", rp)
	}
}

// A private profile of a regular run shows and saves the regular
// profile's bookmarks (ShareBookmarks); closing it leaves them usable.
func TestPrivateSharesBookmarks(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Bookmarks().Add("https://kept.example/", "Kept"); err != nil {
		t.Fatal(err)
	}
	priv := OpenPrivate(p.Prefs().Get(), nil)
	priv.ShareBookmarks(p)
	if !priv.BookmarksShared() || p.BookmarksShared() {
		t.Fatal("BookmarksShared")
	}
	if _, ok := priv.Bookmarks().Find("https://kept.example/"); !ok {
		t.Error("the private profile does not see the regular bookmarks")
	}
	if _, err := priv.Bookmarks().Add("https://added.example/", "Added privately"); err != nil {
		t.Fatal(err)
	}
	if err := priv.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Bookmarks().Add("https://after.example/", "After"); err != nil {
		t.Fatalf("regular bookmarks closed with the private profile: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	for _, u := range []string{"https://kept.example/", "https://added.example/", "https://after.example/"} {
		if _, ok := p2.Bookmarks().Find(u); !ok {
			t.Errorf("bookmark %s not saved", u)
		}
	}
	// only a private profile shares, and only a regular profile's
	q := OpenInMemory()
	q.ShareBookmarks(p2)
	other := OpenPrivate(DefaultPrefs(), nil)
	other.ShareBookmarks(priv)
	if q.BookmarksShared() || other.BookmarksShared() {
		t.Error("ShareBookmarks applied to a non-private profile or from a private one")
	}
}

// A linked private profile (LinkRegular) takes the regular profile's
// settings sections and follows its global settings, site settings and
// feature sections; its own per-site state (site settings made in the
// private window, permission and muted-site sections) never goes back
// and is not overwritten; Close ends the link.
func TestPrivateLinkFollowsRegular(t *testing.T) {
	p, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	rp := p.Prefs()
	_ = rp.SetExtra("toolbar", []byte(`{"hidden":["star"]}`))
	_ = rp.SetExtra("notificationPermissions", []byte(`{"https://n.example":"allow"}`))
	priv := OpenPrivate(rp.Get(), rp.Sites())
	priv.LinkRegular(p)
	pp := priv.Prefs()
	if priv.RegularProfile() != p || p.RegularProfile() != nil || !priv.BookmarksShared() {
		t.Fatal("RegularProfile / bookmarks link")
	}
	if string(pp.Extra("toolbar")) != `{"hidden":["star"]}` || pp.Extra("notificationPermissions") != nil {
		t.Errorf("sections at link time: toolbar %s, notifications %s", pp.Extra("toolbar"), pp.Extra("notificationPermissions"))
	}
	// the private window's own per-site state
	_ = pp.SetSite("https://private.example/", SiteSettings{Images: ToggleBlock})
	_ = pp.SetExtra("mediaPermissions", []byte(`{"private":1}`))
	_ = pp.Update(func(x *Prefs) { x.ForcedDark = true })

	// regular changes are followed
	_ = rp.Update(func(x *Prefs) { x.Theme = ThemeDark; x.SearchEngine = "duckduckgo" })
	if g := pp.Get(); g.Theme != ThemeDark || g.SearchEngine != "duckduckgo" {
		t.Errorf("global settings not followed: %+v", g)
	}
	_ = rp.SetSite("https://js.example/", SiteSettings{JavaScript: ToggleBlock})
	if ss, ok := pp.Site("js.example"); !ok || ss.JavaScript != ToggleBlock {
		t.Errorf("site setting not followed: %+v %v", ss, ok)
	}
	_ = rp.RemoveSite("js.example")
	if _, ok := pp.Site("js.example"); ok {
		t.Error("site removal not followed")
	}
	_ = rp.SetExtra("reader", []byte(`{"theme":"sepia"}`))
	if string(pp.Extra("reader")) != `{"theme":"sepia"}` {
		t.Error("feature section not followed")
	}
	_ = rp.SetExtra("mediaPermissions", []byte(`{"regular":1}`))
	_ = rp.SetExtra("mutedSites", []byte(`["a.example"]`))
	if string(pp.Extra("mediaPermissions")) != `{"private":1}` || pp.Extra("mutedSites") != nil {
		t.Errorf("per-site sections copied: media %s muted %s", pp.Extra("mediaPermissions"), pp.Extra("mutedSites"))
	}
	if _, ok := pp.Site("private.example"); !ok {
		t.Error("the private site setting was lost")
	}
	// nothing goes back
	if _, ok := rp.Site("private.example"); ok || rp.Get().ForcedDark || string(rp.Extra("mediaPermissions")) != `{"regular":1}` {
		t.Error("private state reached the regular profile")
	}
	// Close ends the link
	priv.Close()
	_ = rp.Update(func(x *Prefs) { x.Theme = ThemeLight })
	if pp.Get().Theme == ThemeLight {
		t.Error("a closed private profile still follows")
	}
	if _, err := p.Bookmarks().Add("https://still.example/", "x"); err != nil {
		t.Errorf("regular bookmarks closed with the private profile: %v", err)
	}
}
