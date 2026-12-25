package webapi

// Headers (Fetch Standard header lists and guards).

import (
	"net/http"
	"sort"
	"strings"

	"browser/js"
	"browser/netload"
)

const (
	guardNone = iota
	guardRequest
	guardRequestNoCORS
	guardResponse
	guardImmutable
)

// headers is the host of Headers objects. Names are stored lowercase;
// names and values are byte strings.
type headers struct {
	list  []kvPair
	guard int
}

func isTokenByte(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isTokenByte(s[i]) {
			return false
		}
	}
	return true
}

func trimHTTPWS(s string) string { return strings.Trim(s, " \t\r\n") }

func validHeaderValue(v string) bool {
	return !strings.ContainsAny(v, "\x00\r\n")
}

func isCORSUnsafeByte(c byte) bool {
	return (c < 0x20 && c != '\t') || c == 0x7f || strings.IndexByte("\"():<>?@[\\]{}", c) >= 0
}

// isCORSSafelistedRequestHeader implements the Fetch definition.
func isCORSSafelistedRequestHeader(name, value string) bool {
	if len(value) > 128 {
		return false
	}
	switch strings.ToLower(name) {
	case "accept":
		for i := 0; i < len(value); i++ {
			if isCORSUnsafeByte(value[i]) {
				return false
			}
		}
		return true
	case "accept-language", "content-language":
		for i := 0; i < len(value); i++ {
			c := value[i]
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.IndexByte(" *,-.;=", c) >= 0) {
				return false
			}
		}
		return true
	case "content-type":
		for i := 0; i < len(value); i++ {
			if isCORSUnsafeByte(value[i]) {
				return false
			}
		}
		m, ok := netload.ParseMIMEType(value)
		if !ok {
			return false
		}
		switch m.Essence() {
		case "application/x-www-form-urlencoded", "multipart/form-data", "text/plain":
			return true
		}
		return false
	case "range":
		v := strings.TrimPrefix(value, "bytes=")
		if v == value {
			return false
		}
		i := strings.IndexByte(v, '-')
		if i <= 0 {
			return false
		}
		for _, part := range []string{v[:i], v[i+1:]} {
			for j := 0; j < len(part); j++ {
				if part[j] < '0' || part[j] > '9' {
					return false
				}
			}
		}
		return true
	}
	return false
}

func isNoCORSSafelistedName(name string) bool {
	switch strings.ToLower(name) {
	case "accept", "accept-language", "content-language", "content-type":
		return true
	}
	return false
}

// isForbiddenRequestHeader adds the method-override check to netload's
// forbidden request-header list.
func isForbiddenRequestHeader(name, value string) bool {
	if netload.IsForbiddenRequestHeader(name) {
		return true
	}
	switch strings.ToLower(name) {
	case "x-http-method", "x-http-method-override", "x-method-override":
		for _, m := range strings.Split(value, ",") {
			switch strings.ToUpper(trimHTTPWS(m)) {
			case "CONNECT", "TRACE", "TRACK":
				return true
			}
		}
	}
	return false
}

func isForbiddenResponseHeader(name string) bool {
	n := strings.ToLower(name)
	return n == "set-cookie" || n == "set-cookie2"
}

func (h *headers) getRaw(name string) (string, bool) {
	name = strings.ToLower(name)
	var vals []string
	for _, kv := range h.list {
		if kv.name == name {
			vals = append(vals, kv.value)
		}
	}
	if vals == nil {
		return "", false
	}
	return strings.Join(vals, ", "), true
}

func (h *headers) has(name string) bool {
	name = strings.ToLower(name)
	for _, kv := range h.list {
		if kv.name == name {
			return true
		}
	}
	return false
}

func (h *headers) del(name string) {
	name = strings.ToLower(name)
	out := h.list[:0]
	for _, kv := range h.list {
		if kv.name != name {
			out = append(out, kv)
		}
	}
	h.list = out
}

// rawSet replaces all values of name (no validation).
func (h *headers) rawSet(name, value string) {
	name = strings.ToLower(name)
	found := false
	out := h.list[:0]
	for _, kv := range h.list {
		if kv.name == name {
			if found {
				continue
			}
			found = true
			kv.value = value
		}
		out = append(out, kv)
	}
	h.list = out
	if !found {
		h.list = append(h.list, kvPair{name, value})
	}
}

// validate checks name/value and the guard. skip=true means the
// operation is silently ignored.
func (h *headers) validate(name, value string) (skip bool, err error) {
	if !isToken(name) {
		return false, TypeErr("Invalid name")
	}
	if !validHeaderValue(value) {
		return false, TypeErr("Invalid value")
	}
	switch h.guard {
	case guardImmutable:
		return false, TypeErr("Headers are immutable")
	case guardRequest:
		if isForbiddenRequestHeader(name, value) {
			return true, nil
		}
	case guardResponse:
		if isForbiddenResponseHeader(name) {
			return true, nil
		}
	}
	return false, nil
}

// maxHeaderBytes bounds the total name+value bytes held in one Headers or
// XMLHttpRequest header list.
const maxHeaderBytes = 512 << 10

func (h *headers) totalBytes() int {
	n := 0
	for _, kv := range h.list {
		n += len(kv.name) + len(kv.value)
	}
	return n
}

// add implements Headers append.
func (h *headers) add(name, value string) error {
	value = trimHTTPWS(value)
	skip, err := h.validate(name, value)
	if err != nil || skip {
		return err
	}
	if h.guard == guardRequestNoCORS {
		tmp := value
		if old, ok := h.getRaw(name); ok {
			tmp = old + ", " + value
		}
		if !isNoCORSSafelistedName(name) || !isCORSSafelistedRequestHeader(name, tmp) {
			return nil
		}
	}
	if len(h.list) >= maxParamPairs || h.totalBytes()+len(name)+len(value) > maxHeaderBytes {
		return RangeErr("too many headers")
	}
	h.list = append(h.list, kvPair{strings.ToLower(name), value})
	if h.guard == guardRequestNoCORS {
		h.removePrivilegedNoCORS()
	}
	return nil
}

func (h *headers) set(name, value string) error {
	value = trimHTTPWS(value)
	skip, err := h.validate(name, value)
	if err != nil || skip {
		return err
	}
	if h.guard == guardRequestNoCORS && (!isNoCORSSafelistedName(name) || !isCORSSafelistedRequestHeader(name, value)) {
		return nil
	}
	low := strings.ToLower(name)
	existing := 0
	for _, kv := range h.list {
		if kv.name == low {
			existing += len(kv.name) + len(kv.value)
		}
	}
	if (existing == 0 && len(h.list) >= maxParamPairs) || h.totalBytes()-existing+len(low)+len(value) > maxHeaderBytes {
		return RangeErr("too many headers")
	}
	h.rawSet(name, value)
	if h.guard == guardRequestNoCORS {
		h.removePrivilegedNoCORS()
	}
	return nil
}

func (h *headers) remove(name string) error {
	skip, err := h.validate(name, "")
	if err != nil || skip {
		return err
	}
	if h.guard == guardRequestNoCORS && !isNoCORSSafelistedName(name) && !strings.EqualFold(name, "range") {
		return nil
	}
	h.del(name)
	if h.guard == guardRequestNoCORS {
		h.removePrivilegedNoCORS()
	}
	return nil
}

func (h *headers) removePrivilegedNoCORS() { h.del("range") }

// sorted implements "sort and combine".
func (h *headers) sorted() []kvPair {
	names := map[string]bool{}
	var order []string
	for _, kv := range h.list {
		if !names[kv.name] {
			names[kv.name] = true
			order = append(order, kv.name)
		}
	}
	sort.Strings(order)
	var out []kvPair
	for _, n := range order {
		if n == "set-cookie" {
			for _, kv := range h.list {
				if kv.name == n {
					out = append(out, kv)
				}
			}
			continue
		}
		v, _ := h.getRaw(n)
		out = append(out, kvPair{n, v})
	}
	return out
}

// toHTTP converts to an http.Header for netload.
func (h *headers) toHTTP() http.Header {
	out := http.Header{}
	for _, kv := range h.list {
		out.Add(kv.name, kv.value)
	}
	return out
}

func (h *headers) clone() *headers {
	return &headers{list: append([]kvPair(nil), h.list...), guard: h.guard}
}

// headersFromHTTP converts a response header map.
func headersFromHTTP(hh http.Header) *headers {
	h := &headers{}
	keys := make([]string, 0, len(hh))
	for k := range hh {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range hh[k] {
			h.list = append(h.list, kvPair{strings.ToLower(k), v})
		}
	}
	return h
}

func (w *Window) newHeadersObject(h *headers) *js.Object {
	return w.rt.NewHostObject(w.classes["Headers"].JS, h)
}

// fillHeaders fills h from a HeadersInit value.
func (c *Call) fillHeaders(h *headers, v js.Value) {
	if v.IsUndefined() {
		return
	}
	if o := v.Object(); o != nil {
		if src, ok := dataHost(o).(*headers); ok { // any same-origin realm's
			for _, kv := range src.list {
				c.Check(h.add(kv.name, kv.value))
			}
			return
		}
	}
	list, ok := c.pairsFromInit(v, "Headers")
	if !ok {
		c.TypeError("Failed to construct 'Headers': The provided value is not of type '(record<ByteString, ByteString> or sequence<sequence<ByteString>>)'.")
	}
	for _, kv := range list {
		n, ok1 := byteString(kv.name)
		val, ok2 := byteString(kv.value)
		if !ok1 || !ok2 {
			c.TypeError("Cannot convert header to a ByteString.")
		}
		c.Check(h.add(n, val))
	}
}

func (w *Window) installHeaders() {
	hc := w.DefineClass("Headers", "", func(c *Call) js.Value {
		h := &headers{}
		c.fillHeaders(h, c.Arg(0))
		c.This.Object().SetHost(h)
		return js.Undefined
	}, 0)
	hh := func(c *Call) *headers { return HostAs[*headers](c) }
	hc.Method("append", 2, func(c *Call) js.Value {
		c.Need(2)
		c.Check(hh(c).add(c.ByteStr(0), c.ByteStr(1)))
		return js.Undefined
	})
	hc.Method("set", 2, func(c *Call) js.Value {
		c.Need(2)
		c.Check(hh(c).set(c.ByteStr(0), c.ByteStr(1)))
		return js.Undefined
	})
	hc.Method("delete", 1, func(c *Call) js.Value {
		c.Need(1)
		c.Check(hh(c).remove(c.ByteStr(0)))
		return js.Undefined
	})
	hc.Method("get", 1, func(c *Call) js.Value {
		c.Need(1)
		n := c.ByteStr(0)
		if !isToken(n) {
			c.TypeError("Invalid name")
		}
		v, ok := hh(c).getRaw(n)
		return StrOrNull(latin1([]byte(v)), ok)
	})
	hc.Method("getSetCookie", 0, func(c *Call) js.Value {
		var out []string
		for _, kv := range hh(c).list {
			if kv.name == "set-cookie" {
				out = append(out, latin1([]byte(kv.value)))
			}
		}
		return w.StrArray(out)
	})
	hc.Method("has", 1, func(c *Call) js.Value {
		c.Need(1)
		n := c.ByteStr(0)
		if !isToken(n) {
			c.TypeError("Invalid name")
		}
		return Bool(hh(c).has(n))
	})
	hc.Method("forEach", 1, func(c *Call) js.Value {
		h := hh(c)
		fn := c.Arg(0)
		if !fn.IsCallable() {
			c.TypeError("parameter 1 is not of type 'Function'.")
		}
		for _, kv := range h.sorted() {
			c.Call(fn, c.Arg(1), Str(latin1([]byte(kv.value))), Str(kv.name), c.This)
		}
		return js.Undefined
	})
	w.pairIterators(hc, func(c *Call) []kvPair {
		l := hh(c).sorted()
		for i := range l {
			l[i].value = latin1([]byte(l[i].value))
		}
		return l
	})
	hc.Iterable("entries")
}
