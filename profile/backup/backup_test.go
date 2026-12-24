package backup

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"browser/profile"
	"browser/profile/vault"
)

type memFilters struct {
	rules  string
	styles map[string]string
}

func (m *memFilters) UserRules() string             { return m.rules }
func (m *memFilters) SetUserRules(t string) error   { m.rules = t; return nil }
func (m *memFilters) UserStyles() map[string]string { return m.styles }
func (m *memFilters) ImportUserStyles(s map[string]string, replace bool) (int, error) {
	if replace || m.styles == nil {
		m.styles = map[string]string{}
	}
	for k, v := range s {
		m.styles[k] = v
	}
	return len(s), nil
}

func openProfile(t *testing.T) *profile.Profile {
	t.Helper()
	p, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

const pass = "correct horse battery"

func fill(t *testing.T, p *profile.Profile, v *vault.Vault, f *memFilters) {
	t.Helper()
	bm := p.Bookmarks()
	if _, err := bm.AddIn(profile.BarFolderID, -1, "https://bar.example/", "Bar"); err != nil {
		t.Fatal(err)
	}
	dir, err := bm.AddFolder(profile.OtherFolderID, -1, "Work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bm.AddIn(dir.ID, -1, "https://work.example/", "Work site"); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	p.History().Add("https://a.example/", "A", t0)
	p.History().Add("https://b.example/", "B", t0.Add(time.Hour))
	if err := v.SaveLogin("https://login.example", "me", "s3cret", false); err != nil {
		t.Fatal(err)
	}
	if err := v.Never("https://never.example"); err != nil {
		t.Fatal(err)
	}
	if err := p.Prefs().Update(func(pr *profile.Prefs) { pr.Theme = profile.ThemeDark; pr.DownloadDir = "/src/dl" }); err != nil {
		t.Fatal(err)
	}
	if err := p.Prefs().SetSite("js.example", profile.SiteSettings{JavaScript: profile.ToggleAllow}); err != nil {
		t.Fatal(err)
	}
	if err := p.Prefs().SetExtra("featureX", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	f.rules = "||ads.example^\nexample.com##.banner"
	f.styles = map[string]string{"example.com": "body{color:red}"}
}

func TestRoundTripMergeAndReplace(t *testing.T) {
	src := openProfile(t)
	sv := vault.OpenMemory(vault.Options{})
	sf := &memFilters{}
	fill(t, src, sv, sf)

	var buf bytes.Buffer
	data, err := Collect(Sources{Profile: src, Vault: sv, Filters: sf}, All())
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(data, pass, MinIterations)
	if err != nil {
		t.Fatal(err)
	}
	buf.Write(sealed)

	if _, err := OpenBytes(sealed, "wrong passphrase"); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	b, err := Open(&buf, pass)
	if err != nil {
		t.Fatal(err)
	}
	s := b.Summary()
	if s.Bookmarks != 2 || s.Folders != 1 || s.Visits != 2 || s.Logins != 1 || s.NeverSave != 1 ||
		s.Sites != 1 || s.JavaScriptSites != 1 || s.Sections != 1 || s.FilterLines != 2 || s.UserStyles != 1 || s.Has != All() {
		t.Fatalf("summary %+v", s)
	}

	// merge into a profile with its own data
	dst := openProfile(t)
	dv := vault.OpenMemory(vault.Options{})
	df := &memFilters{rules: "||other.example^"}
	if _, err := dst.Bookmarks().AddIn(profile.BarFolderID, -1, "https://bar.example/", "Bar (mine)"); err != nil {
		t.Fatal(err)
	}
	if err := dst.Prefs().Update(func(pr *profile.Prefs) { pr.DownloadDir = "/dst/dl" }); err != nil {
		t.Fatal(err)
	}
	if err := dst.Prefs().SetSite("mine.example", profile.SiteSettings{Images: profile.ToggleBlock}); err != nil {
		t.Fatal(err)
	}
	res := b.Apply(Sources{Profile: dst, Vault: dv, Filters: df}, All(), Merge)
	if len(res.Errors) > 0 {
		t.Fatal(res.Errors)
	}
	if res.Bookmarks.Bookmarks != 1 || res.Bookmarks.Existing != 1 || res.Bookmarks.Folders != 1 {
		t.Fatalf("bookmarks %+v", res.Bookmarks)
	}
	if dst.Bookmarks().Len() != 2 {
		t.Fatalf("bookmarks after merge: %d", dst.Bookmarks().Len())
	}
	if _, ok := dst.Bookmarks().Find("https://work.example/"); !ok {
		t.Fatal("work bookmark missing")
	}
	if res.Visits != 2 || dst.History().Len() != 2 {
		t.Fatalf("visits %d %d", res.Visits, dst.History().Len())
	}
	if res.Passwords.Added != 1 || dv.Count() != 1 || !dv.IsNever("https://never.example") {
		t.Fatalf("passwords %+v", res.Passwords)
	}
	pr := dst.Prefs().Get()
	if pr.Theme != profile.ThemeDark || pr.DownloadDir != "/dst/dl" {
		t.Fatalf("prefs %+v", pr)
	}
	if _, ok := dst.Prefs().Site("mine.example"); !ok {
		t.Fatal("merge dropped an existing site")
	}
	if ss, _ := dst.Prefs().Site("js.example"); ss.JavaScript != profile.ToggleAllow {
		t.Fatal("JS choice not imported")
	}
	if string(dst.Prefs().Extra("featureX")) != `{"a":1}` {
		t.Fatalf("extra %q", dst.Prefs().Extra("featureX"))
	}
	if df.rules != "||other.example^\n||ads.example^\nexample.com##.banner" {
		t.Fatalf("filters %q", df.rules)
	}
	if df.styles["example.com"] != "body{color:red}" {
		t.Fatal("styles")
	}

	// merging again adds nothing
	res = b.Apply(Sources{Profile: dst, Vault: dv, Filters: df}, All(), Merge)
	if res.Bookmarks.Bookmarks != 0 || res.Bookmarks.Folders != 0 || res.Visits != 0 || res.Passwords.Added != 0 || res.Passwords.Unchanged != 1 {
		t.Fatalf("second merge %+v", res)
	}

	// replace
	res = b.Apply(Sources{Profile: dst, Vault: dv, Filters: df}, All(), Replace)
	if len(res.Errors) > 0 {
		t.Fatal(res.Errors)
	}
	if _, ok := dst.Prefs().Site("mine.example"); ok {
		t.Fatal("replace kept a site")
	}
	if df.rules != sf.rules {
		t.Fatalf("replace filters %q", df.rules)
	}
	all := dst.Bookmarks().All()
	if len(all) != 5 { // 2 roots, folder, 2 bookmarks
		t.Fatalf("replace bookmarks %+v", all)
	}
	if bm, _ := dst.Bookmarks().Find("https://bar.example/"); bm.Title != "Bar" {
		t.Fatalf("replace kept own bookmark %+v", bm)
	}

	// the files on disk agree after reopening
	dir := dst.Dir()
	dst.Close()
	re, err := profile.Open(profile.Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.Bookmarks().Len() != 2 || re.History().Len() != 2 || re.Prefs().Get().Theme != profile.ThemeDark {
		t.Fatalf("reopened: %d bookmarks, %d visits", re.Bookmarks().Len(), re.History().Len())
	}
}

func TestSelectionAndLockedVault(t *testing.T) {
	src := openProfile(t)
	sv := vault.OpenMemory(vault.Options{})
	sf := &memFilters{}
	fill(t, src, sv, sf)
	c, err := Collect(Sources{Profile: src, Vault: sv, Filters: sf}, Selection{Bookmarks: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.History != nil || c.Passwords != nil || c.Settings != nil || c.Filters != nil || c.Bookmarks == nil {
		t.Fatalf("selection ignored: %+v", c)
	}
	dis := vault.OpenMemory(vault.Options{NoSave: true})
	if _, err := Collect(Sources{Vault: dis}, Selection{Passwords: true}); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("disabled vault: %v", err)
	}
}

func TestHeaderTamper(t *testing.T) {
	c := &Contents{Format: contentsFormat, Version: FormatVersion}
	sealed, err := Seal(c, pass, MinIterations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBytes(sealed, pass); err != nil {
		t.Fatal(err)
	}
	for i := range HeaderSize {
		if i >= 12 && i < 16 {
			continue // iteration count: covered below (it would only slow the test)
		}
		bad := append([]byte(nil), sealed...)
		bad[i] ^= 0x01
		if _, err := OpenBytes(bad, pass); err == nil {
			t.Fatalf("header byte %d: tampering not detected", i)
		}
	}
	bad := append([]byte(nil), sealed...)
	binary.BigEndian.PutUint32(bad[12:], MinIterations+1)
	if _, err := OpenBytes(bad, pass); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("iterations: %v", err)
	}
	binary.BigEndian.PutUint32(bad[12:], MaxIterations+1)
	if _, err := OpenBytes(bad, pass); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("iterations over max: %v", err)
	}
	bad = append([]byte(nil), sealed...)
	binary.BigEndian.PutUint16(bad[8:], 2)
	if _, err := OpenBytes(bad, pass); !errors.Is(err, ErrVersion) {
		t.Fatalf("version: %v", err)
	}
	if _, err := OpenBytes([]byte("<!DOCTYPE html>"), pass); !errors.Is(err, ErrNotBackup) {
		t.Fatalf("not a backup: %v", err)
	}
	bad = append([]byte(nil), sealed...)
	bad[len(bad)-1] ^= 1
	if _, err := OpenBytes(bad, pass); !errors.Is(err, ErrPassphrase) {
		t.Fatalf("body: %v", err)
	}
	if _, err := OpenBytes(sealed[:HeaderSize+10], pass); err == nil {
		t.Fatal("truncated file accepted")
	}
}

func TestPassphraseNormalization(t *testing.T) {
	c := &Contents{Format: contentsFormat, Version: FormatVersion}
	sealed, err := Seal(c, "caf\u00e9 au lait!", MinIterations) // NFC
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBytes(sealed, "cafe\u0301 au lait!"); err != nil { // NFD
		t.Fatalf("NFD passphrase: %v", err)
	}
}

func TestCheckPassphrase(t *testing.T) {
	if CheckPassphrase("short", "short") != ErrWeakPassphrase {
		t.Fatal("short accepted")
	}
	if CheckPassphrase("long enough pass", "long enough pasz") != ErrMismatch {
		t.Fatal("mismatch accepted")
	}
	if CheckPassphrase("long enough pass", "long enough pass") != nil {
		t.Fatal("good passphrase refused")
	}
}

func TestStrictParsing(t *testing.T) {
	for _, doc := range []string{
		`{"format":"browser-go-profile","version":1,"extra":1}`,
		`{"format":"browser-go-profile","version":1} {}`,
		`{"format":"other","version":1}`,
		`{"format":"browser-go-profile","version":0}`,
		`{"format":"browser-go-profile","version":1,"settings":[1,2]}`,
		`[]`,
		``,
	} {
		if _, err := parseContents([]byte(doc)); err == nil {
			t.Errorf("accepted %s", doc)
		}
	}
	if _, err := parseContents([]byte(`{"format":"browser-go-profile","version":2}`)); !errors.Is(err, ErrVersion) {
		t.Errorf("newer version: %v", err)
	}
	big := `{"format":"browser-go-profile","version":1,"filters":{"myFilters":"` + strings.Repeat("a", maxFilterBytes+1) + `"}}`
	if _, err := parseContents([]byte(big)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big filters: %v", err)
	}
	if _, err := parseContents([]byte(`{"format":"browser-go-profile","version":1}`)); err != nil {
		t.Errorf("empty pre-rename backup: %v", err)
	}
	if _, err := parseContents([]byte(`{"format":"ombrine-profile","version":1}`)); err != nil {
		t.Errorf("empty backup: %v", err)
	}
	if _, err := parseContents([]byte(`{"format":"other-profile","version":1}`)); !errors.Is(err, ErrCorrupt) {
		t.Errorf("foreign format: %v", err)
	}
}

// A decompression bomb is cut at MaxPlainBytes.
func TestDecompressionBound(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates MaxPlainBytes")
	}
	var z bytes.Buffer
	w, _ := flate.NewWriter(&z, flate.BestSpeed)
	chunk := make([]byte, 1<<20)
	for range MaxPlainBytes/len(chunk) + 2 {
		w.Write(chunk)
	}
	w.Close()
	if _, err := decode(z.Bytes()); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("bomb: %v", err)
	}
}

func TestMergeLines(t *testing.T) {
	if got := mergeLines("", "a\n\nb\na"); got != "a\nb" {
		t.Fatalf("%q", got)
	}
	if got := mergeLines("a\n", "b\n a "); got != "a\nb" {
		t.Fatalf("%q", got)
	}
}
