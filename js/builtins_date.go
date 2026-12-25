package js

import (
	"math"
	"strconv"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Date: time values are float64 milliseconds since the epoch (NaN = invalid),
// stored in the object's primitive slot (objExtra). All calendar math is done arithmetically so
// that the full ±8.64e15 ms range works; Go's time package is used only to
// look up time zone offsets.

const (
	msPerSecond = 1000.0
	msPerMinute = 60000.0
	msPerHour   = 3600000.0
	msPerDay    = 86400000.0
	maxTimeVal  = 8.64e15
)

var (
	dateDayNames   = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	dateMonthNames = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
)

func dateFloorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// daysFromCivil returns days since 1970-01-01 for the proleptic Gregorian
// date y-m-d (m in 1..12).
func daysFromCivil(y, m, d int64) int64 {
	if m <= 2 {
		y--
	}
	era := dateFloorDiv(y, 400)
	yoe := y - era*400
	mp := (m + 9) % 12
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// civilFromDays is the inverse of daysFromCivil.
func civilFromDays(z int64) (y, m, d int64) {
	z += 719468
	era := dateFloorDiv(z, 146097)
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	y = yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d = doy - (153*mp+2)/5 + 1
	if mp < 10 {
		m = mp + 3
	} else {
		m = mp - 9
	}
	if m <= 2 {
		y++
	}
	return
}

func dateDayOf(t float64) float64 { return math.Floor(t / msPerDay) }

func timeWithinDay(t float64) float64 {
	r := math.Mod(t, msPerDay)
	if r < 0 {
		r += msPerDay
	}
	return r
}

// dateDateFields decomposes a finite time value.
type dateDateFields struct {
	year, month, day         int64 // month 0..11, day 1..31
	hour, min, sec, ms, wday int64
}

func dateSplitTime(t float64) dateDateFields {
	const iMsPerDay = 86400000
	ms := int64(t)
	days := ms / iMsPerDay
	tw := ms % iMsPerDay
	if tw < 0 {
		tw += iMsPerDay
		days--
	}
	y, m, d := civilFromDays(days)
	wd := (days + 4) % 7
	if wd < 0 {
		wd += 7
	}
	return dateDateFields{
		year: y, month: m - 1, day: d,
		hour: tw / 3600000, min: tw / 60000 % 60, sec: tw / 1000 % 60, ms: tw % 1000,
		wday: wd,
	}
}

// dateCache caches broken-down calendar fields and timezone offset bounds
// for a Date object (stored in Object.internal). Entries are keyed by the
// timestamp and *time.Location pointer so mutations (setTime/set*) and
// Runtime.SetTimeZone invalidate them automatically.
type dateCache struct {
	localValid bool
	localTV    float64
	localLoc   *time.Location
	localOff   float64 // UTC offset in ms
	local      dateDateFields

	utcValid bool
	utcTV    float64
	utc      dateDateFields

	tzLoc   *time.Location
	tzStart int64   // inclusive UnixMilli bound
	tzEnd   int64   // exclusive UnixMilli bound
	tzOff   float64 // UTC offset in ms
	tzName  string
}

func dateCacheOf(o *Object) *dateCache {
	if c, ok := o.internal.(*dateCache); ok && c != nil {
		return c
	}
	c := &dateCache{}
	o.internal = c
	return c
}

func dateIsFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func makeTime(h, m, s, ms float64) float64 {
	if !dateIsFinite(h) || !dateIsFinite(m) || !dateIsFinite(s) || !dateIsFinite(ms) {
		return math.NaN()
	}
	// float64() keeps each product rounded on its own: Go may fuse a*b+c
	// into an FMA on some architectures, and V8 does not
	return float64(math.Trunc(h)*msPerHour) + float64(math.Trunc(m)*msPerMinute) + float64(math.Trunc(s)*msPerSecond) + math.Trunc(ms)
}

func makeDay(year, month, date float64) float64 {
	if !dateIsFinite(year) || !dateIsFinite(month) || !dateIsFinite(date) {
		return math.NaN()
	}
	y := math.Trunc(year)
	m := math.Trunc(month)
	dt := math.Trunc(date)
	ym := y + math.Floor(m/12)
	if math.Abs(ym) > 400000 {
		return math.NaN()
	}
	mn := math.Mod(m, 12)
	if mn < 0 {
		mn += 12
	}
	days := daysFromCivil(int64(ym), int64(mn)+1, 1)
	return float64(days) + dt - 1
}

func makeDate(day, tm float64) float64 {
	if !dateIsFinite(day) || !dateIsFinite(tm) {
		return math.NaN()
	}
	r := float64(day*msPerDay) + tm // no FMA (see makeTime)
	if !dateIsFinite(r) {
		return math.NaN()
	}
	return r
}

func timeClip(t float64) float64 {
	if !dateIsFinite(t) || math.Abs(t) > maxTimeVal {
		return math.NaN()
	}
	return math.Trunc(t) + 0 // +0 normalizes -0
}

// ---- time zones ----

func (rt *Runtime) dateLoc() *time.Location {
	if rt.location == nil {
		return time.UTC
	}
	return rt.location
}

// zoneAt returns the UTC offset (ms) and abbreviation in effect at the UTC
// instant t.
func (rt *Runtime) zoneAt(t float64) (float64, string) {
	loc := rt.dateLoc()
	if loc == time.UTC || !dateIsFinite(t) {
		return 0, "UTC"
	}
	if t > maxTimeVal+msPerDay*2 {
		t = maxTimeVal + msPerDay*2
	} else if t < -maxTimeVal-msPerDay*2 {
		t = -maxTimeVal - msPerDay*2
	}
	tm := time.UnixMilli(int64(t)).In(loc)
	name, off := tm.Zone()
	return float64(off) * 1000, name
}

// zoneAtCached looks up the UTC offset (ms) and zone abbreviation at UTC
// instant t, reusing the cached [tzStart, tzEnd) zone interval in c when
// t falls within it for the same *time.Location.
func (rt *Runtime) zoneAtCached(c *dateCache, t float64) (float64, string) {
	loc := rt.dateLoc()
	if loc == time.UTC || !dateIsFinite(t) {
		return 0, "UTC"
	}
	ct := t
	if ct > maxTimeVal+msPerDay*2 {
		ct = maxTimeVal + msPerDay*2
	} else if ct < -maxTimeVal-msPerDay*2 {
		ct = -maxTimeVal - msPerDay*2
	}
	ms := int64(ct)
	if c.tzLoc == loc && ms >= c.tzStart && ms < c.tzEnd {
		return c.tzOff, c.tzName
	}
	tm := time.UnixMilli(ms).In(loc)
	name, off := tm.Zone()
	offMS := float64(off) * 1000
	start, end := tm.ZoneBounds()
	var startMS, endMS int64
	if start.IsZero() {
		startMS = math.MinInt64
	} else if s := start.Unix(); s < -9e12 {
		startMS = math.MinInt64
	} else if s > 9e12 {
		return offMS, name
	} else {
		startMS = start.UnixMilli()
		if start.Nanosecond()%1e6 != 0 {
			startMS++
		}
	}
	if end.IsZero() {
		endMS = math.MaxInt64
	} else if s := end.Unix(); s > 9e12 {
		endMS = math.MaxInt64
	} else if s < -9e12 {
		return offMS, name
	} else {
		endMS = end.UnixMilli()
	}
	if ms >= startMS && ms < endMS {
		c.tzLoc = loc
		c.tzStart = startMS
		c.tzEnd = endMS
		c.tzOff = offMS
		c.tzName = name
	}
	return offMS, name
}

// dateLocalFields returns the cached broken-down local calendar fields and
// UTC offset (ms) for a finite Date timestamp tv.
func (rt *Runtime) dateLocalFields(o *Object, tv float64) (dateDateFields, float64) {
	c := dateCacheOf(o)
	loc := rt.dateLoc()
	if c.localValid && c.localTV == tv && c.localLoc == loc {
		return c.local, c.localOff
	}
	off, _ := rt.zoneAtCached(c, tv)
	f := dateSplitTime(tv + off)
	c.localValid = true
	c.localTV = tv
	c.localLoc = loc
	c.localOff = off
	c.local = f
	return f, off
}

// dateUTCFields returns the cached broken-down UTC calendar fields for a
// finite Date timestamp tv.
func dateUTCFields(o *Object, tv float64) dateDateFields {
	c := dateCacheOf(o)
	if c.utcValid && c.utcTV == tv {
		return c.utc
	}
	f := dateSplitTime(tv)
	c.utcValid = true
	c.utcTV = tv
	c.utc = f
	return f
}

func (rt *Runtime) offsetAt(t float64) float64 {
	o, _ := rt.zoneAt(t)
	return o
}

// localTime converts a UTC time value to local time.
func (rt *Runtime) localTime(t float64) float64 {
	return t + rt.offsetAt(t)
}

// utcFromLocal converts a local time value to UTC (spec UTC(t)). Repeated
// local times use the offset before the transition; skipped times are
// interpreted with the offset before the transition.
func (rt *Runtime) utcFromLocal(t float64) float64 {
	if !dateIsFinite(t) {
		return math.NaN()
	}
	a := rt.offsetAt(t - msPerDay)
	b := rt.offsetAt(t + msPerDay)
	if a == b {
		if rt.offsetAt(t-a) == a {
			return t - a
		}
		c := rt.offsetAt(t - a)
		return t - c
	}
	if rt.offsetAt(t-a) == a {
		return t - a
	}
	if rt.offsetAt(t-b) == b {
		return t - b
	}
	return t - a
}

// ---- formatting ----

func datePad(n int64, w int) string {
	s := strconv.FormatInt(n, 10)
	for len(s) < w {
		s = "0" + s
	}
	return s
}

func dateYearString(y int64) string {
	if y < 0 {
		return "-" + datePad(-y, 4)
	}
	return datePad(y, 4)
}

func (rt *Runtime) tzString(t float64) string {
	off, name := rt.zoneAt(t)
	offMin := int64(off / msPerMinute)
	sign := "+"
	if offMin < 0 {
		sign = "-"
		offMin = -offMin
	}
	s := "GMT" + sign + datePad(offMin/60, 2) + datePad(offMin%60, 2)
	if name != "" {
		s += " (" + dateZoneLongName(name, off) + ")"
	}
	return s
}

var dateZoneNames = map[string]string{
	"UTC":  "Coordinated Universal Time",
	"GMT":  "Greenwich Mean Time",
	"EST":  "Eastern Standard Time",
	"EDT":  "Eastern Daylight Time",
	"CST":  "Central Standard Time",
	"CDT":  "Central Daylight Time",
	"MST":  "Mountain Standard Time",
	"MDT":  "Mountain Daylight Time",
	"PST":  "Pacific Standard Time",
	"PDT":  "Pacific Daylight Time",
	"AKST": "Alaska Standard Time",
	"AKDT": "Alaska Daylight Time",
	"HST":  "Hawaii-Aleutian Standard Time",
	"CET":  "Central European Standard Time",
	"CEST": "Central European Summer Time",
	"EET":  "Eastern European Standard Time",
	"EEST": "Eastern European Summer Time",
	"WET":  "Western European Standard Time",
	"WEST": "Western European Summer Time",
	"BST":  "British Summer Time",
	"IST":  "India Standard Time",
	"JST":  "Japan Standard Time",
	"KST":  "Korean Standard Time",
	"AEST": "Australian Eastern Standard Time",
	"AEDT": "Australian Eastern Daylight Time",
}

func dateZoneLongName(abbr string, off float64) string {
	if n, ok := dateZoneNames[abbr]; ok {
		if abbr == "IST" && off != 19800000 {
			return abbr
		}
		return n
	}
	return abbr
}

func dateDateString(f dateDateFields) string {
	return dateDayNames[f.wday] + " " + dateMonthNames[f.month] + " " + datePad(f.day, 2) + " " + dateYearString(f.year)
}

func dateTimeString(f dateDateFields) string {
	return datePad(f.hour, 2) + ":" + datePad(f.min, 2) + ":" + datePad(f.sec, 2)
}

func (rt *Runtime) dateToString(tv float64) string {
	if math.IsNaN(tv) {
		return "Invalid Date"
	}
	f := dateSplitTime(rt.localTime(tv))
	return dateDateString(f) + " " + dateTimeString(f) + " " + rt.tzString(tv)
}

func dateUtcString(tv float64) string {
	f := dateSplitTime(tv)
	return dateDayNames[f.wday] + ", " + datePad(f.day, 2) + " " + dateMonthNames[f.month] + " " + dateYearString(f.year) + " " + dateTimeString(f) + " GMT"
}

func dateIsoString(tv float64) string {
	f := dateSplitTime(tv)
	var y string
	if f.year >= 0 && f.year <= 9999 {
		y = datePad(f.year, 4)
	} else if f.year < 0 {
		y = "-" + datePad(-f.year, 6)
	} else {
		y = "+" + datePad(f.year, 6)
	}
	return y + "-" + datePad(f.month+1, 2) + "-" + datePad(f.day, 2) + "T" + dateTimeString(f) + "." + datePad(f.ms, 3) + "Z"
}

// ---- parsing ----
//
// Date.parse accepts the ECMAScript date-time format and, as every
// engine does, a loose "legacy" syntax on top of it. What the legacy
// syntax accepts and what it yields is implementation-defined but
// observable, and pages compare it with the engine the user agent names,
// so the rules here are V8's: the tokens, the ES5 fast path and its
// hand-over to the legacy rules, and the day, time and zone composition
// are adapted from V8's date parser (src/date/dateparser.h,
// dateparser-inl.h, dateparser.cc):
//
//	Copyright 2011 the V8 project authors. All rights reserved.
//	Use of this source code is governed by a BSD-style license that can
//	be found in the LICENSE file.
//
// Go port co-authored by Claude Fable 5.2 (Anthropic) for Ombrine.

// parseDate implements Date.parse; returns NaN for unrecognized input.
func (rt *Runtime) parseDate(s string) float64 {
	var f dateParsed
	if !dateParseString(s, &f) {
		return math.NaN()
	}
	t := makeDate(makeDay(float64(f.year), float64(f.month), float64(f.day)),
		makeTime(float64(f.hour), float64(f.minute), float64(f.second), float64(f.ms)))
	if f.hasOffset {
		t -= float64(f.offsetSec) * msPerSecond
	} else {
		// local time; values too far outside the time range to be
		// brought back by a zone offset are not converted
		if !dateIsFinite(t) || math.Abs(t) > maxTimeVal+30*msPerDay {
			return math.NaN()
		}
		t = rt.utcFromLocal(t)
	}
	return timeClip(t)
}

// dateParsed is the outcome of dateParseString: civil fields (month is
// 0-based) and the UTC offset in seconds, if the string gave one.
type dateParsed struct {
	year, month, day         int
	hour, minute, second, ms int
	offsetSec                int
	hasOffset                bool
}

const dateNone = math.MaxInt32

type dateTokKind uint8

const (
	dateTokEnd dateTokKind = iota
	dateTokNumber
	dateTokSymbol  // one of : - + . )
	dateTokSpace   // one white space character
	dateTokWord    // letters (and anything above 'A'): keyword or garbage
	dateTokUnknown // any other character, or a parenthesised comment
	dateTokInvalid // result of a failed ES5 parse
)

type dateKwKind uint8

const (
	dateKwNone dateKwKind = iota
	dateKwMonth
	dateKwAmPm
	dateKwZone
	dateKwT
)

type dateTok struct {
	kind  dateTokKind
	kw    dateKwKind
	sym   byte
	n     int // number value, or keyword value
	width int // characters of a number or word
}

func (t dateTok) isSym(c byte) bool      { return t.kind == dateTokSymbol && t.sym == c }
func (t dateTok) isSign() bool           { return t.kind == dateTokSymbol && (t.sym == '+' || t.sym == '-') }
func (t dateTok) isFixed(w int) bool     { return t.kind == dateTokNumber && t.width == w }
func (t dateTok) isKw(k dateKwKind) bool { return t.kind == dateTokWord && t.kw == k }
func (t dateTok) isZ() bool              { return t.isKw(dateKwZone) && t.width == 1 }

// dateKeywords lists the words the parser knows by their first three
// letters (lower case; shorter words are padded with 0).
var dateKeywords = [...]struct {
	pre  [3]rune
	kind dateKwKind
	val  int
}{
	{[3]rune{'j', 'a', 'n'}, dateKwMonth, 1}, {[3]rune{'f', 'e', 'b'}, dateKwMonth, 2},
	{[3]rune{'m', 'a', 'r'}, dateKwMonth, 3}, {[3]rune{'a', 'p', 'r'}, dateKwMonth, 4},
	{[3]rune{'m', 'a', 'y'}, dateKwMonth, 5}, {[3]rune{'j', 'u', 'n'}, dateKwMonth, 6},
	{[3]rune{'j', 'u', 'l'}, dateKwMonth, 7}, {[3]rune{'a', 'u', 'g'}, dateKwMonth, 8},
	{[3]rune{'s', 'e', 'p'}, dateKwMonth, 9}, {[3]rune{'o', 'c', 't'}, dateKwMonth, 10},
	{[3]rune{'n', 'o', 'v'}, dateKwMonth, 11}, {[3]rune{'d', 'e', 'c'}, dateKwMonth, 12},
	{[3]rune{'a', 'm', 0}, dateKwAmPm, 0}, {[3]rune{'p', 'm', 0}, dateKwAmPm, 12},
	{[3]rune{'u', 't', 0}, dateKwZone, 0}, {[3]rune{'u', 't', 'c'}, dateKwZone, 0},
	{[3]rune{'z', 0, 0}, dateKwZone, 0}, {[3]rune{'g', 'm', 't'}, dateKwZone, 0},
	{[3]rune{'c', 'd', 't'}, dateKwZone, -5}, {[3]rune{'c', 's', 't'}, dateKwZone, -6},
	{[3]rune{'e', 'd', 't'}, dateKwZone, -4}, {[3]rune{'e', 's', 't'}, dateKwZone, -5},
	{[3]rune{'m', 'd', 't'}, dateKwZone, -6}, {[3]rune{'m', 's', 't'}, dateKwZone, -7},
	{[3]rune{'p', 'd', 't'}, dateKwZone, -7}, {[3]rune{'p', 's', 't'}, dateKwZone, -8},
	{[3]rune{'t', 0, 0}, dateKwT, 0},
}

// dateScanner splits a date string into tokens with one token of
// lookahead. A NUL character ends the input, as in V8.
type dateScanner struct {
	s    string
	pos  int
	next dateTok
}

func (sc *dateScanner) ch() rune {
	if sc.pos >= len(sc.s) {
		return 0
	}
	if c := sc.s[sc.pos]; c < utf8.RuneSelf {
		return rune(c)
	}
	r, _ := utf8.DecodeRuneInString(sc.s[sc.pos:])
	return r
}

func (sc *dateScanner) adv() {
	if sc.pos >= len(sc.s) {
		return
	}
	if sc.s[sc.pos] < utf8.RuneSelf {
		sc.pos++
		return
	}
	_, n := utf8.DecodeRuneInString(sc.s[sc.pos:])
	sc.pos += n
}

// dateIsSpace reports white space in the narrow sense: line terminators
// are not part of it (the ASCII ones separate tokens like any other
// punctuation, U+2028 and U+2029 count as word characters).
func dateIsSpace(r rune) bool {
	return isJSWhitespace(r) && r != '\n' && r != '\r' && r != 0x2028 && r != 0x2029
}

func (sc *dateScanner) scan() dateTok {
	c := sc.ch()
	switch {
	case c == 0:
		return dateTok{kind: dateTokEnd}
	case c >= '0' && c <= '9':
		// leading zeros count for the width only; at most 9 digits
		// after them contribute to the value
		start := sc.pos
		for sc.ch() == '0' {
			sc.pos++
		}
		n, digits := 0, 0
		for c = sc.ch(); c >= '0' && c <= '9'; c = sc.ch() {
			if digits < 9 {
				n = n*10 + int(c-'0')
			}
			digits++
			sc.pos++
		}
		return dateTok{kind: dateTokNumber, n: n, width: sc.pos - start}
	case c == ':' || c == '-' || c == '+' || c == '.' || c == ')':
		sc.pos++
		return dateTok{kind: dateTokSymbol, sym: byte(c)}
	case c >= 'A' && !dateIsSpace(c):
		var pre [3]rune
		width := 0
		for c = sc.ch(); c >= 'A' && !dateIsSpace(c); c = sc.ch() {
			if width < 3 {
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				pre[width] = c
			}
			width++
			sc.adv()
		}
		t := dateTok{kind: dateTokWord, width: width}
		for _, k := range dateKeywords {
			// only month names may be longer than their three letters
			if k.pre == pre && (width <= 3 || k.kind == dateKwMonth) {
				t.kw, t.n = k.kind, k.val
				break
			}
		}
		return t
	case dateIsSpace(c):
		sc.adv()
		return dateTok{kind: dateTokSpace}
	case c == '(':
		// a parenthesised comment, nesting allowed, closed or not
		depth := 0
		for {
			if c == ')' {
				depth--
			} else if c == '(' {
				depth++
			}
			sc.adv()
			c = sc.ch()
			if depth <= 0 || c == 0 {
				break
			}
		}
		return dateTok{kind: dateTokUnknown}
	}
	sc.adv()
	return dateTok{kind: dateTokUnknown}
}

func (sc *dateScanner) take() dateTok {
	t := sc.next
	sc.next = sc.scan()
	return t
}

func (sc *dateScanner) skipSym(c byte) bool {
	if sc.next.isSym(c) {
		sc.next = sc.scan()
		return true
	}
	return false
}

// dateDay collects up to three numbers and a named month.
type dateDay struct {
	comp  [3]int
	n     int
	named int
	iso   bool
}

func (d *dateDay) add(v int) bool {
	if d.n >= len(d.comp) {
		return false
	}
	d.comp[d.n] = v
	d.n++
	return true
}

func dateIsDay(v int) bool   { return v >= 1 && v <= 31 }
func dateIsMonth(v int) bool { return v >= 1 && v <= 12 }

func (d *dateDay) write(out *dateParsed) bool {
	if d.n < 1 {
		return false
	}
	// missing day and month default to 1
	for d.n < len(d.comp) {
		d.comp[d.n] = 1
		d.n++
	}
	year := 0 // a missing year is 0, read as 2000
	var month, day int
	if d.named == dateNone {
		if d.iso || !dateIsDay(d.comp[0]) {
			year, month, day = d.comp[0], d.comp[1], d.comp[2] // YMD
		} else {
			month, day, year = d.comp[0], d.comp[1], d.comp[2] // MDY
		}
	} else {
		month = d.named
		if !dateIsDay(d.comp[0]) {
			year, day = d.comp[0], d.comp[1] // YMD, MYD or YDM
		} else {
			day, year = d.comp[0], d.comp[1] // DMY, MDY or DYM
		}
	}
	if !d.iso {
		if year >= 0 && year <= 49 {
			year += 2000
		} else if year >= 50 && year <= 99 {
			year += 1900
		}
	}
	if !dateIsMonth(month) || !dateIsDay(day) {
		return false
	}
	out.year, out.month, out.day = year, month-1, day
	return true
}

// dateTime collects hour, minute, second and millisecond.
type dateTime struct {
	comp       [4]int
	n          int
	hourOffset int
}

func (t *dateTime) empty() bool { return t.n == 0 }

func (t *dateTime) expecting(v int) bool {
	return t.n == 1 && v >= 0 && v <= 59 || t.n == 2 && v >= 0 && v <= 59 || t.n == 3 && v >= 0 && v <= 999
}

func (t *dateTime) add(v int) bool {
	if t.n >= len(t.comp) {
		return false
	}
	t.comp[t.n] = v
	t.n++
	return true
}

func (t *dateTime) addFinal(v int) bool {
	if !t.add(v) {
		return false
	}
	for t.n < len(t.comp) {
		t.add(0)
	}
	return true
}

func (t *dateTime) write(out *dateParsed) bool {
	for t.n < len(t.comp) {
		t.add(0)
	}
	hour, minute, second, ms := t.comp[0], t.comp[1], t.comp[2], t.comp[3]
	if t.hourOffset != dateNone {
		if hour < 0 || hour > 12 {
			return false
		}
		hour = hour%12 + t.hourOffset
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 || second < 0 || second > 59 || ms < 0 || ms > 999 {
		// 24:00:00.000 is the end of the day
		if hour != 24 || minute != 0 || second != 0 || ms != 0 {
			return false
		}
	}
	out.hour, out.minute, out.second, out.ms = hour, minute, second, ms
	return true
}

// dateZone collects a UTC offset.
type dateZone struct {
	sign, hour, minute int
}

func (z *dateZone) set(hours int) {
	z.sign = 1
	if hours < 0 {
		z.sign = -1
	}
	z.hour = hours * z.sign
	z.minute = 0
}

func (z *dateZone) empty() bool { return z.hour == dateNone }
func (z *dateZone) isUTC() bool { return z.hour == 0 && z.minute == 0 }

func (z *dateZone) expecting(v int) bool {
	return z.hour != dateNone && z.minute == dateNone && v >= 0 && v <= 59
}

func (z *dateZone) write(out *dateParsed) bool {
	if z.sign == dateNone {
		out.hasOffset = false
		return true
	}
	if z.hour == dateNone {
		z.hour = 0
	}
	if z.minute == dateNone {
		z.minute = 0
	}
	// V8 computes the offset in 32 bits (it wraps) and rejects what does
	// not fit its small integers
	total := uint32(z.hour)*3600 + uint32(z.minute)*60
	if total > 1<<30-1 {
		return false
	}
	out.offsetSec = int(total) * z.sign
	out.hasOffset = true
	return true
}

// dateMillis turns the digits after a decimal point into milliseconds:
// the first three digits count, but (as in V8) leading zeros are not
// part of the value while they are part of the width.
func dateMillis(t dateTok) int {
	n, w := t.n, t.width
	switch {
	case w == 1:
		n *= 100
	case w == 2:
		n *= 10
	case w > 3:
		if w > 9 {
			w = 9
		}
		for ; w > 3; w-- {
			n /= 10
		}
	}
	return n
}

// dateParseES5 parses the ECMAScript date-time format. It returns the
// end token on success, an invalid token if the string cannot be a date
// at all, and otherwise the first token it did not use: the legacy rules
// continue from there with the numbers already collected in day.
func dateParseES5(sc *dateScanner, day *dateDay, tm *dateTime, tz *dateZone) dateTok {
	invalid := dateTok{kind: dateTokInvalid}
	// [+-]YYYYYY or YYYY, then optional -MM and -DD
	if sc.next.isSign() {
		sign := sc.take()
		if !sc.next.isFixed(6) {
			return sign
		}
		y := sc.take().n
		if sign.sym == '-' && y == 0 {
			return sign // -000000 is not a year (and its digits are gone)
		}
		if sign.sym == '-' {
			y = -y
		}
		day.add(y)
	} else if sc.next.isFixed(4) {
		day.add(sc.take().n)
	} else {
		return sc.take()
	}
	if sc.skipSym('-') {
		if !sc.next.isFixed(2) || !dateIsMonth(sc.next.n) {
			return sc.take()
		}
		day.add(sc.take().n)
		if sc.skipSym('-') {
			if !sc.next.isFixed(2) || !dateIsDay(sc.next.n) {
				return sc.take()
			}
			day.add(sc.take().n)
		}
	}
	if !sc.next.isKw(dateKwT) {
		if sc.next.kind != dateTokEnd {
			return sc.take()
		}
	} else {
		// THH:mm[:ss[.sss]] and an optional zone; from here on a
		// mismatch is final
		sc.take()
		if !sc.next.isFixed(2) || sc.next.n > 24 {
			return invalid
		}
		is24 := sc.next.n == 24
		tm.add(sc.take().n)
		if !sc.skipSym(':') {
			return invalid
		}
		if !sc.next.isFixed(2) || sc.next.n > 59 || is24 && sc.next.n > 0 {
			return invalid
		}
		tm.add(sc.take().n)
		if sc.skipSym(':') {
			if !sc.next.isFixed(2) || sc.next.n > 59 || is24 && sc.next.n > 0 {
				return invalid
			}
			tm.add(sc.take().n)
			if sc.skipSym('.') {
				if sc.next.kind != dateTokNumber || is24 && sc.next.n > 0 {
					return invalid
				}
				tm.add(dateMillis(sc.take()))
			}
		}
		if sc.next.isZ() {
			sc.take()
			tz.set(0)
		} else if sc.next.isSign() {
			tz.sign = 1
			if sc.take().sym == '-' {
				tz.sign = -1
			}
			if sc.next.isFixed(4) {
				hm := sc.take().n
				if hm/100 > 23 || hm%100 > 59 {
					return invalid
				}
				tz.hour, tz.minute = hm/100, hm%100
			} else {
				if !sc.next.isFixed(2) || sc.next.n > 23 {
					return invalid
				}
				tz.hour = sc.take().n
				if !sc.skipSym(':') {
					return invalid
				}
				if !sc.next.isFixed(2) || sc.next.n > 59 {
					return invalid
				}
				tz.minute = sc.take().n
			}
		}
		if sc.next.kind != dateTokEnd {
			return invalid
		}
	}
	// a date without time is UTC, a date-time without zone is local
	if tz.empty() && tm.empty() {
		tz.set(0)
	}
	day.iso = true
	return dateTok{kind: dateTokEnd}
}

// dateParseString parses s by the rules above. Legacy rules in short:
// numbers go to the time when followed by ':' (or when a time is being
// read), to the zone after a signed hour, else to the date; a word is a
// month (by its first three letters), AM/PM after a time, a zone name
// after the first number, and otherwise ignored before the first number
// and fatal after it; '(...)' is a comment; other characters separate.
func dateParseString(s string, out *dateParsed) bool {
	sc := &dateScanner{s: s}
	sc.next = sc.scan()
	day := dateDay{named: dateNone}
	tm := dateTime{hourOffset: dateNone}
	tz := dateZone{sign: dateNone, hour: dateNone, minute: dateNone}

	tok := dateParseES5(sc, &day, &tm, &tz)
	if tok.kind == dateTokInvalid {
		return false
	}
	readNumber := day.n > 0
	for ; tok.kind != dateTokEnd; tok = sc.take() {
		switch {
		case tok.kind == dateTokNumber:
			readNumber = true
			n := tok.n
			if sc.skipSym(':') {
				if sc.skipSym(':') { // n::
					if !tm.empty() {
						return false
					}
					tm.add(n)
					tm.add(0)
				} else { // n:
					if !tm.add(n) {
						return false
					}
					if sc.next.isSym('.') {
						sc.take()
					}
				}
			} else if sc.skipSym('.') && tm.expecting(n) {
				tm.add(n)
				if sc.next.kind != dateTokNumber {
					return false
				}
				if !tm.addFinal(dateMillis(sc.take())) {
					return false
				}
			} else if tz.expecting(n) {
				tz.minute = n
			} else if tm.expecting(n) {
				tm.addFinal(n)
				// the time must end here: end, space, Z, + or -
				if p := sc.next; p.kind != dateTokEnd && p.kind != dateTokSpace && !p.isZ() && !p.isSign() {
					return false
				}
			} else {
				if !day.add(n) {
					return false
				}
				sc.skipSym('-')
			}
		case tok.kind == dateTokWord:
			switch {
			case tok.kw == dateKwAmPm && !tm.empty():
				tm.hourOffset = tok.n
			case tok.kw == dateKwMonth:
				day.named = tok.n
				sc.skipSym('-')
			case tok.kw == dateKwZone && readNumber:
				tz.set(tok.n)
			default:
				// other words are ignored before the first number, as
				// long as they do not touch it
				if readNumber || sc.next.kind == dateTokNumber {
					return false
				}
			}
		case tok.isSign() && (tz.isUTC() || !tm.empty()):
			// UTC offset, only after a zone of UTC or a time
			tz.sign = 1
			if tok.sym == '-' {
				tz.sign = -1
			}
			n, width := 0, 0
			if sc.next.kind == dateTokNumber {
				nt := sc.take()
				n, width = nt.n, nt.width
			}
			readNumber = true
			switch {
			case sc.next.isSym(':'):
				tz.hour, tz.minute = n, dateNone
			case width == 1 || width == 2:
				tz.hour, tz.minute = n, 0
			case width == 3 || width == 4:
				tz.hour, tz.minute = n/100, n%100
			default:
				return false
			}
		case (tok.isSign() || tok.isSym(')')) && readNumber:
			return false
		}
	}
	return day.write(out) && tm.write(out) && tz.write(out)
}

// ---- builtins ----

func (rt *Runtime) now() float64 {
	var t time.Time
	if rt.dateNow != nil {
		t = rt.dateNow()
	} else {
		t = time.Now()
	}
	return float64(t.UnixMilli())
}

func (rt *Runtime) thisTime(this Value, method string) (*Object, float64, error) {
	if this.kind == KindObject {
		o := this.obj()
		if o.class == classDate && o.prim().kind == KindNumber {
			return o, o.prim().num, nil
		}
	}
	// V8 words the getters (and valueOf) differently from the rest
	if method == "valueOf" || len(method) > 3 && method[:3] == "get" && method != "getYear" {
		return nil, 0, rt.typeError("this is not a Date object.")
	}
	return nil, 0, rt.typeError("Method Date.prototype.%s called on incompatible receiver %s", method, rt.describeValue(this))
}

func (rt *Runtime) newDateObject(proto *Object, tv float64) *Object {
	rt.alloc(allocObject)
	return &Object{shape: rt.emptyShape, proto: proto, class: classDate, x: &objExtra{primitive: Number(tv)}}
}

// NewDate creates a Date object for the given Go time.
func (rt *Runtime) NewDate(t time.Time) *Object {
	return rt.newDateObject(rt.dateProto, timeClip(float64(t.UnixMilli())))
}

func (rt *Runtime) initDate() {
	proto := rt.newObjectProto(rt.objectProto)
	rt.dateProto = proto

	ctor := rt.newNativeCtor("Date", 7, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return String(rt.dateToString(rt.now())), nil
		}
		var tv float64
		switch len(args) {
		case 0:
			tv = rt.now()
		case 1:
			v := args[0]
			if v.kind == KindObject && v.obj().class == classDate && v.obj().prim().kind == KindNumber {
				tv = v.obj().prim().num
			} else {
				p, err := rt.toPrimitive(v, "default")
				if err != nil {
					return Undefined, err
				}
				if p.kind == KindString {
					tv = rt.parseDate(p.str().GoString())
				} else {
					n, err := rt.ToNumber(p)
					if err != nil {
						return Undefined, err
					}
					tv = n
				}
			}
			tv = timeClip(tv)
		default:
			f, err := rt.dateArgs(args, 1)
			if err != nil {
				return Undefined, err
			}
			tv = timeClip(rt.utcFromLocal(f))
		}
		pr, err := rt.getPrototypeFromCtor(nt, rt.dateProto)
		if err != nil {
			return Undefined, err
		}
		return rt.newDateObject(pr, tv).Value(), nil
	}, proto)
	rt.dateCtor = ctor
	rt.global.setOwn(wkey("Date"), ctor.Value(), pWritable|pConfigurable)

	rt.defineMethod(ctor, "now", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return Number(rt.now()), nil
	})
	rt.defineMethod(ctor, "parse", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		s, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return Number(rt.parseDate(s.GoString())), nil
	})
	rt.defineMethod(ctor, "UTC", 7, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, err := rt.dateArgs(args, 0)
		if err != nil {
			return Undefined, err
		}
		return Number(timeClip(f)), nil
	})

	// getters
	type getter struct {
		name  string
		local bool
		f     func(dateDateFields) int64
	}
	getters := []getter{
		{"getFullYear", true, func(f dateDateFields) int64 { return f.year }},
		{"getUTCFullYear", false, func(f dateDateFields) int64 { return f.year }},
		{"getMonth", true, func(f dateDateFields) int64 { return f.month }},
		{"getUTCMonth", false, func(f dateDateFields) int64 { return f.month }},
		{"getDate", true, func(f dateDateFields) int64 { return f.day }},
		{"getUTCDate", false, func(f dateDateFields) int64 { return f.day }},
		{"getDay", true, func(f dateDateFields) int64 { return f.wday }},
		{"getUTCDay", false, func(f dateDateFields) int64 { return f.wday }},
		{"getHours", true, func(f dateDateFields) int64 { return f.hour }},
		{"getUTCHours", false, func(f dateDateFields) int64 { return f.hour }},
		{"getMinutes", true, func(f dateDateFields) int64 { return f.min }},
		{"getUTCMinutes", false, func(f dateDateFields) int64 { return f.min }},
		{"getSeconds", true, func(f dateDateFields) int64 { return f.sec }},
		{"getUTCSeconds", false, func(f dateDateFields) int64 { return f.sec }},
		{"getMilliseconds", true, func(f dateDateFields) int64 { return f.ms }},
		{"getUTCMilliseconds", false, func(f dateDateFields) int64 { return f.ms }},
		{"getYear", true, func(f dateDateFields) int64 { return f.year - 1900 }},
	}
	for _, g := range getters {
		g := g
		rt.defineMethod(proto, g.name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, tv, err := rt.thisTime(this, g.name)
			if err != nil {
				return Undefined, err
			}
			if math.IsNaN(tv) {
				return valNaN, nil
			}
			var f dateDateFields
			if g.local {
				f, _ = rt.dateLocalFields(o, tv)
			} else {
				f = dateUTCFields(o, tv)
			}
			return Number(float64(g.f(f))), nil
		})
	}
	timeGetter := func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		_, tv, err := rt.thisTime(this, "getTime")
		if err != nil {
			return Undefined, err
		}
		return Number(tv), nil
	}
	rt.defineMethod(proto, "getTime", 0, timeGetter)
	rt.defineMethod(proto, "valueOf", 0, timeGetter)
	rt.defineMethod(proto, "getTimezoneOffset", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, tv, err := rt.thisTime(this, "getTimezoneOffset")
		if err != nil {
			return Undefined, err
		}
		if math.IsNaN(tv) {
			return valNaN, nil
		}
		_, off := rt.dateLocalFields(o, tv)
		if off == 0 {
			return valZero, nil
		}
		return Number(-off / msPerMinute), nil
	})
	rt.defineMethod(proto, "setTime", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, _, err := rt.thisTime(this, "setTime")
		if err != nil {
			return Undefined, err
		}
		n, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		tv := timeClip(n)
		o.ext().primitive = Number(tv)
		return Number(tv), nil
	})

	// setters: fields index 0=year 1=month 2=day 3=hour 4=min 5=sec 6=ms
	type setter struct {
		name  string
		local bool
		first int
		max   int
	}
	setters := []setter{
		{"setMilliseconds", true, 6, 1}, {"setUTCMilliseconds", false, 6, 1},
		{"setSeconds", true, 5, 2}, {"setUTCSeconds", false, 5, 2},
		{"setMinutes", true, 4, 3}, {"setUTCMinutes", false, 4, 3},
		{"setHours", true, 3, 4}, {"setUTCHours", false, 3, 4},
		{"setDate", true, 2, 1}, {"setUTCDate", false, 2, 1},
		{"setMonth", true, 1, 2}, {"setUTCMonth", false, 1, 2},
		{"setFullYear", true, 0, 3}, {"setUTCFullYear", false, 0, 3},
	}
	for _, s := range setters {
		s := s
		rt.defineMethod(proto, s.name, s.max, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			o, tv, err := rt.thisTime(this, s.name)
			if err != nil {
				return Undefined, err
			}
			n := len(args)
			if n > s.max {
				n = s.max
			}
			if n == 0 {
				n = 1
			}
			var vals [4]float64
			for i := 0; i < n; i++ {
				vals[i], err = rt.ToNumber(arg(args, i))
				if err != nil {
					return Undefined, err
				}
			}
			var f dateDateFields
			if math.IsNaN(tv) {
				if s.first != 0 {
					return valNaN, nil
				}
				f = dateSplitTime(0)
			} else if s.local {
				f, _ = rt.dateLocalFields(o, tv)
			} else {
				f = dateUTCFields(o, tv)
			}
			fields := [7]float64{float64(f.year), float64(f.month), float64(f.day), float64(f.hour), float64(f.min), float64(f.sec), float64(f.ms)}
			for i := 0; i < n; i++ {
				fields[s.first+i] = vals[i]
			}
			nt := makeDate(makeDay(fields[0], fields[1], fields[2]), makeTime(fields[3], fields[4], fields[5], fields[6]))
			if s.local {
				nt = rt.utcFromLocal(nt)
			}
			nt = timeClip(nt)
			o.ext().primitive = Number(nt)
			return Number(nt), nil
		})
	}
	rt.defineMethod(proto, "setYear", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, tv, err := rt.thisTime(this, "setYear")
		if err != nil {
			return Undefined, err
		}
		y, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if math.IsNaN(y) {
			o.ext().primitive = Number(math.NaN())
			return Number(math.NaN()), nil
		}
		yi := toIntegerOrInfinity(y)
		if yi >= 0 && yi <= 99 {
			yi += 1900
		}
		if math.IsNaN(tv) {
			tv = 0
		} else {
			tv = rt.localTime(tv)
		}
		f := dateSplitTime(tv)
		d := makeDay(yi, float64(f.month), float64(f.day))
		nt := timeClip(rt.utcFromLocal(makeDate(d, timeWithinDay(tv))))
		o.ext().primitive = Number(nt)
		return Number(nt), nil
	})

	// string conversions
	strMethod := func(name string, f func(rt *Runtime, tv float64) (string, error)) *Object {
		return rt.defineMethod(proto, name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			_, tv, err := rt.thisTime(this, name)
			if err != nil {
				return Undefined, err
			}
			if math.IsNaN(tv) {
				if name == "toISOString" {
					return Undefined, rt.rangeError("Invalid time value")
				}
				return String("Invalid Date"), nil
			}
			s, err := f(rt, tv)
			if err != nil {
				return Undefined, err
			}
			return String(s), nil
		})
	}
	strMethod("toString", func(rt *Runtime, tv float64) (string, error) { return rt.dateToString(tv), nil })
	strMethod("toDateString", func(rt *Runtime, tv float64) (string, error) {
		return dateDateString(dateSplitTime(rt.localTime(tv))), nil
	})
	strMethod("toTimeString", func(rt *Runtime, tv float64) (string, error) {
		return dateTimeString(dateSplitTime(rt.localTime(tv))) + " " + rt.tzString(tv), nil
	})
	utcFn := strMethod("toUTCString", func(rt *Runtime, tv float64) (string, error) { return dateUtcString(tv), nil })
	proto.setOwn(wkey("toGMTString"), utcFn.Value(), pWritable|pConfigurable)
	strMethod("toISOString", func(rt *Runtime, tv float64) (string, error) { return dateIsoString(tv), nil })
	localeMethod := func(name, required, defaults string) {
		rt.defineMethod(proto, name, 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			_, tv, err := rt.thisTime(this, name)
			if err != nil {
				return Undefined, err
			}
			if math.IsNaN(tv) {
				return String("Invalid Date"), nil
			}
			f, err := rt.dateTimeFormatFor(arg(args, 0), arg(args, 1), required, defaults)
			if err != nil {
				return Undefined, err
			}
			return String(f.format(tv)), nil
		})
	}
	localeMethod("toLocaleString", "any", "all")
	localeMethod("toLocaleDateString", "date", "date")
	localeMethod("toLocaleTimeString", "time", "time")
	rt.defineMethod(proto, "toJSON", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		o, err := rt.ToObject(this)
		if err != nil {
			return Undefined, err
		}
		tv, err := rt.toPrimitive(o.Value(), "number")
		if err != nil {
			return Undefined, err
		}
		if tv.kind == KindNumber && !dateIsFinite(tv.num) {
			return Null, nil
		}
		return rt.invoke(o.Value(), wkey("toISOString"))
	})
	tp := rt.defineMethodSym(proto, SymToPrimitive, "[Symbol.toPrimitive]", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		if this.kind != KindObject {
			return Undefined, rt.typeError("Method Date.prototype [ @@toPrimitive ] called on incompatible receiver %s", rt.describeValue(this))
		}
		h := arg(args, 0)
		hint := ""
		if h.kind == KindString {
			hint = h.str().GoString()
		}
		switch hint {
		case "string", "default":
			return rt.ordinaryToPrimitive(this.obj(), "string")
		case "number":
			return rt.ordinaryToPrimitive(this.obj(), "number")
		}
		return Undefined, rt.typeError("Invalid hint: %s", rt.describeValue(h))
	})
	proto.setOwn(SymKey(SymToPrimitive), tp.Value(), pConfigurable)
}

// dateArgs converts (year, month[, date, hours, minutes, seconds, ms]) to a
// time value without zone adjustment. minArgs-relative defaults apply.
func (rt *Runtime) dateArgs(args []Value, _ int) (float64, error) {
	vals := [7]float64{math.NaN(), 0, 1, 0, 0, 0, 0}
	for i := 0; i < 7 && i < len(args); i++ {
		n, err := rt.ToNumber(args[i])
		if err != nil {
			return 0, err
		}
		vals[i] = n
	}
	y := vals[0]
	if !math.IsNaN(y) {
		yi := toIntegerOrInfinity(y)
		if yi >= 0 && yi <= 99 {
			y = 1900 + yi
		}
	}
	return makeDate(makeDay(y, vals[1], vals[2]), makeTime(vals[3], vals[4], vals[5], vals[6])), nil
}
