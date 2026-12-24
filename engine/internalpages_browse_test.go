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
	rmKey := rowKey(today, "https://a.example/1")
	// typed (browser-initiated): nothing happens
	tp.load("about:history?rm=" + url.QueryEscape(rmKey))
	if countVisits(h, "https://a.example/1") != 2 {
		t.Fatalf("typed remove URL acted: %d visits", countVisits(h, "https://a.example/1"))
	}
	// from a web page: blocked by the navigation policy
	tp.load(s.URL + "/w")
	navFrom(tp, "about:history?rm="+url.QueryEscape(rmKey))
	if countVisits(h, "https://a.example/1") != 2 {
		t.Fatal("web page drove about:history")
	}
	h.Delete(s.URL + "/w")
	// from the page: only that day's visit goes
	tp.load("about:history")
	hist := sessLen(tp)
	ipAct(tp, formWith("op", "delsel"), nil, "rm="+rmKey)
	if n := countVisits(h, "https://a.example/1"); n != 1 {
		t.Fatalf("remove from the page: %d visits of a.example/1 left, want 1 (yesterday's): %q", n, docText(tp))
	}
	if !strings.Contains(toastText(tp), "Removed") {
		t.Errorf("no success message: %q", toastText(tp))
	}
	if tp.url() != "about:history" || sessLen(tp) != hist {
		t.Fatalf("the action navigated: %q", tp.url())
	}

	// delete a day: yesterday
	yday := atDay(1, 0, 0).Format("2006-01-02")
	ipAct(tp, formWith("op", "delsel"), nil, "confirmday="+yday) // asks first
	if !strings.Contains(docText(tp), "Delete the history of") || h.Len() < 2 {
		t.Fatalf("no confirmation before deleting a day: %q", docText(tp))
	}
	ipAct(tp, formWith("delday", yday), nil, "delday="+yday)
	for _, v := range h.Visits() {
		if sameDay(v.Time.Local(), atDay(1, 0, 0)) {
			t.Fatalf("visit of yesterday left after delday: %+v", v)
		}
	}
	if h.Len() != 1 { // b.example/old
		t.Fatalf("delday removed other days: %+v", h.Visits())
	}

	// site view and "remove all from site" with confirmation
	h.Add("https://sub.a.example/2", "Sub two", atDay(0, 12, 0))
	h.Add("https://b.example/x", "B x", atDay(0, 12, 30))
	h.Add("https://a.example/3", "A three", atDay(0, 12, 40))
	tp.load("about:history")
	tp.load(hrefWith(tp, "host=a.example"))
	txt = docText(tp)
	if !strings.Contains(txt, "Sub two") || strings.Contains(txt, "B x") || !strings.Contains(txt, "Remove all from a.example") {
		t.Fatalf("site view: %q", txt)
	}
	tp.load("about:history?host=a.example&op=confirmhost") // typed: nothing
	if strings.Contains(docText(tp), "Remove all history from") {
		t.Fatal("typed confirm URL accepted")
	}
	ipAct(tp, formWith("op", "confirmhost"), nil, "op=confirmhost")
	if !strings.Contains(docText(tp), "Remove all history from a.example?") {
		t.Fatalf("no confirmation: %q", docText(tp))
	}
	if h.Len() != 4 {
		t.Fatal("visits removed before confirming")
	}
	ipAct(tp, formWith("op", "delhost"), nil, "op=cancel")
	if strings.Contains(docText(tp), "Remove all history from") || h.Len() != 4 {
		t.Fatal("cancel did not close the dialog")
	}
	ipAct(tp, formWith("op", "confirmhost"), nil, "op=confirmhost")
	ipAct(tp, formWith("op", "delhost"), nil, "op=delhost")
	for _, v := range h.Visits() {
		if hostMatch(profile.URLHost(v.URL), "a.example") {
			t.Fatalf("a.example visit left: %+v (%q)", v, docText(tp))
		}
	}
	if h.Len() != 2 {
		t.Fatalf("delhost removed other sites: %+v", h.Visits())
	}

	// delete selected
	tp.load("about:history")
	sels := inputValues(tp, "sel")
	if len(sels) != 2 {
		t.Fatalf("checkboxes: %q", sels)
	}
	ipAct(tp, formWith("op", "delsel"), map[string]string{}, "op=delsel")
	if h.Len() != 2 || !strings.Contains(toastText(tp), "Nothing was selected") {
		t.Fatalf("delete with nothing selected: %d, %q", h.Len(), toastText(tp))
	}
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, formWith("op", "delsel")).FormElements() {
			if el.GetAttr("name") == "sel" && el.GetAttr("value") == sels[0] {
				el.SetChecked(true)
			}
		}
	})
	ipAct(tp, formWith("op", "delsel"), nil, "op=delsel")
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

	// edit dialog: title, URL and folder; typed URLs do nothing
	tp.load("about:bookmarks?folder=1&op=edit&id=" + id(a))
	if strings.Contains(docText(tp), "Edit bookmark") {
		t.Fatal("typed edit URL opened the dialog")
	}
	ipAct(tp, allOf(formWith("op", "edit"), formWith("id", id(a))), nil, "op=edit")
	opts := 0
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("option") && n.Parent != nil && n.Parent.GetAttr("name") == "parent" {
				opts++
			}
			return true
		})
	})
	if opts != 4 || !strings.Contains(docText(tp), "Edit bookmark") { // Bookmarks bar, Work, Docs, Other bookmarks
		t.Fatalf("edit dialog folder choices: %d (%q)", opts, docText(tp))
	}
	ipAct(tp, formWith("op", "save"), map[string]string{"title": "Alpha2", "url": "https://a2.example/", "parent": id(docs)}, "op=save")
	if got, _ := bm.Get(a.ID); got.Title != "Alpha2" || got.URL != "https://a2.example/" || got.Parent != docs.ID {
		t.Fatalf("save: %+v (%q)", got, docText(tp))
	}
	if strings.Contains(docText(tp), "Edit bookmark") {
		t.Fatal("dialog still open after saving")
	}
	// a javascript: URL is not accepted (the dialog stays open with it)
	tp.load("about:bookmarks?folder=" + id(docs))
	ipAct(tp, allOf(formWith("op", "edit"), formWith("id", id(a))), nil, "op=edit")
	ipAct(tp, formWith("op", "save"), map[string]string{"title": "x", "url": "javascript:alert(1)"}, "op=save")
	if got, _ := bm.Get(a.ID); got.URL != "https://a2.example/" {
		t.Fatalf("javascript: URL saved: %+v", got)
	}
	if !strings.Contains(toastText(tp), "Enter an http") || !strings.Contains(docText(tp), "Edit bookmark") {
		t.Fatalf("refusal: %q / %q", toastText(tp), docText(tp))
	}

	// move down / up within the folder
	tp.load("about:bookmarks?folder=1")
	ipAct(tp, allOf(formWith("op", "down"), formWith("id", id(work))), nil, "op=down")
	if k := bm.Children(profile.BarFolderID); len(k) != 2 || k[0].ID != bb.ID || k[1].ID != work.ID {
		t.Fatalf("move down: %+v", k)
	}
	ipAct(tp, allOf(formWith("op", "up"), formWith("id", id(work))), nil, "op=up")
	if k := bm.Children(profile.BarFolderID); k[0].ID != work.ID {
		t.Fatalf("move up: %+v", k)
	}

	// new folder in the current folder; the name field empties
	tp.load("about:bookmarks?folder=" + id(work))
	ipAct(tp, formWith("op", "newfolder"), map[string]string{"title": "New <folder>"}, "")
	if k := bm.Children(work.ID); len(k) != 2 || !k[1].Folder || k[1].Title != "New <folder>" {
		t.Fatalf("new folder: %+v", k)
	}
	tp.do(func(d *Doc) {
		for _, el := range findForm(d, formWith("op", "newfolder")).FormElements() {
			if el.GetAttr("name") == "title" && el.Value() != "" {
				t.Errorf("folder name field keeps %q", el.Value())
			}
		}
	})

	// deleting a non-empty folder asks first
	tp.load("about:bookmarks?folder=1")
	ipAct(tp, allOf(formWith("op", "delete"), formWith("id", id(work))), nil, "op=delete")
	if _, ok := bm.Get(work.ID); !ok || !strings.Contains(docText(tp), "Delete the folder “Work”") {
		t.Fatalf("no delete confirmation: %q", docText(tp))
	}
	ipAct(tp, formWith("confirm", "1"), nil, "op=delete")
	if _, ok := bm.Get(work.ID); ok {
		t.Fatalf("folder not deleted: %q", docText(tp))
	}
	if _, ok := bm.Get(a.ID); ok {
		t.Fatal("bookmark inside the deleted folder left")
	}
	// a bookmark is deleted at once
	ipAct(tp, allOf(formWith("op", "delete"), formWith("id", id(bb))), nil, "op=delete")
	if _, ok := bm.Get(bb.ID); ok {
		t.Fatal("bookmark not deleted")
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
	ipAct(tp, formWith("op", "import"), map[string]string{"path": src}, "")
	if txt := toastText(tp); !strings.Contains(txt, "Imported 2 bookmarks and 2 folders (1 entries skipped)") {
		t.Fatalf("import: %q", txt)
	}
	if !strings.HasPrefix(tp.url(), "about:bookmarks?folder=") || !strings.Contains(docText(tp), "Recipes & more") {
		t.Fatalf("import did not show the imported folder: %q", tp.url())
	}
	if _, ok := bm.Find("https://cook.example/"); !ok {
		t.Fatal("imported bookmark missing")
	}
	ipAct(tp, formWith("op", "import"), map[string]string{"path": dl}, "")
	if !strings.Contains(toastText(tp), "not a regular file") {
		t.Fatalf("directory import: %q", toastText(tp))
	}
	ipAct(tp, formWith("op", "import"), map[string]string{"path": "relative.html"}, "")
	if !strings.Contains(toastText(tp), "full path") {
		t.Fatalf("relative import: %q", toastText(tp))
	}

	// export: a new file each time, re-importing to the same tree
	bm.RemoveURL("javascript:alert(1)") // not exportable/importable
	want := bookmarkTree(bm)
	ipAct(tp, formWith("op", "export"), nil, "")
	name := "bookmarks_" + time.Now().Format("2006_01_02")
	first := filepath.Join(dl, name+".html")
	if !strings.Contains(toastText(tp), first) {
		t.Fatalf("export message: %q", toastText(tp))
	}
	ipAct(tp, formWith("op", "export"), nil, "")
	if _, err := os.Stat(filepath.Join(dl, name+" (1).html")); err != nil {
		t.Fatalf("second export did not get a new name: %v (%q)", err, toastText(tp))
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
	// typed export URL: nothing
	tp.load("about:bookmarks?op=export")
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
	tp.load("about:bookmarks?folder=1")
	ipAct(tp, allOf(formWith("op", "edit"), formWith("id", strconv.FormatInt(b.ID, 10))), nil, "op=edit")
	shotCur := func(name string) {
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
	shotCur("bookmarks-edit.png")
	shot("about:bookmarks?q=go", "bookmarks-search.png")
	shot("about:history", "history.png")
	shot("about:history?host=a.example", "history-site.png")
}
