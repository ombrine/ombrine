package netload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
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
	if want := AcceptLanguageOf(SystemLanguages()); got != want {
		t.Errorf("default Accept-Language %q, want the OS locale's %q", got, want)
	}
	l.AcceptLanguage = "de-DE,de;q=0.9"
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if got != "de-DE,de;q=0.9" || !reflect.DeepEqual(l.Languages(), []string{"de-DE", "de"}) {
		t.Errorf("explicit Accept-Language: header %q, Languages %v", got, l.Languages())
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
		if strings.Contains(ua, "browser-go") {
			t.Errorf("product token in UA %q (twitch serves m.twitch.tv)", ua)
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
	if h.Get("Sec-Ch-Ua-Platform") != `"Android"` || h.Get("Sec-Ch-Ua-Mobile") != "?1" || !strings.HasPrefix(h.Get("Sec-Ch-Ua"), `"Chromium";v="120"`) {
		t.Errorf("custom UA hints: %v", h)
	}
}
