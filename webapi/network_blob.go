package webapi

// Blob, File, FileReader and blob: URLs.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"browser/js"
	"browser/netload"
)

// MaxBlobSize caps the size of a Blob built by script.
const MaxBlobSize = 512 << 20

// blobData is the host of Blob and File objects. data is immutable.
type blobData struct {
	data         []byte
	backing      int // size of the array data points into, if larger than cap(data) (shared slice)
	typ          string
	isFile       bool
	name         string
	lastModified float64 // ms since epoch
	relPath      string  // webkitRelativePath
}

// pinned is the number of bytes b keeps alive.
func (b *blobData) pinned() int { return max(b.backing, cap(b.data)) }

// normalizeBlobType implements the Blob type normalization: types with
// characters outside U+0020..U+007E become "", others are lowercased.
func normalizeBlobType(t string) string {
	for i := 0; i < len(t); i++ {
		if t[i] < 0x20 || t[i] > 0x7e {
			return ""
		}
	}
	return strings.ToLower(t)
}

func (w *Window) newBlob(b *blobData) js.Value {
	cl := "Blob"
	if b.isFile {
		cl = "File"
	}
	return w.rt.NewHostObject(w.classes[cl].JS, b).Value()
}

// blobOf returns the blob behind a JS value (of any same-origin realm).
func blobOf(v js.Value) (*blobData, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	b, ok := dataHost(o).(*blobData) // a same-origin iframe's Blob too
	return b, ok
}

// blobParts implements "process blob parts". The parts are converted
// first (which may run script) and the bytes copied afterwards, as the
// IDL conversion of the sequence precedes the processing; the result is
// allocated once, charged to the page's network budget (script-built
// Blob bytes live in Go memory that no JS heap limit sees).
func (c *Call) blobParts(v js.Value, native bool) []byte {
	if v.IsUndefined() {
		return nil
	}
	if !v.IsObject() {
		c.TypeError("The provided value cannot be converted to a sequence.")
	}
	var parts [][]byte
	var strs []string // parts[i] == nil && strs[i] != "": a string part
	total := 0
	add := func(b []byte, s string) {
		if len(b)+len(s) == 0 {
			return
		}
		parts = append(parts, b)
		strs = append(strs, s)
		total += len(b) + len(s)
		if total > MaxBlobSize {
			c.RangeError("Blob size exceeds the limit")
		}
	}
	c.iterate(v, 1<<24, func(x js.Value) {
		if b, ok := blobOf(x); ok {
			add(b.data, "")
		} else if bs, ok := c.W.bufferSource(x); ok {
			if len(bs) > MaxBlobSize {
				c.RangeError("Blob size exceeds the limit")
			}
			add(bs, "") // the live bytes, copied below
		} else {
			s := c.W.toStr(x)
			if native {
				s = strings.ReplaceAll(s, "\r\n", "\n")
				s = strings.ReplaceAll(s, "\r", "\n")
			}
			add(nil, s)
		}
	})
	return c.W.blobAlloc(c, total, func(out []byte) {
		n := 0
		for i, p := range parts {
			if p != nil {
				n += copy(out[n:], p)
			} else {
				n += copy(out[n:], strs[i])
			}
		}
	})
}

// blobAlloc allocates the n bytes of a script-built Blob, charged to the
// page budget, and fills them with fill; it throws a RangeError when the
// budget is exhausted.
func (w *Window) blobAlloc(c *Call, n int, fill func([]byte)) []byte {
	if n == 0 {
		return nil
	}
	out, ok := w.netBudget().allocCharged(n)
	if !ok {
		c.RangeError("Blob allocation failed: the page's memory budget is exhausted")
	}
	fill(out)
	return out
}

func (c *Call) blobOptions(v js.Value) (typ string, native bool) {
	if v.IsNullish() {
		return "", false
	}
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value is not of type 'BlobPropertyBag'.")
	}
	if e := c.Get(o, "endings"); !e.IsUndefined() {
		switch c.W.toStr(e) {
		case "transparent":
		case "native":
			native = true
		default:
			c.TypeError("The provided value is not a valid enum value of type EndingType.")
		}
	}
	if t := c.Get(o, "type"); !t.IsUndefined() {
		typ = normalizeBlobType(c.W.toStr(t))
	}
	return typ, native
}

// relativeIndex clamps a Blob.slice index.
func relativeIndex(f float64, size int) int {
	if f != f {
		return 0
	}
	if f < 0 {
		f += float64(size)
		if f < 0 {
			return 0
		}
		return int(f)
	}
	if f > float64(size) {
		return size
	}
	return int(f)
}

func (w *Window) installBlob() {
	w.makeBlob = func(data []byte, mime string) js.Value {
		return w.newBlob(&blobData{data: data, typ: normalizeBlobType(mime)})
	}
	w.blobBytes = func(v js.Value) ([]byte, string, bool) {
		b, ok := blobOf(v)
		if !ok {
			return nil, "", false
		}
		return b.data, b.typ, true
	}

	bl := w.DefineClass("Blob", "", func(c *Call) js.Value {
		typ, native := c.blobOptions(c.Arg(1))
		data := c.blobParts(c.Arg(0), native)
		c.This.Object().SetHost(&blobData{data: data, typ: typ})
		return js.Undefined
	}, 0)
	bh := func(c *Call) *blobData { return HostAs[*blobData](c) }
	bl.Getter("size", func(c *Call) js.Value { return Int(len(bh(c).data)) })
	bl.Getter("type", func(c *Call) js.Value { return Str(bh(c).typ) })
	bl.Method("slice", 0, func(c *Call) js.Value {
		b := bh(c)
		size := len(b.data)
		start, end := 0, size
		if c.Has(0) {
			start = relativeIndex(c.Num(0), size)
		}
		if c.Has(1) {
			end = relativeIndex(c.Num(1), size)
		}
		typ := ""
		if c.Has(2) {
			typ = normalizeBlobType(c.Str(2))
		}
		var data []byte
		backing := 0
		if n := end - start; n > 0 {
			// share the parent's bytes (immutable) unless that would pin
			// more than twice the slice: then copy, so that a small slice
			// of a big Blob does not keep (and hide) the whole parent
			// alive. A copy that does not fit the budget shares instead.
			if pin := b.pinned(); 2*n >= pin {
				data, backing = b.data[start:end:end], pin
			} else if buf, ok := w.netBudget().allocCharged(n); ok {
				copy(buf, b.data[start:end])
				data = buf
			} else {
				data, backing = b.data[start:end:end], pin
			}
		}
		return w.newBlob(&blobData{data: data, backing: backing, typ: typ})
	})
	bl.PromiseMethod("text", 0, func(c *Call) js.Value {
		return w.ResolvedPromise(Str(decodeUTF8BOM(bh(c).data)))
	})
	bl.PromiseMethod("arrayBuffer", 0, func(c *Call) js.Value {
		v, err := w.NewArrayBuffer(bh(c).data)
		if err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(v)
	})
	bl.PromiseMethod("bytes", 0, func(c *Call) js.Value {
		v, err := w.NewUint8Array(bh(c).data)
		if err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(v)
	})

	fl := w.DefineClass("File", "Blob", func(c *Call) js.Value {
		c.Need(2)
		var typ string
		var native bool
		typ, native = c.blobOptions(c.Arg(2))
		data := c.blobParts(c.Arg(0), native)
		name := c.Str(1)
		lm := float64(w.host.Now().UnixMilli())
		if o := c.Obj(2); o != nil {
			if v := c.Get(o, "lastModified"); !v.IsUndefined() {
				f := w.toNum(v)
				if f != f || f > 9e15 || f < -9e15 {
					f = 0
				}
				lm = float64(int64(f))
			}
		}
		c.This.Object().SetHost(&blobData{data: data, typ: typ, isFile: true, name: name, lastModified: lm})
		return js.Undefined
	}, 2)
	fh := func(c *Call) *blobData {
		b := bh(c)
		if !b.isFile {
			c.TypeError("Illegal invocation")
		}
		return b
	}
	fl.Getter("name", func(c *Call) js.Value { return Str(fh(c).name) })
	fl.Getter("lastModified", func(c *Call) js.Value { return Num(fh(c).lastModified) })
	fl.Getter("webkitRelativePath", func(c *Call) js.Value { return Str(fh(c).relPath) })

	w.RegisterCloneable(func(o *js.Object) (any, bool) {
		b, ok := o.Host().(*blobData)
		if !ok {
			return nil, false
		}
		cp := *b
		return &cp, true
	}, func(v any) js.Value {
		b, ok := v.(*blobData)
		if !ok {
			return js.Undefined
		}
		cp := *b
		return w.newBlob(&cp)
	})

	w.installFileReader()
	registerBlobScheme()
}

// decodeUTF8BOM is UTF-8 decode (BOM stripped, errors replaced).
func decodeUTF8BOM(b []byte) string {
	if len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf {
		b = b[3:]
	}
	return netload.DecodeUTF8(b)
}

// ---------------------------------------------------------------------------
// FileReader

type fileReader struct {
	Target
	w      *Window
	state  int // 0 EMPTY, 1 LOADING, 2 DONE
	result js.Value
	err    js.Value
	gen    int
}

func (w *Window) installFileReader() {
	fr := w.DefineClass("FileReader", "EventTarget", func(c *Call) js.Value {
		r := &fileReader{w: w, result: js.Null, err: js.Null}
		r.SetJSObject(c.This.Object())
		c.This.Object().SetHost(r)
		return js.Undefined
	}, 0)
	fr.Const("EMPTY", 0).Const("LOADING", 1).Const("DONE", 2)
	frh := func(c *Call) *fileReader { return HostAs[*fileReader](c) }
	fr.Getter("readyState", func(c *Call) js.Value { return Int(frh(c).state) })
	fr.Getter("result", func(c *Call) js.Value { return frh(c).result })
	fr.Getter("error", func(c *Call) js.Value { return frh(c).err })
	fr.Handlers("loadstart", "progress", "load", "abort", "error", "loadend")
	read := func(kind string) Fn {
		return func(c *Call) js.Value {
			r := frh(c)
			c.Need(1)
			b, ok := blobOf(c.Arg(0))
			if !ok {
				c.TypeError("parameter 1 is not of type 'Blob'.")
			}
			label := ""
			if kind == "text" && c.Has(1) {
				label = c.Str(1)
			}
			if r.state == 1 {
				c.DOMError("InvalidStateError", "The object is already busy reading Blobs.")
			}
			r.state = 1
			r.result = js.Null
			r.err = js.Null
			r.gen++
			gen := r.gen
			data := b.data
			typ := b.typ
			total := float64(len(data))
			w.Post("file-reading", func() {
				if r.gen != gen {
					return
				}
				w.FireEventData(r, "loadstart", "ProgressEvent", false, false, &EventData{LengthComputable: true, Total: total})
			})
			w.Post("file-reading", func() {
				if r.gen != gen {
					return
				}
				w.FireEventData(r, "progress", "ProgressEvent", false, false, &EventData{LengthComputable: true, Loaded: total, Total: total})
				if r.gen != gen {
					return
				}
				res, err := w.fileReaderResult(kind, data, typ, label)
				if err != nil {
					r.state = 2
					r.err = w.newDOMException("NotReadableError", err.Error())
					w.FireEventData(r, "error", "ProgressEvent", false, false, &EventData{})
					if r.state != 1 {
						w.FireEventData(r, "loadend", "ProgressEvent", false, false, &EventData{})
					}
					return
				}
				r.state = 2
				r.result = res
				w.FireEventData(r, "load", "ProgressEvent", false, false, &EventData{LengthComputable: true, Loaded: total, Total: total})
				if r.state != 1 {
					w.FireEventData(r, "loadend", "ProgressEvent", false, false, &EventData{LengthComputable: true, Loaded: total, Total: total})
				}
			})
			return js.Undefined
		}
	}
	fr.Method("readAsArrayBuffer", 1, read("arraybuffer"))
	fr.Method("readAsBinaryString", 1, read("binary"))
	fr.Method("readAsText", 1, read("text"))
	fr.Method("readAsDataURL", 1, read("dataurl"))
	fr.Method("abort", 0, func(c *Call) js.Value {
		r := frh(c)
		if r.state == 0 || r.state == 2 {
			r.result = js.Null
			return js.Undefined
		}
		r.state = 2
		r.result = js.Null
		r.gen++
		w.FireEventData(r, "abort", "ProgressEvent", false, false, &EventData{})
		if r.state != 1 {
			w.FireEventData(r, "loadend", "ProgressEvent", false, false, &EventData{})
		}
		return js.Undefined
	})
}

func (w *Window) fileReaderResult(kind string, data []byte, typ, label string) (js.Value, error) {
	switch kind {
	case "arraybuffer":
		return w.NewArrayBuffer(data)
	case "binary":
		return Str(latin1(data)), nil
	case "dataurl":
		t := typ
		if t == "" {
			t = "application/octet-stream"
		}
		return Str("data:" + t + ";base64," + base64.StdEncoding.EncodeToString(data)), nil
	}
	// text: label, else the blob type's charset, else UTF-8; BOM wins.
	enc := ""
	if label != "" {
		if name, ok := netload.EncodingForLabel(label); ok {
			enc = name
		}
	}
	if enc == "" {
		if m, ok := netload.ParseMIMEType(typ); ok {
			if cs := m.Param("charset"); cs != "" {
				if name, ok := netload.EncodingForLabel(cs); ok {
					enc = name
				}
			}
		}
	}
	return Str(decodeWithBOM(data, enc)), nil
}

// decodeWithBOM implements the Encoding Standard "decode" (BOM sniffing,
// then the given encoding label, default UTF-8).
func decodeWithBOM(data []byte, label string) string {
	if label == "" {
		label = "utf-8"
	}
	switch {
	case len(data) >= 3 && data[0] == 0xef && data[1] == 0xbb && data[2] == 0xbf:
		label = "utf-8"
	case len(data) >= 2 && data[0] == 0xfe && data[1] == 0xff:
		label = "utf-16be"
	case len(data) >= 2 && data[0] == 0xff && data[1] == 0xfe:
		label = "utf-16le"
	}
	// unlike TextDecoder, "decode" accepts the replacement encoding
	enc, ok := netload.EncodingForLabel(label)
	if !ok {
		enc = "UTF-8"
	}
	d := &textDecoder{name: strings.ToLower(enc), enc: enc}
	s, err := d.decodeChunk(data, true)
	if err != nil {
		return netload.DecodeUTF8(data)
	}
	return s
}

// ---------------------------------------------------------------------------
// blob: URL store (process-wide, shared by all windows and loaders).

type blobURLEntry struct {
	nb     *netBudget // the registering page's (per-page entry count)
	blob   *blobData
	origin string // serialized creator origin ("null" for opaque origins)
	key    string // creator origin key (origin.Origin.Key; unique for opaque origins)
}

var blobStore = struct {
	sync.Mutex
	m     map[string]*blobURLEntry
	bytes int64
}{m: map[string]*blobURLEntry{}}

// maxBlobURLs and maxBlobURLBytes bound the blob URL store (process-wide
// backstops); maxBlobURLsPerPage is one page's share of the entries, so
// that a page cannot make URL.createObjectURL fail in other pages. The
// bytes an entry pins stay charged to the budget of the page that built
// them (blobAlloc, response bodies) while the entry lives.
const (
	maxBlobURLs        = 1 << 18
	maxBlobURLsPerPage = 8192
	maxBlobURLBytes    = 2 << 30
)

var blobSchemeOnce sync.Once

func registerBlobScheme() {
	blobSchemeOnce.Do(func() {
		netload.RegisterScheme("blob", blobSchemeHandler)
	})
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// registerBlobURL implements URL.createObjectURL.
func (w *Window) registerBlobURL(b *blobData) (string, error) {
	org := w.effOrigin()
	origin := org.Serialize()
	u := "blob:" + origin + "/" + newUUID()
	nb := w.netBudget()
	blobStore.Lock()
	defer blobStore.Unlock()
	nb.mu.Lock()
	full := nb.blobURLs >= maxBlobURLsPerPage
	nb.mu.Unlock()
	if full || len(blobStore.m) >= maxBlobURLs || blobStore.bytes+int64(b.pinned()) > maxBlobURLBytes {
		return "", DOMErr("QuotaExceededError", "Too many blob URLs.")
	}
	blobStore.m[u] = &blobURLEntry{nb: nb, blob: b, origin: origin, key: org.Key()}
	blobStore.bytes += int64(b.pinned())
	nb.mu.Lock()
	nb.blobURLs++
	nb.mu.Unlock()
	if w.blobURLs == nil {
		w.blobURLs = map[string]bool{}
	}
	w.blobURLs[u] = true
	return u, nil
}

// revokeOwnBlobURLs removes the blob URLs this global registered (File
// API: when a global is destroyed, its blob URL entries are removed).
// Without it every closed page's blobs stayed in the process-wide store.
func (w *Window) revokeOwnBlobURLs() {
	if len(w.blobURLs) == 0 {
		return
	}
	blobStore.Lock()
	for u := range w.blobURLs {
		revokeMediaSourceURL(u) // media_mse.go
		if e := blobStore.m[u]; e != nil {
			e.forgetLocked()
			delete(blobStore.m, u)
		}
	}
	blobStore.Unlock()
	w.blobURLs = nil
}

// revokeBlobURL implements URL.revokeObjectURL.
func (w *Window) revokeBlobURL(s string) {
	rec, ok := parseURL(s, nil)
	if !ok || rec.Scheme != "blob" {
		return
	}
	key := rec.Serialize(true)
	blobStore.Lock()
	defer blobStore.Unlock()
	e := blobStore.m[key]
	if e == nil || e.key != w.originKey() {
		return
	}
	e.forgetLocked()
	delete(blobStore.m, key)
	delete(w.blobURLs, key)
}

// forgetLocked uncounts a removed entry. blobStore locked.
func (e *blobURLEntry) forgetLocked() {
	blobStore.bytes -= int64(e.blob.pinned())
	if e.nb != nil {
		e.nb.mu.Lock()
		e.nb.blobURLs--
		e.nb.mu.Unlock()
	}
}

// urlOrigin is the origin of a URL record as the URL API serializes it:
// a registered blob: URL has its creator's origin (blob URL entry), any
// other URL its own.
func (w *Window) urlOrigin(r *urlRec) string {
	if r.Scheme == "blob" {
		blobStore.Lock()
		e := blobStore.m[r.Serialize(true)]
		blobStore.Unlock()
		if e != nil {
			return e.origin
		}
	}
	return r.Origin()
}

// lookupBlobURL resolves a blob URL (fragment ignored).
func lookupBlobURL(u string) *blobURLEntry {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = u[:i]
	}
	blobStore.Lock()
	defer blobStore.Unlock()
	return blobStore.m[u]
}

// LookupBlobURL returns the bytes and type of a registered blob: URL (for
// the engine, e.g. navigating to or loading images from blob: URLs).
func LookupBlobURL(u string) ([]byte, string, bool) {
	e := lookupBlobURL(u)
	if e == nil {
		return nil, "", false
	}
	return e.blob.data, e.blob.typ, true
}

// BlobURLOriginKey returns the origin key (origin.Origin.Key) of the
// creator of a registered blob: URL, so that the engine can restrict blob
// URL frame navigations to same-origin initiators (it knows the
// initiator's effective origin, which the loader does not).
func BlobURLOriginKey(u string) (string, bool) {
	e := lookupBlobURL(u)
	if e == nil {
		return "", false
	}
	return e.key, true
}

var errBlobNotFound = errors.New("webapi: blob URL not found")

func blobSchemeHandler(ctx context.Context, req *netload.Request) (*netload.Response, error) {
	if req.Method != "" && req.Method != "GET" {
		return nil, errors.New("webapi: blob URLs only support GET")
	}
	e := lookupBlobURL(req.URL.String())
	if e == nil {
		return nil, errBlobNotFound
	}
	switch {
	case req.Initiator == nil:
		// browser-initiated (address bar, history): allowed
	case req.Dest == netload.DestDocument:
		// top-level navigation: allowed from any initiator (as Chrome;
		// the URL is unguessable and the document gets the creator's
		// origin)
	case req.Dest == netload.DestIframe:
		// frame navigation: same-origin initiators only (HTML "obtain a
		// blob object" for non-top-level navigations). The engine checks
		// the initiator's effective origin before the request
		// (engine/frames.go); here only the URL origin is known, so a
		// tuple-origin blob is refused for an initiator URL of another
		// origin (about:blank/srcdoc initiators inherit an origin the URL
		// does not show: the engine's check decides for them)
		if io := netload.Origin(req.Initiator); !strings.HasPrefix(e.key, "opaque:") && io != "null" && io != e.origin {
			return nil, errBlobNotFound
		}
	default:
		// subresource loads through the loader only carry the initiator's
		// URL: blob URLs of opaque origins are never served this way
		// (fetch()/XHR serve them directly with an origin comparison)
		if o := netload.Origin(req.Initiator); o != e.origin || strings.HasPrefix(e.key, "opaque:") {
			return nil, errBlobNotFound
		}
	}
	body := append([]byte(nil), e.blob.data...)
	h := http.Header{}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if e.blob.typ != "" {
		h.Set("Content-Type", e.blob.typ)
	}
	u := *req.URL
	resp := &netload.Response{URL: &u, URLList: []*url.URL{&u}, Status: 200, StatusText: "OK", Header: h, Body: body}
	if m, ok := netload.ParseMIMEType(e.blob.typ); ok {
		resp.MIMEType = m
		resp.ContentType = m.Essence()
		resp.Charset = m.Param("charset")
	}
	return resp, nil
}
