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
	cache   map[string]bool
	cacheAt [2]uint64 // personal and ignored generations of the cache
}

const maxCheckCache = 50000

// NewChecker returns a checker over dicts (most preferred first).
// personal and ignored may be nil.
func NewChecker(dicts []LangDict, personal, ignored *WordSet) *Checker {
	return &Checker{dicts: dicts, personal: personal, ignored: ignored, cache: map[string]bool{}}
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
	if lang == "" || len(c.dicts) <= 1 {
		return c.dicts
	}
	ll := strings.ToLower(lang)
	var exact, prim []LangDict
	p := primaryLang(ll)
	for _, d := range c.dicts {
		for _, t := range d.Langs {
			lt := strings.ToLower(t)
			if lt == ll {
				exact = append(exact, d)
				break
			}
			if primaryLang(lt) == p {
				prim = append(prim, d)
				break
			}
		}
	}
	if len(exact) > 0 {
		return exact
	}
	if len(prim) > 0 {
		return prim
	}
	return c.dicts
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
	key := lang + "\x00" + word
	pg, ig := c.personal.Gen(), c.ignored.Gen()
	c.mu.Lock()
	if c.cacheAt != [2]uint64{pg, ig} {
		c.cache = map[string]bool{}
		c.cacheAt = [2]uint64{pg, ig}
	}
	v, ok := c.cache[key]
	c.mu.Unlock()
	if ok {
		return v
	}
	v = c.check(word, lang)
	c.mu.Lock()
	if len(c.cache) >= maxCheckCache {
		c.cache = map[string]bool{}
	}
	c.cache[key] = v
	c.mu.Unlock()
	return v
}

func (c *Checker) check(word, lang string) bool {
	ds := c.dictsFor(lang)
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
