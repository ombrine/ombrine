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
//	storage/idb/<h>/          one IndexedDB storage bucket per directory:
//	    bucket.json           {top, origin, persisted, lastUsed, usage}
//	    <sha>.idb             one database per file (package profile/idb)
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
// 2 GiB) in IndexedDB, all buckets together min(10 GiB, 33% of the free
// space plus the buckets' own usage); private profiles allow 256 MiB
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
// corrupt file is ignored, never a crash. Files are created 0600 and
// directories 0700. A flock on <dir>/lock keeps a second browser instance
// out.
//
// A private (incognito) profile from OpenInMemory offers the same API but
// never touches the disk. Session cookies are never written in any
// profile.
package profile

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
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
}

// DefaultDir returns the default profile directory: on Linux and BSDs
// $XDG_DATA_HOME/browser-go/profile (~/.local/share/browser-go/profile),
// on macOS ~/Library/Application Support/browser-go/profile, on Windows
// %LOCALAPPDATA%\browser-go\User Data (internal/appdirs).
func DefaultDir() (string, error) { return appdirs.ProfileDir() }

// DefaultCacheDir returns the default profile's disk cache directory:
// $XDG_CACHE_HOME/browser-go/cache (~/.cache/browser-go/cache),
// ~/Library/Caches/browser-go/cache (excluded from Time Machine backups)
// or %LOCALAPPDATA%\browser-go\Cache.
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

	closeOnce sync.Once
	closeErr  error

	// closed is set by Close (under these locks): no file is written
	// afterwards by SaveSession, the download history or a favicon store
	// opened later
	closed    bool
	sessionMu sync.Mutex        // SaveSession (also serializes writers)
	dlHist    *DownloadHistory // DownloadHistory (under faviconsMu)
}

// OpenInMemory returns a private profile: same API, nothing is ever
// written to disk, and everything is gone once it is dropped.
func OpenInMemory() *Profile {
	p := &Profile{
		jar:   netload.NewCookieJar(),
		hsts:  netload.NewHSTS(),
		cache: netload.NewCache(0),
		net:   netload.NewNetworkState(false),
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

// Open opens (creating if needed) the profile directory and loads its
// state. It fails with ErrLocked if another instance has it open.
func Open(opts Options) (*Profile, error) {
	dir, cacheDir := opts.Dir, opts.CacheDir
	var lf *os.File // lock already held (migrateLegacy)
	moveCache := false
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
		if dir, lf, err = migrateLegacy(d, appdirs.LegacyProfileDir()); err != nil {
			return nil, err
		}
		moveCache = dir == d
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
		if lf, err = lockDir(dir); err != nil {
			return nil, err
		}
	}
	if moveCache {
		migrateCache(dir, cacheDir) // under the lock
	}
	delay := opts.SaveDelay
	if delay <= 0 {
		delay = DefaultSaveDelay
	}
	p := &Profile{dir: dir, lockFile: lf, jar: netload.NewCookieJar(), hsts: netload.NewHSTS(),
		cache: netload.NewCache(opts.MemoryCacheBytes), net: netload.NewNetworkState(true)}

	p.loadCookies()
	p.cookieSaver = newSaver(delay, p.saveCookies)
	p.jar.OnChange = p.cookieSaver.mark

	p.loadHSTS()
	p.hstsSaver = newSaver(delay, p.saveHSTS)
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
	return p, nil
}

// Dir returns the profile directory ("" for in-memory profiles).
func (p *Profile) Dir() string { return p.dir }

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
	// settings read per request/cookie operation, so a change in
	// about:settings applies without reconfiguring loaders
	l.GPC = p.gpcEnabled
	p.jar.SetThirdPartyBlocker(p.thirdPartyCookiesBlocked)
	if p.dir != "" {
		// pages may never read the profile through file: URLs
		l.ProtectedPaths = append(l.ProtectedPaths, p.dir)
	}
	if p.disk != nil {
		l.ProtectedPaths = append(l.ProtectedPaths, p.disk.dir)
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
	return errors.Join(p.cookieSaver.flush(), p.hstsSaver.flush(), p.storage.flush(), p.sm.flush(), p.faviconStore().flush())
}

// Close flushes pending state, closes files and releases the directory
// lock. The profile stays usable afterwards, but nothing more is written.
func (p *Profile) Close() error {
	p.closeOnce.Do(func() {
		p.sessionMu.Lock()
		faviconsMu.Lock()
		p.closed = true
		dh := p.dlHist
		faviconsMu.Unlock()
		p.sessionMu.Unlock()
		if dh != nil {
			dh.close()
		}
		p.net.CloseConnections() // every partition's idle and preconnected connections
		errs := []error{p.cookieSaver.close(), p.hstsSaver.close(), p.storage.close(), p.sm.close(), p.history.close(), p.bookmarks.close(), p.prefs.close(), p.faviconStore().close()}
		if p.disk != nil {
			p.disk.close()
		}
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
}

type cookieFile struct {
	Version int            `json:"version"`
	Cookies []storedCookie `json:"cookies"`
}

func (p *Profile) cookiePath() string { return filepath.Join(p.dir, "cookies.json") }

func (p *Profile) loadCookies() {
	b, err := readFileLimited(p.cookiePath(), maxStateFile)
	if err != nil || b == nil {
		return
	}
	var f cookieFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		return // corrupt or unknown: start empty, overwritten on next save
	}
	cs := make([]netload.Cookie, 0, len(f.Cookies))
	for _, c := range f.Cookies {
		ss := http.SameSite(c.SameSite)
		if ss < 0 || ss > http.SameSiteNoneMode {
			ss = http.SameSiteDefaultMode
		}
		cs = append(cs, netload.Cookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path,
			HostOnly: c.HostOnly, Secure: c.Secure, HttpOnly: c.HttpOnly, SameSite: ss, Persistent: true,
			Expires: c.Expires, Created: c.Created, LastAccess: c.LastAccess})
	}
	p.jar.Import(cs) // drops expired cookies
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
			Expires: c.Expires, Created: c.Created, LastAccess: c.LastAccess})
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

func (p *Profile) loadHSTS() {
	b, err := readFileLimited(p.hstsPath(), maxStateFile)
	if err != nil || b == nil {
		return
	}
	var f hstsFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		return
	}
	p.hsts.Import(f.Entries)
}

func (p *Profile) saveHSTS() error {
	b, err := json.Marshal(hstsFile{Version: formatVersion, Entries: p.hsts.Entries()})
	if err != nil {
		return err
	}
	return writeFileAtomic(p.hstsPath(), b)
}
