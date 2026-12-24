package profile

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Favicon store for the bookmarks bar and address-bar suggestions:
// one FaviconSize x FaviconSize RGBA icon per origin (scheme://host[:port]),
// least recently used entries evicted beyond MaxFavicons. Kept in
// favicons.json (in memory only for private profiles), saved a few
// seconds after a change and on Flush/Close. Icons are stored as raw
// pixels, so reading the file back needs no image decoder.

// Favicon store limits.
const (
	FaviconSize  = 32
	MaxFavicons  = 500
	faviconBytes = FaviconSize * FaviconSize * 4
)

// Favicons is the favicon store. Goroutine-safe.
type Favicons struct {
	path  string
	saver *saver

	mu    sync.Mutex
	icons map[string]*favEntry
	gen   uint64
}

type favEntry struct {
	pix  []byte // FaviconSize*FaviconSize*4 bytes (image.RGBA pixels, premultiplied)
	used int64  // Unix seconds
}

type faviconRecord struct {
	Origin string `json:"o"`
	Used   int64  `json:"t"`
	Pix    []byte `json:"p"`
}

type faviconFile struct {
	Version int             `json:"version"`
	Icons   []faviconRecord `json:"icons"`
}

func openFavicons(path string, delay time.Duration) *Favicons {
	f := &Favicons{path: path, icons: map[string]*favEntry{}}
	if path == "" {
		return f
	}
	f.saver = newSaver(delay, f.save)
	data, err := readFileLimited(path, 4*MaxFavicons*faviconBytes)
	if err != nil || data == nil {
		return f
	}
	var ff faviconFile
	if json.Unmarshal(data, &ff) != nil || ff.Version != 1 {
		return f
	}
	now := time.Now().Unix()
	for _, r := range ff.Icons {
		if len(r.Pix) != faviconBytes || r.Origin == "" || len(r.Origin) > 512 || len(f.icons) >= MaxFavicons {
			continue
		}
		// a corrupt time must not exempt an entry from eviction
		f.icons[r.Origin] = &favEntry{pix: r.Pix, used: min(max(r.Used, 0), now)}
	}
	return f
}

func (f *Favicons) save() error {
	f.mu.Lock()
	ff := faviconFile{Version: 1}
	for o, e := range f.icons {
		ff.Icons = append(ff.Icons, faviconRecord{Origin: o, Used: e.used, Pix: e.pix})
	}
	f.mu.Unlock()
	sort.Slice(ff.Icons, func(i, j int) bool { return ff.Icons[i].Origin < ff.Icons[j].Origin })
	data, err := json.Marshal(ff)
	if err != nil {
		return err
	}
	return writeFileAtomic(f.path, data)
}

// Put stores the icon of origin: pix holds FaviconSize*FaviconSize RGBA
// pixels (other sizes are ignored).
func (f *Favicons) Put(origin string, pix []byte) {
	if f == nil || origin == "" || len(origin) > 512 || len(pix) != faviconBytes {
		return
	}
	f.mu.Lock()
	if e, ok := f.icons[origin]; ok && string(e.pix) == string(pix) {
		e.used = time.Now().Unix()
		f.mu.Unlock()
		return
	}
	f.icons[origin] = &favEntry{pix: append([]byte(nil), pix...), used: time.Now().Unix()}
	for len(f.icons) > MaxFavicons {
		oldest, ot := "", int64(0)
		for o, e := range f.icons {
			if o != origin && (oldest == "" || e.used < ot) {
				oldest, ot = o, e.used
			}
		}
		delete(f.icons, oldest)
	}
	f.gen++
	f.mu.Unlock()
	f.saver.mark()
}

// Get returns the icon pixels of origin (nil if none). The slice must not
// be modified.
func (f *Favicons) Get(origin string) []byte {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.icons[origin]; ok {
		e.used = time.Now().Unix() // least recently used goes first
		return e.pix
	}
	return nil
}

// Gen changes whenever an icon is added or replaced.
func (f *Favicons) Gen() uint64 {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

// Clear removes every icon.
func (f *Favicons) Clear() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.icons = map[string]*favEntry{}
	f.gen++
	f.mu.Unlock()
	f.saver.mark()
}

func (f *Favicons) flush() error {
	if f == nil {
		return nil
	}
	return f.saver.flush()
}

func (f *Favicons) close() error {
	if f == nil {
		return nil
	}
	return f.saver.close()
}

var faviconsMu sync.Mutex

// Favicons returns the profile's favicon store (opened on first use).
func (p *Profile) Favicons() *Favicons {
	if p.parent != nil {
		return p.parent.Favicons() // a container's are its root's (containers.go)
	}
	faviconsMu.Lock()
	defer faviconsMu.Unlock()
	if p.favicons == nil {
		path := ""
		if p.dir != "" && !p.closed { // (opened after Close: memory only)
			path = filepath.Join(p.dir, "favicons.json")
		}
		p.favicons = openFavicons(path, 3*time.Second)
	}
	return p.favicons
}

// faviconStore returns the store if it was opened (nil otherwise).
func (p *Profile) faviconStore() *Favicons {
	faviconsMu.Lock()
	defer faviconsMu.Unlock()
	return p.favicons
}
