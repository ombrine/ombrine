package spell

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// PS-1 (security review 3): the result cache was keyed by the page's raw
// lang attribute, so a long lang times many distinct words retained
// len(lang)*words bytes. The key must not depend on the lang string and
// the cache must be bounded in bytes.
func TestSec3LangCacheBounded(t *testing.T) {
	d := testDict(t)
	c := NewChecker([]LangDict{
		{Lang: "en-US", Langs: []string{"en-US"}, Dict: d},
		{Lang: "en-GB", Langs: []string{"en-GB"}, Dict: d},
	}, nil, nil)
	var sb strings.Builder
	for i := 0; i < 2000; i++ {
		sb.WriteString("w")
		sb.WriteString(strconv.FormatInt(int64(i), 36))
		sb.WriteByte(' ')
	}
	text := sb.String()
	lang := "en-" + strings.Repeat("x", 16<<10)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	c.Misspelled(text, lang)
	runtime.GC()
	runtime.ReadMemStats(&m1)
	grew := int64(m1.HeapAlloc) - int64(m0.HeapAlloc)
	runtime.KeepAlive(c)
	// before the fix: about 12 MiB retained (one 16 KiB key per cached word)
	if grew > 4<<20 {
		t.Fatalf("checker retained %d MiB for a 16 KiB lang attribute", grew>>20)
	}
}

func TestSec3CacheByteBudget(t *testing.T) {
	var cc checkCache
	k := strings.Repeat("k", maxCachedWord)
	for i := 0; i < 3*maxCheckCache; i++ {
		cc.put(k+strconv.Itoa(i), true)
	}
	if n := len(cc.cur) + len(cc.old); n > maxCheckCache {
		t.Errorf("cache holds %d entries, max %d", n, maxCheckCache)
	}
	if b := cc.bytes(); b > maxCheckCacheBytes+maxCachedWord+64 {
		t.Errorf("cache holds %d key bytes, budget %d", b, maxCheckCacheBytes)
	}
	// promotion: a hit in the old generation survives the next rotation
	cc.reset()
	cc.put("a", true)
	for i := 0; i < maxCheckCache/2; i++ {
		cc.put(strconv.Itoa(i), false)
	}
	if v, ok := cc.get("a"); !ok || !v {
		t.Fatal("old-generation entry lost")
	}
	if _, ok := cc.cur["a"]; !ok {
		t.Error("old-generation hit not promoted")
	}
}

func TestSec3NormalizeLang(t *testing.T) {
	for in, want := range map[string]string{
		"":                              "",
		"en":                            "en",
		"EN-us":                         "en-us",
		"en_GB":                         "en-gb",
		"es-419":                        "es-419",
		"zh-Hant-TW":                    "zh-tw",
		"sr-Latn":                       "sr",
		"de-DE-1901":                    "de-de",
		"x-klingon":                     "",
		"i-navajo":                      "",
		"e":                             "",
		"en-":                           "",
		"en--us":                        "",
		"en us":                         "",
		"en-\u00e9":                     "",
		"en-" + strings.Repeat("x", 40): "",
		"en-abcdefghi":                  "",
		"en-x-private":                  "en",
		"fil":                           "fil",
		"toolong":                       "",
	} {
		if got := NormalizeLang(in); got != want {
			t.Errorf("NormalizeLang(%q) = %q, want %q", in, got, want)
		}
	}
	// dictionary selection still distinguishes regions
	d1, d2 := testDict(t), testDict(t)
	c := NewChecker([]LangDict{
		{Lang: "en-US", Langs: []string{"en-US"}, Dict: d1},
		{Lang: "en-GB", Langs: []string{"en_GB"}, Dict: d2},
	}, nil, nil)
	if ds := c.dictsFor("en-GB"); len(ds) != 1 || ds[0].Dict != d2 {
		t.Errorf("en-GB selects %v", ds)
	}
	if ds := c.dictsFor("en"); len(ds) != 2 {
		t.Errorf("en selects %d dictionaries", len(ds))
	}
	if ds := c.dictsFor("en-" + strings.Repeat("x", 100)); len(ds) != 2 {
		t.Errorf("hostile lang selects %d dictionaries", len(ds))
	}
}

// PS-6: a tampered copy in another profile's Dictionaries directory
// (ProfileDirs) is not used: profile directories are never trusted like
// system dictionary directories.
func TestSec3ProfileDirsVerified(t *testing.T) {
	withTestCatalog(t)
	dir := t.TempDir()
	tampered := testDic + "zzzzqq\n"
	if err := os.WriteFile(filepath.Join(dir, "tt_TT.aff"), []byte(testAff), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tt_TT.dic"), []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(ManagerConfig{ProfileDirs: []string{dir}})
	defer m.Close()
	m.Configure(true, []string{"tt-TT"})
	time.Sleep(100 * time.Millisecond)
	if c := m.Checker(); c != nil && c.Check("zzzzqq", "tt-TT") {
		t.Fatal("unverified profile copy used")
	}
	// a genuine copy is used
	if err := os.WriteFile(filepath.Join(dir, "tt_TT.dic"), []byte(testDic), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(ManagerConfig{ProfileDirs: []string{dir}})
	defer m2.Close()
	m2.Configure(true, []string{"tt-TT"})
	waitReady(t, m2)
}
