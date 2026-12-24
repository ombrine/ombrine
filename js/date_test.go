package js

import (
	"testing"
	"time"
)

func dateRuntime(t *testing.T, zone string) *Runtime {
	t.Helper()
	rt := New()
	var loc *time.Location
	switch zone {
	case "UTC":
		loc = time.UTC
	case "NY":
		l, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Skip("tzdata for America/New_York not available")
		}
		loc = l
	case "+0100":
		loc = time.FixedZone("CET", 3600)
	}
	rt.SetTimeZone(loc)
	return rt
}

func runDateCases(t *testing.T, zone string, cases [][2]string) {
	t.Helper()
	rt := dateRuntime(t, zone)
	for _, c := range cases {
		v, err := rt.RunScript("t.js", c[0])
		if err != nil {
			t.Errorf("%s: %s: error %v", zone, c[0], err)
			continue
		}
		s, err := rt.ToString(v)
		if err != nil {
			t.Errorf("%s: %s: ToString error %v", zone, c[0], err)
			continue
		}
		if s != c[1] {
			t.Errorf("%s: %s\n got  %q\n want %q", zone, c[0], s, c[1])
		}
	}
}

func TestDateUTC(t *testing.T) {
	runDateCases(t, "UTC", [][2]string{
		{`Date.UTC(2022, 2, 1)`, "1646092800000"},
		{`Date.UTC(1970, 0)`, "0"},
		{`Date.UTC(99, 0)`, "915148800000"},
		{`Date.UTC()`, "NaN"},
		{`Date.UTC(2020, 1, 29, 12, 30, 15, 250)`, "1582979415250"},
		{`Date.UTC(2020, 13, 1)`, "1612137600000"},
		{`new Date(0).toISOString()`, "1970-01-01T00:00:00.000Z"},
		{`new Date(-1).toISOString()`, "1969-12-31T23:59:59.999Z"},
		{`new Date(8.64e15).toISOString()`, "+275760-09-13T00:00:00.000Z"},
		{`new Date(-8.64e15).toISOString()`, "-271821-04-20T00:00:00.000Z"},
		{`new Date(8.64e15 + 1).getTime()`, "NaN"},
		{`new Date(Date.UTC(-1, 0, 1)).toISOString()`, "-000001-01-01T00:00:00.000Z"},
		{`new Date(Date.UTC(10000, 0, 1)).toISOString()`, "+010000-01-01T00:00:00.000Z"},
		{`var d = new Date(Date.UTC(0, 0, 1)); d.setUTCFullYear(0); d.toISOString()`, "0000-01-01T00:00:00.000Z"},
		{`new Date(2022, 2, 1, 10).toString()`, "Tue Mar 01 2022 10:00:00 GMT+0000 (Coordinated Universal Time)"},
		{`new Date(2022, 2, 1, 10).toUTCString()`, "Tue, 01 Mar 2022 10:00:00 GMT"},
		{`Date.prototype.toGMTString === Date.prototype.toUTCString`, "true"},
		{`new Date(2022, 2, 1, 10).toDateString()`, "Tue Mar 01 2022"},
		{`new Date(2022, 2, 1, 10, 5, 7).toTimeString()`, "10:05:07 GMT+0000 (Coordinated Universal Time)"},
		{`new Date(2022, 2, 1, 13, 5, 7).toLocaleString()`, "3/1/2022, 1:05:07 PM"},
		{`new Date(2022, 2, 1, 0, 5, 7).toLocaleTimeString()`, "12:05:07 AM"},
		{`new Date(2022, 11, 31).toLocaleDateString()`, "12/31/2022"},
		{`new Date(NaN).toString()`, "Invalid Date"},
		{`String(new Date(NaN))`, "Invalid Date"},
		{`try { new Date(NaN).toISOString() } catch (e) { e.name }`, "RangeError"},
		{`new Date(NaN).toJSON()`, "null"},
		{`JSON.stringify({d: new Date(0)})`, `{"d":"1970-01-01T00:00:00.000Z"}`},
		{`new Date(0).getTimezoneOffset()`, "0"},
		{`new Date(2022, 0, 31).getDay()`, "1"},
		{`new Date(1969, 11, 31).getDay()`, "3"},
		{`typeof Date()`, "string"},
		{`Date.length`, "7"},
		{`Object.prototype.toString.call(new Date)`, "[object Date]"},
		{`new Date(2020, 0, 1).getYear()`, "120"},
		{`var d = new Date(2020, 0, 1); d.setYear(99); d.getFullYear()`, "1999"},
	})
}

func TestDateParse(t *testing.T) {
	runDateCases(t, "UTC", [][2]string{
		{`Date.parse("2022-03-01")`, "1646092800000"},
		{`Date.parse("2022-03")`, "1646092800000"},
		{`Date.parse("2022")`, "1640995200000"},
		{`Date.parse("2022-03-01T10:00:00Z")`, "1646128800000"},
		{`Date.parse("2022-03-01T10:00:00.5Z")`, "1646128800500"},
		{`Date.parse("2022-03-01T10:00:00.123456Z")`, "1646128800123"},
		{`Date.parse("2022-03-01T10:00:00+01:00")`, "1646125200000"},
		{`Date.parse("2022-03-01T10:00:00-0130")`, "1646134200000"},
		{`Date.parse("2022-03-01T10:00")`, "1646128800000"},
		{`Date.parse("2022-03-01 10:00")`, "1646128800000"},
		{`Date.parse("+002022-03-01T00:00:00Z")`, "1646092800000"},
		{`Date.parse("-000000-01-01T00:00:00Z")`, "NaN"},
		{`Date.parse("2022-02-30")`, "1646179200000"}, // V8 rolls the day over (March 2)
		{`Date.parse("2022-13-01")`, "NaN"},
		{`Date.parse("2022-03-01T25:00Z")`, "NaN"},
		{`Date.parse("2022-03-01T24:00:00Z")`, "1646179200000"},
		{`Date.parse("Tue Mar 01 2022 10:00:00 GMT+0100 (Central European Standard Time)")`, "1646125200000"},
		{`Date.parse("Tue, 01 Mar 2022 09:00:00 GMT")`, "1646125200000"},
		{`Date.parse("1 Mar 2022 10:00:00 GMT")`, "1646128800000"},
		{`Date.parse("March 1, 2022")`, "1646092800000"},
		{`Date.parse("Mar 1 2022 10:30 PM")`, "1646173800000"},
		{`Date.parse("2022/03/01 10:00")`, "1646128800000"},
		{`Date.parse("3/1/2022")`, "1646092800000"},
		{`Date.parse("12/25/99")`, "946080000000"},
		{`Date.parse("Thu, 01 Jan 1970 00:00:00 GMT-0500")`, "18000000"},
		{`Date.parse("Thu Jan 01 1970 00:00:00 EST")`, "18000000"},
		{`Date.parse("")`, "NaN"},
		{`Date.parse("garbage")`, "NaN"},
		{`Date.parse("2022-03-01T10:00:00Zjunk")`, "NaN"},
		{`Date.parse("x".repeat(5000))`, "NaN"},
		{`var d = new Date(2022, 5, 15, 13, 14, 15); Date.parse(d.toString()) === Math.floor(d.getTime()/1000)*1000`, "true"},
		{`var d = new Date(1234567890123); Date.parse(d.toUTCString()) === 1234567890000`, "true"},
		{`var d = new Date(1234567890123); Date.parse(d.toISOString()) === 1234567890123`, "true"},
		{`new Date("2022-03-01T10:00:00Z").getTime()`, "1646128800000"},
		{`new Date(new Date(5)).getTime()`, "5"},
		{`new Date("5").getTime() === new Date(2001, 4).getTime()`, "true"}, // V8: a lone number is the month of 2001
	})
}

func TestDateSetters(t *testing.T) {
	runDateCases(t, "UTC", [][2]string{
		{`var d = new Date(2022, 0, 31); d.setMonth(1); d.toISOString()`, "2022-03-03T00:00:00.000Z"},
		{`var d = new Date(2022, 0, 1); d.setDate(0); d.toISOString()`, "2021-12-31T00:00:00.000Z"},
		{`var d = new Date(2022, 0, 1); d.setHours(25, 61, 61, 1001); d.toISOString()`, "2022-01-02T02:02:02.001Z"},
		{`var d = new Date(2022, 0, 1); d.setMinutes(-1); d.toISOString()`, "2021-12-31T23:59:00.000Z"},
		{`var d = new Date(2022, 0, 1); d.setSeconds(30, 5); d.toISOString()`, "2022-01-01T00:00:30.005Z"},
		{`var d = new Date(2022, 0, 1); d.setMilliseconds(1500); d.toISOString()`, "2022-01-01T00:00:01.500Z"},
		{`var d = new Date(2022, 0, 1); d.setFullYear(2020, 1, 29); d.toISOString()`, "2020-02-29T00:00:00.000Z"},
		{`var d = new Date(NaN); d.setFullYear(2020); d.toISOString()`, "2020-01-01T00:00:00.000Z"},
		{`var d = new Date(NaN); d.setMonth(1)`, "NaN"},
		{`var d = new Date(0); d.setTime(86400000); d.getUTCDate()`, "2"},
		{`var d = new Date(0); d.setTime("x")`, "NaN"},
		{`var d = new Date(0); d.setUTCHours(12); d.getUTCHours()`, "12"},
		{`var d = new Date(0); d.setHours()`, "NaN"},
		{`var d = new Date(0); d.setUTCMonth(11, 31); d.toISOString()`, "1970-12-31T00:00:00.000Z"},
		{`var d = new Date(0); d.setUTCFullYear(275760, 8, 14); d.getTime()`, "NaN"},
		{`var n = 0; var d = new Date(NaN); d.setMonth({valueOf(){n++; return 1}}); n`, "1"},
		{`try { Date.prototype.getTime.call({}) } catch (e) { e instanceof TypeError }`, "true"},
		{`try { Date.prototype.getTime.call(Date.prototype) } catch (e) { e instanceof TypeError }`, "true"},
	})
}

func TestDateToPrimitive(t *testing.T) {
	runDateCases(t, "UTC", [][2]string{
		{`new Date(0) + 1`, "Thu Jan 01 1970 00:00:00 GMT+0000 (Coordinated Universal Time)1"},
		{`new Date(5) - 1`, "4"},
		{`+new Date(7)`, "7"},
		{`new Date(0)[Symbol.toPrimitive]("number")`, "0"},
		{`new Date(0)[Symbol.toPrimitive]("default")`, "Thu Jan 01 1970 00:00:00 GMT+0000 (Coordinated Universal Time)"},
		{`try { new Date(0)[Symbol.toPrimitive]("bogus") } catch (e) { e.name }`, "TypeError"},
		{`Object.getOwnPropertyDescriptor(Date.prototype, Symbol.toPrimitive).writable`, "false"},
		{`new Date(0) == new Date(0).toString()`, "true"},
		{`class D extends Date { foo() { return this.getUTCFullYear() } }; new D(0).foo()`, "1970"},
		{`class E extends Date {}; new E(0) instanceof Date`, "true"},
	})
}

func TestDateFixedZone(t *testing.T) {
	runDateCases(t, "+0100", [][2]string{
		{`new Date(2022, 2, 1, 10).toString()`, "Tue Mar 01 2022 10:00:00 GMT+0100 (Central European Standard Time)"},
		{`new Date(2022, 2, 1, 10).toISOString()`, "2022-03-01T09:00:00.000Z"},
		{`new Date(0).getTimezoneOffset()`, "-60"},
		{`new Date(0).getHours()`, "1"},
		{`Date.parse("2022-03-01T10:00:00")`, "1646125200000"},
		{`Date.parse("2022-03-01")`, "1646092800000"},
		{`Date.parse("2022/03/01")`, "1646089200000"},
	})
}

func TestDateDST(t *testing.T) {
	runDateCases(t, "NY", [][2]string{
		{`new Date(2022, 0, 15).getTimezoneOffset()`, "300"},
		{`new Date(2022, 6, 15).getTimezoneOffset()`, "240"},
		{`new Date(2022, 6, 15, 12).toString()`, "Fri Jul 15 2022 12:00:00 GMT-0400 (Eastern Daylight Time)"},
		{`new Date(2022, 0, 15, 12).toString()`, "Sat Jan 15 2022 12:00:00 GMT-0500 (Eastern Standard Time)"},
		// spring forward: 2:30 does not exist -> 3:30 EDT
		{`new Date(2022, 2, 13, 2, 30).toISOString()`, "2022-03-13T07:30:00.000Z"},
		{`new Date(2022, 2, 13, 2, 30).getHours()`, "3"},
		// fall back: 1:30 is ambiguous -> earlier (EDT)
		{`new Date(2022, 10, 6, 1, 30).toISOString()`, "2022-11-06T05:30:00.000Z"},
		{`new Date(Date.UTC(2022, 10, 6, 6, 30)).getHours()`, "1"},
		{`new Date(2022, 6, 15, 12).toISOString()`, "2022-07-15T16:00:00.000Z"},
		{`var d = new Date(2022, 2, 12, 12); d.setDate(14); d.getHours()`, "12"},
		{`Date.parse("2022-07-15T12:00:00")`, "1657900800000"},
	})
}

func TestDateNow(t *testing.T) {
	rt := New()
	fixed := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	rt.SetNow(func() time.Time { return fixed })
	rt.SetTimeZone(time.UTC)
	v, err := rt.RunScript("t.js", `Date.now() === new Date().getTime() && new Date().toISOString()`)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := rt.ToString(v)
	if s != "2024-05-06T07:08:09.000Z" {
		t.Fatalf("got %q", s)
	}
}

func TestCivilRoundTrip(t *testing.T) {
	for d := int64(-100000000); d <= 100000000; d += 7919 {
		y, m, dd := civilFromDays(d)
		if got := daysFromCivil(y, m, dd); got != d {
			t.Fatalf("day %d -> %d-%d-%d -> %d", d, y, m, dd, got)
		}
	}
}
