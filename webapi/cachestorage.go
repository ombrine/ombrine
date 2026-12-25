package webapi

// Cache API (Service Workers spec section 5.4): window.caches and
// self.caches in workers, CacheStorage and Cache. We have no service
// workers; the API is exposed where Chromium exposes it: [SecureContext]
// windows and workers. The storage (profile/cachestore) belongs to the
// document's storage bucket, so it is partitioned like IndexedDB (top-level
// site + origin), lives in the profile (memory in private windows),
// shares the bucket's quota and goes with "Clear browsing data".
//
// Operations run in order on the bucket store's goroutine
// (cachestore.Storage.Run) and settle their promise in a task. put()
// reads (consumes) the response body first, on the event loop; add() and
// addAll() fetch with fetch() semantics. Like Chromium a cache keeps one
// entry per URL (fragment removed): put replaces it, match applies Vary
// unless ignoreVary. Requests come back with only their URL, method and
// headers; returned objects have mutable headers (Chromium).

import (
	"errors"
	"runtime"
	"strings"

	"browser/js"
	"browser/profile/cachestore"
)

// CacheStorageBucket is implemented by storage buckets that hold a Cache
// API store (profile.Bucket and the engine's and webapi's memory
// buckets).
type CacheStorageBucket interface {
	CacheStorage() *cachestore.Storage
}

// cacheStorageHost is the host of the CacheStorage object.
type cacheStorageHost struct{ w *Window }

// cacheHost is the host of a Cache object.
type cacheHost struct {
	cs *cachestore.Storage
	id cachestore.CacheID
}

// cacheRef is what a Cache object's cleanup releases.
type cacheRef struct {
	cs *cachestore.Storage
	id cachestore.CacheID
}

// cacheStore returns the window's Cache API store; the operation's
// promise is rejected with a SecurityError when there is none.
func (w *Window) cacheStore(c *Call, op, iface string) *cachestore.Storage {
	if b := w.storageBucket(); b != nil {
		if cb, ok := b.(CacheStorageBucket); ok {
			if cs := cb.CacheStorage(); cs != nil {
				return cs
			}
		}
	}
	c.DOMError("SecurityError", "Failed to execute '"+op+"' on '"+iface+"': Access to cache storage is denied.")
	return nil
}

// cacheErr converts a backend error to the JS exception.
func cacheErr(op, iface string, err error) error {
	prefix := "Failed to execute '" + op + "' on '" + iface + "': "
	var e *cachestore.Error
	if errors.As(err, &e) {
		if e.Name == "TypeError" {
			return TypeErr("%s%s", prefix, e.Msg)
		}
		return DOMErr(e.Name, prefix+e.Msg)
	}
	return DOMErr("UnknownError", prefix+err.Error())
}

// cacheOp runs fn on the store's goroutine and settles the returned
// promise with done(result) in a task.
func cacheOp[T any](w *Window, cs *cachestore.Storage, op, iface string, fn func() (T, error), done func(T) js.Value) js.Value {
	return cacheOpHeld(w, cs, 0, op, iface, fn, done)
}

func cacheOpHeld[T any](w *Window, cs *cachestore.Storage, held int64, op, iface string, fn func() (T, error), done func(T) js.Value) js.Value {
	p, resolve, reject := w.NewPromise()
	ok := cs.Run(func() {
		if held > 0 {
			defer cs.Release(held)
		}
		v, err := fn()
		w.Post("cache", func() {
			if err != nil {
				reject(w.ErrorValue(cacheErr(op, iface, err)))
				return
			}
			var out js.Value
			var thrown error
			func() {
				defer func() {
					if r := recover(); r != nil {
						ts, ok := r.(throwSignal)
						if !ok {
							panic(r)
						}
						thrown = ts.err
					}
				}()
				out = done(v)
			}()
			if thrown != nil {
				reject(w.ErrorValue(thrown))
				return
			}
			resolve(out)
		})
	})
	if !ok {
		if held > 0 {
			cs.Release(held)
		}
		reject(w.ErrorValue(DOMErr("UnknownError", "Failed to execute '"+op+"' on '"+iface+"': Too many pending cache operations.")))
	}
	return p.Value()
}

// cacheQueryOptions converts a CacheQueryOptions (multi: a
// MultiCacheQueryOptions) dictionary; members are read in IDL order
// (inherited dictionary first, then lexicographic).
func (c *Call) cacheQueryOptions(v js.Value, multi bool) (o cachestore.QueryOptions, cacheName string, hasName bool) {
	if v.IsNullish() {
		return
	}
	d := v.Object()
	if d == nil {
		c.TypeError("The provided value is not of type 'CacheQueryOptions'.")
	}
	o.IgnoreMethod = c.RT.ToBoolean(c.Get(d, "ignoreMethod"))
	o.IgnoreSearch = c.RT.ToBoolean(c.Get(d, "ignoreSearch"))
	o.IgnoreVary = c.RT.ToBoolean(c.Get(d, "ignoreVary"))
	if multi {
		if n := c.Get(d, "cacheName"); !n.IsUndefined() {
			cacheName, hasName = c.W.toStr(n), true
		}
	}
	return
}

// cacheRequestArg converts a RequestInfo: a Request object as is, else
// new Request(v) (which throws for bad URLs).
func (w *Window) cacheRequestArg(c *Call, v js.Value) *request {
	if o := v.Object(); o != nil {
		if r, ok := o.Host().(*request); ok && w.classes["Request"].Is(o) {
			return r
		}
	}
	return w.buildRequest(c, v, js.Undefined)
}

func isHTTPURL(u string) bool {
	return strings.HasPrefix(u, "http:") || strings.HasPrefix(u, "https:")
}

func stripURLFragment(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

func toStoreHeaders(h *headers) []cachestore.Header {
	if h == nil || len(h.list) == 0 {
		return nil
	}
	out := make([]cachestore.Header, len(h.list))
	for i, kv := range h.list {
		out[i] = cachestore.Header{Name: kv.name, Value: kv.value}
	}
	return out
}

func fromStoreHeaders(h []cachestore.Header, guard int) *headers {
	out := &headers{guard: guard}
	if len(h) > 0 {
		out.list = make([]kvPair, len(h))
		for i, kv := range h {
			out.list[i] = kvPair{strings.ToLower(kv.Name), kv.Value}
		}
	}
	return out
}

// toStoreRequest is the stored form of r: like Chromium, the URL
// (without fragment), the method and the headers.
func toStoreRequest(r *request) cachestore.Request {
	return cachestore.Request{URL: stripURLFragment(r.url), Method: r.method, Header: toStoreHeaders(r.headers)}
}

// newStoredRequest creates a Request object for a stored request. As in
// Chromium (checked by testdata/oracle/js/cache-match-rules) only the
// URL, method and headers come back; the rest has the defaults of
// Chromium's FetchAPIRequest (mode "no-cors", credentials "omit", no
// referrer) and the headers stay mutable.
func (w *Window) newStoredRequest(sr *cachestore.Request) js.Value {
	r := &request{
		method: sr.Method, url: sr.URL, headers: fromStoreHeaders(sr.Header, guardRequest), body: body{null: true},
		mode: "no-cors", credentials: "omit", cache: "default", redirect: "follow",
	}
	if r.method == "" {
		r.method = "GET"
	}
	r.hobj = w.newHeadersObject(r.headers)
	r.signal = w.NewAbortSignal()
	return w.rt.NewHostObject(w.classes["Request"].JS, r).Value()
}

// newStoredResponse creates a Response object for a stored response
// (mutable headers, as in Chromium). Its body bytes are charged to the page's network
// budget like a fetched body.
func (w *Window) newStoredResponse(sp *cachestore.Response) js.Value {
	nr := &netResponse{
		typ: sp.Type, urlList: sp.URLList, status: sp.Status, statusText: sp.StatusText,
		header: fromStoreHeaders(sp.Header, guardResponse), body: sp.Body, nullBody: sp.NullBody, redirected: sp.Redirected,
	}
	if n := len(sp.URLList); n > 0 {
		nr.url = sp.URLList[n-1]
	}
	if nr.typ == "" {
		nr.typ = "default"
	}
	if len(sp.Body) > 0 {
		w.netBudget().chargeBuf(sp.Body, true)
	}
	return w.newResponseObject(nr, guardResponse)
}

// checkCacheableResponse applies put()'s response checks (Chromium
// messages).
func (c *Call) checkCacheableResponse(r *response) {
	if r.nr.status == 206 {
		c.TypeError("Partial response (status code 206) is unsupported")
	}
	if _, star := cachestore.VaryNames(toStoreHeaders(r.nr.header)); star {
		c.TypeError("Vary header contains *")
	}
	if c.W.bodyUnusable(&r.body) {
		c.TypeError("Response body is already used")
	}
}

// readBodyAll reads (consumes) a body to the end: done gets the bytes
// (nil for a null body), fail the JS error. The caller checked that the
// body is usable.
func (w *Window) readBodyAll(b *body, done func([]byte), fail func(js.Value)) {
	switch {
	case b.null:
		done(nil)
	case b.live != nil && b.stream == nil:
		// a streaming fetch() body (fetch_live.go): the rest is read on
		// the goroutine
		lb := b.live
		b.used = true
		if lb.aborted {
			fail(lb.reason)
			return
		}
		settled := false
		lb.allReject = func(v js.Value) {
			if !settled {
				settled = true
				fail(v)
			}
		}
		lb.src.readAll(func(data []byte, err error) {
			w.Post("networking", func() {
				if settled {
					return
				}
				settled = true
				lb.allReject = nil
				if err != nil {
					fail(lb.errValue(err))
					return
				}
				done(data)
			})
		})
	case b.stream != nil:
		st := w.streams()
		if !b.streamOnly {
			st.lockConsumed(b.stream)
			b.used = true
			data := b.data
			b.data = nil
			done(data)
			return
		}
		st.readAllBytes(b.stream, done, fail)
	default:
		b.used = true
		data := b.data
		b.data = nil
		done(data)
	}
}

// storeEntry builds the stored entry of a request and its response
// with the body bytes.
func storeEntry(r *request, resp *response, data []byte) cachestore.Entry {
	nr := resp.nr
	return cachestore.Entry{
		Request: toStoreRequest(r),
		Response: cachestore.Response{
			Type: nr.typ, URLList: append([]string(nil), nr.urlList...), Status: nr.status, StatusText: nr.statusText,
			Header: toStoreHeaders(nr.header), Redirected: nr.redirected, NullBody: resp.body.null, Body: data,
		},
	}
}

func (w *Window) installCacheStorage() {
	if !w.isSecureContextForStorage() {
		return // [SecureContext]
	}
	const iface, csIface = "Cache", "CacheStorage"
	cc := w.DefineClass("Cache", "", nil, 0)
	ch := func(c *Call) *cacheHost { return HostAs[*cacheHost](c) }
	// newCache wraps a cache that open() retained: a cache deleted from
	// CacheStorage keeps working for the Cache objects that hold it
	// (Chromium); its entries go when the last one is collected.
	newCache := func(cs *cachestore.Storage, id cachestore.CacheID) js.Value {
		h := &cacheHost{cs: cs, id: id}
		runtime.AddCleanup(h, func(r cacheRef) { r.cs.Run(func() { r.cs.ReleaseCache(r.id) }) }, cacheRef{cs, id})
		return w.rt.NewHostObject(cc.JS, h).Value()
	}
	reject := func(err error) js.Value { return w.RejectedPromise(err) }

	// optional query: request nil (absent) means every entry
	lookup := func(c *Call, op string, all, bodies bool, build func([]cachestore.Entry) js.Value) js.Value {
		h := ch(c)
		var req *cachestore.Request
		if c.Has(0) || !all {
			r := w.cacheRequestArg(c, c.Arg(0))
			sr := toStoreRequest(r)
			req = &sr
		}
		opts, _, _ := c.cacheQueryOptions(c.Arg(1), false)
		limit := 0
		if !all {
			limit = 1
		}
		return cacheOp(w, h.cs, op, iface, func() ([]cachestore.Entry, error) {
			if req != nil && !isHTTPURL(req.URL) {
				return nil, nil
			}
			return h.cs.Match(h.id, req, opts, limit, bodies)
		}, build)
	}
	cc.PromiseMethod("match", 1, func(c *Call) js.Value {
		return lookup(c, "match", false, true, func(es []cachestore.Entry) js.Value {
			if len(es) == 0 {
				return js.Undefined
			}
			return w.newStoredResponse(&es[0].Response)
		})
	})
	cc.PromiseMethod("matchAll", 0, func(c *Call) js.Value {
		return lookup(c, "matchAll", true, true, func(es []cachestore.Entry) js.Value {
			vals := make([]js.Value, len(es))
			for i := range es {
				vals[i] = w.newStoredResponse(&es[i].Response)
			}
			return w.NewArray(vals...) // a plain array in Chromium
		})
	})
	cc.PromiseMethod("keys", 0, func(c *Call) js.Value {
		return lookup(c, "keys", true, false, func(es []cachestore.Entry) js.Value {
			vals := make([]js.Value, len(es))
			for i := range es {
				vals[i] = w.newStoredRequest(&es[i].Request)
			}
			return w.NewArray(vals...)
		})
	})
	cc.PromiseMethod("delete", 1, func(c *Call) js.Value {
		h := ch(c)
		r := w.cacheRequestArg(c, c.Arg(0))
		sr := toStoreRequest(r)
		opts, _, _ := c.cacheQueryOptions(c.Arg(1), false)
		return cacheOp(w, h.cs, "delete", iface, func() (bool, error) {
			if !isHTTPURL(sr.URL) {
				return false, nil
			}
			return h.cs.DeleteEntries(h.id, &sr, opts)
		}, func(ok bool) js.Value { return Bool(ok) })
	})
	cc.PromiseMethod("put", 2, func(c *Call) js.Value {
		h := ch(c)
		var r *request
		if o := c.Arg(0).Object(); o != nil && w.classes["Request"].Is(o) {
			r = o.Host().(*request)
			if r.method != "GET" {
				c.TypeError("Failed to execute 'put' on 'Cache': Request method '%s' is unsupported", r.method)
			}
		} else {
			r = w.buildRequest(c, c.Arg(0), js.Undefined)
		}
		if !isHTTPURL(r.url) {
			scheme, _, _ := strings.Cut(r.url, ":")
			c.TypeError("Failed to execute 'put' on 'Cache': Request scheme '%s' is unsupported", scheme)
		}
		ro := c.Arg(1).Object()
		var resp *response
		if ro != nil && w.classes["Response"].Is(ro) {
			resp, _ = ro.Host().(*response)
		}
		if resp == nil {
			c.TypeError("Failed to execute 'put' on 'Cache': parameter 2 is not of type 'Response'.")
		}
		c.checkCacheableResponse(resp)
		p, resolve, rejectP := w.NewPromise()
		w.readBodyAll(&resp.body, func(data []byte) {
			if len(data) > cachestore.MaxBodySize {
				rejectP(w.ErrorValue(DOMErr("QuotaExceededError", "Failed to execute 'put' on 'Cache': The response body is too large.")))
				return
			}
			n := int64(len(data))
			if !h.cs.Reserve(n) {
				rejectP(w.ErrorValue(DOMErr("QuotaExceededError", "Failed to execute 'put' on 'Cache': Too many bytes waiting to be stored.")))
				return
			}
			e := storeEntry(r, resp, data)
			resolve(cacheOpHeld(w, h.cs, n, "put", iface, func() (struct{}, error) {
				return struct{}{}, h.cs.Put(h.id, []cachestore.Entry{e}, false)
			}, func(struct{}) js.Value { return js.Undefined }))
		}, func(e js.Value) { rejectP(e) })
		return p.Value()
	})
	addAll := func(c *Call, op string, list []js.Value) js.Value {
		h := ch(c)
		if len(list) > cachestore.MaxBatchEntries {
			return reject(DOMErr("QuotaExceededError", "Failed to execute '"+op+"' on 'Cache': Too many requests."))
		}
		reqs := make([]*request, len(list))
		seen := map[string]bool{}
		for i, v := range list {
			r := w.cacheRequestArg(c, v)
			if !isHTTPURL(r.url) {
				scheme, _, _ := strings.Cut(r.url, ":")
				c.TypeError("Failed to execute '%s' on 'Cache': Request scheme '%s' is unsupported", op, scheme)
			}
			if r.method != "GET" {
				c.TypeError("Failed to execute '%s' on 'Cache': Add/AddAll only supports the GET request method.", op)
			}
			reqs[i] = r
			seen[r.url] = true // Chromium compares whole URLs: "a#x" and "a" are not duplicates
		}
		if len(seen) != len(reqs) {
			c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'Cache': duplicate requests")
		}
		if len(reqs) == 0 {
			return w.ResolvedPromise(js.Undefined)
		}
		st := w.streams()
		if st == nil {
			return reject(DOMErr("NotSupportedError", "Failed to execute '"+op+"' on 'Cache': fetch is not available."))
		}
		p, resolve, rejectP := w.NewPromise()
		entries := make([]cachestore.Entry, len(reqs))
		remaining := len(reqs)
		failed := false
		var reserved int64
		fail := func(v js.Value) {
			if failed {
				return
			}
			failed = true
			h.cs.Release(reserved)
			reserved = 0
			rejectP(v)
		}
		failErr := func(err error) { fail(w.ErrorValue(err)) }
		for i, r := range reqs {
			i, r := i, r
			fp := w.startFetch(r).Object()
			if fp == nil {
				failErr(TypeErr("Failed to execute '%s' on 'Cache': Request failed", op))
				break
			}
			st.upon(fp, func(v js.Value) {
				if failed {
					return
				}
				o := v.Object()
				resp, ok := (*response)(nil), false
				if o != nil {
					resp, ok = o.Host().(*response)
				}
				switch {
				case !ok:
					failErr(TypeErr("Failed to execute '%s' on 'Cache': Request failed", op))
					return
				case resp.nr.typ == "error" || resp.nr.status < 200 || resp.nr.status > 299 || resp.nr.status == 206:
					failErr(TypeErr("Failed to execute '%s' on 'Cache': Request failed", op))
					return
				}
				if _, star := cachestore.VaryNames(toStoreHeaders(resp.nr.header)); star {
					failErr(TypeErr("Failed to execute '%s' on 'Cache': Vary header contains *", op))
					return
				}
				w.readBodyAll(&resp.body, func(data []byte) {
					if failed {
						return
					}
					n := int64(len(data))
					if n > cachestore.MaxBodySize || !h.cs.Reserve(n) {
						failErr(DOMErr("QuotaExceededError", "Failed to execute '"+op+"' on 'Cache': The responses are too large."))
						return
					}
					reserved += n
					entries[i] = storeEntry(r, resp, data)
					if remaining--; remaining > 0 {
						return
					}
					held := reserved
					reserved = 0
					resolve(cacheOpHeld(w, h.cs, held, op, iface, func() (struct{}, error) {
						return struct{}{}, h.cs.Put(h.id, entries, false) // same URL but fragment: the last wins
					}, func(struct{}) js.Value { return js.Undefined }))
				}, fail)
			}, fail)
		}
		return p.Value()
	}
	cc.PromiseMethod("add", 1, func(c *Call) js.Value {
		return addAll(c, "add", []js.Value{c.Arg(0)})
	})
	cc.PromiseMethod("addAll", 1, func(c *Call) js.Value {
		var list []js.Value
		c.iterate(c.Arg(0), cachestore.MaxBatchEntries+1, func(x js.Value) { list = append(list, x) })
		return addAll(c, "addAll", list)
	})
	w.setToStringTag(cc.Proto(), "Cache")

	sc := w.DefineClass("CacheStorage", "", nil, 0)
	sh := func(c *Call) *cacheStorageHost { return HostAs[*cacheStorageHost](c) }
	sc.PromiseMethod("open", 1, func(c *Call) js.Value {
		sh(c)
		name := c.Str(0)
		cs := w.cacheStore(c, "open", csIface)
		return cacheOp(w, cs, "open", csIface, func() (cachestore.CacheID, error) {
			id, err := cs.Open(name)
			if err == nil {
				cs.Retain(id) // off the event loop; released by the Cache object's cleanup
			}
			return id, err
		},
			func(id cachestore.CacheID) js.Value { return newCache(cs, id) })
	})
	sc.PromiseMethod("has", 1, func(c *Call) js.Value {
		sh(c)
		name := c.Str(0)
		cs := w.cacheStore(c, "has", csIface)
		return cacheOp(w, cs, "has", csIface, func() (bool, error) { return cs.Has(name) },
			func(ok bool) js.Value { return Bool(ok) })
	})
	sc.PromiseMethod("delete", 1, func(c *Call) js.Value {
		sh(c)
		name := c.Str(0)
		cs := w.cacheStore(c, "delete", csIface)
		return cacheOp(w, cs, "delete", csIface, func() (bool, error) { return cs.Delete(name) },
			func(ok bool) js.Value { return Bool(ok) })
	})
	sc.PromiseMethod("keys", 0, func(c *Call) js.Value {
		sh(c)
		cs := w.cacheStore(c, "keys", csIface)
		return cacheOp(w, cs, "keys", csIface, func() ([]string, error) { return cs.Names() },
			func(names []string) js.Value { return w.StrArray(names) })
	})
	sc.PromiseMethod("match", 1, func(c *Call) js.Value {
		sh(c)
		r := w.cacheRequestArg(c, c.Arg(0))
		sr := toStoreRequest(r)
		opts, name, hasName := c.cacheQueryOptions(c.Arg(1), true)
		cs := w.cacheStore(c, "match", csIface)
		return cacheOp(w, cs, "match", csIface, func() (*cachestore.Entry, error) {
			if !isHTTPURL(sr.URL) {
				return nil, nil
			}
			return cs.MatchAny(name, hasName, &sr, opts)
		}, func(e *cachestore.Entry) js.Value {
			if e == nil {
				return js.Undefined
			}
			return w.newStoredResponse(&e.Response)
		})
	})
	w.setToStringTag(sc.Proto(), "CacheStorage")
	obj := w.rt.NewHostObject(sc.JS, &cacheStorageHost{w: w})
	w.classes["Window"].Getter("caches", func(c *Call) js.Value {
		if o := w.effOrigin(); o.IsOpaque() {
			c.DOMError("SecurityError", "Failed to read the 'caches' property from 'Window': Cache storage is disabled because the context is sandboxed and lacks the 'allow-same-origin' flag.")
		}
		return obj.Value()
	})
}
