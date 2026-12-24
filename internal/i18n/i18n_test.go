package i18n

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"
)

func withLang(t *testing.T, l Lang) {
	t.Helper()
	old := Current()
	SetLanguage(l)
	t.Cleanup(func() { SetLanguage(old) })
}

func TestFormatPlaceholders(t *testing.T) {
	cases := []struct {
		src  string
		args []any
		want string
	}{
		{"plain", nil, "plain"},
		{"{name} done", []any{"name", "a.zip"}, "a.zip done"},
		{"{a} then {b}", []any{"b", "B", "a", "A"}, "A then B"},
		{"missing {x}", nil, "missing {x}"},
		{"literal {- brace} and {not a name}", nil, "literal {- brace} and {not a name}"},
		{"{n, plural, =0 {none} one {# tab} other {# tabs}}", []any{"n", 0}, "none"},
		{"{n, plural, =0 {none} one {# tab} other {# tabs}}", []any{"n", 1}, "1 tab"},
		{"{n, plural, =0 {none} one {# tab} other {# tabs}}", []any{"n", 12345}, "12,345 tabs"},
		{"{n, plural, one {# tab of {w}} other {# tabs of {w}}}", []any{"n", 2, "w", "W"}, "2 tabs of W"},
		{"{k, select, file {a file} folder {a folder} other {something}}", []any{"k", "folder"}, "a folder"},
		{"{k, select, file {a file} other {something}}", []any{"k", "zzz"}, "something"},
		{"unclosed {n, plural, one {x}", []any{"n", 1}, "unclosed {n, plural, one {x}"},
		{"stray } brace", nil, "stray } brace"},
		{"# outside", nil, "# outside"},
		{"{s} {b} {p}", []any{"s", Bytes(1536 * 1024), "b", Bytes(500), "p", Percent(50)}, "1.5\u00a0MB 500\u00a0B 50%"},
	}
	for _, c := range cases {
		if got := TL(English, "x.y", c.src, c.args...); got != c.want {
			t.Errorf("%q %v = %q, want %q", c.src, c.args, got, c.want)
		}
	}
}

func TestFormatBounded(t *testing.T) {
	deep := strings.Repeat("{n, plural, other {", 50) + "x" + strings.Repeat("}}", 50)
	_ = TL(English, "x.y", deep, "n", 1) // must not recurse without bound
	long := strings.Repeat("{", maxMessage+10)
	if got := TL(English, "x.y", long); got != long {
		t.Error("long message changed")
	}
	// fuzz-ish: random prefixes of a complex message never panic
	src := "{n, plural, =0 {no {w}} one {# {k, select, a {A} other {O}}} other {# items}} {x}"
	for i := 0; i <= len(src); i++ {
		_ = TL(English, "x.y", src[:i], "n", 3, "k", "a", "w", "W")
		_ = TL(Pseudo, "x.y", src[:i], "n", 3)
	}
}

func FuzzFormat(f *testing.F) {
	f.Add("{n, plural, one {# x} other {# y}}", 1)
	f.Add("{a} {b, select, q {r} other {s}}", 2)
	f.Fuzz(func(t *testing.T, src string, n int) {
		_ = TL(English, "x.y", src, "n", n, "a", "A", "b", "q")
		_ = TL(French, "x.y", src, "n", n)
		_ = TL(Pseudo, "x.y", src, "n", n)
		_ = Placeholders(src)
	})
}

func TestPlurals(t *testing.T) {
	cases := []struct {
		l    Lang
		v    any
		want Category
	}{
		{English, 0, Other}, {English, 1, One}, {English, 2, Other}, {English, 1.5, Other}, {English, Fixed{1, 1}, Other},
		{French, 0, One}, {French, 1, One}, {French, 1.5, One}, {French, 2, Other}, {French, 1000000, Many}, {French, 2000000, Many}, {French, 1000001, Other},
		{Spanish, 0, Other}, {Spanish, 1, One}, {Spanish, Fixed{1, 1}, One}, {Spanish, 1.5, Other}, {Spanish, 2, Other}, {Spanish, 1000000, Many},
		{French, "x", Other}, {Spanish, -1, One},
		{German, 1, One}, {German, 0, Other}, {German, 1.5, Other},
		{Italian, 1, One}, {Italian, 2, Other}, {Italian, 1000000, Many},
		{PortugueseBR, 0, One}, {PortugueseBR, 1, One}, {PortugueseBR, 1.5, One}, {PortugueseBR, 2, Other}, {PortugueseBR, 1000000, Many},
		{Russian, 1, One}, {Russian, 21, One}, {Russian, 11, Many}, {Russian, 2, Few}, {Russian, 24, Few}, {Russian, 12, Many},
		{Russian, 5, Many}, {Russian, 0, Many}, {Russian, 111, Many}, {Russian, 101, One}, {Russian, 1.5, Other},
		{Japanese, 1, Other}, {Korean, 1, Other}, {ChineseCN, 2, Other},
	}
	for _, c := range cases {
		if got := PluralCategory(c.l, c.v); got != c.want {
			t.Errorf("PluralCategory(%s, %v) = %s, want %s", c.l, c.v, got, c.want)
		}
	}
	// "many" falls back to "other" when a message has no many branch
	src := "{n, plural, one {# onglet} other {# onglets}}"
	if got := TL(French, "x.y", src, "n", 1000000); got != "1\u202f000\u202f000 onglets" {
		t.Errorf("fr million = %q", got)
	}
	if got := TL(French, "x.y", src, "n", 0); got != "0 onglet" {
		t.Errorf("fr zero = %q", got)
	}
}

func TestNumbers(t *testing.T) {
	cases := []struct {
		l    Lang
		v    any
		want string
	}{
		{English, 1234567, "1,234,567"}, {French, 1234567, "1\u202f234\u202f567"}, {Spanish, 1234567, "1.234.567"},
		{English, 1234, "1,234"}, {French, 1234, "1\u202f234"}, {Spanish, 1234, "1234"}, {Spanish, 12345, "12.345"},
		{English, 999, "999"}, {English, -1234, "-1,234"},
		{English, 1.5, "1.5"}, {French, 1.5, "1,5"}, {Spanish, 1.25, "1,25"}, {French, 2.0, "2"},
		{French, Fixed{3, 1}, "3,0"}, {English, Fixed{1234.5, 2}, "1,234.50"},
		{English, Bytes(0), "0\u00a0B"}, {English, Bytes(2048), "2\u00a0KB"}, {English, Bytes(1572864), "1.5\u00a0MB"},
		{French, Bytes(1572864), "1,5\u00a0Mo"}, {French, Bytes(800), "800\u00a0o"}, {Spanish, Bytes(1572864), "1,5\u00a0MB"},
		{French, Bytes(3 << 30), "3\u00a0Go"}, {English, Bytes(-5), "0\u00a0B"},
		{English, Percent(50), "50%"}, {French, Percent(50), "50\u202f%"}, {Spanish, Percent(12.5), "12,5\u00a0%"},
		{English, Raw("2026"), "2026"}, {English, uint64(12345), "12,345"},
		{German, 1234.5, "1.234,5"}, {Italian, 1234.5, "1.234,5"}, {PortugueseBR, 1234.5, "1.234,5"}, {Russian, 1234.5, "1\u00a0234,5"},
		{Japanese, 1234.5, "1,234.5"}, {Korean, 1234.5, "1,234.5"}, {ChineseCN, 1234.5, "1,234.5"},
		{German, Percent(50), "50\u00a0%"}, {Italian, Percent(50), "50%"}, {Russian, Percent(50), "50\u00a0%"}, {Japanese, Percent(50), "50%"},
		{Russian, Bytes(1572864), "1,5\u00a0МБ"}, {German, Bytes(1572864), "1,5\u00a0MB"}, {ChineseCN, Bytes(1572864), "1.5\u00a0MB"},
	}
	for _, c := range cases {
		if got := formatValue(c.l, c.v); got != c.want {
			t.Errorf("format(%s, %#v) = %q, want %q", c.l, c.v, got, c.want)
		}
	}
}

func TestDates(t *testing.T) {
	d := time.Date(2026, 12, 24, 15, 4, 0, 0, time.UTC)
	first := time.Date(2026, 1, 1, 9, 5, 0, 0, time.UTC)
	cases := []struct {
		l    Lang
		v    any
		want string
	}{
		{English, Date(d), "Dec 24, 2026"}, {French, Date(d), "24 déc. 2026"}, {Spanish, Date(d), "24 dic 2026"},
		{English, Time(d), "3:04 PM"}, {French, Time(d), "15:04"}, {Spanish, Time(first), "09:05"},
		{English, DateLong(d), "Thursday, December 24, 2026"}, {French, DateLong(d), "jeudi 24 décembre 2026"},
		{Spanish, DateLong(d), "jueves, 24 de diciembre de 2026"}, {French, DateLong(first), "jeudi 1er janvier 2026"},
		{English, DateTime(d), "Dec 24, 2026, 3:04 PM"}, {French, d, "24 déc. 2026, 15:04"},
		{Pseudo, Date(d), "Dec 24, 2026"},
		{German, Date(d), "24. Dez. 2026"}, {German, DateLong(d), "Donnerstag, 24. Dezember 2026"},
		{Italian, Date(d), "24 dic 2026"}, {Italian, DateLong(d), "giovedì 24 dicembre 2026"},
		{PortugueseBR, Date(d), "24 de dez. de 2026"}, {PortugueseBR, DateLong(d), "quinta-feira, 24 de dezembro de 2026"},
		{Russian, Date(d), "24 дек. 2026 г."}, {Russian, DateLong(d), "четверг, 24 декабря 2026 г."},
		{Japanese, Date(d), "2026年12月24日"}, {Japanese, DateLong(d), "2026年12月24日木曜日"}, {Japanese, Time(d), "15:04"},
		{ChineseCN, DateLong(d), "2026年12月24日星期四"},
		{Korean, Date(d), "2026. 12. 24."}, {Korean, DateLong(d), "2026년 12월 24일 목요일"}, {Korean, Time(d), "오후 3:04"}, {Korean, Time(first), "오전 9:05"},
	}
	for _, c := range cases {
		if got := formatValue(c.l, c.v); got != c.want {
			t.Errorf("format(%s, %v) = %q, want %q", c.l, c.v, got, c.want)
		}
	}
}

func TestTypography(t *testing.T) {
	cases := map[string]string{
		"Mot de passe : {x}":   "Mot de passe\u00a0: {x}",
		"Voulez-vous partir ?": "Voulez-vous partir\u202f?",
		"Attention !":          "Attention\u202f!",
		"« Ombrine »":          "«\u00a0Ombrine\u00a0»",
		"https://a.b/c":        "https://a.b/c",
		"a ; b":                "a\u202f; b",
	}
	for in, want := range cases {
		if got := typography(French, in); got != want {
			t.Errorf("typography(%q) = %q, want %q", in, got, want)
		}
		if got := typography(Spanish, in); got != in {
			t.Errorf("Spanish changed %q", in)
		}
	}
}

func TestPseudo(t *testing.T) {
	got := TL(Pseudo, "x.y", "New tab")
	if !strings.HasPrefix(got, "[Ñéŵ ţåƀ") || !strings.HasSuffix(got, "~]") {
		t.Errorf("pseudo = %q", got)
	}
	src := "Downloading {name}: {n, plural, one {# file} other {# files}} <b>now</b>"
	got = TL(Pseudo, "x.y", src, "name", "report.pdf", "n", 3)
	for _, want := range []string{"report.pdf", "3 ƒîļéš", "<b>", "</b>"} {
		if !strings.Contains(got, want) {
			t.Errorf("pseudo %q lacks %q", got, want)
		}
	}
	en := TL(English, "x.y", "Clear browsing data")
	ps := TL(Pseudo, "x.y", "Clear browsing data")
	if r := float64(utf8.RuneCountInString(ps)) / float64(utf8.RuneCountInString(en)); r < 1.3 || r > 1.6 {
		t.Errorf("pseudo expansion %.2f (%q)", r, ps)
	}
	withLang(t, Pseudo)
	if got := M("x.y", "Save").String(); !strings.Contains(got, "Šåṽé") {
		t.Errorf("Msg in pseudo = %q", got)
	}
}

func TestLookupAndFallback(t *testing.T) {
	fsys := fstest.MapFS{
		"locales/fr/a.json": {Data: []byte(`{"a.one": {"en": "Save", "fr": "Enregistrer"}, "a.two": {"en": "Old source", "fr": "Ancien"},
 "a.q": {"en": "Sure?", "fr": "Sûr ?"}, "a.empty": {"en": "Empty", "fr": ""}}`)},
		"locales/fr/b.json": {Data: []byte(`{"a.one": {"en": "Save", "fr": "Doublon"}}`)},
		"locales/fr/c.json": {Data: []byte(`{bad json`)},
	}
	c := loadCatalog(fsys, French)
	if e := c.entries["a.one"]; e.Text != "Enregistrer" {
		t.Errorf("a.one = %+v", e)
	}
	if c.entries["a.q"].Text != "Sûr\u202f?" {
		t.Errorf("typography not applied: %q", c.entries["a.q"].Text)
	}
	if _, ok := c.entries["a.empty"]; ok {
		t.Error("empty translation loaded")
	}
	if len(c.errs) != 2 {
		t.Errorf("errs = %v, want a duplicate and a parse error", c.errs)
	}
	// the real catalog: core messages, stale entries and unknown ids
	if got := TL(French, "settings.lang.label", "Language of Ombrine"); got != "Langue d’Ombrine" {
		t.Errorf("fr label = %q", got)
	}
	if got := TL(French, "settings.lang.label", "Changed source"); got != "Changed source" {
		t.Errorf("stale translation used: %q", got)
	}
	if got := TL(Spanish, "nope.nope", "Fallback {x}", "x", 1); got != "Fallback 1" {
		t.Errorf("fallback = %q", got)
	}
	if got := TL(French, "settings.lang.auto", "Automatic ({lang})", "lang", "Français"); got != "Automatique (Français)" {
		t.Errorf("fr auto = %q", got)
	}
	withLang(t, Spanish)
	if got := T("common.cancel", "Cancel"); got != "Cancelar" {
		t.Errorf("es cancel = %q", got)
	}
	if got := Source("Cancel"); got != "Cancelar" {
		t.Errorf("Source = %q", got)
	}
	if got := Source("No such source"); got != "No such source" {
		t.Errorf("Source fallback = %q", got)
	}
	if !Has(Spanish, "common.cancel", "Cancel") || Has(Spanish, "common.cancel", "Abort") {
		t.Error("Has")
	}
	g := Generation()
	SetLanguage(French)
	if Generation() == g || Current() != French {
		t.Error("SetLanguage")
	}
	SetLanguage("xx")
	if Current() != English {
		t.Error("unknown language not English")
	}
}

func TestFuncs(t *testing.T) {
	withLang(t, French)
	f := Funcs()
	if got := f["T"].(func(string, string, ...any) string)("common.close", "Close"); got != "Fermer" {
		t.Errorf("T = %q", got)
	}
	if got := f["Lang"].(func() string)(); got != "fr" {
		t.Errorf("Lang = %q", got)
	}
}

// Language selection per OS, from fake environments: what each platform
// reports is a list of tags; Resolve picks the first supported one.
func TestResolvePerOS(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		name    string
		setting string
		langs   []string
		want    Lang
	}{
		{"linux LANG fr", "", POSIXLanguages(env(map[string]string{"LANG": "fr_FR.UTF-8"})), French},
		{"linux LC_MESSAGES wins over LANG", "", POSIXLanguages(env(map[string]string{"LANG": "en_US.UTF-8", "LC_MESSAGES": "es_ES.UTF-8"})), Spanish},
		{"linux LC_ALL wins", "", POSIXLanguages(env(map[string]string{"LC_ALL": "fr_CA.UTF-8", "LC_MESSAGES": "es_ES"})), French},
		{"linux LANGUAGE list", "", POSIXLanguages(env(map[string]string{"LANG": "nl_NL.UTF-8", "LANGUAGE": "nl:es:fr"})), Spanish},
		{"linux C locale ignores LANGUAGE", "", POSIXLanguages(env(map[string]string{"LANG": "C", "LANGUAGE": "fr"})), English},
		{"linux unsupported", "", POSIXLanguages(env(map[string]string{"LANG": "nl_NL.UTF-8"})), English},
		{"macOS preferred languages", "", []string{"es-MX", "en-US"}, Spanish},
		{"macOS en-FR is English", "", []string{"en-FR", "fr-FR"}, English},
		{"windows UI language", "", []string{"fr-BE", "fr", "en-US", "en"}, French},
		{"android LocaleList", "", []string{"es-419", "en-US"}, Spanish},
		{"android unsupported first", "", []string{"sv-SE", "fr-FR"}, French},
		{"setting wins", "es", []string{"fr-FR"}, Spanish},
		{"setting auto", "auto", []string{"fr-FR"}, French},
		{"setting garbage", "klingon", []string{"fr-FR"}, French},
		{"pseudo only explicitly", "", []string{"qps-ploc", "fr"}, French},
		{"linux LANG de", "", POSIXLanguages(env(map[string]string{"LANG": "de_AT.UTF-8"})), German},
		{"portuguese of portugal", "", []string{"pt-PT"}, PortugueseBR},
		{"brazil", "", []string{"pt-BR"}, PortugueseBR},
		{"simplified chinese", "", []string{"zh-Hans-CN"}, ChineseCN},
		{"zh_CN locale", "", POSIXLanguages(env(map[string]string{"LANG": "zh_CN.UTF-8"})), ChineseCN},
		{"traditional chinese skipped", "", []string{"zh-TW", "ja-JP"}, Japanese},
		{"zh-Hant skipped", "", []string{"zh-Hant-HK"}, English},
		{"korean", "", []string{"ko-KR"}, Korean},
		{"russian", "", POSIXLanguages(env(map[string]string{"LC_MESSAGES": "ru_RU.UTF-8", "LANG": "C.UTF-8"})), Russian},
		{"setting pt-BR", "pt-BR", nil, PortugueseBR},
		{"setting zh-CN", "zh-CN", []string{"fr"}, ChineseCN},
		{"arabic is not offered", "", []string{"ar-EG", "it-IT"}, Italian},
		{"pseudo setting", "qps", nil, Pseudo},
		{"nothing", "", nil, English},
	}
	for _, c := range cases {
		if got := Resolve(c.setting, c.langs); got != c.want {
			t.Errorf("%s: Resolve(%q, %v) = %s, want %s", c.name, c.setting, c.langs, got, c.want)
		}
	}
	if s := SettingOf([]byte(`"fr"`)); s != "fr" {
		t.Errorf("SettingOf = %q", s)
	}
	if s := SettingOf([]byte(`"pt-BR"`)); s != "pt-BR" {
		t.Errorf("SettingOf pt-BR = %q", s)
	}
	if s := SettingOf([]byte(`"xx"`)); s != Auto {
		t.Errorf("SettingOf bad = %q", s)
	}
	if s := SettingOf(nil); s != Auto {
		t.Errorf("SettingOf nil = %q", s)
	}
	old := OSLanguages()
	t.Cleanup(func() { SetOSLanguages(old) })
	withLang(t, English)
	SetOSLanguages([]string{"es-ES", "es"})
	if Apply(Auto) != Spanish || Current() != Spanish {
		t.Error("Apply(auto)")
	}
}

func TestLanguagesTable(t *testing.T) {
	if len(Languages) != 10 {
		t.Errorf("%d languages, want 10", len(Languages))
	}
	for _, l := range Languages {
		if !l.Known() || l.NativeName() == string(l) {
			t.Errorf("%s: no native name", l)
		}
		if got, ok := ParseLang(l.Tag()); !ok || got != l {
			t.Errorf("ParseLang(%q) = %s, %v", l.Tag(), got, ok)
		}
		if mt := l.MachineTranslated(); mt != (l != English && l != French && l != Spanish) {
			t.Errorf("%s: MachineTranslated = %v", l, mt)
		}
		if SettingOf([]byte(`"`+string(l)+`"`)) != string(l) {
			t.Errorf("SettingOf(%s)", l)
		}
		if len(PluralCategories(l)) == 0 || formatValue(l, Date(time.Unix(0, 0).UTC())) == "" {
			t.Errorf("%s: no plural rule or date format", l)
		}
	}
	if Lang("ar").Known() {
		t.Error("Arabic is not offered (owner decision)")
	}
}
