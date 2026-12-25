package profile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// History limits.
const (
	MaxHistoryVisits = 100000
	maxHistoryURL    = 8 << 10
	maxHistoryTitle  = 1 << 10
	maxJournalLine   = 64 << 10
	maxJournalLines  = 2_000_000
	maxJournalBytes  = 128 << 20
)

// Visit is one history entry.
type Visit struct {
	URL   string    `json:"url"`
	Title string    `json:"title"`
	Time  time.Time `json:"time"`
}

// History is the browsing history: an in-memory list of visits backed by
// an append-only JSON-lines journal (in memory only for private
// profiles). The journal is compacted when it grows well beyond the live
// entries. Goroutine-safe.
type History struct {
	path string // "" in memory

	mu     sync.Mutex
	visits []Visit // oldest first
	f      *os.File
	lines  int // records in the journal
	closed bool
	idx    urlIndex // per-URL aggregates and word index (historyindex.go)
}

// journalRecord is one journal line: op "v" (visit), "t" (title of the
// latest visit of URL), "d" (delete URL), "c" (clear all), "y" (the URL
// was typed in the address bar: N > 0 sets the typed count, else it is
// incremented). Older versions ignore unknown ops.
type journalRecord struct {
	Op    string `json:"op"`
	URL   string `json:"u,omitempty"`
	Title string `json:"t,omitempty"`
	Time  int64  `json:"ts,omitempty"` // Unix milliseconds
	N     int    `json:"n,omitempty"`
}

func openHistory(path string) (*History, error) {
	h := &History{path: path}
	if err := h.load(); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *History) load() error {
	f, err := os.OpenFile(h.path, os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return err
	}
	r := bufio.NewReaderSize(io.LimitReader(f, maxJournalBytes), 64<<10)
	lastNL := true
	validOps := 0
	for h.lines < maxJournalLines {
		line, err := readLine(r, maxJournalLine)
		if len(line) > 0 {
			lastNL = line[len(line)-1] == '\n'
			if h.apply(bytes.TrimSpace(line)) {
				validOps++
			}
			h.lines++
		}
		if err != nil {
			break
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return err
	}
	h.f = f
	if h.lines > 0 && validOps == 0 {
		// Non-empty file with zero valid journal records: keep a copy aside
		// before compaction or new writes overwrite it.
		if renameNeedsClose {
			h.f.Close()
			h.f = nil
		}
		ok := keepAside(h.path, nil, "corrupt history journal")
		if ok {
			if nf, oerr := os.OpenFile(h.path, os.O_RDWR|os.O_CREATE, filePerm); oerr == nil {
				if h.f != nil {
					h.f.Close()
				}
				h.f = nf
				h.lines = 0
				return nil
			}
		}
		if h.f != nil {
			h.f.Close()
			h.f = nil
		}
		return nil
	}
	if !lastNL {
		// A crash cut the last record short: terminate it so the next
		// append starts on a fresh line.
		f.Write([]byte{'\n'})
	}
	if h.lines > 2*len(h.visits)+1000 {
		h.compactLocked()
	}
	return nil
}

// readLine returns the next line (with its '\n'); overlong lines are
// skipped entirely.
func readLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) <= limit {
			buf = append(buf, chunk...)
		} else {
			buf = buf[:0:0]
			limit = -1 // discard the rest of this line
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if limit < 0 {
			// Skipped overlong line: report whether it was terminated.
			if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
				return []byte{'\n'}, err
			}
			return []byte{'x'}, err
		}
		return buf, err
	}
}

// apply replays one journal record; malformed records are ignored.
// Reports whether the line decoded as a known journal operation.
func (h *History) apply(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	var rec journalRecord
	if json.Unmarshal(line, &rec) != nil {
		return false
	}
	switch rec.Op {
	case "v":
		if rec.URL == "" || len(rec.URL) > maxHistoryURL {
			return false
		}
		h.addLocked(Visit{URL: rec.URL, Title: truncTitle(rec.Title), Time: time.UnixMilli(rec.Time)})
		return true
	case "t":
		h.setTitleLocked(rec.URL, truncTitle(rec.Title))
		return true
	case "d":
		h.deleteLocked(rec.URL)
		return true
	case "c":
		h.visits = nil
		h.idx.reset()
		return true
	case "y":
		h.idx.setTyped(rec.URL, rec.N)
		return true
	}
	return false
}

func truncTitle(t string) string {
	if len(t) <= maxHistoryTitle {
		return t
	}
	t = t[:maxHistoryTitle]
	for len(t) > 0 && t[len(t)-1]&0xC0 == 0x80 { // don't split a UTF-8 sequence
		t = t[:len(t)-1]
	}
	if len(t) > 0 && t[len(t)-1] >= 0xC0 {
		t = t[:len(t)-1]
	}
	return t
}

// historyTrimSlack is how many of the oldest visits are dropped at once
// when the list grows past MaxHistoryVisits (so a full history does not
// copy every visit on each Add).
const historyTrimSlack = MaxHistoryVisits / 64

func (h *History) addLocked(v Visit) {
	h.visits = append(h.visits, v)
	h.idx.addVisit(v)
	if len(h.visits) > MaxHistoryVisits {
		n := len(h.visits) - (MaxHistoryVisits - historyTrimSlack)
		for _, old := range h.visits[:n] {
			h.idx.dropVisit(old)
		}
		h.visits = append(h.visits[:0:0], h.visits[n:]...)
	}
}

func (h *History) setTitleLocked(url, title string) bool {
	for i := len(h.visits) - 1; i >= 0; i-- {
		if h.visits[i].URL == url {
			if h.visits[i].Title == title {
				return false
			}
			h.visits[i].Title = title
			h.idx.setTitle(url, title)
			return true
		}
	}
	return false
}

func (h *History) deleteLocked(url string) bool {
	return h.deleteWhereLocked(func(v *Visit) bool { return v.URL == url })
}

// deleteWhereLocked removes the visits for which del reports true.
func (h *History) deleteWhereLocked(del func(v *Visit) bool) bool {
	out := h.visits[:0]
	var touched map[string]bool // URLs that lost some visits
	for i := range h.visits {
		v := h.visits[i]
		if del(&v) {
			h.idx.dropVisit(v)
			if touched == nil {
				touched = map[string]bool{}
			}
			touched[v.URL] = true
			continue
		}
		out = append(out, v)
	}
	removed := len(out) != len(h.visits)
	clear(h.visits[len(out):])
	h.visits = out
	if removed {
		h.refreshEntriesLocked(touched)
	}
	return removed
}

// refreshEntriesLocked recomputes the sampled visit times and the title
// of URLs that kept some visits after a deletion (the index only samples
// the newest visits, so it cannot undo the deletion of those by itself).
func (h *History) refreshEntriesLocked(urls map[string]bool) {
	type acc struct {
		e       *urlEntry
		recent  [maxSampledVisits]int64
		title   string
		titleMs int64
	}
	accs := map[string]*acc{}
	for u := range urls {
		if e := h.idx.entry(u); e != nil {
			accs[u] = &acc{e: e, titleMs: -1 << 62}
		}
	}
	if len(accs) == 0 {
		return
	}
	for _, v := range h.visits {
		a := accs[v.URL]
		if a == nil {
			continue
		}
		ms := v.Time.UnixMilli()
		for i := range a.recent {
			if ms >= a.recent[i] {
				copy(a.recent[i+1:], a.recent[i:len(a.recent)-1])
				a.recent[i] = ms
				break
			}
		}
		if v.Title != "" && ms >= a.titleMs {
			a.title, a.titleMs = v.Title, ms
		}
	}
	for _, a := range accs {
		a.e.recent = a.recent
		a.e.fhour = 0
		if a.title != a.e.title {
			h.idx.setEntryTitle(a.e, a.title)
		}
	}
}

// appendLocked writes one record to the journal (no-op in memory).
func (h *History) appendLocked(rec journalRecord) {
	if h.f == nil || h.closed {
		return
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if _, err := h.f.Write(append(b, '\n')); err == nil {
		h.lines++
	}
	if h.lines > 2*len(h.visits)+1000 {
		h.compactLocked()
	}
}

// compactLocked rewrites the journal with just the live visits.
func (h *History) compactLocked() {
	if h.f == nil || h.closed {
		return
	}
	var buf bytes.Buffer
	for _, v := range h.visits {
		b, _ := json.Marshal(journalRecord{Op: "v", URL: v.URL, Title: v.Title, Time: v.Time.UnixMilli()})
		buf.Write(b)
		buf.WriteByte('\n')
	}
	typed := 0
	h.idx.eachTyped(func(url string, n int) {
		b, _ := json.Marshal(journalRecord{Op: "y", URL: url, N: n})
		buf.Write(b)
		buf.WriteByte('\n')
		typed++
	})
	if renameNeedsClose {
		// Windows will not replace a file that is open: close the
		// journal for the rename (atomic: a crash leaves the old or the
		// new journal), then reopen whichever is there
		h.f.Close()
		werr := writeFileAtomic(h.path, buf.Bytes())
		f, err := os.OpenFile(h.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, filePerm)
		if err != nil {
			h.f = nil // no journal for the rest of the run
			return
		}
		h.f = f
		if werr == nil {
			h.lines = len(h.visits) + typed
		}
		return
	}
	if err := writeFileAtomic(h.path, buf.Bytes()); err != nil {
		return
	}
	f, err := os.OpenFile(h.path, os.O_WRONLY|os.O_APPEND, filePerm)
	if err != nil {
		return
	}
	h.f.Close()
	h.f = f
	h.lines = len(h.visits) + typed
}

// Add records a visit. URLs longer than 8 KiB are not recorded; titles
// are truncated to 1 KiB. A zero t means now.
func (h *History) Add(url, title string, t time.Time) {
	if url == "" || len(url) > maxHistoryURL {
		return
	}
	if t.IsZero() {
		t = time.Now()
	}
	title = truncTitle(title)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.addLocked(Visit{URL: url, Title: title, Time: t})
	h.appendLocked(journalRecord{Op: "v", URL: url, Title: title, Time: t.UnixMilli()})
	if h.idx.takePendingTyped(url, t) {
		h.appendLocked(journalRecord{Op: "y", URL: url})
	}
}

// AddRedirected records a visit of url reached through server redirects
// from the requested URL from (Chromium's redirect chain): a typed mark
// waiting for from (MarkTyped of "wikipedia.org" that redirected to
// "www.wikipedia.org") counts as typed for url too, so the destination
// can be completed inline like the address the user typed. The redirect
// source itself gets no visit (Chromium hides chain sources from the
// history list). from == url or "" is Add.
func (h *History) AddRedirected(from, url, title string, t time.Time) {
	h.Add(url, title, t)
	if from == "" || from == url || len(from) > maxHistoryURL || url == "" || len(url) > maxHistoryURL {
		return
	}
	if t.IsZero() {
		t = time.Now()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.idx.takeRecentTyped(from, t) {
		return
	}
	if h.idx.markTyped(url, t) {
		h.appendLocked(journalRecord{Op: "y", URL: url})
	}
}

// MarkTyped records that url was typed (or picked from the suggestions)
// in the address bar: typed URLs rank higher in Suggest and may be
// completed inline. The visit itself is recorded when the navigation
// commits, usually just after this call; a URL without a visit yet is
// remembered for a short while.
func (h *History) MarkTyped(url string) {
	if url == "" || len(url) > maxHistoryURL {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.idx.markTyped(url, time.Now()) {
		h.appendLocked(journalRecord{Op: "y", URL: url})
	}
}

// SetTitle sets the title of the most recent visit of url (titles usually
// arrive after the visit is recorded).
func (h *History) SetTitle(url, title string) {
	title = truncTitle(title)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.setTitleLocked(url, title) {
		h.appendLocked(journalRecord{Op: "t", URL: url, Title: title})
	}
}

// Recent returns up to n visits, newest first (n <= 0: all).
func (h *History) Recent(n int) []Visit {
	return h.Search("", n)
}

// Search returns up to n visits (newest first, n <= 0: all) whose URL or
// title contains q, case-insensitively. Each URL is listed once (its most
// recent visit).
func (h *History) Search(q string, n int) []Visit {
	q = strings.ToLower(q)
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[string]bool{}
	var out []Visit
	for i := len(h.visits) - 1; i >= 0 && (n <= 0 || len(out) < n); i-- {
		v := h.visits[i]
		if seen[v.URL] {
			continue
		}
		seen[v.URL] = true
		if q == "" || strings.Contains(strings.ToLower(v.URL), q) || strings.Contains(strings.ToLower(v.Title), q) {
			out = append(out, v)
		}
	}
	return out
}

// Visits returns all visits, oldest first.
func (h *History) Visits() []Visit {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Visit(nil), h.visits...)
}

// Len returns the number of visits.
func (h *History) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.visits)
}

// Delete removes every visit of url.
func (h *History) Delete(url string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.deleteLocked(url) {
		// rewrite the journal (as DeleteVisits): the URL and its title
		// are gone from the disk, not just marked deleted
		h.compactLocked()
	}
}

// DeleteVisits removes the visits of url (every URL if url is "") made
// in [from, to). The journal is rewritten, so the visits are gone from
// the disk when DeleteVisits returns. It reports whether any was removed.
func (h *History) DeleteVisits(url string, from, to time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	removed := h.deleteWhereLocked(func(v *Visit) bool {
		return (url == "" || v.URL == url) && !v.Time.Before(from) && v.Time.Before(to)
	})
	if removed {
		h.compactLocked()
	}
	return removed
}

// DeleteHost removes every visit of pages on host or its subdomains
// ("Remove all from this site"); the journal is rewritten. It returns the
// number of visits removed.
func (h *History) DeleteHost(host string) int {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1] // an IPv6 site key (SiteKey); URLHost has no brackets
	}
	if host == "" {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(h.visits)
	h.deleteWhereLocked(func(v *Visit) bool {
		vh := URLHost(v.URL)
		return vh == host || strings.HasSuffix(vh, "."+host)
	})
	n -= len(h.visits)
	if n > 0 {
		h.compactLocked()
	}
	return n
}

// Query returns up to n visits (newest first, n <= 0: all) made before
// before (zero: no limit) whose URL or title contains q
// case-insensitively, listing each URL at most once per local calendar
// day (its latest visit that day): the rows of the history page.
func (h *History) Query(q string, before time.Time, n int) []Visit {
	q = strings.ToLower(strings.TrimSpace(q))
	h.mu.Lock()
	defer h.mu.Unlock()
	type key struct {
		url string
		day int64
	}
	seen := map[key]bool{}
	var out []Visit
	for i := len(h.visits) - 1; i >= 0 && (n <= 0 || len(out) < n); i-- {
		v := h.visits[i]
		if !before.IsZero() && !v.Time.Before(before) {
			continue
		}
		k := key{v.URL, localDay(v.Time)}
		if seen[k] {
			continue
		}
		if q != "" && !containsFold(v.URL, q) && !containsFold(v.Title, q) {
			continue
		}
		seen[k] = true
		out = append(out, v)
	}
	return out
}

// localDay numbers the local calendar day of t.
func localDay(t time.Time) int64 {
	y, m, d := t.Local().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

// containsFold reports whether s contains the lower-case q, ignoring case.
func containsFold(s, q string) bool {
	if len(q) > len(s)*4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return strings.Contains(strings.ToLower(s), q)
		}
	}
	// ASCII fast path without allocating
	n := len(q)
outer:
	for i := 0; i+n <= len(s); i++ {
		for j := 0; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != q[j] {
				continue outer
			}
		}
		return true
	}
	return false
}

// Clear removes all history (and rewrites the journal empty).
func (h *History) Clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.visits = nil
	h.idx.reset()
	h.compactLocked()
}

func (h *History) close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.f != nil {
		_ = h.f.Sync() // the appended records survive a crash after close
		err := h.f.Close()
		h.f = nil
		return err
	}
	return nil
}
