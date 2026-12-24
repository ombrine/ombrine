package i18n

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Argument types with language-specific formatting. Plain integers and
// floats are formatted as numbers too (grouping and decimal separators);
// strings are inserted as they are.
type (
	// Bytes is a byte count shown with binary units: "1.5 MB",
	// French "1,5 Mo", Spanish "1,5 MB".
	Bytes int64
	// Percent is a percentage given as 0-100: "50%", French "50 %".
	Percent float64
	// Fixed is a number with exactly Frac fraction digits (0-6).
	Fixed struct {
		V    float64
		Frac int
	}
	// Date is a calendar date: "Dec 24, 2026", "24 déc. 2026".
	Date time.Time
	// DateLong has the month spelled out and the weekday: "Thursday,
	// December 24, 2026", "jeudi 24 décembre 2026".
	DateLong time.Time
	// Time is a time of day: "3:04 PM", "15:04".
	Time time.Time
	// DateTime is a date and time: "Dec 24, 2026, 3:04 PM".
	DateTime time.Time
	// Raw is inserted as is: never formatted as a number (years, ports,
	// identifiers).
	Raw string
)

type numSyms struct {
	dec, group string
	minGroup   int // digits in the integer part before grouping starts
}

func symbols(l Lang) numSyms {
	switch l {
	case French:
		return numSyms{",", "\u202f", 4}
	case Spanish:
		return numSyms{",", ".", 5} // CLDR es: minimumGroupingDigits 2
	case German, Italian, PortugueseBR:
		return numSyms{",", ".", 4}
	case Russian:
		return numSyms{",", "\u00a0", 4}
	}
	// English, Japanese, Korean, Chinese
	return numSyms{".", ",", 4}
}

// Number formats v for l with up to two fraction digits (trailing zeros
// dropped): 1234.5 → "1,234.5", French "1 234,5".
func Number(l Lang, v float64) string { return formatFloat(l, v, 2, true) }

// Int formats an integer for l: 12345 → "12,345", French "12 345",
// Spanish "12.345" (1234 stays "1234" in Spanish).
func Int(l Lang, n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	s = group(s, symbols(l))
	if neg {
		return "-" + s
	}
	return s
}

func group(digits string, sy numSyms) string {
	if len(digits) < sy.minGroup {
		return digits
	}
	var b strings.Builder
	first := len(digits) % 3
	if first == 0 {
		first = 3
	}
	b.WriteString(digits[:first])
	for i := first; i < len(digits); i += 3 {
		b.WriteString(sy.group)
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

func formatFloat(l Lang, v float64, frac int, trim bool) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	if frac < 0 {
		frac = 0
	} else if frac > 6 {
		frac = 6
	}
	if math.Abs(v) >= 1e18 {
		return strconv.FormatFloat(v, 'g', 6, 64)
	}
	s := strconv.FormatFloat(v, 'f', frac, 64)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	ip, fp, _ := strings.Cut(s, ".")
	if trim {
		fp = strings.TrimRight(fp, "0")
	}
	sy := symbols(l)
	out := group(ip, sy)
	if fp != "" {
		out += sy.dec + fp
	}
	if neg && strings.Trim(out, "0.,\u202f") != "" {
		out = "-" + out
	}
	return out
}

// formatPlain formats f without grouping or locale ("=" plural keys).
func formatPlain(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// FormatBytes formats a byte count for l.
func FormatBytes(l Lang, n int64) string {
	if n < 0 {
		n = 0
	}
	units := [...]string{"B", "KB", "MB", "GB", "TB"}
	switch l {
	case French:
		units = [...]string{"o", "Ko", "Mo", "Go", "To"}
	case Russian:
		units = [...]string{"Б", "КБ", "МБ", "ГБ", "ТБ"}
	}
	nb := "\u00a0"
	switch {
	case n < 1<<10:
		return Int(l, n) + nb + units[0]
	case n < 1<<20:
		return Int(l, n>>10) + nb + units[1]
	}
	v := float64(n) / (1 << 20)
	u := 2
	for v >= 1024 && u < len(units)-1 {
		v /= 1024
		u++
	}
	return formatFloat(l, v, 1, true) + nb + units[u]
}

// FormatPercent formats a 0-100 percentage for l (one fraction digit at
// most).
func FormatPercent(l Lang, p float64) string {
	s := formatFloat(l, p, 1, true)
	switch l {
	case French:
		return s + "\u202f%"
	case Spanish, German, Russian:
		return s + "\u00a0%"
	}
	return s + "%"
}

var (
	monthsShort = map[Lang][12]string{
		English:      {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
		French:       {"janv.", "févr.", "mars", "avr.", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."},
		Spanish:      {"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sept", "oct", "nov", "dic"},
		German:       {"Jan.", "Feb.", "März", "Apr.", "Mai", "Juni", "Juli", "Aug.", "Sept.", "Okt.", "Nov.", "Dez."},
		Italian:      {"gen", "feb", "mar", "apr", "mag", "giu", "lug", "ago", "set", "ott", "nov", "dic"},
		PortugueseBR: {"jan.", "fev.", "mar.", "abr.", "mai.", "jun.", "jul.", "ago.", "set.", "out.", "nov.", "dez."},
		Russian:      {"янв.", "февр.", "мар.", "апр.", "мая", "июн.", "июл.", "авг.", "сент.", "окт.", "нояб.", "дек."},
	}
	monthsLong = map[Lang][12]string{
		English:      {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		French:       {"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
		Spanish:      {"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"},
		German:       {"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
		Italian:      {"gennaio", "febbraio", "marzo", "aprile", "maggio", "giugno", "luglio", "agosto", "settembre", "ottobre", "novembre", "dicembre"},
		PortugueseBR: {"janeiro", "fevereiro", "março", "abril", "maio", "junho", "julho", "agosto", "setembro", "outubro", "novembro", "dezembro"},
		Russian:      {"января", "февраля", "марта", "апреля", "мая", "июня", "июля", "августа", "сентября", "октября", "ноября", "декабря"}, // genitive: "24 декабря"
	}
	weekdays = map[Lang][7]string{
		English:      {"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"},
		French:       {"dimanche", "lundi", "mardi", "mercredi", "jeudi", "vendredi", "samedi"},
		Spanish:      {"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"},
		German:       {"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"},
		Italian:      {"domenica", "lunedì", "martedì", "mercoledì", "giovedì", "venerdì", "sabato"},
		PortugueseBR: {"domingo", "segunda-feira", "terça-feira", "quarta-feira", "quinta-feira", "sexta-feira", "sábado"},
		Russian:      {"воскресенье", "понедельник", "вторник", "среда", "четверг", "пятница", "суббота"},
		Japanese:     {"日曜日", "月曜日", "火曜日", "水曜日", "木曜日", "金曜日", "土曜日"},
		Korean:       {"일요일", "월요일", "화요일", "수요일", "목요일", "금요일", "토요일"},
		ChineseCN:    {"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"},
	}
)

func dateLang(l Lang) Lang {
	if l.Known() && l != Pseudo {
		return l
	}
	return English
}

// FormatDate formats t's date for l (CLDR medium dates): "Dec 24, 2026",
// "24 déc. 2026", "24.12.2026"-style languages use their month
// abbreviations ("24. Dez. 2026"), CJK "2026年12月24日".
func FormatDate(l Lang, t time.Time) string {
	l = dateLang(l)
	d, y := t.Day(), t.Year()
	switch l {
	case French, Spanish, Italian:
		return fmt.Sprintf("%d %s %d", d, monthsShort[l][t.Month()-1], y)
	case German:
		return fmt.Sprintf("%d. %s %d", d, monthsShort[l][t.Month()-1], y)
	case PortugueseBR:
		return fmt.Sprintf("%d de %s de %d", d, monthsShort[l][t.Month()-1], y)
	case Russian:
		return fmt.Sprintf("%d %s %d г.", d, monthsShort[l][t.Month()-1], y)
	case Japanese, ChineseCN:
		return fmt.Sprintf("%d年%d月%d日", y, int(t.Month()), d)
	case Korean:
		return fmt.Sprintf("%d. %d. %d.", y, int(t.Month()), d)
	}
	return fmt.Sprintf("%s %d, %d", monthsShort[English][t.Month()-1], d, y)
}

// FormatDateLong formats t's date with the weekday for l (CLDR full
// dates).
func FormatDateLong(l Lang, t time.Time) string {
	l = dateLang(l)
	d, y, mo := t.Day(), t.Year(), int(t.Month())
	wd := weekdays[l][t.Weekday()]
	m := monthsLong[l][(mo+11)%12]
	switch l {
	case French:
		ds := strconv.Itoa(d)
		if d == 1 {
			ds = "1er"
		}
		return fmt.Sprintf("%s %s %s %d", wd, ds, m, y)
	case Spanish, PortugueseBR:
		return fmt.Sprintf("%s, %d de %s de %d", wd, d, m, y)
	case German:
		return fmt.Sprintf("%s, %d. %s %d", wd, d, m, y)
	case Italian:
		return fmt.Sprintf("%s %d %s %d", wd, d, m, y)
	case Russian:
		return fmt.Sprintf("%s, %d %s %d г.", wd, d, m, y)
	case Japanese, ChineseCN:
		return fmt.Sprintf("%d年%d月%d日%s", y, mo, d, wd)
	case Korean:
		return fmt.Sprintf("%d년 %d월 %d일 %s", y, mo, d, wd)
	}
	return fmt.Sprintf("%s, %s %d, %d", wd, m, d, y)
}

// FormatTime formats t's time of day for l: "3:04 PM", "15:04", Korean
// "오후 3:04".
func FormatTime(l Lang, t time.Time) string {
	switch dateLang(l) {
	case English:
		return t.Format("3:04 PM")
	case Korean:
		if t.Hour() < 12 {
			return "오전 " + t.Format("3:04")
		}
		return "오후 " + t.Format("3:04")
	}
	return t.Format("15:04")
}

// FormatDateTime formats t's date and time for l.
func FormatDateTime(l Lang, t time.Time) string {
	switch dateLang(l) {
	case Japanese, ChineseCN, Korean:
		return FormatDate(l, t) + " " + FormatTime(l, t)
	}
	return FormatDate(l, t) + ", " + FormatTime(l, t)
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case Fixed:
		return x.V, true
	case Bytes:
		return float64(x), true
	case Percent:
		return float64(x), true
	}
	return 0, false
}

// formatValue formats an argument for l.
func formatValue(l Lang, v any) string {
	if l == Pseudo || l == "" {
		l = English
	}
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case Raw:
		return string(x)
	case int:
		return Int(l, int64(x))
	case int8:
		return Int(l, int64(x))
	case int16:
		return Int(l, int64(x))
	case int32:
		return Int(l, int64(x))
	case int64:
		return Int(l, x)
	case uint:
		return formatFloat(l, float64(x), 0, true)
	case uint8:
		return Int(l, int64(x))
	case uint16:
		return Int(l, int64(x))
	case uint32:
		return Int(l, int64(x))
	case uint64:
		return formatFloat(l, float64(x), 0, true)
	case float32:
		return formatFloat(l, float64(x), 2, true)
	case float64:
		return formatFloat(l, x, 2, true)
	case Fixed:
		return formatFloat(l, x.V, x.Frac, false)
	case Bytes:
		return FormatBytes(l, int64(x))
	case Percent:
		return FormatPercent(l, float64(x))
	case Date:
		return FormatDate(l, time.Time(x))
	case DateLong:
		return FormatDateLong(l, time.Time(x))
	case Time:
		return FormatTime(l, time.Time(x))
	case DateTime:
		return FormatDateTime(l, time.Time(x))
	case time.Time:
		return FormatDateTime(l, x)
	case fmt.Stringer:
		return x.String()
	case error:
		return x.Error()
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

// Format formats one value for the current language as a message argument
// would be (numbers, Bytes, Percent, Date, ...).
func Format(v any) string { return formatValue(Current(), v) }
