package webapi

import (
	"math"
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// Reflect defines reflected content attributes on an element class.
// Each spec is "idlName[=attr][:kind[:args...]]":
//
//	title                        DOMString
//	border:lnull                 DOMString, [LegacyNullToEmptyString]
//	nonce:nonce                  [CryptographicNonce] slot (setter leaves the attribute)
//	formAction=formaction:formurl  URL, document URL when missing or empty
//	htmlFor=for                  DOMString reflecting "for"
//	href:url                     URL resolved against the base URL
//	hidden:bool                  boolean attribute
//	start:long:1                 long with default
//	maxLength=maxlength:longnn:-1  long limited to non-negative (IndexSizeError)
//	hspace:ulong:0               unsigned long
//	size:ulongpos:20             unsigned long limited to > 0
//	cols:ulongfb:20              unsigned long limited to > 0 with fallback
//	colSpan:ulongclamp:1:1:1000  unsigned long clamped to [min,max]
//	value:double:0               double
//	type:enum:a|b|c:missing:invalid  enumerated (limited to known values)
//	crossOrigin:nenum:a|b::inv   nullable enumerated (missing → null)
//	relList=rel:tokens           DOMTokenList ([PutForwards=value])
func (cl *Class) Reflect(specs ...string) *Class {
	for _, s := range specs {
		cl.reflectOne(s)
	}
	return cl
}

func (cl *Class) reflectOne(spec string) {
	w := cl.W
	parts := strings.Split(spec, ":")
	name := parts[0]
	attr := strings.ToLower(name)
	if i := strings.IndexByte(name, '='); i >= 0 {
		name, attr = name[:i], name[i+1:]
	}
	kind := ""
	if len(parts) > 1 {
		kind = parts[1]
	}
	arg := func(i int) string {
		if i+2 < len(parts) {
			return parts[i+2]
		}
		return ""
	}
	el := func(c *Call) *dom.Node { return c.Node() }
	switch kind {
	case "":
		cl.Prop(name, func(c *Call) js.Value { return Str(el(c).GetAttr(attr)) },
			func(c *Call, v js.Value) { c.Check(el(c).SetAttributeChecked(attr, w.toStr(v))) })
	case "lnull":
		cl.Prop(name, func(c *Call) js.Value { return Str(el(c).GetAttr(attr)) },
			func(c *Call, v js.Value) {
				s := ""
				if !v.IsNull() {
					s = w.toStr(v)
				}
				c.Check(el(c).SetAttributeChecked(attr, s))
			})
	case "nonce":
		// HTML 2.6.x "nonce attributes": the IDL attribute reads and writes
		// the element's [[CryptographicNonce]] slot; a content attribute
		// change resets it (attrChanged), an IDL write leaves the attribute.
		cl.Prop(name, func(c *Call) js.Value {
			n := el(c)
			if s, ok := n.UserData(nonceSlotKey).(*string); ok && s != nil {
				return Str(*s)
			}
			return Str(n.GetAttr(attr))
		}, func(c *Call, v js.Value) {
			s := w.toStr(v)
			el(c).SetUserData(nonceSlotKey, &s)
		})
	case "url", "formurl":
		form := kind == "formurl"
		cl.Prop(name, func(c *Call) js.Value {
			n := el(c)
			if form && n.GetAttr(attr) == "" {
				if n.OwnerDocument != nil {
					return Str(n.OwnerDocument.URL)
				}
				return Str("")
			}
			return Str(w.reflectURL(n, attr))
		}, func(c *Call, v js.Value) { el(c).SetAttribute(attr, w.toStr(v)) })
	case "bool":
		cl.Prop(name, func(c *Call) js.Value { return Bool(el(c).HasAttribute(attr)) },
			func(c *Call, v js.Value) { el(c).SetBoolAttr(attr, c.RT.ToBoolean(v)) })
	case "long", "longnn":
		def, _ := strconv.Atoi(arg(0))
		nn := kind == "longnn"
		cl.Prop(name, func(c *Call) js.Value {
			v, ok := el(c).GetAttribute(attr)
			if !ok {
				return Int(def)
			}
			n, ok := parseHTMLInt(v)
			if !ok || n < math.MinInt32 || n > math.MaxInt32 || (nn && n < 0) {
				return Int(def)
			}
			return Int(int(n))
		}, func(c *Call, v js.Value) {
			n := toInt32(w.toNum(v))
			if nn && n < 0 {
				c.DOMError("IndexSizeError", "The value provided is negative.")
			}
			el(c).SetAttribute(attr, strconv.Itoa(int(n)))
		})
	case "ulong", "ulongpos", "ulongfb", "ulongclamp":
		def, _ := strconv.Atoi(arg(0))
		lo, hi := 0, math.MaxInt32
		if kind == "ulongpos" || kind == "ulongfb" {
			lo = 1
		}
		if kind == "ulongclamp" {
			lo, _ = strconv.Atoi(arg(1))
			hi, _ = strconv.Atoi(arg(2))
		}
		cl.Prop(name, func(c *Call) js.Value {
			v, ok := el(c).GetAttribute(attr)
			if !ok {
				return Int(def)
			}
			n, ok := parseHTMLInt(v)
			if ok && n > math.MaxInt32 && kind == "ulongclamp" {
				return Int(hi) // parsed, above max: clamped
			}
			if !ok || n < 0 || n > math.MaxInt32 {
				return Int(def)
			}
			if kind == "ulongclamp" {
				if n < int64(lo) {
					if lo == 0 {
						return Int(0)
					}
					return Int(def)
				}
				if n > int64(hi) {
					return Int(hi)
				}
				return Int(int(n))
			}
			if n < int64(lo) {
				return Int(def)
			}
			return Int(int(n))
		}, func(c *Call, v js.Value) {
			n := toUint32(w.toNum(v))
			if kind == "ulongpos" && n == 0 {
				c.DOMError("IndexSizeError", "The value provided is 0, which is an invalid size.")
			}
			if kind == "ulongfb" && n == 0 {
				n = uint32(def)
			}
			if n > math.MaxInt32 {
				n = uint32(def)
			}
			el(c).SetAttribute(attr, strconv.FormatUint(uint64(n), 10))
		})
	case "double":
		def, _ := strconv.ParseFloat(arg(0), 64)
		cl.Prop(name, func(c *Call) js.Value {
			v, ok := el(c).GetAttribute(attr)
			if !ok {
				return Num(def)
			}
			f, ok := parseHTMLFloat(v)
			if !ok {
				return Num(def)
			}
			return Num(f)
		}, func(c *Call, v js.Value) {
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("The provided double value is non-finite.")
			}
			el(c).SetAttribute(attr, formatJSNumber(f))
		})
	case "enum", "nenum":
		values := strings.Split(arg(0), "|")
		missing, invalid := arg(1), arg(2)
		nullable := kind == "nenum"
		cl.Prop(name, func(c *Call) js.Value {
			v, ok := el(c).GetAttribute(attr)
			if !ok {
				if nullable {
					return js.Null
				}
				return Str(missing)
			}
			lv := dom.ASCIILower(v)
			for _, k := range values {
				if lv == k {
					return Str(k)
				}
			}
			if nullable && v == "" && invalid != "" {
				return Str(invalid)
			}
			return Str(invalid)
		}, func(c *Call, v js.Value) {
			if nullable && v.IsNullish() { // DOMString?: undefined converts to null
				el(c).RemoveAttribute(attr)
				return
			}
			el(c).SetAttribute(attr, w.toStr(v))
		})
	case "tokens":
		cl.PutForwards(name, func(c *Call) js.Value { return w.tokenList(el(c), attr) }, "value")
	default:
		panic("webapi: bad reflect kind " + spec)
	}
}

// nonceSlotKey is the dom user-data key of an element's
// [[CryptographicNonce]] slot once script set the nonce IDL attribute.
const nonceSlotKey = "webapi.nonce"

// nodeBaseURL returns n's base URL (cached for the window's document).
func (w *Window) nodeBaseURL(n *dom.Node) string {
	if n.OwnerDocument != nil && n.OwnerDocument != w.doc {
		return n.BaseURI()
	}
	return w.baseURL().String()
}

// reflectURL implements the URL reflection getter.
func (w *Window) reflectURL(n *dom.Node, attr string) string {
	v, ok := n.GetAttribute(attr)
	if !ok {
		return ""
	}
	rec, err := netload.ResolveRecord(w.nodeDocBase(n), v, nodeDocEncoding(n))
	if err != nil {
		return v
	}
	return rec.String()
}

// nodeDocBase is the base URL of n's node document.
func (w *Window) nodeDocBase(n *dom.Node) *url.URL {
	base := w.baseURL()
	if n.OwnerDocument != nil && n.OwnerDocument != w.doc {
		if b := n.OwnerDocument.BaseURL(); b != nil {
			base = b
		}
	}
	return base
}

// parseHTMLInt implements the HTML rules for parsing integers.
func parseHTMLInt(s string) (int64, bool) {
	i := 0
	for i < len(s) && isHTMLSpace(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		neg = s[i] == '-'
		i++
	}
	start := i
	var n int64
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		if n < 1<<40 {
			n = n*10 + int64(s[i]-'0')
		}
		i++
	}
	if i == start {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

// parseHTMLFloat implements the rules for parsing floating-point numbers.
func parseHTMLFloat(s string) (float64, bool) {
	i := 0
	for i < len(s) && isHTMLSpace(s[i]) {
		i++
	}
	j := i
	if j < len(s) && (s[j] == '-' || s[j] == '+') {
		j++
	}
	digits := false
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
		digits = true
	}
	if j < len(s) && s[j] == '.' {
		k := j + 1
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
			digits = true
		}
		j = k
	}
	if !digits {
		return 0, false
	}
	if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < len(s) && (s[k] == '-' || s[k] == '+') {
			k++
		}
		if k < len(s) && s[k] >= '0' && s[k] <= '9' {
			for k < len(s) && s[k] >= '0' && s[k] <= '9' {
				k++
			}
			j = k
		}
	}
	f, err := strconv.ParseFloat(s[i:j], 64)
	if err != nil || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func isHTMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// formatJSNumber formats like Number.prototype.toString.
func formatJSNumber(f float64) string {
	if f == 0 {
		return "0" // ToString(-0) is "0"
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if strings.Contains(s, "e") {
		// JS style: 1e+21, 1.5e-7
		mant, exp, _ := strings.Cut(s, "e")
		if exp[0] != '-' && exp[0] != '+' {
			exp = "+" + exp
		}
		exp = strings.Replace(strings.Replace(exp, "+0", "+", 1), "-0", "-", 1)
		return mant + "e" + exp
	}
	return s
}
