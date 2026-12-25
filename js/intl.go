package js

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Intl time zones must work without a system zoneinfo

	"golang.org/x/text/language"
)

// ECMA-402 (Intl) — locale negotiation, options helpers, the Intl object,
// Intl.Locale, getCanonicalLocales and supportedValuesOf. The services live
// in intl_number.go, intl_date.go and intl_misc.go; locale data in
// intl_data.go.

// DefaultLocale is the locale used when none is requested.
const DefaultLocale = "en-US"

// SetDefaultLocale sets the Runtime's default locale (navigator.language).
// An invalid tag is ignored.
func (rt *Runtime) SetDefaultLocale(tag string) {
	if t, err := language.Parse(tag); err == nil {
		rt.defaultLocale = t.String()
	}
}

func (rt *Runtime) defLocale() string {
	if rt.defaultLocale == "" {
		return DefaultLocale
	}
	return rt.defaultLocale
}

// ---- locale lists ----

const maxLocaleList = 1000

// isStructurallyValidTag checks that s is a Unicode BCP 47 locale
// identifier (UTS 35), the syntax ECMA-402 requires: a language subtag
// (2-3 or 5-8 letters), an optional script (4 letters) and region (2
// letters or 3 digits), distinct variants (5-8 alphanumerics, or 4
// starting with a digit), extensions (a singleton other than x followed
// by subtags of 2-8 alphanumerics, each singleton once) and a private use
// part (x followed by subtags of 1-8 alphanumerics) to the end.
func isStructurallyValidTag(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	parts := strings.Split(strings.ToLower(s), "-")
	for _, p := range parts {
		if p == "" || len(p) > 8 || !isAlnum(p) {
			return false
		}
	}
	i := 0
	if l := parts[0]; !isAlpha(l) || len(l) < 2 || len(l) == 4 {
		return false
	}
	i++
	if i < len(parts) && len(parts[i]) == 4 && isAlpha(parts[i]) {
		i++
	}
	if i < len(parts) && (len(parts[i]) == 2 && isAlpha(parts[i]) || len(parts[i]) == 3 && isDigits(parts[i])) {
		i++
	}
	seen := map[string]bool{}
	for i < len(parts) {
		p := parts[i]
		if len(p) >= 5 || len(p) == 4 && p[0] >= '0' && p[0] <= '9' {
			if seen[p] {
				return false
			}
			seen[p] = true
			i++
			continue
		}
		break
	}
	singles := map[string]bool{}
	for i < len(parts) {
		p := parts[i]
		if len(p) != 1 {
			return false
		}
		i++
		if p == "x" {
			if i == len(parts) {
				return false
			}
			return true // 1-8 alphanumerics each, checked above
		}
		if singles[p] {
			return false
		}
		singles[p] = true
		n := 0
		for i < len(parts) && len(parts[i]) >= 2 {
			i++
			n++
		}
		if n == 0 {
			return false
		}
	}
	return true
}

func isAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// canonicalizeTag returns the canonical form of a language tag, or "".
// Unknown but well-formed subtags are kept (case-normalized).
func canonicalizeTag(s string) string {
	if !isStructurallyValidTag(s) {
		return ""
	}
	parts := strings.Split(strings.ToLower(s), "-")
	lang := parts[0]
	if a, ok := langAliases[lang]; ok {
		lang = a
	}
	i := 1
	script, region := "", ""
	if i < len(parts) && len(parts[i]) == 4 && isAlpha(parts[i]) {
		script = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		i++
	}
	if i < len(parts) && (len(parts[i]) == 2 && isAlpha(parts[i]) || len(parts[i]) == 3 && isDigits(parts[i])) {
		region = strings.ToUpper(parts[i])
		if a, ok := regionAliases[region]; ok {
			region = a
		}
		i++
	}
	var variants []string
	for i < len(parts) && len(parts[i]) > 1 {
		variants = append(variants, parts[i])
		i++
	}
	sort.Strings(variants)
	type ext struct {
		single string
		subs   []string
	}
	var exts []ext
	private := ""
	for i < len(parts) {
		single := parts[i]
		i++
		if single == "x" {
			private = "x-" + strings.Join(parts[i:], "-")
			break
		}
		e := ext{single: single}
		for i < len(parts) && len(parts[i]) > 1 {
			e.subs = append(e.subs, parts[i])
			i++
		}
		if len(e.subs) == 0 {
			return ""
		}
		if single == "u" {
			e.subs = canonicalUnicodeExt(e.subs)
		}
		exts = append(exts, e)
	}
	sort.Slice(exts, func(a, b int) bool { return exts[a].single < exts[b].single })
	out := lang
	if script != "" {
		out += "-" + script
	}
	if region != "" {
		out += "-" + region
	}
	for _, v := range variants {
		out += "-" + v
	}
	for _, e := range exts {
		out += "-" + e.single
		if len(e.subs) > 0 {
			out += "-" + strings.Join(e.subs, "-")
		}
	}
	if private != "" {
		out += "-" + private
	}
	return out
}

// canonicalUnicodeExt sorts -u- keywords by key and drops "true" values.
func canonicalUnicodeExt(subs []string) []string {
	var attrs []string
	type kw struct {
		key  string
		vals []string
	}
	var kws []kw
	seen := map[string]bool{}
	i := 0
	for i < len(subs) && len(subs[i]) != 2 {
		attrs = append(attrs, subs[i])
		i++
	}
	for i < len(subs) {
		k := kw{key: subs[i]}
		i++
		for i < len(subs) && len(subs[i]) != 2 {
			k.vals = append(k.vals, subs[i])
			i++
		}
		if len(k.vals) == 1 && k.vals[0] == "true" {
			k.vals = nil
		}
		if seen[k.key] {
			continue
		}
		seen[k.key] = true
		kws = append(kws, k)
	}
	sort.SliceStable(kws, func(a, b int) bool { return kws[a].key < kws[b].key })
	out := attrs
	for _, k := range kws {
		out = append(out, k.key)
		out = append(out, k.vals...)
	}
	return out
}

var langAliases = map[string]string{
	"iw": "he", "in": "id", "ji": "yi", "jw": "jv", "mo": "ro", "cmn": "zh", "aar": "aa", "deu": "de", "eng": "en",
	"fra": "fr", "spa": "es", "ita": "it", "jpn": "ja", "kor": "ko", "rus": "ru", "ara": "ar", "por": "pt", "nld": "nl",
	"zho": "zh", "tagalog": "tl", "swh": "sw", "arb": "ar",
}

var regionAliases = map[string]string{"DD": "DE", "FX": "FR", "TP": "TL", "YD": "YE", "ZR": "CD", "BU": "MM", "UK": "GB"}

// canonicalizeLocaleList implements CanonicalizeLocaleList.
func (rt *Runtime) canonicalizeLocaleList(v Value) ([]string, error) {
	if v.kind == KindUndefined {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(e Value) error {
		var s string
		switch {
		case e.kind == KindString:
			s = e.str().GoString()
		case e.kind == KindObject:
			if li, ok := e.obj().internal.(*intlLocaleObj); ok {
				s = li.tag
			} else {
				str, err := rt.toString(e)
				if err != nil {
					return err
				}
				s = str.GoString()
			}
		default:
			return rt.typeError("Language ID should be string or object.")
		}
		c := canonicalizeTag(s)
		if c == "" {
			return rt.newError(RangeError, "Invalid language tag: %s", s)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
		return nil
	}
	if v.kind == KindString || v.kind == KindObject && isIntlLocale(v.obj()) {
		return out, add(v)
	}
	o, err := rt.ToObject(v)
	if err != nil {
		return nil, err
	}
	n, err := rt.lengthOf(o)
	if err != nil {
		return nil, err
	}
	for i := int64(0); i < n; i++ {
		if i >= maxLocaleList {
			return nil, rt.rangeError("Too many locales")
		}
		k := idxKey64(i)
		has, err := o.hasProperty(rt, k)
		if err != nil {
			return nil, err
		}
		if !has {
			continue
		}
		e, err := o.get(rt, k, o.Value())
		if err != nil {
			return nil, err
		}
		if err := add(e); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkLocales validates a locales argument (toLocaleUpperCase etc.).
func (rt *Runtime) checkLocales(v Value) error {
	_, err := rt.canonicalizeLocaleList(v)
	return err
}

// ---- locale resolution ----

type resolvedLocale struct {
	locale string // resolved tag including the supported extension keywords
	base   string // without extensions
	key    string // locale data key (see localeKey)
	data   *intlLocale
	ext    map[string]string // supported -u- keywords in effect
}

func splitUnicodeExt(tag string) (base string, kw map[string]string, attrs bool) {
	parts := strings.Split(tag, "-")
	kw = map[string]string{}
	for i := 0; i < len(parts); i++ {
		if len(parts[i]) == 1 {
			if parts[i] != "u" {
				// other extensions / private use: dropped from the base
				if base == "" {
					base = strings.Join(parts[:i], "-")
				}
				continue
			}
			if base == "" {
				base = strings.Join(parts[:i], "-")
			}
			j := i + 1
			key := ""
			for ; j < len(parts) && len(parts[j]) > 1; j++ {
				p := parts[j]
				if len(p) == 2 {
					key = p
					if _, ok := kw[key]; !ok {
						kw[key] = ""
					}
				} else if key != "" {
					if kw[key] == "" {
						kw[key] = p
					} else {
						kw[key] += "-" + p
					}
				} else {
					attrs = true
				}
			}
			i = j - 1
		}
	}
	if base == "" {
		base = tag
	}
	return
}

// localeKey maps a base tag to the key of its locale data: a language of
// intlLocales or a regional variant ("en-GB", "es-419"). ok is false when
// there is no data for the language.
func localeKey(base string) (string, bool) {
	t, err := language.Parse(base)
	if err != nil {
		return "en", false
	}
	b, _ := t.Base()
	lang := b.String()
	if _, ok := intlLocales[lang]; !ok {
		return "en", false
	}
	r, conf := t.Region()
	key := lang
	if conf == language.Exact || conf == language.High {
		key = lang + "-" + r.String()
	}
	if lang == "zh" {
		if s, conf := t.Script(); conf == language.Exact && s.String() == "Hant" {
			key = "zh-TW"
		} else if key == "zh-HK" || key == "zh-MO" {
			key = "zh-TW"
		}
	}
	if intlRegional[key] != nil || intlRegional2[key] != nil {
		return key, true
	}
	if lang == "es" && conf == language.Exact {
		// Latin American Spanish uses es-419 conventions
		switch r.String() {
		case "ES", "GQ", "EA", "IC":
		default:
			return "es-419", true
		}
	}
	return lang, true
}

var localeDataCache sync.Map // data key -> *intlLocale

// ldata returns the (cached) locale data for a key from localeKey.
// Services store the key rather than a pointer so the memory walker does
// not charge the shared tables to every runtime.
func ldata(key string) *intlLocale {
	if v, ok := localeDataCache.Load(key); ok {
		return v.(*intlLocale)
	}
	lang, _, _ := strings.Cut(key, "-")
	d := intlLocales[lang]
	if d == nil {
		d = intlLocales["en"]
	}
	v := *d
	if f := intlRegional[key]; f != nil {
		v = f(v)
	} else if f := intlRegional2[key]; f != nil {
		v = f(v)
	}
	v.key = key
	d = &v
	localeDataCache.Store(key, d)
	return d
}

// localeData returns the data for a base tag.
func localeData(base string) (*intlLocale, string, bool) {
	key, ok := localeKey(base)
	return ldata(key), key, ok
}

// resolveLocale implements ResolveLocale (best fit = lookup on language).
// keys are the relevant extension keys; opts maps keys to option values
// that override the extension (nil entries: not given).
func (rt *Runtime) resolveLocale(requested []string, keys []string, opts map[string]string, valid func(key, val string, d *intlLocale) bool) resolvedLocale {
	var base, dkey string
	var kw map[string]string
	var d *intlLocale
	for _, r := range requested {
		b, k, _ := splitUnicodeExt(r)
		dd, key, ok := localeData(b)
		if ok {
			base, kw, d, dkey = b, k, dd, key
			break
		}
	}
	if d == nil {
		b, k, _ := splitUnicodeExt(rt.defLocale())
		dd, key, _ := localeData(b)
		base, kw, d, dkey = b, k, dd, key
	}
	res := resolvedLocale{base: base, key: dkey, data: d, ext: map[string]string{}}
	var supported []string
	for _, key := range keys {
		val, inTag := kw[key]
		if inTag && val == "" {
			val = "true"
		}
		if inTag && valid != nil && !valid(key, val, d) {
			inTag = false
			val = ""
		}
		if ov, ok := opts[key]; ok && ov != "" {
			if valid == nil || valid(key, ov, d) {
				if ov != val {
					inTag = false
				}
				val = ov
			}
		}
		if val != "" {
			res.ext[key] = val
			if inTag {
				if val == "true" {
					supported = append(supported, key)
				} else {
					supported = append(supported, key+"-"+val)
				}
			}
		}
	}
	res.locale = base
	if len(supported) > 0 {
		res.locale = insertUnicodeExt(base, supported)
	}
	return res
}

func insertUnicodeExt(base string, kws []string) string {
	// private use stays last
	if i := strings.Index(base, "-x-"); i >= 0 {
		return base[:i] + "-u-" + strings.Join(kws, "-") + base[i:]
	}
	return base + "-u-" + strings.Join(kws, "-")
}

// supportedLocalesOf implements SupportedLocales.
func (rt *Runtime) supportedLocalesOf(locales, options Value) (Value, error) {
	req, err := rt.canonicalizeLocaleList(locales)
	if err != nil {
		return Undefined, err
	}
	if options.kind != KindUndefined {
		o, err := rt.ToObject(options)
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
	}
	var out []Value
	for _, r := range req {
		b, _, _ := splitUnicodeExt(r)
		if _, _, ok := localeData(b); ok {
			out = append(out, String(r))
		}
	}
	return rt.NewArray(out...).Value(), nil
}

// ---- options ----

// coerceOptions implements CoerceOptionsToObject.
func (rt *Runtime) coerceOptions(v Value) (*Object, error) {
	if v.kind == KindUndefined {
		return rt.newObjectProto(nil), nil
	}
	return rt.ToObject(v)
}

// getOptionsObject implements GetOptionsObject.
func (rt *Runtime) getOptionsObject(v Value) (*Object, error) {
	if v.kind == KindUndefined {
		return rt.newObjectProto(nil), nil
	}
	if v.kind == KindObject {
		return v.obj(), nil
	}
	return nil, rt.typeError("Options must be an object")
}

// getStringOption implements GetOption for strings ("" = undefined).
func (rt *Runtime) getStringOption(o *Object, name string, values []string, def string) (string, error) {
	v, err := o.get(rt, wkey(name), o.Value())
	if err != nil {
		return "", err
	}
	if v.kind == KindUndefined {
		return def, nil
	}
	s, err := rt.toString(v)
	if err != nil {
		return "", err
	}
	str := s.GoString()
	if values != nil {
		ok := false
		for _, a := range values {
			if a == str {
				ok = true
				break
			}
		}
		if !ok {
			return "", rt.rangeError("Value %s out of range for Intl options property %s", str, name)
		}
	}
	return str, nil
}

// getBoolOption returns -1 (undefined), 0 or 1.
func (rt *Runtime) getBoolOption(o *Object, name string) (int, error) {
	v, err := o.get(rt, wkey(name), o.Value())
	if err != nil {
		return 0, err
	}
	if v.kind == KindUndefined {
		return -1, nil
	}
	if toBoolean(v) {
		return 1, nil
	}
	return 0, nil
}

// defaultNumberOption implements DefaultNumberOption (-1 = undefined).
func (rt *Runtime) defaultNumberOption(v Value, min, max, def int, name string) (int, error) {
	if v.kind == KindUndefined {
		return def, nil
	}
	f, err := rt.ToNumber(v)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(f) || f < float64(min) || f > float64(max) {
		return 0, rt.rangeError("%s value is out of range.", name)
	}
	return int(math.Floor(f)), nil
}

func (rt *Runtime) getNumberOption(o *Object, name string, min, max, def int) (int, error) {
	v, err := o.get(rt, wkey(name), o.Value())
	if err != nil {
		return 0, err
	}
	return rt.defaultNumberOption(v, min, max, def, name)
}

// isWellFormedTypeSequence checks the (3*8alphanum) ("-" (3*8alphanum))*
// syntax of calendar / collation / numbering system identifiers without allocating.
func isWellFormedTypeSequence(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	seg := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' {
			if seg < 3 || seg > 8 {
				return false
			}
			seg = 0
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
		seg++
		if seg > 8 {
			return false
		}
	}
	return seg >= 3 && seg <= 8
}

// newIntlObject creates an Intl service instance from a constructor call.
func (rt *Runtime) newIntlObject(nt *Object, def *Object, internal any) (*Object, error) {
	proto, err := rt.getPrototypeFromCtor(nt, def)
	if err != nil {
		return nil, err
	}
	o := rt.newObjectProto(proto)
	o.internal = internal
	return o, nil
}

// createDataProps builds an ordinary object from ordered key/value pairs
// (resolvedOptions, parts).
func (rt *Runtime) createDataProps(kv ...any) *Object {
	o := rt.NewObject()
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		var v Value
		switch x := kv[i+1].(type) {
		case nil:
			continue
		case string:
			v = String(x)
		case int:
			v = Int(x)
		case bool:
			v = Bool(x)
		case Value:
			v = x
		}
		o.setOwn(wkey(k), v, pDefault)
	}
	return o
}

// ---- time zones ----

// defaultTimeZone returns the IANA name of the Runtime's time zone.
func (rt *Runtime) defaultTimeZone() string {
	if rt.location == nil {
		return "UTC"
	}
	name := rt.location.String()
	if name == "Local" {
		name = systemTimeZoneName()
	}
	if c, ok := canonicalTimeZone(name); ok {
		return c
	}
	return "UTC"
}

// systemTimeZoneName is the host's IANA zone name, computed once: runtimes
// on different goroutines (pages, workers) ask concurrently, and a racy
// string cache could tear (race sweep 2026-12-24).
var systemTimeZoneName = sync.OnceValue(func() string {
	name := "UTC"
	if tz := os.Getenv("TZ"); tz != "" {
		name = strings.TrimPrefix(tz, ":")
	} else if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			name = p[i+len("zoneinfo/"):]
		}
	}
	return name
})

var tzAliases = map[string]string{
	"etc/utc": "UTC", "etc/gmt": "UTC", "gmt": "UTC", "utc": "UTC", "etc/universal": "UTC", "universal": "UTC",
	"etc/zulu": "UTC", "zulu": "UTC", "etc/uct": "UTC", "uct": "UTC", "etc/greenwich": "UTC", "greenwich": "UTC",
	"etc/gmt0": "UTC", "gmt0": "UTC", "etc/gmt+0": "UTC", "etc/gmt-0": "UTC", "gmt+0": "UTC", "gmt-0": "UTC",
}

// canonicalTimeZone validates and canonicalizes a time zone identifier:
// an IANA name (case-insensitive) or a UTC offset (+hh:mm).
func canonicalTimeZone(name string) (string, bool) {
	if name == "" || len(name) > 64 {
		return "", false
	}
	if c, ok := tzAliases[strings.ToLower(name)]; ok {
		return c, true
	}
	if off, ok := parseTZOffset(name); ok {
		return formatTZOffset(off), true
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '_' || c == '-' || c == '+') {
			return "", false
		}
	}
	if strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return "", false
	}
	if c, ok := tzCanonCase[strings.ToLower(name)]; ok {
		name = c
	}
	if _, err := time.LoadLocation(name); err != nil {
		// try the case-normalized form (america/new_york)
		n := normalizeTZCase(name)
		if _, err := time.LoadLocation(n); err != nil {
			return "", false
		}
		name = n
	}
	return name, true
}

var tzCanonCase = func() map[string]string {
	m := map[string]string{}
	for _, z := range intlTimeZones {
		m[strings.ToLower(z)] = z
	}
	return m
}()

func normalizeTZCase(n string) string {
	b := []byte(strings.ToLower(n))
	up := true
	for i, c := range b {
		if up && c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
		up = c == '/' || c == '_' || c == '-'
	}
	return string(b)
}

func parseTZOffset(s string) (int, bool) {
	if len(s) < 3 || (s[0] != '+' && s[0] != '-') {
		return 0, false
	}
	sign := 1
	if s[0] == '-' {
		sign = -1
	}
	r := s[1:]
	var h, m int
	digits := func(t string) (int, bool) {
		if len(t) != 2 || t[0] < '0' || t[0] > '9' || t[1] < '0' || t[1] > '9' {
			return 0, false
		}
		return int(t[0]-'0')*10 + int(t[1]-'0'), true
	}
	var ok bool
	switch len(r) {
	case 2:
		h, ok = digits(r)
	case 4:
		if h, ok = digits(r[:2]); ok {
			m, ok = digits(r[2:])
		}
	case 5:
		if r[2] != ':' {
			return 0, false
		}
		if h, ok = digits(r[:2]); ok {
			m, ok = digits(r[3:])
		}
	default:
		return 0, false
	}
	if !ok || h > 23 || m > 59 {
		return 0, false
	}
	return sign * (h*60 + m), true
}

func formatTZOffset(min int) string {
	sign := "+"
	if min < 0 {
		sign = "-"
		min = -min
	}
	return sign + pad2(min/60) + ":" + pad2(min%60)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

func loadTZ(name string) *time.Location {
	if off, ok := parseTZOffset(name); ok {
		return time.FixedZone(name, off*60)
	}
	if name == "UTC" {
		return time.UTC
	}
	if l, err := time.LoadLocation(name); err == nil {
		return l
	}
	return time.UTC
}

// ---- the Intl object ----

func (rt *Runtime) initIntl() {
	intl := rt.NewObject()
	intl.setOwn(SymKey(SymToStringTag), wstr("Intl"), pConfigurable)
	rt.setGlobal("Intl", intl.Value())
	rt.intlObj = intl

	rt.defineMethod(intl, "getCanonicalLocales", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		l, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		vals := make([]Value, len(l))
		for i, s := range l {
			vals[i] = String(s)
		}
		return rt.NewArray(vals...).Value(), nil
	})
	rt.defineMethod(intl, "supportedValuesOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		ks, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		var list []string
		switch ks.GoString() {
		case "calendar":
			list = []string{"gregory", "iso8601"}
		case "collation":
			list = []string{"emoji", "eor"}
		case "currency":
			for c := range intlCurrencySymbols {
				list = append(list, c)
			}
		case "numberingSystem":
			for n := range intlNumberingSystems {
				list = append(list, n)
			}
		case "timeZone":
			list = append(list, intlTimeZones...)
		case "unit":
			for u := range intlUnits {
				list = append(list, u)
			}
		default:
			return Undefined, rt.rangeError("Invalid key : %s", ks.GoString())
		}
		sort.Strings(list)
		vals := make([]Value, len(list))
		for i, s := range list {
			vals[i] = String(s)
		}
		return rt.NewArray(vals...).Value(), nil
	})
	rt.initIntlLocale(intl)
	rt.initIntlNumberFormat(intl)
	rt.initIntlPluralRules(intl)
	rt.initIntlDateTimeFormat(intl)
	rt.initIntlRelativeTimeFormat(intl)
	rt.initIntlCollator(intl)
	rt.initIntlListFormat(intl)
	rt.initIntlSegmenter(intl)
	rt.initIntlDisplayNames(intl)
}

// intlCtor creates an Intl constructor with supportedLocalesOf.
func (rt *Runtime) intlCtor(intl *Object, name string, length int, fn nativeFn) (*Object, *Object) {
	proto := rt.NewObject()
	ctor := rt.newNativeCtor(name, length, fn, proto)
	intl.setOwn(wkey(name), ctor.Value(), pWritable|pConfigurable)
	proto.setOwn(SymKey(SymToStringTag), wstr("Intl."+name), pConfigurable)
	rt.defineMethod(ctor, "supportedLocalesOf", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
		return rt.supportedLocalesOf(arg(args, 0), arg(args, 1))
	})
	return ctor, proto
}

// ---- Intl.Locale ----

type intlLocaleObj struct {
	tag string
}

func isIntlLocale(o *Object) bool {
	_, ok := o.internal.(*intlLocaleObj)
	return ok
}

func (rt *Runtime) initIntlLocale(intl *Object) {
	var proto *Object
	_, proto = rt.intlCtor(intl, "Locale", 1, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.Locale requires 'new'")
		}
		tv := arg(args, 0)
		var tag string
		switch {
		case tv.kind == KindObject && isIntlLocale(tv.obj()):
			tag = tv.obj().internal.(*intlLocaleObj).tag
		case tv.kind == KindString || tv.kind == KindObject:
			s, err := rt.toString(tv)
			if err != nil {
				return Undefined, err
			}
			tag = s.GoString()
		default:
			return Undefined, rt.typeError("First argument to Intl.Locale constructor can't be empty or missing")
		}
		opts, err := rt.coerceOptions(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		c := canonicalizeTag(tag)
		if c == "" {
			return Undefined, rt.rangeError("Incorrect locale information provided")
		}
		base, kw, _ := splitUnicodeExt(c)
		t, _ := language.Parse(base)
		langS, _ := t.Base()
		lang := langS.String()
		script, region := "", ""
		if s, conf := t.Script(); conf == language.Exact {
			script = s.String()
		}
		if r, conf := t.Region(); conf == language.Exact {
			region = r.String()
		}
		variants := ""
		for _, v := range t.Variants() {
			variants += "-" + v.String()
		}
		str := func(name string, check func(string) bool) (string, error) {
			v, err := rt.getStringOption(opts, name, nil, "\x00")
			if err != nil {
				return "", err
			}
			if v == "\x00" {
				return "", nil
			}
			if check != nil && !check(v) {
				return "", rt.rangeError("Incorrect locale information provided")
			}
			return v, nil
		}
		alpha := func(min, max int) func(string) bool {
			return func(s string) bool {
				if len(s) < min || len(s) > max {
					return false
				}
				for i := 0; i < len(s); i++ {
					c := s[i] | 0x20
					if c < 'a' || c > 'z' {
						return false
					}
				}
				return true
			}
		}
		if v, err := str("language", func(s string) bool { return alpha(2, 3)(s) || alpha(5, 8)(s) }); err != nil {
			return Undefined, err
		} else if v != "" {
			lang = strings.ToLower(v)
		}
		if v, err := str("script", alpha(4, 4)); err != nil {
			return Undefined, err
		} else if v != "" {
			script = strings.ToUpper(v[:1]) + strings.ToLower(v[1:])
		}
		if v, err := str("region", func(s string) bool {
			if alpha(2, 2)(s) {
				return true
			}
			return len(s) == 3 && s[0] >= '0' && s[0] <= '9' && s[1] >= '0' && s[1] <= '9' && s[2] >= '0' && s[2] <= '9'
		}); err != nil {
			return Undefined, err
		} else if v != "" {
			region = strings.ToUpper(v)
		}
		for _, k := range []struct{ opt, key string }{{"calendar", "ca"}, {"collation", "co"}} {
			v, err := str(k.opt, isWellFormedTypeSequence)
			if err != nil {
				return Undefined, err
			}
			if v != "" {
				kw[k.key] = strings.ToLower(v)
			}
		}
		hc, err := rt.getStringOption(opts, "hourCycle", []string{"h11", "h12", "h23", "h24"}, "")
		if err != nil {
			return Undefined, err
		}
		if hc != "" {
			kw["hc"] = hc
		}
		kf, err := rt.getStringOption(opts, "caseFirst", []string{"upper", "lower", "false"}, "")
		if err != nil {
			return Undefined, err
		}
		if kf != "" {
			kw["kf"] = kf
		}
		kn, err := opts.get(rt, wkey("numeric"), opts.Value())
		if err != nil {
			return Undefined, err
		}
		if kn.kind != KindUndefined {
			if toBoolean(kn) {
				kw["kn"] = "true"
			} else {
				kw["kn"] = "false"
			}
		}
		nu, err := str("numberingSystem", isWellFormedTypeSequence)
		if err != nil {
			return Undefined, err
		}
		if nu != "" {
			kw["nu"] = strings.ToLower(nu)
		}
		b := lang
		if script != "" {
			b += "-" + script
		}
		if region != "" {
			b += "-" + region
		}
		b += variants
		var kws []string
		keys := make([]string, 0, len(kw))
		for k := range kw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := kw[k]
			if v == "" || v == "true" {
				kws = append(kws, k)
			} else {
				kws = append(kws, k+"-"+v)
			}
		}
		full := b
		if len(kws) > 0 {
			full = insertUnicodeExt(b, kws)
		}
		if len(full) > 255 {
			return Undefined, rt.rangeError("Invalid language tag: %s", full[:64]+"...")
		}
		if cc := canonicalizeTag(full); cc != "" {
			full = cc
		}
		o, err := rt.newIntlObject(nt, proto, &intlLocaleObj{tag: full})
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	this := func(v Value, m string) (*intlLocaleObj, error) {
		if v.kind == KindObject {
			if l, ok := v.obj().internal.(*intlLocaleObj); ok {
				return l, nil
			}
		}
		return nil, rt.typeError("Method Intl.Locale.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineMethod(proto, "toString", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "toString")
		if err != nil {
			return Undefined, err
		}
		return String(l.tag), nil
	})
	rt.defineMethod(proto, "toJSON", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "toJSON")
		if err != nil {
			return Undefined, err
		}
		return String(l.tag), nil
	})
	mk := func(tag string) Value {
		o := rt.newObjectProto(proto)
		o.internal = &intlLocaleObj{tag: tag}
		return o.Value()
	}
	rt.defineMethod(proto, "maximize", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "maximize")
		if err != nil {
			return Undefined, err
		}
		base, kw, _ := splitUnicodeExt(l.tag)
		t, _ := language.Parse(base)
		b, _ := t.Base()
		s, _ := t.Script()
		r, _ := t.Region()
		max := b.String() + "-" + s.String() + "-" + r.String()
		for _, v := range t.Variants() {
			max += "-" + v.String()
		}
		return mk(rejoinExt(max, l.tag, kw)), nil
	})
	rt.defineMethod(proto, "minimize", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "minimize")
		if err != nil {
			return Undefined, err
		}
		base, kw, _ := splitUnicodeExt(l.tag)
		t, _ := language.Parse(base)
		b, _ := t.Base()
		s, _ := t.Script()
		r, _ := t.Region()
		full := b.String() + "-" + s.String() + "-" + r.String()
		var vars string
		for _, v := range t.Variants() {
			vars += "-" + v.String()
		}
		min := full
		for _, cand := range []string{b.String(), b.String() + "-" + r.String(), b.String() + "-" + s.String()} {
			ct, err := language.Parse(cand)
			if err != nil {
				continue
			}
			cb, _ := ct.Base()
			cs, _ := ct.Script()
			cr, _ := ct.Region()
			if cb.String()+"-"+cs.String()+"-"+cr.String() == full {
				min = cand
				break
			}
		}
		return mk(rejoinExt(min+vars, l.tag, kw)), nil
	})
	getter := func(name string, f func(l *intlLocaleObj) Value) {
		rt.defineGetter(proto, name, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
			l, err := this(tv, name)
			if err != nil {
				return Undefined, err
			}
			return f(l), nil
		})
	}
	sub := func(l *intlLocaleObj) language.Tag {
		base, _, _ := splitUnicodeExt(l.tag)
		t, _ := language.Parse(base)
		return t
	}
	kwv := func(key string) func(l *intlLocaleObj) Value {
		return func(l *intlLocaleObj) Value {
			_, kw, _ := splitUnicodeExt(l.tag)
			if v, ok := kw[key]; ok {
				if v == "" {
					v = "true"
				}
				if key == "kn" {
					return Bool(v == "true")
				}
				return String(v)
			}
			if key == "kn" {
				return valFalse
			}
			return Undefined
		}
	}
	getter("baseName", func(l *intlLocaleObj) Value { b, _, _ := splitUnicodeExt(l.tag); return String(b) })
	getter("calendar", kwv("ca"))
	getter("caseFirst", kwv("kf"))
	getter("collation", kwv("co"))
	getter("hourCycle", kwv("hc"))
	getter("numeric", kwv("kn"))
	getter("numberingSystem", kwv("nu"))
	getter("language", func(l *intlLocaleObj) Value { b, _ := sub(l).Base(); return String(b.String()) })
	getter("script", func(l *intlLocaleObj) Value {
		if s, c := sub(l).Script(); c == language.Exact {
			return String(s.String())
		}
		return Undefined
	})
	getter("region", func(l *intlLocaleObj) Value {
		if r, c := sub(l).Region(); c == language.Exact {
			return String(r.String())
		}
		return Undefined
	})
	listMethod := func(name string, f func(l *intlLocaleObj) []string) {
		rt.defineMethod(proto, name, 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
			l, err := this(tv, name)
			if err != nil {
				return Undefined, err
			}
			var vals []Value
			for _, s := range f(l) {
				vals = append(vals, String(s))
			}
			return rt.NewArray(vals...).Value(), nil
		})
	}
	listMethod("getCalendars", func(l *intlLocaleObj) []string {
		if v := kwv("ca")(l); v.kind == KindString {
			return []string{v.StringValue()}
		}
		return []string{"gregory"}
	})
	listMethod("getCollations", func(l *intlLocaleObj) []string { return []string{"emoji", "eor"} })
	listMethod("getHourCycles", func(l *intlLocaleObj) []string {
		if v := kwv("hc")(l); v.kind == KindString {
			return []string{v.StringValue()}
		}
		d, _, _ := localeData(l.tag)
		if d.h12 {
			return []string{"h12"}
		}
		return []string{"h23"}
	})
	listMethod("getNumberingSystems", func(l *intlLocaleObj) []string {
		if v := kwv("nu")(l); v.kind == KindString {
			return []string{v.StringValue()}
		}
		d, _, _ := localeData(l.tag)
		return []string{d.nu}
	})
	rt.defineMethod(proto, "getTimeZones", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "getTimeZones")
		if err != nil {
			return Undefined, err
		}
		r, c := sub(l).Region()
		if c != language.Exact {
			return Undefined, nil
		}
		var vals []Value
		for _, z := range regionTimeZones(r.String()) {
			vals = append(vals, String(z))
		}
		return rt.NewArray(vals...).Value(), nil
	})
	rt.defineMethod(proto, "getTextInfo", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "getTextInfo")
		if err != nil {
			return Undefined, err
		}
		b, _ := sub(l).Base()
		dir := "ltr"
		switch b.String() {
		case "ar", "he", "fa", "ur", "yi", "ps", "sd", "ug", "dv", "ckb":
			dir = "rtl"
		}
		return rt.createDataProps("direction", dir).Value(), nil
	})
	rt.defineMethod(proto, "getWeekInfo", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "getWeekInfo")
		if err != nil {
			return Undefined, err
		}
		first, minDays := 1, 4
		r, _ := sub(l).Region()
		switch r.String() {
		case "US", "CA", "JP", "BR", "MX", "KR", "TW", "HK", "IL", "PH", "IN", "ZA", "AU":
			first, minDays = 7, 1
		case "AE", "EG", "SA", "DZ", "IQ", "JO", "KW", "LY", "OM", "QA", "SY", "BH":
			first, minDays = 6, 1
		case "CN":
			first, minDays = 1, 1
		}
		weekend := rt.NewArray(Int(6), Int(7))
		if first == 6 {
			weekend = rt.NewArray(Int(5), Int(6))
		}
		return rt.createDataProps("firstDay", first, "weekend", weekend.Value(), "minimalDays", minDays).Value(), nil
	})
}

func rejoinExt(base, orig string, kw map[string]string) string {
	if i := strings.Index(orig, "-u-"); i >= 0 {
		return base + orig[i:]
	}
	if i := strings.Index(orig, "-x-"); i >= 0 {
		return base + orig[i:]
	}
	return base
}

func regionTimeZones(r string) []string {
	var out []string
	for _, z := range intlTimeZones {
		if tzRegion[z] == r {
			out = append(out, z)
		}
	}
	if len(out) == 0 {
		out = []string{"UTC"}
	}
	return out
}

// intlTimeZones is the list returned by supportedValuesOf("timeZone").
var intlTimeZones = strings.Fields(`Africa/Abidjan Africa/Accra Africa/Addis_Ababa Africa/Algiers Africa/Cairo
Africa/Casablanca Africa/Dar_es_Salaam Africa/Johannesburg Africa/Khartoum Africa/Kinshasa Africa/Lagos Africa/Nairobi
Africa/Tripoli Africa/Tunis America/Anchorage America/Argentina/Buenos_Aires America/Bogota America/Caracas
America/Chicago America/Denver America/Edmonton America/Guatemala America/Halifax America/Havana America/Lima
America/Los_Angeles America/Mexico_City America/Montevideo America/New_York America/Panama America/Phoenix
America/Puerto_Rico America/Santiago America/Santo_Domingo America/Sao_Paulo America/St_Johns America/Toronto
America/Vancouver America/Winnipeg Antarctica/McMurdo Asia/Almaty Asia/Baghdad Asia/Baku Asia/Bangkok Asia/Beirut
Asia/Colombo Asia/Damascus Asia/Dhaka Asia/Dubai Asia/Ho_Chi_Minh Asia/Hong_Kong Asia/Jakarta Asia/Jerusalem
Asia/Kabul Asia/Karachi Asia/Kathmandu Asia/Kolkata Asia/Kuala_Lumpur Asia/Manila Asia/Qatar Asia/Riyadh Asia/Seoul
Asia/Shanghai Asia/Singapore Asia/Taipei Asia/Tashkent Asia/Tbilisi Asia/Tehran Asia/Tokyo Asia/Ulaanbaatar
Asia/Vladivostok Asia/Yangon Asia/Yekaterinburg Asia/Yerevan Atlantic/Azores Atlantic/Reykjavik Australia/Adelaide
Australia/Brisbane Australia/Darwin Australia/Melbourne Australia/Perth Australia/Sydney Europe/Amsterdam
Europe/Athens Europe/Belgrade Europe/Berlin Europe/Brussels Europe/Bucharest Europe/Budapest Europe/Copenhagen
Europe/Dublin Europe/Helsinki Europe/Istanbul Europe/Kyiv Europe/Lisbon Europe/London Europe/Madrid Europe/Minsk
Europe/Moscow Europe/Oslo Europe/Paris Europe/Prague Europe/Riga Europe/Rome Europe/Sofia Europe/Stockholm
Europe/Tallinn Europe/Vienna Europe/Vilnius Europe/Warsaw Europe/Zurich Pacific/Auckland Pacific/Fiji
Pacific/Guam Pacific/Honolulu Pacific/Port_Moresby Pacific/Tongatapu UTC`)

var tzRegion = map[string]string{
	"America/New_York": "US", "America/Chicago": "US", "America/Denver": "US", "America/Los_Angeles": "US",
	"America/Anchorage": "US", "America/Phoenix": "US", "Pacific/Honolulu": "US", "Europe/London": "GB",
	"Europe/Paris": "FR", "Europe/Berlin": "DE", "Europe/Madrid": "ES", "Europe/Rome": "IT", "Europe/Lisbon": "PT",
	"Europe/Amsterdam": "NL", "Europe/Moscow": "RU", "Asia/Tokyo": "JP", "Asia/Shanghai": "CN", "Asia/Seoul": "KR",
	"Asia/Kolkata": "IN", "America/Sao_Paulo": "BR", "America/Toronto": "CA", "America/Vancouver": "CA",
	"America/Mexico_City": "MX", "Australia/Sydney": "AU", "Australia/Melbourne": "AU", "Australia/Perth": "AU",
	"Asia/Riyadh": "SA", "Africa/Cairo": "EG", "Asia/Dubai": "AE", "Europe/Zurich": "CH", "Europe/Vienna": "AT",
	"Europe/Brussels": "BE", "Asia/Taipei": "TW", "Asia/Hong_Kong": "HK", "Asia/Singapore": "SG",
}
