package webapi

// URL and URLSearchParams.

import (
	"sort"
	"unicode/utf16"

	"browser/js"
)

// urlHost is the host of a JS URL object.
type urlHost struct {
	rec   *urlRec
	query *searchParams
	qobj  *js.Object
}

// searchParams is the host of a URLSearchParams object.
type searchParams struct {
	list []kvPair
	url  *urlHost // associated URL (nil if none)
}

// update implements the URLSearchParams "update" steps.
func (sp *searchParams) update() {
	if sp.url == nil {
		return
	}
	s := serializeURLEncoded(sp.list)
	if s == "" {
		sp.url.rec.query, sp.url.rec.hasQuery = "", false
		sp.url.rec.stripTrailingSpacesFromOpaquePath()
	} else {
		sp.url.rec.query, sp.url.rec.hasQuery = s, true
	}
}

// utf16Less compares strings by UTF-16 code units.
func utf16Less(a, b string) bool {
	ua, ub := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

// maxParamPairs bounds URLSearchParams / Headers / FormData list sizes
// created from script-supplied sequences.
const maxParamPairs = 1 << 20

func (w *Window) newURLObject(rec *urlRec) js.Value {
	h := &urlHost{rec: rec}
	o := w.rt.NewHostObject(w.classes["URL"].JS, h)
	w.initURLHost(h)
	return o.Value()
}

func (w *Window) initURLHost(h *urlHost) {
	h.query = &searchParams{url: h}
	if h.rec.hasQuery {
		h.query.list = parseURLEncoded(h.rec.query)
	}
	h.qobj = w.rt.NewHostObject(w.classes["URLSearchParams"].JS, h.query)
}

// pairsFromInit converts a URLSearchParams/Headers style init value
// (sequence of pairs or record) to a list. ok=false if v is not an object.
func (c *Call) pairsFromInit(v js.Value, what string) ([]kvPair, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	if sp, ok := o.Host().(*searchParams); ok {
		return append([]kvPair(nil), sp.list...), true
	}
	it, err := o.GetKey(c.RT, js.SymKey(js.SymIterator))
	c.Check(err)
	var out []kvPair
	if !it.IsNullish() {
		if !it.IsCallable() {
			c.TypeError("The provided value is not iterable.")
		}
		c.iterate(v, maxParamPairs, func(x js.Value) {
			if !x.IsObject() {
				c.TypeError("The provided value cannot be converted to a sequence.")
			}
			pair := c.Sequence(x)
			if len(pair) != 2 {
				c.TypeError("%s pair must contain exactly two items", what)
			}
			out = append(out, kvPair{c.W.toStr(pair[0]), c.W.toStr(pair[1])})
		})
		return out, true
	}
	keys, err := o.Keys(c.RT)
	c.Check(err)
	for _, k := range keys {
		out = append(out, kvPair{k, c.W.toStr(c.Get(o, k))})
	}
	return out, true
}

func (w *Window) installURL() {
	u := w.DefineClass("URL", "", func(c *Call) js.Value {
		c.Need(1)
		in := c.Str(0)
		rec, ok := parseURLWithBase(in, c.StrOr(1, ""), c.Has(1))
		if !ok {
			c.TypeError("Failed to construct 'URL': Invalid URL")
		}
		h := &urlHost{rec: rec}
		c.This.Object().SetHost(h)
		w.initURLHost(h)
		return js.Undefined
	}, 1)
	uh := func(c *Call) *urlHost { return HostAs[*urlHost](c) }
	str := func(f func(r *urlRec) string) Fn {
		return func(c *Call) js.Value { return Str(f(uh(c).rec)) }
	}
	u.Prop("href", str(func(r *urlRec) string { return r.String() }), func(c *Call, v js.Value) {
		h := uh(c)
		rec, ok := parseURL(w.toStr(v), nil)
		if !ok {
			c.TypeError("Failed to set the 'href' property on 'URL': Invalid URL")
		}
		h.rec = rec
		h.query.list = nil
		if rec.hasQuery {
			h.query.list = parseURLEncoded(rec.query)
		}
	})
	u.Getter("origin", str(func(r *urlRec) string { return r.origin() }))
	u.Prop("protocol", str(func(r *urlRec) string { return r.scheme + ":" }), func(c *Call, v js.Value) {
		h := uh(c)
		basicParse(w.toStr(v)+":", nil, h.rec, stSchemeStart)
	})
	u.Prop("username", str(func(r *urlRec) string { return r.username }), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.cannotHaveCredentials() {
			return
		}
		r.username = pctEncodeString(w.toStr(v), inUserinfoSet)
	})
	u.Prop("password", str(func(r *urlRec) string { return r.password }), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.cannotHaveCredentials() {
			return
		}
		r.password = pctEncodeString(w.toStr(v), inUserinfoSet)
	})
	u.Prop("host", str(func(r *urlRec) string { return r.hostPort() }), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.opaque {
			return
		}
		setURLComponent(r, w.toStr(v), stHost)
	})
	u.Prop("hostname", str(func(r *urlRec) string { return r.host }), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.opaque {
			return
		}
		setURLComponent(r, w.toStr(v), stHostname)
	})
	u.Prop("port", str(func(r *urlRec) string {
		if r.port < 0 {
			return ""
		}
		return itoa(r.port)
	}), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.cannotHaveCredentials() {
			return
		}
		s := w.toStr(v)
		if s == "" {
			r.port = -1
			return
		}
		setURLComponent(r, s, stPort)
	})
	u.Prop("pathname", str(func(r *urlRec) string { return r.pathString() }), func(c *Call, v js.Value) {
		r := uh(c).rec
		if r.opaque {
			return
		}
		r.path = nil
		setURLComponent(r, w.toStr(v), stPathStart)
	})
	u.Prop("search", str(func(r *urlRec) string {
		if !r.hasQuery || r.query == "" {
			return ""
		}
		return "?" + r.query
	}), func(c *Call, v js.Value) {
		h := uh(c)
		r := h.rec
		s := w.toStr(v)
		if s == "" {
			r.query, r.hasQuery = "", false
			h.query.list = nil
			r.stripTrailingSpacesFromOpaquePath()
			return
		}
		if s[0] == '?' {
			s = s[1:]
		}
		r.query, r.hasQuery = "", true
		setURLComponent(r, s, stQuery)
		h.query.list = parseURLEncoded(s)
	})
	u.Getter("searchParams", func(c *Call) js.Value { return uh(c).qobj.Value() })
	u.Prop("hash", str(func(r *urlRec) string {
		if !r.hasFrag || r.frag == "" {
			return ""
		}
		return "#" + r.frag
	}), func(c *Call, v js.Value) {
		r := uh(c).rec
		s := w.toStr(v)
		if s == "" {
			r.frag, r.hasFrag = "", false
			r.stripTrailingSpacesFromOpaquePath()
			return
		}
		if s[0] == '#' {
			s = s[1:]
		}
		r.frag, r.hasFrag = "", true
		setURLComponent(r, s, stFragment)
	})
	u.Method("toString", 0, str(func(r *urlRec) string { return r.String() }))
	u.Method("toJSON", 0, str(func(r *urlRec) string { return r.String() }))
	u.Static("canParse", 1, func(c *Call) js.Value {
		c.Need(1)
		_, ok := parseURLWithBase(c.Str(0), c.StrOr(1, ""), c.Has(1))
		return Bool(ok)
	})
	u.Static("parse", 1, func(c *Call) js.Value {
		c.Need(1)
		rec, ok := parseURLWithBase(c.Str(0), c.StrOr(1, ""), c.Has(1))
		if !ok {
			return js.Null
		}
		return w.newURLObject(rec)
	})
	u.Static("createObjectURL", 1, func(c *Call) js.Value {
		c.Need(1)
		b, ok := ArgHost[*blobData](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'createObjectURL' on 'URL': Overload resolution failed.")
		}
		s, err := w.registerBlobURL(b)
		c.Check(err)
		return Str(s)
	})
	u.Static("revokeObjectURL", 1, func(c *Call) js.Value {
		c.Need(1)
		w.revokeBlobURL(c.Str(0))
		return js.Undefined
	})

	// URLSearchParams
	sp := w.DefineClass("URLSearchParams", "", func(c *Call) js.Value {
		h := &searchParams{}
		v := c.Arg(0)
		if list, ok := c.pairsFromInit(v, "URLSearchParams"); ok {
			h.list = list
		} else if !v.IsUndefined() {
			s := w.toStr(v)
			if len(s) > 0 && s[0] == '?' {
				s = s[1:]
			}
			h.list = parseURLEncoded(s)
		}
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 0)
	sph := func(c *Call) *searchParams { return HostAs[*searchParams](c) }
	sp.Getter("size", func(c *Call) js.Value { return Int(len(sph(c).list)) })
	sp.Method("append", 2, func(c *Call) js.Value {
		c.Need(2)
		h := sph(c)
		if len(h.list) >= maxParamPairs {
			c.RangeError("too many parameters")
		}
		h.list = append(h.list, kvPair{c.Str(0), c.Str(1)})
		h.update()
		return js.Undefined
	})
	sp.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		h := sph(c)
		name := c.Str(0)
		hasV := c.Has(1)
		val := ""
		if hasV {
			val = c.Str(1)
		}
		out := h.list[:0]
		for _, kv := range h.list {
			if kv.name == name && (!hasV || kv.value == val) {
				continue
			}
			out = append(out, kv)
		}
		h.list = out
		h.update()
		return js.Undefined
	})
	sp.Method("get", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		for _, kv := range sph(c).list {
			if kv.name == name {
				return Str(kv.value)
			}
		}
		return js.Null
	})
	sp.Method("getAll", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		var out []string
		for _, kv := range sph(c).list {
			if kv.name == name {
				out = append(out, kv.value)
			}
		}
		return w.StrArray(out)
	})
	sp.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		hasV := c.Has(1)
		val := ""
		if hasV {
			val = c.Str(1)
		}
		for _, kv := range sph(c).list {
			if kv.name == name && (!hasV || kv.value == val) {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	sp.Method("set", 2, func(c *Call) js.Value {
		c.Need(2)
		h := sph(c)
		name, val := c.Str(0), c.Str(1)
		found := false
		out := h.list[:0]
		for _, kv := range h.list {
			if kv.name == name {
				if found {
					continue
				}
				found = true
				kv.value = val
			}
			out = append(out, kv)
		}
		h.list = out
		if !found {
			h.list = append(h.list, kvPair{name, val})
		}
		h.update()
		return js.Undefined
	})
	sp.Method("sort", 0, func(c *Call) js.Value {
		h := sph(c)
		sort.SliceStable(h.list, func(i, j int) bool { return utf16Less(h.list[i].name, h.list[j].name) })
		h.update()
		return js.Undefined
	})
	sp.Method("toString", 0, func(c *Call) js.Value { return Str(serializeURLEncoded(sph(c).list)) })
	sp.Method("forEach", 1, func(c *Call) js.Value {
		h := sph(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		for i := 0; i < len(h.list); i++ {
			kv := h.list[i]
			c.Call(fn, c.Arg(1), Str(kv.value), Str(kv.name), c.This)
		}
		return js.Undefined
	})
	// live pair iterators (WebIDL): each next() reads the current list
	mkIt, _ := w.rt.Call(w.helper("pairIteratorProto"), js.Undefined, Str("URLSearchParams"))
	spIter := func(kind int) Fn {
		return func(c *Call) js.Value {
			h := sph(c)
			at := w.Func("", 1, func(c *Call) js.Value {
				i := int(c.Arg(0).Float())
				if i < 0 || i >= len(h.list) {
					return js.Undefined
				}
				return w.NewArray(Str(h.list[i].name), Str(h.list[i].value))
			})
			return c.Call(mkIt, js.Undefined, at.Value(), Int(kind))
		}
	}
	sp.Method("entries", 0, spIter(2))
	sp.Method("keys", 0, spIter(0))
	sp.Method("values", 0, spIter(1))
	sp.Iterable("entries")
}

// pairIterators defines entries/keys/values over a snapshot of pairs.
func (w *Window) pairIterators(cl *Class, list func(c *Call) []kvPair) {
	mk := func(kind int) Fn {
		return func(c *Call) js.Value {
			l := list(c)
			vals := make([]js.Value, len(l))
			for i, kv := range l {
				vals[i] = w.NewArray(Str(kv.name), Str(kv.value))
			}
			return c.Call(w.helper("makeIterator"), js.Undefined, w.NewArray(vals...), Int(kind))
		}
	}
	cl.Method("entries", 0, mk(2))
	cl.Method("keys", 0, mk(0))
	cl.Method("values", 0, mk(1))
}

// setURLComponent runs the basic URL parser in place with a state
// override (failures keep partial updates, as specified).
func setURLComponent(r *urlRec, s string, st urlState) {
	basicParse(s, nil, r, st)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}
