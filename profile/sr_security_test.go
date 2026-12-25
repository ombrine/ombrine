package profile

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/doh"
	"browser/netload"
	"browser/profile/cachestore"
	"browser/profile/idb/kv"
	"browser/profile/swstore"
)

// STG-01: Closing a private profile with ClearOnExit enabled must not panic
// with a nil-pointer dereference on p.Containers().
func TestSRClearOnExitPrivateNoPanic(t *testing.T) {
	p := OpenPrivate(Prefs{ClearOnExit: true}, nil)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Close() panicked on private profile with ClearOnExit: %v", r)
		}
	}()
	if err := p.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
}

// STG-08: Bookmarks.ImportHTML must parse inputs without trailing '>' in linear
// time, not O(N^2).
func TestSRBookmarksImportHTMLNoQuadratic(t *testing.T) {
	// 120 KiB of "<a" with no '>' is < maxImportTag (1 MiB) and triggers
	// ~1.8 billion inner loop iterations on O(N^2) tagEnd rescanning.
	payload := bytes.Repeat([]byte("<a"), 60000)
	b := OpenInMemory().Bookmarks()
	t0 := time.Now()
	_, err := b.ImportHTML(bytes.NewReader(payload))
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("ImportHTML error: %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("ImportHTML took %v on 120 KiB unterminated tags (quadratic)", elapsed)
	}
}

// STG-10: Linked private windows must protect the regular profile's custom dir
// and disk cache, and root profiles must protect container-cache dirs.
func TestSRProtectedPathsPrivateAndContainer(t *testing.T) {
	base := t.TempDir()
	profDir := filepath.Join(base, "custom-prof")
	cacheDir := filepath.Join(base, "cache-parent", "mycache")
	reg, err := Open(Options{Dir: profDir, CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	priv := OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	priv.LinkRegular(reg)
	defer priv.Close()

	containsPath := func(paths []string, want string) bool {
		want = filepath.Clean(want)
		for _, p := range paths {
			if filepath.Clean(p) == want {
				return true
			}
		}
		return false
	}

	pl := priv.NewLoader()
	if !containsPath(pl.ProtectedPaths, profDir) {
		t.Errorf("linked private loader missing regular profile dir %q in ProtectedPaths: %v", profDir, pl.ProtectedPaths)
	}
	if !containsPath(pl.ProtectedPaths, cacheDir) {
		t.Errorf("linked private loader missing regular cache dir %q in ProtectedPaths: %v", cacheDir, pl.ProtectedPaths)
	}

	ccDir := filepath.Join(filepath.Dir(cacheDir), "container-cache")
	rl := reg.NewLoader()
	if !containsPath(rl.ProtectedPaths, ccDir) {
		t.Errorf("root loader missing container-cache dir %q in ProtectedPaths: %v", ccDir, rl.ProtectedPaths)
	}

	cp, err := reg.Containers().Open("personal")
	if err != nil {
		t.Fatal(err)
	}
	cl := cp.NewLoader()
	if containsPath(cl.ProtectedPaths, filepath.Dir(cacheDir)) {
		t.Errorf("container loader over-protects entire cache parent dir %q: %v", filepath.Dir(cacheDir), cl.ProtectedPaths)
	}
	if !containsPath(cl.ProtectedPaths, cacheDir) {
		t.Errorf("container loader missing root cache dir %q: %v", cacheDir, cl.ProtectedPaths)
	}
	if !containsPath(cl.ProtectedPaths, ccDir) {
		t.Errorf("container loader missing container-cache dir %q: %v", ccDir, cl.ProtectedPaths)
	}
}

func makeSelfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Untrusted Test Root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// STG-11: ImportPrefsDocument must not silently install untrusted Root CAs
// (trustedCerts) from an imported settings document.
func TestSRImportPrefsStripsTrustedCerts(t *testing.T) {
	src, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.AddTrustedCertificates(makeSelfSignedCAPEM(t)); err != nil {
		t.Fatal(err)
	}
	doc := src.Prefs().PrefsDocument()

	dst, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	_ = dst.NetworkState()
	if err := dst.Prefs().ImportPrefsDocument(doc, false); err != nil {
		t.Fatal(err)
	}
	if got := dst.TrustedCertificates(); len(got) != 0 {
		t.Fatalf("ImportPrefsDocument silently installed %d trusted root CA(s)", len(got))
	}
}

// STG-12: A superseded in-flight DiskCache write followed by Clear() must not
// leave the cleared entry on disk to resurrect on restart.
func TestSRDiskCacheSupersededClearNoResurrection(t *testing.T) {
	dir := t.TempDir()
	dc, err := OpenDiskCache(dir, 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	key := "https://victim.example/secret"
	body1 := bytes.Repeat([]byte("A"), 256<<10)
	body2 := bytes.Repeat([]byte("B"), 256<<10)

	for range 40 {
		dc.Save(&netload.CachedResponse{Key: key, URL: key, Status: 200, Body: body1})
		dc.Save(&netload.CachedResponse{Key: key, URL: key, Status: 200, Body: body2})
		dc.Clear()
		dc.flush()
		ents, _ := os.ReadDir(dir)
		if len(ents) > 0 {
			dc.close()
			dc2, err := OpenDiskCache(dir, 16<<20)
			if err != nil {
				t.Fatal(err)
			}
			defer dc2.close()
			if r, ok := dc2.Load(key); ok {
				t.Fatalf("cleared cache entry resurrected on restart (%d bytes)", len(r.Body))
			}
			t.Fatalf("leftover cache files after Clear()+flush(): %d", len(ents))
		}
	}
	dc.close()
}

// STG-13: Concurrent Cache API writes + Estimate + ClearSiteData must never
// leave stale usage accounting or resurrect bucket.json for an empty bucket.
func TestSRBucketUsageStaleAfterWipeNoResurrection(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	k := StorageKey{TopSite: "https://a.example", Origin: "https://a.example"}
	b := p.StorageBucket(k)
	cs := b.CacheStorage()
	for range 30 {
		id, err := cs.Open("c")
		if err != nil {
			t.Fatal(err)
		}
		_ = cs.Put(id, []cachestore.Entry{{
			Request:  cachestore.Request{URL: "https://a.example/x", Method: "GET"},
			Response: cachestore.Response{Type: "basic", URLList: []string{"https://a.example/x"}, Status: 200, Body: bytes.Repeat([]byte("a"), 8192)},
		}}, false)
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.Estimate()
			b.cacheChanged()
		}()
		b.wipe()
		<-done
		if err := p.Flush(); err != nil {
			t.Fatal(err)
		}
		if u := b.CacheUsage(); u != 0 {
			t.Fatalf("stale cacheUsage %d survived wipe() (actual LoadedUsage=%d)", u, cs.Usage())
		}
		if _, err := os.Stat(filepath.Join(b.dir, bucketMetaName)); !os.IsNotExist(err) {
			t.Fatalf("bucket.json resurrected after wipe(): %v", err)
		}
	}
}

// STG-14a: Private windows linked to a regular profile must not inherit
// per-site hwVideoPermissions.
func TestSRPrivateLinkBlocksHWVideoPermissions(t *testing.T) {
	reg := OpenInMemory()
	defer reg.Close()
	if err := reg.Prefs().SetExtra("hwVideoPermissions", []byte(`{"r.example":"allow"}`)); err != nil {
		t.Fatal(err)
	}
	priv := OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	priv.LinkRegular(reg)
	defer priv.Close()
	if got := priv.PermissionPrefs().Extra("hwVideoPermissions"); len(got) != 0 {
		t.Fatalf("private profile inherited hwVideoPermissions: %s", got)
	}
	// Later regular updates must also not overwrite private state.
	if err := reg.Prefs().SetExtra("hwVideoPermissions", []byte(`{"b.example":"allow"}`)); err != nil {
		t.Fatal(err)
	}
	if got := priv.PermissionPrefs().Extra("hwVideoPermissions"); len(got) != 0 {
		t.Fatalf("private profile mirrored hwVideoPermissions update: %s", got)
	}
}

// STG-14b: Private windows sharing regular bookmarks must not expose bookmark
// presence via Bucket.Persist().
func TestSRPrivateBucketPersistNoBookmarkOracle(t *testing.T) {
	reg := OpenInMemory()
	defer reg.Close()
	if _, err := reg.Bookmarks().Add("https://secret-bank.example/", "Bank"); err != nil {
		t.Fatal(err)
	}
	priv := OpenPrivate(reg.Prefs().Get(), reg.Prefs().Sites())
	priv.ShareBookmarks(reg)
	defer priv.Close()
	b := priv.StorageBucket(StorageKey{TopSite: "https://secret-bank.example", Origin: "https://secret-bank.example"})
	if b.Persist() {
		t.Fatal("private profile Bucket.Persist() returned true, leaking regular-profile bookmark")
	}
}

// STG-23: Wiped unloaded buckets are pruned from storageManager.buckets so
// empty cleared entries cannot permanently exhaust maxBuckets (buckets with
// live backend handles stay tracked so callers keep sharing one instance), and
// detached buckets share their budget across IDB/Cache/SW.
func TestSRBucketsPrunedAfterWipe(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()
	for i := range 20 {
		o := "https://s" + string(rune('a'+i)) + ".example"
		b := p.StorageBucket(StorageKey{TopSite: o, Origin: o})
		b.setCacheUsage(1024, true)
	}
	p.ClearAllSiteData()
	p.sm.mu.Lock()
	left := len(p.sm.buckets)
	p.sm.mu.Unlock()
	if left != 0 {
		t.Fatalf("ClearAllSiteData left %d empty buckets in storageManager.buckets", left)
	}

	// Detached bucket must subtract Cache API usage from IndexedDB's quota.
	db := &Bucket{m: p.sm, key: StorageKey{TopSite: "https://det.example", Origin: "https://det.example"}, detached: true}
	cs := db.CacheStorage()
	id, err := cs.Open("c")
	if err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("c"), 64<<10)
	if err := cs.Put(id, []cachestore.Entry{{
		Request:  cachestore.Request{URL: "https://det.example/r", Method: "GET"},
		Response: cachestore.Response{Type: "basic", URLList: []string{"https://det.example/r"}, Status: 200, Body: body},
	}}, false); err != nil {
		t.Fatal(err)
	}
	if q := db.partQuota(partIDB); q > MemoryBucketQuota-cs.Usage() {
		t.Fatalf("detached bucket IDB quota %d ignored cache usage %d", q, cs.Usage())
	}
}

// STG-24: localStorage values containing control characters or WTF-8 lone
// surrogates that expand past maxStorageJSONBytes are rejected, while in-quota
// control-character values must survive restart intact.
func TestSRStorageControlCharsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	s := p.LocalStorage("https://ctrl.example")
	// 1) 2.5M WTF-8 lone surrogates (\xed\xa0\x80): 2.5M UTF-16 units (< 5M) and
	// 7.5 MiB UTF-8 (< 16 MiB), yet encoding/json expands each byte to "\ufffd"
	// (45 MiB JSON > 32 MiB maxStorageJSONBytes): must be rejected cleanly.
	oversized := strings.Repeat("\xed\xa0\x80", 2_500_000)
	if err := s.Set("big", oversized); err != ErrQuotaExceeded {
		t.Fatalf("expected ErrQuotaExceeded for JSON-amplified lone surrogates, got %v", err)
	}

	// 2) An in-quota control-character value (4M NUL bytes: 4M UTF-16 units,
	// 4 MiB UTF-8, 24 MiB JSON <= 32 MiB) must save and survive restart intact.
	val := strings.Repeat("\x00", 4_000_000)
	if err := s.Set("k", val); err != nil {
		t.Fatalf("Set in-quota control-char value: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	s2 := p2.LocalStorage("https://ctrl.example")
	got, ok := s2.Get("k")
	if !ok || got != val {
		t.Fatalf("saved in-quota control-char localStorage lost/altered on restart (ok=%v len=%d want %d)", ok, len(got), len(val))
	}
}

// STG-25: Repeated SetTitle calls must not grow urlIndex.words unboundedly
// without Suggest(), must no-op when title is unchanged, and History.load must
// handle many title records linearly without wiping corrupt files silently.
func TestSRHistoryTitleChurnAndLoadBounded(t *testing.T) {
	dir := t.TempDir()
	h, err := openHistory(filepath.Join(dir, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	h.Add("https://churn.example/", "initial", time.Now())
	linesBefore := h.lines
	// Identical SetTitle must not append to journal.
	h.SetTitle("https://churn.example/", "initial")
	if h.lines != linesBefore {
		t.Fatalf("unchanged SetTitle appended to journal (%d -> %d)", linesBefore, h.lines)
	}
	// Many distinct titles must trigger urlIndex rebuild so words map stays bounded.
	for i := 0; i < 5000; i++ {
		h.SetTitle("https://churn.example/", "tok"+strings.Repeat("x", 4)+string(rune('a'+i%26))+string(rune('a'+(i/26)%26))+string(rune('a'+(i/676)%26)))
	}
	h.mu.Lock()
	wordCount := len(h.idx.words)
	h.mu.Unlock()
	if wordCount > 2000 {
		t.Fatalf("urlIndex.words grew unboundedly without Suggest(): %d words for 1 URL", wordCount)
	}

	// Corrupt non-empty history.jsonl with >1000 garbage lines must be kept aside, not silently wiped.
	badPath := filepath.Join(dir, "corrupt.jsonl")
	garbage := bytes.Repeat([]byte("not-json\n"), 1200)
	if err := os.WriteFile(badPath, garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	h2, err := openHistory(badPath)
	if err != nil {
		t.Fatal(err)
	}
	h2.close()
	ents, _ := os.ReadDir(dir)
	kept := false
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "corrupt.jsonl"+asideSuffix) {
			kept = true
		}
	}
	if !kept {
		t.Fatal("corrupt history.jsonl was silently overwritten without keepAside")
	}
}

// STG-26: Profile.Close() must detach Secure DNS and trusted certs subscriptions
// and close the DoH resolver.
func TestSRCloseDetachesSecureDNS(t *testing.T) {
	p := OpenInMemory()
	cfg, _ := json.Marshal(doh.Prefs{Mode: doh.ModeFallback, Provider: "cloudflare"})
	if err := p.Prefs().SetExtra(doh.PrefsKey, cfg); err != nil {
		t.Fatal(err)
	}
	_ = p.NetworkState()
	if r, _ := p.SecureDNS(); r == nil {
		t.Fatal("expected DoH resolver to be active")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if r, _ := p.SecureDNS(); r != nil {
		t.Fatal("Profile.Close() leaked active DoH resolver")
	}
}

// STG-27b: cleanGeometry must reject math.MinInt (which overflows absInt).
func TestSRSessionGeometryMinIntOverflow(t *testing.T) {
	g := cleanGeometry(WindowGeometry{
		HasPos:  true,
		X:       math.MinInt,
		Y:       math.MinInt,
		Display: SessionRect{X: math.MinInt, Y: math.MinInt, W: 1920, H: 1080},
	})
	if g.HasPos || g.X != 0 || g.Y != 0 {
		t.Fatalf("cleanGeometry accepted math.MinInt position: %+v", g)
	}
	if g.Display != (SessionRect{}) {
		t.Fatalf("cleanGeometry accepted math.MinInt display origin: %+v", g.Display)
	}
}

// STG-27c: Storage.Swap must reject oversized inputs immediately without
// scanning tens of megabytes in units16/jsonItemSize.
func TestSRStorageSwapHugeInputRejectedFast(t *testing.T) {
	s := NewMemoryStorage("https://big.example")
	big := strings.Repeat("a", 2*MaxStorageBytes)
	t0 := time.Now()
	for range 20 {
		if err := s.Set("k", big); err != ErrQuotaExceeded {
			t.Fatalf("expected ErrQuotaExceeded, got %v", err)
		}
	}
	if elapsed := time.Since(t0); elapsed > 100*time.Millisecond {
		t.Fatalf("20 oversized Set() calls took %v (scanned input instead of rejecting on len)", elapsed)
	}
}

// STG-28: migrateLegacy must not delete a pre-existing non-directory file at
// newDir + ".migrating", and lockDir must refuse a symlink at dir/lock on Unix.
func TestSRMigrateAndLockSymlinkSafety(t *testing.T) {
	base := t.TempDir()
	oldDir := filepath.Join(base, "old")
	newDir := filepath.Join(base, "new")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "cookies.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-existing regular file at newDir+".migrating" must survive even if
	// rename fails and copy fallback runs.
	sentinel := newDir + ".migrating"
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	origRename := renameProfile
	renameProfile = func(string, string) error { return os.ErrPermission }
	defer func() { renameProfile = origRename }()

	_, lf, err := migrateLegacy(newDir, oldDir)
	if err != nil {
		t.Fatal(err)
	}
	if lf != nil {
		lf.Close()
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep-me" {
		t.Fatalf("migrateLegacy clobbered pre-existing file %q: got %q, err %v", sentinel, got, err)
	}

	if runtime.GOOS != "windows" {
		ldir := t.TempDir()
		target := filepath.Join(base, "victim-file")
		if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(ldir, "lock")); err != nil {
			t.Fatal(err)
		}
		f, err := lockDir(ldir)
		if err == nil {
			f.Close()
			t.Fatal("lockDir followed symlink at dir/lock")
		}
	}
}

// Bucket.Estimate() must not self-deadlock when swstore.Store.Usage() triggers
// a repair on load (which previously invoked OnChange -> b.swChanged() while
// b.usageMu was already held by Estimate()).
func TestSRBucketEstimateSWRepairNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	k := StorageKey{TopSite: "https://sw.example", Origin: "https://sw.example"}
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	b := p.StorageBucket(k)
	sw := b.ServiceWorkers()
	if err := sw.Put(&swstore.Registration{
		Scope: "https://sw.example/",
		Active: &swstore.Version{
			ScriptURL: "https://sw.example/sw.js",
			Resources: []swstore.Resource{{URL: "https://sw.example/sw.js", Body: []byte("self.onfetch=()=>{}")}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	swPath := filepath.Join(b.dir, swstore.FileName)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// Plant a stray key in serviceworkers.kv so the next load repairs it.
	st, err := kv.Open(swPath, kv.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := st.Begin()
	if err := tx.Put([]byte{0x07, 0x01}, []byte("stray")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}
	st.Close()

	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	b2 := p2.StorageBucket(k)
	_ = b2.ServiceWorkers()

	done := make(chan int64, 1)
	go func() {
		u, _ := b2.Estimate()
		done <- u
	}()
	select {
	case u := <-done:
		if u <= 0 {
			t.Fatalf("Estimate() returned usage %d after repair, want > 0", u)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Bucket.Estimate() deadlocked when swstore repaired serviceworkers.kv on load")
	}
}

// STG-32: storageAccessStore.loadLocked must clamp persisted Expires to
// now + storageAccessTTL so tampered prefs cannot create permanent grants.
func TestSRStorageAccessLoadClampsTTL(t *testing.T) {
	p := OpenInMemory()
	defer p.Close()

	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	sa := p.storageAccess()
	sa.now = func() time.Time { return now }

	farFuture := now.Add(365 * 10 * 24 * time.Hour).Unix()
	raw, err := json.Marshal(map[string]saEntry{
		"https://top.example https://embed.example": {Allow: true, Expires: farFuture},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Prefs().SetExtra(storageAccessKey, raw); err != nil {
		t.Fatal(err)
	}
	if !sa.allowed("https://top.example", "https://embed.example") {
		t.Fatal("expected grant to be allowed before clamped TTL expires")
	}
	// Advance clock just past storageAccessTTL: clamped entry must now be expired.
	now = now.Add(storageAccessTTL + time.Second)
	if sa.allowed("https://top.example", "https://embed.example") {
		t.Fatal("storageAccessStore.loadLocked failed to clamp Expires to storageAccessTTL")
	}
}

// Pruning idle buckets in wipe() or StorageBucket() must preserve the
// single-bucket-per-StorageKey invariant: a cached *Bucket handle used after
// pruning must re-register (or delegate to the current canonical bucket) so
// writes stay visible to SiteDataUsage/ServiceWorkerKeys, clearable via
// ClearSiteData, closed on Profile.Close, free of quota leaks, and never cause
// split-brain on-disk access across two handles.
func TestSRPrunedBucketReRegistrationAndNoSplitBrain(t *testing.T) {
	// Scenario A: cached idle bucket pruned by ClearSiteData, then used for
	// Cache Storage, IndexedDB and Service Workers.
	dir := filepath.Join(t.TempDir(), "profA")
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	k := StorageKey{TopSite: "https://site.example", Origin: "https://site.example"}
	b1 := p.StorageBucket(k)
	_ = b1.Persisted() // cached handle with f == nil, cs == nil, sw == nil
	p.ClearSiteData("https://site.example")

	if err := cachePut(t, b1, "ghost-cache", "https://site.example/a", 16<<10); err != nil {
		t.Fatalf("cachePut after prune: %v", err)
	}
	conn1, forced1, err := idbPut(t, b1.IndexedDB(), "ghost-db", bytes.Repeat([]byte("i"), 8<<10), true)
	if err != nil {
		t.Fatalf("idbPut after prune: %v", err)
	}
	if err := swPut(t, b1, "https://site.example/", 4<<10); err != nil {
		t.Fatalf("swPut after prune: %v", err)
	}

	su := p.SiteDataUsage()
	if len(su) != 1 || su[0].Site != "https://site.example" || su[0].Bytes <= 0 {
		t.Fatalf("SiteDataUsage missed re-used pruned bucket: %+v", su)
	}
	if swk := p.ServiceWorkerKeys(); len(swk) != 1 || swk[0] != k {
		t.Fatalf("ServiceWorkerKeys missed re-used pruned bucket: %+v", swk)
	}

	// Second ClearSiteData must wipe all three stores and force-close conn1.
	p.ClearSiteData("https://site.example")
	if forced1.Load() != 1 || !conn1.Closed() {
		t.Fatalf("ClearSiteData did not force-close conn1: forced=%d closed=%v", forced1.Load(), conn1.Closed())
	}
	if cacheHas(t, b1, "ghost-cache", "https://site.example/a") {
		t.Fatal("ClearSiteData left ghost-cache behind")
	}
	if v := idbGet(t, b1.IndexedDB(), "ghost-db"); v != nil {
		t.Fatalf("ClearSiteData left ghost-db behind (%d bytes)", len(v))
	}
	if n := swScopes(t, b1); n != 0 {
		t.Fatalf("ClearSiteData left %d service worker(s) behind", n)
	}
	if su := p.SiteDataUsage(); len(su) != 0 {
		t.Fatalf("SiteDataUsage non-empty after ClearSiteData: %+v", su)
	}
	// Verify no global quota accounting leak.
	p.sm.mu.Lock()
	tot, prot := p.sm.total, p.sm.protected
	p.sm.mu.Unlock()
	if tot != 0 || prot != 0 {
		t.Fatalf("quota accounting leaked after ClearSiteData: total=%d protected=%d", tot, prot)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// Scenario B: Tab 1 holds pruned b1, Tab 2 opens b2 for the same key BEFORE
	// Tab 1 opens backends. Both tabs must share the exact same backing stores
	// with no split-brain corruption on disk and clean shutdown on Close().
	dirB := filepath.Join(t.TempDir(), "profB")
	pB, err := Open(Options{Dir: dirB, CacheBytes: -1, SaveDelay: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	k2 := StorageKey{TopSite: "https://split.example", Origin: "https://split.example"}
	if _, err := pB.Bookmarks().Add("https://split.example/", "Split"); err != nil {
		t.Fatal(err)
	}
	tab1 := pB.StorageBucket(k2)
	_ = tab1.Persisted()
	pB.ClearSiteData("https://split.example")

	tab2 := pB.StorageBucket(k2)
	if err := cachePut(t, tab2, "tab2-cache", "https://split.example/2", 16<<10); err != nil {
		t.Fatalf("tab2 cachePut: %v", err)
	}
	if err := cachePut(t, tab1, "tab1-cache", "https://split.example/1", 16<<10); err != nil {
		t.Fatalf("tab1 cachePut: %v", err)
	}
	if tab1.CacheStorage() != tab2.CacheStorage() {
		t.Fatal("pruned tab1 and tab2 opened distinct CacheStorage instances for the same StorageKey")
	}
	if tab1.IndexedDB() != tab2.IndexedDB() {
		t.Fatal("pruned tab1 and tab2 opened distinct IndexedDB factories for the same StorageKey")
	}
	if tab1.ServiceWorkers() != tab2.ServiceWorkers() {
		t.Fatal("pruned tab1 and tab2 opened distinct ServiceWorkers stores for the same StorageKey")
	}
	connB, _, err := idbPut(t, tab1.IndexedDB(), "shared-db", []byte("from-tab1"), true)
	if err != nil {
		t.Fatalf("tab1 idbPut: %v", err)
	}
	if !tab1.Persist() || !tab2.Persisted() || !tab1.Persisted() {
		t.Fatalf("Persist/Persisted disagreed across handles: tab1=%v tab2=%v", tab1.Persisted(), tab2.Persisted())
	}
	u1, _ := tab1.Estimate()
	u2, _ := tab2.Estimate()
	if u1 <= 0 || u1 != u2 || tab1.CacheUsage() != tab2.CacheUsage() {
		t.Fatalf("Estimate/CacheUsage disagreed: tab1=(%d,%d) tab2=(%d,%d)", u1, tab1.CacheUsage(), u2, tab2.CacheUsage())
	}
	if err := pB.Close(); err != nil {
		t.Fatal(err)
	}
	if !connB.Closed() {
		t.Fatal("Profile.Close() left IndexedDB connection opened via pruned handle unclosed")
	}

	// Reopen profile and confirm both caches and the database survived intact.
	pB2, err := Open(Options{Dir: dirB, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer pB2.Close()
	re := pB2.StorageBucket(k2)
	if !cacheHas(t, re, "tab1-cache", "https://split.example/1") {
		t.Fatal("tab1-cache lost on disk after reopen")
	}
	if !cacheHas(t, re, "tab2-cache", "https://split.example/2") {
		t.Fatal("tab2-cache lost on disk after reopen (split-brain corruption)")
	}
	if got := string(idbGet(t, re.IndexedDB(), "shared-db")); got != "from-tab1" {
		t.Fatalf("shared-db after reopen = %q, want %q", got, "from-tab1")
	}
	if !re.Persisted() {
		t.Fatal("persisted flag lost after reopen")
	}

	// Scenario C: Pruned bucket used after Profile.Close() or when maxBuckets
	// is full must fall back to a detached in-memory bucket (never touching
	// b.dir on disk or mutating storageManager accounting).
	dirC := filepath.Join(t.TempDir(), "profC")
	pC, err := Open(Options{Dir: dirC, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	kClosed := StorageKey{TopSite: "https://closed.example", Origin: "https://closed.example"}
	bClosed := pC.StorageBucket(kClosed)
	_ = bClosed.Persisted()
	pC.ClearSiteData("https://closed.example")
	if err := pC.Close(); err != nil {
		t.Fatal(err)
	}
	if bClosed.Persist() {
		t.Fatal("pruned bucket Persist() succeeded after Close()")
	}
	fClosed1 := bClosed.IndexedDB()
	fClosed2 := bClosed.IndexedDB()
	if fClosed1 != fClosed2 {
		t.Fatal("pruned bucket returned inconsistent IndexedDB factories after Close()")
	}
	if _, _, err := idbPut(t, fClosed1, "mem", []byte("v"), false); err != nil {
		t.Fatalf("in-memory idbPut after Close(): %v", err)
	}
	if err := cachePut(t, bClosed, "mem", "https://closed.example/x", 1024); err != nil {
		t.Fatalf("in-memory cachePut after Close(): %v", err)
	}
	if _, err := os.Stat(bClosed.dir); !os.IsNotExist(err) {
		t.Fatalf("pruned bucket wrote to disk dir %q after Close(): %v", bClosed.dir, err)
	}
	pC.sm.mu.Lock()
	if pC.sm.total != 0 || pC.sm.protected != 0 {
		t.Fatalf("pruned bucket mutated manager totals after Close(): total=%d protected=%d", pC.sm.total, pC.sm.protected)
	}
	pC.sm.mu.Unlock()

	// Scenario D: Pruned bucket when maxBuckets is full of non-idle buckets.
	dirD := filepath.Join(t.TempDir(), "profD")
	pD, err := Open(Options{Dir: dirD, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer pD.Close()
	kFull := StorageKey{TopSite: "https://full.example", Origin: "https://full.example"}
	bFull := pD.StorageBucket(kFull)
	_ = bFull.Persisted()
	pD.ClearSiteData("https://full.example")

	// Fill pD.sm.buckets with maxBuckets non-prunable (persisted) entries.
	pD.sm.mu.Lock()
	for i := 0; i < maxBuckets; i++ {
		fk := StorageKey{
			TopSite: fmt.Sprintf("https://f%d.example", i),
			Origin:  fmt.Sprintf("https://f%d.example", i),
		}
		pD.sm.buckets[fk] = &Bucket{m: pD.sm, key: fk, persisted: true}
	}
	pD.sm.mu.Unlock()

	if bFull.Persist() {
		t.Fatal("pruned bucket Persist() succeeded while maxBuckets was full")
	}
	if err := cachePut(t, bFull, "mem", "https://full.example/x", 2048); err != nil {
		t.Fatalf("detached fallback cachePut: %v", err)
	}
	if !cacheHas(t, bFull, "mem", "https://full.example/x") {
		t.Fatal("detached fallback CacheStorage did not retain writes across calls")
	}
	if _, err := os.Stat(bFull.dir); !os.IsNotExist(err) {
		t.Fatalf("pruned bucket wrote to disk dir %q while maxBuckets full: %v", bFull.dir, err)
	}
	pD.sm.mu.Lock()
	if pD.sm.total != 0 || pD.sm.protected != 0 {
		t.Fatalf("pruned detached fallback mutated manager totals: total=%d protected=%d", pD.sm.total, pD.sm.protected)
	}
	pD.sm.mu.Unlock()
}

// Concurrency stress test for -race: concurrent StorageBucket, Persist,
// Estimate, CacheStorage/ServiceWorkers writes, ClearSiteData, SiteDataUsage,
// and Flush on overlapping keys where idle buckets are repeatedly pruned and
// re-registered.
func TestSRPrunedBucketConcurrentRace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profRace")
	p, err := Open(Options{Dir: dir, CacheBytes: -1, SaveDelay: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	const site = "https://race.example"
	if _, err := p.Bookmarks().Add(site+"/", "Race"); err != nil {
		t.Fatal(err)
	}
	keys := []StorageKey{
		{TopSite: site, Origin: site},
		{TopSite: site, Origin: "https://sub.race.example"},
	}

	// Pre-cache handles that will get pruned and re-used concurrently.
	cached := []*Bucket{p.StorageBucket(keys[0]), p.StorageBucket(keys[1])}
	for _, b := range cached {
		_ = b.Persisted()
	}

	var wg sync.WaitGroup
	// Workers using pre-cached handles and freshly fetched handles concurrently.
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				k := keys[(id+i)%len(keys)]
				b := cached[(id+i)%len(cached)]
				if i%2 == 1 {
					b = p.StorageBucket(k)
				}
				_ = b.Persisted()
				if i%5 == 0 {
					_ = b.Persist()
				}
				if i%3 == 0 {
					_, _ = b.Estimate()
					_ = b.CacheUsage()
					_ = b.ServiceWorkerUsage()
				}
				cs := b.CacheStorage()
				if cid, err := cs.Open("c"); err == nil {
					_ = cs.Put(cid, []cachestore.Entry{{
						Request:  cachestore.Request{URL: fmt.Sprintf("%s/r/%d/%d", k.Origin, id, i), Method: "GET"},
						Response: cachestore.Response{Type: "basic", Status: 200, Body: bytes.Repeat([]byte("x"), 512)},
					}}, false)
				}
				sw := b.ServiceWorkers()
				_ = sw.Put(&swstore.Registration{
					Scope: k.Origin + "/",
					Active: &swstore.Version{
						ScriptURL: k.Origin + "/sw.js",
						Resources: []swstore.Resource{{URL: k.Origin + "/sw.js", Body: []byte("self.onfetch=()=>{}")}},
					},
				})
			}
		}(g)
	}

	// Concurrent clearers and readers.
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				p.ClearSiteData(site)
				_ = p.SiteDataUsage()
				_ = p.ServiceWorkerKeys()
				_ = p.Flush()
			}
		}()
	}

	wg.Wait()

	// Final clear must wipe everything cleanly with zero leaked accounting.
	p.ClearSiteData(site)
	if err := p.Flush(); err != nil {
		t.Fatal(err)
	}
	if su := p.SiteDataUsage(); len(su) != 0 {
		t.Fatalf("SiteDataUsage non-empty after final ClearSiteData: %+v", su)
	}
	if swk := p.ServiceWorkerKeys(); len(swk) != 0 {
		t.Fatalf("ServiceWorkerKeys non-empty after final ClearSiteData: %+v", swk)
	}
	p.sm.mu.Lock()
	tot, prot := p.sm.total, p.sm.protected
	p.sm.mu.Unlock()
	if tot != 0 || prot != 0 {
		t.Fatalf("manager accounting non-zero after final ClearSiteData: total=%d protected=%d", tot, prot)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and confirm zero ghost data survived on disk.
	p2, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if su := p2.SiteDataUsage(); len(su) != 0 {
		t.Fatalf("ghost SiteDataUsage after reopen: %+v", su)
	}
	for _, k := range keys {
		b := p2.StorageBucket(k)
		if names, err := b.CacheStorage().Names(); err != nil || len(names) != 0 {
			t.Fatalf("ghost caches for %+v after reopen: names=%v err=%v", k, names, err)
		}
		if regs, err := b.ServiceWorkers().List(); err != nil || len(regs) != 0 {
			t.Fatalf("ghost service workers for %+v after reopen: regs=%d err=%v", k, len(regs), err)
		}
	}
}
