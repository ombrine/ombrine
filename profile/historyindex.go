package profile

import (
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// In-memory URL index of the history for address-bar suggestions
// (History.Suggest), in the spirit of Chromium's InMemoryURLIndex: one
// entry per URL with its visit count, typed count and most recent visit
// times, and a word index (the lower-cased words of the URL and title →
// entries) searched by word prefix. A query takes the most selective
// term's word-prefix candidates, verifies every term as a substring of
// the URL or title and ranks the matches by match quality (host prefix >
// word start > mid-word; URL over title) times frecency (visit count and
// recency of the sampled visits, typed URLs boosted, as in Firefox's
// frecency and Chromium's HistoryQuickProvider). Maintained
// incrementally under History.mu; postings left stale by deletions and
// title changes are filtered at query time and the word index is rebuilt
// when they pile up.

const (
	maxSampledVisits = 10              // recent visit times kept per URL for frecency
	maxPendingTyped  = 32              // typed URLs waiting for their visit
	pendingTypedTTL  = 2 * time.Minute // how long a typed URL waits for its visit
	maxSuggestQuery  = 512             // bytes of query considered
	maxQueryTerms    = 8
	maxIndexedWords  = 64 // words indexed per URL (URL + title)
	maxWordLen       = 48 // longer words are indexed by their prefix
)

// Suggestion is one ranked history match for address-bar input.
type Suggestion struct {
	URL       string
	Title     string
	Visits    int
	Typed     int
	LastVisit time.Time
	Score     float64
	// Inline reports that the query is a prefix of the URL without its
	// scheme and "www.", so the URL may be completed inline.
	Inline bool
}

type urlEntry struct {
	url, title string
	lowURL     string // lower-cased URL without the scheme ("https://")
	lowTitle   string
	hostEnd    int // end of the host in lowURL
	visits     int
	typed      int
	recent     [maxSampledVisits]int64 // Unix ms, newest first (0: none)
	fcache     float64                 // frecencyWeight at hour fhour
	fhour      int64                   // 0: fcache invalid
}

type urlIndex struct {
	byURL    map[string]int32
	ents     []*urlEntry // nil: deleted
	words    map[string][]int32
	sorted   []string // sorted words of the index
	unsorted []string // words added since the last sort
	stale    int      // postings that may no longer match their entry
	dead     int      // nil entries
	pending  map[string]time.Time
	recent   map[string]time.Time // every typed URL of the last pendingTypedTTL (redirect sources)
	mark     []uint32
	markGen  uint32
}

func (x *urlIndex) reset() {
	pending, recent := x.pending, x.recent
	*x = urlIndex{pending: pending, recent: recent}
}

// lowerURL returns the lower-cased URL without its scheme and the end of
// its host.
func lowerURL(u string) (string, int) {
	s := strings.ToLower(u)
	if i := strings.Index(s, "://"); i > 0 && i < 12 {
		s = s[i+3:]
	} else if strings.HasPrefix(s, "file:") {
		s = s[5:]
	}
	end := strings.IndexAny(s, "/?#")
	if end < 0 {
		end = len(s)
	}
	return s, end
}

// URLHost returns the lower-cased host of u ("" if none).
func URLHost(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(p.Hostname()), ".")
}

func (x *urlIndex) entry(u string) *urlEntry {
	if i, ok := x.byURL[u]; ok {
		return x.ents[i]
	}
	return nil
}

func (x *urlIndex) addVisit(v Visit) {
	if x.byURL == nil {
		x.byURL = map[string]int32{}
		x.words = map[string][]int32{}
	}
	ms := v.Time.UnixMilli()
	e := x.entry(v.URL)
	if e == nil {
		low, he := lowerURL(v.URL)
		e = &urlEntry{url: v.URL, lowURL: low, hostEnd: he}
		id := int32(len(x.ents))
		x.ents = append(x.ents, e)
		x.byURL[v.URL] = id
		x.indexWords(id, low, maxIndexedWords)
	}
	e.visits++
	e.fhour = 0
	// keep the newest visit times, newest first
	for i := range e.recent {
		if ms >= e.recent[i] {
			copy(e.recent[i+1:], e.recent[i:len(e.recent)-1])
			e.recent[i] = ms
			break
		}
	}
	if v.Title != "" && v.Title != e.title && ms >= e.recent[0] {
		x.setEntryTitle(e, v.Title)
	}
}

func (x *urlIndex) setTitle(u, title string) {
	if e := x.entry(u); e != nil && e.title != title {
		x.setEntryTitle(e, title)
	}
}

func (x *urlIndex) setEntryTitle(e *urlEntry, title string) {
	if e.title != "" {
		x.stale++ // the old title's words keep pointing at e
	}
	e.title = title
	e.lowTitle = strings.ToLower(title)
	if x.stale > len(x.ents)/2+1000 {
		x.rebuild()
		return
	}
	x.indexWords(x.byURL[e.url], e.lowTitle, maxIndexedWords/2)
}

// dropVisit undoes addVisit for a removed visit.
func (x *urlIndex) dropVisit(v Visit) {
	i, ok := x.byURL[v.URL]
	if !ok {
		return
	}
	e := x.ents[i]
	e.visits--
	e.fhour = 0
	ms := v.Time.UnixMilli()
	for k := range e.recent {
		if e.recent[k] == ms {
			copy(e.recent[k:], e.recent[k+1:])
			e.recent[len(e.recent)-1] = 0
			break
		}
	}
	if e.visits <= 0 {
		delete(x.byURL, v.URL)
		x.ents[i] = nil
		x.dead++
		x.stale++
		if x.dead > len(x.ents)/2+1000 || x.stale > len(x.ents)/2+1000 {
			x.rebuild()
		}
	}
}

// markTyped counts a typed navigation to u; it reports whether the count
// changed now (else u waits for its visit).
func (x *urlIndex) markTyped(u string, now time.Time) bool {
	x.recent = rememberTyped(x.recent, u, now)
	if e := x.entry(u); e != nil {
		e.typed++
		e.fhour = 0
		return true
	}
	x.pending = rememberTyped(x.pending, u, now)
	return false
}

// rememberTyped adds u to a bounded map of recently typed URLs, dropping
// expired entries (and older ones when it is full).
func rememberTyped(m map[string]time.Time, u string, now time.Time) map[string]time.Time {
	if m == nil {
		m = map[string]time.Time{}
	}
	for k, t := range m {
		if now.Sub(t) > pendingTypedTTL || len(m) >= maxPendingTyped {
			delete(m, k)
		}
	}
	m[u] = now
	return m
}

// takeRecentTyped reports (once) whether u was typed within
// pendingTypedTTL before t: the source of a redirect chain whose
// destination is being visited (History.AddRedirected).
func (x *urlIndex) takeRecentTyped(u string, t time.Time) bool {
	tt, ok := x.recent[u]
	if !ok {
		return false
	}
	delete(x.recent, u)
	delete(x.pending, u)
	return t.Sub(tt) <= pendingTypedTTL
}

// takePendingTyped applies a typed mark that waited for the visit of u.
func (x *urlIndex) takePendingTyped(u string, t time.Time) bool {
	pt, ok := x.pending[u]
	if !ok {
		return false
	}
	delete(x.pending, u)
	if t.Sub(pt) > pendingTypedTTL {
		return false
	}
	if e := x.entry(u); e != nil {
		e.typed++
		e.fhour = 0
		return true
	}
	return false
}

// setTyped replays a "y" journal record.
func (x *urlIndex) setTyped(u string, n int) {
	e := x.entry(u)
	if e == nil {
		return
	}
	if n > 0 {
		e.typed = min(n, 1<<20)
	} else if e.typed < 1<<20 {
		e.typed++
	}
	e.fhour = 0
}

func (x *urlIndex) eachTyped(fn func(u string, n int)) {
	for _, e := range x.ents {
		if e != nil && e.typed > 0 {
			fn(e.url, e.typed)
		}
	}
}

// splitWords calls fn for each word (maximal run of letters and digits)
// of the lower-case s, at most limit words.
func splitWords(s string, limit int, fn func(w string, start int)) {
	n := 0
	start := -1
	for i, r := range s {
		alnum := r < utf8.RuneSelf && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9') ||
			r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
		if alnum {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			fn(s[start:i], start)
			start = -1
			if n++; n >= limit {
				return
			}
		}
	}
	if start >= 0 {
		fn(s[start:], start)
	}
}

func clipWord(w string) string {
	if len(w) <= maxWordLen {
		return w
	}
	w = w[:maxWordLen]
	for len(w) > 0 && !utf8.ValidString(w) {
		w = w[:len(w)-1]
	}
	return w
}

func (x *urlIndex) indexWords(id int32, s string, limit int) {
	splitWords(s, limit, func(w string, _ int) {
		w = clipWord(w)
		ids, ok := x.words[w]
		if !ok {
			// a new string, not a substring of the URL or title
			w = strings.Clone(w)
			x.unsorted = append(x.unsorted, w)
		} else if len(ids) > 0 && ids[len(ids)-1] == id {
			return
		}
		x.words[w] = append(ids, id)
	})
}

// rebuild recreates the word index from the live entries (drops stale
// postings and deleted entries).
func (x *urlIndex) rebuild() {
	live := make([]*urlEntry, 0, len(x.ents)-x.dead)
	for _, e := range x.ents {
		if e != nil {
			live = append(live, e)
		}
	}
	x.ents = live
	x.byURL = make(map[string]int32, len(live))
	x.words = make(map[string][]int32, len(x.words))
	x.sorted, x.unsorted = nil, nil
	x.stale, x.dead = 0, 0
	for i, e := range live {
		x.byURL[e.url] = int32(i)
		x.indexWords(int32(i), e.lowURL, maxIndexedWords)
		x.indexWords(int32(i), e.lowTitle, maxIndexedWords/2)
	}
}

// sortWords merges the words added since the last query into sorted.
func (x *urlIndex) sortWords() {
	if len(x.unsorted) == 0 {
		return
	}
	sort.Strings(x.unsorted)
	if len(x.sorted) == 0 {
		x.sorted, x.unsorted = x.unsorted, nil
		return
	}
	out := make([]string, 0, len(x.sorted)+len(x.unsorted))
	a, b := x.sorted, x.unsorted
	for len(a) > 0 && len(b) > 0 {
		if a[0] <= b[0] {
			out, a = append(out, a[0]), a[1:]
		} else {
			out, b = append(out, b[0]), b[1:]
		}
	}
	out = append(append(out, a...), b...)
	x.sorted, x.unsorted = out, nil
}

// queryTerms splits a query into lower-case terms; a leading scheme and
// "www." are dropped (they are not part of lowURL).
func queryTerms(q string) []string {
	if len(q) > maxSuggestQuery {
		q = q[:maxSuggestQuery]
	}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, p := range []string{"https://", "http://", "file://"} {
		if strings.HasPrefix(q, p) {
			q = q[len(p):]
			break
		}
	}
	terms := strings.Fields(q)
	if len(terms) > maxQueryTerms {
		terms = terms[:maxQueryTerms]
	}
	return terms
}

// firstWord returns the first word of term ("" if it has none).
func firstWord(term string) string {
	w := ""
	splitWords(term, 1, func(s string, _ int) { w = s })
	return clipWord(w)
}

func isWordStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return !(unicode.IsLetter(r) || unicode.IsDigit(r))
}

// termQuality scores where term occurs in e (0: nowhere).
func termQuality(e *urlEntry, term string) float64 {
	best := 0.0
	u := e.lowURL
	host := u[:e.hostEnd]
	switch {
	case strings.HasPrefix(u, term):
		return 10
	case strings.HasPrefix(host, "www.") && strings.HasPrefix(u[4:], term):
		return 10
	}
	for off, n := 0, 0; n < 8; n++ {
		i := strings.Index(u[off:], term)
		if i < 0 {
			break
		}
		i += off
		q := 2.0
		if isWordStart(u, i) {
			q = 4
			if i < e.hostEnd {
				q = 6
			}
		}
		best = max(best, q)
		if q >= 6 {
			break
		}
		off = i + 1
	}
	t := e.lowTitle
	for off, n := 0, 0; n < 8 && best < 5; n++ {
		i := strings.Index(t[off:], term)
		if i < 0 {
			break
		}
		i += off
		q := 1.5
		if isWordStart(t, i) {
			q = 5
		}
		best = max(best, q)
		off = i + 1
	}
	return best
}

// frecency combines e's visit count, typed count and the age of its
// sampled visits.
func frecency(e *urlEntry, nowMs int64) float64 {
	pts, n := 0.0, 0
	for _, ms := range e.recent {
		if ms == 0 {
			break
		}
		days := float64(nowMs-ms) / 86400e3
		switch {
		case days < 4:
			pts += 100
		case days < 14:
			pts += 70
		case days < 31:
			pts += 50
		case days < 90:
			pts += 30
		default:
			pts += 10
		}
		n++
	}
	if n == 0 {
		return 0
	}
	f := float64(e.visits) * pts / float64(n)
	if e.typed > 0 {
		f *= 2 + math.Min(float64(e.typed), 20)/10
	}
	return f
}

// frecencyWeight is the factor frecency contributes to a score,
// recomputed at most once an hour (the recency buckets are days wide) or
// after the entry changed.
func frecencyWeight(e *urlEntry, nowMs int64) float64 {
	hour := nowMs/3600e3 + 1
	if e.fhour != hour {
		e.fcache = 1 + math.Log2(1+frecency(e, nowMs)/50)
		e.fhour = hour
	}
	return e.fcache
}

// inlineable reports whether q (lower case) is a prefix of e's URL
// without scheme and "www.".
func inlineable(e *urlEntry, q string) bool {
	if q == "" {
		return false
	}
	u := e.lowURL
	if strings.HasPrefix(u, q) {
		return true
	}
	return strings.HasPrefix(u, "www.") && strings.HasPrefix(u[4:], q)
}

// suggest returns the n best matches for q.
func (x *urlIndex) suggest(q string, n int, now time.Time) []Suggestion {
	terms := queryTerms(q)
	if len(terms) == 0 || n <= 0 || len(x.ents) == 0 {
		return nil
	}
	if x.stale > len(x.ents)/2+1000 {
		x.rebuild()
	}
	x.sortWords()
	// candidates: entries with a word starting with the most selective
	// term's first word
	gen := ""
	for _, t := range terms {
		if w := firstWord(t); len(w) > len(gen) {
			gen = w
		}
	}
	if gen == "" {
		return nil
	}
	if len(x.mark) < len(x.ents) {
		x.mark = make([]uint32, len(x.ents)+len(x.ents)/4+16)
		x.markGen = 0
	}
	x.markGen++
	if x.markGen == 0 {
		clear(x.mark)
		x.markGen = 1
	}
	nowMs := now.UnixMilli()
	whole := strings.Join(terms, " ")
	var top []Suggestion
	consider := func(id int32) {
		if int(id) >= len(x.ents) || x.mark[id] == x.markGen {
			return
		}
		x.mark[id] = x.markGen
		e := x.ents[id]
		if e == nil {
			return
		}
		fw := frecencyWeight(e, nowMs)
		if len(top) == n && 12*fw <= top[n-1].Score {
			return // cannot make the list even with the best match quality
		}
		mq := 0.0
		for _, t := range terms {
			tq := termQuality(e, t)
			if tq == 0 {
				return
			}
			mq += tq
		}
		mq /= float64(len(terms))
		inl := len(terms) == 1 && inlineable(e, whole)
		if inl {
			mq += 2
		}
		score := mq * fw
		// shorter URLs first among equals (the site root before its pages)
		score -= math.Min(float64(len(e.lowURL)-e.hostEnd), 200) / 2000
		if len(top) == n && score <= top[n-1].Score {
			return
		}
		s := Suggestion{URL: e.url, Title: e.title, Visits: e.visits, Typed: e.typed,
			LastVisit: time.UnixMilli(e.recent[0]), Score: score, Inline: inl}
		i := sort.Search(len(top), func(i int) bool { return top[i].Score < score })
		if len(top) < n {
			top = append(top, Suggestion{})
		}
		copy(top[i+1:], top[i:len(top)-1])
		top[i] = s
	}
	scan := func(words []string, sorted bool) {
		i := 0
		if sorted {
			i = sort.SearchStrings(words, gen)
		}
		for ; i < len(words); i++ {
			w := words[i]
			if !strings.HasPrefix(w, gen) {
				if sorted {
					break
				}
				continue
			}
			for _, id := range x.words[w] {
				consider(id)
			}
		}
	}
	scan(x.sorted, true)
	return top
}

// Suggest returns up to n history entries matching address-bar input q,
// best first. Every whitespace-separated term of q must occur in the URL
// or title, and the most selective term must start a word of either.
func (h *History) Suggest(q string, n int) []Suggestion {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.idx.suggest(q, n, time.Now())
}

// URLInfo returns the visit and typed counts of url.
func (h *History) URLInfo(u string) (visits, typed int, last time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.idx.entry(u)
	if e == nil {
		return 0, 0, time.Time{}
	}
	return e.visits, e.typed, time.UnixMilli(e.recent[0])
}

// TitleOf returns the latest known title of url ("" if none).
func (h *History) TitleOf(u string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if e := h.idx.entry(u); e != nil {
		return e.title
	}
	return ""
}

// MatchScore scores address-bar input q against a URL and title that are
// not (necessarily) in the history index — bookmarks, open tabs — with the
// match-quality rules of Suggest and no frecency (a score comparable to
// Suggest's for a URL visited once, long ago). ok is false unless every
// term occurs and one starts a word; inline reports that q is a prefix of
// the URL without scheme and "www.".
func MatchScore(u, title, q string) (score float64, inline, ok bool) {
	terms := queryTerms(q)
	if len(terms) == 0 {
		return 0, false, false
	}
	low, he := lowerURL(u)
	e := &urlEntry{url: u, lowURL: low, hostEnd: he, lowTitle: strings.ToLower(clipRunesBytes(title, maxHistoryTitle))}
	word := false
	for _, t := range terms {
		tq := termQuality(e, t)
		if tq == 0 {
			return 0, false, false
		}
		if tq >= 4 {
			word = true
		}
		score += tq
	}
	if !word {
		return 0, false, false
	}
	score /= float64(len(terms))
	inline = len(terms) == 1 && inlineable(e, terms[0])
	if inline {
		score += 2
	}
	return score, inline, true
}

func clipRunesBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return truncTitle(s[:n])
}

// maxTopSites bounds TopSites.
const maxTopSites = 32

// TopSite is one most-visited site (the new tab page's shortcut tiles).
type TopSite struct {
	URL   string
	Title string
	Score float64
}

// TopSites returns up to n of the most visited http(s) sites, best first,
// like Chromium's most-visited tiles: history entries are grouped by host
// (without "www."), a host scores the frecency of all its entries, and its
// tile opens the site root when it was visited, else the host's most
// frecent page.
func (h *History) TopSites(n int) []TopSite {
	n = min(n, maxTopSites)
	if n <= 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	nowMs := time.Now().UnixMilli()
	type site struct {
		best, root *urlEntry
		bestF      float64
		score      float64
	}
	sites := map[string]*site{}
	for _, e := range h.idx.ents {
		if e == nil || !(strings.HasPrefix(e.url, "https://") || strings.HasPrefix(e.url, "http://")) {
			continue
		}
		host := strings.TrimPrefix(e.lowURL[:e.hostEnd], "www.")
		if host == "" {
			continue
		}
		f := frecency(e, nowMs)
		if f <= 0 {
			continue
		}
		s := sites[host]
		if s == nil { // at most one per entry: bounded by MaxHistoryVisits
			s = &site{}
			sites[host] = s
		}
		s.score += f
		if f > s.bestF {
			s.best, s.bestF = e, f
		}
		if e.hostEnd >= len(e.lowURL)-1 {
			s.root = e // "host" or "host/"
		}
	}
	out := make([]TopSite, 0, min(n, len(sites)))
	for _, s := range sites {
		e := s.best
		if s.root != nil {
			e = s.root
		}
		ts := TopSite{URL: e.url, Title: e.title, Score: s.score}
		if ts.Title == "" {
			ts.Title = s.best.title
		}
		i := sort.Search(len(out), func(i int) bool { return out[i].Score < ts.Score || out[i].Score == ts.Score && out[i].URL > ts.URL })
		if i >= n {
			continue
		}
		if len(out) < n {
			out = append(out, TopSite{})
		}
		copy(out[i+1:], out[i:len(out)-1])
		out[i] = ts
	}
	return out
}
