package webapi

// CSS Typed OM, the read side: Element.computedStyleMap()
// (StylePropertyMapReadOnly) and the value classes it returns
// (CSSStyleValue, CSSKeywordValue, CSSNumericValue, CSSUnitValue,
// CSSUnparsedValue), plus the StylePropertyMap interface object.
//
// The map lists the longhands this engine computes (the properties of
// getComputedStyle, in Chromium's order: unprefixed names, then -webkit-
// ones, each alphabetical) followed by the element's custom properties;
// values are the getComputedStyle strings, reified as Chromium does for
// the common cases: a property Chromium reifies (typedOMReified, measured
// on Chromium 156) gives a CSSKeywordValue for a single keyword and a
// CSSUnitValue for a single number, percentage or dimension; custom
// properties give a CSSUnparsedValue; everything else is a plain
// CSSStyleValue whose toString() is the computed value (Chromium has
// subclasses for some of those: CSSTransformValue, CSSPositionValue,
// CSSImageValue, CSSMathSum; not implemented, see webapi/TODO.md).
// CSSNumericValue arithmetic is implemented for operands of one unit
// (and conversions between absolute units); mixed units, which need
// CSSMathSum and friends, throw NotSupportedError.

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/js"
)

// cssValue is the host of a CSSStyleValue.
type cssValue struct {
	kind  uint8
	str   string   // keyword, or the serialization of a base CSSStyleValue
	num   float64  // CSSUnitValue
	unit  string   // CSSUnitValue: "number", "percent" or a CSS unit
	parts []string // CSSUnparsedValue members
}

const (
	cssvBase uint8 = iota
	cssvKeyword
	cssvUnit
	cssvUnparsed
)

// stylePropMap is the host of a computed StylePropertyMapReadOnly.
type stylePropMap struct{ el *dom.Node }

// typedOMReified lists the properties Chromium 156 reifies into
// CSSKeywordValue or CSSUnitValue objects (measured: computed values of
// these were keywords or numeric values reified so; the others came back
// as plain CSSStyleValue objects even for single keywords).
var typedOMReified = func() map[string]bool {
	m := map[string]bool{}
	for _, p := range strings.Fields(typedOMReifiedList) {
		m[p] = true
	}
	return m
}()

// typedOMUnits are the units CSSUnitValue accepts, by category (for
// type() and to()).
var typedOMUnits = map[string]string{
	"number": "", "percent": "percent", "fr": "flex",
	"em": "length", "rem": "length", "ex": "length", "rex": "length", "ch": "length", "rch": "length",
	"ic": "length", "ric": "length", "lh": "length", "rlh": "length", "cap": "length", "rcap": "length",
	"vw": "length", "vh": "length", "vi": "length", "vb": "length", "vmin": "length", "vmax": "length",
	"svw": "length", "svh": "length", "svi": "length", "svb": "length", "svmin": "length", "svmax": "length",
	"lvw": "length", "lvh": "length", "lvi": "length", "lvb": "length", "lvmin": "length", "lvmax": "length",
	"dvw": "length", "dvh": "length", "dvi": "length", "dvb": "length", "dvmin": "length", "dvmax": "length",
	"cqw": "length", "cqh": "length", "cqi": "length", "cqb": "length", "cqmin": "length", "cqmax": "length",
	"cm": "length", "mm": "length", "q": "length", "in": "length", "pt": "length", "pc": "length", "px": "length",
	"deg": "angle", "grad": "angle", "rad": "angle", "turn": "angle",
	"s": "time", "ms": "time", "hz": "frequency", "khz": "frequency",
	"dpi": "resolution", "dpcm": "resolution", "dppx": "resolution", "x": "resolution",
}

// typedOMCanonical gives an absolute unit's size in its category's
// canonical unit (px, deg, s, hz, dppx).
var typedOMCanonical = map[string]float64{
	"px": 1, "in": 96, "cm": 96 / 2.54, "mm": 96 / 25.4, "q": 96 / 101.6, "pt": 96.0 / 72, "pc": 16,
	"deg": 1, "rad": 180 / math.Pi, "grad": 0.9, "turn": 360,
	"s": 1, "ms": 0.001, "hz": 1, "khz": 1000,
	"dppx": 1, "x": 1, "dpi": 1.0 / 96, "dpcm": 2.54 / 96,
}

// cssNumber serializes a number as Chromium's CSS serializer does (six
// significant digits, exponent form for large and small magnitudes).
func cssNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	return strconv.FormatFloat(f, 'g', 6, 64)
}

func (v *cssValue) String() string {
	switch v.kind {
	case cssvKeyword:
		return v.str
	case cssvUnit:
		switch v.unit {
		case "number":
			return cssNumber(v.num)
		case "percent":
			return cssNumber(v.num) + "%"
		}
		return cssNumber(v.num) + v.unit
	case cssvUnparsed:
		// the fragments serialize as one token stream: an empty comment
		// separates fragments whose tokens would otherwise merge
		var b strings.Builder
		for i, p := range v.parts {
			if i > 0 && p != "" && b.Len() > 0 {
				prev := b.String()
				if identChar(prev[len(prev)-1]) && identChar(p[0]) {
					b.WriteString("/**/")
				}
			}
			b.WriteString(p)
		}
		return b.String()
	}
	return v.str
}

// identChar reports whether ch continues an identifier or number token.
func identChar(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch >= 0x80
}

// parseCSSNumeric parses a single number, percentage or dimension with a
// CSSUnitValue unit.
func parseCSSNumeric(s string) (*cssValue, bool) {
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.' || s[i] == '-' || s[i] == '+' ||
		(s[i] == 'e' || s[i] == 'E') && i > 0 && i+1 < len(s) && (s[i+1] >= '0' && s[i+1] <= '9' || s[i+1] == '-' || s[i+1] == '+')) {
		i++
	}
	if i == 0 {
		return nil, false
	}
	f, err := strconv.ParseFloat(s[:i], 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, false
	}
	unit := strings.ToLower(s[i:])
	switch unit {
	case "":
		unit = "number"
	case "%":
		unit = "percent"
	case "number", "percent":
		return nil, false
	}
	if _, ok := typedOMUnits[unit]; !ok {
		return nil, false
	}
	return &cssValue{kind: cssvUnit, num: f, unit: unit}, true
}

// isCSSIdent reports whether s is a plain identifier keyword.
func isCSSIdent(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch == '_', ch >= 0x80:
		case ch >= '0' && ch <= '9':
			if i == 0 || i == 1 && s[0] == '-' {
				return false
			}
		case ch == '-':
		default:
			return false
		}
	}
	return s != "-"
}

// reifyCSS reifies the serialized value text of property prop.
func reifyCSS(prop, text string) *cssValue {
	if strings.HasPrefix(prop, "--") {
		text = strings.TrimSpace(text)
		if text == "" {
			return &cssValue{kind: cssvUnparsed}
		}
		return &cssValue{kind: cssvUnparsed, parts: []string{text}}
	}
	if typedOMReified[prop] {
		if isCSSIdent(text) {
			return &cssValue{kind: cssvKeyword, str: text}
		}
		if v, ok := parseCSSNumeric(text); ok {
			return v
		}
	}
	return &cssValue{kind: cssvBase, str: text}
}

// typedOMProps is allComputedProps in Chromium's computedStyleMap order.
var typedOMProps []string

func computedMapProps() []string {
	if typedOMProps == nil {
		ps := append([]string(nil), allComputedProps()...)
		sort.SliceStable(ps, func(i, j int) bool {
			a, b := ps[i], ps[j]
			if pa, pb := strings.HasPrefix(a, "-"), strings.HasPrefix(b, "-"); pa != pb {
				return pb
			}
			return a < b
		})
		typedOMProps = ps
	}
	return typedOMProps
}

// Stub: partial CSS Typed OM: computedStyleMap() with CSSKeywordValue,
// CSSUnitValue, CSSUnparsedValue and plain CSSStyleValue values. A real
// implementation needs the other value classes (transforms, positions,
// images, math values) and StylePropertyMap writes; see webapi/TODO.md.
func (w *Window) installTypedOM() {
	if w.classes["CSSStyleValue"] != nil {
		return
	}
	sv := w.DefineClass("CSSStyleValue", "", nil, 0)
	kw := w.DefineClass("CSSKeywordValue", "CSSStyleValue", func(c *Call) js.Value {
		s := c.Str(0)
		if s == "" {
			c.TypeError("Failed to construct 'CSSKeywordValue': CSSKeywordValue does not support empty strings")
		}
		c.This.Object().SetHost(&cssValue{kind: cssvKeyword, str: s})
		return js.Undefined
	}, 1)
	nv := w.DefineClass("CSSNumericValue", "CSSStyleValue", nil, 0)
	uv := w.DefineClass("CSSUnitValue", "CSSNumericValue", func(c *Call) js.Value {
		f := c.Num(0)
		unit := strings.ToLower(c.Str(1))
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to construct 'CSSUnitValue': The provided double value is non-finite.")
		}
		if _, ok := typedOMUnits[unit]; !ok {
			c.TypeError("Failed to construct 'CSSUnitValue': Invalid unit: %s", c.Str(1))
		}
		c.This.Object().SetHost(&cssValue{kind: cssvUnit, num: f, unit: unit})
		return js.Undefined
	}, 2)
	var unp *Class
	unp = w.DefineClass("CSSUnparsedValue", "CSSStyleValue", func(c *Call) js.Value {
		v := &cssValue{kind: cssvUnparsed}
		c.iterate(c.Arg(0), maxUnparsedMembers, func(x js.Value) { v.parts = append(v.parts, w.toStr(x)) })
		return w.rt.NewExoticObject(unp.JS, v, &unparsedHooks{v: v}).Value()
	}, 1)
	wrap := func(v *cssValue) js.Value {
		cl := sv
		switch v.kind {
		case cssvKeyword:
			cl = kw
		case cssvUnit:
			cl = uv
		case cssvUnparsed:
			return w.rt.NewExoticObject(unp.JS, v, &unparsedHooks{v: v}).Value()
		}
		return w.rt.NewHostObject(cl.JS, v).Value()
	}
	valOf := func(c *Call) *cssValue { return HostAs[*cssValue](c) }

	// CSSStyleValue
	parse := func(op string, all bool) Fn {
		return func(c *Call) js.Value {
			pfx := "Failed to execute '" + op + "' on 'CSSStyleValue': "
			prop, text := c.Str(0), c.Str(1)
			if !strings.HasPrefix(prop, "--") {
				prop = strings.ToLower(prop)
			}
			if !css.IsKnownProperty(prop) {
				c.TypeError("%s", pfx+"Invalid property name")
			}
			v, ok := parseCSSValue(prop, text)
			if !ok {
				c.TypeError("%sThe value provided ('%s') could not be parsed as a '%s'.", pfx, text, prop)
			}
			if all {
				return w.NewArray(wrap(v))
			}
			return wrap(v)
		}
	}
	sv.Static("parse", 2, parse("parse", false))
	sv.Static("parseAll", 2, parse("parseAll", true))
	sv.Method("toString", 0, func(c *Call) js.Value { return Str(valOf(c).String()) })

	// CSSKeywordValue
	kw.Prop("value", func(c *Call) js.Value { return Str(valOf(c).str) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "" {
			c.TypeError("Failed to set the 'value' property on 'CSSKeywordValue': CSSKeywordValue does not support empty strings")
		}
		valOf(c).str = s
	})

	// CSSNumericValue
	nv.Static("parse", 1, func(c *Call) js.Value {
		text := strings.TrimSpace(c.Str(0))
		v, ok := parseCSSNumeric(text)
		if !ok {
			c.DOMError("SyntaxError", "Failed to execute 'parse' on 'CSSNumericValue': Invalid math expression")
		}
		return wrap(v)
	})
	w.installNumericOps(nv, wrap)

	// CSSUnitValue
	uv.Prop("value", func(c *Call) js.Value { return Num(valOf(c).num) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'value' property on 'CSSUnitValue': The provided double value is non-finite.")
		}
		valOf(c).num = f
	})
	uv.Getter("unit", func(c *Call) js.Value { return Str(valOf(c).unit) })

	// CSSUnparsedValue: a value iterator with an indexed getter, whose
	// iteration members are Array.prototype's (WebIDL; Chromium too)
	if ap := w.arrayProto(); ap != nil {
		for _, m := range []string{"entries", "keys", "values", "forEach"} {
			if f, err := ap.Get(w.rt, m); err == nil && f.IsCallable() {
				unp.Proto().DefineDataProperty(m, f, true, true, true)
			}
		}
	}
	unp.Getter("length", func(c *Call) js.Value { return Int(len(valOf(c).parts)) })
	unp.Iterable("values")

	if w.wk != nil || w.doc == nil {
		return // workers have the value classes only
	}

	// StylePropertyMapReadOnly
	sm := w.DefineClass("StylePropertyMapReadOnly", "", nil, 0)
	w.defineShellMembers(w.DefineClass("StylePropertyMap", "StylePropertyMapReadOnly", nil, 0), "append:m1 clear:m0 delete:m1 set:m1")
	mapOf := func(c *Call) *stylePropMap { return HostAs[*stylePropMap](c) }
	// lookup validates a property name and returns its reified value (nil
	// when the element has no computed style or the custom property is
	// not set)
	lookup := func(c *Call, op string) *cssValue {
		m := mapOf(c)
		prop := c.Str(0)
		if !strings.HasPrefix(prop, "--") {
			prop = strings.ToLower(prop)
		}
		if !css.IsKnownProperty(prop) {
			c.TypeError("Failed to execute '%s' on 'StylePropertyMapReadOnly': Invalid propertyName: %s", op, c.Str(0))
		}
		decl := &styleDecl{w: w, el: m.el, computed: true}
		cs := decl.computedStyle()
		if cs == nil {
			return nil
		}
		if strings.HasPrefix(prop, "--") {
			if cs.Custom == nil {
				return nil
			}
			if _, ok := cs.Custom.Get(prop); !ok {
				return nil
			}
		}
		text := typedComputed(decl, cs, prop)
		if text == "" && !strings.HasPrefix(prop, "--") {
			return nil
		}
		return reifyCSS(prop, text)
	}
	entries := func(c *Call) [][2]js.Value {
		m := mapOf(c)
		decl := &styleDecl{w: w, el: m.el, computed: true}
		cs := decl.computedStyle()
		if cs == nil {
			return nil
		}
		var names []string
		names = append(names, computedMapProps()...)
		if cs.Custom != nil {
			custom := cs.Custom.Names()
			sort.Strings(custom)
			names = append(names, custom...)
		}
		es := make([][2]js.Value, 0, len(names))
		for _, p := range names {
			es = append(es, [2]js.Value{Str(p), w.NewArray(wrap(reifyCSS(p, typedComputed(decl, cs, p))))})
		}
		return es
	}
	sm.Getter("size", func(c *Call) js.Value {
		m := mapOf(c)
		decl := &styleDecl{w: w, el: m.el, computed: true}
		cs := decl.computedStyle()
		if cs == nil {
			return Int(0)
		}
		n := len(computedMapProps())
		if cs.Custom != nil {
			n += cs.Custom.Len()
		}
		return Int(n)
	})
	sm.Method("get", 1, func(c *Call) js.Value {
		if v := lookup(c, "get"); v != nil {
			return wrap(v)
		}
		return js.Undefined
	})
	sm.Method("getAll", 1, func(c *Call) js.Value {
		if v := lookup(c, "getAll"); v != nil {
			return w.NewArray(wrap(v))
		}
		return w.NewArray()
	})
	sm.Method("has", 1, func(c *Call) js.Value { return Bool(lookup(c, "has") != nil) })
	smList := w.newListLike(sm, entries)
	smList.define("entries", "forEach", "keys", "values")
	smList.iterable("entries")
}

// typedComputed is the value computedStyleMap() reifies: the computed
// value, not getComputedStyle's resolved value (Chromium: height "auto",
// not the used "20px"); shorthands serialize as in getComputedStyle.
func typedComputed(decl *styleDecl, cs *css.ComputedStyle, prop string) string {
	if css.IsShorthand(prop) {
		return decl.get(prop)
	}
	return cs.GetPropertyValue(prop)
}

// computedStyleMap implements Element.computedStyleMap(): one map per
// element, live.
func (w *Window) computedStyleMap(c *Call) js.Value {
	el := c.Node()
	cl := w.classes["StylePropertyMapReadOnly"]
	if el == nil || cl == nil {
		c.TypeError("Illegal invocation")
	}
	return w.cachedObject(el, "webapi.computedStyleMap", func() js.Value {
		return w.rt.NewHostObject(cl.JS, &stylePropMap{el: el}).Value()
	})
}

// maxUnparsedMembers bounds a CSSUnparsedValue's members.
const maxUnparsedMembers = 1 << 16

// unparsedHooks exposes a CSSUnparsedValue's members as indexed
// properties (getter and setter: an index up to the length).
type unparsedHooks struct{ v *cssValue }

func (h *unparsedHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if i, ok := key.Index(); ok && int(i) < len(h.v.parts) {
		return js.String(h.v.parts[i]), true, nil
	}
	return js.Undefined, false, nil
}

func (h *unparsedHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	i, ok := key.Index()
	if !ok {
		return false, nil
	}
	s, err := rt.ToString(v)
	if err != nil {
		return true, err
	}
	switch {
	case int(i) < len(h.v.parts):
		h.v.parts[i] = s
	case int(i) == len(h.v.parts) && len(h.v.parts) < maxUnparsedMembers:
		h.v.parts = append(h.v.parts, s)
	default:
		return true, rt.NewError(js.RangeError, "Failed to set an indexed property [%d] on 'CSSUnparsedValue': The index provided (%d) is outside the range [0, %d].", i, i, len(h.v.parts))
	}
	return true, nil
}

func (h *unparsedHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if i, ok := key.Index(); ok && int(i) < len(h.v.parts) {
		return true, rt.NewError(js.TypeError, "Failed to delete an indexed property [%d] from 'CSSUnparsedValue': Index property deleter is not supported.", i)
	}
	return false, nil
}

func (h *unparsedHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	keys := make([]js.PropertyKey, len(h.v.parts))
	for i := range h.v.parts {
		keys[i] = js.StrKey(strconv.Itoa(i))
	}
	return keys
}

// arrayProto returns this realm's Array.prototype (nil if unavailable).
func (w *Window) arrayProto() *js.Object {
	a, err := w.global.Get(w.rt, "Array")
	if err != nil || a.Object() == nil {
		return nil
	}
	p, err := a.Object().Get(w.rt, "prototype")
	if err != nil {
		return nil
	}
	return p.Object()
}

// parseCSSValue parses text as a value of prop (CSSStyleValue.parse):
// it must be a valid declaration value on its own.
func parseCSSValue(prop, text string) (*cssValue, bool) {
	t := strings.TrimSpace(text)
	if t == "" || len(t) > 1<<16 || strings.ContainsAny(t, ";{}!") {
		return nil, false
	}
	b := css.ParseDeclarationBlock(prop + ":" + t)
	got := b.GetPropertyValue(prop)
	if got == "" {
		return nil, false
	}
	return reifyCSS(prop, t), true
}

// installNumericOps defines CSSNumericValue's operations, for CSSUnitValue
// operands (the only CSSNumericValue objects here).
func (w *Window) installNumericOps(nv *Class, wrap func(v *cssValue) js.Value) {
	notSupported := func(c *Call, op string) {
		c.DOMError("NotSupportedError", "Failed to execute '"+op+"' on 'CSSNumericValue': Math on values of different units is not supported.")
	}
	// operand converts a CSSNumberish argument
	operand := func(c *Call, op string, x js.Value) *cssValue {
		if o := x.Object(); o != nil {
			if v, ok := o.Host().(*cssValue); ok && v.kind == cssvUnit {
				return v
			}
		} else if x.IsNumber() {
			return &cssValue{kind: cssvUnit, num: x.Float(), unit: "number"}
		}
		c.TypeError("Failed to execute '%s' on 'CSSNumericValue': Failed to convert value to 'CSSNumericValue'.", op)
		return nil
	}
	args := func(c *Call, op string) (*cssValue, []*cssValue) {
		self := HostAs[*cssValue](c)
		var rest []*cssValue
		for i := range c.Args {
			if i >= 1<<16 {
				break
			}
			rest = append(rest, operand(c, op, c.Args[i]))
		}
		return self, rest
	}
	// convert returns v's value in unit (ok false if not convertible)
	convert := func(v *cssValue, unit string) (float64, bool) {
		if v.unit == unit {
			return v.num, true
		}
		a, okA := typedOMCanonical[v.unit]
		b, okB := typedOMCanonical[unit]
		if !okA || !okB || typedOMUnits[v.unit] != typedOMUnits[unit] {
			return 0, false
		}
		return v.num * a / b, true
	}
	sumLike := func(op string, f func(acc, x float64) float64) Fn {
		return func(c *Call) js.Value {
			self, rest := args(c, op)
			acc := self.num
			for _, r := range rest {
				if r.unit != self.unit {
					notSupported(c, op)
				}
				acc = f(acc, r.num)
			}
			return wrap(&cssValue{kind: cssvUnit, num: acc, unit: self.unit})
		}
	}
	prodLike := func(op string, div bool) Fn {
		return func(c *Call) js.Value {
			self, rest := args(c, op)
			acc, unit := self.num, self.unit
			for _, r := range rest {
				switch {
				case r.unit == "number":
					if div {
						if r.num == 0 {
							c.RangeError("Failed to execute 'div' on 'CSSNumericValue': Can't divide-by-zero")
						}
						acc /= r.num
					} else {
						acc *= r.num
					}
				case unit == "number" && !div:
					acc *= r.num
					unit = r.unit
				default:
					notSupported(c, op)
				}
			}
			return wrap(&cssValue{kind: cssvUnit, num: acc, unit: unit})
		}
	}
	nv.Method("add", 0, sumLike("add", func(a, x float64) float64 { return a + x }))
	nv.Method("div", 0, prodLike("div", true))
	nv.Method("equals", 0, func(c *Call) js.Value {
		self := HostAs[*cssValue](c)
		for _, x := range c.Args {
			o := x.Object()
			if o == nil {
				c.TypeError("Failed to execute 'equals' on 'CSSNumericValue': Failed to convert value to 'CSSNumericValue'.")
			}
			v, ok := o.Host().(*cssValue)
			if !ok || v.kind != cssvUnit || v.unit != self.unit || v.num != self.num {
				return Bool(false)
			}
		}
		return Bool(true)
	})
	nv.Method("max", 0, sumLike("max", math.Max))
	nv.Method("min", 0, sumLike("min", math.Min))
	nv.Method("mul", 0, prodLike("mul", false))
	nv.Method("sub", 0, sumLike("sub", func(a, x float64) float64 { return a - x }))
	nv.Method("to", 1, func(c *Call) js.Value {
		self := HostAs[*cssValue](c)
		unit := strings.ToLower(c.Str(0))
		if unit == "%" {
			unit = "percent"
		}
		if _, ok := typedOMUnits[unit]; !ok {
			c.DOMError("SyntaxError", "Failed to execute 'to' on 'CSSNumericValue': Invalid unit for conversion")
		}
		f, ok := convert(self, unit)
		if !ok {
			c.TypeError("Failed to execute 'to' on 'CSSNumericValue': Cannot convert to %s", unit)
		}
		return wrap(&cssValue{kind: cssvUnit, num: f, unit: unit})
	})
	nv.Method("toSum", 0, func(c *Call) js.Value {
		notSupported(c, "toSum")
		return js.Undefined
	})
	nv.Method("type", 0, func(c *Call) js.Value {
		self := HostAs[*cssValue](c)
		o := w.rt.NewObject()
		if cat := typedOMUnits[self.unit]; cat != "" {
			o.DefineDataProperty(cat, Int(1), true, true, true)
		}
		return o.Value()
	})
}

// typedOMReifiedList: see typedOMReified.
const typedOMReifiedList = `accent-color alignment-baseline anchor-name anchor-scope animation-composition animation-delay 
animation-direction animation-duration animation-fill-mode animation-iteration-count animation-name 
animation-play-state animation-timeline animation-timing-function backdrop-filter backface-visibility 
background-attachment background-blend-mode background-clip background-image background-origin 
background-size baseline-shift baseline-source block-size border-block-end-style border-block-end-width 
border-block-start-style border-block-start-width border-bottom-left-radius border-bottom-right-radius 
border-bottom-style border-bottom-width border-collapse border-end-end-radius border-end-start-radius 
border-image-source border-inline-end-style border-inline-end-width border-inline-start-style 
border-inline-start-width border-left-style border-left-width border-right-style border-right-width 
border-shape border-start-end-radius border-start-start-radius border-top-left-radius border-top-right-radius 
border-top-style border-top-width bottom box-shadow box-sizing break-after break-before break-inside 
caption-side caret-animation caret-shape clear clip clip-path clip-rule color-interpolation 
color-interpolation-filters color-rendering column-count column-fill column-gap column-height 
column-rule-break column-rule-inset-cap-end column-rule-inset-cap-start column-rule-inset-junction-end 
column-rule-inset-junction-start column-rule-visibility-items column-span column-width column-wrap contain 
contain-intrinsic-block-size contain-intrinsic-inline-size container-name container-type content-visibility 
counter-increment counter-reset counter-set cursor cx cy d direction display dominant-baseline 
dynamic-range-limit empty-cells field-sizing fill-opacity fill-rule filter flex-basis flex-direction 
flex-grow flex-line-count flex-shrink flex-wrap float flood-opacity font-feature-settings font-kerning 
font-language-override font-optical-sizing font-palette font-size font-size-adjust font-stretch font-style 
font-synthesis-small-caps font-synthesis-style font-synthesis-weight font-variant-alternates 
font-variant-caps font-variant-east-asian font-variant-emoji font-variant-ligatures font-variant-numeric 
font-variant-position font-variation-settings font-weight forced-color-adjust frame-sizing grid-auto-columns 
grid-auto-flow grid-auto-rows grid-column-end grid-column-start grid-row-end grid-row-start 
grid-template-areas grid-template-columns grid-template-rows height hyphens image-rendering inline-size 
inset-block-end inset-block-start inset-inline-end inset-inline-start interactivity interpolate-size 
isolation left letter-spacing line-break line-height list-style-image list-style-position margin-block-end 
margin-block-start margin-bottom margin-inline-end margin-inline-start margin-left margin-right margin-top 
margin-trim marker-end marker-mid marker-start mask-type math-depth math-shift math-style max-block-size 
max-height max-inline-size max-width min-block-size min-height min-inline-size min-width mix-blend-mode 
object-fit object-view-box offset-anchor offset-distance offset-path offset-position opacity order orphans 
outline-offset outline-style outline-width overflow-anchor overflow-wrap overflow-x overflow-y overlay 
overscroll-behavior-x overscroll-behavior-y padding-block-end padding-block-start padding-bottom 
padding-inline-end padding-inline-start padding-left padding-right padding-top paint-order perspective 
pointer-events position position-anchor position-area position-try-fallbacks position-try-order quotes r 
reading-flow reading-order resize right row-gap row-rule-break row-rule-inset-cap-end 
row-rule-inset-cap-start row-rule-inset-junction-end row-rule-inset-junction-start row-rule-visibility-items 
rule-overlap rx ry scroll-axis-lock scroll-behavior scroll-margin-block-end scroll-margin-block-start 
scroll-margin-bottom scroll-margin-inline-end scroll-margin-inline-start scroll-margin-left 
scroll-margin-right scroll-margin-top scroll-marker-group scroll-padding-block-end scroll-padding-block-start 
scroll-padding-bottom scroll-padding-inline-end scroll-padding-inline-start scroll-padding-left 
scroll-padding-right scroll-padding-top scroll-snap-stop scroll-snap-type scroll-target-group 
scrollbar-gutter scrollbar-width shape-image-threshold shape-margin shape-outside shape-rendering 
stop-opacity stroke-dasharray stroke-dashoffset stroke-linecap stroke-linejoin stroke-miterlimit 
stroke-opacity stroke-width tab-size table-layout text-align text-align-last text-anchor text-autospace 
text-box-trim text-combine-upright text-decoration-line text-decoration-skip-ink text-decoration-style 
text-decoration-thickness text-indent text-justify text-orientation text-overflow text-rendering text-shadow 
text-size-adjust text-spacing-trim text-transform text-underline-offset text-underline-position 
text-wrap-mode text-wrap-style timeline-trigger-source top touch-action transform transform-box 
transform-style transition-behavior transition-delay transition-duration transition-property 
transition-timing-function trigger-scope unicode-bidi user-select vector-effect vertical-align 
view-transition-class view-transition-group view-transition-name view-transition-scope visibility 
white-space-collapse widows width will-change word-break word-spacing writing-mode x y z-index`
