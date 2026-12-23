package spell

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Real-dictionary tests: SPELL_DICT_DIR names a directory laid out like
// the LibreOffice dictionaries repository (en/en_US.aff, ...). Skipped
// otherwise; the dictionaries are not vendored.

func loadReal(t testing.TB, aff, dic string) *Dict {
	dir := os.Getenv("SPELL_DICT_DIR")
	if dir == "" {
		t.Skip("SPELL_DICT_DIR not set")
	}
	a, err1 := os.ReadFile(filepath.Join(dir, aff))
	b, err2 := os.ReadFile(filepath.Join(dir, dic))
	if err1 != nil || err2 != nil {
		t.Skipf("%s not available", aff)
	}
	start := time.Now()
	d, err := Load(a, b)
	if err != nil {
		t.Fatalf("load %s: %v", aff, err)
	}
	t.Logf("%s: %d entries, loaded in %v", aff, d.NumWords(), time.Since(start))
	return d
}

type typo struct{ bad, want string }

var englishTypos = []typo{
	{"teh", "the"}, {"recieve", "receive"}, {"seperate", "separate"}, {"definately", "definitely"},
	{"occured", "occurred"}, {"untill", "until"}, {"wich", "which"}, {"becuase", "because"},
	{"accomodate", "accommodate"}, {"adress", "address"}, {"beleive", "believe"}, {"calender", "calendar"},
	{"enviroment", "environment"}, {"goverment", "government"}, {"freind", "friend"}, {"tommorow", "tomorrow"},
	{"neccessary", "necessary"}, {"wierd", "weird"}, {"thier", "their"}, {"alot", "a lot"},
	{"publically", "publicly"}, {"existance", "existence"}, {"independant", "independent"},
	{"occurence", "occurrence"}, {"begining", "beginning"}, {"embarass", "embarrass"}, {"truely", "truly"},
	{"arguement", "argument"}, {"comming", "coming"}, {"writting", "writing"}, {"buisness", "business"},
	{"recomend", "recommend"}, {"knowlege", "knowledge"}, {"foriegn", "foreign"}, {"greatful", "grateful"},
	{"happend", "happened"}, {"hte", "the"}, {"adn", "and"}, {"waht", "what"}, {"speling", "spelling"},
	{"Teh", "The"}, {"helo", "hello"}, {"wrod", "word"}, {"langauge", "language"}, {"browswr", "browser"},
	{"keybaord", "keyboard"}, {"suggesstion", "suggestion"}, {"diffrent", "different"}, {"realy", "really"},
	{"probaly", "probably"}, {"tounge", "tongue"}, {"Febuary", "February"}, {"Wendesday", "Wednesday"},
}

func TestRealEnglish(t *testing.T) {
	d := loadReal(t, "en/en_US.aff", "en/en_US.dic")
	for _, w := range []string{"hello", "Hello", "HELLO", "browsers", "don't", "It's", "unbelievable", "running", "NASA", "Paris", "e-mail", "re-enter"} {
		if !d.Check(w) {
			t.Errorf("Check(%q) = false", w)
		}
	}
	for _, w := range []string{"helo", "recieve", "teh", "paris", "Nasa's'"} {
		if d.Check(w) {
			t.Errorf("Check(%q) = true", w)
		}
	}
	top1, top3, top5 := 0, 0, 0
	var worst time.Duration
	for _, ty := range englishTypos {
		start := time.Now()
		got := d.Suggest(ty.bad, 8)
		el := time.Since(start)
		worst = max(worst, el)
		idx := -1
		for i, g := range got {
			if g == ty.want {
				idx = i
				break
			}
		}
		switch {
		case idx == 0:
			top1++
			top3++
			top5++
		case idx >= 0 && idx < 3:
			top3++
			top5++
		case idx >= 0 && idx < 5:
			top5++
		}
		if idx != 0 {
			t.Logf("%s -> %q (want %q at 0, got %d) %v", ty.bad, got, ty.want, idx, el)
		}
	}
	n := len(englishTypos)
	t.Logf("english typos: top1 %d/%d, top3 %d/%d, top5 %d/%d; slowest suggest %v", top1, n, top3, n, top5, n, worst)
	if top1*10 < n*7 || top3*100 < n*90 {
		t.Errorf("suggestion quality too low")
	}
	if worst > 50*time.Millisecond && os.Getenv("SPELL_STRICT_TIME") != "" {
		t.Errorf("slowest suggestion %v > 50ms", worst)
	}
	// check speed
	words := strings.Fields("The quick brown fox jumps over the lazy dog while the browser checks spelling of every word typed into textareas and contenteditable elements running unbelievable recieve helo")
	start := time.Now()
	const rounds = 2000
	for i := 0; i < rounds; i++ {
		for _, w := range words {
			d.Check(w)
		}
	}
	per := time.Since(start) / time.Duration(rounds*len(words))
	t.Logf("check: %v per word", per)
}

func TestRealFrench(t *testing.T) {
	d := loadReal(t, "fr_FR/dictionaries/fr.aff", "fr_FR/dictionaries/fr.dic")
	for _, w := range []string{"bonjour", "développement", "l'homme", "aujourd'hui", "événements", "Québec", "connaissance"} {
		if !d.Check(w) {
			t.Errorf("Check(%q) = false", w)
		}
	}
	for _, ty := range []typo{{"bonjoure", "bonjour"}, {"developpement", "développement"}, {"conaissance", "connaissance"}, {"apeller", "appeler"}} {
		got := d.Suggest(ty.bad, 5)
		found := false
		for _, g := range got {
			found = found || g == ty.want
		}
		if !found {
			t.Errorf("Suggest(%q) = %q, want %q", ty.bad, got, ty.want)
		}
	}
}

func TestRealGerman(t *testing.T) {
	d := loadReal(t, "de/de_DE_frami.aff", "de/de_DE_frami.dic")
	for _, w := range []string{"Straße", "Hauptbahnhof", "Fahrrad", "Donaudampfschifffahrt", "Rechtschreibprüfung", "Häuser", "gehst", "STRASSE"} {
		if !d.Check(w) {
			t.Errorf("Check(%q) = false", w)
		}
	}
	for _, w := range []string{"Fahrad", "Rythmus", "Strase"} {
		if d.Check(w) {
			t.Errorf("Check(%q) = true", w)
		}
	}
	for _, ty := range []typo{{"Fahrad", "Fahrrad"}, {"Rythmus", "Rhythmus"}} {
		start := time.Now()
		got := d.Suggest(ty.bad, 5)
		found := false
		for _, g := range got {
			found = found || g == ty.want
		}
		if !found {
			t.Errorf("Suggest(%q) = %q, want %q", ty.bad, got, ty.want)
		}
		t.Logf("%s -> %q in %v", ty.bad, got, time.Since(start))
	}
}

// TestRealMemory logs load time and retained heap of large catalog
// dictionaries (SPELL_DICT_DIR = the catalog files tree).
func TestRealMemory(t *testing.T) {
	dir := os.Getenv("SPELL_DICT_DIR")
	if dir == "" {
		t.Skip("SPELL_DICT_DIR not set")
	}
	for _, id := range []string{"en_US", "fr", "de_DE_frami", "hu_HU", "tr_TR", "pt_BR", "ru_RU"} {
		e := CatalogByID(id)
		if e == nil {
			continue
		}
		a, err1 := os.ReadFile(filepath.Join(dir, e.Aff.Path))
		b, err2 := os.ReadFile(filepath.Join(dir, e.Dic.Path))
		if err1 != nil || err2 != nil {
			t.Logf("%s: not available", id)
			continue
		}
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		start := time.Now()
		d, err := Load(a, b)
		el := time.Since(start)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		a, b = nil, nil
		runtime.GC()
		runtime.ReadMemStats(&m1)
		cs := time.Now()
		for i := 0; i < 1000; i++ {
			d.Check("xyzzyq")
		}
		t.Logf("%s: %d entries (dic %d KB), load %v, heap +%d MB, miss check %v", id, d.NumWords(), e.Dic.Size>>10, el,
			(int64(m1.HeapAlloc)-int64(m0.HeapAlloc))>>20, time.Since(cs)/1000)
		runtime.KeepAlive(d)
	}
}
