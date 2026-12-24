package spell

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Fetcher downloads url, failing beyond maxBytes. The browser passes one
// built on its network stack.
type Fetcher func(ctx context.Context, url string, maxBytes int64) ([]byte, error)

// ManagerConfig configures a Manager.
type ManagerConfig struct {
	// Dir is the profile directory: downloaded dictionaries go to
	// Dir/Dictionaries and the personal dictionary is Dir/"Custom
	// Dictionary.txt". "" keeps everything in memory (private profiles).
	Dir string
	// ExtraDirs are searched read-only for <id>.aff/.dic (another
	// profile's Dictionaries directory) and <ll_CC>.aff/.dic (system
	// Hunspell directories such as /usr/share/hunspell).
	ExtraDirs []string
	// ProfileDirs are other profiles' Dictionaries directories, searched
	// read-only for <id>.aff/.dic that match the catalog hashes; unlike
	// ExtraDirs they are never trusted as system directories.
	ProfileDirs []string
	// Fetch downloads catalog files; nil disables downloads.
	Fetch Fetcher
	// FetchOnDemand holds downloads until AllowDownloads (the browser
	// calls it when someone first focuses a checked field): a language
	// without a local dictionary waits in LangWaiting instead of being
	// downloaded when it is configured.
	FetchOnDemand bool
	// Logf reports errors (optional).
	Logf func(format string, args ...any)
}

// LangState is the state of a configured language.
type LangState int

const (
	LangMissing     LangState = iota // no dictionary in the catalog
	LangDownloading                  // fetching from the catalog
	LangLoading                      // parsing
	LangReady
	LangFailed
	LangWaiting // not installed; downloaded once AllowDownloads is called (FetchOnDemand)
)

// errWaiting is files' answer for a download held by FetchOnDemand.
var errWaiting = errors.New("dictionary download waits for the first text field")

func (s LangState) String() string {
	switch s {
	case LangMissing:
		return "unavailable"
	case LangDownloading:
		return "downloading"
	case LangLoading:
		return "loading"
	case LangReady:
		return "ready"
	case LangWaiting:
		return "waiting"
	}
	return "failed"
}

// LangStatus describes one configured language (Manager.Status).
type LangStatus struct {
	Lang    string // requested tag
	ID      string // catalog ID ("" if none)
	Name    string
	License string
	Source  string // "profile", "system", "download", "memory"
	State   LangState
	Err     string
}

// personalFile is Chromium's file name for the custom dictionary.
const personalFile = "Custom Dictionary.txt"

// Manager loads, downloads and caches dictionaries, keeps the personal
// dictionary and the session's ignored words, and builds the Checker for
// the configured languages. Goroutine-safe.
type Manager struct {
	cfg      ManagerConfig
	personal *WordSet
	ignored  *WordSet

	mu      sync.Mutex
	enabled bool
	langs   []string
	dicts   map[string]*Dict // by catalog ID (or system file stem)
	status  map[string]*LangStatus
	loading map[string]bool
	mem     map[string][2][]byte // downloaded files of in-memory managers
	checker *Checker
	subs    map[int]func()
	nextSub int
	closed  bool
	ctx     context.Context
	cancel  context.CancelFunc

	gen   atomic.Uint64
	saveM sync.Mutex
	dlOK  atomic.Bool // AllowDownloads was called (FetchOnDemand); written under mu
}

// NewManager creates a manager; call Configure to choose languages.
func NewManager(cfg ManagerConfig) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		cfg:      cfg,
		personal: NewWordSet(),
		ignored:  NewWordSet(),
		dicts:    map[string]*Dict{},
		status:   map[string]*LangStatus{},
		loading:  map[string]bool{},
		mem:      map[string][2][]byte{},
		subs:     map[int]func(){},
		ctx:      ctx,
		cancel:   cancel,
	}
	m.loadPersonal()
	return m
}

// Close stops downloads and loads in progress.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
}

func (m *Manager) logf(format string, args ...any) {
	if m.cfg.Logf != nil {
		m.cfg.Logf(format, args...)
	}
}

// Subscribe registers fn, called (on some goroutine) whenever the
// checker, the languages' status or the user words change.
func (m *Manager) Subscribe(fn func()) (cancel func()) {
	m.mu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.subs, id)
		m.mu.Unlock()
	}
}

func (m *Manager) notify() {
	m.gen.Add(1)
	m.mu.Lock()
	fns := make([]func(), 0, len(m.subs))
	for _, f := range m.subs {
		fns = append(fns, f)
	}
	m.mu.Unlock()
	for _, f := range fns {
		f()
	}
}

// Generation changes whenever spelling results may change.
func (m *Manager) Generation() uint64 {
	return m.gen.Load() + m.personal.Gen()<<32 + m.ignored.Gen()<<48
}

// Configure sets whether spell checking is on and its languages (BCP 47
// tags; empty: none). Missing dictionaries are loaded or downloaded in
// the background.
func (m *Manager) Configure(enabled bool, langs []string) {
	if len(langs) > 8 {
		langs = langs[:8]
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.enabled = enabled
	m.langs = append([]string(nil), langs...)
	var start []string
	want := map[string]bool{}
	for _, l := range langs {
		st := m.status[l]
		if st == nil {
			st = &LangStatus{Lang: l}
			m.status[l] = st
		}
		e := CatalogFor(l)
		id := ""
		if e != nil {
			id, st.ID, st.Name, st.License = e.ID, e.ID, e.Name, e.License
		} else if p := m.findSystem(l); p != "" {
			id = "system:" + p
			st.ID, st.Name = filepath.Base(p), l
		} else {
			st.State, st.Err = LangMissing, "no dictionary for this language"
			continue
		}
		want[id] = true
		if !enabled {
			continue
		}
		if m.dicts[id] != nil {
			st.State = LangReady
			continue
		}
		if !m.loading[id] {
			m.loading[id] = true
			start = append(start, l)
		}
	}
	// drop dictionaries no longer wanted
	for id := range m.dicts {
		if !want[id] {
			delete(m.dicts, id)
		}
	}
	for l := range m.status {
		found := false
		for _, x := range langs {
			found = found || x == l
		}
		if !found {
			delete(m.status, l)
		}
	}
	m.rebuildLocked()
	m.mu.Unlock()
	for _, l := range start {
		go m.load(l)
	}
	m.notify()
}

// rebuildLocked makes the checker for the ready dictionaries.
func (m *Manager) rebuildLocked() {
	if !m.enabled {
		m.checker = nil
		return
	}
	var ds []LangDict
	for _, l := range m.langs {
		id := m.idFor(l)
		if d := m.dicts[id]; d != nil {
			tags := []string{l}
			if e := CatalogFor(l); e != nil {
				tags = append(tags, e.Locales...)
			}
			ds = append(ds, LangDict{Lang: l, Langs: tags, Dict: d})
		}
	}
	if len(ds) == 0 {
		m.checker = nil
		return
	}
	m.checker = NewChecker(ds, m.personal, m.ignored)
}

func (m *Manager) idFor(l string) string {
	if e := CatalogFor(l); e != nil {
		return e.ID
	}
	if p := m.findSystem(l); p != "" {
		return "system:" + p
	}
	return ""
}

// Checker returns the current checker (nil while disabled or before a
// dictionary is ready).
func (m *Manager) Checker() *Checker {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checker
}

// Enabled reports whether spell checking is on.
func (m *Manager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

// Status returns the configured languages' state, in order.
func (m *Manager) Status() []LangStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]LangStatus, 0, len(m.langs))
	for _, l := range m.langs {
		if st := m.status[l]; st != nil {
			out = append(out, *st)
		}
	}
	return out
}

func (m *Manager) setState(l string, s LangState, src, err string) {
	m.mu.Lock()
	if st := m.status[l]; st != nil {
		st.State, st.Err = s, err
		if src != "" {
			st.Source = src
		}
	}
	m.mu.Unlock()
	m.notify()
}

// AllowDownloads lets a FetchOnDemand manager download the dictionaries
// it lacks, now and from then on, and returns the languages that were
// waiting for it (their downloads start in the background; none: nothing
// to download, or downloads were allowed already).
func (m *Manager) AllowDownloads() []LangStatus {
	m.mu.Lock()
	if m.closed || m.dlOK.Load() || m.cfg.Fetch == nil {
		m.dlOK.Store(true)
		m.mu.Unlock()
		return nil
	}
	m.dlOK.Store(true)
	var waiting []LangStatus
	var start []string
	for _, l := range m.langs {
		st := m.status[l]
		if !m.enabled || st == nil || st.State != LangWaiting {
			continue
		}
		waiting = append(waiting, *st)
		if id := m.idFor(l); !m.loading[id] && m.dicts[id] == nil {
			m.loading[id] = true
			start = append(start, l)
		}
	}
	m.mu.Unlock()
	for _, l := range start {
		go m.load(l)
	}
	return waiting
}

// load finds or downloads and parses the dictionary for l.
func (m *Manager) load(l string) {
	id := m.idFor(l)
	released := false // the waiting path cleared loading itself
	defer func() {
		if !released {
			m.mu.Lock()
			delete(m.loading, id)
			m.mu.Unlock()
		}
	}()
	aff, dic, src, err := m.files(l)
	if errors.Is(err, errWaiting) {
		// under mu with dlOK: an AllowDownloads that comes before this
		// is seen here; one that comes after finds l no longer loading
		// and starts it again
		m.mu.Lock()
		if !m.dlOK.Load() {
			delete(m.loading, id)
			released = true
			if st := m.status[l]; st != nil {
				st.State, st.Err, st.Source = LangWaiting, "", ""
			}
			m.mu.Unlock()
			m.notify()
			return
		}
		m.mu.Unlock()
		aff, dic, src, err = m.files(l)
	}
	if err != nil {
		m.logf("spell: %s: %v", l, err)
		m.setState(l, LangFailed, src, err.Error())
		return
	}
	m.setState(l, LangLoading, src, "")
	d, err := Load(aff, dic)
	if err != nil {
		m.logf("spell: %s: %v", l, err)
		m.setState(l, LangFailed, src, err.Error())
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	stillWanted := false
	for _, x := range m.langs {
		stillWanted = stillWanted || m.idFor(x) == id
	}
	if stillWanted {
		m.dicts[id] = d
		for _, x := range m.langs {
			if m.idFor(x) == id {
				if st := m.status[x]; st != nil {
					st.State, st.Err, st.Source = LangReady, "", src
				}
			}
		}
		m.rebuildLocked()
	}
	m.mu.Unlock()
	m.notify()
}

// files returns the .aff and .dic data for l and where they came from.
func (m *Manager) files(l string) (aff, dic []byte, src string, err error) {
	e := CatalogFor(l)
	if e == nil {
		p := m.findSystem(l)
		if p == "" {
			return nil, nil, "", errors.New("no dictionary")
		}
		aff, dic, err = readPair(p)
		return aff, dic, "system", err
	}
	// 1. downloaded copy in the profile (verified)
	if m.cfg.Dir != "" {
		base := filepath.Join(m.cfg.Dir, "Dictionaries", e.ID)
		if aff, dic, err := readPair(base); err == nil && verify(aff, e.Aff) && verify(dic, e.Dic) {
			return aff, dic, "profile", nil
		}
	} else {
		m.mu.Lock()
		f, ok := m.mem[e.ID]
		m.mu.Unlock()
		if ok {
			return f[0], f[1], "memory", nil
		}
	}
	// 2. read-only copies: another profile's downloads (verified), system dictionaries
	for _, dir := range append(append([]string(nil), m.cfg.ProfileDirs...), m.cfg.ExtraDirs...) {
		if aff, dic, err := readPair(filepath.Join(dir, e.ID)); err == nil && verify(aff, e.Aff) && verify(dic, e.Dic) {
			return aff, dic, "profile", nil
		}
	}
	if p := m.findSystem(l); p != "" {
		if aff, dic, err := readPair(p); err == nil {
			return aff, dic, "system", nil
		}
	}
	// 3. download
	if m.cfg.Fetch == nil {
		return nil, nil, "", errors.New("dictionary not installed and downloads are off")
	}
	if m.cfg.FetchOnDemand && !m.dlOK.Load() {
		return nil, nil, "", errWaiting
	}
	m.setState(l, LangDownloading, "download", "")
	aff, err = m.fetch(e.Aff)
	if err != nil {
		return nil, nil, "download", err
	}
	dic, err = m.fetch(e.Dic)
	if err != nil {
		return nil, nil, "download", err
	}
	if m.cfg.Dir != "" {
		dir := filepath.Join(m.cfg.Dir, "Dictionaries")
		if err := os.MkdirAll(dir, 0o700); err == nil {
			if err := writeAtomic(filepath.Join(dir, e.ID+".aff"), aff); err != nil {
				m.logf("spell: save %s: %v", e.ID, err)
			} else if err := writeAtomic(filepath.Join(dir, e.ID+".dic"), dic); err != nil {
				m.logf("spell: save %s: %v", e.ID, err)
			}
		}
	} else {
		m.mu.Lock()
		m.mem[e.ID] = [2][]byte{aff, dic}
		m.mu.Unlock()
	}
	return aff, dic, "download", nil
}

func (m *Manager) fetch(f CatalogFile) ([]byte, error) {
	ctx, cancel := context.WithTimeout(m.ctx, 5*time.Minute)
	defer cancel()
	b, err := m.cfg.Fetch(ctx, f.URL(), f.Size)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", f.Path, err)
	}
	if !verify(b, f) {
		return nil, fmt.Errorf("download %s: checksum mismatch", f.Path)
	}
	return b, nil
}

func verify(b []byte, f CatalogFile) bool {
	if int64(len(b)) != f.Size {
		return false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]) == f.SHA256
}

// findSystem returns the path stem of a system Hunspell dictionary for l
// in ExtraDirs ("/usr/share/hunspell/fr_FR"), "" if none.
func (m *Manager) findSystem(l string) string {
	names := []string{strings.ReplaceAll(l, "-", "_")}
	if e := CatalogFor(l); e != nil {
		for _, loc := range e.Locales {
			names = append(names, strings.ReplaceAll(loc, "-", "_"))
		}
	}
	for _, dir := range m.cfg.ExtraDirs {
		for _, n := range names {
			if strings.ContainsAny(n, `/\.`) || n == "" {
				continue
			}
			p := filepath.Join(dir, n)
			if fileExists(p+".aff") && fileExists(p+".dic") {
				return p
			}
		}
	}
	return ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func readPair(stem string) (aff, dic []byte, err error) {
	aff, err = readLimited(stem+".aff", int64(DefaultLimits.MaxAffBytes))
	if err != nil {
		return nil, nil, err
	}
	dic, err = readLimited(stem+".dic", int64(DefaultLimits.MaxDicBytes))
	if err != nil {
		return nil, nil, err
	}
	return aff, dic, nil
}

func readLimited(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, ErrTooLarge
	}
	return b, nil
}

// writeAtomic writes data to a temporary file in p's directory and
// renames it over p.
func writeAtomic(p string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".spell-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, p)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

// ---- user words ----

func (m *Manager) loadPersonal() {
	if m.cfg.Dir == "" {
		return
	}
	b, err := readLimited(filepath.Join(m.cfg.Dir, personalFile), 8<<20)
	if err != nil {
		return
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 4096), 1<<16)
	for sc.Scan() {
		w := strings.TrimSpace(sc.Text())
		if w == "" || strings.HasPrefix(w, "checksum_v1") {
			continue
		}
		m.personal.Add(w)
	}
}

func (m *Manager) savePersonal() {
	if m.cfg.Dir == "" {
		return
	}
	m.saveM.Lock()
	defer m.saveM.Unlock()
	var b bytes.Buffer
	for _, w := range m.personal.List() {
		b.WriteString(w)
		b.WriteByte('\n')
	}
	if err := writeAtomic(filepath.Join(m.cfg.Dir, personalFile), b.Bytes()); err != nil {
		m.logf("spell: save personal dictionary: %v", err)
	}
}

// AddWord adds w to the personal dictionary (saved in the profile).
func (m *Manager) AddWord(w string) bool {
	if !m.personal.Add(w) {
		return false
	}
	m.savePersonal()
	m.notify()
	return true
}

// RemoveWord removes w from the personal dictionary.
func (m *Manager) RemoveWord(w string) bool {
	if !m.personal.Remove(w) {
		return false
	}
	m.savePersonal()
	m.notify()
	return true
}

// Words returns the personal dictionary, sorted.
func (m *Manager) Words() []string { return m.personal.List() }

// HasWord reports whether w is in the personal dictionary.
func (m *Manager) HasWord(w string) bool { return m.personal.Has(w) }

// IgnoreWord accepts w for the rest of the session (not saved).
func (m *Manager) IgnoreWord(w string) bool {
	if !m.ignored.Add(w) {
		return false
	}
	m.notify()
	return true
}

// ---- engine interface ----

// Misspelled returns the byte ranges of misspelled words of text in lang
// (nil while disabled).
func (m *Manager) Misspelled(text, lang string) [][2]int {
	c := m.Checker()
	if c == nil {
		return nil
	}
	rs := c.Misspelled(text, lang)
	out := make([][2]int, len(rs))
	for i, r := range rs {
		out[i] = [2]int{r.Start, r.End}
	}
	return out
}

// Suggest returns corrections for word in lang.
func (m *Manager) Suggest(word, lang string, max int) []string {
	c := m.Checker()
	if c == nil {
		return nil
	}
	return c.Suggest(word, lang, max)
}

// Available lists the catalog languages for a settings UI, sorted by
// name.
func Available() []CatalogEntry {
	out := append([]CatalogEntry(nil), Catalog...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
