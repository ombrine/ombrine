package js

import (
	"math"
	"strconv"
	"strings"
	"time"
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
	dateMonthFull  = [12]string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}
	dateDayFull    = [7]string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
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
	days := int64(dateDayOf(t))
	y, m, d := civilFromDays(days)
	tw := int64(timeWithinDay(t))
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
	if !dateIsFinite(t) {
		return 0, "UTC"
	}
	if t > maxTimeVal+msPerDay*2 {
		t = maxTimeVal + msPerDay*2
	} else if t < -maxTimeVal-msPerDay*2 {
		t = -maxTimeVal - msPerDay*2
	}
	tm := time.UnixMilli(int64(t)).In(rt.dateLoc())
	name, off := tm.Zone()
	return float64(off) * 1000, name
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

// parseDate implements Date.parse; returns NaN for unrecognized input.
func (rt *Runtime) parseDate(s string) float64 {
	if len(s) > 1000 {
		return math.NaN()
	}
	s = strings.TrimSpace(s)
	if t, ok := rt.parseISODate(s); ok {
		return t
	}
	return rt.parseLegacyDate(s)
}

type dateIsoScanner struct {
	s string
	i int
}

func (p *dateIsoScanner) digits(n int) (int64, bool) {
	if p.i+n > len(p.s) {
		return 0, false
	}
	var v int64
	for k := 0; k < n; k++ {
		c := p.s[p.i+k]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	p.i += n
	return v, true
}

func (p *dateIsoScanner) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (rt *Runtime) parseISODate(s string) (float64, bool) {
	p := &dateIsoScanner{s: s}
	var year int64
	var ok bool
	switch c := p.peek(); c {
	case '+', '-':
		p.i++
		year, ok = p.digits(6)
		if !ok {
			return 0, false
		}
		if c == '-' {
			if year == 0 {
				return math.NaN(), true
			}
			year = -year
		}
	default:
		year, ok = p.digits(4)
		if !ok {
			return 0, false
		}
	}
	month, day := int64(1), int64(1)
	if p.peek() == '-' {
		p.i++
		if month, ok = p.digits(2); !ok {
			return 0, false
		}
		if p.peek() == '-' {
			p.i++
			if day, ok = p.digits(2); !ok {
				return 0, false
			}
		}
	}
	if month < 1 || month > 12 || day < 1 || day > dateDaysInMonth(year, month) {
		if p.i == len(s) || p.peek() == 'T' || p.peek() == 't' {
			return math.NaN(), true
		}
		return 0, false
	}
	var h, mi, sec, ms int64
	local := false
	offset := int64(0)
	if p.i < len(s) {
		c := p.peek()
		if c != 'T' && c != 't' && c != ' ' {
			return 0, false
		}
		p.i++
		if h, ok = p.digits(2); !ok {
			return 0, false
		}
		if p.peek() != ':' {
			return 0, false
		}
		p.i++
		if mi, ok = p.digits(2); !ok {
			return 0, false
		}
		if p.peek() == ':' {
			p.i++
			if sec, ok = p.digits(2); !ok {
				return 0, false
			}
			if p.peek() == '.' || p.peek() == ',' {
				p.i++
				n := 0
				for p.i < len(s) && s[p.i] >= '0' && s[p.i] <= '9' {
					if n < 3 {
						ms = ms*10 + int64(s[p.i]-'0')
					}
					n++
					p.i++
				}
				if n == 0 {
					return 0, false
				}
				for ; n < 3; n++ {
					ms *= 10
				}
			}
		}
		if h > 24 || mi > 59 || sec > 59 || (h == 24 && (mi != 0 || sec != 0 || ms != 0)) {
			return math.NaN(), true
		}
		local = true
		switch c := p.peek(); c {
		case 'Z', 'z':
			p.i++
			local = false
		case '+', '-':
			p.i++
			oh, ok := p.digits(2)
			if !ok {
				return 0, false
			}
			if p.peek() == ':' {
				p.i++
			}
			om, ok := p.digits(2)
			if !ok {
				return 0, false
			}
			if oh > 23 || om > 59 {
				return math.NaN(), true
			}
			offset = oh*60 + om
			if c == '-' {
				offset = -offset
			}
			local = false
		}
		if p.i != len(s) {
			return 0, false
		}
	}
	t := makeDate(makeDay(float64(year), float64(month-1), float64(day)), makeTime(float64(h), float64(mi), float64(sec), float64(ms)))
	if local {
		t = rt.utcFromLocal(t)
	} else {
		t -= float64(offset) * msPerMinute
	}
	return timeClip(t), true
}

func dateDaysInMonth(y, m int64) int64 {
	switch m {
	case 2:
		if (y%4 == 0 && y%100 != 0) || y%400 == 0 {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

type dateDtok struct {
	kind  byte // 'n' number, 'w' word, 'p' punct
	num   int64
	ndig  int
	word  string
	punct byte
}

func dateTokenizeDate(s string) ([]dateDtok, bool) {
	var toks []dateDtok
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case c == '(':
			depth := 0
			for i < len(s) {
				if s[i] == '(' {
					depth++
				} else if s[i] == ')' {
					depth--
					if depth == 0 {
						i++
						break
					}
				}
				i++
			}
		case c >= '0' && c <= '9':
			j := i
			var v int64
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				if j-i < 12 {
					v = v*10 + int64(s[j]-'0')
				}
				j++
			}
			if j-i > 12 {
				return nil, false
			}
			toks = append(toks, dateDtok{kind: 'n', num: v, ndig: j - i})
			i = j
		case (c|0x20) >= 'a' && (c|0x20) <= 'z':
			j := i
			for j < len(s) && ((s[j]|0x20) >= 'a' && (s[j]|0x20) <= 'z' || s[j] == '.') {
				j++
			}
			w := strings.ToLower(strings.TrimRight(s[i:j], "."))
			toks = append(toks, dateDtok{kind: 'w', word: w})
			i = j
		case c == ':' || c == '/' || c == '-' || c == '+' || c == '.':
			toks = append(toks, dateDtok{kind: 'p', punct: c})
			i++
		default:
			return nil, false
		}
	}
	return toks, true
}

var dateTzAbbrevs = map[string]int64{
	"gmt": 0, "utc": 0, "ut": 0, "z": 0,
	"est": -300, "edt": -240, "cst": -360, "cdt": -300,
	"mst": -420, "mdt": -360, "pst": -480, "pdt": -420,
}

func (rt *Runtime) parseLegacyDate(s string) float64 {
	nan := math.NaN()
	toks, ok := dateTokenizeDate(s)
	if !ok || len(toks) == 0 {
		return nan
	}
	year, month, day := int64(-1), int64(-1), int64(-1)
	yearDigits := 0
	h, mi, sec, ms := int64(-1), int64(0), int64(0), int64(0)
	ampm := 0
	tzSet := false
	var tz int64
	var nums []dateDtok
	at := func(i int) dateDtok {
		if i < len(toks) {
			return toks[i]
		}
		return dateDtok{}
	}
	isP := func(i int, c byte) bool { t := at(i); return t.kind == 'p' && t.punct == c }
	isN := func(i int) bool { return at(i).kind == 'n' }
	for i := 0; i < len(toks); {
		t := toks[i]
		switch t.kind {
		case 'n':
			switch {
			case isP(i+1, ':') && isN(i+2):
				if h >= 0 {
					return nan
				}
				h = t.num
				mi = at(i + 2).num
				i += 3
				if isP(i, ':') && isN(i+1) {
					sec = at(i + 1).num
					i += 2
					if isP(i, '.') && isN(i+1) {
						f := at(i + 1)
						ms = f.num
						for d := f.ndig; d > 3; d-- {
							ms /= 10
						}
						for d := f.ndig; d < 3; d++ {
							ms *= 10
						}
						i += 2
					}
				}
			case (isP(i+1, '/') || (isP(i+1, '-') && t.ndig >= 3)) && isN(i+2):
				if month >= 0 || day >= 0 {
					return nan
				}
				sep := at(i + 1).punct
				a, b := t, at(i+2)
				i += 3
				var c dateDtok
				hasC := false
				if isP(i, sep) && isN(i+1) {
					c = at(i + 1)
					hasC = true
					i += 2
				}
				if a.ndig >= 3 || a.num > 31 {
					year, yearDigits = a.num, a.ndig
					month = b.num
					if hasC {
						day = c.num
					} else {
						day = 1
					}
				} else {
					month, day = a.num, b.num
					if hasC {
						year, yearDigits = c.num, c.ndig
					}
				}
				if sep == '-' && h < 0 && at(i).kind == 'w' && at(i).word == "t" {
					i++
				}
			default:
				nums = append(nums, t)
				i++
			}
		case 'p':
			if (t.punct == '+' || t.punct == '-') && isN(i+1) && (h >= 0 || tzSet) {
				n := at(i + 1)
				i += 2
				var off int64
				if isP(i, ':') && isN(i+1) {
					off = n.num*60 + at(i+1).num
					i += 2
				} else if n.ndig <= 2 {
					off = n.num * 60
				} else {
					off = n.num/100*60 + n.num%100
				}
				if t.punct == '-' {
					off = -off
				}
				tz = off
				tzSet = true
			} else if t.punct == '-' && isN(i+1) && h < 0 && len(nums) == 0 && year < 0 && month < 0 {
				// negative year e.g. "-000001" is not supported in legacy form
				return nan
			} else {
				i++
			}
		case 'w':
			w := t.word
			i++
			if w == "am" || w == "pm" {
				if w == "am" {
					ampm = 1
				} else {
					ampm = 2
				}
				continue
			}
			if off, ok := dateTzAbbrevs[w]; ok {
				tz = off
				tzSet = true
				continue
			}
			if len(w) >= 3 {
				found := false
				for k, m := range dateMonthFull {
					if strings.HasPrefix(m, w) {
						if month >= 0 {
							return nan
						}
						month = int64(k) + 1
						found = true
						break
					}
				}
				if found {
					continue
				}
				for _, d := range dateDayFull {
					if strings.HasPrefix(d, w) {
						found = true
						break
					}
				}
				if found {
					continue
				}
			}
			if w == "t" && h < 0 {
				continue
			}
			return nan
		}
	}
	// assign loose numbers
	for _, n := range nums {
		switch {
		case month >= 0 && day < 0 && n.ndig <= 2 && n.num >= 1 && n.num <= 31 && !(year < 0 && false):
			day = n.num
		case year < 0:
			year, yearDigits = n.num, n.ndig
		case day < 0 && n.num >= 1 && n.num <= 31:
			day = n.num
		default:
			return nan
		}
	}
	if month < 0 || year < 0 {
		return nan
	}
	if day < 0 {
		day = 1
	}
	if yearDigits <= 2 && year < 100 {
		if year < 50 {
			year += 2000
		} else {
			year += 1900
		}
	}
	if h < 0 {
		h = 0
	}
	if ampm != 0 {
		if h > 12 || h == 0 && false {
			return nan
		}
		if ampm == 1 && h == 12 {
			h = 0
		} else if ampm == 2 && h < 12 {
			h += 12
		}
	}
	if month < 1 || month > 12 || day < 1 || day > 31 || h > 24 || mi > 59 || sec > 59 {
		return nan
	}
	t := makeDate(makeDay(float64(year), float64(month-1), float64(day)), makeTime(float64(h), float64(mi), float64(sec), float64(ms)))
	if tzSet {
		t -= float64(tz) * msPerMinute
	} else {
		t = rt.utcFromLocal(t)
	}
	return timeClip(t)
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
	return nil, 0, rt.typeError("this is not a Date object.")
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
			_, tv, err := rt.thisTime(this, g.name)
			if err != nil {
				return Undefined, err
			}
			if math.IsNaN(tv) {
				return Number(math.NaN()), nil
			}
			if g.local {
				tv = rt.localTime(tv)
			}
			return Number(float64(g.f(dateSplitTime(tv)))), nil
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
		_, tv, err := rt.thisTime(this, "getTimezoneOffset")
		if err != nil {
			return Undefined, err
		}
		if math.IsNaN(tv) {
			return Number(math.NaN()), nil
		}
		return Number((tv - rt.localTime(tv)) / msPerMinute), nil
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
			vals := make([]float64, n)
			for i := 0; i < n; i++ {
				vals[i], err = rt.ToNumber(arg(args, i))
				if err != nil {
					return Undefined, err
				}
			}
			if math.IsNaN(tv) {
				if s.first != 0 {
					return Number(math.NaN()), nil
				}
				tv = 0
			} else if s.local {
				tv = rt.localTime(tv)
			}
			f := dateSplitTime(tv)
			fields := [7]float64{float64(f.year), float64(f.month), float64(f.day), float64(f.hour), float64(f.min), float64(f.sec), float64(f.ms)}
			for i, v := range vals {
				fields[s.first+i] = v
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
			return Undefined, rt.typeError("Date.prototype[Symbol.toPrimitive] called on non-object")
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
