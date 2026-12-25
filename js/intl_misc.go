package js

import (
	"strings"
	"unicode/utf8"

	"browser/js/internal/segment"
	"browser/js/internal/wtf8"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Intl.Collator, Intl.ListFormat, Intl.Segmenter and Intl.DisplayNames.

// ---- Collator ----

type collatorObj struct {
	locale, base, usage, sensitivity, collation, caseFirst string
	numeric, ignorePunct                                   bool
	bound                                                  *Object
}

func (c *collatorObj) key() string {
	k := c.base + "|" + c.sensitivity
	if c.numeric {
		k += "|kn"
	}
	if c.ignorePunct {
		k += "|ka"
	}
	return k
}

// goCollator returns the runtime's cached x/text collator for c.
func (rt *Runtime) goCollator(c *collatorObj) *collate.Collator {
	k := c.key()
	if col, ok := rt.collators[k]; ok {
		return col
	}
	tagStr := c.base
	if c.ignorePunct {
		tagStr += "-u-ka-shifted"
	}
	tag, err := language.Parse(tagStr)
	if err != nil {
		tag = language.Und
	}
	var opts []collate.Option
	opts = append(opts, collate.OptionsFromTag(tag))
	switch c.sensitivity {
	case "base":
		opts = append(opts, collate.IgnoreCase, collate.IgnoreDiacritics, collate.IgnoreWidth)
	case "accent":
		opts = append(opts, collate.IgnoreCase, collate.IgnoreWidth)
	case "case":
		opts = append(opts, collate.IgnoreDiacritics, collate.IgnoreWidth)
	}
	if c.numeric {
		opts = append(opts, collate.Numeric)
	}
	col := collate.New(tag, opts...)
	if rt.collators == nil {
		rt.collators = map[string]*collate.Collator{}
	}
	if len(rt.collators) > 64 {
		clear(rt.collators)
	}
	rt.collators[k] = col
	return col
}

func (rt *Runtime) newCollator(locales, options Value) (*collatorObj, error) {
	req, err := rt.canonicalizeLocaleList(locales)
	if err != nil {
		return nil, err
	}
	o, err := rt.coerceOptions(options)
	if err != nil {
		return nil, err
	}
	c := &collatorObj{}
	if c.usage, err = rt.getStringOption(o, "usage", []string{"sort", "search"}, "sort"); err != nil {
		return nil, err
	}
	if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
		return nil, err
	}
	co, err := rt.getStringOption(o, "collation", nil, "")
	if err != nil {
		return nil, err
	}
	if co != "" && !isWellFormedTypeSequence(co) {
		return nil, rt.rangeError("Invalid collation : %s", co)
	}
	kn, err := rt.getBoolOption(o, "numeric")
	if err != nil {
		return nil, err
	}
	knOpt := ""
	if kn == 1 {
		knOpt = "true"
	} else if kn == 0 {
		knOpt = "false"
	}
	kf, err := rt.getStringOption(o, "caseFirst", []string{"upper", "lower", "false"}, "")
	if err != nil {
		return nil, err
	}
	res := rt.resolveLocale(req, []string{"co", "kf", "kn"}, map[string]string{"co": strings.ToLower(co), "kf": kf, "kn": knOpt},
		func(k, v string, d *intlLocale) bool {
			switch k {
			case "co":
				return v == "emoji" || v == "eor"
			case "kf":
				return v == "upper" || v == "lower" || v == "false"
			case "kn":
				return v == "true" || v == "false"
			}
			return false
		})
	c.locale, c.base = res.locale, res.base
	c.collation = res.ext["co"]
	if c.collation == "" {
		c.collation = "default"
	}
	c.numeric = res.ext["kn"] == "true"
	c.caseFirst = res.ext["kf"]
	if c.caseFirst == "" {
		c.caseFirst = "false"
	}
	if c.sensitivity, err = rt.getStringOption(o, "sensitivity", []string{"base", "accent", "case", "variant"}, "variant"); err != nil {
		return nil, err
	}
	ip, err := rt.getBoolOption(o, "ignorePunctuation")
	if err != nil {
		return nil, err
	}
	c.ignorePunct = ip == 1
	if ip < 0 && strings.HasPrefix(c.base, "th") {
		c.ignorePunct = true
	}
	return c, nil
}

func (rt *Runtime) collatorCompare(c *collatorObj, a, b string) int {
	return rt.compareWith(rt.goCollator(c), a, b)
}

func (rt *Runtime) initIntlCollator(intl *Object) {
	var proto, ctor *Object
	ctor, proto = rt.intlCtor(intl, "Collator", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			nt = ctor
		}
		c, err := rt.newCollator(arg(args, 0), arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.newIntlObject(nt, proto, c)
		if err != nil {
			return Undefined, err
		}
		return o.Value(), nil
	})
	this := func(v Value, m string) (*collatorObj, error) {
		if v.kind == KindObject {
			if c, ok := v.obj().internal.(*collatorObj); ok {
				return c, nil
			}
		}
		return nil, rt.typeError("Method Intl.Collator.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineGetter(proto, "compare", func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		c, err := this(tv, "compare")
		if err != nil {
			return Undefined, err
		}
		if c.bound == nil {
			c.bound = rt.newNativeFunc("", 2, func(rt *Runtime, _ Value, args []Value, _ *Object) (Value, error) {
				x, err := rt.toString(arg(args, 0))
				if err != nil {
					return Undefined, err
				}
				y, err := rt.toString(arg(args, 1))
				if err != nil {
					return Undefined, err
				}
				return Int(rt.collatorCompare(c, x.GoString(), y.GoString())), nil
			})
		}
		return c.bound.Value(), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		c, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		return rt.createDataProps("locale", c.locale, "usage", c.usage, "sensitivity", c.sensitivity, "ignorePunctuation", c.ignorePunct,
			"collation", c.collation, "numeric", c.numeric, "caseFirst", c.caseFirst).Value(), nil
	})
}

// ---- ListFormat ----

type listFormat struct {
	locale, base, typ, style string
}

func (l *listFormat) patterns() (sep, end, two string) {
	d := ldata(l.base)
	idx := map[string]int{"conjunction": 0, "disjunction": 1, "unit": 2}[l.typ]
	p := d.list[idx]
	sep, end, two = p[0], p[1], p[2]
	if d.lang == "en" {
		switch {
		case l.typ == "conjunction" && l.style == "short":
			end, two = ", & ", " & "
		case l.typ == "conjunction" && l.style == "narrow":
			end, two = ", ", ", "
		case l.typ == "unit" && l.style == "narrow":
			sep, end, two = " ", " ", " "
		}
	}
	return
}

func (l *listFormat) parts(items []string) []nfPart {
	var out []nfPart
	sep, end, two := l.patterns()
	n := len(items)
	for i, s := range items {
		if i > 0 {
			lit := sep
			switch {
			case n == 2:
				lit = two
			case i == n-1:
				lit = end
			}
			if lit != "" {
				out = append(out, nfPart{typ: "literal", val: lit})
			}
		}
		out = append(out, nfPart{typ: "element", val: s})
	}
	return out
}

func (rt *Runtime) stringListFromIterable(v Value) ([]string, error) {
	if v.kind == KindUndefined {
		return nil, nil
	}
	var out []string
	strBytes := 0
	err := rt.iterate(v, func(x Value) error {
		if x.kind != KindString {
			return rt.typeError("Iterable yielded %s which is not a string", rt.v8Str(x))
		}
		gs := x.str().GoString()
		out = append(out, gs)
		strBytes += len(gs) + 24
		if strBytes >= 1<<16 {
			if err := rt.chargeMem(strBytes); err != nil {
				return err
			}
			strBytes = 0
		}
		return nil
	})
	return out, err
}

func (rt *Runtime) initIntlListFormat(intl *Object) {
	var proto *Object
	_, proto = rt.intlCtor(intl, "ListFormat", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.ListFormat requires 'new'")
		}
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.getOptionsObject(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
		res := rt.resolveLocale(req, nil, nil, nil)
		l := &listFormat{locale: res.locale, base: res.key}
		if l.typ, err = rt.getStringOption(o, "type", []string{"conjunction", "disjunction", "unit"}, "conjunction"); err != nil {
			return Undefined, err
		}
		if l.style, err = rt.getStringOption(o, "style", []string{"long", "short", "narrow"}, "long"); err != nil {
			return Undefined, err
		}
		obj, err := rt.newIntlObject(nt, proto, l)
		if err != nil {
			return Undefined, err
		}
		return obj.Value(), nil
	})
	this := func(v Value, m string) (*listFormat, error) {
		if v.kind == KindObject {
			if l, ok := v.obj().internal.(*listFormat); ok {
				return l, nil
			}
		}
		return nil, rt.typeError("Method Intl.ListFormat.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineMethod(proto, "format", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "format")
		if err != nil {
			return Undefined, err
		}
		items, err := rt.stringListFromIterable(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		parts := l.parts(items)
		n := 0
		for _, p := range parts {
			n += len(p.val)
			if n > MaxStringLength*3 {
				return Undefined, rt.rangeError("Invalid string length")
			}
		}
		if n > MaxStringLength {
			u16 := 0
			for i, p := range parts {
				if i&1023 == 1023 {
					if err := rt.checkInterrupt(); err != nil {
						return Undefined, err
					}
				}
				u16 += wtf8.Len16(p.val)
				if u16 > MaxStringLength {
					return Undefined, rt.rangeError("Invalid string length")
				}
			}
		}
		if err := rt.chargeMem(n); err != nil {
			return Undefined, err
		}
		return String(joinParts(parts)), nil
	})
	rt.defineMethod(proto, "formatToParts", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "formatToParts")
		if err != nil {
			return Undefined, err
		}
		items, err := rt.stringListFromIterable(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		return rt.partsArray(l.parts(items), nil)
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		l, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		return rt.createDataProps("locale", l.locale, "type", l.typ, "style", l.style).Value(), nil
	})
}

// ---- Segmenter ----

type segmenterObj struct {
	locale, granularity string
}

type segmentsObj struct {
	seg    *segmenterObj
	str    *jsString
	bounds []int // UTF-16 boundaries including 0 and len
}

type segIterObj struct {
	segs *segmentsObj
	pos  int // index into bounds
}

// segmentBounds computes boundaries in UTF-16 units.
func (rt *Runtime) segmentBounds(s *jsString, granularity string) ([]int, error) {
	gs := s.GoString() // lone surrogates become U+FFFD: same byte length
	if err := rt.chargeMem(len(gs) * 16); err != nil {
		return nil, err
	}
	seg := segment.GraphemeBoundaries
	switch granularity {
	case "word":
		seg = segment.WordBoundaries
	case "sentence":
		seg = segment.SentenceBoundaries
	}
	// Segment in windows so long inputs can be interrupted; each window
	// restarts at a boundary that follows white space where possible.
	const window = 64 << 10
	bytesB := []int{0}
	for start := 0; start < len(gs); {
		if start > 0 {
			if err := rt.checkInterrupt(); err != nil {
				return nil, err
			}
		}
		end := len(gs)
		if end-start > window+1024 {
			end = start + window + 1024
			for end < len(gs) && !utf8.RuneStart(gs[end]) {
				end++
			}
		}
		bs := seg(gs[start:end])
		if end == len(gs) {
			for _, b := range bs[1:] {
				bytesB = append(bytesB, start+b)
			}
			break
		}
		cut := -1
		for i := len(bs) - 2; i > 0; i-- { // skip the window end itself
			if bs[i] > window {
				continue
			}
			if cut < 0 {
				cut = i
			}
			if c := gs[start+bs[i]-1]; c == ' ' || c == '\n' {
				cut = i
				break
			}
			if bs[i] < window/2 {
				break
			}
		}
		if cut <= 0 {
			cut = len(bs) - 2
			if cut <= 0 {
				cut = len(bs) - 1
			}
		}
		for _, b := range bs[1 : cut+1] {
			bytesB = append(bytesB, start+b)
		}
		start += bs[cut]
	}
	out := make([]int, 0, len(bytesB))
	u := 0
	bi := 0
	for k, b := range bytesB {
		for bi < b && bi < len(gs) {
			c := gs[bi]
			sz := 1
			switch {
			case c >= 0xf0:
				sz, u = 4, u+2
			case c >= 0xe0:
				sz, u = 3, u+1
			case c >= 0xc0:
				sz, u = 2, u+1
			default:
				u++
			}
			bi += sz
		}
		if k == 0 || out[len(out)-1] != u {
			out = append(out, u)
		}
	}
	if len(out) == 0 || out[len(out)-1] != s.Len() {
		out = append(out, s.Len())
	}
	return out, nil
}

func (rt *Runtime) segmentData(segs *segmentsObj, i int) Value {
	start, end := segs.bounds[i], segs.bounds[i+1]
	sub := segs.str.Substring(start, end)
	kv := []any{"segment", strVal(sub), "index", start, "input", strVal(segs.str)}
	if segs.seg.granularity == "word" {
		kv = append(kv, "isWordLike", segment.IsWordLike(sub.GoString()))
	}
	return rt.createDataProps(kv...).Value()
}

func (rt *Runtime) initIntlSegmenter(intl *Object) {
	var proto *Object
	_, proto = rt.intlCtor(intl, "Segmenter", 0, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.Segmenter requires 'new'")
		}
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.getOptionsObject(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
		res := rt.resolveLocale(req, nil, nil, nil)
		s := &segmenterObj{locale: res.locale}
		if s.granularity, err = rt.getStringOption(o, "granularity", []string{"grapheme", "word", "sentence"}, "grapheme"); err != nil {
			return Undefined, err
		}
		obj, err := rt.newIntlObject(nt, proto, s)
		if err != nil {
			return Undefined, err
		}
		return obj.Value(), nil
	})
	segsProto := rt.NewObject()
	iterProto := rt.newObjectProto(rt.iteratorProto)
	iterProto.setOwn(SymKey(SymToStringTag), wstr("Segmenter String Iterator"), pConfigurable)
	this := func(v Value, m string) (*segmenterObj, error) {
		if v.kind == KindObject {
			if s, ok := v.obj().internal.(*segmenterObj); ok {
				return s, nil
			}
		}
		return nil, rt.typeError("Method Intl.Segmenter.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineMethod(proto, "segment", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		s, err := this(tv, "segment")
		if err != nil {
			return Undefined, err
		}
		str, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o := rt.newObjectProto(segsProto)
		o.internal = &segmentsObj{seg: s, str: str}
		return o.Value(), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		s, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		return rt.createDataProps("locale", s.locale, "granularity", s.granularity).Value(), nil
	})
	thisSegs := func(v Value, m string) (*segmentsObj, error) {
		if v.kind == KindObject {
			if s, ok := v.obj().internal.(*segmentsObj); ok {
				if s.bounds == nil {
					b, err := rt.segmentBounds(s.str, s.seg.granularity)
					if err != nil {
						return nil, err
					}
					s.bounds = b
				}
				return s, nil
			}
		}
		return nil, rt.typeError("Method %%Segments.prototype%%.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineMethod(segsProto, "containing", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		segs, err := thisSegs(tv, "containing")
		if err != nil {
			return Undefined, err
		}
		n, err := rt.toIntegerOrInfinity(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if n < 0 || n >= float64(segs.str.Len()) {
			return Undefined, nil
		}
		idx := int(n)
		lo, hi := 0, len(segs.bounds)-1
		for lo+1 < hi {
			mid := (lo + hi) / 2
			if segs.bounds[mid] <= idx {
				lo = mid
			} else {
				hi = mid
			}
		}
		return rt.segmentData(segs, lo), nil
	})
	rt.defineMethodSym(segsProto, SymIterator, "[Symbol.iterator]", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		segs, err := thisSegs(tv, "[Symbol.iterator]")
		if err != nil {
			return Undefined, err
		}
		o := rt.newObjectProto(iterProto)
		o.internal = &segIterObj{segs: segs}
		return o.Value(), nil
	})
	rt.defineMethod(iterProto, "next", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		var it *segIterObj
		if tv.kind == KindObject {
			it, _ = tv.obj().internal.(*segIterObj)
		}
		if it == nil {
			return Undefined, rt.typeError("Method %%SegmentIterator.prototype%%.next called on incompatible receiver %s", rt.v8Str(tv))
		}
		if it.pos >= len(it.segs.bounds)-1 {
			return rt.iterResult(Undefined, true).Value(), nil
		}
		v := rt.segmentData(it.segs, it.pos)
		it.pos++
		return rt.iterResult(v, false).Value(), nil
	})
}

// ---- DisplayNames ----

type displayNames struct {
	locale, style, typ, fallback, languageDisplay string
	key                                           string // dnLocaleKey of locale ("" = en)
}

func (rt *Runtime) initIntlDisplayNames(intl *Object) {
	var proto, ctor *Object
	ctor, proto = rt.intlCtor(intl, "DisplayNames", 2, func(rt *Runtime, this Value, args []Value, nt *Object) (Value, error) {
		if nt == nil {
			return Undefined, rt.typeError("Constructor Intl.DisplayNames requires 'new'")
		}
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		o, err := rt.getOptionsObject(arg(args, 1))
		if err != nil {
			return Undefined, err
		}
		if _, err := rt.getStringOption(o, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
			return Undefined, err
		}
		dn := &displayNames{}
		for _, r := range req {
			b, _, _ := splitUnicodeExt(r)
			if k := dnLocaleKey(b); k != "" {
				dn.locale, dn.key = b, k
				break
			}
		}
		if dn.key == "" {
			res := rt.resolveLocale(req, nil, nil, nil)
			dn.locale, dn.key = res.locale, dnLocaleKey(res.base)
		}
		if dn.style, err = rt.getStringOption(o, "style", []string{"narrow", "short", "long"}, "long"); err != nil {
			return Undefined, err
		}
		if dn.typ, err = rt.getStringOption(o, "type", []string{"language", "region", "script", "currency", "calendar", "dateTimeField"}, ""); err != nil {
			return Undefined, err
		}
		if dn.typ == "" {
			return Undefined, rt.typeError("Required option 'type' is missing")
		}
		if dn.fallback, err = rt.getStringOption(o, "fallback", []string{"code", "none"}, "code"); err != nil {
			return Undefined, err
		}
		ld, err := rt.getStringOption(o, "languageDisplay", []string{"dialect", "standard"}, "dialect")
		if err != nil {
			return Undefined, err
		}
		if dn.typ == "language" {
			dn.languageDisplay = ld
		}
		obj, err := rt.newIntlObject(nt, proto, dn)
		if err != nil {
			return Undefined, err
		}
		return obj.Value(), nil
	})
	// DisplayNames has data for more languages than the other services.
	rt.defineMethod(ctor, "supportedLocalesOf", 1, func(rt *Runtime, _ Value, args []Value, _ *Object) (Value, error) {
		req, err := rt.canonicalizeLocaleList(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		if o := arg(args, 1); o.kind != KindUndefined {
			oo, err := rt.ToObject(o)
			if err != nil {
				return Undefined, err
			}
			if _, err := rt.getStringOption(oo, "localeMatcher", []string{"lookup", "best fit"}, "best fit"); err != nil {
				return Undefined, err
			}
		}
		var out []Value
		for _, r := range req {
			b, _, _ := splitUnicodeExt(r)
			if dnLocaleKey(b) != "" {
				out = append(out, String(r))
			} else if _, _, ok := localeData(b); ok {
				out = append(out, String(r))
			}
		}
		return rt.NewArray(out...).Value(), nil
	})
	this := func(v Value, m string) (*displayNames, error) {
		if v.kind == KindObject {
			if d, ok := v.obj().internal.(*displayNames); ok {
				return d, nil
			}
		}
		return nil, rt.typeError("Method Intl.DisplayNames.prototype.%s called on incompatible receiver %s", m, rt.v8Str(v))
	}
	rt.defineMethod(proto, "of", 1, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		dn, err := this(tv, "of")
		if err != nil {
			return Undefined, err
		}
		cs, err := rt.toString(arg(args, 0))
		if err != nil {
			return Undefined, err
		}
		code := cs.GoString()
		bad := func() (Value, error) { return Undefined, rt.rangeError("invalid_argument") }
		t := dnTableFor(dn.key)
		if t == nil {
			t = dnTableFor("en")
		}
		lookup := func(ty int, c string) string {
			if t == nil {
				return ""
			}
			return t.name(ty, dn.style, c)
		}
		var name string
		switch dn.typ {
		case "language":
			c := canonicalizeTag(code)
			if c == "" || !isUnicodeLanguageID(c) {
				return bad()
			}
			code = c
			if t != nil {
				n, ok := t.languageName(c, dn.style, dn.languageDisplay == "dialect", dn.fallback == "code")
				if !ok {
					return Undefined, nil
				}
				if n != c {
					name = n
				}
			}
		case "region":
			if !(len(code) == 2 && isAlpha(code)) && !(len(code) == 3 && isDigits(code)) {
				return bad()
			}
			code = strings.ToUpper(code)
			name = lookup(dnRegion, code)
		case "script":
			if len(code) != 4 || !isAlpha(code) {
				return bad()
			}
			code = strings.ToUpper(code[:1]) + strings.ToLower(code[1:])
			name = lookup(dnScript, code)
		case "currency":
			if !isWellFormedCurrency(code) {
				return bad()
			}
			code = strings.ToUpper(code)
			name = lookup(dnCurrency, code)
		case "calendar":
			if !isWellFormedTypeSequence(code) {
				return bad()
			}
			code = strings.ToLower(code)
			name = lookup(dnCalendar, code)
		case "dateTimeField":
			switch code {
			case "era", "year", "quarter", "month", "weekOfYear", "weekday", "day", "dayPeriod", "hour", "minute", "second", "timeZoneName":
			default:
				return bad()
			}
			name = lookup(dnField, code)
			if name == "" {
				name = code
			}
		}
		if name == "" {
			if dn.fallback == "none" {
				return Undefined, nil
			}
			return String(code), nil
		}
		return String(name), nil
	})
	rt.defineMethod(proto, "resolvedOptions", 0, func(rt *Runtime, tv Value, args []Value, _ *Object) (Value, error) {
		dn, err := this(tv, "resolvedOptions")
		if err != nil {
			return Undefined, err
		}
		kv := []any{"locale", dn.locale, "style", dn.style, "type", dn.typ, "fallback", dn.fallback}
		if dn.languageDisplay != "" {
			kv = append(kv, "languageDisplay", dn.languageDisplay)
		}
		return rt.createDataProps(kv...).Value(), nil
	})
}

func isAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i] | 0x20
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return s != ""
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
