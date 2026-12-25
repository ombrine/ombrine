package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/download"
	"browser/internal/geom"
	"browser/platform"
	"browser/profile"
)

func downloadsTestServer(t *testing.T, release chan struct{}) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/report.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK\x03\x04 report"))
		case "/setup.exe":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write([]byte("MZ not really"))
		case "/big.iso":
			// half the body, then wait: an active download
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", "2000000")
			w.Write(make([]byte, 800000))
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Write(make([]byte, 1200000))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<title>Downloads test</title><body style="margin:0;background:rgb(240,240,250)"><h1>Files</h1>`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dlItems(t *testing.T, b *Browser) (items []download.Item, open bool) {
	onUI(t, b, func() { items, open = append([]download.Item(nil), b.dl.items...), b.dl.open })
	return
}

func dlByName(items []download.Item, name string) (download.Item, bool) {
	for _, it := range items {
		if it.Name == name {
			return it, true
		}
	}
	return download.Item{}, false
}

func waitDownload(t *testing.T, b *Browser, name string, ok func(download.Item) bool) download.Item {
	t.Helper()
	var it download.Item
	waitUntil(t, "download "+name, func() bool {
		items, _ := dlItems(t, b)
		var found bool
		it, found = dlByName(items, name)
		return found && ok(it)
	})
	return it
}

func navigateUI(t *testing.T, b *Browser, u string) {
	onUI(t, b, func() { b.userAction(b.cur()).Navigate(u) })
}

// clickAction clicks a bubble action with the mouse.
func clickAction(t *testing.T, b *Browser, win *fancyWindow, hit string) {
	t.Helper()
	var r geom.Rect
	onUI(t, b, func() {
		for _, h := range b.dlLayout(b.painter(nil)).hits {
			if h.id == hit {
				r = h.r
			}
		}
	})
	if r.Empty() {
		t.Fatalf("no bubble action %s", hit)
	}
	click(win, int((r.Min.X+r.W()/2)*b.scale), int((r.Min.Y+r.H()/2)*b.scale))
}

func TestDownloadsBubble(t *testing.T) {
	release := make(chan struct{})
	srv := downloadsTestServer(t, release)
	dir := t.TempDir()
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dir })
	win := newFancy(1000, 640, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Downloads test") })

	var arBefore, arAfter geom.Rect
	onUI(t, b, func() { arBefore = b.addressRect() })
	if items, _ := dlItems(t, b); len(items) != 0 {
		t.Fatalf("downloads at start: %v", items)
	}

	// a navigation to a zip downloads it; the page stays; the bubble opens
	navigateUI(t, b, srv.URL+"/report.zip")
	it := waitDownload(t, b, "report.zip", func(it download.Item) bool { return it.State == download.StateComplete })
	if data, err := os.ReadFile(filepath.Join(dir, "report.zip")); err != nil || string(data) != "PK\x03\x04 report" {
		t.Fatalf("saved file: %q %v", data, err)
	}
	if it.Path != filepath.Join(canonicalDir(t, dir), "report.zip") {
		t.Errorf("path %s", it.Path)
	}
	waitUntil(t, "bubble open", func() bool { _, open := dlItems(t, b); return open })
	onUI(t, b, func() { arAfter = b.addressRect() })
	if arAfter.W() >= arBefore.W() {
		t.Errorf("no room for the downloads button: %v → %v", arBefore, arAfter)
	}
	var u string
	onUI(t, b, func() { u = b.cur().url })
	if u != srv.URL+"/" {
		t.Errorf("tab URL %s after a download", u)
	}

	// an active download and a dangerous one
	navigateUI(t, b, srv.URL+"/big.iso")
	waitDownload(t, b, "big.iso", func(it download.Item) bool { return it.Received >= 800000 })
	navigateUI(t, b, srv.URL+"/setup.exe")
	exe := waitDownload(t, b, "setup.exe", func(it download.Item) bool { return it.State == download.StateWarning })
	if _, err := os.Stat(filepath.Join(dir, "setup.exe")); err == nil {
		t.Fatal("dangerous file saved under its name before Keep")
	}
	onUI(t, b, func() { b.openDownloadsBubble(false); b.dirtyCh = true })
	time.Sleep(permInputDelay + 50*time.Millisecond)
	saveShot(t, win, "downloads-bubble.png")

	// Keep (mouse) finishes the dangerous file; Open asks for confirmation
	clickAction(t, b, win, "dl:"+itoaUI(int(exe.ID))+":keep")
	waitDownload(t, b, "setup.exe", func(it download.Item) bool { return it.State == download.StateComplete })
	if _, err := os.Stat(filepath.Join(dir, "setup.exe")); err != nil {
		t.Fatal(err)
	}
	var hits []string
	onUI(t, b, func() {
		for _, h := range b.dlLayout(b.painter(nil)).hits {
			hits = append(hits, h.id)
		}
	})
	if strings.Contains(strings.Join(hits, " "), "dl:"+itoaUI(int(exe.ID))+":open") {
		t.Errorf("Open offered for an executable: %v", hits)
	}

	// pause / resume / finish the big one
	big := waitDownload(t, b, "big.iso", func(download.Item) bool { return true })
	clickAction(t, b, win, "dl:"+itoaUI(int(big.ID))+":pause")
	waitDownload(t, b, "big.iso", func(it download.Item) bool { return it.State == download.StatePaused })
	clickAction(t, b, win, "dl:"+itoaUI(int(big.ID))+":resume")
	waitDownload(t, b, "big.iso", func(it download.Item) bool { return it.State == download.StateInProgress })
	close(release)
	waitDownload(t, b, "big.iso", func(it download.Item) bool { return it.State == download.StateComplete })
	if fi, err := os.Stat(filepath.Join(dir, "big.iso")); err != nil || fi.Size() != 2000000 {
		t.Fatalf("big.iso: %v %v", fi, err)
	}

	// the "download multiple files" prompt
	answer := make(chan bool, 1)
	onUI(t, b, func() { b.addDownloadPrompt("https://files.example", func(ok bool) { answer <- ok }) })
	time.Sleep(100 * time.Millisecond)
	saveShot(t, win, "downloads-prompt.png")
	clickAction(t, b, win, "prompt:0:block")
	select {
	case ok := <-answer:
		if ok {
			t.Error("Block allowed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}

	// Escape closes the bubble; Ctrl+J opens about:downloads
	pressKey(win, "Escape", 0)
	waitUntil(t, "bubble closed", func() bool { _, open := dlItems(t, b); return !open })
	pressKey(win, "j", accelMod())
	waitUntil(t, "about:downloads", func() bool { return strings.HasPrefix(win.Title(), "Downloads") })
	time.Sleep(300 * time.Millisecond)
	saveShot(t, win, "about-downloads.png")
	quitUI(t, win, done)
}

func accelMod() platform.Mods {
	if accelMods(platform.ModMeta) {
		return platform.ModMeta
	}
	return platform.ModCtrl
}

func canonicalDir(t *testing.T, d string) string {
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDownloadsSaveDialog(t *testing.T) {
	srv := downloadsTestServer(t, nil)
	dir := t.TempDir()
	other := filepath.Join(dir, "chosen")
	os.Mkdir(other, 0o755)
	os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("x"), 0o644)
	prof := profile.OpenInMemory()
	prof.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dir; p.AskWhereToSave = true })
	win := newFancy(900, 600, 1)
	b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Quiet: true})
	waitUntil(t, "title", func() bool { return strings.HasPrefix(win.Title(), "Downloads test") })

	navigateUI(t, b, srv.URL+"/report.zip")
	var field string
	var entries []saveEntry
	waitUntil(t, "save dialog", func() bool {
		onUI(t, b, func() {
			if d := b.dl.save; d != nil {
				field, entries = string(d.field), d.entries
			}
		})
		return field != ""
	})
	if field != filepath.Join(dir, "report.zip") {
		t.Errorf("suggested %q", field)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.name)
	}
	if got := strings.Join(names, ","); got != "..,chosen,existing.txt" {
		t.Errorf("listing %s", got)
	}
	time.Sleep(200 * time.Millisecond)
	saveShot(t, win, "downloads-save-dialog.png")

	// a click on the folder opens it; typing renames; Enter saves
	var row geom.Rect
	onUI(t, b, func() { row = b.saveLayout().rows[1] })
	click(win, int(row.Min.X+30), int(row.Min.Y+8))
	waitUntil(t, "folder opened", func() bool {
		onUI(t, b, func() { field = string(b.dl.save.field) })
		return field == filepath.Join(other, "report.zip")
	})
	for range ".zip" {
		pressKey(win, "Backspace", 0)
	}
	for _, c := range "2.zip" {
		win.Inject(platform.KeyEvent{Key: string(c), Text: string(c), Down: true})
		win.Inject(platform.KeyEvent{Key: string(c), Text: string(c)})
	}
	pressKey(win, "Enter", 0)
	waitDownload(t, b, "report2.zip", func(it download.Item) bool { return it.State == download.StateComplete })
	if _, err := os.Stat(filepath.Join(other, "report2.zip")); err != nil {
		t.Fatal(err)
	}

	// Escape cancels: nothing is saved
	navigateUI(t, b, srv.URL+"/report.zip")
	waitUntil(t, "save dialog again", func() bool {
		var open bool
		onUI(t, b, func() { open = b.dl.save != nil })
		return open
	})
	pressKey(win, "Escape", 0)
	waitUntil(t, "dialog closed", func() bool {
		var open bool
		onUI(t, b, func() { open = b.dl.save != nil })
		return !open
	})
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "report.zip")); err == nil {
		t.Error("cancelled download saved")
	}
	quitUI(t, win, done)
}

func TestDownloadsHelpers(t *testing.T) {
	for _, c := range []struct {
		s string
		n int
	}{{"0", 0}, {"42", 42}, {"", -1}, {"-1", -1}, {"9x", -1}, {strings.Repeat("9", 30), -1}} {
		if got := atoiUI(c.s); got != c.n {
			t.Errorf("atoiUI(%q) = %d", c.s, got)
		}
	}
	if itoaUI(-12) != "-12" || itoaUI(0) != "0" || itoaUI(1234) != "1234" {
		t.Error("itoaUI")
	}
	acts := func(it download.Item) string {
		var s []string
		for _, a := range dlActions(it) {
			s = append(s, a[0])
		}
		return strings.Join(s, ",")
	}
	if a := acts(download.Item{State: download.StateComplete, Executable: true}); a != "show" {
		t.Errorf("executable: %s", a)
	}
	if a := acts(download.Item{State: download.StateInProgress, Warning: download.WarnInsecure}); a != "keep,discard" {
		t.Errorf("insecure: %s", a)
	}
	if a := acts(download.Item{State: download.StateComplete, Missing: true}); a != "" {
		t.Errorf("missing: %s", a)
	}
}
