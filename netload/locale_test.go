package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"browser/internal/brand"
)

func TestLanguageTag(t *testing.T) {
	for in, want := range map[string]string{
		"fr_FR.UTF-8": "fr-FR", "fr_FR.UTF-8@euro": "fr-FR", "de_DE": "de-DE", "en": "en", "zh_Hant_TW": "zh-Hant-TW",
		"sr_RS@latin": "sr-RS", "PT-br": "pt-BR", "es-419": "es-419", "C": "", "POSIX": "", "C.UTF-8": "", "": "",
		"x": "", "fr FR": "", "f1": "", "fr_FR;q=1": "", "toolonglanguage": "",
	} {
		if got := LanguageTag(in); got != want {
			t.Errorf("LanguageTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnixLanguages(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, c := range []struct {
		env  map[string]string
		want []string
	}{
		{map[string]string{}, []string{"en-US", "en"}},
		{map[string]string{"LANG": "C.UTF-8", "LANGUAGE": "fr"}, []string{"en-US", "en"}},
		{map[string]string{"LANG": "fr_FR.UTF-8"}, []string{"fr-FR", "fr", "en-US", "en"}},
		{map[string]string{"LANG": "en_US.UTF-8", "LANGUAGE": "en_US:en"}, []string{"en-US", "en"}},
		{map[string]string{"LANG": "en_GB.UTF-8"}, []string{"en-GB", "en"}},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_ALL": "fr_CA.UTF-8"}, []string{"fr-CA", "fr", "en-US", "en"}},
		{map[string]string{"LANG": "de_DE.UTF-8", "LC_MESSAGES": "it_IT"}, []string{"it-IT", "it", "en-US", "en"}},
		{map[string]string{"LANG": "pt_BR.UTF-8", "LANGUAGE": "pt_BR:pt:es"}, []string{"pt-BR", "pt", "es", "en-US", "en"}},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LANGUAGE": strings.Repeat("xx:", 1000)}, []string{"xx", "en-US", "en"}},
	} {
		if got := ExpandLanguages(unixLanguages(env(c.env))); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: languages %v, want %v", c.env, got, c.want)
		}
	}
	if got := ExpandLanguages(strings.Split(strings.Repeat("aa_BB:cc_DD:", 50), ":")); len(got) > maxLanguages {
		t.Errorf("unbounded language list: %d entries", len(got))
	}
}

func TestAcceptLanguage(t *testing.T) {
	if got := AcceptLanguageOf([]string{"en-US", "en"}); got != DefaultAcceptLanguage {
		t.Errorf("en-US: %q", got)
	}
	if got := AcceptLanguageOf([]string{"fr-FR", "fr", "en-US", "en"}); got != "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7" {
		t.Errorf("fr-FR: %q", got)
	}
	if got := LanguagesOf("fr-FR,fr;q=0.9, en-US;q=0.8,*;q=0.1"); !reflect.DeepEqual(got, []string{"fr-FR", "fr", "en-US"}) {
		t.Errorf("LanguagesOf: %v", got)
	}

	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Accept-Language") }))
	defer srv.Close()
	l := &Loader{}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if want := geckoAcceptLanguage(SystemLanguages()); got != want {
		t.Errorf("default Accept-Language %q, want the Firefox format %q", got, want)
	}
	l.AcceptLanguage = "de-DE,de;q=0.9"
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if got != "de-DE,de;q=0.5" || !reflect.DeepEqual(l.Languages(), []string{"de-DE", "de"}) {
		t.Errorf("explicit Accept-Language (Firefox default): header %q, Languages %v", got, l.Languages())
	}
	lc := &Loader{UserAgent: ChromeUA("linux"), AcceptLanguage: "de-DE,de;q=0.9"}
	if _, err := lc.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if got != "de-DE,de;q=0.9" {
		t.Errorf("explicit Accept-Language (Chrome): header %q", got)
	}
}

// The process-wide list is en-US whatever the environment says (headless
// runs and tests are reproducible); the GUI installs OSLanguages, and the
// Accept-Language header and Loader.Languages (navigator.languages) follow.
func TestSystemLanguages(t *testing.T) {
	defer SetSystemLanguages(nil)
	t.Setenv("LANGUAGE", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "fr_FR.UTF-8@euro")
	SetSystemLanguages(nil)
	if got := SystemLanguages(); !reflect.DeepEqual(got, []string{"en-US", "en"}) {
		t.Errorf("default %v, want en-US,en", got)
	}
	osl := OSLanguages()
	if !reflect.DeepEqual(osl, []string{"fr-FR", "fr", "en-US", "en"}) && runtime.GOOS != "windows" {
		t.Errorf("OSLanguages with LANG=fr_FR.UTF-8@euro: %v", osl)
	}
	t.Setenv("LANG", "C")
	if got := OSLanguages(); !reflect.DeepEqual(got, []string{"en-US", "en"}) && runtime.GOOS != "windows" {
		t.Errorf("OSLanguages with LANG=C: %v", got)
	}

	SetSystemLanguages(osl)
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Accept-Language") }))
	defer srv.Close()
	l := &Loader{}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got != "fr-FR,fr;q=0.8,en-US;q=0.5,en;q=0.3" || !reflect.DeepEqual(l.Languages(), []string{"fr-FR", "fr", "en-US", "en"}) {
			t.Errorf("OS locale fr_FR: Accept-Language %q, Languages %v", got, l.Languages())
		}
	}

	// explicit lists are kept as given (canonicalized, deduplicated, capped)
	for _, c := range []struct {
		in   []string
		want []string
	}{
		{[]string{"de-de", " fr", "de-DE", "C", "x-bad"}, []string{"de-DE", "fr"}},
		{[]string{"", "POSIX"}, []string{"en-US", "en"}},
		{strings.Split(strings.Repeat("aa,bb,cc,dd,", 20), ","), []string{"aa", "bb", "cc", "dd"}},
		{strings.Split("aa,ab,ac,ad,ae,af,ag,ah,ai,aj", ","), []string{"aa", "ab", "ac", "ad", "ae", "af", "ag", "ah"}},
	} {
		SetSystemLanguages(c.in)
		if got := SystemLanguages(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("SetSystemLanguages(%q): %v, want %v", c.in, got, c.want)
		}
	}
}

func TestChromeUA(t *testing.T) {
	for goos, want := range map[string]string{
		"linux":   "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Safari/537.36",
		"windows": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Safari/537.36",
		"darwin":  "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/" + ChromeMajor + ".0.0.0 Safari/537.36",
	} {
		ua := ChromeUA(goos)
		if ua != want {
			t.Errorf("ChromeUA(%s) = %q", goos, ua)
		}
		if strings.Contains(strings.ToLower(ua), brand.ID) {
			t.Errorf("product token in ChromeUA %q", ua)
		}
		if b := BrowserUA(goos); b != FirefoxUA(goos)+" "+brand.Name+"/"+ProductVersion {
			t.Errorf("BrowserUA(%s) = %q", goos, b)
		}
	}
	for ua, want := range map[string][2]string{
		ChromeUA("linux"):   {"Linux", "Linux x86_64"},
		ChromeUA("windows"): {"Windows", "Win32"},
		ChromeUA("darwin"):  {"macOS", "MacIntel"},
		"Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36": {"Android", "Linux armv81"},
	} {
		if p, np := UAPlatformOf(ua), NavigatorPlatformOf(ua, "amd64"); p != want[0] || np != want[1] {
			t.Errorf("%s: platform %q/%q, want %q", ua, p, np, want)
		}
	}
	if ChromeMajorOf("Mozilla/5.0 Chrome/120.0.1.2 Safari/537.36") != "120" || ChromeMajorOf("Chrome/x1") != ChromeMajor || ChromeMajorOf("Firefox/1") != ChromeMajor {
		t.Errorf("ChromeMajorOf")
	}
	// a custom UA gets hints that agree with it
	var h http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h = r.Header.Clone() }))
	defer srv.Close()
	l := &Loader{UserAgent: "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"}
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if h.Get("Sec-Ch-Ua-Platform") != `"Android"` || h.Get("Sec-Ch-Ua-Mobile") != "?1" || !strings.Contains(h.Get("Sec-Ch-Ua"), `"Chromium";v="120"`) {
		t.Errorf("custom UA hints: %v", h)
	}
}

// The UA's product token carries major.minor of the release version only.
func TestProductVersion(t *testing.T) {
	for in, want := range map[string]string{"": "0.1", "1.2.3": "1.2", "2.0.0-beta.1": "2.0", "junk": "0.1", "10.11.12": "10.11"} {
		if got := productVersion(in); got != want {
			t.Errorf("productVersion(%q) = %q, want %q", in, got, want)
		}
	}
	if !strings.HasSuffix(DefaultUserAgent, " "+brand.Name+"/"+ProductVersion) || ProductMajor == "" || strings.Contains(ProductMajor, ".") {
		t.Errorf("DefaultUserAgent %q, ProductMajor %q", DefaultUserAgent, ProductMajor)
	}
	if UAMobile(DefaultUserAgent) || UAPlatformOf(DefaultUserAgent) == "Unknown" {
		t.Errorf("token confuses the UA parsers: %q", DefaultUserAgent)
	}
}
