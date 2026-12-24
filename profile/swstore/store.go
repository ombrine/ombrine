package swstore

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"browser/profile/idb/kv"
)

// FileName is the store's file name in a bucket directory.
const FileName = "serviceworkers.kv"

// Limits. Breaking one is a QuotaExceededError.
const (
	MaxRegistrations   = 64       // per store (storage key)
	MaxResources       = 256      // script resources per version (main script + importScripts/module graph)
	MaxScriptSize      = 8 << 20  // body of one resource
	MaxVersionBytes    = 32 << 20 // bodies + headers of all resources of one version
	MaxURLLen          = 32 << 10 // scope, script URL, resource URLs, header names and values
	MaxHeaders         = 256      // headers per resource
	MaxVersionMetaSize = 4 << 20  // encoded metadata of one version (URLs and headers)
	MaxIndexBytes      = 16 << 20 // encoded metadata of a store held in memory

	entryOverhead = 64 // accounted per record besides its bytes
)

// Error is a failed operation; Name is a DOMException name or
// "TypeError": "QuotaExceededError", "TypeError", "NotFoundError" or
// "UnknownError".
type Error struct{ Name, Msg string }

func (e *Error) Error() string { return e.Name + ": " + e.Msg }

func errf(name, msg string) error { return &Error{name, msg} }

var errClosed = errf("UnknownError", "The service worker storage is closed.")

func quotaErr(msg string) error { return errf("QuotaExceededError", msg) }
func typeErr(msg string) error  { return errf("TypeError", msg) }

// Options configure a Store.
type Options struct {
	// Path is the store file ("" keeps everything in memory: private
	// profiles, pages without a profile). Its directory is created (0700)
	// on the first write.
	Path string
	// Quota returns the bytes the store may use (<= 0 or nil:
	// unlimited). Called with no lock held, before each write.
	Quota func() int64
	// OnChange is called (no lock held) after a committed change or a
	// wipe (usage may have moved).
	OnChange func()
	// OnAccess is called (no lock held) when the store is used (not by
	// List, which runs on every navigation lookup).
	OnAccess func()
	// KV configures the store (MaxValueSize is raised to fit a body).
	KV kv.Options
}

type regEntry struct {
	rec  *regRec
	size int64 // accounted bytes of the record
	idx  int64 // index bytes
}

type verEntry struct {
	rec  *verRec
	size int64 // accounted bytes: record and bodies
	idx  int64 // index bytes
}

// Store is the service worker registration store of one bucket. See the
// package documentation.
type Store struct {
	opts Options

	subMu   sync.Mutex
	subs    map[int]func()
	nextSub int

	mu       sync.Mutex
	st       *kv.Store
	loaded   bool
	closed   bool
	regs     map[string]*regEntry
	vers     map[uint64]*verEntry
	nextID   uint64
	usage    int64
	idxBytes int64
	notify   bool // committed change under mu: notify after unlocking
}

// New returns the store; nothing is read until first use.
func New(opts Options) *Store {
	if opts.KV.MaxValueSize < MaxScriptSize+MaxVersionMetaSize {
		opts.KV.MaxValueSize = MaxScriptSize + MaxVersionMetaSize
	}
	if opts.KV.MaxRecordSize == 0 {
		// two new versions (Put of a registration with a new active and
		// waiting worker) plus their metadata and keys
		opts.KV.MaxRecordSize = 2*(MaxVersionBytes+MaxVersionMetaSize+MaxResources*64) + 1<<20
	}
	return &Store{opts: opts, subs: map[int]func(){}}
}

// InMemory reports whether the store keeps everything in memory.
func (s *Store) InMemory() bool { return s.opts.Path == "" }

// --- callbacks ---

func (s *Store) quota() int64 {
	if s.opts.Quota == nil {
		return 0
	}
	return s.opts.Quota()
}

func (s *Store) access() {
	if s.opts.OnAccess != nil {
		s.opts.OnAccess()
	}
}

// changed runs OnChange and the subscribers (no lock held).
func (s *Store) changed() {
	if s.opts.OnChange != nil {
		s.opts.OnChange()
	}
	s.subMu.Lock()
	fns := make([]func(), 0, len(s.subs))
	ids := make([]int, 0, len(s.subs))
	for id := range s.subs {
		ids = append(ids, id)
	}
	sort.Ints(ids) // subscription order
	for _, id := range ids {
		fns = append(fns, s.subs[id])
	}
	s.subMu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// unlockNotify releases mu and reports a committed change if one
// happened.
func (s *Store) unlockNotify() {
	n := s.notify
	s.notify = false
	s.mu.Unlock()
	if n {
		s.changed()
	}
}

// Subscribe registers fn to run (no lock held, on the goroutine of the
// change) after every committed change, DeleteAll included. cancel
// removes it.
func (s *Store) Subscribe(fn func()) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	s.subMu.Lock()
	id := s.nextSub
	s.nextSub++
	s.subs[id] = fn
	s.subMu.Unlock()
	return func() {
		s.subMu.Lock()
		delete(s.subs, id)
		s.subMu.Unlock()
	}
}

// --- loading ---

// ensure indexes the store (mu held). A store file that does not exist
// is not created: the store is empty until the first Put (openStore).
func (s *Store) ensure() error {
	if s.closed {
		return errClosed
	}
	if s.loaded {
		return nil
	}
	if s.opts.Path != "" {
		if _, err := os.Lstat(s.opts.Path); os.IsNotExist(err) {
			s.loaded = true
			s.resetIndex()
			return nil
		}
	}
	return s.openStore()
}

// openStore opens (creating it if needed) and indexes the store (mu
// held).
func (s *Store) openStore() error {
	var st *kv.Store
	if s.opts.Path == "" {
		st = kv.OpenMemory(s.opts.KV)
	} else {
		if err := os.MkdirAll(filepath.Dir(s.opts.Path), 0o700); err != nil {
			return errf("UnknownError", "The service worker storage could not be opened.")
		}
		var err error
		st, err = kv.Open(s.opts.Path, s.opts.KV)
		if err != nil {
			return errf("UnknownError", "The service worker storage could not be opened.")
		}
	}
	s.st = st
	s.loaded = true
	s.resetIndex()
	if s.load() {
		s.notify = true // repaired: usage may differ from what the bucket remembers
	}
	return nil
}

func (s *Store) resetIndex() {
	s.regs = map[string]*regEntry{}
	s.vers = map[uint64]*verEntry{}
	s.nextID = 1
	s.usage, s.idxBytes = 0, 0
}

func regSize(scope string, recLen int) int64 { return int64(1+len(scope)+recLen) + entryOverhead }

func verSize(recLen int, v *verRec) int64 {
	n := int64(9+recLen) + entryOverhead
	for _, r := range v.res {
		if r.bodyLen > 0 {
			n += 13 + r.bodyLen + entryOverhead
		}
	}
	return n
}

// load rebuilds the index from the store, deleting what is corrupt,
// orphaned or beyond the limits (mu held). It reports whether it
// repaired something.
func (s *Store) load() bool {
	st := s.st
	var del [][]byte
	var delRanges [][2][]byte
	writeHeader := false
	hv, ok, err := st.Get([]byte{keyHeader})
	if err == nil && ok {
		s.nextID, err = decodeHeader(hv)
	}
	if err != nil || !ok {
		// no header (new store) or a corrupt one: start empty
		s.nextID = 1
		if st.Len() > 0 {
			delRanges = append(delRanges, [2][]byte{nil, nil})
		}
		writeHeader = true
	} else {
		// stray keys in the header's range
		st.Ascend([]byte{keyHeader, 0}, []byte{keyReg}, func(k []byte) bool {
			del = append(del, k)
			return true
		})
		// registrations: decoded first, so only referenced versions are
		// ever decoded
		type regLoad struct {
			scope string
			rec   *regRec
			size  int64
			idx   int64
		}
		var regs []regLoad
		refs := map[uint64]bool{}
		st.Ascend([]byte{keyReg}, []byte{keyVer}, func(k []byte) bool {
			scope := string(k[1:])
			v, found, err := st.Get(k)
			var r *regRec
			if err == nil && found {
				r, err = decodeReg(v)
			}
			if err != nil || !found || !validURL(scope) || len(regs) >= MaxRegistrations ||
				r.active >= s.nextID || r.waiting >= s.nextID {
				del = append(del, k)
				return true
			}
			regs = append(regs, regLoad{scope, r, regSize(scope, len(v)), int64(len(k) + len(v))})
			refs[r.active] = true
			refs[r.waiting] = true
			return true
		})
		delete(refs, 0)
		// versions: unreferenced ones go, with their bodies
		broken := map[uint64]bool{}
		vers := map[uint64]*verEntry{}
		st.Ascend([]byte{keyVer}, []byte{keyBody}, func(k []byte) bool {
			if len(k) != 9 {
				del = append(del, k)
				return true
			}
			id := binary.BigEndian.Uint64(k[1:])
			if !refs[id] {
				del = append(del, k)
				if id != 0 && id < maxID {
					lo, hi := bodyRange(id)
					delRanges = append(delRanges, [2][]byte{lo, hi})
				}
				return true
			}
			v, found, err := st.Get(k)
			var r *verRec
			if err == nil && found {
				r, err = decodeVersion(v)
			}
			if err != nil || !found {
				broken[id] = true
				return true
			}
			vers[id] = &verEntry{rec: r, size: verSize(len(v), r), idx: int64(len(v))}
			return true
		})
		// bodies: each must belong to a loaded version's non-empty
		// resource and have its length
		type bk struct {
			id  uint64
			idx int
		}
		seen := map[bk]bool{}
		st.Ascend([]byte{keyBody}, []byte{keyBody + 1}, func(k []byte) bool {
			id, idx, ok := parseBodyKey(k)
			ve := vers[id]
			if !ok || ve == nil || idx >= len(ve.rec.res) || ve.rec.res[idx].bodyLen == 0 {
				if ok && broken[id] {
					return true // goes with its version's body range
				}
				del = append(del, k)
				return true
			}
			b, found, err := st.Get(k)
			if err != nil || !found || int64(len(b)) != ve.rec.res[idx].bodyLen {
				broken[id] = true
				return true
			}
			seen[bk{id, idx}] = true
			return true
		})
		for id, ve := range vers {
			for i, r := range ve.rec.res {
				if r.bodyLen > 0 && !seen[bk{id, i}] {
					broken[id] = true
					break
				}
			}
		}
		for id := range broken {
			delete(vers, id)
		}
		// registrations whose versions are missing or broken go; so do
		// those beyond the memory budget (in scope order)
		used := map[uint64]bool{}
		for _, r := range regs {
			ok := true
			var idx int64
			for _, id := range []uint64{r.rec.active, r.rec.waiting} {
				if id == 0 {
					continue
				}
				if ve := vers[id]; ve == nil {
					ok = false
				} else if !used[id] {
					idx += ve.idx
				}
			}
			if !ok || s.idxBytes+r.idx+idx > MaxIndexBytes {
				del = append(del, regKey(r.scope))
				continue
			}
			s.regs[r.scope] = &regEntry{rec: r.rec, size: r.size, idx: r.idx}
			s.usage += r.size
			s.idxBytes += r.idx + idx
			for _, id := range []uint64{r.rec.active, r.rec.waiting} {
				if id != 0 && !used[id] {
					used[id] = true
					s.vers[id] = vers[id]
					s.usage += vers[id].size
				}
			}
		}
		// versions referenced by nothing that survived, broken ones
		// included
		for id := range refs {
			if !used[id] {
				del = append(del, verKey(id))
				lo, hi := bodyRange(id)
				delRanges = append(delRanges, [2][]byte{lo, hi})
			}
		}
		if _, ok := st.Ceil([]byte{keyBody + 1}, true); ok {
			delRanges = append(delRanges, [2][]byte{{keyBody + 1}, nil})
		}
	}
	if len(del) == 0 && len(delRanges) == 0 && !writeHeader {
		return false
	}
	tx := st.Begin()
	for _, r := range delRanges {
		tx.DeleteRange(r[0], r[1])
	}
	for _, k := range del {
		tx.Delete(k)
	}
	tx.Put([]byte{keyHeader}, encodeHeader(s.nextID))
	_ = tx.Commit(false) // on failure the garbage stays; the index ignores it
	return len(del) > 0 || len(delRanges) > 0
}

// --- reading ---

// toVersion returns the metadata of a stored version (fresh slices).
func toVersion(id uint64, r *verRec) *Version {
	v := &Version{ID: int64(id), ScriptURL: r.scriptURL, Type: r.typ, HasFetchHandler: r.hasFetch,
		InstalledAt: r.installedAt, Resources: make([]Resource, len(r.res))}
	for i, x := range r.res {
		v.Resources[i] = Resource{URL: x.url, Size: x.bodyLen}
		if len(x.header) > 0 {
			v.Resources[i].Header = append([]Header(nil), x.header...)
		}
	}
	return v
}

// toRegistration returns the metadata of a stored registration (mu held).
func (s *Store) toRegistration(scope string, r *regRec) *Registration {
	reg := &Registration{Scope: scope, UpdateViaCache: r.updateViaCache, LastUpdateCheck: r.lastUpdateCheck,
		NavPreload: r.navPreload, NavPreloadHeader: r.navPreloadHeader}
	if ve := s.vers[r.active]; r.active != 0 && ve != nil {
		reg.Active = toVersion(r.active, ve.rec)
	}
	if ve := s.vers[r.waiting]; r.waiting != 0 && ve != nil {
		reg.Waiting = toVersion(r.waiting, ve.rec)
	}
	return reg
}

// List returns every registration, sorted by scope, with metadata only
// (Resource.Body nil, Size set). It is served from the in-memory index
// (loaded on first use) and returns fresh copies.
func (s *Store) List() ([]*Registration, error) {
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	scopes := make([]string, 0, len(s.regs))
	for sc := range s.regs {
		scopes = append(scopes, sc)
	}
	sort.Strings(scopes)
	out := make([]*Registration, len(scopes))
	for i, sc := range scopes {
		out[i] = s.toRegistration(sc, s.regs[sc].rec)
	}
	return out, nil
}

// LoadResources returns the resources of version versionID with their
// bodies (a copy). An unknown version is a NotFoundError; a body that is
// damaged on disk an UnknownError.
func (s *Store) LoadResources(versionID int64) ([]Resource, error) {
	s.access()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return nil, err
	}
	id := uint64(versionID)
	ve := s.vers[id]
	if versionID <= 0 || ve == nil {
		return nil, errf("NotFoundError", "The service worker version does not exist.")
	}
	out := toVersion(id, ve.rec).Resources
	for i := range out {
		if out[i].Size == 0 {
			out[i].Body = []byte{}
			continue
		}
		b, ok, err := s.st.Get(bodyKey(id, i))
		if err != nil || !ok || int64(len(b)) != out[i].Size {
			return nil, errf("UnknownError", "A service worker script is damaged.")
		}
		out[i].Body = b
	}
	return out, nil
}

// --- writing ---

// newVersion is a validated version of a Put, ready to be written.
type newVersion struct {
	v    *Version // the caller's, whose ID Put sets
	rec  *verRec
	enc  []byte
	size int64
}

// prepareVersion validates a new version and encodes its record.
func prepareVersion(v *Version) (*newVersion, error) {
	if !validURL(v.ScriptURL) {
		return nil, typeErr("The script URL is not a valid http(s) URL.")
	}
	typ := v.Type
	if typ == "" {
		typ = "classic"
	}
	if !validType(typ) {
		return nil, typeErr("The worker type must be 'classic' or 'module'.")
	}
	if len(v.Resources) == 0 {
		return nil, typeErr("A service worker version needs its main script.")
	}
	if len(v.Resources) > MaxResources {
		return nil, quotaErr("The service worker has too many scripts.")
	}
	rec := &verRec{scriptURL: v.ScriptURL, typ: typ, hasFetch: v.HasFetchHandler,
		installedAt: normTime(v.InstalledAt), res: make([]resRec, len(v.Resources))}
	var total int64
	for i := range v.Resources {
		r := &v.Resources[i]
		if len(r.URL) > MaxURLLen {
			return nil, quotaErr("A script URL is too long.")
		}
		if !validURL(r.URL) {
			return nil, typeErr("A script URL is not a valid http(s) URL.")
		}
		if len(r.Header) > MaxHeaders {
			return nil, quotaErr("A script has too many headers.")
		}
		for _, h := range r.Header {
			if len(h.Name) > MaxURLLen || len(h.Value) > MaxURLLen {
				return nil, quotaErr("A script header is too long.")
			}
		}
		if len(r.Body) > MaxScriptSize {
			return nil, quotaErr("A service worker script is too large.")
		}
		total += int64(len(r.Body)) + headersBytes(r.Header)
		if total > MaxVersionBytes {
			return nil, quotaErr("The service worker scripts are too large.")
		}
		rec.res[i] = resRec{url: r.URL, bodyLen: int64(len(r.Body))}
		if len(r.Header) > 0 {
			rec.res[i].header = append([]Header(nil), r.Header...)
		}
	}
	enc := encodeVersion(rec)
	if len(enc) > MaxVersionMetaSize {
		return nil, quotaErr("The service worker script metadata is too large.")
	}
	return &newVersion{v: v, rec: rec, enc: enc, size: verSize(len(enc), rec)}, nil
}

// prepareMeta validates and normalizes a registration's metadata.
func prepareMeta(reg *Registration, rec *regRec) error {
	uvc := reg.UpdateViaCache
	if uvc == "" {
		uvc = "imports"
	}
	if !validUpdateViaCache(uvc) {
		return typeErr("updateViaCache must be 'imports', 'all' or 'none'.")
	}
	if len(reg.NavPreloadHeader) > MaxURLLen {
		return quotaErr("The navigation preload header value is too long.")
	}
	rec.updateViaCache = uvc
	rec.lastUpdateCheck = normTime(reg.LastUpdateCheck)
	rec.navPreload = reg.NavPreload
	rec.navPreloadHeader = reg.NavPreloadHeader
	return nil
}

func checkScope(scope string) error {
	if len(scope) > MaxURLLen {
		return quotaErr("The scope URL is too long.")
	}
	if !validURL(scope) {
		return typeErr("The scope is not a valid http(s) URL.")
	}
	return nil
}

// Put stores reg atomically (one kv transaction), replacing the
// registration of the same scope. Versions with ID 0 are new: their
// resources (with bodies) are written and Put sets their ID
// (reg.Active.ID, reg.Waiting.ID). Versions with a known ID are kept as
// stored (their Resources in reg are ignored); an unknown ID is a
// NotFoundError. Versions no longer referenced by any registration are
// deleted. Every limit and the quota (usage after the write <= Quota())
// are enforced. On error nothing changes and no ID is set.
func (s *Store) Put(reg *Registration) error {
	if reg == nil || reg.Active == nil && reg.Waiting == nil {
		return typeErr("A registration needs an active or a waiting worker.")
	}
	if reg.Active == reg.Waiting || reg.Active != nil && reg.Waiting != nil && reg.Active.ID != 0 && reg.Active.ID == reg.Waiting.ID {
		return typeErr("The active and waiting workers must differ.")
	}
	if err := checkScope(reg.Scope); err != nil {
		return err
	}
	rec := &regRec{}
	if err := prepareMeta(reg, rec); err != nil {
		return err
	}
	var news []*newVersion
	var addIdx int64
	for _, v := range []*Version{reg.Active, reg.Waiting} {
		if v == nil {
			continue
		}
		if v.ID < 0 {
			return errf("NotFoundError", "The service worker version does not exist.")
		}
		if v.ID != 0 {
			continue
		}
		nv, err := prepareVersion(v)
		if err != nil {
			return err
		}
		news = append(news, nv)
		addIdx += int64(len(nv.enc))
	}
	s.access()
	q := s.quota()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return err
	}
	if s.st == nil {
		if err := s.openStore(); err != nil {
			return err
		}
	}
	for _, v := range []*Version{reg.Active, reg.Waiting} {
		if v != nil && v.ID != 0 && s.vers[uint64(v.ID)] == nil {
			return errf("NotFoundError", "The service worker version does not exist.")
		}
	}
	old := s.regs[reg.Scope]
	if old == nil && len(s.regs) >= MaxRegistrations {
		return quotaErr("Too many service worker registrations.")
	}
	if s.nextID+uint64(len(news)) >= maxID {
		return quotaErr("The service worker storage is full.")
	}
	// IDs (committed only if the transaction is)
	id := s.nextID
	newIDs := map[*Version]uint64{}
	for _, nv := range news {
		newIDs[nv.v] = id
		id++
	}
	idOf := func(v *Version) uint64 {
		if v == nil {
			return 0
		}
		if v.ID == 0 {
			return newIDs[v]
		}
		return uint64(v.ID)
	}
	rec.active, rec.waiting = idOf(reg.Active), idOf(reg.Waiting)
	enc := encodeReg(rec)
	key := regKey(reg.Scope)
	newReg := &regEntry{rec: rec, size: regSize(reg.Scope, len(enc)), idx: int64(len(key) + len(enc))}
	// versions that the replaced registration referenced and nothing
	// references afterwards
	var gc []uint64
	if old != nil {
		for _, vid := range []uint64{old.rec.active, old.rec.waiting} {
			if vid == 0 || vid == rec.active || vid == rec.waiting || s.referencedElsewhere(vid, reg.Scope) {
				continue
			}
			gc = append(gc, vid)
		}
	}
	delta := newReg.size
	idxDelta := newReg.idx + addIdx
	if old != nil {
		delta -= old.size
		idxDelta -= old.idx
	}
	for _, nv := range news {
		delta += nv.size
	}
	for _, vid := range gc {
		delta -= s.vers[vid].size
		idxDelta -= s.vers[vid].idx
	}
	if s.idxBytes+idxDelta > MaxIndexBytes {
		return quotaErr("The service worker metadata is too large.")
	}
	if delta > 0 && q > 0 && s.usage+delta > q {
		return quotaErr("The storage quota was exceeded.")
	}
	tx := s.st.Begin()
	for _, vid := range gc {
		tx.Delete(verKey(vid))
		lo, hi := bodyRange(vid)
		tx.DeleteRange(lo, hi)
	}
	for _, nv := range news {
		vid := newIDs[nv.v]
		err := tx.Put(verKey(vid), nv.enc)
		for i := range nv.v.Resources {
			if err == nil && len(nv.v.Resources[i].Body) > 0 {
				err = tx.Put(bodyKey(vid, i), nv.v.Resources[i].Body)
			}
		}
		if err != nil {
			tx.Rollback()
			return quotaErr("A service worker script is too large.")
		}
	}
	if err := tx.Put(key, enc); err != nil {
		tx.Rollback()
		return quotaErr("The scope URL is too long.")
	}
	tx.Put([]byte{keyHeader}, encodeHeader(id))
	if err := tx.Commit(false); err != nil {
		if errors.Is(err, kv.ErrTxnTooLarge) || errors.Is(err, kv.ErrValueTooLarge) {
			return quotaErr("The service worker scripts are too large.")
		}
		return errf("UnknownError", "The service worker registration could not be stored.")
	}
	s.nextID = id
	for _, vid := range gc {
		delete(s.vers, vid)
	}
	for _, nv := range news {
		vid := newIDs[nv.v]
		s.vers[vid] = &verEntry{rec: nv.rec, size: nv.size, idx: int64(len(nv.enc))}
		nv.v.ID = int64(vid)
	}
	s.regs[reg.Scope] = newReg
	s.usage += delta
	s.idxBytes += idxDelta
	s.notify = true
	return nil
}

// referencedElsewhere reports whether a registration other than scope's
// references version id (mu held).
func (s *Store) referencedElsewhere(id uint64, scope string) bool {
	for sc, r := range s.regs {
		if sc != scope && (r.rec.active == id || r.rec.waiting == id) {
			return true
		}
	}
	return false
}

// SetMeta rewrites the metadata (UpdateViaCache, LastUpdateCheck,
// NavPreload, NavPreloadHeader) of the registration of scope: f gets a
// copy of the stored registration and may change those fields (other
// changes are ignored). No resource I/O. A missing scope is a
// NotFoundError.
func (s *Store) SetMeta(scope string, f func(r *Registration)) error {
	s.access()
	q := s.quota()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return err
	}
	old := s.regs[scope]
	if old == nil {
		return errf("NotFoundError", "The service worker registration does not exist.")
	}
	reg := s.toRegistration(scope, old.rec)
	if f != nil {
		f(reg)
	}
	rec := &regRec{active: old.rec.active, waiting: old.rec.waiting}
	if err := prepareMeta(reg, rec); err != nil {
		return err
	}
	enc := encodeReg(rec)
	key := regKey(scope)
	newReg := &regEntry{rec: rec, size: regSize(scope, len(enc)), idx: int64(len(key) + len(enc))}
	delta, idxDelta := newReg.size-old.size, newReg.idx-old.idx
	if s.idxBytes+idxDelta > MaxIndexBytes {
		return quotaErr("The service worker metadata is too large.")
	}
	if delta > 0 && q > 0 && s.usage+delta > q {
		return quotaErr("The storage quota was exceeded.")
	}
	tx := s.st.Begin()
	if err := tx.Put(key, enc); err != nil {
		tx.Rollback()
		return quotaErr("The scope URL is too long.")
	}
	if err := tx.Commit(false); err != nil {
		return errf("UnknownError", "The service worker registration could not be stored.")
	}
	s.regs[scope] = newReg
	s.usage += delta
	s.idxBytes += idxDelta
	s.notify = true
	return nil
}

// Delete deletes the registration of scope and its versions (those no
// other registration references). Deleting a missing scope does nothing.
func (s *Store) Delete(scope string) error {
	s.access()
	s.mu.Lock()
	defer s.unlockNotify()
	if err := s.ensure(); err != nil {
		return err
	}
	old := s.regs[scope]
	if old == nil {
		return nil
	}
	var gc []uint64
	for _, vid := range []uint64{old.rec.active, old.rec.waiting} {
		if vid != 0 && !s.referencedElsewhere(vid, scope) {
			gc = append(gc, vid)
		}
	}
	tx := s.st.Begin()
	tx.Delete(regKey(scope))
	for _, vid := range gc {
		tx.Delete(verKey(vid))
		lo, hi := bodyRange(vid)
		tx.DeleteRange(lo, hi)
	}
	if err := tx.Commit(false); err != nil {
		return errf("UnknownError", "The service worker registration could not be deleted.")
	}
	delete(s.regs, scope)
	s.usage -= old.size
	s.idxBytes -= old.idx
	for _, vid := range gc {
		s.usage -= s.vers[vid].size
		s.idxBytes -= s.vers[vid].idx
		delete(s.vers, vid)
	}
	s.notify = true
	return nil
}

// --- accounting and lifetime ---

// Usage returns the bytes the store accounts (records, bodies and a
// fixed overhead per record). It loads the store if needed.
func (s *Store) Usage() int64 {
	s.mu.Lock()
	defer s.unlockNotify()
	if s.ensure() != nil {
		return 0
	}
	return s.usage
}

// LoadedUsage returns the usage if the store is loaded (ok false
// otherwise, e.g. after DeleteAll); it never touches the disk.
func (s *Store) LoadedUsage() (usage int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usage, s.loaded
}

// DeleteAll deletes every registration and, for disk stores, the store
// file (clearing site data, eviction). The store stays usable. OnChange
// and the subscribers run afterwards (unless the store is closed).
func (s *Store) DeleteAll() {
	s.mu.Lock()
	if s.st != nil {
		s.st.Close()
		s.st = nil
	}
	if s.opts.Path != "" {
		os.Remove(s.opts.Path)
	}
	s.loaded = false
	s.notify = false
	s.resetIndex()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		s.changed()
	}
}

// Close closes the store (profile shutdown); a memory store drops its
// data. Later operations fail with an UnknownError.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	if s.st != nil {
		err = s.st.Close()
		s.st = nil
	}
	s.resetIndex()
	return err
}
