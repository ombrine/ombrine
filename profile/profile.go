// Package profile is the browser's on-disk user profile: persistent
// cookies, HSTS entries, the HTTP disk cache, partitioned localStorage
// and IndexedDB storage buckets, history and bookmarks, kept in one
// directory (default: the OS's application data folder, see DefaultDir;
// the default profile's disk cache lives in the OS's cache folder, see
// DefaultCacheDir).
//
// Layout of the profile directory:
//
//	lock                      flock held by the running instance
//	cookies.json, hsts.json   persistent cookies, learned HSTS hosts
//	history.jsonl             append-only history journal
//	bookmarks.json            bookmark tree (format 2: folders; 1 is migrated)
//	favicons.json             favicons of visited sites (favicons.go)
//	prefs.json                settings and per-site overrides (prefs.go)
//	session.json              open tabs of the last session (session.go)
//	cache/                    HTTP disk cache (except the default profile's)
//	localstorage/<h>.json     one localStorage area per file
//	storage/idb/<h>/          one storage bucket per directory:
//	    bucket.json           {top, origin, persisted, lastUsed, usage, cacheUsage, swUsage}
//	    <sha>.idb             one IndexedDB database per file (package profile/idb)
//	    caches.kv             Cache API caches (package profile/cachestore)
//	    serviceworkers.kv     Service Worker registrations (package profile/swstore)
//
// Files other packages keep in the profile directory:
//
//	passwords.vault           encrypted passwords and addresses (profile/vault)
//	downloads.json            download list (package download)
//	contentblock/             filter lists, their cache, my-filters.txt and
//	                          user-styles.json (package contentblock)
//	Dictionaries/             spelling dictionaries (package spell)
//
// This layout is stable: file names and formats change only
// compatibly (bookmarks.json has a format number; readers keep
// accepting older files). Package profile/backup exports the user's
// data (not cookies, site storage or the cache) to one encrypted file
// in the same per-file formats.
//
// Site storage (localStorage, IndexedDB) is partitioned like Chrome's:
// a StorageKey is (top-level site, origin), so a third-party frame gets
// separate storage under every top-level site. localStorage files of
// first-party areas are named hex(sha256(origin))[:32] (the layout from
// before partitioning, so old data is the origin's first-party data);
// third-party areas use hex(sha256(top + "\x00" + origin))[:32] and
// record the top-level site. Bucket directories are always named
// hex(sha256(top + "\x00" + origin))[:32].
//
// Quotas (see MaxBucketQuota): a bucket may store min(10% of the disk,
// 2 GiB) in IndexedDB and the Cache API together, all buckets
// together min(10 GiB, 33% of the free space plus the buckets' own
// usage); private profiles allow 256 MiB
// per bucket and 1 GiB in all. When the buckets exceed the global quota
// whole buckets are evicted, least recently used first; buckets that
// have open connections, and persisted buckets (navigator.storage.
// persist() is granted to bookmarked sites), are never evicted.
// localStorage keeps its own 5 MiB per area limit (enforced by webapi)
// and is not counted. ClearSiteData, ClearOriginData and
// ClearAllSiteData delete site storage for the settings page.
//
// Formats are deliberately simple and robust: small state is JSON written
// with write-temp/fsync/rename (so a crash leaves the old or the new file,
// never a mix), history is an append-only JSON-lines journal, and cache
// entries are self-validating files (length + CRC32). A truncated or
// corrupt file is ignored, never a crash, and never saved over unless a
// copy was kept aside (keepAside). Files are created 0600 and
// directories 0700. A lock on <dir>/lock (flock on Unix, LockFileEx on
// Windows; released when the process ends) keeps a second browser
// instance out.
//
// A private (incognito) profile from OpenInMemory offers the same API but
// never touches the disk. Session cookies are never written in any
// profile.
package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/appdirs"
	"browser/netload"
)

// Defaults.
const (
	DefaultCacheBytes = 256 << 20
	DefaultSaveDelay  = time.Second
	formatVersion     = 1
)

// ErrLocked is returned by Open when another process holds the profile.
var ErrLocked = errors.New("profile: profile directory is in use by another browser instance")

// Options configures Open.
type Options struct {
	// Dir is the profile directory; "" means DefaultDir(), migrating a
	// profile left by older versions in ~/.local/share (see
	// migrateLegacy).
	Dir string
	// CacheDir is the disk cache directory; "" means DefaultCacheDir()
	// for the default profile and Dir/cache for any other.
	CacheDir string
	// CacheBytes is the disk cache budget (default 256 MiB; < 0 disables
	// the disk cache).
	CacheBytes int64
	// MemoryCacheBytes is the in-memory HTTP cache size (default
	// netload.DefaultCacheBytes).
	MemoryCacheBytes int64
	// SaveDelay debounces writes of cookies, HSTS entries and
	// localStorage (default 1s). Flush and Close write immediately.
	SaveDelay time.Duration
	// LockWait is how long Open keeps trying while another process
	// holds the profile lock before it fails with ErrLocked (default 0:
	// at once). A browser that is exiting, or was just killed, releases
	// the lock within moments: a relaunch right after should wait for
	// it rather than fall back to a temporary profile.
	LockWait time.Duration
}

// DefaultDir returns the default profile directory: on Linux and BSDs
// $XDG_DATA_HOME/ombrine/profile (~/.local/share/ombrine/profile),
// on macOS ~/Library/Application Support/Ombrine/profile, on Windows
// %LOCALAPPDATA%\Ombrine\User Data (internal/appdirs).
func DefaultDir() (string, error) { return appdirs.ProfileDir() }

// DefaultCacheDir returns the default profile's disk cache directory:
// $XDG_CACHE_HOME/ombrine/cache (~/.cache/ombrine/cache),
// ~/Library/Caches/Ombrine/cache (excluded from Time Machine backups)
// or %LOCALAPPDATA%\Ombrine\Cache.
func DefaultCacheDir() (string, error) { return appdirs.CacheDir() }

// Profile is an open user profile. All methods are goroutine-safe.
type Profile struct {
	dir      string // "" for in-memory profiles
	lockFile *os.File

	jar   *netload.CookieJar
	hsts  *netload.HSTS
	cache *netload.Cache
	disk  *DiskCache
	// net is the DNS and TLS session cache state of the profile's
	// loaders (memory only; no TLS resumption in private profiles)
	net *netload.NetworkState

	cookieSaver *saver
	hstsSaver   *saver

	storage   *storageSet
	sm        *storageManager // IndexedDB storage buckets (buckets.go)
	history   *History
	bookmarks *Bookmarks
	prefs     *PrefStore
	favicons  *Favicons // favicons.go (opened on first use)
	private   bool      // a private-browsing profile (OpenPrivate)
	bmShared  bool      // bookmarks are the regular profile's (ShareBookmarks)
	regular   *Profile  // a private profile's regular profile (LinkRegular, privatelink.go)
	regSub    func()    // stops mirroring the regular profile's settings (LinkRegular)

	// containers (containers.go): parent is the root profile of a
	// container profile (ctrID its container), whose own permission
	// decisions are in permPrefs; ns is the isolation namespace
	// (Namespace); ctrs is a root profile's container set
	parent    *Profile
	ctrID     string
	permPrefs *PrefStore
	ns        string
	ctrs      atomic.Pointer[ContainerSet]
	ctrsOnce  sync.Once
	saveDelay time.Duration

	closeOnce sync.Once
	closeErr  error

	// closed is set by Close (under these locks): no file is written
	// afterwards by SaveSession, the download history or a favicon store
	// opened later
	closed    bool
	sessionMu sync.Mutex       // SaveSession (also serializes writers)
	dlHist    *DownloadHistory // DownloadHistory (under faviconsMu)

	sdns   secureDNSState    // DNS over HTTPS resolver of net (securedns.go)
	tcerts trustedCertsState // added root certificates of net (trustedcerts.go)
}

// OpenInMemory returns a private profile: same API, nothing is ever
// written to disk, and everything is gone once it is dropped.
func OpenInMemory() *Profile {
	p := &Profile{
		jar:   netload.NewCookieJar(),
		hsts:  netload.NewHSTS(),
		cache: netload.NewCache(0),
		net:   netload.NewNetworkState(false),
		ns:    newNamespace("mem:"),
	}
	p.storage = newStorageSet("", 0)
	p.sm = newStorageManager(p, "", 0)
	p.history = &History{}
	p.bookmarks = &Bookmarks{}
	p.prefs = NewMemoryPrefs(DefaultPrefs())
	return p
}

// OpenInMemoryWithPrefs is OpenInMemory with initial settings (e.g. the
// user's regular profile's, from ReadPrefs); changes stay in memory.
func OpenInMemoryWithPrefs(prefs Prefs, sites []SiteEntry) *Profile {
	p := OpenInMemory()
	p.prefs = NewMemoryPrefs(prefs)
	for _, e := range sites {
		p.prefs.SetSite(e.Site, e.SiteSettings)
	}
	return p
}

// OpenPrivate is OpenInMemoryWithPrefs for private browsing (a private
// window, the -private flag): Private reports true, so pages such as the
// new tab page can say so.
func OpenPrivate(prefs Prefs, sites []SiteEntry) *Profile {
	p := OpenInMemoryWithPrefs(prefs, sites)
	p.private = true
	return p
}

// Private reports whether p is a private-browsing profile (OpenPrivate),
// not merely a temporary in-memory one.
func (p *Profile) Private() bool { return p != nil && p.private }

// ShareBookmarks makes private profile p use the bookmarks of from, the
// regular profile of the same run, as Firefox's and Chromium's private
// windows do: the bookmarks are shown, and bookmarks added or changed in
// a private window are saved to the regular profile. p's Close leaves
// them open. Call it before p is used; it does nothing unless p is
// private and from is a regular profile.
func (p *Profile) ShareBookmarks(from *Profile) {
	if p == nil || !p.private || from == nil || from.private || from.bookmarks == nil || from == p {
		return
	}
	p.bookmarks, p.bmShared = from.bookmarks, true
}

// BookmarksShared reports whether p uses another profile's bookmarks
// (ShareBookmarks).
func (p *Profile) BookmarksShared() bool { return p != nil && p.bmShared }

// Open opens (creating if needed) the profile directory and loads its
// state. It fails with ErrLocked if another instance has it open.
func Open(opts Options) (*Profile, error) {
	dir, cacheDir := opts.Dir, opts.CacheDir
	var lf *os.File // lock already held (migrateLegacy)
	moveCache, moveLegacyCache := false, false
	if dir == "" {
		d, err := DefaultDir()
		if err != nil {
			return nil, err
		}
		if cacheDir == "" {
			if cacheDir, err = DefaultCacheDir(); err != nil {
				return nil, err
			}
		}
		old := legacyProfileDir()
		_, serr := os.Lstat(d)
		fresh := errors.Is(serr, fs.ErrNotExist)
		if dir, lf, err = migrateLegacy(d, old); err != nil {
			return nil, err
		}
		moveCache = dir == d
		moveLegacyCache = moveCache && fresh && old != ""
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		if lf != nil {
			lf.Close()
		}
		return nil, err
	}
	if cacheDir == "" {
		cacheDir = filepath.Join(dir, "cache")
	}
	if err := ensureDir(dir); err != nil {
		if lf != nil {
			lf.Close()
		}
		return nil, err
	}
	if lf == nil {
		if lf, err = lockDirWait(dir, opts.LockWait); err != nil {
			return nil, err
		}
	}
	if moveCache {
		migrateCache(dir, cacheDir) // under the lock
	}
	if moveLegacyCache {
		moveCacheDir(appdirs.LegacyCacheDir(), cacheDir) // the profile was just migrated (migrate.go)
	}
	delay := opts.SaveDelay
	if delay <= 0 {
		delay = DefaultSaveDelay
	}
	p := &Profile{dir: dir, lockFile: lf, jar: netload.NewCookieJar(), hsts: netload.NewHSTS(),
		cache: netload.NewCache(opts.MemoryCacheBytes), net: netload.NewNetworkState(true), saveDelay: delay}

	// a file that could not be loaded is set aside first, or, if that
	// fails, never written in this run (its saver stays nil)
	p.cookieSaver = saverIf(p.loadCookies(), delay, p.saveCookies)
	p.jar.OnChange = p.cookieSaver.mark

	p.hstsSaver = saverIf(p.loadHSTS(), delay, p.saveHSTS)
	p.hsts.OnChange = p.hstsSaver.mark

	if opts.CacheBytes >= 0 {
		budget := opts.CacheBytes
		if budget == 0 {
			budget = DefaultCacheBytes
		}
		dc, err := OpenDiskCache(cacheDir, budget)
		if err != nil {
			lf.Close()
			return nil, err
		}
		p.disk = dc
		p.cache.Store = dc
	}

	sdir := filepath.Join(dir, "localstorage")
	if err := ensureDir(sdir); err != nil {
		lf.Close()
		return nil, err
	}
	p.storage = newStorageSet(sdir, delay)
	p.sm = newStorageManager(p, filepath.Join(dir, "storage", "idb"), delay)

	if p.history, err = openHistory(filepath.Join(dir, "history.jsonl")); err != nil {
		lf.Close()
		return nil, err
	}
	p.bookmarks = openBookmarks(filepath.Join(dir, "bookmarks.json"))
	p.prefs = openPrefs(filepath.Join(dir, prefsFileName))
	p.clearOnExit() // privacy.go: a crash skipped the clearing at Close
	return p, nil
}

// Dir returns the profile directory ("" for in-memory profiles); a
// container profile's is its root profile's (containers.go).
func (p *Profile) Dir() string {
	if p.parent != nil {
		return p.parent.dir
	}
	return p.dir
}

// InMemory reports whether this is a private profile.
func (p *Profile) InMemory() bool { return p.dir == "" }

// Cookies returns the cookie jar. Persistent cookies are saved (debounced)
// whenever they change; session cookies stay in memory.
func (p *Profile) Cookies() *netload.CookieJar { return p.jar }

// HSTS returns the HSTS store (preload list + persisted dynamic entries).
func (p *Profile) HSTS() *netload.HSTS { return p.hsts }

// Cache returns the HTTP cache: memory, backed by the disk cache unless
// the profile is in memory or the disk cache is disabled.
func (p *Profile) Cache() *netload.Cache { return p.cache }

// DiskCache returns the on-disk cache store (nil if none).
func (p *Profile) DiskCache() *DiskCache { return p.disk }

// History returns the browsing history.
func (p *Profile) History() *History { return p.history }

// Bookmarks returns the bookmarks.
func (p *Profile) Bookmarks() *Bookmarks { return p.bookmarks }

// Prefs returns the settings store (never nil).
func (p *Profile) Prefs() *PrefStore { return p.prefs }

// ConfigureLoader points l's cookie jar, cache and HSTS store at this
// profile. Call it before l's first Fetch.
func (p *Profile) ConfigureLoader(l *netload.Loader) {
	l.Jar = p.jar
	l.Cache = p.cache
	l.HSTS = p.hsts
	l.Net = p.net
	p.attachSecureDNS()    // DNS over HTTPS per the prefs (securedns.go)
	p.attachTrustedCerts() // added root certificates (trustedcerts.go)
	// settings read per request/cookie operation, so a change in
	// about:settings applies without reconfiguring loaders
	l.GPC = p.gpcEnabled
	p.jar.SetThirdPartyPolicy(p.thirdPartyCookiePolicy) // privacy.go
	// pages may never read the profile or its disk caches through file: URLs
	addProtected := func(path string) {
		if path != "" {
			l.ProtectedPaths = append(l.ProtectedPaths, path)
		}
	}
	addProtected(p.Dir())
	if p.disk != nil {
		addProtected(p.disk.dir)
		if p.parent == nil {
			addProtected(filepath.Join(filepath.Dir(p.disk.dir), "container-cache"))
		}
	}
	if r := p.parent; r != nil && r.disk != nil {
		addProtected(r.disk.dir)
		addProtected(filepath.Join(filepath.Dir(r.disk.dir), "container-cache"))
	}
	if r := p.regular; r != nil {
		addProtected(r.Dir())
		if r.disk != nil {
			addProtected(r.disk.dir)
			addProtected(filepath.Join(filepath.Dir(r.disk.dir), "container-cache"))
		}
	}
}

func (p *Profile) gpcEnabled() bool { return p.prefs != nil && p.prefs.GPC() }

func (p *Profile) thirdPartyCookiesBlocked() bool {
	return p.prefs != nil && p.prefs.BlockThirdPartyCookies()
}

// ClearNetworkState forgets the cached DNS answers and TLS sessions of
// the profile's loaders and closes their idle and preconnected
// connections (part of clearing cookies and site data: these would
// otherwise let a site recognize a returning browser).
func (p *Profile) ClearNetworkState() { p.net.Clear() }

// NewLoader returns a netload.Loader using this profile's state. Several
// loaders (e.g. one per tab) may share a profile.
func (p *Profile) NewLoader() *netload.Loader {
	l := &netload.Loader{}
	p.ConfigureLoader(l)
	return l
}

// Flush writes all pending state now.
func (p *Profile) Flush() error {
	if p.parent != nil {
		return p.flushContainer() // containers.go
	}
	var cerr error
	if cs := p.ctrs.Load(); cs != nil {
		cerr = cs.flush()
	}
	return errors.Join(cerr, p.cookieSaver.flush(), p.hstsSaver.flush(), p.storage.flush(), p.sm.flush(), p.faviconStore().flush())
}

// Close flushes pending state, closes files and releases the directory
// lock. The profile stays usable afterwards, but nothing more is written.
func (p *Profile) Close() error {
	p.closeOnce.Do(func() {
		if p.parent != nil {
			p.closeErr = p.closeContainer() // containers.go: its own stores only
			return
		}
		p.clearOnExit() // privacy.go: before the containers close, it clears them too
		p.sessionMu.Lock()
		faviconsMu.Lock()
		p.closed = true
		dh := p.dlHist
		fav := p.favicons
		faviconsMu.Unlock()
		p.sessionMu.Unlock()
		if p.regSub != nil {
			p.regSub() // privatelink.go
		}
		p.detachRootPrefs() // privacy.go: stop DoH resolver and prefs subscriptions

		// Close independent stores concurrently so per-store fsyncs overlap,
		// keeping lockFile open until every write is durably on disk.
		var tasks []func() error
		if cs := p.ctrs.Load(); cs != nil {
			tasks = append(tasks, cs.close)
		}
		if dh != nil {
			tasks = append(tasks, func() error { dh.close(); return nil })
		}
		tasks = append(tasks,
			func() error { p.net.CloseConnections(); return nil },
			p.cookieSaver.close,
			p.hstsSaver.close,
			p.storage.close,
			p.sm.close,
			p.history.close,
			p.prefs.close,
			fav.close,
		)
		if !p.bmShared { // shared bookmarks stay the regular profile's to close
			tasks = append(tasks, p.bookmarks.close)
		}
		if p.disk != nil {
			tasks = append(tasks, func() error { p.disk.closeFast(); return nil })
		}
		errs := make([]error, len(tasks))
		var wg sync.WaitGroup
		wg.Add(len(tasks))
		for i, fn := range tasks {
			i, fn := i, fn
			go func() {
				defer wg.Done()
				errs[i] = fn()
			}()
		}
		wg.Wait()
		if p.lockFile != nil {
			errs = append(errs, p.lockFile.Close())
		}
		p.closeErr = errors.Join(errs...)
	})
	return p.closeErr
}

// --- cookies ---

type storedCookie struct {
	Name       string    `json:"name"`
	Value      string    `json:"value"`
	Domain     string    `json:"domain"`
	Path       string    `json:"path"`
	HostOnly   bool      `json:"hostOnly,omitempty"`
	Secure     bool      `json:"secure,omitempty"`
	HttpOnly   bool      `json:"httpOnly,omitempty"`
	SameSite   int       `json:"sameSite,omitempty"`
	Expires    time.Time `json:"expires"`
	Created    time.Time `json:"created"`
	LastAccess time.Time `json:"lastAccess"`
	Partition  string    `json:"partition,omitempty"` // netload cookie partition key
}

type cookieFile struct {
	Version int            `json:"version"`
	Cookies []storedCookie `json:"cookies"`
}

func (p *Profile) cookiePath() string { return filepath.Join(p.dir, "cookies.json") }

// loadCookies loads cookies.json and reports whether it may be saved
// over (readState, keepAside).
func (p *Profile) loadCookies() bool {
	b, save := readState(p.cookiePath(), maxStateFile)
	if b == nil {
		return save
	}
	var f cookieFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		// corrupt or from another version: kept aside before the
		// (empty) jar saves over it
		return keepAside(p.cookiePath(), b, "corrupt or unknown format")
	}
	cs := make([]netload.Cookie, 0, len(f.Cookies))
	for _, c := range f.Cookies {
		ss := http.SameSite(c.SameSite)
		if ss < 0 || ss > http.SameSiteNoneMode {
			ss = http.SameSiteDefaultMode
		}
		cs = append(cs, netload.Cookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path,
			HostOnly: c.HostOnly, Secure: c.Secure, HttpOnly: c.HttpOnly, SameSite: ss, Persistent: true,
			Expires: c.Expires, Created: c.Created, LastAccess: c.LastAccess, Partition: c.Partition})
	}
	p.jar.Import(cs) // drops expired cookies (and malformed partitions)
	return true
}

func (p *Profile) saveCookies() error {
	now := time.Now()
	f := cookieFile{Version: formatVersion, Cookies: []storedCookie{}}
	for _, c := range p.jar.All() {
		if !c.Persistent || !c.Expires.After(now) {
			continue // session cookies never touch the disk
		}
		f.Cookies = append(f.Cookies, storedCookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path,
			HostOnly: c.HostOnly, Secure: c.Secure, HttpOnly: c.HttpOnly, SameSite: int(c.SameSite),
			Expires: c.Expires, Created: c.Created, LastAccess: c.LastAccess, Partition: c.Partition})
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writeFileAtomic(p.cookiePath(), b)
}

// --- HSTS ---

type hstsFile struct {
	Version int                 `json:"version"`
	Entries []netload.HSTSEntry `json:"entries"`
}

func (p *Profile) hstsPath() string { return filepath.Join(p.dir, "hsts.json") }

// loadHSTS loads hsts.json and reports whether it may be saved over.
func (p *Profile) loadHSTS() bool {
	b, save := readState(p.hstsPath(), maxStateFile)
	if b == nil {
		return save
	}
	var f hstsFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		return keepAside(p.hstsPath(), b, "corrupt or unknown format")
	}
	p.hsts.Import(f.Entries)
	return true
}

func (p *Profile) saveHSTS() error {
	b, err := json.Marshal(hstsFile{Version: formatVersion, Entries: p.hsts.Entries()})
	if err != nil {
		return err
	}
	return writeFileAtomic(p.hstsPath(), b)
}
