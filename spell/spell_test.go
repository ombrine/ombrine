package spell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAff = `SET UTF-8
TRY esianrtolcdugmphbyfvkwz'
KEY qwertyuiop|asdfghjkl|zxcvbnm
WORDCHARS '
KEEPCASE K
NOSUGGEST !
FORBIDDENWORD X
REP 2
REP f ph
REP alot a_lot
MAP 1
MAP eéè

PFX U Y 1
PFX U 0 un .

SFX S Y 3
SFX S y ies [^aeiou]y
SFX S 0 s [aeiou]y
SFX S 0 s [^y]

SFX D Y 3
SFX D 0 d e
SFX D y ied [^aeiou]y
SFX D 0 ed [^ey]
`

const testDic = `12
hello
world/S
try/SD
happy/U
phone/S
Paris
NASA
iPod/K
shit/!
café/S
a lot
foo/X
`

func testDict(t testing.TB) *Dict {
	d, err := Load([]byte(testAff), []byte(testDic))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCheckBasics(t *testing.T) {
	d := testDict(t)
	good := []string{"hello", "Hello", "HELLO", "worlds", "tries", "tried", "unhappy", "Unhappy", "UNHAPPY", "Paris", "PARIS", "NASA", "iPod", "cafés", "Cafés", "CAFÉS", "phones", "hello."}
	bad := []string{"helo", "world's", "trys", "paris", "Nasa", "nasa", "IPOD", "Ipod", "foo", "Foo", "unworld", "wordl"}
	for _, w := range good {
		if !d.Check(w) {
			t.Errorf("Check(%q) = false, want true", w)
		}
	}
	for _, w := range bad {
		if d.Check(w) {
			t.Errorf("Check(%q) = true, want false", w)
		}
	}
}

func TestSuggestBasics(t *testing.T) {
	d := testDict(t)
	cases := []struct{ in, want string }{
		{"helo", "hello"}, {"wrold", "world"}, {"fone", "phone"}, {"alot", "a lot"},
		{"cafe", "café"}, {"Helo", "Hello"}, {"HELO", "HELLO"}, {"paris", "Paris"}, {"nasa", "NASA"},
		{"worldd", "world"}, {"hrllo", "hello"},
	}
	for _, c := range cases {
		got := d.Suggest(c.in, 5)
		if len(got) == 0 || got[0] != c.want {
			t.Errorf("Suggest(%q) = %q, want %q first", c.in, got, c.want)
		}
	}
	// NOSUGGEST words are never suggested
	for _, s := range d.Suggest("shiy", 10) {
		if s == "shit" {
			t.Errorf("suggested a NOSUGGEST word")
		}
	}
	// forbidden words are never suggested
	for _, s := range d.Suggest("fooo", 10) {
		if s == "foo" {
			t.Errorf("suggested a forbidden word")
		}
	}
}

func TestFlagTypes(t *testing.T) {
	for _, c := range []struct{ aff, dic string }{
		{"FLAG long\nSFX Aa Y 1\nSFX Aa 0 s .\n", "1\nword/AaBb\n"},
		{"FLAG num\nSFX 101 Y 1\nSFX 101 0 s .\n", "1\nword/7,101\n"},
		{"FLAG UTF-8\nSFX Ü Y 1\nSFX Ü 0 s .\n", "1\nword/Üß\n"},
		{"AF 1\nAF S\nSFX S Y 1\nSFX S 0 s .\n", "1\nword/1\n"},
	} {
		d, err := Load([]byte(c.aff), []byte(c.dic))
		if err != nil {
			t.Fatal(err)
		}
		if !d.Check("words") || d.Check("wordz") {
			t.Errorf("flag aff %q: words=%v wordz=%v", c.aff, d.Check("words"), d.Check("wordz"))
		}
	}
}

func TestCompoundBasics(t *testing.T) {
	aff := "COMPOUNDFLAG Y\nCOMPOUNDMIN 3\nCHECKCOMPOUNDDUP\n"
	dic := "3\nfoo/Y\nbar/Y\nbaz\n"
	d, _ := Load([]byte(aff), []byte(dic))
	for w, want := range map[string]bool{"foobar": true, "barfoo": true, "foobarfoo": true, "foofoo": false, "foobaz": false, "fooba": false} {
		if d.Check(w) != want {
			t.Errorf("Check(%q) = %v", w, !want)
		}
	}
}

func TestWords(t *testing.T) {
	text := "Hello wrold, visit https://example.com/pathh or mail me@exampel.org; NASA's R2D2 snake_case don’t l'homme 中文 e-mail"
	var got []string
	for _, r := range Words(text) {
		got = append(got, text[r.Start:r.End])
	}
	want := []string{"Hello", "wrold", "visit", "or", "mail", "don’t", "l'homme", "e", "mail"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("Words = %q, want %q", got, want)
	}
}

func TestChecker(t *testing.T) {
	d := testDict(t)
	pers, ign := NewWordSet(), NewWordSet()
	c := NewChecker([]LangDict{{Lang: "en-US", Langs: []string{"en-US"}, Dict: d}}, pers, ign)
	text := "helo world, I said helo to Zorglub."
	ms := c.Misspelled(text, "en")
	var got []string
	for _, r := range ms {
		got = append(got, text[r.Start:r.End])
	}
	if strings.Join(got, "|") != "helo|I|said|helo|to|Zorglub" {
		t.Errorf("misspelled = %q", got)
	}
	pers.Add("zorglub")
	ign.Add("said")
	if !c.Check("Zorglub", "") || !c.Check("ZORGLUB", "") || !c.Check("said", "") {
		t.Errorf("user words not accepted")
	}
	if ValidUserWord("two words") || ValidUserWord(strings.Repeat("x", 100)) || !ValidUserWord("ok") {
		t.Errorf("ValidUserWord")
	}
}

func TestCatalog(t *testing.T) {
	for tag, id := range map[string]string{"en-US": "en_US", "en": "en_US", "en-GB": "en_GB", "fr-CA": "fr", "fr": "fr", "de": "de_DE_frami", "de-AT": "de_AT_frami", "pt": "pt_BR", "pt_PT": "pt_PT", "es-MX": "es_MX", "xx": ""} {
		e := CatalogFor(tag)
		got := ""
		if e != nil {
			got = e.ID
		}
		if got != id {
			t.Errorf("CatalogFor(%q) = %q, want %q", tag, got, id)
		}
	}
	seen := map[string]bool{}
	for _, e := range Catalog {
		if seen[e.ID] || len(e.Locales) == 0 || len(e.Aff.SHA256) != 64 || len(e.Dic.SHA256) != 64 || e.License == "" {
			t.Errorf("bad catalog entry %+v", e)
		}
		if e.Dic.Size > int64(DefaultLimits.MaxDicBytes) || e.Aff.Size > int64(DefaultLimits.MaxAffBytes) {
			t.Errorf("%s exceeds the limits", e.ID)
		}
		seen[e.ID] = true
	}
	if l := DefaultLanguages([]string{"xx-YY", "fr-BE", "en-US"}); len(l) != 1 || l[0] != "fr" {
		t.Errorf("DefaultLanguages = %q", l)
	}
}

// withTestCatalog replaces the catalog by one entry serving "tt" whose
// files are testAff/testDic.
func withTestCatalog(t *testing.T) {
	old := Catalog
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	Catalog = []CatalogEntry{{ID: "tt_TT", Name: "Test", Locales: []string{"tt-TT", "tt"},
		Aff: CatalogFile{"tt/tt_TT.aff", int64(len(testAff)), sum(testAff)},
		Dic: CatalogFile{"tt/tt_TT.dic", int64(len(testDic)), sum(testDic)}, License: "CC0-1.0"}}
	t.Cleanup(func() { Catalog = old })
}

func waitReady(t *testing.T, m *Manager) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.Checker() != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("dictionary not ready: %+v", m.Status())
}

func TestManagerDownloadVerifyPersist(t *testing.T) {
	withTestCatalog(t)
	dir := t.TempDir()
	var mu sync.Mutex
	fetched := 0
	fetch := func(ctx context.Context, url string, max int64) ([]byte, error) {
		mu.Lock()
		fetched++
		mu.Unlock()
		switch {
		case strings.HasSuffix(url, "tt/tt_TT.aff"):
			return []byte(testAff), nil
		case strings.HasSuffix(url, "tt/tt_TT.dic"):
			return []byte(testDic), nil
		}
		return nil, errors.New("404")
	}
	m := NewManager(ManagerConfig{Dir: dir, Fetch: fetch})
	m.Configure(true, []string{"tt-TT"})
	waitReady(t, m)
	if got := m.Misspelled("helo world", "tt"); len(got) != 1 || got[0] != [2]int{0, 4} {
		t.Errorf("Misspelled = %v", got)
	}
	if s := m.Suggest("helo", "", 3); len(s) == 0 || s[0] != "hello" {
		t.Errorf("Suggest = %q", s)
	}
	gen := m.Generation()
	if !m.AddWord("zorglub") || m.Generation() == gen {
		t.Errorf("AddWord")
	}
	b, _ := os.ReadFile(filepath.Join(dir, personalFile))
	if string(b) != "zorglub\n" {
		t.Errorf("personal file = %q", b)
	}
	// a second manager loads from the profile without downloading
	m2 := NewManager(ManagerConfig{Dir: dir, Fetch: func(context.Context, string, int64) ([]byte, error) {
		return nil, errors.New("no network")
	}})
	m2.Configure(true, []string{"tt"})
	waitReady(t, m2)
	if !m2.Checker().Check("Zorglub", "") {
		t.Errorf("personal dictionary not reloaded")
	}
	if st := m2.Status(); len(st) != 1 || st[0].Source != "profile" {
		t.Errorf("status = %+v", st)
	}
	// a tampered file is not used
	os.WriteFile(filepath.Join(dir, "Dictionaries", "tt_TT.dic"), []byte("1\nevil\n"), 0o600)
	m3 := NewManager(ManagerConfig{Dir: dir})
	m3.Configure(true, []string{"tt"})
	time.Sleep(50 * time.Millisecond)
	if m3.Checker() != nil {
		t.Errorf("tampered dictionary loaded")
	}
	m.Configure(false, []string{"tt"})
	if m.Checker() != nil || m.Misspelled("helo", "") != nil {
		t.Errorf("disabled manager still checks")
	}
}

func TestManagerPrivate(t *testing.T) {
	withTestCatalog(t)
	fetch := func(ctx context.Context, url string, max int64) ([]byte, error) {
		if strings.HasSuffix(url, ".aff") {
			return []byte(testAff), nil
		}
		return []byte(testDic), nil
	}
	m := NewManager(ManagerConfig{Fetch: fetch})
	m.Configure(true, []string{"tt"})
	waitReady(t, m)
	m.AddWord("zorglub")
	if !m.HasWord("zorglub") {
		t.Errorf("word not kept in memory")
	}
	// bad checksum: rejected
	bad := NewManager(ManagerConfig{Fetch: func(context.Context, string, int64) ([]byte, error) { return []byte("x"), nil }})
	bad.Configure(true, []string{"tt"})
	time.Sleep(50 * time.Millisecond)
	if bad.Checker() != nil {
		t.Errorf("unverified download accepted")
	}
	if st := bad.Status(); len(st) != 1 || st[0].State != LangFailed {
		t.Errorf("status = %+v", st)
	}
}

func TestLimitsAndHostile(t *testing.T) {
	// hostile inputs must load or fail quickly, never panic or hang
	inputs := []struct{ aff, dic string }{
		{"SFX A Y 99999999\n", "1\nx/A\n"},
		{"PFX A Y 1\nPFX A 0 " + strings.Repeat("a", 5000) + " [[[[\n", "1\nb/A\n"},
		{"FLAG num\nSFX 0 Y 1\n", "1\nw/0,-1,99999999\n"},
		{"COMPOUNDFLAG A\nCOMPOUNDMIN 1\n", "3\na/A\naa/A\naaa/A\n"},
		{"COMPOUNDRULE 1\nCOMPOUNDRULE A*B*A*B*A*\nCOMPOUNDMIN 1\n", "2\na/A\nb/B\n"},
		{"ICONV 1\nICONV a aaaaaaaaaaaaaaaa\n", "1\na\n"},
		{"BREAK 2\nBREAK -\nBREAK --\n", "1\na\n"},
		{"SET x-unknown\n", "1\na\n"},
	}
	for _, in := range inputs {
		d, err := Load([]byte(in.aff), []byte(in.dic))
		if err != nil {
			continue
		}
		start := time.Now()
		d.Check(strings.Repeat("a", 90))
		d.Check(strings.Repeat("ab", 40))
		d.Check(strings.Repeat("a-", 40))
		d.Suggest(strings.Repeat("a", 30), 5)
		if el := time.Since(start); el > 2*time.Second {
			t.Errorf("aff %q: took %v", in.aff, el)
		}
	}
	lim := DefaultLimits
	lim.MaxWords = 2
	if _, err := LoadLimits([]byte(""), []byte("3\na\nb\nc\n"), lim); err != ErrTooLarge {
		t.Errorf("MaxWords not enforced: %v", err)
	}
}

func BenchmarkCheck(b *testing.B) {
	d := testDict(b)
	words := []string{"hello", "worlds", "Unhappy", "helo", "cafés"}
	for i := 0; i < b.N; i++ {
		d.Check(words[i%len(words)])
	}
}
