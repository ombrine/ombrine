package profile

// Regression tests from an external review of the profile package (saver
// flush/close, prefs size and atomic site updates, bookmarks load repair,
// post-Close writes, history index after deletions, session cleaning,
// favicon eviction, legacy dir symlinks, site key wildcards).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Review finding 1a: saver.flush() returns before an in-flight save() finishes.
// Profile.Flush() promises "writes all pending state now", yet if the
// debounce timer already entered save() and cleared pending=false, Flush()
// sees !pending and returns nil immediately before the file is on disk.
func TestReviewSaverFlushReturnsBeforeSaveFinishes(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool

	s := newSaver(5*time.Millisecond, func() error {
		close(started)
		<-release
		finished.Store(true)
		return nil
	})
	s.mark()
	<-started // timer goroutine is now mid-save (holding saveMu, pending==false)

	done := make(chan error, 1)
	go func() { done <- s.flush() }()
	select {
	case <-done:
		t.Errorf("saver.flush() returned while an in-flight save() had not finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("flush error: %v", err)
	}
	if !finished.Load() {
		t.Errorf("flush returned before the save finished")
	}
	s.close()
}

// Review finding 1b: saver.flush() can execute save() AFTER saver.close() has returned!
// Because flush() unlocks s.mu before acquiring s.saveMu and never re-checks
// s.closed under s.saveMu, a concurrent flush() (e.g., from the debounce timer)
// that cleared pending=false and unlocked s.mu right before close() acquired
// s.saveMu will execute save() AFTER close() returned (and after Profile.Close()
// released the directory flock).
func TestReviewSaverWriteAfterClose(t *testing.T) {
	var postCloseWrites atomic.Int32
	for iter := 0; iter < 5000 && postCloseWrites.Load() == 0; iter++ {
		var closedReturned atomic.Bool
		s := newSaver(time.Hour, func() error {
			if closedReturned.Load() {
				postCloseWrites.Add(1)
			}
			return nil
		})
		s.mark()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_ = s.flush()
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = s.close()
			closedReturned.Store(true)
		}()
		close(start)
		wg.Wait()
	}
	if postCloseWrites.Load() > 0 {
		t.Errorf("saver executed %d save() call(s) AFTER close() returned", postCloseWrites.Load())
	} else {
		t.Log("did not hit flush/close race window in 5000 iterations")
	}
}

// Review finding 1c: saver clears pending before save(); if save() returns an error,
// subsequent Flush()/Close() silently drops the unsaved state.
func TestReviewSaverDropsDirtyOnError(t *testing.T) {
	var attempts atomic.Int32
	s := newSaver(time.Hour, func() error {
		if attempts.Add(1) == 1 {
			return os.ErrPermission
		}
		return nil
	})
	s.mark()
	if err := s.flush(); err == nil {
		t.Fatal("expected first flush to fail")
	}
	if err := s.flush(); err != nil {
		t.Fatalf("second flush err: %v", err)
	}
	_ = s.close()
	if attempts.Load() == 1 {
		t.Errorf("after transient save error, pending was cleared and Flush/Close never retried (attempts=%d)", attempts.Load())
	}
}

// Review finding 2a: PrefStore writes a valid prefs.json larger than maxPrefsFile (1 MiB)
// using <= MaxSiteOverrides (5000) valid SetSite calls, and on reopen openPrefs
// rejects its own file as too large, copies it to prefs.json.bad, and wipes ALL
// user settings and site overrides!
func TestReviewPrefsExceedsOwnReadLimitViaSites(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ps := p.Prefs()
	if err := ps.Update(func(pr *Prefs) {
		pr.Theme = ThemeDark
		pr.JavaScript = false
		pr.GPC = true
	}); err != nil {
		t.Fatal(err)
	}
	// Populate 5000 valid RFC-1035 registrable domains (<= MaxSiteOverrides),
	// each accepted unchanged by NormalizeSite, then persist via SetSite.
	ps.mu.Lock()
	for i := 0; i < MaxSiteOverrides-1; i++ {
		host := NormalizeSite(fmt.Sprintf("site-%04d-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.s3-website.ap-northeast-1.amazonaws.com", i))
		if host == "" {
			t.Fatalf("invalid host %d", i)
		}
		ps.sites[host] = SiteSettings{
			JavaScript:      ToggleBlock,
			Images:          ToggleBlock,
			Popups:          ToggleBlock,
			ContentBlocking: ToggleAllow,
			Zoom:            1.25,
		}
	}
	ps.mu.Unlock()
	if err := ps.SetSite("site-4999-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.s3-website.ap-northeast-1.amazonaws.com", SiteSettings{
		JavaScript:      ToggleBlock,
		Images:          ToggleBlock,
		Popups:          ToggleBlock,
		ContentBlocking: ToggleAllow,
		Zoom:            1.25,
	}); err != nil {
		t.Fatalf("SetSite #5000 failed: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(filepath.Join(dir, prefsFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("written prefs.json size = %d bytes (maxPrefsFile = %d)", fi.Size(), maxPrefsFile)

	// Reopen profile: openPrefs rejects its own valid prefs.json!
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	got := p2.Prefs().Get()
	sites := p2.Prefs().Sites()
	_, badErr := os.Stat(filepath.Join(dir, prefsFileName+".bad"))
	if len(sites) == 0 && got.Theme == ThemeSystem && badErr == nil {
		t.Errorf("valid prefs.json (%d bytes, %d sites <= MaxSiteOverrides) exceeded maxPrefsFile (%d); reopen wiped all settings and site overrides and created prefs.json.bad",
			fi.Size(), MaxSiteOverrides, maxPrefsFile)
	}
}

// Review finding 2b: Same self-wipe via SetExtra (each section <= maxExtraBytes=64 KiB,
// no cap on total extras).
func TestReviewPrefsExceedsOwnReadLimitViaExtra(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	ps := p.Prefs()
	_ = ps.Update(func(pr *Prefs) { pr.Theme = ThemeDark })
	payload := json.RawMessage(`"` + strings.Repeat("a", maxExtraBytes-10) + `"`)
	for i := 0; i < 18; i++ {
		if err := ps.SetExtra(fmt.Sprintf("ext_%d", i), payload); err != nil {
			t.Fatalf("SetExtra %d failed: %v", i, err)
		}
	}
	_ = p.Close()

	fi, _ := os.Stat(filepath.Join(dir, prefsFileName))
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if p2.Prefs().Get().Theme != ThemeDark {
		t.Errorf("18 valid SetExtra calls produced %d-byte prefs.json (> %d), wiping all prefs on reopen", fi.Size(), maxPrefsFile)
	}
}

// Review finding 3: PrefStore.UpdateSite lost-update concurrency bug.
func TestReviewPrefsUpdateSiteLostUpdate(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	lost := 0
	for i := 0; i < 200; i++ {
		site := fmt.Sprintf("race-%d.example", i)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_ = ps.UpdateSite(site, func(s *SiteSettings) {
				runtime.Gosched()
				s.JavaScript = ToggleBlock
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			_ = ps.UpdateSite(site, func(s *SiteSettings) {
				runtime.Gosched()
				s.Zoom = 1.5
			})
		}()
		close(start)
		wg.Wait()
		ss, _ := ps.Site(site)
		if ss.JavaScript != ToggleBlock || ss.Zoom != 1.5 {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("PrefStore.UpdateSite lost concurrent updates in %d/200 trials", lost)
	}
}

// Review finding 4a: Bookmarks.loadV2 accepts bm.ID == maxBookmarkID (1<<53), setting
// nextID = maxBookmarkID+1; every bookmark/folder added afterwards is silently
// deleted on the next Open!
func TestReviewBookmarksMaxIDDeletesNewBookmarksOnReload(t *testing.T) {
	dir := t.TempDir()
	raw := fmt.Sprintf(`{"version":2,"bookmarks":[{"id":%d,"url":"https://old.example/","title":"Old","parent":1}]}`, maxBookmarkID)
	if err := os.WriteFile(filepath.Join(dir, "bookmarks.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	bm, err := p.Bookmarks().Add("https://new.example/", "New Bookmark")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("newly added bookmark got ID=%d (maxBookmarkID=%d)", bm.ID, maxBookmarkID)
	_ = p.Close()

	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if _, ok := p2.Bookmarks().Find("https://new.example/"); !ok {
		t.Errorf("newly added bookmark (ID=%d > maxBookmarkID=%d) was permanently lost on reload!", bm.ID, maxBookmarkID)
	}
}

// Review finding 4b: Bookmarks.loadV2 off-by-one depth check keeps a folder at depth
// MaxBookmarkDepth+1 (33), which then disappears from Folders() and orphans
// bookmarks placed inside it on reload.
func TestReviewBookmarksLoadV2DepthOffByOne(t *testing.T) {
	dir := t.TempDir()
	var items []Bookmark
	parent := OtherFolderID
	for i := 1; i <= MaxBookmarkDepth+1; i++ { // 33 nested folders
		id := int64(100 + i)
		items = append(items, Bookmark{ID: id, Title: fmt.Sprintf("F%d", i), Parent: parent, Folder: true})
		parent = id
	}
	data, _ := json.Marshal(bookmarkFile{Version: bookmarkFormat, Bookmarks: items})
	if err := os.WriteFile(filepath.Join(dir, "bookmarks.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	bm := p.Bookmarks()
	deepID := int64(100 + MaxBookmarkDepth + 1)
	deepDepth := bm.depthLocked(deepID)
	foundInFolders := false
	for _, fi := range bm.Folders() {
		if fi.ID == deepID {
			foundInFolders = true
		}
	}
	// Adding a bookmark inside deepID succeeds, then gets orphaned on reload.
	_, err = bm.AddIn(deepID, -1, "https://deep.example/", "Deep")
	if err != nil {
		t.Fatalf("AddIn failed: %v", err)
	}
	_ = p.Close()

	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	reloaded, _ := p2.Bookmarks().Find("https://deep.example/")
	if deepDepth > MaxBookmarkDepth && !foundInFolders && reloaded.Parent == OtherFolderID {
		t.Errorf("loadV2 accepted folder ID=%d at depth=%d (> MaxBookmarkDepth=%d); omitted from Folders(); bookmark added inside it was orphaned to OtherFolderID on reload",
			deepID, deepDepth, MaxBookmarkDepth)
	}
}

// Review finding 5a: Post-Close() disk writes via Favicons(), SaveSession(), and
// DownloadHistory().Save(), violating Profile.Close() contract after releasing
// the profile directory lock.
func TestReviewPostCloseDiskWrites(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify lock is released by opening another instance concurrently.
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
	defer p2.Close()

	// 1. SaveSession on closed profile p writes session.json!
	_ = p.SaveSession(Session{Tabs: []SessionTab{{URL: "https://stale.example/"}}})
	if _, err := os.Stat(filepath.Join(dir, "session.json")); err == nil {
		t.Errorf("SaveSession wrote session.json AFTER Profile.Close() released lock")
	}

	// 2. DownloadHistory().Save on closed profile p writes downloads.json!
	_ = p.DownloadHistory().Save([]byte(`{"stale":true}`))
	if _, err := os.Stat(filepath.Join(dir, "downloads.json")); err == nil {
		t.Errorf("DownloadHistory().Save wrote downloads.json AFTER Profile.Close() released lock")
	}

	// 3. Lazily opened Favicons() on closed profile p writes favicons.json!
	pix := bytes.Repeat([]byte{9, 9, 9, 255}, FaviconSize*FaviconSize)
	p.Favicons().Put("https://stale.example", pix)
	_ = p.Favicons().flush()
	if _, err := os.Stat(filepath.Join(dir, "favicons.json")); err == nil {
		t.Errorf("lazily opened Favicons() wrote favicons.json AFTER Profile.Close() released lock")
	}
	_ = p.Favicons().close()
}

// Review finding 5b: On an in-memory (private) profile, Profile.DownloadHistory()
// returns a fresh struct every call, losing saved data across calls.
func TestReviewPrivateDownloadHistoryNotShared(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	if err := p.DownloadHistory().Save([]byte(`[{"id":1}]`)); err != nil {
		t.Fatal(err)
	}
	if got := p.DownloadHistory().Load(); len(got) == 0 {
		t.Errorf("private Profile.DownloadHistory() returns a fresh unshared instance per call; Save() followed by Load() returned %v", got)
	}
}

// Review finding 6a: History urlIndex corruption after DeleteVisits:
// (1) deleting the 10 newest visits of a URL with >10 visits leaves recent all-zero
//     (LastVisit = 1970-01-01, frecency = 0).
// (2) deleting the newest visit leaves the deleted visit's title in urlIndex.
func TestReviewHistoryIndexCorruptAfterDeleteVisits(t *testing.T) {
	h := OpenInMemory().History()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// 2 older visits with "Old Title"
	h.Add("https://example.com/", "Old Title", base)
	h.Add("https://example.com/", "Old Title", base.Add(time.Minute))
	// 10 newer visits with "New Secret Title"
	cut := base.Add(24 * time.Hour)
	for i := 0; i < 10; i++ {
		h.Add("https://example.com/", "New Secret Title", cut.Add(time.Duration(i)*time.Minute))
	}

	if !h.DeleteVisits("https://example.com/", cut, cut.Add(time.Hour)) {
		t.Fatal("DeleteVisits removed nothing")
	}
	visits, _, last := h.URLInfo("https://example.com/")
	title := h.TitleOf("https://example.com/")
	suggOld := h.Suggest("Old", 5)
	suggSecret := h.Suggest("Secret", 5)

	if visits == 2 && last.Equal(time.UnixMilli(0)) {
		t.Errorf("after deleting 10 newest visits, URLInfo reports visits=%d but last=%v (Unix epoch 0)!", visits, last)
	}
	if title == "New Secret Title" || len(suggSecret) > 0 || len(suggOld) == 0 {
		t.Errorf("after deleting newer visit, urlIndex kept deleted title=%q (Suggest('Secret')=%d, Suggest('Old')=%d)",
			title, len(suggSecret), len(suggOld))
	}
}

// Review finding 6b: History.Delete leaves deleted URLs in plaintext on disk,
// History.DeleteHost fails on bracketed IPv6 from SiteKey, and History.Len()
// exceeds MaxHistoryVisits due to historyTrimSlack.
func TestReviewHistoryDeletePlaintextAndIPv6AndCap(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	h := p.History()
	h.Add("https://secret-deleted.example/page", "Private Page", time.Now())
	h.Delete("https://secret-deleted.example/page")
	b, _ := os.ReadFile(filepath.Join(dir, "history.jsonl"))
	if bytes.Contains(b, []byte("secret-deleted.example")) {
		t.Errorf("History.Delete left deleted URL and title in plaintext in history.jsonl on disk")
	}

	// DeleteHost with SiteKey's IPv6 representation "[::1]"
	u, _ := url.Parse("http://[::1]:8080/secret")
	h.Add(u.String(), "Local IPv6", time.Now())
	key := SiteKey(u) // "[::1]"
	if n := h.DeleteHost(key); n == 0 {
		t.Errorf("History.DeleteHost(%q) (SiteKey output) removed 0 visits for %s", key, u.String())
	}
	_ = p.Close()

	// Cap check: adding MaxHistoryVisits+100 visits yields Len() > MaxHistoryVisits
	hm := OpenInMemory().History()
	now := time.Now()
	for i := 0; i < MaxHistoryVisits+100; i++ {
		hm.Add("https://cap.example/", "c", now)
	}
	if hm.Len() > MaxHistoryVisits {
		t.Errorf("History.Len() = %d exceeds MaxHistoryVisits (%d)", hm.Len(), MaxHistoryVisits)
	}
}

// Review finding 7: cleanSession computes wrong Active tab index when >=2 invalid URLs
// precede the active tab.
func TestReviewSessionActiveIndexBug(t *testing.T) {
	s := Session{
		Active: 2, // points to https://active.example/
		Tabs: []SessionTab{
			{URL: "javascript:alert(1)"},
			{URL: "data:text/html,hi"},
			{URL: "https://active.example/", Title: "Active"},
			{URL: "https://other.example/", Title: "Other"},
		},
	}
	got := cleanSession(s)
	if len(got.Tabs) != 2 || got.Tabs[got.Active].URL != "https://active.example/" {
		t.Errorf("cleanSession Active=%d (%q), want Active=0 (%q)",
			got.Active, got.Tabs[got.Active].URL, "https://active.example/")
	}
}

// Review finding 8: ImportHTML silently drops valid Chrome/Firefox bookmarks whose <A>
// tag exceeds maxImportTag (16 KiB) due to an embedded base64 ICON data URI,
// without even incrementing ImportStats.Skipped.
func TestReviewBookmarkImportDropsLargeIcon(t *testing.T) {
	icon := "data:image/png;base64," + strings.Repeat("A", 20<<10)
	doc := fmt.Sprintf(`<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
  <DT><A HREF="https://important.example/" ADD_DATE="1700000000" ICON="%s">Important Site</A>
</DL><p>`, icon)
	bm := OpenInMemory().Bookmarks()
	st, err := bm.ImportHTML(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if st.Bookmarks == 0 && st.Skipped == 0 {
		t.Errorf("bookmark with 20 KiB ICON data URI was silently dropped (Bookmarks=%d, Skipped=%d)", st.Bookmarks, st.Skipped)
	}
}

// Review finding 9: Favicons.openFavicons accepts unvalidated Used >= 1<<62, poisoning
// eviction so every new Put() immediately evicts itself! Also Get() does not
// update LRU timestamp.
func TestReviewFaviconsTimestampPoisonAndNonLRU(t *testing.T) {
	dir := t.TempDir()
	pix := bytes.Repeat([]byte{1, 2, 3, 255}, FaviconSize*FaviconSize)
	ff := faviconFile{Version: 1}
	for i := 0; i < MaxFavicons; i++ {
		ff.Icons = append(ff.Icons, faviconRecord{
			Origin: fmt.Sprintf("https://poison-%d.example", i),
			Used:   1 << 62, // >= ot sentinel in Put()
			Pix:    pix,
		})
	}
	b, _ := json.Marshal(ff)
	if err := os.WriteFile(filepath.Join(dir, "favicons.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	fv := p.Favicons()
	newPix := bytes.Repeat([]byte{9, 8, 7, 255}, FaviconSize*FaviconSize)
	fv.Put("https://brandnew.example", newPix)
	if fv.Get("https://brandnew.example") == nil {
		t.Errorf("favicons.json with Used>=1<<62 poisoned eviction; brand-new favicon was immediately evicted on Put()")
	}
}

// Review finding 10: defaultDirForRead() follows a symlinked legacy profile directory
// that migrateLegacy explicitly refuses to follow.
func TestReviewDefaultDirForReadFollowsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink test")
	}
	tmp := t.TempDir()
	real := filepath.Join(tmp, "real-profile")
	writeTree(t, real, map[string]string{
		"prefs.json": `{"version":1,"theme":"dark"}`,
	})
	link := filepath.Join(tmp, "legacy-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	// migrateLegacy refuses symlinked oldDir:
	newDir := filepath.Join(tmp, "new-profile")
	dir, _, err := migrateLegacy(newDir, link)
	if err != nil || dir != newDir {
		t.Fatalf("migrateLegacy unexpectedly followed symlink: %q %v", dir, err)
	}
	// Yet looksLikeProfile(link) returns true because Lstat(link + "/prefs.json")
	// traverses the symlink `link`!
	if looksLikeProfile(link) {
		t.Errorf("looksLikeProfile(%q) returned true for a symlinked directory (so defaultDirForRead follows symlinks that migrateLegacy refuses)", link)
	}
}

// Review finding 11: NormalizeSite fails to strip "*." prefix despite doc comment,
// storing dead site overrides for single-label/IP/PSL hosts.
func TestReviewNormalizeSiteWildcardPrefix(t *testing.T) {
	ps := NewMemoryPrefs(DefaultPrefs())
	key := NormalizeSite("*.localhost")
	_ = ps.SetSite("*.localhost", SiteSettings{JavaScript: ToggleBlock})
	u, _ := url.Parse("http://localhost/")
	eff := ps.For(u)
	if key == "*.localhost" && eff.JavaScript {
		t.Errorf("NormalizeSite(\"*.localhost\") = %q (did not strip \"*.\"); SetSite(\"*.localhost\", block JS) left http://localhost/ JavaScript=%v", key, eff.JavaScript)
	}
}

// Review finding 11b: sessionURLOK accepts NUL/CR/LF and opaque http:foo URLs.
func TestReviewSessionURLAcceptsControlChars(t *testing.T) {
	bad := "https://example.com/a\r\nb\x00c"
	s := cleanSession(Session{Tabs: []SessionTab{{URL: bad}}})
	if len(s.Tabs) == 1 && s.Tabs[0].URL == bad {
		t.Errorf("sessionURLOK accepted control/NUL/CRLF characters in URL: %q", bad)
	}
}

// Review finding 11c: Corrupt or newer-version bookmarks.json is silently wiped on next
// Add without creating a backup (unlike prefs.json -> prefs.json.bad).
func TestReviewBookmarksOverwritesUnknownVersionWithoutBackup(t *testing.T) {
	dir := t.TempDir()
	orig := `{"version":3,"bookmarks":[{"id":3,"url":"https://future.example/","title":"Future","parent":1}]}`
	if err := os.WriteFile(filepath.Join(dir, "bookmarks.json"), []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Bookmarks().Add("https://new.example/", "New")
	_ = p.Close()

	after, _ := os.ReadFile(filepath.Join(dir, "bookmarks.json"))
	ents, _ := os.ReadDir(dir)
	hasBackup := false
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "bookmarks.json.") {
			hasBackup = true
		}
	}
	if !bytes.Contains(after, []byte("future.example")) && !hasBackup {
		t.Errorf("unknown-version bookmarks.json was permanently overwritten with no backup")
	}
}

// Review finding 12: Private-profile isolation check — verify OpenInMemoryWithPrefs
// never writes anything to disk across all subsystems.
func TestReviewPrivateProfileIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	p := OpenInMemoryWithPrefs(DefaultPrefs(), []SiteEntry{{Site: "example.com", SiteSettings: SiteSettings{JavaScript: ToggleBlock}}})
	u, _ := url.Parse("https://example.com/")
	p.Cookies().SetCookies(u, []*http.Cookie{{Name: "a", Value: "b", MaxAge: 3600}})
	p.HSTS().ProcessHeader(u, []string{"max-age=3600"})
	p.LocalStorage("https://example.com").Set("k", "v")
	p.History().Add("https://example.com/", "Ex", time.Now())
	p.History().MarkTyped("https://example.com/")
	p.History().Delete("https://example.com/")
	_, _ = p.Bookmarks().Add("https://example.com/", "Ex")
	_, _ = p.Bookmarks().ImportHTML(strings.NewReader(`<DL><DT><A HREF="https://b.example/">B</A></DL>`))
	_ = p.Prefs().Update(func(pr *Prefs) { pr.Theme = ThemeDark })
	_ = p.Prefs().SetExtra("x", json.RawMessage(`{"a":1}`))
	p.Favicons().Put("https://example.com", bytes.Repeat([]byte{1, 2, 3, 255}, FaviconSize*FaviconSize))
	_ = p.SaveSession(Session{Tabs: []SessionTab{{URL: "https://example.com/"}}})
	_ = p.DownloadHistory().Save([]byte(`{"dl":1}`))
	_ = p.Flush()
	_ = p.Close()

	ents, _ := os.ReadDir(home)
	if len(ents) != 0 {
		t.Errorf("private profile created entries under HOME: %v", ents)
	}
}
