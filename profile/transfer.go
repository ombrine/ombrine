package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"time"
)

// Transfer helpers for profile backups (package profile/backup): each
// store exports its state in its stable on-disk format and imports such
// a state again, merged with or replacing what it holds. The imported
// data is untrusted (a file from anywhere): it goes through the same
// validation and bounds as a file read back from the profile directory.

// --- settings -------------------------------------------------------------

// PrefsDocument returns the settings, site overrides and feature sections
// as a prefs.json document (the profile's layout, see the package
// comment). It works for in-memory stores too.
func (s *PrefStore) PrefsDocument() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := make(map[string]any, len(s.raw)+len(prefKeys)+2)
	for k, v := range s.raw {
		m[k] = v
	}
	pv := reflect.ValueOf(s.p)
	for k, i := range prefKeys {
		m[k] = pv.Field(i).Interface()
	}
	m["version"] = prefsVersion
	sites := make(map[string]SiteSettings, len(s.sites))
	for k, v := range s.sites {
		sites[k] = v
	}
	m["sites"] = sites
	var buf bytes.Buffer
	if json.NewEncoder(&buf).Encode(m) != nil {
		return nil
	}
	return bytes.TrimSpace(buf.Bytes())
}

// PrefsDocInfo summarizes a prefs.json document (ParsePrefsDocument).
type PrefsDocInfo struct {
	Prefs Prefs
	// Sites is the number of sites with their own settings, JavaScript
	// how many of them have a remembered JavaScript choice.
	Sites, JavaScript int
	// Sections is the number of feature sections (SetExtra).
	Sections int
}

// MaxPrefsDocument bounds a prefs.json document passed to
// ParsePrefsDocument and ImportPrefsDocument.
const MaxPrefsDocument = maxPrefsFile

var errPrefsDoc = errors.New("profile: invalid settings document")

// ParsePrefsDocument validates a prefs.json document and counts what it
// holds. Bad individual values fall back to their defaults, as when the
// profile's own file is read.
func ParsePrefsDocument(doc []byte) (PrefsDocInfo, error) {
	if len(doc) > MaxPrefsDocument {
		return PrefsDocInfo{}, errPrefsDoc
	}
	p, sites, raw, err := decodePrefs(doc)
	if err != nil {
		return PrefsDocInfo{}, errPrefsDoc
	}
	info := PrefsDocInfo{Prefs: p, Sites: len(sites), Sections: len(raw)}
	for _, ss := range sites {
		if ss.JavaScript != ToggleDefault {
			info.JavaScript++
		}
	}
	return info, nil
}

// ImportPrefsDocument applies a prefs.json document. The browser-wide
// settings are taken from doc, except the download folder (a path on the
// machine that wrote doc). With replace, the site overrides and feature
// sections become doc's; otherwise doc's are added, replacing those of
// the same site or section. Subscribers are notified of every change.
func (s *PrefStore) ImportPrefsDocument(doc []byte, replace bool) error {
	if len(doc) > MaxPrefsDocument {
		return errPrefsDoc
	}
	p, sites, raw, err := decodePrefs(doc)
	if err != nil {
		return errPrefsDoc
	}
	// Never import trust anchors (root CA certificates) from an untrusted
	// settings document; trusted certs are managed only via explicit user
	// action on about:settings.
	delete(raw, TrustedCertsKey)
	s.mu.Lock()
	if cur, ok := s.raw[TrustedCertsKey]; ok && replace {
		raw[TrustedCertsKey] = append(json.RawMessage(nil), cur...)
	}
	old := s.p.clone()
	np := p.clone()
	np.DownloadDir = old.DownloadDir
	if !np.JavaScriptSet {
		np.JavaScript = s.jsDef
	}
	s.p = np
	var changedSites []string
	if replace {
		for k := range s.sites {
			if _, ok := sites[k]; !ok {
				changedSites = append(changedSites, k)
			}
		}
		for k, v := range sites {
			if s.sites[k] != v {
				changedSites = append(changedSites, k)
			}
		}
		s.sites = sites
	} else {
		for k, v := range sites {
			if _, had := s.sites[k]; !had && len(s.sites) >= MaxSiteOverrides {
				continue
			}
			if s.sites[k] != v {
				s.sites[k] = v
				changedSites = append(changedSites, k)
			}
		}
	}
	var changedExtras []string
	if replace {
		for k := range s.raw {
			if _, ok := raw[k]; !ok {
				changedExtras = append(changedExtras, k)
			}
		}
		for k, v := range raw {
			if !bytes.Equal(s.raw[k], v) {
				changedExtras = append(changedExtras, k)
			}
		}
		s.raw = raw
	} else {
		keys := make([]string, 0, len(raw))
		for k := range raw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, had := s.raw[k]; !had && len(s.raw) >= maxExtraSections {
				continue
			}
			if !bytes.Equal(s.raw[k], raw[k]) {
				s.raw[k] = append(json.RawMessage(nil), raw[k]...)
				changedExtras = append(changedExtras, k)
			}
		}
	}
	if len(changedExtras) > 0 {
		s.xgen++ // privacy.go: cached sections reload
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	err = s.save(snap)
	sort.Strings(changedSites)
	sort.Strings(changedExtras)
	if !np.Equal(old) {
		s.notify(PrefsChange{Old: old, New: np.clone()})
	}
	for _, k := range changedSites {
		s.notify(PrefsChange{Old: np.clone(), New: np.clone(), Site: k})
	}
	for _, k := range changedExtras {
		s.notify(PrefsChange{Old: np.clone(), New: np.clone(), Extra: k})
	}
	return err
}

// --- history --------------------------------------------------------------

// ImportVisits adds visits to the history (with replace: instead of the
// current history and its typed-URL counts). Invalid visits (empty or
// over-long URL, no time) and visits already present (same URL and
// millisecond) are skipped; titles are truncated as in Add. The history
// stays in time order and is bounded by MaxHistoryVisits (the oldest
// visits go); the journal is rewritten once. It returns the number of
// visits added.
func (h *History) ImportVisits(visits []Visit, replace bool) int {
	type key struct {
		url string
		ms  int64
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0
	}
	var base []Visit
	if !replace {
		base = h.visits
	}
	seen := make(map[key]struct{}, len(base)+len(visits))
	for _, v := range base {
		seen[key{v.URL, v.Time.UnixMilli()}] = struct{}{}
	}
	add := make([]Visit, 0, min(len(visits), MaxHistoryVisits))
	for _, v := range visits {
		if v.URL == "" || len(v.URL) > maxHistoryURL || v.Time.IsZero() || v.Time.Unix() <= 0 {
			continue
		}
		k := key{v.URL, v.Time.UnixMilli()}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		add = append(add, Visit{URL: v.URL, Title: truncTitle(v.Title), Time: time.UnixMilli(k.ms)})
	}
	if len(add) == 0 && !replace {
		return 0
	}
	sort.SliceStable(add, func(i, j int) bool { return add[i].Time.Before(add[j].Time) })
	// merge the two sorted lists (base is in time order but may hold
	// out-of-order entries from clock changes: a stable merge keeps them)
	merged := make([]Visit, 0, len(base)+len(add))
	fromAdd := make([]bool, 0, len(base)+len(add))
	i, j := 0, 0
	for i < len(base) || j < len(add) {
		if j >= len(add) || i < len(base) && !add[j].Time.Before(base[i].Time) {
			merged, fromAdd = append(merged, base[i]), append(fromAdd, false)
			i++
		} else {
			merged, fromAdd = append(merged, add[j]), append(fromAdd, true)
			j++
		}
	}
	added := len(add)
	if over := len(merged) - MaxHistoryVisits; over > 0 {
		for _, a := range fromAdd[:over] {
			if a {
				added--
			}
		}
		merged = merged[over:]
	}
	var typed map[string]int
	if !replace {
		typed = map[string]int{}
		h.idx.eachTyped(func(u string, n int) { typed[u] = n })
	}
	h.visits = merged
	h.idx.reset()
	for _, v := range merged {
		h.idx.addVisit(v)
	}
	for u, n := range typed {
		h.idx.setTyped(u, n)
	}
	h.compactLocked()
	return added
}

// --- bookmarks ------------------------------------------------------------

// BookmarkImport reports what ImportBookmarks did.
type BookmarkImport struct {
	Bookmarks int // bookmarks added
	Folders   int // folders added
	Existing  int // bookmarks already in their folder (merge)
	Skipped   int // dropped: invalid, or over MaxBookmarks
}

// CountBookmarks validates list (bookmarks.json format 2 items, as All
// returns) like a bookmarks file read back from the profile and returns
// how many bookmarks and folders it holds (the root folders not counted).
func CountBookmarks(list []Bookmark) (bookmarks, folders int) {
	t := &Bookmarks{}
	t.initLocked()
	t.loadV2(list)
	for _, x := range t.items[2:] {
		if x.Folder {
			folders++
		} else {
			bookmarks++
		}
	}
	return bookmarks, folders
}

// ImportBookmarks adds a bookmark tree (bookmarks.json format 2 items, as
// All returns; validated and repaired like the profile's own file). With
// replace the current bookmarks are removed first. Otherwise folders are
// matched by their path of titles from the root folders and bookmarks by
// URL within their folder: existing ones are kept, missing ones are added
// at the end of their folder. The bookmarks are saved once.
func (b *Bookmarks) ImportBookmarks(list []Bookmark, replace bool) (BookmarkImport, error) {
	t := &Bookmarks{}
	t.initLocked()
	t.loadV2(list)
	var st BookmarkImport
	valid := 0
	for _, x := range list {
		if x.ID != BarFolderID && x.ID != OtherFolderID {
			valid++
		}
	}
	st.Skipped = max(valid-(len(t.items)-2), 0)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if replace {
		for _, x := range t.items[2:] {
			if x.Folder {
				st.Folders++
			} else {
				st.Bookmarks++
			}
		}
		roots := b.items[:2:2]
		b.items = append(append([]Bookmark(nil), roots...), t.items[2:]...)
		b.nextID = max(t.nextID, OtherFolderID+1)
		b.last = BarFolderID
		return st, b.changedLocked()
	}

	kids := make(map[int64][]Bookmark, len(t.items))
	for _, x := range t.items[2:] {
		kids[x.Parent] = append(kids[x.Parent], x)
	}
	// the target's folders by (parent, title) and URLs by (parent, URL)
	type pk struct {
		parent int64
		s      string
	}
	folders := map[pk]int64{}
	urls := map[pk]bool{}
	for _, x := range b.items {
		if x.Folder {
			if _, ok := folders[pk{x.Parent, x.Title}]; !ok {
				folders[pk{x.Parent, x.Title}] = x.ID
			}
		} else {
			urls[pk{x.Parent, x.URL}] = true
		}
	}
	added := false
	var put func(src, dst int64, depth int)
	put = func(src, dst int64, depth int) {
		for _, k := range kids[src] {
			if k.Folder {
				id, ok := folders[pk{dst, k.Title}]
				if !ok {
					if depth >= MaxBookmarkDepth || len(b.items)-2 >= MaxBookmarks {
						st.Skipped += 1 + countTree(kids, k.ID, 0)
						continue
					}
					id = b.newIDLocked()
					b.items = append(b.items, Bookmark{ID: id, Title: k.Title, Added: k.Added, Parent: dst, Folder: true})
					folders[pk{dst, k.Title}] = id
					st.Folders++
					added = true
				}
				put(k.ID, id, depth+1)
				continue
			}
			if urls[pk{dst, k.URL}] {
				st.Existing++
				continue
			}
			if len(b.items)-2 >= MaxBookmarks {
				st.Skipped++
				continue
			}
			b.items = append(b.items, Bookmark{ID: b.newIDLocked(), URL: k.URL, Title: k.Title, Added: k.Added, Parent: dst})
			urls[pk{dst, k.URL}] = true
			st.Bookmarks++
			added = true
		}
	}
	put(BarFolderID, BarFolderID, 1)
	put(OtherFolderID, OtherFolderID, 1)
	if !added {
		return st, nil
	}
	return st, b.changedLocked()
}

// countTree counts the items below folder id (bounded depth).
func countTree(kids map[int64][]Bookmark, id int64, depth int) int {
	if depth > MaxBookmarkDepth {
		return 0
	}
	n := 0
	for _, k := range kids[id] {
		n++
		if k.Folder {
			n += countTree(kids, k.ID, depth+1)
		}
	}
	return n
}
