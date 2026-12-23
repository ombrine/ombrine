package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxStorageBytes caps one origin's localStorage (keys + values, UTF-8
// bytes). webapi enforces the 5M UTF-16 code unit Web Storage quota
// itself; this is a backstop for the disk.
const MaxStorageBytes = 16 << 20

// ErrQuotaExceeded is returned by Storage.Set beyond MaxStorageBytes.
var ErrQuotaExceeded = errors.New("QuotaExceededError: localStorage quota exceeded")

// Storage is one origin's localStorage area. Its method set matches
// webapi.Storage. Keys keep insertion order (Key(i)). All methods are
// goroutine-safe; every page of the origin should share one Storage (see
// Profile.LocalStorage).
type Storage struct {
	origin string
	top    string         // top-level site of a third-party (partitioned) area; "" first party
	file   string         // file name in the localstorage directory
	onSet  func(*Storage) // marks the area dirty (nil: in memory); set before sharing

	mu   sync.Mutex
	m    map[string]string
	keys []string
	size int
}

// LocalStorage returns the first-party localStorage area of a serialized
// origin (as produced by netload.Origin, e.g. "https://example.com"):
// LocalStorageFor(StorageKey{SiteOf(origin), origin}). Opaque origins
// ("null", "") get nil: such documents must not have storage (convert to
// webapi.Storage only after the nil check, or the interface is non-nil).
func (p *Profile) LocalStorage(origin string) *Storage {
	if origin == "" || origin == "null" {
		return nil
	}
	return p.LocalStorageFor(StorageKey{TopSite: SiteOf(origin), Origin: origin})
}

// LocalStorageFor returns the localStorage area of an origin in a
// storage partition (nil if key is not valid). First-party areas keep
// the file of the unpartitioned layout (named by the origin alone), so
// data stored before partitioning stays the origin's first-party data;
// third-party areas are named by top-level site and origin and record
// the top-level site in the file.
func (p *Profile) LocalStorageFor(key StorageKey) *Storage {
	if key.Origin == "" || key.Origin == "null" || !key.Valid() {
		return nil
	}
	top := key.TopSite
	if key.FirstParty() {
		top = ""
	}
	return p.storage.get(top, key.Origin)
}

// Origin returns the origin this area belongs to.
func (s *Storage) Origin() string { return s.origin }

// TopSite returns the top-level site of a third-party area ("" for a
// first-party area).
func (s *Storage) TopSite() string { return s.top }

func (s *Storage) bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(s.size)
}

func (s *Storage) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys)
}

func (s *Storage) Key(i int) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.keys) {
		return "", false
	}
	return s.keys[i], true
}

func (s *Storage) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok
}

func (s *Storage) Set(key, value string) error {
	s.mu.Lock()
	old, had := s.m[key]
	if had && old == value {
		s.mu.Unlock()
		return nil
	}
	ns := s.size + len(key) + len(value)
	if had {
		ns -= len(key) + len(old)
	}
	if ns > MaxStorageBytes {
		s.mu.Unlock()
		return ErrQuotaExceeded
	}
	s.size = ns
	s.m[key] = value
	if !had {
		s.keys = append(s.keys, key)
	}
	s.mu.Unlock()
	s.changed()
	return nil
}

func (s *Storage) Remove(key string) {
	s.mu.Lock()
	v, ok := s.m[key]
	if ok {
		s.size -= len(key) + len(v)
		delete(s.m, key)
		for i, k := range s.keys {
			if k == key {
				s.keys = append(s.keys[:i], s.keys[i+1:]...)
				break
			}
		}
	}
	s.mu.Unlock()
	if ok {
		s.changed()
	}
}

func (s *Storage) Clear() {
	s.mu.Lock()
	had := len(s.keys) > 0
	s.m = map[string]string{}
	s.keys = nil
	s.size = 0
	s.mu.Unlock()
	if had {
		s.changed()
	}
}

func (s *Storage) changed() {
	if s.onSet != nil {
		s.onSet(s)
	}
}

// storedItem is one key/value pair on disk.
type storedItem struct {
	K string `json:"k"`
	V string `json:"v"`
}

type storageFile struct {
	Version int          `json:"version"`
	Origin  string       `json:"origin"`
	Top     string       `json:"top,omitempty"` // third-party areas: the top-level site
	Items   []storedItem `json:"items"`
}

func (s *Storage) snapshot() storageFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := storageFile{Version: formatVersion, Origin: s.origin, Top: s.top, Items: make([]storedItem, 0, len(s.keys))}
	for _, k := range s.keys {
		f.Items = append(f.Items, storedItem{k, s.m[k]})
	}
	return f
}

// storageSet holds the open localStorage areas of a profile and saves
// the dirty ones (debounced).
type storageSet struct {
	dir   string // "" in memory
	saver *saver

	mu    sync.Mutex
	areas map[string]*Storage
	dirty map[*Storage]bool
}

func newStorageSet(dir string, delay time.Duration) *storageSet {
	ss := &storageSet{dir: dir, areas: map[string]*Storage{}, dirty: map[*Storage]bool{}}
	if dir != "" {
		ss.saver = newSaver(delay, ss.save)
	}
	return ss
}

// storageFileName maps a first-party origin to a file name (origins
// contain ':' and '/', and may be long).
func storageFileName(origin string) string {
	h := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(h[:16]) + ".json"
}

// partitionedStorageFileName names the file of origin's area in the
// partition of top-level site top.
func partitionedStorageFileName(top, origin string) string {
	h := sha256.Sum256([]byte(top + "\x00" + origin))
	return hex.EncodeToString(h[:16]) + ".json"
}

// get returns the area of origin in top's partition (top "": first
// party).
func (ss *storageSet) get(top, origin string) *Storage {
	id := origin
	if top != "" {
		id = top + "\x00" + origin
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if s := ss.areas[id]; s != nil {
		return s
	}
	s := &Storage{origin: origin, top: top, m: map[string]string{}}
	if top == "" {
		s.file = storageFileName(origin)
	} else {
		s.file = partitionedStorageFileName(top, origin)
	}
	if ss.dir != "" {
		ss.load(s)
		s.onSet = ss.markDirty
	}
	ss.areas[id] = s
	return s
}

// load fills s from its file; corrupt or foreign files are ignored.
func (ss *storageSet) load(s *Storage) {
	b, err := readFileLimited(filepath.Join(ss.dir, s.file), 2*MaxStorageBytes+1<<20)
	if err != nil || b == nil {
		return
	}
	var f storageFile
	if json.Unmarshal(b, &f) != nil || f.Version != formatVersion || f.Origin != s.origin || f.Top != s.top {
		return
	}
	for _, it := range f.Items {
		if _, dup := s.m[it.K]; dup || s.size+len(it.K)+len(it.V) > MaxStorageBytes {
			continue
		}
		s.m[it.K] = it.V
		s.keys = append(s.keys, it.K)
		s.size += len(it.K) + len(it.V)
	}
}

func (ss *storageSet) markDirty(s *Storage) {
	ss.mu.Lock()
	ss.dirty[s] = true
	ss.mu.Unlock()
	ss.saver.mark()
}

func (ss *storageSet) save() error {
	ss.mu.Lock()
	dirty := ss.dirty
	ss.dirty = map[*Storage]bool{}
	ss.mu.Unlock()
	var errs []error
	for s := range dirty {
		path := filepath.Join(ss.dir, s.file)
		snap := s.snapshot()
		if len(snap.Items) == 0 {
			// an empty area leaves no trace on disk
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		b, err := json.Marshal(snap)
		if err == nil {
			err = writeFileAtomic(path, b)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// maxStorageFiles bounds the localStorage directory entries looked at by
// each and clearMatching.
const maxStorageFiles = 100000

// each calls fn for every non-empty area, loaded or on disk, with its
// size (loaded areas: key + value bytes; on disk: file size).
func (ss *storageSet) each(fn func(top, origin string, size int64)) {
	ss.mu.Lock()
	type area struct {
		top, origin string
		s           *Storage
	}
	loaded := make(map[string]area, len(ss.areas))
	for _, s := range ss.areas {
		loaded[s.file] = area{s.top, s.origin, s}
	}
	ss.mu.Unlock()
	for _, a := range loaded {
		if n := a.s.bytes(); n > 0 {
			fn(a.top, a.origin, n)
		}
	}
	ss.eachFile(func(name, top, origin string, size int64) {
		if _, ok := loaded[name]; !ok {
			fn(top, origin, size)
		}
	})
}

// eachFile calls fn for every well-formed area file in the directory.
func (ss *storageSet) eachFile(fn func(name, top, origin string, size int64)) {
	if ss.dir == "" {
		return
	}
	ents, err := os.ReadDir(ss.dir)
	if err != nil {
		return
	}
	for i, e := range ents {
		if i >= maxStorageFiles {
			break
		}
		name := e.Name()
		if !e.Type().IsRegular() || len(name) != 37 || !strings.HasSuffix(name, ".json") {
			continue
		}
		top, origin, size, ok := readStorageHeader(filepath.Join(ss.dir, name))
		if !ok {
			continue
		}
		want := storageFileName(origin)
		if top != "" {
			want = partitionedStorageFileName(top, origin)
		}
		if want == name {
			fn(name, top, origin, size)
		}
	}
}

// readStorageHeader reads the origin and top-level site of an area file
// without decoding its items (json.Marshal writes them first).
func readStorageHeader(path string) (top, origin string, size int64, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", "", 0, false
	}
	dec := json.NewDecoder(io.LimitReader(f, 64<<10))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", "", 0, false
	}
	version := 0
	for i := 0; i < 8 && dec.More(); i++ {
		t, err := dec.Token()
		if err != nil {
			return "", "", 0, false
		}
		k, _ := t.(string)
		if k == "items" {
			break
		}
		var v any
		if dec.Decode(&v) != nil {
			return "", "", 0, false
		}
		switch k {
		case "version":
			if n, ok := v.(float64); ok {
				version = int(n)
			}
		case "origin":
			origin, _ = v.(string)
		case "top":
			top, _ = v.(string)
		}
	}
	if version != formatVersion || origin == "" {
		return "", "", 0, false
	}
	return top, origin, st.Size(), true
}

// clearMatching empties the loaded areas that match and removes the
// matching files of areas not loaded.
func (ss *storageSet) clearMatching(match func(top, origin string) bool) {
	ss.mu.Lock()
	var clear []*Storage
	loaded := make(map[string]bool, len(ss.areas))
	for _, s := range ss.areas {
		loaded[s.file] = true
		top := s.top
		if top == "" {
			top = SiteOf(s.origin)
		}
		if match(top, s.origin) {
			clear = append(clear, s)
		}
	}
	// under the lock: an area must not be loaded from a file being removed
	ss.eachFile(func(name, top, origin string, _ int64) {
		if top == "" {
			top = SiteOf(origin)
		}
		if !loaded[name] && match(top, origin) {
			os.Remove(filepath.Join(ss.dir, name))
		}
	})
	ss.mu.Unlock()
	for _, s := range clear {
		s.Clear() // saved as a removal
	}
}

func (ss *storageSet) flush() error { return ss.saver.flush() }

// close flushes; later changes stay in memory only.
func (ss *storageSet) close() error { return ss.saver.close() }
