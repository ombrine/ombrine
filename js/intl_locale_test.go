package js

import (
	"strings"
	"testing"
)

// TestIntlLocalizedChromium checks locale data against what Chromium 156
// (ICU 7x) produces: localized DisplayNames, percent/unit/currency
// patterns and formatRange collapsing. Sites that render numbers on the
// server with Node/ICU and hydrate on the client compare these strings
// byte for byte (a payments landing page re-rendered its hero because the
// fr-FR percent used U+202F instead of U+00A0).
func TestIntlLocalizedChromium(t *testing.T) {
	cases := []struct{ src, want string }{
		// DisplayNames (shopping site header: "français", not "French")
		{`new Intl.DisplayNames(['fr'], {type:'language'}).of('fr')`, "français"},
		{`new Intl.DisplayNames(['fr'], {type:'language'}).of('de')`, "allemand"},
		{`new Intl.DisplayNames(['de'], {type:'language'}).of('fr')`, "Französisch"},
		{`new Intl.DisplayNames(['fr'], {type:'region'}).of('DE')`, "Allemagne"},
		{`new Intl.DisplayNames(['en'], {type:'language'}).of('fr')`, "French"},
		{`new Intl.DisplayNames(['ja'], {type:'language'}).of('en-US')`, "アメリカ英語"},
		{`new Intl.DisplayNames(['ja'], {type:'language', languageDisplay:'standard'}).of('en-US')`, "英語 (アメリカ合衆国)"},
		{`new Intl.DisplayNames(['zh'], {type:'language'}).of('sr-Latn-RS')`, "塞尔维亚语（拉丁文，塞尔维亚）"},
		{`new Intl.DisplayNames(['zh-TW'], {type:'language'}).of('fr')`, "法文"},
		{`new Intl.DisplayNames(['he'], {type:'region'}).of('US')`, "ארצות הברית"},
		{`new Intl.DisplayNames(['pl'], {type:'language'}).of('en-US')`, "angielski amerykański"},
		{`new Intl.DisplayNames(['tr'], {type:'region'}).of('DE')`, "Almanya"},
		{`new Intl.DisplayNames(['sv'], {type:'language'}).of('de')`, "tyska"},
		{`new Intl.DisplayNames(['ko'], {type:'language'}).of('de-IT')`, "독일어(이탈리아)"},
		{`new Intl.DisplayNames(['ar'], {type:'currency'}).of('EUR')`, "يورو"},
		{`new Intl.DisplayNames(['en'], {type:'currency'}).of('USD')`, "US Dollar"},
		{`new Intl.DisplayNames(['fr'], {type:'dateTimeField', style:'short'}).of('year')`, "an"},
		{`new Intl.DisplayNames(['es'], {type:'script'}).of('Latn')`, "latino"},
		{`new Intl.DisplayNames(['en'], {type:'language'}).of('de-1996')`, "German (1996)"},
		{`new Intl.DisplayNames(['en'], {type:'language'}).of('en-US-posix')`, "American English (POSIX)"},
		{`new Intl.DisplayNames(['es'], {type:'language', style:'short'}).of('en-US-posix')`, "inglés (EE. UU.) (POSIX)"},
		{`new Intl.DisplayNames(['en'], {type:'language'}).of('de-Latn-1996-fonipa')`, "German (Latin, 1996_FONIPA)"},
		{`new Intl.DisplayNames(['ja'], {type:'language', languageDisplay:'standard'}).of('sw-CD')`, "スワヒリ語 (コンゴ民主共和国[キンシャサ])"},
		{`new Intl.DisplayNames(['en'], {type:'language'}).of('xx-US')`, "xx (United States)"},
		{`String(new Intl.DisplayNames(['en'], {type:'language', fallback:'none'}).of('xx-US'))`, "undefined"},
		{`String(new Intl.DisplayNames(['en'], {type:'language', fallback:'none'}).of('de-1996'))`, "undefined"},
		{`new Intl.DisplayNames(['en'], {type:'region', style:'short'}).of('GB')`, "UK"},
		{`new Intl.DisplayNames(['he-IL'], {type:'region'}).resolvedOptions().locale`, "he-IL"},
		{`Intl.DisplayNames.supportedLocalesOf(['sv', 'xx']).join()`, "sv"},
		// percent: U+00A0 before % in fr (ICU 7x), none in fr-CH/de-CH/es-419
		{`new Intl.NumberFormat('fr-FR', {style:'percent', maximumFractionDigits:8}).format(0.0177087815)`, "1,77087815\u00a0%"},
		{`new Intl.NumberFormat('fr', {style:'percent'}).format(0.5)`, "50\u00a0%"},
		{`new Intl.NumberFormat('fr-CH', {style:'percent'}).format(0.5)`, "50%"},
		{`new Intl.NumberFormat('de-CH', {style:'percent'}).format(0.5)`, "50%"},
		{`new Intl.NumberFormat('es-MX', {style:'percent'}).format(0.5)`, "50%"},
		{`new Intl.NumberFormat('de', {style:'percent'}).format(0.5)`, "50\u00a0%"},
		{`(1234567.5).toLocaleString('fr-FR')`, "1\u202f234\u202f567,5"},
		{`new Intl.NumberFormat('de-CH').format(1234567.5)`, "1'234'567.5"},
		{`new Intl.NumberFormat('en-IN').format(1234567.5)`, "12,34,567.5"},
		{`new Intl.NumberFormat('es-AR').format(1234.5)`, "1.234,5"},
		// ar defaults to latn digits since CLDR 42; arab-digit regions keep ALM
		{`new Intl.NumberFormat('ar').format(-1234.5)`, "\u200e-1,234.5"},
		{`new Intl.NumberFormat('ar', {style:'percent'}).format(0.5)`, "50\u200e%\u200e"},
		{`new Intl.NumberFormat('ar-EG').format(-1234.5)`, "\u061c-١٬٢٣٤٫٥"},
		{`new Intl.NumberFormat('ar-EG', {style:'percent'}).format(0.5)`, "٥٠٪\u061c"},
		// currency patterns and symbols
		{`new Intl.NumberFormat('de-CH', {style:'currency', currency:'CHF'}).format(-1234.5)`, "CHF-1'234.50"},
		{`new Intl.NumberFormat('de-AT', {style:'currency', currency:'EUR'}).format(1234.5)`, "€\u00a01.234,50"},
		{`new Intl.NumberFormat('nl', {style:'currency', currency:'EUR'}).format(-5)`, "€\u00a0-5,00"},
		{`new Intl.NumberFormat('en-AU', {style:'currency', currency:'USD'}).format(5)`, "USD\u00a05.00"},
		{`new Intl.NumberFormat('fr', {style:'currency', currency:'JPY'}).format(1234)`, "1\u202f234\u00a0JPY"},
		{`new Intl.NumberFormat('ar', {style:'currency', currency:'USD', currencySign:'accounting'}).format(-5)`, "(\u061c5.00\u00a0US$)"},
		{`new Intl.NumberFormat('fr', {style:'currency', currency:'USD', currencyDisplay:'name'}).format(2)`, "2,00 dollars des États-Unis"},
		{`new Intl.NumberFormat('de', {style:'currency', currency:'EUR', currencyDisplay:'name'}).format(1)`, "1,00 Euro"},
		// units
		{`new Intl.NumberFormat('fr', {style:'unit', unit:'kilometer-per-hour'}).format(50)`, "50\u202fkm/h"},
		{`new Intl.NumberFormat('fr', {style:'unit', unit:'liter', unitDisplay:'long'}).format(2)`, "2\u00a0litres"},
		{`new Intl.NumberFormat('de', {style:'unit', unit:'kilometer', unitDisplay:'long'}).format(3)`, "3 Kilometer"},
		{`new Intl.NumberFormat('ja', {style:'unit', unit:'kilometer', unitDisplay:'long'}).format(3)`, "3 キロメートル"},
		{`new Intl.NumberFormat('ru', {style:'unit', unit:'hour', unitDisplay:'long'}).format(5)`, "5 часов"},
		{`new Intl.NumberFormat('en-GB', {style:'unit', unit:'kilometer', unitDisplay:'long'}).format(5)`, "5 kilometres"},
		{`new Intl.NumberFormat('fr', {style:'unit', unit:'byte-per-second', unitDisplay:'long'}).format(3)`, "3\u00a0octets par seconde"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'kilobyte-per-second'}).format(3)`, "3 kB/s"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'kilometer-per-hour'}).format(-3)`, "-3 km/h"},
		{`new Intl.NumberFormat('ar', {style:'unit', unit:'liter', unitDisplay:'long'}).format(1)`, "لتر"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'kilometer'}).formatToParts(3).map(p => p.type + ':' + p.value).join()`, "integer:3,literal: ,unit:km"},
		// formatRange: ICU collapse heuristics and per-locale separators
		{`new Intl.NumberFormat('en').formatRange(3, 5)`, "3–5"},
		{`new Intl.NumberFormat('en').formatRange(-3, 5)`, "-3 – 5"},
		{`new Intl.NumberFormat('en', {style:'percent'}).formatRange(0.03, 0.05)`, "3% – 5%"},
		{`new Intl.NumberFormat('fr', {style:'percent'}).formatRange(0.03, 0.05)`, "3–5\u00a0%"},
		{`new Intl.NumberFormat('en-GB', {style:'currency', currency:'USD'}).formatRange(3, 5)`, "US$3.00–5.00"},
		{`new Intl.NumberFormat('en', {style:'currency', currency:'USD'}).formatRange(3, 5)`, "$3.00 – $5.00"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'kilometer', unitDisplay:'long'}).formatRange(3, 5)`, "3–5 kilometers"},
		{`new Intl.NumberFormat('es').formatRange(3, 5)`, "3-5"},
		{`new Intl.NumberFormat('pt-PT').formatRange(3, 5)`, "3 - 5"},
		{`new Intl.NumberFormat('ja').formatRange(3, 5)`, "3～5"},
		{`new Intl.NumberFormat('en', {style:'percent'}).formatRangeToParts(0.03, 0.05).map(p => p.source).join()`, "startRange,startRange,shared,endRange,endRange"},
	}
	rt := New()
	for _, c := range cases {
		v, err := rt.RunScript("t.js", c.src)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if got := v.StringValue(); got != c.want {
			t.Errorf("%s\n got  %q\n want %q", c.src, got, c.want)
		}
	}
}

// TestIntlLocaleDataTables checks the embedded name and unit tables load
// and cover the locales the brief requires.
func TestIntlLocaleDataTables(t *testing.T) {
	for _, l := range []string{"en", "fr", "de", "es", "it", "pt", "nl", "ja", "zh", "ko", "ru", "ar", "he", "pl", "tr", "sv", "zh-Hant", "pt-PT"} {
		tb := dnTableFor(l)
		if tb == nil {
			t.Fatalf("no DisplayNames data for %s", l)
		}
		if tb.name(dnLanguage, "long", "fr") == "" || tb.name(dnRegion, "long", "DE") == "" || tb.name(dnCurrency, "long", "EUR") == "" {
			t.Errorf("%s: missing core names", l)
		}
	}
	for _, k := range []string{"en", "fr-CA", "es-MX", "zh-TW", "ar-EG", "xx"} {
		if unitTableFor(k) == nil {
			t.Errorf("no unit data for %s", k)
		}
	}
	// a corrupt container must not panic and yields no data
	if c, e := parseIntlBin("IDN1\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01", "IDN1"); c != "" || len(e) != 0 {
		t.Errorf("corrupt container parsed: %q %v", c, e)
	}
	if s := inflateString("not deflate data"); strings.Contains(s, "x") {
		t.Errorf("inflate of junk: %q", s)
	}
}
