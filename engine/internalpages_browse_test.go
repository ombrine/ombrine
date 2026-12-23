package engine

import (
	"context"
	"fmt"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/profile"
)

// navFrom navigates the page as if a link or form on the current
// document had been followed (the document is the initiator).
func navFrom(tp *testPage, u string) {
	tp.t.Helper()
	tp.do(func(d *Doc) { d.ds.navigate(navRequest{url: u, initiator: d.ds.url, source: d.ds}) })
	tp.idle()
}

// hrefsWith returns the href of every link containing all parts.
func hrefsWith(tp *testPage, parts ...string) []string {
	var out []string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("a") {
				h := n.GetAttr("href")
				ok := true
				for _, p := range parts {
					if !strings.Contains(h, p) {
						ok = false
					}
				}
				if ok {
					out = append(out, h)
				}
			}
			return true
		})
	})
	return out
}

func hrefWith(tp *testPage, parts ...string) string {
	tp.t.Helper()
	hs := hrefsWith(tp, parts...)
	if len(hs) == 0 {
		tp.t.Fatalf("no link with %q in %q", parts, docText(tp))
	}
	return hs[0]
}

// inputValues returns the values of the inputs named name.
func inputValues(tp *testPage, name string) []string {
	var out []string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("input") && n.GetAttr("name") == name {
				out = append(out, n.GetAttr("value"))
			}
			return true
		})
	})
	return out
}

func pageToken(tp *testPage) string {
	tp.t.Helper()
	ts := inputValues(tp, "token")
	if len(ts) == 0 || len(ts[0]) != 32 {
		tp.t.Fatalf("no action token on the page: %q", docText(tp))
	}
	return ts[0]
}

func noScripts(t *testing.T, tp *testPage) {
	t.Helper()
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("script") {
				t.Errorf("script element in %s", d.URL())
			}
			if h := n.GetAttr("href"); strings.HasPrefix(strings.ToLower(strings.TrimSpace(h)), "javascript:") {
				t.Errorf("javascript: link %q in %s", h, d.URL())
			}
			return true
		})
	})
}

func countVisits(h *profile.History, u string) int {
	n := 0
	for _, v := range h.Visits() {
		if v.URL == u {
			n++
		}
	}
	return n
}

func atDay(daysAgo, hour, min int) time.Time {
	y, m, d := time.Now().Date()
	return time.Date(y, m, d-daysAgo, hour, min, 0, 0, time.Local)
}

func historyFixture(h *profile.History) {
	// oldest first, as visits are recorded
	h.Add("https://b.example/old", "B old", atDay(3, 8, 0))
	h.Add("https://a.example/1", "A one", atDay(1, 9, 0))
	h.Add("https://sub.a.example/2", "Sub two", atDay(1, 9, 30))
	h.Add("https://b.example/x", "B x", atDay(1, 11, 15))
	h.Add("https://a.example/1", "A one <script>alert(1)</script>", atDay(0, 10, 5))
}

func TestHistoryPageDaysAndActions(t *testing.T) {
	s := newServer(t, map[string]string{"/w": `<title>web</title><body>web</body>`})
	prof := profile.OpenInMemory()
	h := prof.History()
	historyFixture(h)
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:history")
	txt := docText(tp)
	for _, want := range []string{
		"Today – " + atDay(0, 0, 0).Format("Monday, January 2, 2006"),
		"Yesterday – " + atDay(1, 0, 0).Format("Monday, January 2, 2006"),
		atDay(3, 0, 0).Format("Monday, January 2, 2006"),
		"10:05", "11:15", "A one <script>alert(1)</script>", "More from this site", "Delete this day",
	} {
		if !strings.Contains(txt, want) {
			t.Errorf("history page lacks %q: %q", want, txt)
		}
	}
	noScripts(t, tp)

	// per-row remove: today's row of a.example/1
	today := atDay(0, 0, 0).Format("2006-01-02")
	rm := hrefWith(tp, "op=remove", url.QueryEscape("https://a.example/1"), "day="+today)
	// typed (browser-initiated): refused
	tp.load(rm)
	if countVisits(h, "https://a.example/1") != 2 || !strings.Contains(docText(tp), "expired") {
		t.Fatalf("typed remove URL acted: %d visits, %q", countVisits(h, "https://a.example/1"), docText(tp))
	}
	// from a web page: blocked by the navigation policy
	tp.load(s.URL + "/w")
	navFrom(tp, rm)
	if countVisits(h, "https://a.example/1") != 2 {
		t.Fatal("web page drove about:history")
	}
	h.Delete(s.URL + "/w")
	// from the page: only that day's visit goes
	tp.load("about:history")
	rm = hrefWith(tp, "op=remove", url.QueryEscape("https://a.example/1"), "day="+today)
	navFrom(tp, rm)
	if n := countVisits(h, "https://a.example/1"); n != 1 {
		t.Fatalf("remove from the page: %d visits of a.example/1 left, want 1 (yesterday's): %q", n, docText(tp))
	}
	if !strings.Contains(docText(tp), "Removed") {
		t.Errorf("no success message: %q", docText(tp))
	}
	// replaying the consumed token does nothing
	h.Add("https://a.example/1", "again", atDay(0, 10, 30))
	tp.load("about:history")
	navFrom(tp, rm)
	if countVisits(h, "https://a.example/1") != 2 {
		t.Fatal("consumed token reused")
	}

	// delete a day: yesterday
	yday := atDay(1, 0, 0).Format("2006-01-02")
	tp.load("about:history")
	navFrom(tp, hrefWith(tp, "op=delday", "day="+yday))
	for _, v := range h.Visits() {
		if sameDay(v.Time.Local(), atDay(1, 0, 0)) {
			t.Fatalf("visit of yesterday left after delday: %+v", v)
		}
	}
	if h.Len() != 2 { // today's a.example/1 and b.example/old
		t.Fatalf("delday removed other days: %+v", h.Visits())
	}

	// site view and "remove all from site" with confirmation
	h.Add("https://sub.a.example/2", "Sub two", atDay(0, 12, 0))
	h.Add("https://b.example/x", "B x", atDay(0, 12, 30))
	tp.load("about:history")
	tp.load(hrefWith(tp, "host=a.example"))
	txt = docText(tp)
	if !strings.Contains(txt, "Sub two") || strings.Contains(txt, "B x") || !strings.Contains(txt, "Remove all from a.example") {
		t.Fatalf("site view: %q", txt)
	}
	confirm := hrefWith(tp, "op=confirmhost")
	tp.load(confirm) // typed: refused
	if strings.Contains(docText(tp), "Remove all history from") {
		t.Fatal("typed confirm URL accepted")
	}
	tp.load("about:history?host=a.example")
	navFrom(tp, hrefWith(tp, "op=confirmhost"))
	if !strings.Contains(docText(tp), "Remove all history from a.example?") {
		t.Fatalf("no confirmation: %q", docText(tp))
	}
	if h.Len() != 4 {
		t.Fatal("visits removed before confirming")
	}
	navFrom(tp, "about:history?op=delhost&host=a.example&token="+pageToken(tp))
	for _, v := range h.Visits() {
		if hostMatch(profile.URLHost(v.URL), "a.example") {
			t.Fatalf("a.example visit left: %+v (%q)", v, docText(tp))
		}
	}
	if h.Len() != 2 {
		t.Fatalf("delhost removed other sites: %+v", h.Visits())
	}

	// delete selected (row numbers of the page that issued the token)
	tp.load("about:history")
	sels := inputValues(tp, "sel")
	if len(sels) != 2 {
		t.Fatalf("checkboxes: %q", sels)
	}
	tok := pageToken(tp)
	tp.load("about:history?op=delsel&sel=0&token=" + tok) // typed: refused
	if h.Len() != 2 {
		t.Fatal("typed delsel acted")
	}
	tp.load("about:history")
	tok = pageToken(tp)
	navFrom(tp, "about:history?op=delsel&sel=0&sel=99&sel=x&token="+tok)
	if h.Len() != 1 || h.Visits()[0].URL != "https://b.example/old" {
		t.Fatalf("delete selected: %+v", h.Visits())
	}
}

func TestHistoryPagePaging(t *testing.T) {
	prof := profile.OpenInMemory()
	h := prof.History()
	// one day, so that dup.example (visited first and last) must not show
	// up again on a later page
	base := atDay(1, 12, 0)
	h.Add("https://p.example/dup", "dup", atDay(1, 11, 0))
	for i := 699; i >= 0; i-- {
		h.Add(fmt.Sprintf("https://p.example/%d", i), fmt.Sprintf("Page %d", i), base.Add(-time.Duration(i)*time.Second))
	}
	h.Add("https://p.example/dup", "dup", atDay(1, 13, 0))
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:history")
	if n := len(inputValues(tp, "sel")); n != historyPageRows {
		t.Fatalf("first page has %d rows", n)
	}
	seen := map[string]bool{}
	collect := func() int {
		n := 0
		for _, h := range hrefsWith(tp, "https://p.example/") {
			if seen[h] {
				t.Fatalf("row %s on two pages", h)
			}
			seen[h] = true
			n++
		}
		return n
	}
	older := func() string {
		for _, h := range hrefsWith(tp, "before=") {
			if !strings.Contains(h, "token=") {
				return h
			}
		}
		return ""
	}
	collect()
	tp.load(older())
	collect()
	tp.load(older())
	if collect() != 101 || older() != "" {
		t.Fatalf("paging: %d rows seen", len(seen))
	}
	if len(seen) != 701 {
		t.Fatalf("paging saw %d rows", len(seen))
	}
	// site filter on a page without matches; bad parameters are ignored
	tp.load("about:history?host=%3Cb%3E&before=-5&q=" + strings.Repeat("x", 5000))
	noScripts(t, tp)
}

// bookmarkTree renders the bookmark tree for comparisons.
func bookmarkTree(bm *profile.Bookmarks) string {
	var b strings.Builder
	var walk func(id int64, depth int)
	walk = func(id int64, depth int) {
		for _, x := range bm.Children(id) {
			b.WriteString(strings.Repeat("  ", depth))
			if x.Folder {
				b.WriteString("[" + x.Title + "]\n")
				walk(x.ID, depth+1)
			} else {
				b.WriteString(x.Title + " " + x.URL + "\n")
			}
		}
	}
	for _, r := range []int64{profile.BarFolderID, profile.OtherFolderID} {
		f, _ := bm.Get(r)
		b.WriteString(f.Title + ":\n")
		walk(r, 1)
	}
	return b.String()
}

func TestBookmarksPage(t *testing.T) {
	prof := profile.OpenInMemory()
	dl := t.TempDir()
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dl }); err != nil {
		t.Fatal(err)
	}
	bm := prof.Bookmarks()
	work, _ := bm.AddFolder(profile.BarFolderID, -1, "Work")
	docs, _ := bm.AddFolder(work.ID, -1, "Docs")
	if _, err := bm.AddIn(docs.ID, -1, "https://docs.example/", "Docs <script>alert(1)</script>"); err != nil {
		t.Fatal(err)
	}
	a, _ := bm.AddIn(profile.BarFolderID, -1, "https://a.example/", "Alpha")
	bb, _ := bm.AddIn(profile.BarFolderID, -1, "https://b.example/", "Beta")
	bm.AddIn(profile.OtherFolderID, -1, "javascript:alert(1)", "evil")
	id := func(x profile.Bookmark) string { return strconv.FormatInt(x.ID, 10) }

	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:bookmarks")
	txt := docText(tp)
	for _, want := range []string{"Work", "Docs", "Alpha", "Beta", "https://a.example/", "Other bookmarks", "Import", "Export"} {
		if !strings.Contains(txt, want) {
			t.Errorf("bookmarks page lacks %q: %q", want, txt)
		}
	}
	noScripts(t, tp)

	// folder navigation and breadcrumbs
	tp.load("about:bookmarks?folder=" + id(docs))
	txt = docText(tp)
	if !strings.Contains(txt, "Bookmarks bar›Work›Docs") || !strings.Contains(txt, "Docs <script>alert(1)</script>") {
		t.Fatalf("folder view: %q", txt)
	}
	noScripts(t, tp)
	tp.load("about:bookmarks?folder=" + strconv.FormatInt(profile.OtherFolderID, 10))
	if !strings.Contains(docText(tp), "evil") {
		t.Fatalf("other bookmarks: %q", docText(tp))
	}
	noScripts(t, tp)

	// search shows each result's folder
	tp.load("about:bookmarks?q=docs+example")
	if txt := docText(tp); !strings.Contains(txt, "Bookmarks bar / Work / Docs") || strings.Contains(txt, "Alpha") {
		t.Fatalf("search: %q", txt)
	}

	// edit: title, URL and folder; typed URLs are refused
	tp.load("about:bookmarks?folder=1&edit=" + id(a))
	opts := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("option") && n.Parent != nil && n.Parent.GetAttr("name") == "parent" {
				opts++
			}
			return true
		})
	})
	if opts != 4 { // Bookmarks bar, Work, Docs, Other bookmarks
		t.Fatalf("edit form folder choices: %d (%q)", opts, docText(tp))
	}
	save := "about:bookmarks?op=save&folder=1&id=" + id(a) + "&title=Alpha2&url=" + url.QueryEscape("https://a2.example/") + "&parent=" + id(docs) + "&token="
	tok := pageToken(tp)
	tp.load(save + tok)
	if got, _ := bm.Get(a.ID); got.Title != "Alpha" {
		t.Fatal("typed save URL acted")
	}
	tp.load("about:bookmarks?folder=1&edit=" + id(a))
	navFrom(tp, save+pageToken(tp))
	if got, _ := bm.Get(a.ID); got.Title != "Alpha2" || got.URL != "https://a2.example/" || got.Parent != docs.ID {
		t.Fatalf("save: %+v (%q)", got, docText(tp))
	}
	// a javascript: URL is not accepted
	navFrom(tp, "about:bookmarks?op=save&id="+id(a)+"&title=x&url="+url.QueryEscape("javascript:alert(1)")+"&token="+pageToken(tp))
	if got, _ := bm.Get(a.ID); got.URL != "https://a2.example/" {
		t.Fatalf("javascript: URL saved: %+v", got)
	}

	// move down / up within the folder
	tp.load("about:bookmarks?folder=1")
	navFrom(tp, hrefWith(tp, "op=down", "id="+id(work)))
	if k := bm.Children(profile.BarFolderID); len(k) != 2 || k[0].ID != bb.ID || k[1].ID != work.ID {
		t.Fatalf("move down: %+v", k)
	}
	navFrom(tp, hrefWith(tp, "op=up", "id="+id(work)))
	if k := bm.Children(profile.BarFolderID); k[0].ID != work.ID {
		t.Fatalf("move up: %+v", k)
	}

	// new folder in the current folder
	tp.load("about:bookmarks?folder=" + id(work))
	navFrom(tp, "about:bookmarks?op=newfolder&folder="+id(work)+"&title=New+%3Cfolder%3E&token="+pageToken(tp))
	if k := bm.Children(work.ID); len(k) != 2 || !k[1].Folder || k[1].Title != "New <folder>" {
		t.Fatalf("new folder: %+v", k)
	}

	// deleting a non-empty folder asks first
	tp.load("about:bookmarks?folder=1")
	navFrom(tp, hrefWith(tp, "op=delete", "id="+id(work)))
	if _, ok := bm.Get(work.ID); !ok || !strings.Contains(docText(tp), "Delete the folder “Work”") {
		t.Fatalf("no delete confirmation: %q", docText(tp))
	}
	navFrom(tp, "about:bookmarks?op=delete&confirm=1&folder=1&id="+id(work)+"&token="+pageToken(tp))
	if _, ok := bm.Get(work.ID); ok {
		t.Fatalf("folder not deleted: %q", docText(tp))
	}
	if _, ok := bm.Get(a.ID); ok {
		t.Fatal("bookmark inside the deleted folder left")
	}
	// a bookmark is deleted at once; the token is single-use
	tp.load("about:bookmarks?folder=1")
	del := hrefWith(tp, "op=delete", "id="+id(bb))
	navFrom(tp, del)
	if _, ok := bm.Get(bb.ID); ok {
		t.Fatal("bookmark not deleted")
	}
	b2, _ := bm.AddIn(profile.BarFolderID, -1, "https://b.example/", "Beta")
	navFrom(tp, strings.Replace(del, "id="+id(bb), "id="+id(b2), 1))
	if _, ok := bm.Get(b2.ID); !ok {
		t.Fatal("consumed token reused")
	}

	// import a Netscape file
	src := filepath.Join(t.TempDir(), "in.html")
	os.WriteFile(src, []byte(`<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
<DT><H3>Recipes &amp; more</H3>
<DL><p>
<DT><A HREF="https://cook.example/">Cook</A>
<DT><A HREF="javascript:evil()">Evil</A>
</DL><p>
<DT><A HREF="https://news.example/">News</A>
</DL><p>`), 0o600)
	tp.load("about:bookmarks")
	navFrom(tp, "about:bookmarks?op=import&path="+url.QueryEscape(src)+"&token="+pageToken(tp))
	if txt := docText(tp); !strings.Contains(txt, "Imported 2 bookmarks and 2 folders (1 entries skipped)") {
		t.Fatalf("import: %q", txt)
	}
	if _, ok := bm.Find("https://cook.example/"); !ok {
		t.Fatal("imported bookmark missing")
	}
	navFrom(tp, "about:bookmarks?op=import&path="+url.QueryEscape(dl)+"&token="+pageToken(tp))
	if !strings.Contains(docText(tp), "not a regular file") {
		t.Fatalf("directory import: %q", docText(tp))
	}
	navFrom(tp, "about:bookmarks?op=import&path=relative.html&token="+pageToken(tp))
	if !strings.Contains(docText(tp), "full path") {
		t.Fatalf("relative import: %q", docText(tp))
	}

	// export: a new file each time, re-importing to the same tree
	bm.RemoveURL("javascript:alert(1)") // not exportable/importable
	want := bookmarkTree(bm)
	navFrom(tp, "about:bookmarks?op=export&token="+pageToken(tp))
	name := "bookmarks_" + time.Now().Format("2006_01_02")
	first := filepath.Join(dl, name+".html")
	if !strings.Contains(docText(tp), first) {
		t.Fatalf("export message: %q", docText(tp))
	}
	navFrom(tp, "about:bookmarks?op=export&token="+pageToken(tp))
	if _, err := os.Stat(filepath.Join(dl, name+" (1).html")); err != nil {
		t.Fatalf("second export did not get a new name: %v (%q)", err, docText(tp))
	}
	fresh := profile.OpenInMemory()
	f, err := os.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fresh.Bookmarks().ImportHTML(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got := bookmarkTree(fresh.Bookmarks()); got != want {
		t.Fatalf("re-imported tree differs:\n%s\nwant:\n%s", got, want)
	}
	// typed export URL: refused
	tok = pageToken(tp)
	tp.load("about:bookmarks?op=export&token=" + tok)
	if _, err := os.Stat(filepath.Join(dl, name+" (2).html")); err == nil {
		t.Fatal("typed export URL wrote a file")
	}
}

// TestInternalPagesScreenshots saves screenshots of about:bookmarks and
// about:history when BROWSERGO_PAGES_SHOT names a directory.
func TestInternalPagesScreenshots(t *testing.T) {
	dir := os.Getenv("BROWSERGO_PAGES_SHOT")
	if dir == "" {
		t.Skip("BROWSERGO_PAGES_SHOT not set")
	}
	prof := profile.OpenInMemory()
	historyFixture(prof.History())
	prof.History().Add("https://www.wikipedia.org/", "Wikipedia", atDay(0, 14, 20))
	prof.History().Add("https://go.dev/doc/", "Documentation - The Go Programming Language", atDay(0, 15, 2))
	bm := prof.Bookmarks()
	work, _ := bm.AddFolder(profile.BarFolderID, -1, "Work")
	docs, _ := bm.AddFolder(work.ID, -1, "Docs")
	bm.AddFolder(profile.BarFolderID, -1, "Reading list")
	bm.AddIn(docs.ID, -1, "https://go.dev/doc/", "Go documentation")
	bm.AddIn(profile.BarFolderID, -1, "https://www.wikipedia.org/", "Wikipedia")
	b, _ := bm.AddIn(profile.BarFolderID, -1, "https://news.ycombinator.com/", "Hacker News")
	bm.AddIn(profile.OtherFolderID, -1, "https://example.com/", "Example")
	tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Width, c.Height = 1100, 760 })
	shot := func(u, name string) {
		tp.load(u)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		img, err := tp.Screenshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		png.Encode(f, img)
		f.Close()
	}
	shot("about:bookmarks", "bookmarks.png")
	shot("about:bookmarks?folder=1&edit="+strconv.FormatInt(b.ID, 10), "bookmarks-edit.png")
	shot("about:bookmarks?q=go", "bookmarks-search.png")
	shot("about:history", "history.png")
	shot("about:history?host=a.example", "history-site.png")
}
