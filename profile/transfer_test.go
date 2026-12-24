package profile

import (
	"testing"
	"time"
)

func TestImportVisitsMergeOrderAndCap(t *testing.T) {
	h := OpenInMemory().History()
	t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	h.Add("https://b/", "B", t0.Add(2*time.Hour))
	h.MarkTyped("https://b/")
	h.Add("https://b/", "B", t0.Add(3*time.Hour))
	n := h.ImportVisits([]Visit{
		{URL: "https://c/", Title: "C", Time: t0.Add(4 * time.Hour)},
		{URL: "https://a/", Title: "A", Time: t0.Add(time.Hour)},
		{URL: "https://b/", Title: "dup", Time: t0.Add(2 * time.Hour)}, // already there
		{URL: "", Time: t0},
		{URL: "https://zero/"},
	}, false)
	if n != 2 {
		t.Fatalf("added %d", n)
	}
	vs := h.Visits()
	var urls []string
	for _, v := range vs {
		urls = append(urls, v.URL)
	}
	if len(vs) != 4 || vs[0].URL != "https://a/" || vs[3].URL != "https://c/" {
		t.Fatalf("order %v", urls)
	}
	for i := 1; i < len(vs); i++ {
		if vs[i].Time.Before(vs[i-1].Time) {
			t.Fatalf("not sorted: %v", urls)
		}
	}
	if s := h.Search("a", 10); len(s) == 0 {
		t.Fatal("index not rebuilt")
	}
	if n := h.ImportVisits([]Visit{{URL: "https://x/", Time: t0}}, true); n != 1 || h.Len() != 1 {
		t.Fatalf("replace: %d %d", n, h.Len())
	}
}

func TestImportBookmarksMergeNested(t *testing.T) {
	b := OpenInMemory().Bookmarks()
	f, _ := b.AddFolder(OtherFolderID, -1, "A")
	b.AddIn(f.ID, -1, "https://1/", "1")
	src := []Bookmark{
		{ID: 10, Title: "A", Parent: OtherFolderID, Folder: true},
		{ID: 11, Title: "B", Parent: 10, Folder: true},
		{ID: 12, URL: "https://2/", Title: "2", Parent: 11},
		{ID: 13, URL: "https://1/", Title: "1 again", Parent: 10},
		{ID: 14, URL: "https://bar/", Title: "bar", Parent: BarFolderID},
		{ID: 15, URL: "", Title: "no url", Parent: BarFolderID}, // invalid
	}
	if bm, fo := CountBookmarks(src); bm != 3 || fo != 2 {
		t.Fatalf("count %d %d", bm, fo)
	}
	st, err := b.ImportBookmarks(src, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Bookmarks != 2 || st.Folders != 1 || st.Existing != 1 || st.Skipped != 1 {
		t.Fatalf("%+v", st)
	}
	if b.Path(mustFind(t, b, "https://2/").Parent) != "Other bookmarks / A / B" {
		t.Fatalf("path %q", b.Path(mustFind(t, b, "https://2/").Parent))
	}
	if mustFind(t, b, "https://bar/").Parent != BarFolderID {
		t.Fatal("bar bookmark misplaced")
	}
}

func mustFind(t *testing.T, b *Bookmarks, u string) Bookmark {
	t.Helper()
	bm, ok := b.Find(u)
	if !ok {
		t.Fatalf("%s missing", u)
	}
	return bm
}

func TestImportPrefsDocument(t *testing.T) {
	src := NewMemoryPrefs(DefaultPrefs())
	src.Update(func(p *Prefs) { p.Theme = ThemeLight; p.JavaScript = false; p.DownloadDir = "/x" })
	src.SetSite("a.example", SiteSettings{JavaScript: ToggleAllow})
	src.SetExtra("feat", []byte(`[1]`))
	doc := src.PrefsDocument()
	info, err := ParsePrefsDocument(doc)
	if err != nil || info.Sites != 1 || info.JavaScript != 1 || info.Sections != 1 || info.Prefs.Theme != ThemeLight {
		t.Fatalf("%+v %v", info, err)
	}

	dst := NewMemoryPrefs(DefaultPrefs())
	dst.SetSite("b.example", SiteSettings{Images: ToggleBlock})
	var sites, extras, global int
	dst.Subscribe(func(c PrefsChange) {
		switch {
		case c.Site != "":
			sites++
		case c.Extra != "":
			extras++
		default:
			global++
		}
	})
	if err := dst.ImportPrefsDocument(doc, false); err != nil {
		t.Fatal(err)
	}
	p := dst.Get()
	if p.Theme != ThemeLight || p.JavaScript || !p.JavaScriptSet || p.DownloadDir != "" {
		t.Fatalf("%+v", p)
	}
	if len(dst.Sites()) != 2 || sites != 1 || extras != 1 || global != 1 {
		t.Fatalf("sites %v notifications %d %d %d", dst.Sites(), sites, extras, global)
	}
	if err := dst.ImportPrefsDocument(doc, true); err != nil {
		t.Fatal(err)
	}
	if len(dst.Sites()) != 1 {
		t.Fatalf("replace kept sites: %v", dst.Sites())
	}
	for _, bad := range []string{`[]`, `nope`, ``} {
		if dst.ImportPrefsDocument([]byte(bad), false) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
