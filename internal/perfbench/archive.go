//go:build linux

package perfbench

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/internal/brotli"
	"browser/internal/zstd"
)

// Entry is one recorded response.
type Entry struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Status int         `json:"status"`
	Header http.Header `json:"header"`
	Body   []byte      `json:"-"`
	// By is the browser whose request recorded the entry ("chromium" or
	// "ours").
	By string `json:"by,omitempty"`
}

// Archive is the recording of one site.
type Archive struct {
	Site     string    `json:"site"`
	URL      string    `json:"url"`
	Recorded time.Time `json:"recorded"`
	Entries  []*Entry  `json:"entries"`

	mu    sync.Mutex
	exact map[string]*Entry   // method + " " + url
	paths map[string][]*Entry // method + " " + scheme://host/path
}

// maxArchiveBody caps one recorded body.
const maxArchiveBody = 64 << 20

func entryKey(method, u string) string { return method + " " + stripFragment(u) }

func stripFragment(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

func pathKey(method string, u *url.URL) string {
	return method + " " + u.Scheme + "://" + strings.ToLower(u.Host) + u.EscapedPath()
}

func (a *Archive) index() {
	a.exact = map[string]*Entry{}
	a.paths = map[string][]*Entry{}
	for _, e := range a.Entries {
		a.indexEntry(e)
	}
}

func (a *Archive) indexEntry(e *Entry) {
	k := entryKey(e.Method, e.URL)
	if _, ok := a.exact[k]; !ok {
		a.exact[k] = e
	}
	if u, err := url.Parse(e.URL); err == nil {
		pk := pathKey(e.Method, u)
		a.paths[pk] = append(a.paths[pk], e)
	}
}

// Add records an entry unless one with the same method and URL exists.
func (a *Archive) Add(e *Entry) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.exact == nil {
		a.index()
	}
	if _, ok := a.exact[entryKey(e.Method, e.URL)]; ok {
		return false
	}
	a.Entries = append(a.Entries, e)
	a.indexEntry(e)
	return true
}

// Put records an entry, replacing an earlier one with the same method and
// URL (live recording: the last response wins, so a bot-check page that
// a reload replaced is not kept).
func (a *Archive) Put(e *Entry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.exact == nil {
		a.index()
	}
	k := entryKey(e.Method, e.URL)
	if old, ok := a.exact[k]; ok {
		*old = *e
		return
	}
	a.Entries = append(a.Entries, e)
	a.indexEntry(e)
}

// Lookup finds the response for a request: the exact method and URL, or
// else the entry with the same method, host and path whose query shares
// the most parameters (cache busters and timestamps differ between
// loads). nil if nothing matches.
func (a *Archive) Lookup(method string, u *url.URL) *Entry {
	e, _ := a.LookupExact(method, u)
	return e
}

// LookupExact is Lookup that also reports whether the match was exact.
func (a *Archive) LookupExact(method string, u *url.URL) (*Entry, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.exact == nil {
		a.index()
	}
	if e := a.exact[entryKey(method, u.String())]; e != nil {
		return e, true
	}
	if method == http.MethodHead {
		if e := a.exact[entryKey(http.MethodGet, u.String())]; e != nil {
			return e, true
		}
	}
	cands := a.paths[pathKey(method, u)]
	if len(cands) == 0 && method == http.MethodHead {
		cands = a.paths[pathKey(http.MethodGet, u)]
	}
	if len(cands) == 0 {
		return nil, false
	}
	q := u.Query()
	best, bestScore := cands[0], -1
	for _, e := range cands {
		eu, err := url.Parse(e.URL)
		if err != nil {
			continue
		}
		eq := eu.Query()
		score := 0
		for k, vs := range q {
			if evs, ok := eq[k]; ok {
				score++
				if len(vs) > 0 && len(evs) > 0 && vs[0] == evs[0] {
					score += 2
				}
			}
		}
		score -= len(eq) - len(q) // fewer unmatched params
		if score > bestScore {
			best, bestScore = e, score
		}
	}
	return best, false
}

// Len is the number of entries.
func (a *Archive) Len() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.Entries)
}

// Bytes is the total body size.
func (a *Archive) Bytes() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	var n int64
	for _, e := range a.Entries {
		n += int64(len(e.Body))
	}
	return n
}

// Save writes the archive as a zip: meta.json plus one member per body.
func (a *Archive) Save(path string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	type metaEntry struct {
		*Entry
		Body string `json:"body"`
	}
	meta := struct {
		Site     string      `json:"site"`
		URL      string      `json:"url"`
		Recorded time.Time   `json:"recorded"`
		Entries  []metaEntry `json:"entries"`
	}{a.Site, a.URL, a.Recorded, nil}
	for i, e := range a.Entries {
		name := fmt.Sprintf("b/%d", i)
		meta.Entries = append(meta.Entries, metaEntry{e, name})
		method := zip.Deflate
		if compressedType(e.Header.Get("Content-Type")) {
			method = zip.Store
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			f.Close()
			return err
		}
		if _, err := w.Write(e.Body); err != nil {
			f.Close()
			return err
		}
	}
	w, err := zw.Create("meta.json")
	if err != nil {
		f.Close()
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	if err := enc.Encode(meta); err != nil {
		f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func compressedType(ct string) bool {
	ct = strings.ToLower(ct)
	for _, p := range []string{"image/", "video/", "audio/", "font/woff", "application/font-woff", "application/zip", "application/octet-stream"} {
		if strings.HasPrefix(ct, p) && !strings.HasPrefix(ct, "image/svg") {
			return true
		}
	}
	return false
}

// LoadArchive reads an archive written by Save.
func LoadArchive(path string) (*Archive, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	mf := files["meta.json"]
	if mf == nil {
		return nil, errors.New("archive without meta.json")
	}
	var meta struct {
		Site     string    `json:"site"`
		URL      string    `json:"url"`
		Recorded time.Time `json:"recorded"`
		Entries  []struct {
			Entry
			Body string `json:"body"`
		} `json:"entries"`
	}
	rc, err := mf.Open()
	if err != nil {
		return nil, err
	}
	err = json.NewDecoder(rc).Decode(&meta)
	rc.Close()
	if err != nil {
		return nil, fmt.Errorf("meta.json: %w", err)
	}
	a := &Archive{Site: meta.Site, URL: meta.URL, Recorded: meta.Recorded}
	for _, me := range meta.Entries {
		e := me.Entry
		if bf := files[me.Body]; bf != nil {
			r, err := bf.Open()
			if err != nil {
				return nil, err
			}
			e.Body, err = io.ReadAll(io.LimitReader(r, maxArchiveBody))
			r.Close()
			if err != nil {
				return nil, err
			}
		}
		a.Entries = append(a.Entries, &e)
	}
	a.index()
	return a, nil
}

// ArchivePath is where the archive of site lives under dir.
func ArchivePath(dir, site string) string { return filepath.Join(dir, site+".zip") }

// ListArchives returns the site names with an archive in dir.
func ListArchives(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutSuffix(e.Name(), ".zip"); ok && !e.IsDir() {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// decodeBody removes the content coding of a recorded body (the archive
// keeps identity bodies, so replay can inject the determinism script and
// both browsers get the same bytes).
func decodeBody(enc string, b []byte) ([]byte, error) {
	enc = strings.ToLower(strings.TrimSpace(enc))
	if enc == "" || enc == "identity" {
		return b, nil
	}
	// several codings apply in order; undo them in reverse
	parts := strings.Split(enc, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		var err error
		switch strings.TrimSpace(parts[i]) {
		case "gzip", "x-gzip":
			var zr *gzip.Reader
			zr, err = gzip.NewReader(bytes.NewReader(b))
			if err == nil {
				b, err = io.ReadAll(io.LimitReader(zr, maxArchiveBody))
			}
		case "deflate":
			b, err = inflateAny(b)
		case "br":
			b, err = brotli.Decode(b, maxArchiveBody)
		case "zstd":
			b, err = zstd.Decode(b, maxArchiveBody)
		case "identity", "":
		default:
			return nil, fmt.Errorf("unknown content coding %q", parts[i])
		}
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

func inflateAny(b []byte) ([]byte, error) {
	// zlib-wrapped (RFC 1950) or raw deflate
	if len(b) >= 2 && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0 {
		r := flate.NewReader(bytes.NewReader(b[2:]))
		out, err := io.ReadAll(io.LimitReader(r, maxArchiveBody))
		if err == nil || len(out) > 0 {
			return out, nil
		}
	}
	return io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(b)), maxArchiveBody))
}
