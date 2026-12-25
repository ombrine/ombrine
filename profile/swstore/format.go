package swstore

import (
	"encoding/binary"
	"errors"
	"net/url"
	"time"
)

// Header is an HTTP response header kept for a script.
type Header struct{ Name, Value string }

// Resource is one script resource of a version.
type Resource struct {
	URL    string
	Header []Header // response headers kept for the script (Content-Type, Content-Security-Policy, Referrer-Policy, ...)
	Body   []byte   // nil in List results; filled by LoadResources
	Size   int64    // len(Body); set by the store in List results
}

// Version is a stored service worker (an active or waiting worker of a
// registration).
type Version struct {
	ID              int64 // 0 = new (Put assigns one); otherwise an ID the store returned
	ScriptURL       string
	Type            string     // "classic" or "module" ("" is stored as "classic")
	Resources       []Resource // [0] is the main script
	HasFetchHandler bool
	InstalledAt     time.Time
}

// Registration is a stored service worker registration.
type Registration struct {
	Scope            string // the key: one registration per scope URL
	UpdateViaCache   string // "imports", "all" or "none" ("" is stored as "imports")
	LastUpdateCheck  time.Time
	NavPreload       bool
	NavPreloadHeader string   // "" means "true"
	Active, Waiting  *Version // at least one non-nil for Put
}

// regRec is a decoded registration record (the scope is the key).
type regRec struct {
	updateViaCache   string
	lastUpdateCheck  time.Time
	navPreload       bool
	navPreloadHeader string
	active, waiting  uint64 // version IDs, 0 = none
}

// verRec is a decoded version record.
type verRec struct {
	scriptURL   string
	typ         string
	hasFetch    bool
	installedAt time.Time
	res         []resRec
}

type resRec struct {
	url     string
	header  []Header
	bodyLen int64
}

const (
	headerMagic   = "BGSW"
	headerVer     = 1
	regRecVer     = 1
	verRecVer     = 1
	flagNavPreld  = 1 << 0
	flagHasFetch  = 1 << 0
	maxID         = 1 << 62
	maxUpdateType = 8 // longest UpdateViaCache / Type value
)

var errCorrupt = errors.New("swstore: corrupt record")

// validURL reports whether u is an absolute http(s) URL of at most
// MaxURLLen bytes with a host.
func validURL(u string) bool {
	if u == "" || len(u) > MaxURLLen {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != "" && p.Opaque == ""
}

func validUpdateViaCache(s string) bool { return s == "imports" || s == "all" || s == "none" }
func validType(s string) bool           { return s == "classic" || s == "module" }

// headersBytes is the bytes of h's names and values.
func headersBytes(h []Header) int64 {
	var n int64
	for _, kv := range h {
		n += int64(len(kv.Name)) + int64(len(kv.Value))
	}
	return n
}

type encoder struct{ b []byte }

func (e *encoder) uvarint(x uint64) { e.b = binary.AppendUvarint(e.b, x) }
func (e *encoder) str(s string)     { e.uvarint(uint64(len(s))); e.b = append(e.b, s...) }
func (e *encoder) time(t time.Time) {
	var n int64
	if !t.IsZero() {
		n = t.UnixNano()
	}
	e.b = binary.AppendVarint(e.b, n)
}

type decoder struct {
	b   []byte
	err bool
}

func (d *decoder) byte() byte {
	if d.err || len(d.b) == 0 {
		d.err = true
		return 0
	}
	c := d.b[0]
	d.b = d.b[1:]
	return c
}

func (d *decoder) uvarint(max uint64) uint64 {
	if d.err {
		return 0
	}
	x, n := binary.Uvarint(d.b)
	// canonical encodings only: a record has exactly one form
	if n <= 0 || x > max || n != len(binary.AppendUvarint(nil, x)) {
		d.err = true
		return 0
	}
	d.b = d.b[n:]
	return x
}

func (d *decoder) time() time.Time {
	if d.err {
		return time.Time{}
	}
	x, n := binary.Varint(d.b)
	if n <= 0 || n != len(binary.AppendVarint(nil, x)) {
		d.err = true
		return time.Time{}
	}
	d.b = d.b[n:]
	if x == 0 {
		return time.Time{}
	}
	return time.Unix(0, x).UTC()
}

// str reads a string of at most max bytes; the length is checked
// against the remaining input before anything is allocated.
func (d *decoder) str(max int) string {
	n := d.uvarint(uint64(max))
	if d.err || n > uint64(len(d.b)) {
		d.err = true
		return ""
	}
	s := string(d.b[:n])
	d.b = d.b[n:]
	return s
}

// normTime is t as the store keeps it (what decoding its encoding gives).
func normTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	n := t.UnixNano()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// encodeReg serializes a registration record:
//
//	0x01 str(updateViaCache) varint(lastUpdateCheck) flags
//	str(navPreloadHeader) uvarint(activeID) uvarint(waitingID)
//
// with str = uvarint(len) bytes, times as varint Unix nanoseconds (0 =
// zero time) and version IDs 0 for none.
func encodeReg(r *regRec) []byte {
	e := &encoder{b: make([]byte, 0, 32+len(r.navPreloadHeader))}
	e.b = append(e.b, regRecVer)
	e.str(r.updateViaCache)
	e.time(r.lastUpdateCheck)
	var flags byte
	if r.navPreload {
		flags |= flagNavPreld
	}
	e.b = append(e.b, flags)
	e.str(r.navPreloadHeader)
	e.uvarint(r.active)
	e.uvarint(r.waiting)
	return e.b
}

// decodeReg parses a registration record strictly.
func decodeReg(b []byte) (*regRec, error) {
	if len(b) > MaxURLLen+64 {
		return nil, errCorrupt
	}
	d := &decoder{b: b}
	if d.byte() != regRecVer {
		return nil, errCorrupt
	}
	r := &regRec{}
	r.updateViaCache = d.str(maxUpdateType)
	r.lastUpdateCheck = d.time()
	flags := d.byte()
	r.navPreload = flags&flagNavPreld != 0
	r.navPreloadHeader = d.str(MaxURLLen)
	r.active = d.uvarint(maxID)
	r.waiting = d.uvarint(maxID)
	if d.err || len(d.b) != 0 || flags&^flagNavPreld != 0 || !validUpdateViaCache(r.updateViaCache) ||
		r.active == 0 && r.waiting == 0 || r.active == r.waiting {
		return nil, errCorrupt
	}
	return r, nil
}

// encodeVersion serializes a version record:
//
//	0x01 str(scriptURL) str(type) flags varint(installedAt)
//	uvarint(n) (str(url) headers uvarint(bodyLen))*n
//
// with headers = uvarint(count) (str(name) str(value))*count.
func encodeVersion(v *verRec) []byte {
	e := &encoder{b: make([]byte, 0, 64+len(v.scriptURL)+len(v.res)*64)}
	e.b = append(e.b, verRecVer)
	e.str(v.scriptURL)
	e.str(v.typ)
	var flags byte
	if v.hasFetch {
		flags |= flagHasFetch
	}
	e.b = append(e.b, flags)
	e.time(v.installedAt)
	e.uvarint(uint64(len(v.res)))
	for _, r := range v.res {
		e.str(r.url)
		e.uvarint(uint64(len(r.header)))
		for _, h := range r.header {
			e.str(h.Name)
			e.str(h.Value)
		}
		e.uvarint(uint64(r.bodyLen))
	}
	return e.b
}

// decodeVersion parses a version record strictly: bounded lengths and
// counts, valid URLs and type, the version limits, no trailing bytes.
func decodeVersion(b []byte) (*verRec, error) {
	if len(b) > MaxVersionMetaSize {
		return nil, errCorrupt
	}
	d := &decoder{b: b}
	if d.byte() != verRecVer {
		return nil, errCorrupt
	}
	v := &verRec{}
	v.scriptURL = d.str(MaxURLLen)
	v.typ = d.str(maxUpdateType)
	flags := d.byte()
	v.hasFetch = flags&flagHasFetch != 0
	v.installedAt = d.time()
	n := d.uvarint(MaxResources)
	// a resource takes at least three bytes: never allocate more than the
	// input can describe
	if d.err || n == 0 || n > uint64(len(d.b))/3 {
		return nil, errCorrupt
	}
	v.res = make([]resRec, 0, n)
	var total int64
	for i := uint64(0); i < n && !d.err; i++ {
		var r resRec
		r.url = d.str(MaxURLLen)
		nh := d.uvarint(MaxHeaders)
		if d.err || nh > uint64(len(d.b))/2 {
			return nil, errCorrupt
		}
		if nh > 0 {
			r.header = make([]Header, 0, nh)
		}
		for j := uint64(0); j < nh && !d.err; j++ {
			name := d.str(MaxURLLen)
			val := d.str(MaxURLLen)
			r.header = append(r.header, Header{name, val})
		}
		r.bodyLen = int64(d.uvarint(MaxScriptSize))
		total += r.bodyLen + headersBytes(r.header)
		if d.err || total > MaxVersionBytes || !validURL(r.url) {
			return nil, errCorrupt
		}
		v.res = append(v.res, r)
	}
	if d.err || len(d.b) != 0 || flags&^flagHasFetch != 0 || !validType(v.typ) || !validURL(v.scriptURL) {
		return nil, errCorrupt
	}
	return v, nil
}

// encodeHeader serializes the store header record.
func encodeHeader(nextID uint64) []byte {
	e := &encoder{b: append([]byte(headerMagic), headerVer)}
	e.uvarint(nextID)
	return e.b
}

func decodeHeader(b []byte) (nextID uint64, err error) {
	if len(b) < len(headerMagic)+1 || string(b[:len(headerMagic)]) != headerMagic || b[len(headerMagic)] != headerVer {
		return 0, errCorrupt
	}
	d := &decoder{b: b[len(headerMagic)+1:]}
	nextID = d.uvarint(maxID)
	if d.err || len(d.b) != 0 || nextID == 0 {
		return 0, errCorrupt
	}
	return nextID, nil
}

// Keys.
const (
	keyHeader = 0x00
	keyReg    = 0x01
	keyVer    = 0x02
	keyBody   = 0x03
)

func regKey(scope string) []byte {
	k := make([]byte, 1+len(scope))
	k[0] = keyReg
	copy(k[1:], scope)
	return k
}

func verKey(id uint64) []byte {
	k := make([]byte, 9)
	k[0] = keyVer
	binary.BigEndian.PutUint64(k[1:], id)
	return k
}

func bodyKey(id uint64, idx int) []byte {
	k := make([]byte, 13)
	k[0] = keyBody
	binary.BigEndian.PutUint64(k[1:], id)
	binary.BigEndian.PutUint32(k[9:], uint32(idx))
	return k
}

// bodyRange is [lo, hi) of the body keys of version id.
func bodyRange(id uint64) (lo, hi []byte) {
	lo = make([]byte, 9)
	lo[0] = keyBody
	binary.BigEndian.PutUint64(lo[1:], id)
	hi = make([]byte, 9)
	hi[0] = keyBody
	binary.BigEndian.PutUint64(hi[1:], id+1) // id < maxID: no overflow
	return lo, hi
}

func parseBodyKey(k []byte) (id uint64, idx int, ok bool) {
	if len(k) != 13 || k[0] != keyBody {
		return 0, 0, false
	}
	u := binary.BigEndian.Uint32(k[9:])
	if u >= MaxResources {
		return 0, 0, false
	}
	return binary.BigEndian.Uint64(k[1:9]), int(u), true
}
