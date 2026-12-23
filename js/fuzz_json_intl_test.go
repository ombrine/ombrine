package js

import (
	"strings"
	"testing"
	"time"
)

// runFuzzHarness runs a fixed harness script with the fuzz inputs bound to
// globals, under the same limits as FuzzRunScript. A recovered Go panic
// ("internal error") or a script outliving its time limit fails the test;
// ordinary JS exceptions are fine. The harness reports invariant
// violations by throwing an Error whose message starts with "INVARIANT".
func runFuzzHarness(t *testing.T, harness string, globals map[string]Value) {
	t.Helper()
	rt := New()
	rt.SetTimeLimit(200 * time.Millisecond)
	rt.SetMemoryLimit(512 << 20)
	rt.SetMaxCallDepth(2000)
	rt.SetRegExpStepLimit(2_000_000)
	for k, v := range globals {
		if err := rt.Global().Set(rt, k, v); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := rt.RunScript("harness.js", harness)
		if jerr := rt.RunJobsErr(); err == nil {
			err = jerr
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			return
		}
		if msg := err.Error(); strings.Contains(msg, "internal error") || strings.Contains(msg, "INVARIANT") {
			t.Fatalf("%v\ninputs: %v", err, globals)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("harness still running 10s after a 200ms time limit\ninputs: %v", globals)
	}
}

// jsonHarness parses the input; when it parses, stringify must be a fixed
// point after one round trip, and the indented and reviver paths must not
// break.
const jsonHarness = `
var v;
try { v = JSON.parse(input); } catch (e) { if (!(e instanceof SyntaxError)) throw e; v = undefined; }
if (v !== undefined) {
  var s1 = JSON.stringify(v);
  var s2 = JSON.stringify(JSON.parse(s1));
  if (s1 !== s2) throw new Error("INVARIANT stringify round trip: " + s1 + " vs " + s2);
  if (mode & 1) JSON.stringify(v, null, (mode >> 1) & 15);
  if (mode & 32) JSON.parse(input, function (k, x) { return typeof x === "number" ? String(x) : x; });
  if (mode & 64) JSON.stringify(v, function (k, x) { return Array.isArray(x) ? x.slice().reverse() : x; }, "\t");
  if (mode & 128) JSON.rawJSON && typeof v === "number" && JSON.stringify(JSON.rawJSON(s1));
}
`

// FuzzJSON drives JSON.parse / JSON.stringify with arbitrary text.
func FuzzJSON(f *testing.F) {
	for _, s := range []string{
		`{"a":[1,2,{"b":null}],"c":"\u00e9\ud83d\ude00","d":-0.0e-7}`,
		`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[1]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]]`,
		`"\ud800"`, `1e400`, `-0`, `{"__proto__":{"x":1}}`, `{"a":1,"a":2}`,
		`123456789012345678901234567890`, `"` + strings.Repeat(`\\`, 100) + `"`, ` [ true , false , null ] `,
	} {
		f.Add(s, uint8(0))
		f.Add(s, uint8(0xff))
	}
	f.Fuzz(func(t *testing.T, input string, mode uint8) {
		if len(input) > 1<<16 {
			return
		}
		runFuzzHarness(t, jsonHarness, map[string]Value{"input": String(input), "mode": Number(float64(mode))})
	})
}

// intlHarness constructs the Intl service selected by sel with a fuzzed
// locale and options object, and exercises its formatting methods. Only
// the documented exception types may be thrown.
const intlHarness = `
var opts;
try { opts = JSON.parse(optsJSON); } catch (e) { opts = undefined; }
if (opts !== null && typeof opts !== "object") opts = undefined;
var loc = locale.indexOf(",") >= 0 ? locale.split(",") : locale;
var d = new Date(num * 1000);
try {
  switch (sel % 11) {
  case 0: var f = new Intl.NumberFormat(loc, opts); f.format(num); f.formatToParts(num); f.resolvedOptions();
    f.formatRange && f.formatRange(num, num + 1); f.format(BigInt(Math.trunc(num) % 1e15)); break;
  case 1: var f = new Intl.DateTimeFormat(loc, opts); f.format(d); f.formatToParts(d); f.resolvedOptions();
    f.formatRange && f.formatRange(d, new Date(d.getTime() + 86400000)); break;
  case 2: var c = new Intl.Collator(loc, opts); c.compare(locale, optsJSON); ["b", "a", locale, "\u00e4"].sort(c.compare); break;
  case 3: var p = new Intl.PluralRules(loc, opts); p.select(num); p.resolvedOptions(); p.selectRange && p.selectRange(1, num); break;
  case 4: var r = new Intl.RelativeTimeFormat(loc, opts); r.format(num, ["second","minute","hour","day","week","month","quarter","year"][Math.abs(Math.trunc(num)) % 8]); r.formatToParts(num, "day"); break;
  case 5: var l = new Intl.ListFormat(loc, opts); l.format([locale, optsJSON, "x"]); l.formatToParts(["a", "b"]); break;
  case 6: var L = new Intl.Locale(locale, opts); L.toString(); L.maximize().toString(); L.minimize().toString(); L.baseName;
    L.getCalendars && L.getCalendars(); L.getWeekInfo && L.getWeekInfo(); break;
  case 7: var n = new Intl.DisplayNames(loc, opts || {type: "language"}); n.of(locale); n.of("en-US"); break;
  case 8: var s = new Intl.Segmenter(loc, opts); for (var x of s.segment(optsJSON)) {} s.segment(locale).containing(Math.trunc(num) % 64); break;
  case 9: Intl.getCanonicalLocales(loc); Intl.supportedValuesOf(locale); break;
  case 10: num.toLocaleString(loc, opts); d.toLocaleString(loc, opts); d.toLocaleDateString(loc, opts); locale.localeCompare(optsJSON, loc, opts);
    locale.toLocaleUpperCase(loc); break;
  }
} catch (e) {
  if (!(e instanceof RangeError || e instanceof TypeError || e instanceof SyntaxError)) throw e;
}
`

// FuzzIntl drives the Intl constructors and locale-sensitive methods with
// arbitrary locale tags and options.
func FuzzIntl(f *testing.F) {
	for i, s := range [][2]string{
		{"en-US", `{"style":"currency","currency":"EUR","notation":"compact"}`},
		{"de-DE-u-ca-gregory-nu-latn", `{"dateStyle":"full","timeStyle":"long","timeZone":"Asia/Kolkata"}`},
		{"fr", `{"sensitivity":"base","numeric":true}`},
		{"ar-EG", `{"type":"ordinal"}`},
		{"ja-JP", `{"numeric":"auto","style":"narrow"}`},
		{"zh-Hant-TW,en", `{"type":"disjunction"}`},
		{"x-private", `{"region":"ZZ","script":"Zzzz","hourCycle":"h23"}`},
		{"en", `{"type":"region"}`},
		{"th-TH-u-nu-thai", `{"granularity":"word"}`},
		{"collation", `null`},
		{"tr", `{"maximumFractionDigits":100,"minimumIntegerDigits":21,"roundingIncrement":5000}`},
	} {
		f.Add(s[0], s[1], 1234.5678, uint8(i))
	}
	f.Fuzz(func(t *testing.T, locale, optsJSON string, num float64, sel uint8) {
		if len(locale) > 512 || len(optsJSON) > 4096 {
			return
		}
		runFuzzHarness(t, intlHarness, map[string]Value{
			"locale": String(locale), "optsJSON": String(optsJSON), "num": Number(num), "sel": Number(float64(sel)),
		})
	})
}
