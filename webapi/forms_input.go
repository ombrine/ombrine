package webapi

// Individual form controls: input (values, value modes, sanitization,
// valueAsNumber/valueAsDate, stepping, selection API, constraint
// validation), textarea, select/option/optgroup/datalist, button, label,
// fieldset, legend, output, progress, meter and object.

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// formsRaw remembers the value last set by script (before dom-level
// sanitization) and the value dom stored for it: when they still match,
// the value was not changed by a user edit since.
type formsRaw struct{ raw, dom string }

// formsSel is the text selection of an input or textarea, in UTF-16 code
// units.
type formsSel struct {
	start, end int
	dir        string
}

// formsValueMode returns the value mode of an input type.
func formsValueMode(t string) string {
	switch t {
	case "hidden", "submit", "image", "reset", "button":
		return "default"
	case "checkbox", "radio":
		return "default/on"
	case "file":
		return "filename"
	}
	return "value"
}

// formsSelectionApplies reports whether the selection API applies.
func formsSelectionApplies(n *dom.Node) bool {
	if n.IsHTMLElement("textarea") {
		return true
	}
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "text", "search", "url", "tel", "password":
			return true
		}
	}
	return false
}

func formsU16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// Values

// formsRawValue returns the unsanitized value of a value-mode input.
func formsRawValue(n *dom.Node) string {
	if !n.ValueDirty() {
		return n.GetAttr("value")
	}
	cur := n.Value()
	if r, ok := n.UserData(fkRaw).(*formsRaw); ok && r.dom == cur {
		return r.raw
	}
	return cur
}

// formsUserEdited reports whether the value was last changed by the user.
func formsUserEdited(n *dom.Node) bool {
	if !n.ValueDirty() {
		return false
	}
	r, ok := n.UserData(fkRaw).(*formsRaw)
	return !ok || r.dom != n.Value()
}

// formsInputValue implements the input value getter.
func (w *Window) formsInputValue(n *dom.Node) string {
	t := n.InputType()
	if formsValueMode(t) != "value" {
		if t == "file" {
			return inputFileValue(n)
		}
		return n.Value()
	}
	return formsSanitize(n, t, formsRawValue(n))
}

// formsControlValue returns the value of an input, textarea or other control.
func (w *Window) formsControlValue(n *dom.Node) string {
	if n.IsHTMLElement("input") {
		return w.formsInputValue(n)
	}
	return n.Value()
}

// formsSetControlValue implements the value setter of input and textarea.
func (w *Window) formsSetControlValue(c *Call, n *dom.Node, v string) {
	if n.IsHTMLElement("input") && formsValueMode(n.InputType()) != "value" {
		c.Check(n.SetValue(v))
		if n.InputType() == "file" {
			clearInputFiles(n)
		}
		return
	}
	old := w.formsControlValue(n)
	c.Check(n.SetValue(v))
	n.SetUserData(fkRaw, &formsRaw{raw: v, dom: n.Value()})
	if nv := w.formsControlValue(n); nv != old {
		l := formsU16Len(nv)
		n.SetUserData(fkSel, &formsSel{start: l, end: l, dir: "none"})
	}
}

var formsEmailRe = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+/=?^_`{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$")

func formsStripNewlines(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// formsSanitize implements the value sanitization algorithms.
func formsSanitize(n *dom.Node, t, v string) string {
	switch t {
	case "text", "search", "tel", "password":
		return formsStripNewlines(v)
	case "url":
		return dom.TrimASCIIWhitespace(formsStripNewlines(v))
	case "email":
		v = formsStripNewlines(v)
		if n.HasAttribute("multiple") {
			parts := strings.Split(v, ",")
			for i := range parts {
				parts[i] = dom.TrimASCIIWhitespace(parts[i])
			}
			return strings.Join(parts, ",")
		}
		return dom.TrimASCIIWhitespace(v)
	case "number":
		if _, ok := formsParseFloat(v); !ok {
			return ""
		}
		return v
	case "range":
		return n.SanitizeValue("range", v)
	case "color":
		if len(v) == 7 && v[0] == '#' {
			for i := 1; i < 7; i++ {
				c := v[i]
				if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
					return "#000000"
				}
			}
			return strings.ToLower(v)
		}
		return "#000000"
	case "date", "month", "week", "time":
		if _, ok := formsParseValue(t, v); !ok {
			return ""
		}
		return v
	case "datetime-local":
		f, ok := formsParseValue(t, v)
		if !ok {
			return ""
		}
		return formsSerialize(t, f)
	}
	return v
}

// formsNum formats a number like Number.prototype.toString.
func formsNum(f float64) string {
	if f == 0 {
		return "0"
	}
	a := math.Abs(f)
	if a >= 1e-7 && a < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return formatJSNumber(f)
}

// formsParseFloat parses a valid floating-point number (HTML syntax).
func formsParseFloat(s string) (float64, bool) {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	d1 := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	intDigits := i > d1
	if i < len(s) && s[i] == '.' {
		i++
		d2 := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == d2 {
			return 0, false
		}
	} else if !intDigits {
		return 0, false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '-' || s[i] == '+') {
			i++
		}
		d3 := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == d3 {
			return 0, false
		}
	}
	if i != len(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) {
		return 0, false
	}
	if f == 0 {
		f = 0 // -0 → 0
	}
	return f, true
}

// ---------------------------------------------------------------------------
// Dates and times

func formsDigits(s string, min, max int) (int, string, bool) {
	i := 0
	for i < len(s) && i < max && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i < min {
		return 0, s, false
	}
	v, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, s, false
	}
	return v, s[i:], true
}

func formsDaysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// formsParseYM parses "YYYY-MM" at the start of s.
func formsParseYM(s string) (y, m int, rest string, ok bool) {
	y, s, ok = formsDigits(s, 4, 6)
	if !ok || y < 1 || len(s) < 3 || s[0] != '-' {
		return 0, 0, "", false
	}
	if len(s) > 1 && (s[1] < '0' || s[1] > '9') {
		return 0, 0, "", false
	}
	m, s, ok = formsDigits(s[1:], 2, 2)
	if !ok || m < 1 || m > 12 {
		return 0, 0, "", false
	}
	return y, m, s, true
}

func formsParseDate(s string) (y, m, d int, rest string, ok bool) {
	y, m, s, ok = formsParseYM(s)
	if !ok || len(s) < 3 || s[0] != '-' {
		return 0, 0, 0, "", false
	}
	d, s, ok = formsDigits(s[1:], 2, 2)
	if !ok || d < 1 || d > formsDaysIn(y, m) {
		return 0, 0, 0, "", false
	}
	return y, m, d, s, true
}

// formsParseTime parses a valid time string; returns ms since midnight.
func formsParseTime(s string) (float64, bool) {
	h, s, ok := formsDigits(s, 2, 2)
	if !ok || h > 23 || len(s) < 3 || s[0] != ':' {
		return 0, false
	}
	mi, s, ok := formsDigits(s[1:], 2, 2)
	if !ok || mi > 59 {
		return 0, false
	}
	ms := float64(h*3600000 + mi*60000)
	if s == "" {
		return ms, true
	}
	if s[0] != ':' {
		return 0, false
	}
	sec, s, ok := formsDigits(s[1:], 2, 2)
	if !ok || sec > 59 {
		return 0, false
	}
	ms += float64(sec * 1000)
	if s == "" {
		return ms, true
	}
	if s[0] != '.' || len(s) < 2 || len(s) > 4 {
		return 0, false
	}
	frac := s[1:]
	for i := 0; i < len(frac); i++ {
		if frac[i] < '0' || frac[i] > '9' {
			return 0, false
		}
	}
	for len(frac) < 3 {
		frac += "0"
	}
	f, _ := strconv.Atoi(frac)
	return ms + float64(f), true
}

func formsWeeksIn(y int) int {
	jan1 := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).Weekday()
	leap := formsDaysIn(y, 2) == 29
	if jan1 == time.Thursday || (leap && jan1 == time.Wednesday) {
		return 53
	}
	return 52
}

func formsDateMs(y, m, d int) float64 {
	return float64(time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC).UnixMilli())
}

// formsParseValue converts a value string of a date/time/number type to
// a number (ms for date, week, time, datetime-local; months for month).
func formsParseValue(t, s string) (float64, bool) {
	switch t {
	case "number", "range":
		return formsParseFloat(s)
	case "date":
		y, m, d, rest, ok := formsParseDate(s)
		if !ok || rest != "" {
			return 0, false
		}
		return formsDateMs(y, m, d), true
	case "month":
		y, m, rest, ok := formsParseYM(s)
		if !ok || rest != "" {
			return 0, false
		}
		return float64((y-1970)*12 + m - 1), true
	case "week":
		y, rest, ok := formsDigits(s, 4, 6)
		if !ok || y < 1 || len(rest) < 4 || rest[0] != '-' || rest[1] != 'W' {
			return 0, false
		}
		wk, rest, ok := formsDigits(rest[2:], 2, 2)
		if !ok || rest != "" || wk < 1 || wk > formsWeeksIn(y) {
			return 0, false
		}
		jan4 := time.Date(y, 1, 4, 0, 0, 0, 0, time.UTC)
		wd := (int(jan4.Weekday()) + 6) % 7
		mon := jan4.AddDate(0, 0, -wd+(wk-1)*7)
		return float64(mon.UnixMilli()), true
	case "time":
		return formsParseTime(s)
	case "datetime-local":
		y, m, d, rest, ok := formsParseDate(s)
		if !ok || len(rest) < 2 || (rest[0] != 'T' && rest[0] != ' ') {
			return 0, false
		}
		tm, ok := formsParseTime(rest[1:])
		if !ok {
			return 0, false
		}
		return formsDateMs(y, m, d) + tm, true
	}
	return 0, false
}

func formsTimeString(ms int64) string {
	ms %= 86400000
	if ms < 0 {
		ms += 86400000
	}
	h, mi, s, f := ms/3600000, ms/60000%60, ms/1000%60, ms%1000
	out := pad2(int(h)) + ":" + pad2(int(mi))
	if s != 0 || f != 0 {
		out += ":" + pad2(int(s))
		if f != 0 {
			fs := strconv.Itoa(int(f) + 1000)[1:]
			out += "." + fs
		}
	}
	return out
}

func pad2(i int) string {
	if i < 10 {
		return "0" + strconv.Itoa(i)
	}
	return strconv.Itoa(i)
}

func formsYear(y int) string {
	s := strconv.Itoa(y)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

// formsSerialize converts a number back into a value string ("" when
// out of range).
func formsSerialize(t string, f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return ""
	}
	if t == "number" || t == "range" {
		return formsNum(f)
	}
	if t == "month" {
		m := int64(math.Floor(f))
		y := 1970 + floorDiv(m, 12)
		mo := m - floorDiv(m, 12)*12 + 1
		if y < 1 || y > 275760 {
			return ""
		}
		return formsYear(int(y)) + "-" + pad2(int(mo))
	}
	if math.Abs(f) > 8.64e15 {
		return ""
	}
	ms := int64(math.Floor(f))
	tm := time.UnixMilli(ms).UTC()
	if t != "time" && tm.Year() < 1 {
		return ""
	}
	date := formsYear(tm.Year()) + "-" + pad2(int(tm.Month())) + "-" + pad2(tm.Day())
	switch t {
	case "date":
		return date
	case "week":
		y, wk := tm.ISOWeek()
		if y < 1 {
			return ""
		}
		return formsYear(y) + "-W" + pad2(wk)
	case "time":
		return formsTimeString(ms)
	case "datetime-local":
		return date + "T" + formsTimeString(ms)
	}
	return ""
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// formsStep describes min/max/step of a numeric or date input.
type formsStep struct {
	min, max       float64
	hasMin, hasMax bool
	step           float64 // allowed value step (scaled)
	hasStep        bool
	base           float64
}

func formsNumericType(t string) bool {
	switch t {
	case "number", "range", "date", "month", "week", "time", "datetime-local":
		return true
	}
	return false
}

func formsStepInfoOf(n *dom.Node, t string) formsStep {
	var si formsStep
	defStep, scale, defBase := 1.0, 1.0, 0.0
	switch t {
	case "date":
		scale = 86400000
	case "week":
		scale, defBase = 604800000, -259200000
	case "time", "datetime-local":
		defStep, scale = 60, 1000
	}
	parse := func(s string) (float64, bool) {
		if t == "number" || t == "range" {
			return parseHTMLFloat(s)
		}
		return formsParseValue(t, s)
	}
	if v, ok := n.GetAttribute("min"); ok {
		si.min, si.hasMin = parse(v)
	}
	if v, ok := n.GetAttribute("max"); ok {
		si.max, si.hasMax = parse(v)
	}
	if t == "range" {
		if !si.hasMin {
			si.min, si.hasMin = 0, true
		}
		if !si.hasMax {
			si.max, si.hasMax = 100, true
		}
	}
	si.hasStep = true
	step := defStep
	if v, ok := n.GetAttribute("step"); ok {
		if strings.EqualFold(dom.TrimASCIIWhitespace(v), "any") {
			si.hasStep = false
		} else if f, ok := parseHTMLFloat(v); ok && f > 0 {
			step = f
			if t == "date" || t == "month" || t == "week" {
				step = math.Round(step)
				if step < 1 {
					step = 1
				}
			}
		}
	}
	si.step = step * scale
	si.base = defBase
	if si.hasMin {
		si.base = si.min
	} else if v, ok := n.GetAttribute("value"); ok {
		if f, ok := parse(v); ok {
			si.base = f
		}
	}
	return si
}

func formsAligned(v, base, step float64) bool {
	r := (v - base) / step
	return math.Abs(r-math.Round(r)) <= 1e-9*math.Max(1, math.Abs(r))
}

// formsStepBy implements stepUp/stepDown.
func (w *Window) formsStepBy(c *Call, n *dom.Node, k float64) {
	t := n.InputType()
	if !formsNumericType(t) {
		c.DOMError("InvalidStateError", "This form element is not steppable.")
	}
	si := formsStepInfoOf(n, t)
	if !si.hasStep {
		c.DOMError("InvalidStateError", "This form element does not have an allowed value step.")
	}
	if si.hasMin && si.hasMax && si.min > si.max {
		return
	}
	v, ok := formsParseValue(t, w.formsInputValue(n))
	if !ok {
		v = 0
	}
	before := v
	if !formsAligned(v, si.base, si.step) {
		r := (v - si.base) / si.step
		if k < 0 {
			v = si.base + math.Floor(r)*si.step
		} else {
			v = si.base + math.Ceil(r)*si.step
		}
	} else {
		v += si.step * k
	}
	if si.hasMin && v < si.min {
		v = si.base + math.Ceil((si.min-si.base)/si.step-1e-9)*si.step
	}
	if si.hasMax && v > si.max {
		v = si.base + math.Floor((si.max-si.base)/si.step+1e-9)*si.step
	}
	if (k < 0 && before < v) || (k > 0 && before > v) {
		return
	}
	// Remove floating-point noise (0.1 + 0.2).
	if r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 15, 64), 64); err == nil {
		v = r
	}
	w.formsSetControlValue(c, n, formsSerialize(t, v))
}

// ---------------------------------------------------------------------------
// Constraint validation

// formsValidity holds the validity states of a control.
type formsValidity struct {
	valueMissing, typeMismatch, patternMismatch, tooLong, tooShort,
	rangeUnderflow, rangeOverflow, stepMismatch, badInput, customError bool
}

func (v formsValidity) valid() bool {
	return !(v.valueMissing || v.typeMismatch || v.patternMismatch || v.tooLong || v.tooShort ||
		v.rangeUnderflow || v.rangeOverflow || v.stepMismatch || v.badInput || v.customError)
}

func formsValidURL(s string) bool {
	u, err := netload.ParseURL(s)
	if err != nil || u.Scheme == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss", "ftp":
		return u.Host != ""
	}
	return true
}

func (w *Window) formsValidityOf(n *dom.Node) formsValidity {
	var v formsValidity
	if s, _ := n.UserData(fkCustom).(string); s != "" {
		v.customError = true
	}
	if !n.IsHTML() {
		return v
	}
	switch n.LocalName {
	case "input":
		w.formsInputValidity(n, &v)
	case "textarea":
		val := n.Value()
		if n.HasAttribute("required") && !n.IsDisabled() && !n.HasAttribute("readonly") && val == "" {
			v.valueMissing = true
		}
		formsLengthValidity(n, val, &v)
	case "select":
		if n.HasAttribute("required") {
			sel := n.SelectedOptions()
			if len(sel) == 0 {
				v.valueMissing = true
			} else if !n.IsMultipleSelect() && formsDisplaySize(n) == 1 {
				opts := n.Options()
				if len(opts) > 0 && sel[0] == opts[0] && opts[0].Value() == "" && opts[0].Parent == n {
					v.valueMissing = true
				}
			}
		}
	}
	return v
}

// selectorValidity is the document's dom.ValidityHook: :valid/:invalid
// follow the same constraint checks as the validity IDL attribute
// (elements barred from validation count as valid, as before).
func (w *Window) selectorValidity(n *dom.Node) (bool, bool) {
	if w.closed || n.OwnerDocument != w.doc {
		return false, false
	}
	if formsBarred(n) {
		return true, true
	}
	return w.formsValidityOf(n).valid(), true
}

// fkPattern caches the last pattern check of a control: style matching
// of :valid/:invalid asks for validity on every restyle, and running the
// pattern means compiling a RegExp.
const fkPattern = "webapi.forms.patternCache"

type formsPatternCache struct {
	pattern, value string
	mismatch       bool
}

// formsPatternMismatch reports whether value s fails pattern p.
func (w *Window) formsPatternMismatch(n *dom.Node, p, s string) bool {
	if c, ok := n.UserData(fkPattern).(*formsPatternCache); ok && c.pattern == p && c.value == s {
		return c.mismatch
	}
	r, err := w.formsHelper("pattern", Str(p), Str(s))
	if err != nil {
		return false // not cached: a failed call (interrupt) may succeed later
	}
	mismatch := r.IsNumber() && r.Float() == 0
	if len(p)+len(s) <= 1<<16 {
		n.SetUserData(fkPattern, &formsPatternCache{pattern: p, value: s, mismatch: mismatch})
	}
	return mismatch
}

func formsDisplaySize(sel *dom.Node) int {
	if s, ok := parseHTMLInt(sel.GetAttr("size")); ok && s > 0 && sel.HasAttribute("size") {
		return int(s)
	}
	if sel.IsMultipleSelect() {
		return 4
	}
	return 1
}

func formsLengthValidity(n *dom.Node, val string, v *formsValidity) {
	if val == "" || !formsUserEdited(n) {
		return
	}
	l := formsU16Len(val)
	if mx, ok := parseHTMLInt(n.GetAttr("maxlength")); ok && n.HasAttribute("maxlength") && mx >= 0 && int64(l) > mx {
		v.tooLong = true
	}
	if mn, ok := parseHTMLInt(n.GetAttr("minlength")); ok && n.HasAttribute("minlength") && mn >= 0 && int64(l) < mn {
		v.tooShort = true
	}
}

func (w *Window) formsInputValidity(n *dom.Node, v *formsValidity) {
	t := n.InputType()
	val := w.formsInputValue(n)
	required := n.HasAttribute("required")
	switch t {
	case "checkbox":
		v.valueMissing = required && !n.Checked()
		return
	case "radio":
		anyReq, anyChecked := false, false
		for _, r := range n.RadioGroup() {
			if r.HasAttribute("required") {
				anyReq = true
			}
			if r.Checked() {
				anyChecked = true
			}
		}
		v.valueMissing = anyReq && !anyChecked
		return
	case "file":
		v.valueMissing = required && len(InputFiles(n)) == 0
		return
	case "hidden", "submit", "image", "reset", "button", "color", "range":
	default:
		v.valueMissing = required && val == ""
	}
	switch t {
	case "text", "search", "url", "tel", "email", "password":
		formsLengthValidity(n, val, v)
		if val != "" {
			values := []string{val}
			if t == "email" && n.HasAttribute("multiple") {
				values = strings.Split(val, ",")
			}
			if t == "email" {
				for _, s := range values {
					if !formsEmailRe.MatchString(s) {
						v.typeMismatch = true
					}
				}
			}
			if t == "url" && !formsValidURL(val) {
				v.typeMismatch = true
			}
			if p, ok := n.GetAttribute("pattern"); ok {
				for _, s := range values {
					if w.formsPatternMismatch(n, p, s) {
						v.patternMismatch = true
					}
				}
			}
		}
	}
	if formsNumericType(t) && val != "" {
		f, ok := formsParseValue(t, val)
		if !ok {
			return
		}
		si := formsStepInfoOf(n, t)
		if si.hasMin && f < si.min {
			if !(t == "time" && si.hasMax && si.max < si.min && f <= si.max) {
				v.rangeUnderflow = true
			}
		}
		if si.hasMax && f > si.max {
			if !(t == "time" && si.hasMin && si.max < si.min && f >= si.min) {
				v.rangeOverflow = true
			}
		}
		if t == "time" && si.hasMin && si.hasMax && si.max < si.min {
			// reversed range: invalid only between max and min
			v.rangeUnderflow, v.rangeOverflow = false, false
			if f > si.max && f < si.min {
				v.rangeUnderflow, v.rangeOverflow = true, true
			}
		}
		if si.hasStep && si.step > 0 && !formsAligned(f, si.base, si.step) {
			v.stepMismatch = true
		}
	}
}

// formsValidationMessage implements validationMessage.
func (w *Window) formsValidationMessage(n *dom.Node) string {
	if formsBarred(n) {
		return ""
	}
	v := w.formsValidityOf(n)
	if v.customError {
		s, _ := n.UserData(fkCustom).(string)
		return s
	}
	t := ""
	if n.IsHTMLElement("input") {
		t = n.InputType()
	}
	switch {
	case v.valueMissing:
		switch {
		case t == "checkbox":
			return "Please check this box if you want to proceed."
		case t == "radio":
			return "Please select one of these options."
		case t == "file":
			return "Please select a file."
		case n.IsHTMLElement("select"):
			return "Please select an item in the list."
		}
		return "Please fill out this field."
	case v.typeMismatch:
		if t == "email" {
			return "Please enter an email address."
		}
		return "Please enter a URL."
	case v.patternMismatch:
		if title := n.GetAttr("title"); title != "" {
			return "Please match the requested format: " + title
		}
		return "Please match the requested format."
	case v.tooLong:
		return "Please shorten this text to " + n.GetAttr("maxlength") + " characters or less (you are currently using " +
			strconv.Itoa(formsU16Len(w.formsControlValue(n))) + " characters)."
	case v.tooShort:
		return "Please lengthen this text to " + n.GetAttr("minlength") + " characters or more (you are currently using " +
			strconv.Itoa(formsU16Len(w.formsControlValue(n))) + " characters)."
	case v.rangeUnderflow:
		return "Value must be greater than or equal to " + n.GetAttr("min") + "."
	case v.rangeOverflow:
		return "Value must be less than or equal to " + n.GetAttr("max") + "."
	case v.stepMismatch:
		return "Please enter a valid value."
	case v.badInput:
		return "Please enter a valid value."
	}
	return ""
}

// ---------------------------------------------------------------------------
// Selection API

// TextSelectionHost is implemented by hosts that edit text controls
// themselves (the engine): while the user edits a control, its selection
// (caret) lives in the host. Offsets are UTF-16 code units.
type TextSelectionHost interface {
	// TextControlSelection returns the selection of control n if the
	// host is editing it (ok false otherwise).
	TextControlSelection(n *dom.Node) (start, end int, dir string, ok bool)
	// SetTextControlSelection tells the host that script set n's
	// selection (ignored unless the host is editing n).
	SetTextControlSelection(n *dom.Node, start, end int, dir string)
}

// StoreTextControlSelection records the selection of text control n
// (UTF-16 offsets) without firing events: the engine calls it when it
// stops editing n, so the selection survives blur.
func (w *Window) StoreTextControlSelection(n *dom.Node, start, end int, dir string) {
	if n == nil || !formsSelectionApplies(n) {
		return
	}
	s := w.formsSelOf(n)
	s.start, s.end, s.dir = start, end, dir
	w.formsSelOf(n) // clamp
}

func (w *Window) formsSelOf(n *dom.Node) *formsSel {
	l := formsU16Len(w.formsControlValue(n))
	s, ok := n.UserData(fkSel).(*formsSel)
	if !ok {
		s = &formsSel{dir: "none"}
		n.SetUserData(fkSel, s)
	}
	if th, ok := w.host.(TextSelectionHost); ok {
		if a, b, dir, ok := th.TextControlSelection(n); ok {
			s.start, s.end, s.dir = max(a, 0), max(b, 0), dir
		}
	}
	if s.end > l {
		s.end = l
	}
	if s.start > s.end {
		s.start = s.end
	}
	return s
}

func (w *Window) formsQueueSelect(n *dom.Node) {
	w.Post("select", func() { w.FireEvent(n, "select", true, false) })
}

func (w *Window) formsSetSelection(n *dom.Node, start, end int, dir string) {
	l := formsU16Len(w.formsControlValue(n))
	if start < 0 {
		start = 0
	}
	if end < 0 {
		end = 0
	}
	if end > l {
		end = l
	}
	if start > end {
		start = end
	}
	switch dir {
	case "forward", "backward":
	default:
		dir = "none"
	}
	s := w.formsSelOf(n)
	changed := s.start != start || s.end != end || s.dir != dir
	s.start, s.end, s.dir = start, end, dir
	w.formsPushSel(n, s)
	if changed {
		w.formsQueueSelect(n)
	}
}

// formsPushSel hands a script-set selection to a host editing n.
func (w *Window) formsPushSel(n *dom.Node, s *formsSel) {
	if th, ok := w.host.(TextSelectionHost); ok {
		th.SetTextControlSelection(n, s.start, s.end, s.dir)
	}
}

func (w *Window) formsSelectionMixin(cl *Class) {
	need := func(c *Call) *dom.Node {
		n := c.Node()
		if !formsSelectionApplies(n) {
			c.DOMError("InvalidStateError", "The input element's type does not support selection.")
		}
		return n
	}
	offset := func(v js.Value) int {
		if v.IsNull() {
			return 0
		}
		return int(toUint32(w.toNum(v)))
	}
	cl.Prop("selectionStart", func(c *Call) js.Value {
		n := c.Node()
		if !formsSelectionApplies(n) {
			return js.Null
		}
		return Int(w.formsSelOf(n).start)
	}, func(c *Call, v js.Value) {
		n := need(c)
		s := w.formsSelOf(n)
		st := offset(v)
		end := s.end
		if end < st {
			end = st
		}
		w.formsSetSelection(n, st, end, s.dir)
	})
	cl.Prop("selectionEnd", func(c *Call) js.Value {
		n := c.Node()
		if !formsSelectionApplies(n) {
			return js.Null
		}
		return Int(w.formsSelOf(n).end)
	}, func(c *Call, v js.Value) {
		n := need(c)
		s := w.formsSelOf(n)
		w.formsSetSelection(n, s.start, offset(v), s.dir)
	})
	cl.Prop("selectionDirection", func(c *Call) js.Value {
		n := c.Node()
		if !formsSelectionApplies(n) {
			return js.Null
		}
		return Str(w.formsSelOf(n).dir)
	}, func(c *Call, v js.Value) {
		n := need(c)
		s := w.formsSelOf(n)
		w.formsSetSelection(n, s.start, s.end, w.toStr(v))
	})
	cl.Method("setSelectionRange", 2, func(c *Call) js.Value {
		c.Need(2)
		n := need(c)
		dir := "none"
		if c.Has(2) {
			dir = c.Str(2)
		}
		w.formsSetSelection(n, int(c.ULong(0)), int(c.ULong(1)), dir)
		w.noteScriptSelection(n) // execCommand('copy') source (clipboard.go)
		return js.Undefined
	})
	cl.Method("select", 0, func(c *Call) js.Value {
		n := c.Node()
		if !formsSelectionApplies(n) {
			return js.Undefined
		}
		s := w.formsSelOf(n)
		s.start, s.end, s.dir = 0, formsU16Len(w.formsControlValue(n)), "none"
		w.noteScriptSelection(n) // execCommand('copy') source (clipboard.go)
		w.formsPushSel(n, s)
		w.formsQueueSelect(n)
		return js.Undefined
	})
	cl.Method("setRangeText", 1, func(c *Call) js.Value {
		c.Need(1)
		n := need(c)
		repl := c.Str(0)
		val := utf16.Encode([]rune(w.formsControlValue(n)))
		s := w.formsSelOf(n)
		start, end := s.start, s.end
		mode := "preserve"
		if len(c.Args) > 1 {
			c.Need(3)
			start, end = int(c.ULong(1)), int(c.ULong(2))
			if c.Has(3) {
				mode = c.Str(3)
				switch mode {
				case "select", "start", "end", "preserve":
				default:
					c.TypeError("The provided value '%s' is not a valid enum value of type SelectionMode.", mode)
				}
			}
		}
		if start > end {
			c.DOMError("IndexSizeError", "The provided start value ("+strconv.Itoa(start)+") is larger than the provided end value ("+strconv.Itoa(end)+").")
		}
		if start > len(val) {
			start = len(val)
		}
		if end > len(val) {
			end = len(val)
		}
		selStart, selEnd := s.start, s.end
		r16 := utf16.Encode([]rune(repl))
		nv := string(utf16.Decode(val[:start])) + repl + string(utf16.Decode(val[end:]))
		dir := s.dir
		c.Check(n.SetValue(nv))
		n.SetUserData(fkRaw, &formsRaw{raw: nv, dom: n.Value()})
		newEnd := start + len(r16)
		switch mode {
		case "select":
			selStart, selEnd = start, newEnd
		case "start":
			selStart, selEnd = start, start
		case "end":
			selStart, selEnd = newEnd, newEnd
		default:
			delta := len(r16) - (end - start)
			if selStart > end {
				selStart += delta
			} else if selStart > start {
				selStart = start
			}
			if selEnd > end {
				selEnd += delta
			} else if selEnd > start {
				selEnd = newEnd
			}
		}
		ns := &formsSel{dir: dir}
		n.SetUserData(fkSel, ns)
		w.formsSetSelection(n, selStart, selEnd, dir)
		w.formsQueueSelect(n)
		return js.Undefined
	})
}

// ---------------------------------------------------------------------------
// select / option helpers

func formsOptions(sel *dom.Node) []*dom.Node { return sel.Options() }

func formsIsOptionOf(sel *dom.Node) func(*dom.Node) bool {
	return func(x *dom.Node) bool { return x.IsHTMLElement("option") && x.OwnerSelect() == sel }
}

// formsMaxOptions bounds the number of options created by length/index
// setters.
const formsMaxOptions = 100000

func (w *Window) formsOptionsCollection(sel *dom.Node) js.Value {
	return w.formsLive(sel, "options", "HTMLOptionsCollection", func() *dom.Node { return sel }, formsIsOptionOf(sel),
		func(l *nodeList, h *ListHooks) {
			h.Named = func(name string) (js.Value, bool) {
				n := l.live.NamedItem(name)
				if n == nil {
					return js.Undefined, false
				}
				return w.Wrap(n), true
			}
			h.Names = func() []string { return l.live.SupportedNames() }
			h.SetIndex = func(i int, v js.Value) error { return w.formsOptionsSetIndex(sel, i, v) }
		})
}

// formsOptionsSetIndex implements the HTMLOptionsCollection indexed setter.
func (w *Window) formsOptionsSetIndex(sel *dom.Node, i int, v js.Value) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if ts, ok := r.(throwSignal); ok {
				err = w.toJSError(ts.err)
				return
			}
			panic(r)
		}
	}()
	opts := formsOptions(sel)
	if v.IsNullish() {
		if i < len(opts) {
			opts[i].Remove()
		}
		return nil
	}
	o := w.nodeOf(v)
	if o == nil || !o.IsHTMLElement("option") {
		return w.toJSError(TypeErr("Failed to set an indexed property on 'HTMLOptionsCollection': parameter 2 is not of type 'HTMLOptionElement'."))
	}
	n := i - len(opts)
	if n > formsMaxOptions {
		w.consoleOut("warn", "Unable to expand the option list: too many options")
		return nil
	}
	if n > 0 {
		frag := sel.OwnerDocument.CreateDocumentFragment()
		for k := 0; k < n; k++ {
			if err := frag.AppendChild(sel.OwnerDocument.CreateElement("option")); err != nil {
				return w.toJSError(err)
			}
		}
		if err := sel.AppendChild(frag); err != nil {
			return w.toJSError(err)
		}
	}
	if n >= 0 {
		return w.toJSError(sel.AppendChild(o))
	}
	old := opts[i]
	if old == o {
		return nil
	}
	return w.toJSError(old.Parent.ReplaceChild(o, old))
}

func (w *Window) formsSetOptionsLength(c *Call, sel *dom.Node, v js.Value) {
	n := int(toUint32(w.toNum(v)))
	opts := formsOptions(sel)
	if n > len(opts) {
		if n > formsMaxOptions {
			w.consoleOut("warn", "Unable to expand the option list: too many options")
			return
		}
		frag := sel.OwnerDocument.CreateDocumentFragment()
		for k := len(opts); k < n; k++ {
			c.Check(frag.AppendChild(sel.OwnerDocument.CreateElement("option")))
		}
		c.Check(sel.AppendChild(frag))
		return
	}
	for _, o := range opts[n:] {
		o.Remove()
	}
}

func (w *Window) formsSelectAdd(c *Call, sel *dom.Node) {
	c.Need(1)
	el := w.nodeOf(c.Arg(0))
	if el == nil || !(el.IsHTMLElement("option") || el.IsHTMLElement("optgroup")) {
		c.TypeError("The provided value is not of type '(HTMLOptionElement or HTMLOptGroupElement)'.")
	}
	var ref *dom.Node
	if b := c.Arg(1); !b.IsNullish() {
		if bn := w.nodeOf(b); bn != nil {
			if bn.Type != dom.ElementNode || !bn.IsHTML() {
				c.TypeError("The provided value is not of type '(HTMLElement or long)'.")
			}
			ref = bn
		} else {
			idx := c.Long(1)
			opts := formsOptions(sel)
			if idx >= 0 && idx < len(opts) {
				ref = opts[idx]
			}
		}
	}
	if el.IsInclusiveAncestorOf(sel) {
		c.DOMError("HierarchyRequestError", "The new child element contains the parent.")
	}
	if ref != nil && (ref == sel || !sel.IsInclusiveAncestorOf(ref)) {
		c.DOMError("NotFoundError", "The node before which the new node is to be inserted is not a child of this node.")
	}
	if ref == el {
		return
	}
	parent := sel
	if ref != nil {
		parent = ref.Parent
	}
	c.Check(parent.InsertBefore(el, ref))
}

func formsOptionsRemove(sel *dom.Node, idx int) {
	opts := formsOptions(sel)
	if idx >= 0 && idx < len(opts) {
		opts[idx].Remove()
	}
}

// formsOutputDefault returns an output element's default value.
func formsOutputDefault(n *dom.Node) string {
	if s, ok := n.UserData(fkOutputDef).(string); ok {
		return s
	}
	return n.TextContent()
}

// formsFindByID finds the element with the given id in n's tree.
func formsFindByID(n *dom.Node, id string) *dom.Node {
	if id == "" {
		return nil
	}
	if n.IsConnected() {
		return n.OwnerDocument.GetElementByID(id)
	}
	var found *dom.Node
	n.Root().Walk(func(x *dom.Node) bool {
		if found == nil && x.Type == dom.ElementNode && x.ID() == id {
			found = x
		}
		return found == nil
	})
	return found
}

func (w *Window) formsShowPicker(c *Call) js.Value {
	n := c.Node()
	if n.IsDisabled() || n.HasAttribute("readonly") {
		c.DOMError("InvalidStateError", "showPicker() cannot be used on immutable controls.")
	}
	if n.IsHTMLElement("input") && n.InputType() == "file" && w.hasTransientActivation() {
		if h, ok := w.host.(FileChooserHost); ok {
			h.ShowFileChooser(n) // consumes the activation
			return js.Undefined
		}
	}
	c.DOMError("NotAllowedError", "showPicker() requires a user gesture.")
	return js.Undefined
}

// ---------------------------------------------------------------------------
// Class installation

func (w *Window) installFormsControls() {
	w.installFormsInput()
	w.installFormsTextArea()
	w.installFormsSelect()
	w.installFormsMisc()
}

func (w *Window) installFormsInput() {
	in := w.classes["HTMLInputElement"]
	if in == nil {
		return
	}
	w.formsFormMixin(in)
	w.formsLabelsMixin(in)
	w.formsValidationMixin(in)
	w.formsSelectionMixin(in)
	in.Prop("value", func(c *Call) js.Value { return Str(w.formsInputValue(c.Node())) },
		func(c *Call, v js.Value) {
			s := ""
			if !v.IsNull() {
				s = w.toStr(v)
			}
			w.formsSetControlValue(c, c.Node(), s)
		})
	in.Prop("checked", func(c *Call) js.Value { return Bool(c.Node().Checked()) },
		func(c *Call, v js.Value) { c.Node().SetChecked(c.RT.ToBoolean(v)) })
	in.Prop("indeterminate", func(c *Call) js.Value { return Bool(c.Node().Indeterminate()) },
		func(c *Call, v js.Value) { c.Node().SetIndeterminate(c.RT.ToBoolean(v)) })
	in.Prop("valueAsNumber", func(c *Call) js.Value {
		n := c.Node()
		t := n.InputType()
		if !formsNumericType(t) {
			return Num(math.NaN())
		}
		f, ok := formsParseValue(t, w.formsInputValue(n))
		if !ok {
			return Num(math.NaN())
		}
		return Num(f)
	}, func(c *Call, v js.Value) {
		n := c.Node()
		t := n.InputType()
		f := w.toNum(v)
		if math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'valueAsNumber' property on 'HTMLInputElement': The value provided is infinite.")
		}
		if !formsNumericType(t) {
			c.DOMError("InvalidStateError", "This input element does not support Number values.")
		}
		if math.IsNaN(f) {
			w.formsSetControlValue(c, n, "")
			return
		}
		w.formsSetControlValue(c, n, formsSerialize(t, f))
	})
	dateType := func(t string) bool { return t == "date" || t == "month" || t == "week" || t == "time" }
	in.Prop("valueAsDate", func(c *Call) js.Value {
		n := c.Node()
		t := n.InputType()
		if !dateType(t) {
			return js.Null
		}
		f, ok := formsParseValue(t, w.formsInputValue(n))
		if !ok {
			return js.Null
		}
		if t == "month" {
			m := int64(f)
			f = float64(time.Date(int(1970+floorDiv(m, 12)), time.Month(m-floorDiv(m, 12)*12+1), 1, 0, 0, 0, 0, time.UTC).UnixMilli())
		}
		return w.rt.NewDate(time.UnixMilli(int64(f)).UTC()).Value()
	}, func(c *Call, v js.Value) {
		n := c.Node()
		t := n.InputType()
		if !dateType(t) {
			c.DOMError("InvalidStateError", "This input element does not support Date values.")
		}
		if v.IsNull() {
			w.formsSetControlValue(c, n, "")
			return
		}
		r, err := w.formsHelper("dateMs", v)
		c.Check(err)
		if r.IsNull() || !r.IsNumber() {
			c.TypeError("Failed to set the 'valueAsDate' property on 'HTMLInputElement': The provided value is not a Date.")
		}
		f := r.Float()
		if math.IsNaN(f) {
			w.formsSetControlValue(c, n, "")
			return
		}
		if t == "month" {
			tm := time.UnixMilli(int64(math.Floor(f))).UTC()
			f = float64((tm.Year()-1970)*12 + int(tm.Month()) - 1)
		}
		w.formsSetControlValue(c, n, formsSerialize(t, f))
	})
	in.Method("stepUp", 0, func(c *Call) js.Value { w.formsStepBy(c, c.Node(), float64(c.LongOr(0, 1))); return js.Undefined })
	in.Method("stepDown", 0, func(c *Call) js.Value { w.formsStepBy(c, c.Node(), -float64(c.LongOr(0, 1))); return js.Undefined })
	in.Prop("files", func(c *Call) js.Value {
		n := c.Node()
		if n.InputType() != "file" {
			return js.Null
		}
		return w.inputFileList(n)
	}, func(c *Call, v js.Value) {
		n := c.Node()
		if n.InputType() != "file" || v.IsNullish() {
			return
		}
		if o := v.Object(); o != nil {
			if fl, ok := o.Host().(*formsFileList); ok {
				w.setInputFileList(n, o, fl)
			}
		}
	})
	in.Getter("list", func(c *Call) js.Value {
		n := c.Node()
		d := formsFindByID(n, n.GetAttr("list"))
		if d == nil || !d.IsHTMLElement("datalist") {
			return js.Null
		}
		return w.Wrap(d)
	})
	in.Method("showPicker", 0, w.formsShowPicker)
}

func (w *Window) installFormsTextArea() {
	ta := w.classes["HTMLTextAreaElement"]
	if ta == nil {
		return
	}
	w.formsFormMixin(ta)
	w.formsLabelsMixin(ta)
	w.formsValidationMixin(ta)
	w.formsSelectionMixin(ta)
	ta.Getter("type", func(c *Call) js.Value { return Str("textarea") })
	ta.Prop("value", func(c *Call) js.Value { return Str(c.Node().Value()) }, func(c *Call, v js.Value) {
		s := ""
		if !v.IsNull() {
			s = w.toStr(v)
		}
		w.formsSetControlValue(c, c.Node(), s)
	})
	ta.Prop("defaultValue", func(c *Call) js.Value { return Str(c.Node().ChildTextContent()) },
		func(c *Call, v js.Value) { c.Node().SetTextContent(w.toStr(v)) })
	ta.Getter("textLength", func(c *Call) js.Value { return Int(formsU16Len(c.Node().Value())) })
}

func (w *Window) installFormsSelect() {
	oc := w.DefineClass("HTMLOptionsCollection", "HTMLCollection", nil, 0)
	selOf := func(c *Call) *dom.Node {
		l := HostAs[*nodeList](c)
		if l.live == nil || l.live.Root == nil {
			c.TypeError("Illegal invocation")
		}
		return l.live.Root
	}
	oc.Prop("length", func(c *Call) js.Value { return Int(len(formsOptions(selOf(c)))) },
		func(c *Call, v js.Value) { w.formsSetOptionsLength(c, selOf(c), v) })
	oc.Prop("selectedIndex", func(c *Call) js.Value { return Int(selOf(c).SelectedIndex()) },
		func(c *Call, v js.Value) { selOf(c).SetSelectedIndex(int(toInt32(w.toNum(v)))) })
	oc.Method("add", 1, func(c *Call) js.Value { w.formsSelectAdd(c, selOf(c)); return js.Undefined })
	oc.Method("remove", 1, func(c *Call) js.Value {
		c.Need(1)
		formsOptionsRemove(selOf(c), c.Long(0))
		return js.Undefined
	})

	s := w.classes["HTMLSelectElement"]
	if s != nil {
		w.formsFormMixin(s)
		w.formsLabelsMixin(s)
		w.formsValidationMixin(s)
		s.Getter("type", func(c *Call) js.Value {
			if c.Node().IsMultipleSelect() {
				return Str("select-multiple")
			}
			return Str("select-one")
		})
		s.Getter("options", func(c *Call) js.Value { return w.formsOptionsCollection(c.Node()) })
		s.Prop("length", func(c *Call) js.Value { return Int(len(formsOptions(c.Node()))) },
			func(c *Call, v js.Value) { w.formsSetOptionsLength(c, c.Node(), v) })
		s.Prop("selectedIndex", func(c *Call) js.Value { return Int(c.Node().SelectedIndex()) },
			func(c *Call, v js.Value) { c.Node().SetSelectedIndex(int(toInt32(w.toNum(v)))) })
		s.Getter("selectedOptions", func(c *Call) js.Value {
			n := c.Node()
			isOpt := formsIsOptionOf(n)
			return w.formsLive(n, "selectedOptions", "HTMLCollection", func() *dom.Node { return n },
				func(x *dom.Node) bool { return isOpt(x) && x.Selected() }, nil)
		})
		s.Prop("value", func(c *Call) js.Value { return Str(c.Node().Value()) },
			func(c *Call, v js.Value) {
				str := ""
				if !v.IsNull() {
					str = w.toStr(v)
				}
				c.Check(c.Node().SetValue(str))
			})
		s.Method("item", 1, func(c *Call) js.Value {
			o := formsOptions(c.Node())
			i := int(c.ULong(0))
			if i < len(o) {
				return w.Wrap(o[i])
			}
			return js.Null
		})
		s.Method("namedItem", 1, func(c *Call) js.Value {
			name := c.Str(0)
			if name == "" {
				return js.Null
			}
			for _, o := range formsOptions(c.Node()) {
				if o.ID() == name || o.GetAttr("name") == name {
					return w.Wrap(o)
				}
			}
			return js.Null
		})
		s.Method("add", 1, func(c *Call) js.Value { w.formsSelectAdd(c, c.Node()); return js.Undefined })
		s.Method("remove", 0, func(c *Call) js.Value {
			n := c.Node()
			if len(c.Args) == 0 {
				n.Remove()
				return js.Undefined
			}
			formsOptionsRemove(n, c.Long(0))
			return js.Undefined
		})
		s.Method("showPicker", 0, w.formsShowPicker)
	}

	o := w.classes["HTMLOptionElement"]
	if o != nil {
		o.Getter("form", func(c *Call) js.Value {
			if sel := c.Node().OwnerSelect(); sel != nil {
				return w.Wrap(sel.FormOwner())
			}
			return js.Null
		})
		o.Prop("text", func(c *Call) js.Value { return Str(c.Node().OptionText()) },
			func(c *Call, v js.Value) { c.Node().SetTextContent(w.toStr(v)) })
		o.Prop("value", func(c *Call) js.Value { return Str(c.Node().Value()) },
			func(c *Call, v js.Value) { c.Node().SetAttribute("value", w.toStr(v)) })
		o.Prop("label", func(c *Call) js.Value {
			n := c.Node()
			if v, ok := n.GetAttribute("label"); ok {
				return Str(v)
			}
			return Str(n.OptionText())
		}, func(c *Call, v js.Value) { c.Node().SetAttribute("label", w.toStr(v)) })
		o.Prop("selected", func(c *Call) js.Value { return Bool(c.Node().Selected()) },
			func(c *Call, v js.Value) { c.Node().SetSelected(c.RT.ToBoolean(v)) })
		o.Getter("index", func(c *Call) js.Value {
			n := c.Node()
			sel := n.OwnerSelect()
			if sel == nil {
				return Int(0)
			}
			for i, x := range formsOptions(sel) {
				if x == n {
					return Int(i)
				}
			}
			return Int(0)
		})
		w.formsNamedConstructor("Option", o, 0, func(c *Call) js.Value {
			d := w.doc
			if d == nil {
				c.TypeError("Illegal constructor")
			}
			n := d.CreateElement("option")
			if text := c.StrOr(0, ""); text != "" {
				c.Check(n.AppendChild(d.CreateTextNode(text)))
			}
			if c.Has(1) {
				n.SetAttribute("value", c.Str(1))
			}
			if c.Bool(2) {
				n.SetAttribute("selected", "")
			}
			if c.Bool(3) {
				n.SetSelected(true)
			}
			return w.Wrap(n)
		})
	}
	if dl := w.classes["HTMLDataListElement"]; dl != nil {
		dl.Getter("options", func(c *Call) js.Value {
			n := c.Node()
			return w.formsLive(n, "options", "HTMLCollection", func() *dom.Node { return n },
				func(x *dom.Node) bool { return x.IsHTMLElement("option") }, nil)
		})
	}
}

func (w *Window) installFormsMisc() {
	if b := w.classes["HTMLButtonElement"]; b != nil {
		w.formsFormMixin(b)
		w.formsLabelsMixin(b)
		w.formsValidationMixin(b)
	}
	if l := w.classes["HTMLLabelElement"]; l != nil {
		l.Getter("control", func(c *Call) js.Value { return w.Wrap(labeledControl(c.Node())) })
		l.Getter("form", func(c *Call) js.Value {
			if ctl := labeledControl(c.Node()); ctl != nil {
				return w.Wrap(ctl.FormOwner())
			}
			return js.Null
		})
	}
	if fs := w.classes["HTMLFieldSetElement"]; fs != nil {
		w.formsFormMixin(fs)
		w.formsValidationMixin(fs)
		fs.Getter("type", func(c *Call) js.Value { return Str("fieldset") })
		fs.Getter("elements", func(c *Call) js.Value {
			n := c.Node()
			return w.formsLive(n, "elements", "HTMLCollection", func() *dom.Node { return n }, formsIsListed, nil)
		})
	}
	if lg := w.classes["HTMLLegendElement"]; lg != nil {
		lg.Getter("form", func(c *Call) js.Value {
			p := c.Node().Parent
			if p != nil && p.IsHTMLElement("fieldset") {
				return w.Wrap(p.FormOwner())
			}
			return js.Null
		})
	}
	if out := w.classes["HTMLOutputElement"]; out != nil {
		w.formsFormMixin(out)
		w.formsLabelsMixin(out)
		w.formsValidationMixin(out)
		out.Getter("type", func(c *Call) js.Value { return Str("output") })
		out.Prop("value", func(c *Call) js.Value { return Str(c.Node().TextContent()) }, func(c *Call, v js.Value) {
			n := c.Node()
			if _, ok := n.UserData(fkOutputDef).(string); !ok {
				n.SetUserData(fkOutputDef, n.TextContent())
			}
			n.SetTextContent(w.toStr(v))
		})
		out.Prop("defaultValue", func(c *Call) js.Value { return Str(formsOutputDefault(c.Node())) }, func(c *Call, v js.Value) {
			n := c.Node()
			s := w.toStr(v)
			if _, ok := n.UserData(fkOutputDef).(string); ok {
				n.SetUserData(fkOutputDef, s)
				return
			}
			n.SetTextContent(s)
		})
	}
	if p := w.classes["HTMLProgressElement"]; p != nil {
		w.formsLabelsMixin(p)
		maxOf := func(n *dom.Node) float64 {
			if f, ok := parseHTMLFloat(n.GetAttr("max")); ok && n.HasAttribute("max") && f > 0 {
				return f
			}
			return 1
		}
		valOf := func(n *dom.Node) (float64, bool) {
			v, ok := n.GetAttribute("value")
			if !ok {
				return 0, false
			}
			f, ok := parseHTMLFloat(v)
			if !ok {
				return 0, false
			}
			if f < 0 {
				f = 0
			}
			if m := maxOf(n); f > m {
				f = m
			}
			return f, true
		}
		finite := func(c *Call, v js.Value) float64 {
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("The provided double value is non-finite.")
			}
			return f
		}
		p.Prop("value", func(c *Call) js.Value { f, _ := valOf(c.Node()); return Num(f) },
			func(c *Call, v js.Value) { c.Node().SetAttribute("value", formsNum(finite(c, v))) })
		p.Prop("max", func(c *Call) js.Value { return Num(maxOf(c.Node())) }, func(c *Call, v js.Value) {
			if f := finite(c, v); f > 0 {
				c.Node().SetAttribute("max", formsNum(f))
			}
		})
		p.Getter("position", func(c *Call) js.Value {
			n := c.Node()
			f, ok := valOf(n)
			if !ok {
				return Int(-1)
			}
			return Num(f / maxOf(n))
		})
	}
	if m := w.classes["HTMLMeterElement"]; m != nil {
		w.formsLabelsMixin(m)
	}
	if ob := w.classes["HTMLObjectElement"]; ob != nil {
		w.formsFormMixin(ob)
		w.formsValidationMixin(ob)
		ob.Getter("contentDocument", func(c *Call) js.Value { return js.Null })
		ob.Getter("contentWindow", func(c *Call) js.Value { return js.Null })
		ob.Method("getSVGDocument", 0, func(c *Call) js.Value { return js.Null })
	}
}
