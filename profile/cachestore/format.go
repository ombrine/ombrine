package cachestore

import (
	"encoding/binary"
	"errors"
)

// Header is an HTTP header (name lowercase, as webapi stores them).
type Header struct{ Name, Value string }

// Request is the stored part of a request.
type Request struct {
	URL            string // without fragment
	Method         string
	Header         []Header
	Mode           string
	Credentials    string
	Cache          string
	Redirect       string
	Referrer       string
	ReferrerPolicy string
	Integrity      string
}

// Response is the stored part of a response.
type Response struct {
	Type       string // basic, cors, default, opaque, opaqueredirect, error
	URLList    []string
	Status     int
	StatusText string
	Header     []Header
	Redirected bool
	NullBody   bool
	Body       []byte // filled by Match when bodies are asked for
}

// Entry is a request/response pair.
type Entry struct {
	Request  Request
	Response Response
}

// meta is a decoded entry metadata record.
type meta struct {
	Entry
	bodyLen int64
	padding int64
}

const (
	metaVersion     = 1
	headerMagic     = "BGCS"
	headerVer       = 1
	headerVerPadKey = 2
	cacheRecVer     = 1
	flagNullBody    = 1 << 0
	flagRedirect    = 1 << 1
)

var errCorrupt = errors.New("cachestore: corrupt record")

type encoder struct{ b []byte }

func (e *encoder) uvarint(x uint64) { e.b = binary.AppendUvarint(e.b, x) }
func (e *encoder) str(s string)     { e.uvarint(uint64(len(s))); e.b = append(e.b, s...) }
func (e *encoder) headers(h []Header) {
	e.uvarint(uint64(len(h)))
	for _, kv := range h {
		e.str(kv.Name)
		e.str(kv.Value)
	}
}

// encodeMeta serializes an entry's metadata:
//
//	0x01 str(url) str(method) headers(request)
//	str(mode) str(credentials) str(cache) str(redirect) str(referrer)
//	str(referrerPolicy) str(integrity)
//	str(type) uvarint(status) str(statusText) headers(response)
//	uvarint(n) str(url)*n flags uvarint(bodyLen) uvarint(padding)
//
// with str = uvarint(len) bytes and headers = uvarint(n) (str str)*n.
func encodeMeta(m *meta) []byte {
	e := &encoder{b: make([]byte, 0, 256)}
	e.b = append(e.b, metaVersion)
	r := &m.Request
	e.str(r.URL)
	e.str(r.Method)
	e.headers(r.Header)
	for _, s := range []string{r.Mode, r.Credentials, r.Cache, r.Redirect, r.Referrer, r.ReferrerPolicy, r.Integrity} {
		e.str(s)
	}
	p := &m.Response
	e.str(p.Type)
	e.uvarint(uint64(p.Status))
	e.str(p.StatusText)
	e.headers(p.Header)
	e.uvarint(uint64(len(p.URLList)))
	for _, u := range p.URLList {
		e.str(u)
	}
	var flags byte
	if p.NullBody {
		flags |= flagNullBody
	}
	if p.Redirected {
		flags |= flagRedirect
	}
	e.b = append(e.b, flags)
	e.uvarint(uint64(m.bodyLen))
	e.uvarint(uint64(m.padding))
	return e.b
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

func (d *decoder) headers() []Header {
	n := d.uvarint(MaxHeaders)
	// each header takes at least two bytes: never allocate more than the
	// input can describe
	if d.err || n > uint64(len(d.b))/2 {
		d.err = true
		return nil
	}
	if n == 0 {
		return nil
	}
	h := make([]Header, 0, n)
	for i := uint64(0); i < n && !d.err; i++ {
		name := d.str(MaxMetaSize)
		val := d.str(MaxMetaSize)
		h = append(h, Header{name, val})
	}
	return h
}

// decodeMeta parses an entry metadata record strictly: bounded lengths
// and counts, no trailing bytes.
func decodeMeta(b []byte) (*meta, error) {
	if len(b) > MaxMetaSize {
		return nil, errCorrupt
	}
	d := &decoder{b: b}
	if d.byte() != metaVersion {
		return nil, errCorrupt
	}
	m := &meta{}
	r := &m.Request
	r.URL = d.str(MaxURLLen)
	r.Method = d.str(MaxMethodLen)
	r.Header = d.headers()
	for _, p := range []*string{&r.Mode, &r.Credentials, &r.Cache, &r.Redirect, &r.Referrer, &r.ReferrerPolicy, &r.Integrity} {
		*p = d.str(MaxURLLen)
	}
	p := &m.Response
	p.Type = d.str(32)
	p.Status = int(d.uvarint(999))
	p.StatusText = d.str(MaxURLLen)
	p.Header = d.headers()
	n := d.uvarint(MaxURLList)
	if !d.err && n > uint64(len(d.b)) {
		d.err = true
	}
	for i := uint64(0); i < n && !d.err; i++ {
		p.URLList = append(p.URLList, d.str(MaxURLLen))
	}
	flags := d.byte()
	p.NullBody = flags&flagNullBody != 0
	p.Redirected = flags&flagRedirect != 0
	m.bodyLen = int64(d.uvarint(MaxBodySize))
	m.padding = int64(d.uvarint(PaddingRange))
	if d.err || len(d.b) != 0 || flags&^(flagNullBody|flagRedirect) != 0 || r.URL == "" || (p.NullBody && m.bodyLen != 0) {
		return nil, errCorrupt
	}
	return m, nil
}

// encodeHeader serializes the storage header record.
func encodeHeader(nextID, nextSeq uint64) []byte {
	e := &encoder{b: append([]byte(headerMagic), headerVer)}
	e.uvarint(nextID)
	e.uvarint(nextSeq)
	return e.b
}

func decodeHeader(b []byte) (nextID, nextSeq uint64, err error) {
	if len(b) < len(headerMagic)+1 || string(b[:len(headerMagic)]) != headerMagic || b[len(headerMagic)] != headerVer {
		return 0, 0, errCorrupt
	}
	d := &decoder{b: b[len(headerMagic)+1:]}
	nextID = d.uvarint(maxID)
	nextSeq = d.uvarint(maxID)
	if d.err || len(d.b) != 0 || nextID == 0 || nextSeq == 0 {
		return 0, 0, errCorrupt
	}
	return nextID, nextSeq, nil
}

// encodeHeaderWithKey serializes the storage header record with the persisted
// 32-byte opaque-response padding key (format version 2).
func encodeHeaderWithKey(nextID, nextSeq uint64, padKey [32]byte) []byte {
	e := &encoder{b: append([]byte(headerMagic), headerVerPadKey)}
	e.uvarint(nextID)
	e.uvarint(nextSeq)
	e.b = append(e.b, padKey[:]...)
	return e.b
}

// decodeHeaderWithKey decodes a version 1 (no padding key) or version 2 (with
// 32-byte padding key) storage header record.
func decodeHeaderWithKey(b []byte) (nextID, nextSeq uint64, padKey [32]byte, hasKey bool, err error) {
	if len(b) < len(headerMagic)+1 || string(b[:len(headerMagic)]) != headerMagic {
		return 0, 0, padKey, false, errCorrupt
	}
	switch b[len(headerMagic)] {
	case headerVer:
		nextID, nextSeq, err = decodeHeader(b)
		return nextID, nextSeq, padKey, false, err
	case headerVerPadKey:
		d := &decoder{b: b[len(headerMagic)+1:]}
		nextID = d.uvarint(maxID)
		nextSeq = d.uvarint(maxID)
		if d.err || len(d.b) != len(padKey) || nextID == 0 || nextSeq == 0 {
			return 0, 0, padKey, false, errCorrupt
		}
		copy(padKey[:], d.b)
		return nextID, nextSeq, padKey, true, nil
	default:
		return 0, 0, padKey, false, errCorrupt
	}
}

// encodeCacheRec serializes a cache record (its name).
func encodeCacheRec(name string) []byte {
	e := &encoder{b: []byte{cacheRecVer}}
	e.str(name)
	return e.b
}

func decodeCacheRec(b []byte) (string, error) {
	d := &decoder{b: b}
	if d.byte() != cacheRecVer {
		return "", errCorrupt
	}
	name := d.str(MaxNameLen)
	if d.err || len(d.b) != 0 {
		return "", errCorrupt
	}
	return name, nil
}

// Keys.
const (
	keyHeader = 0x00
	keyCache  = 0x01
	keyMeta   = 0x02
	keyBody   = 0x03
)

func cacheKey(id uint64) []byte {
	k := make([]byte, 9)
	k[0] = keyCache
	binary.BigEndian.PutUint64(k[1:], id)
	return k
}

func entryKey(kind byte, id, seq uint64) []byte {
	k := make([]byte, 17)
	k[0] = kind
	binary.BigEndian.PutUint64(k[1:], id)
	binary.BigEndian.PutUint64(k[9:], seq)
	return k
}

// entryRange is [lo, hi) of the entry keys of kind in cache id.
func entryRange(kind byte, id uint64) (lo, hi []byte) {
	lo = make([]byte, 9)
	lo[0] = kind
	binary.BigEndian.PutUint64(lo[1:], id)
	if id == maxID {
		return lo, []byte{kind + 1}
	}
	hi = make([]byte, 9)
	hi[0] = kind
	binary.BigEndian.PutUint64(hi[1:], id+1)
	return lo, hi
}

func parseEntryKey(k []byte) (id, seq uint64, ok bool) {
	if len(k) != 17 {
		return 0, 0, false
	}
	return binary.BigEndian.Uint64(k[1:9]), binary.BigEndian.Uint64(k[9:]), true
}
