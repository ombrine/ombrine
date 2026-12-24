package profile

// Containers: named identities inside one profile (Firefox's
// Multi-Account Containers), e.g. Personal, Work, Shopping and Banking.
// A container tab gets a container profile: a *Profile with its own
// cookie jar, HSTS store, HTTP cache (memory and disk), DNS/TLS network
// state, localStorage and IndexedDB buckets and permission store
// (PermissionPrefs: camera/microphone decisions, the media device-id
// salt), built like a private window's in-memory profile but kept on
// disk. History, bookmarks, favicons, settings and site settings
// (Prefs) and the download history are the root profile's: a container
// profile's accessors return the root's objects. (The UI saves the
// session through the window's root profile; a tab records its
// container in SessionTab.Container.)
//
// Isolation is by construction rather than by key: no per-request key
// names the container, every store a page reaches through its Profile
// and Loader is a different object, so the storage and network
// partitions inside a container (top-level site) combine with it into
// (container, top-level site). Process-wide registries that are not
// profile objects (BroadcastChannel, Web Locks, the JS code cache) use
// Namespace in their keys.
//
// Layout (under the root profile directory):
//
//	containers.json             definitions and site assignments
//	containers/<id>/            one container's data:
//	    cookies.json, hsts.json, prefs.json (permissions only),
//	    localstorage/, storage/idb/
//	<cache dir>/../container-cache/<id>/   its HTTP disk cache
//
// Private profiles have no containers (Containers returns nil).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"browser/netload"
)

// Container limits.
const (
	MaxContainers       = 32
	MaxContainerSites   = 2000
	MaxContainerName    = 40 // runes
	maxContainerID      = 32
	maxContainersFile   = 1 << 20
	ContainerCacheBytes = 64 << 20 // disk cache budget of one container
	// containerMemCacheBytes is a container's in-memory HTTP cache
	// budget (the root profile's is netload.DefaultCacheBytes)
	containerMemCacheBytes = 16 << 20
)

// ContainerColors are the colour names a container may have (the tab
// group palette of the UI; Firefox's turquoise is cyan here).
var ContainerColors = []string{"blue", "cyan", "green", "yellow", "orange", "red", "pink", "purple", "grey"}

// Container describes one container.
type Container struct {
	ID    string `json:"id"`    // stable: [a-z0-9-], at most 32 bytes
	Name  string `json:"name"`  // shown in the tab strip and menus
	Color string `json:"color"` // one of ContainerColors
}

// ContainerSite is a site assignment ("always open example.com in
// Work").
type ContainerSite struct {
	Site string // SiteKey form: "example.com"
	ID   string
}

// DefaultContainers are created the first time a profile's containers
// are used (Firefox's defaults).
var DefaultContainers = []Container{
	{ID: "personal", Name: "Personal", Color: "blue"},
	{ID: "work", Name: "Work", Color: "orange"},
	{ID: "shopping", Name: "Shopping", Color: "pink"},
	{ID: "banking", Name: "Banking", Color: "green"},
}

// Errors of ContainerSet.
var (
	ErrNoContainer       = errors.New("profile: no such container")
	ErrTooManyContainers = errors.New("profile: too many containers")
	ErrContainerName     = errors.New("profile: invalid container name")
	ErrContainerSites    = errors.New("profile: too many container site assignments")
)

// ContainerSet holds a root profile's containers. Goroutine-safe.
type ContainerSet struct {
	root *Profile
	path string // "" in memory

	mu     sync.Mutex
	list   []Container
	sites  map[string]string   // SiteKey -> container ID
	open   map[string]*Profile // opened container profiles
	closed bool

	subMu  sync.Mutex
	subs   map[int]func()
	nextID int
}

var nsSeq atomic.Uint64

// newNamespace returns a process-unique namespace with prefix.
func newNamespace(prefix string) string {
	return prefix + strconv.FormatUint(nsSeq.Add(1), 10)
}

// Containers returns the profile's containers (loaded on first use, the
// defaults created if there is no containers.json yet). nil for private
// profiles and for container profiles themselves.
func (p *Profile) Containers() *ContainerSet {
	if p == nil || p.private || p.parent != nil {
		return nil
	}
	p.ctrsOnce.Do(func() {
		s := &ContainerSet{root: p, sites: map[string]string{}, open: map[string]*Profile{}}
		if p.dir != "" {
			s.path = filepath.Join(p.dir, "containers.json")
		}
		if !s.load() {
			s.list = append([]Container(nil), DefaultContainers...)
		}
		p.ctrs.Store(s)
	})
	return p.ctrs.Load()
}

// Root returns the profile a container profile belongs to (p itself for
// other profiles).
func (p *Profile) Root() *Profile {
	if p != nil && p.parent != nil {
		return p.parent
	}
	return p
}

// ContainerID returns the container of a container profile ("" for
// other profiles).
func (p *Profile) ContainerID() string {
	if p == nil {
		return ""
	}
	return p.ctrID
}

// Namespace identifies the profile's isolation domain for process-wide
// state that is not kept in the profile (BroadcastChannel, Web Locks,
// the JS code cache): "" for the on-disk profile (there is one per
// process), a process-unique value for every in-memory (private) and
// container profile.
func (p *Profile) Namespace() string {
	if p == nil {
		return ""
	}
	return p.ns
}

// PermissionPrefs returns the store of the profile's permission
// decisions (engine/permissions.go: camera, microphone, the device-id
// salt): a container's own, else Prefs.
func (p *Profile) PermissionPrefs() *PrefStore {
	if p.permPrefs != nil {
		return p.permPrefs
	}
	return p.prefs
}

type containersFile struct {
	Version    int               `json:"version"`
	Containers []Container       `json:"containers"`
	Sites      map[string]string `json:"sites,omitempty"`
}

// load reads containers.json; false if there is none (or it is
// unreadable), so the defaults apply.
func (s *ContainerSet) load() bool {
	if s.path == "" {
		return false
	}
	b, err := readFileLimited(s.path, maxContainersFile)
	if err != nil || b == nil {
		return false
	}
	list, sites, ok := decodeContainers(b)
	if !ok {
		return false
	}
	s.list, s.sites = list, sites
	return true
}

// decodeContainers parses and sanitizes a containers.json (untrusted:
// the file may be damaged or edited). Invalid entries are dropped.
func decodeContainers(b []byte) ([]Container, map[string]string, bool) {
	var f containersFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion {
		return nil, nil, false
	}
	list := []Container{}
	seen := map[string]bool{}
	for _, c := range f.Containers {
		if len(list) >= MaxContainers {
			break
		}
		name, ok := cleanContainerName(c.Name)
		if !validContainerID(c.ID) || seen[c.ID] || !ok {
			continue
		}
		seen[c.ID] = true
		list = append(list, Container{ID: c.ID, Name: name, Color: cleanContainerColor(c.Color)})
	}
	sites := map[string]string{}
	keys := make([]string, 0, len(f.Sites))
	for k := range f.Sites {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(sites) >= MaxContainerSites {
			break
		}
		id := f.Sites[k]
		if site := NormalizeSite(k); site != "" && seen[id] {
			sites[site] = id
		}
	}
	return list, sites, true
}

func validContainerID(id string) bool {
	if id == "" || len(id) > maxContainerID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// cleanContainerName trims a name and refuses empty, overlong or
// control-character names.
func cleanContainerName(n string) (string, bool) {
	n = strings.TrimSpace(n)
	if n == "" || !utf8.ValidString(n) || utf8.RuneCountInString(n) > MaxContainerName {
		return "", false
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return "", false // controls and bidi overrides (spoofable labels)
		}
	}
	return n, true
}

func cleanContainerColor(c string) string {
	for _, x := range ContainerColors {
		if x == c {
			return c
		}
	}
	return "blue"
}

// saveLocked writes containers.json (s.mu held).
func (s *ContainerSet) saveLocked() error {
	if s.path == "" || s.closed {
		return nil
	}
	f := containersFile{Version: formatVersion, Containers: s.list, Sites: s.sites}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b)
}

// Subscribe registers fn to be called (on the changing goroutine) after
// every change of the definitions or assignments, and after a
// container's data was cleared or the container removed.
func (s *ContainerSet) Subscribe(fn func()) (cancel func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.subs == nil {
		s.subs = map[int]func(){}
	}
	id := s.nextID
	s.nextID++
	s.subs[id] = fn
	return func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
}

func (s *ContainerSet) notify() {
	s.subMu.Lock()
	fns := make([]func(), 0, len(s.subs))
	ids := make([]int, 0, len(s.subs))
	for id := range s.subs {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		fns = append(fns, s.subs[id])
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// List returns the containers in display order.
func (s *ContainerSet) List() []Container {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Container(nil), s.list...)
}

// Get returns the container id.
func (s *ContainerSet) Get(id string) (Container, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return Container{}, false
	}
	return s.list[i], true
}

func (s *ContainerSet) indexLocked(id string) int {
	for i, c := range s.list {
		if c.ID == id {
			return i
		}
	}
	return -1
}

// Create adds a container named name with colour color (an unknown
// colour becomes blue).
func (s *ContainerSet) Create(name, color string) (Container, error) {
	name, ok := cleanContainerName(name)
	if !ok {
		return Container{}, ErrContainerName
	}
	s.mu.Lock()
	if len(s.list) >= MaxContainers {
		s.mu.Unlock()
		return Container{}, ErrTooManyContainers
	}
	var id string
	for {
		var b [4]byte
		_, _ = rand.Read(b[:])
		id = "c-" + hex.EncodeToString(b[:])
		if s.indexLocked(id) < 0 && !s.dataExists(id) {
			break
		}
	}
	c := Container{ID: id, Name: name, Color: cleanContainerColor(color)}
	s.list = append(s.list, c)
	err := s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return c, err
}

// dataExists reports whether a removed container left a directory with
// that id (a new container never inherits data).
func (s *ContainerSet) dataExists(id string) bool {
	if s.root.dir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(s.root.dir, "containers", id))
	return err == nil
}

// Update renames and recolours container id.
func (s *ContainerSet) Update(id, name, color string) error {
	name, ok := cleanContainerName(name)
	if !ok {
		return ErrContainerName
	}
	s.mu.Lock()
	i := s.indexLocked(id)
	if i < 0 {
		s.mu.Unlock()
		return ErrNoContainer
	}
	s.list[i].Name, s.list[i].Color = name, cleanContainerColor(color)
	err := s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return err
}

// Remove deletes container id with all its data and site assignments.
// Pages still using its profile keep working in memory; nothing more is
// written for them.
func (s *ContainerSet) Remove(id string) error {
	s.mu.Lock()
	i := s.indexLocked(id)
	if i < 0 {
		s.mu.Unlock()
		return ErrNoContainer
	}
	s.list = append(s.list[:i:i], s.list[i+1:]...)
	for site, cid := range s.sites {
		if cid == id {
			delete(s.sites, site)
		}
	}
	cp := s.open[id]
	delete(s.open, id)
	err := s.saveLocked()
	s.mu.Unlock()
	if cp != nil {
		clearContainerData(cp)
		_ = cp.Close()
	}
	s.wipeDirs(id)
	s.notify()
	return err
}

// wipeDirs deletes a removed container's directories.
func (s *ContainerSet) wipeDirs(id string) {
	if s.root.dir == "" || !validContainerID(id) {
		return
	}
	_ = os.RemoveAll(filepath.Join(s.root.dir, "containers", id))
	if d := s.cacheDir(id); d != "" {
		_ = os.RemoveAll(d)
	}
}

// cacheDir is container id's disk cache directory ("" without one).
func (s *ContainerSet) cacheDir(id string) string {
	if s.root.disk == nil {
		return ""
	}
	return filepath.Join(filepath.Dir(s.root.disk.dir), "container-cache", id)
}

// Open returns container id's profile, opening it on first use. The
// root profile closes it.
func (s *ContainerSet) Open(id string) (*Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("profile: closed")
	}
	if s.indexLocked(id) < 0 {
		return nil, ErrNoContainer
	}
	if cp := s.open[id]; cp != nil {
		return cp, nil
	}
	cp, err := s.openContainer(id)
	if err != nil {
		return nil, err
	}
	s.open[id] = cp
	return cp, nil
}

// Opened returns the container profiles opened so far.
func (s *ContainerSet) Opened() []*Profile {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Profile, 0, len(s.open))
	for _, c := range s.list {
		if cp := s.open[c.ID]; cp != nil {
			out = append(out, cp)
		}
	}
	return out
}

// openContainer builds container id's profile (s.mu held).
func (s *ContainerSet) openContainer(id string) (*Profile, error) {
	r := s.root
	c := &Profile{parent: r, ctrID: id, jar: netload.NewCookieJar(), hsts: netload.NewHSTS(),
		cache: netload.NewCache(containerMemCacheBytes), net: netload.NewNetworkState(r.dir != ""),
		history: r.history, bookmarks: r.bookmarks, prefs: r.prefs, ns: newNamespace("ctr:" + id + "@")}
	if r.dir == "" {
		c.storage = newStorageSet("", 0)
		c.sm = newStorageManager(c, "", 0)
		c.permPrefs = NewMemoryPrefs(DefaultPrefs())
		return c, nil
	}
	dir := filepath.Join(r.dir, "containers", id)
	if err := ensureDir(filepath.Join(r.dir, "containers")); err != nil {
		return nil, err
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	c.dir = dir
	delay := r.saveDelay
	if delay <= 0 {
		delay = DefaultSaveDelay
	}
	c.cookieSaver = saverIf(c.loadCookies(), delay, c.saveCookies) // nil: never written (profile.go)
	c.jar.OnChange = c.cookieSaver.mark
	c.hstsSaver = saverIf(c.loadHSTS(), delay, c.saveHSTS)
	c.hsts.OnChange = c.hstsSaver.mark
	if cd := s.cacheDir(id); cd != "" {
		if dc, err := OpenDiskCache(cd, ContainerCacheBytes); err == nil {
			c.disk = dc
			c.cache.Store = dc
		}
	}
	sdir := filepath.Join(dir, "localstorage")
	if err := ensureDir(sdir); err != nil {
		return nil, err
	}
	c.storage = newStorageSet(sdir, delay)
	c.sm = newStorageManager(c, filepath.Join(dir, "storage", "idb"), delay)
	c.permPrefs = openPrefs(filepath.Join(dir, prefsFileName))
	return c, nil
}

// Clear deletes container id's cookies, site storage, HTTP cache, HSTS
// entries, network state and permission decisions.
func (s *ContainerSet) Clear(id string) error {
	cp, err := s.Open(id)
	if err != nil {
		return err
	}
	clearContainerData(cp)
	err = cp.Flush()
	s.notify()
	return err
}

func clearContainerData(cp *Profile) {
	cp.jar.Clear()
	cp.ClearAllSiteData() // also the network state
	cp.cache.Clear()
	cp.hsts.Clear()
	if ps := cp.permPrefs; ps != nil {
		ps.mu.Lock()
		keys := make([]string, 0, len(ps.raw))
		for k := range ps.raw {
			keys = append(keys, k)
		}
		ps.mu.Unlock()
		for _, k := range keys {
			_ = ps.SetExtra(k, nil)
		}
		_ = ps.Update(func(p *Prefs) { *p = DefaultPrefs() })
	}
}

// Assign makes site (a host, URL or "example.com") always open in
// container id; id "" removes the assignment.
func (s *ContainerSet) Assign(site, id string) error {
	site = NormalizeSite(site)
	if site == "" {
		return errors.New("profile: invalid site")
	}
	s.mu.Lock()
	switch {
	case id == "":
		delete(s.sites, site)
	case s.indexLocked(id) < 0:
		s.mu.Unlock()
		return ErrNoContainer
	default:
		if _, had := s.sites[site]; !had && len(s.sites) >= MaxContainerSites {
			s.mu.Unlock()
			return ErrContainerSites
		}
		s.sites[site] = id
	}
	err := s.saveLocked()
	s.mu.Unlock()
	s.notify()
	return err
}

// AssignedTo returns the container u's site is assigned to ("" for
// none, and for URLs other than http(s)).
func (s *ContainerSet) AssignedTo(u *url.URL) string {
	site := SiteKey(u)
	if site == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sites[site]
}

// Sites returns the site assignments, sorted by site.
func (s *ContainerSet) Sites() []ContainerSite {
	s.mu.Lock()
	out := make([]ContainerSite, 0, len(s.sites))
	for site, id := range s.sites {
		out = append(out, ContainerSite{Site: site, ID: id})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// flush writes the opened containers' pending state.
func (s *ContainerSet) flush() error {
	var errs []error
	for _, cp := range s.Opened() {
		errs = append(errs, cp.Flush())
	}
	return errors.Join(errs...)
}

// close closes the opened containers; nothing is written afterwards.
func (s *ContainerSet) close() error {
	s.mu.Lock()
	s.closed = true
	open := s.open
	s.open = map[string]*Profile{}
	s.mu.Unlock()
	if len(open) == 0 {
		return nil
	}
	list := make([]*Profile, 0, len(open))
	for _, cp := range open {
		list = append(list, cp)
	}
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	wg.Add(len(list))
	for i, cp := range list {
		i, cp := i, cp
		go func() {
			defer wg.Done()
			errs[i] = cp.Close()
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// closeContainer is Close for a container profile: its own stores only.
func (p *Profile) closeContainer() error {
	p.sessionMu.Lock()
	faviconsMu.Lock()
	p.closed = true
	faviconsMu.Unlock()
	p.sessionMu.Unlock()
	p.detachRootPrefs() // privacy.go
	tasks := []func() error{
		func() error { p.net.CloseConnections(); return nil },
		p.cookieSaver.close,
		p.hstsSaver.close,
		p.storage.close,
		p.sm.close,
	}
	if p.permPrefs != nil {
		tasks = append(tasks, p.permPrefs.close)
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
	return errors.Join(errs...)
}

// flushContainer is Flush for a container profile.
func (p *Profile) flushContainer() error {
	return errors.Join(p.cookieSaver.flush(), p.hstsSaver.flush(), p.storage.flush(), p.sm.flush())
}
