package spell

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// WordSet is a goroutine-safe set of user words (the personal
// dictionary or the session's ignored words).
type WordSet struct {
	mu    sync.RWMutex
	words map[string]bool
	gen   uint64
}

// MaxUserWords and MaxUserWordBytes bound a WordSet (Chromium's custom
// dictionary limits are 50000 words of at most 99 bytes).
const (
	MaxUserWords     = 50000
	MaxUserWordBytes = 99
)

func NewWordSet() *WordSet { return &WordSet{words: map[string]bool{}} }

// ValidUserWord reports whether w may be added: non-empty, at most
// MaxUserWordBytes, valid UTF-8, no whitespace.
func ValidUserWord(w string) bool {
	if w == "" || len(w) > MaxUserWordBytes || !utf8.ValidString(w) || strings.TrimSpace(w) != w {
		return false
	}
	for _, r := range w {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return false
		}
	}
	return true
}

// Add adds w; false if invalid, present or the set is full.
func (s *WordSet) Add(w string) bool {
	if !ValidUserWord(w) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.words[w] || len(s.words) >= MaxUserWords {
		return false
	}
	s.words[w] = true
	s.gen++
	return true
}

// Remove removes w.
func (s *WordSet) Remove(w string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.words[w] {
		return false
	}
	delete(s.words, w)
	s.gen++
	return true
}

// Has reports whether w, or its lowercase form ("Foo" for an added
// "foo", as in Hunspell), is in the set.
func (s *WordSet) Has(w string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.words) == 0 {
		return false
	}
	if s.words[w] {
		return true
	}
	if l := strings.ToLower(w); l != w && s.words[l] {
		return true
	}
	return false
}

// List returns the words, sorted.
func (s *WordSet) List() []string {
	s.mu.RLock()
	out := make([]string, 0, len(s.words))
	for w := range s.words {
		out = append(out, w)
	}
	s.mu.RUnlock()
	sortStrings(out)
	return out
}

// Gen changes whenever the set changes.
func (s *WordSet) Gen() uint64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.gen
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// LangDict is a dictionary with the language tags it serves.
type LangDict struct {
	Lang  string   // primary BCP 47 tag ("en-US")
	Langs []string // all tags served
	Dict  *Dict
}

// Checker checks text against several dictionaries plus user words. A
// word is correct if any dictionary of the language accepts it. Safe for
// concurrent use.
type Checker struct {
	dicts    []LangDict
	personal *WordSet
	ignored  *WordSet

	mu      sync.Mutex
	cache   checkCache
	cacheAt [2]uint64 // personal and ignored generations of the cache
}

// Result-cache bounds. The cache is keyed by the selected dictionary set
// (a small index, never the page's lang string) and the word; it holds two
// generations (an approximate LRU: a hit in the old generation is
// promoted, the old one is dropped when the new one is full), so it never
// exceeds 2*maxCheckCache/2 entries or about maxCheckCacheBytes of keys.
// Words longer than maxCachedWord bytes are checked but not cached.
const (
	maxCheckCache      = 50000
	maxCheckCacheBytes = 4 << 20
	maxCachedWord      = 256
)

type checkCache struct {
	cur, old map[string]bool
	curBytes int
}

func (cc *checkCache) reset() { *cc = checkCache{} }

func (cc *checkCache) get(k string) (v, ok bool) {
	if v, ok = cc.cur[k]; ok {
		return v, true
	}
	if v, ok = cc.old[k]; ok {
		delete(cc.old, k)
		cc.put(k, v)
	}
	return v, ok
}

func (cc *checkCache) put(k string, v bool) {
	if cc.cur == nil {
		cc.cur = map[string]bool{}
	}
	if len(cc.cur) >= maxCheckCache/2 || cc.curBytes >= maxCheckCacheBytes/2 {
		cc.old, cc.cur, cc.curBytes = cc.cur, map[string]bool{}, 0
	}
	if _, ok := cc.cur[k]; !ok {
		cc.curBytes += len(k) + 48 // key plus map-entry overhead
	}
	cc.cur[k] = v
}

// bytes returns the approximate memory held by the cache keys.
func (cc *checkCache) bytes() int {
	n := cc.curBytes
	for k := range cc.old {
		n += len(k) + 48
	}
	return n
}

// NewChecker returns a checker over dicts (most preferred first).
// personal and ignored may be nil.
func NewChecker(dicts []LangDict, personal, ignored *WordSet) *Checker {
	return &Checker{dicts: dicts, personal: personal, ignored: ignored}
}

// MaxLangTag bounds a language tag accepted from documents (BCP 47's
// longest registered well-formed tags fit; RFC 5646 section 4.4.1
// recommends supporting at least 35 characters).
const MaxLangTag = 35

// NormalizeLang reduces a document language tag (the HTML lang
// attribute, page-controlled and unbounded) to what dictionary selection
// uses: the lowercase BCP 47 primary language subtag (2-3 letters) plus,
// when present, the region subtag ("en", "en-gb", "pt-br", "es-419").
// Script, variant, extension and private-use subtags are dropped. Tags
// that are not well formed, or longer than MaxLangTag, give "" (= the
// default dictionaries). Chromium never keys spell checking by the page's
// string either: it checks against the user's enabled dictionaries.
func NormalizeLang(tag string) string {
	if tag == "" || len(tag) > MaxLangTag {
		return ""
	}
	var parts [3]string
	n := 0
	start := 0
	for i := 0; i <= len(tag); i++ {
		if i < len(tag) {
			c := tag[i]
			if c != '-' && c != '_' {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
					return ""
				}
				continue
			}
		}
		if i == start || i-start > 8 {
			return "" // empty or over-long subtag: not well formed
		}
		if n < len(parts) {
			parts[n] = tag[start:i]
			n++
		}
		start = i + 1
	}
	prim := parts[0]
	if len(prim) < 2 || len(prim) > 3 || !isAlpha(prim) {
		return ""
	}
	out := strings.ToLower(prim)
	for _, p := range parts[1:n] {
		switch {
		case len(p) == 4 && isAlpha(p): // script: skip, region may follow
			continue
		case len(p) == 2 && isAlpha(p), len(p) == 3 && isDigit(p):
			return out + "-" + strings.ToLower(p)
		}
		break
	}
	return out
}

func isAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i] | 0x20
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

func isDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Langs returns the primary tags of the loaded dictionaries.
func (c *Checker) Langs() []string {
	out := make([]string, 0, len(c.dicts))
	for _, d := range c.dicts {
		out = append(out, d.Lang)
	}
	return out
}

// dictsFor returns the dictionaries for lang: those serving the exact
// tag, else the primary language, else all.
func (c *Checker) dictsFor(lang string) []LangDict {
	ds, _ := c.selectDicts(lang)
	return ds
}

// selectDicts returns the dictionaries for lang (normalized with
// NormalizeLang) and a short cache key naming that dictionary set.
func (c *Checker) selectDicts(lang string) ([]LangDict, string) {
	if len(c.dicts) <= 1 {
		return c.dicts, ""
	}
	ll := NormalizeLang(lang)
	if ll == "" {
		return c.dicts, ""
	}
	var exact, prim []LangDict
	var exactKey, primKey []byte
	p := primaryLang(ll)
	for i, d := range c.dicts {
		for _, t := range d.Langs {
			lt := NormalizeLang(t)
			if lt == ll {
				exact = append(exact, d)
				exactKey = append(exactKey, byte('A'+i%64))
				break
			}
			if primaryLang(lt) == p {
				prim = append(prim, d)
				primKey = append(primKey, byte('A'+i%64))
				break
			}
		}
	}
	if len(exact) > 0 {
		return exact, string(exactKey)
	}
	if len(prim) > 0 {
		return prim, string(primKey)
	}
	return c.dicts, ""
}

func primaryLang(t string) string {
	if i := strings.IndexAny(t, "-_"); i >= 0 {
		return t[:i]
	}
	return t
}

// Check reports whether word is correct in lang ("" = any dictionary).
func (c *Checker) Check(word, lang string) bool {
	if c == nil || len(c.dicts) == 0 {
		return true
	}
	if c.personal.Has(word) || c.ignored.Has(word) {
		return true
	}
	ds, set := c.selectDicts(lang)
	if len(word) > maxCachedWord {
		return c.check(word, ds)
	}
	key := set + "\x00" + word
	pg, ig := c.personal.Gen(), c.ignored.Gen()
	c.mu.Lock()
	if c.cacheAt != [2]uint64{pg, ig} {
		c.cache.reset()
		c.cacheAt = [2]uint64{pg, ig}
	}
	v, ok := c.cache.get(key)
	c.mu.Unlock()
	if ok {
		return v
	}
	v = c.check(word, ds)
	c.mu.Lock()
	c.cache.put(key, v)
	c.mu.Unlock()
	return v
}

func (c *Checker) check(word string, ds []LangDict) bool {
	for _, d := range ds {
		if d.Dict.Check(word) {
			return true
		}
	}
	// typographic apostrophes: dictionaries mostly list "don't"
	if strings.ContainsRune(word, '’') {
		w := strings.ReplaceAll(word, "’", "'")
		if c.personal.Has(w) || c.ignored.Has(w) {
			return true
		}
		for _, d := range ds {
			if d.Dict.Check(w) {
				return true
			}
		}
	} else if strings.ContainsRune(word, '\'') {
		w := strings.ReplaceAll(word, "'", "’")
		for _, d := range ds {
			if d.Dict.Check(w) {
				return true
			}
		}
	}
	return false
}

// Misspelled returns the misspelled words of text (see Words).
func (c *Checker) Misspelled(text, lang string) []Range {
	if c == nil || len(c.dicts) == 0 {
		return nil
	}
	var out []Range
	for _, r := range Words(text) {
		if !c.Check(text[r.Start:r.End], lang) {
			out = append(out, r)
		}
	}
	return out
}

// Suggest returns up to max corrections of word in lang, merging the
// suggestions of the language's dictionaries.
func (c *Checker) Suggest(word, lang string, max int) []string {
	if c == nil || max <= 0 {
		return nil
	}
	ds := c.dictsFor(lang)
	apos := strings.ContainsRune(word, '’')
	w := word
	if apos {
		w = strings.ReplaceAll(word, "’", "'")
	}
	var lists [][]string
	for _, d := range ds {
		lists = append(lists, d.Dict.Suggest(w, max))
	}
	// interleave: best of each dictionary first
	var out []string
	seen := map[string]bool{}
	for i := 0; len(out) < max; i++ {
		more := false
		for _, l := range lists {
			if i < len(l) {
				more = true
				s := l[i]
				if apos {
					s = strings.ReplaceAll(s, "'", "’")
				}
				if !seen[s] {
					seen[s] = true
					out = append(out, s)
					if len(out) >= max {
						break
					}
				}
			}
		}
		if !more {
			break
		}
	}
	return out
}
