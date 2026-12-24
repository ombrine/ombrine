package js

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Intl.DateTimeFormat and Intl.RelativeTimeFormat.

type dateTimeFormat struct {
	locale, base, calendar, nu, tz string
	loc                            *time.Location
	hourCycle                      string // "" when no hour field
	weekday, era, year, month, day string
	dayPeriod, hour, minute        string
	second, timeZoneName           string
	fsd                            int
	dateStyle, timeStyle           string
	pattern                        string
	boundFormat                    *Object
	sysLoc                         *time.Location // rt.location when created (cache key)
}

var dtfFieldValues = []struct {
	name   string
	values []string
}{
	{"weekday", []string{"narrow", "short", "long"}},
	{"era", []string{"narrow", "short", "long"}},
	{"year", []string{"2-digit", "numeric"}},
	{"month", []string{"2-digit", "numeric", "narrow", "short", "long"}},
	{"day", []string{"2-digit", "numeric"}},
	{"dayPeriod", []string{"narrow", "short", "long"}},
	{"hour", []string{"2-digit", "numeric"}},
	{"minute", []string{"2-digit", "numeric"}},
	{"second", []string{"2-digit", "numeric"}},
	{"fractionalSecondDigits", nil},
	{"timeZoneName", []string{"short", "long", "shortOffset", "longOffset", "shortGeneric", "longGeneric"}},
}

func (f *dateTimeFormat) field(name string) *string {
	switch name {
	case "weekday":
		return &f.weekday
	case "era":
		return &f.era
	case "year":
		return &f.year
	case "month":
		return &f.month
	case "day":
		return &f.day
	case "dayPeriod":
		return &f.dayPeriod
	case "hour":
		return &f.hour
	case "minute":
		return &f.minute
	case "second":
		return &f.second
	case "timeZoneName":
		return &f.timeZoneName
	}
	return nil
}

func validCalendar(key, val string, d *intlLocale) bool {
	switch key {
	case "ca":
		return val == "gregory" || val == "iso8601"
	case "nu":
		return validNu(key, val, d)
	case "hc":
		return val == "h11" || val == "h12" || val == "h23" || val == "h24"
	}
	return false
}

// newDateTimeFormat implements CreateDateTimeFormat. required is "date",
// "time" or "any"; defaults is "date", "time" or "all".
func (rt *Runtime) newDateTimeFormat(locales, options Value, required, defaults string) (*dateTimeFormat, error) {
	req, err := rt.canonicalizeLocaleList(locales)
	if err != nil {
		return nil, err
	}
	o, err := rt.coerceOptions(options)
	if err != nil {
		return nil, err
	}
	if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
		return nil, err
	}
	ca, err := rt.getStringOption(o, "calendar", nil, "")
	if err != nil {
		return nil, err
	}
	if ca != "" && !isWellFormedTypeSequence(ca) {
		return nil, rt.rangeError("Invalid calendar : %s", ca)
	}
	nu, err := rt.getStringOption(o, "numberingSystem", nil, "")
	if err != nil {
		return nil, err
	}
	if nu != "" && !isWellFormedTypeSequence(nu) {
		return nil, rt.rangeError("Invalid numberingSystem : %s", nu)
	}
	h12, err := rt.getBoolOption(o, "hour12")
	if err != nil {
		return nil, err
	}
	hc, err := rt.getStringOption(o, "hourCycle", []string{"h11", "h12", "h23", "h24"}, "")
	if err != nil {
		return nil, err
	}
	hcOpt := hc
	if h12 >= 0 {
		hcOpt = "none"
	}
	res := rt.resolveLocale(req, []string{"ca", "hc", "nu"}, map[string]string{"ca": strings.ToLower(ca), "hc": hcOpt, "nu": strings.ToLower(nu)}, func(k, v string, d *intlLocale) bool {
		if v == "none" {
			return false
		}
		return validCalendar(k, v, d)
	})
	if h12 >= 0 {
		// hour12 overrides any hc keyword
		delete(res.ext, "hc")
		res.locale = stripExtKey(res.locale, "hc")
	}
	f := &dateTimeFormat{locale: res.locale, base: res.key, calendar: res.ext["ca"], nu: res.ext["nu"], sysLoc: rt.location}
	if f.calendar == "" {
		f.calendar = "gregory"
	}
	if f.nu == "" {
		f.nu = res.data.nu
	}
	tzv, err := o.get(rt, wkey("timeZone"), o.Value())
	if err != nil {
		return nil, err
	}
	if tzv.kind == KindUndefined {
		f.tz = rt.defaultTimeZone()
	} else {
		s, err := rt.toString(tzv)
		if err != nil {
			return nil, err
		}
		c, ok := canonicalTimeZone(s.GoString())
		if !ok {
			return nil, rt.rangeError("Invalid time zone specified: %s", s.GoString())
		}
		f.tz = c
	}
	f.loc = loadTZ(f.tz)
	if f.tz != "UTC" && rt.location != nil && tzv.kind == KindUndefined {
		f.loc = rt.location
	}
	explicit := false
	for _, fv := range dtfFieldValues {
		if fv.values == nil {
			n, err := rt.getNumberOption(o, "fractionalSecondDigits", 1, 3, 0)
			if err != nil {
				return nil, err
			}
			f.fsd = n
			if n != 0 {
				explicit = true
			}
			continue
		}
		v, err := rt.getStringOption(o, fv.name, fv.values, "")
		if err != nil {
			return nil, err
		}
		*f.field(fv.name) = v
		if v != "" {
			explicit = true
		}
	}
	if _, err := rt.getStringOption(o, "formatMatcher", []string{"basic", "best fit"}, "best fit"); err != nil {
		return nil, err
	}
	styles := []string{"full", "long", "medium", "short"}
	if f.dateStyle, err = rt.getStringOption(o, "dateStyle", styles, ""); err != nil {
		return nil, err
	}
	if f.timeStyle, err = rt.getStringOption(o, "timeStyle", styles, ""); err != nil {
		return nil, err
	}
	d := res.data
	if f.dateStyle != "" || f.timeStyle != "" {
		if explicit {
			return nil, rt.typeError("Can't set option %s when %s is used", "fields", "dateStyle/timeStyle")
		}
		if required == "date" && f.dateStyle == "" {
			return nil, rt.typeError("Invalid option : timeStyle")
		}
		if required == "time" && f.timeStyle == "" {
			return nil, rt.typeError("Invalid option : dateStyle")
		}
	} else {
		need := true
		if required == "date" || required == "any" {
			if f.weekday != "" || f.year != "" || f.month != "" || f.day != "" {
				need = false
			}
		}
		if required == "time" || required == "any" {
			if f.dayPeriod != "" || f.hour != "" || f.minute != "" || f.second != "" || f.fsd != 0 {
				need = false
			}
		}
		if need && (defaults == "date" || defaults == "all") {
			f.year, f.month, f.day = "numeric", "numeric", "numeric"
		}
		if need && (defaults == "time" || defaults == "all") {
			f.hour, f.minute, f.second = "numeric", "numeric", "numeric"
		}
	}
	if f.hour != "" || f.timeStyle != "" {
		cyc := res.ext["hc"]
		if cyc == "" {
			cyc = hc
		}
		def12 := "h12"
		if d.lang == "ja" {
			def12 = "h11"
		}
		switch {
		case h12 == 1:
			cyc = def12
		case h12 == 0:
			cyc = "h23"
		case cyc == "":
			if d.h12 {
				cyc = def12
			} else {
				cyc = "h23"
			}
		}
		f.hourCycle = cyc
	}
	f.pattern = f.buildPattern(d)
	return f, nil
}

func stripExtKey(tag, key string) string {
	i := strings.Index(tag, "-u-")
	if i < 0 {
		return tag
	}
	parts := strings.Split(tag[i+3:], "-")
	var keep []string
	for j := 0; j < len(parts); j++ {
		if parts[j] == key {
			for j+1 < len(parts) && len(parts[j+1]) > 2 {
				j++
			}
			continue
		}
		keep = append(keep, parts[j])
	}
	if len(keep) == 0 {
		return tag[:i]
	}
	return tag[:i] + "-u-" + strings.Join(keep, "-")
}

func is12(hc string) bool { return hc == "h11" || hc == "h12" }

// convertHourCycle rewrites the hour fields of a pattern for an hour cycle.
func convertHourCycle(pat, hc string, d *intlLocale) string {
	if hc == "" {
		return pat
	}
	letter := map[string]byte{"h11": 'K', "h12": 'h', "h23": 'H', "h24": 'k'}[hc]
	has12 := patHasField(pat, 'h') || patHasField(pat, 'K')
	b := []byte{}
	inQ := false
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		if c == '\'' {
			inQ = !inQ
		}
		if !inQ && (c == 'h' || c == 'H' || c == 'K' || c == 'k') {
			c = letter
		}
		b = append(b, c)
	}
	pat = string(b)
	if is12(hc) && !has12 {
		// a 24-hour pattern made 12-hour: add the day period
		pat = strings.Replace(pat, "HH", "H", 1)
		pat = replaceField(pat, string(letter)+string(letter), string(letter))
		if d.lang == "zh" || d.lang == "ko" || d.lang == "ja" {
			pat = "a" + pat
		} else {
			pat += " a"
		}
	} else if !is12(hc) && has12 {
		pat = removeField(pat, 'a')
		pat = removeField(pat, 'B')
		// 24-hour clocks use two-digit hours
		if !patHasRun(pat, letter, 2) {
			pat = replaceField(pat, string(letter), string(letter)+string(letter))
		}
	}
	return strings.TrimSpace(pat)
}

func patHasField(pat string, c byte) bool {
	inQ := false
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\'' {
			inQ = !inQ
		} else if !inQ && pat[i] == c {
			return true
		}
	}
	return false
}

func patHasRun(pat string, c byte, n int) bool {
	return strings.Contains(pat, strings.Repeat(string(c), n))
}

// replaceField replaces the first unquoted run equal to from.
func replaceField(pat, from, to string) string {
	inQ := false
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\'' {
			inQ = !inQ
			continue
		}
		if inQ || pat[i] != from[0] {
			continue
		}
		j := i
		for j < len(pat) && pat[j] == pat[i] {
			j++
		}
		if pat[i:j] == from {
			return pat[:i] + to + pat[j:]
		}
		i = j - 1
	}
	return pat
}

// setFieldWidth sets the length of the first run of any of the letters.
func setFieldWidth(pat string, letters string, n int) string {
	inQ := false
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\'' {
			inQ = !inQ
			continue
		}
		if inQ || !strings.ContainsRune(letters, rune(pat[i])) {
			continue
		}
		j := i
		for j < len(pat) && pat[j] == pat[i] {
			j++
		}
		return pat[:i] + strings.Repeat(string(pat[i]), n) + pat[j:]
	}
	return pat
}

func fieldWidth(pat string, letters string) int {
	inQ := false
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\'' {
			inQ = !inQ
			continue
		}
		if inQ || !strings.ContainsRune(letters, rune(pat[i])) {
			continue
		}
		j := i
		for j < len(pat) && pat[j] == pat[i] {
			j++
		}
		return j - i
	}
	return 0
}

// removeField removes a field and the separator joining it to the rest.
func removeField(pat string, c byte) string {
	inQ := false
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\'' {
			inQ = !inQ
			continue
		}
		if inQ || pat[i] != c {
			continue
		}
		j := i
		for j < len(pat) && pat[j] == c {
			j++
		}
		// separator before (or after when at the start)
		a := i
		for a > 0 && isPatSep(pat[:a]) {
			_, sz := lastRune(pat[:a])
			a -= sz
		}
		if a == 0 {
			b := j
			for b < len(pat) && isPatSepRune(firstRune(pat[b:])) {
				b += len(string(firstRune(pat[b:])))
			}
			return pat[b:]
		}
		return pat[:a] + pat[j:]
	}
	return pat
}

func lastRune(s string) (rune, int) {
	r := []rune(s)
	if len(r) == 0 {
		return 0, 0
	}
	return r[len(r)-1], len(string(r[len(r)-1]))
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func isPatSep(s string) bool {
	r, _ := lastRune(s)
	return isPatSepRune(r)
}

func isPatSepRune(r rune) bool {
	switch r {
	case ' ', '\u00a0', '\u202f', ':', '.', ',', '/', '-', '\u2009':
		return true
	}
	return false
}

func (f *dateTimeFormat) buildPattern(d *intlLocale) string {
	styleIdx := map[string]int{"full": 0, "long": 1, "medium": 2, "short": 3}
	if f.dateStyle != "" || f.timeStyle != "" {
		var dp, tp string
		if f.dateStyle != "" {
			dp = d.dateFmt[styleIdx[f.dateStyle]]
		}
		if f.timeStyle != "" {
			tp = convertHourCycleIfNeeded(d.timeFmt[styleIdx[f.timeStyle]], f.hourCycle, d)
		}
		switch {
		case dp == "":
			return tp
		case tp == "":
			return dp
		}
		return strings.NewReplacer("{1}", dp, "{0}", tp).Replace(d.dtJoin[styleIdx[f.dateStyle]])
	}
	// date part
	var dp string
	if f.year != "" || f.month != "" || f.day != "" || f.weekday != "" {
		mkey := ""
		switch f.month {
		case "numeric", "2-digit":
			mkey = "M"
		case "short":
			mkey = "MMM"
		case "long", "narrow":
			mkey = "MMMM"
		}
		key := ""
		if f.year != "" {
			key += "y"
		}
		key += mkey
		if f.weekday != "" {
			key += "E"
		}
		if f.day != "" {
			key += "d"
		}
		p, ok := d.skel[key]
		if !ok {
			// assemble from single fields
			var segs []string
			if f.weekday != "" {
				segs = append(segs, "EEE")
			}
			if mkey != "" {
				segs = append(segs, d.skel[mkey])
			}
			if f.day != "" {
				segs = append(segs, "d")
			}
			if f.year != "" {
				segs = append(segs, "y")
			}
			p = strings.Join(segs, " ")
		}
		switch f.month {
		case "2-digit":
			p = setFieldWidth(p, "ML", 2)
		case "short":
			p = setFieldWidth(p, "ML", 3)
		case "long":
			p = setFieldWidth(p, "ML", 4)
		case "narrow":
			p = setFieldWidth(p, "ML", 5)
		}
		if f.day == "2-digit" {
			p = setFieldWidth(p, "d", 2)
		}
		if f.year == "2-digit" {
			p = setFieldWidth(p, "y", 2)
		} else if f.year == "numeric" && fieldWidth(p, "y") == 2 {
			p = setFieldWidth(p, "y", 1)
		}
		switch f.weekday {
		case "short":
			p = setFieldWidth(p, "Ec", 3)
		case "long":
			p = setFieldWidth(p, "Ec", 4)
		case "narrow":
			p = setFieldWidth(p, "Ec", 5)
		}
		dp = p
	}
	if f.era != "" {
		g := map[string]string{"short": "G", "long": "GGGG", "narrow": "GGGGG"}[f.era]
		if dp == "" {
			dp = "y " + g
		} else {
			dp += " " + g
		}
	}
	// time part
	var tp string
	hasTime := f.hour != "" || f.minute != "" || f.second != "" || f.fsd != 0
	if hasTime {
		switch {
		case f.hour != "" && f.minute == "" && f.second == "" && f.fsd == 0:
			tp = convertHourCycleIfNeeded(d.hourFmt, f.hourCycle, d)
		case f.hour != "":
			tp = convertHourCycleIfNeeded(d.timeFmt[2], f.hourCycle, d)
			if f.second == "" && f.fsd == 0 {
				tp = removeField(tp, 's')
			}
		default:
			var segs []string
			if f.minute != "" {
				segs = append(segs, "mm")
			}
			if f.second != "" || f.fsd != 0 {
				segs = append(segs, "ss")
			}
			if len(segs) == 1 {
				segs[0] = segs[0][:1]
			}
			tp = strings.Join(segs, ":")
		}
		if f.hour == "2-digit" {
			tp = setFieldWidth(tp, "hHkK", 2)
		} else if f.hour == "numeric" && is12(f.hourCycle) {
			tp = setFieldWidth(tp, "hHkK", 1)
		}
		if f.fsd != 0 {
			if fieldWidth(tp, "s") == 0 {
				tp = "s"
			}
			tp = strings.Replace(tp, "ss", "ss'"+d.dec+"'"+strings.Repeat("S", f.fsd), 1)
			if !strings.Contains(tp, "S") {
				tp = strings.Replace(tp, "s", "s'"+d.dec+"'"+strings.Repeat("S", f.fsd), 1)
			}
		}
		if f.dayPeriod != "" && is12(f.hourCycle) {
			b := map[string]string{"narrow": "BBBBB", "short": "B", "long": "BBBB"}[f.dayPeriod]
			tp = replaceField(tp, "a", b)
		}
	} else if f.dayPeriod != "" {
		tp = map[string]string{"narrow": "BBBBB", "short": "B", "long": "BBBB"}[f.dayPeriod]
	}
	if f.timeZoneName != "" {
		z := map[string]string{"short": "z", "long": "zzzz", "shortOffset": "O", "longOffset": "OOOO", "shortGeneric": "v", "longGeneric": "vvvv"}[f.timeZoneName]
		if tp != "" {
			tp += " " + z
		} else if dp != "" {
			dp += ", " + z
		} else {
			tp = z
		}
	}
	switch {
	case dp == "":
		return tp
	case tp == "":
		return dp
	}
	join := d.dtJoin[3]
	if f.month == "long" {
		join = d.dtJoin[1]
	} else if f.month == "short" {
		join = d.dtJoin[2]
	}
	return strings.NewReplacer("{1}", dp, "{0}", tp).Replace(join)
}

func convertHourCycleIfNeeded(pat, hc string, d *intlLocale) string {
	if hc == "" {
		return pat
	}
	return convertHourCycle(pat, hc, d)
}

// ---- formatting ----

var enTZLong = map[string][2]string{
	"PST": {"Pacific Standard Time", "Pacific Time"}, "PDT": {"Pacific Daylight Time", "Pacific Time"},
	"MST": {"Mountain Standard Time", "Mountain Time"}, "MDT": {"Mountain Daylight Time", "Mountain Time"},
	"CST": {"Central Standard Time", "Central Time"}, "CDT": {"Central Daylight Time", "Central Time"},
	"EST": {"Eastern Standard Time", "Eastern Time"}, "EDT": {"Eastern Daylight Time", "Eastern Time"},
	"AKST": {"Alaska Standard Time", "Alaska Time"}, "AKDT": {"Alaska Daylight Time", "Alaska Time"},
	"HST": {"Hawaii-Aleutian Standard Time", "Hawaii-Aleutian Time"},
	"CET": {"Central European Standard Time", "Central European Time"}, "CEST": {"Central European Summer Time", "Central European Time"},
	"EET": {"Eastern European Standard Time", "Eastern European Time"}, "EEST": {"Eastern European Summer Time", "Eastern European Time"},
	"WET": {"Western European Standard Time", "Western European Time"}, "WEST": {"Western European Summer Time", "Western European Time"},
	"BST": {"British Summer Time", "United Kingdom Time"}, "IST": {"India Standard Time", "India Standard Time"},
	"JST": {"Japan Standard Time", "Japan Time"}, "KST": {"Korean Standard Time", "Korean Time"},
	"MSK": {"Moscow Standard Time", "Moscow Time"}, "AEST": {"Australian Eastern Standard Time", "Eastern Australia Time"},
	"AEDT": {"Australian Eastern Daylight Time", "Eastern Australia Time"}, "AWST": {"Australian Western Standard Time", "Western Australia Time"},
	"ACST": {"Australian Central Standard Time", "Central Australia Time"}, "NZST": {"New Zealand Standard Time", "New Zealand Time"},
	"NZDT": {"New Zealand Daylight Time", "New Zealand Time"}, "HKT": {"Hong Kong Standard Time", "Hong Kong Time"},
	"SAST": {"South Africa Standard Time", "South Africa Standard Time"}, "WIB": {"Western Indonesia Time", "Western Indonesia Time"},
	"PKT": {"Pakistan Standard Time", "Pakistan Time"}, "UTC": {"Coordinated Universal Time", "Coordinated Universal Time"},
}

var enShortTZ = map[string]bool{"PST": true, "PDT": true, "MST": true, "MDT": true, "CST": true, "CDT": true, "EST": true,
	"EDT": true, "AKST": true, "AKDT": true, "HST": true, "UTC": true}

func gmtOffset(lang string, off int, long bool) string {
	prefix := "GMT"
	if lang == "fr" {
		prefix = "UTC"
	}
	if off == 0 {
		return prefix
	}
	sign := "+"
	if off < 0 {
		sign = "-"
		off = -off
	}
	h, m := off/3600, (off%3600)/60
	if long {
		return prefix + sign + pad2(h) + ":" + pad2(m)
	}
	if m != 0 {
		return prefix + sign + itoa(h) + ":" + pad2(m)
	}
	return prefix + sign + itoa(h)
}

func (f *dateTimeFormat) tzName(d *intlLocale, t time.Time, n int, c byte) string {
	abbr, off := t.Zone()
	if f.tz == "UTC" {
		abbr = "UTC"
	}
	switch c {
	case 'O':
		return gmtOffset(d.lang, off, n >= 4)
	case 'z':
		if d.lang == "en" {
			if n >= 4 {
				if l, ok := enTZLong[abbr]; ok && !(abbr == "IST" && off != 19800) && !(abbr == "CST" && off != -21600 && off != -18000) {
					return l[0]
				}
				if abbr == "GMT" && f.tz == "Europe/London" {
					return "Greenwich Mean Time"
				}
				return gmtOffset(d.lang, off, true)
			}
			if enShortTZ[abbr] && (abbr != "CST" || off == -21600) {
				return abbr
			}
		}
		if abbr == "UTC" {
			return "UTC"
		}
		return gmtOffset(d.lang, off, n >= 4)
	case 'v':
		if d.lang == "en" {
			if l, ok := enTZLong[abbr]; ok && enShortTZ[abbr] || ok && n >= 4 {
				if n >= 4 {
					return l[1]
				}
				g := l[1]
				switch g {
				case "Pacific Time":
					return "PT"
				case "Mountain Time":
					return "MT"
				case "Central Time":
					return "CT"
				case "Eastern Time":
					return "ET"
				case "Coordinated Universal Time":
					return "UTC"
				}
			}
		}
		return gmtOffset(d.lang, off, n >= 4)
	}
	return abbr
}

func dayPeriodName(d *intlLocale, hour, minute int, width int) string {
	if d.lang != "en" {
		if hour < 12 {
			return d.ampm[0]
		}
		return d.ampm[1]
	}
	switch {
	case hour == 12 && minute == 0:
		if width == 5 {
			return "n"
		}
		return "noon"
	case hour >= 6 && hour < 12:
		return "in the morning"
	case hour >= 12 && hour < 18:
		return "in the afternoon"
	case hour >= 18 && hour < 21:
		return "in the evening"
	}
	return "at night"
}

// formatParts formats a time value (ms since the epoch) with the pattern.
func (f *dateTimeFormat) formatParts(ms float64) []nfPart {
	d := ldata(f.base)
	t := time.UnixMilli(int64(ms)).In(f.loc)
	digits := []rune(intlNumberingSystems[f.nu])
	if len(digits) != 10 {
		digits = []rune("0123456789")
	}
	num := func(n, width int) string {
		s := strconv.Itoa(n)
		for len(s) < width {
			s = "0" + s
		}
		if f.nu == "latn" {
			return s
		}
		var b strings.Builder
		for _, c := range s {
			if c >= '0' && c <= '9' {
				b.WriteRune(digits[c-'0'])
			} else {
				b.WriteRune(c)
			}
		}
		return b.String()
	}
	var parts []nfPart
	lit := func(s string) {
		if s == "" {
			return
		}
		if n := len(parts); n > 0 && parts[n-1].typ == "literal" {
			parts[n-1].val += s
			return
		}
		parts = append(parts, nfPart{typ: "literal", val: s})
	}
	add := func(typ, v string) { parts = append(parts, nfPart{typ: typ, val: v}) }
	year := t.Year()
	eraIdx := 1
	if year <= 0 {
		eraIdx = 0
	}
	pat := f.pattern
	for i := 0; i < len(pat); {
		c := pat[i]
		if c == '\'' {
			j := i + 1
			var b strings.Builder
			for j < len(pat) {
				if pat[j] == '\'' {
					if j+1 < len(pat) && pat[j+1] == '\'' {
						b.WriteByte('\'')
						j += 2
						continue
					}
					break
				}
				b.WriteByte(pat[j])
				j++
			}
			if j == i+1 && j < len(pat) {
				b.WriteByte('\'')
			}
			lit(b.String())
			i = j + 1
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			_, sz := firstRuneSize(pat[i:])
			lit(pat[i : i+sz])
			i += sz
			continue
		}
		j := i
		for j < len(pat) && pat[j] == c {
			j++
		}
		n := j - i
		i = j
		switch c {
		case 'G':
			w := 1
			switch {
			case n == 4:
				w = 2
			case n == 5:
				w = 0
			}
			add("era", d.eras[w][eraIdx])
		case 'y':
			y := year
			if y <= 0 {
				y = 1 - y
			}
			if n == 2 {
				add("year", num(y%100, 2))
			} else {
				add("year", num(y, n))
			}
		case 'M', 'L':
			m := int(t.Month()) - 1
			names := &d.months
			if c == 'L' && d.monthsSA != nil {
				names = d.monthsSA
			}
			switch n {
			case 1:
				add("month", num(m+1, 1))
			case 2:
				add("month", num(m+1, 2))
			case 3:
				add("month", names[1][m])
			case 4:
				add("month", names[0][m])
			default:
				add("month", names[2][m])
			}
		case 'd':
			add("day", num(t.Day(), n))
		case 'E', 'c':
			wd := int(t.Weekday())
			switch {
			case n == 4:
				add("weekday", d.days[0][wd])
			case n >= 5:
				add("weekday", d.days[2][wd])
			default:
				add("weekday", d.days[1][wd])
			}
		case 'a':
			if t.Hour() < 12 {
				add("dayPeriod", d.ampm[0])
			} else {
				add("dayPeriod", d.ampm[1])
			}
		case 'B':
			add("dayPeriod", dayPeriodName(d, t.Hour(), t.Minute(), n))
		case 'h':
			h := t.Hour() % 12
			if h == 0 {
				h = 12
			}
			add("hour", num(h, n))
		case 'K':
			add("hour", num(t.Hour()%12, n))
		case 'H':
			add("hour", num(t.Hour(), n))
		case 'k':
			h := t.Hour()
			if h == 0 {
				h = 24
			}
			add("hour", num(h, n))
		case 'm':
			add("minute", num(t.Minute(), n))
		case 's':
			add("second", num(t.Second(), n))
		case 'S':
			msv := int(math.Mod(ms, 1000))
			if msv < 0 {
				msv += 1000
			}
			s := num(msv, 3)
			add("fractionalSecond", string([]rune(s)[:min(n, 3)]))
		case 'z', 'O', 'v':
			add("timeZoneName", f.tzName(d, t, n, c))
		default:
			lit(strings.Repeat(string(c), n))
		}
	}
	return parts
}

func firstRuneSize(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 1
}

func (rt *Runtime) dateValueArg(v Value) (float64, error) {
	var x float64
	if v.kind == KindUndefined {
		x = rt.now()
	} else {
		var err error
		x, err = rt.ToNumber(v)
		if err != nil {
			return 0, err
		}
	}
	x = timeClip(x)
	if math.IsNaN(x) {
		return 0, rt.rangeError("Invalid time value")
	}
	return x, nil
}

func (f *dateTimeFormat) format(ms float64) string { return joinParts(f.formatParts(ms)) }

func (f *dateTimeFormat) rangeParts(x, y float64) []nfPart {
	a, b := f.formatParts(x), f.formatParts(y)
	if joinParts(a) == joinParts(b) {
		for i := range a {
			a[i].src = "shared"
		}
		return a
	}
	var out []nfPart
	for _, p := range a {
		p.src = "startRange"
		out = append(out, p)
	}
	out = append(out, nfPart{typ: "literal", val: "\u2009–\u2009", src: "shared"})
	for _, p := range b {
		p.src = "endRange"
		out = append(out, p)
	}
	return out
}

func (rt *Runtime) thisDTF(v Value, m string) (*dateTimeFormat, error) {
	if v.kind == KindObject {
		if f, ok := v.obj().internal.(*dateTimeFormat); ok {
			return f, nil
		}
	}
	return nil, rt.typeError("Method Intl.DateTimeFormat.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
}

func (rt *Runtime) initIntlDateTimeFormat(intl *Object) {
	var proto, ctor *Object
	ctor, proto = rt.intlCtor(intl, "DateTimeFormat", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			nt = ctor
		}
		f, err := rt.newDateTimeFormat(arg(args, 0), arg(args, 1), "any", "date")
		if err != nil {
			return Undefined, err
		}
		o, err := rt.newIntlObject(nt, proto, f)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	rt.defineGetter(proto, "format", func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, err := rt.thisDTF(this, "format")
		if err != nil {
			return Undefined, err
		}
		if f.boundFormat == nil {
			f.boundFormat = rt.newNativeFunc("", 1, func(rt *Runtime, _ Value, args []Value, _ *Object) (Value, error) {
				x, err := rt.dateValueArg(arg(args, 0))
				if err != nil {
					return Undefined, err
				}
				return String(f.format(x)), nil
			})
		}
		return f.boundFormat.Value(), nil
	})
	rt.defineMethod(proto, "formatToParts", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, err := rt.thisDTF(this, "formatToParts")
		if err != nil {
			return Undefined, err
		}
		x, err := rt.dateValueArg(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return rt.partsArray(f.formatParts(x), nil), nil
	})
	rangeArgs := func(rt *Runtime, this Value, args []Value, m string) (*dateTimeFormat, float64, float64, error) {
		f, err := rt.thisDTF(this, m)
		if err != nil {
			return nil, 0, 0, err
		}
		if arg(args, 0).kind == KindUndefined || arg(args, 1).kind == KindUndefined {
			return nil, 0, 0, rt.typeError("startDate or endDate is undefined")
		}
		x, err := rt.dateValueArg(arg(args, 0))
		if err != nil {
			return nil, 0, 0, err
		}
		y, err := rt.dateValueArg(arg(args, 1))
		if err != nil {
			return nil, 0, 0, err
		}
		return f, x, y, nil
	}
	rt.defineMethod(proto, "formatRange", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, x, y, err := rangeArgs(rt, this, args, "formatRange")
		if err != nil {
			return Undefined, err
		}
		return String(joinParts(f.rangeParts(x, y))), nil
	})
	rt.defineMethod(proto, "formatRangeToParts", 2, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, x, y, err := rangeArgs(rt, this, args, "formatRangeToParts")
		if err != nil {
			return Undefined, err
		}
		return rt.partsArray(f.rangeParts(x, y), func(o *Object, p nfPart) {
			o.setOwn(wkey("source"), String(p.src), pDefault)
		}), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		f, err := rt.thisDTF(this, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		kv := []any{"locale", f.locale, "calendar", f.calendar, "numberingSystem", f.nu, "timeZone", f.tz}
		if f.hourCycle != "" {
			kv = append(kv, "hourCycle", f.hourCycle, "hour12", is12(f.hourCycle))
		}
		if f.dateStyle == "" && f.timeStyle == "" {
			minute, second := f.minute, f.second
			if f.hour != "" && minute != "" {
				minute = "2-digit"
			}
			if (f.hour != "" || f.minute != "") && second != "" {
				second = "2-digit"
			}
			for _, kvp := range [][2]string{{"weekday", f.weekday}, {"era", f.era}, {"year", f.year}, {"month", f.month}, {"day", f.day},
				{"dayPeriod", f.dayPeriod}, {"hour", f.hour}, {"minute", minute}, {"second", second}} {
				if kvp[1] != "" {
					kv = append(kv, kvp[0], kvp[1])
				}
			}
			if f.fsd != 0 {
				kv = append(kv, "fractionalSecondDigits", f.fsd)
			}
			if f.timeZoneName != "" {
				kv = append(kv, "timeZoneName", f.timeZoneName)
			}
		} else {
			if f.dateStyle != "" {
				kv = append(kv, "dateStyle", f.dateStyle)
			}
			if f.timeStyle != "" {
				kv = append(kv, "timeStyle", f.timeStyle)
			}
		}
		return rt.createDataProps(kv...).Value(), nil
	})
}

// dateTimeFormatFor returns a formatter for Date.prototype.toLocale*String,
// cached when no locales / options are given.
func (rt *Runtime) dateTimeFormatFor(locales, options Value, required, defaults string) (*dateTimeFormat, error) {
	if locales.kind == KindUndefined && options.kind == KindUndefined {
		key := required + "/" + defaults + "/" + rt.defLocale()
		if f, ok := rt.dtfCache[key]; ok && f.sysLoc == rt.location {
			return f, nil
		}
		f, err := rt.newDateTimeFormat(Undefined, Undefined, required, defaults)
		if err != nil {
			return nil, err
		}
		if rt.dtfCache == nil {
			rt.dtfCache = map[string]*dateTimeFormat{}
		}
		rt.dtfCache[key] = f
		return f, nil
	}
	return rt.newDateTimeFormat(locales, options, required, defaults)
}

// ---- RelativeTimeFormat ----

type relTimeFormat struct {
	locale, base, nu, style, numeric string
	nf                               *numberFormat
}

var enShortRel = map[string][4]string{
	"year": {"{0} yr. ago", "{0} yr. ago", "in {0} yr.", "in {0} yr."}, "quarter": {"{0} qtr. ago", "{0} qtrs. ago", "in {0} qtr.", "in {0} qtrs."},
	"month": {"{0} mo. ago", "{0} mo. ago", "in {0} mo.", "in {0} mo."}, "week": {"{0} wk. ago", "{0} wk. ago", "in {0} wk.", "in {0} wk."},
	"day": {"{0} day ago", "{0} days ago", "in {0} day", "in {0} days"}, "hour": {"{0} hr. ago", "{0} hr. ago", "in {0} hr.", "in {0} hr."},
	"minute": {"{0} min. ago", "{0} min. ago", "in {0} min.", "in {0} min."}, "second": {"{0} sec. ago", "{0} sec. ago", "in {0} sec.", "in {0} sec."},
}

var enNarrowRel = map[string][4]string{
	"year": {"{0}y ago", "{0}y ago", "in {0}y", "in {0}y"}, "quarter": {"{0}q ago", "{0}q ago", "in {0}q", "in {0}q"},
	"month": {"{0}mo ago", "{0}mo ago", "in {0}mo", "in {0}mo"}, "week": {"{0}w ago", "{0}w ago", "in {0}w", "in {0}w"},
	"day": {"{0}d ago", "{0}d ago", "in {0}d", "in {0}d"}, "hour": {"{0}h ago", "{0}h ago", "in {0}h", "in {0}h"},
	"minute": {"{0}m ago", "{0}m ago", "in {0}m", "in {0}m"}, "second": {"{0}s ago", "{0}s ago", "in {0}s", "in {0}s"},
}

func (r *relTimeFormat) parts(v float64, unit string) []nfPart {
	d := ldata(r.base)
	neg := v < 0 || v == 0 && math.Signbit(v)
	if r.numeric == "auto" && v == math.Trunc(v) && math.Abs(v) <= 2 {
		if m, ok := d.relAuto[unit]; ok {
			if s, ok := m[int(v)]; ok {
				if d.lang == "en" && r.style != "long" && unit != "day" && unit != "second" {
					s = strings.NewReplacer("year", "yr.", "quarter", "qtr.", "month", "mo.", "week", "wk.").Replace(s)
				}
				return []nfPart{{typ: "literal", val: s}}
			}
		}
	}
	x := floatToIntlNum(math.Abs(v))
	numParts := r.nf.partition(x)
	_, ip, fp := r.nf.roundDigits(x)
	cat := pluralCategory(r.base, ip, fp, false)
	var pat string
	if d.lang == "en" && r.style != "long" {
		tbl := enShortRel
		if r.style == "narrow" {
			tbl = enNarrowRel
		}
		p := tbl[unit]
		idx := 1
		if cat == "one" {
			idx = 0
		}
		if !neg {
			idx += 2
		}
		pat = p[idx]
	} else {
		forms := d.rel[unit]
		m := forms[1]
		if neg {
			m = forms[0]
		}
		var ok bool
		if pat, ok = m[cat]; !ok {
			pat = m["other"]
		}
	}
	var out []nfPart
	i := strings.Index(pat, "{0}")
	if i < 0 {
		return []nfPart{{typ: "literal", val: pat}}
	}
	if i > 0 {
		out = append(out, nfPart{typ: "literal", val: pat[:i]})
	}
	for _, p := range numParts {
		p.src = unit // unit annotation
		out = append(out, p)
	}
	if rest := pat[i+3:]; rest != "" {
		out = append(out, nfPart{typ: "literal", val: rest})
	}
	return out
}

func (rt *Runtime) initIntlRelativeTimeFormat(intl *Object) {
	var proto *Object
	_, proto = rt.intlCtor(intl, "RelativeTimeFormat", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.RelativeTimeFormat requires 'new'")
		}
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.coerceOptions(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
		nu, err := rt.getStringOption(o, "numberingSystem", nil, "")
		if err != nil {
			return Undefined, err
		}
		if nu != "" && !isWellFormedTypeSequence(nu) {
			return Undefined, rt.rangeError("Invalid numberingSystem : %s", nu)
		}
		res := rt.resolveLocale(req, []string{"nu"}, map[string]string{"nu": nu}, validNu)
		r := &relTimeFormat{locale: res.locale, base: res.key, nu: res.ext["nu"]}
		if r.nu == "" {
			r.nu = res.data.nu
		}
		if r.style, err = rt.getStringOption(o, "style", []string{"long", "short", "narrow"}, "long"); err != nil {
			return Undefined, err
		}
		if r.numeric, err = rt.getStringOption(o, "numeric", []string{"always", "auto"}, "always"); err != nil {
			return Undefined, err
		}
		r.nf = &numberFormat{locale: r.locale, base: r.base, nu: r.nu, style: "decimal", notation: "standard", useGrouping: "auto",
			signDisplay: "auto", minInt: 1, maxFD: 3, minSD: 1, maxSD: 21, roundingIncrement: 1, roundingMode: "halfExpand", trailingZeroDisplay: "auto"}
		obj, err := rt.newIntlObject(nt, proto, r)
		if err != nil {
			return Undefined, err
		}
		return obj.Value(), nil
	})
	this := func(v Value, m string) (*relTimeFormat, error) {
		if v.kind == KindObject {
			if r, ok := v.obj().internal.(*relTimeFormat); ok {
				return r, nil
			}
		}
		return nil, rt.typeError("Method Intl.RelativeTimeFormat.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	args2 := func(rt *Runtime, args []Value) (float64, string, error) {
		v, err := rt.ToNumber(arg(args, 0))
		if err != nil {
			return 0, "", err
		}
		us, err := rt.toString(arg(args, 1))
		if err != nil {
			return 0, "", err
		}
		u := us.GoString()
		switch u {
		case "seconds", "minutes", "hours", "days", "weeks", "months", "quarters", "years":
			u = u[:len(u)-1]
		case "second", "minute", "hour", "day", "week", "month", "quarter", "year":
		default:
			return 0, "", rt.rangeError("Invalid unit argument for format() '%s'", u)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, "", rt.rangeError("Invalid number value")
		}
		return v, u, nil
	}
	rt.defineMethod(proto, "format", 2, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		r, err := this(tv, "format")
		if err != nil {
			return Undefined, err
		}
		v, u, err := args2(rt, args)
		if err != nil {
			return Undefined, err
		}
		return String(joinParts(r.parts(v, u))), nil
	})
	rt.defineMethod(proto, "formatToParts", 2, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		r, err := this(tv, "formatToParts")
		if err != nil {
			return Undefined, err
		}
		v, u, err := args2(rt, args)
		if err != nil {
			return Undefined, err
		}
		return rt.partsArray(r.parts(v, u), func(o *Object, p nfPart) {
			if p.typ != "literal" {
				o.setOwn(wkey("unit"), String(p.src), pDefault)
			}
		}), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		r, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		return rt.createDataProps("locale", r.locale, "style", r.style, "numeric", r.numeric, "numberingSystem", r.nu).Value(), nil
	})
}
