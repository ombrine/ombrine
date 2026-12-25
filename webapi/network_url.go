package webapi

// URL and URLSearchParams.

import (
	"sort"
	"unicode/utf16"

	"browser/internal/whatwgurl"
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

// update implements the URLSearchParams "update" steps. It reports
// false, leaving the URL as it was, when the new query would make the
// URL longer than the URL parser accepts (whatwgurl.MaxInput): the href
// must always parse again.
func (sp *searchParams) update() bool {
	if sp.url == nil {
		n := 0
		for _, kv := range sp.list {
			n += len(kv.name) + len(kv.value) + 2
			if n > whatwgurl.MaxInput {
				return false
			}
		}
		return true
	}
	s := serializeURLEncoded(sp.list)
	r := sp.url.rec
	if len(s) > whatwgurl.MaxInput || len(r.Serialize(false))-len(r.Query)+len(s) > whatwgurl.MaxInput {
		return false
	}
	r.Query, r.HasQuery = s, s != ""
	return true
}

// sortByName stably sorts pairs by name in UTF-16 code unit order,
// encoding each name once.
func sortByName(list []kvPair) {
	type keyed struct {
		key []uint16
		kv  kvPair
	}
	ks := make([]keyed, len(list))
	for i, kv := range list {
		ks[i] = keyed{utf16.Encode([]rune(kv.name)), kv}
	}
	sort.SliceStable(ks, func(i, j int) bool {
		a, b := ks[i].key, ks[j].key
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return len(a) < len(b)
	})
	for i := range ks {
		list[i] = ks[i].kv
	}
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
	if h.rec.HasQuery {
		h.query.list = parseURLEncoded(h.rec.Query)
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
	// record<ByteString/USVString, ...>: own enumerable string keys, read
	// by their original key; a key repeated after USVString conversion
	// (lone surrogates become U+FFFD) keeps its first position and takes
	// the last value.
	keys, err := o.EnumerableOwnKeys(c.RT)
	c.Check(err)
	idx := map[string]int{}
	for _, k := range keys {
		v, err := o.GetKey(c.RT, k)
		c.Check(err)
		name, val := k.String(), c.W.toStr(v)
		if i, ok := idx[name]; ok {
			out[i].value = val
			continue
		}
		idx[name] = len(out)
		out = append(out, kvPair{name, val})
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
	if w.wk == nil {
		// [LegacyWindowAlias=webkitURL]
		w.global.DefineDataProperty("webkitURL", u.Ctor().Value(), true, false, true)
	}
	uh := func(c *Call) *urlHost { return HostAs[*urlHost](c) }
	str := func(f func(r *urlRec) string) Fn {
		return func(c *Call) js.Value { return Str(f(uh(c).rec)) }
	}
	set := func(f func(r *urlRec, v string)) SetFn {
		return func(c *Call, v js.Value) { f(uh(c).rec, w.toStr(v)) }
	}
	u.Prop("href", str(func(r *urlRec) string { return r.String() }), func(c *Call, v js.Value) {
		h := uh(c)
		rec, ok := parseURL(w.toStr(v), nil)
		if !ok {
			c.TypeError("Failed to set the 'href' property on 'URL': Invalid URL")
		}
		h.rec = rec
		h.query.list = nil
		if rec.HasQuery {
			h.query.list = parseURLEncoded(rec.Query)
		}
	})
	u.Getter("origin", str(func(r *urlRec) string { return w.urlOrigin(r) }))
	u.Prop("protocol", str((*urlRec).Protocol), set((*urlRec).SetProtocol))
	u.Prop("username", str(func(r *urlRec) string { return r.Username }), set((*urlRec).SetUsername))
	u.Prop("password", str(func(r *urlRec) string { return r.Password }), set((*urlRec).SetPassword))
	u.Prop("host", str((*urlRec).HostPort), set((*urlRec).SetHost))
	u.Prop("hostname", str((*urlRec).Hostname), set((*urlRec).SetHostname))
	u.Prop("port", str((*urlRec).PortString), set((*urlRec).SetPort))
	u.Prop("pathname", str((*urlRec).PathString), set((*urlRec).SetPathname))
	u.Prop("search", str((*urlRec).Search), func(c *Call, v js.Value) {
		h := uh(c)
		h.query.list = parseURLEncoded(h.rec.SetSearch(w.toStr(v), nil))
	})
	u.Getter("searchParams", func(c *Call) js.Value { return uh(c).qobj.Value() })
	u.Prop("hash", str((*urlRec).Hash), set((*urlRec).SetHash))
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
		if o := c.Arg(0).Object(); o != nil {
			if ms, ok := o.Host().(*mediaSource); ok {
				return Str(w.registerMediaSourceURL(ms)) // media_mse.go
			}
		}
		b, ok := blobOf(c.Arg(0))
		if !ok {
			c.TypeError("Failed to execute 'createObjectURL' on 'URL': Overload resolution failed.")
		}
		s, err := w.registerBlobURL(b)
		c.Check(err)
		return Str(s)
	})
	u.Static("revokeObjectURL", 1, func(c *Call) js.Value {
		c.Need(1)
		w.revokeObjectURL(c.Str(0)) // network_blob.go: the caller's storage identity (FF-1, FF-2)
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
		if !h.update() {
			c.RangeError("URL too long")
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
		if !h.update() {
			h.list[len(h.list)-1] = kvPair{}
			h.list = h.list[:len(h.list)-1]
			c.RangeError("URL too long")
		}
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
		old := append([]kvPair(nil), h.list...)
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
			if len(h.list) >= maxParamPairs {
				h.list = old
				c.RangeError("too many parameters")
			}
			h.list = append(h.list, kvPair{name, val})
		}
		if !h.update() {
			h.list = old
			c.RangeError("URL too long")
		}
		return js.Undefined
	})
	sp.Method("sort", 0, func(c *Call) js.Value {
		h := sph(c)
		sortByName(h.list)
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
