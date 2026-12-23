package profile

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBookmarkFolders(t *testing.T) {
	dir := t.TempDir()
	p := open(t, dir)
	bm := p.Bookmarks()
	if f := bm.Folders(); len(f) != 2 || f[0].ID != BarFolderID || f[1].ID != OtherFolderID {
		t.Fatalf("roots: %+v", f)
	}
	work, err := bm.AddFolder(BarFolderID, -1, "Work")
	if err != nil {
		t.Fatal(err)
	}
	docs, _ := bm.AddFolder(work.ID, -1, "Docs")
	a, _ := bm.AddIn(docs.ID, -1, "https://a.example/", "A")
	bb, _ := bm.AddIn(BarFolderID, 0, "https://b.example/", "B")
	c, _ := bm.Add("https://c.example/", "C") // last folder used: BarFolderID
	if kids := bm.Children(BarFolderID); len(kids) != 3 || kids[0].ID != bb.ID || kids[1].ID != work.ID || kids[2].ID != c.ID {
		t.Fatalf("bar children: %+v", kids)
	}
	if got := bm.Path(a.ID); got != "Bookmarks bar / Work / Docs" {
		t.Errorf("path %q", got)
	}
	if err := bm.Move(work.ID, docs.ID, -1); err == nil {
		t.Error("moved a folder into its own subfolder")
	}
	if err := bm.Move(BarFolderID, OtherFolderID, -1); err == nil || bm.Remove(BarFolderID) {
		t.Error("moved or removed a root")
	}
	if err := bm.Move(c.ID, BarFolderID, 0); err != nil {
		t.Fatal(err)
	}
	if kids := bm.Children(BarFolderID); kids[0].ID != c.ID || kids[1].ID != bb.ID {
		t.Errorf("reorder: %+v", kids)
	}
	if err := bm.Update(work.ID, "", "Job"); err != nil {
		t.Fatal(err)
	}
	if err := bm.Update(work.ID, "", "  "); err == nil {
		t.Error("empty folder name accepted")
	}
	if r := bm.Search("a.EXAMPLE", 0); len(r) != 1 || r[0].ID != a.ID {
		t.Errorf("search: %+v", r)
	}
	if bm.Len() != 3 || len(bm.List()) != 3 {
		t.Errorf("len %d", bm.Len())
	}
	gen := bm.Gen()
	p.Close()

	p = open(t, dir)
	bm = p.Bookmarks()
	if bm.Gen() == 0 || len(bm.All()) != 7 {
		t.Fatalf("reload: %+v", bm.All())
	}
	if got := bm.Path(a.ID); got != "Bookmarks bar / Job / Docs" {
		t.Errorf("path after reload %q", got)
	}
	if !bm.Remove(work.ID) {
		t.Fatal("remove folder")
	}
	if _, ok := bm.Get(a.ID); ok || bm.Len() != 2 {
		t.Errorf("folder contents not removed: %+v", bm.All())
	}
	_ = gen
	p.Close()
}

func TestBookmarkDepthLimit(t *testing.T) {
	bm := OpenInMemory().Bookmarks()
	parent := OtherFolderID
	var ids []int64
	for i := 0; i < MaxBookmarkDepth+5; i++ {
		f, err := bm.AddFolder(parent, -1, fmt.Sprint("f", i))
		if err != nil {
			break
		}
		ids = append(ids, f.ID)
		parent = f.ID
	}
	if len(ids) != MaxBookmarkDepth {
		t.Fatalf("created %d nested folders", len(ids))
	}
	// moving the whole chain under a folder would exceed the limit
	top, _ := bm.AddFolder(BarFolderID, -1, "top")
	if err := bm.Move(ids[0], top.ID, -1); err == nil {
		t.Error("move exceeded the depth limit")
	}
}

func TestBookmarksMigrateV1(t *testing.T) {
	dir := t.TempDir()
	v1 := `{"version":1,"bookmarks":[{"id":1,"url":"https://one.example/","title":"One","added":"2020-01-01T00:00:00Z"},{"id":2,"url":"https://two.example/","title":"Two"},{"id":7,"url":"","title":"bad"}]}`
	if err := os.WriteFile(filepath.Join(dir, "bookmarks.json"), []byte(v1), 0o600); err != nil {
		t.Fatal(err)
	}
	p := open(t, dir)
	bm := p.Bookmarks()
	kids := bm.Children(BarFolderID)
	if len(kids) != 2 || kids[0].URL != "https://one.example/" || kids[1].Title != "Two" || kids[0].ID <= OtherFolderID {
		t.Fatalf("migrated: %+v", bm.All())
	}
	if !kids[0].Added.Equal(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("added date lost: %v", kids[0].Added)
	}
	p.Close()
	bak, err := os.ReadFile(filepath.Join(dir, "bookmarks.json.v1.bak"))
	if err != nil || string(bak) != v1 {
		t.Errorf("backup: %v %q", err, bak)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "bookmarks.json"))
	if !bytes.Contains(data, []byte(`"version":2`)) {
		t.Errorf("not rewritten as v2: %s", data)
	}
	p = open(t, dir)
	defer p.Close()
	if n := len(p.Bookmarks().Children(BarFolderID)); n != 2 {
		t.Errorf("after reopen: %d", n)
	}
}

func TestBookmarksV2Repair(t *testing.T) {
	// cycles, missing parents, a URL "folder", duplicate IDs, roots with
	// bogus fields
	v2 := `{"version":2,"bookmarks":[
	{"id":1,"title":"hacked root","folder":false,"url":"https://x/"},
	{"id":10,"title":"A","folder":true,"parent":11},
	{"id":11,"title":"B","folder":true,"parent":10},
	{"id":12,"url":"https://in-cycle.example/","title":"c","parent":10},
	{"id":13,"url":"https://orphan.example/","title":"o","parent":999},
	{"id":14,"url":"https://child-of-url.example/","title":"u","parent":13},
	{"id":13,"url":"https://dup.example/","title":"dup","parent":1},
	{"id":15,"folder":true,"url":"https://ignored/","title":"F","parent":1}]}`
	_, path := writeState(t, "bookmarks.json", []byte(v2))
	b := openBookmarks(path)
	b.path = ""
	all := b.All()
	byID := map[int64]Bookmark{}
	for _, x := range all {
		byID[x.ID] = x
	}
	if r := byID[BarFolderID]; !r.Folder || r.Parent != 0 || r.URL != "" {
		t.Errorf("root not restored: %+v", r)
	}
	if byID[13].URL != "https://orphan.example/" || byID[13].Parent != OtherFolderID {
		t.Errorf("orphan: %+v", byID[13])
	}
	if byID[14].Parent != OtherFolderID {
		t.Errorf("child of a URL bookmark: %+v", byID[14])
	}
	if byID[15].URL != "" || byID[15].Parent != BarFolderID {
		t.Errorf("folder with url: %+v", byID[15])
	}
	// every chain reaches a root
	for _, x := range all {
		id, n := x.ID, 0
		for ; id != 0 && n < 100; n++ {
			id = byID[id].Parent
		}
		if n >= 100 {
			t.Errorf("cycle left at %d", x.ID)
		}
	}
	if len(b.Folders()) < 4 {
		t.Errorf("folders: %+v", b.Folders())
	}
}

const sampleNetscape = `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<!-- This is an automatically generated file. -->
<META HTTP-EQUIV="Content-Type" CONTENT="text/html; charset=UTF-8">
<TITLE>Bookmarks</TITLE>
<H1>Bookmarks Menu</H1>
<DL><p>
    <DT><H3 ADD_DATE="1600000000" LAST_MODIFIED="1600000001" PERSONAL_TOOLBAR_FOLDER="true">Bookmarks Toolbar</H3>
    <DL><p>
        <DT><A HREF="https://news.example/" ADD_DATE="1600000002" ICON="data:image/png;base64,AAAA">News &amp; Views</A>
        <DT><H3>Dev</H3>
        <DD>A description
        <DL><p>
            <DT><A HREF="https://go.dev/doc/?a=1&amp;b=2">Go &lt;docs&gt;</A>
            <DT><A HREF="javascript:alert(1)">Bookmarklet</A>
        </DL><p>
    </DL><p>
    <DT><A HREF="https://other.example/" ADD_DATE="1600000003">Other one</A>
    <HR>
    <DT><H3>Empty</H3>
    <DL><p>
    </DL><p>
</DL><p>
`

func TestImportNetscape(t *testing.T) {
	bm := OpenInMemory().Bookmarks()
	st, err := bm.ImportHTML(strings.NewReader(sampleNetscape))
	if err != nil {
		t.Fatal(err)
	}
	if st.Bookmarks != 3 || st.Folders != 2 || st.Skipped != 1 || st.Folder != 0 {
		t.Errorf("stats %+v", st)
	}
	bar := bm.Children(BarFolderID)
	if len(bar) != 2 || bar[0].Title != "News & Views" || bar[0].URL != "https://news.example/" || !bar[1].Folder || bar[1].Title != "Dev" {
		t.Fatalf("bar: %+v", bar)
	}
	if bar[0].Added.Unix() != 1600000002 {
		t.Errorf("add date %v", bar[0].Added)
	}
	dev := bm.Children(bar[1].ID)
	if len(dev) != 1 || dev[0].URL != "https://go.dev/doc/?a=1&b=2" || dev[0].Title != "Go <docs>" {
		t.Errorf("dev: %+v", dev)
	}
	other := bm.Children(OtherFolderID)
	if len(other) != 2 || other[0].Title != "Other one" || !other[1].Folder {
		t.Errorf("other: %+v", other)
	}
	// a second import into a non-empty profile goes into "Imported"
	st2, err := bm.ImportHTML(strings.NewReader(sampleNetscape))
	if err != nil || st2.Folder == 0 || st2.Bookmarks != 3 {
		t.Fatalf("second import %+v %v", st2, err)
	}
	if f, _ := bm.Get(st2.Folder); f.Title != "Imported" || f.Parent != OtherFolderID {
		t.Errorf("import folder %+v", f)
	}
	if got := bm.Path(bm.Children(st2.Folder)[0].ID); got != "Other bookmarks / Imported / Bookmarks Toolbar" {
		t.Errorf("imported toolbar path %q", got)
	}
}

func TestExportImportRoundTrip(t *testing.T) {
	src := OpenInMemory().Bookmarks()
	f, _ := src.AddFolder(BarFolderID, -1, `Work "<&>"`)
	src.AddIn(f.ID, -1, "https://w.example/?q=a&b=<c>", `T"1'<b>`)
	src.AddIn(BarFolderID, -1, "https://bar.example/", "Bar ü 日本")
	g, _ := src.AddFolder(OtherFolderID, -1, "Nested")
	h, _ := src.AddFolder(g.ID, -1, "Deeper")
	src.AddIn(h.ID, -1, "file:///tmp/x.html", "")
	src.AddIn(OtherFolderID, -1, "http://o.example/", "O")
	var buf bytes.Buffer
	if err := src.ExportHTML(&buf); err != nil {
		t.Fatal(err)
	}
	dst := OpenInMemory().Bookmarks()
	st, err := dst.ImportHTML(&buf)
	if err != nil || st.Skipped != 0 {
		t.Fatalf("%+v %v\n%s", st, err, buf.String())
	}
	dump := func(b *Bookmarks) string {
		var sb strings.Builder
		var walk func(id int64, d int)
		walk = func(id int64, d int) {
			for _, x := range b.Children(id) {
				fmt.Fprintf(&sb, "%s%v|%s|%s|%d\n", strings.Repeat(" ", d), x.Folder, x.Title, x.URL, x.Added.Unix())
				walk(x.ID, d+1)
			}
		}
		walk(BarFolderID, 0)
		sb.WriteString("--\n")
		walk(OtherFolderID, 0)
		return sb.String()
	}
	if a, b := dump(src), dump(dst); a != b {
		t.Errorf("round trip differs:\n%s\nvs\n%s", a, b)
	}
}

func TestImportHostile(t *testing.T) {
	cases := map[string]string{
		"deep folders":    strings.Repeat("<DT><H3>f</H3><DL><p>", 5000) + `<DT><A HREF="https://deep.example/">d</A>` + strings.Repeat("</DL>", 5000),
		"anonymous lists": strings.Repeat("<DL>", 100000) + `<A HREF="https://x.example/">x</A>`,
		"unterminated":    `<DL><DT><A HREF="https://x.example/` + strings.Repeat("a", 100000),
		"open comment":    `<DL><!-- ` + strings.Repeat("x", 1000),
		"huge title":      `<DL><DT><A HREF="https://t.example/">` + strings.Repeat("&amp;", 200000) + `</A>`,
		"many attrs":      `<DL><DT><A ` + strings.Repeat(`x=1 `, 3000) + `HREF="https://a.example/">a</A>`,
		"lt soup":         strings.Repeat("<<<>>>", 50000),
		"unclosed":        `<DT><H3>never closed`,
		"nul in url":      "<A HREF=\"https://a\x00b/\">n</A>",
		"close first":     strings.Repeat("</DL>", 1000) + `<A HREF="https://ok.example/">ok</A>`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			bm := OpenInMemory().Bookmarks()
			start := time.Now()
			st, err := bm.ImportHTML(strings.NewReader(in))
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("took %v", d)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range bm.All() {
				if len(x.Title) > maxBookmarkTitle || len(x.URL) > maxBookmarkURL {
					t.Errorf("limits: %d %d", len(x.Title), len(x.URL))
				}
				if !x.Folder && x.Parent != 0 && !importableURL(x.URL) {
					t.Errorf("bad url %q", x.URL)
				}
			}
			for _, f := range bm.Folders() {
				if f.Depth > MaxBookmarkDepth {
					t.Errorf("depth %d", f.Depth)
				}
			}
			_ = st
		})
	}
	// over the size limit
	bm := OpenInMemory().Bookmarks()
	if _, err := bm.ImportHTML(bytes.NewReader(make([]byte, MaxImportBytes+1))); err != ErrImportTooLarge {
		t.Errorf("size limit: %v", err)
	}
	// the deep case keeps its bookmark (flattened)
	bm = OpenInMemory().Bookmarks()
	bm.ImportHTML(strings.NewReader(strings.Repeat("<DT><H3>f</H3><DL><p>", 100) + `<DT><A HREF="https://deep.example/">d</A>`))
	if _, ok := bm.Find("https://deep.example/"); !ok {
		t.Error("deep bookmark lost")
	}
}

func TestImportItemLimit(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	bm := OpenInMemory().Bookmarks()
	var sb strings.Builder
	sb.WriteString("<DL>")
	for i := 0; i < MaxBookmarks+50; i++ {
		fmt.Fprintf(&sb, `<DT><A HREF="https://e.example/%d">%d</A>`, i, i)
	}
	st, err := bm.ImportHTML(strings.NewReader(sb.String()))
	if err != nil || bm.Len() != MaxBookmarks || st.Skipped != 50 {
		t.Errorf("limit: len %d %+v %v", bm.Len(), st, err)
	}
	if _, err := bm.Add("https://more.example/", "m"); err != ErrTooManyBookmarks {
		t.Errorf("add past the limit: %v", err)
	}
}

func FuzzBookmarksImport(f *testing.F) {
	f.Add([]byte(sampleNetscape))
	f.Add([]byte(`<DL><DT><H3 PERSONAL_TOOLBAR_FOLDER=true>t</H3><DL><DT><A HREF='https://a/'>a</A></DL></DL>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		bm := OpenInMemory().Bookmarks()
		bm.Add("https://pre.example/", "p")
		bm.ImportHTML(bytes.NewReader(data))
		bm.ImportHTML(bytes.NewReader(data))
		for _, fi := range bm.Folders() {
			if fi.Depth > MaxBookmarkDepth {
				t.Fatalf("depth %d", fi.Depth)
			}
		}
		var buf bytes.Buffer
		bm.ExportHTML(&buf)
		n := bm.Len()
		dst := OpenInMemory().Bookmarks()
		dst.ImportHTML(&buf)
		if dst.Len() != n {
			t.Fatalf("round trip %d -> %d", n, dst.Len())
		}
	})
}
