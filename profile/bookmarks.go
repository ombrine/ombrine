package profile

import (
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// Bookmark limits.
const (
	MaxBookmarks     = 100000
	maxBookmarkURL   = 8 << 10
	maxBookmarkTitle = 1 << 10
)

// ErrTooManyBookmarks is returned by Add beyond MaxBookmarks.
var ErrTooManyBookmarks = errors.New("profile: too many bookmarks")

// Bookmark is a saved page.
type Bookmark struct {
	ID    int64     `json:"id"`
	URL   string    `json:"url"`
	Title string    `json:"title"`
	Added time.Time `json:"added"`
}

// Bookmarks is the bookmark list, saved (atomically) on every change.
// Goroutine-safe.
type Bookmarks struct {
	path string // "" in memory

	mu     sync.Mutex
	items  []Bookmark
	nextID int64
	closed bool
}

type bookmarkFile struct {
	Version   int        `json:"version"`
	Bookmarks []Bookmark `json:"bookmarks"`
}

// maxBookmarkID bounds stored bookmark IDs (2^53: exact as a JS number).
const maxBookmarkID = 1 << 53

func openBookmarks(path string) *Bookmarks {
	b := &Bookmarks{path: path, nextID: 1}
	data, err := readFileLimited(path, maxStateFile)
	if err != nil || data == nil {
		return b
	}
	var f bookmarkFile
	if json.Unmarshal(data, &f) != nil || f.Version != formatVersion {
		return b
	}
	seen := map[int64]bool{}
	for _, bm := range f.Bookmarks {
		// IDs above maxBookmarkID are dropped so nextID (ID+1) cannot
		// overflow and hand out a duplicate ID.
		if bm.URL == "" || len(bm.URL) > maxBookmarkURL || bm.ID <= 0 || bm.ID > maxBookmarkID || seen[bm.ID] || len(b.items) >= MaxBookmarks {
			continue
		}
		bm.Title = truncTitle(bm.Title)
		seen[bm.ID] = true
		b.items = append(b.items, bm)
		b.nextID = max(b.nextID, bm.ID+1)
	}
	return b
}

func (b *Bookmarks) saveLocked() error {
	if b.path == "" || b.closed {
		return nil
	}
	data, err := json.Marshal(bookmarkFile{Version: formatVersion, Bookmarks: append([]Bookmark{}, b.items...)})
	if err != nil {
		return err
	}
	return writeFileAtomic(b.path, data)
}

// Add bookmarks url. If it is already bookmarked, its title is updated
// and the existing bookmark returned.
func (b *Bookmarks) Add(url, title string) (Bookmark, error) {
	if url == "" || len(url) > maxBookmarkURL {
		return Bookmark{}, errors.New("profile: invalid bookmark URL")
	}
	title = truncTitle(title)
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].URL == url {
			b.items[i].Title = title
			return b.items[i], b.saveLocked()
		}
	}
	if len(b.items) >= MaxBookmarks {
		return Bookmark{}, ErrTooManyBookmarks
	}
	if b.nextID == 0 {
		b.nextID = 1
	}
	bm := Bookmark{ID: b.nextID, URL: url, Title: title, Added: time.Now()}
	b.nextID++
	b.items = append(b.items, bm)
	return bm, b.saveLocked()
}

// Update changes a bookmark's URL and title.
func (b *Bookmarks) Update(id int64, url, title string) error {
	if url == "" || len(url) > maxBookmarkURL {
		return errors.New("profile: invalid bookmark URL")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].ID == id {
			b.items[i].URL, b.items[i].Title = url, truncTitle(title)
			return b.saveLocked()
		}
	}
	return errors.New("profile: no such bookmark")
}

// Remove deletes a bookmark by ID; it reports whether one was removed.
func (b *Bookmarks) Remove(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].ID == id {
			b.items = append(b.items[:i], b.items[i+1:]...)
			b.saveLocked()
			return true
		}
	}
	return false
}

// RemoveURL deletes the bookmark of url, if any.
func (b *Bookmarks) RemoveURL(url string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].URL == url {
			b.items = append(b.items[:i], b.items[i+1:]...)
			b.saveLocked()
			return true
		}
	}
	return false
}

// Find returns the bookmark of url.
func (b *Bookmarks) Find(url string) (Bookmark, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, bm := range b.items {
		if bm.URL == url {
			return bm, true
		}
	}
	return Bookmark{}, false
}

// List returns all bookmarks in insertion order.
func (b *Bookmarks) List() []Bookmark {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Bookmark(nil), b.items...)
}

func (b *Bookmarks) close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}
