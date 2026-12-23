package js

import (
	"strings"
	"testing"
	"time"
)

func TestIntlFormatting(t *testing.T) {
	cases := []struct{ src, want string }{
		{`new Intl.NumberFormat().format(1234567.891)`, "1,234,567.891"},
		{`new Intl.NumberFormat('de-DE').format(1234567.891)`, "1.234.567,891"},
		{`new Intl.NumberFormat('fr-FR').format(1234567.891)`, "1\u202f234\u202f567,891"},
		{`new Intl.NumberFormat('es').format(1234) + ' ' + new Intl.NumberFormat('es').format(12345)`, "1234 12.345"},
		{`new Intl.NumberFormat('it').format(1234.5) + ' ' + new Intl.NumberFormat('it').format(12345.5)`, "1234,5 12.345,5"},
		{`new Intl.NumberFormat('pt-BR').format(1234.5)`, "1.234,5"},
		{`new Intl.NumberFormat('nl').format(1234.5)`, "1.234,5"},
		{`new Intl.NumberFormat('ru').format(1234.5)`, "1\u00a0234,5"},
		{`new Intl.NumberFormat('ja').format(1234.5)`, "1,234.5"},
		{`new Intl.NumberFormat('zh').format(1234.5)`, "1,234.5"},
		{`new Intl.NumberFormat('ko').format(1234.5)`, "1,234.5"},
		{`new Intl.NumberFormat('ar-EG').format(1234567.891)`, "١٬٢٣٤٬٥٦٧٫٨٩١"},
		{`new Intl.NumberFormat('en-US', {style:'currency', currency:'USD'}).format(-1234.5)`, "-$1,234.50"},
		{`new Intl.NumberFormat('de-DE', {style:'currency', currency:'EUR'}).format(1234.5)`, "1.234,50\u00a0€"},
		{`new Intl.NumberFormat('ja-JP', {style:'currency', currency:'JPY'}).format(1234.5)`, "￥1,235"},
		{`new Intl.NumberFormat('en', {style:'currency', currency:'USD', currencySign:'accounting'}).format(-5)`, "($5.00)"},
		{`new Intl.NumberFormat('en', {style:'currency', currency:'EUR', currencyDisplay:'name'}).format(1)`, "1.00 euros"},
		{`new Intl.NumberFormat('en', {style:'percent'}).format(0.256)`, "26%"},
		{`new Intl.NumberFormat('en', {notation:'compact'}).format(1234)`, "1.2K"},
		{`new Intl.NumberFormat('en', {notation:'compact'}).format(999999)`, "1M"},
		{`new Intl.NumberFormat('en', {notation:'compact', compactDisplay:'long'}).format(1234567)`, "1.2 million"},
		{`new Intl.NumberFormat('ja', {notation:'compact'}).format(123456789)`, "1.2億"},
		{`new Intl.NumberFormat('en', {notation:'scientific'}).format(123456)`, "1.235E5"},
		{`new Intl.NumberFormat('en', {notation:'engineering'}).format(123456)`, "123.456E3"},
		{`new Intl.NumberFormat('en', {signDisplay:'always'}).format(5)`, "+5"},
		{`new Intl.NumberFormat('en').format(-0)`, "-0"},
		{`new Intl.NumberFormat('en', {maximumSignificantDigits:3}).format(123456)`, "123,000"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'kilometer-per-hour'}).format(50)`, "50 km/h"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'liter', unitDisplay:'long'}).format(16)`, "16 liters"},
		{`new Intl.NumberFormat().format(12345678901234567890n)`, "12,345,678,901,234,567,890"},
		{`new Intl.NumberFormat().format("1234567891234567891.5")`, "1,234,567,891,234,567,891.5"},
		{`new Intl.NumberFormat('en', {maximumFractionDigits:0, roundingMode:'halfEven'}).format(2.5)`, "2"},
		{`new Intl.NumberFormat('en', {maximumFractionDigits:2, minimumFractionDigits:2, roundingIncrement:5}).format(1.23)`, "1.25"},
		{`new Intl.NumberFormat('en').formatRange(3, 5)`, "3–5"},
		{`new Intl.NumberFormat('en').formatToParts(-1234.5).map(p => p.type).join()`, "minusSign,integer,group,integer,decimal,fraction"},
		{`(1234.5).toLocaleString() + ' ' + (1234.5).toLocaleString('de-DE')`, "1,234.5 1.234,5"},
		{`(12345n).toLocaleString('de')`, "12.345"},
		{`new Intl.PluralRules('en').select(1) + new Intl.PluralRules('en').select(2)`, "oneother"},
		{`new Intl.PluralRules('en', {type:'ordinal'}).select(22)`, "two"},
		{`new Intl.PluralRules('ru').select(5) + new Intl.PluralRules('ru').select(2)`, "manyfew"},
		{`Intl.getCanonicalLocales(['EN-us', 'zh-hant-tw']).join()`, "en-US,zh-Hant-TW"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'UTC'}).format(D)`, "12/25/2020"},
		{`new Intl.DateTimeFormat('en-GB', {timeZone:'UTC'}).format(D)`, "25/12/2020"},
		{`new Intl.DateTimeFormat('de-DE', {timeZone:'UTC'}).format(D)`, "25.12.2020"},
		{`new Intl.DateTimeFormat('ja-JP', {timeZone:'UTC'}).format(D)`, "2020/12/25"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'America/New_York', dateStyle:'full', timeStyle:'long'}).format(D)`, "Friday, December 25, 2020 at 10:04:05 AM EST"},
		{`new Intl.DateTimeFormat('fr-FR', {timeZone:'Europe/Paris', dateStyle:'full', timeStyle:'short'}).format(D)`, "vendredi 25 décembre 2020 à 16:04"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'UTC', hour:'numeric', minute:'2-digit'}).format(D)`, "3:04 PM"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'UTC', hour12:false, hour:'numeric', minute:'numeric', second:'numeric'}).format(D)`, "15:04:05"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'UTC', weekday:'long', month:'short', day:'numeric'}).format(D)`, "Friday, Dec 25"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'America/Los_Angeles', timeZoneName:'short', hour:'numeric', minute:'numeric'}).format(D)`, "7:04 AM PST"},
		{`new Intl.DateTimeFormat('en-US', {timeZone:'Asia/Kolkata', timeZoneName:'shortOffset', hour:'numeric'}).format(D)`, "8 PM GMT+5:30"},
		{`new Intl.DateTimeFormat('ko-KR', {timeZone:'UTC', dateStyle:'long'}).format(D)`, "2020년 12월 25일"},
		{`new Intl.DateTimeFormat('ru', {timeZone:'UTC', month:'long', year:'numeric'}).format(D)`, "декабрь 2020 г."},
		{`new Intl.DateTimeFormat('en', {timeZone:'UTC', hour:'2-digit', minute:'2-digit'}).formatToParts(D).map(p => p.type + '=' + p.value).join()`, "hour=03,literal=:,minute=04,literal= ,dayPeriod=PM"},
		{`D.toLocaleString('en-US', {timeZone:'UTC'})`, "12/25/2020, 3:04:05 PM"},
		{`D.toLocaleDateString('de-DE', {timeZone:'UTC', dateStyle:'medium'})`, "25.12.2020"},
		{`D.toLocaleTimeString('en-US', {timeZone:'UTC'})`, "3:04:05 PM"},
		{`new Intl.RelativeTimeFormat('en', {numeric:'auto'}).format(-1, 'day')`, "yesterday"},
		{`new Intl.RelativeTimeFormat('en').format(2, 'weeks')`, "in 2 weeks"},
		{`new Intl.RelativeTimeFormat('de').format(-3, 'day')`, "vor 3 Tagen"},
		{`new Intl.RelativeTimeFormat('ru').format(5, 'day')`, "через 5 дней"},
		{`new Intl.ListFormat('en').format(['a','b','c'])`, "a, b, and c"},
		{`new Intl.ListFormat('en', {type:'disjunction'}).format(['a','b'])`, "a or b"},
		{`['b','a','C','ä'].sort(new Intl.Collator('de').compare).join()`, "a,ä,b,C"},
		{`['a10','a2','a1'].sort(new Intl.Collator('en', {numeric:true}).compare).join()`, "a1,a2,a10"},
		{`'a'.localeCompare('B') + ' ' + 'a'.localeCompare('á', 'en', {sensitivity:'base'})`, "-1 0"},
		{`[...new Intl.Segmenter('en', {granularity:'word'}).segment('Hello, world!')].filter(s => s.isWordLike).map(s => s.segment).join('|')`, "Hello|world"},
		{`[...new Intl.Segmenter().segment('e\u0301👨‍👩‍👧x')].map(s => s.index).join()`, "0,2,10"},
		{`new Intl.Segmenter().segment('a👍b').containing(2).segment`, "👍"},
		{`String([...new Intl.Segmenter('en', {granularity:'sentence'}).segment('Hi there. How are you? Fine.')].length)`, "3"},
		{`new Intl.Locale('en-Latn-US', {hourCycle:'h12'}).toString()`, "en-Latn-US-u-hc-h12"},
		{`new Intl.Locale('en').maximize().toString()`, "en-Latn-US"},
		{`new Intl.DisplayNames(['en'], {type:'region'}).of('US')`, "United States"},
		{`Object.prototype.toString.call(Intl)`, "[object Intl]"},
		{`'istanbul'.toLocaleUpperCase('tr')`, "İSTANBUL"},
		{`[1234.5, 2].toLocaleString('de-DE')`, "1.234,5,2"},
		{`typeof Intl.DateTimeFormat.supportedLocalesOf`, "function"},
		{`Intl.NumberFormat.supportedLocalesOf(['fr', 'xx']).join()`, "fr"},
	}
	rt := New()
	if _, err := rt.RunScript("init.js", `var D = new Date(Date.UTC(2020, 11, 25, 15, 4, 5, 123));`); err != nil {
		t.Fatal(err)
	}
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

func TestIntlErrors(t *testing.T) {
	cases := []struct{ src, want string }{
		{`new Intl.NumberFormat('en', {style:'currency'})`, "TypeError"},
		{`new Intl.NumberFormat('en', {style:'currency', currency:'US'})`, "RangeError"},
		{`new Intl.NumberFormat('en', {maximumFractionDigits:101})`, "RangeError"},
		{`new Intl.NumberFormat('en', {minimumFractionDigits:3, maximumFractionDigits:1})`, "RangeError"},
		{`new Intl.NumberFormat('en', {style:'unit', unit:'parsec'})`, "RangeError"},
		{`new Intl.NumberFormat('x-invalid-tag_')`, "RangeError"},
		{`new Intl.DateTimeFormat('en', {timeZone:'Mars/Olympus'})`, "RangeError"},
		{`new Intl.DateTimeFormat('en', {timeZone:'../../etc/passwd'})`, "RangeError"},
		{`new Intl.DateTimeFormat('en', {dateStyle:'full', hour:'numeric'})`, "TypeError"},
		{`new Intl.DateTimeFormat('en').format(NaN)`, "RangeError"},
		{`new Intl.RelativeTimeFormat('en').format(1, 'fortnight')`, "RangeError"},
		{`new Intl.ListFormat('en').format([1, 2])`, "TypeError"},
		{`Intl.PluralRules()`, "TypeError"},
		{`new Intl.DisplayNames('en', {})`, "TypeError"},
		{`Intl.getCanonicalLocales(['en', 5])`, "TypeError"},
	}
	rt := New()
	for _, c := range cases {
		_, err := rt.RunScript("t.js", c.src)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %s", c.src, err, c.want)
		}
	}
}

// TestIntlHostile checks that hostile inputs to Intl stay bounded.
func TestIntlHostile(t *testing.T) {
	cases := []string{
		`new Intl.NumberFormat('en', {maximumFractionDigits:100, minimumFractionDigits:100}).format("1e100000")`,
		`new Intl.NumberFormat('en', {maximumFractionDigits:100}).format("1e-99999999999")`,
		`new Intl.NumberFormat('en', {minimumIntegerDigits:21, maximumFractionDigits:100, minimumFractionDigits:100}).format(-1.7976931348623157e308)`,
		`new Intl.NumberFormat('en').format("0x" + "f".repeat(100000))`,
		`new Intl.NumberFormat('en', {notation:'compact'}).format(1e308)`,
		`var a = []; for (var i = 0; i < 2000; i++) a.push('en'); try { Intl.getCanonicalLocales(a) } catch (e) {}`,
		`var s = [...new Intl.Segmenter('en', {granularity:'word'}).segment('ab cd. '.repeat(20000))].length`,
		`new Intl.Segmenter('en', {granularity:'sentence'}).segment('A. '.repeat(1e6)).containing(5)`,
		`new Intl.Collator('en').compare('a'.repeat(1e6) + 'b', 'a'.repeat(1e6) + 'c')`,
		`new Intl.DateTimeFormat('en', {timeZone:'+23:59', dateStyle:'full', timeStyle:'full'}).format(8.64e15)`,
		`new Intl.DateTimeFormat('en', {timeZone:'UTC', era:'long', year:'numeric'}).format(-8.64e15)`,
		`'a'.toLocaleUpperCase({length: 1e9, 0: 'en'})`,
		`new Intl.NumberFormat(undefined, new Proxy({}, {get(t, k) { return undefined }})).format(1)`,
	}
	for _, src := range cases {
		rt := New()
		rt.SetMemoryLimit(256 << 20)
		rt.SetTimeLimit(5 * time.Second)
		start := time.Now()
		reviewNoPanic(t, src, func() { rt.RunScript("h.js", src) })
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("%s: took %v", src, d)
		}
	}
}
