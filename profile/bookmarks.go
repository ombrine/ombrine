package profile

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

// Bookmark limits.
const (
	MaxBookmarks     = 100000
	maxBookmarkURL   = 8 << 10
	maxBookmarkTitle = 1 << 10
	// MaxBookmarkDepth bounds folder nesting (the roots are depth 0).
	MaxBookmarkDepth = 32
)

// Root folders. They always exist, cannot be removed or moved, and hold
// everything else.
const (
	BarFolderID   int64 = 1 // "Bookmarks bar": shown under the toolbar
	OtherFolderID int64 = 2 // "Other bookmarks"
)

// Bookmark file format versions: 1 was a flat list of URL bookmarks; 2
// adds folders (Folder, Parent) and the two root folders. Version 1
// files are migrated on load: their bookmarks go to the bookmarks bar
// and the original file is kept as bookmarks.json.v1.bak.
const bookmarkFormat = 2

// ErrTooManyBookmarks is returned by Add beyond MaxBookmarks.
var ErrTooManyBookmarks = errors.New("profile: too many bookmarks")

var (
	errNoBookmark  = errors.New("profile: no such bookmark")
	errNotFolder   = errors.New("profile: not a folder")
	errBadMove     = errors.New("profile: cannot move a folder into itself")
	errTooDeep     = errors.New("profile: bookmark folders nested too deeply")
	errRootFolder  = errors.New("profile: the root folders cannot be changed")
	errInvalidURL  = errors.New("profile: invalid bookmark URL")
	errEmptyFolder = errors.New("profile: folder name is empty")
)

// Bookmark is a saved page or a folder (Folder set, URL empty). Siblings
// are ordered as they appear in the list.
type Bookmark struct {
	ID     int64     `json:"id"`
	URL    string    `json:"url,omitempty"`
	Title  string    `json:"title"`
	Added  time.Time `json:"added"`
	Parent int64     `json:"parent,omitempty"` // 0 only for the root folders
	Folder bool      `json:"folder,omitempty"`
}

// Bookmarks is the bookmark tree, saved (atomically) on every change.
// Goroutine-safe.
type Bookmarks struct {
	path string // "" in memory

	mu     sync.Mutex
	items  []Bookmark // tree in a flat list; siblings in list order
	nextID int64
	closed bool
	inited bool
	gen    uint64
	byURL  map[string]int64 // URL → ID of its first bookmark
	byID   map[int64]int    // ID → index in items
	last   int64            // folder of the last bookmark added with AddIn
}

type bookmarkFile struct {
	Version   int        `json:"version"`
	Bookmarks []Bookmark `json:"bookmarks"`
}

// maxBookmarkID bounds stored bookmark IDs (2^53: exact as a JS number).
const maxBookmarkID = 1 << 53

func rootFolders() []Bookmark {
	return []Bookmark{
		{ID: BarFolderID, Title: "Bookmarks bar", Folder: true},
		{ID: OtherFolderID, Title: "Other bookmarks", Folder: true},
	}
}

func openBookmarks(path string) *Bookmarks {
	b := &Bookmarks{path: path}
	b.initLocked()
	data, save := readState(path, maxStateFile) // too large: set aside
	if !save {
		// unreadable: the bookmarks start empty and are never saved
		// over it in this run (readState says so)
		b.path = ""
		return b
	}
	if data == nil {
		return b
	}
	var f bookmarkFile
	if json.Unmarshal(data, &f) != nil || f.Version != 1 && f.Version != bookmarkFormat {
		// unreadable, or written by a newer version: keep a copy before
		// the next change overwrites it
		if path != "" && writeFileAtomic(path+".bad", data) != nil {
			Logf("%s could not be loaded nor kept as .bad: bookmark changes will not be saved in this run", path)
			b.path = ""
		}
		return b
	}
	switch f.Version {
	case 1:
		b.loadV1(f.Bookmarks)
		if path != "" {
			bak := path + ".v1.bak"
			if _, err := os.Stat(bak); errors.Is(err, os.ErrNotExist) {
				_ = writeFileAtomic(bak, data)
			}
			_ = b.saveLocked()
		}
	case bookmarkFormat:
		b.loadV2(f.Bookmarks)
	}
	b.reindexLocked()
	return b
}

// initLocked sets up an empty tree (the root folders).
func (b *Bookmarks) initLocked() {
	if b.inited {
		return
	}
	b.inited = true
	b.items = rootFolders()
	b.nextID = OtherFolderID + 1
	b.last = BarFolderID
	b.reindexLocked()
}

func validBookmarkURL(u string) bool { return u != "" && len(u) <= maxBookmarkURL }

// loadV1 migrates a version 1 list: every valid bookmark goes to the
// bookmarks bar with a new ID (the old IDs overlap the root folders').
func (b *Bookmarks) loadV1(list []Bookmark) {
	for _, bm := range list {
		if !validBookmarkURL(bm.URL) || bm.ID <= 0 || bm.ID > maxBookmarkID || len(b.items) >= MaxBookmarks+2 {
			continue
		}
		b.items = append(b.items, Bookmark{ID: b.nextID, URL: bm.URL, Title: truncTitle(bm.Title), Added: bm.Added, Parent: BarFolderID})
		b.nextID++
	}
}

// loadV2 loads a version 2 tree, repairing what a corrupt or hostile
// file may hold: duplicate or out-of-range IDs and invalid URLs are
// dropped; items whose parent is missing, not a folder, part of a cycle
// or nested too deeply go to "Other bookmarks".
func (b *Bookmarks) loadV2(list []Bookmark) {
	ids := map[int64]int{}
	var keep []Bookmark
	for _, bm := range list {
		if bm.ID <= 0 || bm.ID > maxBookmarkID {
			continue
		}
		if _, dup := ids[bm.ID]; dup {
			continue
		}
		if bm.ID == BarFolderID || bm.ID == OtherFolderID {
			continue // the roots are recreated below
		}
		if bm.Folder {
			bm.URL = ""
		} else if !validBookmarkURL(bm.URL) {
			continue
		}
		if len(keep) >= MaxBookmarks {
			break
		}
		bm.Title = truncTitle(bm.Title)
		ids[bm.ID] = len(keep)
		keep = append(keep, bm)
	}
	isFolder := func(id int64) bool {
		if id == BarFolderID || id == OtherFolderID {
			return true
		}
		i, ok := ids[id]
		return ok && keep[i].Folder
	}
	// depth of an item's parent chain; -1 for a broken chain
	depth := func(bm Bookmark) int {
		d := 1
		for p := bm.Parent; ; d++ {
			if p == BarFolderID || p == OtherFolderID {
				return d
			}
			if d > MaxBookmarkDepth || !isFolder(p) {
				return -1
			}
			p = keep[ids[p]].Parent
		}
	}
	for i := range keep {
		// a folder may sit at depth MaxBookmarkDepth at most (Folders
		// lists no deeper ones), a bookmark one level below
		if d := depth(keep[i]); d < 0 || keep[i].Folder && d > MaxBookmarkDepth {
			keep[i].Parent = OtherFolderID
		}
	}
	// IDs near maxBookmarkID would make the next new ones exceed it (and
	// be dropped on the next load): number the items afresh
	for _, bm := range keep {
		if bm.ID > maxBookmarkID/2 {
			renumberBookmarks(keep)
			break
		}
	}
	// re-parenting a folder may have created a new chain to Other: the
	// loop above already cut every chain that did not reach a root, so
	// every chain now ends at a root within MaxBookmarkDepth+1 steps
	b.items = append(b.items, keep...)
	for _, bm := range keep {
		b.nextID = max(b.nextID, bm.ID+1)
	}
}

// renumberBookmarks gives the (non-root) items IDs from OtherFolderID+1
// up, in order, keeping the parent links.
func renumberBookmarks(list []Bookmark) {
	ids := make(map[int64]int64, len(list))
	for i := range list {
		ids[list[i].ID] = OtherFolderID + 1 + int64(i)
	}
	for i := range list {
		list[i].ID = ids[list[i].ID]
		if np, ok := ids[list[i].Parent]; ok {
			list[i].Parent = np
		}
	}
}

func (b *Bookmarks) reindexLocked() {
	b.gen++
	b.byURL = make(map[string]int64, len(b.items))
	b.byID = make(map[int64]int, len(b.items))
	for i, bm := range b.items {
		b.byID[bm.ID] = i
		if !bm.Folder {
			if _, ok := b.byURL[bm.URL]; !ok {
				b.byURL[bm.URL] = bm.ID
			}
		}
	}
}

// changedLocked reindexes and saves after a change.
func (b *Bookmarks) changedLocked() error {
	b.reindexLocked()
	return b.saveLocked()
}

func (b *Bookmarks) saveLocked() error {
	if b.path == "" || b.closed {
		return nil
	}
	data, err := json.Marshal(bookmarkFile{Version: bookmarkFormat, Bookmarks: b.items})
	if err != nil {
		return err
	}
	return writeFileAtomic(b.path, data)
}

func (b *Bookmarks) getLocked(id int64) (*Bookmark, bool) {
	i, ok := b.byID[id]
	if !ok {
		return nil, false
	}
	return &b.items[i], true
}

// depthLocked returns the depth of folder id (roots: 0).
func (b *Bookmarks) depthLocked(id int64) int {
	d := 0
	for id != 0 && d <= MaxBookmarkDepth+1 {
		bm, ok := b.getLocked(id)
		if !ok {
			break
		}
		id = bm.Parent
		if id != 0 {
			d++
		}
	}
	return d
}

// subtreeHeightLocked returns how many folder levels are below id.
func (b *Bookmarks) subtreeHeightLocked(id int64, limit int) int {
	h := 0
	for _, bm := range b.items {
		if bm.Parent == id && bm.Folder && limit > 0 {
			h = max(h, 1+b.subtreeHeightLocked(bm.ID, limit-1))
		}
	}
	return h
}

// insertLocked inserts bm as child index of its parent (-1 or past the
// end: last).
func (b *Bookmarks) insertLocked(bm Bookmark, index int) {
	pos := len(b.items)
	if index >= 0 {
		n := 0
		for i, x := range b.items {
			if x.Parent == bm.Parent {
				if n == index {
					pos = i
					break
				}
				n++
			}
		}
	}
	b.items = append(b.items, Bookmark{})
	copy(b.items[pos+1:], b.items[pos:])
	b.items[pos] = bm
}

func (b *Bookmarks) newIDLocked() int64 {
	if b.nextID <= OtherFolderID {
		b.nextID = OtherFolderID + 1
	}
	id := b.nextID
	b.nextID++
	return id
}

// Add bookmarks url in the default folder (the folder last used with
// AddIn or Move, initially the bookmarks bar). If it is already
// bookmarked, its title is updated and the existing bookmark returned.
func (b *Bookmarks) Add(url, title string) (Bookmark, error) {
	if !validBookmarkURL(url) {
		return Bookmark{}, errInvalidURL
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if id, ok := b.byURL[url]; ok {
		bm, _ := b.getLocked(id)
		bm.Title = truncTitle(title)
		return *bm, b.changedLocked()
	}
	parent := b.last
	if p, ok := b.getLocked(parent); !ok || !p.Folder {
		parent = BarFolderID
	}
	return b.addLocked(parent, -1, url, title, false)
}

func (b *Bookmarks) addLocked(parent int64, index int, url, title string, folder bool) (Bookmark, error) {
	p, ok := b.getLocked(parent)
	if !ok || !p.Folder {
		return Bookmark{}, errNotFolder
	}
	if len(b.items)-2 >= MaxBookmarks {
		return Bookmark{}, ErrTooManyBookmarks
	}
	if folder && b.depthLocked(parent)+1 > MaxBookmarkDepth {
		return Bookmark{}, errTooDeep
	}
	bm := Bookmark{ID: b.newIDLocked(), URL: url, Title: truncTitle(title), Added: time.Now(), Parent: parent, Folder: folder}
	b.insertLocked(bm, index)
	return bm, b.changedLocked()
}

// AddIn adds a bookmark for url as child index of folder parent (-1:
// last). The same URL may be bookmarked in several folders.
func (b *Bookmarks) AddIn(parent int64, index int, url, title string) (Bookmark, error) {
	if !validBookmarkURL(url) {
		return Bookmark{}, errInvalidURL
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	bm, err := b.addLocked(parent, index, url, title, false)
	if err == nil {
		b.last = parent
	}
	return bm, err
}

// AddFolder creates a folder as child index of folder parent (-1: last).
func (b *Bookmarks) AddFolder(parent int64, index int, title string) (Bookmark, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Bookmark{}, errEmptyFolder
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	return b.addLocked(parent, index, "", title, true)
}

// Update changes a bookmark's URL and title (a folder's title; its url
// argument is ignored).
func (b *Bookmarks) Update(id int64, url, title string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	bm, ok := b.getLocked(id)
	if !ok {
		return errNoBookmark
	}
	if bm.Parent == 0 {
		return errRootFolder
	}
	if bm.Folder {
		if strings.TrimSpace(title) == "" {
			return errEmptyFolder
		}
		bm.Title = truncTitle(title)
		return b.changedLocked()
	}
	if !validBookmarkURL(url) {
		return errInvalidURL
	}
	bm.URL, bm.Title = url, truncTitle(title)
	return b.changedLocked()
}

// Move makes bookmark or folder id child index of folder parent (-1:
// last; the index counts the new siblings without id).
func (b *Bookmarks) Move(id, parent int64, index int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	bm, ok := b.getLocked(id)
	if !ok {
		return errNoBookmark
	}
	if bm.Parent == 0 {
		return errRootFolder
	}
	p, ok := b.getLocked(parent)
	if !ok || !p.Folder {
		return errNotFolder
	}
	if bm.Folder {
		for a, n := parent, 0; a != 0 && n <= MaxBookmarkDepth+1; n++ {
			if a == id {
				return errBadMove
			}
			x, ok := b.getLocked(a)
			if !ok {
				break
			}
			a = x.Parent
		}
		if b.depthLocked(parent)+1+b.subtreeHeightLocked(id, MaxBookmarkDepth+1) > MaxBookmarkDepth {
			return errTooDeep
		}
	}
	moved := *bm
	i := b.byID[id]
	b.items = append(b.items[:i], b.items[i+1:]...)
	moved.Parent = parent
	b.insertLocked(moved, index)
	b.last = parent
	return b.changedLocked()
}

// Remove deletes a bookmark, or a folder with everything in it, by ID;
// it reports whether anything was removed. The root folders stay.
func (b *Bookmarks) Remove(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	bm, ok := b.getLocked(id)
	if !ok || bm.Parent == 0 {
		return false
	}
	gone := map[int64]bool{id: true}
	if bm.Folder {
		// descendants: repeat until no new folder is found (bounded by
		// the depth limit)
		for changed, n := true, 0; changed && n <= MaxBookmarkDepth+2; n++ {
			changed = false
			for _, x := range b.items {
				if !gone[x.ID] && gone[x.Parent] {
					gone[x.ID] = true
					changed = true
				}
			}
		}
	}
	out := b.items[:0]
	for _, x := range b.items {
		if !gone[x.ID] {
			out = append(out, x)
		}
	}
	clear(b.items[len(out):])
	b.items = out
	b.changedLocked()
	return true
}

// RemoveURL deletes every bookmark of url; it reports whether one was
// removed.
func (b *Bookmarks) RemoveURL(url string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	out := b.items[:0]
	for _, x := range b.items {
		if x.Folder || x.URL != url {
			out = append(out, x)
		}
	}
	removed := len(out) != len(b.items)
	clear(b.items[len(out):])
	b.items = out
	if removed {
		b.changedLocked()
	}
	return removed
}

// Find returns the (first) bookmark of url.
func (b *Bookmarks) Find(url string) (Bookmark, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if id, ok := b.byURL[url]; ok {
		bm, _ := b.getLocked(id)
		return *bm, true
	}
	return Bookmark{}, false
}

// Get returns the bookmark or folder id.
func (b *Bookmarks) Get(id int64) (Bookmark, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if bm, ok := b.getLocked(id); ok {
		return *bm, true
	}
	return Bookmark{}, false
}

// Children returns the bookmarks and folders in folder id, in order.
func (b *Bookmarks) Children(id int64) []Bookmark {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	var out []Bookmark
	for _, x := range b.items {
		if x.Parent == id {
			out = append(out, x)
		}
	}
	return out
}

// List returns all URL bookmarks (no folders) in list order.
func (b *Bookmarks) List() []Bookmark {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	out := make([]Bookmark, 0, len(b.items))
	for _, x := range b.items {
		if !x.Folder {
			out = append(out, x)
		}
	}
	return out
}

// All returns the whole tree (folders included, roots first) in list
// order.
func (b *Bookmarks) All() []Bookmark {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	return append([]Bookmark(nil), b.items...)
}

// Len returns the number of URL bookmarks.
func (b *Bookmarks) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	n := 0
	for _, x := range b.items {
		if !x.Folder {
			n++
		}
	}
	return n
}

// Gen returns a counter that changes whenever the bookmarks change (for
// caches of the bookmarks bar and the star).
func (b *Bookmarks) Gen() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	return b.gen
}

// FolderInfo describes a folder for folder pickers.
type FolderInfo struct {
	ID    int64
	Title string
	Depth int    // 0 for the roots
	Path  string // "Bookmarks bar / Work / Docs"
}

// Folders returns every folder in tree order (depth first).
func (b *Bookmarks) Folders() []FolderInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	kids := map[int64][]Bookmark{}
	for _, x := range b.items {
		if x.Folder && x.Parent != 0 {
			kids[x.Parent] = append(kids[x.Parent], x)
		}
	}
	var out []FolderInfo
	var walk func(bm Bookmark, depth int, path string)
	walk = func(bm Bookmark, depth int, path string) {
		if depth > MaxBookmarkDepth {
			return
		}
		if path != "" {
			path += " / "
		}
		path += bm.Title
		out = append(out, FolderInfo{ID: bm.ID, Title: bm.Title, Depth: depth, Path: path})
		for _, k := range kids[bm.ID] {
			walk(k, depth+1, path)
		}
	}
	for _, r := range b.items[:2] {
		walk(r, 0, "")
	}
	return out
}

// Path returns the folder path of bookmark id ("Bookmarks bar / Work").
func (b *Bookmarks) Path(id int64) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	var parts []string
	for n := 0; n <= MaxBookmarkDepth+1; n++ {
		bm, ok := b.getLocked(id)
		if !ok {
			break
		}
		if bm.Folder {
			parts = append(parts, bm.Title)
		}
		id = bm.Parent
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, " / ")
}

// Search returns up to n URL bookmarks (n <= 0: all) whose title or URL
// contains every whitespace-separated term of q, case-insensitively, in
// list order.
func (b *Bookmarks) Search(q string, n int) []Bookmark {
	terms := strings.Fields(strings.ToLower(q))
	if len(terms) > maxQueryTerms {
		terms = terms[:maxQueryTerms]
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	var out []Bookmark
outer:
	for _, x := range b.items {
		if x.Folder {
			continue
		}
		for _, t := range terms {
			if !containsFold(x.URL, t) && !containsFold(x.Title, t) {
				continue outer
			}
		}
		out = append(out, x)
		if n > 0 && len(out) >= n {
			break
		}
	}
	return out
}

// LastFolder returns the folder Add puts new bookmarks in.
func (b *Bookmarks) LastFolder() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	return b.last
}

func (b *Bookmarks) close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}
